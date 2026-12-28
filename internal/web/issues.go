package web

import (
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
)

// IssueRow is an issue in a list.
type IssueRow struct {
	*core.Issue
	P         *core.Pull
	R         *core.Repo
	By        *core.User
	Labels    []*core.Label
	Assignees []*core.User
	Milestone *core.Milestone
	Type      *core.IssueType
	Rollup    string
	Checks    []*core.Check
	Decision  string
	Done, All int // task lists
	Subs      [2]int64
	Pulls     int64
}

// issueRows gathers what a list shows about issues.
func (p *Page) issueRows(l []*core.Issue) ([]*IssueRow, error) {
	s := p.S
	ids := make([]int64, len(l))
	for i, x := range l {
		ids[i] = x.ID
	}
	labels, err := s.IssueLabels(p.Ctx, ids...)
	if err != nil {
		return nil, err
	}
	who, err := s.Assignees(p.Ctx, ids...)
	if err != nil {
		return nil, err
	}
	pulls, err := s.PullsOf(p.Ctx, l)
	if err != nil {
		return nil, err
	}
	out := make([]*IssueRow, len(l))
	for i, x := range l {
		r := &IssueRow{Issue: x, By: p.U(x.AuthorID), Labels: labels[x.ID], Assignees: who[x.ID], P: pulls[x.ID], R: p.Repo}
		if r.R == nil || r.R.ID != x.RepoID {
			r.R = memo(p, "repo:"+itoa(x.RepoID), func() *core.Repo { r, _ := s.RepoByID(p.Ctx, x.RepoID); return r })
		}
		if x.MilestoneID != 0 {
			r.Milestone = memo(p, "mile:"+itoa(x.MilestoneID), func() *core.Milestone {
				m, _ := db.One[core.Milestone](p.Ctx, s.DB, "WHERE t.id=?", x.MilestoneID)
				return m
			})
		}
		if x.TypeID != 0 {
			r.Type = memo(p, "type:"+itoa(x.TypeID), func() *core.IssueType {
				m, _ := db.One[core.IssueType](p.Ctx, s.DB, "WHERE t.id=?", x.TypeID)
				return m
			})
		}
		r.Done, r.All = markup.Tasks(x.Body)
		if r.P != nil && r.R != nil {
			r.Checks, _ = s.Checks(p.Ctx, x.RepoID, r.P.HeadID)
			r.Rollup = strings.ToLower(core.Rollup(r.Checks))
			r.Decision, _ = s.Decision(p.Ctx, r.P)
		} else {
			l, _ := db.Vals[int64](p.Ctx, s.DB, "SELECT COUNT(*) FROM issues WHERE parent_id=? UNION ALL SELECT COUNT(*) FROM issues WHERE parent_id=? AND state='closed'", x.ID, x.ID)
			if len(l) == 2 {
				r.Subs = [2]int64{l[1], l[0]}
			}
		}
		out[i] = r
	}
	return out, nil
}

// StateIcon and Tone show the state at a glance.
func (r *IssueRow) StateIcon() string { return stateIcon(r.Issue, r.P) }

// Tone is the colour of the state.
func (r *IssueRow) Tone() string { return stateTone(r.Issue, r.P) }

// Path is where the issue is.
func (r *IssueRow) Path() string { return issuePath(r.R, r.Issue) }

func issuePath(r *core.Repo, i *core.Issue) string {
	k := "issues"
	if i.IsPull {
		k = "pull"
	}
	return "/" + r.Full() + "/" + k + "/" + itoa(i.Number)
}

func stateIcon(i *core.Issue, p *core.Pull) string {
	switch {
	case i.IsPull && p != nil && p.Merged():
		return "merge"
	case i.IsPull && !i.Open():
		return "pull-closed"
	case i.IsPull && p != nil && p.Draft:
		return "pull-draft"
	case i.IsPull:
		return "pull"
	case i.Open():
		return "circle-dot"
	case i.Reason == "not_planned" || i.Reason == "duplicate":
		return "circle-slash"
	}
	return "circle-check"
}

func stateTone(i *core.Issue, p *core.Pull) string {
	switch {
	case i.IsPull && p != nil && p.Merged():
		return "plum"
	case i.IsPull && !i.Open():
		return "bad"
	case i.IsPull && p != nil && p.Draft:
		return "dull"
	case i.Open():
		return "good"
	case i.Reason == "not_planned" || i.Reason == "duplicate":
		return "dull"
	}
	return "plum"
}

