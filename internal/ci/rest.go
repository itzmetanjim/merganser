package ci

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Dispatch starts a workflow by hand.
func (c *CI) Dispatch(ctx context.Context, r *core.Repo, w *core.Workflow, ref string, in map[string]any) (*core.Run, error) {
	if err := c.S.Need(ctx, r, core.Write, "actions"); err != nil {
		return nil, err
	}
	if err := c.S.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if !c.On(r) {
		return nil, core.Bad(422, "Workflows are turned off in this repository.")
	}
	if strings.HasPrefix(w.State, "disabled") {
		return nil, core.Bad(422, "Cannot trigger a 'workflow_dispatch' on a disabled workflow")
	}
	if ref == "" {
		ref = r.Branch
	}
	g := c.S.Git(r)
	full := ref
	if !strings.HasPrefix(ref, "refs/") {
		full = "refs/heads/" + ref
		if _, err := g.RefID(full); err != nil {
			full = "refs/tags/" + ref
		}
	}
	id, err := g.Resolve(full)
	if err != nil {
		return nil, core.Bad(422, "No ref found for: %s", ref)
	}
	if in == nil {
		in = M{}
	}
	who := core.From(ctx).User
	if who == nil {
		who = c.S.CIBot(ctx)
	}
	x := api.Renderer(core.As(ctx, c.S.Owner(ctx, r)), c.S)
	h := &happening{repo: r, event: "workflow_dispatch", ref: full, commit: id, branch: git.ShortRef(full), who: who, only: w.Path, inputs: in, payload: M{"inputs": in, "ref": full, "workflow": w.Path, "repository": x.Repo(r), "sender": x.User(who)}}
	if err := c.trigger(ctx, h); err != nil {
		return h.run, err
	}
	if h.run != nil && h.run.Error != "" {
		return h.run, core.Bad(422, "%s", h.run.Error)
	}
	return h.run, nil
}

// Approve lets the workflows of a change from outside run.
func (c *CI) Approve(ctx context.Context, r *core.Repo, run *core.Run) error {
	if err := c.S.Need(ctx, r, core.Write, "actions"); err != nil {
		return err
	}
	if err := c.S.NeedAddress(ctx); err != nil {
		return err
	}
	if run.Status != "action_required" {
		return core.Bad(403, "This run doesn't wait for approval.")
	}
	run.Status = "queued"
	if err := db.Save(ctx, c.S.DB, run, "status"); err != nil {
		return err
	}
	return c.S.Later(ctx, "ci-advance", fmt.Sprint(run.ID), run.ID, 0)
}

// Gates lists the environments that a run waits for.
func (c *CI) Gates(ctx context.Context, r *core.Repo, run *core.Run) []*core.Environment {
	js, _ := c.jobsOf(ctx, run)
	var out []*core.Environment
	for _, j := range js {
		if j.Status != "waiting" {
			continue
		}
		e, err := c.S.Environment(ctx, r.ID, j.Environment)
		if err == nil && !slices.ContainsFunc(out, func(x *core.Environment) bool { return x.ID == e.ID }) {
			out = append(out, e)
		}
	}
	return out
}

// MayGate reports whether somebody may let a run into an environment.
func (c *CI) MayGate(ctx context.Context, r *core.Repo, run *core.Run, e *core.Environment, u *core.User) bool {
	if u == nil || e.NoSelfReview && u.ID == run.TriggerID {
		return false
	}
	return slices.ContainsFunc(e.Reviewers.V, func(v core.EnvReviewer) bool {
		return v.Type == "User" && v.ID == u.ID || v.Type == "Team" && c.S.DB.Has(ctx, "SELECT 1 FROM team_members WHERE team_id=? AND user_id=?", v.ID, u.ID)
	})
}

// Gate answers for environments that wait for a review.
func (c *CI) Gate(ctx context.Context, r *core.Repo, run *core.Run, envs []int64, ok bool, comment string) error {
	u := core.From(ctx).User
	if ok {
		if err := c.S.NeedAddress(ctx); err != nil {
			return err
		}
	}
	unlock := c.S.Lock(fmt.Sprintf("run:%d", run.ID))
	js, err := c.jobsOf(ctx, run)
	if err != nil {
		unlock()
		return err
	}
	n := 0
	for _, j := range js {
		if j.Status != "waiting" {
			continue
		}
		e, err := c.S.Environment(ctx, r.ID, j.Environment)
		if err != nil || !slices.Contains(envs, e.ID) {
			continue
		}
		if !c.MayGate(ctx, r, run, e, u) {
			unlock()
			return core.Forbid("You aren't a reviewer of %s.", e.Name)
		}
		j.Data.V["approved"], j.Data.V["reviewer"], j.Data.V["review"], j.Data.V["reviewed_at"] = ok, float64(u.ID), comment, float64(db.Now())
		if err := db.Save(ctx, c.S.DB, j, "data"); err != nil {
			unlock()
			return err
		}
		n++
	}
	unlock()
	if n == 0 {
		return core.Bad(422, "There is nothing to review in these environments.")
	}
	return c.advance(ctx, run.ID)
}

func (c *CI) findWorkflow(ctx context.Context, r *core.Repo, id string) (*core.Workflow, error) {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		if w, err := db.ByID[core.Workflow](ctx, c.S.DB, n); err == nil && w.RepoID == r.ID {
			return w, nil
		}
		return nil, core.ErrNotFound
	}
	l, err := db.Many[core.Workflow](ctx, c.S.DB, "WHERE t.repo_id=? AND t.state<>'deleted' ORDER BY t.id", r.ID)
	if err != nil {
		return nil, err
	}
	for _, w := range l {
		if w.Path == id || strings.HasSuffix(w.Path, "/"+id) {
			return w, nil
		}
	}
	return nil, core.ErrNotFound
}

func (c *CI) findRun(ctx context.Context, r *core.Repo, id int64) (*core.Run, error) {
	x, err := db.ByID[core.Run](ctx, c.S.DB, id)
	if err != nil || x.RepoID != r.ID {
		return nil, core.ErrNotFound
	}
	return x, nil
}

