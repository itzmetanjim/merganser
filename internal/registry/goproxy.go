package registry

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	modzip "golang.org/x/mod/zip"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Go modules need no publishing: this is a module proxy that makes them from
// the tags of the repositories here.

type goModule struct {
	path   string // as in go.mod
	repo   *core.Repo
	g      *git.Repo
	dir    string // of the module in the repository
	major  string // such as /v2, or nothing
	commit string
}

func (c *call) goProxy() error {
	if !c.is("GET") {
		return errMethod
	}
	if strings.HasPrefix(c.Path, "sumdb/") {
		return core.Bad(404, "Checksums come from the database itself.")
	}
	esc, rest, ok := strings.Cut(c.Path, "/@v/")
	if !ok {
		if esc, ok = strings.CutSuffix(c.Path, "/@latest"); !ok {
			return core.ErrNotFound
		}
		rest = ""
	}
	mod, err := module.UnescapePath(esc)
	if err != nil {
		return core.Bad(404, "%v", err)
	}
	inner, ok := strings.CutPrefix(mod, c.S.Cfg.Hostname()+"/")
	if !ok {
		return core.Bad(404, "Only modules below %s are here.", c.S.Cfg.Hostname())
	}
	prefix, major, _ := module.SplitPathVersion(inner)
	l := strings.SplitN(prefix, "/", 3)
	if len(l) < 2 {
		return core.ErrNotFound
	}
	r, err := c.S.Repo(c.Ctx, l[0], l[1], core.Read, "contents")
	if err != nil {
		return err
	}
	m := &goModule{path: mod, repo: r, g: c.S.Git(r), major: major}
	if len(l) == 3 {
		m.dir = l[2]
	}
	c.W.Header().Set("Cache-Control", "no-cache")
	switch {
	case rest == "":
		v, err := m.latest(c.Ctx)
		if err != nil {
			return err
		}
		return c.goInfo(m, v)
	case rest == "list":
		vs, err := m.versions(c.Ctx)
		if err != nil {
			return err
		}
		s := ""
		for _, v := range vs {
			s += v + "\n"
		}
		return c.Text(200, "text/plain; charset=utf-8", s)
	}
	ext := path.Ext(rest)
	v, err := module.UnescapeVersion(strings.TrimSuffix(rest, ext))
	if err != nil {
		return core.Bad(404, "%v", err)
	}
	if v, err = m.find(c.Ctx, v, ext == ".info"); err != nil {
		return err
	}
	switch ext {
	case ".info":
		return c.goInfo(m, v)
	case ".mod":
		b, err := m.gomod()
		if err != nil {
			return err
		}
		return c.Text(200, "text/plain; charset=utf-8", string(b))
	case ".zip":
		if err := module.Check(m.path, v); err != nil {
			return core.Bad(404, "%v", err)
		}
		var b bytes.Buffer
		files, err := m.files(c.Ctx)
		if err != nil {
			return err
		}
		if err := modzip.Create(&b, module.Version{Path: m.path, Version: v}, files); err != nil {
			return core.Bad(404, "%v", err)
		}
		c.W.Header().Set("Content-Type", "application/zip")
		http.ServeContent(c.W, c.R, "", time.Time{}, bytes.NewReader(b.Bytes()))
		return nil
	}
	return core.ErrNotFound
}

func (c *call) goInfo(m *goModule, v string) error {
	x, err := m.g.Commit(m.commit)
	if err != nil {
		return err
	}
	o := M{"VCS": "git", "URL": c.S.Cfg.CloneHTTP(m.repo.Full()), "Hash": m.commit}
	if m.dir != "" {
		o["Subdir"] = m.dir
	}
	if t := m.tag(v); !module.IsPseudoVersion(v) {
		o["Ref"] = "refs/tags/" + t
	}
	return c.JSON(200, M{"Version": v, "Time": x.Committer.When.UTC().Format(time.RFC3339), "Origin": o})
}

// tag is the name of the tag for a version.
func (m *goModule) tag(v string) string {
	v = strings.TrimSuffix(v, "+incompatible")
	if m.dir != "" {
		return m.dir + "/" + v
	}
	return v
}

