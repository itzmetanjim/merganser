package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // formats that people upload as their picture
	_ "image/jpeg"
	"image/png"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// userMenu is the list of settings of a person.
func (w *Web) userMenu(p *Page) []Link {
	c := w.S.Cfg.Components
	l := []Link{{Name: "Profile", Path: "/settings/profile", Icon: "user"}, {Name: "Account", Path: "/settings/account", Icon: "gear"}, {Name: "Appearance", Path: "/settings/appearance", Icon: "palette"}, {Name: "Notifications", Path: "/settings/notifications", Icon: "bell"},
		{Group: "Access", Name: "Emails", Path: "/settings/emails", Icon: "mail"}, {Group: "Access", Name: "Password and authentication", Path: "/settings/security", Icon: "shield"}, {Group: "Access", Name: "SSH and GPG keys", Path: "/settings/keys", Icon: "key"}, {Group: "Access", Name: "Sessions", Path: "/settings/sessions", Icon: "monitor"}}
	if c.Orgs {
		l = append(l, Link{Group: "People", Name: "Organizations", Path: "/settings/organizations", Icon: "building"})
	}
	l = append(l, Link{Group: "People", Name: "Blocked users", Path: "/settings/blocked", Icon: "ban"}, Link{Group: "People", Name: "Saved replies", Path: "/settings/replies", Icon: "reply"})
	l = append(l, Link{Group: "Apps and tokens", Name: "Access tokens", Path: "/settings/tokens", Icon: "key"}, Link{Group: "Apps and tokens", Name: "Authorized apps", Path: "/settings/applications", Icon: "plug"})
	if c.Apps {
		l = append(l, Link{Group: "Apps and tokens", Name: "Your apps", Path: "/settings/apps", Icon: "bot"})
	}
	return p.add(l, w.hooks.userSettings, "")
}

func (p *Page) add(l, more []Link, base string) []Link {
	for _, x := range more {
		if x.On != nil && !x.On(p) {
			continue
		}
		x.Path = base + x.Path
		// Entries of a group stay together.
		at := len(l)
		for i := range l {
			if l[i].Group == x.Group {
				at = i + 1
			}
		}
		l = slices.Insert(l, at, x)
	}
	return l
}

// Settings renders a page of settings beside its menu. Where is user, repo,
// org or admin.
func (p *Page) Settings(where, tpl, title string, d M) error {
	if d == nil {
		d = M{}
	}
	d["Title"], d["Where"] = title, where
	switch where {
	case "user":
		d["Menu"] = p.userMenu(p)
	case "repo":
		d["Menu"], d["Tab"] = p.repoMenu(p), "settings"
	case "org":
		d["Menu"] = p.orgMenu(p)
		p.org("settings", d)
	case "admin":
		d["Menu"] = p.adminMenu(p)
	}
	return p.Render(tpl, d)
}

