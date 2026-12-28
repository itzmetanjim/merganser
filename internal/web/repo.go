package web

import (
	"context"
	"encoding/xml"
	"fmt"
	"html/template"
	"io"
	"math"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/markup"
)

// memo keeps a value for the length of a page.
func memo[T any](p *Page, key string, f func() T) T {
	if v, ok := p.cache[key]; ok {
		return v.(T)
	}
	v := f()
	p.cache[key] = v
	return v
}

// Accent is the instance's own colour, if it is one.
func (p *Page) Accent() template.CSS {
	c := p.S.Cfg.Instance.Accent
	if c == "" || strings.ContainsAny(c, "<>;{}\"'\\") {
		return ""
	}
	return template.CSS(c)
}

// GoImport tells the go command where a module lives.
func (p *Page) GoImport() string {
	u := p.S.Cfg.Host() + "/" + p.Repo.Full()
	return u + " git " + p.S.Cfg.CloneHTTP(p.Repo.Full())
}

// FooterText is the instance's own line at the bottom.
func (p *Page) FooterText() template.HTML {
	if s := p.S.Cfg.Instance.Footer; s != "" {
		return p.Mark.Markdown(p.Ctx, s, markup.Options{})
	}
	return ""
}

func (p *Page) CanCreateOrg() bool {
	return p.User != nil && !p.Off("orgs") && (p.User.Admin || p.S.Cfg.Accounts.CreateOrgs)
}

func (p *Page) CanJoin() bool { return p.S.Cfg.Accounts.Registration != "closed" }

func (p *Page) Watching() string {
	return memo(p, "watch", func() string { return p.S.WatchMode(p.Ctx, p.User.ID, p.Repo.ID) })
}

func (p *Page) Starred() bool {
	return memo(p, "star", func() bool { return p.S.Starred(p.Ctx, p.User.ID, p.Repo.ID) })
}

// ForkSource is the repository that this one came from, if it can be seen.
func (p *Page) ForkSource() *core.Repo {
	return memo(p, "forkof", func() *core.Repo {
		if p.Repo.ForkOf == 0 {
			return nil
		}
		r, err := p.S.RepoByID(p.Ctx, p.Repo.ForkOf)
		if err != nil || p.S.Need(p.Ctx, r, core.Read, "") != nil {
			return nil
		}
		return r
	})
}

// TabView is a tab as it is drawn.
type TabView struct {
	Key, Name, Path, Icon string
	N                     int64
}

// Tabs are the tabs of the repository, in the order people know.
func (p *Page) Tabs() []TabView {
	s, r := p.S, p.Repo
	l := []Tab{
		{Key: "code", Name: "Code", Path: "", Icon: "code", At: 0},
		{Key: "issues", Name: "Issues", Path: "/issues", Icon: "circle-dot", At: 10, On: func(*Page) bool { return s.IssuesOn(r) }, Count: func(*Page) int64 { return r.OpenIssues }},
		{Key: "pulls", Name: "Pull requests", Path: "/pulls", Icon: "pull", At: 20, On: func(*Page) bool { return s.PullsOn(r) }, Count: func(*Page) int64 { return r.OpenPulls }},
		{Key: "discussions", Name: "Discussions", Path: "/discussions", Icon: "discussion", At: 30, On: func(*Page) bool { return s.DiscussionsOn(r) }},
		{Key: "projects", Name: "Projects", Path: "/projects", Icon: "table", At: 50, On: func(p *Page) bool { return !p.Off("projects") && !r.Settings.V.NoProjects }},
		{Key: "wiki", Name: "Wiki", Path: "/wiki", Icon: "wiki", At: 60, On: func(p *Page) bool { return s.WikiOn(r) }},
		{Key: "security", Name: "Security", Path: "/security", Icon: "shield", At: 70, On: func(p *Page) bool {
			return !p.Off("advisories") || !p.Off("secret_scanning") || !p.Off("dependencies") || !p.Off("code_scanning")
		}},
		{Key: "insights", Name: "Insights", Path: "/pulse", Icon: "chart-line", At: 80, On: func(p *Page) bool { return !p.Off("insights") }},
		{Key: "settings", Name: "Settings", Path: "/settings", Icon: "gear", At: 90, On: func(p *Page) bool { return p.Is("admin") }},
	}
	l = append(l, p.tabs...)
	sort.SliceStable(l, func(i, j int) bool { return l[i].At < l[j].At })
	var out []TabView
	for _, t := range l {
		if t.On != nil && !t.On(p) {
			continue
		}
		v := TabView{Key: t.Key, Name: t.Name, Path: t.Path, Icon: t.Icon}
		if t.Count != nil {
			v.N = t.Count(p)
		}
		out = append(out, v)
	}
	return out
}

// Link is an address of a file or directory at the revision being read.
func (p *Page) Link(kind, rev, file string) string {
	s := "/" + p.Repo.Full() + "/" + kind + "/" + escPath(rev)
	if file != "" {
		s += "/" + escPath(file)
	}
	return s
}

// Rev is a revision with a path below it.
type Rev struct {
	Name   string // as in the address
	Kind   string // branch, tag or commit
	Commit string
	Path   string
}

