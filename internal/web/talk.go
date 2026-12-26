package web

import (
	"html/template"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
)

// Said is a comment, or the first text of an issue, as it is drawn.
type Said struct {
	Kind    string // issue, comment, discussion, snippet, release
	ID      int64
	Anchor  string
	By      *core.User
	Assoc   string
	Body    string
	HTML    template.HTML
	At      int64
	Edited  int64
	Reacts  []core.ReactionCount
	Mine    bool
	CanEdit bool
	CanHide bool
	Open    bool // the form for editing is open
	C       *core.Comment
	CanDrop bool
	Base    string // where to hide, pin and delete it
	Save    string // where the edited text goes
	Verb    string
	Old     []string
}

var assocNames = map[string]string{"OWNER": "Owner", "MEMBER": "Member", "COLLABORATOR": "Collaborator", "CONTRIBUTOR": "Contributor", "FIRST_TIME_CONTRIBUTOR": "First contribution", "FIRST_TIMER": "New here"}

// say prepares a text by somebody.
func (p *Page) say(x *Said) *Said {
	x.Mine = p.User != nil && x.By != nil && p.User.ID == x.By.ID
	x.CanEdit = p.User != nil && (x.Mine || p.Repo != nil && p.Role >= core.Write) && (p.Repo == nil || !p.Repo.Archived)
	x.CanHide = p.Repo != nil && p.Role >= core.Write
	x.CanDrop = x.C != nil && (x.Mine || x.CanHide)
	if p.Repo != nil {
		x.Base = p.Path("/comments/%d", x.ID)
	}
	x.HTML = p.Mark.Markdown(p.Ctx, x.Body, markup.Options{Repo: p.Repo, Breaks: true, Tasks: x.CanEdit, Old: x.Old})
	if p.Repo != nil && x.By != nil {
		x.Assoc = assocNames[memo(p, "assoc:"+x.By.Login, func() string { return p.S.Association(p.Ctx, p.Repo, x.By.ID) })]
	}
	if x.Verb == "" {
		x.Verb = "commented"
	}
	return x
}

// comments prepares comments with their reactions.
func (p *Page) comments(anchor string, l []*core.Comment) ([]*Said, error) {
	ids := make([]int64, len(l))
	for i, c := range l {
		ids[i] = c.ID
	}
	re, err := p.S.ReactionCounts(p.Ctx, "comment", ids...)
	if err != nil {
		return nil, err
	}
	out := make([]*Said, len(l))
	for i, c := range l {
		x := &Said{Kind: "comment", ID: c.ID, Anchor: anchor + "-" + itoa(c.ID), By: p.U(c.AuthorID), Body: c.Body, At: c.CreatedAt, Edited: c.EditedAt, Reacts: re[c.ID], C: c}
		if p.Repo != nil {
			x.Save = p.Path("/comments/%d/edit", c.ID)
		}
		if c.Kind == core.OnReview && strings.Contains(c.Body, "```suggestion") {
			x.Old = hunkTail(c)
		}
		x.Open = p.Q("edit") == itoa(c.ID)
		out[i] = p.say(x)
	}
	return out, nil
}

// hunkTail gives the lines that a review comment is about.
func hunkTail(c *core.Comment) []string {
	n := 1
	if c.OrigStartLine > 0 {
		n = int(c.OrigLine-c.OrigStartLine) + 1
	}
	var l []string
	for _, s := range strings.Split(strings.TrimSuffix(c.Hunk, "\n"), "\n") {
		if s != "" && (s[0] == ' ' || s[0] == '+' && c.Side != "LEFT" || s[0] == '-' && c.Side == "LEFT") {
			l = append(l, s[1:])
		}
	}
	return l[max(0, len(l)-n):]
}

// ThreadView is a conversation on a line.
type ThreadView struct {
	*core.Thread
	L          []*Said
	CanResolve bool
	CanApply   bool
	Pending    bool
	Rows       []DiffRow // the lines it is about
}

// First is the comment that started it.
func (t *ThreadView) First() *core.Comment { return t.L[0].C }