func (w *Web) userSettings(p *Page) error {
	u, s := p.User, w.S
	d := M{"U": u}
	switch part := p.V("part"); part {
	case "", "profile", "admin":
		if part != "profile" {
			return p.Go("/settings/profile")
		}
		d["Repos"], _, _ = s.Repos(p.Ctx, core.RepoFilter{Member: u.ID, Sort: "stars", Per: 100, Page: 1})
		so := append(slices.Clone(u.Prefs.V.Social), "", "", "", "")
		d["Social"] = so[:4]
		return p.Settings("user", "settings/profile", "Profile", d)
	case "account":
		d, err := w.farewell(p, u)
		if err != nil {
			return err
		}
		return p.Settings("user", "settings/account", "Account", d)
	case "appearance":
		return p.Settings("user", "settings/appearance", "Appearance", d)
	case "notifications":
		l, _ := db.Many[core.Repo](p.Ctx, s.DB, "WHERE t.id IN (SELECT repo_id FROM watches WHERE user_id=?) ORDER BY t.lower_name", u.ID)
		var out []M
		for _, r := range l {
			s.Owner(p.Ctx, r)
			out = append(out, M{"R": r, "Mode": s.WatchMode(p.Ctx, u.ID, r.ID)})
		}
		d["Watched"], d["Mail"], d["Runs"] = out, s.Cfg.Mail.Host != "", s.Cfg.Components.CI
		return p.Settings("user", "settings/notifications", "Notifications", d)
	case "emails":
		var err error
		if d["L"], err = s.Emails(p.Ctx, u.ID); err != nil {
			return err
		}
		d["Noreply"], d["Mail"] = s.Noreply(u), s.Cfg.Mail.Host != ""
		return p.Settings("user", "settings/emails", "Emails", d)
	case "security":
		l, err := s.Passkeys(p.Ctx, u.ID)
		if err != nil {
			return err
		}
		d["Passkeys"], d["Known"] = l, s.PasskeyList(u, l)
		d["HasPassword"] = u.Password != ""
		if u.TOTP == "" {
			secret := core.NewTOTP()
			d["Secret"], d["Spaced"], d["Sig"] = secret, strings.Join(fours(secret), " "), s.Sign("totp", itoa(u.ID)+secret, time.Hour)
			d["QR"] = QR(s.TOTPURL(u, secret))
		}
		if c := s.Take(p.Ctx, "recovery-show:"+itoa(u.ID)); c != "" {
			if t, err := s.Unseal(c); err == nil {
				d["Codes"] = strings.Fields(t)
			}
		}
		ids, _ := db.Many[core.Identity](p.Ctx, s.DB, "WHERE t.user_id=?", u.ID)
		var with []M
		if s.Cfg.Components.OIDCLogin {
			for _, o := range s.Cfg.OIDC {
				i := slices.IndexFunc(ids, func(x *core.Identity) bool { return x.Provider == o.ID })
				m := M{"ID": o.ID, "Name": o.Name}
				if i >= 0 {
					m["Link"] = ids[i].ID
				}
				with = append(with, m)
			}
		}
		d["Outside"] = with
		return p.Settings("user", "settings/security", "Password and authentication", d)
	case "keys":
		l, err := s.SSHKeys(p.Ctx, u.ID, "")
		if err != nil {
			return err
		}
		d["SSH"] = l
		d["GPG"], _ = db.Many[core.GPGKey](p.Ctx, s.DB, "WHERE t.user_id=? ORDER BY t.id", u.ID)
		return p.Settings("user", "settings/keys", "SSH and GPG keys", d)
	case "sessions":
		l, err := db.Many[core.Session](p.Ctx, s.DB, "WHERE t.user_id=? AND t.expires_at>? ORDER BY t.seen_at DESC", u.ID, db.Now())
		if err != nil {
			return err
		}
		var out []M
		for _, x := range l {
			out = append(out, M{"S": x, "Name": agentName(x.Agent), "This": core.From(p.Ctx).Session.ID == x.ID})
		}
		d["L"] = out
		return p.Settings("user", "settings/sessions", "Sessions", d)
	case "organizations":
		l, err := db.Many[core.OrgMember](p.Ctx, s.DB, "WHERE t.user_id=? ORDER BY t.id", u.ID)
		if err != nil {
			return err
		}
		var out []M
		for _, m := range l {
			out = append(out, M{"M": m, "O": p.U(m.OrgID)})
		}
		d["L"] = out
		return p.Settings("user", "settings/orgs", "Organizations", d)
	case "blocked":
		d["L"], _ = db.Many[core.User](p.Ctx, s.DB, "WHERE t.id IN (SELECT target_id FROM blocks WHERE user_id=?) ORDER BY t.lower_login", u.ID)
		return p.Settings("user", "settings/blocked", "Blocked users", d)
	case "replies":
		d["L"] = p.replies()
		return p.Settings("user", "settings/replies", "Saved replies", d)
	case "tokens":
		l, err := db.Many[core.Token](p.Ctx, s.DB, "WHERE t.user_id=? AND t.kind IN ('personal','fine') ORDER BY t.id DESC", u.ID)
		if err != nil {
			return err
		}
		d["L"] = l
		if t := s.Take(p.Ctx, "token-show:"+itoa(u.ID)); t != "" {
			d["New"], _ = s.Unseal(t)
		}
		return p.Settings("user", "settings/tokens", "Access tokens", d)
	case "applications":
		gs, err := db.Many[core.Grant](p.Ctx, s.DB, "WHERE t.user_id=? ORDER BY t.updated_at DESC", u.ID)
		if err != nil {
			return err
		}
		var out []M
		for _, g := range gs {
			if x, err := db.ByID[core.App](p.Ctx, s.DB, g.AppID); err == nil {
				out = append(out, M{"G": g, "A": x, "By": p.U(x.OwnerID), "Scopes": scopeWords(g.Scopes.V)})
			}
		}
		d["Grants"] = out
		d["Installed"] = w.installed(p, u)
		return p.Settings("user", "settings/applications", "Authorized apps", d)
	case "apps":
		return w.appList(p, u, "user")
	}
	return core.ErrNotFound
}

func agentName(s string) string {
	b, o := "A browser", ""
	for _, x := range [][2]string{{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}, {"curl/", "curl"}} {
		if strings.Contains(s, x[0]) {
			b = x[1]
			break
		}
	}
	for _, x := range [][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"}, {"Mac OS", "macOS"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}} {
		if strings.Contains(s, x[0]) {
			o = " on " + x[1]
			break
		}
	}
	return b + o
}

// fours cuts a long code into pieces that are easy to type in.
func fours(s string) []string {
	var l []string
	for len(s) > 4 {
		l, s = append(l, s[:4]), s[4:]
	}
	return append(l, s)
}

// sure checks the password that a form asks for each time. People without one
// confirm in another way that it's them.
func (p *Page) sure() error {
	if p.User.Password == "" {
		return p.S.Sure(p.Ctx)
	}
	return p.S.ConfirmPassword(p.Ctx, p.R.FormValue("password"))
}