// rev splits "feature/x/src/a.go" into a branch, tag or commit and a path.
func (p *Page) rev(rest string) (*Rev, error) {
	g := p.S.Git(p.Repo)
	rest = strings.Trim(rest, "/")
	segs := strings.Split(rest, "/")
	for i := 1; i <= len(segs); i++ {
		n := strings.Join(segs[:i], "/")
		file := strings.Join(segs[i:], "/")
		if id, err := g.Branch(n); err == nil {
			return &Rev{n, "branch", id, file}, nil
		}
		if _, err := g.RefID("refs/tags/" + n); err == nil {
			if id, err := g.Resolve("refs/tags/" + n + "^{commit}"); err == nil {
				return &Rev{n, "tag", id, file}, nil
			}
		}
	}
	n := segs[0]
	if n == "HEAD" {
		if id, err := g.Branch(p.Repo.Branch); err == nil {
			return &Rev{p.Repo.Branch, "branch", id, strings.Join(segs[1:], "/")}, nil
		}
	}
	id, err := p.S.Resolve(p.Ctx, p.Repo, n)
	if err != nil {
		for i := 1; i <= len(segs); i++ {
			was := strings.Join(segs[:i], "/")
			if now := p.S.BranchNow(p.Ctx, p.Repo, was); now != "" {
				return nil, &renamed{was, now, rest}
			}
		}
		return nil, core.ErrNotFound
	}
	return &Rev{n, "commit", id, strings.Join(segs[1:], "/")}, nil
}

// renamed says that an address has a branch that is called something else now.
// rest is the part of the address that begins with it.
type renamed struct{ was, now, rest string }

func (e *renamed) Error() string { return e.was + " is called " + e.now + " now." }

// Crumb is a step of a path.
type Crumb struct{ Name, Path string }

// Crumbs are the directories of the path.
func (r *Rev) Crumbs() []Crumb {
	var out []Crumb
	if r.Path == "" {
		return nil
	}
	segs := strings.Split(r.Path, "/")
	for i, s := range segs {
		out = append(out, Crumb{s, strings.Join(segs[:i+1], "/")})
	}
	return out
}

// Up is the directory above.
func (r *Rev) Up() string {
	d := path.Dir(r.Path)
	if d == "." {
		return ""
	}
	return d
}

// CommitView is a commit with what is known about it.
type CommitView struct {
	*git.Commit
	Who    *core.User
	By     *core.User
	Proof  core.Verification
	Checks []*core.Check
	Rollup string
}

// Subject and rest of the message.
func (c *CommitView) Email() string { return c.Author.Email }

func (p *Page) commitView(c *git.Commit) *CommitView {
	if c == nil {
		return nil
	}
	v := &CommitView{Commit: c, Who: p.byEmail(c.Author.Email), By: p.byEmail(c.Committer.Email)}
	v.Proof = p.S.VerifyCommit(p.Ctx, c)
	if p.Repo != nil {
		v.Checks, _ = p.S.Checks(p.Ctx, p.Repo.ID, c.ID)
		v.Rollup = strings.ToLower(core.Rollup(v.Checks))
	}
	return v
}

func (p *Page) commitViews(l []*git.Commit) []*CommitView {
	out := make([]*CommitView, len(l))
	for i, c := range l {
		out[i] = p.commitView(c)
	}
	return out
}

func (p *Page) byEmail(e string) *core.User {
	return memo(p, "email:"+e, func() *core.User { return p.S.UserByEmail(p.Ctx, e) })
}

// Row is a line of a file list.
type Row struct {
	*git.Entry
	Last *git.Commit
	Sub  string // address of a submodule
	Show string // name with directories that hold nothing else
}

// Lang is a share of the code.
type Lang struct {
	Name string
	Pct  float64
}

func langs(m map[string]int64) []Lang {
	var sum int64
	var out []Lang
	for _, n := range m {
		sum += n
	}
	for k, n := range m {
		out = append(out, Lang{k, math.Round(float64(n)*1000/float64(sum)) / 10})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Pct > out[j].Pct || out[i].Pct == out[j].Pct && out[i].Name < out[j].Name
	})
	if len(out) > 6 {
		rest := 0.0
		for _, l := range out[5:] {
			rest += l.Pct
		}
		out = append(out[:5], Lang{"Other", math.Round(rest*10) / 10})
	}
	return out
}

// goGet tells the go command where a module lives. It asks below the repository
// too, for modules in folders.
func (w *Web) goGet(p *Page, segs []string) error {
	if _, t, ok := p.R.BasicAuth(); ok && core.LooksLikeToken(t) {
		if v, err := w.S.ViewerByToken(p.Ctx, t); err == nil {
			p.Ctx = core.With(p.Ctx, v)
		}
	}
	r, err := w.S.Repo(p.Ctx, segs[0], segs[1], core.Read, "metadata")
	if err != nil {
		return err
	}
	p.Repo = r
	p.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err = fmt.Fprintf(p.W, "<!doctype html><meta name=\"go-import\" content=\"%s\">", template.HTMLEscapeString(p.GoImport()))
	return err
}

func (w *Web) repoHome(p *Page) error {
	g := w.S.Git(p.Repo)
	if g.IsEmpty(p.Ctx) {
		return p.Render("repo/empty", M{"Tab": "code"})
	}
	w.S.Traffic(p.Ctx, p.Repo, "view", "", p.referrer())
	return w.dir(p, p.Repo.Branch)
}

func (p *Page) referrer() string {
	r := p.R.Referer()
	if r == "" || strings.HasPrefix(r, p.S.Cfg.Instance.URL) {
		return ""
	}
	r = strings.TrimPrefix(strings.TrimPrefix(r, "https://"), "http://")
	h, _, _ := strings.Cut(r, "/")
	return h
}

func (w *Web) tree(p *Page) error { return w.dir(p, p.V("rest")) }

