package ci

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// jobHost is what the built-in runner talks to, and what the HTTP side of
// other runners ends in.
type jobHost struct {
	c  *CI
	id int64
}

func (h *jobHost) job(ctx context.Context) (*core.Job, error) {
	return db.ByID[core.Job](ctx, h.c.S.DB, h.id)
}

func (h *jobHost) Sync(ctx context.Context, u *runner.Update) (runner.Reply, error) {
	return h.c.update(ctx, h.id, u)
}

func (c *CI) artifact(j *core.Job, a *core.Artifact) *runner.Artifact {
	r, err := c.S.RepoByID(context.Background(), a.RepoID)
	name := ""
	if err == nil {
		c.S.Owner(context.Background(), r)
		name = r.Full()
	}
	return &runner.Artifact{ID: a.ID, Name: a.Name, Size: a.Size, Sum: strings.TrimPrefix(a.Digest, "sha256:"), URL: fmt.Sprintf("%s/%s/actions/runs/%d/artifacts/%d", c.S.Cfg.Instance.URL, name, a.RunID, a.ID)}
}

func (h *jobHost) SaveArtifact(ctx context.Context, name string, days int, replace bool, _ int64, body io.Reader) (*runner.Artifact, error) {
	j, err := h.job(ctx)
	if err != nil {
		return nil, err
	}
	a, err := h.c.addArtifact(ctx, j, name, days, replace, body)
	if err != nil {
		return nil, err
	}
	return h.c.artifact(j, a), nil
}

func (h *jobHost) Artifacts(ctx context.Context, repo, run, token string) ([]runner.Artifact, error) {
	if repo != "" || run != "" {
		return (&runner.Remote{URL: h.c.url()}).Artifacts(ctx, repo, run, token)
	}
	j, err := h.job(ctx)
	if err != nil {
		return nil, err
	}
	l, err := h.c.artifactsOf(ctx, j.RunID)
	out := []runner.Artifact{}
	for _, a := range l {
		if !a.Expired {
			out = append(out, *h.c.artifact(j, a))
		}
	}
	return out, err
}

func (h *jobHost) OpenArtifact(ctx context.Context, repo, token string, id int64) (io.ReadCloser, error) {
	if repo != "" {
		return (&runner.Remote{URL: h.c.url()}).OpenArtifact(ctx, repo, token, id)
	}
	j, err := h.job(ctx)
	if err != nil {
		return nil, err
	}
	a, err := db.ByID[core.Artifact](ctx, h.c.S.DB, id)
	if err != nil || a.RunID != j.RunID || a.Expired {
		return nil, core.ErrNotFound
	}
	r, _, err := h.c.S.Blobs.Get(ctx, a.Blob)
	return r, err
}

func (h *jobHost) FindCache(ctx context.Context, keys []string, version string) (string, io.ReadCloser, error) {
	j, err := h.job(ctx)
	if err != nil {
		return "", nil, err
	}
	x, err := h.c.findCache(ctx, j, keys, version)
	if err != nil || x == nil {
		return "", nil, err
	}
	r, _, err := h.c.S.Blobs.Get(ctx, x.Blob)
	return x.Key, r, err
}

func (h *jobHost) SaveCache(ctx context.Context, key, version string, _ int64, body io.Reader) error {
	j, err := h.job(ctx)
	if err != nil {
		return err
	}
	return h.c.addCache(ctx, j, key, version, body)
}

func (h *jobHost) PublishPages(ctx context.Context, name string) (string, error) {
	c := h.c
	if c.Publish == nil {
		return "", core.Bad(404, "Sites are turned off on this server.")
	}
	j, err := h.job(ctx)
	if err != nil {
		return "", err
	}
	if j.Permissions.V["pages"] != "write" {
		return "", core.Forbid("The job needs the permission pages: write to publish a site.")
	}
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		return "", err
	}
	r, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		return "", err
	}
	a, err := db.One[core.Artifact](ctx, c.S.DB, "WHERE t.run_id=? AND t.name=? AND t.expired=0 ORDER BY t.id DESC", j.RunID, name)
	if err != nil {
		return "", core.Bad(404, "There is no artifact %s in this run.", name)
	}
	u, err := c.Publish(ctx, r, run, a)
	if err == nil {
		j.Data.V["env_url"] = u
		db.Save(ctx, c.S.DB, j, "data")
	}
	return u, err
}

var _ runner.Host = (*jobHost)(nil)

// ServeHTTP is what runners talk to, below /_ci.
func (c *CI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	err := c.serve(w, r)
	if err == nil {
		return
	}
	code := core.StatusOf(err)
	msg := err.Error()
	if code == 500 {
		c.log().Error("runner", "path", r.URL.Path, "error", err)
		msg = "internal error"
	}
	reply(w, code, M{"message": msg})
}

