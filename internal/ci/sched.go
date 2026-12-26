package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// spec is what a job keeps of the file it came from.
type spec struct {
	Job      *flow.Job         `json:"job"`
	Env      any               `json:"env,omitempty"`
	Defaults flow.Defaults     `json:"defaults"`
	Perms    map[string]string `json:"perms,omitempty"` // of the workflow, nil if it says nothing
	Cache    string            `json:"cache,omitempty"`
	File     string            `json:"file"`
	Ref      string            `json:"ref,omitempty"` // of the file, if it comes from another repository
	Src      string            `json:"src,omitempty"` // likewise: owner/name
}

func specOf(j *core.Job) *spec {
	s := &spec{}
	json.Unmarshal([]byte(j.Spec), s)
	if s.Job == nil {
		s.Job = &flow.Job{ID: j.Key}
	}
	return s
}

// prepare reads what the workflow says about the whole run and makes its jobs.
func (c *CI) prepare(ctx context.Context, r *core.Repo, run *core.Run, w *flow.Workflow) error {
	in, err := inputs(w.Inputs, object(run.Inputs.V["inputs"]), run.Event == "workflow_dispatch")
	if err != nil {
		return err
	}
	run.Inputs.V["inputs"] = in
	e := c.env(ctx, r, run, nil, nil)
	if w.RunName != "" {
		t, err := flow.Fill(w.RunName, e)
		if err != nil {
			return fmt.Errorf("run-name: %w", err)
		}
		if t = strings.TrimSpace(t); t != "" {
			run.Title = t
		}
	}
	if w.Concurrency != nil {
		g, err := flow.Fill(w.Concurrency.Group, e)
		if err != nil {
			return fmt.Errorf("concurrency: %w", err)
		}
		x, err := flow.Deep(w.Concurrency.Cancel, e)
		if err != nil {
			return fmt.Errorf("concurrency: %w", err)
		}
		run.Concurrency, run.CancelRunning = strings.ToLower(g), flow.Truth(x)
	}
	return c.addJobs(ctx, run, nil, w, run.Path, "", "")
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		m = M{}
	}
	return m
}

// inputs checks what was given and adds what is left out.
func inputs(want []flow.Input, have map[string]any, strict bool) (map[string]any, error) {
	out := M{}
	for _, i := range want {
		v, ok := flow.Get(have, i.Name)
		if !ok || v == nil || v == "" && i.Type != "string" {
			if i.Required && i.Default == nil && strict {
				return nil, core.Bad(422, "Required input '%s' not provided", i.Name)
			}
			v = i.Default
		}
		switch i.Type {
		case "boolean":
			v = v == true || strings.EqualFold(flow.Text(v), "true")
		case "number":
			v = flow.Number(v)
			if v != v {
				return nil, core.Bad(422, "The input '%s' has to be a number", i.Name)
			}
		case "choice":
			v = flow.Text(v)
			if v == "" && len(i.Options) > 0 {
				v = i.Options[0]
			}
			if !slices.Contains(i.Options, v.(string)) {
				return nil, core.Bad(422, "Provided value '%s' for input '%s' not in the list of allowed values", v, i.Name)
			}
		default:
			v = flow.Text(v)
		}
		out[i.Name] = v
	}
	if strict {
		for k := range have {
			if _, ok := flow.Get(out, k); !ok {
				return nil, core.Bad(422, "Unexpected inputs provided: [%q]", k)
			}
		}
	}
	return out, nil
}

func (c *CI) addJobs(ctx context.Context, run *core.Run, parent *core.Job, w *flow.Workflow, file, src, ref string) error {
	for _, j := range w.Jobs {
		b, err := json.Marshal(&spec{Job: j, Env: w.Env, Defaults: w.Defaults, Perms: w.Permissions, Cache: or(j.CacheMode, w.CacheMode), File: file, Src: src, Ref: ref})
		if err != nil {
			return err
		}
		x := &core.Job{RunID: run.ID, RepoID: run.RepoID, Attempt: run.Attempt, Key: j.ID, Name: or(j.Name, j.ID), Status: "blocked", Spec: string(b), CreatedAt: db.Now(), Data: core.Data{V: M{}}}
		x.Needs.V = j.Needs
		if strings.Contains(x.Name, "${{") {
			x.Name = j.ID
		}
		if parent != nil {
			x.Name = parent.Name + " / " + x.Name
			x.Data.V["parent"] = float64(parent.ID)
		}
		if err := c.S.AddJob(ctx, x); err != nil {
			return err
		}
	}
	return nil
}