// issueList shows issues or pull requests of a repository.
func (w *Web) issueList(pulls bool) Handler {
	return func(p *Page) error {
		if pulls && !w.S.PullsOn(p.Repo) || !pulls && !w.S.IssuesOn(p.Repo) {
			return core.ErrNotFound
		}
		kind, tab, title := "is:issue", "issues", "Issues"
		if pulls {
			kind, tab, title = "is:pr", "pulls", "Pull requests"
		}
		q := p.Q("q")
		if !p.R.URL.Query().Has("q") {
			q = kind + " state:open"
		}
		f, err := w.S.IssueSearch(p.Ctx, q, p.Repo.ID)
		d := M{"Tab": tab, "Title": title, "Pulls": pulls, "Q": q, "Kind": kind}
		var rows []*IssueRow
		if err != nil {
			d["Bad"] = err.Error()
		} else {
			f.Repo, f.Page, f.Per = p.Repo.ID, p.Num(), 25
			if f.Pull == nil && !strings.Contains(q, "is:") && !strings.Contains(q, "type:") {
				f.Pull = &pulls
			}
			l, n, err := w.S.Issues(p.Ctx, f)
			if err != nil {
				return err
			}
			if rows, err = p.issueRows(l); err != nil {
				return err
			}
			d["Pager"] = p.pager(25, n)
			o, c := f, f
			o.State, c.State = "open", "closed"
			d["Open"], d["Closed"] = w.S.CountIssues(p.Ctx, o), w.S.CountIssues(p.Ctx, c)
			d["State"] = f.State
		}
		d["Rows"] = rows
		if d["Labels"], err = w.S.RepoLabels(p.Ctx, p.Repo.ID); err != nil {
			return err
		}
		if d["Milestones"], err = w.S.Milestones(p.Ctx, p.Repo.ID, "open"); err != nil {
			return err
		}
		d["Types"], _ = w.S.IssueTypes(p.Ctx, p.Repo.OwnerID)
		if p.User != nil {
			d["People"], _ = w.S.Collaborators(p.Ctx, p.Repo, "all")
		}
		if !pulls && p.Num() == 1 && !p.R.URL.Query().Has("q") {
			l, _ := db.Many[core.Issue](p.Ctx, w.S.DB, "WHERE t.repo_id=? AND t.pinned=1 ORDER BY t.updated_at DESC LIMIT 3", p.Repo.ID)
			d["Pinned"], _ = p.issueRows(l)
		}
		return p.Render("issues/list", d)
	}
}

// Filter changes one part of the search that a list shows.
func (p *Page) Filter(q, key, val string) string {
	s := core.ParseQuery(q)
	var out []string
	done := false
	for _, x := range s.Parts {
		if x.Key == "" {
			continue
		}
		t := x.Key + ":" + quote(x.Value)
		if x.Not {
			t = "-" + t
		}
		same := x.Key == key || key == "state" && (x.Key == "is" && (x.Value == "open" || x.Value == "closed" || x.Value == "merged")) || (key == "assignee" || key == "label" || key == "milestone") && x.Key == "no" && x.Value == key
		if same && key == "label" && !strings.EqualFold(x.Value, val) {
			same = false // several labels go together
		}
		if same {
			if !done && val != "" && !(key == "label" && strings.EqualFold(x.Value, val)) {
				out = append(out, key+":"+quote(val))
			}
			done = true
			continue
		}
		out = append(out, t)
	}
	if !done && val != "" {
		out = append(out, key+":"+quote(val))
	}
	if t := s.Text(); t != "" {
		out = append(out, t)
	}
	return p.R.URL.EscapedPath() + "?q=" + url.QueryEscape(strings.Join(out, " "))
}

// Has reports whether a search has a part.
func (p *Page) Has(q, key, val string) bool {
	for _, x := range core.ParseQuery(q).Parts {
		if x.Key == key && strings.EqualFold(strings.TrimPrefix(x.Value, "@"), strings.TrimPrefix(val, "@")) {
			return true
		}
	}
	return false
}

func quote(s string) string {
	if strings.ContainsAny(s, " \t:") {
		return `"` + s + `"`
	}
	return s
}

// mute says whether the viewer may write something, and why not.
func (p *Page) mute(d M, err error) {
	d["MayTalk"] = p.User != nil && err == nil
	if p.User != nil && err != nil && !p.Repo.Archived {
		d["Mute"] = err.Error()
	}
}

func (w *Web) issueNew(p *Page) error {
	if err := w.S.MayTalk(p.Ctx, p.Repo, nil); err != nil && p.User != nil {
		return err // before anything is written
	}
	l, links, blank := w.S.IssueTemplates(p.Ctx, p.Repo)
	name := p.Q("template")
	var t *core.IssueTemplate
	for _, x := range l {
		if x.File == name || strings.TrimSuffix(x.File, ".md") == name {
			t = x
		}
	}
	d := M{"Tab": "issues", "Title": "New issue", "T": t, "Values": p.R.URL.Query()}
	if strings.HasSuffix(p.R.URL.Path, "/choose") && (len(l) > 0 || len(links) > 0) || t == nil && !blank && len(l) > 0 && p.Q("title") == "" {
		d["Templates"], d["Links"], d["Blank"] = l, links, blank
		return p.Render("issues/choose", d)
	}
	title, body := p.Q("title"), p.Q("body")
	if t != nil {
		if title == "" {
			title = t.Title
		}
		if body == "" {
			body = t.Body
		}
	}
	d["TitleText"], d["Body"] = title, body
	if n := p.Q("parent"); n != "" {
		d["Parent"] = n
	}
	if err := p.sidebarChoices(d); err != nil {
		return err
	}
	var labels, people []string
	if t != nil {
		labels, people = t.Labels, t.Assignees
	}
	if s := p.Q("labels"); s != "" {
		labels = append(labels, strings.Split(s, ",")...)
	}
	if s := p.Q("assignees"); s != "" {
		people = append(people, strings.Split(s, ",")...)
	}
	d["PickLabels"], d["PickPeople"], d["PickMilestone"], d["PickType"] = labels, people, p.Q("milestone"), p.Q("type")
	return p.Render("issues/new", d)
}

