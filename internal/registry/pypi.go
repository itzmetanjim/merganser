package registry

import (
	"archive/zip"
	"html"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/itzmetanjim/merganser/internal/blob"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// PyProject is what a Python package says about itself.
type PyProject struct {
	Needs    string            `json:"needs,omitempty"` // of Python
	Kinds    map[string]string `json:"kinds,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"` // file to the digest of its METADATA
}

var reDashes = regexp.MustCompile(`[-_.]+`)

func pyName(s string) string { return strings.ToLower(reDashes.ReplaceAllString(s, "-")) }

func (c *call) pypi() error {
	l := c.parts()
	owner, l := l[0], l[1:]
	base := c.Base + "/" + owner
	switch {
	case c.is("POST") && (len(l) == 0 || len(l) == 1 && l[0] == "legacy"):
		return c.pyUpload(owner)
	case !c.is("GET") || len(l) == 0:
		return errMethod
	case l[0] == "simple" && len(l) == 1:
		u, err := c.owner(owner)
		if err != nil {
			return err
		}
		all, err := c.S.Packages(c.Ctx, u.ID, 0, "pypi")
		if err != nil {
			return err
		}
		if len(all) == 0 && c.V.User == nil {
			return core.ErrLogin
		}
		names := []M{}
		var b strings.Builder
		for _, p := range all {
			names = append(names, M{"name": p.Name})
			b.WriteString(`<a href="` + html.EscapeString(url.PathEscape(pyName(p.Name))) + `/">` + html.EscapeString(p.Name) + "</a><br>\n")
		}
		return c.pyIndex("Packages of "+owner, M{"meta": M{"api-version": "1.0"}, "projects": names}, b.String())
	case l[0] == "simple" && len(l) == 2:
		p, err := c.find(owner, l[1])
		if err != nil {
			return err
		}
		vs, err := c.S.PackageVersions(c.Ctx, p, false)
		if err != nil {
			return err
		}
		files, versions := []M{}, []string{}
		var b strings.Builder
		for _, v := range vs {
			d := data[PyProject](v)
			fs, err := c.S.PackageFiles(c.Ctx, v.ID)
			if err != nil {
				return err
			}
			versions = append(versions, v.Version)
			for _, f := range fs {
				at := base + "/files/" + pyName(p.Name) + "/" + url.PathEscape(v.Version) + "/" + url.PathEscape(f.Name)
				m := M{"filename": f.Name, "url": at, "hashes": M{"sha256": f.SHA256}, "size": f.Size, "upload-time": core.ISO(f.CreatedAt)}
				b.WriteString(`<a href="` + html.EscapeString(at) + "#sha256=" + f.SHA256 + `"`)
				if d.Needs != "" {
					m["requires-python"] = d.Needs
					b.WriteString(` data-requires-python="` + html.EscapeString(d.Needs) + `"`)
				}
				if s := d.Metadata[f.Name]; s != "" {
					m["core-metadata"] = M{"sha256": s}
					b.WriteString(` data-core-metadata="sha256=` + s + `"`)
				}
				if v.Meta.V.Yanked {
					m["yanked"] = true
					b.WriteString(` data-yanked="` + html.EscapeString(v.Meta.V.Note) + `"`)
				}
				files = append(files, m)
				b.WriteString(">" + html.EscapeString(f.Name) + "</a><br>\n")
			}
		}
		return c.pyIndex(p.Name, M{"meta": M{"api-version": "1.1"}, "name": pyName(p.Name), "versions": versions, "files": files}, b.String())
	case l[0] == "files" && len(l) == 4:
		p, err := c.find(owner, l[1])
		if err != nil {
			return err
		}
		v, files, err := c.version(p, l[2])
		if err != nil {
			return err
		}
		if name, ok := strings.CutSuffix(l[3], ".metadata"); ok && data[PyProject](v).Metadata[name] != "" {
			f := pick(files, name)
			if f == nil {
				return core.ErrNotFound
			}
			s, err := c.wheel(f)
			if err != nil {
				return err
			}
			return c.Text(200, "text/plain; charset=utf-8", s)
		}
		f := pick(files, l[3])
		if f == nil {
			return core.ErrNotFound
		}
		if c.R.Method == "GET" && c.R.Header.Get("Range") == "" {
			c.S.CountDownload(c.Ctx, v)
		}
		return c.send(f, "")
	}
	return core.Bad(404, "There is nothing at this address.")
}

func (c *call) pyIndex(title string, js M, list string) error {
	const kind = "application/vnd.pypi.simple.v1+json"
	c.W.Header().Set("Vary", "Accept")
	a := c.R.Header.Get("Accept")
	if i := strings.Index(a, kind); i >= 0 || strings.Contains(a, "application/vnd.pypi.simple.latest+json") {
		c.W.Header().Set("Content-Type", kind)
		return c.JSON(200, js)
	}
	t := html.EscapeString(title)
	return c.Text(200, "text/html; charset=utf-8", `<!doctype html><html><head><meta name="pypi:repository-version" content="1.1"><title>`+t+"</title></head><body><h1>"+t+"</h1>\n"+list+"</body></html>\n")
}

// wheel reads the description out of a wheel, so that installers needn't
// download all of it to find out what it needs.
func (c *call) wheel(f *core.PackageFile) (string, error) {
	r, size, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return "", err
	}
	defer r.Close()
	z, err := zip.NewReader(blob.At(r), size)
	if err != nil {
		return "", core.Bad(400, "This wheel is damaged.")
	}
	for _, e := range z.File {
		if d, n, ok := strings.Cut(e.Name, "/"); ok && n == "METADATA" && strings.HasSuffix(d, ".dist-info") {
			o, err := e.Open()
			if err != nil {
				return "", err
			}
			defer o.Close()
			b, err := io.ReadAll(io.LimitReader(o, 4<<20))
			return string(b), err
		}
	}
	return "", core.Bad(400, "This wheel doesn't describe itself.")
}

