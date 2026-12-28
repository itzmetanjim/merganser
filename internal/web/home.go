package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
)

func (w *Web) home(p *Page) error {
	if p.User == nil {
		if w.S.Cfg.Instance.Private {
			return core.ErrLogin
		}
		l, _, err := w.S.Repos(p.Ctx, core.RepoFilter{Visibility: "public", Sort: "stars", Per: 6, Page: 1})
		if err != nil {
			return err
		}
		return p.Render("home/front", M{"Title": "Welcome", "Repos": l, "Tagline": w.S.Cfg.Instance.Tagline, "First": !w.S.DB.Has(p.Ctx, "SELECT 1 FROM users WHERE kind='user' AND host=''")})
	}
	repos, _, err := w.S.Repos(p.Ctx, core.RepoFilter{Member: p.User.ID, Sort: "pushed", Per: 30, Page: 1})
	if err != nil {
		return err
	}
	evs, err := w.S.Feed(p.Ctx, core.FeedFilter{Received: p.User.ID, Page: p.Num(), Per: 30})
	if err != nil {
		return err
	}
	d := M{"Title": "Home", "Repos": repos, "Feed": p.feedRows(evs), "More": len(evs) == 30}
	for k, q := range map[string]string{"Mine": "is:pr is:open author:@me", "Asked": "is:pr is:open review-requested:@me", "Todo": "is:issue is:open assignee:@me"} {
		f, err := w.S.IssueSearch(p.Ctx, q, 0)
		if err != nil {
			continue
		}
		f.Page, f.Per, f.Sort = 1, 5, "updated"
		l, n, err := w.S.Issues(p.Ctx, f)
		if err != nil {
			return err
		}
		rows, err := p.issueRows(l)
		if err != nil {
			return err
		}
		d[k], d[k+"N"] = rows, n
	}
	d["Invites"] = w.invites(p)
	return p.Render("home/home", d)
}

// invites lists what waits for the viewer's yes.
func (w *Web) invites(p *Page) []M {
	var out []M
	l, _ := db.Many[core.RepoInvite](p.Ctx, w.S.DB, "WHERE t.user_id=? ORDER BY t.id", p.User.ID)
	for _, x := range l {
		if r, err := w.S.RepoByID(p.Ctx, x.RepoID); err == nil {
			out = append(out, M{"By": p.U(x.InviterID), "Name": r.Full(), "Path": "/" + r.Full() + "/invitations", "What": x.Permission, "Offer": x.Offer()})
		}
	}
	m, _ := db.Many[core.OrgMember](p.Ctx, w.S.DB, "WHERE t.user_id=? AND t.state='pending'", p.User.ID)
	for _, x := range m {
		o := p.U(x.OrgID)
		out = append(out, M{"By": p.U(x.InvitedBy), "Name": o.Login, "Path": "/orgs/" + o.Login + "/invitation", "What": x.Role})
	}
	return out
}

// FeedRow is an entry of the activity feed.
type FeedRow struct {
	*core.FeedEvent
	By    *core.User
	R     *core.Repo
	Icon  string
	Issue *IssueRow
	Text  string
	Ref   string
	Gone  bool // the branch was deleted since
	Tag   string
	N     int64
	Other *core.Repo
	Lines []M
}

