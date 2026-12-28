package ci

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/web"
)

// Row is a run in a list.
type Row struct {
	*core.Run
	W    *core.Workflow
	By   *core.User
	Pull int64
	Path string
}

func state(status, conclusion string) string {
	if status == "completed" {
		return conclusion
	}
	return status
}

// State is the state of a run in one word.
func (r *Row) State() string { return state(r.Status, r.Conclusion) }

// Live reports whether something may still change.
func (r *Row) Live() bool { return r.Status != "completed" }

// Why says what started a run.
func (r *Row) Why() string {
	switch r.Event {
	case "push":
		if strings.HasPrefix(r.Ref, "refs/tags/") {
			return "tag pushed"
		}
		return "pushed"
	case "pull_request", "pull_request_target":
		return "pull request"
	case "schedule":
		return "on schedule"
	case "workflow_dispatch":
		return "started"
	case "repository_dispatch":
		return "called from outside"
	case "workflow_run":
		return "after another workflow"
	case "merge_group":
		return "merge queue"
	}
	return strings.ReplaceAll(r.Event, "_", " ")
}

// Took is how long it ran.
func (r *Row) Took() int64 {
	if r.StartedAt == 0 {
		return 0
	}
	if r.Live() {
		return db.Now() - r.StartedAt
	}
	return r.UpdatedAt - r.StartedAt
}

func (c *CI) rowOf(p *web.Page, r *core.Run, ws map[int64]*core.Workflow) *Row {
	w := ws[r.WorkflowID]
	if w == nil {
		if w, _ = db.ByID[core.Workflow](p.Ctx, c.S.DB, r.WorkflowID); w == nil {
			w = &core.Workflow{Path: r.Path, Name: path.Base(r.Path)}
		}
		if ws != nil {
			ws[r.WorkflowID] = w
		}
	}
	by := p.U(r.TriggerID)
	if r.Event == "schedule" || r.Event == "workflow_run" {
		by = nil
	}
	return &Row{Run: r, W: w, By: by, Pull: num(r.Inputs.V, "pull"), Path: p.Path("/actions/runs/%d", r.ID)}
}

// Card is a job on the page of a run.
type Card struct {
	*core.Job
	Path  string
	Error string
	Now   bool // it is the one that is shown
	After []*Card
}

// State is the state of a job in one word.
func (j *Card) State() string { return state(j.Status, j.Conclusion) }

// Took is how long it ran.
func (j *Card) Took() int64 {
	switch {
	case j.StartedAt == 0 || j.Conclusion == "skipped":
		return 0
	case j.Status == "completed":
		return j.CompletedAt - j.StartedAt
	}
	return db.Now() - j.StartedAt
}

// Wait says what a job waits for.
func (j *Card) Wait() string {
	switch j.Status {
	case "blocked":
		return "Waits for " + strings.Join(j.Needs.V, ", ")
	case "waiting":
		return "Waits for a review of " + j.Environment
	case "pending":
		return "Waits for its turn"
	case "queued":
		return "Waits for a runner with " + strings.Join(j.Labels.V, ", ")
	}
	return ""
}

// StepView is a step on the page of a job.
type StepView struct {
	core.Step
	Log  template.HTML
	Open bool
	Cut  bool
	Next int // number of the line after what is shown
	Size int64
}

// State is the state of a step in one word.
func (s *StepView) State() string { return state(s.Status, s.Conclusion) }

// Took is how long it ran.
func (s *StepView) Took() int64 {
	if s.StartedAt == 0 || s.CompletedAt == 0 {
		return 0
	}
	return s.CompletedAt - s.StartedAt
}