func (w *Web) dir(p *Page, rest string) error {
	rv, err := p.rev(rest)
	if err != nil {
		if strings.Trim(rest, "/") == p.Repo.Branch && w.S.Git(p.Repo).IsEmpty(p.Ctx) {
			return p.Go(p.Path("")) // which says how to put something there
		}
		return err
	}
	g := w.S.Git(p.Repo)
	es, err := g.Tree(p.Ctx, rv.Commit, rv.Path, false)
	if err != nil {
		if e, err := g.Entry(p.Ctx, rv.Commit, rv.Path); err == nil && !e.IsDir() {
			http.Redirect(p.W, p.R, p.Link("blob", rv.Name, rv.Path), http.StatusFound)
			return nil
		}
		return core.ErrNotFound
	}
	names := make([]string, len(es))
	for i, e := range es {
		names[i] = e.Name()
	}
	last, _ := g.LastChanges(p.Ctx, rv.Commit, rv.Path, names)
	rows := make([]*Row, len(es))
	for i, e := range es {
		rows[i] = &Row{Entry: e, Last: last[e.Name()], Show: e.Name()}
		if e.IsSubmodule() {
			rows[i].Sub = p.submodule(rv.Commit, e.Path)
		}
	}
	var head *git.Commit
	if l, err := g.Log(p.Ctx, git.LogOptions{Rev: rv.Commit, Path: rv.Path, Limit: 1}); err == nil && len(l) > 0 {
		head = l[0]
	}
	d := M{"Tab": "code", "Rev": rv, "Rows": rows, "Head": p.commitView(head), "Home": rv.Path == "", "Refs": p.refs(rv)}
	d["Title"] = path.Join(p.Repo.Name, rv.Path)
	n := memo(p, "count", func() int {
		n, _ := g.Count(p.Ctx, git.LogOptions{Rev: rv.Commit})
		return n
	})
	d["Commits"] = n
	if e := w.S.Readme(p.Ctx, p.Repo, rv.Commit, rv.Path); e != nil {
		if o, err := g.Read(e.ID); err == nil {
			d["Readme"] = e
			d["ReadmeHTML"] = p.doc(rv, e.Path, string(o.Data))
		}
	}
	if rv.Path == "" {
		if err := w.about(p, d); err != nil {
			return err
		}
		if rv.Kind == "branch" && rv.Name != p.Repo.Branch {
			if a, b, err := g.AheadBehind(p.Ctx, "refs/heads/"+p.Repo.Branch, rv.Commit); err == nil {
				d["Ahead"], d["Behind"] = a, b
			}
			d["Pull"] = w.S.PullForBranch(p.Ctx, p.Repo.ID, rv.Name)
		}
		if src := p.ForkSource(); src != nil && rv.Name == p.Repo.Branch {
			if c, err := w.S.Compare(p.Ctx, src, src.Branch+"..."+p.Repo.Owner.Login+":"+p.Repo.Name+":"+rv.Name); err == nil {
				d["ForkAhead"], d["ForkBehind"] = c.Ahead, c.Behind
				d["Fork"] = src
				c.Close()
			}
		}
		if p.Can("write") {
			d["Fresh"] = w.fresh(p, rv)
		}
	}
	return p.Render("repo/tree", d)
}

// branches lists the branches that people made. Those that the merge queue
// tests with come and go by themselves.
func (p *Page) branches(sort string, limit int) ([]*git.Ref, error) {
	l, err := p.S.Git(p.Repo).Refs(p.Ctx, sort, limit, "refs/heads/")
	return slices.DeleteFunc(l, func(b *git.Ref) bool { return core.QueueRef(b.Name) }), err
}

// fresh finds branches that were pushed lately and have no pull request.
func (w *Web) fresh(p *Page, rv *Rev) []*core.Activity {
	l, _ := db.Many[core.Activity](p.Ctx, w.S.DB, "WHERE t.repo_id=? AND t.actor_id=? AND t.created_at>? AND t.ref<>? ORDER BY t.id DESC LIMIT 20", p.Repo.ID, p.User.ID, db.Now()-3600, "refs/heads/"+p.Repo.Branch)
	seen := map[string]bool{}
	var out []*core.Activity
	for _, a := range l {
		b := git.ShortRef(a.Ref)
		if seen[b] || !strings.HasPrefix(a.Ref, "refs/heads/") {
			continue
		}
		seen[b] = true
		if a.Kind == "branch_deletion" || w.S.PullForBranch(p.Ctx, p.Repo.ID, b) != nil {
			continue
		}
		// Only a branch with something that the main one hasn't is worth a
		// pull request, and only once.
		g := w.S.Git(p.Repo)
		id, err := g.Branch(b)
		if err != nil || w.S.DB.Has(p.Ctx, "SELECT 1 FROM pulls WHERE repo_id=? AND head_id=? AND merged_at>0", p.Repo.ID, id) {
			continue
		}
		if ahead, _, err := g.AheadBehind(p.Ctx, "refs/heads/"+p.Repo.Branch, id); err != nil || ahead == 0 {
			continue
		}
		if len(out) < 3 {
			a.Ref = b
			out = append(out, a)
		}
	}
	return out
}

