package registry

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// The registry for containers follows the distribution specification of the
// Open Container Initiative, version 1.1.

var (
	reImage  = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*$`)
	reTag    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)
	reDigest = regexp.MustCompile(`^(sha256:[0-9a-f]{64}|sha512:[0-9a-f]{128})$`)
	reUpload = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type ociError struct {
	error
	code string
}

func (e ociError) Unwrap() error { return e.error }

func oci(status int, code, msg string, args ...any) error {
	return ociError{core.Bad(status, msg, args...), code}
}

func containerFail(c *call, code int, msg string) {
	s := map[int]string{400: "UNSUPPORTED", 401: "UNAUTHORIZED", 403: "DENIED", 404: "NAME_UNKNOWN", 405: "UNSUPPORTED", 409: "DENIED", 413: "SIZE_INVALID", 416: "BLOB_UPLOAD_INVALID", 429: "TOOMANYREQUESTS"}[code]
	if s == "" {
		s = "UNKNOWN"
	}
	if k := c.W.Header().Get("X-Error-Code"); k != "" {
		s = k
		c.W.Header().Del("X-Error-Code")
	}
	c.W.Header().Del("Content-Type")
	c.JSON(code, M{"errors": []M{{"code": s, "message": msg, "detail": nil}}})
}

func (c *call) challenge() {
	h := `Bearer realm="` + strings.TrimSuffix(c.Base, "/") + `/v2/token",service="` + c.S.Cfg.Hostname() + `"`
	if name, _, _, ok := split(strings.TrimPrefix(c.Path, "v2/")); ok {
		act := "pull"
		if !c.is("GET") {
			act = "pull,push"
		}
		h += `,scope="repository:` + name + ":" + act + `"`
	}
	c.W.Header().Set("WWW-Authenticate", h)
}

// split takes a path apart into the image, the kind of thing and its name.
func split(p string) (name, kind, ref string, ok bool) {
	for _, k := range []string{"/blobs/uploads", "/manifests/", "/blobs/", "/tags/list", "/referrers/"} {
		if i := strings.LastIndex(p, k); i > 0 {
			return p[:i], strings.Trim(k, "/"), strings.Trim(p[i+len(k):], "/"), true
		}
	}
	return "", "", "", false
}

func (c *call) container() error {
	c.W.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	p := strings.TrimPrefix(strings.TrimPrefix(c.Path, "v2"), "/")
	switch p {
	case "":
		if c.R.Header.Get("Authorization") == "" {
			c.challenge()
			containerFail(c, 401, "Sign in first.")
			return nil
		}
		return c.JSON(200, M{})
	case "token":
		return c.token()
	}
	name, kind, ref, ok := split(p)
	if !ok {
		return oci(404, "NAME_UNKNOWN", "There is nothing at this address.")
	}
	err := func() error {
		owner, image, ok := strings.Cut(name, "/")
		if !ok || !reImage.MatchString(image) || len(name) > 255 {
			return oci(400, "NAME_INVALID", "An image is called OWNER/NAME, in lower case.")
		}
		if ref, _ = url.PathUnescape(ref); kind == "blobs/uploads" && !c.is("GET") || kind == "manifests" && c.is("PUT") {
			// The account comes in lower case, whatever it's really called.
			u, err := c.owner(owner)
			if err != nil {
				return err
			}
			p, err := c.S.PublishTo(c.Ctx, u, "container", image, nil)
			if err != nil {
				return err
			}
			if kind == "manifests" {
				return c.putManifest(p, name, ref)
			}
			return c.upload(p, name, ref)
		}
		p, err := c.find(owner, image)
		if err != nil {
			if c.V.User != nil && core.StatusOf(err) == 404 {
				return oci(404, "NAME_UNKNOWN", "There is no image %s, or you can't see it.", name)
			}
			return err
		}
		switch {
		case kind == "blobs/uploads":
			return c.upload(p, name, ref)
		case kind == "tags/list" && c.is("GET"):
			return c.tags(p, name)
		case kind == "referrers" && c.is("GET"):
			return c.referrers(p, ref)
		case kind == "blobs" && c.is("GET"):
			f, err := c.part(p, ref)
			if err != nil {
				return err
			}
			c.W.Header().Set("Docker-Content-Digest", ref)
			c.W.Header().Set("ETag", `"`+ref+`"`)
			return c.send(f, "")
		case kind == "manifests" && c.is("GET"):
			return c.manifest(p, ref)
		case kind == "manifests" && c.is("DELETE"):
			return c.dropManifest(p, ref)
		}
		return oci(405, "UNSUPPORTED", "That isn't possible here.")
	}()
	var o ociError
	if errors.As(err, &o) {
		c.W.Header().Set("X-Error-Code", o.code)
		return o.error
	}
	return err
}

// token hands the credential back for the client to use on every request. It is
// the client's own, so nothing is given away.
func (c *call) token() error {
	t := anonymous
	if c.R.Method == "POST" {
		pass := or(c.R.PostFormValue("password"), c.R.PostFormValue("refresh_token"))
		if pass != "" && pass != anonymous {
			v, err := c.S.ViewerByToken(c.Ctx, pass)
			if err != nil {
				return err
			}
			t, c.V = pass, v
		}
	} else if u, p, ok := c.R.BasicAuth(); ok {
		if t = p; !core.LooksLikeToken(p) {
			t = u
		}
	}
	m := M{"token": t, "access_token": t, "expires_in": 3600, "issued_at": time.Now().UTC().Format(time.RFC3339)}
	if t != anonymous && c.R.Method == "POST" {
		m["refresh_token"] = t
	}
	c.W.Header().Set("Cache-Control", "no-store")
	return c.JSON(200, m)
}

// part finds a layer or a configuration by its digest.
func (c *call) part(p *core.Package, digest string) (*core.PackageFile, error) {
	if !reDigest.MatchString(digest) {
		return nil, oci(400, "DIGEST_INVALID", "%q isn't a digest.", digest)
	}
	alg, sum, _ := strings.Cut(digest, ":")
	f, err := db.One[core.PackageFile](c.Ctx, c.S.DB, "WHERE t.package_id=? AND t."+alg+"=? AND t.version_id=0", p.ID, sum)
	if err != nil {
		return nil, oci(404, "BLOB_UNKNOWN", "There is no %s here.", digest)
	}
	return f, nil
}

func (x *Registry) uploads() string { return filepath.Join(x.S.Cfg.Instance.Data, "tmp", "uploads") }

func (c *call) upload(p *core.Package, name, id string) error {
	h := c.W.Header()
	at := func(id string) string { return "/v2/" + name + "/blobs/uploads/" + id }
	done := func(digest string) error {
		h.Set("Location", "/v2/"+name+"/blobs/"+digest)
		h.Set("Docker-Content-Digest", digest)
		h.Set("Content-Length", "0")
		c.W.WriteHeader(201)
		return nil
	}
	if id == "" {
		if c.R.Method != "POST" {
			return oci(405, "UNSUPPORTED", "An upload starts with a POST.")
		}
		if d := c.R.URL.Query().Get("mount"); d != "" {
			// The same layer may be in another image that this person can read.
			if owner, image, ok := strings.Cut(c.R.URL.Query().Get("from"), "/"); ok {
				if q, err := c.find(owner, image); err == nil {
					if f, err := c.part(q, d); err == nil {
						if _, err := c.part(p, d); err != nil {
							n := *f
							n.ID, n.PackageID, n.CreatedAt = 0, p.ID, db.Now()
							if err := db.Insert(c.Ctx, c.S.DB, &n); err != nil {
								return err
							}
						}
						return done(d)
					}
				}
			}
			if _, err := c.part(p, d); err == nil {
				return done(d)
			}
		}
		b := make([]byte, 16)
		rand.Read(b)
		id = hex.EncodeToString(b)
		if err := os.MkdirAll(c.uploads(), 0o700); err != nil {
			return err
		}
		c.tidy()
		f, err := os.OpenFile(filepath.Join(c.uploads(), id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		f.Close()
		if err := c.S.Set(c.Ctx, "upload:"+id, strconv.FormatInt(p.ID, 10), sweepAfter); err != nil {
			return err
		}
		if d := c.R.URL.Query().Get("digest"); d != "" {
			return c.finish(p, id, d, done)
		}
		h.Set("Location", at(id))
		h.Set("Docker-Upload-UUID", id)
		h.Set("Range", "0-0")
		h.Set("Content-Length", "0")
		c.W.WriteHeader(202)
		return nil
	}
	if !reUpload.MatchString(id) || c.S.Get(c.Ctx, "upload:"+id) != strconv.FormatInt(p.ID, 10) {
		return oci(404, "BLOB_UPLOAD_UNKNOWN", "This upload is unknown. It may have been given up after a day.")
	}
	file := filepath.Join(c.uploads(), id)
	st, err := os.Stat(file)
	if err != nil {
		return oci(404, "BLOB_UPLOAD_UNKNOWN", "This upload is unknown.")
	}
	state := func(code int, size int64) error {
		h.Set("Location", at(id))
		h.Set("Docker-Upload-UUID", id)
		h.Set("Range", fmt.Sprintf("0-%d", max(0, size-1)))
		h.Set("Content-Length", "0")
		c.W.WriteHeader(code)
		return nil
	}
	switch c.R.Method {
	case "GET":
		return state(204, st.Size())
	case "DELETE":
		os.Remove(file)
		c.S.Take(c.Ctx, "upload:"+id)
		c.W.WriteHeader(204)
		return nil
	case "PATCH", "PUT":
		if r := strings.TrimPrefix(c.R.Header.Get("Content-Range"), "bytes "); r != "" {
			from, _, _ := strings.Cut(r, "-")
			if n, err := strconv.ParseInt(from, 10, 64); err != nil || n != st.Size() {
				h.Set("Range", fmt.Sprintf("0-%d", max(0, st.Size()-1)))
				h.Set("Location", at(id))
				return oci(416, "BLOB_UPLOAD_INVALID", "The next byte is number %d.", st.Size())
			}
		}
		if c.R.Method == "PUT" {
			return c.finish(p, id, c.R.URL.Query().Get("digest"), done)
		}
		n, err := c.grow(file)
		if err != nil {
			return err
		}
		return state(202, n)
	}
	return oci(405, "UNSUPPORTED", "That isn't possible here.")
}

// grow adds the body of a request to an upload, and gives its size after that.
func (c *call) grow(file string) (int64, error) {
	unlock := c.S.Lock(file)
	defer unlock()
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	body := io.Reader(c.R.Body)
	if m := int64(c.S.Cfg.Limits.PackageMB) << 20; m > 0 {
		if st.Size() > m {
			return 0, oci(413, "SIZE_INVALID", "The layer is bigger than %d MB.", c.S.Cfg.Limits.PackageMB)
		}
		body = io.LimitReader(body, m-st.Size()+1)
	}
	n, err := io.Copy(f, body)
	return st.Size() + n, err
}

func (c *call) finish(p *core.Package, id, digest string, done func(string) error) error {
	if !reDigest.MatchString(digest) {
		return oci(400, "DIGEST_INVALID", "%q isn't a digest.", digest)
	}
	file := filepath.Join(c.uploads(), id)
	if _, err := c.grow(file); err != nil {
		return err
	}
	defer func() { os.Remove(file); c.S.Take(context.WithoutCancel(c.Ctx), "upload:"+id) }()
	if _, err := c.part(p, digest); err == nil {
		return done(digest) // here already
	}
	r, err := os.Open(file)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := c.S.StoreFile(c.Ctx, digest, r, strings.HasPrefix(digest, "sha256:"))
	if err != nil {
		return err
	}
	if digest != "sha256:"+f.SHA256 && digest != "sha512:"+f.SHA512 {
		c.S.DropBlobs(c.Ctx, f.Blob)
		return oci(400, "DIGEST_INVALID", "What arrived has another digest: sha256:%s.", f.SHA256)
	}
	f.PackageID, f.CreatedAt = p.ID, db.Now()
	if err := db.Insert(c.Ctx, c.S.DB, f); err != nil {
		return err
	}
	c.S.Later(c.Ctx, "package-sweep", strconv.FormatInt(p.ID, 10), p.ID, sweepAfter+time.Minute)
	return done(digest)
}

// tidy removes uploads that nobody came back for.
func (x *Registry) tidy() {
	l, _ := os.ReadDir(x.uploads())
	for _, e := range l {
		if i, err := e.Info(); err == nil && reUpload.MatchString(e.Name()) && time.Since(i.ModTime()) > sweepAfter {
			os.Remove(filepath.Join(x.uploads(), e.Name()))
		}
	}
}

// Image is what the registry keeps about a manifest.
type Image struct {
	Type     string            `json:"type"`
	Body     []byte            `json:"body"`
	Size     int64             `json:"size"` // of everything together
	Artifact string            `json:"artifact,omitempty"`
	Subject  string            `json:"subject,omitempty"`
	Notes    map[string]string `json:"notes,omitempty"`
	For      []string          `json:"for,omitempty"`   // platforms
	Parts    []string          `json:"parts,omitempty"` // images of an index
}

type descriptor struct {
	Type     string            `json:"mediaType"`
	Digest   string            `json:"digest"`
	Size     int64             `json:"size"`
	URLs     []string          `json:"urls,omitempty"`
	Notes    map[string]string `json:"annotations,omitempty"`
	Artifact string            `json:"artifactType,omitempty"`
	Platform *struct {
		OS      string `json:"os"`
		Arch    string `json:"architecture"`
		Variant string `json:"variant,omitempty"`
	} `json:"platform,omitempty"`
}

const (
	indexType    = "application/vnd.oci.image.index.v1+json"
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	listType     = "application/vnd.docker.distribution.manifest.list.v2+json"
)

func sum(b []byte, alg string) string {
	if alg == "sha512" {
		s := sha512.Sum512(b)
		return "sha512:" + hex.EncodeToString(s[:])
	}
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func (c *call) putManifest(p *core.Package, name, ref string) error {
	b, err := c.body(4)
	if err != nil {
		return err
	}
	alg := "sha256"
	if reDigest.MatchString(ref) {
		alg, _, _ = strings.Cut(ref, ":")
	} else if !reTag.MatchString(ref) {
		return oci(400, "TAG_INVALID", "%q can't be a tag.", ref)
	}
	digest := sum(b, alg)
	if strings.Contains(ref, ":") && ref != digest {
		return oci(400, "DIGEST_INVALID", "What arrived has another digest: %s.", digest)
	}
	var m struct {
		Schema    int               `json:"schemaVersion"`
		Type      string            `json:"mediaType"`
		Config    *descriptor       `json:"config"`
		Layers    []descriptor      `json:"layers"`
		Blobs     []descriptor      `json:"blobs"`
		Manifests []descriptor      `json:"manifests"`
		Artifact  string            `json:"artifactType"`
		Subject   *descriptor       `json:"subject"`
		Notes     map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Schema != 2 {
		return oci(400, "MANIFEST_INVALID", "This isn't a manifest of version 2.")
	}
	kind, _, _ := strings.Cut(c.R.Header.Get("Content-Type"), ";")
	if m.Type != "" && kind != "" && m.Type != strings.TrimSpace(kind) {
		return oci(400, "MANIFEST_INVALID", "The manifest says that it is %s, and the request says %s.", m.Type, kind)
	}
	if kind = or(m.Type, strings.TrimSpace(kind)); kind == "" {
		if kind = manifestType; m.Manifests != nil {
			kind = indexType
		}
	}
	im := Image{Type: kind, Body: b, Artifact: m.Artifact, Notes: m.Notes}
	v := &core.PackageVersion{Version: digest}
	seen := map[string]bool{}
	need := m.Layers
	need = append(need, m.Blobs...)
	if m.Config != nil {
		need = append(need, *m.Config)
		if im.Artifact == "" {
			im.Artifact = m.Config.Type
		}
	}
	for _, d := range need {
		if len(d.URLs) == 0 || strings.Contains(d.Type, "foreign") == false && strings.Contains(d.Type, "nondistributable") == false {
			if _, err := c.part(p, d.Digest); err != nil {
				return oci(404, "MANIFEST_BLOB_UNKNOWN", "The manifest needs %s, which wasn't uploaded.", d.Digest)
			}
			v.Meta.V.Refs = append(v.Meta.V.Refs, d.Digest)
		}
		if !seen[d.Digest] {
			seen[d.Digest] = true
			im.Size += d.Size
		}
	}
	for _, d := range m.Manifests {
		q, err := c.S.PackageVersion(c.Ctx, p, d.Digest)
		if err != nil {
			return oci(404, "MANIFEST_BLOB_UNKNOWN", "The index needs %s, which wasn't uploaded.", d.Digest)
		}
		im.Size += data[Image](q).Size
		im.Parts = append(im.Parts, d.Digest)
		if x := d.Platform; x != nil && x.OS != "unknown" {
			im.For = append(im.For, strings.TrimSuffix(x.OS+"/"+x.Arch+"/"+x.Variant, "/"))
		}
	}
	labels := m.Notes
	if m.Config != nil && m.Config.Size < 4<<20 {
		if f, err := c.part(p, m.Config.Digest); err == nil {
			if r, _, err := c.S.Blobs.Get(c.Ctx, f.Blob); err == nil {
				var conf struct {
					OS      string `json:"os"`
					Arch    string `json:"architecture"`
					Variant string `json:"variant"`
					Config  struct {
						Labels map[string]string `json:"Labels"`
					} `json:"config"`
				}
				if json.NewDecoder(r).Decode(&conf) == nil {
					if conf.OS != "" {
						im.For = []string{strings.TrimSuffix(conf.OS+"/"+conf.Arch+"/"+conf.Variant, "/")}
					}
					if labels == nil {
						labels = conf.Config.Labels
					} else {
						for k, x := range conf.Config.Labels {
							if labels[k] == "" {
								labels[k] = x
							}
						}
					}
				}
				r.Close()
			}
		}
	}
	const o = "org.opencontainers.image."
	v.Meta.V.Desc, v.Meta.V.License, v.Meta.V.CommitID = labels[o+"description"], labels[o+"licenses"], labels[o+"revision"]
	if m.Subject != nil {
		im.Subject = m.Subject.Digest
		c.W.Header().Set("OCI-Subject", m.Subject.Digest)
	}
	v.Meta.V.Data = raw(im)
	c.link(p, labels[o+"source"])
	if old, err := c.S.PackageVersion(c.Ctx, p, digest); err == nil {
		v = old
	} else if err := c.S.AddVersion(c.Ctx, p, v); err != nil && core.StatusOf(err) != 409 {
		return err
	}
	if !strings.Contains(ref, ":") {
		moved := p.Meta.V.Tags[ref] != digest
		if err := c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { m.Tags[ref] = digest }); err != nil {
			return err
		}
		if moved && v.ID != 0 && v.CreatedAt < db.Now()-1 {
			c.S.TellPackage(c.Ctx, "updated", p, v)
		}
	}
	h := c.W.Header()
	h.Set("Location", "/v2/"+name+"/manifests/"+digest)
	h.Set("Docker-Content-Digest", digest)
	h.Set("Content-Length", "0")
	c.W.WriteHeader(201)
	return nil
}

// link connects a package without a repository to the one that it names. A new
// package takes over how visible that is.
func (c *call) link(p *core.Package, address string) {
	if p.RepoID != 0 || address == "" {
		return
	}
	r := c.S.PackageRepo(c.Ctx, address)
	if r == nil || r.OwnerID != p.OwnerID || c.S.Role(c.Ctx, c.V, r) < core.Write {
		return
	}
	p.RepoID, p.Repo = r.ID, r
	if !c.S.DB.Has(c.Ctx, "SELECT 1 FROM package_versions WHERE package_id=?", p.ID) {
		p.Visibility = r.Visibility
	}
	db.Save(c.Ctx, c.S.DB, p, "repo_id", "visibility")
}

// image finds a manifest by tag or digest.
func (c *call) image(p *core.Package, ref string) (*core.PackageVersion, error) {
	d := ref
	if !strings.Contains(ref, ":") {
		if d = p.Meta.V.Tags[ref]; d == "" {
			return nil, oci(404, "MANIFEST_UNKNOWN", "There is no tag %s.", ref)
		}
	}
	v, err := c.S.PackageVersion(c.Ctx, p, d)
	if err != nil {
		return nil, oci(404, "MANIFEST_UNKNOWN", "There is no manifest %s.", ref)
	}
	return v, nil
}

func (c *call) manifest(p *core.Package, ref string) error {
	v, err := c.image(p, ref)
	if err != nil {
		return err
	}
	im := data[Image](v)
	h := c.W.Header()
	h.Set("Docker-Content-Digest", v.Version)
	h.Set("Content-Type", im.Type)
	h.Set("ETag", `"`+v.Version+`"`)
	if c.R.Method == "GET" {
		c.S.CountDownload(c.Ctx, v)
	}
	http.ServeContent(c.W, c.R, "", time.Time{}, bytes.NewReader(im.Body))
	return nil
}

func (c *call) dropManifest(p *core.Package, ref string) error {
	v, err := c.image(p, ref)
	if err != nil {
		return err
	}
	if strings.Contains(ref, ":") {
		err = c.S.DeleteVersion(c.Ctx, p, v)
	} else if err = c.S.PackageNeed(c.Ctx, p, core.Admin); err == nil {
		err = c.S.EditPackage(c.Ctx, p, func(m *core.PackageMeta) { delete(m.Tags, ref) })
	}
	if err != nil {
		return err
	}
	c.W.WriteHeader(202)
	return nil
}

func (c *call) tags(p *core.Package, name string) error {
	l := make([]string, 0, len(p.Meta.V.Tags))
	for t := range p.Meta.V.Tags {
		l = append(l, t)
	}
	slices.Sort(l)
	q := c.R.URL.Query()
	if last := q.Get("last"); last != "" {
		i, ok := slices.BinarySearch(l, last)
		if ok {
			i++
		}
		l = l[i:]
	}
	if n, err := strconv.Atoi(q.Get("n")); err == nil && n >= 0 && n < len(l) {
		l = l[:n]
		if n > 0 {
			c.W.Header().Set("Link", fmt.Sprintf(`</v2/%s/tags/list?n=%d&last=%s>; rel="next"`, name, n, url.QueryEscape(l[n-1])))
		}
	}
	return c.JSON(200, M{"name": name, "tags": l})
}

func (c *call) referrers(p *core.Package, digest string) error {
	if !reDigest.MatchString(digest) {
		return oci(400, "DIGEST_INVALID", "%q isn't a digest.", digest)
	}
	l, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return err
	}
	only := c.R.URL.Query().Get("artifactType")
	if only != "" {
		c.W.Header().Set("OCI-Filters-Applied", "artifactType")
	}
	out := []descriptor{}
	for _, v := range l {
		im := data[Image](v)
		if im.Subject != digest || only != "" && im.Artifact != only {
			continue
		}
		out = append(out, descriptor{Type: im.Type, Digest: v.Version, Size: int64(len(im.Body)), Notes: im.Notes, Artifact: im.Artifact})
	}
	c.W.Header().Set("Content-Type", indexType)
	return c.JSON(200, M{"schemaVersion": 2, "mediaType": indexType, "manifests": out})
}