func (c *CI) pages() {
	w := c.Web
	on := func(p *web.Page) bool { return p.Repo.Mirror.V == nil && (!p.Repo.Settings.V.NoCI || p.Is("admin")) }
	w.AddTab(web.Tab{Key: "actions", Name: "Workflows", Path: "/actions", Icon: "workflow", At: 40, On: on})
	get := func(pattern string, h web.Handler) { w.InRepo("GET", "/actions"+pattern, core.Read, h) }
	post := func(pattern string, h web.Handler) {
		w.InRepo("POST", "/actions"+pattern, core.Read, web.Signed(h))
	}
	get("", c.pageRuns)
	w.InRepo("POST", "/actions", core.Admin, web.Signed(func(p *web.Page) error {
		p.Repo.Settings.V.NoCI = p.F("do") != "on"
		if err := c.saveSettings(p.Ctx, p.Repo); err != nil {
			return err
		}
		return p.Go(p.Path("/actions"))
	}))
	get("/new", c.pageNew)
	get("/caches", c.pageCaches)
	post("/caches", c.postCaches)
	get("/workflows/{file}", c.pageRuns)
	post("/workflows/{file}", c.postWorkflow)
	get("/workflows/{file}/badge.svg", c.badge)
	w.InRepo("GET", "/workflows/{file}/badge.svg", core.Read, c.badge)
	get("/runs/{id}", c.pageRun)
	get("/runs/{id}/live", c.pageRun)
	get("/runs/{id}/attempts/{attempt}", c.pageRun)
	post("/runs/{id}", c.postRun)
	get("/runs/{id}/workflow", c.toFile)
	get("/runs/{id}/logs", c.sendLogs)
	get("/runs/{id}/artifacts/{artifact}", c.sendArtifact)
	get("/runs/{id}/job/{job}", c.pageJob)
	get("/runs/{id}/job/{job}/state", c.jobState)
	get("/runs/{id}/job/{job}/log.txt", c.sendLog)
	get("/runs/{id}/job/{job}/steps/{step}", c.stepLog)
	c.settingsPages()
}

func (c *CI) workflows(ctx context.Context, r *core.Repo) []*core.Workflow {
	l, _ := db.Many[core.Workflow](ctx, c.S.DB, "WHERE t.repo_id=? AND t.state<>'deleted' ORDER BY LOWER(t.name), t.id", r.ID)
	return l
}

func (c *CI) pageRuns(p *web.Page) error {
	r := p.Repo
	d := web.M{"Title": "Workflows", "Tab": "actions", "Workflows": c.workflows(p.Ctx, r)}
	q, args := "WHERE t.repo_id=?", []any{r.ID}
	if f := p.V("file"); f != "" {
		w, err := c.findWorkflow(p.Ctx, r, f)
		if err != nil {
			return err
		}
		d["W"], d["Title"], d["File"] = w, w.Name, path.Base(w.Path)
		q, args = q+" AND t.workflow_id=?", append(args, w.ID)
		if x := c.dispatch1(p.Ctx, r, w); x != nil && p.Can("write") {
			d["Inputs"] = x
		}
	}
	filter := func(name, sql string, val any) {
		if p.Q(name) != "" {
			q, args = q+" AND "+sql, append(args, val)
			d["Filtered"] = true
		}
	}
	filter("event", "t.event=?", p.Q("event"))
	filter("branch", "t.head_branch=?", p.Q("branch"))
	filter("actor", "t.actor_id IN (SELECT id FROM users WHERE lower_login=?)", strings.ToLower(p.Q("actor")))
	filter("q", "LOWER(t.title) LIKE ?", "%"+strings.ToLower(strings.NewReplacer("%", "", "_", "").Replace(p.Q("q")))+"%")
	switch s := p.Q("status"); s {
	case "":
	case "running":
		q += " AND t.status<>'completed'"
		d["Filtered"] = true
	default:
		filter("status", "t.status='completed' AND t.conclusion=?", s)
	}
	total, err := c.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM runs t "+q, args...)
	if err != nil {
		return err
	}
	const per = 30
	l, err := db.Many[core.Run](p.Ctx, c.S.DB, q+" ORDER BY t.id DESC LIMIT ? OFFSET ?", append(args, per, (p.Num()-1)*per)...)
	if err != nil {
		return err
	}
	ws := map[int64]*core.Workflow{}
	rows := []*Row{}
	for _, x := range l {
		rows = append(rows, c.rowOf(p, x, ws))
	}
	bs, _ := c.S.DB.Strs(p.Ctx, "SELECT DISTINCT head_branch FROM runs WHERE repo_id=? AND head_branch<>'' ORDER BY head_branch LIMIT 100", r.ID)
	es, _ := c.S.DB.Strs(p.Ctx, "SELECT DISTINCT event FROM runs WHERE repo_id=? ORDER BY event", r.ID)
	d["L"], d["Pager"], d["Total"], d["Branches"], d["Events"] = rows, p.Pager(per, int(total)), total, bs, es
	d["Runner"] = c.S.Cfg.CI.Runner != "" && c.S.Cfg.CI.Runner != "none" || c.S.DB.Has(p.Ctx, "SELECT 1 FROM runners WHERE (owner_id=0 AND repo_id=0) OR owner_id=? OR repo_id=?", r.OwnerID, r.ID)
	return p.Render("ci/runs", d)
}