// about gathers the column beside the files.
func (w *Web) about(p *Page, d M) error {
	r, s := p.Repo, w.S
	d["Langs"] = langs(r.Languages.V)
	d["License"] = core.LicenseByKey(r.License)
	if e := s.LicenseFile(p.Ctx, r, r.Branch); e != nil {
		d["LicenseFile"] = e.Path
	}
	d["Files"] = s.Health(p.Ctx, r)
	if s.ReleasesOn(r) {
		l, err := s.Releases(p.Ctx, r)
		if err != nil {
			return err
		}
		n := 0
		for _, x := range l {
			if !x.Draft {
				n++
			}
		}
		d["ReleaseCount"] = n
		d["Latest"], _ = s.LatestRelease(p.Ctx, r.ID)
	}
	if !p.Off("insights") {
		if st, err := s.Stats(p.Ctx, r); err == nil {
			d["People"], d["PeopleCount"] = st.People[:min(14, len(st.People))], len(st.People)
		}
	}
	if l, err := db.Many[core.Deployment](p.Ctx, s.DB, "WHERE t.repo_id=? ORDER BY t.id DESC LIMIT 20", r.ID); err == nil && len(l) > 0 {
		var out []M
		seen := map[string]bool{}
		for _, x := range l {
			if !seen[x.Environment] && len(out) < 4 {
				seen[x.Environment] = true
				st, _ := s.LastDeploymentStatus(p.Ctx, x.ID)
				out = append(out, M{"D": x, "S": st})
			}
		}
		d["Deployments"] = out
	}
	if !p.Off("packages") && !p.Repo.Settings.V.NoPackages {
		d["Packages"], _ = w.S.Packages(p.Ctx, 0, p.Repo.ID, "")
	}
	return nil
}

// refs lists what the switcher offers.
func (p *Page) refs(rv *Rev) M {
	g := p.S.Git(p.Repo)
	b, _ := p.branches("-committerdate", 100)
	t, _ := g.Refs(p.Ctx, "-creatordate", 100, "refs/tags/")
	return M{"Branches": b, "Tags": t}
}

func (p *Page) submodule(rev, file string) string {
	o, err := p.S.Git(p.Repo).Blob(rev, ".gitmodules")
	if err != nil {
		return ""
	}
	here, u := false, ""
	for _, l := range strings.Split(string(o.Data), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			if here && u != "" {
				break
			}
			here, u = false, ""
		}
		k, v, _ := strings.Cut(l, "=")
		switch strings.TrimSpace(k) {
		case "path":
			here = strings.TrimSpace(v) == file
		case "url":
			u = strings.TrimSpace(v)
		}
	}
	if !here {
		return ""
	}
	if strings.HasPrefix(u, "../") || strings.HasPrefix(u, "./") {
		u = path.Clean("/" + p.Repo.Full() + "/" + u)
	} else if x, ok := strings.CutPrefix(u, "git@"); ok {
		u = "https://" + strings.Replace(x, ":", "/", 1)
	}
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "/") {
		return ""
	}
	return strings.TrimSuffix(u, ".git")
}

// doc renders a file that is made for reading.
func (p *Page) doc(rv *Rev, file, text string) template.HTML {
	if !markup.IsMarkdown(file) {
		return template.HTML("<pre>" + template.HTMLEscapeString(text) + "</pre>")
	}
	d := path.Dir(file)
	if d == "." {
		d = ""
	}
	return p.Mark.Markdown(p.Ctx, text, markup.Options{Repo: p.Repo, Rev: rv.Name, Dir: d})
}

func isText(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
		for i := 0; i < 4 && len(b) > 0 && !utf8.RuneStart(b[len(b)-1]); i++ {
			b = b[:len(b)-1]
		}
		if len(b) > 0 {
			b = b[:len(b)-1]
		}
	}
	if strings.IndexByte(string(b), 0) >= 0 {
		return false
	}
	return true
}

// Shown is how a file is displayed.
func Shown(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".svg", ".ico", ".bmp":
		return "image"
	case ".mp4", ".webm", ".mov", ".ogv":
		return "video"
	case ".mp3", ".ogg", ".wav", ".flac", ".m4a", ".opus":
		return "audio"
	case ".pdf":
		return "pdf"
	case ".csv", ".tsv":
		return "table"
	case ".ipynb":
		return "notebook"
	}
	if markup.IsMarkdown(name) {
		return "doc"
	}
	return ""
}

func (w *Web) blob(p *Page) error {
	rv, err := p.rev(p.V("rest"))
	if err != nil {
		return err
	}
	g := w.S.Git(p.Repo)
	e, err := g.Entry(p.Ctx, rv.Commit, rv.Path)
	if err != nil {
		return core.ErrNotFound
	}
	if e.IsDir() {
		http.Redirect(p.W, p.R, p.Link("tree", rv.Name, rv.Path), http.StatusFound)
		return nil
	}
	if p.Q("raw") != "" {
		http.Redirect(p.W, p.R, p.Link("raw", rv.Name, rv.Path), http.StatusFound)
		return nil
	}
	o, err := g.Read(e.ID)
	if err != nil {
		return err
	}
	d := M{"Tab": "code", "Rev": rv, "E": e, "Title": rv.Path, "Refs": p.refs(rv), "Bin": !isText(o.Data), "Size": o.Size}
	if l, err := g.Log(p.Ctx, git.LogOptions{Rev: rv.Commit, Path: rv.Path, Limit: 1}); err == nil && len(l) > 0 {
		d["Head"] = p.commitView(l[0])
	}
	kind := Shown(rv.Path)
	if lfs := lfsPointer(o.Data); lfs != "" {
		d["LFS"], d["Bin"] = lfs, kind != "image"
	}
	text := string(o.Data)
	plain := p.Q("plain") == "1"
	if kind == "image" && path.Ext(strings.ToLower(rv.Path)) == ".svg" {
		plain = p.Q("plain") != "0" && p.Q("plain") != ""
	}
	d["Plain"], d["Kind"] = plain, kind
	if kind == "doc" || kind == "table" || kind == "notebook" || strings.HasSuffix(strings.ToLower(rv.Path), ".svg") {
		d["Both"] = true
	}
	if d["Bin"] == false && (kind == "" || plain) {
		d["Lines"] = markup.Highlight(rv.Path, "", text)
		d["Code"] = true
	}
	switch {
	case plain:
	case kind == "doc":
		d["Doc"] = p.doc(rv, rv.Path, text)
	case kind == "table":
		if t := readTable(rv.Path, text); t != nil {
			d["Cells"] = t
		} else {
			d["Lines"], d["Code"] = markup.Highlight(rv.Path, "", text), true
		}
	case kind == "notebook":
		if h := p.notebook(text); h != "" {
			d["Doc"] = h
		} else {
			d["Lines"], d["Code"] = markup.Highlight(rv.Path, "json", text), true
		}
	}
	if d["Bin"] == false {
		if text != "" {
			d["LineCount"] = strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
		}
		d["Lang"], _ = core.FileType(rv.Path)
		n := 0
		for _, l := range strings.Split(text, "\n") {
			if strings.TrimSpace(l) != "" {
				n++
			}
		}
		d["Sloc"] = n
	}
	if strings.EqualFold(path.Base(rv.Path), "CODEOWNERS") {
		if o := w.S.CodeOwners(p.Repo, rv.Commit); o != nil {
			d["Owners"] = o
		}
	}
	if o := w.S.CodeOwners(p.Repo, rv.Commit); o != nil {
		d["OwnedBy"] = o.For(rv.Path)
	}
	return p.Render("repo/blob", d)
}

