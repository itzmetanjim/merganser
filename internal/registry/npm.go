package registry

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (c *call) npm() error {
	l := strings.Split(strings.Join(c.parts(), "/"), "/")
	if l[0] == "-" {
		return c.npmExtra(l[1:])
	}
	if l[0] == "download" && len(l) >= 4 { // the shape that lock files from elsewhere have
		p, err := c.find(strings.TrimPrefix(l[1], "@"), l[2])
		if err != nil {
			return err
		}
		return c.tarball(p, l[3])
	}
	owner, ok := strings.CutPrefix(l[0], "@")
	if !ok || len(l) < 2 || owner == "" {
		return core.Bad(404, "Packages here are called @OWNER/NAME. Leave other names to another registry.")
	}
	name, rest := l[1], l[2:]
	if !reName.MatchString(name) {
		return core.Bad(400, "%q can't be the name of a package.", name)
	}
	if c.is("PUT") && (len(rest) == 0 || len(rest) == 2 && rest[0] == "-rev") {
		return c.npmPut(owner, name)
	}
	p, err := c.find(owner, name)
	if err != nil {
		return err
	}
	switch {
	case c.is("GET") && len(rest) == 0:
		return c.packument(p)
	case c.is("GET") && len(rest) == 1:
		v := rest[0]
		if t := p.Meta.V.Tags[v]; t != "" {
			v = t
		}
		x, files, err := c.version(p, v)
		if err != nil {
			return err
		}
		return c.JSON(200, c.npmVersion(p, x, files))
	case c.is("GET") && len(rest) == 2 && rest[0] == "-":
		return c.tarball(p, strings.TrimSuffix(strings.TrimPrefix(rest[1], name+"-"), ".tgz"))
	case c.is("DELETE") && len(rest) == 2 && rest[0] == "-rev":
		if err := c.S.DeletePackage(c.Ctx, p); err != nil {
			return err
		}
		return c.JSON(200, M{"ok": true})
	case c.is("DELETE") && len(rest) == 4 && rest[0] == "-" && rest[2] == "-rev":
		v, err := c.S.PackageVersion(c.Ctx, p, strings.TrimSuffix(strings.TrimPrefix(rest[1], name+"-"), ".tgz"))
		if err != nil {
			return c.JSON(200, M{"ok": true}) // went with the change before this
		}
		if err := c.S.DeleteVersion(c.Ctx, p, v); err != nil {
			return err
		}
		return c.JSON(200, M{"ok": true})
	}
	return errMethod
}

func (c *call) tarball(p *core.Package, version string) error {
	v, files, err := c.version(p, version)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return core.ErrNotFound
	}
	if c.R.Method == "GET" && c.R.Header.Get("Range") == "" {
		c.S.CountDownload(c.Ctx, v)
	}
	return c.send(files[0], "application/octet-stream")
}

func (c *call) npmVersion(p *core.Package, v *core.PackageVersion, files []*core.PackageFile) M {
	m := data[M](v)
	if m == nil {
		m = M{}
	}
	full := "@" + p.Owner.Login + "/" + p.Name
	m["name"], m["version"], m["_id"] = full, v.Version, full+"@"+v.Version
	if len(files) > 0 {
		f := files[0]
		d, _ := m["dist"].(M)
		if d == nil {
			d = M{}
		}
		b, _ := hex.DecodeString(f.SHA512)
		d["shasum"], d["integrity"] = f.SHA1, "sha512-"+base64.StdEncoding.EncodeToString(b)
		d["tarball"] = c.Base + "/@" + p.Owner.Login + "/" + p.Name + "/-/" + url.PathEscape(p.Name+"-"+v.Version+".tgz")
		m["dist"] = d
	}
	if v.Meta.V.Note != "" {
		m["deprecated"] = v.Meta.V.Note
	}
	return m
}

// short are the fields that an installation needs.
var short = []string{"name", "version", "dependencies", "optionalDependencies", "devDependencies", "bundleDependencies", "bundledDependencies", "peerDependencies", "peerDependenciesMeta", "bin", "directories", "dist", "engines", "os", "cpu", "libc", "deprecated", "hasInstallScript", "_hasShrinkwrap", "funding"}

