package registry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/itzmetanjim/merganser/internal/core"
)

type gemVersion struct {
	Version string `yaml:"version" json:"version"`
}

type gemReq struct {
	Reqs [][]yaml.Node `yaml:"requirements" json:"-"`
	List [][2]string   `yaml:"-" json:"list,omitempty"`
}

func (r *gemReq) fill() {
	for _, l := range r.Reqs {
		var v gemVersion
		if len(l) == 2 && l[1].Decode(&v) == nil {
			r.List = append(r.List, [2]string{l[0].Value, v.Version})
		}
	}
	r.Reqs = nil
	if len(r.List) == 0 {
		r.List = [][2]string{{">=", "0"}}
	}
}

func (r gemReq) String() string {
	var l []string
	for _, x := range r.List {
		l = append(l, x[0]+" "+x[1])
	}
	return strings.Join(l, "&")
}

func (r gemReq) ruby() any {
	l := []any{}
	for _, x := range r.List {
		l = append(l, []any{x[0], rbUser{"Gem::Version", []any{x[1]}}})
	}
	return rbUser{"Gem::Requirement", []any{l}}
}

type gemDep struct {
	Name string `yaml:"name" json:"name"`
	Req  gemReq `yaml:"requirement" json:"req"`
	Type string `yaml:"type" json:"type"`
	Pre  bool   `yaml:"prerelease" json:"pre,omitempty"`
}

// Gem is what a gem says about itself.
type Gem struct {
	Name     string            `yaml:"name" json:"name"`
	Version  gemVersion        `yaml:"version" json:"version"`
	Platform string            `yaml:"platform" json:"platform"`
	Authors  []string          `yaml:"authors" json:"authors,omitempty"`
	Email    any               `yaml:"email" json:"email,omitempty"`
	Summary  string            `yaml:"summary" json:"summary,omitempty"`
	Desc     string            `yaml:"description" json:"desc,omitempty"`
	Homepage string            `yaml:"homepage" json:"homepage,omitempty"`
	Licenses []string          `yaml:"licenses" json:"licenses,omitempty"`
	Metadata map[string]string `yaml:"metadata" json:"metadata,omitempty"`
	Ruby     gemReq            `yaml:"required_ruby_version" json:"ruby"`
	Gems     gemReq            `yaml:"required_rubygems_version" json:"gems"`
	Deps     []gemDep          `yaml:"dependencies" json:"deps,omitempty"`
	Made     string            `yaml:"rubygems_version" json:"made,omitempty"`
	Date     string            `yaml:"date" json:"date,omitempty"`
	Sum      string            `yaml:"-" json:"sum,omitempty"`
}

// full is the version together with the platform.
func (g *Gem) full() string {
	if g.Platform == "" || g.Platform == "ruby" {
		return g.Version.Version
	}
	return g.Version.Version + "-" + g.Platform
}

