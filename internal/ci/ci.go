// Package ci runs workflows: it decides which ones an event starts, puts
// their jobs in order, hands them to runners, and keeps logs, artifacts and
// caches. It is a component and can be left out.
package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/web"
)

// M is a JSON object.
type M = map[string]any

// App is the name that checks of workflows carry.
const App = "ci"

// CI is the component.
type CI struct {
	S   *core.Service
	A   *api.API
	Web *web.Web

	// Publish puts an artifact on the web as the site of a repository. The
	// component for sites fills it in.
	Publish func(ctx context.Context, r *core.Repo, run *core.Run, a *core.Artifact) (string, error)
	// SiteURL tells where that site is.
	SiteURL func(ctx context.Context, r *core.Repo) string

	mu      sync.Mutex
	news    chan struct{} // closed when a job is ready
	stop    context.CancelFunc
	ctx     context.Context
	wg      sync.WaitGroup
	running map[int64]context.CancelFunc // jobs of the built-in runner
	held    atomic.Bool
	busy    int
	oidc    *issuer
}

// New connects the component to an instance.
func New(s *core.Service, a *api.API, w *web.Web) (*CI, error) {
	c := &CI{S: s, A: a, Web: w, news: make(chan struct{}), running: map[int64]context.CancelFunc{}}
	c.ctx, c.stop = context.WithCancel(context.Background())
	s.On(c.event)
	s.Handle("ci-advance", c.advanceTask)
	s.Handle("ci-launch", c.launchTask)
	s.Handle("ci-clock", c.clock)
	s.Handle("ci-tidy", c.tidy)
	bg := context.Background()
	s.Later(bg, "ci-clock", "clock", nil, 5*time.Second)
	s.Later(bg, "ci-tidy", "tidy", nil, 2*time.Minute)
	c.rest()
	if w != nil {
		c.pages()
	}
	c.recover()
	return c, nil
}