func (w *Web) userSettingsSave(p *Page) error {
	u, s := p.User, w.S
	id := p.FN("id")
	switch p.V("part") {
	case "profile":
		u.Name, u.Bio, u.Pronouns, u.Company, u.Location, u.Website, u.EmailPublic = p.F("name"), p.F("bio"), p.F("pronouns"), p.F("company"), p.F("location"), p.F("website"), p.On("email_public")
		var err error
		if u.Website, err = webAddress(u.Website); err != nil {
			return err
		}
		u.Prefs.V.Social = nil
		for _, x := range p.Fs("social") {
			if x, err = webAddress(x); err != nil {
				return err
			}
			if x != "" {
				u.Prefs.V.Social = append(u.Prefs.V.Social, x)
			}
		}
		u.Prefs.V.Pinned = nil
		for _, x := range p.Fs("pin") {
			if len(u.Prefs.V.Pinned) < 6 {
				u.Prefs.V.Pinned = append(u.Prefs.V.Pinned, whole(x))
			}
		}
		if err := s.SaveUser(p.Ctx, u, "name", "bio", "pronouns", "company", "location", "website", "email_public", "prefs"); err != nil {
			return err
		}
	case "avatar":
		if err := w.setAvatar(p, u); err != nil {
			return err
		}
	case "rename":
		if err := s.RenameUser(p.Ctx, u, p.F("login")); err != nil {
			return err
		}
	case "delete":
		if !strings.EqualFold(p.F("confirm"), u.Login) {
			return core.Bad(422, "Type %s to confirm.", u.Login)
		}
		if err := p.sure(); err != nil {
			return err
		}
		if err := s.DeleteUser(p.Ctx, u); err != nil {
			return err
		}
		return p.Go("/", "Your account is deleted.")
	case "appearance":
		u.Prefs.V.Theme, u.Prefs.V.TabSize, u.Prefs.V.DiffSplit = p.F("theme"), int(p.FN("tab")), p.F("diff") == "split"
		if err := s.SaveUser(p.Ctx, u, "prefs"); err != nil {
			return err
		}
	case "notifications":
		mail := s.Cfg.Mail.Host != "" // else those boxes can't be ticked
		if mail {
			u.Prefs.V.NoMail, u.Prefs.V.MailOwn = !p.On("mail"), p.On("own")
		}
		if s.Cfg.Components.CI {
			u.Prefs.V.RunsNoInbox, u.Prefs.V.RunsAll = !p.On("runs"), !p.On("runs-failed")
			if mail {
				u.Prefs.V.RunsNoMail = !p.On("runs-mail")
			}
		}
		if err := s.SaveUser(p.Ctx, u, "prefs"); err != nil {
			return err
		}
	case "emails":
		mail := p.F("email")
		var err error
		switch p.F("do") {
		case "add":
			if _, err = s.AddEmail(p.Ctx, u, mail); err == nil && s.Cfg.Mail.Host != "" {
				return p.Back("A mail to confirm the address is on its way to " + mail + ".")
			}
		case "main":
			err = s.SetMainEmail(p.Ctx, u, mail)
		case "again":
			if mail == "" {
				mail = u.Email
			}
			if err = s.VerifyAgain(p.Ctx, u, mail); err == nil {
				return p.Back("A new mail is on its way to " + mail + ". The link in an older one no longer works.")
			}
		case "remove":
			err = s.RemoveEmail(p.Ctx, u, mail)
		case "private":
			u.Prefs.V.KeepEmailPrivate = p.On("on")
			err = s.SaveUser(p.Ctx, u, "prefs")
		}
		if err != nil {
			return err
		}
	case "password":
		if err := p.sure(); err != nil {
			return err
		}
		if err := s.SetPassword(p.Ctx, u, p.R.FormValue("new"), core.From(p.Ctx).Session.ID); err != nil {
			return err
		}
		return p.Back("Your password is changed. Other browsers were signed out.")
	case "two-factor":
		show := func(l []string) error {
			return s.Set(p.Ctx, "recovery-show:"+itoa(u.ID), s.Seal(strings.Join(l, " ")), 10*time.Minute)
		}
		switch p.F("do") {
		case "on":
			if !s.CheckSign("totp", itoa(u.ID)+p.F("secret"), p.F("sig")) {
				return core.Bad(422, "That took too long. Load the page again.")
			}
			l, err := s.EnableTOTP(p.Ctx, u, p.F("secret"), p.F("code"))
			if err != nil {
				return err
			}
			if err := show(l); err != nil {
				return err
			}
			return p.Back("Two-factor authentication is on.")
		case "codes":
			l, err := s.NewRecoveryCodes(p.Ctx, u)
			if err != nil {
				return err
			}
			if err := show(l); err != nil {
				return err
			}
			return p.Back("You have new recovery codes. The old ones don't work any more.")
		case "off":
			if err := p.sure(); err != nil {
				return err
			}
			if err := s.DisableTOTP(p.Ctx, u); err != nil {
				return err
			}
			return p.Back("Two-factor authentication is off.")
		}
	case "passkeys":
		if p.F("do") == "rename" {
			if err := s.RenamePasskey(p.Ctx, u, id, p.F("name")); err != nil {
				return err
			}
			break
		}
		if err := s.RemovePasskey(p.Ctx, u, id); err != nil {
			return err
		}
		return p.Back("Removed.")
	case "outside":
		if u.Password == "" {
			return core.Bad(422, "Set a password first, or you couldn't get in any more.")
		}
		if _, err := s.DB.Exec(p.Ctx, "DELETE FROM identities WHERE id=? AND user_id=?", id, u.ID); err != nil {
			return err
		}
		return p.Back("Unlinked.")
	case "sessions":
		q, a := "DELETE FROM sessions WHERE user_id=? AND id=?", []any{u.ID, id}
		if p.F("do") == "others" {
			q, a = "DELETE FROM sessions WHERE user_id=? AND id<>?", []any{u.ID, core.From(p.Ctx).Session.ID}
		}
		if _, err := s.DB.Exec(p.Ctx, q, a...); err != nil {
			return err
		}
		return p.Back("Signed out.")
	case "keys":
		switch p.F("do") {
		case "remove":
			k, err := db.ByID[core.SSHKey](p.Ctx, s.DB, id)
			if err != nil || k.UserID != u.ID {
				return core.ErrNotFound
			}
			if err := s.DeleteSSHKey(p.Ctx, k); err != nil {
				return err
			}
		case "remove-gpg":
			if _, err := s.DB.Exec(p.Ctx, "DELETE FROM gpg_keys WHERE id=? AND user_id=?", id, u.ID); err != nil {
				return err
			}
			return p.Back("Removed.")
		case "vigilant":
			u.Prefs.V.VigilantMode = p.On("on")
			if err := s.SaveUser(p.Ctx, u, "prefs"); err != nil {
				return err
			}
		case "gpg":
			k, err := s.AddGPGKey(p.Ctx, u, p.F("title"), p.Text("key"))
			if err != nil {
				return gpgKeyError(p, k, err)
			}
			return p.Back("The key " + k.KeyID + " was added.")
		default:
			uses := []string{"auth", "signing"}
			if x := p.F("use"); x == "auth" || x == "signing" {
				uses = []string{x}
			}
			added := 0
			err := s.DB.Tx(p.Ctx, func(ctx context.Context) error {
				var had error
				for _, x := range uses {
					err := s.AddSSHKey(ctx, &core.SSHKey{UserID: u.ID, Use: x, Title: p.F("title"), PublicKey: p.F("key")})
					var t *core.KeyTaken
					switch {
					case errors.As(err, &t) && t.Own != nil:
						had = err // the other use may still be missing
					case err != nil:
						return err
					default:
						added++
					}
				}
				if added == 0 {
					return had
				}
				return nil
			})
			if err != nil {
				return sshKeyError(p, err)
			}
			return p.Back("The key was added.")
		}
	case "blocked":
		x, err := s.UserByLogin(p.Ctx, p.Login("login"))
		if err != nil {
			return core.Bad(404, "There is no user %s.", p.F("login"))
		}
		on := p.F("on") != "0"
		if err := s.Block(p.Ctx, u.ID, x.ID, on); err != nil {
			return err
		}
		return p.Back(blockedWords(x, on))
	case "replies":
		if p.F("do") == "delete" {
			_, err := s.DB.Exec(p.Ctx, "DELETE FROM replies WHERE id=? AND user_id=?", id, u.ID)
			if err != nil {
				return err
			}
			break
		}
		x := &core.Reply{ID: id, UserID: u.ID, Title: p.F("title"), Body: p.Text("body")}
		if x.Title == "" || x.Body == "" {
			return core.Bad(422, "A reply needs a name and a text.")
		}
		if id == 0 {
			if err := db.Insert(p.Ctx, s.DB, x); err != nil {
				return err
			}
		} else if _, err := s.DB.Exec(p.Ctx, "UPDATE replies SET title=?, body=? WHERE id=? AND user_id=?", x.Title, x.Body, id, u.ID); err != nil {
			return err
		}
	case "tokens":
		n, err := s.DB.Exec(p.Ctx, "DELETE FROM tokens WHERE id=? AND user_id=? AND kind IN ('personal','fine')", id, u.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			s.Audit(p.Ctx, 0, 0, "token.delete", map[string]any{"id": id})
		}
		return p.Back("Deleted the token. Whatever used it has no access any more.")
	case "applications":
		if g := p.FN("grant"); g != 0 {
			x, err := db.ByID[core.Grant](p.Ctx, s.DB, g)
			if err != nil || x.UserID != u.ID {
				return core.ErrNotFound
			}
			s.DB.Exec(p.Ctx, "DELETE FROM tokens WHERE user_id=? AND app_id=?", u.ID, x.AppID)
			if _, err := s.DB.Exec(p.Ctx, "DELETE FROM grants WHERE id=?", g); err != nil {
				return err
			}
			return p.Back("Its access was revoked.")
		}
	default:
		return core.ErrNotFound
	}
	return p.Back()
}

