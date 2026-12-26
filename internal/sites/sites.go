// Package sites puts the sites of repositories on the web.
//
// A site comes from a branch, or from an artifact that a workflow made. It is
// kept as one archive, which is unpacked next to the server when somebody asks
// for it. Sites are never served under the address of the instance itself, as
// their scripts could then act for whoever is signed in.
package sites

import (
	"archive/tar"
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
	"github.com/itzmetanjim/merganser/internal/web"
)

type M = map[string]any

// Site is what a repository has on the web.
type Site struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	Source    string `db:"source"` // branch or workflow
	Branch    string `db:"branch"`
	Path      string `db:"path"` // / or /docs
	Domain    string `db:"domain"`
	HTTPS     bool   `db:"https"`
	Public    bool   `db:"public"`
	Dir       string `db:"dir"` // the archive
	CommitID  string `db:"commit_id"`
	Status    string `db:"status"` // empty, queued, building, built or errored
	Error     string `db:"error"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

// Table names the table.
func (Site) Table() string { return "sites" }

// Build is one time that a site was put together.
type Build struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	CommitID  string `db:"commit_id"`
	PusherID  int64  `db:"pusher_id"`
	Status    string `db:"status"`
	Error     string `db:"error"`
	Took      int64  `db:"duration"` // milliseconds
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

// Table names the table.
func (Build) Table() string { return "site_builds" }

// Sites is the component.
type Sites struct {
	S    *core.Service
	A    *api.API
	Web  *web.Web
	Mark *markup.Renderer

	mu    sync.Mutex
	ready map[string]string // archive to directory
}

// Most is how big a site may be, in bytes and in files.
const (
	Most      = 1 << 30
	mostFiles = 100000
)

// New connects the component to an instance.
func New(s *core.Service, a *api.API, w *web.Web) *Sites {
	x := &Sites{S: s, A: a, Web: w, Mark: &markup.Renderer{S: s}, ready: map[string]string{}}
	s.On(x.event)
	s.Handle("site-build", x.buildTask)
	x.rest()
	x.pages()
	return x
}

// On reports whether the instance has a place for sites.
func (x *Sites) On() bool { c := x.S.Cfg.Pages; return c.Domain != "" || c.Listen != "" }

// Of finds the site of a repository.
func (x *Sites) Of(ctx context.Context, repoID int64) (*Site, error) {
	s, err := db.One[Site](ctx, x.S.DB, "WHERE t.repo_id=?", repoID)
	if errors.Is(err, db.ErrNotFound) {
		return nil, core.ErrNotFound
	}
	return s, err
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// base is the address of all sites of an owner, or of the extra port.
func (x *Sites) base(owner string) string {
	c := x.S.Cfg.Pages
	u, _ := url.Parse(x.S.Cfg.Instance.URL)
	if c.Domain != "" {
		if u.Port() != "" && !strings.Contains(c.Domain, ":") {
			return u.Scheme + "://" + strings.ToLower(owner) + "." + c.Domain + ":" + u.Port()
		}
		return u.Scheme + "://" + strings.ToLower(owner) + "." + c.Domain
	}
	if c.URL != "" {
		return strings.TrimSuffix(c.URL, "/") + "/" + owner
	}
	_, port, _ := net.SplitHostPort(c.Listen)
	return "http://" + net.JoinHostPort(u.Hostname(), port) + "/" + owner
}

// at is the address of a domain that leads to this server, which is on the same
// port as the instance.
func (x *Sites) at(domain string) string {
	u, _ := url.Parse(x.S.Cfg.Instance.URL)
	if u.Port() != "" {
		domain += ":" + u.Port()
	}
	return u.Scheme + "://" + domain
}

// isHome reports whether a repository is the site of the account itself. The
// name that a repository had before it moved here works too.
func (x *Sites) isHome(r *core.Repo) bool {
	n, o := strings.ToLower(r.Name), strings.ToLower(r.Owner.Login)
	return n == o+".github.io" || x.S.Cfg.Pages.Domain != "" && n == o+"."+strings.ToLower(x.S.Cfg.Pages.Domain) || n == o+".pages"
}

// URL is where a site is, with a slash at the end.
func (x *Sites) URL(ctx context.Context, r *core.Repo, s *Site) string {
	x.S.Owner(ctx, r)
	if s != nil && s.Domain != "" {
		return x.at(s.Domain) + "/"
	}
	b := x.base(r.Owner.Login) + "/"
	if !x.isHome(r) {
		b += r.Name + "/"
	}
	return b
}

// SiteURL is for workflows that want to know.
func (x *Sites) SiteURL(ctx context.Context, r *core.Repo) string {
	s, _ := x.Of(ctx, r.ID)
	return strings.TrimSuffix(x.URL(ctx, r, s), "/")
}

var reHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{1,62}$`)

