// Package web serves the pages that people see. Every page works without
// scripts; a small script makes them quicker to use.
package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/brand"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/markup"
	"github.com/itzmetanjim/merganser/internal/route"
)

// M is what a template gets.
type M = map[string]any

// Handler answers one page.
type Handler func(p *Page) error

// Web serves the pages.
type Web struct {
	S       *core.Service
	API     *api.API
	Mark    *markup.Renderer
	SSHKeys func() map[string]string // fingerprints of the host keys

	routes route.Table[Handler]
	cross  *http.CrossOriginProtection
	tabs   []Tab
	hooks  hooks

	// FarNews counts what is new for somebody on other servers, and FarRepo
	// names the repository there that one here was copied from. Federation sets
	// them.
	FarNews func(p *Page) int64
	FarRepo func(p *Page) (name, to string)

	// profileTab holds the tabs of accounts that components add.
	profileTab map[string]func(p *Page, u *core.User) (template.HTML, error)
}

// AddProfileTab adds a tab to the pages of people and organisations.
func (w *Web) AddProfileTab(key string, f func(p *Page, u *core.User) (template.HTML, error)) {
	w.profileTab[key] = f
}

// hooks are filled in by components.
type hooks struct {
	repoSettings, orgSettings, userSettings, adminPages, insights []Link
	parts                                                         map[string][]Part
}

// Link is an entry of a menu.
type Link struct {
	Name, Path, Icon string
	Group            string
	On               func(p *Page) bool
}

// Part draws a piece of a page about something, or nothing.
type Part func(p *Page, about any) (template.HTML, error)

// AddPart lets a component add to pages that aren't its own: "pull", "reviewer",
// "issue" or "job".
func (w *Web) AddPart(where string, f Part) {
	if w.hooks.parts == nil {
		w.hooks.parts = map[string][]Part{}
	}
	w.hooks.parts[where] = append(w.hooks.parts[where], f)
}

// Parts are what components add in a place.
func (p *Page) Parts(where string, about any) ([]template.HTML, error) {
	var l []template.HTML
	for _, f := range p.hooks.parts[where] {
		h, err := f(p, about)
		if err != nil {
			return nil, err
		}
		if h != "" {
			l = append(l, h)
		}
	}
	return l, nil
}

// Tab is a tab of a repository that a component adds.
type Tab struct {
	Key, Name, Path, Icon string
	At                    int // place among the others
	On                    func(p *Page) bool
	Count                 func(p *Page) int64
}

// New prepares the pages.
func New(s *core.Service, a *api.API) *Web {
	w := &Web{S: s, API: a, Mark: &markup.Renderer{S: s}, cross: http.NewCrossOriginProtection(), profileTab: map[string]func(*Page, *core.User) (template.HTML, error){}}
	w.cross.AddTrustedOrigin(s.Cfg.Instance.URL)
	a.Markdown = w.Mark.For
	w.register()
	return w
}

// AddTab adds a tab to repositories.
func (w *Web) AddTab(t Tab) { w.tabs = append(w.tabs, t) }

// AddSettings adds a page to a settings menu: repo, org, user, admin or
// insights.
func (w *Web) AddSettings(where string, l Link) {
	switch where {
	case "repo":
		w.hooks.repoSettings = append(w.hooks.repoSettings, l)
	case "org":
		w.hooks.orgSettings = append(w.hooks.orgSettings, l)
	case "user":
		w.hooks.userSettings = append(w.hooks.userSettings, l)
	case "insights":
		w.hooks.insights = append(w.hooks.insights, l)
	case "admin":
		w.hooks.adminPages = append(w.hooks.adminPages, l)
	}
}

// Page is one request.
type Page struct {
	*Web
	W    http.ResponseWriter
	R    *http.Request
	Ctx  context.Context
	User *core.User

	Repo  *core.Repo
	Role  core.Level
	Org   *core.User // the account whose pages these are
	Base  string     // where comments go on pages without a repository
	Begin time.Time

	vals  map[string]string
	login bool // the page is part of signing in
	users map[int64]*core.User
	cache map[string]any
	nonce string
}

// Handle registers a page that anybody may ask for.
func (w *Web) Handle(method, pattern string, h Handler) { w.routes.Add(method, pattern, h) }

