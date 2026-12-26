package registry

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func cargoFail(c *call, code int, msg string) { c.JSON(code, M{"errors": []M{{"detail": msg}}}) }

var reCrate = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

type crateDep struct {
	Name     string   `json:"name"`
	Req      string   `json:"req"`
	Features []string `json:"features"`
	Optional bool     `json:"optional"`
	Default  bool     `json:"default_features"`
	Target   *string  `json:"target"`
	Kind     string   `json:"kind"`
	Registry *string  `json:"registry"`
	Package  *string  `json:"package"`
}

// Crate is a line in the index of a Cargo registry.
type Crate struct {
	Name      string              `json:"name"`
	Vers      string              `json:"vers"`
	Deps      []crateDep          `json:"deps"`
	Sum       string              `json:"cksum"`
	Features  map[string][]string `json:"features"`
	Yanked    bool                `json:"yanked"`
	Links     *string             `json:"links"`
	V         int                 `json:"v"`
	Features2 map[string][]string `json:"features2,omitempty"`
	Rust      *string             `json:"rust_version,omitempty"`
}

// cargo serves a sparse index at OWNER/, which always wants a token, and at
// OWNER/public/, which has only the crates that everybody may see.
func (c *call) cargo() error {
	l := c.parts()
	owner, l := l[0], l[1:]
	base := c.Base + "/" + owner
	open := len(l) > 0 && l[0] == "public"
	if open {
		l, base = l[1:], base+"/public"
	}
	if len(l) == 0 {
		return core.ErrNotFound
	}
	if !open && c.V.User == nil {
		return core.ErrLogin
	}
	crate := func(name string) (*core.Package, error) {
		p, err := c.find(owner, name)
		if err == nil && open && p.Visibility != "public" {
			err = core.ErrNotFound
		}
		return p, err
	}
	if l[0] == "config.json" {
		return c.JSON(200, M{"dl": base + "/api/v1/crates", "api": base, "auth-required": !open})
	}
	if l[0] == "api" && len(l) >= 3 && l[1] == "v1" && l[2] == "crates" {
		l = l[3:]
		switch {
		case len(l) == 0 && c.is("GET"):
			return c.cargoSearch(owner, open)
		case len(l) == 1 && l[0] == "new" && c.is("PUT"):
			return c.cargoPublish(owner)
		case len(l) == 3 && l[2] == "download" && c.is("GET"):
			p, err := crate(l[0])
			if err != nil {
				return err
			}
			v, files, err := c.version(p, l[1])
			if err != nil {
				return err
			}
			if len(files) == 0 {
				return core.ErrNotFound
			}
			c.S.CountDownload(c.Ctx, v)
			return c.send(files[0], "application/x-tar")
		case len(l) == 3 && (l[2] == "yank" && c.is("DELETE") || l[2] == "unyank" && c.is("PUT")):
			p, err := crate(l[0])
			if err != nil {
				return err
			}
			if err := c.S.PackageNeed(c.Ctx, p, core.Write); err != nil {
				return err
			}
			v, err := c.S.PackageVersion(c.Ctx, p, l[1])
			if err != nil {
				return err
			}
			v.Meta.V.Yanked = l[2] == "yank"
			if err := db.Save(c.Ctx, c.S.DB, v, "meta"); err != nil {
				return err
			}
			return c.JSON(200, M{"ok": true})
		case len(l) == 2 && l[1] == "owners":
			if !c.is("GET") {
				return core.Bad(400, "Who may publish is set on the page of the package.")
			}
			p, err := crate(l[0])
			if err != nil {
				return err
			}
			return c.JSON(200, M{"users": []M{{"id": p.OwnerID, "login": p.Owner.Login, "name": null(p.Owner.Name)}}})
		}
		return errMethod
	}
	// The index: 1/a, 2/ab, 3/a/abc, ab/cd/abcdef.
	name := l[len(l)-1]
	if !c.is("GET") || !reCrate.MatchString(name) || strings.Join(l, "/") != cratePath(strings.ToLower(name)) {
		return core.ErrNotFound
	}
	p, err := crate(name)
	if err != nil {
		return err
	}
	vs, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return err
	}
	slices.Reverse(vs)
	var b bytes.Buffer
	for _, v := range vs {
		x := data[Crate](v)
		x.Yanked = v.Meta.V.Yanked
		js, _ := json.Marshal(x)
		b.Write(append(js, '\n'))
	}
	tag := `"` + digest(b.Bytes(), ".md5") + `"`
	c.W.Header().Set("ETag", tag)
	if c.R.Header.Get("If-None-Match") == tag {
		c.W.WriteHeader(304)
		return nil
	}
	return c.Text(200, "text/plain", b.String())
}

func cratePath(n string) string {
	switch len(n) {
	case 1:
		return "1/" + n
	case 2:
		return "2/" + n
	case 3:
		return "3/" + n[:1] + "/" + n
	}
	return n[:2] + "/" + n[2:4] + "/" + n
}

