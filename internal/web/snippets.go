package web

import (
	"path"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/markup"
)

func (w *Web) snippetsOn(p *Page) error {
	if !w.S.Cfg.Components.Snippets {
		return core.ErrNotFound
	}
	return nil
}

type snippetRow struct {
	*core.Snippet
	By    *core.User
	Name  string
	Lines []any
	Files int
	Stars int64
}

func (w *Web) snippetRows(p *Page, l []*core.Snippet) []*snippetRow {
	var out []*snippetRow
	for _, s := range l {
		x := &snippetRow{Snippet: s, By: p.U(s.OwnerID)}
		fs, err := w.S.SnippetFiles(p.Ctx, s, "")
		if err != nil || len(fs) == 0 {
			continue
		}
		x.Name, x.Files = fs[0].Name, len(fs)
		x.Stars, _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM snippet_stars WHERE snippet_id=?", s.ID)
		for i, h := range markup.Highlight(fs[0].Name, "", firstLines(fs[0].Content(), 10)) {
			if i < 10 {
				x.Lines = append(x.Lines, h)
			}
		}
		out = append(out, x)
	}
	return out
}

func firstLines(s string, n int) string {
	l := strings.SplitN(s, "\n", n+1)
	return strings.Join(l[:min(n, len(l))], "\n")
}

func (w *Web) snippetList(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	f := core.SnippetFilter{Text: p.Q("q"), Page: p.Num(), Per: 10}
	d := M{"Title": "Snippets"}
	f.Public = p.V("login") == ""
	if u := p.V("login"); u != "" {
		x, err := w.S.UserByLogin(p.Ctx, u)
		if err != nil {
			return err
		}
		if p.Q("starred") != "" {
			f.Starred = x.ID
		} else {
			f.Owner = x.ID
		}
		d["Of"], d["Title"] = x, "Snippets of "+x.Display()
	}
	l, n, err := w.S.Snippets(p.Ctx, f)
	if err != nil {
		return err
	}
	d["Rows"], d["Pager"] = w.snippetRows(p, l), p.pager(10, n)
	return p.Render("snippets/list", d)
}

func (w *Web) snippetForm(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	d := M{"Title": "New snippet", "Files": []core.SnippetFile{{}}}
	if id := p.V("uid"); id != "" {
		s, err := w.S.Snippet(p.Ctx, id)
		if err != nil {
			return err
		}
		if err := w.S.NeedSnippet(p.Ctx, s); err != nil {
			return err
		}
		fs, err := w.S.SnippetFiles(p.Ctx, s, "")
		if err != nil {
			return err
		}
		d["X"], d["Files"], d["Title"] = s, fs, "Edit the snippet"
	}
	if p.Q("more") != "" {
		d["Files"] = append(d["Files"].([]core.SnippetFile), core.SnippetFile{})
	}
	return p.Render("snippets/form", d)
}

func (w *Web) snippetSave(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	names, texts, olds := p.R.Form["name"], p.R.Form["text"], p.R.Form["old"]
	if names == nil {
		p.R.ParseMultipartForm(32 << 20)
		names, texts, olds = p.R.Form["name"], p.R.Form["text"], p.R.Form["old"]
	}
	var fs []core.SnippetFile
	kept := map[string]bool{}
	for i := range names {
		if i >= len(texts) {
			break
		}
		n, t := strings.TrimSpace(names[i]), strings.ReplaceAll(texts[i], "\r\n", "\n")
		if t == "" {
			continue
		}
		if n == "" {
			n = "snippet" + itoa(int64(i+1)) + ".txt"
		}
		if kept[n] {
			return core.Invalid("Gist", "files", "invalid", "Two files are called %s.", n)
		}
		kept[n] = true
		fs = append(fs, core.SnippetFile{Name: n, Text: &t})
	}
	desc := p.F("description")
	if id := p.V("uid"); id != "" {
		s, err := w.S.Snippet(p.Ctx, id)
		if err != nil {
			return err
		}
		if len(fs) == 0 {
			return core.Invalid("Gist", "files", "missing_field", "A snippet needs at least one file.")
		}
		for _, o := range olds {
			if o != "" && !kept[o] {
				fs = append(fs, core.SnippetFile{Name: o})
			}
		}
		pub := p.F("public") == "1"
		if err := w.S.EditSnippet(p.Ctx, s, &desc, &pub, fs); err != nil {
			return err
		}
		return p.Go("/gist/" + s.UID)
	}
	s, err := w.S.CreateSnippet(p.Ctx, desc, p.F("public") == "1", fs, "")
	if err != nil {
		return err
	}
	return p.Go("/gist/" + s.UID)
}

type snippetPart struct {
	Name, Lang, Anchor string
	Size               int
	Doc                any
	Lines              []any
	Raw                string
}

