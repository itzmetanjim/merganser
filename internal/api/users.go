package api

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

// me registers an operation of the signed-in person. A write needs scope (for
// classic tokens) or write access to perm (for fine-grained ones).
func (a *API) me(method, pattern, scope, perm string, h func(c *Ctx, u *core.User) error) {
	a.handle(method, pattern, func(c *Ctx) error {
		if method == "GET" && !strings.Contains(scope, ":") {
			scope := scope
			if scope == "user" {
				scope = ""
			}
			u, err := core.NeedScope(c.Ctx, scope, perm, false)
			if err != nil {
				return err
			}
			return h(c, u)
		}
		u, err := core.NeedScope(c.Ctx, scope, perm, method != "GET")
		if err != nil {
			return err
		}
		return h(c, u)
	})
}

// person registers an operation on an account by its login.
func (a *API) person(pattern string, h func(c *Ctx, u *core.User) error) {
	a.handle("GET", "/users/{username}"+pattern, func(c *Ctx) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil && pattern == "" && c.P["username"] == core.Ghost.Login {
			u, err = core.Ghost, nil // the address in what deleted accounts wrote
		}
		if err != nil {
			return err
		}
		return h(c, u)
	})
}

// people answers with a page of accounts from a query on users as t.
func (c *Ctx) people(q string, args ...any) error {
	page, per := c.Page()
	n, err := c.S.DB.Int(c.Ctx, "SELECT COUNT(*) FROM users t "+q, args...)
	if err != nil {
		return err
	}
	l, err := db.Many[core.User](c.Ctx, c.S.DB, fmt.Sprintf("%s ORDER BY t.lower_login LIMIT %d OFFSET %d", q, per, (page-1)*per), args...)
	if err != nil {
		return err
	}
	return Paged(c, l, int(n), c.r().User)
}

