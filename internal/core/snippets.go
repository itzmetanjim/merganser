package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// SnippetGit opens the repository of a snippet.
func (a *Service) SnippetGit(s *Snippet) *git.Repo {
	return &git.Repo{Path: a.GitPath(s.Dir), Format: s.Format}
}

// SnippetFile is a file of a snippet. A nil Text in an edit deletes it.
type SnippetFile struct {
	Name   string
	Text   *string
	Rename string
	ID     string
	Size   int64
}

// Content is the text of the file, empty when it is too big to load.
func (f SnippetFile) Content() string {
	if f.Text == nil {
		return ""
	}
	return *f.Text
}

func snippetName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || strings.ContainsAny(n, "/\\\x00\n") || n == ".git" || n == "." || n == ".." {
		return "", Invalid("Gist", "files", "invalid", "%q can't be a file name.", n)
	}
	return n, nil
}

// CreateSnippet stores loose files.
func (a *Service) CreateSnippet(ctx context.Context, desc string, public bool, files []SnippetFile, format string) (*Snippet, error) {
	u, err := NeedScope(ctx, "gist", "gists", true)
	if err != nil {
		return nil, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if !a.Cfg.Components.Snippets {
		return nil, ErrNotFound
	}
	if len(files) == 0 {
		return nil, Invalid("Gist", "files", "missing_field", "A snippet needs at least one file.")
	}
	if err := fits("Gist", fit{"description", desc, 1000}); err != nil {
		return nil, err
	}
	f, err := oid.ParseFormat(format, oid.Format(a.Cfg.Instance.ObjectFormat))
	if err != nil {
		return nil, Invalid("Gist", "hash_algorithm", "invalid", "hash_algorithm must be sha1 or sha256")
	}
	s := &Snippet{UID: RandHex(16), OwnerID: u.ID, Desc: desc, Public: public, Dir: newDir(), Format: f, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	g, err := git.Init(ctx, a.GitPath(s.Dir), f, "main")
	if err != nil {
		return nil, err
	}
	if err := a.writeSnippet(ctx, s, g, files); err != nil {
		return nil, err
	}
	return s, db.Insert(ctx, a.DB, s)
}

func (a *Service) writeSnippet(ctx context.Context, s *Snippet, g *git.Repo, files []SnippetFile) error {
	var ch []git.Change
	total := 0
	for _, f := range files {
		n, err := snippetName(f.Name)
		if err != nil {
			return err
		}
		if f.Text == nil && f.Rename == "" {
			ch = append(ch, git.Change{Path: n, Delete: true})
			continue
		}
		to := n
		if f.Rename != "" && f.Rename != n {
			if to, err = snippetName(f.Rename); err != nil {
				return err
			}
			ch = append(ch, git.Change{Path: n, Delete: true})
		}
		c := git.Change{Path: to}
		if f.Text != nil {
			if *f.Text == "" {
				return Invalid("Gist", "files", "missing_field", "%s is empty.", to)
			}
			total += len(*f.Text)
			c.Data = []byte(*f.Text)
		} else {
			o, err := g.Blob("main", n)
			if err != nil {
				return ErrNotFound
			}
			c.ID = o.ID
		}
		ch = append(ch, c)
	}
	if total > a.Cfg.Limits.FileMB<<20 {
		return Bad(422, "The files are too big for a snippet.")
	}
	base, old := "", g.Zero()
	var parents []string
	if id, err := g.Branch("main"); err == nil {
		base, old, parents = id, id, []string{id}
	}
	tree, err := g.WriteTree(ctx, base, ch)
	if err != nil {
		return err
	}
	if tree == g.Format.EmptyTree() {
		return Invalid("Gist", "files", "missing_field", "A snippet needs at least one file.")
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.CommitTree(ctx, tree, parents, author, committer, "", sign)
	if err != nil {
		return err
	}
	if err := g.UpdateRef(ctx, "refs/heads/main", id, old, "edit"); err != nil {
		return err
	}
	s.Files = a.snippetNames(ctx, s)
	return nil
}

// snippetNames are the names of the files, as Files keeps them.
func (a *Service) snippetNames(ctx context.Context, s *Snippet) string {
	g, out := a.SnippetGit(s), "\n"
	es, _ := g.Tree(ctx, g.Head(ctx), "", false)
	for _, e := range es {
		if e.Type == "blob" {
			out += lower(e.Path) + "\n"
		}
	}
	return out
}

// Snippet finds a snippet. Secret ones open for anyone who has the address.
func (a *Service) Snippet(ctx context.Context, uid string) (*Snippet, error) {
	if !a.Cfg.Components.Snippets || a.Cfg.Instance.Private && From(ctx).User == nil {
		return nil, ErrNotFound
	}
	s, err := db.One[Snippet](ctx, a.DB, "WHERE t.uid=?", uid)
	return s, notFound(err)
}

// NeedSnippet checks that the viewer owns a snippet.
func (a *Service) NeedSnippet(ctx context.Context, s *Snippet) error {
	u, err := NeedScope(ctx, "gist", "gists", true)
	if err != nil {
		return err
	}
	if u.ID != s.OwnerID {
		return ErrNotFound
	}
	return nil
}

// EditSnippet changes files or the description.
func (a *Service) EditSnippet(ctx context.Context, s *Snippet, desc *string, public *bool, files []SnippetFile) error {
	if err := a.NeedSnippet(ctx, s); err != nil {
		return err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return err
	}
	defer a.Lock("snippet:" + s.UID)()
	if len(files) > 0 {
		if err := a.writeSnippet(ctx, s, a.SnippetGit(s), files); err != nil {
			return err
		}
	}
	if desc != nil {
		if err := fits("Gist", fit{"description", *desc, 1000}); err != nil {
			return err
		}
		s.Desc = *desc
	}
	if public != nil {
		s.Public = *public
	}
	s.UpdatedAt = db.Now()
	return db.Save(ctx, a.DB, s, "description", "files", "public", "updated_at")
}

// SnippetFiles lists the files at a revision, the newest by default.
func (a *Service) SnippetFiles(ctx context.Context, s *Snippet, rev string) ([]SnippetFile, error) {
	g := a.SnippetGit(s)
	if rev == "" {
		rev = g.Head(ctx)
	}
	es, err := g.Tree(ctx, rev, "", false)
	if err != nil {
		return nil, ErrNotFound
	}
	var out []SnippetFile
	for _, e := range es {
		if e.Type != "blob" {
			continue
		}
		f := SnippetFile{Name: e.Path, ID: e.ID, Size: e.Size}
		if e.Size <= 1<<20 {
			o, err := g.Read(e.ID)
			if err != nil {
				return nil, err
			}
			t := string(o.Data)
			f.Text = &t
		}
		out = append(out, f)
	}
	return out, nil
}

// DeleteSnippet removes a snippet for good.
func (a *Service) DeleteSnippet(ctx context.Context, s *Snippet) error {
	if err := a.NeedSnippet(ctx, s); err != nil {
		if u := From(ctx).User; u == nil || !u.Admin {
			return err
		}
	}
	return a.dropSnippet(ctx, s)
}

func (a *Service) dropSnippet(ctx context.Context, s *Snippet) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM comments WHERE kind='snippet' AND subject_id=?", s.ID)
		a.DB.Exec(ctx, "DELETE FROM snippet_stars WHERE snippet_id=?", s.ID)
		if _, err := a.DB.Exec(ctx, "DELETE FROM snippets WHERE id=?", s.ID); err != nil {
			return err
		}
		db.After(ctx, func() { a.removePath(a.GitPath(s.Dir)) })
		return nil
	})
}