func lfsPointer(b []byte) string {
	if len(b) > 300 || !strings.HasPrefix(string(b), "version https://git-lfs.github.com/spec/") {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if s, ok := strings.CutPrefix(l, "oid sha256:"); ok && len(s) == 64 {
			return s
		}
	}
	return ""
}

func (w *Web) raw(p *Page) error {
	rest := p.V("rest")
	for _, x := range []string{"refs/heads/", "refs/tags/"} {
		rest = strings.TrimPrefix(rest, x)
	}
	rv, err := p.rev(rest)
	if err != nil {
		return err
	}
	return w.sendRaw(p, p.Repo, rv.Commit, rv.Path)
}

func (w *Web) sendRaw(p *Page, r *core.Repo, commit, file string) error {
	g := w.S.Git(r)
	e, err := g.Entry(p.Ctx, commit, file)
	if err != nil || e.Type != "blob" {
		return core.ErrNotFound
	}
	h := p.W.Header()
	h.Set("ETag", `"`+e.ID+`"`)
	h.Set("Cache-Control", "private, max-age=60")
	h.Set("Access-Control-Allow-Origin", "*")
	if p.R.Header.Get("If-None-Match") == `"`+e.ID+`"` {
		p.W.WriteHeader(http.StatusNotModified)
		return nil
	}
	if e.Size < 1024 {
		if o, err := g.Read(e.ID); err == nil {
			if id := lfsPointer(o.Data); id != "" {
				if f, n, err := w.S.Blobs.Get(p.Ctx, "lfs/"+id[:2]+"/"+id[2:4]+"/"+id); err == nil {
					defer f.Close()
					return p.file(path.Base(file), rawType(file, nil), n, f, false)
				}
			}
		}
	}
	pr, pw := io.Pipe()
	ctx, stop := context.WithCancel(p.Ctx)
	defer stop()
	go func() { pw.CloseWithError(g.Stream(ctx, e.ID, pw)) }()
	b := make([]byte, 1024)
	n, _ := io.ReadFull(pr, b)
	return p.file(path.Base(file), rawType(file, b[:n]), e.Size, io.MultiReader(strings.NewReader(string(b[:n])), pr), false)
}

// rawType never lets a page of a repository run as a page of the instance.
func rawType(name string, head []byte) string {
	_, ct := core.FileType(name)
	if k := Shown(name); (k == "image" || k == "video" || k == "audio" || k == "pdf") && ct != "" {
		return ct
	}
	if head != nil && !isText(head) {
		return "application/octet-stream"
	}
	return "text/plain; charset=utf-8"
}

func (w *Web) blame(p *Page) error {
	rv, err := p.rev(p.V("rest"))
	if err != nil {
		return err
	}
	g := w.S.Git(p.Repo)
	e, err := g.Entry(p.Ctx, rv.Commit, rv.Path)
	if err != nil || e.Type != "blob" {
		return core.ErrNotFound
	}
	l, err := g.Blame(p.Ctx, rv.Commit, rv.Path)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, x := range l {
		b.WriteString(x.Text + "\n")
	}
	hl := markup.Highlight(rv.Path, "", b.String())
	type line struct {
		git.BlameLine
		HTML  template.HTML
		First bool
		Who   *core.User
		Age   int
	}
	out := make([]line, len(l))
	now := time.Now()
	for i, x := range l {
		out[i] = line{BlameLine: x, First: i == 0 || l[i-1].Commit.ID != x.Commit.ID, Who: p.byEmail(x.Commit.Author.Email)}
		if i < len(hl) {
			out[i].HTML = hl[i]
		}
		out[i].Age = min(9, int(now.Sub(x.Commit.Author.When).Hours()/24/60))
	}
	return p.Render("repo/blame", M{"Tab": "code", "Rev": rv, "E": e, "Lines": out, "Title": "Blame " + rv.Path, "Refs": p.refs(rv)})
}

