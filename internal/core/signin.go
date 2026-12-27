package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/oauth2"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Join lets somebody make an account, as far as the instance allows it.
func (a *Service) Join(ctx context.Context, n NewUser, code string) (*User, error) {
	first := !a.DB.Has(ctx, "SELECT 1 FROM users WHERE kind='user' AND host=''")
	var inv *Invite
	if code != "" {
		x, err := db.One[Invite](ctx, a.DB, "WHERE t.code=? AND t.used_by=0", code)
		if err != nil {
			return nil, Bad(404, "This invitation isn't valid any more.")
		}
		inv = x
	}
	if a.tooMany(ctx, "join:"+From(ctx).IP, 20) {
		return nil, Bad(429, "Too many attempts. Try again in 15 minutes.")
	}
	switch a.Cfg.Accounts.Registration {
	case "closed", "invite":
		if inv == nil && !first {
			return nil, Forbid("New accounts need an invitation here.")
		}
	case "approval":
		if inv == nil {
			n.Status = "pending"
		}
	}
	if n.Password == "" {
		return nil, Invalid("User", "password", "missing_field", "Choose a password.")
	}
	u, err := a.CreateUser(ctx, n)
	if err != nil {
		return nil, err
	}
	if inv != nil {
		a.DB.Exec(ctx, "UPDATE invites SET used_by=? WHERE id=?", u.ID, inv.ID)
		if inv.OrgID != 0 {
			if o := a.UserByID(ctx, inv.OrgID); o.ID != 0 {
				a.DB.Exec(ctx, "INSERT INTO org_members (org_id,user_id,role,state,invited_by,created_at) VALUES (?,?,?,'active',?,?) ON CONFLICT DO NOTHING", o.ID, u.ID, inv.Role, inv.InviterID, db.Now())
			}
		}
	}
	return u, nil
}

// Invitation reads an invitation to the instance.
func (a *Service) Invitation(ctx context.Context, code string) (*Invite, error) {
	x, err := db.One[Invite](ctx, a.DB, "WHERE t.code=? AND t.used_by=0", code)
	return x, notFound(err)
}

// InviteUser makes an invitation, for the instance alone or for an
// organisation as well.
func (a *Service) InviteUser(ctx context.Context, email string, org *User, role string) (*Invite, error) {
	v := From(ctx)
	if org != nil {
		if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
			return nil, err
		}
	} else if !v.SiteAdmin() {
		return nil, ErrForbidden
	}
	x := &Invite{Code: RandToken(24), Email: email, Role: role, InviterID: v.ID(), CreatedAt: db.Now()}
	if org != nil {
		x.OrgID = org.ID
		if x.Role != "admin" {
			x.Role = "member"
		}
	}
	if err := db.Insert(ctx, a.DB, x); err != nil {
		return nil, err
	}
	if email != "" {
		who, name := a.actor(ctx).Display(), a.Cfg.Instance.Name
		text := who + " invited you to " + name + ", where people keep code and work on it together."
		if org != nil {
			text = who + " invited you to join the organization " + org.Login + " on " + name + "."
		}
		a.SendLetter(ctx, email, "You're invited to "+name, &Letter{Title: "You're invited to " + name, Text: []string{text},
			Button: "Make an account", URL: a.Cfg.Instance.URL + "/invite/" + x.Code,
			After: []string{"The invitation is for one account. If you don't know who sent it, you can ignore it."}})
	}
	return x, nil
}