func (w *Web) get(pattern string, h Handler)  { w.Handle("GET", pattern, h) }
func (w *Web) post(pattern string, h Handler) { w.Handle("POST", pattern, h) }

// Signed wraps a page for people who are signed in.
func Signed(h Handler) Handler {
	return func(p *Page) error {
		if p.User == nil {
			return core.ErrLogin
		}
		return h(p)
	}
}

// Admin wraps a page for those who run the instance.
func Admin(h Handler) Handler {
	return Signed(func(p *Page) error {
		if !p.User.Admin {
			return core.ErrNotFound
		}
		return h(p)
	})
}

// InRepo registers a page below a repository.
func (w *Web) InRepo(method, pattern string, need core.Level, h Handler) {
	w.Handle(method, "/{owner}/{repo}"+pattern, func(p *Page) error {
		name := strings.TrimSuffix(p.V("repo"), ".git")
		r, err := w.S.Repo(p.Ctx, p.V("owner"), name, core.Read, "")
		if err != nil {
			return err
		}
		p.Repo, p.Org, p.Role = r, r.Owner, w.S.Role(p.Ctx, core.From(p.Ctx), r)
		if method == "GET" && (r.Name != p.V("repo") || r.Owner.Login != p.V("owner")) {
			// The old name of a repository, or other capitals.
			u := *p.R.URL
			u.Path = "/" + r.Full() + strings.TrimPrefix(u.Path, "/"+p.V("owner")+"/"+p.V("repo"))
			u.RawPath = ""
			http.Redirect(p.W, p.R, u.RequestURI(), http.StatusFound)
			return nil
		}
		if p.Role < need {
			if p.User == nil {
				return core.ErrLogin
			}
			if need >= core.Maintain && method == "GET" {
				return core.ErrNotFound
			}
			return core.ErrForbidden
		}
		return h(p)
	})
}

func (w *Web) rget(pattern string, h Handler) { w.InRepo("GET", pattern, core.Read, h) }

// rpost is for anybody who is signed in and can read; the work itself checks
// what else is needed.
func (w *Web) rpost(pattern string, h Handler) { w.InRepo("POST", pattern, core.Read, Signed(h)) }

// InOrg registers a page below an organisation. The role is "", "member" or
// "admin".
func (w *Web) InOrg(method, pattern, role string, h Handler) {
	w.Handle(method, "/orgs/{org}"+pattern, func(p *Page) error {
		o, err := w.S.Org(p.Ctx, p.V("org"))
		if err != nil {
			return err
		}
		p.Org = o
		if role != "" {
			if p.User == nil {
				return core.ErrLogin
			}
			if err := w.S.NeedOrg(p.Ctx, o, role, role == "admin"); err != nil {
				if method == "GET" {
					return core.ErrNotFound
				}
				return err
			}
		}
		return h(p)
	})
}

const cookieName = "forge_session"

func (w *Web) cookie(name, val string, age int) *http.Cookie {
	return &http.Cookie{Name: name, Value: val, Path: "/", MaxAge: age, HttpOnly: true, Secure: w.S.Cfg.Secure(), SameSite: http.SameSiteLaxMode}
}

// IP is the address of the client, seen through trusted proxies.
func (w *Web) IP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if slices.Contains(w.S.Cfg.HTTP.TrustedProxy, host) {
		l := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		for i := len(l) - 1; i >= 0; i-- {
			if x := strings.TrimSpace(l[i]); x != "" && !slices.Contains(w.S.Cfg.HTTP.TrustedProxy, x) {
				return x
			}
		}
	}
	return host
}