func reply(w http.ResponseWriter, code int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	return json.NewEncoder(w).Encode(v)
}

func bearer(r *http.Request) string {
	k, v, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(k, "bearer") {
		return ""
	}
	return strings.TrimSpace(v)
}

func read(r *http.Request, limit int64, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, limit))
	if err != nil {
		return core.Bad(400, "The request broke off.")
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return core.Bad(400, "Problems parsing JSON")
	}
	return nil
}

var errToken = core.Bad(401, "Bad credentials")

func (c *CI) serve(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/_ci"), "/")
	if s, ok := strings.CutPrefix(p, "oidc/"); ok {
		return c.serveOIDC(w, r, s)
	}
	if p == "runner" {
		return c.program(w, r)
	}
	if n, ok := strings.CutPrefix(p, "_apis/artifactcache/artifacts/"); ok && c.S.CheckSign("ci-cache", n, r.URL.Query().Get("sig")) {
		// The library fetches this address without a token.
		id, _ := strconv.ParseInt(n, 10, 64)
		x, err := db.ByID[core.Cache](ctx, c.S.DB, id)
		if err != nil {
			return core.ErrNotFound
		}
		return c.sendCache(w, r, &core.Job{RepoID: x.RepoID}, n)
	}
	tok := bearer(r)
	if tok == "" {
		return errToken
	}
	hash := core.HashToken(tok)
	switch p {
	case "register":
		return c.register(w, r, tok)
	case "next":
		x, err := db.One[core.Runner](ctx, c.S.DB, "WHERE t.token_hash=?", hash)
		if err != nil {
			return errToken
		}
		return c.next(w, r, x)
	case "leave":
		n, err := c.S.DB.Exec(ctx, "DELETE FROM runners WHERE token_hash=?", hash)
		if err != nil || n == 0 {
			return errToken
		}
		w.WriteHeader(204)
		return nil
	case "claim":
		j, err := c.launched(ctx, hash)
		if err != nil {
			return err
		}
		t, err := c.task(ctx, j)
		if err != nil {
			c.fail(ctx, j, err)
			return err
		}
		return reply(w, 200, t)
	}
	// Everything else is about the job that the token belongs to.
	j, err := db.One[core.Job](ctx, c.S.DB, "WHERE t.token_hash=? AND t.status='in_progress'", hash)
	if err != nil {
		return errToken
	}
	h := &jobHost{c, j.ID}
	if p == "idtoken" {
		return c.idToken(w, r, j)
	}
	if s, ok := strings.CutPrefix(p, "_apis/artifactcache/"); ok {
		return c.toolCache(w, r, j, s)
	}
	s, ok := strings.CutPrefix(p, "jobs/"+strconv.FormatInt(j.ID, 10))
	if !ok {
		return core.ErrNotFound
	}
	q := r.URL.Query()
	seg := strings.Split(strings.TrimPrefix(s, "/"), "/")
	switch key := r.Method + " " + seg[0]; {
	case key == "POST ":
		var u runner.Update
		if err := read(r, 64<<20, &u); err != nil {
			return err
		}
		a, err := h.Sync(ctx, &u)
		if err != nil {
			return err
		}
		return reply(w, 200, a)
	case key == "PUT artifacts":
		days, _ := strconv.Atoi(q.Get("days"))
		a, err := h.SaveArtifact(ctx, q.Get("name"), days, q.Get("replace") == "true", r.ContentLength, r.Body)
		if err != nil {
			return err
		}
		return reply(w, 200, a)
	case key == "GET artifacts" && len(seg) == 1:
		l, err := h.Artifacts(ctx, "", "", "")
		if err != nil {
			return err
		}
		return reply(w, 200, l)
	case key == "GET artifacts":
		id, _ := strconv.ParseInt(seg[1], 10, 64)
		b, err := h.OpenArtifact(ctx, "", "", id)
		if err != nil {
			return err
		}
		defer b.Close()
		w.Header().Set("Content-Type", "application/zip")
		_, err = io.Copy(w, b)
		return quietly(err)
	case key == "GET cache" && len(seg) == 1:
		x, err := c.findCache(ctx, j, q["key"], q.Get("version"))
		if err != nil {
			return err
		}
		if x == nil {
			return reply(w, 200, M{})
		}
		return reply(w, 200, M{"key": x.Key, "id": x.ID})
	case key == "GET cache":
		return c.sendCache(w, r, j, seg[1])
	case key == "PUT cache":
		if err := h.SaveCache(ctx, q.Get("key"), q.Get("version"), r.ContentLength, r.Body); err != nil {
			return err
		}
		w.WriteHeader(204)
		return nil
	case key == "POST pages":
		var in struct{ Artifact string }
		if err := read(r, 1<<20, &in); err != nil {
			return err
		}
		u, err := h.PublishPages(ctx, in.Artifact)
		if err != nil {
			return err
		}
		return reply(w, 200, M{"url": u})
	}
	return core.ErrNotFound
}

