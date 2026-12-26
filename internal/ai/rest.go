package ai

import (
	"context"
	"strconv"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// Choose sets what a repository uses an agent for. An empty ID is none.
func (x *AI) Choose(ctx context.Context, r *core.Repo, u *core.AgentUse) error {
	if err := x.S.Need(ctx, r, core.Admin, "administration"); err != nil {
		return err
	}
	switch u.Reviews {
	case "", "asked", "opened", "pushed":
	default:
		return core.Bad(422, "reviews must be asked, opened or pushed, or empty for never")
	}
	was := r.Settings.V.Agent
	switch {
	case u.ID == "":
		r.Settings.V.Agent = nil
	case x.agent(u.ID) == nil:
		return core.Bad(422, "There is no agent %q on this server.", u.ID)
	default:
		r.Settings.V.Agent = u
	}
	if was == nil && r.Settings.V.Agent == nil {
		return nil
	}
	x.S.Audit(ctx, 0, r.ID, "repo.agent", map[string]any{"agent": u.ID, "reviews": u.Reviews, "strangers": u.Strangers, "issues": u.Issues, "jobs": u.Jobs})
	if err := x.S.SaveRepo(ctx, r, "settings"); err != nil {
		return err
	}
	if u.ID == "" {
		l, _ := db.Many[core.AgentRun](ctx, x.S.DB, "WHERE t.repo_id=? AND t.status IN ('waiting','running')", r.ID)
		for _, n := range l {
			x.stop(ctx, n)
			x.unask(ctx, n)
		}
	}
	return nil
}

func (x *AI) rest() {
	on := func(h func(c *api.Ctx, r *core.Repo) error) func(c *api.Ctx, r *core.Repo) error {
		return func(c *api.Ctx, r *core.Repo) error {
			if x.Off(c.Ctx) {
				return core.ErrNotFound
			}
			return h(c, r)
		}
	}
	x.A.OnRepo("GET", "/agent", core.Admin, "administration", on(func(c *api.Ctx, r *core.Repo) error {
		return c.OK(x.useJSON(r))
	}))
	x.A.OnRepo("PUT", "/agent", core.Admin, "administration", on(func(c *api.Ctx, r *core.Repo) error {
		var u struct {
			Agent                   string
			Reviews                 string
			Strangers, Issues, Jobs bool
		}
		if err := c.Decode(&u); err != nil {
			return err
		}
		if err := x.Choose(c.Ctx, r, &core.AgentUse{ID: u.Agent, Reviews: u.Reviews, Strangers: u.Strangers, Issues: u.Issues, Jobs: u.Jobs}); err != nil {
			return err
		}
		return c.OK(x.useJSON(r))
	}))
	x.A.OnRepo("GET", "/agent-runs", core.Write, "pull_requests", on(func(c *api.Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		if s := c.Q("number"); s != "" {
			n, _ := strconv.ParseInt(s, 10, 64)
			i, err := x.S.IssueByNumber(c.Ctx, r, n)
			if err != nil {
				return err
			}
			q, args = q+" AND t.issue_id=?", append(args, i.ID)
		}
		l, err := db.Many[core.AgentRun](c.Ctx, x.S.DB, q+" ORDER BY t.id DESC LIMIT 1000", args...)
		if err != nil {
			return err
		}
		return api.List(c, l, func(n *core.AgentRun) any { return x.json(c, n) })
	}))
	x.A.OnRepo("POST", "/agent-runs", core.Write, "pull_requests", on(func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			IssueNumber int64 `json:"issue_number"`
			JobID       int64 `json:"job_id"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		kind, id := Job, in.JobID
		if in.IssueNumber != 0 {
			i, err := x.S.IssueByNumber(c.Ctx, r, in.IssueNumber)
			if err != nil {
				return err
			}
			if i.IsPull {
				g, _ := x.Use(c.Ctx, r)
				p, err := x.S.Pull(c.Ctx, r, i.Number)
				if err != nil {
					return err
				}
				if g == nil {
					return core.Bad(422, "This repository doesn't use an agent for that.")
				}
				if err := x.S.RequestReviews(c.Ctx, r, p, []string{"ai-" + g.ID + "[bot]"}, nil); err != nil {
					return err
				}
				n, err := db.One[core.AgentRun](c.Ctx, x.S.DB, "WHERE t.issue_id=? AND t.kind='review' ORDER BY t.id DESC LIMIT 1", i.ID)
				if err != nil {
					return err
				}
				return c.JSON(202, x.json(c, n))
			}
			kind, id = Issue, i.ID
		} else if j, err := db.ByID[core.Job](c.Ctx, x.S.DB, id); err != nil || j.RepoID != r.ID {
			return core.ErrNotFound
		}
		n, err := x.Ask(c.Ctx, r, kind, id)
		if err != nil {
			return err
		}
		return c.JSON(202, x.json(c, n))
	}))
	one := func(c *api.Ctx, r *core.Repo) (*core.AgentRun, error) {
		n, err := db.ByID[core.AgentRun](c.Ctx, x.S.DB, c.Int("id"))
		if err != nil || n.RepoID != r.ID {
			return nil, core.ErrNotFound
		}
		return n, nil
	}
	x.A.OnRepo("GET", "/agent-runs/{id}", core.Write, "pull_requests", on(func(c *api.Ctx, r *core.Repo) error {
		n, err := one(c, r)
		if err != nil {
			return err
		}
		return c.OK(x.json(c, n))
	}))
	x.A.OnRepo("DELETE", "/agent-runs/{id}", core.Write, "pull_requests", on(func(c *api.Ctx, r *core.Repo) error {
		n, err := one(c, r)
		if err != nil {
			return err
		}
		if err := x.Stop(c.Ctx, r, n); err != nil {
			return err
		}
		return c.None()
	}))
}

func (x *AI) useJSON(r *core.Repo) web.M {
	u := r.Settings.V.Agent
	if u == nil {
		u = &core.AgentUse{}
	}
	l := []web.M{}
	for _, g := range x.agents {
		l = append(l, web.M{"id": g.ID, "name": g.Name, "sends_to": g.SendsTo})
	}
	return web.M{"agent": u.ID, "reviews": u.Reviews, "strangers": u.Strangers, "issues": u.Issues, "jobs": u.Jobs, "available": l}
}

func (x *AI) json(c *api.Ctx, n *core.AgentRun) web.M {
	at := func(t int64) any {
		if t == 0 {
			return nil
		}
		return time.Unix(t, 0).UTC().Format(time.RFC3339)
	}
	m := web.M{"id": n.ID, "kind": n.Kind, "agent": n.Agent, "status": n.Status, "head_sha": n.HeadID, "created_at": at(n.CreatedAt), "started_at": at(n.StartedAt), "completed_at": at(n.DoneAt), "message": nil, "review_id": nil, "requested_by": nil}
	if n.Message != "" {
		m["message"] = n.Message
	}
	if n.ReviewID != 0 {
		m["review_id"] = n.ReviewID
	}
	if n.UserID != 0 {
		m["requested_by"] = c.Render().UserID(n.UserID)
	}
	if n.Kind != Review && n.Status == "done" {
		m["result"] = web.M{"text": n.Result.V.Text, "labels": append([]string{}, n.Result.V.Labels...), "duplicates": append([]int64{}, n.Result.V.Duplicates...)}
	}
	return m
}