func (p *Page) feedRows(l []*core.FeedEvent) []*FeedRow {
	var out []*FeedRow
	for _, e := range l {
		x := &FeedRow{FeedEvent: e, By: p.U(e.ActorID)}
		x.R = memo(p, "repo:"+itoa(e.RepoID), func() *core.Repo { r, _ := p.S.RepoByID(p.Ctx, e.RepoID); return r })
		if x.R == nil {
			continue
		}
		v := e.Payload.V
		str := func(k string) string { s, _ := v[k].(string); return s }
		if id := whole(v["issue"]); id != 0 {
			i, _, err := p.S.IssueByID(p.Ctx, id)
			if err != nil {
				continue
			}
			was := p.Repo
			p.Repo = x.R
			rows, _ := p.issueRows([]*core.Issue{i})
			p.Repo = was
			if len(rows) > 0 {
				x.Issue = rows[0]
			}
		}
		x.Ref = strings.TrimPrefix(strings.TrimPrefix(str("ref"), "refs/heads/"), "refs/tags/")
		x.Text = str("action")
		switch e.Kind {
		case "PushEvent":
			x.Icon = "upload"
			x.N = whole(v["size"])
			_, err := p.S.Git(x.R).RefID("refs/heads/" + x.Ref)
			x.Gone = err != nil
			if h := str("head"); h != "" {
				if c, err := p.S.Git(x.R).Commit(h); err == nil {
					x.Lines = append(x.Lines, M{"ID": c.ID, "Title": c.Title()})
				}
			}
		case "CreateEvent":
			x.Icon, x.Text = "plus", str("ref_type")
		case "DeleteEvent":
			x.Icon, x.Text = "trash", str("ref_type")
		case "WatchEvent":
			x.Icon = "star"
		case "ForkEvent":
			x.Icon = "fork"
			if id := whole(v["fork"]); id != 0 {
				x.Other, _ = p.S.RepoByID(p.Ctx, id)
			}
		case "IssuesEvent":
			x.Icon = "circle-dot"
		case "IssueCommentEvent", "PullRequestReviewCommentEvent", "CommitCommentEvent":
			x.Icon = "message"
			if id := whole(v["comment"]); id != 0 {
				if c, _, err := p.S.CommentByID(p.Ctx, id, ""); err == nil {
					x.Tag = markup.Excerpt(c.Body, 180)
				}
			}
		case "PullRequestEvent":
			x.Icon = "pull"
		case "PullRequestReviewEvent":
			x.Icon = "eye"
		case "ReleaseEvent":
			x.Icon = "label"
			if id := whole(v["release"]); id != 0 {
				x.Tag = str("tag")
				r, err := p.S.Release(p.Ctx, x.R, id)
				if x.Gone = err != nil; !x.Gone {
					x.Tag = r.Tag
				}
			}
		case "DiscussionEvent":
			x.Icon, x.N, x.Tag = "discussion", whole(v["number"]), str("title")
		case "GollumEvent":
			x.Icon = "wiki"
		case "PublicEvent":
			x.Icon = "globe"
		case "MemberEvent":
			x.Icon = "user-plus"
		default:
			x.Icon = "circle"
		}
		out = append(out, x)
	}
	return out
}

func (w *Web) explore(p *Page) error {
	sort := p.Q("sort")
	if !slices.Contains([]string{"stars", "updated", "created", "forks"}, sort) {
		sort = "stars"
	}
	f := core.RepoFilter{Sort: sort, Language: p.Q("language"), Topic: p.V("topic"), Page: p.Num(), Per: 20, Kind: ""}
	if p.User == nil {
		f.Visibility = "public"
	}
	l, n, err := w.S.Repos(p.Ctx, f)
	if err != nil {
		return err
	}
	d := M{"Title": "Explore", "Repos": l, "Pager": p.pager(20, n), "Sort": sort, "Topic": p.V("topic")}
	if t := p.V("topic"); t != "" {
		d["Title"] = "Topic: " + t
	}
	d["Topics"] = w.topTopics(p)
	d["Langs"], _ = db.Vals[string](p.Ctx, w.S.DB, "SELECT language FROM repos WHERE visibility='public' AND language<>'' GROUP BY language ORDER BY COUNT(*) DESC LIMIT 12")
	return p.Render("home/explore", d)
}

