package graphql

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// Values that aren't plain records.
type (
	commit struct {
		r *core.Repo
		c *git.Commit
	}
	tree struct {
		r  *core.Repo
		id string
	}
	blob struct {
		r    *core.Repo
		id   string
		data *git.Object
	}
	tag struct {
		r *core.Repo
		t *git.Tag
	}
	treeEntry struct {
		r   *core.Repo
		x   *git.Entry
		rev string
	}
	ref struct {
		r        *core.Repo
		name, id string // full name and the object it points at
	}
	person struct{ p git.Person }

	rollup struct {
		r  *core.Repo
		id string
		l  []*core.Check
	}
	status struct {
		r *core.Repo
		s *core.Status
	}
	statuses struct {
		r  *core.Repo
		id string
		l  []*core.Status
	}
	checkRun struct {
		r *core.Repo
		c *core.CheckRun
	}
	suite struct {
		r *core.Repo
		s *core.CheckSuite
	}
	checkApp struct {
		name string
		app  *core.App
	}
	release struct {
		r *core.Repo
		x *core.Release
	}
	asset struct {
		rel *release
		f   *core.Asset
	}
	label struct {
		r *core.Repo
		l *core.Label
	}
	milestone struct {
		r *core.Repo
		m *core.Milestone
	}
	comment struct {
		r *core.Repo
		c *core.Comment
	}
	review struct {
		r *core.Repo
		v *core.Review
	}
	thread struct {
		r  *core.Repo
		t  *core.Thread
		cs []*core.Comment
	}
	request struct {
		p    *core.Pull
		who  *core.User
		team *core.Team
	}
	event struct {
		r *core.Repo
		i *core.Issue
		e *core.IssueEvent
	}
	prCommit struct {
		r *core.Repo
		p *core.Pull
		c *git.Commit
	}
	reactions struct {
		r    *core.Repo
		kind string
		id   int64
		on   any
		c    core.ReactionCount
	}
	discussion struct {
		r *core.Repo
		d *core.Discussion
	}
	category struct {
		r *core.Repo
		c *core.Category
	}
	item struct {
		p *core.Project
		x *core.ProjectItem
	}
	field struct {
		p *core.Project
		f *core.ProjectField
	}
	view struct {
		p *core.Project
		v *core.ProjectView
	}
	draft struct {
		p *core.Project
		x *core.ProjectItem
	}
	value struct {
		it *item
		f  *core.ProjectField
	}
	branchLink struct {
		r *core.Repo
		i *core.Issue
		b string
	}
	rule struct {
		r *core.Repo
		s *core.Ruleset
	}
	deployment struct {
		r *core.Repo
		d *core.Deployment
	}
	deployStatus struct {
		r *core.Repo
		s *core.DeploymentStatus
	}
	entry struct {
		r *core.Repo
		p *core.Pull
		q *core.QueueEntry
	}
	queue struct {
		r    *core.Repo
		base string
	}
	topic    string
	language string
	license  struct{ l *core.License }
)