func num(m map[string]any, k string) int64 {
	switch v := m[k].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

func parentOf(j *core.Job) int64 { return num(j.Data.V, "parent") }

// github builds the context of that name for a run.
func (c *CI) github(ctx context.Context, r *core.Repo, run *core.Run) map[string]any {
	owner := c.S.Owner(ctx, r)
	actor, by := c.S.UserByID(ctx, run.ActorID), c.S.UserByID(ctx, run.TriggerID)
	kind := "branch"
	if strings.HasPrefix(run.Ref, "refs/tags/") {
		kind = "tag"
	}
	var ev any
	json.Unmarshal([]byte(run.Payload), &ev)
	pub, u := c.S.Cfg.Instance.URL, c.url()
	name := run.Path
	if w, err := db.ByID[core.Workflow](ctx, c.S.DB, run.WorkflowID); err == nil {
		name = w.Name
	}
	commit := flow.Text(run.Inputs.V["commit"])
	g := M{
		"actor": actor.Login, "actor_id": fmt.Sprint(actor.ID), "triggering_actor": by.Login, "api_url": u + "/api/v3", "graphql_url": u + "/api/graphql", "server_url": u,
		"base_ref": flow.Text(run.Inputs.V["base"]), "head_ref": flow.Text(run.Inputs.V["head"]), "event": ev, "event_name": run.Event,
		"ref": run.Ref, "ref_name": strings.TrimPrefix(git.ShortRef(run.Ref), "refs/"), "ref_type": kind, "ref_protected": kind == "branch" && c.S.Protected(ctx, r, git.ShortRef(run.Ref)), "sha": commit,
		"repository": r.Full(), "repository_id": fmt.Sprint(r.ID), "repository_owner": owner.Login, "repository_owner_id": fmt.Sprint(owner.ID), "repositoryUrl": strings.Replace(pub, "http", "git", 1) + "/" + r.Full() + ".git", "repository_visibility": r.Visibility,
		"run_id": fmt.Sprint(run.ID), "run_number": fmt.Sprint(run.Number), "run_attempt": fmt.Sprint(run.Attempt), "retention_days": fmt.Sprint(c.S.Cfg.CI.ArtifactDays), "secret_source": map[bool]string{true: "Actions", false: "None"}[run.Trusted],
		"workflow": name, "workflow_ref": r.Full() + "/" + run.Path + "@" + run.Ref, "workflow_sha": commit,
	}
	if c.SiteURL != nil {
		g["pages_url"] = c.SiteURL(ctx, r)
	}
	return g
}

// env is what expressions see that the server works out. The job may be nil.
func (c *CI) env(ctx context.Context, r *core.Repo, run *core.Run, j *core.Job, more map[string]any) *flow.Env {
	var github, vars map[string]any
	return &flow.Env{Context: func(n string) (any, bool) {
		if v, ok := more[n]; ok {
			return v, true
		}
		switch n {
		case "github", "forge":
			if github == nil {
				github = c.github(ctx, r, run)
			}
			return github, true
		case "inputs":
			return c.inputsOf(ctx, run, j), true
		case "vars":
			if vars == nil {
				vars = M{}
				for k, v := range c.values(ctx, r, "variable", "") {
					vars[k] = v
				}
			}
			return vars, true
		}
		return nil, false
	}, Status: map[string]func() bool{}}
}

func (c *CI) inputsOf(ctx context.Context, run *core.Run, j *core.Job) map[string]any {
	if j != nil {
		if p := parentOf(j); p != 0 {
			if x, err := db.ByID[core.Job](ctx, c.S.DB, p); err == nil {
				return object(object(x.Data.V["call"])["inputs"])
			}
		}
	}
	return object(run.Inputs.V["inputs"])
}

func (c *CI) advanceTask(ctx context.Context, t *core.Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	return c.advance(ctx, id)
}

func (c *CI) jobsOf(ctx context.Context, run *core.Run) ([]*core.Job, error) {
	return db.Many[core.Job](ctx, c.S.DB, "WHERE t.run_id=? AND t.attempt=? ORDER BY t.id", run.ID, run.Attempt)
}

// advance moves a run on as far as it can go right now.
func (c *CI) advance(ctx context.Context, id int64) error {
	unlock := c.S.Lock(fmt.Sprintf("run:%d", id))
	defer unlock()
	run, err := db.ByID[core.Run](ctx, c.S.DB, id)
	if err != nil {
		return nil
	}
	if run.Status == "completed" || run.Status == "action_required" {
		return nil
	}
	r, err := c.S.RepoByID(ctx, run.RepoID)
	if err != nil {
		return nil
	}
	if run.Concurrency != "" && (run.Status == "queued" || run.Status == "pending") {
		free, err := c.turn(ctx, run)
		if err != nil {
			return err
		}
		if !free {
			if run.Status != "pending" {
				run.Status = "pending"
				db.Save(ctx, c.S.DB, run, "status")
			}
			return nil
		}
	}
	jobs, err := c.jobsOf(ctx, run)
	if err != nil {
		return err
	}
	x := &wave{c: c, ctx: ctx, r: r, run: run, jobs: jobs}
	for x.again = true; x.again; {
		x.again = false
		for _, j := range slices.Clone(x.jobs) {
			if err := x.look(j); err != nil {
				return err
			}
		}
	}
	if x.ready {
		c.dispatch(ctx, r, run)
	}
	return x.sum()
}

// turn reports whether a run may start, as far as its group is concerned. A
// newer run takes the place of others that wait, and may stop the one that is
// running.
func (c *CI) turn(ctx context.Context, run *core.Run) (bool, error) {
	defer c.S.Lock(fmt.Sprintf("group:%d", run.RepoID))()
	l, err := db.Many[core.Run](ctx, c.S.DB, "WHERE t.repo_id=? AND t.concurrency=? AND t.id<>? AND t.status IN ('queued','pending','in_progress','waiting') ORDER BY t.id", run.RepoID, run.Concurrency, run.ID)
	if err != nil {
		return false, err
	}
	free := true
	for _, x := range l {
		started := x.Status == "in_progress" || x.Status == "waiting"
		switch {
		case started && !run.CancelRunning:
			free = false
		case started:
			free = false
			c.S.Go(func() {
				c.cancel(context.WithoutCancel(ctx), x.ID, false, "A newer run of the same group replaced this one.")
			})
		case x.ID < run.ID:
			c.S.Go(func() {
				c.cancel(context.WithoutCancel(ctx), x.ID, false, "A newer run of the same group replaced this one.")
			})
		default:
			free = false // a newer one is waiting already
		}
	}
	return free, nil
}

// wave is one pass over the jobs of a run.
type wave struct {
	c     *CI
	ctx   context.Context
	r     *core.Repo
	run   *core.Run
	jobs  []*core.Job
	again bool
	ready bool
}

func done(j *core.Job) bool { return j.Status == "completed" }

func hidden(j *core.Job) bool { return j.Data.V["call"] != nil }

// group gives the jobs that a name under needs: stands for.
func (x *wave) group(parent int64, key string) []*core.Job {
	var out []*core.Job
	for _, j := range x.jobs {
		if j.Key == key && parentOf(j) == parent {
			out = append(out, j)
		}
	}
	return out
}

func soft(j *core.Job) bool { return j.Data.V["soft"] == true }

// result sums up a group for needs.
func result(l []*core.Job) string {
	r := "success"
	skipped := 0
	for _, j := range l {
		switch {
		case j.Conclusion == "skipped":
			skipped++
		case j.Conclusion == "cancelled" && r != "failure":
			r = "cancelled"
		case j.Conclusion == "failure" && !soft(j):
			r = "failure"
		}
	}
	if skipped == len(l) && r == "success" {
		return "skipped"
	}
	return r
}

func (x *wave) finish(j *core.Job, conclusion string) error {
	j.Status, j.Conclusion, j.CompletedAt = "completed", conclusion, db.Now()
	if j.StartedAt == 0 {
		j.StartedAt = j.CompletedAt
	}
	x.again = true
	if err := db.Save(x.ctx, x.c.S.DB, j); err != nil {
		return err
	}
	return x.c.check(x.ctx, x.r, x.run, j, nil)
}

func (x *wave) broken(j *core.Job, what string, err error) error {
	j.Data.V["error"] = strings.TrimPrefix(what+": "+err.Error(), ": ")
	return x.finish(j, "failure")
}

// look moves one job on.
func (x *wave) look(j *core.Job) error {
	c, ctx := x.c, x.ctx
	switch j.Status {
	case "in_progress":
		if !hidden(j) {
			return nil
		}
		return x.called(j)
	case "waiting":
		return x.gate(j)
	case "pending":
		return x.queue(j)
	case "blocked":
	default:
		return nil
	}
	// Everything it needs has to be over.
	parent := parentOf(j)
	needs := M{}
	failed, lost := false, false
	seen := map[string]bool{}
	var walk func(keys []string, direct bool) bool
	walk = func(keys []string, direct bool) bool {
		for _, k := range keys {
			g := x.group(parent, k)
			for _, n := range g {
				if !done(n) {
					return false
				}
			}
			res := result(g)
			if direct {
				out := M{}
				for _, n := range g {
					for a, b := range n.Outputs.V {
						if s := flow.Text(b); s != "" || out[a] == nil {
							out[a] = b
						}
					}
				}
				needs[k] = M{"result": res, "outputs": out}
			}
			failed = failed || res == "failure"
			lost = lost || res == "skipped" || res == "cancelled"
			if !seen[k] && len(g) > 0 {
				seen[k] = true
				if !walk(g[0].Needs.V, false) {
					return false
				}
			}
		}
		return true
	}
	if !walk(j.Needs.V, true) {
		return nil
	}
	s := specOf(j)
	stopping := x.run.Conclusion == "cancelled"
	e := c.env(ctx, x.r, x.run, j, M{"needs": needs})
	e.Status = map[string]func() bool{
		"always": func() bool { return true }, "cancelled": func() bool { return stopping },
		"success": func() bool { return !failed && !lost && !stopping }, "failure": func() bool { return failed && !stopping },
	}
	run, err := flow.If(s.Job.If, e)
	if err != nil {
		return x.broken(j, "if", err)
	}
	if !run {
		return x.finish(j, map[bool]string{true: "cancelled", false: "skipped"}[stopping && !failed && !lost])
	}
	j.Data.V["needs"] = needs
	if s.Job.Strategy == nil || s.Job.Strategy.Matrix == nil {
		return x.ready1(j, s, nil, 0, 1)
	}
	m, err := flow.Deep(s.Job.Strategy.Matrix, e)
	if err != nil {
		return x.broken(j, "matrix", err)
	}
	l, err := flow.Matrix(m, s.Job.Strategy.Order)
	if err != nil {
		return x.broken(j, "", err)
	}
	if len(l) == 0 {
		return x.finish(j, "skipped")
	}
	ff, err := flow.Deep(s.Job.Strategy.FailFast, e)
	if err != nil {
		return x.broken(j, "fail-fast", err)
	}
	mp, err := flow.Deep(s.Job.Strategy.MaxParallel, e)
	if err != nil {
		return x.broken(j, "max-parallel", err)
	}
	j.Data.V["fail_fast"] = ff == nil || flow.Truth(ff)
	if n := flow.Number(mp); n > 0 {
		j.Data.V["max_parallel"] = n
	}
	base := *j
	for i, v := range l {
		n := j
		if i > 0 {
			cp := base
			cp.ID, cp.Data.V = 0, maps.Clone(base.Data.V)
			n = &cp
			if err := c.S.AddJob(ctx, n); err != nil {
				return err
			}
			x.jobs = append(x.jobs, n)
		}
		if err := x.ready1(n, s, v, i, len(l)); err != nil {
			return err
		}
	}
	return nil
}

func (x *wave) strategy(j *core.Job) map[string]any {
	d := j.Data.V
	m := M{"fail-fast": d["fail_fast"] == true || d["fail_fast"] == nil, "job-index": float64(num(d, "index")), "job-total": float64(max(1, num(d, "total")))}
	m["max-parallel"] = float64(max(1, num(d, "total")))
	if n := num(d, "max_parallel"); n > 0 {
		m["max-parallel"] = float64(n)
	}
	return m
}

// ready1 works out the rest of what a job says about itself, once it is
// clear that it will run.
func (x *wave) ready1(j *core.Job, s *spec, matrix map[string]any, i, n int) error {
	c, ctx := x.c, x.ctx
	x.again = true
	j.Matrix.V = matrix
	j.Data.V["index"], j.Data.V["total"] = float64(i), float64(n)
	needs := object(j.Data.V["needs"])
	e := c.env(ctx, x.r, x.run, j, M{"needs": needs, "matrix": object(any(matrix)), "strategy": x.strategy(j)})
	prefix := ""
	if p := parentOf(j); p != 0 {
		for _, y := range x.jobs {
			if y.ID == p {
				prefix = y.Name + " / "
			}
		}
	}
	name := or(s.Job.Name, j.Key)
	if strings.Contains(name, "${{") {
		v, err := flow.Fill(name, e)
		if err != nil {
			return x.broken(j, "name", err)
		}
		name = or(v, j.Key)
	} else if matrix != nil {
		var order []string
		if s.Job.Strategy != nil {
			order = s.Job.Strategy.Order
		}
		if m := flow.MatrixName(order, matrix); m != "" {
			name += " (" + m + ")"
		}
	}
	j.Name = prefix + name
	v, err := flow.Deep(s.Job.ContinueOnError, e)
	if err != nil {
		return x.broken(j, "continue-on-error", err)
	}
	if flow.Truth(v) {
		j.Data.V["soft"] = true
	}
	if cc := s.Job.Concurrency; cc != nil {
		g, err := flow.Fill(cc.Group, e)
		if err != nil {
			return x.broken(j, "concurrency", err)
		}
		cancel, err := flow.Deep(cc.Cancel, e)
		if err != nil {
			return x.broken(j, "concurrency", err)
		}
		j.Concurrency, j.Data.V["cancel_running"] = strings.ToLower(g), flow.Truth(cancel)
	}
	if s.Job.Uses != "" {
		return x.call(j, s, e)
	}
	ro, err := flow.Deep(s.Job.RunsOn, e)
	if err != nil {
		return x.broken(j, "runs-on", err)
	}
	if j.Labels.V, err = labels(ro); err != nil {
		return x.broken(j, "runs-on", err)
	}
	if v, err = flow.Deep(s.Job.Timeout, e); err != nil {
		return x.broken(j, "timeout-minutes", err)
	}
	if t := flow.Number(v); t > 0 {
		j.Data.V["minutes"] = t
	}
	if s.Job.Environment != nil {
		env := s.Job.Environment
		if m, ok := env.(map[string]any); ok {
			env = m["name"]
		}
		if env, err = flow.Deep(env, e); err != nil {
			return x.broken(j, "environment", err)
		}
		if j.Environment = strings.TrimSpace(flow.Text(env)); j.Environment != "" {
			if _, err := c.S.EnsureEnvironment(ctx, x.r.ID, j.Environment); err != nil {
				return err
			}
			return x.gate(j)
		}
	}
	return x.queue(j)
}

func labels(v any) ([]string, error) {
	if m, ok := v.(map[string]any); ok {
		out, err := labels(m["labels"])
		if err != nil && m["group"] != nil {
			return []string{}, nil
		}
		return out, err
	}
	var out []string
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			out = append(out, strings.ToLower(flow.Text(x)))
		}
	case nil:
	default:
		out = append(out, strings.ToLower(flow.Text(v)))
	}
	out = slices.DeleteFunc(out, func(s string) bool { return s == "" })
	if len(out) == 0 {
		return nil, errors.New("it names no runner")
	}
	return out, nil
}

