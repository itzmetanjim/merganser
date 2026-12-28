package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/go-enry/go-enry/v2"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// FileCommit is a commit made on the server.
type FileCommit struct {
	Branch    string // where it goes
	From      string // branch or commit to start from, when Branch is new
	Message   string
	Changes   []git.Change
	Author    *git.Person
	Committer *git.Person
	Expect    map[string]string // path to the blob it must still have
	Amend     bool
	Real      bool // refuse when nothing would change
}

// CommitFiles writes files to a branch in one commit and gives its ID.
func (a *Service) CommitFiles(ctx context.Context, r *Repo, fc FileCommit) (string, error) {
	if fc.Branch == "" {
		fc.Branch = r.Branch
	}
	if err := a.NeedPush(ctx, r, fc.Branch); err != nil {
		return "", err
	}
	v := From(ctx)
	for _, c := range fc.Changes {
		if isWorkflow(c.Path) && v.Token != nil && v.tokenAllows(r, "workflows", true) != nil {
			return "", Forbid("This token can't change workflow files. It needs the workflow scope, or workflows: write.")
		}
	}
	g := a.Git(r)
	if !git.ValidBranch(fc.Branch) {
		return "", Invalid("Repository", "branch", "invalid", "%q can't be a branch name.", fc.Branch)
	}
	unlock := a.Lock(fmt.Sprintf("ref:%d:%s", r.ID, fc.Branch))
	defer unlock()
	old, err := g.Branch(fc.Branch)
	parent := old
	if err != nil {
		old = g.Zero()
		if fc.From != "" {
			if parent, err = a.Resolve(ctx, r, fc.From); err != nil {
				return "", ErrNotFound
			}
		} else if !g.IsEmpty(ctx) {
			return "", &Err{Status: 404, Message: "Branch " + fc.Branch + " not found"}
		}
	}
	for p, want := range fc.Expect {
		e, err := g.Entry(ctx, parent, p)
		switch {
		case err != nil && want != "":
			return "", ErrNotFound
		case err == nil && want == "":
			return "", Invalid("Repository", "sha", "missing", "%s already exists. Pass the \"sha\" of the file to replace it.", p)
		case err == nil && e.ID != want:
			return "", Bad(409, "%s does not match %s", p, want)
		}
	}
	tree, err := g.WriteTree(ctx, parent, fc.Changes)
	if err != nil {
		return "", Bad(422, "%v", err)
	}
	if fc.Real && parent != "" {
		if c, err := g.Commit(parent); err == nil && c.Tree == tree {
			return "", Bad(422, "Nothing is different from what is there already.")
		}
	}
	var parents []string
	if parent != "" {
		parents = []string{parent}
	}
	author, committer, sign := a.webPeople(ctx, fc.Author, fc.Committer)
	if r.Settings.V.Signoff || a.Owner(ctx, r).Prefs.V.SignoffRequired {
		fc.Message = signoff(fc.Message, author)
	}
	id, err := g.CommitTree(ctx, tree, parents, author, committer, fc.Message, sign)
	if err != nil {
		return "", err
	}
	return id, a.MoveRef(ctx, r, "refs/heads/"+fc.Branch, old, id, "push")
}

func signoff(msg string, p git.Person) string {
	l := fmt.Sprintf("Signed-off-by: %s <%s>", p.Name, p.Email)
	if strings.Contains(msg, l) {
		return msg
	}
	return strings.TrimRight(msg, "\n") + "\n\n" + l
}