// dispatch1 gives the questions for starting a workflow by hand, or nil when
// it can't be started so.
func (c *CI) dispatch1(ctx context.Context, r *core.Repo, w *core.Workflow) []flow.Input {
	if strings.HasPrefix(w.State, "disabled") {
		return nil
	}
	o, err := c.S.Git(r).Blob("refs/heads/"+r.Branch, w.Path)
	if err != nil {
		return nil
	}
	x, err := flow.Read(o.Data)
	if err != nil {
		return nil
	}
	for _, t := range x.On {
		if t.Event == "workflow_dispatch" {
			return append([]flow.Input{}, x.Inputs...)
		}
	}
	return nil
}

func (c *CI) postWorkflow(p *web.Page) error {
	w, err := c.findWorkflow(p.Ctx, p.Repo, p.V("file"))
	if err != nil {
		return err
	}
	to := p.Path("/actions/workflows/%s", url.PathEscape(path.Base(w.Path)))
	switch p.F("do") {
	case "enable":
		if err := c.SetState(p.Ctx, p.Repo, w, "active"); err != nil {
			return err
		}
		return p.Go(to, "The workflow is enabled.")
	case "disable":
		if err := c.SetState(p.Ctx, p.Repo, w, "disabled_manually"); err != nil {
			return err
		}
		return p.Go(to, "The workflow is disabled.")
	case "run":
		in := map[string]any{}
		for _, i := range c.dispatch1(p.Ctx, p.Repo, w) {
			if i.Type == "boolean" {
				in[i.Name] = p.On("in." + i.Name)
			} else {
				in[i.Name] = p.Text("in." + i.Name)
			}
		}
		run, err := c.Dispatch(p.Ctx, p.Repo, w, p.F("ref"), in)
		if err != nil {
			return err
		}
		if run == nil {
			return p.Go(to)
		}
		return p.Go(p.Path("/actions/runs/%d", run.ID))
	}
	return core.ErrNotFound
}

func (c *CI) pageCaches(p *web.Page) error {
	l, err := db.Many[core.Cache](p.Ctx, c.S.DB, "WHERE t.repo_id=? ORDER BY t.used_at DESC, t.id DESC", p.Repo.ID)
	if err != nil {
		return err
	}
	size := int64(0)
	for _, x := range l {
		size += x.Size
	}
	return p.Render("ci/caches", web.M{"Title": "Caches", "Tab": "actions", "Workflows": c.workflows(p.Ctx, p.Repo), "L": l, "Size": size, "Most": int64(c.S.Cfg.CI.CacheMegabytes) << 20})
}

func (c *CI) postCaches(p *web.Page) error {
	if err := c.S.Need(p.Ctx, p.Repo, core.Write, "actions"); err != nil {
		return err
	}
	x, err := db.ByID[core.Cache](p.Ctx, c.S.DB, p.FN("id"))
	if err != nil || x.RepoID != p.Repo.ID {
		return core.ErrNotFound
	}
	c.dropCache(p.Ctx, x)
	return p.Go(p.Path("/actions/caches"), "The cache was deleted.")
}

func (c *CI) theRun(p *web.Page) (*core.Run, error) {
	run, err := c.findRun(p.Ctx, p.Repo, p.N("id"))
	if err != nil {
		return nil, err
	}
	if n := p.N("attempt"); n != 0 {
		return c.attempt(p.Ctx, run, n)
	}
	return run, nil
}