func (c *CI) findJob(ctx context.Context, r *core.Repo, id int64) (*core.Job, *core.Run, error) {
	j, err := db.ByID[core.Job](ctx, c.S.DB, id)
	if err != nil || j.RepoID != r.ID {
		return nil, nil, core.ErrNotFound
	}
	run, err := c.findRun(ctx, r, j.RunID)
	return j, run, err
}

// attempt gives a run as it was at an earlier try.
func (c *CI) attempt(ctx context.Context, run *core.Run, n int64) (*core.Run, error) {
	if n == run.Attempt {
		return run, nil
	}
	if n < 1 || n > run.Attempt {
		return nil, core.ErrNotFound
	}
	x := *run
	x.Attempt = n
	js, err := c.jobsOf(ctx, &x)
	if err != nil {
		return nil, err
	}
	x.Status, x.Conclusion = "completed", result(js)
	for _, j := range js {
		x.StartedAt = max(x.StartedAt, 0)
		x.UpdatedAt = max(j.CompletedAt, 0)
	}
	return &x, nil
}

func (c *CI) visible(js []*core.Job) []*core.Job {
	// Jobs of a matrix are made one by one. They belong next to each other.
	at := map[int64][]int64{}
	first := map[string]int64{}
	for _, j := range js {
		p := parentOf(j)
		k := fmt.Sprint(p, " ", j.Key)
		if first[k] == 0 {
			first[k] = j.ID
		}
		at[j.ID] = append(slices.Clone(at[p]), first[k], j.ID)
	}
	slices.SortStableFunc(js, func(a, b *core.Job) int { return slices.Compare(at[a.ID], at[b.ID]) })
	return slices.DeleteFunc(js, func(j *core.Job) bool { return hidden(j) && j.Data.V["error"] == nil })
}

func (c *CI) runs(ctx *api.Ctx, r *core.Repo, where string, args ...any) error {
	q := ctx.Q
	where = "WHERE t.repo_id=?" + where
	args = append([]any{r.ID}, args...)
	add := func(s string, a ...any) { where += " AND " + s; args = append(args, a...) }
	if s := q("branch"); s != "" {
		add("t.head_branch=?", s)
	}
	if s := q("event"); s != "" {
		add("t.event=?", s)
	}
	if s := q("head_sha"); s != "" {
		add("t.head_id=?", s)
	}
	if s := q("check_suite_id"); s != "" {
		n, _ := strconv.ParseInt(s, 10, 64)
		add("t.suite_id=?", n)
	}
	if s := q("actor"); s != "" {
		add("t.actor_id IN (SELECT id FROM users WHERE lower_login=?)", strings.ToLower(s))
	}
	if s := q("status"); s != "" {
		if slices.Contains([]string{"queued", "in_progress", "completed", "waiting", "pending", "requested", "action_required"}, s) {
			add("t.status=?", s)
		} else {
			add("t.status='completed' AND t.conclusion=?", s)
		}
	}
	if s := q("created"); s != "" {
		sql, a, err := dates("t.created_at", s)
		if err != nil {
			return err
		}
		add(sql, a...)
	}
	page, per := ctx.Page()
	total, err := c.S.DB.Int(ctx.Ctx, "SELECT COUNT(*) FROM runs t "+where, args...)
	if err != nil {
		return err
	}
	l, err := db.Many[core.Run](ctx.Ctx, c.S.DB, where+" ORDER BY t.id DESC LIMIT ? OFFSET ?", append(args, per, (page-1)*per)...)
	if err != nil {
		return err
	}
	x := ctx.Render()
	out := []any{}
	for _, v := range l {
		m := c.runJSON(x, r, v)
		if q("exclude_pull_requests") == "true" {
			m["pull_requests"] = []any{}
		}
		out = append(out, m)
	}
	ctx.Links(page, per, int(total))
	return ctx.OK(M{"total_count": total, "workflow_runs": out})
}

// dates reads a range such as >=2026-01-01 or 2026-01-01..2026-02-01.
func dates(col, s string) (string, []any, error) {
	at := func(s string, end bool) (int64, error) {
		if t, err := time.Parse(time.RFC3339, strings.ReplaceAll(s, " ", "+")); err == nil {
			return t.Unix(), nil
		}
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return 0, core.Bad(422, "%q is not a date", s)
		}
		if end {
			t = t.AddDate(0, 0, 1).Add(-time.Second)
		}
		return t.Unix(), nil
	}
	if a, b, ok := strings.Cut(s, ".."); ok {
		q, args := "1=1", []any{}
		if a != "*" {
			t, err := at(a, false)
			if err != nil {
				return "", nil, err
			}
			q, args = q+" AND "+col+">=?", append(args, t)
		}
		if b != "*" {
			t, err := at(b, true)
			if err != nil {
				return "", nil, err
			}
			q, args = q+" AND "+col+"<=?", append(args, t)
		}
		return q, args, nil
	}
	for _, op := range []string{">=", "<=", ">", "<"} {
		if v, ok := strings.CutPrefix(s, op); ok {
			t, err := at(v, op == "<=" || op == ">")
			return col + op + "?", []any{t}, err
		}
	}
	a, err := at(s, false)
	if err != nil {
		return "", nil, err
	}
	b, _ := at(s, true)
	return col + " BETWEEN ? AND ?", []any{a, max(a, b)}, nil
}

