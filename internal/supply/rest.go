package supply

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (x *Supply) depsREST() {
	on := func(method, path string, need core.Level, h func(c *api.Ctx, r *core.Repo) error) {
		x.A.OnRepo(method, "/dependency-graph"+path, need, "contents", h)
	}
	on("GET", "/sbom", core.Read, func(c *api.Ctx, r *core.Repo) error {
		b, err := x.SBOM(c.Ctx, r)
		if err != nil {
			return err
		}
		return c.OK(M{"sbom": b})
	})
	on("GET", "/sbom/generate-report", core.Read, func(c *api.Ctx, r *core.Repo) error {
		return c.JSON(201, M{"sbom_url": c.Render().API("/repos/%s/dependency-graph/sbom/fetch-report/now", r.Full())})
	})
	on("GET", "/sbom/fetch-report/{sbom_uuid}", core.Read, func(c *api.Ctx, r *core.Repo) error {
		b, err := x.SBOM(c.Ctx, r)
		if err != nil {
			return err
		}
		return c.OK(b)
	})
	on("GET", "/compare/{basehead}", core.Read, func(c *api.Ctx, r *core.Repo) error {
		base, head, ok := strings.Cut(c.P["basehead"], "...")
		if !ok {
			return core.Bad(404, "Name two commits, as in BASE...HEAD.")
		}
		l, err := x.Compare(c.Ctx, r, base, head)
		if err != nil {
			return err
		}
		return c.OK(l)
	})
	on("POST", "/snapshots", core.Write, func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			Sha, Ref string
			Job      struct{ ID, Correlator string }
			Detector struct{ Name, Version, URL string }
			Scanned  string
			Files    map[string]struct {
				Name string
				File struct {
					At string `json:"source_location"`
				}
				Resolved map[string]struct {
					URL          string `json:"package_url"`
					Relationship string
					Scope        string
				}
			} `json:"manifests"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		if in.Detector.Name == "" || in.Job.Correlator == "" || in.Sha == "" || in.Ref == "" {
			return core.Bad(422, "A snapshot needs sha, ref, job.correlator and detector.name.")
		}
		if in.Ref != "refs/heads/"+r.Branch {
			return c.JSON(201, M{"id": 0, "created_at": core.ISO(db.Now()), "result": "ACCEPTED", "message": "Kept nothing, as this isn't the main branch."})
		}
		from := "snapshot:" + in.Detector.Name + "/" + in.Job.Correlator + ":"
		var last int64
		err := x.S.DB.Tx(c.Ctx, func(ctx context.Context) error {
			if _, err := x.S.DB.Exec(ctx, "DELETE FROM manifests WHERE repo_id=? AND substr(path,1,?)=?", r.ID, len(from), from); err != nil {
				return err
			}
			for name, f := range in.Files {
				m := &Manifest{RepoID: r.ID, Path: from + firstOf(f.File.At, f.Name, name), UpdatedAt: db.Now()}
				for _, p := range f.Resolved {
					d, ok := fromPurl(p.URL)
					if !ok {
						continue
					}
					d.Dev, d.Direct = p.Scope == "development", p.Relationship == "direct"
					m.Deps.V, m.Eco = append(m.Deps.V, d), d.Eco
				}
				if len(m.Deps.V) == 0 {
					continue
				}
				slices.SortFunc(m.Deps.V, func(a, b Dep) int { return strings.Compare(a.Name, b.Name) })
				if err := db.Insert(ctx, x.S.DB, m); err != nil {
					return err
				}
				last = m.ID
			}
			return nil
		})
		if err != nil {
			return err
		}
		x.Look(c.Ctx, r)
		return c.JSON(201, M{"id": last, "created_at": core.ISO(db.Now()), "result": "SUCCESS", "message": "Dependency results for the repo have been successfully updated."})
	})
}

func fromPurl(s string) (Dep, bool) {
	p, ok := strings.CutPrefix(s, "pkg:")
	if !ok {
		return Dep{}, false
	}
	p, _, _ = strings.Cut(p, "?")
	p, _, _ = strings.Cut(p, "#")
	kind, p, _ := strings.Cut(p, "/")
	name, ver := p, ""
	if i := strings.LastIndex(p, "@"); i > 0 {
		name, ver = p[:i], p[i+1:]
	}
	name, _ = url.PathUnescape(name)
	ver, _ = url.PathUnescape(ver)
	d := Dep{Name: name, Version: strings.TrimPrefix(ver, "v"), URL: s}
	for eco, n := range names {
		if n.purl == kind {
			if d.Eco = eco; eco == "maven" {
				d.Name = strings.Replace(name, "/", ":", 1)
			}
			return d, name != ""
		}
	}
	return d, false
}

// SBOM is a bill of materials in the SPDX format.
func (x *Supply) SBOM(ctx context.Context, r *core.Repo) (M, error) {
	ms, err := x.Manifests(ctx, r)
	if err != nil {
		return nil, err
	}
	host := x.S.Cfg.Hostname()
	root := "SPDXRef-Repository"
	ref := func(kind, addr string) []M {
		return []M{{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": addr}}
	}
	pk := []M{{"SPDXID": root, "name": host + "/" + r.Full(), "versionInfo": r.Branch, "downloadLocation": "git+" + x.S.Cfg.CloneHTTP(r.Full()), "filesAnalyzed": false, "licenseDeclared": "NOASSERTION", "copyrightText": "NOASSERTION"}}
	if r.License != "" {
		pk[0]["licenseDeclared"] = r.License
	}
	rel := []M{{"spdxElementId": "SPDXRef-DOCUMENT", "relatedSpdxElement": root, "relationshipType": "DESCRIBES"}}
	seen := map[string]string{}
	for _, m := range ms {
		for _, d := range m.Deps.V {
			p := d.Purl()
			id := seen[p]
			if id == "" {
				id = "SPDXRef-" + d.Eco + "-" + strings.Map(func(c rune) rune {
					if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' {
						return c
					}
					return '-'
				}, d.Name+"-"+firstOf(d.Version, d.Range)) + "-" + fmt.Sprint(len(seen))
				seen[p] = id
				pk = append(pk, M{"SPDXID": id, "name": d.Name, "versionInfo": firstOf(d.Version, d.Range), "downloadLocation": "NOASSERTION", "filesAnalyzed": false, "copyrightText": "NOASSERTION", "externalRefs": ref(d.Eco, p)})
				rel = append(rel, M{"spdxElementId": root, "relatedSpdxElement": id, "relationshipType": "DEPENDS_ON"})
			}
		}
	}
	now := core.ISO(db.Now())
	return M{"SPDXID": "SPDXRef-DOCUMENT", "spdxVersion": "SPDX-2.3", "creationInfo": M{"created": now, "creators": []string{"Tool: " + host + "-Dependency-Graph"}}, "name": host + "/" + r.Full(), "dataLicense": "CC0-1.0", "documentNamespace": x.S.Cfg.Instance.URL + "/" + r.Full() + "/dependency_graph/sbom-" + fmt.Sprint(db.Now()), "packages": pk, "relationships": rel}, nil
}

// Change is a package that came or went between two commits.
type Change struct {
	Kind string `json:"change_type"`
	Path string `json:"manifest"`
	Eco  string `json:"ecosystem"`
	Name string `json:"name"`
	Ver  string `json:"version"`
	URL  string `json:"package_url"`
	Lic  any    `json:"license"`
	Src  any    `json:"source_repository_url"`
	Use  string `json:"scope"`
	Weak []M    `json:"vulnerabilities"`
}

// Compare lists the packages that changed between two commits.
func (x *Supply) Compare(ctx context.Context, r *core.Repo, base, head string) ([]Change, error) {
	g := x.S.Git(r)
	b, err := g.Resolve(base)
	if err != nil {
		return nil, core.Bad(404, "There is no commit %s.", base)
	}
	h, err := g.Resolve(head)
	if err != nil {
		return nil, core.Bad(404, "There is no commit %s.", head)
	}
	if m, err := g.MergeBase(ctx, b, h); err == nil {
		b = m
	}
	was, err := x.at(ctx, r, b, nil)
	if err != nil {
		return nil, err
	}
	now, err := x.at(ctx, r, h, nil)
	if err != nil {
		return nil, err
	}
	type key struct{ path, name, ver string }
	set := func(l []*Manifest) map[key]Dep {
		m := map[key]Dep{}
		for _, f := range l {
			for _, d := range f.Deps.V {
				m[key{f.Path, d.Name, firstOf(d.Version, d.Range)}] = d
			}
		}
		return m
	}
	out := []Change{}
	var fresh []Dep
	add := func(kind string, k key, d Dep) {
		out = append(out, Change{Kind: kind, Path: k.path, Eco: d.Eco, Name: d.Name, Ver: k.ver, URL: d.Purl(), Use: map[bool]string{false: "runtime", true: "development"}[d.Dev], Weak: []M{}})
	}
	a, c := set(was), set(now)
	for k, d := range c {
		if _, ok := a[k]; !ok {
			add("added", k, d)
			fresh = append(fresh, d)
		}
	}
	for k, d := range a {
		if _, ok := c[k]; !ok {
			add("removed", k, d)
		}
	}
	slices.SortFunc(out, func(a, b Change) int {
		return strings.Compare(a.Path+"\x00"+a.Name+"\x00"+a.Kind, b.Path+"\x00"+b.Name+"\x00"+b.Kind)
	})
	if x.S.Cfg.Dependencies.Database != "" && x.S.AlertsOn(r, "dependency") && len(fresh) > 0 {
		if bad, _, err := x.weak(ctx, fresh); err == nil {
			for i := range out {
				if out[i].Kind != "added" {
					continue
				}
				for d, l := range bad {
					if d.Eco == out[i].Eco && d.Name == out[i].Name && d.Version == out[i].Ver {
						for _, v := range l {
							out[i].Weak = append(out[i].Weak, M{"severity": strings.Replace(v.rate(), "medium", "moderate", 1), "advisory_ghsa_id": v.ID, "advisory_summary": v.title(d), "advisory_url": "https://osv.dev/vulnerability/" + v.ID})
						}
					}
				}
			}
		} else {
			x.S.Log.Warn("dependencies", "repo", r.ID, "error", err)
		}
	}
	return out, nil
}

func spdx(m M) []byte { b, _ := json.MarshalIndent(m, "", "  "); return b }