// cards prepares the jobs of a run, and puts them into columns by what they
// wait for.
func (c *CI) cards(p *web.Page, run *core.Run) (l []*Card, waves [][]*Card, err error) {
	js, err := c.jobsOf(p.Ctx, run)
	if err != nil {
		return nil, nil, err
	}
	depth := map[int64]int{}
	deepest := func(parent int64, key string) int {
		n := -1
		for _, j := range js {
			if j.Key == key && parentOf(j) == parent {
				n = max(n, depth[j.ID])
				for _, k := range js {
					if parentOf(k) == j.ID {
						n = max(n, depth[k.ID])
					}
				}
			}
		}
		return n
	}
	// Later jobs may come first in the file, so go over them until it settles.
	for range len(js) + 1 {
		same := true
		for _, j := range js {
			n := depth[parentOf(j)]
			for _, k := range j.Needs.V {
				n = max(n, deepest(parentOf(j), k)+1)
			}
			if n != depth[j.ID] && n <= len(js) {
				depth[j.ID], same = n, false
			}
		}
		if same {
			break
		}
	}
	all := slices.Clone(js)
	kids := func(id int64) (l []*core.Job) {
		for _, j := range all {
			if parentOf(j) == id {
				l = append(l, j)
			}
		}
		return l
	}
	// ends are the jobs that one waits for: those of a workflow that is called
	// are its last ones.
	var ends func(parent int64, key string) []*core.Job
	ends = func(parent int64, key string) (l []*core.Job) {
		for _, j := range all {
			if j.Key != key || parentOf(j) != parent {
				continue
			}
			inner := kids(j.ID)
			if len(inner) == 0 {
				l = append(l, j)
			}
			for _, k := range inner {
				if !slices.ContainsFunc(inner, func(o *core.Job) bool { return slices.Contains(o.Needs.V, k.Key) }) {
					l = append(l, ends(j.ID, k.Key)...)
				}
			}
		}
		return l
	}
	byID, shown := map[int64]*core.Job{}, map[int64]*Card{}
	for _, j := range all {
		byID[j.ID] = j
	}
	for _, j := range c.visible(js) {
		x := &Card{Job: j, Path: p.Path("/actions/runs/%d/job/%d", run.ID, j.ID), Error: flow.Text(j.Data.V["error"]), Now: p.N("job") == j.ID}
		l = append(l, x)
		for len(waves) <= depth[j.ID] {
			waves = append(waves, nil)
		}
		waves[depth[j.ID]] = append(waves[depth[j.ID]], x)
		shown[j.ID] = x
	}
	for _, x := range l {
		j := x.Job
		for len(j.Needs.V) == 0 && byID[parentOf(j)] != nil { // the first ones wait for what their caller waits for
			j = byID[parentOf(j)]
		}
		for _, k := range j.Needs.V {
			for _, o := range ends(parentOf(j), k) {
				if y := shown[o.ID]; y != nil && !slices.Contains(x.After, y) {
					x.After = append(x.After, y)
				}
			}
		}
	}
	return l, slices.DeleteFunc(waves, func(w []*Card) bool { return len(w) == 0 }), nil
}

func (c *CI) runData(p *web.Page, run *core.Run) (web.M, error) {
	l, waves, err := c.cards(p, run)
	if err != nil {
		return nil, err
	}
	row := c.rowOf(p, run, nil)
	now, err := db.ByID[core.Run](p.Ctx, c.S.DB, run.ID)
	if err != nil {
		return nil, err
	}
	d := web.M{"Title": run.Title, "Tab": "actions", "R": row, "Jobs": l, "Waves": waves, "Latest": now.Attempt, "Write": p.Can("write") && c.On(p.Repo)}
	d["Failed"] = slices.ContainsFunc(l, func(j *Card) bool { return Failed(j.Job) })
	if run.Status == "action_required" {
		d["Approve"] = true
	}
	return d, nil
}

