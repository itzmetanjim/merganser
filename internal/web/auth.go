package web

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/itzmetanjim/merganser/internal/core"
)

func (p *Page) back() string {
	if s := p.Q("return_to"); local(s) {
		return s
	}
	if s := p.F("return_to"); local(s) {
		return s
	}
	return "/"
}

func (w *Web) loginForm(p *Page) error {
	if p.User != nil {
		return p.Go(p.back())
	}
	d := M{"Title": "Sign in", "Back": p.back()}
	if w.S.Cfg.Components.OIDCLogin {
		d["Providers"] = w.S.Cfg.OIDC
	}
	d["First"] = !w.S.DB.Has(p.Ctx, "SELECT 1 FROM users WHERE kind='user' AND host=''")
	return p.Render("auth/login", d)
}

func (w *Web) login(p *Page) error {
	u, err := w.S.SignIn(p.Ctx, p.F("login"), p.R.FormValue("password"))
	if err != nil {
		if p.wantsJSON() {
			return err
		}
		d := M{"Title": "Sign in", "Back": p.back(), "Bad": err.Error(), "Login": p.F("login")}
		if w.S.Cfg.Components.OIDCLogin {
			d["Providers"] = w.S.Cfg.OIDC
		}
		return p.render(core.StatusOf(err), "auth/login", d)
	}
	if u.TOTP != "" {
		id := strconv.FormatInt(u.ID, 10)
		http.SetCookie(p.W, w.cookie("forge_second", id+"~"+w.S.Sign("second", id, 10*time.Minute), 600))
		return p.Go("/login/code?return_to=" + url.QueryEscape(p.back()))
	}
	return w.enter(p, u, p.back())
}

// enter starts a session.
func (w *Web) enter(p *Page, u *core.User, to string) error {
	tok, _, err := w.S.NewSession(p.Ctx, u, p.R.UserAgent(), core.From(p.Ctx).IP)
	if err != nil {
		return err
	}
	http.SetCookie(p.W, w.cookie(cookieName, tok, int(w.S.Cfg.SessionLife().Seconds())))
	http.SetCookie(p.W, w.cookie("forge_second", "", -1))
	if w.S.Cfg.Accounts.RequireTwoStep && u.TOTP == "" {
		if l, _ := w.S.Passkeys(p.Ctx, u.ID); len(l) == 0 {
			return p.Go("/settings/security", "This instance requires two-factor authentication. Please set it up.")
		}
	}
	return p.Go(to)
}

