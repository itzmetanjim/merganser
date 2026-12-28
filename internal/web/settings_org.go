package web

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// orgMenu is the list of settings of an organisation.
func (w *Web) orgMenu(p *Page) []Link {
	c := w.S.Cfg.Components
	l := []Link{{Name: "General", Path: "", Icon: "gear"}, {Name: "Member privileges", Path: "/members", Icon: "users"},
		{Group: "Repositories", Name: "Rules", Path: "/rules", Icon: "law"}, {Group: "Repositories", Name: "Custom properties", Path: "/properties", Icon: "tag"}}
	if c.Issues {
		l = append(l, Link{Group: "Repositories", Name: "Issue types", Path: "/issue-types", Icon: "circle-dot"})
	}
	if c.Webhooks {
		l = append(l, Link{Group: "Integrations", Name: "Webhooks", Path: "/hooks", Icon: "plug"})
	}
	if c.Apps {
		l = append(l, Link{Group: "Integrations", Name: "Installed apps", Path: "/installations", Icon: "plug"}, Link{Group: "Integrations", Name: "Apps of this organization", Path: "/apps", Icon: "bot"})
	}
	l = append(l, Link{Group: "Security", Name: "Blocked users", Path: "/blocked", Icon: "ban"}, Link{Group: "Security", Name: "Audit log", Path: "/log", Icon: "history"})
	l = p.add(l, w.hooks.orgSettings, "")
	for i := range l {
		l[i].Path = "/orgs/" + p.Org.Login + "/settings" + l[i].Path
	}
	return l
}

func (w *Web) orgSettings(p *Page) error {
	o, s := p.Org, w.S
	d := M{"U": o, "Pre": o.Prefs.V, "SBase": "/orgs/" + o.Login + "/settings"}
	switch p.V("part") {
	case "":
		return p.Settings("org", "settings/org", "Settings", d)
	case "members":
		d["Create"], d["Public"] = o.Prefs.V.MembersCreate == nil || *o.Prefs.V.MembersCreate, o.Prefs.V.MembersPublic == nil || *o.Prefs.V.MembersPublic
		ms, _ := s.Members(p.Ctx, o, "", true)
		var weak []*core.User
		for _, m := range ms {
			if !s.SecondStep(p.Ctx, m) {
				weak = append(weak, m)
			}
		}
		d["Weak"] = weak
		return p.Settings("org", "settings/org-members", "Member privileges", d)
	case "rules":
		l, err := db.Many[core.Ruleset](p.Ctx, s.DB, "WHERE t.owner_id=? AND t.repo_id=0 ORDER BY t.id", o.ID)
		if err != nil {
			return err
		}
		d["L"], d["Base"] = l, "/orgs/"+o.Login+"/settings/rules"
		return p.Settings("org", "settings/rules", "Rules", d)
	case "properties":
		d["L"], _ = s.Properties(p.Ctx, o.ID)
		return p.Settings("org", "settings/org-properties", "Custom properties", d)
	case "issue-types":
		d["L"], _ = s.IssueTypes(p.Ctx, o.ID)
		return p.Settings("org", "settings/issue-types", "Issue types", d)
	case "hooks":
		return w.hookList(p, "org", "WHERE t.org_id=? ORDER BY t.id", o.ID)
	case "installations":
		d["Installed"] = w.installed(p, o)
		return p.Settings("org", "settings/installations", "Installed apps", d)
	case "apps":
		return w.appList(p, o, "org")
	case "blocked":
		d["L"], _ = db.Many[core.User](p.Ctx, s.DB, "WHERE t.id IN (SELECT target_id FROM blocks WHERE user_id=?) ORDER BY t.lower_login", o.ID)
		return p.Settings("org", "settings/blocked", "Blocked users", d)
	case "log":
		return w.auditPage(p, "org", "(t.org_id=? OR t.repo_id IN (SELECT id FROM repos WHERE owner_id=?))", o.ID, o.ID)
	}
	return core.ErrNotFound
}