// webPeople decides who a commit made here is by. Only commits with the
// server as committer are signed, since the signature vouches for them.
func (a *Service) webPeople(ctx context.Context, au, co *git.Person) (author, committer git.Person, sign git.Signer) {
	u := From(ctx).User
	if u == nil {
		u = &User{Login: "deploy", Name: "Deploy key"}
		if app := From(ctx).App; app != nil {
			u = a.UserByID(ctx, app.BotID)
		} else if t := From(ctx).Token; t != nil && t.Kind == TokenJob {
			u = a.CIBot(ctx)
		}
	}
	author, committer = a.CommitPerson(ctx, u), a.WebCommitter()
	sign = a.SignCommit
	if au != nil {
		author = *au
		if author.When.IsZero() {
			author.When = committer.When
		}
	}
	if co != nil {
		committer, sign = *co, nil
		if committer.When.IsZero() {
			committer.When = author.When
		}
		if au == nil {
			author = committer
		}
	}
	return
}

func isWorkflow(p string) bool {
	return strings.HasPrefix(p, ".github/workflows/") || strings.HasPrefix(p, ".forge/workflows/")
}

// CreateBranch makes a branch at a commit.
func (a *Service) CreateBranch(ctx context.Context, r *Repo, name, from string) (string, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return "", err
	}
	if !git.ValidBranch(name) {
		return "", Invalid("Reference", "ref", "invalid", "%q can't be a branch name.", name)
	}
	id, err := a.Resolve(ctx, r, from)
	if err != nil {
		return "", err
	}
	if _, err := a.Git(r).Branch(name); err == nil {
		return "", Bad(422, "Reference already exists")
	}
	return id, a.MoveRef(ctx, r, "refs/heads/"+name, a.Git(r).Zero(), id, "push")
}

// DeleteBranch removes a branch.
func (a *Service) DeleteBranch(ctx context.Context, r *Repo, name string) error {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	id, err := a.Git(r).Branch(name)
	if err != nil {
		return ErrNotFound
	}
	return a.MoveRef(ctx, r, "refs/heads/"+name, id, a.Git(r).Zero(), "push")
}

// RenameBranch renames a branch. Its pull requests, its site and the rules that
// name it come along, and the old name leads to the new one.
func (a *Service) RenameBranch(ctx context.Context, r *Repo, from, to string) error {
	need := Write
	if from == r.Branch || a.Protected(ctx, r, from) {
		need = Admin
	}
	if err := a.Need(ctx, r, need, "contents"); err != nil {
		if need == Admin && a.Need(ctx, r, Write, "contents") == nil {
			return Forbid("Only administrators can rename the default branch and branches with rules.")
		}
		return err
	}
	if !git.ValidBranch(to) {
		return Invalid("Branch", "new_name", "invalid", "%q can't be a branch name.", to)
	}
	g := a.Git(r)
	id, err := g.Branch(from)
	if err != nil {
		return ErrNotFound
	}
	if from == to {
		return Bad(422, "It has this name already.")
	}
	if _, err := g.Branch(to); err == nil {
		return Bad(422, "%s already exists.", to)
	}
	if err := a.CheckUpdate(ctx, r, g, RefUpdate{"refs/heads/" + to, g.Zero(), id}, ""); err != nil {
		return err
	}
	// Git keeps names like files in folders, so that x and x/y can't be there at
	// the same time.
	first := strings.HasPrefix(to, from+"/") || strings.HasPrefix(from, to+"/")
	if first {
		if err := g.DeleteRef(ctx, "refs/heads/"+from, id); err != nil {
			return err
		}
	}
	if err := g.UpdateRef(ctx, "refs/heads/"+to, id, g.Zero(), "rename"); err != nil {
		if first {
			g.UpdateRef(ctx, "refs/heads/"+from, id, g.Zero(), "rename")
		}
		return refClash(err)
	}
	if from == r.Branch {
		if err := g.SetHead(ctx, to); err != nil {
			return err
		}
		r.Branch = to
		if err := a.SaveRepo(ctx, r, "branch"); err != nil {
			return err
		}
	}
	if err := a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, x := range []struct {
			q    string
			args []any
		}{
			{"UPDATE pulls SET base_ref=? WHERE repo_id=? AND base_ref=? AND merged_at=0", []any{to, r.ID, from}},
			{"UPDATE pulls SET head_ref=? WHERE head_repo_id=? AND head_ref=? AND merged_at=0", []any{to, r.ID, from}},
			{"UPDATE merge_queue SET base_ref=? WHERE repo_id=? AND base_ref=?", []any{to, r.ID, from}},
			{"UPDATE sites SET branch=? WHERE repo_id=? AND branch=?", []any{to, r.ID, from}},
			{"DELETE FROM kv WHERE k=?", []any{movedKey(r, to)}},
		} {
			if _, err := a.DB.Exec(ctx, x.q, x.args...); err != nil {
				return err
			}
		}
		l, err := db.Many[Ruleset](ctx, a.DB, "WHERE t.repo_id=?", r.ID)
		if err != nil {
			return err
		}
		for _, x := range l {
			if x.Conditions.V.RefName.rename("refs/heads/"+from, "refs/heads/"+to) {
				if err := db.Save(ctx, a.DB, x, "conditions"); err != nil {
					return err
				}
			}
		}
		return a.Set(ctx, movedKey(r, from), to, 0)
	}); err != nil {
		return err
	}
	if first {
		return nil
	}
	return g.DeleteRef(ctx, "refs/heads/"+from, id)
}