// sidebarChoices loads what can be picked for an issue.
func (p *Page) sidebarChoices(d M) (err error) {
	if d["AllLabels"], err = p.S.RepoLabels(p.Ctx, p.Repo.ID); err != nil {
		return err
	}
	if p.Can("triage") {
		var l []*core.User
		if l, err = p.S.Collaborators(p.Ctx, p.Repo, "all"); err != nil {
			return err
		}
		if !slices.ContainsFunc(l, func(u *core.User) bool { return u.ID == p.User.ID }) {
			l = append([]*core.User{p.User}, l...)
		}
		d["AllPeople"] = l
		if d["AllMilestones"], err = p.S.Milestones(p.Ctx, p.Repo.ID, "open"); err != nil {
			return err
		}
		if d["AllTypes"], err = p.S.IssueTypes(p.Ctx, p.Repo.OwnerID); err != nil {
			return err
		}
		if !p.Off("projects") {
			a, _ := p.S.Projects(p.Ctx, p.Repo.OwnerID, nil)
			d["AllProjects"] = slices.DeleteFunc(a, func(x *core.Project) bool { return x.Closed })
		}
	}
	return nil
}

func (w *Web) issueCreate(p *Page) error {
	n := core.NewIssue{Title: p.F("title"), Body: p.Text("body"), Labels: p.Fs("labels"), Assignees: p.Fs("assignees"), Milestone: p.FN("milestone"), Type: p.F("type")}
	if f := p.F("template"); f != "" {
		l, _, _ := w.S.IssueTemplates(p.Ctx, p.Repo)
		for _, t := range l {
			if t.File != f {
				continue
			}
			if t.Form() {
				b, err := t.FillForm(func(k string) []string { return p.Fs("form." + k) })
				if err != nil {
					return err
				}
				n.Body = b
			}
			if p.Role < core.Triage {
				// The template's own labels apply for everybody.
				n.Labels, n.Assignees, n.Type = t.Labels, t.Assignees, t.Type
			}
		}
	}
	if x := p.FN("parent"); x > 0 {
		i, err := w.S.IssueByNumber(p.Ctx, p.Repo, x)
		if err != nil {
			return err
		}
		n.Parent = i
	}
	i, err := w.S.CreateIssue(p.Ctx, p.Repo, n)
	if err != nil {
		return err
	}
	for _, id := range p.Fs("projects") {
		if x, err := w.S.ProjectByID(p.Ctx, whole(id)); err == nil {
			w.S.AddItem(p.Ctx, x, i, "", "")
		}
	}
	return p.Go(issuePath(p.Repo, i))
}

// Entry is one thing in a conversation.
type Entry struct {
	At      int64
	ID      int64
	Kind    string // said, event, review, commits
	S       *Said
	E       *core.IssueEvent
	By      *core.User
	Icon    string
	Tone    string
	User    *core.User // whom the event is about
	Team    *core.Team
	Project *core.Project
	Labels  []M // added and removed together
	Issue   *IssueRow
	Version *core.PullVersion
	Commits []*CommitView
	Review  *core.Review
	Threads []*ThreadView
	Same    int // repeats that were folded
}

