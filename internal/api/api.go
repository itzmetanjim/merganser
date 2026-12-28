package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/route"
	"github.com/itzmetanjim/merganser/internal/transport"
)

// M is a JSON object.
type M = map[string]any

// Versions of the API that clients can ask for.
var Versions = []string{"2022-11-28", "2026-03-10"}

// API is the REST API.
type API struct {
	S    *core.Service
	SSH  *transport.SSH // for the host keys in /meta, may be nil
	root route.Table[Handler]

	mu     sync.Mutex
	limits map[string]*bucket

	// Parts that other packages fill in.
	Markdown  func(ctx context.Context, r *core.Repo, text, mode string) string
	Ping      func(ctx context.Context, h *core.Hook) error
	Redeliver func(ctx context.Context, d *core.Delivery) error
}

type bucket struct {
	used  int
	reset int64
}

// New registers the operations of every component that is on.
func New(s *core.Service) *API {
	a := &API{S: s, limits: map[string]*bucket{}}
	a.meta()
	a.repos()
	a.contents()
	a.issues()
	a.pulls()
	a.users()
	a.orgs()
	a.activity()
	a.misc()
	return a
}

// Ctx is one request.
type Ctx struct {
	*API
	W       http.ResponseWriter
	R       *http.Request
	Ctx     context.Context
	P       map[string]string // path parameters
	raw     []byte
	had     bool
	Version string
	route   *route.Route[Handler]
}

// Viewer is who asks.
func (c *Ctx) Viewer() *core.Viewer { return core.From(c.Ctx) }

// Int reads a numeric path parameter. A bad one leads nowhere.
func (c *Ctx) Int(name string) int64 {
	n, err := strconv.ParseInt(c.P[name], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// Q reads a query parameter.
func (c *Ctx) Q(name string) string { return c.R.URL.Query().Get(name) }

func (c *Ctx) qint(name string) int64 {
	n, _ := strconv.ParseInt(c.Q(name), 10, 64)
	return n
}

// Page reads page and per_page. Too much is lowered without a word.
func (c *Ctx) Page() (page, per int) {
	page, _ = strconv.Atoi(c.Q("page"))
	per, _ = strconv.Atoi(c.Q("per_page"))
	if per <= 0 {
		per = 30
	}
	return max(page, 1), min(per, 100)
}

// Body gives the raw request body.
func (c *Ctx) Body() []byte {
	if !c.had {
		c.had = true
		c.raw, _ = io.ReadAll(http.MaxBytesReader(c.W, c.R.Body, 110<<20))
	}
	return c.raw
}

// Decode reads the JSON body. Unknown fields are ignored, as clients send
// more than any server knows.
func (c *Ctx) Decode(v any) error {
	b := bytes.TrimSpace(c.Body())
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		if e, ok := err.(*json.UnmarshalTypeError); ok {
			return core.Bad(422, "Invalid request.\n\nFor 'properties/%s', %s is not a %s.", e.Field, e.Value, e.Type)
		}
		return core.Bad(400, "Problems parsing JSON")
	}
	return nil
}

// Map reads the JSON body as an object, to tell missing fields from null.
func (c *Ctx) Map() (M, error) {
	m := M{}
	b := bytes.TrimSpace(c.Body())
	if len(b) > 0 {
		if err := json.Unmarshal(b, &m); err != nil {
			if json.Valid(b) {
				return nil, core.Bad(400, "Body should be a JSON object")
			}
			return nil, core.Bad(400, "Problems parsing JSON")
		}
	}
	return m, nil
}

// JSON answers with a value.
func (c *Ctx) JSON(code int, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return err
	}
	return c.send(code, "application/json; charset=utf-8", b.Bytes())
}

// OK answers with 200.
func (c *Ctx) OK(v any) error { return c.JSON(200, v) }

// None answers with 204.
func (c *Ctx) None() error { c.W.WriteHeader(204); return nil }