func (x *Sites) checkDomain(ctx context.Context, repoID int64, d string) (string, error) {
	d = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
	if d == "" {
		return "", nil
	}
	own := strings.ToLower(x.S.Cfg.Hostname())
	p := strings.ToLower(x.S.Cfg.Pages.Domain)
	if !reHost.MatchString(d) || d == own || strings.HasSuffix(d, "."+own) || p != "" && (d == p || strings.HasSuffix(d, "."+p)) {
		return "", core.Bad(422, "%q can't be the domain of a site.", d)
	}
	if x.S.DB.Has(ctx, "SELECT 1 FROM sites WHERE domain=? AND repo_id<>?", d, repoID) {
		return "", core.Bad(422, "Another site has the domain %s already.", d)
	}
	return d, nil
}

// Begin publishes a folder of the main branch.
func (x *Sites) Begin(ctx context.Context, r *core.Repo, dir string) error {
	s := &Site{Source: "branch", Branch: r.Branch, Path: dir, HTTPS: true, Public: !r.Private()}
	if err := x.Save(ctx, r, s); err != nil {
		return err
	}
	_, err := x.Rebuild(ctx, r, s, core.From(ctx).ID())
	return err
}

// Save makes or changes a site.
func (x *Sites) Save(ctx context.Context, r *core.Repo, s *Site) error {
	if err := x.S.Need(ctx, r, core.Admin, "pages"); err != nil {
		return err
	}
	if !x.On() {
		return core.Bad(422, "Sites have no place on this server yet. Whoever runs it has to set pages.domain or pages.listen.")
	}
	var err error
	if s.Domain, err = x.checkDomain(ctx, r.ID, s.Domain); err != nil {
		return err
	}
	switch s.Source {
	case "workflow":
	case "branch":
		if s.Path = "/" + strings.Trim(s.Path, "/"); s.Path != "/" && s.Path != "/docs" {
			return core.Bad(422, "A site comes from / or from /docs.")
		}
		if _, err := x.S.Git(r).Branch(s.Branch); err != nil {
			return core.Bad(422, "There is no branch %q.", s.Branch)
		}
	default:
		return core.Bad(422, "A site comes from a branch or from a workflow.")
	}
	s.RepoID, s.UpdatedAt = r.ID, db.Now()
	if s.ID == 0 {
		s.CreatedAt = db.Now()
		if err := db.Insert(ctx, x.S.DB, s); err != nil {
			return err
		}
	} else if err := db.Save(ctx, x.S.DB, s); err != nil {
		return err
	}
	x.S.Audit(ctx, 0, r.ID, "site.update", M{"source": s.Source, "domain": s.Domain, "public": s.Public})
	return nil
}

// Drop takes a site off the web.
func (x *Sites) Drop(ctx context.Context, r *core.Repo) error {
	if err := x.S.Need(ctx, r, core.Admin, "pages"); err != nil {
		return err
	}
	s, err := x.Of(ctx, r.ID)
	if err != nil {
		return err
	}
	if _, err := x.S.DB.Exec(ctx, "DELETE FROM sites WHERE id=?", s.ID); err != nil {
		return err
	}
	x.S.DB.Exec(ctx, "DELETE FROM site_builds WHERE repo_id=?", r.ID)
	x.forget(ctx, s.Dir)
	x.S.Audit(ctx, 0, r.ID, "site.remove", M{})
	return nil
}

func (x *Sites) forget(ctx context.Context, key string) {
	if key == "" {
		return
	}
	x.S.Blobs.Delete(ctx, key)
	x.mu.Lock()
	dir := x.ready[key]
	delete(x.ready, key)
	x.mu.Unlock()
	if dir != "" {
		// Somebody may be reading a file still.
		time.AfterFunc(time.Minute, func() { os.RemoveAll(dir) })
	}
}

func (x *Sites) event(ctx context.Context, e *core.Event) {
	switch {
	case e.Name == "push" && e.Push != nil && e.Repo != nil && !e.Push.Deleted():
		s, err := x.Of(ctx, e.Repo.ID)
		if err != nil || s.Source != "branch" || e.Push.Ref != "refs/heads/"+s.Branch {
			return
		}
		var who int64
		if e.Sender != nil {
			who = e.Sender.ID
		}
		if _, err := x.Rebuild(ctx, e.Repo, s, who); err != nil {
			x.S.Log.Error("site", "repo", e.Repo.Full(), "error", err)
		}
	case e.Name == "repository" && e.Action == "deleted" && e.Repo != nil:
		if s, err := x.Of(ctx, e.Repo.ID); err == nil {
			x.S.DB.Exec(ctx, "DELETE FROM sites WHERE id=?", s.ID)
			x.S.DB.Exec(ctx, "DELETE FROM site_builds WHERE repo_id=?", s.RepoID)
			x.forget(ctx, s.Dir)
		}
	}
}