var eventIcons = map[string][2]string{
	"closed": {"circle-check", "plum"}, "reopened": {"circle-dot", "good"}, "merged": {"merge", "plum"}, "labeled": {"label", ""}, "unlabeled": {"label", ""}, "assigned": {"user-plus", ""}, "unassigned": {"user", ""},
	"milestoned": {"milestone", ""}, "demilestoned": {"milestone", ""}, "renamed": {"edit", ""}, "locked": {"lock", ""}, "unlocked": {"unlock", ""}, "pinned": {"pin", ""}, "unpinned": {"pin-off", ""},
	"cross-referenced": {"link", ""}, "referenced": {"commit", ""}, "head_ref_deleted": {"branch", ""}, "head_ref_restored": {"branch", ""}, "head_ref_force_pushed": {"redo", "wait"}, "base_ref_changed": {"branch", ""},
	"review_requested": {"eye", ""}, "review_request_removed": {"eye-off", ""}, "review_dismissed": {"circle-x", "bad"}, "ready_for_review": {"pull", "good"}, "convert_to_draft": {"pull-draft", ""},
	"added_to_merge_queue": {"queue", "wait"}, "removed_from_merge_queue": {"queue", ""}, "auto_merge_enabled": {"merge", "good"}, "auto_merge_disabled": {"merge", ""}, "transferred": {"arrow-right", ""},
	"sub_issue_added": {"sub", ""}, "sub_issue_removed": {"sub", ""}, "parent_issue_added": {"layers", ""}, "parent_issue_removed": {"layers", ""}, "blocked_by_added": {"ban", "bad"}, "blocked_by_removed": {"ban", ""}, "blocking_added": {"ban", ""}, "blocking_removed": {"ban", ""},
	"issue_type_added": {"box", ""}, "issue_type_removed": {"box", ""}, "issue_type_changed": {"box", ""}, "added_to_project_v2": {"table", ""}, "removed_from_project_v2": {"table", ""}, "connected": {"branch", ""}, "deployed": {"rocket", "good"}, "marked_as_duplicate": {"copy", ""}, "converted_to_discussion": {"discussion", ""}, "converted_from_draft": {"circle-dot", ""},
}

// talk puts comments and events into one line of time.
func (p *Page) talk(i *core.Issue, pull *core.Pull) ([]*Entry, error) {
	s := p.S
	cs, err := s.IssueComments(p.Ctx, i, 0)
	if err != nil {
		return nil, err
	}
	said, err := p.comments("comment", cs)
	if err != nil {
		return nil, err
	}
	var out []*Entry
	for _, x := range said {
		out = append(out, &Entry{At: x.At, ID: x.ID, Kind: "said", S: x, By: x.By})
	}
	evs, err := db.Many[core.IssueEvent](p.Ctx, s.DB, "WHERE t.issue_id=? ORDER BY t.id", i.ID)
	if err != nil {
		return nil, err
	}
	for _, e := range evs {
		if pull != nil && pull.Merged() && e.CommitID == pull.MergeID && e.Event != "merged" {
			continue // the merge says it all
		}
		if x := p.event(i, e); x != nil {
			if n := len(out); n > 0 && x.Labels != nil {
				if l := out[n-1]; l.Labels != nil && l.By == x.By && x.At-l.At < 120 {
					l.Labels = append(l.Labels, x.Labels...)
					continue
				}
			}
			out = append(out, x)
		}
	}
	if pull != nil {
		if out, err = p.pullTalk(i, pull, out); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].At < out[b].At })
	// Labels that changed within a moment belong together.
	var l []*Entry
	for _, x := range out {
		if n := len(l); n > 0 && x.Labels != nil && l[n-1].Labels != nil && l[n-1].By == x.By && x.At-l[n-1].At < 120 {
			l[n-1].Labels = append(l[n-1].Labels, x.Labels...)
			continue
		}
		l = append(l, x)
	}
	return l, nil
}

func (p *Page) event(i *core.Issue, e *core.IssueEvent) *Entry {
	switch e.Event {
	case "reviewed", "mentioned", "subscribed", "unsubscribed", "commented", "committed":
		return nil
	}
	x := &Entry{At: e.CreatedAt, ID: e.ID, Kind: "event", E: e, By: p.U(e.ActorID)}
	ic, ok := eventIcons[e.Event]
	if !ok {
		ic = [2]string{"circle", ""}
	}
	x.Icon, x.Tone = ic[0], ic[1]
	if e.Event == "closed" && (i.IsPull || i.Reason != "completed" && i.Reason != "") {
		if x.Icon = "circle-slash"; i.IsPull {
			x.Icon, x.Tone = "pull-closed", "bad"
		}
	}
	if n := e.Num("assignee"); n != 0 {
		x.User = p.U(n)
	}
	if n := e.Num("reviewer"); n != 0 {
		x.User = p.U(n)
	}
	if n := e.Num("team"); n != 0 {
		x.Team, _ = db.One[core.Team](p.Ctx, p.S.DB, "WHERE t.id=?", n)
	}
	if n := e.Num("project"); n != 0 {
		var err error
		if x.Project, err = p.S.ProjectByID(p.Ctx, n); err != nil {
			return nil // gone, or not for the person who looks
		}
	}
	if m, ok := e.Data.V["label"].(map[string]any); ok {
		n, _ := m["name"].(string)
		c, _ := m["color"].(string)
		x.Labels = []M{{"L": &core.Label{Name: n, Color: c}, "On": e.Event == "labeled"}}
	}
	id := e.Num("issue")
	if e.Event == "cross-referenced" {
		id = e.Num("source")
	}
	if id != 0 {
		o, r, err := p.S.IssueByID(p.Ctx, id)
		if err != nil || p.S.Need(p.Ctx, r, core.Read, "") != nil {
			return nil
		}
		l, err := p.issueRows([]*core.Issue{o})
		if err != nil {
			return nil
		}
		x.Issue = l[0]
	}
	if e.Event == "referenced" && e.Num("repo") != 0 && e.Num("repo") != i.RepoID {
		r, err := p.S.RepoByID(p.Ctx, e.Num("repo"))
		if err != nil || p.S.Need(p.Ctx, r, core.Read, "") != nil {
			return nil
		}
	}
	if e.CommitID != "" && (e.Event == "referenced" || e.Event == "closed" || e.Event == "merged") {
		if c, err := p.S.Git(p.Repo).Commit(e.CommitID); err == nil {
			x.Commits = []*CommitView{{Commit: c}}
		} else if e.Event == "referenced" {
			return nil
		}
	}
	return x
}