// quietly drops errors that only say that the other side has gone.
func quietly(error) error { return nil }

func (c *CI) sendCache(w http.ResponseWriter, r *http.Request, j *core.Job, id string) error {
	n, _ := strconv.ParseInt(id, 10, 64)
	x, err := db.ByID[core.Cache](r.Context(), c.S.DB, n)
	if err != nil || x.RepoID != j.RepoID {
		return core.ErrNotFound
	}
	b, _, err := c.S.Blobs.Get(r.Context(), x.Blob)
	if err != nil {
		return err
	}
	defer b.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, b)
	return nil
}

// program hands out the runner, for sandboxes that start empty.
func (c *CI) program(w http.ResponseWriter, r *http.Request) error {
	arch := r.URL.Query().Get("arch")
	arch = or(map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[arch], or(arch, runtime.GOARCH))
	goos := or(r.URL.Query().Get("os"), "linux")
	if strings.ContainsAny(arch+goos, "/\\.") {
		return core.ErrNotFound
	}
	f := filepath.Join(c.S.Cfg.Instance.Data, "ci", "runners", "merganser-"+goos+"-"+arch)
	if _, err := os.Stat(f); err != nil {
		if goos != runtime.GOOS || arch != runtime.GOARCH {
			return core.Bad(404, "This server has no runner for %s/%s. Put it at %s.", goos, arch, "ci/runners/merganser-"+goos+"-"+arch)
		}
		if f, err = os.Executable(); err != nil {
			return err
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, f)
	return nil
}

// Invite makes a token that a new runner registers with. The place has zero
// for both on the whole instance.
func (c *CI) Invite(ctx context.Context, p Place) (string, int64, error) {
	t := "mgr_" + core.RandToken(40)
	b, _ := json.Marshal(p)
	return t, db.Now() + 3600, c.S.Set(ctx, "ci-invite:"+core.HashToken(t), string(b), time.Hour)
}

func (c *CI) register(w http.ResponseWriter, r *http.Request, tok string) error {
	ctx := r.Context()
	s := c.S.Get(ctx, "ci-invite:"+core.HashToken(tok))
	if s == "" {
		return errToken
	}
	var p Place
	json.Unmarshal([]byte(s), &p)
	var in runner.Info
	if err := read(r, 1<<20, &in); err != nil {
		return err
	}
	x, t, err := c.addRunner(ctx, p, in)
	if err != nil {
		return err
	}
	return reply(w, 201, M{"id": x.ID, "token": t, "name": x.Name})
}

func (c *CI) addRunner(ctx context.Context, p Place, in runner.Info) (*core.Runner, string, error) {
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" || len(in.Name) > 64 {
		return nil, "", core.Bad(422, "A runner needs a name of up to 64 letters.")
	}
	if len(in.Labels) > 100 {
		return nil, "", core.Bad(422, "A runner can have 100 labels.")
	}
	l := []string{"self-hosted"}
	for _, s := range append([]string{in.OS, in.Arch}, in.Labels...) {
		if s = strings.TrimSpace(s); s != "" && !slices.ContainsFunc(l, func(x string) bool { return strings.EqualFold(x, s) }) {
			l = append(l, s)
		}
	}
	t := "mgr_" + core.RandToken(40)
	// A runner that comes back under its name takes its old place.
	c.S.DB.Exec(ctx, "DELETE FROM runners WHERE owner_id=? AND repo_id=? AND name=?", p.Owner, p.Repo, in.Name)
	x := &core.Runner{OwnerID: p.Owner, RepoID: p.Repo, Name: in.Name, OS: strings.ToLower(in.OS), Arch: in.Arch, Version: in.Version, Labels: core.Strings{V: l}, TokenHash: core.HashToken(t), Ephemeral: in.Ephemeral, SeenAt: db.Now(), CreatedAt: db.Now()}
	return x, t, db.Insert(ctx, c.S.DB, x)
}

// fits reports whether a machine has all the labels that a job asks for.
func fits(want, have []string) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h string) bool { return strings.EqualFold(h, w) }) {
			return false
		}
	}
	return true
}

// serves reports whether a runner takes jobs of a repository.
func serves(x *core.Runner, repo, owner int64) bool {
	return x.RepoID == 0 && x.OwnerID == 0 || x.RepoID == repo || x.RepoID == 0 && x.OwnerID == owner
}

