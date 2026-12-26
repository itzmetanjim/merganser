package registry

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/blob"
	"github.com/itzmetanjim/merganser/internal/core"
)

// Nuspec is what a NuGet package says about itself.
type Nuspec struct {
	ID      string `xml:"metadata>id" json:"id"`
	Version string `xml:"metadata>version" json:"version"`
	Title   string `xml:"metadata>title" json:"title,omitempty"`
	Authors string `xml:"metadata>authors" json:"authors,omitempty"`
	Desc    string `xml:"metadata>description" json:"desc,omitempty"`
	Summary string `xml:"metadata>summary" json:"summary,omitempty"`
	URL     string `xml:"metadata>projectUrl" json:"url,omitempty"`
	License string `xml:"metadata>license" json:"license,omitempty"`
	Tags    string `xml:"metadata>tags" json:"tags,omitempty"`
	Terms   string `xml:"metadata>requireLicenseAcceptance" json:"terms,omitempty"`
	Repo    struct {
		URL    string `xml:"url,attr" json:"url,omitempty"`
		Commit string `xml:"commit,attr" json:"commit,omitempty"`
	} `xml:"metadata>repository" json:"repo"`
	Groups []nugetGroup `xml:"metadata>dependencies>group" json:"groups,omitempty"`
	Deps   []nugetDep   `xml:"metadata>dependencies>dependency" json:"deps,omitempty"`
}

type nugetGroup struct {
	Framework string     `xml:"targetFramework,attr" json:"framework,omitempty"`
	Deps      []nugetDep `xml:"dependency" json:"deps,omitempty"`
}

type nugetDep struct {
	ID      string `xml:"id,attr" json:"id"`
	Version string `xml:"version,attr" json:"version,omitempty"`
}

// nugetVersion brings a version into its usual form: 1.0 is 1.0.0, 1.2.3.0 is
// 1.2.3, and what follows a plus doesn't count.
func nugetVersion(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "+")
	n, pre, has := strings.Cut(s, "-")
	l := strings.Split(n, ".")
	for i := range l {
		if x, err := strconv.Atoi(l[i]); err == nil {
			l[i] = strconv.Itoa(x)
		} else {
			return ""
		}
	}
	for len(l) < 3 {
		l = append(l, "0")
	}
	if len(l) == 4 && l[3] == "0" {
		l = l[:3]
	}
	if len(l) > 4 {
		return ""
	}
	n = strings.Join(l, ".")
	if has {
		n += "-" + pre
	}
	return n
}

func (c *call) nuget() error {
	l := c.parts()
	owner, l := l[0], l[1:]
	base := c.Base + "/" + owner
	if len(l) == 0 || len(l) == 1 && l[0] == "" {
		if c.is("PUT") {
			return c.nugetPush(owner)
		}
		return errMethod
	}
	switch {
	case len(l) == 1 && l[0] == "index.json" && c.is("GET"):
		if _, err := c.owner(owner); err != nil {
			return err
		}
		r := func(kind, at string) M { return M{"@id": base + at, "@type": kind} }
		return c.JSON(200, M{"version": "3.0.0", "resources": []M{
			r("PackagePublish/2.0.0", ""), r("PackageBaseAddress/3.0.0", "/download/"),
			r("RegistrationsBaseUrl", "/registration/"), r("RegistrationsBaseUrl/3.0.0-beta", "/registration/"), r("RegistrationsBaseUrl/3.4.0", "/registration/"), r("RegistrationsBaseUrl/3.6.0", "/registration/"),
			r("SearchQueryService", "/query"), r("SearchQueryService/3.0.0-beta", "/query"), r("SearchQueryService/3.0.0-rc", "/query"),
			r("SearchAutocompleteService", "/autocomplete"),
		}})
	case l[0] == "query" && c.is("GET"):
		return c.nugetSearch(owner, base)
	case l[0] == "download" && c.is("GET") && len(l) >= 3:
		p, err := c.find(owner, l[1])
		if err != nil {
			return err
		}
		if l[2] == "index.json" {
			vs, err := c.S.PackageVersions(c.Ctx, p, false)
			if err != nil {
				return err
			}
			out := []string{}
			for _, v := range vs {
				out = append(out, strings.ToLower(v.Version))
			}
			slices.Reverse(out)
			return c.JSON(200, M{"versions": out})
		}
		if len(l) != 4 {
			return core.ErrNotFound
		}
		v, files, err := c.nugetFind(p, l[2])
		if err != nil {
			return err
		}
		f := pick(files, strings.ToLower(l[3]))
		if f == nil {
			return core.ErrNotFound
		}
		kind := "application/octet-stream"
		if strings.HasSuffix(f.Name, ".nuspec") {
			kind = "application/xml"
		} else if c.R.Method == "GET" {
			c.S.CountDownload(c.Ctx, v)
		}
		return c.send(f, kind)
	case l[0] == "registration" && c.is("GET") && len(l) == 3:
		return c.nugetPages(owner, base, l[1], strings.TrimSuffix(l[2], ".json"))
	case len(l) == 1 && l[0] == "autocomplete":
		return c.nugetNames(owner)
	case c.is("DELETE") && len(l) == 2:
		p, err := c.find(owner, l[0])
		if err != nil {
			return err
		}
		v, _, err := c.nugetFind(p, l[1])
		if err != nil {
			return err
		}
		if err := c.S.DeleteVersion(c.Ctx, p, v); err != nil {
			return err
		}
		c.W.WriteHeader(204)
		return nil
	}
	return core.Bad(404, "There is nothing at this address.")
}