func (w *Web) issueView(p *Page) error {
	i, err := w.S.IssueByNumber(p.Ctx, p.Repo, p.N("n"))
	if err != nil {
		if _, e := w.S.Discussion(p.Ctx, p.Repo, p.N("n")); e == nil {
			return p.Go(p.Path("/discussions/%d", p.N("n")))
		}
		if i, r, e := w.S.MovedIssue(p.Ctx, p.Repo, p.N("n")); e == nil {
			return p.Go(issuePath(r, i))
		}
		return core.ErrNotFound
	}
	if i.IsPull {
		return p.Go(issuePath(p.Repo, i))
	}
	w.S.Seen(p.Ctx, "Issue", i.ID)
	d, err := p.issueData(i, nil)
	if err != nil {
		return err
	}
	if d["Talk"], err = p.talk(i, nil); err != nil {
		return err
	}
	return p.Render("issues/view", d)
}

// issueData is what the pages of issues and pull requests share.
func (p *Page) issueData(i *core.Issue, pull *core.Pull) (M, error) {
	s := p.S
	rows, err := p.issueRows([]*core.Issue{i})
	if err != nil {
		return nil, err
	}
	re, err := s.ReactionCounts(p.Ctx, "issue", i.ID)
	if err != nil {
		return nil, err
	}
	kind := "issues"
	if i.IsPull {
		kind = "pulls"
	}
	d := M{"Tab": kind, "Title": i.Title + " · #" + itoa(i.Number), "I": rows[0], "Path": issuePath(p.Repo, i), "EditTitle": p.Q("edit") == "title"}
	first := &Said{Kind: "issue", ID: i.ID, Anchor: "issue-" + itoa(i.ID), By: p.U(i.AuthorID), Body: i.Body, At: i.CreatedAt, Edited: i.EditedAt, Reacts: re[i.ID], Save: issuePath(p.Repo, i) + "/edit", Verb: "opened this", Open: p.Q("edit") == "body"}
	d["First"] = p.say(first)
	if err := p.sidebarChoices(d); err != nil {
		return nil, err
	}
	if !i.IsPull {
		subs, err := s.SubIssues(p.Ctx, i.ID)
		if err != nil {
			return nil, err
		}
		if d["Subs"], err = p.issueRows(subs); err != nil {
			return nil, err
		}
		if i.ParentID != 0 {
			if o, r, err := s.IssueByID(p.Ctx, i.ParentID); err == nil && s.Need(p.Ctx, r, core.Read, "") == nil {
				l, _ := p.issueRows([]*core.Issue{o})
				d["Parent"] = l[0]
			}
		}
		for k, side := range map[string]string{"BlockedBy": "from", "Blocking": "to"} {
			l, err := s.Linked(p.Ctx, "blocks", side, i.ID)
			if err != nil {
				return nil, err
			}
			if d[k], err = p.issueRows(l); err != nil {
				return nil, err
			}
		}
		// Pull requests that will close it, and branches made for it.
		var ps []*core.Issue
		seen := map[int64]bool{}
		evs, _ := db.Many[core.IssueEvent](p.Ctx, s.DB, "WHERE t.issue_id=? AND t.event IN ('cross-referenced','connected') ORDER BY t.id", i.ID)
		var branches []string
		for _, e := range evs {
			if b := e.Str("branch"); b != "" {
				if _, err := s.Git(p.Repo).Branch(b); err != nil {
					b = s.BranchNow(p.Ctx, p.Repo, b)
				}
				if b != "" && !slices.Contains(branches, b) {
					branches = append(branches, b)
				}
				continue
			}
			if on, _ := e.Data.V["closes"].(bool); on && !seen[e.Num("source")] {
				seen[e.Num("source")] = true
				if o, r, err := s.IssueByID(p.Ctx, e.Num("source")); err == nil && s.Need(p.Ctx, r, core.Read, "") == nil {
					ps = append(ps, o)
				}
			}
		}
		if d["Fixers"], err = p.issueRows(ps); err != nil {
			return nil, err
		}
		d["LinkedBranches"], d["BranchName"] = branches, branchFor(i)
	}
	items, projects := s.IssueProjects(p.Ctx, i.ID)
	var pl []M
	for _, x := range items {
		m := M{"Item": x, "Project": projects[x.ProjectID]}
		if fs, err := s.ProjectFields(p.Ctx, x.ProjectID); err == nil {
			for _, f := range fs {
				if f.Name == "Status" {
					m["Status"], m["Field"] = x.Value(f), f
				}
			}
		}
		pl = append(pl, m)
	}
	d["Projects"] = pl
	if p.User != nil {
		d["Sub"], d["SubWhy"] = s.Subscription(p.Ctx, p.User.ID, "issue", i.ID)
	}
	d["Taking"] = p.taking(i)
	p.mute(d, s.MayTalk(p.Ctx, p.Repo, i))
	d["CanEdit"] = p.User != nil && !p.Repo.Archived && (p.Role >= core.Write || i.AuthorID == p.User.ID)
	d["Replies"] = p.replies()
	return d, nil
}