func (g *Gem) pre() bool {
	return strings.ContainsFunc(g.Version.Version, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' })
}

// line describes a version in the compact index.
func (g *Gem) line() string {
	var deps []string
	for _, d := range g.Deps {
		if d.Type != ":development" {
			deps = append(deps, d.Name+":"+d.Req.String())
		}
	}
	slices.Sort(deps)
	s := g.full() + " " + strings.Join(deps, ",") + "|checksum:" + g.Sum
	if r := g.Ruby.String(); r != ">= 0" {
		s += ",ruby:" + r
	}
	if r := g.Gems.String(); r != ">= 0" {
		s += ",rubygems:" + r
	}
	return s + "\n"
}

// ruby is the description in the form that Marshal gives it.
func (g *Gem) ruby() []byte {
	deps := []any{}
	for _, d := range g.Deps {
		deps = append(deps, rbObject{"Gem::Dependency", []any{"@name", d.Name, "@requirement", d.Req.ruby(), "@type", rbSymbol(strings.TrimPrefix(or(d.Type, ":runtime"), ":")), "@prerelease", d.Pre, "@version_requirements", d.Req.ruby()}})
	}
	meta := rbHash{}
	for _, k := range slices.Sorted(maps.Keys(g.Metadata)) {
		meta = append(meta, rbPair{k, g.Metadata[k]})
	}
	date, err := time.Parse("2006-01-02", strings.SplitN(strings.ReplaceAll(g.Date, "T", " "), " ", 2)[0])
	if err != nil {
		date = time.Unix(315532800, 0)
	}
	email := g.Email
	if l, ok := email.([]any); ok {
		email = l
	} else if s, ok := email.(string); ok {
		email = s
	} else {
		email = nil
	}
	platform := or(g.Platform, "ruby")
	list := func(l []string) []string {
		if l == nil {
			return []string{}
		}
		return l
	}
	var home any
	if g.Homepage != "" {
		home = g.Homepage
	}
	b := rbMarshal([]any{or(g.Made, "3.0.0"), 4, g.Name, rbUser{"Gem::Version", []any{g.Version.Version}}, rbTime(date), g.Summary, g.Ruby.ruby(), g.Gems.ruby(), platform, deps, "", email, list(g.Authors), g.Desc, home, true, platform, list(g.Licenses), meta})
	return rbMarshal(rbDump{"Gem::Specification", b})
}

func readGem(r io.Reader) (*Gem, error) {
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err != nil {
			return nil, core.Bad(400, "This isn't a gem.")
		}
		if h.Name != "metadata.gz" {
			continue
		}
		z, err := gzip.NewReader(io.LimitReader(t, 8<<20))
		if err != nil {
			return nil, core.Bad(400, "This gem is damaged.")
		}
		b, err := io.ReadAll(io.LimitReader(z, 16<<20))
		if err != nil {
			return nil, core.Bad(400, "This gem is damaged.")
		}
		g := &Gem{}
		if err := yaml.Unmarshal(b, g); err != nil {
			return nil, core.Bad(400, "The description in this gem can't be read.")
		}
		g.Ruby.fill()
		g.Gems.fill()
		for i := range g.Deps {
			g.Deps[i].Req.fill()
		}
		if !reName.MatchString(g.Name) || !reVer.MatchString(g.full()) {
			return nil, core.Bad(400, "This gem has no proper name and version.")
		}
		return g, nil
	}
}

func (c *call) gems() error {
	l := c.parts()
	owner, l := l[0], l[1:]
	if len(l) == 0 {
		return core.ErrNotFound
	}
	at := strings.Join(l, "/")
	switch {
	case at == "api/v1/gems" && c.is("POST"):
		return c.gemPush(owner)
	case at == "api/v1/gems/yank" && c.is("DELETE"):
		b, err := c.body(1)
		if err != nil {
			return err
		}
		c.R.Body = io.NopCloser(bytes.NewReader(b))
		q := c.R.URL.Query()
		if len(b) > 0 {
			r := http.Request{Method: "POST", Header: c.R.Header, Body: c.R.Body}
			if r.ParseForm() == nil {
				q = r.PostForm
			}
		}
		p, err := c.find(owner, q.Get("gem_name"))
		if err != nil {
			return err
		}
		ver := q.Get("version")
		if s := q.Get("platform"); s != "" && s != "ruby" {
			ver += "-" + s
		}
		v, err := c.S.PackageVersion(c.Ctx, p, ver)
		if err != nil {
			return err
		}
		if err := c.S.DeleteVersion(c.Ctx, p, v); err != nil {
			return err
		}
		return c.Text(200, "text/plain", "Successfully deleted gem: "+p.Name+" ("+ver+")")
	case !c.is("GET"):
		return errMethod
	case l[0] == "gems" && len(l) == 2 || at == "quick/Marshal.4.8/"+l[len(l)-1]:
		file := l[len(l)-1]
		name, ok := strings.CutSuffix(file, ".gem")
		if !ok {
			if name, ok = strings.CutSuffix(file, ".gemspec.rz"); !ok {
				return core.ErrNotFound
			}
		}
		p, v, files, err := c.gemFile(owner, name)
		if err != nil {
			return err
		}
		if l[0] == "gems" {
			if len(files) == 0 {
				return core.ErrNotFound
			}
			if c.R.Method == "GET" {
				c.S.CountDownload(c.Ctx, v)
			}
			return c.send(files[0], "")
		}
		_ = p
		g := data[Gem](v)
		var b bytes.Buffer
		z := zlib.NewWriter(&b)
		z.Write(g.ruby())
		z.Close()
		return c.Text(200, "application/octet-stream", b.String())
	case l[0] == "info" && len(l) == 2:
		p, err := c.find(owner, l[1])
		if err != nil {
			return err
		}
		s, _, err := c.gemInfo(p)
		if err != nil {
			return err
		}
		return c.gemText(s)
	}
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	all, err := c.S.Packages(c.Ctx, u.ID, 0, "rubygems")
	if err != nil {
		return err
	}
	if len(all) == 0 && c.V.User == nil {
		return core.ErrLogin
	}
	slices.SortFunc(all, func(a, b *core.Package) int { return strings.Compare(a.Name, b.Name) })
	switch at {
	case "names":
		s := "---\n"
		for _, p := range all {
			s += p.Name + "\n"
		}
		return c.gemText(s)
	case "versions":
		s := "created_at: " + core.ISO(u.CreatedAt).(string) + "\n---\n"
		for _, p := range all {
			info, vs, err := c.gemInfo(p)
			if err != nil {
				return err
			}
			s += p.Name + " " + strings.Join(vs, ",") + " " + digest([]byte(info), ".md5") + "\n"
		}
		return c.gemText(s)
	case "specs.4.8.gz", "latest_specs.4.8.gz", "prerelease_specs.4.8.gz":
		out := []any{}
		for _, p := range all {
			vs, err := c.S.PackageVersions(c.Ctx, p, false)
			if err != nil {
				return err
			}
			had := map[string]bool{}
			for _, v := range vs {
				g := data[Gem](v)
				if g.pre() != (at[0] == 'p') || at[0] == 'l' && had[g.Platform] {
					continue
				}
				had[g.Platform] = true
				out = append(out, []any{g.Name, rbUser{"Gem::Version", []any{g.Version.Version}}, or(g.Platform, "ruby")})
			}
		}
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write(rbMarshal(out))
		z.Close()
		return c.Text(200, "application/gzip", b.String())
	}
	return core.Bad(404, "There is nothing at this address.")
}