func (w *Web) orgSettingsSave(p *Page) error {
	o, s := p.Org, w.S
	id := p.FN("id")
	switch p.V("part") {
	case "general":
		o.Name, o.Bio, o.Website, o.Location, o.Email, o.EmailPublic = p.F("name"), p.F("bio"), p.F("website"), p.F("location"), p.F("email"), p.F("email") != ""
		var err error
		if o.Website, err = webAddress(o.Website); err != nil {
			return err
		}
		if err := s.SaveUser(p.Ctx, o, "name", "bio", "website", "location", "email", "email_public"); err != nil {
			return err
		}
		s.Audit(p.Ctx, o.ID, 0, "org.update", nil)
	case "avatar":
		if err := w.setAvatar(p, o); err != nil {
			return err
		}
	case "rename":
		if err := s.RenameUser(p.Ctx, o, p.F("login")); err != nil {
			return err
		}
		return p.Go("/orgs/"+o.Login+"/settings", "The old addresses redirect here.")
	case "delete":
		if p.F("confirm") != o.Login {
			return core.Bad(422, "Type %s to confirm.", o.Login)
		}
		if err := s.DeleteOrg(p.Ctx, o); err != nil {
			return err
		}
		return p.Go("/", "Deleted "+o.Login+".")
	case "members":
		v := &o.Prefs.V
		v.DefaultPermission = p.F("default")
		if _, ok := core.ParseLevel(v.DefaultPermission); !ok {
			return core.ErrNotFound
		}
		a, b := p.On("create"), p.On("public")
		v.MembersCreate, v.MembersPublic, v.MembersFork, v.SignoffRequired, v.RequireTwoFactor = &a, &b, p.On("fork"), p.On("signoff"), p.On("two")
		if v.RequireTwoFactor && !s.SecondStep(p.Ctx, p.User) && !p.User.Admin {
			return core.Bad(422, "Turn on two-factor authentication for yourself first, or you would lock yourself out.")
		}
		if err := s.SaveUser(p.Ctx, o, "prefs"); err != nil {
			return err
		}
		s.Audit(p.Ctx, o.ID, 0, "org.update_member_rights", map[string]any{"default": v.DefaultPermission, "create": a, "public": b, "fork": v.MembersFork, "sign_off": v.SignoffRequired, "two_factor": v.RequireTwoFactor})
	case "properties":
		x := &core.Property{OrgID: o.ID, Name: p.F("name")}
		if id != 0 {
			y, err := db.ByID[core.Property](p.Ctx, s.DB, id)
			if err != nil || y.OrgID != o.ID {
				return core.ErrNotFound
			}
			x = y
		} else if s.DB.Has(p.Ctx, "SELECT 1 FROM properties WHERE org_id=? AND name=?", o.ID, x.Name) {
			return core.Bad(422, "There is already a property called %s.", x.Name)
		}
		if p.F("do") == "delete" {
			if err := s.DeleteProperty(p.Ctx, o, x); err != nil {
				return err
			}
			return p.Back()
		}
		x.ValueType, x.Required, x.Default, x.Desc, x.EditedBy = p.F("type"), p.On("required"), p.F("default"), p.F("description"), p.F("who")
		if !x.Required {
			x.Default = ""
		}
		x.Allowed.V = nil
		for _, l := range strings.Split(p.Text("allowed"), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				x.Allowed.V = append(x.Allowed.V, l)
			}
		}
		if err := s.SaveProperty(p.Ctx, o, x); err != nil {
			return err
		}
	case "issue-types":
		x := &core.IssueType{Enabled: true}
		if id != 0 {
			y, err := db.ByID[core.IssueType](p.Ctx, s.DB, id)
			if err != nil || y.OwnerID != o.ID {
				return core.ErrNotFound
			}
			x = y
		}
		if p.F("do") == "delete" {
			if err := s.DeleteIssueType(p.Ctx, o, x); err != nil {
				return err
			}
			return p.Back()
		}
		x.Name, x.Desc, x.Color = p.F("name"), p.F("description"), p.F("color")
		if id != 0 {
			x.Enabled = p.On("on")
		}
		if err := s.SaveIssueType(p.Ctx, o, x); err != nil {
			return err
		}
	case "blocked":
		x, err := s.UserByLogin(p.Ctx, p.Login("login"))
		if err != nil {
			return core.Bad(404, "There is no user %s.", p.F("login"))
		}
		on := p.F("on") != "0"
		if err := s.Block(p.Ctx, o.ID, x.ID, on); err != nil {
			return err
		}
		return p.Back(blockedWords(x, on))
	default:
		return core.ErrNotFound
	}
	return p.Back("Saved.")
}

// The pages of those who run the instance.

func (w *Web) adminMenu(p *Page) []Link {
	l := []Link{{Name: "Overview", Path: "/admin", Icon: "home"}, {Name: "Settings", Path: "/admin/config", Icon: "gear"},
		{Group: "Content", Name: "Users", Path: "/admin/people", Icon: "users"}, {Group: "Content", Name: "Organizations", Path: "/admin/organizations", Icon: "building"}, {Group: "Content", Name: "Repositories", Path: "/admin/repositories", Icon: "book"}, {Group: "Content", Name: "Invitations", Path: "/admin/invitations", Icon: "mail"},
		{Group: "System", Name: "Background jobs", Path: "/admin/work", Icon: "clock"}, {Group: "System", Name: "Webhooks", Path: "/admin/hooks", Icon: "plug"}, {Group: "System", Name: "Audit log", Path: "/admin/log", Icon: "history"}}
	return p.add(l, w.hooks.adminPages, "")
}