// next waits for a job that the runner can do.
func (c *CI) next(w http.ResponseWriter, r *http.Request, x *core.Runner) error {
	ctx := r.Context()
	end := time.After(45 * time.Second)
	for {
		news := c.waitNews()
		x.SeenAt = db.Now()
		db.Save(ctx, c.S.DB, x, "seen_at")
		q, args := "WHERE t.status='queued' AND t.launched_at=0", []any{}
		if x.RepoID != 0 {
			q += " AND t.repo_id=?"
			args = append(args, x.RepoID)
		} else if x.OwnerID != 0 {
			q += " AND t.repo_id IN (SELECT id FROM repos WHERE owner_id=?)"
			args = append(args, x.OwnerID)
		}
		l, err := db.Many[core.Job](ctx, c.S.DB, q+" ORDER BY t.id LIMIT 500", args...)
		if err != nil {
			return err
		}
		for _, j := range l {
			if !fits(j.Labels.V, x.Labels.V) || !c.claim(ctx, j, x.ID, x.Name, "runner") {
				continue
			}
			c.S.DB.Exec(ctx, "UPDATE runners SET busy=1 WHERE id=?", x.ID)
			t, err := c.task(ctx, j)
			if err != nil {
				c.fail(ctx, j, err)
				continue
			}
			return reply(w, 200, t)
		}
		select {
		case <-news:
		case <-time.After(15 * time.Second):
		case <-end:
			w.WriteHeader(204)
			return nil
		case <-ctx.Done():
			return nil
		case <-c.ctx.Done():
			w.WriteHeader(204)
			return nil
		}
	}
}

// fail ends a job that couldn't be handed out.
func (c *CI) fail(ctx context.Context, j *core.Job, err error) {
	c.log().Warn("job", "id", j.ID, "error", err)
	j.Data.V["error"] = err.Error()
	c.end(context.WithoutCancel(ctx), j, "failure")
}

// toolCache speaks the protocol that the cache library of actions uses with
// servers of one's own.
func (c *CI) toolCache(w http.ResponseWriter, r *http.Request, j *core.Job, p string) error {
	ctx := r.Context()
	q := r.URL.Query()
	dir := filepath.Join(c.S.Cfg.Instance.Data, "ci", "uploads")
	switch {
	case r.Method == "GET" && p == "cache":
		x, err := c.findCache(ctx, j, strings.Split(q.Get("keys"), ","), q.Get("version"))
		if err != nil {
			return err
		}
		if x == nil {
			w.WriteHeader(204)
			return nil
		}
		u := fmt.Sprintf("%s/_ci/_apis/artifactcache/artifacts/%d", c.url(), x.ID)
		return reply(w, 200, M{"cacheKey": x.Key, "scope": x.Ref, "archiveLocation": u + "?sig=" + c.S.Sign("ci-cache", fmt.Sprint(x.ID), time.Hour), "cacheVersion": x.Version, "creationTime": core.ISO(x.CreatedAt)})
	case r.Method == "POST" && p == "caches":
		var in struct{ Key, Version string }
		if err := read(r, 1<<20, &in); err != nil {
			return err
		}
		run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
		if err != nil {
			return err
		}
		if c.S.DB.Has(ctx, "SELECT 1 FROM caches WHERE repo_id=? AND ref=? AND key=? AND version=?", j.RepoID, run.Ref, in.Key, in.Version) {
			return core.Bad(409, "Cache already exists")
		}
		id := time.Now().UnixNano() / 1000
		b, _ := json.Marshal(in)
		if err := c.S.Set(ctx, fmt.Sprintf("ci-upload:%d:%d", j.ID, id), string(b), 6*time.Hour); err != nil {
			return err
		}
		return reply(w, 201, M{"cacheId": id})
	}
	n, ok := strings.CutPrefix(p, "caches/")
	id, err := strconv.ParseInt(n, 10, 64)
	if !ok || err != nil {
		return core.ErrNotFound
	}
	k := fmt.Sprintf("ci-upload:%d:%d", j.ID, id)
	s := c.S.Get(ctx, k)
	if s == "" {
		return core.ErrNotFound
	}
	f := filepath.Join(dir, fmt.Sprintf("%d-%d", j.ID, id))
	switch r.Method {
	case "PATCH":
		var from, to int64
		if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/", &from, &to); err != nil || to < from || to > int64(max(1, c.S.Cfg.CI.CacheMegabytes))<<20 {
			return core.Bad(400, "Content-Range is needed")
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		x, err := os.OpenFile(f, os.O_CREATE|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		defer x.Close()
		_, err = io.Copy(io.NewOffsetWriter(x, from), io.LimitReader(r.Body, to-from+1))
		if err != nil {
			return err
		}
	case "POST":
		var in struct{ Key, Version string }
		json.Unmarshal([]byte(s), &in)
		x, err := os.Open(f)
		if err != nil {
			return err
		}
		defer os.Remove(f)
		defer x.Close()
		c.S.Take(ctx, k)
		if err := c.addCache(ctx, j, in.Key, in.Version, x); err != nil {
			return err
		}
	default:
		return core.ErrNotFound
	}
	w.WriteHeader(204)
	return nil
}