func (c *CI) rest() {
	type H = func(x *api.Ctx, r *core.Repo) error
	on := func(method, pattern string, need core.Level, h H) {
		c.A.OnRepo(method, "/actions"+pattern, need, "actions", h)
	}
	flowOp := func(method, pattern string, need core.Level, h func(x *api.Ctx, r *core.Repo, w *core.Workflow) error) {
		on(method, "/workflows/{workflow_id}"+pattern, need, func(x *api.Ctx, r *core.Repo) error {
			w, err := c.findWorkflow(x.Ctx, r, x.P["workflow_id"])
			if err != nil {
				return err
			}
			return h(x, r, w)
		})
	}
	runOp := func(method, pattern string, need core.Level, h func(x *api.Ctx, r *core.Repo, run *core.Run) error) {
		on(method, "/runs/{run_id}"+pattern, need, func(x *api.Ctx, r *core.Repo) error {
			run, err := c.findRun(x.Ctx, r, x.Int("run_id"))
			if err != nil {
				return err
			}
			return h(x, r, run)
		})
	}

	on("GET", "/workflows", core.Read, func(x *api.Ctx, r *core.Repo) error {
		l, err := db.Many[core.Workflow](x.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.state<>'deleted' ORDER BY t.id", r.ID)
		if err != nil {
			return err
		}
		return api.Counted(x, "workflows", l, func(w *core.Workflow) any { return c.workflowJSON(x.Render(), r, w) })
	})
	flowOp("GET", "", core.Read, func(x *api.Ctx, r *core.Repo, w *core.Workflow) error { return x.OK(c.workflowJSON(x.Render(), r, w)) })
	flowOp("GET", "/runs", core.Read, func(x *api.Ctx, r *core.Repo, w *core.Workflow) error {
		return c.runs(x, r, " AND t.workflow_id=?", w.ID)
	})
	flowOp("GET", "/timing", core.Read, func(x *api.Ctx, r *core.Repo, w *core.Workflow) error { return x.OK(M{"billable": M{}}) })
	for _, v := range []struct{ path, state string }{{"/enable", "active"}, {"/disable", "disabled_manually"}} {
		flowOp("PUT", v.path, core.Write, func(x *api.Ctx, r *core.Repo, w *core.Workflow) error {
			if err := c.SetState(x.Ctx, r, w, v.state); err != nil {
				return err
			}
			return x.None()
		})
	}
	flowOp("POST", "/dispatches", core.Write, func(x *api.Ctx, r *core.Repo, w *core.Workflow) error {
		var in struct {
			Ref     string         `json:"ref"`
			Inputs  map[string]any `json:"inputs"`
			Details bool           `json:"return_run_details"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		run, err := c.Dispatch(x.Ctx, r, w, in.Ref, in.Inputs)
		if err != nil {
			return err
		}
		if in.Details && run != nil {
			y := x.Render()
			return x.OK(M{"workflow_run_id": run.ID, "run_url": y.API("/repos/%s/actions/runs/%d", r.Full(), run.ID), "html_url": y.Web("/%s/actions/runs/%d", r.Full(), run.ID)})
		}
		return x.None()
	})

	on("GET", "/runs", core.Read, func(x *api.Ctx, r *core.Repo) error { return c.runs(x, r, "") })
	runOp("GET", "", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error { return x.OK(c.runJSON(x.Render(), r, run)) })
	runOp("DELETE", "", core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		if err := c.deleteRun(x.Ctx, run); err != nil {
			return err
		}
		return x.None()
	})
	runOp("GET", "/attempts/{attempt_number}", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		v, err := c.attempt(x.Ctx, run, x.Int("attempt_number"))
		if err != nil {
			return err
		}
		return x.OK(c.runJSON(x.Render(), r, v))
	})
	list := func(x *api.Ctx, r *core.Repo, run *core.Run, js []*core.Job, err error) error {
		if err != nil {
			return err
		}
		return api.Counted(x, "jobs", c.visible(js), func(j *core.Job) any { return c.jobJSON(x.Render(), r, run, j) })
	}
	runOp("GET", "/jobs", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		if x.Q("filter") == "all" {
			js, err := db.Many[core.Job](x.Ctx, c.S.DB, "WHERE t.run_id=? ORDER BY t.id", run.ID)
			return list(x, r, run, js, err)
		}
		js, err := c.jobsOf(x.Ctx, run)
		return list(x, r, run, js, err)
	})
	runOp("GET", "/attempts/{attempt_number}/jobs", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		v, err := c.attempt(x.Ctx, run, x.Int("attempt_number"))
		if err != nil {
			return err
		}
		js, err := c.jobsOf(x.Ctx, v)
		return list(x, r, v, js, err)
	})
	logs := func(x *api.Ctx, run *core.Run) error {
		js, err := c.jobsOf(x.Ctx, run)
		if err != nil {
			return err
		}
		x.W.Header().Set("Content-Type", "application/zip")
		x.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="logs_%d.zip"`, run.ID))
		return c.zipLogs(x.Ctx, c.visible(js), x.W)
	}
	runOp("GET", "/logs", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error { return logs(x, run) })
	runOp("GET", "/attempts/{attempt_number}/logs", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		v, err := c.attempt(x.Ctx, run, x.Int("attempt_number"))
		if err != nil {
			return err
		}
		return logs(x, v)
	})
	runOp("DELETE", "/logs", core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		if run.Status != "completed" {
			return core.Bad(403, "The run isn't over yet.")
		}
		js, err := db.Many[core.Job](x.Ctx, c.S.DB, "WHERE t.run_id=?", run.ID)
		if err != nil {
			return err
		}
		for _, j := range js {
			c.dropLog(x.Ctx, j)
		}
		return x.None()
	})
	runOp("GET", "/artifacts", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		l, err := c.artifactsOf(x.Ctx, run.ID)
		if err != nil {
			return err
		}
		if n := x.Q("name"); n != "" {
			l = slices.DeleteFunc(l, func(a *core.Artifact) bool { return a.Name != n })
		}
		return api.Counted(x, "artifacts", l, func(a *core.Artifact) any { return c.artifactJSON(x.Render(), r, a) })
	})
	for _, v := range []struct {
		path  string
		force bool
	}{{"/cancel", false}, {"/force-cancel", true}} {
		runOp("POST", v.path, core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
			if run.Status == "completed" {
				return core.Bad(409, "Cannot cancel a workflow run that is completed.")
			}
			if err := c.cancel(x.Ctx, run.ID, v.force, ""); err != nil {
				return err
			}
			return x.JSON(202, M{})
		})
	}
	again := func(x *api.Ctx, r *core.Repo, run *core.Run, only func(*core.Job) bool) error {
		var in struct {
			Debug bool `json:"enable_debug_logging"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		if err := c.Rerun(x.Ctx, r, run, only, in.Debug); err != nil {
			return err
		}
		return x.JSON(201, M{})
	}
	runOp("POST", "/rerun", core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error { return again(x, r, run, nil) })
	runOp("POST", "/rerun-failed-jobs", core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error { return again(x, r, run, Failed) })
	runOp("POST", "/approve", core.Write, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		if err := c.Approve(x.Ctx, r, run); err != nil {
			return err
		}
		return x.JSON(201, M{})
	})
	runOp("GET", "/timing", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		d := int64(0)
		if run.Status == "completed" {
			d = (run.UpdatedAt - run.StartedAt) * 1000
		}
		return x.OK(M{"billable": M{}, "run_duration_ms": d})
	})
	runOp("GET", "/approvals", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		js, err := c.jobsOf(x.Ctx, run)
		if err != nil {
			return err
		}
		out := []any{}
		for _, j := range js {
			if ok, is := j.Data.V["approved"].(bool); is {
				e, _ := c.S.Environment(x.Ctx, r.ID, j.Environment)
				envs := []any{}
				if e != nil {
					envs = append(envs, x.Render().Environment(r, e))
				}
				out = append(out, M{"state": map[bool]string{true: "approved", false: "rejected"}[ok], "comment": flow.Text(j.Data.V["review"]), "environments": envs, "user": x.Render().UserID(num(j.Data.V, "reviewer"))})
			}
		}
		return x.OK(out)
	})
	runOp("GET", "/pending_deployments", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		out := []any{}
		for _, e := range c.Gates(x.Ctx, r, run) {
			m := x.Render().Environment(r, e)
			who := []any{}
			for _, v := range e.Reviewers.V {
				if v.Type == "User" {
					who = append(who, M{"type": "User", "reviewer": x.Render().UserID(v.ID)})
				} else if t, err := db.ByID[core.Team](x.Ctx, c.S.DB, v.ID); err == nil {
					who = append(who, M{"type": "Team", "reviewer": x.Render().Team(r.Owner, t)})
				}
			}
			out = append(out, M{"environment": M{"id": e.ID, "node_id": m["node_id"], "name": e.Name, "url": m["url"], "html_url": m["html_url"]}, "wait_timer": e.WaitMinutes, "wait_timer_started_at": nil, "current_user_can_approve": c.MayGate(x.Ctx, r, run, e, x.Viewer().User), "reviewers": who})
		}
		return x.OK(out)
	})
	runOp("POST", "/pending_deployments", core.Read, func(x *api.Ctx, r *core.Repo, run *core.Run) error {
		var in struct {
			Envs    []int64 `json:"environment_ids"`
			State   string  `json:"state"`
			Comment string  `json:"comment"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		if in.State != "approved" && in.State != "rejected" {
			return core.Bad(422, "state has to be approved or rejected")
		}
		if err := c.Gate(x.Ctx, r, run, in.Envs, in.State == "approved", in.Comment); err != nil {
			return err
		}
		ds, err := db.Many[core.Deployment](x.Ctx, c.S.DB, "WHERE t.job_id IN (SELECT id FROM jobs WHERE run_id=?) ORDER BY t.id", run.ID)
		if err != nil {
			return err
		}
		out := []any{}
		for _, d := range ds {
			out = append(out, x.Render().Deployment(r, d))
		}
		return x.OK(out)
	})

	on("GET", "/jobs/{job_id}", core.Read, func(x *api.Ctx, r *core.Repo) error {
		j, run, err := c.findJob(x.Ctx, r, x.Int("job_id"))
		if err != nil {
			return err
		}
		return x.OK(c.jobJSON(x.Render(), r, run, j))
	})
	on("GET", "/jobs/{job_id}/logs", core.Read, func(x *api.Ctx, r *core.Repo) error {
		j, _, err := c.findJob(x.Ctx, r, x.Int("job_id"))
		if err != nil {
			return err
		}
		var b strings.Builder
		if err := c.WholeLog(x.Ctx, j, &b); err != nil {
			return err
		}
		x.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err = io.WriteString(x.W, b.String())
		return quietly(err)
	})
	on("GET", "/jobs/{job_id}/steps/{step_number}/logs", core.Read, func(x *api.Ctx, r *core.Repo) error {
		j, _, err := c.findJob(x.Ctx, r, x.Int("job_id"))
		if err != nil {
			return err
		}
		b, err := c.Log(x.Ctx, j, int(x.Int("step_number")), 0)
		if err != nil {
			return err
		}
		x.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		x.W.Write(b)
		return nil
	})
	on("POST", "/jobs/{job_id}/rerun", core.Write, func(x *api.Ctx, r *core.Repo) error {
		j, run, err := c.findJob(x.Ctx, r, x.Int("job_id"))
		if err != nil {
			return err
		}
		return again(x, r, run, One(j))
	})

	on("GET", "/artifacts", core.Read, func(x *api.Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		if n := x.Q("name"); n != "" {
			q, args = q+" AND t.name=?", append(args, n)
		}
		l, err := db.Many[core.Artifact](x.Ctx, c.S.DB, q+" ORDER BY t.id DESC LIMIT 10000", args...)
		if err != nil {
			return err
		}
		return api.Counted(x, "artifacts", l, func(a *core.Artifact) any { return c.artifactJSON(x.Render(), r, a) })
	})
	art := func(method, pattern string, need core.Level, h func(x *api.Ctx, r *core.Repo, a *core.Artifact) error) {
		on(method, "/artifacts/{artifact_id}"+pattern, need, func(x *api.Ctx, r *core.Repo) error {
			a, err := db.ByID[core.Artifact](x.Ctx, c.S.DB, x.Int("artifact_id"))
			if err != nil || a.RepoID != r.ID {
				return core.ErrNotFound
			}
			return h(x, r, a)
		})
	}
	art("GET", "", core.Read, func(x *api.Ctx, r *core.Repo, a *core.Artifact) error { return x.OK(c.artifactJSON(x.Render(), r, a)) })
	art("DELETE", "", core.Write, func(x *api.Ctx, r *core.Repo, a *core.Artifact) error {
		if err := c.dropArtifact(x.Ctx, a); err != nil {
			return err
		}
		return x.None()
	})
	art("GET", "/{archive_format}", core.Read, func(x *api.Ctx, r *core.Repo, a *core.Artifact) error {
		if x.P["archive_format"] != "zip" {
			return core.ErrNotFound
		}
		if x.Viewer().User == nil && x.Viewer().Token == nil {
			return core.ErrLogin
		}
		return c.SendArtifact(x.Ctx, x.W, x.R, a)
	})

	on("GET", "/caches", core.Read, func(x *api.Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		if s := x.Q("ref"); s != "" {
			q, args = q+" AND t.ref=?", append(args, s)
		}
		l, err := db.Many[core.Cache](x.Ctx, c.S.DB, q+" ORDER BY t.id", args...)
		if err != nil {
			return err
		}
		if k := x.Q("key"); k != "" {
			l = slices.DeleteFunc(l, func(v *core.Cache) bool { return !strings.HasPrefix(v.Key, k) })
		}
		by := map[string]func(v *core.Cache) int64{"created_at": func(v *core.Cache) int64 { return v.CreatedAt }, "size_in_bytes": func(v *core.Cache) int64 { return v.Size }}[x.Q("sort")]
		if by == nil {
			by = func(v *core.Cache) int64 { return v.UsedAt }
		}
		slices.SortStableFunc(l, func(a, b *core.Cache) int {
			d := int(by(b) - by(a))
			if x.Q("direction") == "asc" {
				d = -d
			}
			return d
		})
		return api.Counted(x, "actions_caches", l, func(v *core.Cache) any {
			return M{"id": v.ID, "ref": v.Ref, "key": v.Key, "version": v.Version, "last_accessed_at": core.ISO(v.UsedAt), "created_at": core.ISO(v.CreatedAt), "size_in_bytes": v.Size}
		})
	})
	on("GET", "/cache/usage", core.Read, func(x *api.Ctx, r *core.Repo) error {
		n, _ := c.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM caches WHERE repo_id=?", r.ID)
		size, _ := c.S.DB.Int(x.Ctx, "SELECT COALESCE(SUM(size),0) FROM caches WHERE repo_id=?", r.ID)
		return x.OK(M{"full_name": r.Full(), "active_caches_size_in_bytes": size, "active_caches_count": n})
	})
	drop := func(x *api.Ctx, l []*core.Cache, err error) error {
		if err != nil {
			return err
		}
		if len(l) == 0 {
			return core.ErrNotFound
		}
		for _, v := range l {
			c.dropCache(x.Ctx, v)
		}
		return nil
	}
	on("DELETE", "/caches", core.Write, func(x *api.Ctx, r *core.Repo) error {
		if x.Q("key") == "" {
			return core.Bad(422, "key is needed")
		}
		q, args := "WHERE t.repo_id=? AND t.key=?", []any{r.ID, x.Q("key")}
		if s := x.Q("ref"); s != "" {
			q, args = q+" AND t.ref=?", append(args, s)
		}
		l, err := db.Many[core.Cache](x.Ctx, c.S.DB, q, args...)
		if err := drop(x, l, err); err != nil {
			return err
		}
		return x.OK(M{"total_count": len(l), "actions_caches": []any{}})
	})
	on("DELETE", "/caches/{cache_id}", core.Write, func(x *api.Ctx, r *core.Repo) error {
		l, err := db.Many[core.Cache](x.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.id=?", r.ID, x.Int("cache_id"))
		if err := drop(x, l, err); err != nil {
			return err
		}
		return x.None()
	})
	c.restPermissions()
	c.restVault()
	c.restRunners()
}