func (w *Web) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	p := &Page{Web: w, W: rw, R: r, Begin: time.Now(), users: map[int64]*core.User{}, cache: map[string]any{}}
	v := &core.Viewer{IP: w.IP(r)}
	if c, err := r.Cookie(cookieName); err == nil {
		if u, s, err := w.S.SessionUser(r.Context(), c.Value); err == nil {
			v.User, v.Session, p.User = u, s, u
		}
	}
	ctx := r.Context()
	if r.Method == "POST" {
		// Whoever closes the page right after pressing a button still wants
		// all of it done, and not half of it.
		ctx = context.WithoutCancel(ctx)
	}
	p.Ctx = core.With(ctx, v)
	if why := r.Header.Get("X-Allow-Secret"); why != "" && r.Method == "POST" {
		// They were asked about the credentials in this, see app.js.
		var err error
		if p.Ctx, err = core.PassSecrets(p.Ctx, why); err != nil {
			p.fail(err)
			return
		}
	}
	h := rw.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src * data: blob:; media-src * blob:; font-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	defer func() {
		if x := recover(); x != nil {
			if x == http.ErrAbortHandler {
				panic(x)
			}
			w.S.Log.Error("panic", "in", "web", "path", r.URL.Path, "error", x, "stack", string(debug.Stack()))
			p.fail(errors.New("panic"))
		}
	}()
	if err := w.cross.Check(r); err != nil && r.URL.Path != "/login/oauth/access_token" && r.URL.Path != "/login/device/code" {
		p.fail(core.Bad(403, "This request came from another site, so it was refused."))
		return
	}
	if r.Method == "POST" {
		r.Body = http.MaxBytesReader(rw, r.Body, int64(w.S.Cfg.Limits.UploadMB+1)<<20)
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	if len(path) > 1 && strings.HasSuffix(path, "/") {
		path = strings.TrimRight(path, "/")
	}
	segs := strings.Split(path, "/")
	for i, s := range segs {
		x, err := url.PathUnescape(s)
		if err != nil {
			p.fail(core.ErrNotFound)
			return
		}
		segs[i] = x
	}
	if len(segs) > 1 && r.URL.Query().Get("go-get") == "1" {
		if err := w.goGet(p, segs); err != nil {
			p.fail(err)
		}
		return
	}
	rt, vals := w.routes.Find(r.Method, segs)
	if rt == nil {
		p.fail(core.ErrNotFound)
		return
	}
	p.vals = map[string]string{}
	for i, n := range rt.Names {
		p.vals[n] = vals[i]
	}
	if w.S.Cfg.Instance.Private && p.User == nil && !open(rt.Pattern) {
		p.fail(core.ErrLogin)
		return
	}
	if err := rt.H(p); err != nil {
		p.fail(err)
	}
}

// open lists the pages of a private instance that work without signing in.
func open(pattern string) bool {
	for _, s := range []string{"/login", "/join", "/password", "/assets/", "/avatars/", "/account/verify/", "/emoji/", "/logo", "/manifest.webmanifest", "/robots.txt", "/invite/"} {
		if strings.HasPrefix(pattern, s) {
			return true
		}
	}
	return false
}

// V is a part of the path.
func (p *Page) V(name string) string { return p.vals[name] }

// N is a number in the path.
func (p *Page) N(name string) int64 { n, _ := strconv.ParseInt(p.vals[name], 10, 64); return n }

// Q is a parameter of the address.
func (p *Page) Q(name string) string { return strings.TrimSpace(p.R.URL.Query().Get(name)) }

// raw are the values of a field. What was typed counts more than what the
// address of the form says, which net/http puts first for forms with files.
func (p *Page) raw(name string) []string {
	p.R.FormValue(name) // reads the form
	if l, ok := p.R.PostForm[name]; ok {
		return l
	}
	return p.R.Form[name]
}

// Raw is a field of the form, just as it arrived.
func (p *Page) Raw(name string) string {
	if l := p.raw(name); len(l) > 0 {
		return l[0]
	}
	return ""
}

// F is a field of the form.
func (p *Page) F(name string) string { return strings.TrimSpace(p.Raw(name)) }

// Login is a field that holds the name of an account.
func (p *Page) Login(name string) string { return strings.TrimPrefix(p.F(name), "@") }

// Text is a field of the form as it was typed.
func (p *Page) Text(name string) string { return strings.ReplaceAll(p.Raw(name), "\r\n", "\n") }

// Fs are all values of a field.
func (p *Page) Fs(name string) []string { return p.raw(name) }

// FN is a number in the form.
func (p *Page) FN(name string) int64 { n, _ := strconv.ParseInt(p.F(name), 10, 64); return n }

// On reports whether a box of the form is ticked.
func (p *Page) On(name string) bool { s := p.F(name); return s != "" && s != "0" && s != "false" }

// Num is the page of a list that was asked for.
func (p *Page) Num() int {
	n, _ := strconv.Atoi(p.Q("page"))
	return max(1, n)
}

// wantsJSON says that the script asks and not the browser.
func (p *Page) wantsJSON() bool { return p.R.Header.Get("X-Requested-With") == "fetch" }