// gate holds a job back until its environment lets it through.
func (x *wave) gate(j *core.Job) error {
	c, ctx := x.c, x.ctx
	if x.run.Conclusion == "cancelled" {
		return x.finish(j, "cancelled")
	}
	env, err := c.S.Environment(ctx, x.r.ID, j.Environment)
	if err != nil {
		return x.queue(j)
	}
	if !c.S.MayDeploy(ctx, x.r, env, x.run.Ref) {
		return x.broken(j, "", fmt.Errorf("%s isn't allowed to deploy to %s", git.ShortRef(x.run.Ref), env.Name))
	}
	if j.DeploymentID == 0 {
		_, prod := j.Data.V["production"]
		d := &core.Deployment{Ref: git.ShortRef(x.run.Ref), CommitID: flow.Text(x.run.Inputs.V["commit"]), Environment: env.Name, Task: "deploy", JobID: j.ID, Production: prod || strings.EqualFold(env.Name, "production")}
		who := c.S.UserByID(ctx, x.run.TriggerID)
		if err := c.S.CreateDeployment(core.As(ctx, c.S.Owner(ctx, x.r)), x.r, d); err != nil {
			return err
		}
		c.S.DB.Exec(ctx, "UPDATE deployments SET creator_id=? WHERE id=?", who.ID, d.ID)
		j.DeploymentID = d.ID
		j.Data.V["gate_at"] = float64(db.Now())
	}
	hold := false
	if n := env.WaitMinutes; n > 0 {
		if at := num(j.Data.V, "gate_at") + n*60; at > db.Now() {
			hold = true
			c.S.Later(ctx, "ci-advance", "", x.run.ID, time.Duration(at-db.Now())*time.Second)
		}
	}
	if len(env.Reviewers.V) > 0 {
		switch j.Data.V["approved"] {
		case nil:
			hold = true
		case false:
			c.deployed(ctx, x.r, j, "failure", "", "")
			return x.broken(j, "", errors.New("the deployment was turned down"))
		}
	}
	if !hold {
		return x.queue(j)
	}
	if j.Status != "waiting" {
		j.Status = "waiting"
		c.deployed(ctx, x.r, j, "waiting", "", "")
		if err := db.Save(ctx, c.S.DB, j); err != nil {
			return err
		}
		return c.check(ctx, x.r, x.run, j, nil)
	}
	return nil
}

