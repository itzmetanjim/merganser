package web

import (
	"html/template"
	"path"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/markup"
)

func wikiSlug(title string) string { return strings.ReplaceAll(title, " ", "-") }

func (w *Web) wikiData(p *Page) (M, error) {
	if !w.S.WikiOn(p.Repo) {
		return nil, core.ErrNotFound
	}
	pages := w.S.WikiPages(p.Ctx, p.Repo)
	d := M{"Tab": "wiki", "Pages": pages, "MayWrite": p.User != nil && w.S.NeedWiki(p.Ctx, p.Repo) == nil && !p.Repo.Archived}
	for _, k := range []string{"_Sidebar", "_Footer"} {
		if x, err := w.S.WikiPage(p.Ctx, p.Repo, k, ""); err == nil {
			d[k[1:]] = p.wikiText(x)
		}
	}
	return d, nil
}

func (p *Page) wikiText(x *core.WikiPage) any {
	if markup.IsMarkdown(x.Path) {
		return p.Mark.Markdown(p.Ctx, x.Text, markup.Options{Repo: p.Repo, Wiki: true})
	}
	return template.HTML("<pre>" + template.HTMLEscapeString(x.Text) + "</pre>")
}

func (w *Web) wiki(p *Page) error {
	d, err := w.wikiData(p)
	if err != nil {
		return err
	}
	title := p.V("page")
	if title == "" {
		title = "Home"
	}
	rev := p.Q("rev")
	x, err := w.S.WikiPage(p.Ctx, p.Repo, title, rev)
	if err != nil {
		if p.V("page") == "" && len(d["Pages"].([]core.WikiPage)) > 0 {
			return p.Go(p.Path("/wiki/%s", escPath(wikiSlug(d["Pages"].([]core.WikiPage)[0].Title))))
		}
		d["Title"], d["Missing"] = "Wiki", strings.ReplaceAll(title, "-", " ")
		return p.render(map[bool]int{true: 200, false: 404}[p.V("page") == ""], "repo/wiki", d)
	}
	if ext := path.Ext(p.V("page")); ext != "" && !markup.IsMarkdown(p.V("page")) {
		return w.wikiFile(p)
	}
	d["Title"], d["X"], d["Slug"], d["Rev"], d["HTML"] = x.Title, x, wikiSlug(x.Title), rev, p.wikiText(x)
	d["Toc"] = toc(x)
	if g, err := w.S.Wiki(p.Ctx, p.Repo, false); err == nil {
		if l, err := g.Log(p.Ctx, git.LogOptions{Rev: orHead(rev), Path: x.Path, Limit: 1}); err == nil && len(l) > 0 {
			d["Last"] = p.commitView(l[0])
		}
	}
	return p.Render("repo/wiki", d)
}

func orHead(s string) string {
	if s == "" {
		return "HEAD"
	}
	return s
}

// toc lists the headings of a page.
func toc(x *core.WikiPage) []M {
	var out []M
	in := false
	for _, l := range strings.Split(x.Text, "\n") {
		if strings.HasPrefix(l, "```") {
			in = !in
		}
		n := len(l) - len(strings.TrimLeft(l, "#"))
		if in || n == 0 || n > 3 || len(l) <= n || l[n] != ' ' {
			continue
		}
		t := markup.Excerpt(l[n+1:], 200)
		out = append(out, M{"Text": t, "Depth": n, "To": markup.Anchor(t)})
	}
	if len(out) < 3 {
		return nil
	}
	return out
}

func (w *Web) wikiFile(p *Page) error {
	g, err := w.S.Wiki(p.Ctx, p.Repo, false)
	if err != nil {
		return core.ErrNotFound
	}
	o, err := g.Blob("HEAD", p.V("page"))
	if err != nil {
		return core.ErrNotFound
	}
	return p.file(path.Base(p.V("page")), rawType(p.V("page"), o.Data), int64(len(o.Data)), strings.NewReader(string(o.Data)), false)
}

func (w *Web) wikiForm(p *Page) error {
	d, err := w.wikiData(p)
	if err != nil {
		return err
	}
	if err := w.S.NeedWiki(p.Ctx, p.Repo); err != nil {
		return err
	}
	d["Name"], d["Title"] = strings.ReplaceAll(p.Q("title"), "-", " "), "New page"
	if t := p.V("page"); t != "" {
		x, err := w.S.WikiPage(p.Ctx, p.Repo, t, "")
		if err != nil {
			return err
		}
		d["X"], d["Name"], d["Title"], d["Slug"] = x, x.Title, "Edit "+x.Title, wikiSlug(x.Title)
	}
	return p.Render("repo/wiki-form", d)
}

func (w *Web) wikiSave(p *Page) error {
	old, title := p.V("page"), p.F("title")
	if p.F("do") == "delete" {
		title = ""
	} else if title == "" {
		return core.Invalid("Wiki", "title", "missing_field", "A page needs a title.")
	}
	if title != "" && p.F("text") == "" {
		return core.Invalid("Wiki", "text", "missing_field", "A page needs some text.")
	}
	if b := p.F("blob"); b != "" && old != "" {
		if x, err := w.S.WikiPage(p.Ctx, p.Repo, old, ""); err == nil && x.ID != b {
			return core.Bad(409, "Somebody else changed this page while you were writing. Copy your text, load the page again and put it in there.")
		}
	}
	if err := w.S.SaveWikiPage(p.Ctx, p.Repo, old, title, p.Text("text"), p.F("message")); err != nil {
		return err
	}
	if title == "" {
		return p.Go(p.Path("/wiki"), "Deleted "+strings.ReplaceAll(old, "-", " ")+".")
	}
	return p.Go(p.Path("/wiki/%s", escPath(wikiSlug(title))))
}

func (w *Web) wikiHistory(p *Page) error {
	d, err := w.wikiData(p)
	if err != nil {
		return err
	}
	g, err := w.S.Wiki(p.Ctx, p.Repo, false)
	if err != nil {
		return core.ErrNotFound
	}
	o := git.LogOptions{Rev: "HEAD", Limit: 31, Skip: (p.Num() - 1) * 30}
	d["Title"] = "History of the wiki"
	if t := p.V("page"); t != "" {
		x, err := w.S.WikiPage(p.Ctx, p.Repo, t, "")
		if err != nil {
			return err
		}
		o.Path = x.Path
		d["X"], d["Slug"], d["Title"] = x, wikiSlug(x.Title), "History of "+x.Title
	}
	l, err := g.Log(p.Ctx, o)
	if err != nil {
		return err
	}
	d["More"] = len(l) > 30
	d["L"] = p.commitViews(l[:min(30, len(l))])
	return p.Render("repo/wiki-history", d)
}

func (w *Web) wikiChange(p *Page) error {
	d, err := w.wikiData(p)
	if err != nil {
		return err
	}
	g, err := w.S.Wiki(p.Ctx, p.Repo, false)
	if err != nil {
		return core.ErrNotFound
	}
	c, err := g.Commit(p.V("id"))
	if err != nil {
		return core.ErrNotFound
	}
	base := ""
	if len(c.Parents) > 0 {
		base = c.Parents[0]
	}
	v, err := p.diff(g, base, c.ID)
	if err != nil {
		return err
	}
	d["Title"], d["C"], d["Diff"] = c.Title(), p.commitView(c), v
	return p.Render("repo/wiki-change", d)
}