func (c *call) nugetFind(p *core.Package, version string) (*core.PackageVersion, []*core.PackageFile, error) {
	l, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return nil, nil, err
	}
	for _, v := range l {
		if strings.EqualFold(v.Version, version) {
			f, err := c.S.PackageFiles(c.Ctx, v.ID)
			return v, f, err
		}
	}
	return nil, nil, core.ErrNotFound
}

func (c *call) nugetPush(owner string) error {
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	if err := c.S.CanPublish(c.Ctx, u, nil); err != nil && core.StatusOf(err) != 403 {
		return err
	}
	body := io.Reader(c.R.Body)
	if m, err := c.R.MultipartReader(); err == nil {
		part, err := m.NextPart()
		if err != nil {
			return core.Bad(400, "There is no package in this request.")
		}
		body = part
	}
	f, err := c.S.StoreFile(c.Ctx, "package.nupkg", body, false)
	if err != nil {
		return err
	}
	kept := false
	defer func() {
		if !kept {
			c.S.DropBlobs(c.Ctx, f.Blob)
		}
	}()
	r, size, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return err
	}
	defer r.Close()
	z, err := zip.NewReader(blob.At(r), size)
	if err != nil {
		return core.Bad(400, "This isn't a NuGet package.")
	}
	var n Nuspec
	var spec []byte
	for _, e := range z.File {
		if strings.HasSuffix(e.Name, ".nuspec") && !strings.Contains(e.Name, "/") {
			o, err := e.Open()
			if err != nil {
				return core.Bad(400, "This package is damaged.")
			}
			spec, err = io.ReadAll(io.LimitReader(o, 4<<20))
			o.Close()
			if err != nil || xml.Unmarshal(spec, &n) != nil {
				return core.Bad(400, "The description in this package can't be read.")
			}
		}
	}
	version := nugetVersion(n.Version)
	if !reName.MatchString(n.ID) || version == "" || !reVer.MatchString(version) {
		return core.Bad(400, "This package has no proper name and version.")
	}
	p, err := c.S.PublishTo(c.Ctx, u, "nuget", n.ID, c.S.PackageRepo(c.Ctx, n.Repo.URL))
	if err != nil {
		return err
	}
	if v, _, err := c.nugetFind(p, version); err == nil {
		return core.Bad(409, "Version %s of %s exists already.", v.Version, p.Name)
	}
	low := strings.ToLower(n.ID)
	s, err := c.S.StoreFile(c.Ctx, low+".nuspec", strings.NewReader(string(spec)), false)
	if err != nil {
		return err
	}
	f.Name = low + "." + strings.ToLower(version) + ".nupkg"
	v := &core.PackageVersion{Version: version}
	v.Meta.V.Desc, v.Meta.V.License, v.Meta.V.CommitID, v.Meta.V.Data = or(n.Summary, n.Desc), n.License, n.Repo.Commit, raw(n)
	kept = true
	if err := c.S.AddVersion(c.Ctx, p, v, f, s); err != nil {
		return err
	}
	if n.URL != "" {
		c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { m.Home = n.URL })
	}
	c.W.WriteHeader(201)
	return nil
}