func (w *Web) react(p *Page) error {
	id, kind := p.FN("id"), p.F("kind")
	if _, _, err := w.S.React(p.Ctx, p.Repo, kind, id, p.F("content"), p.On("on")); err != nil {
		return err
	}
	if p.wantsJSON() {
		m, err := w.S.ReactionCounts(p.Ctx, kind, id)
		if err != nil {
			return err
		}
		return p.Partial("issues/view", "reacts", M{"S": &Said{Kind: kind, ID: id, Reacts: m[id]}})
	}
	return p.Back()
}

func (w *Web) commentAct(p *Page) error {
	c, r, err := w.S.CommentByID(p.Ctx, p.N("id"), "")
	if err != nil || r.ID != p.Repo.ID {
		return core.ErrNotFound
	}
	switch p.V("act") {
	case "edit":
		body := p.Text("body")
		if n := p.F("task"); n != "" {
			b, ok := markup.Tick(c.Body, int(p.FN("task")), p.On("on"))
			if !ok {
				return core.Bad(409, "The text has changed in the meantime.")
			}
			body = b
		}
		err = w.S.EditComment(p.Ctx, r, c, body)
	case "delete":
		err = w.S.DeleteComment(p.Ctx, r, c)
	case "hide":
		err = w.S.HideComment(p.Ctx, r, c, p.F("reason"))
	case "show":
		err = w.S.HideComment(p.Ctx, r, c, "")
	case "pin":
		err = w.S.PinComment(p.Ctx, r, c, true)
	case "unpin":
		err = w.S.PinComment(p.Ctx, r, c, false)
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) history(p *Page) error {
	kind, id := p.V("kind"), p.N("id")
	var now, title string
	switch kind {
	case "comment":
		c, r, err := w.S.CommentByID(p.Ctx, id, "")
		if err != nil || r.ID != p.Repo.ID {
			return core.ErrNotFound
		}
		now, title = c.Body, "a comment"
	case "issue":
		i, r, err := w.S.IssueByID(p.Ctx, id)
		if err != nil || r.ID != p.Repo.ID {
			return core.ErrNotFound
		}
		now, title = i.Body, i.Title
	default:
		return core.ErrNotFound
	}
	l, err := db.Many[core.Edit](p.Ctx, w.S.DB, "WHERE t.kind=? AND t.subject_id=? ORDER BY t.id", kind, id)
	if err != nil {
		return err
	}
	type step struct {
		E    *core.Edit
		By   *core.User
		Rows []DiffRow
	}
	var out []step
	for i, e := range l {
		after := now
		if i+1 < len(l) {
			after = l[i+1].Before
		}
		out = append(out, step{e, p.U(e.EditorID), lineDiff(e.Before, after)})
	}
	return p.Render("issues/history", M{"Steps": out, "Title": "Edits of " + title, "Heading": title})
}

// lineDiff compares two short texts line by line.
func lineDiff(a, b string) []DiffRow {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if len(x)*len(y) > 4000000 {
		x, y = x[:min(len(x), 2000)], y[:min(len(y), 2000)]
	}
	t := make([][]int, len(x)+1)
	for i := range t {
		t[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				t[i][j] = t[i+1][j+1] + 1
			} else {
				t[i][j] = max(t[i+1][j], t[i][j+1])
			}
		}
	}
	var out []DiffRow
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, DiffRow{Kind: "ctx", Old: i + 1, New: j + 1, HTML: template.HTML(template.HTMLEscapeString(x[i]))})
			i++
			j++
		case i < len(x) && (j == len(y) || t[i+1][j] >= t[i][j+1]):
			out = append(out, DiffRow{Kind: "del", Old: i + 1, HTML: template.HTML(template.HTMLEscapeString(x[i]))})
			i++
		default:
			out = append(out, DiffRow{Kind: "add", New: j + 1, HTML: template.HTML(template.HTMLEscapeString(y[j]))})
			j++
		}
	}
	return out
}

func (w *Web) preview(p *Page) error {
	o := markup.Options{Breaks: p.F("mode") != "document"}
	if n := p.F("repo"); n != "" {
		a, b, _ := strings.Cut(n, "/")
		if r, err := w.S.Repo(p.Ctx, a, b, core.Read, ""); err == nil {
			o.Repo = r
		}
	}
	h := w.Mark.Markdown(p.Ctx, p.Text("text"), o)
	if h == "" {
		h = `<p class="muted">Nothing to show yet.</p>`
	}
	p.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err := p.W.Write([]byte(h))
	return err
}