func (c *Ctx) send(code int, ctype string, b []byte) error {
	h := c.W.Header()
	h.Set("Content-Type", ctype)
	if code == 200 && (c.R.Method == "GET" || c.R.Method == "HEAD") {
		sum := sha256.Sum256(append(b, []byte(h.Get("Link"))...))
		tag := `"` + hex.EncodeToString(sum[:]) + `"`
		h.Set("ETag", tag)
		if h.Get("Cache-Control") == "" {
			h.Set("Cache-Control", "private, max-age=60, s-maxage=60")
		}
		if m := c.R.Header.Get("If-None-Match"); m != "" && slices.ContainsFunc(strings.Split(m, ","), func(s string) bool { return strings.TrimPrefix(strings.TrimSpace(s), "W/") == tag }) {
			h.Del("Content-Type")
			c.W.WriteHeader(304)
			return nil
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	c.W.WriteHeader(code)
	if c.R.Method != "HEAD" {
		c.W.Write(b)
	}
	return nil
}

// link writes the Link header for a list with total entries.
func (c *Ctx) link(page, per, total int) {
	last := max(1, (total+per-1)/per)
	c.links(page, last > page, last)
}

func (c *Ctx) links(page int, more bool, last int) {
	var out []string
	at := func(n int, rel string) {
		q := c.R.URL.Query()
		q.Set("page", strconv.Itoa(n))
		out = append(out, fmt.Sprintf(`<%s?%s>; rel="%s"`, c.self(), q.Encode(), rel))
	}
	if page > 1 {
		at(page-1, "prev")
	}
	if more {
		at(page+1, "next")
		if last > 0 {
			at(last, "last")
		}
	}
	if page > 1 {
		at(1, "first")
	}
	if len(out) > 0 {
		c.W.Header().Set("Link", strings.Join(out, ", "))
	}
}

func (c *Ctx) self() string { return c.S.Cfg.Instance.URL + "/api/v3" + c.R.URL.EscapedPath() }

// List answers with one page of a list that is already in memory.
func List[T any](c *Ctx, l []T, f func(T) any) error {
	page, per := c.Page()
	c.link(page, per, len(l))
	lo := min(len(l), (page-1)*per)
	out := []any{}
	for _, x := range l[lo:min(len(l), lo+per)] {
		out = append(out, f(x))
	}
	return c.OK(out)
}

// Paged answers with a page that the database already cut out.
func Paged[T any](c *Ctx, l []T, total int, f func(T) any) error {
	page, per := c.Page()
	c.link(page, per, total)
	out := []any{}
	for _, x := range l {
		out = append(out, f(x))
	}
	return c.OK(out)
}

// Counted answers like {"total_count": 3, "things": [...]}.
func Counted[T any](c *Ctx, key string, l []T, f func(T) any) error {
	page, per := c.Page()
	c.link(page, per, len(l))
	lo := min(len(l), (page-1)*per)
	out := []any{}
	for _, x := range l[lo:min(len(l), lo+per)] {
		out = append(out, f(x))
	}
	return c.OK(M{"total_count": len(l), key: out})
}

// Accepts reports whether the client asked for a variant such as raw, html,
// diff or patch.
func (c *Ctx) Accepts(kind string) bool {
	for _, a := range strings.Split(c.R.Header.Get("Accept"), ",") {
		a = strings.TrimSpace(strings.SplitN(a, ";", 2)[0])
		a = strings.TrimPrefix(strings.TrimPrefix(a, "application/vnd.github."), "application/vnd.forge.")
		a = strings.TrimPrefix(a, "v3.")
		if a == kind || a == kind+"+json" || strings.HasPrefix(a, kind+".") {
			return true
		}
	}
	return false
}

// repo registers an operation on a repository, with its access check.
func (a *API) repo(method, pattern string, need core.Level, perm string, h func(c *Ctx, r *core.Repo) error) {
	a.handle(method, "/repos/{owner}/{repo}"+pattern, func(c *Ctx) error {
		r, err := c.S.FindRepo(c.Ctx, c.P["owner"], c.P["repo"])
		if err != nil {
			return err
		}
		if err := c.S.Need(c.Ctx, r, need, perm); err != nil {
			return err
		}
		if !strings.EqualFold(r.Owner.Login, c.P["owner"]) || !strings.EqualFold(r.Name, c.P["repo"]) {
			to := strings.Replace(c.self(), "/repos/"+c.P["owner"]+"/"+c.P["repo"], "/repos/"+r.Full(), 1)
			return c.moved(to)
		}
		if r.Archived && need >= core.Triage && method != "GET" && pattern != "" {
			return core.Forbid("Repository was archived so is read-only.")
		}
		return h(c, r)
	})
}

func (c *Ctx) docs() string { return c.S.Cfg.Instance.URL + "/help/api" }

// ServeHTTP answers a request whose path has no /api/v3 in front any more.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// What was begun is finished, also when nobody waits for the answer.
		r = r.WithContext(context.WithoutCancel(r.Context()))
	}
	c := &Ctx{API: a, W: w, R: r, Ctx: r.Context(), P: map[string]string{}}
	h := w.Header()
	id := strings.ToUpper(core.RandHex(8))
	h.Set("X-GitHub-Request-Id", id)
	h.Set("X-Request-Id", id)
	h.Set("X-GitHub-Media-Type", "github.v3; format=json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "deny")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "ETag, Link, Location, Retry-After, X-GitHub-OTP, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Used, X-RateLimit-Resource, X-RateLimit-Reset, X-OAuth-Scopes, X-Accepted-OAuth-Scopes, X-Poll-Interval, X-GitHub-Media-Type, X-GitHub-Request-Id, Deprecation, Sunset")
	h.Set("Vary", "Accept, Authorization, Cookie, Accept-Encoding, X-Requested-With")
	if v := a.S.Cfg.Compat.Version; v != "" {
		h.Set("X-GitHub-Enterprise-Version", v)
	}
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, If-Modified-Since, If-None-Match, If-Unmodified-Since, X-GitHub-Api-Version, X-GitHub-OTP, X-Requested-With")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(204)
		return
	}
	defer func() {
		if p := recover(); p != nil {
			a.S.Log.Error("panic", "in", "api", "path", r.URL.Path, "error", p, "stack", string(debug.Stack()))
			c.fail(fmt.Errorf("panic"))
		}
	}()
	c.Version = r.Header.Get("X-GitHub-Api-Version")
	if c.Version == "" {
		c.Version = Versions[0]
	}
	if !slices.Contains(Versions, c.Version) {
		c.fail(core.Bad(400, "%q is not a supported API version. Supported versions: %s", c.Version, strings.Join(Versions, ", ")))
		return
	}
	h.Set("X-GitHub-Api-Version-Selected", c.Version)
	v, err := c.viewer()
	if err != nil {
		c.fail(err)
		return
	}
	v.IP = ip(r)
	c.Ctx = core.With(c.Ctx, v)
	c.R = r.WithContext(c.Ctx)
	if t := v.Token; t != nil {
		switch t.Kind {
		case core.TokenPersonal, core.TokenOAuth:
			h.Set("X-OAuth-Scopes", strings.Join(slices.Sorted(slices.Values(t.Scopes.V)), ", "))
			h.Set("X-Accepted-OAuth-Scopes", "")
		}
		if t.ExpiresAt > 0 {
			h.Set("GitHub-Authentication-Token-Expiration", time.Unix(t.ExpiresAt, 0).UTC().Format("2006-01-02 15:04:05 UTC"))
		}
	}
	segs := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	rt, vals := a.root.Find(r.Method, segs)
	kind := "core"
	if len(segs) > 0 && segs[0] == "search" {
		kind = "search"
	}
	if !a.allow(c, kind) {
		return
	}
	if rt == nil {
		c.fail(core.ErrNotFound)
		return
	}
	if v.User == nil && v.App == nil && v.Token == nil && a.S.Cfg.Instance.Private && !slices.Contains([]string{"/meta", "/", "/rate_limit"}, rt.Pattern) {
		c.fail(core.ErrLogin)
		return
	}
	c.route = rt
	for i, n := range rt.Names {
		s, err := url.PathUnescape(vals[i])
		if err != nil {
			c.fail(core.ErrNotFound)
			return
		}
		c.P[n] = s
	}
	if err := rt.H(c); err != nil {
		c.fail(err)
	}
}