// branchFor suggests the name of a branch for an issue.
func branchFor(i *core.Issue) string {
	s := itoa(i.Number)
	for _, w := range strings.Split(core.Slug(i.Title), "-") {
		if w != "" && len([]rune(s+w)) < 60 {
			s += "-" + w
		}
	}
	return s
}

func (p *Page) replies() []*core.Reply {
	if p.User == nil {
		return nil
	}
	l, _ := db.Many[core.Reply](p.Ctx, p.S.DB, "WHERE t.user_id=? ORDER BY t.title", p.User.ID)
	return l
}

// taking lists the people in a conversation.
func (p *Page) taking(i *core.Issue) []*core.User {
	ids, _ := db.Vals[int64](p.Ctx, p.S.DB, `SELECT author_id FROM comments WHERE subject_id=? AND kind IN ('issue','review') AND pending=0
		UNION SELECT author_id FROM reviews WHERE issue_id=? AND state<>'PENDING' UNION SELECT user_id FROM issue_assignees WHERE issue_id=? LIMIT 40`, i.ID, i.ID, i.ID)
	out := []*core.User{p.U(i.AuthorID)}
	for _, id := range ids {
		if id != i.AuthorID {
			out = append(out, p.U(id))
		}
	}
	return out
}

func (w *Web) theIssue(p *Page) (*core.Issue, error) {
	return w.S.IssueByNumber(p.Ctx, p.Repo, p.N("n"))
}