func (w *Web) commits(p *Page) error {
	rest := p.V("rest")
	if rest == "" {
		rest = p.Repo.Branch
	}
	feed := strings.HasSuffix(rest, ".atom")
	rv, err := p.rev(strings.TrimSuffix(rest, ".atom"))
	if err != nil {
		return err
	}
	const per = 35
	o := git.LogOptions{Rev: rv.Commit, Path: rv.Path, Skip: (p.Num() - 1) * per, Limit: per + 1, Follow: rv.Path != "", Authors: w.S.AuthorPatterns(p.Ctx, p.Q("author"))}
	if t := core.ParseTime(p.Q("since")); t > 0 {
		o.Since = time.Unix(t, 0)
	}
	if t := core.ParseTime(p.Q("until")); t > 0 {
		o.Until = time.Unix(t, 0)
	}
	l, err := w.S.Git(p.Repo).Log(p.Ctx, o)
	if err != nil {
		return err
	}
	if feed {
		return w.atom(p, l[:min(len(l), 20)], rv)
	}
	more := len(l) > per
	l = l[:min(len(l), per)]
	return p.Render("repo/commits", M{"Tab": "code", "Rev": rv, "Days": byDay(p.commitViews(l)), "More": more, "Title": "Commits", "Refs": p.refs(rv)})
}

// Day is a day with its commits.
type Day struct {
	At time.Time
	L  []*CommitView
}

func byDay(l []*CommitView) []*Day {
	var out []*Day
	for _, c := range l {
		t := c.Committer.When.UTC().Truncate(24 * time.Hour)
		if len(out) == 0 || !out[len(out)-1].At.Equal(t) {
			out = append(out, &Day{At: t})
		}
		d := out[len(out)-1]
		d.L = append(d.L, c)
	}
	return out
}

// Atom feeds.
type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}
type atomLink struct {
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
	Href string `xml:"href,attr"`
}
type atomEntry struct {
	ID      string   `xml:"id"`
	Title   string   `xml:"title"`
	Updated string   `xml:"updated"`
	Link    atomLink `xml:"link"`
	Author  struct {
		Name string `xml:"name"`
	} `xml:"author"`
	Content struct {
		Type string `xml:"type,attr"`
		Body string `xml:",chardata"`
	} `xml:"content"`
}

func (p *Page) feed(title string, l []atomEntry) error {
	f := atomFeed{ID: p.S.Cfg.Instance.URL + p.R.URL.Path, Title: title, Updated: time.Now().UTC().Format(time.RFC3339), Entries: l}
	if len(l) > 0 {
		f.Updated = l[0].Updated
	}
	f.Links = []atomLink{{Rel: "self", Type: "application/atom+xml", Href: p.S.Cfg.Instance.URL + p.R.URL.RequestURI()}}
	p.W.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	io.WriteString(p.W, xml.Header)
	return xml.NewEncoder(p.W).Encode(f)
}

func (w *Web) atom(p *Page, l []*git.Commit, rv *Rev) error {
	var out []atomEntry
	for _, c := range l {
		e := atomEntry{ID: "tag:" + w.S.Cfg.Hostname() + ":commit/" + c.ID, Title: c.Title(), Updated: c.Committer.When.UTC().Format(time.RFC3339), Link: atomLink{Href: w.S.Cfg.Instance.URL + p.Path("/commit/%s", c.ID)}}
		e.Author.Name = c.Author.Name
		e.Content.Type, e.Content.Body = "html", "<pre>"+template.HTMLEscapeString(c.Message)+"</pre>"
		out = append(out, e)
	}
	return p.feed("Commits to "+p.Repo.Full()+":"+rv.Name, out)
}

func (w *Web) commit(p *Page) error {
	id := p.V("id")
	ext := ""
	for _, x := range []string{".diff", ".patch"} {
		if s, ok := strings.CutSuffix(id, x); ok {
			id, ext = s, x
		}
	}
	full, err := w.S.Resolve(p.Ctx, p.Repo, id)
	if err != nil {
		return core.ErrNotFound
	}
	g := w.S.Git(p.Repo)
	c, err := g.Commit(full)
	if err != nil {
		return core.ErrNotFound
	}
	if ext != "" {
		var b []byte
		if ext == ".diff" {
			b, err = g.DiffText(p.Ctx, c.Parent(), c.ID)
		} else {
			b, err = g.Run(p.Ctx, "format-patch", "-1", "--stdout", c.ID)
		}
		if err != nil {
			return err
		}
		p.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err = p.W.Write(b)
		return err
	}
	v := p.commitView(c)
	fs, err := p.diff(g, c.Parent(), c.ID)
	if err != nil {
		return err
	}
	br, tags := g.Contains(p.Ctx, c.ID, 12)
	pulls, _ := w.S.PullsWith(p.Ctx, p.Repo, c.ID)
	cs, _ := db.Many[core.Comment](p.Ctx, w.S.DB, "WHERE t.kind='commit' AND t.repo_id=? AND t.commit_id=? ORDER BY t.id", p.Repo.ID, c.ID)
	views, err := p.comments("comment", cs)
	if err != nil {
		return err
	}
	d := M{"Tab": "code", "C": v, "Diff": fs, "Branches": br, "Tags": tags, "Pulls": pulls, "Title": c.Title(), "Commentary": views}
	if n := p.oldID(c.ID); n != "" {
		d["Was"] = n
	}
	var co []M
	for _, x := range c.CoAuthors() {
		co = append(co, M{"P": x, "U": p.byEmail(x.Email)})
	}
	d["Co"] = co
	return p.Render("repo/commit", d)
}

// oldID is the name a commit had before the repository changed its hash.
func (p *Page) oldID(id string) string {
	if l, _ := db.Vals[string](p.Ctx, p.S.DB, "SELECT old_id FROM oid_map WHERE repo_id=? AND new_id=?", p.Repo.ID, id); len(l) > 0 {
		return l[0]
	}
	return ""
}