func (c *call) packument(p *core.Package) error {
	l, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return err
	}
	files, err := db.Many[core.PackageFile](c.Ctx, c.S.DB, "WHERE t.package_id=?", p.ID)
	if err != nil {
		return err
	}
	of := map[int64][]*core.PackageFile{}
	for _, f := range files {
		of[f.VersionID] = append(of[f.VersionID], f)
	}
	full := "@" + p.Owner.Login + "/" + p.Name
	brief := strings.Contains(c.R.Header.Get("Accept"), "application/vnd.npm.install-v1+json")
	vs, times := M{}, M{"created": core.ISO(p.CreatedAt), "modified": core.ISO(p.UpdatedAt)}
	for _, v := range l {
		m := c.npmVersion(p, v, of[v.ID])
		if brief {
			s := M{}
			for _, k := range short {
				if x, ok := m[k]; ok {
					s[k] = x
				}
			}
			if sc, _ := m["scripts"].(M); sc["install"] != nil || sc["preinstall"] != nil || sc["postinstall"] != nil {
				s["hasInstallScript"] = true
			}
			m = s
		}
		vs[v.Version] = m
		times[v.Version] = core.ISO(v.CreatedAt)
	}
	tags := p.Meta.V.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	if tags["latest"] == "" && len(l) > 0 {
		tags["latest"] = l[0].Version
	}
	if brief {
		c.W.Header().Set("Content-Type", "application/vnd.npm.install-v1+json")
		return c.JSON(200, M{"name": full, "modified": core.ISO(p.UpdatedAt), "dist-tags": tags, "versions": vs})
	}
	out := M{"_id": full, "_rev": strconv.FormatInt(p.UpdatedAt, 10), "name": full, "dist-tags": tags, "versions": vs, "time": times, "description": p.Meta.V.Desc}
	if m, ok := vs[tags["latest"]].(M); ok {
		for _, k := range []string{"homepage", "keywords", "repository", "bugs", "author", "contributors", "license"} {
			if m[k] != nil {
				out[k] = m[k]
			}
		}
		for _, v := range l {
			if v.Version == tags["latest"] {
				out["readme"] = v.Meta.V.Readme
			}
		}
	}
	return c.JSON(200, out)
}