// typeOf names the type of a value where the schema leaves it open, and gives
// the value in the form that type's fields expect.
func (e *E) typeOf(v any) (string, any) {
	switch x := v.(type) {
	case *core.User:
		switch x.Kind {
		case core.KindOrg:
			return "Organization", x
		case core.KindBot:
			return "Bot", x
		}
		return "User", x
	case *core.Team:
		return "Team", x
	case *core.Repo:
		return "Repository", x
	case *core.Issue:
		if x.IsPull {
			if p := e.pull(x); p != nil {
				return "PullRequest", p
			}
			return "", nil
		}
		return "Issue", x
	case *core.Pull:
		return "PullRequest", x
	case *commit:
		return "Commit", x
	case *tree:
		return "Tree", x
	case *blob:
		return "Blob", x
	case *tag:
		return "Tag", x
	case *ref:
		return "Ref", x
	case *status:
		return "StatusContext", x
	case *checkRun:
		return "CheckRun", x
	case *suite:
		return "CheckSuite", x
	case *rollup:
		return "StatusCheckRollup", x
	case *release:
		return "Release", x
	case *asset:
		return "ReleaseAsset", x
	case *label:
		return "Label", x
	case *milestone:
		return "Milestone", x
	case *comment:
		switch x.c.Kind {
		case core.OnReview:
			return "PullRequestReviewComment", x
		case core.OnCommit:
			return "CommitComment", x
		case core.OnDiscussion:
			return "DiscussionComment", x
		case core.OnSnippet:
			return "GistComment", x
		}
		return "IssueComment", x
	case *review:
		return "PullRequestReview", x
	case *thread:
		return "PullRequestReviewThread", x
	case *prCommit:
		return "PullRequestCommit", x
	case *request:
		return "ReviewRequest", x
	case *event:
		return eventTypes[x.e.Event], x
	case *discussion:
		return "Discussion", x
	case *category:
		return "DiscussionCategory", x
	case *core.Snippet:
		return "Gist", x
	case *core.Project:
		return "ProjectV2", x
	case *item:
		return "ProjectV2Item", x
	case *draft:
		return "DraftIssue", x
	case *view:
		return "ProjectV2View", x
	case *field:
		switch x.f.DataType {
		case "SINGLE_SELECT":
			return "ProjectV2SingleSelectField", x
		case "ITERATION":
			return "ProjectV2IterationField", x
		}
		return "ProjectV2Field", x
	case *value:
		return valueTypes[x.f.DataType], x
	case *license:
		return "License", x
	case *core.IssueType:
		return "IssueType", x
	case *core.App:
		return "App", &checkApp{x.Slug, x}
	case *deployment:
		return "Deployment", x
	case *entry:
		return "MergeQueueEntry", x
	case *rule:
		if x.s.Classic {
			return "BranchProtectionRule", x
		}
		return "RepositoryRuleset", x
	case *core.Reaction:
		return "Reaction", x
	case *branchLink:
		return "LinkedBranch", x
	case *verification:
		switch {
		case strings.Contains(x.sig, "BEGIN SSH"):
			return "SshSignature", x
		case strings.Contains(x.sig, "BEGIN PGP"):
			return "GpgSignature", x
		}
		return "UnknownSignature", x
	}
	return "", nil
}

func (e *E) web(format string, args ...any) string { return e.R.Web(format, args...) }

