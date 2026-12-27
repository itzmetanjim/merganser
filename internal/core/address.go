package core

import (
	"context"
	"math"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
)

// What waits until somebody confirmed an email address, on instances with
// accounts.verify_email. It is what GitHub holds back as well: making or
// forking repositories, opening issues and pull requests, commenting, stars,
// projects, snippets, workflows, access tokens, letting apps in, joining
// organisations and mail about what happens. Signing in, reading, settings and
// pushing to a repository that somebody let them into work without.

// Holding reports whether this instance holds anything back. Without a mail
// server nobody could confirm an address, so then it doesn't.
func (a *Service) Holding() bool { return a.Cfg.Accounts.VerifyEmail && a.Cfg.Mail.Host != "" }

// Held reports whether an account still has to confirm an address. Those who
// run the instance never have to, and neither do accounts that were there
// before the setting was turned on.
func (a *Service) Held(ctx context.Context, u *User) bool {
	if u == nil || !a.Holding() || u.Kind != KindUser || u.Remote() || u.Admin || u.ID <= a.spared.Load() {
		return false
	}
	return !a.DB.Has(ctx, "SELECT 1 FROM emails WHERE user_id=? AND verified=1", u.ID)
}

// NeedAddress refuses a viewer who still has to confirm an address, and says
// how. Bots, apps and the server itself pass.
func (a *Service) NeedAddress(ctx context.Context) error {
	u := From(ctx).User
	if !a.Held(ctx, u) {
		return nil
	}
	return &Err{Status: 403, Message: "Confirm your email address first. A mail with a link went to " + u.Email + ".",
		More: " You can have it sent again or use another address at " + a.Cfg.Instance.URL + "/settings/emails"}
}

// address is where mail for an account goes. It is empty for those who still
// have to confirm one, as it may belong to somebody else.
func (a *Service) address(ctx context.Context, u *User) string {
	if a.Held(ctx, u) {
		return ""
	}
	return u.Email
}

// PublicEmail is the address that somebody shows everybody, if they want to.
func (a *Service) PublicEmail(ctx context.Context, u *User) string {
	if !u.EmailPublic {
		return ""
	}
	return a.address(ctx, u)
}

// startHolding remembers which accounts were there when the setting was turned
// on, so that it locks nobody out, and says what stands in its way.
func (a *Service) startHolding(ctx context.Context) {
	for _, s := range a.Cfg.Warnings() {
		a.Log.Warn(s)
	}
	const key = "held-after"
	if !a.Holding() {
		a.DB.Exec(ctx, "DELETE FROM kv WHERE k=?", key)
		return
	}
	last, err := strconv.ParseInt(a.Get(ctx, key), 10, 64)
	if err != nil {
		if last, err = a.DB.Int(ctx, "SELECT COALESCE(MAX(id),0) FROM users"); err == nil {
			err = a.Set(ctx, key, strconv.FormatInt(last, 10), 0)
		}
		if err != nil {
			a.Log.Error("verify_email", "error", err)
			last = math.MaxInt64 // rather nobody than everybody
		} else if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM users t WHERE t.kind='user' AND t.host='' AND t.admin=0 AND "+Unconfirmed); n > 0 {
			a.Log.Info("verify_email is on for accounts made from now on; those that were here keep working", "of these not confirmed", n)
		}
	}
	a.spared.Store(last)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		c, err := a.dialMail(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			a.Log.Warn("the mail server can't be used, so nobody gets a link to confirm an address; Admin, People can confirm them by hand", "host", a.Cfg.Mail.Host, "error", err)
			return
		}
		c.Quit()
	}()
}

// Unconfirmed picks the accounts t without a confirmed address.
const Unconfirmed = "EXISTS (SELECT 1 FROM emails e WHERE e.user_id=t.id) AND NOT EXISTS (SELECT 1 FROM emails e WHERE e.user_id=t.id AND e.verified=1)"

// linkLife is how long a link that confirms an address works.
const linkLife = 24 * time.Hour

// Reasons why a link that should confirm an address doesn't.
var (
	ErrLinkOld  = &Err{Status: 410, Message: "This link has run out. It works for a day."}
	ErrLinkGone = &Err{Status: 404, Message: "This link doesn't work any more. A newer one was sent, or the address was removed."}
)

// sendVerify mails a link that shows that an address is theirs. Only its hash
// is kept. An older link stops working.
func (a *Service) sendVerify(ctx context.Context, u *User, e *Email) error {
	code := RandToken(32)
	e.Token, e.SentAt = HashToken(code), db.Now()
	if err := db.Save(ctx, a.DB, e, "token", "sent_at"); err != nil {
		return err
	}
	return a.SendLetter(ctx, e.Email, "Confirm your email address", &Letter{Title: "Confirm your email address", Hello: u.Display(),
		Text:   []string{"Please confirm that " + e.Email + " is yours, so that " + a.Cfg.Instance.Name + " can use it for your account " + u.Login + ". The link works for a day."},
		Button: "Confirm this address", URL: a.Cfg.Instance.URL + "/account/verify/" + code,
		After: []string{"If you didn't ask for this, you can ignore it."}})
}

// LinkedEmail finds the address that a link confirms, or has confirmed.
func (a *Service) LinkedEmail(ctx context.Context, code string) (*Email, error) {
	if code == "" {
		return nil, ErrLinkGone
	}
	e, err := db.One[Email](ctx, a.DB, "WHERE t.token=?", HashToken(code))
	if err == db.ErrNotFound {
		return nil, ErrLinkGone
	}
	if err == nil && !e.Verified && e.SentAt < db.Now()-int64(linkLife/time.Second) {
		return e, ErrLinkOld
	}
	return e, err
}