func (w *Web) admin(p *Page) error {
	s := w.S
	n := func(q string, a ...any) int64 { x, _ := s.DB.Int(p.Ctx, q, a...); return x }
	d := M{}
	per, off := 50, (p.Num()-1)*50
	like := func(col string) (string, []any) {
		q := strings.ToLower(strings.NewReplacer("%", "", "_", "").Replace(p.Q("q")))
		if q == "" {
			return "", nil
		}
		return " AND " + col + " LIKE ?", []any{"%" + q + "%"}
	}
	switch p.V("part") {
	case "":
		waiting, failed := s.Waiting(p.Ctx)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		d["Figures"] = []M{{"Name": "Users", "N": n("SELECT COUNT(*) FROM users WHERE kind='user' AND host=''"), "Path": "/admin/people"}, {"Name": "Organizations", "N": n("SELECT COUNT(*) FROM users WHERE kind='org' AND host=''"), "Path": "/admin/organizations"}, {"Name": "Repositories", "N": n("SELECT COUNT(*) FROM repos"), "Path": "/admin/repositories"},
			{"Name": "Active this week", "N": n("SELECT COUNT(*) FROM users WHERE kind='user' AND seen_at>?", db.Now()-7*86400), "Path": "/admin/people?sort=seen"}, {"Name": "Background jobs", "N": waiting, "Path": "/admin/work"}}
		d["Pending"] = n("SELECT COUNT(*) FROM users WHERE kind='user' AND status='pending'")
		d["Failed"] = failed
		size := n("SELECT SUM(size) FROM repos")
		base := "SQLite"
		if s.DB.PG {
			base = "PostgreSQL"
		}
		d["Facts"] = [][2]string{{"Version", p.Version()}, {"Uptime", s.Uptime().String()}, {"Address", s.Cfg.Instance.URL}, {"Data", s.Cfg.Instance.Data}, {"Database", base}, {"git", git.Version}, {"Size of the repositories", Bytes(size << 10)}, {"Memory", Bytes(int64(m.Sys))}, {"Go", runtime.Version() + " on " + runtime.GOOS + "/" + runtime.GOARCH}}
		var warn []string
		if s.Cfg.Mail.Host == "" {
			warn = append(warn, "No mail server is set up, so nobody gets mail and lost passwords can only be reset here.")
		}
		warn = append(warn, s.Cfg.Warnings()...)
		if l, _ := db.Vals[string](p.Ctx, s.DB, "SELECT error FROM queue WHERE kind='mail' AND tries>0 ORDER BY id DESC LIMIT 1"); len(l) > 0 && s.Holding() {
			warn = append(warn, "Some mail can't be sent at the moment ("+l[0]+"), so new people may not get the link that confirms their address. You can confirm it for them under People.")
		}
		if strings.HasPrefix(s.Cfg.Instance.URL, "http://") && !strings.Contains(s.Cfg.Instance.URL, "localhost") && !strings.Contains(s.Cfg.Instance.URL, "127.0.0.1") {
			warn = append(warn, "The address starts with http://, so passwords and tokens travel in the open.")
		}
		d["Warn"] = warn
		return p.Settings("admin", "settings/admin", "Overview", d)
	case "people", "organizations":
		kind := core.KindUser
		if p.V("part") == "organizations" {
			kind = core.KindOrg
		}
		c, a := like("(t.lower_login || ' ' || LOWER(t.name) || ' ' || LOWER(t.email))")
		c = "t.kind=? AND t.host=''" + c
		a = append([]any{kind}, a...)
		if x := p.Q("status"); x == "unconfirmed" {
			c += " AND " + core.Unconfirmed
		} else if x != "" {
			c, a = c+" AND t.status=?", append(a, x)
		}
		total := n("SELECT COUNT(*) FROM users t WHERE "+c, a...)
		sort := map[string]string{"seen": "t.seen_at DESC", "new": "t.id DESC"}[p.Q("sort")]
		if sort == "" {
			sort = "t.lower_login"
		}
		l, err := db.Many[core.User](p.Ctx, s.DB, fmt.Sprintf("WHERE %s ORDER BY %s LIMIT %d OFFSET %d", c, sort, per, off), a...)
		if err != nil {
			return err
		}
		d["L"], d["Pager"], d["Kind"], d["Q"] = l, p.pager(per, int(total)), kind, p.Q("q")
		d["Repos"], _ = s.DB.Pairs(p.Ctx, "SELECT owner_id, COUNT(*) FROM repos GROUP BY owner_id")
		var ids []int64
		for _, u := range l {
			ids = append(ids, u.ID)
		}
		d["Unconfirmed"], _ = s.DB.Pairs(p.Ctx, "SELECT t.id, 1 FROM users t WHERE t.id IN (?) AND "+core.Unconfirmed, ids)
		if v := s.Take(p.Ctx, "admin-show:"+itoa(p.User.ID)); v != "" {
			v, _ = s.Unseal(v)
			title, secret, _ := strings.Cut(v, "\n")
			d["Secret"] = M{"Title": title, "Value": secret}
		}
		return p.Settings("admin", "settings/admin-people", map[string]string{core.KindUser: "Users", core.KindOrg: "Organizations"}[kind], d)
	case "repositories":
		c, a := like("t.lower_name")
		c = "1=1" + c
		total := n("SELECT COUNT(*) FROM repos t WHERE "+c, a...)
		sort := map[string]string{"size": "t.size DESC", "new": "t.id DESC", "pushed": "t.pushed_at DESC"}[p.Q("sort")]
		if sort == "" {
			sort = "t.lower_name"
		}
		l, err := db.Many[core.Repo](p.Ctx, s.DB, fmt.Sprintf("WHERE %s ORDER BY %s LIMIT %d OFFSET %d", c, sort, per, off), a...)
		if err != nil {
			return err
		}
		for _, r := range l {
			s.Owner(p.Ctx, r)
		}
		d["L"], d["Pager"], d["Q"] = l, p.pager(per, int(total)), p.Q("q")
		return p.Settings("admin", "settings/admin-repos", "Repositories", d)
	case "invitations":
		l, err := db.Many[core.Invite](p.Ctx, s.DB, "WHERE t.used_by=0 ORDER BY t.id DESC")
		if err != nil {
			return err
		}
		var out []M
		for _, x := range l {
			m := M{"X": x, "By": p.U(x.InviterID), "Link": s.InviteLink(x)}
			if x.OrgID != 0 {
				m["Org"] = p.U(x.OrgID)
			}
			out = append(out, m)
		}
		d["L"] = out
		return p.Settings("admin", "settings/invitations", "Invitations", d)
	case "work":
		l, regular, err := s.WaitingWork(p.Ctx)
		if err != nil {
			return err
		}
		d["L"], d["Regular"], d["Now"] = l, regular, time.Now().Unix()+60
		return p.Settings("admin", "settings/work", "Background jobs", d)
	case "hooks":
		return w.hookList(p, "admin", "WHERE t.repo_id=0 AND t.org_id=0 AND t.app_id=0 ORDER BY t.id")
	case "log":
		return w.auditPage(p, "admin", "1=1")
	case "config":
		m := s.Cfg.Components.Map()
		var names []string
		for k := range m {
			names = append(names, k)
		}
		slices.Sort(names)
		var parts []M
		for _, k := range names {
			parts = append(parts, M{"Key": k, "On": m[k]})
		}
		d["Parts"], d["File"], d["Text"] = parts, s.Cfg.Path(), s.Cfg.Shown()
		return p.Settings("admin", "settings/config", "Settings", d)
	}
	return core.ErrNotFound
}