// ForkSnippet copies somebody's snippet.
func (a *Service) ForkSnippet(ctx context.Context, s *Snippet) (*Snippet, error) {
	u, err := NeedScope(ctx, "gist", "gists", true)
	if err != nil {
		return nil, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if have, err := db.One[Snippet](ctx, a.DB, "WHERE t.owner_id=? AND t.fork_of=?", u.ID, s.ID); err == nil {
		return have, nil
	}
	if s.OwnerID == u.ID {
		return nil, Bad(422, "You cannot fork your own gist.")
	}
	n := &Snippet{UID: RandHex(16), OwnerID: u.ID, Desc: s.Desc, Files: s.Files, Public: s.Public, Dir: newDir(), Format: s.Format, ForkOf: s.ID, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if _, err := git.Clone(ctx, a.GitPath(s.Dir), a.GitPath(n.Dir), true); err != nil {
		return nil, err
	}
	return n, db.Insert(ctx, a.DB, n)
}

// StarSnippet stars a snippet.
func (a *Service) StarSnippet(ctx context.Context, s *Snippet, on bool) error {
	u, err := NeedScope(ctx, "gist", "gists", true)
	if err != nil {
		return err
	}
	if on {
		if err := a.NeedAddress(ctx); err != nil {
			return err
		}
		_, err = a.DB.Exec(ctx, "INSERT INTO snippet_stars (user_id,snippet_id,created_at) VALUES (?,?,?) ON CONFLICT DO NOTHING", u.ID, s.ID, db.Now())
	} else {
		_, err = a.DB.Exec(ctx, "DELETE FROM snippet_stars WHERE user_id=? AND snippet_id=?", u.ID, s.ID)
	}
	return err
}

// SnippetFilter picks snippets.
type SnippetFilter struct {
	Owner     int64
	Starred   int64
	Since     int64
	Text      string
	Public    bool // only what everybody finds
	Page, Per int
}

// Snippets lists snippets: all of the viewer's own, and public ones of others.
func (a *Service) Snippets(ctx context.Context, f SnippetFilter) ([]*Snippet, int, error) {
	id := From(ctx).ID()
	if _, err := NeedScope(ctx, "gist", "gists", false); err != nil {
		id = 0
	}
	q, args := "WHERE (t.public=1 OR t.owner_id=?)", []any{id}
	add := func(s string, v ...any) { q += " AND " + s; args = append(args, v...) }
	if f.Owner != 0 {
		add("t.owner_id=?", f.Owner)
	}
	if f.Starred != 0 {
		add("t.id IN (SELECT snippet_id FROM snippet_stars WHERE user_id=?)", f.Starred)
	}
	if f.Since != 0 {
		add("t.updated_at>=?", f.Since)
	}
	if f.Public {
		add("t.public=1")
	}
	if f.Text != "" {
		// Snippets from before names were kept.
		old, _ := db.Many[Snippet](ctx, a.DB, q+" AND t.files='' ORDER BY t.id DESC LIMIT 2000", args...)
		for _, s := range old {
			a.DB.Exec(ctx, "UPDATE snippets SET files=? WHERE id=?", a.snippetNames(ctx, s), s.ID)
		}
		x := "%" + lower(likeEscape(f.Text)) + "%"
		add("(LOWER(t.description) LIKE ? OR t.files LIKE ?)", x, x)
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM snippets t "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	if f.Per == 0 {
		f.Per = 30
	}
	l, err := db.Many[Snippet](ctx, a.DB, fmt.Sprintf("%s ORDER BY t.updated_at DESC, t.id DESC LIMIT %d OFFSET %d", q, f.Per, max(0, f.Page-1)*f.Per), args...)
	return l, int(n), err
}

// AddSnippetComment comments on a snippet.
func (a *Service) AddSnippetComment(ctx context.Context, s *Snippet, body string) (*Comment, error) {
	u, err := NeedScope(ctx, "gist", "gists", true)
	if err != nil {
		return nil, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if a.Blocked(ctx, s.OwnerID, u.ID) {
		return nil, Forbid("You can't comment here.")
	}
	if strings.TrimSpace(body) == "" {
		return nil, Invalid("GistComment", "body", "missing_field", "Body can't be blank")
	}
	c := &Comment{Kind: OnSnippet, SubjectID: s.ID, AuthorID: u.ID, Body: body, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, c); err != nil {
		return nil, err
	}
	s.Comments++
	_, err = a.DB.Exec(ctx, "UPDATE snippets SET comments=comments+1 WHERE id=?", s.ID)
	return c, err
}

// SnippetTitle is the name of the first file.
func SnippetTitle(files []SnippetFile) string {
	if len(files) == 0 {
		return "snippet"
	}
	l := slices.Clone(files)
	slices.SortFunc(l, func(x, y SnippetFile) int { return strings.Compare(x.Name, y.Name) })
	return l[0].Name
}
