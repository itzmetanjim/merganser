package sites

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// types are kinds of files that the system may not know.
var types = map[string]string{".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8", ".json": "application/json", ".map": "application/json", ".svg": "image/svg+xml", ".xml": "text/xml; charset=utf-8", ".txt": "text/plain; charset=utf-8", ".md": "text/markdown; charset=utf-8", ".wasm": "application/wasm", ".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf", ".webmanifest": "application/manifest+json", ".webp": "image/webp", ".avif": "image/avif", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".ico": "image/x-icon", ".pdf": "application/pdf", ".mp4": "video/mp4", ".webm": "video/webm", ".mp3": "audio/mpeg", ".rss": "application/rss+xml", ".atom": "application/atom+xml"}

func host(s string) string {
	if i := strings.LastIndexByte(s, ':'); i > 0 && !strings.HasSuffix(s, "]") {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

// Host answers for names that belong to sites.
func (x *Sites) Host(name string) http.Handler {
	name = host(name)
	d := strings.ToLower(x.S.Cfg.Pages.Domain)
	if i := strings.IndexByte(d, ':'); i > 0 {
		d = d[:i]
	}
	if owner, ok := strings.CutSuffix(name, "."+d); d != "" && ok {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { x.owner(w, r, owner, "/") })
	}
	if s, err := db.One[Site](context.Background(), x.S.DB, "WHERE t.domain=?", name); err == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { x.serve(w, r, s, "/") })
	}
	if w, ok := strings.CutPrefix(name, "www."); ok {
		if s, err := db.One[Site](context.Background(), x.S.DB, "WHERE t.domain=?", w); err == nil {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, x.at(s.Domain)+r.URL.RequestURI(), http.StatusMovedPermanently)
			})
		}
	}
	return nil
}

// ServeHTTP is for the extra port, where the first part of the path is the
// owner.
func (x *Sites) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h := x.Host(r.Host); h != nil {
		h.ServeHTTP(w, r)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	owner, _, slash := strings.Cut(p, "/")
	if owner == "" {
		nothing(w, r)
		return
	}
	if !slash {
		http.Redirect(w, r, "/"+owner+"/", http.StatusMovedPermanently)
		return
	}
	x.owner(w, r, owner, "/"+owner+"/")
}

// owner picks among the sites of an account: one of a repository, or the
// account's own.
func (x *Sites) owner(w http.ResponseWriter, r *http.Request, owner, base string) {
	ctx := core.With(r.Context(), &core.Viewer{})
	u, err := x.S.UserByLogin(ctx, owner)
	if err != nil {
		nothing(w, r)
		return
	}
	find := func(name string) *Site {
		s, err := db.One[Site](ctx, x.S.DB, "JOIN repos p ON p.id=t.repo_id WHERE p.owner_id=? AND p.lower_name=?", u.ID, strings.ToLower(name))
		if err != nil {
			return nil
		}
		return s
	}
	rest := strings.TrimPrefix(r.URL.Path, base)
	name, _, slash := strings.Cut(rest, "/")
	if name != "" {
		if s := find(name); s != nil {
			if s.Domain != "" {
				http.Redirect(w, r, x.at(s.Domain)+"/"+strings.TrimPrefix(strings.TrimPrefix(rest, name), "/"), http.StatusMovedPermanently)
				return
			}
			if !slash {
				http.Redirect(w, r, base+name+"/", http.StatusMovedPermanently)
				return
			}
			x.serve(w, r, s, base+name+"/")
			return
		}
	}
	l := strings.ToLower(u.Login)
	for _, n := range []string{l + "." + x.S.Cfg.Pages.Domain, l + ".pages", l + ".github.io"} {
		if s := find(n); s != nil {
			x.serve(w, r, s, base)
			return
		}
	}
	nothing(w, r)
}