func (c *CI) deployed(ctx context.Context, r *core.Repo, j *core.Job, state, url, log string) {
	if j.DeploymentID == 0 {
		return
	}
	d, err := db.ByID[core.Deployment](ctx, c.S.DB, j.DeploymentID)
	if err != nil {
		return
	}
	c.S.AddDeploymentStatus(core.As(ctx, c.S.Owner(ctx, r)), r, d, &core.DeploymentStatus{State: state, EnvURL: url, LogURL: log, TargetURL: log}, state == "success")
}

// queue lets a job wait for a runner, unless its group or its matrix are full.
func (x *wave) queue(j *core.Job) error {
	c, ctx := x.c, x.ctx
	if x.run.Conclusion == "cancelled" && j.Status == "pending" {
		return x.finish(j, "cancelled")
	}
	hold := false
	if n := num(j.Data.V, "max_parallel"); n > 0 {
		busy := int64(0)
		for _, y := range x.group(parentOf(j), j.Key) {
			if y.ID != j.ID && (y.Status == "queued" || y.Status == "in_progress") {
				busy++
			}
		}
		hold = busy >= n
	}
	if j.Concurrency != "" && !hold {
		unlock := c.S.Lock(fmt.Sprintf("group:%d", x.r.ID))
		defer unlock()
		l, err := db.Many[core.Job](ctx, c.S.DB, "WHERE t.repo_id=? AND t.concurrency=? AND t.id<>? AND t.status IN ('queued','in_progress','pending') ORDER BY t.id", x.r.ID, j.Concurrency, j.ID)
		if err != nil {
			return err
		}
		for _, y := range l {
			switch {
			case y.Status == "pending" && y.ID < j.ID && y.RunID != x.run.ID:
				c.S.Go(func() { c.cancelJob(context.WithoutCancel(ctx), y.ID) })
			case y.Status == "pending":
			case j.Data.V["cancel_running"] == true:
				c.S.Go(func() { c.cancelJob(context.WithoutCancel(ctx), y.ID) })
				hold = true
			default:
				hold = true
			}
		}
	}
	was := j.Status
	j.Status = map[bool]string{true: "pending", false: "queued"}[hold]
	if was == j.Status {
		return nil
	}
	if !hold {
		x.ready = true
		x.again = true
		j.Data.V["queued_at"] = float64(db.Now())
	}
	if err := db.Save(ctx, c.S.DB, j); err != nil {
		return err
	}
	return c.check(ctx, x.r, x.run, j, nil)
}

