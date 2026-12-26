// Package registry is the component for packages: containers, npm, Maven,
// NuGet, RubyGems, PyPI, Cargo, Go modules and plain files.
//
// Containers live at the root of the instance's own address, as the clients
// want it. Everything else lives below /_registry/FORMAT, or on a host such as
// npm.EXAMPLE when the name leads here.
package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/transport"
	"github.com/itzmetanjim/merganser/internal/web"
)

// M is an object.
type M = map[string]any

// Registry is the component.
type Registry struct {
	S   *core.Service
	A   *api.API
	Web *web.Web

	formats map[string]*format
}

type format struct {
	key, name, icon string
	on              bool
	h               func(c *call) error
	fail            func(c *call, code int, msg string)
}

// call is one request of a client.
type call struct {
	*Registry
	W    http.ResponseWriter
	R    *http.Request
	Ctx  context.Context
	V    *core.Viewer
	Path string // what comes after the format, without a slash in front
	Base string // address of the format, without a slash at the end
	f    *format
}

// New connects the component to an instance.
func New(s *core.Service, a *api.API, w *web.Web) *Registry {
	x := &Registry{S: s, A: a, Web: w, formats: map[string]*format{}}
	c := s.Cfg.Packages
	for _, f := range []*format{
		{key: "container", name: "Containers", on: c.Container, h: (*call).container, fail: containerFail},
		{key: "npm", name: "npm", on: c.NPM, h: (*call).npm, fail: jsonFail("error")},
		{key: "maven", name: "Maven", on: c.Maven, h: (*call).maven},
		{key: "nuget", name: "NuGet", on: c.NuGet, h: (*call).nuget},
		{key: "rubygems", name: "RubyGems", on: c.RubyGems, h: (*call).gems},
		{key: "pypi", name: "PyPI", on: c.PyPI, h: (*call).pypi},
		{key: "cargo", name: "Cargo", on: c.Cargo, h: (*call).cargo, fail: cargoFail},
		{key: "go", name: "Go", on: c.Go, h: (*call).goProxy},
		{key: "generic", name: "Files", on: c.Generic, h: (*call).generic},
	} {
		if f.fail == nil {
			f.fail = textFail
		}
		x.formats[f.key] = f
	}
	s.Handle("package-sweep", x.sweep)
	x.rest()
	x.pages()
	return x
}

func textFail(c *call, code int, msg string) { http.Error(c.W, msg, code) }

func jsonFail(key string) func(c *call, code int, msg string) {
	return func(c *call, code int, msg string) { c.JSON(code, M{key: msg}) }
}

// Host answers for names such as npm.EXAMPLE.
func (x *Registry) Host(name string) http.Handler {
	sub, ok := strings.CutSuffix(strings.ToLower(name), "."+x.S.Cfg.Host())
	if !ok {
		return nil
	}
	if sub == "containers" || sub == "docker" {
		sub = "container"
	}
	f := x.formats[sub]
	if f == nil || !f.on {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := url.Parse(x.S.Cfg.Instance.URL)
		x.run(w, r, f, strings.TrimPrefix(r.URL.EscapedPath(), "/"), u.Scheme+"://"+strings.ToLower(r.Host))
	})
}

// ServeHTTP is for /_registry and for /v2.
func (x *Registry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	if p == "v2" || strings.HasPrefix(p, "v2/") {
		if f := x.formats["container"]; f.on {
			x.run(w, r, f, p, x.S.Cfg.Instance.URL)
			return
		}
		http.NotFound(w, r)
		return
	}
	key, rest, _ := strings.Cut(strings.TrimPrefix(p, "_registry/"), "/")
	f := x.formats[key]
	if f == nil || !f.on || key == "container" {
		http.NotFound(w, r)
		return
	}
	x.run(w, r, f, rest, x.S.Cfg.Instance.URL+"/_registry/"+key)
}

func (x *Registry) run(w http.ResponseWriter, r *http.Request, f *format, path, base string) {
	c := &call{Registry: x, W: w, R: r, Ctx: r.Context(), Path: path, Base: base, f: f, V: &core.Viewer{}}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	err := func() error {
		v, err := c.credentials()
		if err != nil {
			return err
		}
		v.IP = transportIP(r)
		c.V = v
		c.Ctx = core.With(r.Context(), v)
		return f.h(c)
	}()
	if err != nil {
		c.failed(err)
	}
}

func transportIP(r *http.Request) string {
	if i := strings.LastIndexByte(r.RemoteAddr, ':'); i > 0 {
		return strings.Trim(r.RemoteAddr[:i], "[]")
	}
	return r.RemoteAddr
}

func (c *call) failed(err error) {
	code := core.StatusOf(err)
	if errors.Is(err, core.ErrNotFound) && c.V.User == nil && c.V.Token == nil && c.f.key != "go" {
		code = 401 // whoever signs in may see it. The go command wants a 404.
	}
	msg := err.Error()
	if code >= 500 {
		if errors.Is(err, context.Canceled) {
			return
		}
		c.S.Log.Error("registry", "format", c.f.key, "path", c.R.URL.Path, "error", err)
		msg = "Something went wrong on the server."
	}
	if code == 401 {
		if c.V.User == nil {
			msg = "Sign in with an access token to use this package, or check its name."
		}
		if c.f.key == "container" {
			c.challenge()
		} else if c.f.key == "cargo" {
			c.W.Header().Set("WWW-Authenticate", `Cargo login_url="`+c.S.Cfg.Instance.URL+`/settings/tokens"`)
		} else {
			c.W.Header().Set("WWW-Authenticate", `Basic realm="packages"`)
		}
	}
	c.f.fail(c, code, msg)
}