// webAddress completes an address of a website that somebody typed.
func webAddress(s string) (string, error) {
	if s = strings.TrimSpace(s); s == "" {
		return "", nil
	}
	x := s
	if !strings.Contains(x, "://") {
		x = "https://" + x
	}
	u, err := url.Parse(x)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || strings.ContainsAny(u.Host, " <>\"'") || !strings.Contains(u.Hostname(), ".") && !strings.Contains(u.Hostname(), ":") && u.Hostname() != "localhost" || len(x) > 1000 {
		return "", core.Bad(422, "%q isn't the address of a website.", s)
	}
	return x, nil
}

func blockedWords(u *core.User, on bool) string {
	if on {
		return "Blocked " + u.Login + "."
	}
	return u.Login + " isn't blocked any more."
}

// sshKeyError says what can be done about a key that is known here already. It
// doesn't say who has it when that is somebody else.
func sshKeyError(p *Page, err error) error {
	var t *core.KeyTaken
	switch {
	case !errors.As(err, &t):
		return err
	case t.Own != nil && t.Own.UserID == p.User.ID && t.Own.Use == "signing":
		return core.Bad(422, "You have this key already: it is called %s and signs commits.", t.Own.Title)
	case t.Own != nil && t.Own.UserID == p.User.ID:
		return core.Bad(422, "You have this key already: it is called %s and signs you in.", t.Own.Title)
	case t.By != nil:
		return core.Bad(422, "This key belongs to %s already. A key can get in as one thing only, so make another one, or have it removed there first.", t.By.Login)
	case t.Repo != nil:
		return core.Bad(422, "This key is a deploy key of %s. A key can get in as one thing only, so make another one, or remove it there first.", t.Repo.Full())
	}
	return core.Bad(422, "This key is in use on this server already, but not by you. A key can get in as one thing only, so make another one with ssh-keygen. If this one is yours, ask an administrator to look for %s.", keyPrint(p.F("key")))
}