// call replaces a job that uses another workflow with the jobs of that one.
func (x *wave) call(j *core.Job, s *spec, e *flow.Env) error {
	c, ctx := x.c, x.ctx
	depth := 0
	for p := parentOf(j); p != 0; depth++ {
		up := p
		p = 0
		for _, y := range x.jobs {
			if y.ID == up {
				p = parentOf(y)
			}
		}
	}
	if depth >= 9 {
		return x.broken(j, "uses", errors.New("workflows use each other more than ten levels deep"))
	}
	src, file, from, ref, err := c.library(ctx, x.r, x.run, s)
	if err != nil {
		return x.broken(j, s.Job.Uses, err)
	}
	w, err := flow.Read(src)
	if err != nil {
		return x.broken(j, s.Job.Uses, err)
	}
	if w.Call == nil {
		return x.broken(j, s.Job.Uses, errors.New("the workflow has no workflow_call"))
	}
	with, err := flow.Deep(any(map[string]any(s.Job.With)), e)
	if err != nil {
		return x.broken(j, "with", err)
	}
	in, err := inputs(w.Call.Inputs, object(with), true)
	if err != nil {
		return x.broken(j, "with", err)
	}
	j.Data.V["call"] = M{"inputs": in, "secrets": s.Job.Secrets, "outputs": w.Call.Outputs}
	j.Status, j.StartedAt = "in_progress", db.Now()
	if err := db.Save(ctx, c.S.DB, j); err != nil {
		return err
	}
	if err := c.addJobs(ctx, x.run, j, w, file, from, ref); err != nil {
		return err
	}
	all, err := c.jobsOf(ctx, x.run)
	if err != nil {
		return err
	}
	for _, y := range all {
		if parentOf(y) == j.ID {
			x.jobs = append(x.jobs, y)
		}
	}
	return nil
}

// library finds a workflow file that a job uses.
func (c *CI) library(ctx context.Context, r *core.Repo, run *core.Run, s *spec) (src []byte, file, from, ref string, err error) {
	u := s.Job.Uses
	if p, ok := strings.CutPrefix(u, "./"); ok {
		if s.Src != "" { // next to a file from elsewhere
			b, err := c.foreign(ctx, r, s.Src, path.Clean(p), s.Ref)
			return b, path.Clean(p), s.Src, s.Ref, err
		}
		o, err := c.S.Git(r).Blob(flow.Text(run.Inputs.V["commit"]), path.Clean(p))
		if err != nil {
			return nil, "", "", "", errors.New("there is no such file")
		}
		return o.Data, path.Clean(p), "", "", nil
	}
	n, ref, ok := strings.Cut(u, "@")
	p := strings.SplitN(n, "/", 3)
	if !ok || len(p) != 3 {
		return nil, "", "", "", errors.New("write owner/name/path/to/file.yml@version")
	}
	from = p[0] + "/" + p[1]
	b, err := c.foreign(ctx, r, from, p[2], ref)
	return b, p[2], from, ref, err
}

// called finishes a job whose workflow is over.
func (x *wave) called(j *core.Job) error {
	var kids []*core.Job
	for _, y := range x.jobs {
		if parentOf(y) == j.ID {
			if !done(y) {
				return nil
			}
			kids = append(kids, y)
		}
	}
	keys, res := []string{}, "success"
	jobs := M{}
	skipped := true
	for _, y := range kids {
		if slices.Contains(keys, y.Key) {
			continue
		}
		keys = append(keys, y.Key)
		g := x.group(j.ID, y.Key)
		r := result(g)
		out := M{}
		for _, n := range g {
			for a, b := range n.Outputs.V {
				if s := flow.Text(b); s != "" || out[a] == nil {
					out[a] = b
				}
			}
		}
		jobs[y.Key] = M{"result": r, "outputs": out}
		skipped = skipped && r == "skipped"
		if r == "failure" || r == "cancelled" && res == "success" {
			res = r
		}
	}
	if skipped && len(kids) > 0 {
		res = "skipped"
	}
	e := x.c.env(x.ctx, x.r, x.run, nil, M{"jobs": jobs, "inputs": object(object(j.Data.V["call"])["inputs"])})
	j.Outputs.V = M{}
	for k, v := range object(object(j.Data.V["call"])["outputs"]) {
		s, err := flow.Fill(flow.Text(v), e)
		if err != nil {
			return x.broken(j, "outputs", err)
		}
		j.Outputs.V[k] = s
	}
	return x.finish(j, res)
}