// StartReset mails a link for a new password. It doesn't say whether the
// address is known.
func (a *Service) StartReset(ctx context.Context, email string) error {
	if a.Cfg.Mail.Host == "" {
		return Bad(422, "This instance can't send mail. Ask an administrator for a new password.")
	}
	if a.tooMany(ctx, "reset:"+From(ctx).IP, 10) {
		return Bad(429, "Too many attempts. Try again in 15 minutes.")
	}
	u := a.UserByEmail(ctx, email)
	if u == nil {
		return nil
	}
	code := RandToken(32)
	if err := a.Set(ctx, "reset:"+HashToken(code), strconv.FormatInt(u.ID, 10), time.Hour); err != nil {
		return err
	}
	return a.SendLetter(ctx, email, "Choose a new password", &Letter{Title: "Choose a new password", Hello: u.Display(),
		Text:   []string{"Somebody asked for a new password for your account " + u.Login + ". If that was you, choose one within the next hour. The link works once."},
		Button: "Choose a new password", URL: a.Cfg.Instance.URL + "/password/reset/" + code,
		After: []string{"If it wasn't you, you can ignore this. Your password stays as it is."}})
}

// ResetLink makes such a link for an administrator to pass on.
func (a *Service) ResetLink(ctx context.Context, u *User) (string, error) {
	code := RandToken(32)
	return a.Cfg.Instance.URL + "/password/reset/" + code, a.Set(ctx, "reset:"+HashToken(code), strconv.FormatInt(u.ID, 10), 24*time.Hour)
}

// ResetUser finds whom a link is for.
func (a *Service) ResetUser(ctx context.Context, code string) *User {
	id, _ := strconv.ParseInt(a.Get(ctx, "reset:"+HashToken(code)), 10, 64)
	if id == 0 {
		return nil
	}
	return a.UserByID(ctx, id)
}

// FinishReset sets the new password and signs out everywhere.
func (a *Service) FinishReset(ctx context.Context, code, password string) (*User, error) {
	u := a.ResetUser(ctx, code)
	if u == nil {
		return nil, Bad(404, "This link was used already or has run out.")
	}
	if err := a.SetPassword(As(ctx, u), u, password, 0); err != nil {
		return nil, err
	}
	a.Take(ctx, "reset:"+HashToken(code))
	return u, nil
}

// Passkeys.

type keyUser struct {
	u  *User
	cs []webauthn.Credential
}

func (k keyUser) WebAuthnID() []byte                         { return []byte(strconv.FormatInt(k.u.ID, 10)) }
func (k keyUser) WebAuthnName() string                       { return k.u.Login }
func (k keyUser) WebAuthnDisplayName() string                { return k.u.Display() }
func (k keyUser) WebAuthnCredentials() []webauthn.Credential { return k.cs }

func (a *Service) webauthn() (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{RPDisplayName: a.Cfg.Instance.Name, RPID: a.Cfg.Hostname(), RPOrigins: []string{a.Cfg.Instance.URL}})
}

// Passkeys lists the passkeys of a person.
func (a *Service) Passkeys(ctx context.Context, id int64) ([]*Passkey, error) {
	return db.Many[Passkey](ctx, a.DB, "WHERE t.user_id=? ORDER BY t.id", id)
}

func (a *Service) keyUser(ctx context.Context, u *User) (keyUser, error) {
	l, err := a.Passkeys(ctx, u.ID)
	k := keyUser{u: u}
	for _, x := range l {
		var c webauthn.Credential
		if json.Unmarshal([]byte(x.Credential), &c) == nil {
			k.cs = append(k.cs, c)
		}
	}
	return k, err
}

// NewPasskey starts to add a passkey. The answer is for the browser, the
// string comes back with its reply.
func (a *Service) NewPasskey(ctx context.Context, u *User) (any, string, error) {
	w, err := a.webauthn()
	if err != nil {
		return nil, "", err
	}
	k, err := a.keyUser(ctx, u)
	if err != nil {
		return nil, "", err
	}
	o, s, err := w.BeginRegistration(k, webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementPreferred), webauthn.WithExclusions(webauthn.Credentials(k.cs).CredentialDescriptors()))
	if err != nil {
		return nil, "", err
	}
	id, err := a.holdKey(ctx, s)
	return o, id, err
}