func keyPrint(line string) string {
	k, _, err := core.ParseSSHKey(line)
	if err != nil {
		return "it"
	}
	return ssh.FingerprintSHA256(k)
}

func gpgKeyError(p *Page, k *core.GPGKey, err error) error {
	if k == nil || core.StatusOf(err) != 422 {
		return err
	}
	if p.S.DB.Has(p.Ctx, "SELECT 1 FROM gpg_keys WHERE key_id=? AND user_id=?", k.KeyID, p.User.ID) {
		return core.Bad(422, "You have the key %s already.", k.KeyID)
	}
	return core.Bad(422, "The key %s is in use on this server already, but not by you. If it is yours, ask an administrator.", k.KeyID)
}

// setAvatar stores a square picture, or removes it.
func (w *Web) setAvatar(p *Page, u *core.User) error {
	if p.F("do") == "remove" {
		u.Avatar = ""
		return w.S.SaveUser(p.Ctx, u, "avatar")
	}
	f, _, err := p.R.FormFile("file")
	if err != nil {
		return core.Bad(422, "Pick a picture first.")
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width > 8000 || cfg.Height > 8000 {
		return core.Bad(422, "That isn't a PNG, JPEG or GIF picture, or it is far too big.")
	}
	f.Seek(0, 0)
	src, _, err := image.Decode(f)
	if err != nil {
		return core.Bad(422, "The picture couldn't be read.")
	}
	var b bytes.Buffer
	if err := png.Encode(&b, square(src, 460)); err != nil {
		return err
	}
	key, _, _, err := w.S.PutBlob(p.Ctx, "avatars", &b, 8<<20)
	if err != nil {
		return err
	}
	u.Avatar = key
	return w.S.SaveUser(p.Ctx, u, "avatar")
}

// square cuts the middle out of a picture and scales it by averaging.
func square(src image.Image, size int) image.Image {
	b := src.Bounds()
	n := min(b.Dx(), b.Dy())
	x0, y0 := b.Min.X+(b.Dx()-n)/2, b.Min.Y+(b.Dy()-n)/2
	size = min(size, n)
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			ax, bx := x*n/size, max(x*n/size+1, (x+1)*n/size)
			ay, by := y*n/size, max(y*n/size+1, (y+1)*n/size)
			var r, g, bl, a, c uint64
			for j := ay; j < by; j++ {
				for i := ax; i < bx; i++ {
					p, q, s, t := src.At(x0+i, y0+j).RGBA()
					r, g, bl, a, c = r+uint64(p), g+uint64(q), bl+uint64(s), a+uint64(t), c+1
				}
			}
			o := out.Pix[y*out.Stride+x*4:]
			if a > 0 {
				o[0], o[1], o[2] = uint8(r*255/a), uint8(g*255/a), uint8(bl*255/a)
			}
			o[3] = uint8(a / c >> 8)
		}
	}
	return out
}

func (w *Web) passkeyNew(p *Page) error {
	o, id, err := w.S.NewPasskey(p.Ctx, p.User)
	if err != nil {
		return err
	}
	return p.JSON(200, M{"id": id, "options": o})
}

func (w *Web) passkeyAdd(p *Page) error {
	name := agentName(p.R.UserAgent())
	if err := w.S.AddPasskey(p.Ctx, p.User, p.Q("id"), name, p.R); err != nil {
		return err
	}
	return p.Go("/settings/security", "The passkey is ready. It is called "+name+"; you can give it another name.")
}