// sum works out the state of the run from its jobs.
func (x *wave) sum() error {
	c, ctx, run := x.c, x.ctx, x.run
	was, stopped := run.Status, run.Conclusion == "cancelled"
	open, going, waiting := 0, false, false
	worst := "success"
	some := false
	for _, j := range x.jobs {
		if hidden(j) && done(j) && j.Data.V["error"] == nil {
			continue
		}
		if !done(j) {
			open++
			going = going || j.Status == "in_progress" && !hidden(j)
			waiting = waiting || j.Status == "waiting"
			continue
		}
		some = some || j.Conclusion != "skipped"
		switch {
		case j.Conclusion == "failure" && !soft(j):
			worst = "failure"
		case j.Conclusion == "cancelled" && worst != "failure":
			worst = "cancelled"
		}
	}
	switch {
	case open == 0:
		run.Status, run.Conclusion = "completed", worst
		if stopped {
			run.Conclusion = "cancelled"
		} else if !some {
			run.Conclusion = "skipped"
		}
	case going || run.Status == "in_progress":
		run.Status = "in_progress"
		if waiting && !going {
			run.Status = "waiting"
		}
	case waiting:
		run.Status = "waiting"
	case run.Status == "pending":
		run.Status = "queued"
	}
	if run.Status == was {
		return nil
	}
	run.UpdatedAt = db.Now()
	if err := db.Save(ctx, c.S.DB, run, "status", "conclusion", "updated_at"); err != nil {
		return err
	}
	switch run.Status {
	case "completed":
		c.suite(ctx, x.r, run)
		c.tell(ctx, x.r, run, "completed")
		c.after(ctx, run)
	case "in_progress":
		if was != "waiting" {
			c.tell(ctx, x.r, run, "in_progress")
		}
	}
	return nil
}

// after wakes the runs that waited for this one.
func (c *CI) after(ctx context.Context, run *core.Run) {
	if run.Concurrency == "" {
		return
	}
	l, _ := db.Vals[int64](ctx, c.S.DB, "SELECT id FROM runs WHERE repo_id=? AND concurrency=? AND status IN ('pending','queued')", run.RepoID, run.Concurrency)
	for _, id := range l {
		c.S.Later(ctx, "ci-advance", fmt.Sprint(id), id, 0)
	}
}

// suite closes the check suite of a run, also if it made no checks.
func (c *CI) suite(ctx context.Context, r *core.Repo, run *core.Run) {
	s, err := db.ByID[core.CheckSuite](ctx, c.S.DB, run.SuiteID)
	if err != nil {
		return
	}
	was := s.Status
	s.Status, s.Conclusion, s.UpdatedAt = run.Status, run.Conclusion, db.Now()
	db.Save(ctx, c.S.DB, s, "status", "conclusion", "updated_at")
	if was != "completed" {
		c.S.Emit(ctx, &core.Event{Name: "check_suite", Action: "completed", Repo: r, CheckSuite: s, Sender: c.S.UserByID(ctx, run.TriggerID), NoCI: true})
	}
	c.S.Advance(db.Detach(ctx), r, s.HeadID)
}

// check keeps the check of a job in step with it.
func (c *CI) check(ctx context.Context, r *core.Repo, run *core.Run, j *core.Job, more func(*core.CheckRun)) error {
	if hidden(j) && j.Data.V["error"] == nil {
		return nil
	}
	k, err := db.ByID[core.CheckRun](ctx, c.S.DB, j.ID)
	if errors.Is(err, db.ErrNotFound) {
		k = &core.CheckRun{ID: j.ID, SuiteID: run.SuiteID, HeadID: run.HeadID, App: App, JobID: j.ID, ExternalID: fmt.Sprint(j.ID)}
	} else if err != nil {
		return err
	}
	was := k.Status
	k.Name, k.DetailsURL = j.Name, fmt.Sprintf("%s/%s/actions/runs/%d/job/%d", c.S.Cfg.Instance.URL, r.Full(), run.ID, j.ID)
	k.Status, k.Conclusion, k.StartedAt, k.CompletedAt = j.Status, j.Conclusion, j.StartedAt, j.CompletedAt
	if s := flow.Text(j.Data.V["error"]); s != "" {
		k.Title = "The job couldn't start"
		k.Summary = s
	}
	if more != nil {
		more(k)
	}
	if err := c.S.SaveCheckRun(core.As(ctx, c.S.CIBot(ctx)), r, k); err != nil {
		return err
	}
	if was != j.Status {
		act := j.Status
		if act == "pending" {
			act = "waiting"
		}
		x := api.Renderer(core.As(ctx, c.S.Owner(ctx, r)), c.S)
		w, _ := db.ByID[core.Workflow](ctx, c.S.DB, run.WorkflowID)
		c.S.Emit(ctx, &core.Event{Name: "workflow_job", Action: act, Repo: r, Sender: c.S.UserByID(ctx, run.TriggerID), Quiet: true, NoCI: true, Extra: M{"workflow_job": c.jobJSON(x, r, run, j), "workflow": c.workflowJSON(x, r, w)}})
	}
	return nil
}