// VerifyEmail confirms an address by the code that was sent to it. A second
// time changes nothing.
func (a *Service) VerifyEmail(ctx context.Context, code string) (*Email, error) {
	e, err := a.LinkedEmail(ctx, code)
	if err != nil || e.Verified {
		return e, err
	}
	return e, a.confirm(ctx, e)
}

// ConfirmEmail confirms an address without a mail, on the word of whoever runs
// the instance. Without an address it is the main one.
func (a *Service) ConfirmEmail(ctx context.Context, u *User, email string) (*Email, error) {
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND (t.lower_email=? OR ?='' AND t.main=1)", u.ID, lower(email), email)
	if err == db.ErrNotFound {
		return nil, Bad(404, "%s has no such address.", u.Login)
	}
	if err != nil || e.Verified {
		return e, err
	}
	return e, a.confirm(ctx, e)
}

func (a *Service) confirm(ctx context.Context, e *Email) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		e.Verified = true
		if err := db.Save(ctx, a.DB, e, "verified"); err != nil {
			return err
		}
		if e.Main || a.DB.Has(ctx, "SELECT 1 FROM emails WHERE user_id=? AND main=1 AND verified=1", e.UserID) {
			return nil
		}
		// The main one may be mistyped, so it gives way to one that works.
		u, err := db.ByID[User](ctx, a.DB, e.UserID)
		if err != nil {
			return err
		}
		return a.makeMain(ctx, u, e)
	})
}

func (a *Service) makeMain(ctx context.Context, u *User, e *Email) error {
	if _, err := a.DB.Exec(ctx, "UPDATE emails SET main=CASE WHEN id=? THEN 1 ELSE 0 END WHERE user_id=?", e.ID, u.ID); err != nil {
		return err
	}
	e.Main, u.Email = true, e.Email
	return a.SaveUser(ctx, u, "email")
}

// VerifyAgain mails a new link for an address that isn't confirmed yet. Without
// an address it is the main one.
func (a *Service) VerifyAgain(ctx context.Context, u *User, email string) error {
	if email == "" {
		email = u.Email
	}
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND t.lower_email=?", u.ID, lower(email))
	if err != nil {
		return notFound(err)
	}
	if e.Verified {
		return Bad(422, "%s is confirmed already.", e.Email)
	}
	if a.Cfg.Mail.Host == "" {
		return Bad(422, "This instance can't send mail. Ask an administrator to confirm the address.")
	}
	if a.manyLinks(ctx, u) {
		return errTries
	}
	return a.sendVerify(ctx, u, e)
}

// manyLinks keeps people from sending lots of mail to an address, as it may be
// that of somebody else.
func (a *Service) manyLinks(ctx context.Context, u *User) bool {
	return a.tooMany(ctx, "verify:"+strconv.FormatInt(u.ID, 10), 5)
}

// AddEmail adds an address to an account.
func (a *Service) AddEmail(ctx context.Context, u *User, email string) (*Email, error) {
	if err := a.Sure(ctx); err != nil {
		return nil, err
	}
	m, err := mail.ParseAddress(email)
	if err != nil {
		return nil, Invalid("UserEmail", "email", "invalid", "That isn't an email address.")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM emails WHERE lower_email=?", lower(m.Address)) {
		return nil, Invalid("UserEmail", "email", "already_exists", "That email address is already in use.")
	}
	e := &Email{UserID: u.ID, Email: m.Address, Lower: lower(m.Address), Verified: a.Cfg.Mail.Host == ""}
	if !e.Verified && a.manyLinks(ctx, u) {
		return nil, errTries
	}
	if err := db.Insert(ctx, a.DB, e); err != nil {
		return nil, err
	}
	if !e.Verified {
		err = a.sendVerify(ctx, u, e)
	}
	return e, err
}

// RemoveEmail removes an address, but never the main one or the only one that
// is confirmed.
func (a *Service) RemoveEmail(ctx context.Context, u *User, email string) error {
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND t.lower_email=?", u.ID, lower(email))
	if err != nil {
		return notFound(err)
	}
	if e.Main {
		return Invalid("UserEmail", "email", "custom", "Choose another main address first.")
	}
	if e.Verified && !a.DB.Has(ctx, "SELECT 1 FROM emails WHERE user_id=? AND verified=1 AND id<>?", u.ID, e.ID) {
		return Invalid("UserEmail", "email", "custom", "This is your only confirmed address. Confirm another one first.")
	}
	_, err = a.DB.Exec(ctx, "DELETE FROM emails WHERE id=?", e.ID)
	return err
}

// SetMainEmail picks the address for mail and commits.
func (a *Service) SetMainEmail(ctx context.Context, u *User, email string) error {
	if err := a.Sure(ctx); err != nil {
		return err
	}
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND t.lower_email=? AND t.verified=1", u.ID, lower(email))
	if err != nil {
		return notFound(err)
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error { return a.makeMain(ctx, u, e) })
}

// Emails lists the addresses of a user, main one first.
func (a *Service) Emails(ctx context.Context, id int64) ([]*Email, error) {
	return db.Many[Email](ctx, a.DB, "WHERE t.user_id=? ORDER BY t.main DESC, t.id", id)
}

// The mail with an invitation shows that whoever follows its link reads that
// address. The same link without this proof is also shown to those who invite.

func (a *Service) invitedAs(x *Invite) string {
	return x.Code + " " + lower(strings.TrimSpace(x.Email))
}

func (a *Service) proveInvite(x *Invite) string {
	return a.Sign("invited", a.invitedAs(x), 5*365*24*time.Hour)
}

func (a *Service) provenInvite(x *Invite, email, proof string) bool {
	return proof != "" && lower(strings.TrimSpace(email)) == lower(strings.TrimSpace(x.Email)) && a.CheckSign("invited", a.invitedAs(x), proof)
}