func ip(r *http.Request) string {
	if s, _, ok := strings.Cut(r.RemoteAddr, "]:"); ok {
		return s + "]"
	}
	s, _, _ := strings.Cut(r.RemoteAddr, ":")
	return s
}

// viewer finds who asks: by header, or by the session of a signed-in browser
// for reading.
func (c *Ctx) viewer() (*core.Viewer, error) {
	if v := core.From(c.Ctx); v.User != nil {
		return v, nil // the web pages call in with their own viewer
	}
	if h := c.R.Header.Get("Authorization"); strings.HasPrefix(h, "Basic ") {
		id, secret, ok := c.R.BasicAuth()
		if ok && !core.LooksLikeToken(id) && !core.LooksLikeToken(secret) {
			if x, err := c.S.AppByClient(c.Ctx, id); err == nil && x.SecretOK(secret) {
				return &core.Viewer{App: x}, nil
			}
		}
	}
	return transport.Credentials(c.Ctx, c.S, c.R)
}

// allow counts the request against the hourly limit.
func (a *API) allow(c *Ctx, kind string) bool {
	v := c.Viewer()
	who, limit, window := limitKey(v), a.S.Cfg.Limits.AnonPerHour, int64(3600)
	if v.User != nil {
		limit = a.S.Cfg.Limits.APIPerHour
	}
	if kind == "search" {
		limit, window = a.S.Cfg.Limits.SearchPerMin, 60
	}
	if kind == "graphql" {
		limit = a.S.Cfg.Limits.GraphQLPoints
	}
	free := c.R.URL.Path == "/rate_limit"
	used, reset := a.count(kind+":"+who, window, !free)
	h := c.W.Header()
	if limit <= 0 {
		return true
	}
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(max(0, limit-used)))
	h.Set("X-RateLimit-Used", strconv.Itoa(min(used, limit)))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
	h.Set("X-RateLimit-Resource", kind)
	if used > limit && !free {
		h.Set("Retry-After", strconv.FormatInt(max(1, reset-db.Now()), 10))
		c.fail(core.Bad(403, "API rate limit exceeded for %s.", strings.SplitN(who, ":", 2)[1]))
		return false
	}
	return true
}