// end takes note that a runner finished a job.
func (c *CI) end(ctx context.Context, j *core.Job, conclusion string) error {
	unlock := c.S.Lock(fmt.Sprintf("run:%d", j.RunID))
	x, err := db.ByID[core.Job](ctx, c.S.DB, j.ID)
	if err != nil || done(x) {
		unlock()
		return err
	}
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		unlock()
		return err
	}
	r, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		unlock()
		return err
	}
	j.Status, j.Conclusion, j.CompletedAt, j.TokenHash = "completed", conclusion, db.Now(), ""
	if j.StartedAt == 0 {
		j.StartedAt = j.CompletedAt
	}
	for i := range j.Steps.V {
		if st := &j.Steps.V[i]; st.Status != "completed" {
			st.Status, st.Conclusion, st.CompletedAt = "completed", map[bool]string{true: "cancelled", false: "skipped"}[st.Status == "in_progress"], db.Now()
		}
	}
	err = db.Save(ctx, c.S.DB, j)
	if err == nil {
		c.S.DB.Exec(ctx, "DELETE FROM tokens WHERE kind='job' AND job_id=?", j.ID)
		if j.RunnerID != 0 {
			c.S.DB.Exec(ctx, "UPDATE runners SET busy=0 WHERE id=?", j.RunnerID)
			c.S.DB.Exec(ctx, "DELETE FROM runners WHERE id=? AND ephemeral=1", j.RunnerID)
		}
		err = c.check(ctx, r, run, j, nil)
		state := map[string]string{"success": "success", "failure": "failure"}[conclusion]
		c.deployed(ctx, r, j, or(state, "inactive"), flow.Text(j.Data.V["env_url"]), fmt.Sprintf("%s/%s/actions/runs/%d/job/%d", c.S.Cfg.Instance.URL, r.Full(), run.ID, j.ID))
	}
	if err == nil && conclusion == "failure" && !soft(j) && num(j.Data.V, "total") > 1 && j.Data.V["fail_fast"] != false {
		// One failure is enough to stop the others of the same matrix.
		jobs, _ := c.jobsOf(ctx, run)
		for _, y := range jobs {
			if y.Key == j.Key && parentOf(y) == parentOf(j) && y.ID != j.ID && !done(y) {
				c.S.Go(func() { c.cancelJob(context.WithoutCancel(ctx), y.ID) })
			}
		}
	}
	unlock()
	if err != nil {
		return err
	}
	c.S.Go(func() { c.packLog(context.WithoutCancel(ctx), j) })
	if j.Concurrency != "" {
		l, _ := db.Vals[int64](ctx, c.S.DB, "SELECT DISTINCT run_id FROM jobs WHERE repo_id=? AND concurrency=? AND status='pending'", j.RepoID, j.Concurrency)
		for _, id := range l {
			c.S.Later(ctx, "ci-advance", fmt.Sprint(id), id, 0)
		}
	}
	return c.advance(ctx, j.RunID)
}

// cancel stops a run.
func (c *CI) cancel(ctx context.Context, id int64, force bool, why string) error {
	unlock := c.S.Lock(fmt.Sprintf("run:%d", id))
	run, err := db.ByID[core.Run](ctx, c.S.DB, id)
	if err != nil || run.Status == "completed" {
		unlock()
		return err
	}
	r, err := c.S.RepoByID(ctx, run.RepoID)
	if err != nil {
		unlock()
		return err
	}
	if run.Status == "action_required" || run.Status == "pending" {
		run.Status = "queued"
	}
	run.Conclusion, run.Error, run.UpdatedAt = "cancelled", why, db.Now()
	db.Save(ctx, c.S.DB, run, "status", "conclusion", "error", "updated_at")
	jobs, err := c.jobsOf(ctx, run)
	if err != nil {
		unlock()
		return err
	}
	x := &wave{c: c, ctx: ctx, r: r, run: run, jobs: jobs}
	var kill []*core.Job
	for _, j := range jobs {
		switch {
		case j.Status == "queued" || j.Status == "waiting" || j.Status == "pending":
			x.finish(j, "cancelled")
		case j.Status == "in_progress" && !hidden(j):
			j.Data.V["cancel"] = true
			db.Save(ctx, c.S.DB, j, "data")
			if force {
				kill = append(kill, j)
			}
		}
	}
	unlock()
	for _, j := range kill {
		c.end(ctx, j, "cancelled")
	}
	return c.advance(ctx, id)
}

func (c *CI) cancelJob(ctx context.Context, id int64) {
	j, err := db.ByID[core.Job](ctx, c.S.DB, id)
	if err != nil {
		return
	}
	unlock := c.S.Lock(fmt.Sprintf("run:%d", j.RunID))
	j, err = db.ByID[core.Job](ctx, c.S.DB, id)
	run, _ := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	r, rerr := c.S.RepoByID(ctx, j.RepoID)
	if err == nil && rerr == nil && run != nil && !done(j) {
		if j.Status == "in_progress" {
			j.Data.V["cancel"] = true
			db.Save(ctx, c.S.DB, j, "data")
		} else {
			(&wave{c: c, ctx: ctx, r: r, run: run}).finish(j, "cancelled")
		}
	}
	unlock()
	c.advance(ctx, j.RunID)
}