// SendArtifact answers with the file of an artifact.
func (c *CI) SendArtifact(ctx context.Context, w http.ResponseWriter, r *http.Request, a *core.Artifact) error {
	if a.Expired {
		return core.Bad(410, "Artifact has expired")
	}
	b, _, err := c.S.Blobs.Get(ctx, a.Blob)
	if err != nil {
		return err
	}
	defer b.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(a.Name)+".zip")
	http.ServeContent(w, r, "", time.Unix(a.CreatedAt, 0), b)
	return nil
}

// zipLogs packs the logs of jobs the way that clients expect: a file for each
// job and a directory with one for each step.
func (c *CI) zipLogs(ctx context.Context, js []*core.Job, w io.Writer) error {
	z := zip.NewWriter(w)
	clean := strings.NewReplacer("\r", "", "\n", "", "\t", " ", "/", "", ":", "", "<", "", ">", "", "\"", "", "|", "", "?", "", "*", "")
	for i, j := range js {
		name := clean.Replace(j.Name)
		if u := utf16.Encode([]rune(name)); len(u) > 90 {
			name = string(utf16.Decode(u[:90]))
		}
		all, err := z.Create(fmt.Sprintf("%d_%s.txt", i, name))
		if err != nil {
			return err
		}
		c.WholeLog(ctx, j, all)
		for _, s := range j.Steps.V {
			b, err := c.Log(ctx, j, s.Number, 0)
			if err != nil {
				continue
			}
			f, err := z.Create(fmt.Sprintf("%s/%d_%s.txt", name, s.Number, clean.Replace(s.Name)))
			if err != nil {
				return err
			}
			f.Write(b)
		}
	}
	return z.Close()
}

