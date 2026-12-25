package api

import (
	"slices"

	"github.com/itzmetanjim/merganser/internal/core"
)

// protection serves the classic branch protection API on top of rulesets.
func (a *API) protection() {
	const base = "/branches/{branch*}/protection"
	load := func(c *Ctx, r *core.Repo) (*core.ClassicSettings, error) {
		if _, err := c.S.Git(r).Branch(c.P["branch"]); err != nil {
			return nil, core.Bad(404, "Branch not found")
		}
		_, s, err := c.S.ClassicFor(c.Ctx, r, c.P["branch"])
		if err != nil || s == nil {
			return nil, core.Bad(404, "Branch not protected")
		}
		return s, nil
	}
	save := func(c *Ctx, r *core.Repo, s *core.ClassicSettings) error {
		_, err := c.S.SetClassic(c.Ctx, r, c.P["branch"], s)
		return err
	}
	read := func(path string, f func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any) {
		a.repo("GET", base+path, core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
			s, err := load(c, r)
			if err != nil {
				return err
			}
			v := f(c, r, s)
			if v == nil {
				return core.ErrNotFound
			}
			return c.OK(v)
		})
	}
	change := func(method, path string, f func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error)) {
		a.repo(method, base+path, core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
			s, err := load(c, r)
			if err != nil {
				return err
			}
			v, err := f(c, r, s)
			if err != nil {
				return err
			}
			if err := save(c, r, s); err != nil {
				return err
			}
			if v == nil {
				return c.None()
			}
			return c.OK(v)
		})
	}
	read("", func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any { return c.classic(r, s) })
	a.repo("PUT", base, core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		if _, err := c.S.Git(r).Branch(c.P["branch"]); err != nil {
			return core.Bad(404, "Branch not found")
		}
		var s core.ClassicSettings
		if err := c.Decode(&s); err != nil {
			return err
		}
		if err := save(c, r, &s); err != nil {
			return err
		}
		return c.OK(c.classic(r, &s))
	})
	a.repo("DELETE", base, core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		if _, err := load(c, r); err != nil {
			return err
		}
		if err := save(c, r, nil); err != nil {
			return err
		}
		return c.None()
	})

	flag := func(path, key string, get func(*core.ClassicSettings) *bool) {
		show := func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any {
			return M{"url": c.self(), "enabled": *get(s)}
		}
		read(path, show)
		change("POST", path, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) {
			*get(s) = true
			return show(c, r, s), nil
		})
		change("DELETE", path, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) { *get(s) = false; return nil, nil })
	}
	flag("/enforce_admins", "enforce_admins", func(s *core.ClassicSettings) *bool { return &s.EnforceAdmins })
	flag("/required_signatures", "required_signatures", func(s *core.ClassicSettings) *bool { return &s.Signatures })

	sub := func(key string) func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any {
		return func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any { return c.classic(r, s)[key] }
	}
	const reviews, checks, limits = "required_pull_request_reviews", "required_status_checks", "restrictions"
	read("/"+reviews, sub(reviews))
	change("PATCH", "/"+reviews, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) {
		if s.Reviews == nil {
			s.Reviews = &core.ClassicReviews{}
		}
		if err := c.Decode(s.Reviews); err != nil {
			return nil, err
		}
		return c.classic(r, s)[reviews], nil
	})
	change("DELETE", "/"+reviews, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) { s.Reviews = nil; return nil, nil })
	read("/"+checks, sub(checks))
	change("PATCH", "/"+checks, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) {
		if s.Checks == nil {
			return nil, core.Bad(404, "Required status checks not enabled")
		}
		m, err := c.Map()
		if err != nil {
			return nil, err
		}
		if _, ok := m["contexts"]; ok {
			s.Checks.Checks = nil
		}
		if err := c.Decode(s.Checks); err != nil {
			return nil, err
		}
		if _, ok := m["checks"]; ok {
			s.Checks.Contexts = nil
			for _, k := range s.Checks.Checks {
				s.Checks.Contexts = append(s.Checks.Contexts, k.Context)
			}
		}
		return c.classic(r, s)[checks], nil
	})
	change("DELETE", "/"+checks, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) { s.Checks = nil; return nil, nil })

	// Lists that can be read, replaced, added to and cut down. The body is an
	// array, or an object that holds it.
	names := func(c *Ctx, key string) ([]string, error) {
		var l []string
		b := c.Body()
		if len(b) > 0 && b[0] == '[' {
			return l, c.Decode(&l)
		}
		m := map[string][]string{}
		err := c.Decode(&m)
		return m[key], err
	}
	lists := func(path, key string, get func(s *core.ClassicSettings) *[]string, show func(c *Ctx, r *core.Repo, l []string) any) {
		read(path, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) any {
			p := get(s)
			if p == nil {
				return nil
			}
			return show(c, r, *p)
		})
		for _, m := range []string{"POST", "PUT", "DELETE"} {
			change(m, path, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) {
				p := get(s)
				if p == nil {
					return nil, core.ErrNotFound
				}
				l, err := names(c, key)
				if err != nil {
					return nil, err
				}
				switch m {
				case "PUT":
					*p = l
				case "POST":
					for _, n := range l {
						if !slices.Contains(*p, n) {
							*p = append(*p, n)
						}
					}
				case "DELETE":
					*p = slices.DeleteFunc(*p, func(n string) bool { return slices.Contains(l, n) })
				}
				return show(c, r, *p), nil
			})
		}
	}
	lists("/"+checks+"/contexts", "contexts", func(s *core.ClassicSettings) *[]string {
		if s.Checks == nil {
			return nil
		}
		s.Checks.Checks = nil
		return &s.Checks.Contexts
	}, func(c *Ctx, r *core.Repo, l []string) any { return strs(l) })
	read("/"+limits, sub(limits))
	change("DELETE", "/"+limits, func(c *Ctx, r *core.Repo, s *core.ClassicSettings) (any, error) {
		s.Restrictions = nil
		return nil, nil
	})
	who := func(kind string) func(s *core.ClassicSettings) *[]string {
		return func(s *core.ClassicSettings) *[]string {
			if s.Restrictions == nil {
				return nil
			}
			return map[string]*[]string{"users": &s.Restrictions.Users, "teams": &s.Restrictions.Teams, "apps": &s.Restrictions.Apps}[kind]
		}
	}
	for _, k := range []string{"users", "teams", "apps"} {
		lists("/"+limits+"/"+k, k, who(k), func(c *Ctx, r *core.Repo, l []string) any {
			return c.actors(r, &core.ActorList{Users: l, Teams: l, Apps: l})[k]
		})
	}
}