// JSON answers the script.
func (p *Page) JSON(code int, v any) error {
	p.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	p.W.Header().Set("Cache-Control", "no-store")
	p.W.WriteHeader(code)
	return json.NewEncoder(p.W).Encode(v)
}

// Go sends the browser to another page, with a message for it.
func (p *Page) Go(to string, msg ...string) error {
	if len(msg) == 0 {
		msg = p.said()
	}
	if len(msg) > 0 && msg[0] != "" {
		p.flash("ok", msg[0])
	}
	if p.wantsJSON() {
		return p.JSON(200, M{"to": to})
	}
	http.Redirect(p.W, p.R, to, http.StatusSeeOther)
	return nil
}

// said is what a page of settings answers when a change has no words of its
// own, so that nobody has to guess whether it was kept.
func (p *Page) said() []string {
	if u := p.R.URL.Path; p.R.Method != "POST" || !strings.Contains(u, "/settings/") && !strings.HasPrefix(u, "/admin/") {
		return nil
	}
	switch p.F("do") {
	case "remove", "delete":
		return []string{"Removed."}
	case "add":
		return []string{"Added."}
	}
	return []string{"Saved."}
}

// Back returns to where the form was.
func (p *Page) Back(msg ...string) error {
	to := p.F("return_to")
	if !local(to) {
		if to = p.referer(); to == "/" && p.Repo != nil {
			to = p.Path("")
		}
	}
	return p.Go(to, msg...)
}

// referer is the page on this instance that the browser comes from.
func (p *Page) referer() string {
	if u, err := url.Parse(p.R.Referer()); err == nil && u.Host == p.R.Host && local(u.RequestURI()) {
		return u.RequestURI()
	}
	return "/"
}

// local accepts only addresses on this instance.
func local(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "/\\") && !strings.ContainsAny(s, "\r\n\t")
}

func (p *Page) flash(kind, msg string) {
	b, _ := json.Marshal([2]string{kind, msg})
	http.SetCookie(p.W, p.cookie("forge_flash", base64.RawURLEncoding.EncodeToString(b), 60))
}

func (p *Page) takeFlash() *[2]string {
	c, err := p.R.Cookie("forge_flash")
	if err != nil {
		return nil
	}
	http.SetCookie(p.W, p.cookie("forge_flash", "", -1))
	b, _ := base64.RawURLEncoding.DecodeString(c.Value)
	var x [2]string
	if json.Unmarshal(b, &x) != nil {
		return nil
	}
	return &x
}

// Path is an address inside the repository.
func (p *Page) Path(format string, args ...any) string {
	if p.Repo == nil {
		return p.Base + fmt.Sprintf(format, args...)
	}
	return "/" + p.Repo.Full() + fmt.Sprintf(format, args...)
}

// Can asks for a role in the repository, and that it isn't archived.
func (p *Page) Can(level string) bool {
	l, _ := core.ParseLevel(level)
	return p.Repo != nil && p.User != nil && p.Role >= l && !p.Repo.Archived
}

// Is asks for a role, archived or not.
func (p *Page) Is(level string) bool {
	l, _ := core.ParseLevel(level)
	return p.Repo != nil && p.User != nil && p.Role >= l
}

// Off reports that a component is switched off.
func (p *Page) Off(name string) bool { return !p.S.Cfg.Components.Map()[name] }

// Held says that the viewer still has to confirm an address, see core.Held.
func (p *Page) Held() bool {
	return memo(p, "held", func() bool { return p.S.Held(p.Ctx, p.User) })
}

// U finds an account by ID, remembering it for the page.
func (p *Page) U(id int64) *core.User {
	if u := p.users[id]; u != nil {
		return u
	}
	u := p.S.UserByID(p.Ctx, id)
	p.users[id] = u
	return u
}

// MD renders a comment.
func (p *Page) MD(s string) template.HTML {
	return p.Mark.Markdown(p.Ctx, s, markup.Options{Repo: p.Repo, Breaks: true})
}

// MDTasks renders a text whose boxes can be ticked.
func (p *Page) MDTasks(s string, on bool) template.HTML {
	return p.Mark.Markdown(p.Ctx, s, markup.Options{Repo: p.Repo, Breaks: true, Tasks: on})
}