// credentials reads the many ways in which clients send a token.
func (c *call) credentials() (*core.Viewer, error) {
	h := c.R.Header.Get("Authorization")
	if k := c.R.Header.Get("X-NuGet-ApiKey"); k != "" && c.f.key == "nuget" && h == "" {
		return c.S.ViewerByToken(c.Ctx, k)
	}
	if h != "" && !strings.Contains(h, " ") { // cargo and gem send it bare
		return c.S.ViewerByToken(c.Ctx, h)
	}
	kind, rest, _ := strings.Cut(h, " ")
	if strings.EqualFold(kind, "bearer") {
		if rest == anonymous {
			return &core.Viewer{}, nil
		}
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest)); err == nil && core.LooksLikeToken(string(b)) {
			rest = string(b)
		}
		return c.S.ViewerByToken(c.Ctx, strings.TrimSpace(rest))
	}
	return transport.Credentials(c.Ctx, c.S, c.R)
}

const anonymous = "anonymous"

// JSON answers with a value.
func (c *call) JSON(code int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.W.Header().Get("Content-Type") == "" {
		c.W.Header().Set("Content-Type", "application/json")
	}
	c.W.Header().Set("Content-Length", strconv.Itoa(len(b)))
	c.W.WriteHeader(code)
	if c.R.Method != "HEAD" {
		c.W.Write(b)
	}
	return nil
}

// Text answers with a string.
func (c *call) Text(code int, kind, s string) error {
	c.W.Header().Set("Content-Type", kind)
	c.W.Header().Set("Content-Length", strconv.Itoa(len(s)))
	c.W.WriteHeader(code)
	if c.R.Method != "HEAD" {
		io.WriteString(c.W, s)
	}
	return nil
}

// send answers with a stored file.
func (c *call) send(f *core.PackageFile, kind string) error {
	r, _, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return err
	}
	defer r.Close()
	h := c.W.Header()
	if kind == "" {
		kind = "application/octet-stream"
	}
	h.Set("Content-Type", kind)
	if f.SHA256 != "" && h.Get("ETag") == "" {
		h.Set("ETag", `"`+f.SHA256+`"`)
	}
	http.ServeContent(c.W, c.R, "", time.Unix(f.CreatedAt, 0), r)
	return nil
}

// parts splits the path and takes the escaping off.
func (c *call) parts() []string {
	l := strings.Split(strings.Trim(c.Path, "/"), "/")
	for i := range l {
		if s, err := url.PathUnescape(l[i]); err == nil {
			l[i] = s
		}
	}
	return l
}

var errMethod = core.Bad(405, "That method doesn't work here.")

func (c *call) is(m ...string) bool {
	for _, s := range m {
		if c.R.Method == s || s == "GET" && c.R.Method == "HEAD" {
			return true
		}
	}
	return false
}

// owner finds the account that packages belong to.
func (c *call) owner(login string) (*core.User, error) {
	u, err := c.S.UserByLogin(c.Ctx, login)
	if err != nil {
		if c.V.User == nil {
			return nil, core.ErrLogin
		}
		return nil, core.Bad(404, "There is no account called %q.", login)
	}
	return u, nil
}

// find gives a package to read from.
func (c *call) find(owner, name string) (*core.Package, error) {
	u, err := c.owner(owner)
	if err != nil {
		return nil, err
	}
	return c.S.FindPackage(c.Ctx, u, c.f.key, name, core.Read)
}

// latest reads a version and its files.
func (c *call) version(p *core.Package, version string) (*core.PackageVersion, []*core.PackageFile, error) {
	v, err := c.S.PackageVersion(c.Ctx, p, version)
	if err != nil {
		return nil, nil, err
	}
	l, err := c.S.PackageFiles(c.Ctx, v.ID)
	return v, l, err
}

func pick(l []*core.PackageFile, name string) *core.PackageFile {
	for _, f := range l {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// data reads what a format kept about a version.
func data[T any](v *core.PackageVersion) T {
	var t T
	json.Unmarshal(v.Meta.V.Data, &t)
	return t
}

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func or(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// body reads all of a request, up to a limit in megabytes.
func (c *call) body(mb int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(c.R.Body, mb<<20+1))
	if err == nil && int64(len(b)) > mb<<20 {
		err = core.Bad(413, "That is more than %d MB.", mb)
	}
	return b, err
}

var (
	reName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,213}$`)
	reVer  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+~-]{0,127}$`)
)

// sweep removes parts of containers that no image needs.
func (x *Registry) sweep(ctx context.Context, t *core.Task) error {
	var id int64
	if json.Unmarshal([]byte(t.Payload), &id) != nil {
		return nil
	}
	need := map[string]bool{}
	l, err := db.Many[core.PackageVersion](ctx, x.S.DB, "WHERE t.package_id=?", id)
	if err != nil {
		return err
	}
	for _, v := range l {
		for _, d := range v.Meta.V.Refs {
			need[d] = true
		}
	}
	files, err := db.Many[core.PackageFile](ctx, x.S.DB, "WHERE t.package_id=? AND t.version_id=0 AND t.created_at<?", id, db.Now()-int64(sweepAfter/time.Second)+60)
	if err != nil {
		return err
	}
	for _, f := range files {
		if need["sha256:"+f.SHA256] || f.SHA512 != "" && need["sha512:"+f.SHA512] {
			continue
		}
		if _, err := x.S.DB.Exec(ctx, "DELETE FROM package_files WHERE id=?", f.ID); err != nil {
			return err
		}
		x.S.DropBlobs(ctx, f.Blob)
	}
	return nil
}

const sweepAfter = 24 * time.Hour