// actors renders a list of people, teams and apps.
func (c *Ctx) actors(r *core.Repo, l *core.ActorList) M {
	x := c.r()
	us, ts, as := []any{}, []any{}, []any{}
	for _, n := range l.Users {
		if u, err := c.S.UserByLogin(c.Ctx, n); err == nil {
			us = append(us, x.User(u))
		}
	}
	if r.Owner.IsOrg() {
		for _, n := range l.Teams {
			if t, err := c.S.Team(c.Ctx, r.Owner, n); err == nil {
				ts = append(ts, x.Team(r.Owner, t))
			}
		}
	}
	for _, n := range l.Apps {
		if p, err := c.S.AppBySlug(c.Ctx, n); err == nil {
			as = append(as, x.App(p))
		}
	}
	return M{"users": us, "teams": ts, "apps": as}
}

func (c *Ctx) classic(r *core.Repo, s *core.ClassicSettings) M {
	b := c.r().API("/repos/%s/branches/%s/protection", r.Full(), esc(c.P["branch"]))
	on := func(v bool) M { return M{"enabled": v} }
	m := M{"url": b, "required_signatures": M{"url": b + "/required_signatures", "enabled": s.Signatures}, "enforce_admins": M{"url": b + "/enforce_admins", "enabled": s.EnforceAdmins}, "required_linear_history": on(s.Linear), "allow_force_pushes": on(s.ForcePushes), "allow_deletions": on(s.Deletions), "block_creations": on(s.BlockCreate),
		"required_conversation_resolution": on(s.Conversation), "lock_branch": on(s.Lock), "allow_fork_syncing": on(s.ForkSync)}
	if k := s.Checks; k != nil {
		l := []any{}
		names := k.Contexts
		if len(names) == 0 {
			for _, x := range k.Checks {
				names = append(names, x.Context)
			}
		}
		for _, n := range names {
			var id any
			for _, x := range k.Checks {
				if x.Context == n && x.AppID != nil {
					id = *x.AppID
				}
			}
			l = append(l, M{"context": n, "app_id": id})
		}
		m["required_status_checks"] = M{"url": b + "/required_status_checks", "strict": k.Strict, "contexts": strs(names), "contexts_url": b + "/required_status_checks/contexts", "checks": l}
	}
	if v := s.Reviews; v != nil {
		x := M{"url": b + "/required_pull_request_reviews", "dismiss_stale_reviews": v.DismissStale, "require_code_owner_reviews": v.CodeOwners, "required_approving_review_count": v.Count, "require_last_push_approval": v.LastPush}
		if v.Dismissal != nil {
			d := c.actors(r, v.Dismissal)
			u := b + "/dismissal_restrictions"
			d["url"], d["users_url"], d["teams_url"] = u, u+"/users", u+"/teams"
			x["dismissal_restrictions"] = d
		}
		if v.BypassAllowed != nil {
			x["bypass_pull_request_allowances"] = c.actors(r, v.BypassAllowed)
		}
		m["required_pull_request_reviews"] = x
	}
	if s.Restrictions != nil {
		x := c.actors(r, s.Restrictions)
		u := b + "/restrictions"
		x["url"], x["users_url"], x["teams_url"], x["apps_url"] = u, u+"/users", u+"/teams", u+"/apps"
		m["restrictions"] = x
	}
	return m
}