var rePyVer = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.!+_-]{0,127}$`)

func (c *call) pyUpload(owner string) error {
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	m, err := c.R.MultipartReader()
	if err != nil {
		return core.Bad(400, "This isn't an upload.")
	}
	v := map[string]string{}
	urls := []string{}
	var f *core.PackageFile
	kept := false
	defer func() {
		if f != nil && !kept {
			c.S.DropBlobs(c.Ctx, f.Blob)
		}
	}()
	for {
		part, err := m.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return core.Bad(400, "The upload broke off.")
		}
		if part.FormName() == "content" && f == nil {
			if !reName.MatchString(part.FileName()) {
				return core.Bad(400, "%q can't be the name of a file.", part.FileName())
			}
			if f, err = c.S.StoreFile(c.Ctx, part.FileName(), part, false); err != nil {
				return err
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(part, 4<<20))
		if err != nil {
			return err
		}
		if part.FormName() == "project_urls" {
			urls = append(urls, string(b))
		}
		if v[part.FormName()] == "" {
			v[part.FormName()] = string(b)
		}
	}
	if f == nil || v[":action"] != "file_upload" {
		return core.Bad(400, "There is no file in this request.")
	}
	name, version := strings.TrimSpace(v["name"]), v["version"]
	if !reName.MatchString(name) || !rePyVer.MatchString(version) {
		return core.Bad(400, "This package has no proper name and version.")
	}
	if s := v["sha256_digest"]; s != "" && !strings.EqualFold(s, f.SHA256) {
		return core.Bad(400, "The file was damaged on the way.")
	}
	var repo *core.Repo
	for _, s := range append(urls, v["home_page"]) {
		if _, a, ok := strings.Cut(s, ","); ok {
			s = a
		}
		if repo = c.S.PackageRepo(c.Ctx, s); repo != nil {
			break
		}
	}
	p, err := c.S.PublishTo(c.Ctx, u, "pypi", name, repo)
	if err != nil {
		return err
	}
	unlock := c.S.Lock("pypi/" + pyName(name) + "/" + version)
	defer unlock()
	old, files, err := c.version(p, version)
	if err != nil && core.StatusOf(err) != 404 {
		return err
	}
	if pick(files, f.Name) != nil {
		return core.Bad(409, "File already exists: %s.", f.Name)
	}
	d := PyProject{Kinds: map[string]string{}, Metadata: map[string]string{}}
	if old != nil {
		d = data[PyProject](old)
		if d.Metadata == nil {
			d.Metadata = map[string]string{}
		}
		if d.Kinds == nil {
			d.Kinds = map[string]string{}
		}
	}
	d.Needs, d.Kinds[f.Name] = or(v["requires_python"], d.Needs), v["filetype"]
	if strings.HasSuffix(f.Name, ".whl") {
		s, err := c.wheel(f)
		if err != nil {
			return err
		}
		d.Metadata[f.Name] = digest([]byte(s), ".sha256")
	}
	kept = true
	if old != nil {
		old.Meta.V.Data = raw(d)
		if err := db.Save(c.Ctx, c.S.DB, old, "meta"); err != nil {
			return err
		}
		f.PackageID, f.VersionID, f.CreatedAt = p.ID, old.ID, db.Now()
		if err := db.Insert(c.Ctx, c.S.DB, f); err != nil {
			return err
		}
	} else {
		x := &core.PackageVersion{Version: version}
		x.Meta.V.Desc, x.Meta.V.License, x.Meta.V.Data = v["summary"], or(v["license_expression"], short1(v["license"])), raw(d)
		if strings.Contains(or(v["description_content_type"], "text/markdown"), "markdown") {
			x.Meta.V.Readme = v["description"]
		}
		if err := c.S.AddVersion(c.Ctx, p, x, f); err != nil {
			return err
		}
	}
	return c.Text(200, "text/plain", "OK\n")
}

// short1 is the first line of a license, as some put the whole text there.
func short1(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 80 {
		return ""
	}
	return s
}
