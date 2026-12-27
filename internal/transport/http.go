// Package transport carries git over HTTP and SSH, and large files.
package transport

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
)

// HTTP serves git clients.
type HTTP struct{ S *core.Service }

// Credentials finds who a program signs in as, from a Basic or Bearer header.
func Credentials(ctx context.Context, s *core.Service, r *http.Request) (*core.Viewer, error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return &core.Viewer{}, nil
	}
	kind, rest, _ := strings.Cut(h, " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(kind) {
	case "bearer", "token":
		if strings.Count(rest, ".") == 2 {
			return s.ViewerByJWT(ctx, rest)
		}
		return s.ViewerByToken(ctx, rest)
	case "basic":
		u, p, ok := r.BasicAuth()
		if !ok {
			break
		}
		if core.LooksLikeToken(p) {
			return s.ViewerByToken(ctx, p)
		}
		if core.LooksLikeToken(u) {
			return s.ViewerByToken(ctx, u)
		}
		return nil, core.Bad(401, "Passwords don't work here. Use an access token in place of the password: %s/settings/tokens", s.Cfg.Instance.URL)
	}
	return nil, core.Bad(401, "Bad credentials")
}

// Match splits the path of a git request into the repository and the rest.
func Match(p string) (repo, rest string, ok bool) {
	for _, s := range []string{"/info/refs", "/git-upload-pack", "/git-receive-pack"} {
		if r, ok := strings.CutSuffix(p, s); ok {
			return strings.Trim(r, "/"), s[1:], true
		}
	}
	if r, x, ok := strings.Cut(p, "/info/lfs/"); ok {
		return strings.Trim(r, "/"), "info/lfs/" + x, true
	}
	return "", "", false
}

// target finds the repository that a path names and checks read access.
func target(ctx context.Context, s *core.Service, name string, write bool) (core.PushTarget, error) {
	var t core.PushTarget
	name = strings.TrimSuffix(strings.Trim(name, "/"), ".git")
	parts := strings.Split(name, "/")
	if len(parts) == 3 && parts[0] == "gist" {
		parts = []string{"gist", parts[2]}
	}
	if len(parts) == 2 && parts[0] == "gist" {
		x, err := s.Snippet(ctx, parts[1])
		if err != nil {
			return t, err
		}
		if write {
			if err := s.NeedSnippet(ctx, x); err != nil {
				return t, err
			}
			if err := s.NeedAddress(ctx); err != nil {
				return t, err
			}
		}
		t.Snippet = x
		return t, nil
	}
	if len(parts) != 2 {
		return t, core.ErrNotFound
	}
	n, wiki := strings.CutSuffix(parts[1], ".wiki")
	r, err := s.Repo(ctx, parts[0], n, core.Read, "contents")
	if err != nil {
		return t, err
	}
	t.Repo, t.Wiki = r, wiki
	if wiki {
		if write {
			err = s.NeedWiki(ctx, r)
		} else if !s.WikiOn(r) {
			err = core.ErrNotFound
		}
		if err == nil {
			_, err = s.Wiki(ctx, r, true)
		}
		return t, err
	}
	if write {
		if r.Archived {
			return t, core.Forbid("This repository was archived, so it is read-only.")
		}
		if r.Mirror.V != nil && !r.Mirror.V.Push {
			return t, core.Forbid("This repository follows another one and can't be pushed to.")
		}
		err = s.NeedPush(ctx, r, "")
	}
	return t, err
}

func (h *HTTP) fail(w http.ResponseWriter, r *http.Request, err error) {
	code := core.StatusOf(err)
	if (code == 404 || code == 403) && r.Header.Get("Authorization") == "" {
		code = 401 // the client may know somebody who can see it
	}
	if code == 401 {
		w.Header().Set("WWW-Authenticate", `Basic realm="`+strings.ReplaceAll(h.S.Cfg.Instance.Name, `"`, "'")+`"`)
	}
	msg := err.Error()
	if code >= 500 {
		h.S.Log.Error("git over http", "path", r.URL.Path, "error", err)
		msg = "Something went wrong on the server."
	}
	if code == 404 {
		msg = "Repository not found."
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	io.WriteString(w, msg+"\n")
}

// flusher passes output on as it comes, so progress shows up at once.
type flusher struct {
	w http.ResponseWriter
	f http.Flusher
}

func (f flusher) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if f.f != nil {
		f.f.Flush()
	}
	return n, err
}

func (h *HTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, rest, ok := Match(path.Clean(r.URL.Path))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var v *core.Viewer
	var err error
	if c, ok := strings.CutPrefix(r.Header.Get("Authorization"), "RemoteAuth "); ok {
		v, err = remoteAuth(r.Context(), h.S, name, c)
	} else {
		v, err = Credentials(r.Context(), h.S, r)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.IP = r.RemoteAddr
	ctx := core.With(r.Context(), v)
	if strings.HasPrefix(rest, "info/lfs/") {
		h.lfs(w, r.WithContext(ctx), name, strings.TrimPrefix(rest, "info/lfs/"))
		return
	}
	service := strings.TrimPrefix(rest, "git-")
	if rest == "info/refs" {
		service = strings.TrimPrefix(r.URL.Query().Get("service"), "git-")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(405)
			return
		}
	} else if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	if service != "upload-pack" && service != "receive-pack" {
		h.fail(w, r, core.Forbid("Please upgrade your git client. This server only speaks the smart protocol."))
		return
	}
	t, err := target(ctx, h.S, name, service == "receive-pack")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// A renamed repository still works, and tells the client its new name.
	if t.Repo != nil && !strings.EqualFold(t.Repo.Full(), strings.TrimSuffix(strings.TrimSuffix(name, ".git"), ".wiki")) && rest == "info/refs" {
		to := h.S.Cfg.Instance.URL + "/" + t.Repo.Full()
		if t.Wiki {
			to += ".wiki"
		}
		http.Redirect(w, r, to+".git/info/refs?"+r.URL.RawQuery, http.StatusMovedPermanently)
		return
	}
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
	w.Header().Set("Expires", "Fri, 01 Jan 1980 00:00:00 GMT")
	proto := r.Header.Get("Git-Protocol")
	if len(proto) > 256 || strings.ContainsAny(proto, "\x00\n") {
		proto = ""
	}
	run := h.S.UploadPack
	if service == "receive-pack" {
		run = h.S.ReceivePack
	}
	if rest == "info/refs" {
		w.Header().Set("Content-Type", "application/x-git-"+service+"-advertisement")
		if !(service == "upload-pack" && strings.Contains(proto, "version=2")) {
			io.WriteString(w, pkt("# service=git-"+service+"\n")+"0000")
		}
		if err := run(ctx, t, nil, w, io.Discard, proto, "--stateless-rpc", "--advertise-refs"); err != nil {
			h.S.Log.Warn("advertising refs", "repo", name, "error", err)
		}
		return
	}
	body := io.Reader(r.Body)
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			h.fail(w, r, core.Bad(400, "The request is damaged."))
			return
		}
		body = z
	}
	w.Header().Set("Content-Type", "application/x-git-"+service+"-result")
	f, _ := w.(http.Flusher)
	if err := run(ctx, t, body, flusher{w, f}, io.Discard, proto, "--stateless-rpc"); err != nil && ctx.Err() == nil {
		h.S.Log.Debug("git over http", "repo", name, "service", service, "error", err)
	}
}

func pkt(s string) string {
	const hex = "0123456789abcdef"
	n := len(s) + 4
	return string([]byte{hex[n>>12&15], hex[n>>8&15], hex[n>>4&15], hex[n&15]}) + s
}