func movedKey(r *Repo, branch string) string { return fmt.Sprintf("branch-was:%d:%s", r.ID, branch) }

// BranchNow gives the name that a renamed branch has now, or nothing.
func (a *Service) BranchNow(ctx context.Context, r *Repo, name string) string {
	for range 10 {
		if name = a.Get(ctx, movedKey(r, name)); name == "" {
			break
		}
		if _, err := a.Git(r).Branch(name); err == nil {
			return name
		}
	}
	return ""
}

var reRefClash = regexp.MustCompile(`'refs/(?:heads|tags)/([^']+)' exists; cannot create 'refs/(?:heads|tags)/([^']+)'`)

// refClash puts in words that git can't have two names, one inside the other.
func refClash(err error) error {
	if m := reRefClash.FindStringSubmatch(err.Error()); m != nil {
		return Bad(422, "There is %s already, so %s can't be there too. Git keeps names like files in folders.", m[1], m[2])
	}
	return err
}

// Config reads a file that the repository keeps for the host. The first
// directory that has it wins.
func (a *Service) Config(r *Repo, rev, name string) (string, []byte) {
	g := a.Git(r)
	for _, d := range ConfigDirs {
		if o, err := g.Blob(rev, d+name); err == nil {
			return d + name, o.Data
		}
	}
	return "", nil
}

// ConfigList lists files below a directory that the repository keeps for the
// host, such as issue templates.
func (a *Service) ConfigList(ctx context.Context, r *Repo, rev, dir string) []*git.Entry {
	g := a.Git(r)
	for _, d := range ConfigDirs {
		if es, err := g.Tree(ctx, rev, d+dir, false); err == nil && len(es) > 0 {
			return slices.DeleteFunc(es, func(e *git.Entry) bool { return e.Type != "blob" })
		}
	}
	return nil
}

var reReadme = regexp.MustCompile(`(?i)^readme(\.(md|markdown|mdown|mkdn|txt|rst|adoc|org))?$`)