// adminDelete shows what goes with an account before it is deleted.
func (w *Web) adminDelete(p *Page) error {
	part := p.V("part")
	u, err := w.S.UserByLogin(p.Ctx, p.V("login"))
	if err != nil {
		return err
	}
	if part != map[bool]string{true: "organizations", false: "people"}[u.IsOrg()] {
		return core.ErrNotFound
	}
	d, err := w.farewell(p, u)
	if err != nil {
		return err
	}
	d["Part"], d["Own"] = part, u.ID == p.User.ID
	return p.Settings("admin", "settings/farewell", "Delete "+u.Login, d)
}

// farewell is what the pages for deleting an account show.
func (w *Web) farewell(p *Page, u *core.User) (M, error) {
	f, err := w.S.Farewell(p.Ctx, u)
	if err != nil {
		return nil, err
	}
	d := M{"U": u, "F": f}
	if err := f.Stop(u); err != nil {
		d["Stop"] = err.Error()
	}
	return d, nil
}

func (w *Web) adminSave(p *Page) error {
	s := w.S
	id := p.FN("id")
	show := func(v string) error {
		return s.Set(p.Ctx, "admin-show:"+itoa(p.User.ID), s.Seal(v), 5*time.Minute)
	}
	switch p.V("part") {
	case "people":
		if p.F("do") == "add" {
			pw := core.RandToken(12)
			u, err := s.CreateUser(p.Ctx, core.NewUser{Login: p.F("login"), Email: p.F("email"), Password: pw, Verified: true})
			if err != nil {
				return err
			}
			if err := show("The first password of " + u.Login + "\n" + pw); err != nil {
				return err
			}
			s.Audit(p.Ctx, 0, 0, "user.create", map[string]any{"login": u.Login})
			return p.Back("Created the account " + u.Login + ".")
		}
		u, err := db.ByID[core.User](p.Ctx, s.DB, id)
		if err != nil {
			return core.ErrNotFound
		}
		if u.ID == p.User.ID && slices.Contains([]string{"suspend", "delete", "no-admin"}, p.F("do")) {
			return core.Bad(422, "You can't do that to yourself.")
		}
		if slices.Contains([]string{"admin", "no-admin", "reset", "no-second", "delete"}, p.F("do")) {
			if err := s.Sure(p.Ctx); err != nil {
				return err
			}
		}
		if p.F("do") == "delete" {
			if !strings.EqualFold(p.F("confirm"), u.Login) {
				return core.Bad(422, "Type %s to confirm.", u.Login)
			}
			if u.IsOrg() {
				err = s.DeleteOrg(p.Ctx, u)
			} else {
				err = s.DeleteUser(p.Ctx, u)
			}
			if err != nil {
				return err
			}
			return p.Go("/admin/"+map[bool]string{true: "organizations", false: "people"}[u.IsOrg()], u.Login+" is deleted.")
		}
		s.Audit(p.Ctx, 0, 0, "admin.user_"+p.F("do"), map[string]any{"login": u.Login})
		done := ""
		switch p.F("do") {
		case "activate":
			u.Status, done = "active", u.Login+" can sign in now."
			err = s.SaveUser(p.Ctx, u, "status")
		case "suspend":
			u.Status, done = "suspended", u.Login+" is suspended."
			if err = s.SaveUser(p.Ctx, u, "status"); err == nil {
				_, err = s.DB.Exec(p.Ctx, "DELETE FROM sessions WHERE user_id=?", u.ID)
			}
		case "admin", "no-admin":
			u.Admin = p.F("do") == "admin"
			done = map[bool]string{true: u.Login + " is an administrator now.", false: u.Login + " is no administrator any more."}[u.Admin]
			err = s.SaveUser(p.Ctx, u, "admin")
		case "reset":
			var l string
			if l, err = s.ResetLink(p.Ctx, u); err == nil {
				err = show("Send " + u.Login + " this address to set a new password. It works for a day.\n" + l)
			}
			done = "The link to set a new password is ready."
		case "no-second":
			err, done = s.DisableTOTP(p.Ctx, u), "Two-factor authentication is off for "+u.Login+"."
		case "confirm":
			var e *core.Email
			if e, err = s.ConfirmEmail(p.Ctx, u, ""); err == nil {
				return p.Back(e.Email + " is confirmed.")
			}
		default:
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		return p.Back(done)
	case "repositories":
		r, err := s.RepoByID(p.Ctx, id)
		if err != nil {
			return core.ErrNotFound
		}
		s.Owner(p.Ctx, r)
		switch p.F("do") {
		case "tidy":
			if err := s.Git(r).Maintain(p.Ctx); err != nil {
				return err
			}
			return p.Back("Ran git gc on " + r.Full() + ".")
		case "delete":
			if err := s.RemoveRepo(p.Ctx, r); err != nil {
				return err
			}
			return p.Back("Deleted " + r.Full() + ".")
		}
		return core.ErrNotFound
	case "invitations":
		if p.F("do") == "remove" {
			_, err := s.DB.Exec(p.Ctx, "DELETE FROM invites WHERE id=?", id)
			if err != nil {
				return err
			}
			return p.Back()
		}
		mail := p.F("email")
		if _, err := s.InviteUser(p.Ctx, mail, nil, ""); err != nil {
			return err
		}
		if mail != "" && s.Cfg.Mail.Host != "" {
			return p.Back("The invitation is on its way to " + mail + ".")
		}
		return p.Back("Created an invitation. Copy its link below and pass it on.")
	case "work":
		if p.F("do") == "drop" {
			if err := s.Drop(p.Ctx, id); err != nil {
				return err
			}
			return p.Back("Deleted.")
		}
		if err := s.RunNow(p.Ctx, id); err != nil {
			return err
		}
		return p.Back("It is running now.")
	default:
		return core.ErrNotFound
	}
}