func (c *call) nugetEntry(base string, p *core.Package, v *core.PackageVersion) M {
	n := data[Nuspec](v)
	low, ver := strings.ToLower(p.Name), strings.ToLower(v.Version)
	id := base + "/registration/" + low + "/" + ver + ".json"
	groups := []M{}
	add := func(framework string, l []nugetDep) {
		deps := []M{}
		for _, d := range l {
			deps = append(deps, M{"@type": "PackageDependency", "id": d.ID, "range": d.Version})
		}
		g := M{"@type": "PackageDependencyGroup", "dependencies": deps}
		if framework != "" {
			g["targetFramework"] = framework
		}
		groups = append(groups, g)
	}
	for _, g := range n.Groups {
		add(g.Framework, g.Deps)
	}
	if len(n.Deps) > 0 {
		add("", n.Deps)
	}
	file := base + "/download/" + low + "/" + ver + "/" + low + "." + ver + ".nupkg"
	return M{"@id": id, "@type": "Package", "packageContent": file, "registration": base + "/registration/" + low + "/index.json", "catalogEntry": M{
		"@id": id, "@type": "PackageDetails", "id": p.Name, "version": v.Version, "authors": n.Authors, "description": n.Desc, "summary": n.Summary, "title": n.Title, "projectUrl": n.URL, "licenseExpression": n.License,
		"tags": strings.Fields(n.Tags), "dependencyGroups": groups, "listed": !v.Meta.V.Yanked, "packageContent": file, "published": core.ISO(v.CreatedAt), "requireLicenseAcceptance": n.Terms == "true",
	}}
}

func (c *call) nugetPages(owner, base, name, leaf string) error {
	p, err := c.find(owner, name)
	if err != nil {
		return err
	}
	vs, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return err
	}
	if len(vs) == 0 {
		return core.ErrNotFound
	}
	if leaf != "index" {
		v, _, err := c.nugetFind(p, leaf)
		if err != nil {
			return err
		}
		return c.JSON(200, c.nugetEntry(base, p, v))
	}
	slices.Reverse(vs)
	items := []M{}
	for _, v := range vs {
		items = append(items, c.nugetEntry(base, p, v))
	}
	id := base + "/registration/" + strings.ToLower(p.Name) + "/index.json"
	return c.JSON(200, M{"@id": id, "count": 1, "items": []M{{"@id": id + "#page", "count": len(items), "lower": vs[0].Version, "upper": vs[len(vs)-1].Version, "items": items}}})
}

func (c *call) nugetAll(owner string) ([]*core.Package, error) {
	u, err := c.owner(owner)
	if err != nil {
		return nil, err
	}
	all, err := c.S.Packages(c.Ctx, u.ID, 0, "nuget")
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(c.R.URL.Query().Get("q")))
	out := []*core.Package{}
	for _, p := range all {
		if strings.Contains(p.Lower+" "+strings.ToLower(p.Meta.V.Desc), q) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (c *call) window(n int) (from, to int) {
	q := c.R.URL.Query()
	from, _ = strconv.Atoi(q.Get("skip"))
	take, err := strconv.Atoi(q.Get("take"))
	if err != nil || take > 1000 || take < 0 {
		take = 20
	}
	from = min(max(from, 0), n)
	return from, min(from+take, n)
}

func (c *call) nugetSearch(owner, base string) error {
	l, err := c.nugetAll(owner)
	if err != nil {
		return err
	}
	pre := c.R.URL.Query().Get("prerelease") == "true"
	out := []M{}
	from, to := c.window(len(l))
	for _, p := range l[from:to] {
		vs, err := c.S.PackageVersions(c.Ctx, p, false)
		if err != nil {
			return err
		}
		list, total := []M{}, int64(0)
		var last *core.PackageVersion
		for _, v := range vs {
			if strings.Contains(v.Version, "-") && !pre {
				continue
			}
			if last == nil {
				last = v
			}
			total += v.Downloads
			list = append(list, M{"@id": base + "/registration/" + p.Lower + "/" + strings.ToLower(v.Version) + ".json", "version": v.Version, "downloads": v.Downloads})
		}
		if last == nil {
			continue
		}
		n := data[Nuspec](last)
		out = append(out, M{"@type": "Package", "registration": base + "/registration/" + p.Lower + "/index.json", "id": p.Name, "version": last.Version, "description": n.Desc, "summary": n.Summary, "title": or(n.Title, p.Name), "authors": []string{n.Authors}, "tags": strings.Fields(n.Tags), "projectUrl": n.URL, "totalDownloads": total, "verified": false, "versions": list})
	}
	return c.JSON(200, M{"totalHits": len(l), "data": out})
}

func (c *call) nugetNames(owner string) error {
	l, err := c.nugetAll(owner)
	if err != nil {
		return err
	}
	out := []string{}
	from, to := c.window(len(l))
	for _, p := range l[from:to] {
		out = append(out, p.Name)
	}
	return c.JSON(200, M{"totalHits": len(l), "data": out})
}