// Close stops the built-in runner. Its jobs are told to stop.
func (c *CI) Close() {
	c.stop()
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func (c *CI) log() *slog.Logger { return c.S.Log }

// On reports whether workflows run in a repository.
func (c *CI) On(r *core.Repo) bool {
	return c.S.Cfg.Components.CI && !r.Settings.V.NoCI && !r.Archived && r.Mirror.V == nil
}

// url is the address of the server as jobs see it.
func (c *CI) url() string {
	if u := c.S.Cfg.CI.URL; u != "" {
		return strings.TrimSuffix(u, "/")
	}
	u := c.S.Cfg.Instance.URL
	if x, err := url.Parse(u); err == nil && c.S.Cfg.CI.Runner == "docker" && (x.Hostname() == "localhost" || strings.HasPrefix(x.Hostname(), "127.")) {
		// In a container, localhost is the container.
		x.Host = strings.Replace(x.Host, x.Hostname(), "host.docker.internal", 1)
		return x.String()
	}
	return u
}

// signal wakes whoever waits for a job.
func (c *CI) signal() {
	c.mu.Lock()
	close(c.news)
	c.news = make(chan struct{})
	c.mu.Unlock()
}

func (c *CI) waitNews() <-chan struct{} { c.mu.Lock(); defer c.mu.Unlock(); return c.news }

// Dirs are where workflows live. The first that is there counts.
var Dirs = []string{".forge/workflows", ".github/workflows"}

type file struct {
	path string
	blob string
	src  []byte
}

// files lists the workflow files of a commit.
func (c *CI) files(ctx context.Context, g *git.Repo, commit string) []file {
	for _, d := range Dirs {
		l, err := g.Tree(ctx, commit, d, false)
		if err != nil {
			continue
		}
		var out []file
		for _, e := range l {
			if x := path.Ext(e.Path); e.Type != "blob" || x != ".yml" && x != ".yaml" || e.Size > 1<<20 {
				continue
			}
			o, err := g.Read(e.ID)
			if err != nil {
				continue
			}
			out = append(out, file{e.Path, e.ID, o.Data})
		}
		return out
	}
	return nil
}

// sync brings the list of workflows of a repository up to date with its
// default branch, after somebody changed that.
func (c *CI) sync(ctx context.Context, r *core.Repo, who *core.User) error {
	defer c.S.Lock(fmt.Sprintf("workflows:%d", r.ID))()
	g := c.S.Git(r)
	head, err := g.Branch(r.Branch)
	if err != nil {
		return nil
	}
	have, err := db.Many[core.Workflow](ctx, c.S.DB, "WHERE t.repo_id=?", r.ID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, f := range c.files(ctx, g, head) {
		seen[f.path] = true
		var w *core.Workflow
		for _, x := range have {
			if x.Path == f.path {
				w = x
			}
		}
		if w == nil {
			w = &core.Workflow{RepoID: r.ID, Path: f.path, State: "active", CreatedAt: db.Now()}
		}
		crons := w.Crons.V
		if w.State == "deleted" {
			w.State, crons = "active", nil
		}
		w.Error, w.Crons.V = "", nil
		p, err := flow.Read(f.src)
		if err != nil {
			w.Error = err.Error()
			w.Name = or(w.Name, f.path)
		} else {
			w.Name = or(p.Name, f.path)
			for _, t := range p.On {
				for _, x := range t.Crons {
					w.Crons.V = append(w.Crons.V, strings.TrimSpace(x.Expr+" "+x.Zone))
				}
			}
		}
		if !slices.Equal(crons, w.Crons.V) || w.NextRun == 0 {
			w.NextRun = next(w.Crons.V, time.Now())
		}
		if !slices.Equal(crons, w.Crons.V) && who != nil {
			w.CronBy = who.ID
		}
		w.UpdatedAt = db.Now()
		if w.ID == 0 {
			err = db.Insert(ctx, c.S.DB, w)
		} else {
			err = db.Save(ctx, c.S.DB, w)
		}
		if err != nil {
			return err
		}
	}
	for _, x := range have {
		if !seen[x.Path] && x.State != "deleted" {
			x.State, x.NextRun, x.UpdatedAt = "deleted", 0, db.Now()
			if err := db.Save(ctx, c.S.DB, x, "state", "next_run", "updated_at"); err != nil {
				return err
			}
		}
	}
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cron(s string) flow.Cron {
	f := strings.Fields(s)
	if len(f) < 5 {
		return flow.Cron{}
	}
	x := flow.Cron{Expr: strings.Join(f[:5], " ")}
	if len(f) > 5 {
		x.Zone = f[5]
	}
	return x
}

func next(crons []string, after time.Time) int64 {
	best := int64(0)
	for _, s := range crons {
		if t, err := cron(s).Next(after); err == nil && (best == 0 || t.Unix() < best) {
			best = t.Unix()
		}
	}
	return best
}

// clock starts what is due, and looks for jobs whose runner has gone.
func (c *CI) clock(ctx context.Context, _ *core.Task) error {
	defer c.S.Later(ctx, "ci-clock", "clock", nil, 10*time.Second)
	due, err := db.Many[core.Workflow](ctx, c.S.DB, "WHERE t.next_run>0 AND t.next_run<=? AND t.state='active' ORDER BY t.next_run LIMIT 100", db.Now())
	if err != nil {
		return err
	}
	for _, w := range due {
		at := time.Unix(w.NextRun, 0)
		w.NextRun = next(w.Crons.V, time.Now())
		db.Save(ctx, c.S.DB, w, "next_run")
		r, err := c.S.RepoByID(ctx, w.RepoID)
		if err != nil || !c.On(r) {
			continue
		}
		line := ""
		for _, s := range w.Crons.V {
			if t, err := cron(s).Next(at.Add(-time.Second)); err == nil && t.Equal(at) {
				line = cron(s).Expr
			}
		}
		if err := c.scheduled(ctx, r, w, line); err != nil {
			c.log().Warn("schedule", "repo", r.Full(), "workflow", w.Path, "error", err)
		}
	}
	return c.reap(ctx)
}

// scheduled starts a workflow whose time has come, unless nobody touched the
// repository for two months and it is public.
func (c *CI) scheduled(ctx context.Context, r *core.Repo, w *core.Workflow, line string) error {
	if !r.Private() && r.PushedAt > 0 && r.PushedAt < db.Now()-60*86400 {
		w.State = "disabled_inactivity"
		return db.Save(ctx, c.S.DB, w, "state")
	}
	head, err := c.S.Git(r).Branch(r.Branch)
	if err != nil {
		return err
	}
	// The run goes by the name of whoever set the schedule. For one that is
	// older than this record, that is whoever committed last, or the owner.
	who := c.S.UserByID(ctx, w.CronBy)
	if who.ID == 0 || who.Status != "active" {
		who = c.S.Owner(ctx, r)
		if cm, err := c.S.Git(r).Commit(head); err == nil {
			if u := c.S.UserByEmail(ctx, cm.Committer.Email); u != nil {
				who = u
			}
		}
	}
	return c.trigger(ctx, &happening{repo: r, event: "schedule", ref: "refs/heads/" + r.Branch, commit: head, branch: r.Branch, who: who, only: w.Path, payload: M{"schedule": line}})
}

// happening is something that may start workflows.
type happening struct {
	repo    *core.Repo
	event   string
	action  string
	ref     string // that the run is for
	commit  string // that the workflow files come from
	head    string // that the results belong to, if it isn't the commit
	branch  string // name to show, and what filters look at
	base    string // branch that filters of pull requests look at
	pull    *core.Pull
	issue   int64
	from    string // workflow that ran before
	who     *core.User
	payload M
	inputs  map[string]any
	only    string // path of one workflow
	paths   func() ([]string, bool)
	title   string
	chain   int       // how many workflows started each other before this
	run     *core.Run // the last run that was started
	skip    bool
}

// event looks whether anything could start, and leaves the rest to a task, so
// that nobody waits for it.
func (c *CI) event(ctx context.Context, e *core.Event) {
	r := e.Repo
	if r == nil || !c.On(r) || e.NoCI && e.Name != "repository_dispatch" && e.Name != "workflow_run" || e.Name == "workflow_job" {
		return
	}
	if e.Name == "push" && e.Push != nil && e.Push.Ref == "refs/heads/"+r.Branch && !e.Push.Deleted() {
		if err := c.sync(ctx, r, e.Sender); err != nil {
			c.log().Error("workflows", "repo", r.Full(), "error", err)
		}
	}
	if !slices.Contains(flow.Events, e.Name) && e.Name != "star" && e.Name != "workflow_dispatch" {
		return
	}
	h, err := c.describe(ctx, e)
	if err != nil && c.S.Git(r).IsEmpty(ctx) {
		return // no commit, so no workflow either
	}
	if err != nil {
		c.log().Error("workflow event", "event", e.Name, "repo", r.Full(), "error", err)
	}
	if h == nil || err != nil {
		return
	}
	c.S.Go(func() {
		if err := c.trigger(ctx, h); err != nil {
			c.log().Error("workflows", "event", e.Name, "repo", r.Full(), "error", err)
		}
	})
}

// describe works out where workflows for an event come from and what they
// run on.
func (c *CI) describe(ctx context.Context, e *core.Event) (*happening, error) {
	r := e.Repo
	g := c.S.Git(r)
	h := &happening{repo: r, event: e.Name, action: e.Action, who: e.Sender}
	if h.who == nil {
		h.who = c.S.Owner(ctx, r)
	}
	who := h.who
	if r.Private() {
		who = c.S.Owner(ctx, r)
	}
	h.payload = api.Renderer(core.As(ctx, who), c.S).Payload(e)
	main := func() error {
		h.ref, h.branch = "refs/heads/"+r.Branch, r.Branch
		var err error
		h.commit, err = g.Branch(r.Branch)
		return err
	}
	switch e.Name {
	case "push":
		p := e.Push
		if p == nil || p.Deleted() || p.Head == nil {
			return nil, nil
		}
		h.ref, h.commit, h.branch, h.title = p.Ref, p.New, git.ShortRef(p.Ref), p.Head.Title()
		h.skip = skips(p.Head.Message)
		h.paths = func() ([]string, bool) { return c.changed(ctx, g, p) }
		return h, nil
	case "create":
		if e.Push == nil {
			return nil, nil
		}
		h.ref, h.commit, h.branch = e.Push.Ref, e.Push.New, git.ShortRef(e.Push.Ref)
		return h, nil
	case "merge_group":
		h.ref, h.commit, h.branch = e.Push.Ref, e.Push.New, git.ShortRef(e.Push.Ref)
		h.base, _ = e.Extra["base_ref"].(string)
		h.base = strings.TrimPrefix(h.base, "refs/heads/")
		if e.Push.Head != nil {
			h.title = e.Push.Head.Title()
		}
		return h, nil
	case "pull_request", "pull_request_review", "pull_request_review_comment":
		p := e.Pull
		if p == nil {
			return nil, nil
		}
		h.pull, h.base, h.branch, h.title, h.issue, h.head = p, p.BaseRef, p.HeadRef, p.Issue.Title, p.Issue.ID, p.HeadID
		h.paths = func() ([]string, bool) {
			fs, err := g.Diff(ctx, p.MergeBase, p.HeadID, git.DiffOptions{StatOnly: true})
			return names(fs), err == nil
		}
		if e.Name == "pull_request" {
			// The same event runs those that ask for the trusted variant.
			t := *h
			t.event, t.head = "pull_request_target", ""
			t.ref = "refs/heads/" + r.Branch
			var err error
			if t.commit, err = g.Branch(r.Branch); err == nil {
				t.head = p.HeadID
				c.S.Go(func() {
					if err := c.trigger(ctx, &t); err != nil {
						c.log().Error("workflows", "event", t.event, "repo", r.Full(), "error", err)
					}
				})
			}
		}
		h.ref = fmt.Sprintf("refs/pull/%d/merge", p.Issue.Number)
		if p.Merged() {
			h.commit = p.MergeID
			return h, nil
		}
		c.S.Settle(ctx, r, p)
		h.commit = p.TestID
		if h.commit == "" {
			if p.Mergeable == "conflict" || !p.Issue.Open() {
				if id, err := g.RefID(h.ref); err == nil {
					h.commit = id
				}
			}
			if h.commit == "" {
				return nil, nil // it can't be merged, so there is nothing to test
			}
		}
		if cm, err := g.Commit(p.HeadID); err == nil {
			h.skip = skips(cm.Message)
		}
		return h, nil
	case "release":
		if e.Release == nil {
			return nil, nil
		}
		h.ref, h.branch, h.title = "refs/tags/"+e.Release.Tag, e.Release.Tag, or(e.Release.Name, e.Release.Tag)
		id, err := g.RefID(h.ref)
		if err != nil {
			return h, main()
		}
		if o, err := g.Resolve(id + "^{commit}"); err == nil {
			id = o
		}
		h.commit = id
		return h, nil
	case "deployment", "deployment_status":
		d := e.Deployment
		if d == nil || d.JobID != 0 {
			return nil, nil
		}
		h.ref, h.commit, h.branch = d.Ref, d.CommitID, git.ShortRef(d.Ref)
		if !strings.HasPrefix(h.ref, "refs/") {
			h.ref = "refs/heads/" + h.ref
		}
		return h, nil
	case "check_run", "check_suite":
		if e.CheckRun != nil && e.CheckRun.App == App || e.CheckSuite != nil && e.CheckSuite.App == App {
			return nil, nil // or workflows would start each other for ever
		}
	case "star":
		if e.Action != "created" {
			return nil, nil
		}
		h.event, h.action = "watch", "started"
	case "discussion", "discussion_comment":
		if e.Discussion != nil {
			h.title = e.Discussion.Title
		}
	case "issues", "issue_comment", "sub_issues", "issue_dependencies":
		if e.Issue != nil {
			h.title, h.issue = e.Issue.Title, e.Issue.ID
		}
	case "repository_dispatch":
		h.title = e.Action
	}
	return h, main()
}

var skipWords = []string{"[skip ci]", "[ci skip]", "[no ci]", "[skip actions]", "[actions skip]"}

func skips(m string) bool {
	return slices.ContainsFunc(skipWords, func(w string) bool { return strings.Contains(m, w) }) || strings.HasSuffix(strings.TrimSpace(m), "\nskip-checks: true") || strings.HasSuffix(strings.TrimSpace(m), "\nskip-checks:true")
}

func names(l []*git.FileDiff) []string {
	var out []string
	for _, f := range l {
		out = append(out, f.Path())
	}
	return out
}

func (c *CI) changed(ctx context.Context, g *git.Repo, p *core.Push) ([]string, bool) {
	old := p.Old
	if p.Created() {
		if len(p.Commits) == 0 {
			return nil, false
		}
		old = p.Commits[0].Parent()
		if old == "" {
			l, err := g.Tree(ctx, p.New, "", true)
			if err != nil {
				return nil, false
			}
			var out []string
			for _, e := range l {
				out = append(out, e.Path)
			}
			return out, true
		}
	}
	fs, err := g.Diff(ctx, old, p.New, git.DiffOptions{StatOnly: true})
	return names(fs), err == nil && len(fs) < 3000
}

// trigger starts every workflow that wants to know about what happened.
func (c *CI) trigger(ctx context.Context, h *happening) error {
	if h.commit == "" || h.skip && (h.event == "push" || h.event == "pull_request") {
		return nil
	}
	// The merge queue belongs to the repository, so it goes on.
	if h.event != "merge_group" && c.S.Held(ctx, h.who) {
		c.log().Info("no workflows, as whoever this comes from didn't confirm an email address", "repo", h.repo.Full(), "event", h.event, "who", h.who.Login)
		return nil
	}
	r := h.repo
	g := c.S.Git(r)
	off := map[string]bool{}
	ws, err := db.Many[core.Workflow](ctx, c.S.DB, "WHERE t.repo_id=?", r.ID)
	if err != nil {
		return err
	}
	for _, w := range ws {
		off[w.Path] = strings.HasPrefix(w.State, "disabled")
	}
	what := flow.What{Event: h.event, Action: h.action, Ref: h.ref, From: h.from, Paths: h.paths}
	switch {
	case h.base != "":
		what.Ref = "refs/heads/" + h.base
	case h.event == "workflow_run":
		what.Ref = "refs/heads/" + h.branch
	}
	var last error
	for _, f := range c.files(ctx, g, h.commit) {
		if off[f.path] && h.only == "" || h.only != "" && f.path != h.only {
			continue
		}
		w, err := flow.Read(f.src)
		if err != nil {
			// A broken file shows up as a failed run, once for each push that
			// touches it.
			if h.event == "push" && h.paths != nil {
				if l, ok := h.paths(); !ok || slices.Contains(l, f.path) {
					c.start(ctx, h, f, nil, err)
				}
			}
			last = err
			continue
		}
		if h.only != "" {
			if !slices.ContainsFunc(w.On, func(t *flow.Trigger) bool { return t.Event == h.event }) {
				last = core.Bad(422, "Workflow does not have '%s' trigger", h.event)
				continue
			}
		} else if w.Fits(what) == nil {
			continue
		}
		if _, err := c.start(ctx, h, f, w, nil); err != nil {
			last = err
			c.log().Warn("workflow", "repo", r.Full(), "path", f.path, "error", err)
		}
	}
	if h.only != "" && h.run == nil && last == nil {
		last = core.Bad(422, "No ref found with that workflow: %s isn't in %s", h.only, git.ShortRef(h.ref))
	}
	if h.only != "" {
		return last
	}
	return nil
}

// row finds the record of a workflow, or makes one.
func (c *CI) row(ctx context.Context, r *core.Repo, p, name string) (*core.Workflow, error) {
	w, err := db.One[core.Workflow](ctx, c.S.DB, "WHERE t.repo_id=? AND t.path=?", r.ID, p)
	if err == nil {
		return w, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	w = &core.Workflow{RepoID: r.ID, Path: p, Name: or(name, p), State: "active", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return w, db.Insert(ctx, c.S.DB, w)
}

// start makes a run.
func (c *CI) start(ctx context.Context, h *happening, f file, w *flow.Workflow, broken error) (*core.Run, error) {
	r := h.repo
	name := ""
	if w != nil {
		name = w.Name
	}
	row, err := c.row(ctx, r, f.path, name)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(h.payload)
	if err != nil {
		return nil, err
	}
	run := &core.Run{RepoID: r.ID, WorkflowID: row.ID, Attempt: 1, Event: h.event, Ref: h.ref, HeadBranch: h.branch, HeadID: or(h.head, h.commit), HeadRepoID: r.ID, Path: f.path, Source: string(f.src), Status: "queued",
		ActorID: h.who.ID, TriggerID: h.who.ID, Payload: string(b), IssueID: h.issue, Trusted: true, CreatedAt: db.Now(), StartedAt: db.Now(), UpdatedAt: db.Now()}
	run.Inputs.V = M{"commit": h.commit, "chain": float64(h.chain)}
	if h.inputs != nil {
		run.Inputs.V["inputs"] = h.inputs
	}
	if p := h.pull; p != nil {
		run.HeadRepoID = p.HeadRepoID
		run.Inputs.V["base"], run.Inputs.V["head"], run.Inputs.V["pull"] = p.BaseRef, p.HeadRef, p.Issue.Number
		if h.event != "pull_request_target" {
			run.Trusted = p.HeadRepoID == r.ID
			if !run.Trusted && c.needsApproval(ctx, r, h.who) {
				run.Status = "action_required"
			}
		}
	}
	run.Title = or(h.title, or(name, f.path))
	defer c.S.Lock(fmt.Sprintf("runs:%d", r.ID))()
	n, err := c.S.DB.Int(ctx, "SELECT COALESCE(MAX(number),0) FROM runs WHERE repo_id=? AND workflow_id=?", r.ID, row.ID)
	if err != nil {
		return nil, err
	}
	run.Number = n + 1
	suite := &core.CheckSuite{RepoID: r.ID, HeadBranch: h.branch, HeadID: run.HeadID, App: App, Status: "queued", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	err = c.S.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, c.S.DB, suite); err != nil {
			return err
		}
		run.SuiteID = suite.ID
		if err := db.Insert(ctx, c.S.DB, run); err != nil {
			return err
		}
		suite.RunID = run.ID
		return db.Save(ctx, c.S.DB, suite, "run_id")
	})
	if err != nil {
		return nil, err
	}
	h.run = run
	if broken == nil {
		broken = c.prepare(ctx, r, run, w)
	}
	if broken != nil {
		run.Status, run.Conclusion, run.Error = "completed", "startup_failure", broken.Error()
		suite.Status, suite.Conclusion = "completed", "startup_failure"
		db.Save(ctx, c.S.DB, suite, "status", "conclusion")
	}
	if err := db.Save(ctx, c.S.DB, run); err != nil {
		return nil, err
	}
	c.tell(ctx, r, run, "requested")
	if run.Status == "queued" {
		c.S.Later(ctx, "ci-advance", fmt.Sprint(run.ID), run.ID, 0)
	}
	if broken != nil {
		c.tell(ctx, r, run, "completed")
	}
	return run, nil
}

// needsApproval reports whether somebody has to look at a change from
// outside before it may use a runner.
func (c *CI) needsApproval(ctx context.Context, r *core.Repo, who *core.User) bool {
	if c.S.UserRole(ctx, who, r) >= core.Write {
		return false
	}
	switch r.Settings.V.ForkApproval {
	case "all_external_contributors":
		return true
	case "first_time_contributors_new_to_github":
		return who.CreatedAt > db.Now()-30*86400 && !c.S.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE p.repo_id=? AND i.author_id=? AND p.merged_at>0", r.ID, who.ID)
	}
	return !c.S.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE p.repo_id=? AND i.author_id=? AND p.merged_at>0", r.ID, who.ID)
}

// tell lets webhooks, other workflows and, at the end, people know about a run.
func (c *CI) tell(ctx context.Context, r *core.Repo, run *core.Run, action string) {
	who := c.S.UserByID(ctx, run.TriggerID)
	x := api.Renderer(core.As(ctx, c.S.Owner(ctx, r)), c.S)
	w, _ := db.ByID[core.Workflow](ctx, c.S.DB, run.WorkflowID)
	e := &core.Event{Name: "workflow_run", Action: action, Repo: r, Sender: who, Run: run, Quiet: action != "completed", Extra: M{"workflow_run": c.runJSON(x, r, run), "workflow": c.workflowJSON(x, r, w)}, NoCI: true}
	if !e.Quiet {
		e.Facts = c.facts(ctx, run)
	}
	c.S.Emit(ctx, e)
	if chain(run) < 3 {
		c.followUp(ctx, r, run, w, action, e)
	}
}

// facts sums up a run that is over for those who hear about it.
func (c *CI) facts(ctx context.Context, run *core.Run) [][2]string {
	var l [][2]string
	if run.Error != "" {
		l = append(l, [2]string{"Why", run.Error})
	}
	jobs, _ := c.jobsOf(ctx, run)
	bad := 0
	for _, j := range jobs {
		if hidden(j) && j.Data.V["error"] == nil || j.Conclusion != "failure" && j.Conclusion != "timed_out" || soft(j) {
			continue
		}
		if bad++; bad > 5 {
			continue
		}
		s := j.Name
		if e := flow.Text(j.Data.V["error"]); e != "" {
			s += ": " + e
		} else if i := slices.IndexFunc(j.Steps.V, func(s core.Step) bool { return s.Conclusion == "failure" }); i >= 0 {
			s += ", at " + j.Steps.V[i].Name
		}
		l = append(l, [2]string{"Failed job", s})
	}
	if bad > 5 {
		l = append(l, [2]string{"Failed job", fmt.Sprintf("and %d more", bad-5)})
	}
	start := map[string]string{"workflow_dispatch": "started by hand", "repository_dispatch": "call from outside", "workflow_run": "another workflow", "merge_group": "merge queue"}[run.Event]
	if n := num(run.Inputs.V, "pull"); n != 0 {
		start = fmt.Sprintf("pull request #%d", n)
	}
	return append(l, [2]string{"Commit", run.HeadID[:min(10, len(run.HeadID))] + " " + run.Title}, [2]string{"Trigger", or(start, strings.ReplaceAll(run.Event, "_", " "))})
}

func chain(r *core.Run) int { n, _ := r.Inputs.V["chain"].(float64); return int(n) }

// followUp starts workflows that wait for this one.
func (c *CI) followUp(ctx context.Context, r *core.Repo, run *core.Run, w *core.Workflow, action string, e *core.Event) {
	head, err := c.S.Git(r).Branch(r.Branch)
	if err != nil || w == nil {
		return
	}
	p := api.Renderer(core.As(ctx, c.S.Owner(ctx, r)), c.S).Payload(e)
	c.trigger(ctx, &happening{repo: r, event: "workflow_run", action: action, ref: "refs/heads/" + r.Branch, commit: head, branch: run.HeadBranch, from: w.Name, who: e.Sender, payload: p, title: run.Title, chain: chain(run) + 1})
}