func (a *API) count(key string, window int64, add bool) (int, int64) {
	now := db.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.limits) > 50000 {
		for k, b := range a.limits {
			if b.reset <= now {
				delete(a.limits, k)
			}
		}
	}
	b := a.limits[key]
	if b == nil || b.reset <= now {
		b = &bucket{reset: now + window}
		if !add {
			return 0, b.reset
		}
		a.limits[key] = b
	}
	if add {
		b.used++
	}
	return b.used, b.reset
}

// moved sends a program to where something is now.
func (c *Ctx) moved(to string) error {
	if c.R.URL.RawQuery != "" {
		to += "?" + c.R.URL.RawQuery
	}
	code := 307
	if c.R.Method == "GET" || c.R.Method == "HEAD" {
		code = 301
	}
	c.W.Header().Set("Location", to)
	return c.JSON(code, M{"message": "Moved Permanently", "url": to, "documentation_url": c.docs()})
}

// Held lists the credentials that a request was refused for.
func Held(e *core.Err) []M {
	var l []M
	for _, s := range e.Secrets {
		if s.ID != "" {
			l = append(l, M{"placeholder_id": s.ID, "token_type": s.Type.ID})
		}
	}
	return l
}

// fail answers with an error in the usual form.
func (c *Ctx) fail(err error) {
	code := core.StatusOf(err)
	out := M{"message": err.Error(), "documentation_url": c.docs(), "status": strconv.Itoa(code)}
	if e := (*core.Err)(nil); errors.As(err, &e) {
		out["message"] = e.Message + e.More
		if len(e.Fields) > 0 {
			out["errors"] = e.Fields
		}
		if l := Held(e); l != nil {
			out["metadata"] = M{"secret_scanning": M{"bypass_placeholders": l}}
		}
	}
	if code >= 500 {
		c.S.Log.Error("api", "method", c.R.Method, "path", c.R.URL.Path, "error", err)
		out["message"] = "Server Error"
	}
	if code == 401 {
		c.W.Header().Set("WWW-Authenticate", `Basic realm="API"`)
	}
	c.W.Header().Del("Link")
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(out)
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.Header().Set("Content-Length", strconv.Itoa(b.Len()))
	c.W.WriteHeader(code)
	if c.R.Method != "HEAD" {
		c.W.Write(b.Bytes())
	}
}

