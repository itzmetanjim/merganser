package api

import (
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

// Alert shows a finding in the form that its kind has.
func (x Render) Alert(r *core.Repo, v *core.Alert) M {
	seg := map[string]string{"secret": "secret-scanning", "dependency": "dependabot", "code": "code-scanning"}[v.Kind]
	web := map[string]string{"secret": "secret-scanning", "dependency": "dependencies", "code": "code-scanning"}[v.Kind]
	u := x.API("/repos/%s/%s/alerts/%d", r.Full(), seg, v.Number)
	var by any
	if v.ResolvedBy != 0 {
		by = x.UserID(v.ResolvedBy)
	}
	m := M{"number": v.Number, "created_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "url": u, "html_url": x.Web("/%s/security/%s/%d", r.Full(), web, v.Number), "state": v.State}
	d := v.Data.V
	switch v.Kind {
	case "secret":
		m["locations_url"], m["resolution"], m["resolved_at"], m["resolved_by"], m["resolution_comment"] = u+"/locations", null(v.Resolution), core.ISO(v.ResolvedAt), by, null(v.Comment)
		m["secret_type"], m["secret_type_display_name"], m["secret"] = d["type"], v.Title, d["secret"]
		m["push_protection_bypassed"], m["push_protection_bypassed_by"], m["push_protection_bypassed_at"] = d["bypassed"] == true, nil, nil
		if d["bypassed"] == true {
			id, _ := d["bypassed_by"].(float64)
			m["push_protection_bypassed_by"], m["push_protection_bypassed_at"] = x.UserID(int64(id)), core.ISO(v.CreatedAt)
		}
		m["validity"], m["publicly_leaked"], m["multi_repo"], m["is_base64_encoded"] = "unknown", r.Visibility == "public", false, false
	case "dependency":
		m["dismissed_at"], m["dismissed_by"], m["dismissed_reason"], m["dismissed_comment"], m["fixed_at"], m["auto_dismissed_at"] = core.ISO(v.ResolvedAt), by, null(v.Resolution), null(v.Comment), core.ISO(v.FixedAt), nil
		pkg := M{"ecosystem": d["ecosystem"], "name": d["package"]}
		vuln := M{"package": pkg, "severity": v.Severity, "vulnerable_version_range": d["range"], "first_patched_version": nil}
		if s, _ := d["patched"].(string); s != "" {
			vuln["first_patched_version"] = M{"identifier": s}
		}
		ids := []any{}
		l, _ := d["ids"].([]any)
		for _, id := range l {
			s, _ := id.(string)
			t, _, _ := strings.Cut(s, "-")
			ids = append(ids, M{"type": t, "value": s})
		}
		m["dependency"] = M{"package": pkg, "manifest_path": v.Path, "scope": or(str(d["scope"]), "runtime"), "relationship": "unknown"}
		m["security_vulnerability"] = vuln
		m["security_advisory"] = M{"ghsa_id": d["ghsa"], "cve_id": d["cve"], "summary": v.Title, "description": d["description"], "severity": v.Severity, "identifiers": ids, "references": []any{}, "published_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "withdrawn_at": nil, "vulnerabilities": []any{vuln}, "cvss": M{"vector_string": d["cvss"], "score": 0.0}, "cwes": []any{}}
	case "code":
		m["dismissed_at"], m["dismissed_by"], m["dismissed_reason"], m["dismissed_comment"], m["fixed_at"] = core.ISO(v.ResolvedAt), by, null(v.Resolution), null(v.Comment), core.ISO(v.FixedAt)
		m["instances_url"] = u + "/instances"
		m["rule"] = M{"id": d["rule"], "severity": or(str(d["level"]), "warning"), "security_severity_level": null(v.Severity), "description": v.Title, "name": d["rule"], "full_description": d["help"], "tags": []any{}, "help": d["help"]}
		m["tool"] = M{"name": d["tool"], "guid": nil, "version": d["tool_version"]}
		m["most_recent_instance"] = x.codeInstance(v)
	}
	return m
}

func (x Render) codeInstance(v *core.Alert) M {
	d := v.Data.V
	return M{"ref": v.Ref, "analysis_key": d["category"], "category": d["category"], "environment": "{}", "state": v.State, "commit_sha": v.CommitID, "message": M{"text": d["message"]}, "location": M{"path": v.Path, "start_line": v.Line, "end_line": v.Line, "start_column": 1, "end_column": 1}, "classifications": []any{}}
}

func str(v any) string { s, _ := v.(string); return s }

// Advisory is a security advisory of a repository.
func (x Render) Advisory(r *core.Repo, v *core.Advisory) M {
	ids := []any{M{"type": "GHSA", "value": v.UID}}
	if v.CVE != "" {
		ids = append(ids, M{"type": "CVE", "value": v.CVE})
	}
	pk := list(v.Packages.V, func(p core.AdvPkg) any {
		return M{"package": M{"ecosystem": p.Ecosystem, "name": p.Name}, "vulnerable_version_range": null(p.Vulnerable), "patched_versions": null(p.Patched), "vulnerable_functions": strs(p.Functions)}
	})
	cr := list(v.Credits.V, func(s string) any { return M{"login": s, "type": "reporter"} })
	return M{"ghsa_id": v.UID, "cve_id": null(v.CVE), "url": x.API("/repos/%s/security-advisories/%s", r.Full(), v.UID), "html_url": x.Web("/%s/security/advisories/%s", r.Full(), v.UID), "summary": v.Summary, "description": null(v.Desc), "severity": null(v.Severity), "author": x.UserID(v.AuthorID), "publisher": nil, "identifiers": ids, "state": v.State,
		"created_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "published_at": core.ISO(v.PublishedAt), "closed_at": core.ISO(v.ClosedAt), "withdrawn_at": nil, "submission": map[bool]any{true: M{"accepted": v.State != "triage"}, false: nil}[v.Reported], "vulnerabilities": pk, "cvss": M{"vector_string": null(v.CVSS), "score": nil},
		"cwes": list(v.CWEs.V, func(s string) any { return M{"cwe_id": s, "name": s} }), "cwe_ids": strs(v.CWEs.V), "credits": cr, "credits_detailed": []any{}, "collaborating_users": nil, "collaborating_teams": nil, "private_fork": nil}
}

func (a *API) security() {
	for kind, seg := range map[string]string{"secret": "secret-scanning", "dependency": "dependabot", "code": "code-scanning"} {
		comp := map[string]bool{"secret": a.S.Cfg.Components.SecretScanning, "dependency": a.S.Cfg.Components.Dependencies, "code": a.S.Cfg.Components.CodeScanning}[kind]
		if !comp {
			continue
		}
		perm := map[string]string{"secret": "secret_scanning_alerts", "dependency": "vulnerability_alerts", "code": "security_events"}[kind]
		off := map[string]string{"secret": "Secret scanning is disabled on this repository.", "dependency": "Dependency alerts are disabled for this repository.", "code": "Code scanning is not enabled for this repository."}[kind]
		a.repo("GET", "/"+seg+"/alerts", core.Write, perm, func(c *Ctx, r *core.Repo) error {
			if !c.S.AlertsOn(r, kind) {
				return core.Bad(map[string]int{"secret": 404, "dependency": 403, "code": 404}[kind], "%s", off)
			}
			l, err := c.S.Alerts(c.Ctx, r, kind, c.Q("state"))
			if err != nil {
				return err
			}
			if s := c.Q("severity"); s != "" {
				keep := l[:0]
				for _, x := range l {
					if strings.Contains(","+s+",", ","+x.Severity+",") {
						keep = append(keep, x)
					}
				}
				l = keep
			}
			return List(c, l, func(x *core.Alert) any { return c.r().Alert(r, x) })
		})
		if kind == "secret" {
			a.repo("POST", "/"+seg+"/push-protection-bypasses", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
				var b struct {
					Reason string
					ID     string `json:"placeholder_id"`
				}
				if err := c.Decode(&b); err != nil {
					return err
				}
				what, until, err := c.S.LetSecret(c.Ctx, r, b.ID, b.Reason)
				if err != nil {
					return err
				}
				return c.OK(M{"reason": b.Reason, "expire_at": core.ISO(until), "token_type": what})
			})
		}
		one := func(method, path string, h func(c *Ctx, r *core.Repo, x *core.Alert) error) {
			a.repo(method, "/"+seg+"/alerts/{alert_number}"+path, core.Write, perm, func(c *Ctx, r *core.Repo) error {
				x, err := c.S.Alert(c.Ctx, r, kind, c.Int("alert_number"))
				if err != nil {
					return err
				}
				return h(c, r, x)
			})
		}
		one("GET", "", func(c *Ctx, r *core.Repo, x *core.Alert) error { return c.OK(c.r().Alert(r, x)) })
		one("PATCH", "", func(c *Ctx, r *core.Repo, x *core.Alert) error {
			var b struct {
				State      string
				Resolution string
				Reason     string `json:"dismissed_reason"`
				Comment    string `json:"dismissed_comment"`
				Comment2   string `json:"resolution_comment"`
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			if err := c.S.ResolveAlert(c.Ctx, r, x, b.State, b.Resolution+b.Reason, b.Comment+b.Comment2); err != nil {
				return err
			}
			return c.OK(c.r().Alert(r, x))
		})
		switch kind {
		case "secret":
			one("GET", "/locations", func(c *Ctx, r *core.Repo, x *core.Alert) error {
				blob := ""
				if e, err := c.S.Git(r).Entry(c.Ctx, x.CommitID, x.Path); err == nil {
					blob = e.ID
				}
				p := c.r()
				return c.OK([]any{M{"type": "commit", "details": M{"path": x.Path, "start_line": x.Line, "end_line": x.Line, "start_column": 1, "end_column": 1, "blob_sha": blob, "blob_url": p.API("/repos/%s/git/blobs/%s", r.Full(), blob), "commit_sha": x.CommitID, "commit_url": p.API("/repos/%s/git/commits/%s", r.Full(), x.CommitID)}}})
			})
		case "code":
			one("GET", "/instances", func(c *Ctx, r *core.Repo, x *core.Alert) error { return c.OK([]any{c.r().codeInstance(x)}) })
		}
		if a.S.Cfg.Components.Orgs {
			a.org("GET", "/"+seg+"/alerts", "admin", func(c *Ctx, o *core.User) error {
				q, args := "WHERE t.kind=? AND t.repo_id IN (SELECT id FROM repos WHERE owner_id=?)", []any{kind, o.ID}
				if s := c.Q("state"); s != "" {
					q += " AND t.state IN (?)"
					args = append(args, strings.Split(s, ","))
				}
				l, err := db.Many[core.Alert](c.Ctx, c.S.DB, q+" ORDER BY t.id DESC", args...)
				if err != nil {
					return err
				}
				return List(c, l, func(x *core.Alert) any {
					r, err := c.S.RepoByID(c.Ctx, x.RepoID)
					if err != nil {
						return nil
					}
					m := c.r().Alert(r, x)
					m["repository"] = c.r().MiniRepo(r)
					return m
				})
			})
		}
	}
	if !a.S.Cfg.Components.Advisories {
		return
	}
	type body struct {
		Summary, Description, Severity *string
		CVE                            *string   `json:"cve_id"`
		CVSS                           *string   `json:"cvss_vector_string"`
		CWEs                           *[]string `json:"cwe_ids"`
		State                          *string
		Credits                        []struct{ Login string }
		Vulnerabilities                []struct {
			Package   struct{ Ecosystem, Name string }
			Range     string   `json:"vulnerable_version_range"`
			Patched   string   `json:"patched_versions"`
			Functions []string `json:"vulnerable_functions"`
		}
	}
	save := func(c *Ctx, r *core.Repo, x *core.Advisory) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		for v, to := range map[*string]*string{b.Summary: &x.Summary, b.Description: &x.Desc, b.Severity: &x.Severity, b.CVE: &x.CVE, b.CVSS: &x.CVSS} {
			if v != nil {
				*to = *v
			}
		}
		if b.State != nil {
			if !strings.Contains(" triage draft published closed ", " "+*b.State+" ") {
				return core.Invalid("RepositoryAdvisory", "state", "invalid", "state must be draft, published or closed")
			}
			x.State = *b.State
		}
		if b.CWEs != nil {
			x.CWEs.V = *b.CWEs
		}
		if b.Credits != nil {
			x.Credits.V = nil
			for _, k := range b.Credits {
				x.Credits.V = append(x.Credits.V, k.Login)
			}
		}
		if b.Vulnerabilities != nil {
			x.Packages.V = nil
			for _, v := range b.Vulnerabilities {
				x.Packages.V = append(x.Packages.V, core.AdvPkg{Ecosystem: v.Package.Ecosystem, Name: v.Package.Name, Vulnerable: v.Range, Patched: v.Patched, Functions: v.Functions})
			}
		}
		return c.S.SaveAdvisory(c.Ctx, r, x)
	}
	a.repo("GET", "/security-advisories", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Advisories(c.Ctx, r, c.Q("state"))
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Advisory) any { return c.r().Advisory(r, x) })
	})
	a.repo("POST", "/security-advisories", core.Admin, "repository_advisories", func(c *Ctx, r *core.Repo) error {
		x := &core.Advisory{}
		if err := save(c, r, x); err != nil {
			return err
		}
		return c.JSON(201, c.r().Advisory(r, x))
	})
	a.repo("POST", "/security-advisories/reports", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		x := &core.Advisory{State: "triage", Reported: true}
		if err := save(c, r, x); err != nil {
			return err
		}
		return c.JSON(201, c.r().Advisory(r, x))
	})
	a.repo("GET", "/security-advisories/{ghsa_id}", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		x, err := c.S.Advisory(c.Ctx, r, c.P["ghsa_id"])
		if err != nil {
			return err
		}
		return c.OK(c.r().Advisory(r, x))
	})
	a.repo("PATCH", "/security-advisories/{ghsa_id}", core.Admin, "repository_advisories", func(c *Ctx, r *core.Repo) error {
		x, err := c.S.Advisory(c.Ctx, r, c.P["ghsa_id"])
		if err != nil {
			return err
		}
		if err := save(c, r, x); err != nil {
			return err
		}
		return c.OK(c.r().Advisory(r, x))
	})
	// Published advisories of all visible repositories.
	a.handle("GET", "/advisories", func(c *Ctx) error {
		vis, args := c.S.VisibleRepos(c.Ctx)
		l, err := db.Many[core.Advisory](c.Ctx, c.S.DB, "WHERE t.state='published' AND t.repo_id IN (SELECT t.id FROM repos t WHERE "+vis+") ORDER BY t.published_at DESC LIMIT 1000", args...)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Advisory) any {
			r, err := c.S.RepoByID(c.Ctx, x.RepoID)
			if err != nil {
				return nil
			}
			m := c.r().Advisory(r, x)
			m["type"], m["repository_advisory_url"] = "unreviewed", m["url"]
			return m
		})
	})
}

var _ = node.ID