func (a *Service) holdKey(ctx context.Context, s *webauthn.SessionData) (string, error) {
	b, _ := json.Marshal(s)
	id := RandToken(24)
	return id, a.Set(ctx, "passkey:"+id, string(b), 5*time.Minute)
}

func (a *Service) heldKey(ctx context.Context, id string) (webauthn.SessionData, error) {
	var s webauthn.SessionData
	if json.Unmarshal([]byte(a.Take(ctx, "passkey:"+id)), &s) != nil {
		return s, Bad(422, "That took too long. Try again.")
	}
	return s, nil
}

// AddPasskey stores what the browser made.
func (a *Service) AddPasskey(ctx context.Context, u *User, id, name string, r *http.Request) error {
	s, err := a.heldKey(ctx, id)
	if err != nil {
		return err
	}
	w, err := a.webauthn()
	if err != nil {
		return err
	}
	k, err := a.keyUser(ctx, u)
	if err != nil {
		return err
	}
	c, err := w.FinishRegistration(k, s, r)
	if err != nil {
		return Bad(422, "The passkey couldn't be checked.")
	}
	if name == "" {
		name = "Passkey"
	}
	b, _ := json.Marshal(c)
	a.Audit(ctx, 0, 0, "passkey.create", map[string]any{"name": name})
	return db.Insert(ctx, a.DB, &Passkey{UserID: u.ID, Name: name, CredentialID: base64.RawURLEncoding.EncodeToString(c.ID), Credential: string(b), CreatedAt: db.Now()})
}

// AskPasskey starts to sign in with a passkey.
func (a *Service) AskPasskey(ctx context.Context) (any, string, error) {
	w, err := a.webauthn()
	if err != nil {
		return nil, "", err
	}
	o, s, err := w.BeginDiscoverableLogin()
	if err != nil {
		return nil, "", err
	}
	id, err := a.holdKey(ctx, s)
	return o, id, err
}

// CheckPasskey finds who signed the challenge.
func (a *Service) CheckPasskey(ctx context.Context, id string, r *http.Request) (*User, error) {
	s, err := a.heldKey(ctx, id)
	if err != nil {
		return nil, err
	}
	w, err := a.webauthn()
	if err != nil {
		return nil, err
	}
	var u *User
	c, err := w.FinishDiscoverableLogin(func(raw, handle []byte) (webauthn.User, error) {
		n, _ := strconv.ParseInt(string(handle), 10, 64)
		if u = a.UserByID(ctx, n); u == nil || u.ID == 0 {
			return nil, ErrNotFound
		}
		return a.keyUser(ctx, u)
	}, s, r)
	if err != nil || u == nil {
		return nil, Bad(401, "That passkey isn't known here.")
	}
	b, _ := json.Marshal(c)
	a.DB.Exec(ctx, "UPDATE passkeys SET credential=?, used_at=? WHERE user_id=? AND credential_id=?", string(b), db.Now(), u.ID, base64.RawURLEncoding.EncodeToString(c.ID))
	return u, a.mayEnter(u)
}

// Signing in through an outside provider.

type outside struct {
	Provider, Verifier, Nonce, Back string
	Link                            int64
}

func (a *Service) provider(ctx context.Context, id string) (*config.OIDC, *oidc.Provider, *oauth2.Config, error) {
	if !a.Cfg.Components.OIDCLogin {
		return nil, nil, nil, ErrNotFound
	}
	for i := range a.Cfg.OIDC {
		c := &a.Cfg.OIDC[i]
		if c.ID != id {
			continue
		}
		p, err := oidc.NewProvider(ctx, c.Issuer)
		if err != nil {
			a.Log.Error("login provider", "provider", id, "error", err)
			return nil, nil, nil, Bad(502, "%s can't be reached right now.", c.Name)
		}
		sc := c.Scopes
		if len(sc) == 0 {
			sc = []string{"openid", "profile", "email"}
		}
		return c, p, &oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, Endpoint: p.Endpoint(), RedirectURL: a.Cfg.Instance.URL + "/login/with/" + url.PathEscape(id) + "/callback", Scopes: sc}, nil
	}
	return nil, nil, nil, ErrNotFound
}