// Readme finds the README of a directory.
func (a *Service) Readme(ctx context.Context, r *Repo, rev, dir string) *git.Entry {
	g := a.Git(r)
	dirs := []string{dir}
	if dir == "" {
		dirs = []string{".forge", ".github", "", "docs"}
	}
	for _, d := range dirs {
		es, err := g.Tree(ctx, rev, d, false)
		if err != nil {
			continue
		}
		var best *git.Entry
		for _, e := range es {
			if e.Type == "blob" && reReadme.MatchString(e.Name()) && (best == nil || strings.HasSuffix(lower(e.Name()), ".md")) {
				best = e
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

var reLicense = regexp.MustCompile(`(?i)^(un)?licen[cs]e(\.(md|txt|rst))?$|^copying(\.(md|txt))?$|^licen[cs]e-`)

// LicenseFile finds the licence of a repository.
func (a *Service) LicenseFile(ctx context.Context, r *Repo, rev string) *git.Entry {
	es, err := a.Git(r).Tree(ctx, rev, "", false)
	if err != nil {
		return nil
	}
	for _, e := range es {
		if e.Type == "blob" && reLicense.MatchString(e.Name()) {
			return e
		}
	}
	return nil
}

// updateInfo recomputes what is shown about a repository: languages, licence
// and size. It runs after pushes.
func (a *Service) updateInfo(ctx context.Context, t *Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	r, err := a.RepoByID(ctx, id)
	if err != nil {
		return nil
	}
	g := a.Git(r)
	g.Run(ctx, "commit-graph", "write", "--reachable", "--changed-paths", "--split")
	if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM activity WHERE repo_id=?", r.ID); n%50 == 0 {
		g.Run(ctx, "gc", "--quiet")
	}
	r.Size = g.Size(ctx)
	if head, err := g.Branch(r.Branch); err == nil {
		r.Languages.V, r.Language = a.languages(ctx, g, head)
		r.License = ""
		if e := a.LicenseFile(ctx, r, head); e != nil {
			if o, err := g.Read(e.ID); err == nil {
				r.License = DetectLicense(string(o.Data))
			}
		}
		for _, f := range a.afterInfo {
			a.safely("repository info", func() { f(ctx, r, head) })
		}
	}
	return a.SaveRepo(ctx, r, "size", "languages", "language", "license")
}

func (a *Service) languages(ctx context.Context, g *git.Repo, rev string) (map[string]int64, string) {
	es, err := g.Tree(ctx, rev, "", true)
	if err != nil {
		return nil, ""
	}
	out := map[string]int64{}
	read := 0
	for _, e := range es {
		if e.Type != "blob" || e.Size == 0 || e.IsLink() || enry.IsVendor(e.Path) || enry.IsDotFile(e.Path) || enry.IsDocumentation(e.Path) || enry.IsConfiguration(e.Path) {
			continue
		}
		var data []byte
		lang, sure := enry.GetLanguageByFilename(e.Path)
		if !sure {
			lang, sure = enry.GetLanguageByExtension(e.Path)
		}
		if !sure && read < 2000 && e.Size < 1<<20 {
			if o, err := g.Read(e.ID); err == nil {
				read++
				data = o.Data[:min(len(o.Data), 16<<10)]
				if enry.IsBinary(data) || enry.IsGenerated(e.Path, data) {
					continue
				}
				lang = enry.GetLanguage(path.Base(e.Path), data)
			}
		}
		if lang == "" {
			continue
		}
		if grp := enry.GetLanguageGroup(lang); grp != "" {
			lang = grp
		}
		if t := enry.GetLanguageType(lang); t != enry.Programming && t != enry.Markup {
			continue
		}
		out[lang] += e.Size
	}
	top := ""
	for l, n := range out {
		if n > out[top] || n == out[top] && l < top {
			top = l
		}
	}
	return out, top
}

// LanguageColor is the usual colour of a language.
func LanguageColor(l string) string { return enry.GetColor(l) }

// Wikis are repositories of their own, next to the code.

func (a *Service) wikiPath(r *Repo) string {
	return filepath.Join(a.Cfg.Instance.Data, "repos", strings.TrimSuffix(r.Dir, ".git")+".wiki.git")
}

// Wiki opens the wiki of a repository and makes it when needed.
func (a *Service) Wiki(ctx context.Context, r *Repo, create bool) (*git.Repo, error) {
	p := a.wikiPath(r)
	if _, err := os.Stat(p); err == nil {
		return &git.Repo{Path: p, Format: r.Format}, nil
	} else if !errors.Is(err, os.ErrNotExist) || !create {
		return nil, ErrNotFound
	}
	return git.Init(ctx, p, r.Format, "main")
}

// WikiPage is a page of a wiki.
type WikiPage struct {
	Title string
	Path  string
	Text  string
	ID    string // of the text
}

var wikiExt = []string{".md", ".markdown", ".txt"}

// WikiTitle turns a file name into a title.
func WikiTitle(p string) string {
	b := path.Base(p)
	return strings.ReplaceAll(strings.TrimSuffix(b, path.Ext(b)), "-", " ")
}

// WikiFile turns a title into a file name.
func WikiFile(title string) string {
	return strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(title), "/", "-"), " ", "-") + ".md"
}

// WikiPages lists the pages of a wiki.
func (a *Service) WikiPages(ctx context.Context, r *Repo) []WikiPage {
	g, err := a.Wiki(ctx, r, false)
	if err != nil {
		return nil
	}
	es, err := g.Tree(ctx, "HEAD", "", true)
	if err != nil {
		return nil
	}
	var out []WikiPage
	for _, e := range es {
		if e.Type == "blob" && slices.Contains(wikiExt, path.Ext(e.Path)) && !strings.HasPrefix(path.Base(e.Path), "_") {
			out = append(out, WikiPage{Title: WikiTitle(e.Path), Path: e.Path})
		}
	}
	slices.SortFunc(out, func(x, y WikiPage) int {
		if (lower(x.Title) == "home") != (lower(y.Title) == "home") {
			return map[bool]int{true: -1, false: 1}[lower(x.Title) == "home"]
		}
		return strings.Compare(lower(x.Title), lower(y.Title))
	})
	return out
}

// WikiPage loads a page by title.
func (a *Service) WikiPage(ctx context.Context, r *Repo, title, rev string) (*WikiPage, error) {
	g, err := a.Wiki(ctx, r, false)
	if err != nil {
		return nil, err
	}
	if rev == "" {
		rev = "HEAD"
	}
	want := lower(strings.TrimSuffix(WikiFile(title), ".md"))
	es, err := g.Tree(ctx, rev, "", true)
	if err != nil {
		return nil, ErrNotFound
	}
	for _, e := range es {
		b := path.Base(e.Path)
		if e.Type == "blob" && slices.Contains(wikiExt, path.Ext(b)) && lower(strings.TrimSuffix(b, path.Ext(b))) == want {
			o, err := g.Read(e.ID)
			if err != nil {
				return nil, err
			}
			return &WikiPage{WikiTitle(e.Path), e.Path, string(o.Data), e.ID}, nil
		}
	}
	return nil, ErrNotFound
}

// WikiOn reports whether a repository has a wiki.
func (a *Service) WikiOn(r *Repo) bool { return a.Cfg.Components.Wiki && !r.Settings.V.NoWiki }

// NeedWiki checks that the viewer may edit the wiki.
func (a *Service) NeedWiki(ctx context.Context, r *Repo) error {
	need := Read
	if r.Private() || r.Settings.V.WikiWriters {
		need = Write
	}
	if !a.WikiOn(r) {
		return ErrNotFound
	}
	if From(ctx).User == nil && From(ctx).Token == nil {
		return ErrLogin
	}
	return a.Need(ctx, r, need, "contents")
}

// SaveWikiPage writes, renames or deletes a page. An empty old title makes a
// new page, an empty new title deletes it.
func (a *Service) SaveWikiPage(ctx context.Context, r *Repo, old, title, text, message string) error {
	if err := a.NeedWiki(ctx, r); err != nil {
		return err
	}
	g, err := a.Wiki(ctx, r, true)
	if err != nil {
		return err
	}
	defer a.Lock(fmt.Sprintf("wiki:%d", r.ID))()
	var ch []git.Change
	act := "created"
	file := WikiFile(title)
	if old != "" {
		p, err := a.WikiPage(ctx, r, old, "")
		if err != nil {
			return err
		}
		act = "edited"
		if title == "" || lower(WikiFile(p.Title)) != lower(WikiFile(title)) {
			ch = append(ch, git.Change{Path: p.Path, Delete: true})
		} else {
			file = p.Path
		}
	}
	if title != "" {
		if strings.Trim(title, " -.") == "" {
			return Invalid("Wiki", "title", "missing_field", "A page needs a title.")
		}
		if err := fits("Wiki", fit{"title", title, 200}); err != nil {
			return err
		}
		if len(ch) > 0 || old == "" {
			if x, err := a.WikiPage(ctx, r, title, ""); err == nil {
				return Invalid("Wiki", "title", "already_exists", "There already is a page called %s.", x.Title)
			}
		}
		ch = append(ch, git.Change{Path: file, Data: []byte(text)})
	}
	if message == "" {
		message = map[bool]string{true: "Update ", false: "Create "}[old != ""] + title
		if title == "" {
			message = "Delete " + old
		}
	}
	head, _ := g.Branch(g.Head(ctx))
	tree, err := g.WriteTree(ctx, head, ch)
	if err != nil {
		return Bad(422, "%v", err)
	}
	var ps []string
	was := g.Zero()
	if head != "" {
		ps, was = []string{head}, head
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.CommitTree(ctx, tree, ps, author, committer, message, sign)
	if err != nil {
		return err
	}
	if err := g.UpdateRef(ctx, "refs/heads/"+g.Head(ctx), id, was, "wiki"); err != nil {
		return err
	}
	if title != "" {
		a.Emit(ctx, &Event{Name: "gollum", Repo: r, Sender: From(ctx).User, Extra: map[string]any{"pages": []any{map[string]any{"page_name": strings.TrimSuffix(file, ".md"), "title": title, "summary": nil, "action": act, "sha": id, "html_url": a.Cfg.Instance.URL + "/" + r.Full() + "/wiki/" + strings.TrimSuffix(file, ".md")}}}})
	}
	return nil
}

func (a *Service) wikiChanges(ctx context.Context, r *Repo, us []RefUpdate) []any {
	g, err := a.Wiki(ctx, r, false)
	out := []any{}
	if err != nil {
		return out
	}
	for _, u := range us {
		if u.Deleted() {
			continue
		}
		base := u.Old
		if oid.IsZero(base) {
			base = ""
		}
		fs, _ := g.Diff(ctx, base, u.New, git.DiffOptions{StatOnly: true, MaxFiles: 100})
		for _, f := range fs {
			if f.Status == "removed" || !slices.Contains(wikiExt, path.Ext(f.New)) {
				continue
			}
			n := strings.TrimSuffix(path.Base(f.New), path.Ext(f.New))
			out = append(out, map[string]any{"page_name": n, "title": WikiTitle(f.New), "summary": nil, "action": map[bool]string{true: "created", false: "edited"}[f.Status == "added"], "sha": u.New, "html_url": a.Cfg.Instance.URL + "/" + r.Full() + "/wiki/" + n})
		}
	}
	return out
}

// CIBot is the account that CI jobs act as.
func (a *Service) CIBot(ctx context.Context) *User {
	u, err := db.One[User](ctx, a.DB, "WHERE t.kind='bot' AND t.lower_login='ci[bot]'")
	if err != nil {
		return Ghost
	}
	return u
}

// BotAccount finds or makes the account that a part of the server writes with.
func (a *Service) BotAccount(ctx context.Context, name, display string) (*User, error) {
	l := strings.ToLower(name) + "[bot]"
	u, err := db.One[User](ctx, a.DB, "WHERE t.kind='bot' AND t.lower_login=?", l)
	if err == nil {
		if u.Name != display {
			u.Name = display
			err = a.SaveUser(ctx, u, "name")
		}
		return u, err
	}
	u = &User{Login: name + "[bot]", Lower: l, Kind: KindBot, Name: display, Status: "active", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return u, db.Insert(ctx, a.DB, u)
}