func (c *call) gemText(s string) error {
	c.W.Header().Set("ETag", `"`+digest([]byte(s), ".md5")+`"`)
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	http.ServeContent(c.W, c.R, "", time.Time{}, strings.NewReader(s))
	return nil
}

func (c *call) gemInfo(p *core.Package) (string, []string, error) {
	vs, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return "", nil, err
	}
	slices.Reverse(vs)
	s, names := "---\n", []string{}
	for _, v := range vs {
		g := data[Gem](v)
		s += g.line()
		names = append(names, g.full())
	}
	return s, names, nil
}

// gemFile finds NAME-VERSION, where names can have hyphens as well.
func (c *call) gemFile(owner, name string) (*core.Package, *core.PackageVersion, []*core.PackageFile, error) {
	for i := range len(name) {
		if name[i] != '-' || i == 0 {
			continue
		}
		p, err := c.find(owner, name[:i])
		if err != nil {
			continue
		}
		if v, files, err := c.version(p, name[i+1:]); err == nil {
			return p, v, files, nil
		}
	}
	return nil, nil, nil, core.ErrNotFound
}

func (c *call) gemPush(owner string) error {
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	if c.V.User == nil {
		return core.ErrLogin
	}
	f, err := c.S.StoreFile(c.Ctx, "package.gem", c.R.Body, false)
	if err != nil {
		return err
	}
	kept := false
	defer func() {
		if !kept {
			c.S.DropBlobs(c.Ctx, f.Blob)
		}
	}()
	r, _, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return err
	}
	g, err := readGem(r)
	r.Close()
	if err != nil {
		return err
	}
	g.Sum = f.SHA256
	src := or(g.Metadata["github_repo"], g.Metadata["source_code_uri"], g.Homepage)
	p, err := c.S.PublishTo(c.Ctx, u, "rubygems", g.Name, c.S.PackageRepo(c.Ctx, src))
	if err != nil {
		return err
	}
	if _, err := c.S.PackageVersion(c.Ctx, p, g.full()); err == nil {
		return core.Bad(409, "Repushing of gem versions is not allowed. %s %s exists already.", g.Name, g.full())
	}
	f.Name = g.Name + "-" + g.full() + ".gem"
	v := &core.PackageVersion{Version: g.full()}
	v.Meta.V.Desc, v.Meta.V.License, v.Meta.V.Data = or(g.Summary, g.Desc), strings.Join(g.Licenses, ", "), raw(g)
	kept = true
	if err := c.S.AddVersion(c.Ctx, p, v, f); err != nil {
		return err
	}
	if g.Homepage != "" {
		c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { m.Home = g.Homepage })
	}
	return c.Text(200, "text/plain", "Successfully registered gem: "+g.Name+" ("+g.full()+")")
}