func (m *goModule) versions(ctx context.Context) ([]string, error) {
	refs, err := m.g.Tags(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range refs {
		v := strings.TrimPrefix(r.Name, "refs/tags/")
		if m.dir != "" {
			var ok bool
			if v, ok = strings.CutPrefix(v, m.dir+"/"); !ok {
				continue
			}
		}
		if semver.Canonical(v) != v || module.IsPseudoVersion(v) {
			continue
		}
		if module.CheckPathMajor(v, m.major) != nil {
			if m.major != "" || m.dir != "" {
				continue
			}
			// A version from before modules can be used without the suffix.
			if _, err := m.g.Entry(ctx, r.Commit, "go.mod"); err == nil {
				continue
			}
			v += "+incompatible"
		}
		out = append(out, v)
	}
	semver.Sort(out)
	return out, nil
}

func (m *goModule) latest(ctx context.Context) (string, error) {
	vs, err := m.versions(ctx)
	if err != nil {
		return "", err
	}
	best := ""
	for _, v := range vs {
		if semver.Prerelease(v) == "" || best == "" || semver.Prerelease(best) != "" {
			best = v
		}
	}
	if best != "" {
		return m.find(ctx, best, false)
	}
	return m.find(ctx, m.repo.Branch, true)
}

// find sets the commit of a version. Loose names, such as those of branches,
// become versions made from the time.
func (m *goModule) find(ctx context.Context, v string, loose bool) (string, error) {
	if module.IsPseudoVersion(v) {
		rev, err := module.PseudoVersionRev(v)
		if err != nil {
			return "", core.Bad(404, "%v", err)
		}
		c, err := m.g.Commit(rev)
		if err != nil {
			return "", core.Bad(404, "There is no commit %s.", rev)
		}
		if t, err := module.PseudoVersionTime(v); err != nil || !t.Equal(c.Committer.When.UTC().Truncate(time.Second)) {
			return "", core.Bad(404, "The time in %s isn't that of the commit.", v)
		}
		m.commit = c.ID
		return v, m.check(ctx, v)
	}
	if semver.IsValid(v) {
		if id, err := m.g.Resolve("refs/tags/" + m.tag(v)); err == nil {
			m.commit = id
			return v, m.check(ctx, v)
		}
		if !loose {
			return "", core.Bad(404, "There is no version %s.", v)
		}
	}
	if !loose || strings.HasPrefix(v, "-") {
		return "", core.Bad(404, "There is no version %s.", v)
	}
	var c *git.Commit
	for _, s := range []string{"refs/heads/" + v, "refs/tags/" + v, v} {
		if x, err := m.g.Commit(s); err == nil {
			c = x
			break
		}
	}
	if c == nil {
		return "", core.Bad(404, "There is no version %s.", v)
	}
	m.commit = c.ID
	// The newest version that this commit builds on comes first.
	older := ""
	vs, err := m.versions(ctx)
	if err != nil {
		return "", err
	}
	for _, x := range slices.Backward(vs) {
		id, err := m.g.Resolve("refs/tags/" + m.tag(x))
		if err != nil {
			continue
		}
		if id == c.ID {
			return x, m.check(ctx, x)
		}
		if m.g.IsAncestor(ctx, id, c.ID) {
			older = x
			break
		}
	}
	major := strings.TrimPrefix(strings.TrimPrefix(m.major, "/"), ".")
	v = module.PseudoVersion(major, older, c.Committer.When.UTC(), c.ID[:12])
	return v, m.check(ctx, v)
}

// check makes sure that the module calls itself what it was asked for, and
// finds the folder that some keep for a new major version.
func (m *goModule) check(ctx context.Context, v string) error {
	if m.major != "" {
		d := path.Join(m.dir, strings.TrimPrefix(m.major, "/"))
		if _, err := m.g.Entry(ctx, m.commit, path.Join(d, "go.mod")); err == nil {
			m.dir = d
		}
	}
	b, err := m.gomod()
	if err != nil {
		return err
	}
	if p := modfile.ModulePath(b); p != m.path {
		return core.Bad(404, "The module at this address calls itself %s.", p)
	}
	return nil
}

func (m *goModule) gomod() ([]byte, error) {
	o, err := m.g.Blob(m.commit, path.Join(m.dir, "go.mod"))
	if err != nil {
		if m.dir != "" || m.major != "" {
			return nil, core.Bad(404, "There is no go.mod in %s.", or(m.dir, "the repository"))
		}
		return []byte("module " + modfile.AutoQuote(m.path) + "\n"), nil
	}
	return o.Data, nil
}

type goFile struct {
	m    *goModule
	e    *git.Entry
	name string
}

func (f goFile) Path() string                { return f.name }
func (f goFile) Lstat() (os.FileInfo, error) { return f, nil }
func (f goFile) Name() string                { return path.Base(f.name) }
func (f goFile) Size() int64                 { return f.e.Size }
func (f goFile) ModTime() time.Time          { return time.Time{} }
func (f goFile) IsDir() bool                 { return false }
func (f goFile) Sys() any                    { return nil }
func (f goFile) Mode() fs.FileMode {
	if f.e.Mode == "120000" {
		return fs.ModeSymlink | 0o777
	}
	return 0o644
}

func (f goFile) Open() (io.ReadCloser, error) {
	o, err := f.m.g.Read(f.e.ID)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(o.Data)), nil
}

func (m *goModule) files(ctx context.Context) ([]modzip.File, error) {
	l, err := m.g.Tree(ctx, m.commit, m.dir, true)
	if err != nil {
		return nil, err
	}
	var out []modzip.File
	license := false
	for _, e := range l {
		if e.Type != "blob" {
			continue
		}
		n := strings.TrimPrefix(strings.TrimPrefix(e.Path, m.dir), "/")
		license = license || n == "LICENSE"
		out = append(out, goFile{m, e, n})
	}
	if m.dir != "" && !license {
		if e, err := m.g.Entry(ctx, m.commit, "LICENSE"); err == nil && e.Type == "blob" {
			out = append(out, goFile{m, e, "LICENSE"})
		}
	}
	return out, nil
}