// StartOutside gives the address to send a browser to, and a value to keep in
// it until it comes back.
func (a *Service) StartOutside(ctx context.Context, id, back string) (to, state string, err error) {
	_, _, o, err := a.provider(ctx, id)
	if err != nil {
		return "", "", err
	}
	x := outside{Provider: id, Verifier: oauth2.GenerateVerifier(), Nonce: RandToken(24), Back: back, Link: From(ctx).ID()}
	state = RandToken(24)
	b, _ := json.Marshal(x)
	if err := a.Set(ctx, "oidc:"+state, string(b), 10*time.Minute); err != nil {
		return "", "", err
	}
	return o.AuthCodeURL(state, oauth2.S256ChallengeOption(x.Verifier), oidc.Nonce(x.Nonce)), state, nil
}

var reNotLogin = regexp.MustCompile(`[^A-Za-z0-9]+`)

// FinishOutside checks the answer of a provider and gives the account.
func (a *Service) FinishOutside(ctx context.Context, id, state, code string) (*User, string, error) {
	var x outside
	if json.Unmarshal([]byte(a.Take(ctx, "oidc:"+state)), &x) != nil || x.Provider != id {
		return nil, "", Bad(422, "That took too long. Try again.")
	}
	c, p, o, err := a.provider(ctx, id)
	if err != nil {
		return nil, "", err
	}
	t, err := o.Exchange(ctx, code, oauth2.VerifierOption(x.Verifier))
	if err != nil {
		return nil, "", Bad(401, "%s didn't accept the sign-in.", c.Name)
	}
	raw, _ := t.Extra("id_token").(string)
	tok, err := p.Verifier(&oidc.Config{ClientID: c.ClientID}).Verify(ctx, raw)
	if err != nil || tok.Nonce != x.Nonce {
		return nil, "", Bad(401, "The answer of %s couldn't be checked.", c.Name)
	}
	var claims struct {
		Email    string `json:"email"`
		Verified any    `json:"email_verified"`
		Name     string `json:"name"`
		User     string `json:"preferred_username"`
	}
	tok.Claims(&claims)
	if i, err := db.One[Identity](ctx, a.DB, "WHERE t.provider=? AND t.subject=?", id, tok.Subject); err == nil {
		u := a.UserByID(ctx, i.UserID)
		return u, x.Back, a.mayEnter(u)
	}
	link := func(u *User) (*User, string, error) {
		a.Audit(As(ctx, u), 0, 0, "identity.link", map[string]any{"provider": id})
		return u, x.Back, db.Insert(ctx, a.DB, &Identity{UserID: u.ID, Provider: id, Subject: tok.Subject, CreatedAt: db.Now()})
	}
	if x.Link != 0 && From(ctx).ID() == x.Link {
		return link(From(ctx).User)
	}
	if a.UserByEmail(ctx, claims.Email) != nil {
		return nil, "", Bad(422, "An account with the address %s exists already. Sign in with its password, then connect %s in your settings.", claims.Email, c.Name)
	}
	if !c.Create {
		return nil, "", Forbid("There is no account for you here yet. Ask an administrator.")
	}
	login := claims.User
	if login == "" {
		login, _, _ = strings.Cut(claims.Email, "@")
	}
	login = strings.Trim(reNotLogin.ReplaceAllString(login, "-"), "-")
	base := login
	for i := 2; a.CheckLogin(ctx, login) != nil && i < 50; i++ {
		login = fmt.Sprintf("%s-%d", base, i)
	}
	u, err := a.CreateUser(ctx, NewUser{Login: login, Name: claims.Name, Email: claims.Email, Verified: fmt.Sprint(claims.Verified) == "true"})
	if err != nil {
		return nil, "", err
	}
	return link(u)
}