func (w *Web) issueAct(p *Page) error {
	i, err := w.theIssue(p)
	if err != nil {
		return err
	}
	s, r := w.S, p.Repo
	switch p.V("act") {
	case "comment":
		body := strings.TrimSpace(p.Text("body"))
		do := p.F("do")
		if body != "" || do == "" {
			if _, err := s.AddComment(p.Ctx, r, i, body); err != nil {
				return err
			}
		}
		switch do {
		case "close":
			err = s.SetState(p.Ctx, r, i, "closed", "completed")
		case "not_planned", "duplicate":
			err = s.SetState(p.Ctx, r, i, "closed", do)
		case "reopen":
			err = s.SetState(p.Ctx, r, i, "open", "")
		}
	case "edit":
		var title, body *string
		if p.R.Form.Has("title") || p.F("title") != "" {
			t := p.F("title")
			title = &t
		}
		if n := p.F("task"); n != "" {
			b, ok := markup.Tick(i.Body, int(p.FN("task")), p.On("on"))
			if !ok {
				return core.Bad(409, "The text has changed in the meantime.")
			}
			body = &b
		} else if p.R.Form.Has("body") {
			b := p.Text("body")
			body = &b
		}
		err = s.EditIssue(p.Ctx, r, i, title, body)
	case "labels":
		err = s.ChangeLabels(p.Ctx, r, i, p.Fs("labels"), "set")
	case "assignees":
		if p.F("me") != "" {
			err = s.ChangeAssignees(p.Ctx, r, i, []string{p.User.Login}, "add")
		} else {
			err = s.ChangeAssignees(p.Ctx, r, i, p.Fs("assignees"), "set")
		}
	case "milestone":
		err = s.SetMilestone(p.Ctx, r, i, p.FN("milestone"))
	case "type":
		err = s.SetType(p.Ctx, r, i, p.F("type"))
	case "projects":
		want := map[int64]bool{}
		for _, x := range p.Fs("projects") {
			want[whole(x)] = true
		}
		items, projects := s.IssueProjects(p.Ctx, i.ID)
		for _, x := range items {
			if !want[x.ProjectID] {
				if err := s.DeleteItem(p.Ctx, projects[x.ProjectID], x); err != nil {
					return err
				}
			}
			delete(want, x.ProjectID)
		}
		for id := range want {
			x, err := s.ProjectByID(p.Ctx, id)
			if err != nil {
				return err
			}
			if _, err := s.AddItem(p.Ctx, x, i, "", ""); err != nil {
				return err
			}
		}
	case "status":
		x, pr, err := s.ItemByID(p.Ctx, p.FN("item"))
		if err != nil {
			return err
		}
		fs, err := s.ProjectFields(p.Ctx, pr.ID)
		if err != nil {
			return err
		}
		for _, f := range fs {
			if f.Name == "Status" {
				if err := s.SetItem(p.Ctx, pr, x, f, p.F("status")); err != nil {
					return err
				}
			}
		}
	case "lock":
		err = s.LockIssue(p.Ctx, r, i, p.On("on"), p.F("reason"))
	case "pin":
		err = s.PinIssue(p.Ctx, r, i, p.On("on"))
	case "subscribe":
		m := "subscribed"
		if !p.On("on") {
			m = "ignored"
		}
		err = s.SetSubscription(p.Ctx, "issue", i.ID, m)
	case "sub":
		o, err := p.findIssue(p.F("issue"))
		if err != nil {
			return err
		}
		if p.F("remove") != "" {
			err = s.RemoveSubIssue(p.Ctx, i, o)
		} else {
			err = s.AddSubIssue(p.Ctx, i, o, true)
		}
		if err != nil {
			return err
		}
	case "link":
		o, err := p.findIssue(p.F("issue"))
		if err != nil {
			return err
		}
		from, to := o, i
		if p.F("kind") == "blocking" {
			from, to = i, o
		}
		if err := s.Link(p.Ctx, "blocks", from, to, p.F("remove") == ""); err != nil {
			return err
		}
	case "branch":
		n := p.F("name")
		if err := s.LinkBranch(p.Ctx, i, r, n, p.F("from")); err != nil {
			return err
		}
		return p.Go(p.Link("tree", n, ""), "Created "+n+" for this issue.")
	case "transfer":
		a, b, _ := strings.Cut(p.F("to"), "/")
		if b == "" {
			a, b = r.Owner.Login, a
		}
		to, err := s.Repo(p.Ctx, a, b, core.Triage, "")
		if err != nil {
			return core.Invalid("Issue", "to", "missing", "There is no repository %s that you can move this to.", p.F("to"))
		}
		if err := s.TransferIssue(p.Ctx, r, i, to); err != nil {
			return err
		}
		i, _, err = s.IssueByID(p.Ctx, i.ID)
		if err != nil {
			return err
		}
		return p.Go(issuePath(to, i), "Moved here from "+r.Full()+".")
	case "discussion":
		x, err := s.IssueToDiscussion(p.Ctx, r, i, p.FN("category"))
		if err != nil {
			return err
		}
		return p.Go(p.Path("/discussions/%d", x.Number))
	case "delete":
		if err := s.DeleteIssue(p.Ctx, r, i); err != nil {
			return err
		}
		return p.Go(p.Path("/issues"), "Deleted #"+itoa(i.Number)+".")
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(issuePath(r, i))
}

// findIssue reads "#12", "12", "owner/repo#12" or an address.
func (p *Page) findIssue(s string) (*core.Issue, error) {
	bad := core.Invalid("Issue", "issue", "missing", "There is no issue %q.", s)
	r := p.Repo
	s = strings.TrimPrefix(strings.TrimSpace(s), p.S.Cfg.Instance.URL+"/")
	name, num, ok := strings.Cut(s, "#")
	if !ok {
		name, num = "", s
		if l := strings.Split(s, "/"); len(l) == 4 {
			name, num = l[0]+"/"+l[1], l[3]
		}
	}
	if name != "" {
		a, b, _ := strings.Cut(name, "/")
		var err error
		if r, err = p.S.Repo(p.Ctx, a, b, core.Read, ""); err != nil {
			return nil, bad
		}
	}
	i, err := p.S.IssueByNumber(p.Ctx, r, whole(num))
	if err != nil {
		return nil, bad
	}
	return i, nil
}

// bulk changes many issues at once.
func (w *Web) bulk(p *Page) error {
	l := p.Fs("n")
	if len(l) == 0 {
		return core.Bad(422, "Tick some of the list first.")
	}
	for _, n := range l {
		i, err := w.S.IssueByNumber(p.Ctx, p.Repo, whole(n))
		if err != nil {
			return err
		}
		if x := p.F("state"); x != "" {
			why := "completed"
			if x == "not_planned" {
				x, why = "closed", x
			}
			err = w.S.SetState(p.Ctx, p.Repo, i, x, why)
		}
		if x := p.F("label"); x != "" && err == nil {
			err = w.S.ChangeLabels(p.Ctx, p.Repo, i, []string{x}, "add")
		}
		if x := p.F("assignee"); x != "" && err == nil {
			err = w.S.ChangeAssignees(p.Ctx, p.Repo, i, []string{x}, "add")
		}
		if x := p.F("milestone"); x != "" && err == nil {
			err = w.S.SetMilestone(p.Ctx, p.Repo, i, whole(x))
		}
		if err != nil {
			return err
		}
	}
	return p.Back(Plural(len(l), "item", "items") + " changed.")
}

// Labels and milestones.

func (w *Web) labels(p *Page) error {
	l, err := w.S.RepoLabels(p.Ctx, p.Repo.ID)
	if err != nil {
		return err
	}
	q := strings.ToLower(p.Q("q"))
	n, _ := w.S.DB.Pairs(p.Ctx, "SELECT x.label_id, COUNT(*) FROM issue_labels x JOIN issues i ON i.id=x.issue_id WHERE i.repo_id=? AND i.state='open' GROUP BY x.label_id", p.Repo.ID)
	var out []M
	for _, x := range l {
		if q == "" || strings.Contains(x.Lower, q) || strings.Contains(strings.ToLower(x.Desc), q) {
			out = append(out, M{"L": x, "N": n[x.ID]})
		}
	}
	return p.Render("issues/labels", M{"Tab": "issues", "Rows": out, "Title": "Labels", "Q": p.Q("q"), "Fresh": randomColor()})
}

func randomColor() string {
	l := []string{"0b7a75", "7b2d8b", "c4571b", "2f6fb0", "a8641f", "3d8b40", "b23a48", "5a5f9e", "8a7a1f", "4f7d86"}
	return l[int(db.Now())%len(l)]
}

func (w *Web) labelView(p *Page) error {
	if !w.S.IssuesOn(p.Repo) {
		return p.Go(p.Path("/pulls?q=%s", url.QueryEscape("state:open label:"+quote(p.V("name")))))
	}
	return p.Go(p.Path("/issues?q=%s", url.QueryEscape("state:open label:"+quote(p.V("name")))))
}

func (w *Web) labelSave(p *Page) error {
	l := &core.Label{RepoID: p.Repo.ID}
	if n := p.F("was"); n != "" {
		x, err := w.S.Label(p.Ctx, p.Repo.ID, n)
		if err != nil {
			return err
		}
		if p.F("do") == "delete" {
			if err := w.S.DeleteLabel(p.Ctx, p.Repo, x); err != nil {
				return err
			}
			return p.Go(p.Path("/labels"), "Deleted the label "+n+".")
		}
		l = x
	}
	l.Name, l.Color, l.Desc = p.F("name"), strings.TrimPrefix(p.F("color"), "#"), p.F("description")
	if err := w.S.SaveLabel(p.Ctx, p.Repo, l); err != nil {
		return err
	}
	return p.Go(p.Path("/labels"))
}

func (w *Web) milestones(p *Page) error {
	st := p.Q("state")
	if st != "closed" {
		st = "open"
	}
	l, err := w.S.Milestones(p.Ctx, p.Repo.ID, "all")
	if err != nil {
		return err
	}
	var out []*core.Milestone
	n := map[string]int{}
	for _, m := range l {
		n[m.State]++
		if m.State == st {
			out = append(out, m)
		}
	}
	return p.Render("issues/milestones", M{"Tab": "issues", "Rows": out, "State": st, "Open": n["open"], "Closed": n["closed"], "Title": "Milestones"})
}

func (w *Web) milestone(p *Page) error {
	m, err := w.S.Milestone(p.Ctx, p.Repo.ID, p.N("n"))
	if err != nil {
		return core.ErrNotFound
	}
	st := p.Q("state")
	if st != "closed" {
		st = "open"
	}
	l, n, err := w.S.Issues(p.Ctx, core.IssueFilter{Repo: p.Repo.ID, State: st, Milestone: itoa(m.Number), Page: p.Num(), Per: 50})
	if err != nil {
		return err
	}
	rows, err := p.issueRows(l)
	if err != nil {
		return err
	}
	return p.Render("issues/milestone", M{"Tab": "issues", "Mile": m, "Rows": rows, "State": st, "Pager": p.pager(50, n), "Title": m.Title})
}

func (w *Web) milestoneForm(p *Page) error {
	d := M{"Tab": "issues", "Title": "New milestone"}
	if p.V("n") != "" {
		m, err := w.S.Milestone(p.Ctx, p.Repo.ID, p.N("n"))
		if err != nil {
			return core.ErrNotFound
		}
		d["Mile"], d["Title"] = m, "Edit "+m.Title
	}
	return p.Render("issues/milestone-form", d)
}

func (w *Web) milestoneSave(p *Page) error {
	m := &core.Milestone{RepoID: p.Repo.ID, State: "open"}
	if p.V("n") != "" {
		x, err := w.S.Milestone(p.Ctx, p.Repo.ID, p.N("n"))
		if err != nil {
			return core.ErrNotFound
		}
		m = x
	}
	switch p.F("do") {
	case "close":
		m.State = "closed"
	case "reopen":
		m.State = "open"
	case "delete":
		if err := w.S.DeleteMilestone(p.Ctx, p.Repo, m); err != nil {
			return err
		}
		return p.Go(p.Path("/milestones"), "Deleted "+m.Title+".")
	default:
		m.Title, m.Desc, m.DueOn = p.F("title"), p.Text("description"), core.ParseTime(p.F("due"))
	}
	if err := w.S.SaveMilestone(p.Ctx, p.Repo, m); err != nil {
		return err
	}
	return p.Go(p.Path("/milestone/%d", m.Number))
}