func page(w http.ResponseWriter, r *http.Request, code int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if r.Method != "HEAD" {
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title><style>:root{color-scheme:light dark}body{font:17px/1.6 ui-sans-serif,system-ui,sans-serif;max-width:34rem;margin:18vh auto;padding:0 1.25rem}h1{font-size:1.5rem;margin:0 0 .3em}</style><h1>%s</h1><p>%s</p>`, title, title, text)
	}
}

func nothing(w http.ResponseWriter, r *http.Request) {
	page(w, r, 404, "Nothing here", "There is no site at this address.")
}

const cookie = "forge_site"

// may reports whether somebody can see a site that isn't for everybody. When
// that isn't known yet, the browser takes a turn at the instance to find out.
func (x *Sites) may(w http.ResponseWriter, r *http.Request, s *Site, base string) bool {
	if s.Public {
		return true
	}
	id := fmt.Sprintf("%d@%s", s.RepoID, host(r.Host))
	if t := r.URL.Query().Get("_forge_enter"); t != "" {
		user, code, _ := strings.Cut(t, ".")
		if x.S.CheckSign("site-enter", id+"|"+user, code) {
			http.SetCookie(w, &http.Cookie{Name: cookie, Value: user + "." + x.S.Sign("site-cookie", id+"|"+user, 12*time.Hour), Path: base, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: x.S.Cfg.Secure()})
			q := r.URL.Query()
			q.Del("_forge_enter")
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusFound)
			return false
		}
	}
	for _, c := range r.CookiesNamed(cookie) {
		user, code, _ := strings.Cut(c.Value, ".")
		if x.S.CheckSign("site-cookie", id+"|"+user, code) {
			// What somebody may read can have changed since.
			var n int64
			fmt.Sscan(user, &n)
			repo, err := x.S.RepoByID(r.Context(), s.RepoID)
			if u := x.S.UserByID(r.Context(), n); err == nil && u != nil && u.ID == n && x.S.UserRole(r.Context(), u, repo) >= core.Read {
				return true
			}
			nothing(w, r)
			return false
		}
	}
	scheme := "http"
	if x.S.Cfg.Secure() {
		scheme = "https"
	}
	http.Redirect(w, r, x.S.Cfg.Instance.URL+"/_sites/enter?"+url.Values{"to": {scheme + "://" + r.Host + r.URL.RequestURI()}, "repo": {fmt.Sprint(s.RepoID)}}.Encode(), http.StatusFound)
	return false
}

func (x *Sites) serve(w http.ResponseWriter, r *http.Request, s *Site, base string) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		page(w, r, 405, "That doesn't work here", "A site can only be read.")
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path == "/.well-known/forge-site" {
		h.Set("X-Forge-Site", fmt.Sprint(s.RepoID))
		w.WriteHeader(204)
		return
	}
	if s.Dir == "" {
		page(w, r, 404, "Not there yet", "This site is waiting for its first version.")
		return
	}
	if !x.may(w, r, s, base) {
		return
	}
	dir, err := x.unpacked(r.Context(), s.Dir)
	if err != nil {
		x.S.Log.Error("site", "repo", s.RepoID, "error", err)
		page(w, r, 500, "Something went wrong", "The site can't be shown right now.")
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		page(w, r, 500, "Something went wrong", "The site can't be shown right now.")
		return
	}
	defer root.Close()
	name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, strings.TrimSuffix(base, "/"))), "/")
	send := func(n string, code int) bool {
		f, err := root.Open(n)
		if err != nil {
			return false
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return false
		}
		ext := strings.ToLower(path.Ext(n))
		t := types[ext]
		if t == "" {
			t = mime.TypeByExtension(ext)
		}
		if t == "" {
			t = "application/octet-stream"
		}
		h.Set("Content-Type", t)
		if code != 200 {
			h.Set("Cache-Control", "no-store")
			w.WriteHeader(code)
			if r.Method != "HEAD" {
				b := make([]byte, 32<<10)
				for {
					k, err := f.Read(b)
					w.Write(b[:k])
					if err != nil {
						break
					}
				}
			}
			return true
		}
		if s.Public {
			h.Set("Cache-Control", "public, max-age=60")
			h.Set("Access-Control-Allow-Origin", "*")
		} else {
			h.Set("Cache-Control", "private, no-cache")
		}
		h.Set("ETag", fmt.Sprintf(`"%s-%x"`, s.Dir[max(0, len(s.Dir)-12):], st.Size()))
		http.ServeContent(w, r, "", time.Unix(s.UpdatedAt, 0), f)
		return true
	}
	if name == "" {
		name = "."
	}
	if st, err := root.Stat(name); err == nil && st.IsDir() {
		if !strings.HasSuffix(r.URL.Path, "/") {
			u := url.URL{Path: r.URL.Path + "/", RawQuery: r.URL.RawQuery}
			http.Redirect(w, r, u.RequestURI(), http.StatusMovedPermanently)
			return
		}
		if send(path.Join(name, "index.html"), 200) {
			return
		}
	} else if err == nil || !errors.Is(err, fs.ErrNotExist) {
		if send(name, 200) {
			return
		}
	} else if send(name+".html", 200) {
		return
	}
	if !send("404.html", 404) {
		page(w, r, 404, "Page not found", "This site has no page at this address.")
	}
}