// finePerms are the permissions of narrow tokens and installable apps.
var finePerms = [][3]string{{"metadata", "Basics", "See the repository"}, {"contents", "Contents", "Files, commits, branches and releases"}, {"issues", "Issues", "Issues, their comments, labels and milestones"}, {"pull_requests", "Pull requests", "Pull requests, reviews and merging"}, {"discussions", "Discussions", "Discussions and their comments"},
	{"actions", "Workflows", "Runs, logs and artifacts"}, {"workflows", "Workflow files", "Change the files that define workflows"}, {"checks", "Checks", "Results of checks"}, {"statuses", "Statuses", "Commit statuses"}, {"deployments", "Deployments", "Deployments and their statuses"}, {"environments", "Environments", "Environments and their rules"},
	{"secrets", "Secrets", "Names of secrets, and setting them"}, {"variables", "Variables", "Variables of workflows"}, {"pages", "Pages", "Published sites"}, {"packages", "Packages", "Published packages"}, {"repository_hooks", "Webhooks", "Webhooks of repositories"}, {"administration", "Administration", "Settings, collaborators and deletion"},
	{"security_events", "Code scanning", "Results of code analysis"}, {"secret_scanning_alerts", "Secret scanning", "Alerts for leaked secrets"}, {"vulnerability_alerts", "Vulnerable dependencies", "Alerts for dependencies"}, {"repository_advisories", "Advisories", "Security advisories"},
	{"members", "Members", "Members and teams of organizations"}, {"organization_administration", "Organization settings", "Settings of organizations"}, {"organization_projects", "Projects", "Projects of organizations"}, {"organization_hooks", "Organization webhooks", "Webhooks of organizations"}}

func (w *Web) tokenForm(p *Page) error {
	if err := w.S.NeedAddress(p.Ctx); err != nil {
		return err
	}
	if err := w.S.Sure(p.Ctx); err != nil {
		return err // better now than once the form is filled in
	}
	fine := p.V("kind") == "fine"
	d := M{"U": p.User, "Fine": fine, "Name": p.Q("description"), "Scopes": scopeTree(p.Q("scopes"))}
	if fine {
		d["Perms"], d["Owners"] = finePerms, p.homes()
		o := p.User
		if q := p.Q("owner"); q != "" {
			for _, x := range p.homes() {
				if strings.EqualFold(x.Login, q) {
					o = x
				}
			}
		}
		d["Owner"] = o
		d["Repos"], _, _ = w.S.Repos(p.Ctx, core.RepoFilter{Owner: o.ID, Sort: "name", Asc: true, Per: 500, Page: 1})
	}
	return p.Settings("user", "settings/token-new", "New access token", d)
}

type scopeNode struct {
	Key, Text string
	Kids      []scopeNode
	On        bool
	With      string // what it includes; the script ticks those too
}

// scopeTree puts scopes below the ones that include them.
func scopeTree(on string) []scopeNode {
	has := core.CleanScopes(on)
	for _, x := range slices.Clone(has) {
		has = append(has, core.Included(x)...)
	}
	node := func(k string) scopeNode {
		return scopeNode{Key: k, Text: scopeText[k], On: slices.Contains(has, k), With: strings.Join(core.Included(k), " ")}
	}
	mk := func(k string, kids ...string) scopeNode {
		n := node(k)
		for _, x := range kids {
			n.Kids = append(n.Kids, node(x))
		}
		return n
	}
	return []scopeNode{mk("repo", "repo:status", "repo_deployment", "public_repo", "repo:invite", "security_events"), mk("workflow"), mk("write:packages", "read:packages"), mk("delete:packages"), mk("admin:org", "write:org", "read:org", "manage_runners:org"), mk("admin:public_key", "write:public_key", "read:public_key"),
		mk("admin:repo_hook", "write:repo_hook", "read:repo_hook"), mk("admin:org_hook"), mk("gist"), mk("notifications"), mk("user", "read:user", "user:email", "user:follow"), mk("delete_repo"), mk("write:discussion", "read:discussion"), mk("project", "read:project"), mk("admin:gpg_key", "write:gpg_key", "read:gpg_key"), mk("admin:ssh_signing_key", "write:ssh_signing_key", "read:ssh_signing_key")}
}

func (w *Web) tokenCreate(p *Page) error {
	if err := w.S.NeedAddress(p.Ctx); err != nil {
		return err
	}
	if err := w.S.Sure(p.Ctx); err != nil {
		return err
	}
	t := &core.Token{UserID: p.User.ID, Kind: core.TokenPersonal, Name: p.F("name")}
	if t.Name == "" {
		return core.Invalid("Token", "name", "missing_field", "Give the token a name, so that you know later what it is for.")
	}
	if n := p.FN("days"); n > 0 {
		t.ExpiresAt = db.Now() + n*86400
	}
	if p.V("kind") == "fine" {
		t.Kind = core.TokenFine
		o, err := w.S.UserByLogin(p.Ctx, p.Login("owner"))
		if err != nil || !slices.ContainsFunc(p.homes(), func(x *core.User) bool { return x.ID == o.ID }) {
			return core.ErrNotFound
		}
		t.OwnerID, t.Permissions.V = o.ID, map[string]string{"metadata": "read"}
		for _, x := range finePerms {
			if v := p.F("perm." + x[0]); v == "read" || v == "write" || v == "admin" {
				t.Permissions.V[x[0]] = v
			}
		}
		if p.F("repos") == "some" {
			t.Repos.V = []int64{}
			for _, x := range p.Fs("repo") {
				t.Repos.V = append(t.Repos.V, whole(x))
			}
		}
	} else {
		t.Scopes.V = core.CleanScopes(strings.Join(p.Fs("scope"), ","))
	}
	secret, err := w.S.IssueToken(p.Ctx, t)
	if err != nil {
		return err
	}
	w.S.Audit(p.Ctx, 0, 0, "token.create", map[string]any{"name": t.Name, "kind": t.Kind})
	if err := w.S.Set(p.Ctx, "token-show:"+itoa(p.User.ID), w.S.Seal(secret), 5*time.Minute); err != nil {
		return err
	}
	return p.Go("/settings/tokens")
}