func (c *call) npmPut(owner, name string) error {
	b, err := c.body(max(512, int64(c.S.Cfg.Limits.UploadMB)))
	if err != nil {
		return err
	}
	var in struct {
		Desc        string                     `json:"description"`
		Readme      string                     `json:"readme"`
		Tags        map[string]string          `json:"dist-tags"`
		Versions    map[string]json.RawMessage `json:"versions"`
		Attachments map[string]struct {
			Data []byte `json:"data"`
		} `json:"_attachments"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return core.Bad(400, "This can't be read: %v", err)
	}
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	if len(in.Attachments) == 0 {
		return c.npmChange(u, name, in.Versions, in.Tags)
	}
	if len(in.Versions) != 1 || len(in.Attachments) != 1 {
		return core.Bad(400, "Publish one version at a time.")
	}
	for ver, js := range in.Versions {
		if !reVer.MatchString(ver) {
			return core.Bad(400, "%q can't be a version.", ver)
		}
		m := M{}
		if err := json.Unmarshal(js, &m); err != nil {
			return core.Bad(400, "This can't be read: %v", err)
		}
		repo := ""
		switch r := m["repository"].(type) {
		case string:
			repo = r
		case M:
			repo, _ = r["url"].(string)
		}
		p, err := c.S.PublishTo(c.Ctx, u, "npm", name, c.S.PackageRepo(c.Ctx, repo))
		if err != nil {
			return err
		}
		if _, err := c.S.PackageVersion(c.Ctx, p, ver); err == nil {
			return core.Bad(409, "You cannot publish over the previously published versions: %s.", ver)
		}
		v := &core.PackageVersion{Version: ver}
		v.Meta.V.Desc, _ = m["description"].(string)
		v.Meta.V.License, _ = m["license"].(string)
		v.Meta.V.CommitID, _ = m["gitHead"].(string)
		v.Meta.V.Readme = in.Readme
		if v.Meta.V.Readme == "" {
			v.Meta.V.Readme, _ = m["readme"].(string)
		}
		delete(m, "readme")
		v.Meta.V.Data = raw(m)
		for _, a := range in.Attachments {
			f, err := c.S.StoreFile(c.Ctx, name+"-"+ver+".tgz", bytes.NewReader(a.Data), false)
			if err != nil {
				return err
			}
			if d, _ := m["dist"].(M); d != nil {
				if s, _ := d["shasum"].(string); s != "" && s != f.SHA1 {
					c.S.DropBlobs(c.Ctx, f.Blob)
					return core.Bad(400, "The archive was damaged on the way.")
				}
			}
			if err := c.S.AddVersion(c.Ctx, p, v, f); err != nil {
				return err
			}
		}
		if len(in.Tags) == 0 {
			in.Tags = map[string]string{"latest": ver}
		}
		err = c.S.EditPackage(c.Ctx, p, func(pm *core.PackageMeta) {
			for t := range in.Tags {
				pm.Tags[t] = ver
			}
			if pm.Tags["latest"] == "" {
				pm.Tags["latest"] = ver // the first one, whatever it is called
			}
			if h, _ := m["homepage"].(string); h != "" {
				pm.Home = h
			}
		})
		if err != nil {
			return err
		}
	}
	return c.JSON(201, M{"ok": true, "success": true})
}

// npmChange is a publication without files. It marks versions as deprecated, or
// takes some away.
func (c *call) npmChange(u *core.User, name string, now map[string]json.RawMessage, tags map[string]string) error {
	p, err := c.S.FindPackage(c.Ctx, u, "npm", name, core.Write)
	if err != nil {
		return err
	}
	l, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return err
	}
	for _, v := range l {
		js, ok := now[v.Version]
		if !ok {
			if len(now) == 0 || !strings.Contains(c.Path, "-rev") {
				continue
			}
			if err := c.S.DeleteVersion(c.Ctx, p, v); err != nil {
				return err
			}
			continue
		}
		var m struct {
			Note any `json:"deprecated"`
		}
		json.Unmarshal(js, &m)
		if s, _ := m.Note.(string); s != v.Meta.V.Note {
			v.Meta.V.Note = s
			if err := db.Save(c.Ctx, c.S.DB, v, "meta"); err != nil {
				return err
			}
		}
	}
	err = c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) {
		for t, v := range tags {
			if _, ok := now[v]; ok {
				m.Tags[t] = v
			}
		}
	})
	if err != nil {
		return err
	}
	return c.JSON(201, M{"ok": true})
}

func (c *call) npmExtra(l []string) error {
	switch {
	case l[0] == "ping":
		return c.JSON(200, M{})
	case l[0] == "whoami":
		if c.V.User == nil {
			return core.ErrLogin
		}
		return c.JSON(200, M{"username": c.V.User.Login})
	case l[0] == "user" && len(l) >= 2 && c.is("PUT"):
		var in struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		b, err := c.body(1)
		if err == nil {
			err = json.Unmarshal(b, &in)
		}
		if err != nil {
			return core.Bad(400, "This can't be read.")
		}
		if !core.LooksLikeToken(in.Password) {
			return core.Bad(401, "Use an access token in place of the password: %s/settings/tokens", c.S.Cfg.Instance.URL)
		}
		v, err := c.S.ViewerByToken(c.Ctx, in.Password)
		if err != nil || v.User == nil || !strings.EqualFold(v.User.Login, in.Name) {
			return core.Bad(401, "That token doesn't belong to %s.", in.Name)
		}
		return c.JSON(201, M{"ok": true, "id": "org.couchdb.user:" + v.User.Login, "token": in.Password})
	case l[0] == "user" && c.is("DELETE"):
		return c.JSON(200, M{"ok": true}) // forgetting it is up to the client
	case l[0] == "package" && len(l) >= 4 && l[3] == "dist-tags":
		return c.distTags(l)
	case l[0] == "npm" && c.is("POST"):
		return c.JSON(200, M{}) // no known problems
	case l[0] == "v1" && len(l) == 2 && l[1] == "search":
		q := c.R.URL.Query()
		size, _ := strconv.Atoi(q.Get("size"))
		if size <= 0 || size > 250 {
			size = 20
		}
		from, _ := strconv.Atoi(q.Get("from"))
		all, err := c.S.Packages(c.Ctx, 0, 0, "npm")
		if err != nil {
			return err
		}
		hits := []any{}
		for _, p := range all {
			ok := true
			full := "@" + p.Owner.Login + "/" + p.Name
			for _, w := range strings.Fields(strings.ToLower(q.Get("text"))) {
				if strings.Contains(w, ":") {
					continue
				}
				ok = ok && strings.Contains(strings.ToLower(full+" "+p.Meta.V.Desc), w)
			}
			if ok {
				hits = append(hits, M{"package": M{"name": full, "scope": p.Owner.Login, "version": p.Meta.V.Tags["latest"], "description": p.Meta.V.Desc, "date": core.ISO(p.UpdatedAt), "links": M{"npm": c.S.Cfg.Instance.URL + p.Address()}, "publisher": M{"username": p.Owner.Login}, "maintainers": []any{}}, "score": M{"final": 1, "detail": M{"quality": 1, "popularity": 1, "maintenance": 1}}, "searchScore": 1})
			}
		}
		n := len(hits)
		hits = hits[min(max(from, 0), n):]
		return c.JSON(200, M{"objects": hits[:min(size, len(hits))], "total": n, "time": core.ISO(db.Now())})
	}
	return core.Bad(404, "There is nothing at this address.")
}

func (c *call) distTags(l []string) error {
	p, err := c.find(strings.TrimPrefix(l[1], "@"), l[2])
	if err != nil {
		return err
	}
	if c.is("GET") && len(l) == 4 {
		t := maps.Clone(p.Meta.V.Tags)
		if t == nil {
			t = map[string]string{}
		}
		return c.JSON(200, t)
	}
	if len(l) != 5 {
		return errMethod
	}
	if err := c.S.PackageNeed(c.Ctx, p, core.Write); err != nil {
		return err
	}
	tag := l[4]
	switch c.R.Method {
	case "PUT", "POST":
		b, err := c.body(1)
		if err != nil {
			return err
		}
		var v string
		if json.Unmarshal(b, &v) != nil {
			v = strings.TrimSpace(string(b))
		}
		if _, err := c.S.PackageVersion(c.Ctx, p, v); err != nil {
			return core.Bad(404, "There is no version %s.", v)
		}
		if err := c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { m.Tags[tag] = v }); err != nil {
			return err
		}
		return c.JSON(201, p.Meta.V.Tags)
	case "DELETE":
		if tag == "latest" {
			return core.Bad(400, "The tag latest stays.")
		}
		if err := c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { delete(m.Tags, tag) }); err != nil {
			return err
		}
		return c.JSON(200, p.Meta.V.Tags)
	}
	return errMethod
}