// Rebuild puts the site together again from its branch.
func (x *Sites) Rebuild(ctx context.Context, r *core.Repo, s *Site, who int64) (*Build, error) {
	if s.Source != "branch" {
		return nil, core.Bad(422, "This site comes from a workflow.")
	}
	head, err := x.S.Git(r).Branch(s.Branch)
	if err != nil {
		return nil, core.Bad(422, "There is no branch %q.", s.Branch)
	}
	b := &Build{RepoID: r.ID, CommitID: head, PusherID: who, Status: "queued", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if err := db.Insert(ctx, x.S.DB, b); err != nil {
		return nil, err
	}
	if s.Status = "queued"; s.Dir != "" {
		s.Status = "building"
	}
	db.Save(ctx, x.S.DB, s, "status")
	return b, x.S.Later(ctx, "site-build", fmt.Sprint(r.ID), r.ID, 0)
}

func (x *Sites) buildTask(ctx context.Context, t *core.Task) error {
	var id int64
	fmt.Sscan(t.Payload, &id)
	defer x.S.Lock(fmt.Sprintf("site:%d", id))()
	r, err := x.S.RepoByID(ctx, id)
	if err != nil {
		return nil
	}
	s, err := x.Of(ctx, id)
	if err != nil || s.Source != "branch" {
		return nil
	}
	b, err := db.One[Build](ctx, x.S.DB, "WHERE t.repo_id=? AND t.status='queued' ORDER BY t.id DESC", id)
	if err != nil {
		return nil
	}
	x.S.DB.Exec(ctx, "UPDATE site_builds SET status='errored', error='A newer push came in between.' WHERE repo_id=? AND status='queued' AND id<?", id, b.ID)
	begin := time.Now()
	x.S.Owner(ctx, r)
	key, bad := x.fromBranch(ctx, r, s, b.CommitID)
	b.Took, b.Status, b.UpdatedAt = time.Since(begin).Milliseconds(), "built", db.Now()
	if bad != nil {
		if core.StatusOf(bad) == 500 {
			x.S.Log.Error("site", "repo", r.Full(), "error", bad)
			bad = errors.New("Something went wrong on the server.")
		}
		b.Status, b.Error = "errored", bad.Error()
	}
	if err := db.Save(ctx, x.S.DB, b); err != nil {
		return err
	}
	if bad != nil {
		s.Status, s.Error = "errored", bad.Error()
		err = db.Save(ctx, x.S.DB, s, "status", "error")
	} else {
		err = x.replace(ctx, s, key, b.CommitID)
	}
	if err != nil {
		return err
	}
	who := x.S.UserByID(ctx, b.PusherID)
	if who == nil {
		who = r.Owner
	}
	y := api.Renderer(core.As(ctx, r.Owner), x.S)
	x.S.Emit(ctx, &core.Event{Name: "page_build", Repo: r, Sender: who, Extra: M{"id": b.ID, "build": x.buildJSON(y, r, b)}})
	return nil
}

// replace puts a new archive in the place of the old one.
func (x *Sites) replace(ctx context.Context, s *Site, key, commit string) error {
	old := s.Dir
	s.Dir, s.CommitID, s.Status, s.Error, s.UpdatedAt = key, commit, "built", "", db.Now()
	if err := db.Save(ctx, x.S.DB, s, "dir", "commit_id", "status", "error", "updated_at"); err != nil {
		return err
	}
	x.forget(ctx, old)
	return nil
}

// box collects the files of a site into an archive.
type box struct {
	z    *zip.Writer
	size int64
	n    int
	have map[string]bool
}

func (b *box) add(name string, r io.Reader) error {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" || b.have[name] {
		return nil
	}
	b.have[name] = true
	if b.n++; b.n > mostFiles {
		return core.Bad(422, "A site can have %d files.", mostFiles)
	}
	w, err := b.z.Create(name)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(r, Most-b.size+1))
	if b.size += n; b.size > Most {
		return core.Bad(422, "A site can have %d MB.", Most>>20)
	}
	return err
}

