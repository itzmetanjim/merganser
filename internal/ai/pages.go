package ai

import (
	"html/template"
	"slices"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

func (x *AI) pages() {
	w := x.Web
	w.AddPart("reviewer", x.choice)
	w.AddPart("pull", x.onPull)
	w.AddPart("issue", x.onIssue)
	w.AddPart("job", x.onJob)
	w.InRepo("POST", "/agents/{kind}/{n}", core.Write, x.ask)
	w.InRepo("GET", "/agents/runs/{id}", core.Read, x.live)
	w.InRepo("POST", "/agents/runs/{id}", core.Write, x.change)
	w.AddSettings("repo", web.Link{Group: "Integrations", Name: "AI agent", Path: "/agent", Icon: "bot", On: func(p *web.Page) bool { return !x.Off(p.Ctx) }})
	w.InRepo("GET", "/settings/agent", core.Admin, x.settings)
	w.InRepo("POST", "/settings/agent", core.Admin, x.save)
	w.AddSettings("admin", web.Link{Group: "Content", Name: "AI agents", Path: "/admin/agents", Icon: "bot"})
	w.Handle("GET", "/admin/agents", web.Admin(x.admin))
	w.Handle("POST", "/admin/agents", web.Admin(func(p *web.Page) error {
		off := p.F("off") == "1"
		if err := x.Switch(p.Ctx, off); err != nil {
			return err
		}
		return p.Go("/admin/agents", map[bool]string{true: "All AI features are off.", false: "AI features are on again, for the repositories that chose an agent."}[off])
	}))
}

// choice is the agent in the list of people who can be asked for a review.
func (x *AI) choice(p *web.Page, about any) (template.HTML, error) {
	g, u := x.Use(p.Ctx, p.Repo)
	if g == nil || u.Reviews == "" || !p.Can("write") {
		return "", nil
	}
	c := about.(*core.Pull)
	return p.HTML("agents/part", "agent-choice", web.M{"G": g, "Bot": p.U(g.Bot), "On": x.S.DB.Has(p.Ctx, "SELECT 1 FROM review_requests WHERE issue_id=? AND user_id=?", c.IssueID, g.Bot)})
}

func (x *AI) last(p *web.Page, kind string, id int64) *core.AgentRun {
	col := "issue_id"
	if kind == Job {
		col = "job_id"
	}
	n, err := db.One[core.AgentRun](p.Ctx, x.S.DB, "WHERE t.repo_id=? AND t.kind=? AND t."+col+"=? ORDER BY t.id DESC LIMIT 1", p.Repo.ID, kind, id)
	if err != nil {
		return nil
	}
	return n
}

// onPull says how a review is coming along. The review itself is among the
// others.
func (x *AI) onPull(p *web.Page, about any) (template.HTML, error) {
	if x.Off(p.Ctx) || p.User == nil {
		return "", nil
	}
	n := x.last(p, Review, about.(*core.Pull).IssueID)
	if n == nil || n.Status == "done" || n.Status == "stopped" || n.Status == "failed" && !p.Can("write") {
		return "", nil
	}
	return p.HTML("agents/part", "agent-run", x.data(p, n))
}

func (x *AI) onIssue(p *web.Page, about any) (template.HTML, error) {
	g, u := x.Use(p.Ctx, p.Repo)
	i := about.(*core.Issue)
	if g == nil || !u.Issues || !p.Can("write") {
		return "", nil
	}
	n := x.last(p, Issue, i.ID)
	if n == nil && !i.Open() {
		return "", nil
	}
	return p.HTML("agents/part", "agent-issue", web.M{"G": g, "I": i, "Run": x.data(p, n)})
}

func (x *AI) onJob(p *web.Page, about any) (template.HTML, error) {
	g, u := x.Use(p.Ctx, p.Repo)
	j := about.(*core.Job)
	if g == nil || !u.Jobs || x.CI == nil || !p.Can("write") || j.Conclusion != "failure" {
		return "", nil
	}
	return p.HTML("agents/part", "agent-job", web.M{"G": g, "J": j, "Run": x.data(p, x.last(p, Job, j.ID))})
}

func (x *AI) data(p *web.Page, n *core.AgentRun) web.M {
	if n == nil {
		return nil
	}
	d := web.M{"P": p, "N": n, "Name": n.Agent, "Live": n.Status == "waiting" || n.Status == "running"}
	if g := x.agent(n.Agent); g != nil {
		d["Name"] = g.Name
	}
	if n.Kind != Review && n.Status == "done" {
		var l []*core.Issue
		for _, k := range n.Result.V.Duplicates {
			if i, err := x.S.IssueByNumber(p.Ctx, p.Repo, k); err == nil {
				l = append(l, i)
			}
		}
		d["Same"] = l
		has, _ := x.S.IssueLabels(p.Ctx, n.IssueID)
		all, _ := x.S.RepoLabels(p.Ctx, p.Repo.ID)
		d["Labels"] = slices.DeleteFunc(all, func(l *core.Label) bool {
			return !slices.Contains(n.Result.V.Labels, l.Name) || slices.ContainsFunc(has[n.IssueID], func(o *core.Label) bool { return o.ID == l.ID })
		})
		d["Text"] = n.Result.V.Text
	}
	return d
}

func (x *AI) back(p *web.Page, n *core.AgentRun) string {
	switch n.Kind {
	case Job:
		if j, err := db.ByID[core.Job](p.Ctx, x.S.DB, n.JobID); err == nil {
			return p.Path("/actions/runs/%d/job/%d", j.RunID, j.ID)
		}
	default:
		if i, _, err := x.S.IssueByID(p.Ctx, n.IssueID); err == nil {
			return p.Path(map[bool]string{true: "/pull/%d", false: "/issues/%d"}[i.IsPull], i.Number)
		}
	}
	return p.Path("")
}

func (x *AI) ask(p *web.Page) error {
	id := p.N("n")
	switch p.V("kind") {
	case Issue:
		i, err := x.S.IssueByNumber(p.Ctx, p.Repo, id)
		if err != nil {
			return err
		}
		id = i.ID
	case Job:
		if j, err := db.ByID[core.Job](p.Ctx, x.S.DB, id); err != nil || j.RepoID != p.Repo.ID {
			return core.ErrNotFound
		}
	default:
		return core.ErrNotFound
	}
	n, err := x.Ask(p.Ctx, p.Repo, p.V("kind"), id)
	if err != nil {
		return err
	}
	return p.Go(x.back(p, n) + "#agent")
}

func (x *AI) find(p *web.Page) (*core.AgentRun, error) {
	n, err := db.ByID[core.AgentRun](p.Ctx, x.S.DB, p.N("id"))
	if err != nil || n.RepoID != p.Repo.ID || x.Off(p.Ctx) || p.User == nil || n.Kind != Review && !p.Can("write") {
		return nil, core.ErrNotFound
	}
	return n, nil
}

func (x *AI) live(p *web.Page) error {
	n, err := x.find(p)
	if err != nil {
		return err
	}
	return p.Partial("agents/part", "agent-run", x.data(p, n))
}

func (x *AI) change(p *web.Page) error {
	n, err := x.find(p)
	if err != nil {
		return err
	}
	switch p.F("do") {
	case "stop":
		if err := x.Stop(p.Ctx, p.Repo, n); err != nil {
			return err
		}
	case "labels":
		i, _, err := x.S.IssueByID(p.Ctx, n.IssueID)
		if err != nil {
			return err
		}
		if err := x.S.ChangeLabels(p.Ctx, p.Repo, i, p.Fs("label"), "add"); err != nil {
			return err
		}
	}
	return p.Go(x.back(p, n))
}

func (x *AI) settings(p *web.Page) error {
	if x.Off(p.Ctx) {
		return core.ErrNotFound
	}
	u := p.Repo.Settings.V.Agent
	if u == nil || x.agent(u.ID) == nil {
		u = &core.AgentUse{Reviews: "asked"} // what most want, once they have chosen one
	}
	l, err := db.Many[core.AgentRun](p.Ctx, x.S.DB, "WHERE t.repo_id=? ORDER BY t.id DESC LIMIT 20", p.Repo.ID)
	if err != nil {
		return err
	}
	return p.Settings("repo", "settings/agent", "AI agent", web.M{"Agents": x.agents, "U": u, "CI": x.CI != nil, "Runs": x.rows(p, l), "Guide": x.guide(p.Repo) != ""})
}

type row struct {
	*core.AgentRun
	Name, To, What string
	R              *core.Repo
}

func (x *AI) rows(p *web.Page, l []*core.AgentRun) []row {
	var out []row
	repo := p.Repo
	defer func() { p.Repo = repo }()
	for _, n := range l {
		w := row{AgentRun: n, Name: n.Agent}
		if g := x.agent(n.Agent); g != nil {
			w.Name = g.Name
		}
		r, err := x.S.RepoByID(p.Ctx, n.RepoID)
		if err != nil {
			continue
		}
		p.Repo, w.R = r, r
		w.To = x.back(p, n)
		w.What = map[string]string{Review: "Review of a pull request", Issue: "Triage of an issue", Job: "Why a job failed"}[n.Kind]
		out = append(out, w)
	}
	return out
}

func (x *AI) save(p *web.Page) error {
	u := &core.AgentUse{ID: p.F("agent"), Reviews: p.F("reviews"), Strangers: p.On("strangers"), Issues: p.On("issues"), Jobs: p.On("jobs")}
	if u.ID != "" && u.Reviews == "" && !u.Issues && !u.Jobs {
		return core.Bad(422, "Say what the agent may be asked for, or choose None.")
	}
	if err := x.Choose(p.Ctx, p.Repo, u); err != nil {
		return err
	}
	msg := "This repository uses no AI."
	if g := x.agent(u.ID); g != nil {
		msg = g.Name + " can be asked now."
	}
	return p.Go(p.Path("/settings/agent"), msg)
}

func (x *AI) admin(p *web.Page) error {
	l, err := db.Many[core.AgentRun](p.Ctx, x.S.DB, "ORDER BY t.id DESC LIMIT 30")
	if err != nil {
		return err
	}
	type use struct {
		*Agent
		Runs, Bad int64
	}
	var us []use
	for _, g := range x.agents {
		v := use{Agent: g}
		v.Runs, _ = x.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM agent_runs WHERE agent=? AND created_at>?", g.ID, db.Now()-30*86400)
		v.Bad, _ = x.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM agent_runs WHERE agent=? AND created_at>? AND status='failed'", g.ID, db.Now()-30*86400)
		us = append(us, v)
	}
	return p.Settings("admin", "settings/agents", "AI agents", web.M{"Off": x.Off(p.Ctx), "Agents": us, "Runs": x.rows(p, l)})
}