// MDDoc renders a text that isn't a comment, such as release notes.
func (p *Page) MDDoc(s string) template.HTML {
	return p.Mark.Markdown(p.Ctx, s, markup.Options{Repo: p.Repo})
}

// Line renders a line with links.
func (p *Page) Line(s string) template.HTML { return p.Mark.Line(p.Ctx, s, p.Repo) }

// Message renders a commit message.
func (p *Page) Message(s string) template.HTML { return p.Mark.Commit(p.Ctx, s, p.Repo) }

// Render writes a page.
func (p *Page) Render(name string, data M) error { return p.render(200, name, data) }

func (p *Page) render(code int, name string, data M) error {
	t, err := view(name, "layout")
	if err != nil {
		return err
	}
	if data == nil {
		data = M{}
	}
	data["P"] = p
	if data["Flash"] == nil {
		if f := p.takeFlash(); f != nil {
			data["Flash"] = f
		}
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return err
	}
	h := p.W.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	p.W.WriteHeader(code)
	if p.R.Method != "HEAD" {
		b.WriteTo(p.W)
	}
	return nil
}

// Partial writes a named piece of a page.
func (p *Page) Partial(page, name string, data M) error {
	t, err := view(page, name)
	if err != nil {
		return err
	}
	data["P"] = p
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return err
	}
	p.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	p.W.Header().Set("Cache-Control", "no-store")
	_, err = b.WriteTo(p.W)
	return err
}

// HTML draws part of a page for use inside another.
func (p *Page) HTML(page, name string, data M) (template.HTML, error) {
	t, err := view(page, name)
	if err != nil {
		return "", err
	}
	data["P"] = p
	var b strings.Builder
	err = t.Execute(&b, data)
	return template.HTML(b.String()), err
}