func (w *Web) topTopics(p *Page) []string {
	l, _ := db.Many[core.Repo](p.Ctx, w.S.DB, "WHERE t.visibility='public' AND t.topics LIKE '%\"%' ORDER BY t.stars DESC LIMIT 200")
	n := map[string]int{}
	var out []string
	for _, r := range l {
		for _, t := range r.Topics.V {
			if n[t]++; n[t] == 1 {
				out = append(out, t)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return n[b] - n[a] })
	return out[:min(30, len(out))]
}

// boards show issues and pull requests across repositories.
func (w *Web) myIssues(pulls bool) Handler {
	return Signed(func(p *Page) error {
		kind, title := "is:issue", "Issues"
		tabs := [][2]string{{"assignee:@me", "On you"}, {"author:@me", "Yours"}, {"mentions:@me", "Mentions you"}, {"involves:@me", "Everything with you"}}
		if pulls {
			kind, title = "is:pr", "Pull requests"
			tabs = [][2]string{{"author:@me", "Yours"}, {"review-requested:@me", "Waiting for your review"}, {"assignee:@me", "On you"}, {"mentions:@me", "Mentions you"}}
		}
		q := p.Q("q")
		if !p.R.URL.Query().Has("q") {
			q = kind + " state:open " + tabs[0][0]
		}
		d := M{"Title": title, "Q": q, "Tabs": tabs, "Kind": kind, "Pulls": pulls}
		f, err := w.S.IssueSearch(p.Ctx, q, 0)
		if err != nil {
			d["Bad"] = err.Error()
			return p.Render("home/issues", d)
		}
		f.Pull, f.Page, f.Per = &pulls, p.Num(), 25
		if f.Sort == "" {
			f.Sort = "updated"
		}
		l, n, err := w.S.Issues(p.Ctx, f)
		if err != nil {
			return err
		}
		if d["Rows"], err = p.issueRows(l); err != nil {
			return err
		}
		o, c := f, f
		o.State, c.State = "open", "closed"
		d["Open"], d["Closed"], d["State"] = w.S.CountIssues(p.Ctx, o), w.S.CountIssues(p.Ctx, c), f.State
		d["Pager"] = p.pager(25, n)
		return p.Render("home/issues", d)
	})
}

func (w *Web) search(p *Page) error {
	q := p.Q("q")
	kind := p.Q("type")
	if r := p.Q("repo"); r != "" && !strings.Contains(q, "repo:") {
		q = strings.TrimSpace(q + " repo:" + r)
		if kind == "" {
			kind = "code"
		}
	}
	d := M{"Title": "Search", "Query": q, "Q": q}
	if q == "" {
		d["Type"] = "repositories"
		return p.Render("home/search", d)
	}
	if kind == "" {
		kind = "repositories"
		if strings.Contains(q, "repo:") {
			kind = "code"
		}
		if strings.Contains(q, "is:pr") {
			kind = "pullrequests"
		} else if strings.Contains(q, "is:issue") {
			kind = "issues"
		}
	}
	if err := w.searchKind(p, d, q, kind); err != nil {
		return err
	}
	// Somebody who only typed a word gets what there is, whatever it is.
	if d["Type"] == "repositories" && p.Q("type") == "" && d["Bad"] == nil && fmt.Sprint(d["N"]) == "0" {
		for _, k := range []string{"issues", "pullrequests", "users", "discussions", "code"} {
			x := M{}
			if w.searchKind(p, x, q, k) == nil && x["Bad"] == nil && fmt.Sprint(x["N"]) != "0" {
				maps.Copy(d, x)
				break
			}
		}
	}
	return p.Render("home/search", d)
}

// searchKind looks for one kind of thing and puts what it finds into d.
func (w *Web) searchKind(p *Page, d M, q, kind string) error {
	d["Type"] = kind
	per := 20
	bad := func(err error) error {
		if core.StatusOf(err) >= 500 {
			return err
		}
		d["Bad"] = err.Error()
		return nil
	}
	switch kind {
	case "repositories":
		l, n, err := w.S.SearchRepos(p.Ctx, q, p.Q("s"), false, p.Num(), per)
		if err != nil {
			return bad(err)
		}
		d["Repos"], d["N"], d["Pager"] = l, n, p.pager(per, n)
	case "issues", "pullrequests":
		f, err := w.S.IssueSearch(p.Ctx, q, 0)
		if err != nil {
			return bad(err)
		}
		pull := kind == "pullrequests"
		f.Pull, f.Page, f.Per = &pull, p.Num(), per
		l, n, err := w.S.Issues(p.Ctx, f)
		if err != nil {
			return bad(err)
		}
		if d["Rows"], err = p.issueRows(l); err != nil {
			return err
		}
		d["N"], d["Pager"] = n, p.pager(per, n)
	case "discussions":
		l, n, err := w.S.SearchDiscussions(p.Ctx, q, p.Num(), per)
		if err != nil {
			return bad(err)
		}
		var out []M
		for _, x := range l {
			r, err := w.S.RepoByID(p.Ctx, x.RepoID)
			if err == nil {
				out = append(out, M{"D": x, "R": r, "By": p.U(x.AuthorID)})
			}
		}
		d["Discussions"], d["N"], d["Pager"] = out, n, p.pager(per, n)
	case "code":
		l, more, err := w.S.SearchCode(p.Ctx, q, 40)
		if err != nil {
			return bad(err)
		}
		words := core.ParseQuery(q).Text()
		var out []M
		for _, h := range l {
			var ms []M
			for _, m := range h.Matches[:min(5, len(h.Matches))] {
				ms = append(ms, M{"N": m.Line, "HTML": markup.Highlight(h.Path, "", m.Text)[0]})
			}
			out = append(out, M{"R": h.Repo, "Path": h.Path, "L": ms, "More": max(0, len(h.Matches)-5)})
		}
		d["Code"], d["N"], d["Limit"], d["Words"] = out, len(l), more, words
	case "commits":
		l, err := w.S.SearchCommits(p.Ctx, q, 40)
		if err != nil {
			return bad(err)
		}
		d["Commits"], d["N"] = l, len(l)
	case "users":
		l, n, err := w.S.SearchUsers(p.Ctx, q, p.Q("s"), false, p.Num(), per)
		if err != nil {
			return bad(err)
		}
		d["Users"], d["N"], d["Pager"] = l, n, p.pager(per, n)
	case "topics":
		l := w.S.Topics(p.Ctx, q)
		d["Topics"], d["N"] = l, len(l)
	default:
		return core.ErrNotFound
	}
	return nil
}

func (w *Web) notifications(p *Page) error {
	f := core.NoteFilter{Page: p.Num(), Per: 40, Reason: p.Q("reason")}
	view := p.Q("view")
	switch view {
	case "saved":
		f.Saved, f.All = true, true
	case "done":
		f.Done, f.All = true, true
	case "all":
		f.All = true
	}
	if r := p.Q("repo"); r != "" {
		a, b, _ := strings.Cut(r, "/")
		x, err := w.S.Repo(p.Ctx, a, b, core.Read, "")
		if err != nil {
			return core.ErrNotFound
		}
		f.Repo = x.ID
	}
	l, n, err := w.S.Notifications(p.Ctx, f)
	if err != nil {
		return err
	}
	type group struct {
		R *core.Repo
		L []M
	}
	var out []*group
	for _, x := range l {
		r := memo(p, "repo:"+itoa(x.RepoID), func() *core.Repo { r, _ := w.S.RepoByID(p.Ctx, x.RepoID); return r })
		if r == nil {
			continue
		}
		i := slices.IndexFunc(out, func(g *group) bool { return g.R.ID == r.ID })
		if i < 0 {
			out = append(out, &group{R: r})
			i = len(out) - 1
		}
		to, icon, tone := w.noteTarget(p, r, x)
		out[i].L = append(out[i].L, M{"N": x, "To": to, "Icon": icon, "Tone": tone})
	}
	return p.Render("home/notifications", M{"Title": "Notifications", "Groups": out, "View": view, "Pager": p.pager(40, n), "Reason": f.Reason})
}

func (w *Web) noteTarget(p *Page, r *core.Repo, x *core.Notification) (to, icon, look string) {
	base := "/" + r.Full()
	switch x.Kind {
	case "Issue", "PullRequest":
		if i, _, err := w.S.IssueByID(p.Ctx, x.SubjectID); err == nil {
			pl, _ := w.S.PullOf(p.Ctx, i)
			to = issuePath(r, i)
			if x.CommentID != 0 {
				to += "#comment-" + itoa(x.CommentID)
			}
			return to, stateIcon(i, pl), stateTone(i, pl)
		}
	case "Discussion":
		if d, err := db.ByID[core.Discussion](p.Ctx, w.S.DB, x.SubjectID); err == nil {
			return fmt.Sprintf("%s/discussions/%d", base, d.Number), "discussion", "dull"
		}
	case "Release":
		if v, err := w.S.Release(p.Ctx, r, x.SubjectID); err == nil {
			return base + "/releases/tag/" + escPath(v.Tag), "label", "good"
		}
	case "RepositoryVulnerabilityAlert":
		if v, err := db.ByID[core.Alert](p.Ctx, w.S.DB, x.SubjectID); err == nil {
			to = base + "/security/" + core.AlertParts[v.Kind]
			if x.CommentID <= 1 { // or else it is about that many
				to += "/" + itoa(v.Number)
			}
			return to, "shield-alert", map[bool]string{true: "bad", false: "dull"}[v.State == "open"]
		}
	case "CheckSuite":
		if v, err := db.ByID[core.CheckSuite](p.Ctx, w.S.DB, x.SubjectID); err == nil {
			return fmt.Sprintf("%s/actions/runs/%d", base, v.RunID), "play", tone(or(v.Conclusion, v.Status))
		}
	}
	return base, "bell", "dull"
}

func (w *Web) noteAct(p *Page) error {
	if p.F("all") != "" {
		var repo int64
		if r := p.F("repo"); r != "" {
			a, b, _ := strings.Cut(r, "/")
			x, err := w.S.Repo(p.Ctx, a, b, core.Read, "")
			if err != nil {
				return err
			}
			repo = x.ID
		}
		if err := w.S.ReadAll(p.Ctx, repo, db.Now()); err != nil {
			return err
		}
		return p.Back()
	}
	for _, id := range p.Fs("id") {
		n, err := w.S.Notification(p.Ctx, whole(id))
		if err != nil {
			return err
		}
		if err := w.S.MarkNotification(p.Ctx, n, p.F("do")); err != nil {
			return err
		}
	}
	return p.Back()
}

func (w *Web) newRepoForm(p *Page) error {
	d := M{"Title": "New repository", "Homes": p.homes(), "Owner": p.Q("owner"), "Name": p.Q("name"), "Desc": p.Q("description"), "Vis": p.Q("visibility"), "Licenses": core.Licenses, "Ignores": core.GitignoreNames(), "Format": w.S.Cfg.Instance.ObjectFormat}
	if t := p.Q("template"); t != "" {
		a, b, _ := strings.Cut(t, "/")
		if r, err := w.S.Repo(p.Ctx, a, b, core.Read, ""); err == nil && r.Template {
			d["Template"] = r
		}
	}
	d["Private"] = w.S.Cfg.Accounts.DefaultPrivate
	return p.Render("home/new", d)
}

func (w *Web) newRepo(p *Page) error {
	owner, err := w.S.UserByLogin(p.Ctx, p.Login("owner"))
	if err != nil {
		return core.Invalid("Repository", "owner", "missing", "Pick an owner.")
	}
	n := core.NewRepo{Name: p.F("name"), Desc: p.F("description"), Visibility: p.F("visibility"), Format: p.F("format"), Branch: p.F("branch"), Init: p.On("readme"), Gitignore: p.F("gitignore"), License: p.F("license")}
	var r *core.Repo
	if t := p.F("template"); t != "" {
		a, b, _ := strings.Cut(t, "/")
		src, e := w.S.Repo(p.Ctx, a, b, core.Read, "")
		if e != nil {
			return e
		}
		r, err = w.S.Generate(p.Ctx, src, owner, n, p.On("all"))
	} else {
		r, err = w.S.CreateRepo(p.Ctx, owner, n)
	}
	if err != nil {
		return err
	}
	return p.Go("/" + r.Full())
}

func (w *Web) newOrgForm(p *Page) error {
	return p.Render("home/new-org", M{"Title": "New organization"})
}

func (w *Web) newOrg(p *Page) error {
	o, err := w.S.CreateOrg(p.Ctx, p.F("login"), p.F("name"), p.F("email"))
	if err != nil {
		return err
	}
	return p.Go("/"+o.Login, "Made "+o.Display()+".")
}

func (w *Web) help(p *Page) error { return p.Render("home/help", M{"Title": "Help"}) }

func (w *Web) helpAPI(p *Page) error {
	return p.Render("home/api", M{"Title": "API", "Routes": routesOf(w.API.Routes())})
}

func (w *Web) aboutPage(p *Page) error {
	d := M{"Title": "About", "Uptime": int64(w.S.Uptime().Seconds()), "Components": w.S.Cfg.Components.Map(), "Names": w.S.Cfg.Components.Names()}
	if w.SSHKeys != nil {
		d["Keys"] = w.SSHKeys()
	}
	d["Signing"] = w.S.WebKey()
	return p.Render("home/about", d)
}

// manifest lets a phone put the instance on its home screen.
func (w *Web) manifest(p *Page) error {
	b, err := json.Marshal(M{"name": p.Name(), "short_name": p.Name(), "description": w.S.Cfg.Instance.Tagline, "start_url": "/", "scope": "/", "display": "standalone",
		"background_color": "#f4f5f1", "theme_color": "#12302a", "icons": []M{{"src": "/logo", "sizes": "any", "type": "image/svg+xml"}}})
	if err != nil {
		return err
	}
	p.W.Header().Set("Content-Type", "application/manifest+json")
	_, err = p.W.Write(b)
	return err
}

// suite leads to what a group of checks belongs to.
func (w *Web) suite(p *Page) error {
	s, err := db.ByID[core.CheckSuite](p.Ctx, w.S.DB, p.N("id"))
	if err != nil || s.RepoID != p.Repo.ID {
		return core.ErrNotFound
	}
	if s.RunID != 0 {
		return p.Go(p.Path("/actions/runs/%d", s.RunID))
	}
	return p.Go(p.Path("/commit/%s", s.HeadID))
}

func (w *Web) opensearch(p *Page) error {
	p.W.Header().Set("Content-Type", "application/opensearchdescription+xml; charset=utf-8")
	_, err := fmt.Fprintf(p.W, `<?xml version="1.0" encoding="UTF-8"?><OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/"><ShortName>%s</ShortName><Description>Search %[1]s</Description><Url type="text/html" template="%s/search?q={searchTerms}"/></OpenSearchDescription>`, markup.Title(p.Name()), w.S.Cfg.Instance.URL)
	return err
}

func (w *Web) robots(p *Page) error {
	p.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	s := "User-agent: *\nDisallow: /search\nDisallow: /*/*/blame/\nDisallow: /*/*/commits/\nDisallow: /*/*/archive/\nDisallow: /*/*/compare/\nDisallow: /login\n"
	if w.S.Cfg.Instance.Private {
		s = "User-agent: *\nDisallow: /\n"
	}
	_, err := p.W.Write([]byte(s))
	return err
}

func redirect(to string) Handler {
	return func(p *Page) error {
		http.Redirect(p.W, p.R, to, http.StatusFound)
		return nil
	}
}

func routesOf(l []string) [][]string {
	var out [][]string
	for _, s := range l {
		m, p, _ := strings.Cut(s, " ")
		out = append(out, []string{m, p})
	}
	return out
}