// Apps.

func (w *Web) installed(p *Page, o *core.User) []M {
	l, _ := db.Many[core.Installation](p.Ctx, w.S.DB, "WHERE t.owner_id=? ORDER BY t.id", o.ID)
	var out []M
	for _, x := range l {
		if a, err := db.ByID[core.App](p.Ctx, w.S.DB, x.AppID); err == nil {
			out = append(out, M{"I": x, "A": a, "By": p.U(a.OwnerID), "N": len(w.S.InstallRepos(p.Ctx, x)), "On": o.Login, "Wants": x.Wants(a)})
		}
	}
	return out
}

func (w *Web) appBase(p *Page) (string, *core.User) {
	if p.Org != nil {
		return "/orgs/" + p.Org.Login + "/settings/apps", p.Org
	}
	return "/settings/apps", p.User
}

func (w *Web) appList(p *Page, o *core.User, where string) error {
	l, err := db.Many[core.App](p.Ctx, w.S.DB, "WHERE t.owner_id=? ORDER BY t.id", o.ID)
	if err != nil {
		return err
	}
	b, _ := w.appBase(p)
	return p.Settings(where, "settings/apps", "Apps", M{"L": l, "Base": b})
}

func (w *Web) theApp(p *Page, o *core.User) (*core.App, error) {
	x, err := w.S.AppBySlug(p.Ctx, p.V("slug"))
	if err != nil || x.OwnerID != o.ID {
		return nil, core.ErrNotFound
	}
	return x, nil
}

