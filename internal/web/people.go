package web

import (
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// profile is the page of an account.
// publicKeys lists somebody's keys as text, as servers and scripts fetch them.
func (w *Web) publicKeys(p *Page, u *core.User, kind string) error {
	q := "SELECT public_key FROM ssh_keys WHERE user_id=? AND use='auth' ORDER BY id"
	if kind == ".gpg" {
		q = "SELECT armored FROM gpg_keys WHERE user_id=? ORDER BY id"
	}
	l, err := db.Vals[string](p.Ctx, w.S.DB, q, u.ID)
	if err != nil {
		return err
	}
	p.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	for _, k := range l {
		fmt.Fprintln(p.W, strings.TrimSpace(k))
	}
	return nil
}

func (w *Web) profile(p *Page) error {
	login := p.V("owner")
	for _, x := range []string{".keys", ".gpg"} {
		if name, ok := strings.CutSuffix(login, x); ok {
			u, err := w.S.UserByLogin(p.Ctx, name)
			if err != nil || u.Status != "active" || u.IsOrg() {
				return core.ErrNotFound
			}
			return w.publicKeys(p, u, x)
		}
	}
	u, err := w.S.UserByLogin(p.Ctx, login)
	if err != nil {
		if login == core.Ghost.Login {
			return p.Render("people/ghost", M{"Title": login})
		}
		return err
	}
	if u.Login != login {
		to := *p.R.URL
		to.Path = "/" + u.Login
		http.Redirect(p.W, p.R, to.RequestURI(), http.StatusFound)
		return nil
	}
	if u.Status != "active" && (p.User == nil || !p.User.Admin) && !u.IsOrg() {
		return core.ErrNotFound
	}
	p.Org = u
	tab := p.Q("tab")
	d := M{"U": u, "Title": u.Display(), "Tab": tab}
	if u.IsOrg() {
		return w.orgPage(p, u, d)
	}
	id := u.ID
	d["Tabs"] = w.profileTabs(p, u)
	d["Mine"] = p.User != nil && p.User.ID == id
	d["Followers"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM follows WHERE target_id=?", id)
	d["Following"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM follows WHERE user_id=?", id)
	if p.User != nil {
		d["Follows"] = w.S.DB.Has(p.Ctx, "SELECT 1 FROM follows WHERE user_id=? AND target_id=?", p.User.ID, id)
		d["Blocks"] = w.S.Blocked(p.Ctx, p.User.ID, id)
	}
	orgs, err := db.Many[core.User](p.Ctx, w.S.DB, "WHERE t.id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active' AND (public=? OR org_id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active'))) ORDER BY t.lower_login", id, true, core.From(p.Ctx).ID())
	if err != nil {
		return err
	}
	d["Orgs"] = orgs
	switch tab {
	case "":
		return w.overview(p, u, d)
	case "repositories", "stars":
		if err := w.repoTab(p, u, d, tab == "stars"); err != nil {
			return err
		}
	case "projects":
		if err := w.projectTab(p, u, d); err != nil {
			return err
		}
	case "followers", "following":
		q := "WHERE t.id IN (SELECT user_id FROM follows WHERE target_id=?)"
		if tab == "following" {
			q = "WHERE t.id IN (SELECT target_id FROM follows WHERE user_id=?)"
		}
		n, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM users t "+q, id)
		l, err := db.Many[core.User](p.Ctx, w.S.DB, q+fmt.Sprintf(" ORDER BY t.lower_login LIMIT 50 OFFSET %d", (p.Num()-1)*50), id)
		if err != nil {
			return err
		}
		d["People"], d["Pager"] = l, p.pager(50, int(n))
	case "activity":
		l, err := w.S.Feed(p.Ctx, core.FeedFilter{Actor: id, Page: p.Num(), Per: 30})
		if err != nil {
			return err
		}
		d["Feed"], d["More"] = p.feedRows(l), len(l) == 30
	default:
		if f := w.profileTab[tab]; f != nil {
			h, err := f(p, u)
			if err != nil {
				return err
			}
			d["Body"] = h
			break
		}
		return core.ErrNotFound
	}
	return p.Render("people/profile", d)
}

func (w *Web) profileTabs(p *Page, u *core.User) []TabView {
	vis, args := w.S.VisibleRepos(p.Ctx)
	repos, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM repos t WHERE t.owner_id=? AND "+vis, append([]any{u.ID}, args...)...)
	l := []TabView{{Key: "", Name: "Overview", Icon: "user"}, {Key: "repositories", Name: "Repositories", Icon: "book", N: repos}}
	c := w.S.Cfg.Components
	if c.Projects {
		l = append(l, TabView{Key: "projects", Name: "Projects", Icon: "table"})
	}
	if c.Packages && w.profileTab["packages"] != nil {
		n, _ := w.S.Packages(p.Ctx, u.ID, 0, "")
		l = append(l, TabView{Key: "packages", Name: "Packages", Icon: "package", N: int64(len(n))})
	}
	if c.Social && !u.IsOrg() {
		n, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM stars WHERE user_id=?", u.ID)
		l = append(l, TabView{Key: "stars", Name: "Stars", Icon: "star", N: n})
	}
	return l
}

func (w *Web) overview(p *Page, u *core.User, d M) error {
	if r, err := w.S.Repo(p.Ctx, u.Login, u.Login, core.Read, ""); err == nil && !r.Private() {
		if e := w.S.Readme(p.Ctx, r, r.Branch, ""); e != nil {
			if b, err := w.S.Git(r).Read(e.ID); err == nil {
				p.Repo = r
				rv := &Rev{Name: r.Branch, Kind: "branch", Commit: r.Branch}
				d["Readme"] = p.doc(rv, e.Path, string(b.Data))
				d["ReadmeAt"] = "/" + r.Full()
				p.Repo = nil
			}
		}
	}
	pins, err := w.pinned(p, u)
	if err != nil {
		return err
	}
	d["Pinned"] = pins
	now := time.Now().UTC()
	from := now.AddDate(-1, 0, 0)
	from = from.AddDate(0, 0, -int(from.Weekday()))
	m := w.S.Contributions(p.Ctx, u, from.Unix(), now.Unix())
	var n int64
	for _, x := range m {
		n += x
	}
	d["Year"], d["YearN"] = yearGrid(m, from, now), n
	l, err := w.S.Feed(p.Ctx, core.FeedFilter{Actor: u.ID, Page: 1, Per: 15})
	if err != nil {
		return err
	}
	d["Feed"] = p.feedRows(l)
	return p.Render("people/profile", d)
}

func (w *Web) pinned(p *Page, u *core.User) ([]*core.Repo, error) {
	f := core.RepoFilter{Owner: u.ID, Sort: "stars", Page: 1, Per: 6}
	if ids := u.Prefs.V.Pinned; len(ids) > 0 {
		f = core.RepoFilter{Where: "t.id IN (?)", Args: []any{ids}, Page: 1, Per: 6}
	}
	l, _, err := w.S.Repos(p.Ctx, f)
	if ids := u.Prefs.V.Pinned; len(ids) > 0 {
		slices.SortFunc(l, func(a, b *core.Repo) int { return slices.Index(ids, a.ID) - slices.Index(ids, b.ID) })
	}
	return l, err
}

// yearGrid draws a square for each day of a year.
func yearGrid(m map[int64]int64, from, to time.Time) template.HTML {
	from = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	var top int64 = 4
	for _, n := range m {
		top = max(top, n)
	}
	var b strings.Builder
	weeks := int(to.Sub(from).Hours()/24)/7 + 1
	fmt.Fprintf(&b, `<svg viewBox="0 0 %d 112" role="img" aria-label="What was done on each day of the last year">`, 28+weeks*13)
	for i, s := range []string{"Mon", "Wed", "Fri"} {
		fmt.Fprintf(&b, `<text x="0" y="%d">%s</text>`, 38+i*26, s)
	}
	month := -1
	for d, i := from, 0; !d.After(to); d, i = d.AddDate(0, 0, 1), i+1 {
		x, y := 28+i/7*13, 16+i%7*13
		if i%7 == 0 && int(d.Month()) != month && d.Day() <= 7 {
			month = int(d.Month())
			fmt.Fprintf(&b, `<text x="%d" y="10">%s</text>`, x, d.Format("Jan"))
		}
		n := m[d.Unix()]
		l := int64(0)
		if n > 0 {
			l = min(4, 1+n*4/(top+1))
		}
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="11" height="11" rx="2.5" class="l%d"><title>%s on %s</title></rect>`, x, y, l, Plural(n, "contribution", "contributions"), d.Format("2 January 2006"))
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

func (w *Web) repoTab(p *Page, u *core.User, d M, stars bool) error {
	f := core.RepoFilter{Owner: u.ID, Text: p.Q("q"), Kind: p.Q("type"), Language: p.Q("language"), Sort: p.Q("sort"), Page: p.Num(), Per: 30}
	if stars {
		f.Owner, f.Starred = 0, u.ID
	}
	if v := f.Kind; v == "public" || v == "private" || v == "internal" {
		f.Kind, f.Visibility = "", v
	}
	if f.Sort == "" {
		f.Sort = "pushed"
	}
	if f.Sort == "name" {
		f.Asc = true
	}
	l, n, err := w.S.Repos(p.Ctx, f)
	if err != nil {
		return err
	}
	langs, _ := db.Vals[string](p.Ctx, w.S.DB, "SELECT DISTINCT language FROM repos WHERE owner_id=? AND language<>'' ORDER BY language", u.ID)
	d["Repos"], d["Pager"], d["Langs"], d["Filter"] = l, p.pager(30, n), langs, f
	d["CanMake"] = !stars && p.User != nil && (p.User.ID == u.ID || u.IsOrg() && w.S.IsMember(p.Ctx, u.ID, p.User.ID))
	d["Starred"] = stars
	return nil
}

func (w *Web) projectTab(p *Page, u *core.User, d M) error {
	if !w.S.Cfg.Components.Projects {
		return core.ErrNotFound
	}
	closed := p.Q("state") == "closed"
	l, err := w.S.Projects(p.Ctx, u.ID, &closed)
	if err != nil {
		return err
	}
	d["Projects"], d["Closed"], d["ProjectTab"] = l, closed, true
	d["CanMake"] = p.User != nil && (p.User.ID == u.ID || u.IsOrg() && w.S.IsMember(p.Ctx, u.ID, p.User.ID))
	return nil
}

// Organisations.

func (w *Web) orgTabs(p *Page, o *core.User) []TabView {
	base := "/orgs/" + o.Login
	l := w.profileTabs(p, o)
	for i := range l {
		l[i].Path = "/" + o.Login
		if l[i].Key != "" {
			l[i].Path += "?tab=" + l[i].Key
		}
	}
	l[0].Icon = "home"
	member := p.User != nil && (p.User.Admin || w.S.IsMember(p.Ctx, o.ID, p.User.ID))
	n, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM org_members WHERE org_id=? AND state='active' AND (public=? OR ?=1)", o.ID, true, map[bool]int{true: 1}[member])
	if member {
		t, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM teams WHERE org_id=?", o.ID)
		l = append(l, TabView{Key: "teams", Name: "Teams", Icon: "team", Path: base + "/teams", N: t})
	}
	l = append(l, TabView{Key: "people", Name: "People", Icon: "users", Path: base + "/people", N: n})
	if p.User != nil && w.S.NeedOrg(p.Ctx, o, "admin", false) == nil {
		l = append(l, TabView{Key: "settings", Name: "Settings", Icon: "gear", Path: base + "/settings"})
	}
	return l
}

func (w *Web) orgPage(p *Page, o *core.User, d M) error {
	d["Tabs"] = w.orgTabs(p, o)
	switch tab := p.Q("tab"); tab {
	case "":
		pins, err := w.pinned(p, o)
		if err != nil {
			return err
		}
		if len(o.Prefs.V.Pinned) > 0 {
			d["Pinned"] = pins
		}
		for _, n := range []string{".forge", ".github"} {
			if r, err := w.S.Repo(p.Ctx, o.Login, n, core.Read, ""); err == nil && !r.Private() {
				if b, err := w.S.Git(r).Blob(r.Branch, "profile/README.md"); err == nil {
					d["Readme"] = p.MDDoc(string(b.Data))
					break
				}
			}
		}
		if err := w.repoTab(p, o, d, false); err != nil {
			return err
		}
		if d["People"], err = w.S.Members(p.Ctx, o, "", p.User != nil && w.S.IsMember(p.Ctx, o.ID, p.User.ID)); err != nil {
			return err
		}
	case "repositories":
		if err := w.repoTab(p, o, d, false); err != nil {
			return err
		}
	case "projects":
		if err := w.projectTab(p, o, d); err != nil {
			return err
		}
	default:
		f := w.profileTab[tab]
		if f == nil {
			return core.ErrNotFound
		}
		h, err := f(p, o)
		if err != nil {
			return err
		}
		d["Body"] = h
	}
	return p.Render("people/org", d)
}

func (p *Page) org(tab string, d M) M {
	d["U"], d["Tab"], d["Tabs"] = p.Org, tab, p.orgTabs(p, p.Org)
	d["Owner"] = p.User != nil && p.S.NeedOrg(p.Ctx, p.Org, "admin", false) == nil
	return d
}

type memberRow struct {
	*core.User
	M     *core.OrgMember
	Teams int64
}

func (w *Web) orgPeople(p *Page) error {
	member := p.User != nil && (p.User.Admin || w.S.IsMember(p.Ctx, p.Org.ID, p.User.ID))
	q, args := "WHERE t.org_id=? AND t.state='active'", []any{p.Org.ID}
	if !member {
		q += " AND t.public=?"
		args = append(args, true)
	}
	switch p.Q("role") {
	case "admin", "member":
		q += " AND t.role=?"
		args = append(args, p.Q("role"))
	}
	if s := strings.ToLower(p.Q("q")); s != "" {
		q += " AND t.user_id IN (SELECT id FROM users WHERE lower_login LIKE ? OR LOWER(name) LIKE ?)"
		args = append(args, "%"+s+"%", "%"+s+"%")
	}
	l, err := db.Many[core.OrgMember](p.Ctx, w.S.DB, q+" ORDER BY t.role, t.id", args...)
	if err != nil {
		return err
	}
	rows := func(l []*core.OrgMember) []memberRow {
		var out []memberRow
		for _, m := range l {
			if u := p.U(m.UserID); u != nil {
				n, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM team_members m JOIN teams t ON t.id=m.team_id WHERE m.user_id=? AND t.org_id=?", u.ID, p.Org.ID)
				out = append(out, memberRow{u, m, n})
			}
		}
		return out
	}
	d := p.org("people", M{"Title": "People", "Member": member, "Rows": rows(l)})
	if d["Owner"] == true {
		wait, err := db.Many[core.OrgMember](p.Ctx, w.S.DB, "WHERE t.org_id=? AND t.state='pending' ORDER BY t.id", p.Org.ID)
		if err != nil {
			return err
		}
		d["Waiting"] = rows(wait)
		if d["Mailed"], err = db.Many[core.Invite](p.Ctx, w.S.DB, "WHERE t.org_id=? AND t.used_by=0 AND t.email<>'' ORDER BY t.id", p.Org.ID); err != nil {
			return err
		}
		d["Outside"], _ = db.Many[core.User](p.Ctx, w.S.DB, "WHERE t.id IN (SELECT c.user_id FROM collaborators c JOIN repos r ON r.id=c.repo_id WHERE r.owner_id=?) AND t.id NOT IN (SELECT user_id FROM org_members WHERE org_id=?) ORDER BY t.lower_login", p.Org.ID, p.Org.ID)
	}
	return p.Render("people/members", d)
}

func (w *Web) orgPeopleAct(p *Page) error {
	o, s := p.Org, w.S
	switch p.V("act") {
	case "uninvite":
		if err := s.Uninvite(p.Ctx, o, p.FN("id")); err != nil {
			return err
		}
		return p.Back("The invitation doesn't work any more.")
	case "invite":
		who := strings.TrimPrefix(p.F("who"), "@")
		if strings.Contains(who, "@") {
			if u := s.UserByEmail(p.Ctx, who); u != nil {
				who = u.Login
			} else {
				if _, err := s.InviteUser(p.Ctx, who, o, p.F("role")); err != nil {
					return err
				}
				return p.Back("Invited " + who + ".")
			}
		}
		u, err := s.UserByLogin(p.Ctx, who)
		if err != nil || u.Kind != core.KindUser {
			return core.Bad(404, "There is no user %s.", who)
		}
		if _, err := s.SetMember(p.Ctx, o, u, p.F("role"), false); err != nil {
			return err
		}
		return p.Back("Invited " + u.Login + ".")
	}
	u, err := s.UserByLogin(p.Ctx, p.Login("login"))
	if err != nil {
		return err
	}
	switch p.V("act") {
	case "role":
		_, err = s.SetMember(p.Ctx, o, u, p.F("role"), false)
	case "remove":
		err = s.RemoveMember(p.Ctx, o, u)
		if err == nil && p.User.ID == u.ID {
			return p.Go("/"+o.Login, "You left "+o.Display()+".")
		}
	case "public":
		if p.User.ID != u.ID {
			if err := s.NeedOrg(p.Ctx, o, "admin", true); err != nil || p.On("on") {
				return core.Forbid("Only %s can make this public.", u.Login)
			}
		}
		_, err = s.DB.Exec(p.Ctx, "UPDATE org_members SET public=? WHERE org_id=? AND user_id=?", p.On("on"), o.ID, u.ID)
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) orgInvite(p *Page) error {
	m, err := w.S.Membership(p.Ctx, p.Org.ID, p.User.ID)
	if err != nil {
		return core.ErrNotFound
	}
	if m.State == "active" {
		return p.Go("/" + p.Org.Login)
	}
	if p.R.Method == "POST" {
		if _, err := w.S.AnswerInvite(p.Ctx, p.Org, p.F("do") == "yes"); err != nil {
			return err
		}
		if p.F("do") == "yes" {
			return p.Go("/"+p.Org.Login, "Welcome to "+p.Org.Display()+".")
		}
		return p.Go("/")
	}
	return p.Render("people/invite", M{"Title": "Invitation", "To": p.Org.Display(), "Avatar": p.Org, "By": p.U(m.InvitedBy), "Role": m.Role, "Action": "/orgs/" + p.Org.Login + "/invitation"})
}

func (w *Web) repoInvite(p *Page) error {
	// Private repositories can't be seen before the invitation is accepted.
	a, b := p.V("owner"), p.V("repo")
	r, err := w.S.FindRepo(p.Ctx, a, b)
	if err != nil {
		return err
	}
	x, err := db.One[core.RepoInvite](p.Ctx, w.S.DB, "WHERE t.repo_id=? AND t.user_id=?", r.ID, p.User.ID)
	if err != nil {
		return core.ErrNotFound
	}
	if p.R.Method == "POST" {
		yes := p.F("do") == "yes"
		if err := w.S.AnswerRepoInvite(p.Ctx, x.ID, yes); err != nil {
			return err
		}
		if yes {
			if r, err = w.S.RepoByID(p.Ctx, r.ID); err != nil {
				return err
			}
			return p.Go("/"+r.Full(), map[bool]string{true: r.Full() + " is yours now.", false: "You have access to " + r.Full() + " now."}[x.Offer()])
		}
		return p.Go("/", "Declined.")
	}
	return p.Render("people/invite", M{"Title": "Invitation", "Offer": x.Offer(), "To": r.Full(), "Avatar": w.S.Owner(p.Ctx, r), "By": p.U(x.InviterID), "Role": x.Permission, "Action": "/" + r.Full() + "/invitations"})
}

// Teams.

type teamRow struct {
	*core.Team
	People, Repos int64
	Depth         int
	In            bool
}

func (w *Web) teamRows(p *Page) ([]teamRow, error) {
	l, err := w.S.Teams(p.Ctx, p.Org)
	if err != nil {
		return nil, err
	}
	byParent := map[int64][]*core.Team{}
	known := map[int64]bool{}
	for _, t := range l {
		known[t.ID] = true
	}
	for _, t := range l {
		k := t.ParentID
		if !known[k] {
			k = 0
		}
		byParent[k] = append(byParent[k], t)
	}
	people, _ := w.S.DB.Pairs(p.Ctx, "SELECT team_id, COUNT(*) FROM team_members GROUP BY team_id")
	repos, _ := w.S.DB.Pairs(p.Ctx, "SELECT team_id, COUNT(*) FROM team_repos GROUP BY team_id")
	var out []teamRow
	var walk func(id int64, depth int)
	walk = func(id int64, depth int) {
		for _, t := range byParent[id] {
			out = append(out, teamRow{t, people[t.ID], repos[t.ID], depth, w.S.InTeam(p.Ctx, t.ID, p.User.ID)})
			walk(t.ID, depth+1)
		}
	}
	walk(0, 0)
	return out, nil
}

func (w *Web) teams(p *Page) error {
	l, err := w.teamRows(p)
	if err != nil {
		return err
	}
	return p.Render("people/teams", p.org("teams", M{"Title": "Teams", "Rows": l}))
}

func (w *Web) team(p *Page) error {
	t, err := w.S.Team(p.Ctx, p.Org, p.V("team"))
	if err != nil {
		return err
	}
	d := p.org("teams", M{"Title": t.Name, "T": t, "Part": p.V("part")})
	people, err := w.S.TeamMembers(p.Ctx, t, "")
	if err != nil {
		return err
	}
	leads, _ := db.Vals[int64](p.Ctx, w.S.DB, "SELECT user_id FROM team_members WHERE team_id=? AND role='maintainer'", t.ID)
	direct, _ := db.Vals[int64](p.Ctx, w.S.DB, "SELECT user_id FROM team_members WHERE team_id=?", t.ID)
	d["People"], d["Leads"], d["Direct"] = people, idSet(leads), idSet(direct)
	repos, levels, err := w.S.TeamRepos(p.Ctx, t)
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for id, l := range levels {
		names[id] = l.String()
	}
	d["Repos"], d["Levels"] = repos, names
	all, err := w.teamRows(p)
	if err != nil {
		return err
	}
	var kids []teamRow
	for _, x := range all {
		if x.ParentID == t.ID {
			kids = append(kids, x)
		}
		if x.ID == t.ParentID {
			d["Parent"] = x.Team
		}
	}
	d["Kids"], d["All"] = kids, all
	d["Manage"] = d["Owner"] == true || slices.Contains(leads, p.User.ID)
	return p.Render("people/team", d)
}

func idSet(l []int64) map[int64]bool {
	m := map[int64]bool{}
	for _, x := range l {
		m[x] = true
	}
	return m
}

func (w *Web) teamForm(p *Page) error {
	all, err := w.teamRows(p)
	if err != nil {
		return err
	}
	return p.Render("people/team-form", p.org("teams", M{"Title": "New team", "All": all, "ParentID": whole(p.Q("parent"))}))
}

func (w *Web) teamCreate(p *Page) error {
	t := &core.Team{Name: p.F("name"), Description: p.F("description"), Privacy: p.F("privacy"), ParentID: p.FN("parent"), Notify: true}
	if err := w.S.CreateTeam(p.Ctx, p.Org, t); err != nil {
		return err
	}
	return p.Go("/orgs/" + p.Org.Login + "/teams/" + t.Slug)
}

func (w *Web) teamAct(p *Page) error {
	o, s := p.Org, w.S
	t, err := s.Team(p.Ctx, o, p.V("team"))
	if err != nil {
		return err
	}
	base := "/orgs/" + o.Login + "/teams/"
	switch p.V("act") {
	case "member":
		u, err := s.UserByLogin(p.Ctx, p.Login("login"))
		if err != nil {
			return core.Bad(404, "There is no user %s.", p.F("login"))
		}
		if err := s.SetTeamMember(p.Ctx, o, t, u, p.F("role")); err != nil {
			return err
		}
	case "leave", "remove":
		u := p.User
		if p.V("act") == "remove" {
			if u, err = s.UserByLogin(p.Ctx, p.Login("login")); err != nil {
				return err
			}
		}
		if err := s.RemoveTeamMember(p.Ctx, o, t, u); err != nil {
			return err
		}
	case "repo":
		n := p.F("repo")
		if a, b, ok := strings.Cut(n, "/"); ok && strings.EqualFold(a, o.Login) {
			n = b
		}
		r, err := s.Repo(p.Ctx, o.Login, n, core.Read, "")
		if err != nil {
			return core.Bad(404, "%s has no repository %s.", o.Login, n)
		}
		l, _ := core.ParseLevel(p.F("permission"))
		if err := s.SetTeamRepo(p.Ctx, o, t, r, l); err != nil {
			return err
		}
	case "settings":
		t.Name, t.Description, t.Privacy, t.ParentID, t.Notify = p.F("name"), p.F("description"), p.F("privacy"), p.FN("parent"), p.On("notify")
		if err := s.SaveTeam(p.Ctx, o, t); err != nil {
			return err
		}
		return p.Go(base+t.Slug+"/settings", "Saved.")
	case "delete":
		if err := s.DeleteTeam(p.Ctx, o, t); err != nil {
			return err
		}
		return p.Go(strings.TrimSuffix(base, "/"), "Deleted the team "+t.Name+".")
	default:
		return core.ErrNotFound
	}
	return p.Back()
}

// follow, block and report.
func (w *Web) follow(p *Page) error {
	u, err := w.S.UserByLogin(p.Ctx, p.V("login"))
	if err != nil {
		return err
	}
	switch p.V("act") {
	case "follow":
		err = w.S.Follow(p.Ctx, u, p.On("on"))
	case "block":
		err = w.S.Block(p.Ctx, p.User.ID, u.ID, p.On("on"))
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Back()
}