func (w *Web) branches(p *Page) error {
	g := w.S.Git(p.Repo)
	l, err := p.branches("-committerdate", 0)
	if err != nil {
		return err
	}
	q := strings.ToLower(p.Q("q"))
	tab := p.Q("view")
	type row struct {
		*git.Ref
		Ahead, Behind int
		Pull          *core.Issue
		P             *core.Pull
		Who           *core.User
		Protected     bool
		Rollup        string
	}
	var out []*row
	var def *row
	old := time.Now().AddDate(0, -3, 0)
	for _, b := range l {
		if q != "" && !strings.Contains(strings.ToLower(b.Short()), q) {
			continue
		}
		x := &row{Ref: b}
		if b.Short() == p.Repo.Branch {
			def = x
			continue
		}
		mine := p.User != nil && p.byEmail(b.Email) != nil && p.byEmail(b.Email).ID == p.User.ID
		if tab == "yours" && !mine || tab == "stale" && b.When.After(old) || tab == "active" && b.When.Before(old) {
			continue
		}
		out = append(out, x)
	}
	pg := p.pager(30, len(out))
	out = out[min(len(out), (pg.Page-1)*30):min(len(out), pg.Page*30)]
	fill := out
	if def != nil {
		fill = append([]*row{def}, out...)
	}
	for _, x := range fill {
		if x != def {
			x.Ahead, x.Behind, _ = g.AheadBehind(p.Ctx, "refs/heads/"+p.Repo.Branch, x.Commit)
			if x.Pull = w.S.PullForBranch(p.Ctx, p.Repo.ID, x.Short()); x.Pull != nil {
				x.P, _ = w.S.PullOf(p.Ctx, x.Pull)
			}
		}
		x.Who = p.byEmail(x.Email)
		x.Protected = w.S.Protected(p.Ctx, p.Repo, x.Short())
		cs, _ := w.S.Checks(p.Ctx, p.Repo.ID, x.Commit)
		x.Rollup = strings.ToLower(core.Rollup(cs))
	}
	return p.Render("repo/branches", M{"Q": p.Q("q"), "Tab": "code", "Default": def, "Rows": out, "Pager": pg, "Title": "Branches", "View": tab})
}

func (w *Web) tags(p *Page) error {
	l, err := w.S.Git(p.Repo).Refs(p.Ctx, "-creatordate", 0, "refs/tags/")
	if err != nil {
		return err
	}
	pg := p.pager(30, len(l))
	l = l[min(len(l), (pg.Page-1)*30):min(len(l), pg.Page*30)]
	rel := map[string]*core.Release{}
	if rs, err := w.S.Releases(p.Ctx, p.Repo); err == nil {
		for _, x := range rs {
			rel[x.Tag] = x
		}
	}
	return p.Render("repo/tags", M{"Tab": "code", "Rows": l, "Releases": rel, "Pager": pg, "Title": "Tags"})
}

func (w *Web) archive(p *Page) error {
	rest := p.V("rest")
	format, ext := "", ""
	for _, x := range [][2]string{{".zip", "zip"}, {".tar.gz", "tar.gz"}, {".tgz", "tar.gz"}} {
		if s, ok := strings.CutSuffix(rest, x[0]); ok {
			rest, format, ext = s, x[1], x[0]
		}
	}
	if format == "" {
		return core.ErrNotFound
	}
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, "refs/heads/"), "refs/tags/")
	rv, err := p.rev(rest)
	if err != nil || rv.Path != "" {
		return core.ErrNotFound
	}
	name := p.Repo.Name + "-" + strings.ReplaceAll(strings.TrimPrefix(rv.Name, "v"), "/", "-")
	h := p.W.Header()
	h.Set("Content-Type", map[string]string{"zip": "application/zip", "tar.gz": "application/gzip"}[format])
	h.Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(name+ext, `"`, "")+`"`)
	return w.S.Git(p.Repo).Archive(p.Ctx, rv.Commit, format, name+"/", p.W)
}

func (w *Web) findFile(p *Page) error {
	rv, err := p.rev(p.V("rest"))
	if err != nil {
		return err
	}
	es, err := w.S.Git(p.Repo).Tree(p.Ctx, rv.Commit, "", true)
	if err != nil {
		return err
	}
	var l []string
	for _, e := range es {
		if !e.IsDir() {
			l = append(l, e.Path)
		}
	}
	if p.wantsJSON() {
		return p.JSON(200, l)
	}
	if q := strings.ToLower(p.Q("q")); q != "" {
		var m []string
		for _, f := range l {
			if strings.Contains(strings.ToLower(f), q) {
				m = append(m, f)
			}
		}
		l = m
	}
	return p.Render("repo/find", M{"Tab": "code", "Rev": rv, "Files": l[:min(len(l), 500)], "Title": "Go to file"})
}

// Doing something with a repository.

func (w *Web) star(p *Page) error {
	if err := w.S.Star(p.Ctx, p.Repo, p.On("on")); err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) watch(p *Page) error {
	m := p.F("mode")
	if m == "participating" {
		m = ""
	}
	if err := w.S.Watch(p.Ctx, p.Repo, m); err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) people(kind string) Handler {
	return func(p *Page) error {
		q := map[string]string{
			"stargazers": "SELECT user_id FROM stars WHERE repo_id=? ORDER BY created_at DESC",
			"watchers":   "SELECT user_id FROM watches WHERE repo_id=? AND mode='all' ORDER BY user_id",
		}[kind]
		ids, err := db.Vals[int64](p.Ctx, w.S.DB, q, p.Repo.ID)
		if err != nil {
			return err
		}
		pg := p.pager(48, len(ids))
		ids = ids[min(len(ids), (pg.Page-1)*48):min(len(ids), pg.Page*48)]
		var l []*core.User
		for _, id := range ids {
			l = append(l, p.U(id))
		}
		return p.Render("repo/people", M{"Tab": "code", "People": l, "Pager": pg, "Title": map[string]string{"stargazers": "People who starred this", "watchers": "People who watch this"}[kind]})
	}
}