func (c *CI) pageRun(p *web.Page) error {
	run, err := c.theRun(p)
	if err != nil {
		return err
	}
	d, err := c.runData(p, run)
	if err != nil {
		return err
	}
	as, err := c.artifactsOf(p.Ctx, run.ID)
	if err != nil {
		return err
	}
	d["Artifacts"] = as
	if es := c.Gates(p.Ctx, p.Repo, run); len(es) > 0 {
		type gate struct {
			E   *core.Environment
			May bool
		}
		var l []gate
		any := false
		for _, e := range es {
			g := gate{e, c.MayGate(p.Ctx, p.Repo, run, e, p.User)}
			any = any || g.May
			l = append(l, g)
		}
		d["Gates"], d["MayGate"] = l, any
	}
	js, err := c.jobsOf(p.Ctx, run)
	if err != nil {
		return err
	}
	var said []web.M
	for _, j := range js {
		if ok, is := j.Data.V["approved"].(bool); is {
			x := web.M{"By": p.U(num(j.Data.V, "reviewer")), "OK": ok, "Env": j.Environment, "Text": flow.Text(j.Data.V["review"])}
			if !slices.ContainsFunc(said, func(y web.M) bool { return y["Env"] == x["Env"] }) {
				said = append(said, x)
			}
		}
	}
	d["Decided"] = said
	type note struct {
		Job *Card
		core.Annotation
	}
	type sum struct {
		Job  *Card
		Text string
	}
	var notes []note
	var sums []sum
	for _, j := range d["Jobs"].([]*Card) {
		if k, err := db.ByID[core.CheckRun](p.Ctx, c.S.DB, j.ID); err == nil {
			for _, a := range k.Annotations.V {
				if len(notes) < 100 {
					notes = append(notes, note{j, a})
				}
			}
		}
		if s := flow.Text(j.Data.V["summary"]); s != "" {
			sums = append(sums, sum{j, s})
		}
	}
	d["Notes"], d["Sums"] = notes, sums
	if strings.HasSuffix(p.R.URL.Path, "/live") {
		return p.Partial("ci/run", "run-live", d)
	}
	c.S.Seen(p.Ctx, "CheckSuite", run.SuiteID)
	return p.Render("ci/run", d)
}