func (a *API) users() {
	a.handle("GET", "/user", func(c *Ctx) error {
		if v := c.Viewer(); v.User == nil && v.Token != nil {
			return core.Forbid("Resource not accessible by integration")
		}
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		v := c.Viewer()
		if v.Token == nil || v.HasScope("read:user") {
			return c.OK(c.r().FullUser(u, true))
		}
		return c.OK(c.r().FullUser(u, false))
	})
	a.me("PATCH", "/user", "user", "profile", func(c *Ctx, u *core.User) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		for k, to := range map[string]*string{"name": &u.Name, "blog": &u.Website, "company": &u.Company, "location": &u.Location, "bio": &u.Bio} {
			if v, ok := m[k]; ok {
				*to, _ = v.(string)
			}
		}
		if s, ok := m["email"].(string); ok && s != "" {
			if err := c.S.SetMainEmail(c.Ctx, u, s); err != nil {
				return err
			}
			u.EmailPublic = true
		}
		if s, ok := m["twitter_username"].(string); ok && s != "" {
			u.Prefs.V.Social = append(slices.DeleteFunc(u.Prefs.V.Social, func(x string) bool { return strings.Contains(x, "://x.com/") }), "https://x.com/"+url.PathEscape(s))
		}
		if err := c.S.SaveUser(c.Ctx, u, "name", "website", "company", "location", "bio", "prefs", "email_public"); err != nil {
			return err
		}
		return c.OK(c.r().FullUser(u, true))
	})
	profile := func(c *Ctx, u *core.User) error {
		if u.IsOrg() {
			m := c.r().FullUser(u, false)
			m["type"] = "Organization"
			return c.OK(m)
		}
		return c.OK(c.r().FullUser(u, c.Viewer().Is(u.ID) && c.Viewer().HasScope("read:user")))
	}
	a.person("", profile)
	a.handle("GET", "/user/{account_id}", func(c *Ctx) error {
		u, err := db.ByID[core.User](c.Ctx, c.S.DB, c.Int("account_id"))
		if err != nil {
			return core.ErrNotFound
		}
		return profile(c, u)
	})
	since := func(pattern, kind string) {
		a.handle("GET", pattern, func(c *Ctx) error {
			_, per := c.Page()
			q := "WHERE t.id>? AND t.host='' AND t.status='active'"
			if kind != "" {
				q += " AND t.kind='" + kind + "'"
			}
			l, err := db.Many[core.User](c.Ctx, c.S.DB, fmt.Sprintf("%s ORDER BY t.id LIMIT %d", q, per), c.qint("since"))
			if err != nil {
				return err
			}
			if len(l) == per {
				v := c.R.URL.Query()
				v.Set("since", strconv.FormatInt(l[per-1].ID, 10))
				c.W.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, c.self(), v.Encode()))
			}
			if kind == core.KindOrg {
				return c.OK(list(l, c.r().Org))
			}
			return c.OK(list(l, c.r().User))
		})
	}
	since("/users", "")
	if a.S.Cfg.Components.Orgs {
		since("/organizations", core.KindOrg)
	}
	a.person("/hovercard", func(c *Ctx, u *core.User) error {
		out := []any{}
		l, _ := c.S.Orgs(c.Ctx, u.ID)
		if len(l) > 0 {
			var n []string
			for _, o := range l {
				n = append(n, o.Login)
			}
			out = append(out, M{"message": "Member of " + strings.Join(n, ", "), "octicon": "organization"})
		}
		return c.OK(M{"contexts": out})
	})

	// Emails.
	email := func(e *core.Email) any {
		var vis any
		if e.Main {
			vis = "private"
		}
		return M{"email": e.Email, "primary": e.Main, "verified": e.Verified, "visibility": vis}
	}
	emails := func(only bool) func(c *Ctx, u *core.User) error {
		return func(c *Ctx, u *core.User) error {
			l, err := c.S.Emails(c.Ctx, u.ID)
			if err != nil {
				return err
			}
			if only {
				l = slices.DeleteFunc(l, func(e *core.Email) bool { return !e.Main || !u.EmailPublic })
			}
			return List(c, l, func(e *core.Email) any {
				m := email(e).(M)
				if e.Main && u.EmailPublic {
					m["visibility"] = "public"
				}
				return m
			})
		}
	}
	a.me("GET", "/user/emails", "user:email", "email_addresses", emails(false))
	a.me("GET", "/user/public_emails", "user:email", "email_addresses", emails(true))
	a.me("POST", "/user/emails", "user", "email_addresses", func(c *Ctx, u *core.User) error {
		b, err := c.anyBody()
		if err != nil {
			return err
		}
		out := []any{}
		for _, s := range names(b, "emails") {
			e, err := c.S.AddEmail(c.Ctx, u, s)
			if err != nil {
				return err
			}
			out = append(out, email(e))
		}
		return c.JSON(201, out)
	})
	a.me("DELETE", "/user/emails", "user", "email_addresses", func(c *Ctx, u *core.User) error {
		b, err := c.anyBody()
		if err != nil {
			return err
		}
		for _, s := range names(b, "emails") {
			if err := c.S.RemoveEmail(c.Ctx, u, s); err != nil {
				return err
			}
		}
		return c.None()
	})
	a.me("PATCH", "/user/email/visibility", "user", "email_addresses", func(c *Ctx, u *core.User) error {
		var b struct{ Visibility string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Visibility != "public" && b.Visibility != "private" {
			return core.Invalid("User", "visibility", "invalid", "visibility must be public or private")
		}
		u.EmailPublic = b.Visibility == "public"
		if err := c.S.SaveUser(c.Ctx, u, "email_public"); err != nil {
			return err
		}
		return emails(true)(c, u)
	})

	// Keys.
	sshKey := func(k *core.SSHKey) any {
		m := M{"id": k.ID, "key": k.PublicKey, "title": k.Title, "created_at": core.ISO(k.CreatedAt), "fingerprint": k.Fingerprint, "key_type": k.KeyType}
		if k.Use == "auth" {
			m["url"], m["verified"], m["read_only"], m["last_used"] = a.S.Cfg.Instance.URL+"/api/v3/user/keys/"+strconv.FormatInt(k.ID, 10), true, false, core.ISO(k.UsedAt)
		}
		return m
	}
	for path, k := range map[string][3]string{"keys": {"auth", "public_key", "git_ssh_keys"}, "ssh_signing_keys": {"signing", "ssh_signing_key", "git_signing_ssh_public_keys"}} {
		use, scope, perm := k[0], k[1], k[2]
		get := func(c *Ctx, u *core.User) error {
			l, err := c.S.SSHKeys(c.Ctx, u.ID, use)
			if err != nil {
				return err
			}
			return List(c, l, sshKey)
		}
		a.me("GET", "/user/"+path, "read:"+scope, perm, get)
		a.person("/"+path, func(c *Ctx, u *core.User) error {
			l, err := c.S.SSHKeys(c.Ctx, u.ID, use)
			if err != nil {
				return err
			}
			return List(c, l, func(k *core.SSHKey) any {
				m := M{"id": k.ID, "key": k.PublicKey, "created_at": core.ISO(k.CreatedAt), "last_used": nil}
				if use == "signing" {
					delete(m, "last_used")
					m["title"] = k.Title
				}
				return m
			})
		})
		a.me("POST", "/user/"+path, "write:"+scope, perm, func(c *Ctx, u *core.User) error {
			var b struct{ Title, Key string }
			if err := c.Decode(&b); err != nil {
				return err
			}
			k := &core.SSHKey{UserID: u.ID, Use: use, Title: b.Title, PublicKey: b.Key}
			if err := c.S.AddSSHKey(c.Ctx, k); err != nil {
				return err
			}
			c.W.Header().Set("Location", c.self()+"/"+strconv.FormatInt(k.ID, 10))
			return c.JSON(201, sshKey(k))
		})
		id := map[string]string{"auth": "key_id", "signing": "ssh_signing_key_id"}[use]
		one := func(h func(c *Ctx, k *core.SSHKey) error) func(c *Ctx, u *core.User) error {
			return func(c *Ctx, u *core.User) error {
				k, err := db.ByID[core.SSHKey](c.Ctx, c.S.DB, c.Int(id))
				if err != nil || k.UserID != u.ID || k.Use != use {
					return core.ErrNotFound
				}
				return h(c, k)
			}
		}
		a.me("GET", "/user/"+path+"/{"+id+"}", "read:"+scope, perm, one(func(c *Ctx, k *core.SSHKey) error { return c.OK(sshKey(k)) }))
		a.me("DELETE", "/user/"+path+"/{"+id+"}", "admin:"+scope, perm, one(func(c *Ctx, k *core.SSHKey) error {
			if err := c.S.DeleteSSHKey(c.Ctx, k); err != nil {
				return err
			}
			return c.None()
		}))
	}
	gpg := func(k *core.GPGKey) any {
		subs := []any{}
		for n, s := range k.Subkeys.V {
			subs = append(subs, M{"id": k.ID<<8 | int64(n+1), "primary_key_id": k.ID, "key_id": s, "public_key": "", "emails": []any{}, "can_sign": true, "can_encrypt_comms": false, "can_encrypt_storage": false, "can_certify": false, "created_at": core.ISO(k.CreatedAt), "expires_at": nil, "raw_key": nil, "revoked": false, "subkeys": []any{}})
		}
		mails := []any{}
		for _, e := range k.Emails.V {
			u := a.S.UserByEmail(noCtx, e)
			mails = append(mails, M{"email": e, "verified": u != nil && u.ID == k.UserID})
		}
		var exp any
		if k.ExpiresAt > 0 {
			exp = core.ISO(k.ExpiresAt)
		}
		return M{"id": k.ID, "name": null(k.Name), "primary_key_id": nil, "key_id": k.KeyID, "public_key": k.Armored, "emails": mails, "subkeys": subs, "can_sign": true, "can_encrypt_comms": false, "can_encrypt_storage": false, "can_certify": true, "created_at": core.ISO(k.CreatedAt), "expires_at": exp, "revoked": false, "raw_key": k.Armored}
	}
	gpgs := func(c *Ctx, u *core.User) error {
		l, err := db.Many[core.GPGKey](c.Ctx, c.S.DB, "WHERE t.user_id=? ORDER BY t.id", u.ID)
		if err != nil {
			return err
		}
		return List(c, l, gpg)
	}
	a.me("GET", "/user/gpg_keys", "read:gpg_key", "gpg_keys", gpgs)
	a.person("/gpg_keys", gpgs)
	a.me("POST", "/user/gpg_keys", "write:gpg_key", "gpg_keys", func(c *Ctx, u *core.User) error {
		var b struct {
			Name string
			Key  string `json:"armored_public_key"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		k, err := c.S.AddGPGKey(c.Ctx, u, b.Name, b.Key)
		if err != nil {
			return err
		}
		return c.JSON(201, gpg(k))
	})
	oneGPG := func(h func(c *Ctx, k *core.GPGKey) error) func(c *Ctx, u *core.User) error {
		return func(c *Ctx, u *core.User) error {
			k, err := db.ByID[core.GPGKey](c.Ctx, c.S.DB, c.Int("gpg_key_id"))
			if err != nil || k.UserID != u.ID {
				return core.ErrNotFound
			}
			return h(c, k)
		}
	}
	a.me("GET", "/user/gpg_keys/{gpg_key_id}", "read:gpg_key", "gpg_keys", oneGPG(func(c *Ctx, k *core.GPGKey) error { return c.OK(gpg(k)) }))
	a.me("DELETE", "/user/gpg_keys/{gpg_key_id}", "admin:gpg_key", "gpg_keys", oneGPG(func(c *Ctx, k *core.GPGKey) error {
		c.S.DB.Exec(c.Ctx, "DELETE FROM gpg_keys WHERE id=?", k.ID)
		c.S.Audit(c.Ctx, 0, 0, "gpg_key.delete", M{"key_id": k.KeyID})
		return c.None()
	}))

	// Links on the profile.
	social := func(u *core.User) []any {
		return list(u.Prefs.V.Social, func(s string) any {
			p := "generic"
			for k, v := range map[string]string{"x.com": "twitter", "twitter.com": "twitter", "linkedin.com": "linkedin", "youtube.com": "youtube", "facebook.com": "facebook", "instagram.com": "instagram", "bsky.app": "bluesky", "reddit.com": "reddit", "twitch.tv": "twitch", "npmjs.com": "npm"} {
				if v2, err := url.Parse(s); err == nil && strings.TrimPrefix(v2.Hostname(), "www.") == k {
					p = v
				}
			}
			if strings.Contains(s, "/@") && p == "generic" {
				p = "mastodon"
			}
			return M{"provider": p, "url": s}
		})
	}
	a.me("GET", "/user/social_accounts", "user", "profile", func(c *Ctx, u *core.User) error { return c.OK(social(u)) })
	a.person("/social_accounts", func(c *Ctx, u *core.User) error { return c.OK(social(u)) })
	for _, m := range []string{"POST", "DELETE"} {
		a.me(m, "/user/social_accounts", "user", "profile", func(c *Ctx, u *core.User) error {
			var b struct {
				URLs []string `json:"account_urls"`
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			for _, s := range b.URLs {
				if v, err := url.Parse(s); err != nil || v.Host == "" || v.Scheme != "https" && v.Scheme != "http" {
					return core.Invalid("SocialAccount", "url", "invalid", "%s isn't a web address.", s)
				}
				u.Prefs.V.Social = slices.DeleteFunc(u.Prefs.V.Social, func(x string) bool { return x == s })
				if m == "POST" {
					u.Prefs.V.Social = append(u.Prefs.V.Social, s)
				}
			}
			if len(u.Prefs.V.Social) > 8 {
				return core.Invalid("SocialAccount", "url", "custom", "A profile can have eight links.")
			}
			if err := c.S.SaveUser(c.Ctx, u, "prefs"); err != nil {
				return err
			}
			if m == "DELETE" {
				return c.None()
			}
			return c.JSON(201, social(u))
		})
	}

	// Followers.
	if a.S.Cfg.Components.Social {
		followers := func(c *Ctx, u *core.User) error {
			return c.people("WHERE t.id IN (SELECT user_id FROM follows WHERE target_id=?)", u.ID)
		}
		following := func(c *Ctx, u *core.User) error {
			return c.people("WHERE t.id IN (SELECT target_id FROM follows WHERE user_id=?)", u.ID)
		}
		a.me("GET", "/user/followers", "user", "followers", followers)
		a.me("GET", "/user/following", "user", "followers", following)
		a.person("/followers", followers)
		a.person("/following", following)
		a.person("/following/{target_user}", func(c *Ctx, u *core.User) error {
			t, err := c.S.UserByLogin(c.Ctx, c.P["target_user"])
			if err != nil || !c.S.DB.Has(c.Ctx, "SELECT 1 FROM follows WHERE user_id=? AND target_id=?", u.ID, t.ID) {
				return core.ErrNotFound
			}
			return c.None()
		})
		a.me("GET", "/user/following/{username}", "user", "followers", func(c *Ctx, u *core.User) error {
			t, err := c.S.UserByLogin(c.Ctx, c.P["username"])
			if err != nil || !c.S.DB.Has(c.Ctx, "SELECT 1 FROM follows WHERE user_id=? AND target_id=?", u.ID, t.ID) {
				return core.ErrNotFound
			}
			return c.None()
		})
		for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
			a.me(m, "/user/following/{username}", "user:follow", "followers", func(c *Ctx, u *core.User) error {
				t, err := c.S.UserByLogin(c.Ctx, c.P["username"])
				if err != nil {
					return err
				}
				if err := c.S.Follow(c.Ctx, t, on); err != nil {
					return err
				}
				return c.None()
			})
		}
	}

	// Blocked accounts, of a person or an organisation.
	blocks := func(base string, who func(c *Ctx, write bool) (*core.User, error)) {
		a.handle("GET", base, func(c *Ctx) error {
			o, err := who(c, false)
			if err != nil {
				return err
			}
			return c.people("WHERE t.id IN (SELECT target_id FROM blocks WHERE user_id=?)", o.ID)
		})
		for m, on := range map[string]bool{"GET": false, "PUT": true, "DELETE": false} {
			a.handle(m, base+"/{username}", func(c *Ctx) error {
				o, err := who(c, m != "GET")
				if err != nil {
					return err
				}
				t, err := c.S.UserByLogin(c.Ctx, c.P["username"])
				if err != nil {
					return err
				}
				if m == "GET" {
					if !c.S.Blocked(c.Ctx, o.ID, t.ID) {
						return core.ErrNotFound
					}
					return c.None()
				}
				if on && (t.ID == o.ID || o.IsOrg() && c.S.IsMember(c.Ctx, o.ID, t.ID)) {
					return core.Bad(422, "%s can't be blocked.", t.Login)
				}
				if err := c.S.Block(c.Ctx, o.ID, t.ID, on); err != nil {
					return err
				}
				if o.IsOrg() {
					c.S.Audit(c.Ctx, o.ID, 0, map[bool]string{true: "org.block_user", false: "org.unblock_user"}[on], M{"user": t.Login})
				}
				return c.None()
			})
		}
	}
	blocks("/user/blocks", func(c *Ctx, w bool) (*core.User, error) { return core.NeedScope(c.Ctx, "user", "blocking", w) })
	if a.S.Cfg.Components.Orgs {
		blocks("/orgs/{org}/blocks", func(c *Ctx, w bool) (*core.User, error) {
			o, err := c.S.Org(c.Ctx, c.P["org"])
			if err != nil {
				return nil, err
			}
			return o, c.S.NeedOrg(c.Ctx, o, "admin", w)
		})
	}
	a.interactions()
}

// interactions limits who may comment for a while.
func (a *API) interactions() {
	spans := map[string]int64{"one_day": 86400, "three_days": 3 * 86400, "one_week": 7 * 86400, "one_month": 30 * 86400, "six_months": 182 * 86400}
	a.repo("GET", "/interaction-limits", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		s := r.Settings.V
		if s.Interaction == "" || s.InteractionUntil < db.Now() {
			return c.OK(M{})
		}
		return c.OK(M{"limit": s.Interaction, "origin": "repository", "expires_at": core.ISO(s.InteractionUntil)})
	})
	a.repo("PUT", "/interaction-limits", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct{ Limit, Expiry string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if !slices.Contains([]string{"existing_users", "contributors_only", "collaborators_only"}, b.Limit) {
			return core.Invalid("InteractionLimit", "limit", "invalid", "limit must be existing_users, contributors_only or collaborators_only")
		}
		span := spans[pick(b.Expiry, "one_day")]
		if span == 0 {
			return core.Invalid("InteractionLimit", "expiry", "invalid", "expiry must be one_day, three_days, one_week, one_month or six_months")
		}
		r.Settings.V.Interaction, r.Settings.V.InteractionUntil = b.Limit, db.Now()+span
		if err := c.S.SaveRepo(c.Ctx, r, "settings"); err != nil {
			return err
		}
		return c.OK(M{"limit": b.Limit, "origin": "repository", "expires_at": core.ISO(r.Settings.V.InteractionUntil)})
	})
	a.repo("DELETE", "/interaction-limits", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		r.Settings.V.Interaction, r.Settings.V.InteractionUntil = "", 0
		if err := c.S.SaveRepo(c.Ctx, r, "settings"); err != nil {
			return err
		}
		return c.None()
	})
	// For all repositories of an owner at once, it is set on each of them.
	owner := func(base string, who func(c *Ctx, w bool) (*core.User, error)) {
		each := func(c *Ctx, w bool, f func(r *core.Repo)) (*core.User, error) {
			o, err := who(c, w)
			if err != nil {
				return nil, err
			}
			l, err := db.Many[core.Repo](c.Ctx, c.S.DB, "WHERE t.owner_id=? AND t.visibility='public' ORDER BY t.id", o.ID)
			if err != nil {
				return nil, err
			}
			for _, r := range l {
				f(r)
				if w {
					if err := db.Save(c.Ctx, c.S.DB, r, "settings"); err != nil {
						return nil, err
					}
				}
			}
			return o, nil
		}
		origin := map[bool]string{true: "user", false: "organization"}[base == "/user"]
		a.handle("GET", base+"/interaction-limits", func(c *Ctx) error {
			limit, until, same := "", int64(0), true
			if _, err := each(c, false, func(r *core.Repo) {
				s := r.Settings.V
				if s.InteractionUntil < db.Now() {
					same = false
				}
				limit, until = s.Interaction, s.InteractionUntil
			}); err != nil {
				return err
			}
			if !same || limit == "" {
				return c.OK(M{})
			}
			return c.OK(M{"limit": limit, "origin": origin, "expires_at": core.ISO(until)})
		})
		a.handle("PUT", base+"/interaction-limits", func(c *Ctx) error {
			var b struct{ Limit, Expiry string }
			if err := c.Decode(&b); err != nil {
				return err
			}
			span := spans[pick(b.Expiry, "one_day")]
			if span == 0 || !slices.Contains([]string{"existing_users", "contributors_only", "collaborators_only"}, b.Limit) {
				return core.Invalid("InteractionLimit", "limit", "invalid", "limit or expiry isn't one of the allowed values")
			}
			until := db.Now() + span
			if _, err := each(c, true, func(r *core.Repo) { r.Settings.V.Interaction, r.Settings.V.InteractionUntil = b.Limit, until }); err != nil {
				return err
			}
			return c.OK(M{"limit": b.Limit, "origin": origin, "expires_at": core.ISO(until)})
		})
		a.handle("DELETE", base+"/interaction-limits", func(c *Ctx) error {
			if _, err := each(c, true, func(r *core.Repo) { r.Settings.V.Interaction, r.Settings.V.InteractionUntil = "", 0 }); err != nil {
				return err
			}
			return c.None()
		})
	}
	owner("/user", func(c *Ctx, w bool) (*core.User, error) {
		return core.NeedScope(c.Ctx, "user", "interaction_limits", w)
	})
	if a.S.Cfg.Components.Orgs {
		owner("/orgs/{org}", func(c *Ctx, w bool) (*core.User, error) {
			o, err := c.S.Org(c.Ctx, c.P["org"])
			if err != nil {
				return nil, err
			}
			return o, c.S.NeedOrg(c.Ctx, o, "admin", w)
		})
	}
}

var _ = node.ID