func (w *Web) snippet(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	s, err := w.S.Snippet(p.Ctx, p.V("uid"))
	if err != nil {
		return err
	}
	rev := p.Q("rev")
	fs, err := w.S.SnippetFiles(p.Ctx, s, rev)
	if err != nil {
		return err
	}
	var parts []*snippetPart
	for _, f := range fs {
		x := &snippetPart{Name: f.Name, Lang: langOf(f.Name), Anchor: "file-" + markup.Anchor(f.Name), Size: int(f.Size), Raw: "/gist/" + s.UID + "/raw/" + escPath(f.Name)}
		if rev != "" {
			x.Raw += "?rev=" + rev
		}
		if markup.IsMarkdown(f.Name) && p.Q("plain") == "" {
			x.Doc = p.Mark.Markdown(p.Ctx, f.Content(), markup.Options{})
		} else {
			for _, h := range markup.Highlight(f.Name, "", f.Content()) {
				x.Lines = append(x.Lines, h)
			}
		}
		parts = append(parts, x)
	}
	l, err := db.Many[core.Comment](p.Ctx, w.S.DB, "WHERE t.kind='snippet' AND t.subject_id=? ORDER BY t.id", s.ID)
	if err != nil {
		return err
	}
	said, err := p.comments("comment", l)
	if err != nil {
		return err
	}
	for _, x := range said {
		x.Base = "/gist/" + s.UID + "/comments/" + itoa(x.ID)
		x.Save = x.Base + "/edit"
		x.CanDrop = x.Mine || p.User != nil && p.User.ID == s.OwnerID
	}
	p.Base = "/gist/" + s.UID
	d := M{"Title": fs[0].Name, "X": s, "By": p.U(s.OwnerID), "Parts": parts, "Said": said, "Mine": p.User != nil && w.S.NeedSnippet(p.Ctx, s) == nil, "Rev": rev}
	d["Stars"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM snippet_stars WHERE snippet_id=?", s.ID)
	d["Forks"], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM snippets WHERE fork_of=?", s.ID)
	if p.User != nil {
		d["Starred"] = w.S.DB.Has(p.Ctx, "SELECT 1 FROM snippet_stars WHERE snippet_id=? AND user_id=?", s.ID, p.User.ID)
	}
	if s.ForkOf != 0 {
		if o, err := db.ByID[core.Snippet](p.Ctx, w.S.DB, s.ForkOf); err == nil && o.Public {
			d["From"], d["FromBy"] = o, p.U(o.OwnerID)
		}
	}
	g := w.S.SnippetGit(s)
	if h, err := g.Log(p.Ctx, git.LogOptions{Rev: "HEAD", Limit: 50}); err == nil {
		d["Log"] = p.commitViews(h)
	}
	return p.Render("snippets/view", d)
}

func (w *Web) snippetRaw(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	s, err := w.S.Snippet(p.Ctx, p.V("uid"))
	if err != nil {
		return err
	}
	rev, name := p.Q("rev"), p.V("file")
	if a, b, ok := strings.Cut(name, "/"); ok { // raw/REVISION/NAME, as the API links it
		rev, name = a, b
	}
	fs, err := w.S.SnippetFiles(p.Ctx, s, rev)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if f.Name == name || name == "" {
			return p.file(path.Base(f.Name), rawType(f.Name, []byte(f.Content())), f.Size, strings.NewReader(f.Content()), false)
		}
	}
	return core.ErrNotFound
}

func (w *Web) snippetAct(p *Page) error {
	if err := w.snippetsOn(p); err != nil {
		return err
	}
	s, err := w.S.Snippet(p.Ctx, p.V("uid"))
	if err != nil {
		return err
	}
	at := "/gist/" + s.UID
	switch p.V("act") {
	case "star":
		err = w.S.StarSnippet(p.Ctx, s, p.On("on"))
	case "fork":
		f, err := w.S.ForkSnippet(p.Ctx, s)
		if err != nil {
			return err
		}
		return p.Go("/gist/" + f.UID)
	case "delete":
		if err := w.S.DeleteSnippet(p.Ctx, s); err != nil {
			return err
		}
		return p.Go("/gist/by/"+p.User.Login, "Deleted the snippet.")
	case "comment":
		c, err := w.S.AddSnippetComment(p.Ctx, s, p.Text("body"))
		if err != nil {
			return err
		}
		return p.Go(at + "#comment-" + itoa(c.ID))
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(at)
}

func (w *Web) snippetComment(p *Page) error {
	s, err := w.S.Snippet(p.Ctx, p.V("uid"))
	if err != nil {
		return err
	}
	c, err := db.ByID[core.Comment](p.Ctx, w.S.DB, p.N("id"))
	if err != nil || c.Kind != core.OnSnippet || c.SubjectID != s.ID {
		return core.ErrNotFound
	}
	switch p.V("act") {
	case "edit":
		err = w.S.EditComment(p.Ctx, nil, c, p.Text("body"))
	case "delete":
		err = w.S.DeleteComment(p.Ctx, nil, c)
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go("/gist/" + s.UID)
}

func langOf(name string) string { l, _ := core.FileType(name); return l }