func (w *Web) second(p *Page) *core.User {
	c, err := p.R.Cookie("forge_second")
	if err != nil {
		return nil
	}
	id, sig, _ := strings.Cut(c.Value, "~")
	if !w.S.CheckSign("second", id, sig) {
		return nil
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	return w.S.UserByID(p.Ctx, n)
}

func (w *Web) codeForm(p *Page) error {
	if w.second(p) == nil {
		return p.Go("/login")
	}
	return p.Render("auth/code", M{"Title": "Two-factor authentication", "Back": p.back()})
}

func (w *Web) code(p *Page) error {
	u := w.second(p)
	if u == nil {
		return p.Go("/login")
	}
	if err := w.S.CheckCode(p.Ctx, u, p.F("code")); err != nil {
		if p.wantsJSON() {
			return err
		}
		return p.render(core.StatusOf(err), "auth/code", M{"Title": "Two-factor authentication", "Back": p.back(), "Bad": err.Error()})
	}
	return w.enter(p, u, p.back())
}

func (w *Web) logout(p *Page) error {
	if s := core.From(p.Ctx).Session; s != nil {
		w.S.DB.Exec(p.Ctx, "DELETE FROM sessions WHERE id=?", s.ID)
	}
	http.SetCookie(p.W, w.cookie(cookieName, "", -1))
	return p.Go("/")
}

func (w *Web) joinForm(p *Page) error {
	d := M{"Title": "Sign up"}
	if c := p.V("code"); c != "" {
		x, err := w.S.Invitation(p.Ctx, c)
		if err != nil {
			return core.Bad(404, "This invitation isn't valid any more.")
		}
		d["Invite"] = x
		if x.OrgID != 0 {
			d["Org"] = p.U(x.OrgID)
		}
	}
	d["Mode"] = w.S.Cfg.Accounts.Registration
	d["First"] = !w.S.DB.Has(p.Ctx, "SELECT 1 FROM users WHERE kind='user' AND host=''")
	return p.Render("auth/join", d)
}

func (w *Web) join(p *Page) error {
	u, err := w.S.Join(p.Ctx, core.NewUser{Login: p.F("login"), Name: p.F("name"), Email: p.F("email"), Password: p.R.FormValue("password"), Proof: p.Q("proof")}, p.V("code"))
	if err != nil {
		return err
	}
	mailed := ""
	if !w.S.DB.Has(p.Ctx, "SELECT 1 FROM emails WHERE user_id=? AND verified=1", u.ID) {
		mailed = " A mail to confirm your address is on its way to " + u.Email + "."
	}
	if u.Status == "pending" {
		return p.Go("/login", "Your account was created. An administrator has to approve it before you can sign in."+mailed)
	}
	p.flash("ok", "Welcome, "+u.Display()+"."+mailed)
	return w.enter(p, u, "/")
}

func (w *Web) resetForm(p *Page) error {
	d := M{"Title": "New password"}
	if c := p.V("code"); c != "" {
		u := w.S.ResetUser(p.Ctx, c)
		if u == nil {
			return core.Bad(404, "This link was used already or has run out.")
		}
		d["For"] = u
	}
	return p.Render("auth/reset", d)
}

func (w *Web) reset(p *Page) error {
	if c := p.V("code"); c != "" {
		u, err := w.S.FinishReset(p.Ctx, c, p.R.FormValue("password"))
		if err != nil {
			return err
		}
		return p.Go("/login", "The password of "+u.Login+" is changed. Sign in with it.")
	}
	if err := w.S.StartReset(p.Ctx, p.F("email")); err != nil {
		return err
	}
	return p.Go("/login", "If the address is known here, a mail with a link is on its way.")
}

// verify is where the link in a mail leads. Whoever is signed in to the account
// is done at once. Everybody else presses a button first, since programs that
// look through mail open the links in it as well.
func (w *Web) verify(p *Page) error {
	e, err := w.S.LinkedEmail(p.Ctx, p.V("code"))
	d := M{"Title": "Email address", "E": e, "Old": errors.Is(err, core.ErrLinkOld)}
	mine := false
	if e != nil {
		d["For"], mine = p.U(e.UserID), p.User != nil && p.User.ID == e.UserID
	}
	d["Mine"] = mine
	switch {
	case errors.Is(err, core.ErrLinkOld), errors.Is(err, core.ErrLinkGone):
		if p.wantsJSON() {
			return err
		}
		return p.render(core.StatusOf(err), "auth/address", d)
	case err != nil:
		return err
	case !e.Verified && !mine && p.R.Method != "POST":
		d["Ask"] = true
		return p.Render("auth/address", d)
	}
	msg := "Thank you, " + e.Email + " is confirmed."
	if e.Verified {
		msg = e.Email + " is confirmed already."
	} else if _, err := w.S.VerifyEmail(p.Ctx, p.V("code")); err != nil {
		return err
	}
	if p.User == nil {
		return p.Go("/login", msg)
	}
	if mine && !e.Main {
		return p.Go("/settings/emails", msg)
	}
	return p.Go("/", msg)
}

func (w *Web) passkeyAsk(p *Page) error {
	o, id, err := w.S.AskPasskey(p.Ctx)
	if err != nil {
		return err
	}
	return p.JSON(200, M{"id": id, "options": o})
}

func (w *Web) passkeyCheck(p *Page) error {
	u, err := w.S.CheckPasskey(p.Ctx, p.Q("id"), p.R)
	if err != nil {
		return err
	}
	return w.enter(p, u, p.back())
}

// confirmForm asks who sits there, before something that outlasts the session.
// The script shows the same form in a window, see core.Sure.
func (w *Web) confirmForm(p *Page) error {
	d := M{"Title": "Confirm access", "Back": p.back(), "HasPassword": p.User.Password != "", "HasCode": p.User.Password == "" && p.User.TOTP != ""}
	l, err := w.S.Passkeys(p.Ctx, p.User.ID)
	if err != nil {
		return err
	}
	d["HasPasskey"] = len(l) > 0
	if w.S.Cfg.Components.OIDCLogin && p.User.Password == "" {
		var with []M
		for _, o := range w.S.Cfg.OIDC {
			if w.S.DB.Has(p.Ctx, "SELECT 1 FROM identities WHERE user_id=? AND provider=?", p.User.ID, o.ID) {
				with = append(with, M{"ID": o.ID, "Name": o.Name})
			}
		}
		d["Providers"] = with
	}
	if p.wantsJSON() {
		return p.Partial("auth/confirm", "confirm", d)
	}
	return p.Render("auth/confirm", d)
}

func (w *Web) confirm(p *Page) error {
	var err error
	if p.User.Password != "" {
		err = w.S.ConfirmPassword(p.Ctx, p.R.FormValue("password"))
	} else {
		err = w.S.ConfirmCode(p.Ctx, p.F("code"))
	}
	if err != nil {
		return err
	}
	return p.Go(p.back())
}

func (w *Web) confirmPasskey(p *Page) error {
	u, err := w.S.CheckPasskey(p.Ctx, p.Q("id"), p.R)
	if err != nil {
		return err
	}
	if u.ID != p.User.ID {
		return core.Bad(403, "That passkey belongs to another account.")
	}
	if err := w.S.Confirmed(p.Ctx); err != nil {
		return err
	}
	return p.Go(p.back())
}

func (w *Web) outside(p *Page) error {
	to, state, err := w.S.StartOutside(p.Ctx, p.V("provider"), p.back())
	if err != nil {
		return err
	}
	http.SetCookie(p.W, w.cookie("forge_oidc", state, 600))
	http.Redirect(p.W, p.R, to, http.StatusSeeOther)
	return nil
}

func (w *Web) outsideBack(p *Page) error {
	c, err := p.R.Cookie("forge_oidc")
	if err != nil || c.Value != p.Q("state") {
		return core.Bad(422, "This sign-in was started in another browser.")
	}
	http.SetCookie(p.W, w.cookie("forge_oidc", "", -1))
	if e := p.Q("error"); e != "" {
		return core.Bad(401, "The sign-in was stopped: %s", e)
	}
	u, back, err := w.S.FinishOutside(p.Ctx, p.V("provider"), c.Value, p.Q("code"))
	if err != nil {
		return err
	}
	if p.User == nil {
		return w.enter(p, u, back)
	}
	if u.ID != p.User.ID {
		return core.Bad(422, "That account belongs to somebody else here. Sign out first to use it.")
	}
	if err := w.S.Confirmed(p.Ctx); err != nil {
		return err
	}
	if back == "/settings/security" {
		return p.Go(back, "Connected.")
	}
	return p.Go(back)
}

// Letting programs in: the web flow and the device flow of OAuth.

func (w *Web) oauthForm(p *Page) error {
	q := p.R.URL.Query()
	x, err := w.S.AppByClient(p.Ctx, q.Get("client_id"))
	if err != nil {
		return core.Bad(404, "No app is known by that ID.")
	}
	to := q.Get("redirect_uri")
	if to == "" && len(x.Callbacks.V) > 0 {
		to = x.Callbacks.V[0]
	}
	if !x.CallbackOK(to) {
		return core.Bad(422, "The address this app wants to return to isn't one that it registered, so nothing was sent there.")
	}
	scopes := core.CleanScopes(q.Get("scope"))
	d := M{"Title": "Authorize " + x.Name, "App": x, "Scopes": scopeWords(scopes), "To": to, "Scope": strings.Join(scopes, " "), "State": q.Get("state"), "Challenge": ""}
	if q.Get("code_challenge") != "" {
		if q.Get("code_challenge_method") != "S256" {
			return core.Bad(422, "Only S256 challenges are accepted.")
		}
		d["Challenge"] = q.Get("code_challenge")
	}
	d["Owner"] = p.U(x.OwnerID)
	// Those who said yes to the same before go straight on.
	if w.S.Granted(p.Ctx, x, p.User.ID, scopes) && q.Get("prompt") != "consent" && x.Kind == core.AppOAuth && !x.PublicOnly {
		return w.oauthCode(p, x, scopes, to, d["Challenge"].(string), q.Get("state"))
	}
	if err := w.S.NeedAddress(p.Ctx); err != nil {
		return err
	}
	if err := w.S.Sure(p.Ctx); err != nil {
		return err
	}
	u, _ := url.Parse(to)
	p.W.Header().Set("Content-Security-Policy", "default-src 'self'; img-src * data:; style-src 'self' 'unsafe-inline'; script-src 'self'; form-action 'self' "+u.Scheme+"://"+u.Host+"; frame-ancestors 'none'; base-uri 'none'")
	return p.Render("auth/authorize", d)
}

func (w *Web) oauthCode(p *Page, x *core.App, scopes []string, to, challenge, state string) error {
	c, err := w.S.Authorize(p.Ctx, x, scopes, to, challenge)
	if err != nil {
		return err
	}
	return p.leave(to, "code", c, "state", state)
}

// leave sends the browser to an app's own address.
func (p *Page) leave(to string, kv ...string) error {
	u, err := url.Parse(to)
	if err != nil {
		return err
	}
	q := u.Query()
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	u.RawQuery = q.Encode()
	if p.wantsJSON() {
		return p.JSON(200, M{"to": u.String()})
	}
	http.Redirect(p.W, p.R, u.String(), http.StatusSeeOther)
	return nil
}

func (w *Web) oauth(p *Page) error {
	x, err := w.S.AppByClient(p.Ctx, p.F("client_id"))
	if err != nil {
		return core.ErrNotFound
	}
	to := p.F("redirect_uri")
	if !x.CallbackOK(to) {
		return core.Bad(422, "The app didn't register that address.")
	}
	if p.F("do") != "allow" {
		return p.leave(to, "error", "access_denied", "error_description", "The user has denied your application access.", "state", p.F("state"))
	}
	if err := w.S.Sure(p.Ctx); err != nil {
		return err
	}
	return w.oauthCode(p, x, core.CleanScopes(p.F("scope")), to, p.F("challenge"), p.F("state"))
}

// tokenAnswer writes what programs expect: a form by default, JSON or XML
// when asked for.
func (p *Page) tokenAnswer(m map[string]string, order ...string) error {
	p.W.Header().Set("Cache-Control", "no-store")
	switch a := p.R.Header.Get("Accept"); {
	case strings.Contains(a, "json"):
		out := map[string]any{}
		for k, v := range m {
			out[k] = v
			if k == "expires_in" || k == "interval" {
				out[k] = whole(v)
			}
		}
		return p.JSON(200, out)
	case strings.Contains(a, "xml"):
		p.W.Header().Set("Content-Type", "application/xml; charset=utf-8")
		fmt.Fprint(p.W, "<OAuth>")
		for _, k := range order {
			if v, ok := m[k]; ok {
				fmt.Fprintf(p.W, "<%s>", k)
				xml.EscapeText(p.W, []byte(v))
				fmt.Fprintf(p.W, "</%s>", k)
			}
		}
		_, err := fmt.Fprint(p.W, "</OAuth>")
		return err
	}
	q := url.Values{}
	for k, v := range m {
		q.Set(k, v)
	}
	p.W.Header().Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	_, err := p.W.Write([]byte(q.Encode()))
	return err
}

// field reads a parameter from a form or from JSON, as clients send both.
func (p *Page) field(name string) string {
	if strings.Contains(p.R.Header.Get("Content-Type"), "json") {
		m := memo(p, "body", func() map[string]any {
			m := map[string]any{}
			json.NewDecoder(p.R.Body).Decode(&m)
			return m
		})
		if v, ok := m[name]; ok {
			return fmt.Sprint(v)
		}
		return p.Q(name)
	}
	return p.F(name)
}

var oauthErrors = map[string]string{
	"bad_verification_code": "The code passed is incorrect or expired.", "incorrect_client_credentials": "The client_id and/or client_secret passed are incorrect.", "redirect_uri_mismatch": "The redirect_uri MUST match the registered callback URL for this application.",
	"authorization_pending": "The authorization request is still pending.", "expired_token": "This 'device_code' has expired.", "access_denied": "The authorization request was denied.", "device_flow_disabled": "Device Flow must be explicitly enabled for this App", "slow_down": "Too many requests have been made in the same timeframe.", "unsupported_grant_type": "The grant type isn't supported.",
}

func (p *Page) oauthError(err error) error {
	s := err.Error()
	if oauthErrors[s] == "" {
		return err
	}
	m := map[string]string{"error": s, "error_description": oauthErrors[s], "error_uri": p.S.Cfg.Instance.URL + "/help/api"}
	if s == "slow_down" {
		m["interval"] = "10"
	}
	return p.tokenAnswer(m, "error", "error_description", "error_uri")
}

func (w *Web) oauthToken(p *Page) error {
	id, secret := p.field("client_id"), p.field("client_secret")
	if u, pw, ok := p.R.BasicAuth(); ok && id == "" {
		id, secret = u, pw
	}
	x, err := w.S.AppByClient(p.Ctx, id)
	if err != nil {
		return p.oauthError(core.Bad(400, "incorrect_client_credentials"))
	}
	var tok string
	var scopes []string
	switch g := p.field("grant_type"); g {
	case "urn:ietf:params:oauth:grant-type:device_code":
		tok, scopes, err = w.S.PollDevice(p.Ctx, x, p.field("device_code"))
	case "", "authorization_code":
		tok, scopes, err = w.S.Exchange(p.Ctx, x, secret, p.field("code"), p.field("redirect_uri"), p.field("code_verifier"))
	default:
		err = core.Bad(400, "unsupported_grant_type")
	}
	if err != nil {
		return p.oauthError(err)
	}
	return p.tokenAnswer(map[string]string{"access_token": tok, "token_type": "bearer", "scope": strings.Join(scopes, ",")}, "access_token", "token_type", "scope")
}

func (w *Web) deviceCode(p *Page) error {
	x, err := w.S.AppByClient(p.Ctx, p.field("client_id"))
	if err != nil {
		return core.ErrNotFound
	}
	d, u, err := w.S.StartDevice(p.Ctx, x, core.CleanScopes(p.field("scope")))
	if err != nil {
		return p.oauthError(err)
	}
	return p.tokenAnswer(map[string]string{"device_code": d, "user_code": u, "verification_uri": w.S.Cfg.Instance.URL + "/login/device", "expires_in": "899", "interval": "5"}, "device_code", "user_code", "verification_uri", "expires_in", "interval")
}

func (w *Web) deviceForm(p *Page) error {
	d := M{"Title": "Device activation", "Code": p.Q("user_code")}
	return p.Render("auth/device", d)
}

func (w *Web) device(p *Page) error {
	code := p.F("code")
	switch p.F("do") {
	case "allow", "deny":
		if p.F("do") == "allow" {
			if err := w.S.Sure(p.Ctx); err != nil {
				return err
			}
		}
		if err := w.S.AnswerDevice(p.Ctx, code, p.F("do") == "allow"); err != nil {
			return err
		}
		if p.F("do") == "deny" {
			return p.Go("/", "The device was not authorized.")
		}
		return p.Go("/login/device/done")
	}
	x, a, err := w.S.FindDevice(p.Ctx, code)
	if err != nil {
		return err
	}
	if p.wantsJSON() {
		return p.JSON(200, M{"to": "/login/device/confirm?code=" + url.QueryEscape(x.Code)})
	}
	return p.Render("auth/device-confirm", M{"Title": "Authorize " + a.Name, "App": a, "Code": x.Code, "Scopes": scopeWords(x.Scopes)})
}

func (w *Web) deviceConfirm(p *Page) error {
	x, a, err := w.S.FindDevice(p.Ctx, p.Q("code"))
	if err != nil {
		return err
	}
	if err := w.S.Sure(p.Ctx); err != nil {
		return err
	}
	return p.Render("auth/device-confirm", M{"Title": "Authorize " + a.Name, "App": a, "Code": x.Code, "Scopes": scopeWords(x.Scopes)})
}

func (w *Web) deviceDone(p *Page) error {
	return p.Render("auth/device-done", M{"Title": "Connected"})
}

var scopeText = map[string]string{
	"repo": "Read and change all your repositories, private ones too", "public_repo": "Read and change your public repositories", "repo:status": "Read and set commit statuses", "repo_deployment": "Read and make deployments", "repo:invite": "Answer invitations to repositories", "security_events": "Read and change security alerts",
	"admin:org": "Manage organizations and teams", "write:org": "Change memberships and teams", "read:org": "See your organizations and teams", "manage_runners:org": "Manage the runners of organizations", "admin:public_key": "Manage your SSH keys", "write:public_key": "Add SSH keys", "read:public_key": "See your SSH keys",
	"admin:repo_hook": "Manage webhooks of repositories", "write:repo_hook": "Add webhooks to repositories", "read:repo_hook": "See webhooks of repositories", "admin:org_hook": "Manage webhooks of organizations", "gist": "Read and write your snippets", "notifications": "Read and change your notifications",
	"user": "Read and change your profile", "read:user": "Read your profile", "user:email": "See your email addresses", "user:follow": "Follow and unfollow people", "delete_repo": "Delete repositories", "write:discussion": "Write in discussions", "read:discussion": "Read discussions",
	"write:packages": "Publish packages", "read:packages": "Download packages", "delete:packages": "Delete packages", "admin:gpg_key": "Manage your GPG keys", "write:gpg_key": "Add GPG keys", "read:gpg_key": "See your GPG keys", "admin:ssh_signing_key": "Manage your signing keys", "write:ssh_signing_key": "Add signing keys", "read:ssh_signing_key": "See your signing keys",
	"workflow": "Change workflow files", "project": "Read and change projects", "read:project": "Read projects", "codespace": "Nothing here", "site_admin": "Administer this instance", "audit_log": "Read the audit log", "read:audit_log": "Read the audit log",
}

func scopeWords(l []string) []M {
	var out []M
	for _, s := range l {
		t := scopeText[s]
		if t == "" {
			t = s
		}
		out = append(out, M{"Key": s, "Text": t, "Risky": s == "repo" || strings.HasPrefix(s, "admin:") || s == "delete_repo" || s == "site_admin" || s == "workflow"})
	}
	return out
}

// QR draws a code that a phone can read, as a picture inside the page.
func QR(s string) template.HTML {
	c, err := qr.Encode(s, qr.M)
	if err != nil {
		return ""
	}
	const edge = 4 // of white around it, as phones expect
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="qr" role="img" aria-label="QR code" viewBox="0 0 %[1]d %[1]d" shape-rendering="crispEdges"><path fill="#fff" d="M0 0h%[1]dv%[1]dH0z"/><path fill="#000" d="`, c.Size+2*edge)
	for y := range c.Size {
		for x := 0; x < c.Size; x++ {
			n := 0
			for x+n < c.Size && c.Black(x+n, y) {
				n++
			}
			if n > 0 {
				fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x+edge, y+edge, n, n)
				x += n
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}