func (c *CI) postRun(p *web.Page) error {
	run, err := c.findRun(p.Ctx, p.Repo, p.N("id"))
	if err != nil {
		return err
	}
	to := p.Path("/actions/runs/%d", run.ID)
	debug, say := p.On("debug"), ""
	switch p.F("do") {
	case "rerun":
		say, err = "All jobs are running again.", c.Rerun(p.Ctx, p.Repo, run, nil, debug)
	case "failed":
		say, err = "The failed jobs are running again.", c.Rerun(p.Ctx, p.Repo, run, Failed, debug)
	case "job":
		j, _, e := c.findJob(p.Ctx, p.Repo, p.FN("job"))
		if e != nil {
			return e
		}
		say, err = "The job is running again.", c.Rerun(p.Ctx, p.Repo, run, One(j), debug)
	case "cancel":
		if err = c.Cancel(p.Ctx, p.Repo, run); err == nil {
			return p.Go(to, "The run is being cancelled.")
		}
	case "approve":
		say, err = "Approved. The run starts now.", c.Approve(p.Ctx, p.Repo, run)
	case "let", "refuse":
		var ids []int64
		for _, s := range p.Fs("env") {
			n, _ := strconv.ParseInt(s, 10, 64)
			ids = append(ids, n)
		}
		if len(ids) == 0 {
			return core.Bad(422, "Pick an environment.")
		}
		if say = "The deployment is approved."; p.F("do") == "refuse" {
			say = "The deployment is rejected."
		}
		err = c.Gate(p.Ctx, p.Repo, run, ids, p.F("do") == "let", p.Text("comment"))
	case "delete":
		if err := c.S.Need(p.Ctx, p.Repo, core.Write, "actions"); err != nil {
			return err
		}
		if err := c.deleteRun(p.Ctx, run); err != nil {
			return err
		}
		return p.Go(p.Path("/actions"), "The run was deleted.")
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(to, say)
}

func (c *CI) toFile(p *web.Page) error {
	run, err := c.theRun(p)
	if err != nil {
		return err
	}
	return p.Go(p.Link("blob", run.HeadID, run.Path))
}

func (c *CI) sendLogs(p *web.Page) error {
	run, err := c.theRun(p)
	if err != nil {
		return err
	}
	js, err := c.jobsOf(p.Ctx, run)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := c.zipLogs(p.Ctx, c.visible(js), &b); err != nil {
		return err
	}
	return p.Send(fmt.Sprintf("logs-%d.zip", run.ID), "application/zip", int64(b.Len()), &b, true)
}

func (c *CI) sendArtifact(p *web.Page) error {
	a, err := db.ByID[core.Artifact](p.Ctx, c.S.DB, p.N("artifact"))
	if err != nil || a.RepoID != p.Repo.ID || a.RunID != p.N("id") {
		return core.ErrNotFound
	}
	return c.SendArtifact(p.Ctx, p.W, p.R, a)
}

func (c *CI) theJob(p *web.Page) (*core.Job, *core.Run, error) {
	j, run, err := c.findJob(p.Ctx, p.Repo, p.N("job"))
	if err == nil && run.ID != p.N("id") {
		err = core.ErrNotFound
	}
	return j, run, err
}

// How much of the log of a step a page shows.
const shown = 1 << 20

func (c *CI) part(p *web.Page, j *core.Job, s core.Step) *StepView {
	v := &StepView{Step: s, Next: 1}
	b, err := c.Log(p.Ctx, j, s.Number, 0)
	if err != nil {
		return v
	}
	v.Size = int64(len(b))
	first := 1
	if len(b) > shown {
		at := len(b) - shown
		if i := bytes.IndexByte(b[at:], '\n'); i >= 0 {
			at += i + 1
		}
		first += bytes.Count(b[:at], []byte("\n"))
		b, v.Cut = b[at:], true
	}
	if s.Status != "completed" {
		// The last line may still grow.
		b = b[:bytes.LastIndexByte(b, '\n')+1]
		v.Size = int64(len(b))
	}
	v.Log, v.Next = view(b, s.Number, first, true)
	return v
}

func (c *CI) pageJob(p *web.Page) error {
	j, run, err := c.theJob(p)
	if err != nil {
		return err
	}
	if run, err = c.attempt(p.Ctx, run, j.Attempt); err != nil {
		return err
	}
	d, err := c.runData(p, run)
	if err != nil {
		return err
	}
	var steps []*StepView
	open := p.N("open")
	if s := p.Q("step"); s != "" {
		open, _ = strconv.ParseInt(s, 10, 64)
	} else {
		for _, s := range j.Steps.V {
			if s.Status == "in_progress" || s.Conclusion == "failure" && open == 0 {
				open = int64(s.Number)
			}
		}
	}
	for _, s := range j.Steps.V {
		if int64(s.Number) == open {
			v := c.part(p, j, s)
			v.Open = true
			steps = append(steps, v)
		} else {
			steps = append(steps, &StepView{Step: s, Next: 1})
		}
	}
	x := &Card{Job: j, Path: p.Path("/actions/runs/%d/job/%d", run.ID, j.ID), Error: flow.Text(j.Data.V["error"]), Now: true}
	d["J"], d["Steps"], d["Title"], d["Doing"] = x, steps, j.Name+" · "+run.Title, j.Status != "completed"
	if s := flow.Text(j.Data.V["env_url"]); s != "" {
		d["EnvURL"] = s
	}
	c.S.Seen(p.Ctx, "CheckSuite", run.SuiteID)
	return p.Render("ci/job", d)
}

// jobState is asked again and again while a job runs.
func (c *CI) jobState(p *web.Page) error {
	j, _, err := c.theJob(p)
	if err != nil {
		return err
	}
	l := []web.M{}
	for _, s := range j.Steps.V {
		v := &StepView{Step: s}
		l = append(l, web.M{"n": s.Number, "name": s.Name, "state": v.State(), "took": v.Took()})
	}
	return p.JSON(200, web.M{"state": state(j.Status, j.Conclusion), "done": j.Status == "completed", "steps": l})
}

// stepLog gives the lines of one step as a piece of a page: all of them, or
// those from an offset on.
func (c *CI) stepLog(p *web.Page) error {
	j, _, err := c.theJob(p)
	if err != nil {
		return err
	}
	n := int(p.N("step"))
	i := slices.IndexFunc(j.Steps.V, func(s core.Step) bool { return s.Number == n })
	if i < 0 {
		return core.ErrNotFound
	}
	from, _ := strconv.ParseInt(p.Q("from"), 10, 64)
	v := &StepView{Step: j.Steps.V[i]}
	if from <= 0 {
		v = c.part(p, j, j.Steps.V[i])
	} else {
		line, _ := strconv.Atoi(p.Q("line"))
		b, err := c.Log(p.Ctx, j, n, from)
		if err != nil && err != ErrNoLog {
			return err
		}
		b = b[:bytes.LastIndexByte(b, '\n')+1]
		v.Log, v.Next = view(b, n, max(1, line), false)
		v.Size = from + int64(len(b))
	}
	p.W.Header().Set("X-From", strconv.FormatInt(v.Size, 10))
	p.W.Header().Set("X-Line", strconv.Itoa(v.Next))
	return p.Partial("ci/job", "step-log", web.M{"S": v, "Path": p.Path("/actions/runs/%d/job/%d", j.RunID, j.ID)})
}

func (c *CI) sendLog(p *web.Page) error {
	j, _, err := c.theJob(p)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := c.WholeLog(p.Ctx, j, &b); err != nil {
		return err
	}
	return p.Send(fmt.Sprintf("job-%d.txt", j.ID), "text/plain; charset=utf-8", int64(b.Len()), &b, false)
}

// badge is the little picture that shows how a workflow is doing.
func (c *CI) badge(p *web.Page) error {
	w, err := c.findWorkflow(p.Ctx, p.Repo, p.V("file"))
	if err != nil {
		for _, x := range c.workflows(p.Ctx, p.Repo) {
			if x.Name == p.V("file") {
				w, err = x, nil
			}
		}
		if err != nil {
			return err
		}
	}
	q, args := "WHERE t.workflow_id=? AND t.status='completed' AND t.conclusion NOT IN ('skipped','cancelled')", []any{w.ID}
	if b := p.Q("branch"); b != "" {
		q, args = q+" AND t.head_branch=?", append(args, b)
	} else if p.Q("event") == "" {
		q, args = q+" AND t.head_branch=?", append(args, p.Repo.Branch)
	}
	if e := p.Q("event"); e != "" {
		q, args = q+" AND t.event=?", append(args, e)
	}
	word, color := "no runs", "#64726b"
	if r, err := db.One[core.Run](p.Ctx, c.S.DB, q+" ORDER BY t.id DESC LIMIT 1", args...); err == nil {
		if word, color = "failing", "#b23a24"; r.Conclusion == "success" {
			word, color = "passing", "#1f7a45"
		}
	}
	p.W.Header().Set("Cache-Control", "no-cache")
	name := w.Name
	if r := []rune(name); len(r) > 60 {
		name = string(r[:59]) + "…"
	}
	a, b := 16+len([]rune(name))*7, 16+len(word)*7
	name = template.HTMLEscapeString(name)
	s := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="20" role="img" aria-label="%s: %s"><title>%s: %s</title><clipPath id="c"><rect width="%d" height="20" rx="4"/></clipPath><g clip-path="url(#c)"><rect width="%d" height="20" fill="#12302a"/><rect x="%d" width="%d" height="20" fill="%s"/></g><g fill="#fff" font-family="Verdana,DejaVu Sans,sans-serif" font-size="11" text-anchor="middle"><text x="%d" y="14" textLength="%d">%s</text><text x="%d" y="14" textLength="%d">%s</text></g></svg>`,
		a+b, name, word, name, word, a+b, a, a, b, color, a/2, a-16, name, a+b/2, b-16, word)
	return p.Send(w.Name+".svg", "image/svg+xml", int64(len(s)), strings.NewReader(s), false)
}

// Starter is a workflow to begin with.
type Starter struct{ Name, About, File, Text string }

func (s Starter) Href(p *web.Page) string {
	return p.Path("/new/%s/%s", url.PathEscape(p.Repo.Branch), Dirs[0]) + "?" + url.Values{"filename": {s.File}, "value": {strings.ReplaceAll(s.Text, "$BRANCH", p.Repo.Branch)}}.Encode()
}

func (c *CI) pageNew(p *web.Page) error {
	return p.Render("ci/new", web.M{"Title": "New workflow", "Tab": "actions", "Workflows": c.workflows(p.Ctx, p.Repo), "L": starters})
}

var _ = git.ShortRef
