package sites

import (
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (x *Sites) siteJSON(y api.Render, r *core.Repo, s *Site) M {
	kind := map[string]string{"branch": "legacy", "workflow": "workflow"}[s.Source]
	m := M{"url": y.API("/repos/%s/pages", r.Full()), "status": null(s.Status), "cname": null(s.Domain), "custom_404": false, "html_url": x.URL(y.Ctx, r, s), "build_type": kind, "public": s.Public, "protected_domain_state": nil, "pending_domain_unverified_at": nil, "https_enforced": s.HTTPS && x.S.Cfg.Secure()}
	if s.Source == "branch" {
		m["source"] = M{"branch": s.Branch, "path": s.Path}
	}
	return m
}

func (x *Sites) buildJSON(y api.Render, r *core.Repo, b *Build) M {
	return M{"url": y.API("/repos/%s/pages/builds/%d", r.Full(), b.ID), "status": b.Status, "error": M{"message": null(b.Error)}, "pusher": y.UserID(b.PusherID), "commit": b.CommitID, "duration": b.Took, "created_at": core.ISO(b.CreatedAt), "updated_at": core.ISO(b.UpdatedAt)}
}

type source struct {
	Branch string `json:"branch"`
	Path   string `json:"path"`
}

func (x *Sites) rest() {
	on := func(method, pattern string, need core.Level, h func(c *api.Ctx, r *core.Repo) error) {
		x.A.OnRepo(method, "/pages"+pattern, need, "pages", h)
	}
	with := func(method, pattern string, need core.Level, h func(c *api.Ctx, r *core.Repo, s *Site) error) {
		on(method, pattern, need, func(c *api.Ctx, r *core.Repo) error {
			s, err := x.Of(c.Ctx, r.ID)
			if err != nil {
				return err
			}
			return h(c, r, s)
		})
	}
	with("GET", "", core.Read, func(c *api.Ctx, r *core.Repo, s *Site) error { return c.OK(x.siteJSON(c.Render(), r, s)) })
	on("POST", "", core.Admin, func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			Type   string  `json:"build_type"`
			Source *source `json:"source"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		if _, err := x.Of(c.Ctx, r.ID); err == nil {
			return core.Bad(409, "This repository has a site already.")
		}
		s := &Site{Source: "branch", HTTPS: true, Public: !r.Private()}
		if in.Type == "workflow" {
			s.Source = "workflow"
		} else if in.Source == nil {
			return core.Bad(422, "Invalid request.\n\nsource is needed.")
		} else {
			s.Branch, s.Path = in.Source.Branch, in.Source.Path
		}
		if err := x.Save(c.Ctx, r, s); err != nil {
			return err
		}
		if s.Source == "branch" {
			if _, err := x.Rebuild(c.Ctx, r, s, c.Viewer().ID()); err != nil {
				return err
			}
		}
		return c.JSON(201, x.siteJSON(c.Render(), r, s))
	})
	with("PUT", "", core.Admin, func(c *api.Ctx, r *core.Repo, s *Site) error {
		var in struct {
			CNAME  *string `json:"cname"`
			HTTPS  *bool   `json:"https_enforced"`
			Public *bool   `json:"public"`
			Type   string  `json:"build_type"`
			Source any     `json:"source"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		if m, err := c.Map(); err == nil {
			if v, ok := m["cname"]; ok && v == nil {
				s.Domain = ""
			}
		}
		if in.CNAME != nil {
			s.Domain = *in.CNAME
		}
		if in.HTTPS != nil {
			s.HTTPS = *in.HTTPS
		}
		if in.Public != nil {
			s.Public = *in.Public
		}
		switch in.Type {
		case "legacy":
			s.Source = "branch"
		case "workflow":
			s.Source = "workflow"
		}
		build := false
		switch v := in.Source.(type) {
		case string: // the old way: a branch with /docs after it
			b, d, _ := strings.Cut(v, " ")
			s.Source, s.Branch, s.Path, build = "branch", b, "/"+strings.Trim(d, "/"), true
		case M:
			b, _ := v["branch"].(string)
			d, _ := v["path"].(string)
			s.Source, s.Branch, s.Path, build = "branch", or(b, s.Branch), or(d, "/"), true
		}
		if s.Source == "branch" && s.Branch == "" {
			s.Branch, s.Path = r.Branch, "/"
		}
		if err := x.Save(c.Ctx, r, s); err != nil {
			return err
		}
		if build {
			if _, err := x.Rebuild(c.Ctx, r, s, c.Viewer().ID()); err != nil {
				return err
			}
		}
		return c.None()
	})
	with("DELETE", "", core.Admin, func(c *api.Ctx, r *core.Repo, _ *Site) error {
		if err := x.Drop(c.Ctx, r); err != nil {
			return err
		}
		return c.None()
	})
	with("GET", "/builds", core.Write, func(c *api.Ctx, r *core.Repo, _ *Site) error {
		l, err := db.Many[Build](c.Ctx, x.S.DB, "WHERE t.repo_id=? ORDER BY t.id DESC LIMIT 1000", r.ID)
		if err != nil {
			return err
		}
		return api.List(c, l, func(b *Build) any { return x.buildJSON(c.Render(), r, b) })
	})
	with("POST", "/builds", core.Write, func(c *api.Ctx, r *core.Repo, s *Site) error {
		if _, err := x.Rebuild(c.Ctx, r, s, c.Viewer().ID()); err != nil {
			return err
		}
		return c.JSON(201, M{"url": c.Render().API("/repos/%s/pages/builds/latest", r.Full()), "status": "queued"})
	})
	one := func(c *api.Ctx, r *core.Repo, q string, args ...any) error {
		b, err := db.One[Build](c.Ctx, x.S.DB, "WHERE t.repo_id=?"+q, append([]any{r.ID}, args...)...)
		if err != nil {
			return core.ErrNotFound
		}
		return c.OK(x.buildJSON(c.Render(), r, b))
	}
	with("GET", "/builds/latest", core.Write, func(c *api.Ctx, r *core.Repo, _ *Site) error { return one(c, r, " ORDER BY t.id DESC") })
	with("GET", "/builds/{build_id}", core.Write, func(c *api.Ctx, r *core.Repo, _ *Site) error {
		return one(c, r, " AND t.id=?", c.Int("build_id"))
	})
	on("POST", "/deployments", core.Write, func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			Artifact int64  `json:"artifact_id"`
			URL      string `json:"artifact_url"`
			Version  string `json:"pages_build_version"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		if in.Artifact == 0 {
			// Only artifacts that are here can be meant.
			p := strings.Split(in.URL, "/artifacts/")
			in.Artifact, _ = strconv.ParseInt(strings.TrimSuffix(strings.Split(p[len(p)-1], "/")[0], "/zip"), 10, 64)
		}
		a, err := db.ByID[core.Artifact](c.Ctx, x.S.DB, in.Artifact)
		if err != nil || a.RepoID != r.ID || a.Expired {
			return core.Bad(400, "No such artifact.")
		}
		run, err := db.ByID[core.Run](c.Ctx, x.S.DB, a.RunID)
		if err != nil {
			return core.Bad(400, "No such artifact.")
		}
		u, err := x.Publish(c.Ctx, r, run, a)
		if err != nil {
			return err
		}
		return c.OK(M{"id": or(in.Version, run.HeadID), "status_url": c.Render().API("/repos/%s/pages/deployments/%s", r.Full(), or(in.Version, run.HeadID)), "page_url": u})
	})
	// Publishing is over by the time that the request above is answered.
	with("GET", "/deployments/{pages_deployment_id}", core.Read, func(c *api.Ctx, _ *core.Repo, _ *Site) error { return c.OK(M{"status": "succeed"}) })
	with("POST", "/deployments/{pages_deployment_id}/cancel", core.Write, func(c *api.Ctx, _ *core.Repo, _ *Site) error { return c.None() })
	with("GET", "/health", core.Admin, func(c *api.Ctx, r *core.Repo, s *Site) error {
		if s.Domain == "" {
			return core.Bad(400, "This site has no domain of its own.")
		}
		ok, why := x.reach(s)
		return c.OK(M{"domain": M{"host": s.Domain, "uri": x.URL(c.Ctx, r, s), "dns_resolves": ok, "is_valid": ok, "is_served_by_pages": ok, "reason": null(why)}, "alt_domain": nil})
	})
}

// reach checks from here whether a domain leads to this server.
func (x *Sites) reach(s *Site) (bool, string) {
	c := core.Client(x.S.Cfg.Limits.WebhookPrivate, 5*time.Second)
	r, err := c.Get(x.at(s.Domain) + "/.well-known/forge-site")
	if err != nil {
		return false, "The domain can't be reached."
	}
	r.Body.Close()
	if r.Header.Get("X-Forge-Site") != strconv.FormatInt(s.RepoID, 10) {
		return false, "The domain leads somewhere else."
	}
	return true, ""
}