func (w *Web) forks(p *Page) error {
	l, n, err := w.S.Repos(p.Ctx, core.RepoFilter{ForksOf: p.Repo.ID, Sort: "pushed", Page: p.Num(), Per: 30})
	if err != nil {
		return err
	}
	return p.Render("repo/forks", M{"Tab": "code", "Repos": l, "Pager": p.pager(30, n), "Title": "Forks"})
}

// homes lists the accounts that the viewer can put a repository into.
// Homes are the accounts where the viewer can put something new.
func (p *Page) Homes() []*core.User { return p.homes() }

func (p *Page) homes() []*core.User {
	out := []*core.User{p.User}
	l, _ := p.S.Orgs(p.Ctx, p.User.ID)
	for _, o := range l {
		if p.S.NeedOrg(p.Ctx, o, "admin", true) == nil || o.Prefs.V.MembersCreate == nil || *o.Prefs.V.MembersCreate {
			out = append(out, o)
		}
	}
	return out
}

func (w *Web) forkForm(p *Page) error {
	return p.Render("repo/fork", M{"Tab": "code", "Homes": p.homes(), "Title": "Fork"})
}

func (w *Web) fork(p *Page) error {
	to, err := w.S.UserByLogin(p.Ctx, p.Login("owner"))
	if err != nil {
		return core.Invalid("Repository", "owner", "missing", "Pick an account for the fork.")
	}
	r, err := w.S.Fork(p.Ctx, p.Repo, to, core.ForkOptions{Name: p.F("name"), OnlyBranch: p.On("only")})
	if err != nil {
		return err
	}
	if d := p.F("description"); d != "" && d != r.Desc {
		r.Desc = d
		if err := w.S.SaveRepo(p.Ctx, r, "description"); err != nil {
			return err
		}
	}
	return p.Go("/" + r.Full())
}

func (w *Web) syncFork(p *Page) error {
	b := p.F("branch")
	how, _, err := w.S.SyncFork(p.Ctx, p.Repo, b, p.On("discard"))
	if err != nil {
		return err
	}
	return p.Back(map[string]string{"none": b + " was up to date already.", "fast-forward": b + " was brought up to date.", "merge": "The changes were merged into " + b + "."}[how])
}

// HasBranch reports whether a branch is still there.
func (p *Page) HasBranch(name string) bool {
	return slices.Contains(memo(p, "branches", func() []string { return branchNames(p) }), name)
}

func (w *Web) activity(p *Page) error {
	q, args := "WHERE t.repo_id=?", []any{p.Repo.ID}
	if r := p.Q("ref"); r != "" {
		q, args = q+" AND t.ref=?", append(args, "refs/heads/"+r)
	}
	if k := p.Q("kind"); k != "" {
		q, args = q+" AND t.kind=?", append(args, k)
	}
	if a := p.Q("actor"); a != "" {
		u, _ := w.S.UserByLogin(p.Ctx, strings.TrimPrefix(a, "@"))
		if u == nil {
			u = &core.User{ID: -1}
		}
		q, args = q+" AND t.actor_id=?", append(args, u.ID)
	}
	n, err := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM activity t "+q, args...)
	if err != nil {
		return err
	}
	l, err := db.Many[core.Activity](p.Ctx, w.S.DB, q+fmt.Sprintf(" ORDER BY t.id DESC LIMIT 30 OFFSET %d", (p.Num()-1)*30), args...)
	if err != nil {
		return err
	}
	return p.Render("repo/activity", M{"Tab": "code", "Rows": l, "Pager": p.pager(30, int(n)), "Title": "Activity"})
}

func (w *Web) deployments(p *Page) error {
	l, err := db.Many[core.Deployment](p.Ctx, w.S.DB, "WHERE t.repo_id=? ORDER BY t.id DESC LIMIT 60", p.Repo.ID)
	if err != nil {
		return err
	}
	envs, err := w.S.Environments(p.Ctx, p.Repo.ID)
	if err != nil {
		return err
	}
	var out []M
	for _, x := range l {
		if e := p.V("env"); e != "" && e != x.Environment {
			continue
		}
		st, _ := w.S.LastDeploymentStatus(p.Ctx, x.ID)
		out = append(out, M{"D": x, "S": st})
	}
	return p.Render("repo/deployments", M{"Tab": "code", "Rows": out, "Envs": envs, "Env": p.V("env"), "Title": "Deployments"})
}

func (w *Web) commitComment(p *Page) error {
	c, err := w.S.AddCommitComment(p.Ctx, p.Repo, p.V("id"), p.Text("body"), p.F("path"), p.FN("line"))
	if err != nil {
		return err
	}
	return p.Go(p.Path("/commit/%s", p.V("id")) + "#comment-" + itoa(c.ID))
}

// ProjectPath is the address of a project.
func (p *Page) ProjectPath(x *core.Project) string {
	o := p.U(x.OwnerID)
	if o == nil {
		return "#"
	}
	if o.IsOrg() {
		return "/orgs/" + o.Login + "/projects/" + itoa(x.Number)
	}
	return "/users/" + o.Login + "/projects/" + itoa(x.Number)
}

// At reports whether a menu entry is the page one is on.
func (p *Page) At(path string) bool { return p.R.URL.Path == path }

// PullPath is the address of a pull request, which may be in the repository
// that this one was forked from.
func (p *Page) PullPath(i *core.Issue) string {
	r := p.Repo
	if i.RepoID != r.ID {
		var err error
		if r, err = p.S.RepoByID(p.Ctx, i.RepoID); err != nil {
			return "#"
		}
	}
	return issuePath(r, i)
}