func (w *Web) appForm(p *Page) error {
	b, o := w.appBase(p)
	where := "user"
	if p.Org != nil {
		where = "org"
	}
	d := M{"Base": b, "Perms": finePerms, "Events": core.HookEvents}
	if p.V("slug") == "new" {
		kind := p.Q("kind")
		if kind != core.AppInstallable {
			kind = core.AppOAuth
		}
		d["X"] = &core.App{Kind: kind}
		return p.Settings(where, "settings/app", "New app", d)
	}
	x, err := w.theApp(p, o)
	if err != nil {
		return err
	}
	d["X"] = x
	if x.HookID != 0 {
		h, _ := db.ByID[core.Hook](p.Ctx, w.S.DB, x.HookID)
		d["Hook"] = h
	}
	if t := w.S.Take(p.Ctx, "app-show:"+itoa(x.ID)); t != "" {
		d["Secret"], _ = w.S.Unseal(t)
	}
	d["Users"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM grants WHERE app_id=?", x.ID)
	d["Installs"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM installations WHERE app_id=?", x.ID)
	return p.Settings(where, "settings/app", x.Name, d)
}

func (w *Web) appSave(p *Page) error {
	b, o := w.appBase(p)
	s := w.S
	x := &core.App{Kind: p.F("kind")}
	fresh := p.V("slug") == "new"
	if !fresh {
		y, err := w.theApp(p, o)
		if err != nil {
			return err
		}
		x = y
	}
	show := func(v string) error { return s.Set(p.Ctx, "app-show:"+itoa(x.ID), s.Seal(v), 5*time.Minute) }
	switch p.F("do") {
	case "secret":
		say := "Created a secret."
		if x.SecretTail != "" {
			say = "Created a new secret. The old one doesn't work any more."
		}
		v, err := s.NewAppSecret(p.Ctx, x)
		if err != nil {
			return err
		}
		if err := show(v); err != nil {
			return err
		}
		return p.Back(say)
	case "key":
		v, err := s.NewAppKey(p.Ctx, x)
		if err != nil {
			return err
		}
		if err := show(v); err != nil {
			return err
		}
		return p.Back("Created a private key.")
	case "drop-key":
		if err := s.DropAppKey(p.Ctx, x, p.F("key")); err != nil {
			return err
		}
		return p.Back("Deleted the key.")
	case "delete":
		if err := s.DeleteApp(p.Ctx, x); err != nil {
			return err
		}
		return p.Go(b, "Deleted "+x.Name+".")
	}
	x.Name, x.Desc, x.Website = p.F("name"), p.F("description"), p.F("website")
	x.Callbacks.V = strings.Fields(p.R.FormValue("callbacks"))
	x.DeviceFlow, x.Public, x.PublicOnly = p.On("device"), p.On("public"), p.On("public_client")
	if x.Kind == core.AppInstallable {
		x.Permissions.V = map[string]string{"metadata": "read"}
		for _, y := range finePerms {
			if v := p.F("perm." + y[0]); v == "read" || v == "write" || v == "admin" {
				x.Permissions.V[y[0]] = v
			}
		}
		x.Events.V = p.Fs("events")
	}
	err := s.DB.Tx(p.Ctx, func(ctx context.Context) error {
		var err error
		if fresh {
			err = s.CreateApp(ctx, o, x)
		} else {
			err = s.SaveApp(ctx, x)
		}
		if err != nil || x.Kind != core.AppInstallable || !p.R.Form.Has("hook_url") {
			return err
		}
		h := &core.Hook{AppID: x.ID}
		if x.HookID != 0 {
			if y, err := db.ByID[core.Hook](ctx, s.DB, x.HookID); err == nil {
				h = y
			}
		}
		u := p.F("hook_url")
		if u == "" {
			if h.ID == 0 {
				return nil
			}
			if err := s.DeleteHook(ctx, h); err != nil {
				return err
			}
			x.HookID = 0
			return s.SaveApp(ctx, x)
		}
		h.URL, h.ContentType, h.Active, h.Events.V = u, "json", true, x.Events.V
		if v := p.F("hook_secret"); v != "" {
			h.Secret = s.Seal(v)
		}
		if err := s.SaveHook(ctx, h); err != nil || x.HookID == h.ID {
			return err
		}
		x.HookID = h.ID
		return s.SaveApp(ctx, x)
	})
	if err != nil {
		return err
	}
	if fresh {
		return p.Go(b+"/"+x.Slug, "Created "+x.Name+".")
	}
	return p.Back("Saved.")
}

// appPage shows an app to people who may want to install it.
func (w *Web) appPage(p *Page) error {
	x, err := w.S.AppBySlug(p.Ctx, p.V("slug"))
	if err != nil {
		return err
	}
	mine := p.User != nil && w.S.NeedOwner(p.Ctx, p.U(x.OwnerID)) == nil
	if x.Kind != core.AppInstallable || !x.Public && !mine {
		return core.ErrNotFound
	}
	d := M{"Title": x.Name, "X": x, "By": p.U(x.OwnerID), "Perms": permWords(x.Permissions.V)}
	if p.User != nil {
		var own []*core.User
		for _, o := range p.homes() {
			if w.S.NeedOwner(p.Ctx, o) == nil {
				own = append(own, o)
			}
		}
		d["Owners"] = own
		has := map[int64]*core.Installation{}
		for _, o := range own {
			if in := w.S.Installed(p.Ctx, x, o); in != nil {
				has[o.ID] = in
			}
		}
		d["Has"] = has
		if q := p.Q("on"); q != "" {
			for _, o := range own {
				if o.Login == q {
					d["On"], d["In"] = o, has[o.ID]
					picked := map[int64]bool{}
					if in := has[o.ID]; in != nil && !in.AllRepos {
						for _, r := range w.S.InstallRepos(p.Ctx, in) {
							picked[r] = true
						}
					}
					d["Picked"], d["Which"] = picked, "all"
					if len(picked) > 0 {
						d["Which"] = "some"
					}
					d["Repos"], _, _ = w.S.Repos(p.Ctx, core.RepoFilter{Owner: o.ID, Sort: "name", Asc: true, Per: 500, Page: 1})
				}
			}
		}
	}
	return p.Render("settings/app-page", d)
}

func permWords(m map[string]string) []M {
	var out []M
	for _, x := range finePerms {
		if v := m[x[0]]; v != "" {
			out = append(out, M{"Name": x[1], "Text": x[2], "Level": map[string]string{"read": "Read", "write": "Read and write", "admin": "Everything"}[v]})
		}
	}
	return out
}

func (w *Web) appInstall(p *Page) error {
	x, err := w.S.AppBySlug(p.Ctx, p.V("slug"))
	if err != nil {
		return err
	}
	o, err := w.S.UserByLogin(p.Ctx, p.Login("owner"))
	if err != nil {
		return err
	}
	var repos []int64
	if p.F("repos") == "some" {
		repos = []int64{}
		for _, id := range p.Fs("repo") {
			repos = append(repos, whole(id))
		}
		if len(repos) == 0 {
			return core.Bad(422, "Pick at least one repository, or all of them.")
		}
	}
	say := "%s now works on %s."
	if w.S.Installed(p.Ctx, x, o) != nil {
		say = "Saved what %s may do on %s."
	}
	if _, err := w.S.Install(p.Ctx, x, o, repos); err != nil {
		return err
	}
	to := "/settings/applications"
	if o.IsOrg() {
		to = "/orgs/" + o.Login + "/settings/installations"
	}
	return p.Go(to, fmt.Sprintf(say, x.Name, o.Login))
}

func (w *Web) appRemove(p *Page) error {
	in, err := db.ByID[core.Installation](p.Ctx, w.S.DB, p.N("id"))
	if err != nil {
		return core.ErrNotFound
	}
	if err := w.S.Uninstall(p.Ctx, in); err != nil {
		return err
	}
	return p.Back("The app was uninstalled.")
}
