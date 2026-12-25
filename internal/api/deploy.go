package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

// Deployment is a deployment.
func (x Render) Deployment(r *core.Repo, d *core.Deployment) M {
	u := x.API("/repos/%s/deployments/%d", r.Full(), d.ID)
	var p any = M{}
	json.Unmarshal([]byte(d.Payload), &p)
	return M{"url": u, "id": d.ID, "node_id": node.ID("DE", d.ID), "sha": d.CommitID, "ref": d.Ref, "task": d.Task, "payload": p, "original_environment": d.Environment, "environment": d.Environment, "description": null(d.Desc), "creator": x.UserID(d.CreatorID), "created_at": core.ISO(d.CreatedAt), "updated_at": core.ISO(d.UpdatedAt), "statuses_url": u + "/statuses", "repository_url": x.API("/repos/%s", r.Full()), "transient_environment": d.Transient, "production_environment": d.Production, "performed_via_github_app": nil}
}

// DeploymentStatus is a state of a deployment.
func (x Render) DeploymentStatus(r *core.Repo, d *core.Deployment, s *core.DeploymentStatus) M {
	u := x.API("/repos/%s/deployments/%d", r.Full(), d.ID)
	return M{"url": fmt.Sprintf("%s/statuses/%d", u, s.ID), "id": s.ID, "node_id": node.ID("DES", s.ID), "state": s.State, "creator": x.UserID(s.CreatorID), "description": s.Desc, "environment": s.Environment, "target_url": pick(s.TargetURL, s.LogURL), "log_url": pick(s.LogURL, s.TargetURL), "environment_url": s.EnvURL, "created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt), "deployment_url": u, "repository_url": x.API("/repos/%s", r.Full()), "performed_via_github_app": nil}
}

// Environment is an environment with its safeguards.
func (x Render) Environment(r *core.Repo, e *core.Environment) M {
	rules := []any{}
	if e.WaitMinutes > 0 {
		rules = append(rules, M{"id": e.ID<<2 | 1, "node_id": node.ID("GA", e.ID<<2|1), "type": "wait_timer", "wait_timer": e.WaitMinutes})
	}
	if len(e.Reviewers.V) > 0 {
		rules = append(rules, M{"id": e.ID<<2 | 2, "node_id": node.ID("GA", e.ID<<2|2), "type": "required_reviewers", "prevent_self_review": e.NoSelfReview, "reviewers": list(e.Reviewers.V, func(v core.EnvReviewer) any {
			if v.Type == "Team" {
				t, err := db.ByID[core.Team](x.Ctx, x.S.DB, v.ID)
				if err != nil {
					return nil
				}
				return M{"type": "Team", "reviewer": x.Team(r.Owner, t)}
			}
			return M{"type": "User", "reviewer": x.UserID(v.ID)}
		})})
	}
	var pol any
	if p := e.Policy.V; p != nil {
		rules = append(rules, M{"id": e.ID<<2 | 3, "node_id": node.ID("GA", e.ID<<2|3), "type": "branch_policy"})
		pol = M{"protected_branches": p.Protected, "custom_branch_policies": !p.Protected}
	}
	return M{"id": e.ID, "node_id": node.ID("EN", e.ID), "name": e.Name, "url": x.API("/repos/%s/environments/%s", r.Full(), esc(e.Name)), "html_url": x.Web("/%s/deployments?environment=%s", r.Full(), esc(e.Name)), "created_at": core.ISO(e.CreatedAt), "updated_at": core.ISO(e.UpdatedAt), "protection_rules": rules, "deployment_branch_policy": pol}
}

func (a *API) deployments() {
	a.repo("GET", "/deployments", core.Read, "deployments", func(c *Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		for k, col := range map[string]string{"sha": "commit_id", "ref": "ref", "task": "task", "environment": "environment"} {
			if s := c.Q(k); s != "" && s != "none" {
				q += " AND t." + col + "=?"
				args = append(args, s)
			}
		}
		l, err := db.Many[core.Deployment](c.Ctx, c.S.DB, q+" ORDER BY t.id DESC LIMIT 2000", args...)
		if err != nil {
			return err
		}
		return List(c, l, func(d *core.Deployment) any { return c.r().Deployment(r, d) })
	})
	a.repo("POST", "/deployments", core.Write, "deployments", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Ref, Task, Environment string
			Description            *string
			Payload                json.RawMessage
			AutoMerge              *bool     `json:"auto_merge"`
			Contexts               *[]string `json:"required_contexts"`
			Transient              bool      `json:"transient_environment"`
			Production             *bool     `json:"production_environment"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Ref == "" {
			return core.Bad(422, "Invalid request.\n\n\"ref\" wasn't supplied.")
		}
		id, err := c.S.Resolve(c.Ctx, r, b.Ref)
		if err != nil {
			return core.Bad(422, "No ref found for: %s", b.Ref)
		}
		if b.AutoMerge == nil || *b.AutoMerge {
			// The branch gets the default branch first when it is behind.
			if _, err := c.S.Git(r).RefID("refs/heads/" + b.Ref); err == nil && b.Ref != r.Branch {
				if n, err := c.S.MergeBranch(c.Ctx, r, b.Ref, r.Branch, ""); err == nil && n != "" {
					return c.JSON(202, M{"message": "Auto-merged " + r.Branch + " into " + b.Ref + " on deployment."})
				} else if err != nil && core.StatusOf(err) == 409 {
					return core.Bad(409, "Conflict merging %s into %s.", r.Branch, b.Ref)
				}
			}
		}
		l, err := c.S.Checks(c.Ctx, r.ID, id)
		if err != nil {
			return err
		}
		if b.Contexts != nil {
			l = slices.DeleteFunc(l, func(k *core.Check) bool { return !slices.Contains(*b.Contexts, k.Name) })
			for _, n := range *b.Contexts {
				if !slices.ContainsFunc(l, func(k *core.Check) bool { return k.Name == n && k.Passed() }) {
					return core.Bad(409, "Conflict: Commit status checks failed for %s.", b.Ref)
				}
			}
		}
		if slices.ContainsFunc(l, func(k *core.Check) bool { return !k.Passed() }) {
			return core.Bad(409, "Conflict: Commit status checks failed for %s.", b.Ref)
		}
		d := &core.Deployment{Ref: b.Ref, Task: b.Task, Environment: b.Environment, Desc: val(b.Description), Payload: string(b.Payload), Transient: b.Transient}
		d.Production = b.Production != nil && *b.Production || b.Production == nil && pick(b.Environment, "production") == "production"
		if err := c.S.CreateDeployment(c.Ctx, r, d); err != nil {
			return err
		}
		m := c.r().Deployment(r, d)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	dep := func(method, path string, need core.Level, h func(c *Ctx, r *core.Repo, d *core.Deployment) error) {
		a.repo(method, "/deployments/{deployment_id}"+path, need, "deployments", func(c *Ctx, r *core.Repo) error {
			d, err := db.ByID[core.Deployment](c.Ctx, c.S.DB, c.Int("deployment_id"))
			if err != nil || d.RepoID != r.ID {
				return core.ErrNotFound
			}
			return h(c, r, d)
		})
	}
	dep("GET", "", core.Read, func(c *Ctx, r *core.Repo, d *core.Deployment) error { return c.OK(c.r().Deployment(r, d)) })
	dep("DELETE", "", core.Write, func(c *Ctx, r *core.Repo, d *core.Deployment) error {
		if s, err := c.S.LastDeploymentStatus(c.Ctx, d.ID); err == nil && s.State == "success" {
			if c.S.DB.Has(c.Ctx, "SELECT 1 FROM deployments WHERE repo_id=? AND environment=? AND id<>?", r.ID, d.Environment, d.ID) {
				return core.Bad(422, "We cannot delete an active deployment unless it is the only deployment in a given environment.")
			}
		}
		c.S.DB.Exec(c.Ctx, "DELETE FROM deployment_statuses WHERE deployment_id=?", d.ID)
		c.S.DB.Exec(c.Ctx, "DELETE FROM deployments WHERE id=?", d.ID)
		return c.None()
	})
	dep("GET", "/statuses", core.Read, func(c *Ctx, r *core.Repo, d *core.Deployment) error {
		l, err := c.S.DeploymentStatuses(c.Ctx, d.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(s *core.DeploymentStatus) any { return c.r().DeploymentStatus(r, d, s) })
	})
	dep("GET", "/statuses/{status_id}", core.Read, func(c *Ctx, r *core.Repo, d *core.Deployment) error {
		s, err := db.ByID[core.DeploymentStatus](c.Ctx, c.S.DB, c.Int("status_id"))
		if err != nil || s.DeploymentID != d.ID {
			return core.ErrNotFound
		}
		return c.OK(c.r().DeploymentStatus(r, d, s))
	})
	dep("POST", "/statuses", core.Write, func(c *Ctx, r *core.Repo, d *core.Deployment) error {
		var b struct {
			State, Description, Environment string
			Target                          string `json:"target_url"`
			Log                             string `json:"log_url"`
			Env                             string `json:"environment_url"`
			Inactive                        *bool  `json:"auto_inactive"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		s := &core.DeploymentStatus{State: b.State, Desc: b.Description, Environment: b.Environment, TargetURL: b.Target, LogURL: b.Log, EnvURL: b.Env}
		if err := c.S.AddDeploymentStatus(c.Ctx, r, d, s, b.Inactive == nil || *b.Inactive); err != nil {
			return err
		}
		return c.JSON(201, c.r().DeploymentStatus(r, d, s))
	})

	// Environments.
	a.repo("GET", "/environments", core.Read, "actions", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Environments(c.Ctx, r.ID)
		if err != nil {
			return err
		}
		return Counted(c, "environments", l, func(e *core.Environment) any { return c.r().Environment(r, e) })
	})
	env := func(method, path string, need core.Level, perm string, h func(c *Ctx, r *core.Repo, e *core.Environment) error) {
		a.repo(method, "/environments/{environment_name}"+path, need, perm, func(c *Ctx, r *core.Repo) error {
			e, err := c.S.Environment(c.Ctx, r.ID, c.P["environment_name"])
			if err != nil {
				return err
			}
			return h(c, r, e)
		})
	}
	env("GET", "", core.Read, "actions", func(c *Ctx, r *core.Repo, e *core.Environment) error { return c.OK(c.r().Environment(r, e)) })
	a.repo("PUT", "/environments/{environment_name}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		e, err := c.S.Environment(c.Ctx, r.ID, c.P["environment_name"])
		if err != nil {
			e = &core.Environment{Name: c.P["environment_name"]}
		}
		m, err := c.Map()
		if err != nil {
			return err
		}
		var b struct {
			Wait      int64              `json:"wait_timer"`
			NoSelf    bool               `json:"prevent_self_review"`
			Reviewers []core.EnvReviewer `json:"reviewers"`
			Policy    *struct {
				Protected bool `json:"protected_branches"`
				Custom    bool `json:"custom_branch_policies"`
			} `json:"deployment_branch_policy"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		e.WaitMinutes, e.NoSelfReview, e.Reviewers.V = b.Wait, b.NoSelf, b.Reviewers
		if _, ok := m["deployment_branch_policy"]; ok || e.ID == 0 {
			switch {
			case b.Policy == nil:
				e.Policy.V = nil
			case b.Policy.Protected == b.Policy.Custom:
				return core.Bad(422, "protected_branches and custom_branch_policies cannot have the same value")
			case e.Policy.V == nil:
				e.Policy.V = &core.DeployPolicy{Protected: b.Policy.Protected}
			default:
				e.Policy.V.Protected = b.Policy.Protected
			}
		}
		if err := c.S.SaveEnvironment(c.Ctx, r, e); err != nil {
			return err
		}
		return c.OK(c.r().Environment(r, e))
	})
	env("DELETE", "", core.Admin, "administration", func(c *Ctx, r *core.Repo, e *core.Environment) error {
		if err := c.S.DeleteEnvironment(c.Ctx, r, e); err != nil {
			return err
		}
		return c.None()
	})
	rule := func(d core.DeployRef) any {
		return M{"id": d.ID, "node_id": node.ID("DBP", d.ID), "name": d.Name, "type": pick(d.Type, "branch")}
	}
	rules := func(e *core.Environment) *core.DeployPolicy {
		if e.Policy.V == nil {
			return &core.DeployPolicy{}
		}
		return e.Policy.V
	}
	env("GET", "/deployment-branch-policies", core.Read, "actions", func(c *Ctx, r *core.Repo, e *core.Environment) error {
		return Counted(c, "branch_policies", rules(e).Rules, rule)
	})
	env("POST", "/deployment-branch-policies", core.Admin, "administration", func(c *Ctx, r *core.Repo, e *core.Environment) error {
		var b struct{ Name, Type string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if e.Policy.V == nil || e.Policy.V.Protected {
			return core.Bad(404, "Not Found or `deployment_branch_policy.custom_branch_policies` property for the environment is set to false.")
		}
		d := core.DeployRef{ID: 1, Name: strings.TrimSpace(b.Name), Type: pick(b.Type, "branch")}
		if d.Name == "" {
			return core.Invalid("DeploymentBranchPolicy", "name", "missing_field", "A policy needs a name pattern.")
		}
		for _, x := range e.Policy.V.Rules {
			d.ID = max(d.ID, x.ID+1)
			if x.Name == d.Name && x.Type == d.Type {
				c.W.Header().Set("Location", c.self())
				return c.JSON(303, rule(x))
			}
		}
		e.Policy.V.Rules = append(e.Policy.V.Rules, d)
		if err := c.S.SaveEnvironment(c.Ctx, r, e); err != nil {
			return err
		}
		return c.OK(rule(d))
	})
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		need, perm := core.Admin, "administration"
		if m == "GET" {
			need, perm = core.Read, "actions"
		}
		env(m, "/deployment-branch-policies/{branch_policy_id}", need, perm, func(c *Ctx, r *core.Repo, e *core.Environment) error {
			l := rules(e).Rules
			i := slices.IndexFunc(l, func(d core.DeployRef) bool { return d.ID == c.Int("branch_policy_id") })
			if i < 0 {
				return core.ErrNotFound
			}
			switch m {
			case "PUT":
				var b struct{ Name string }
				if err := c.Decode(&b); err != nil {
					return err
				}
				l[i].Name = pick(strings.TrimSpace(b.Name), l[i].Name)
			case "DELETE":
				e.Policy.V.Rules = slices.Delete(l, i, i+1)
			}
			if m != "GET" {
				if err := c.S.SaveEnvironment(c.Ctx, r, e); err != nil {
					return err
				}
			}
			if m == "DELETE" {
				return c.None()
			}
			return c.OK(rule(l[i]))
		})
	}
	env("GET", "/deployment_protection_rules", core.Read, "actions", func(c *Ctx, r *core.Repo, e *core.Environment) error {
		return c.OK(M{"total_count": 0, "custom_deployment_protection_rules": []any{}})
	})
	env("GET", "/deployment_protection_rules/apps", core.Read, "actions", func(c *Ctx, r *core.Repo, e *core.Environment) error {
		return c.OK(M{"total_count": 0, "available_custom_deployment_protection_rule_integrations": []any{}})
	})
}