func (p *Page) fail(err error) {
	code := core.StatusOf(err)
	msg := err.Error()
	if e := (*renamed)(nil); errors.As(err, &e) {
		at := p.R.URL.Path
		if i := strings.LastIndex(at, e.rest); i > 0 && p.R.Method == "GET" && !p.wantsJSON() {
			u := *p.R.URL
			u.Path, u.RawPath = at[:i]+e.now+at[i+len(e.was):], ""
			http.Redirect(p.W, p.R, u.RequestURI(), http.StatusFound)
			return
		}
		code = 404
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		code, msg = 413, "That is bigger than this instance accepts."
	}
	if code == 500 {
		if p.Ctx.Err() != nil {
			return // the browser went away
		}
		p.S.Log.LogAttrs(p.Ctx, slog.LevelError, "page failed", slog.String("path", p.R.URL.Path), slog.Any("error", err))
		msg = "Something went wrong on the server. It was written to the log."
	}
	var e *core.Err
	sure := errors.As(err, &e) && e.Sure
	if e != nil {
		msg = strings.TrimSuffix(msg, e.More)
	}
	if p.User == nil && p.R.Method == "POST" && (errors.Is(err, core.ErrLogin) || errors.Is(err, core.ErrNotFound)) {
		// The page is from before the session ended.
		msg = "You aren't signed in any more. Sign in again in another tab, then come back and try once more. What you wrote is still here."
	}
	if p.wantsJSON() {
		m := M{"error": msg}
		if sure {
			m["sure"] = true // the script asks for it and then tries again
		}
		if e != nil && e.Secrets != nil {
			l := []M{} // the script asks whether they may stay
			for _, s := range e.Secrets {
				l = append(l, M{"name": s.Type.Name, "path": s.Path, "line": s.Line})
			}
			m["secrets"] = l
		}
		p.JSON(code, m)
		return
	}
	if sure && p.User != nil {
		to := p.R.URL.RequestURI()
		if p.R.Method != "GET" {
			to = p.referer()
		}
		http.Redirect(p.W, p.R, "/login/confirm?return_to="+url.QueryEscape(to), http.StatusSeeOther)
		return
	}
	if code == 401 && p.R.Method == "GET" {
		http.Redirect(p.W, p.R, "/login?return_to="+url.QueryEscape(p.R.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	d := M{"Code": code, "Msg": msg, "Title": map[int]string{404: "Nothing here", 403: "Not allowed", 500: "Something broke", 413: "Too big"}[code]}
	if d["Title"] == "" {
		d["Title"] = "That didn't work"
	}
	p.Repo, p.Org = nil, nil
	if err := p.render(code, "error", d); err != nil {
		p.S.Log.Error("error page", "error", err)
		http.Error(p.W, msg, code)
	}
}

// Name is the name of the instance.
func (p *Page) Name() string { return p.S.Cfg.Instance.Name }

// Version is the version of the software.
func (p *Page) Version() string { return brand.Version }

// Software is the name of the software.
func (p *Page) Software() string { return brand.Software }

// Theme is light, dark or empty for whatever the system uses.
func (p *Page) Theme() string {
	if p.User != nil {
		return p.User.Prefs.V.Theme
	}
	return ""
}

// Now is the time in seconds.
func (p *Page) Now() int64 { return time.Now().Unix() }

// Took is how long the page took.
func (p *Page) Took() string { return time.Since(p.Begin).Round(time.Millisecond).String() }

// Unread counts the notifications.
func (p *Page) Unread() int64 { return p.S.Unread(p.Ctx) + p.Elsewhere() }

// Elsewhere counts the news from other servers.
func (p *Page) Elsewhere() int64 {
	if p.FarNews == nil || p.User == nil {
		return 0
	}
	return memo(p, "elsewhere", func() int64 { return p.FarNews(p) })
}

// FarSource names the repository on another server that this is a copy of.
func (p *Page) FarSource() []string {
	if p.FarRepo == nil {
		return nil
	}
	if n, to := p.FarRepo(p); n != "" {
		return []string{n, to}
	}
	return nil
}

// Here reports whether the address starts with a path.
func (p *Page) Here(path string) bool {
	return p.R.URL.Path == path || strings.HasPrefix(p.R.URL.Path, strings.TrimSuffix(path, "/")+"/")
}

// With is the current address with one parameter changed.
func (p *Page) With(kv ...any) string {
	q := p.R.URL.Query()
	q.Del("page")
	for i := 0; i+1 < len(kv); i += 2 {
		k, v := fmt.Sprint(kv[i]), fmt.Sprint(kv[i+1])
		if v == "" {
			q.Del(k)
		} else {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return p.R.URL.EscapedPath()
	}
	return p.R.URL.EscapedPath() + "?" + q.Encode()
}

// Pager describes the pages of a list.
type Pager struct {
	Page, Per, Total int
	p                *Page
}

func (p *Page) pager(per, total int) *Pager { return &Pager{p.Num(), per, total, p} }

// Last is the number of the last page.
func (x *Pager) Last() int { return max(1, (x.Total+x.Per-1)/x.Per) }

// Link is the address of a page. Sums in a template are an int64, counters are
// an int; it takes both.
func (x *Pager) Link(n any) string { return x.p.With("page", n) }

// Nums are the pages to offer, with 0 for a gap.
func (x *Pager) Nums() []int {
	var out []int
	for i := 1; i <= x.Last(); i++ {
		if i <= 2 || i > x.Last()-2 || i >= x.Page-2 && i <= x.Page+2 {
			out = append(out, i)
		} else if out[len(out)-1] != 0 {
			out = append(out, 0)
		}
	}
	return out
}

// file sends a stored file.
func (p *Page) file(name, ctype string, size int64, body io.Reader, attach bool) error {
	h := p.W.Header()
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h.Set("Content-Type", ctype)
	if size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	d := "inline"
	if attach {
		d = "attachment"
	}
	h.Set("Content-Disposition", d+"; filename*=UTF-8''"+url.PathEscape(name))
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	if p.R.Method == "HEAD" {
		return nil
	}
	_, err := io.Copy(p.W, body)
	if err != nil {
		p.S.Log.Debug("download", "error", err)
	}
	return nil
}

// Pager is for pages that components add.
func (p *Page) Pager(per, total int) *Pager { return p.pager(per, total) }

// Send answers with a file.
func (p *Page) Send(name, ctype string, size int64, body io.Reader, attach bool) error {
	return p.file(name, ctype, size, body, attach)
}

// Count gives the numbers up to n.
func (p *Page) Count(n int64) []int64 {
	var l []int64
	for i := int64(1); i <= n; i++ {
		l = append(l, i)
	}
	return l
}

// Dur writes how many seconds something took.
func (p *Page) Dur(s int64) string {
	switch {
	case s < 1:
		return "a moment"
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, s%3600/60)
}