// SetState switches a workflow on or off.
func (c *CI) SetState(ctx context.Context, r *core.Repo, w *core.Workflow, state string) error {
	if err := c.S.Need(ctx, r, core.Write, "actions"); err != nil {
		return err
	}
	w.State, w.UpdatedAt = state, db.Now()
	if state == "active" {
		w.NextRun = next(w.Crons.V, time.Now())
		if u := core.From(ctx).User; u != nil {
			w.CronBy = u.ID
		}
	}
	c.S.Audit(ctx, 0, r.ID, "workflow."+state, M{"path": w.Path})
	return db.Save(ctx, c.S.DB, w, "state", "updated_at", "next_run", "cron_by")
}

// Failed picks the jobs of a run that didn't go well.
func Failed(j *core.Job) bool { return j.Conclusion == "failure" || j.Conclusion == "cancelled" }

// One picks one job.
func One(x *core.Job) func(*core.Job) bool { return func(j *core.Job) bool { return j.ID == x.ID } }

// Rerun runs a run again.
func (c *CI) Rerun(ctx context.Context, r *core.Repo, run *core.Run, only func(*core.Job) bool, debug bool) error {
	if err := c.S.Need(ctx, r, core.Write, "actions"); err != nil {
		return err
	}
	if err := c.S.NeedAddress(ctx); err != nil {
		return err
	}
	if !c.On(r) {
		return core.Bad(403, "Workflows are turned off in this repository.")
	}
	by := core.From(ctx).User
	if by == nil {
		by = c.S.CIBot(ctx)
	}
	return c.rerun(ctx, r, run, only, by, debug)
}