// keep writes an archive and stores it.
func (x *Sites) keep(ctx context.Context, fill func(b *box) error) (string, error) {
	r, w := io.Pipe()
	go func() {
		b := &box{z: zip.NewWriter(w), have: map[string]bool{}}
		err := fill(b)
		if err == nil {
			err = b.z.Close()
		}
		w.CloseWithError(err)
	}()
	key, _, _, err := x.S.PutBlob(ctx, "site", r, 0)
	r.CloseWithError(errors.New("over"))
	return key, err
}

// Publish puts an artifact of a workflow on the web.
func (x *Sites) Publish(ctx context.Context, r *core.Repo, run *core.Run, a *core.Artifact) (string, error) {
	if !x.On() {
		return "", core.Bad(422, "Sites have no place on this server yet. Whoever runs it has to set pages.domain or pages.listen.")
	}
	defer x.S.Lock(fmt.Sprintf("site:%d", r.ID))()
	s, err := x.Of(ctx, r.ID)
	if err != nil {
		// The first time that a workflow publishes something makes the site.
		s = &Site{RepoID: r.ID, Source: "workflow", HTTPS: true, Public: !r.Private(), CreatedAt: db.Now(), UpdatedAt: db.Now()}
		if err := db.Insert(ctx, x.S.DB, s); err != nil {
			return "", err
		}
	}
	if s.Source != "workflow" {
		return "", core.Bad(422, "The site of this repository comes from the branch %s. Change that in its settings first.", s.Branch)
	}
	key, err := x.fromArtifact(ctx, a)
	if err != nil {
		return "", err
	}
	return x.URL(ctx, r, s), x.replace(ctx, s, key, run.HeadID)
}

// fromArtifact repacks the tar inside an artifact.
func (x *Sites) fromArtifact(ctx context.Context, a *core.Artifact) (string, error) {
	z, end, err := x.open(ctx, a.Blob)
	if err != nil {
		return "", core.Bad(422, "The artifact is damaged.")
	}
	defer end()
	return x.keep(ctx, func(b *box) error {
		for _, f := range z.File {
			if f.Name != "artifact.tar" {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			defer r.Close()
			t := tar.NewReader(r)
			for {
				h, err := t.Next()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return core.Bad(422, "The artifact is damaged.")
				}
				if h.Typeflag == tar.TypeReg {
					if err := b.add(h.Name, t); err != nil {
						return err
					}
				}
			}
		}
		// Not made by upload-pages-artifact, so take the files as they are.
		for _, f := range z.File {
			if f.FileInfo().IsDir() {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			err = b.add(f.Name, r)
			r.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// place reads at offsets from something that can only seek.
type place struct {
	sync.Mutex
	r io.ReadSeeker
}

func (p *place) ReadAt(b []byte, at int64) (int, error) {
	p.Lock()
	defer p.Unlock()
	if _, err := p.r.Seek(at, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(p.r, b)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}

func (x *Sites) open(ctx context.Context, key string) (*zip.Reader, func(), error) {
	f, size, err := x.S.Blobs.Get(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	at, ok := f.(io.ReaderAt)
	if !ok {
		at = &place{r: f}
	}
	z, err := zip.NewReader(at, size)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return z, func() { f.Close() }, nil
}

// unpacked gives the directory with the files of an archive.
func (x *Sites) unpacked(ctx context.Context, key string) (string, error) {
	x.mu.Lock()
	dir := x.ready[key]
	x.mu.Unlock()
	if dir != "" {
		return dir, nil
	}
	defer x.S.Lock("site-unpack:" + key)()
	x.mu.Lock()
	dir = x.ready[key]
	x.mu.Unlock()
	if dir != "" {
		return dir, nil
	}
	dir = filepath.Join(x.S.Cfg.Instance.Data, "cache", "sites", strings.ReplaceAll(key, "/", "-"))
	if _, err := os.Stat(dir); err != nil {
		z, end, err := x.open(ctx, key)
		if err != nil {
			return "", err
		}
		defer end()
		tmp := dir + ".new"
		os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			return "", err
		}
		root, err := os.OpenRoot(tmp)
		if err != nil {
			return "", err
		}
		defer root.Close()
		for _, f := range z.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if err := unpack(root, f); err != nil {
				return "", err
			}
		}
		if err := os.Rename(tmp, dir); err != nil {
			return "", err
		}
	}
	x.mu.Lock()
	x.ready[key] = dir
	x.mu.Unlock()
	return dir, nil
}

func unpack(root *os.Root, f *zip.File) error {
	name := filepath.FromSlash(f.Name)
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrInvalid) {
			return nil
		}
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}