func esc(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// links adds the address of something as url and as resourcePath.
func links[T any](m map[string]any, f func(e *E, o T) string) map[string]any {
	m["resourcePath"] = func(e *E, o T) any { return f(e, o) }
	m["url"] = func(e *E, o T) any { return e.S.Cfg.Instance.URL + f(e, o) }
	return m
}

func (e *E) user(id int64) *core.User {
	if id == 0 {
		return nil
	}
	if u, ok := e.users[id]; ok {
		return u
	}
	u := e.S.UserByID(e.ctx, id)
	if u != nil && u.ID == 0 {
		u = nil
	}
	e.users[id] = u
	return u
}

// person gives a user, but nothing for organisations and bots, where the
// schema only has room for people.
func (e *E) human(id int64) any {
	if u := e.user(id); u != nil && u.Kind == core.KindUser {
		return u
	}
	return nil
}

// repo loads a repository that something already visible belongs to.
func (e *E) repo(id int64) *core.Repo {
	if r, ok := e.repos[id]; ok {
		return r
	}
	r, err := e.S.RepoByID(e.ctx, id)
	if err != nil {
		r = nil
	}
	e.repos[id] = r
	return r
}

// seen loads a repository if the viewer may look at it.
func (e *E) seen(id int64) *core.Repo {
	r := e.repo(id)
	if r == nil || e.S.Need(e.ctx, r, core.Read, "metadata") != nil {
		return nil
	}
	return r
}

func (e *E) pull(i *core.Issue) *core.Pull {
	if p, ok := e.pulls[i.ID]; ok {
		return p
	}
	p, err := e.S.PullOf(e.ctx, i)
	if err != nil {
		p = nil
	}
	e.pulls[i.ID] = p
	return p
}

// fill loads the code half of many pull requests at once.
func (e *E) fill(l []*core.Issue) {
	var need []*core.Issue
	for _, i := range l {
		if i.IsPull && e.pulls[i.ID] == nil {
			need = append(need, i)
		}
	}
	if len(need) == 0 {
		return
	}
	m, _ := e.S.PullsOf(e.ctx, need)
	for id, p := range m {
		e.pulls[id] = p
	}
}

// issue loads an issue or a pull request that the viewer may see.
func (e *E) issue(id int64) any {
	i, _, err := e.S.IssueByID(e.ctx, id)
	if err != nil {
		return nil
	}
	return e.asIssue(i)
}

func (e *E) asIssue(i *core.Issue) any {
	if i == nil {
		return nil
	}
	if i.IsPull {
		if p := e.pull(i); p != nil {
			return p
		}
		return nil
	}
	return i
}

func num(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func missing(id string) error {
	return fail("NOT_FOUND", "Could not resolve to a node with the global id of '%s'.", id)
}

// need checks access to the part of a repository a node is in.
func (e *E) need(r *core.Repo, perm string) bool {
	return r != nil && e.S.Need(e.ctx, r, core.Read, perm) == nil
}

func first[T any](v T, err error) any {
	if err != nil {
		return nil
	}
	return v
}

// node finds a record by its global ID. Without access it gives nothing.
func (e *E) node(id string) any {
	kind, name, ok := node.Parse(id)
	if !ok {
		return nil
	}
	n := num(name)
	ctx, d := e.ctx, e.S.DB
	parts := strings.SplitN(name, ":", 2)
	inRepo := func(repo int64, perm string) *core.Repo {
		if r := e.repo(repo); e.need(r, perm) {
			return r
		}
		return nil
	}
	switch kind {
	case "U", "O", "BOT":
		if u := e.user(n); u != nil && (kind == "U") == (u.Kind == core.KindUser) && (kind == "O") == u.IsOrg() {
			return u
		}
	case "R":
		if r := e.seen(n); r != nil {
			return r
		}
	case "I", "PR":
		if v := e.issue(n); v != nil {
			if _, pull := v.(*core.Pull); pull == (kind == "PR") {
				return v
			}
		}
	case "IC", "PRRC", "CC", "DC", "GC":
		k := map[string]string{"IC": core.OnIssue, "PRRC": core.OnReview, "CC": core.OnCommit, "DC": core.OnDiscussion, "GC": core.OnSnippet}[kind]
		if c, r, err := e.S.CommentByID(ctx, n, k); err == nil && (!c.Pending || core.From(ctx).Is(c.AuthorID)) {
			return &comment{r, c}
		}
	case "PRR":
		if v, err := db.ByID[core.Review](ctx, d, n); err == nil {
			if r := inRepo(v.RepoID, "pull_requests"); r != nil && (v.State != "PENDING" || core.From(ctx).Is(v.AuthorID)) {
				return &review{r, v}
			}
		}
	case "PRRT":
		if t, err := db.ByID[core.Thread](ctx, d, n); err == nil {
			if r := inRepo(t.RepoID, "pull_requests"); r != nil {
				cs, _ := db.Many[core.Comment](ctx, d, "WHERE t.thread_id=? AND (t.pending=0 OR t.author_id=?) ORDER BY t.id", t.ID, core.From(ctx).ID())
				return &thread{r, t, cs}
			}
		}
	case "LA":
		if l, err := db.ByID[core.Label](ctx, d, n); err == nil {
			if r := inRepo(l.RepoID, "metadata"); r != nil {
				return &label{r, l}
			}
		}
	case "MI":
		if m, err := db.ByID[core.Milestone](ctx, d, n); err == nil {
			if r := inRepo(m.RepoID, "issues"); r != nil {
				return &milestone{r, m}
			}
		}
	case "T":
		if t, err := db.ByID[core.Team](ctx, d, n); err == nil {
			if o := e.user(t.OrgID); o != nil {
				if t, err := e.S.Team(ctx, o, t.Slug); err == nil {
					return t
				}
			}
		}
	case "RE":
		if x, err := db.ByID[core.Release](ctx, d, n); err == nil {
			if r := inRepo(x.RepoID, "contents"); r != nil {
				if x, err := e.S.Release(ctx, r, n); err == nil {
					return &release{r, x}
				}
			}
		}
	case "RA":
		if f, err := db.ByID[core.Asset](ctx, d, n); err == nil {
			if r := inRepo(f.RepoID, "contents"); r != nil {
				if x, err := e.S.Release(ctx, r, f.ReleaseID); err == nil {
					return &asset{&release{r, x}, f}
				}
			}
		}
	case "SC":
		if s, err := db.ByID[core.Status](ctx, d, n); err == nil {
			if r := inRepo(s.RepoID, "statuses"); r != nil {
				return &status{r, s}
			}
		}
	case "CR":
		if c, err := db.ByID[core.CheckRun](ctx, d, n); err == nil {
			if r := inRepo(c.RepoID, "checks"); r != nil {
				return &checkRun{r, c}
			}
		}
	case "CS":
		if s, err := db.ByID[core.CheckSuite](ctx, d, n); err == nil {
			if r := inRepo(s.RepoID, "checks"); r != nil {
				return &suite{r, s}
			}
		}
	case "C", "TREE", "B", "TA", "REF", "PC":
		if len(parts) < 2 {
			return nil
		}
		r := inRepo(num(parts[0]), "contents")
		if r == nil {
			return nil
		}
		if kind == "REF" {
			if id, err := e.S.Git(r).RefID(parts[1]); err == nil {
				return &ref{r, parts[1], id}
			}
			return nil
		}
		return e.gitObject(r, parts[1])
	case "D":
		if x, err := db.ByID[core.Discussion](ctx, d, n); err == nil {
			if r := inRepo(x.RepoID, "discussions"); r != nil && e.S.DiscussionsOn(r) {
				return &discussion{r, x}
			}
		}
	case "DIC":
		if c, err := db.ByID[core.Category](ctx, d, n); err == nil {
			if r := inRepo(c.RepoID, "discussions"); r != nil {
				return &category{r, c}
			}
		}
	case "G":
		if s, err := e.S.Snippet(ctx, name); err == nil {
			return s
		}
	case "PVT":
		if p, err := e.S.ProjectByID(ctx, n); err == nil {
			return p
		}
	case "PVTI", "DI":
		if x, p, err := e.S.ItemByID(ctx, n); err == nil {
			if kind == "DI" {
				return &draft{p, x}
			}
			return &item{p, x}
		}
	case "PVTF", "PVTSSF", "PVTIF":
		if f, err := db.ByID[core.ProjectField](ctx, d, n); err == nil {
			if p, err := e.S.ProjectByID(ctx, f.ProjectID); err == nil {
				return &field{p, f}
			}
		}
	case "PVTV":
		if v, err := db.ByID[core.ProjectView](ctx, d, n); err == nil {
			if p, err := e.S.ProjectByID(ctx, v.ProjectID); err == nil {
				return &view{p, v}
			}
		}
	case "IT":
		if t, err := db.ByID[core.IssueType](ctx, d, n); err == nil {
			return t
		}
	case "LI":
		if l := core.LicenseByKey(name); l != nil {
			return &license{l}
		}
	case "DE":
		if x, err := db.ByID[core.Deployment](ctx, d, n); err == nil {
			if r := inRepo(x.RepoID, "deployments"); r != nil {
				return &deployment{r, x}
			}
		}
	case "EV":
		if x, err := db.ByID[core.IssueEvent](ctx, d, n); err == nil && eventTypes[x.Event] != "" {
			if i, r, err := e.S.IssueByID(ctx, x.IssueID); err == nil {
				return &event{r, i, x}
			}
		}
	case "A":
		if x, err := db.ByID[core.App](ctx, d, n); err == nil {
			return x
		}
	case "RRS", "BPR":
		if s, err := db.ByID[core.Ruleset](ctx, d, n); err == nil {
			if r := inRepo(s.RepoID, "administration"); r != nil {
				return &rule{r, s}
			}
		}
	case "REA":
		if x, err := db.ByID[core.Reaction](ctx, d, n); err == nil {
			return x
		}
	case "LB":
		if len(parts) == 2 {
			if i, r, err := e.S.IssueByID(ctx, num(parts[0])); err == nil {
				return &branchLink{r, i, parts[1]}
			}
		}
	}
	return nil
}

// want finds a node of a certain type for a mutation.
func want[T any](e *E, id string) (T, error) {
	v := e.node(id)
	if v != nil {
		if x, ok := v.(T); ok {
			return x, nil
		}
	}
	var zero T
	return zero, missing(id)
}

// gitObject loads an object of a repository by its ID.
func (e *E) gitObject(r *core.Repo, id string) any {
	g := e.S.Git(r)
	if len(id) != r.Format.HexLen() {
		id = e.S.MapOr(e.ctx, r, id)
	}
	o, err := g.Stat(id)
	if err != nil {
		return nil
	}
	switch o.Type {
	case "commit":
		return e.commit(r, o.ID)
	case "tree":
		return &tree{r, o.ID}
	case "blob":
		return &blob{r: r, id: o.ID}
	case "tag":
		if t, err := g.Tag(o.ID); err == nil {
			return &tag{r, t}
		}
	}
	return nil
}

func (e *E) commit(r *core.Repo, id string) any {
	if id == "" || r == nil {
		return nil
	}
	c, err := e.S.Git(r).Commit(id)
	if err != nil {
		return nil
	}
	return &commit{r, c}
}

func commits(r *core.Repo, l []*git.Commit) []*commit {
	out := make([]*commit, len(l))
	for i, c := range l {
		out[i] = &commit{r, c}
	}
	return out
}

func wrap[T, U any](l []T, f func(T) U) []U {
	out := make([]U, len(l))
	for i, x := range l {
		out[i] = f(x)
	}
	return out
}

func mapped[T, U any](f func(T) U) func([]T, int, error) ([]U, int, error) {
	return func(l []T, n int, err error) ([]U, int, error) { return wrap(l, f), n, err }
}

func dedup(l []int64) []int64 {
	slices.Sort(l)
	return slices.Compact(l)
}