// Cancel stops a run.
func (c *CI) Cancel(ctx context.Context, r *core.Repo, run *core.Run) error {
	if err := c.S.Need(ctx, r, core.Write, "actions"); err != nil {
		return err
	}
	return c.cancel(ctx, run.ID, false, "")
}

// saveSettings keeps changed settings. Workflows that were off are looked up.
func (c *CI) saveSettings(ctx context.Context, r *core.Repo) error {
	if err := c.S.SaveRepo(ctx, r, "settings"); err != nil {
		return err
	}
	if c.On(r) {
		return c.sync(ctx, r, core.From(ctx).User)
	}
	return nil
}

func (c *CI) restPermissions() {
	get := func(pattern string, f func(x *api.Ctx, r *core.Repo) any) {
		c.A.OnRepo("GET", "/actions/permissions"+pattern, core.Admin, "administration", func(x *api.Ctx, r *core.Repo) error { return x.OK(f(x, r)) })
	}
	put := func(pattern string, f func(x *api.Ctx, r *core.Repo) error) {
		c.A.OnRepo("PUT", "/actions/permissions"+pattern, core.Admin, "administration", func(x *api.Ctx, r *core.Repo) error {
			if err := f(x, r); err != nil {
				return err
			}
			if err := c.saveSettings(x.Ctx, r); err != nil {
				return err
			}
			return x.None()
		})
	}
	get("", func(x *api.Ctx, r *core.Repo) any {
		return M{"enabled": !r.Settings.V.NoCI, "allowed_actions": or(r.Settings.V.AllowedActions, "all"), "selected_actions_url": x.Render().API("/repos/%s/actions/permissions/selected-actions", r.Full()), "sha_pinning_required": false}
	})
	put("", func(x *api.Ctx, r *core.Repo) error {
		var in struct {
			Enabled *bool  `json:"enabled"`
			Allowed string `json:"allowed_actions"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		if in.Enabled != nil {
			r.Settings.V.NoCI = !*in.Enabled
		}
		if in.Allowed != "" {
			if !slices.Contains([]string{"all", "local_only", "selected"}, in.Allowed) {
				return core.Bad(422, "allowed_actions is all, local_only or selected")
			}
			r.Settings.V.AllowedActions = in.Allowed
		}
		return nil
	})
	get("/workflow", func(_ *api.Ctx, r *core.Repo) any {
		return M{"default_workflow_permissions": map[bool]string{true: "write", false: "read"}[r.Settings.V.WorkflowWrite], "can_approve_pull_request_reviews": r.Settings.V.WorkflowReview}
	})
	put("/workflow", func(x *api.Ctx, r *core.Repo) error {
		var in struct {
			Default string `json:"default_workflow_permissions"`
			Review  *bool  `json:"can_approve_pull_request_reviews"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		if in.Default != "" {
			r.Settings.V.WorkflowWrite = in.Default == "write"
		}
		if in.Review != nil {
			r.Settings.V.WorkflowReview = *in.Review
		}
		return nil
	})
	get("/fork-pr-contributor-approval", func(_ *api.Ctx, r *core.Repo) any {
		return M{"approval_policy": or(r.Settings.V.ForkApproval, "first_time_contributors")}
	})
	put("/fork-pr-contributor-approval", func(x *api.Ctx, r *core.Repo) error {
		var in struct {
			Policy string `json:"approval_policy"`
		}
		if err := x.Decode(&in); err != nil {
			return err
		}
		if !slices.Contains([]string{"first_time_contributors_new_to_github", "first_time_contributors", "all_external_contributors"}, in.Policy) {
			return core.Bad(422, "approval_policy isn't known")
		}
		r.Settings.V.ForkApproval = in.Policy
		return nil
	})
	get("/artifact-and-log-retention", func(_ *api.Ctx, r *core.Repo) any {
		return M{"days": c.S.Cfg.CI.ArtifactDays, "maximum_allowed_days": c.S.Cfg.CI.ArtifactDays}
	})
	get("/access", func(_ *api.Ctx, r *core.Repo) any { return M{"access_level": "organization"} })
}

func (c *CI) restVault() {
	secret := func(x *api.Ctx, s *Secret, org bool) M {
		m := M{"name": s.Name, "created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt)}
		if org {
			m["visibility"] = s.Visibility
			if s.Visibility == "selected" {
				m["selected_repositories_url"] = strings.TrimSuffix(c.S.Cfg.Instance.URL+"/api/v3"+x.R.URL.Path, "/"+s.Name) + "/" + s.Name + "/repositories"
			}
		}
		if s.Kind == "variable" {
			m["value"], _ = c.S.Unseal(s.Value)
		}
		return m
	}
	type where func(x *api.Ctx) (Place, error)
	// The same operations are there for every kind and every place.
	ops := func(prefix, kind string, org bool, handle func(method, path string, h func(x *api.Ctx, p Place) error)) {
		word, name := "secrets", "secret_name"
		if kind == "variable" {
			word, name = "variables", "name"
		}
		base := prefix + "/" + word
		handle("GET", base, func(x *api.Ctx, p Place) error {
			l, err := c.All(x.Ctx, kind, p)
			if err != nil {
				return err
			}
			return api.Counted(x, word, l, func(s *Secret) any { return secret(x, s, org) })
		})
		handle("GET", base+"/{"+name+"}", func(x *api.Ctx, p Place) error {
			if kind != "variable" && x.P[name] == "public-key" {
				pub, _, id, err := c.key(x.Ctx)
				if err != nil {
					return err
				}
				return x.OK(M{"key_id": id, "key": b64std(pub[:])})
			}
			s, err := c.find(x.Ctx, kind, p, x.P[name])
			if err != nil {
				return err
			}
			return x.OK(secret(x, s, org))
		})
		handle("DELETE", base+"/{"+name+"}", func(x *api.Ctx, p Place) error {
			if err := c.Drop(x.Ctx, kind, p, x.P[name]); err != nil {
				return err
			}
			return x.None()
		})
		type body struct {
			Name       string  `json:"name"`
			Value      *string `json:"value"`
			Sealed     string  `json:"encrypted_value"`
			KeyID      string  `json:"key_id"`
			Visibility string  `json:"visibility"`
			Repos      []int64 `json:"selected_repository_ids"`
		}
		if kind != "variable" {
			handle("PUT", base+"/{"+name+"}", func(x *api.Ctx, p Place) error {
				var in body
				if err := x.Decode(&in); err != nil {
					return err
				}
				v, err := c.open(x.Ctx, in.Sealed, in.KeyID)
				if err != nil {
					return err
				}
				made, err := c.Put(x.Ctx, kind, p, x.P[name], v, in.Visibility, in.Repos)
				if err != nil {
					return err
				}
				if made {
					return x.JSON(201, M{})
				}
				return x.None()
			})
		} else {
			handle("POST", base, func(x *api.Ctx, p Place) error {
				var in body
				if err := x.Decode(&in); err != nil {
					return err
				}
				if _, err := c.find(x.Ctx, kind, p, in.Name); err == nil {
					return core.Bad(409, "Already exists - Variable already exists")
				}
				if in.Value == nil {
					return core.Bad(422, "value is needed")
				}
				if _, err := c.Put(x.Ctx, kind, p, in.Name, *in.Value, in.Visibility, in.Repos); err != nil {
					return err
				}
				return x.JSON(201, M{})
			})
			handle("PATCH", base+"/{"+name+"}", func(x *api.Ctx, p Place) error {
				var in body
				if err := x.Decode(&in); err != nil {
					return err
				}
				s, err := c.find(x.Ctx, kind, p, x.P[name])
				if err != nil {
					return err
				}
				v, err := c.S.Unseal(s.Value)
				if err != nil {
					return err
				}
				if in.Value != nil {
					v = *in.Value
				}
				repos := s.Repos.V
				if in.Repos != nil {
					repos = in.Repos
				}
				if in.Name != "" && !strings.EqualFold(in.Name, s.Name) {
					if err := c.Drop(x.Ctx, kind, p, s.Name); err != nil {
						return err
					}
				}
				if _, err := c.Put(x.Ctx, kind, p, or(in.Name, s.Name), v, or(in.Visibility, s.Visibility), repos); err != nil {
					return err
				}
				return x.None()
			})
		}
		if !org {
			return
		}
		change := func(method, path string, f func(x *api.Ctx, s *Secret) error) {
			handle(method, base+"/{"+name+"}/repositories"+path, func(x *api.Ctx, p Place) error {
				s, err := c.find(x.Ctx, kind, p, x.P[name])
				if err != nil {
					return err
				}
				if s.Visibility != "selected" {
					return core.Bad(409, "Visibility type is not set to selected")
				}
				if err := f(x, s); err != nil {
					return err
				}
				if err := db.Save(x.Ctx, c.S.DB, s, "repos"); err != nil {
					return err
				}
				return x.None()
			})
		}
		handle("GET", base+"/{"+name+"}/repositories", func(x *api.Ctx, p Place) error {
			s, err := c.find(x.Ctx, kind, p, x.P[name])
			if err != nil {
				return err
			}
			l := []*core.Repo{}
			for _, id := range s.Repos.V {
				if r, err := c.S.RepoByID(x.Ctx, id); err == nil {
					c.S.Owner(x.Ctx, r)
					l = append(l, r)
				}
			}
			return api.Counted(x, "repositories", l, func(r *core.Repo) any { return x.Render().MiniRepo(r) })
		})
		change("PUT", "", func(x *api.Ctx, s *Secret) error {
			var in body
			err := x.Decode(&in)
			s.Repos.V = in.Repos
			return err
		})
		change("PUT", "/{repository_id}", func(x *api.Ctx, s *Secret) error {
			if id := x.Int("repository_id"); !slices.Contains(s.Repos.V, id) {
				s.Repos.V = append(s.Repos.V, id)
			}
			return nil
		})
		change("DELETE", "/{repository_id}", func(x *api.Ctx, s *Secret) error {
			id := x.Int("repository_id")
			s.Repos.V = slices.DeleteFunc(s.Repos.V, func(v int64) bool { return v == id })
			return nil
		})
	}
	inRepo := func(perm string) func(method, path string, h func(x *api.Ctx, p Place) error) {
		return func(method, path string, h func(x *api.Ctx, p Place) error) {
			need := core.Write
			if method != "GET" {
				need = core.Admin
			}
			c.A.OnRepo(method, path, need, perm, func(x *api.Ctx, r *core.Repo) error { return h(x, Place{Repo: r.ID}) })
		}
	}
	inEnv := func(perm string) func(method, path string, h func(x *api.Ctx, p Place) error) {
		return func(method, path string, h func(x *api.Ctx, p Place) error) {
			c.A.OnRepo(method, path, core.Admin, perm, func(x *api.Ctx, r *core.Repo) error {
				e, err := c.S.Environment(x.Ctx, r.ID, x.P["environment_name"])
				if err != nil {
					return err
				}
				return h(x, Place{Repo: r.ID, Env: e.ID})
			})
		}
	}
	inOrg := func(perm string) func(method, path string, h func(x *api.Ctx, p Place) error) {
		return func(method, path string, h func(x *api.Ctx, p Place) error) {
			c.A.Handle(method, "/orgs/{org}"+path, func(x *api.Ctx) error {
				o, err := c.S.Org(x.Ctx, x.P["org"])
				if err != nil {
					return err
				}
				if err := c.S.NeedOrg(x.Ctx, o, "admin", true); err != nil {
					return err
				}
				return h(x, Place{Owner: o.ID})
			})
		}
	}
	for _, k := range []string{"actions", "dependabot", "codespaces"} {
		ops("/"+k, k, false, inRepo("secrets"))
		ops("/"+k, k, true, inOrg("organization_secrets"))
	}
	ops("/actions", "variable", false, inRepo("variables"))
	ops("/actions", "variable", true, inOrg("organization_variables"))
	ops("/environments/{environment_name}", "actions", false, inEnv("environments"))
	ops("/environments/{environment_name}", "variable", false, inEnv("environments"))
	for _, v := range []struct{ path, kind, key string }{{"/actions/organization-secrets", "actions", "secrets"}, {"/actions/organization-variables", "variable", "variables"}} {
		c.A.OnRepo("GET", v.path, core.Write, "secrets", func(x *api.Ctx, r *core.Repo) error {
			return api.Counted(x, v.key, c.FromOwner(x.Ctx, v.kind, r), func(s *Secret) any { return secret(x, s, false) })
		})
	}
}

func (c *CI) restRunners() {
	ops := func(handle func(method, path string, h func(x *api.Ctx, p Place) error)) {
		find := func(x *api.Ctx, p Place) (*core.Runner, error) {
			v, err := db.ByID[core.Runner](x.Ctx, c.S.DB, x.Int("runner_id"))
			if err != nil || v.OwnerID != p.Owner || v.RepoID != p.Repo {
				return nil, core.ErrNotFound
			}
			return v, nil
		}
		handle("GET", "/runners", func(x *api.Ctx, p Place) error {
			l, err := c.Runners(x.Ctx, p)
			if err != nil {
				return err
			}
			if n := x.Q("name"); n != "" {
				l = slices.DeleteFunc(l, func(v *core.Runner) bool { return v.Name != n })
			}
			return api.Counted(x, "runners", l, func(v *core.Runner) any { return c.runnerJSON(v) })
		})
		handle("GET", "/runners/downloads", func(x *api.Ctx, _ Place) error {
			return x.OK([]any{M{"os": runtime.GOOS, "architecture": map[string]string{"amd64": "x64"}[runtime.GOARCH], "download_url": c.S.Cfg.Instance.URL + "/_ci/runner?os=" + runtime.GOOS + "&arch=" + runtime.GOARCH, "filename": "merganser"}})
		})
		token := func(x *api.Ctx, p Place) error {
			t, exp, err := c.Invite(x.Ctx, p)
			if err != nil {
				return err
			}
			return x.JSON(201, M{"token": t, "expires_at": core.ISO(exp)})
		}
		handle("POST", "/runners/registration-token", token)
		handle("POST", "/runners/remove-token", token)
		handle("GET", "/runners/{runner_id}", func(x *api.Ctx, p Place) error {
			v, err := find(x, p)
			if err != nil {
				return err
			}
			return x.OK(c.runnerJSON(v))
		})
		handle("DELETE", "/runners/{runner_id}", func(x *api.Ctx, p Place) error {
			v, err := find(x, p)
			if err != nil {
				return err
			}
			c.S.DB.Exec(x.Ctx, "DELETE FROM runners WHERE id=?", v.ID)
			return x.None()
		})
		labels := func(method, path string, f func(x *api.Ctx, v *core.Runner) error) {
			handle(method, "/runners/{runner_id}/labels"+path, func(x *api.Ctx, p Place) error {
				v, err := find(x, p)
				if err != nil {
					return err
				}
				if f != nil {
					if err := f(x, v); err != nil {
						return err
					}
					if err := db.Save(x.Ctx, c.S.DB, v, "labels"); err != nil {
						return err
					}
				}
				l := c.runnerJSON(v)["labels"].([]any)
				return x.OK(M{"total_count": len(l), "labels": l})
			})
		}
		fixed := func(v *core.Runner) []string { return slices.Clone(v.Labels.V[:min(3, len(v.Labels.V))]) }
		var in struct{ Labels []string }
		labels("GET", "", nil)
		labels("POST", "", func(x *api.Ctx, v *core.Runner) error {
			in.Labels = nil
			if err := x.Decode(&in); err != nil {
				return err
			}
			for _, l := range in.Labels {
				if !slices.Contains(v.Labels.V, l) {
					v.Labels.V = append(v.Labels.V, l)
				}
			}
			return nil
		})
		labels("PUT", "", func(x *api.Ctx, v *core.Runner) error {
			in.Labels = nil
			if err := x.Decode(&in); err != nil {
				return err
			}
			v.Labels.V = append(fixed(v), in.Labels...)
			return nil
		})
		labels("DELETE", "", func(_ *api.Ctx, v *core.Runner) error { v.Labels.V = fixed(v); return nil })
		labels("DELETE", "/{name}", func(x *api.Ctx, v *core.Runner) error {
			v.Labels.V = append(fixed(v), slices.DeleteFunc(slices.Clone(v.Labels.V[min(3, len(v.Labels.V)):]), func(l string) bool { return l == x.P["name"] })...)
			return nil
		})
	}
	ops(func(method, path string, h func(x *api.Ctx, p Place) error) {
		c.A.OnRepo(method, "/actions"+path, core.Admin, "administration", func(x *api.Ctx, r *core.Repo) error { return h(x, Place{Repo: r.ID}) })
	})
	ops(func(method, path string, h func(x *api.Ctx, p Place) error) {
		c.A.Handle(method, "/orgs/{org}/actions"+path, func(x *api.Ctx) error {
			o, err := c.S.Org(x.Ctx, x.P["org"])
			if err != nil {
				return err
			}
			if err := c.S.NeedOrg(x.Ctx, o, "admin", true); err != nil {
				return err
			}
			return h(x, Place{Owner: o.ID})
		})
	})
	ops(func(method, path string, h func(x *api.Ctx, p Place) error) {
		c.A.Handle(method, "/enterprise/actions"+path, func(x *api.Ctx) error {
			if !x.Viewer().SiteAdmin() {
				return core.ErrNotFound
			}
			return h(x, Place{})
		})
	})
}

// Runners lists the registered runners of one place.
func (c *CI) Runners(ctx context.Context, p Place) ([]*core.Runner, error) {
	return db.Many[core.Runner](ctx, c.S.DB, "WHERE t.owner_id=? AND t.repo_id=? ORDER BY t.name", p.Owner, p.Repo)
}