func (c *call) cargoPublish(owner string) error {
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	var n uint32
	if err := binary.Read(c.R.Body, binary.LittleEndian, &n); err != nil || n > 16<<20 {
		return core.Bad(400, "This can't be read.")
	}
	js := make([]byte, n)
	if _, err := io.ReadFull(c.R.Body, js); err != nil {
		return core.Bad(400, "The upload broke off.")
	}
	var m struct {
		Name string `json:"name"`
		Vers string `json:"vers"`
		Deps []struct {
			Name     string   `json:"name"`
			Req      string   `json:"version_req"`
			Features []string `json:"features"`
			Optional bool     `json:"optional"`
			Default  bool     `json:"default_features"`
			Target   *string  `json:"target"`
			Kind     string   `json:"kind"`
			Registry *string  `json:"registry"`
			Explicit *string  `json:"explicit_name_in_toml"`
		} `json:"deps"`
		Features    map[string][]string `json:"features"`
		Desc        string              `json:"description"`
		Homepage    string              `json:"homepage"`
		Docs        string              `json:"documentation"`
		Readme      string              `json:"readme"`
		License     string              `json:"license"`
		Repository  string              `json:"repository"`
		Links       *string             `json:"links"`
		RustVersion *string             `json:"rust_version"`
	}
	if err := json.Unmarshal(js, &m); err != nil || !reCrate.MatchString(m.Name) || !reVer.MatchString(m.Vers) {
		return core.Bad(400, "This crate has no proper name and version.")
	}
	if err := binary.Read(c.R.Body, binary.LittleEndian, &n); err != nil {
		return core.Bad(400, "The upload broke off.")
	}
	p, err := c.S.PublishTo(c.Ctx, u, "cargo", m.Name, c.S.PackageRepo(c.Ctx, m.Repository))
	if err != nil {
		return err
	}
	if _, err := c.S.PackageVersion(c.Ctx, p, m.Vers); err == nil {
		return core.Bad(400, "crate version `%s` is already uploaded", m.Vers)
	}
	f, err := c.S.StoreFile(c.Ctx, m.Name+"-"+m.Vers+".crate", io.LimitReader(c.R.Body, int64(n)), false)
	if err != nil {
		return err
	}
	if f.Size != int64(n) {
		c.S.DropBlobs(c.Ctx, f.Blob)
		return core.Bad(400, "The upload broke off.")
	}
	x := Crate{Name: m.Name, Vers: m.Vers, Sum: f.SHA256, Links: m.Links, Rust: m.RustVersion, V: 1, Deps: []crateDep{}, Features: map[string][]string{}}
	for _, d := range m.Deps {
		e := crateDep{Name: d.Name, Req: d.Req, Features: d.Features, Optional: d.Optional, Default: d.Default, Target: d.Target, Kind: d.Kind, Registry: d.Registry}
		if d.Explicit != nil && *d.Explicit != "" {
			e.Name, e.Package = *d.Explicit, &d.Name
		}
		if e.Features == nil {
			e.Features = []string{}
		}
		x.Deps = append(x.Deps, e)
	}
	for k, l := range m.Features {
		if slices.ContainsFunc(l, func(s string) bool { return strings.HasPrefix(s, "dep:") || strings.Contains(s, "?/") }) {
			if x.Features2 == nil {
				x.Features2 = map[string][]string{}
			}
			x.Features2[k], x.V = l, 2
		} else {
			x.Features[k] = l
		}
	}
	v := &core.PackageVersion{Version: m.Vers}
	v.Meta.V.Desc, v.Meta.V.License, v.Meta.V.Readme, v.Meta.V.Data = m.Desc, m.License, m.Readme, raw(x)
	if err := c.S.AddVersion(c.Ctx, p, v, f); err != nil {
		return err
	}
	if h := or(m.Homepage, m.Docs); h != "" {
		c.S.EditPackage(c.Ctx, p, func(pm *core.PackageMeta) { pm.Home = h })
	}
	return c.JSON(200, M{"warnings": M{"invalid_categories": []string{}, "invalid_badges": []string{}, "other": []string{}}})
}

func (c *call) cargoSearch(owner string, open bool) error {
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	all, err := c.S.Packages(c.Ctx, u.ID, 0, "cargo")
	if err != nil {
		return err
	}
	q := strings.ToLower(c.R.URL.Query().Get("q"))
	n, _ := strconv.Atoi(c.R.URL.Query().Get("per_page"))
	if n <= 0 || n > 100 {
		n = 10
	}
	out, total := []M{}, 0
	for _, p := range all {
		if open && p.Visibility != "public" || !strings.Contains(p.Lower+" "+strings.ToLower(p.Meta.V.Desc), q) {
			continue
		}
		if total++; total > n {
			continue
		}
		v, err := c.S.PackageVersions(c.Ctx, p, false)
		if err == nil && len(v) > 0 {
			out = append(out, M{"name": data[Crate](v[0]).Name, "max_version": v[0].Version, "description": p.Meta.V.Desc})
		}
	}
	return c.JSON(200, M{"crates": out, "meta": M{"total": total}})
}