// Background keeps the viewer but not the life of the request.
func (c *Ctx) Background() context.Context { return context.WithoutCancel(c.Ctx) }

// Used gives how much of an hourly limit the viewer has spent.
func (a *API) Used(ctx context.Context, kind string) (int, int64) {
	return a.count(kind+":"+limitKey(core.From(ctx)), 3600, false)
}

func limitKey(v *core.Viewer) string {
	switch {
	case v.Install != nil:
		return "inst:" + strconv.FormatInt(v.Install.ID, 10)
	case v.User != nil:
		return "user:" + strconv.FormatInt(v.User.ID, 10)
	}
	return "ip:" + v.IP
}

// GraphQL serves the other API with the same credentials, headers and limits.
// run gets the query and gives what to answer.
func (a *API) GraphQL(run func(ctx context.Context, body []byte) any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{API: a, W: w, R: r, Ctx: r.Context(), P: map[string]string{}}
		h := w.Header()
		id := strings.ToUpper(core.RandHex(8))
		h.Set("X-GitHub-Request-Id", id)
		h.Set("X-Request-Id", id)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'")
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "ETag, Link, Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Used, X-RateLimit-Resource, X-RateLimit-Reset, X-OAuth-Scopes, X-Accepted-OAuth-Scopes, X-GitHub-Request-Id")
		if v := a.S.Cfg.Compat.Version; v != "" {
			h.Set("X-GitHub-Enterprise-Version", v)
		}
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-GitHub-Api-Version, X-Requested-With")
			w.WriteHeader(204)
			return
		}
		v, err := c.viewer()
		if err != nil {
			c.fail(err)
			return
		}
		v.IP = ip(r)
		c.Ctx = core.With(c.Ctx, v)
		c.R = r.WithContext(c.Ctx)
		if t := v.Token; t != nil && (t.Kind == core.TokenPersonal || t.Kind == core.TokenOAuth) {
			h.Set("X-OAuth-Scopes", strings.Join(slices.Sorted(slices.Values(t.Scopes.V)), ", "))
			h.Set("X-Accepted-OAuth-Scopes", "repo")
		}
		if v.User == nil && v.Install == nil {
			c.fail(core.Bad(401, "This endpoint requires you to be authenticated."))
			return
		}
		if !a.allow(c, "graphql") {
			return
		}
		if r.Method != "POST" && r.Method != "GET" {
			c.fail(core.ErrNotFound)
			return
		}
		var body []byte
		if r.Method == "POST" {
			body = c.Body()
		}
		c.JSON(200, run(c.Ctx, body))
	})
}

// UserNode is the global ID of an account.
func UserNode(u *core.User) string { return userNode(u) }

// Render makes JSON for whoever asks.
func (c *Ctx) Render() Render { return c.r() }

// Links writes the Link header of a page that was cut out elsewhere.
func (c *Ctx) Links(page, per, total int) { c.link(page, per, total) }