// rerun starts a run again, all of it, what failed, or one job. What needs a
// job that runs again runs again too.
func (c *CI) rerun(ctx context.Context, r *core.Repo, run *core.Run, only func(*core.Job) bool, by *core.User, debug bool) error {
	unlock := c.S.Lock(fmt.Sprintf("run:%d", run.ID))
	defer unlock()
	run, err := db.ByID[core.Run](ctx, c.S.DB, run.ID)
	if err != nil {
		return err
	}
	if run.Status != "completed" {
		return core.Bad(403, "This workflow run cannot be rerun until it has completed.")
	}
	if run.CreatedAt < db.Now()-30*86400 {
		return core.Bad(403, "Unable to retry this workflow run because it was created over a month ago")
	}
	if run.Attempt >= 50 {
		return core.Bad(403, "This workflow run has been tried 50 times already.")
	}
	old, err := c.jobsOf(ctx, run)
	if err != nil {
		return err
	}
	w, err := flow.Read([]byte(run.Source))
	if err != nil {
		return core.Bad(403, "This workflow run cannot be retried: %v", err)
	}
	keep := map[int64]bool{}
	if only != nil {
		again := map[string]bool{}
		for _, j := range old {
			if parentOf(j) == 0 && only(j) {
				again[j.Key] = true
			}
			// A job of a called workflow brings back the whole call.
			if p := parentOf(j); p != 0 && !hidden(j) && only(j) {
				for q := p; q != 0; {
					for _, y := range old {
						if y.ID == q {
							if q = parentOf(y); q == 0 {
								again[y.Key] = true
							}
							break
						}
					}
				}
			}
		}
		if len(again) == 0 {
			return core.Bad(403, "There are no jobs to run again.")
		}
		for changed := true; changed; {
			changed = false
			for _, j := range w.Jobs {
				if !again[j.ID] && slices.ContainsFunc(j.Needs, func(n string) bool { return again[n] }) {
					again[j.ID], changed = true, true
				}
			}
		}
		var root func(j *core.Job) string
		root = func(j *core.Job) string {
			for _, y := range old {
				if y.ID == parentOf(j) {
					return root(y)
				}
			}
			return j.Key
		}
		for _, j := range old {
			keep[j.ID] = !again[root(j)]
		}
	}
	run.Attempt++
	run.Status, run.Conclusion, run.Error, run.TriggerID, run.StartedAt, run.UpdatedAt = "queued", "", "", by.ID, db.Now(), db.Now()
	run.Inputs.V["debug"] = debug
	if err := db.Save(ctx, c.S.DB, run); err != nil {
		return err
	}
	c.S.DB.Exec(ctx, "UPDATE check_suites SET status='queued', conclusion='', updated_at=? WHERE id=?", db.Now(), run.SuiteID)
	ids := map[int64]int64{}
	have := map[string]bool{}
	for _, j := range old {
		if !keep[j.ID] {
			continue
		}
		n := *j
		n.ID, n.Attempt, n.Data.V = 0, run.Attempt, maps.Clone(j.Data.V)
		n.Data.V["same_as"] = float64(j.ID)
		if s := num(j.Data.V, "same_as"); s != 0 {
			n.Data.V["same_as"] = float64(s)
		}
		if p := parentOf(j); p != 0 {
			n.Data.V["parent"] = float64(ids[p])
		} else {
			have[n.Key] = true
		}
		if err := c.S.AddJob(ctx, &n); err != nil {
			return err
		}
		ids[j.ID] = n.ID
		if k, err := db.ByID[core.CheckRun](ctx, c.S.DB, j.ID); err == nil {
			k.ID, k.JobID, k.ExternalID = n.ID, n.ID, fmt.Sprint(n.ID)
			if err := db.Insert(ctx, c.S.DB, k); err != nil {
				return err
			}
		}
	}
	fresh := *w
	fresh.Jobs = slices.DeleteFunc(slices.Clone(w.Jobs), func(j *flow.Job) bool { return have[j.ID] })
	if err := c.addJobs(ctx, run, nil, &fresh, run.Path, "", ""); err != nil {
		return err
	}
	c.tell(ctx, r, run, "requested")
	return c.S.Later(ctx, "ci-advance", fmt.Sprint(run.ID), run.ID, 0)
}

// reap ends jobs whose runner is silent, and those that nobody took.
func (c *CI) reap(ctx context.Context) error {
	l, err := db.Many[core.Job](ctx, c.S.DB, "WHERE t.status='in_progress' AND t.beat_at>0 AND t.beat_at<?", db.Now()-120)
	if err != nil {
		return err
	}
	for _, j := range l {
		if hidden(j) {
			continue
		}
		j.Data.V["error"] = "The runner stopped answering."
		c.end(ctx, j, map[bool]string{true: "cancelled", false: "failure"}[j.Data.V["cancel"] == true])
	}
	if l, err = db.Many[core.Job](ctx, c.S.DB, "WHERE t.status='queued' AND t.created_at<?", db.Now()-3*86400); err != nil {
		return err
	}
	for _, j := range l {
		if num(j.Data.V, "queued_at") < db.Now()-86400 {
			j.Data.V["error"] = "No runner took the job within a day."
			c.end(ctx, j, "failure")
		}
	}
	// What waited longest gets another chance, in case a wake-up was missed.
	if l, err = db.Many[core.Job](ctx, c.S.DB, "WHERE t.status='queued' ORDER BY t.id LIMIT 200"); err != nil {
		return err
	}
	runs := map[int64]bool{}
	for _, j := range l {
		if !runs[j.RunID] {
			runs[j.RunID] = true
			if run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID); err == nil {
				if r, err := c.S.RepoByID(ctx, j.RepoID); err == nil {
					c.dispatch(ctx, r, run)
				}
			}
		}
	}
	return nil
}

// recover picks up runs that a stop of the server interrupted.
func (c *CI) recover() {
	ctx := context.Background()
	// Jobs on the built-in runner died with it.
	l, _ := db.Many[core.Job](ctx, c.S.DB, "WHERE t.status='in_progress' AND t.runner_id=0 AND t.runner_name<>'' AND t.handle='builtin'")
	c.S.Go(func() {
		for _, j := range l {
			j.Data.V["error"] = "The server was restarted while the job was running."
			c.end(ctx, j, "failure")
		}
	})
	ids, _ := db.Vals[int64](ctx, c.S.DB, "SELECT id FROM runs WHERE status IN ('queued','in_progress','pending','waiting')")
	for _, id := range ids {
		c.S.Later(ctx, "ci-advance", fmt.Sprint(id), id, time.Second)
	}
}
