package ci

import (
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// spot is where a settings page belongs: a repository, an organization or
// the whole instance.
type spot struct {
	Place
	where string // repo, org, admin
	base  string
}

func (c *CI) settingsPages() {
	w := c.Web
	on := func(p *web.Page) bool { return p.Repo == nil || p.Repo.Mirror.V == nil }
	for _, l := range []web.Link{{Name: "What may run", Path: "/actions", Icon: "workflow"}, {Name: "Secrets and variables", Path: "/secrets", Icon: "lock"}, {Name: "Runners", Path: "/runners", Icon: "server"}} {
		l.Group, l.On = "Workflows", on
		w.AddSettings("repo", l)
		if l.Path != "/actions" {
			w.AddSettings("org", l)
		}
	}
	w.AddSettings("admin", web.Link{Group: "Machine room", Name: "Runners", Path: "/admin/runners", Icon: "server"})
	page := func(path string, get, post func(p *web.Page, s spot) error, admin bool) {
		in := func(h func(p *web.Page, s spot) error) web.Handler {
			return func(p *web.Page) error {
				switch {
				case p.Repo != nil:
					return h(p, spot{Place{Repo: p.Repo.ID}, "repo", p.Path("/settings")})
				case p.Org != nil:
					return h(p, spot{Place{Owner: p.Org.ID}, "org", "/orgs/" + p.Org.Login + "/settings"})
				}
				return h(p, spot{Place{}, "admin", "/admin"})
			}
		}
		w.InRepo("GET", "/settings"+path, core.Admin, web.Signed(in(get)))
		w.InRepo("POST", "/settings"+path, core.Admin, web.Signed(in(post)))
		if path == "/actions" {
			return
		}
		w.InOrg("GET", "/settings"+path, "admin", in(get))
		w.InOrg("POST", "/settings"+path, "admin", in(post))
		if admin {
			w.Handle("GET", "/admin"+path, web.Admin(in(get)))
			w.Handle("POST", "/admin"+path, web.Admin(in(post)))
		}
	}
	page("/actions", c.pageGeneral, c.postGeneral, false)
	page("/secrets", c.pageSecrets, c.postSecrets, false)
	page("/runners", c.pageRunners, c.postRunners, true)
}

func (c *CI) pageGeneral(p *web.Page, s spot) error {
	return p.Settings(s.where, "settings/ci-general", "What may run", web.M{"S": p.Repo.Settings.V, "Fork": or(p.Repo.Settings.V.ForkApproval, "first_time_contributors"), "Allowed": or(p.Repo.Settings.V.AllowedActions, "all")})
}

func (c *CI) postGeneral(p *web.Page, s spot) error {
	x := &p.Repo.Settings.V
	x.NoCI = !p.On("on")
	if f := p.F("fork"); slices.Contains([]string{"first_time_contributors_new_to_github", "first_time_contributors", "all_external_contributors"}, f) {
		x.ForkApproval = f
	}
	if a := p.F("allowed"); a == "all" || a == "local_only" {
		x.AllowedActions = a
	}
	x.WorkflowWrite, x.WorkflowReview = p.F("token") == "write", p.On("review")
	if err := c.S.SaveRepo(p.Ctx, p.Repo, "settings"); err != nil {
		return err
	}
	return p.Go(s.base+"/actions", "Saved.")
}

// Keep is a secret or variable on the page.
type Keep struct {
	*Secret
	Shown string
	Names string // of the repositories that may use it
}

func (c *CI) keeps(p *web.Page, kind string, at Place) []Keep {
	l, _ := c.All(p.Ctx, kind, at)
	out := []Keep{}
	for _, x := range l {
		k := Keep{Secret: x}
		if kind == "variable" {
			k.Shown, _ = c.S.Unseal(x.Value)
		}
		var ns []string
		for _, id := range x.Repos.V {
			if r, err := c.S.RepoByID(p.Ctx, id); err == nil {
				ns = append(ns, r.Name)
			}
		}
		k.Names = strings.Join(ns, ", ")
		out = append(out, k)
	}
	return out
}

func (c *CI) pageSecrets(p *web.Page, s spot) error {
	d := web.M{"To": s.base + "/secrets", "Secrets": c.keeps(p, "actions", s.Place), "Vars": c.keeps(p, "variable", s.Place)}
	if s.where == "repo" {
		type env struct {
			E             *core.Environment
			Secrets, Vars []Keep
		}
		var l []env
		es, _ := c.S.Environments(p.Ctx, p.Repo.ID)
		for _, e := range es {
			at := Place{Repo: p.Repo.ID, Env: e.ID}
			l = append(l, env{e, c.keeps(p, "actions", at), c.keeps(p, "variable", at)})
		}
		d["Envs"] = l
		d["OrgSecrets"], d["OrgVars"] = c.FromOwner(p.Ctx, "actions", p.Repo), c.FromOwner(p.Ctx, "variable", p.Repo)
	}
	return p.Settings(s.where, "settings/ci-secrets", "Secrets and variables", d)
}

func (c *CI) postSecrets(p *web.Page, s spot) error {
	kind, at := "actions", s.Place
	if p.F("kind") == "variable" {
		kind = "variable"
	}
	if id := p.FN("env"); id != 0 && s.where == "repo" {
		e, err := db.ByID[core.Environment](p.Ctx, c.S.DB, id)
		if err != nil || e.RepoID != p.Repo.ID {
			return core.ErrNotFound
		}
		at.Env = id
	}
	to := s.base + "/secrets"
	word := map[string]string{"actions": "secret", "variable": "variable"}[kind]
	if p.F("do") == "remove" {
		if err := c.Drop(p.Ctx, kind, at, p.F("name")); err != nil {
			return err
		}
		return p.Go(to, "The "+word+" is gone.")
	}
	var repos []int64
	vis := p.F("visibility")
	if s.where == "org" && vis == "selected" {
		for _, n := range strings.FieldsFunc(p.F("repos"), func(r rune) bool { return r == ',' || r == ' ' }) {
			_, name, ok := strings.Cut(n, "/")
			if !ok {
				name = n
			}
			r, err := c.S.Repo(p.Ctx, p.Org.Login, name, core.Read, "")
			if err != nil {
				return core.Bad(422, "There is no repository %s in %s.", name, p.Org.Login)
			}
			repos = append(repos, r.ID)
		}
	}
	v := p.Text("value")
	if kind == "actions" && v == "" {
		return core.Bad(422, "A secret needs a value.")
	}
	if _, err := c.Put(p.Ctx, kind, at, p.F("name"), v, vis, repos); err != nil {
		return err
	}
	return p.Go(to, "The "+word+" is kept.")
}

func (c *CI) pageRunners(p *web.Page, s spot) error { return c.showRunners(p, s, "") }

func (c *CI) showRunners(p *web.Page, s spot, token string) error {
	l, err := c.Runners(p.Ctx, s.Place)
	if err != nil {
		return err
	}
	x := c.S.Cfg.CI
	d := web.M{"To": s.base + "/runners", "L": l, "Token": token, "URL": c.S.Cfg.Instance.URL, "Built": x.Runner, "Labels": x.Labels, "Capacity": x.Capacity}
	if s.where != "admin" {
		up, _ := db.Many[core.Runner](p.Ctx, c.S.DB, "WHERE t.repo_id=0 AND (t.owner_id=0 OR t.owner_id=?) AND NOT (t.owner_id=? AND t.repo_id=?) ORDER BY t.name", c.ownerOf(p), s.Owner, s.Repo)
		d["Up"] = up
	} else {
		all, _ := db.Many[core.Runner](p.Ctx, c.S.DB, "WHERE t.owner_id<>0 OR t.repo_id<>0 ORDER BY t.name")
		type other struct {
			R  *core.Runner
			Of string
		}
		var os []other
		for _, r := range all {
			o := other{R: r}
			if r.RepoID != 0 {
				if q, err := c.S.RepoByID(p.Ctx, r.RepoID); err == nil {
					c.S.Owner(p.Ctx, q)
					o.Of = q.Full()
				}
			} else {
				o.Of = p.U(r.OwnerID).Login
			}
			os = append(os, o)
		}
		d["Others"] = os
		n := func(q string) int64 { v, _ := c.S.DB.Int(p.Ctx, q); return v }
		d["Queued"], d["Doing"] = n("SELECT COUNT(*) FROM jobs WHERE status='queued'"), n("SELECT COUNT(*) FROM jobs WHERE status='in_progress'")
	}
	return p.Settings(s.where, "settings/ci-runners", "Runners", d)
}

func (c *CI) ownerOf(p *web.Page) int64 {
	if p.Repo != nil {
		return p.Repo.OwnerID
	}
	if p.Org != nil {
		return p.Org.ID
	}
	return 0
}

func (c *CI) postRunners(p *web.Page, s spot) error {
	to := s.base + "/runners"
	switch p.F("do") {
	case "invite":
		t, _, err := c.Invite(p.Ctx, s.Place)
		if err != nil {
			return err
		}
		c.S.Audit(p.Ctx, s.Owner, s.Repo, "runner.invite", M{})
		return c.showRunners(p, s, t)
	case "remove", "labels":
		id, _ := strconv.ParseInt(p.F("id"), 10, 64)
		x, err := db.ByID[core.Runner](p.Ctx, c.S.DB, id)
		if err != nil || x.OwnerID != s.Owner || x.RepoID != s.Repo {
			return core.ErrNotFound
		}
		if p.F("do") == "labels" {
			x.Labels.V = x.Labels.V[:min(3, len(x.Labels.V))]
			for _, l := range strings.FieldsFunc(p.F("labels"), func(r rune) bool { return r == ',' || r == ' ' }) {
				if !slices.Contains(x.Labels.V, l) {
					x.Labels.V = append(x.Labels.V, l)
				}
			}
			if err := db.Save(p.Ctx, c.S.DB, x, "labels"); err != nil {
				return err
			}
			return p.Go(to, "The labels are saved.")
		}
		if _, err := c.S.DB.Exec(p.Ctx, "DELETE FROM runners WHERE id=?", x.ID); err != nil {
			return err
		}
		c.S.Audit(p.Ctx, s.Owner, s.Repo, "runner.remove", M{"name": x.Name})
		return p.Go(to, "The runner is gone.")
	}
	return core.ErrNotFound
}
