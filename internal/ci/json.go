package ci

import (
	"fmt"
	"net/url"
	"path"
	"strconv"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func iso(t int64) any {
	if t == 0 {
		return nil
	}
	return core.ISO(t)
}

func (c *CI) workflowJSON(x api.Render, r *core.Repo, w *core.Workflow) any {
	if w == nil {
		return nil
	}
	return M{"id": w.ID, "node_id": node.ID("W", w.ID), "name": w.Name, "path": w.Path, "state": w.State, "created_at": core.ISO(w.CreatedAt), "updated_at": core.ISO(w.UpdatedAt), "url": x.API("/repos/%s/actions/workflows/%d", r.Full(), w.ID),
		"html_url": x.Web("/%s/blob/%s/%s", r.Full(), url.PathEscape(r.Branch), w.Path), "badge_url": x.Web("/%s/actions/workflows/%s/badge.svg", r.Full(), url.PathEscape(path.Base(w.Path)))}
}

func (c *CI) runJSON(x api.Render, r *core.Repo, run *core.Run) M {
	u := x.API("/repos/%s/actions/runs/%d", r.Full(), run.ID)
	name := run.Path
	w, err := db.ByID[core.Workflow](x.Ctx, c.S.DB, run.WorkflowID)
	if err == nil {
		name = w.Name
	}
	m := M{"id": run.ID, "name": name, "node_id": node.ID("WFR", run.ID), "head_branch": null(run.HeadBranch), "head_sha": run.HeadID, "path": run.Path, "display_title": run.Title, "run_number": run.Number, "event": run.Event, "status": run.Status, "conclusion": null(run.Conclusion),
		"workflow_id": run.WorkflowID, "check_suite_id": run.SuiteID, "check_suite_node_id": node.ID("CS", run.SuiteID), "url": u, "html_url": x.Web("/%s/actions/runs/%d", r.Full(), run.ID), "pull_requests": []any{}, "created_at": core.ISO(run.CreatedAt), "updated_at": core.ISO(run.UpdatedAt),
		"actor": x.UserID(run.ActorID), "run_attempt": run.Attempt, "referenced_workflows": []any{}, "run_started_at": core.ISO(run.StartedAt), "triggering_actor": x.UserID(run.TriggerID),
		"jobs_url": u + "/jobs", "logs_url": u + "/logs", "check_suite_url": x.API("/repos/%s/check-suites/%d", r.Full(), run.SuiteID), "artifacts_url": u + "/artifacts", "cancel_url": u + "/cancel", "rerun_url": u + "/rerun", "previous_attempt_url": nil, "workflow_url": x.API("/repos/%s/actions/workflows/%d", r.Full(), run.WorkflowID),
		"repository": x.MiniRepo(r), "head_repository": nil, "head_commit": nil}
	if run.Status != "completed" {
		m["conclusion"] = nil // a cancel is noted before it is done
	}
	if run.Attempt > 1 {
		m["previous_attempt_url"] = u + "/attempts/" + strconv.FormatInt(run.Attempt-1, 10)
	}
	head := r
	if run.HeadRepoID != r.ID {
		if head, err = c.S.RepoByID(x.Ctx, run.HeadRepoID); err != nil {
			head = nil
		}
	}
	if head != nil {
		c.S.Owner(x.Ctx, head)
		m["head_repository"] = x.MiniRepo(head)
	}
	if cm, err := c.S.Git(r).Commit(run.HeadID); err == nil {
		m["head_commit"] = x.HeadCommit(cm)
	}
	if run.IssueID != 0 && num(run.Inputs.V, "pull") != 0 && run.HeadRepoID == r.ID {
		if p, err := db.One[core.Pull](x.Ctx, c.S.DB, "WHERE t.issue_id=?", run.IssueID); err == nil {
			api := x.API("/repos/%s", r.Full())
			mini := M{"id": r.ID, "url": api, "name": r.Name}
			m["pull_requests"] = []any{M{"id": p.ID, "number": num(run.Inputs.V, "pull"), "url": fmt.Sprintf("%s/pulls/%d", api, num(run.Inputs.V, "pull")), "head": M{"ref": p.HeadRef, "sha": p.HeadID, "repo": mini}, "base": M{"ref": p.BaseRef, "sha": p.BaseID, "repo": mini}}}
		}
	}
	return m
}

// apiStatus is the state of a job in words that clients know.
func apiStatus(j *core.Job) string {
	if j.Status == "blocked" {
		return "pending"
	}
	return j.Status
}

func (c *CI) jobJSON(x api.Render, r *core.Repo, run *core.Run, j *core.Job) M {
	u := x.API("/repos/%s/actions/jobs/%d", r.Full(), j.ID)
	name := run.Path
	if w, err := db.ByID[core.Workflow](x.Ctx, c.S.DB, run.WorkflowID); err == nil {
		name = w.Name
	}
	steps := []any{}
	for _, s := range j.Steps.V {
		steps = append(steps, M{"name": s.Name, "status": s.Status, "conclusion": null(s.Conclusion), "number": s.Number, "started_at": iso(s.StartedAt), "completed_at": iso(s.CompletedAt)})
	}
	labels := j.Labels.V
	if labels == nil {
		labels = []string{}
	}
	start := j.StartedAt
	if start == 0 {
		start = j.CreatedAt
	}
	m := M{"id": j.ID, "run_id": run.ID, "workflow_name": name, "head_branch": null(run.HeadBranch), "run_url": x.API("/repos/%s/actions/runs/%d", r.Full(), run.ID), "run_attempt": j.Attempt, "node_id": node.ID("CR", j.ID), "head_sha": run.HeadID, "url": u, "html_url": x.Web("/%s/actions/runs/%d/job/%d", r.Full(), run.ID, j.ID),
		"status": apiStatus(j), "conclusion": null(j.Conclusion), "created_at": core.ISO(j.CreatedAt), "started_at": core.ISO(start), "completed_at": iso(j.CompletedAt), "name": j.Name, "steps": steps, "check_run_url": x.API("/repos/%s/check-runs/%d", r.Full(), j.ID), "labels": labels, "runner_id": nil, "runner_name": null(j.RunnerName), "runner_group_id": nil, "runner_group_name": nil}
	if j.RunnerName != "" {
		m["runner_id"], m["runner_group_id"], m["runner_group_name"] = j.RunnerID, 1, "Default"
	}
	return m
}

func (c *CI) artifactJSON(x api.Render, r *core.Repo, a *core.Artifact) M {
	u := x.API("/repos/%s/actions/artifacts/%d", r.Full(), a.ID)
	m := M{"id": a.ID, "node_id": node.ID("MDg6QXJ0aWZhY3Q", a.ID), "name": a.Name, "size_in_bytes": a.Size, "url": u, "archive_download_url": u + "/zip", "expired": a.Expired, "digest": a.Digest, "created_at": core.ISO(a.CreatedAt), "updated_at": core.ISO(a.UpdatedAt), "expires_at": iso(a.ExpiresAt), "workflow_run": nil}
	if run, err := db.ByID[core.Run](x.Ctx, c.S.DB, a.RunID); err == nil {
		m["workflow_run"] = M{"id": run.ID, "repository_id": r.ID, "head_repository_id": run.HeadRepoID, "head_branch": run.HeadBranch, "head_sha": run.HeadID}
	}
	return m
}

func (c *CI) runnerJSON(v *core.Runner) M {
	labels := []any{}
	for i, l := range v.Labels.V {
		labels = append(labels, M{"id": i + 1, "name": l, "type": map[bool]string{true: "read-only", false: "custom"}[i < 3]})
	}
	return M{"id": v.ID, "name": v.Name, "os": v.OS, "status": map[bool]string{true: "online", false: "offline"}[v.Online()], "busy": v.Busy, "ephemeral": v.Ephemeral, "labels": labels, "runner_group_id": 1, "version": v.Version}
}
