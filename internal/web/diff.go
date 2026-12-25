package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"html/template"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/markup"
)

// DiffView is a set of changed files, ready to draw.
type DiffView struct {
	Files     []*DiffFile
	Additions int
	Deletions int
	More      int  // files that aren't shown
	Split     bool // side by side
	Space     bool // white space is ignored
	Tree      []TreeRow

	// For pull requests.
	Pull    bool
	CanTalk bool
	At      string // where a new comment was asked for, such as R17.2
	Review  *core.Review
}

// TreeRow is a line of the list of files beside a diff.
type TreeRow struct {
	Dir   string
	F     *DiffFile
	Depth int
}

// DiffFile is one changed file.
type DiffFile struct {
	*git.FileDiff
	N       int
	ID      string
	Rows    []DiffRow
	Pairs   []DiffPair
	Shut    string // why it isn't unfolded
	Image   bool
	OldRaw  string
	NewRaw  string
	Viewed  string
	Threads []*ThreadView // on the whole file, or on lines that are gone
	Owners  []string
	Lines   int // of the new file, to know what can be unfolded
}

// DiffRow is a line when both sides are in one column.
type DiffRow struct {
	Kind     string // ctx, add, del, hunk
	Old, New int
	HTML     template.HTML
	NoEOL    bool
	Threads  []*ThreadView
	Form     bool
	Side     string
	Gap      *Gap
	Notes    []core.Annotation
}

// Gap is a stretch of unchanged lines that isn't shown.
type Gap struct{ From, To, Shift int }

// DiffPair is a line when the sides stand next to each other.
type DiffPair struct {
	L, R *DiffRow
	Hunk *DiffRow
}

func fileID(p string) string {
	s := sha256.Sum256([]byte(p))
	return "diff-" + hex.EncodeToString(s[:8])
}

func (p *Page) diff(g *git.Repo, base, head string) (*DiffView, error) {
	return p.diffWith(p.Ctx, g, base, head, p.Repo, p.Repo)
}

func (p *Page) diffWith(ctx context.Context, g *git.Repo, base, head string, from, to *core.Repo) (*DiffView, error) {
	l := p.S.Cfg.Limits
	v := &DiffView{Space: p.Q("w") == "1", Split: p.split(), At: p.Q("at")}
	fs, err := g.Diff(ctx, base, head, git.DiffOptions{IgnoreSpace: v.Space, MaxFiles: l.DiffFiles + 1, MaxLines: l.DiffLines})
	if err != nil {
		return nil, err
	}
	total := 0
	for i, f := range fs {
		if i >= l.DiffFiles {
			v.More = len(fs) - i
			break
		}
		v.Additions += f.Additions
		v.Deletions += f.Deletions
		x := &DiffFile{FileDiff: f, N: i, ID: fileID(f.Path())}
		total += f.Changes()
		switch {
		case f.TooBig:
			x.Shut = "This change is too big to show here."
		case generated(f.Path()):
			x.Shut = "Generated files are folded."
		case f.Changes() > 1500 || total > l.DiffLines:
			x.Shut = "Large changes are folded."
		case f.Status == "removed" && f.Deletions > 200:
			x.Shut = "Removed files are folded."
		}
		if f.Binary && Shown(f.Path()) == "image" {
			x.Image = true
			if f.Status != "added" {
				x.OldRaw = "/" + from.Full() + "/raw/" + base + "/" + escPath(f.Old)
			}
			if f.Status != "removed" {
				x.NewRaw = "/" + to.Full() + "/raw/" + head + "/" + escPath(f.New)
			}
		}
		x.build(g, total <= l.DiffLines)
		v.Files = append(v.Files, x)
	}
	v.tree()
	return v, nil
}

func (p *Page) split() bool {
	switch p.Q("diff") {
	case "split":
		return true
	case "unified":
		return false
	}
	return p.User != nil && p.User.Prefs.V.DiffSplit
}

func generated(name string) bool {
	b := path.Base(name)
	switch b {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "Cargo.lock", "go.sum", "poetry.lock", "composer.lock", "Gemfile.lock", "uv.lock", "bun.lock":
		return true
	}
	return strings.HasSuffix(b, ".min.js") || strings.HasSuffix(b, ".min.css") || strings.HasSuffix(b, ".pb.go") || strings.HasPrefix(name, "vendor/") || strings.Contains(name, "node_modules/")
}

func (v *DiffView) tree() {
	l := append([]*DiffFile{}, v.Files...)
	sort.SliceStable(l, func(i, j int) bool { return l[i].Path() < l[j].Path() })
	last := "\x00"
	for _, f := range l {
		d := path.Dir(f.Path())
		if d == "." {
			d = ""
		}
		if d != last {
			if d != "" {
				v.Tree = append(v.Tree, TreeRow{Dir: d})
			}
			last = d
		}
		n := 0
		if d != "" {
			n = 1
		}
		v.Tree = append(v.Tree, TreeRow{F: f, Depth: n})
	}
}

func (f *DiffFile) build(g *git.Repo, colour bool) {
	if f.Binary || len(f.Hunks) == 0 {
		return
	}
	var old, cur []template.HTML
	if colour {
		read := func(id, name string) []template.HTML {
			if strings.Trim(id, "0") == "" {
				return nil
			}
			o, err := g.Read(id)
			if err != nil || o.Size > 1<<20 {
				return nil
			}
			return markup.Highlight(name, "", string(o.Data))
		}
		old, cur = read(f.OldID, f.Old), read(f.NewID, f.New)
		f.Lines = len(cur)
	}
	pick := func(l []template.HTML, n int, s string) template.HTML {
		if n > 0 && n <= len(l) {
			return l[n-1]
		}
		return template.HTML(html.EscapeString(strings.TrimSuffix(s, "\r")))
	}
	end := 0
	for _, h := range f.Hunks {
		gap := &Gap{From: end + 1, To: h.NewStart - 1, Shift: h.OldStart - h.NewStart}
		if h.NewLines == 0 {
			gap.To++
		}
		if gap.To < gap.From || f.Lines == 0 {
			gap = nil
		}
		f.Rows = append(f.Rows, DiffRow{Kind: "hunk", HTML: template.HTML(html.EscapeString(h.Header())), Gap: gap})
		start := len(f.Rows)
		for _, l := range h.Lines {
			r := DiffRow{Old: l.Old, New: l.New, NoEOL: l.NoEOL}
			switch l.Kind {
			case '+':
				r.Kind, r.Side, r.HTML = "add", "RIGHT", pick(cur, l.New, l.Text)
			case '-':
				r.Kind, r.Side, r.HTML = "del", "LEFT", pick(old, l.Old, l.Text)
			default:
				r.Kind, r.Side, r.HTML = "ctx", "RIGHT", pick(cur, l.New, l.Text)
			}
			f.Rows = append(f.Rows, r)
		}
		marks(f.Rows[start:], h.Lines)
		end = h.NewStart + h.NewLines - 1
		if h.NewLines == 0 {
			end++
		}
	}
	if f.Lines > end && f.Status != "removed" && f.Status != "added" {
		last := f.Hunks[len(f.Hunks)-1]
		f.Rows = append(f.Rows, DiffRow{Kind: "hunk", Gap: &Gap{From: end + 1, To: f.Lines, Shift: last.OldStart + last.OldLines - last.NewStart - last.NewLines}})
	}
}

// marks shows which part of a changed line is different.
func marks(rows []DiffRow, l []git.Line) {
	for i := 0; i < len(l); {
		if l[i].Kind != '-' {
			i++
			continue
		}
		j := i
		for j < len(l) && l[j].Kind == '-' {
			j++
		}
		k := j
		for k < len(l) && l[k].Kind == '+' {
			k++
		}
		if n := j - i; n == k-j && n <= 40 {
			for x := range n {
				a, b := []rune(l[i+x].Text), []rune(l[j+x].Text)
				pre := 0
				for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
					pre++
				}
				suf := 0
				for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
					suf++
				}
				if pre+suf == 0 || (pre+suf)*3 < min(len(a), len(b)) {
					continue
				}
				rows[i+x].HTML = markRange(rows[i+x].HTML, pre, len(a)-suf)
				rows[j+x].HTML = markRange(rows[j+x].HTML, pre, len(b)-suf)
			}
		}
		i = k
	}
}

// markRange wraps the runes from a to b of highlighted text.
func markRange(h template.HTML, a, b int) template.HTML {
	if a >= b {
		return h
	}
	var out strings.Builder
	n, on := 0, false
	s := string(h)
	for i := 0; i < len(s); {
		if s[i] == '<' {
			j := strings.IndexByte(s[i:], '>') + i + 1
			if on {
				out.WriteString("</mark>")
			}
			out.WriteString(s[i:j])
			if on {
				out.WriteString("<mark>")
			}
			i = j
			continue
		}
		if n == a && !on {
			out.WriteString("<mark>")
			on = true
		}
		if n == b && on {
			out.WriteString("</mark>")
			on = false
		}
		w := 1
		if s[i] == '&' {
			w = strings.IndexByte(s[i:], ';') + 1
		} else {
			for i+w < len(s) && s[i+w]&0xc0 == 0x80 {
				w++
			}
		}
		out.WriteString(s[i : i+w])
		i += w
		n++
	}
	if on {
		out.WriteString("</mark>")
	}
	return template.HTML(strings.ReplaceAll(out.String(), "<mark></mark>", ""))
}

// pairUp puts removed and added lines next to each other.
func (f *DiffFile) pairUp() {
	f.Pairs = nil
	for i := 0; i < len(f.Rows); {
		r := &f.Rows[i]
		switch r.Kind {
		case "hunk":
			f.Pairs = append(f.Pairs, DiffPair{Hunk: r})
			i++
		case "ctx":
			f.Pairs = append(f.Pairs, DiffPair{L: r, R: r})
			i++
		default:
			var a, b []*DiffRow
			for ; i < len(f.Rows) && f.Rows[i].Kind == "del"; i++ {
				a = append(a, &f.Rows[i])
			}
			for ; i < len(f.Rows) && f.Rows[i].Kind == "add"; i++ {
				b = append(b, &f.Rows[i])
			}
			for x := range max(len(a), len(b)) {
				var q DiffPair
				if x < len(a) {
					q.L = a[x]
				}
				if x < len(b) {
					q.R = b[x]
				}
				f.Pairs = append(f.Pairs, q)
			}
		}
	}
}

// finish hangs conversations and the comment form onto the lines.
func (v *DiffView) finish(threads []*ThreadView, notes []core.Annotation) {
	for _, f := range v.Files {
		for _, t := range threads {
			if t.Path != f.New && t.Path != f.Old {
				continue
			}
			c := t.First()
			ok := false
			if c.Line > 0 && c.SubjectType != "file" {
				for i := range f.Rows {
					if r := &f.Rows[i]; c.Side == "LEFT" && r.Old == int(c.Line) && r.Kind != "add" || c.Side != "LEFT" && r.New == int(c.Line) && r.Kind != "del" && r.Kind != "hunk" {
						r.Threads = append(r.Threads, t)
						ok = true
						break
					}
				}
			}
			if !ok {
				f.Threads = append(f.Threads, t)
			}
		}
		for _, n := range notes {
			if n.Path != f.New {
				continue
			}
			for i := range f.Rows {
				if r := &f.Rows[i]; r.New == int(n.EndLine) && r.Kind != "del" && r.Kind != "hunk" {
					r.Notes = append(r.Notes, n)
					break
				}
			}
		}
		if at, file, ok := strings.Cut(v.At, "."); ok && file == strconv.Itoa(f.N) && len(at) > 1 {
			n, _ := strconv.Atoi(at[1:])
			for i := range f.Rows {
				if r := &f.Rows[i]; at[0] == 'L' && r.Old == n && r.Kind == "del" || at[0] == 'R' && r.New == n && r.Kind != "del" && r.Kind != "hunk" {
					r.Form = true
					f.Shut = ""
					break
				}
			}
		}
	}
	if v.Split {
		for _, f := range v.Files {
			f.pairUp()
		}
	}
}

// Spot names a line for the address of a comment form.
func (r DiffRow) Spot() string {
	if r.Kind == "del" {
		return fmt.Sprintf("L%d", r.Old)
	}
	return fmt.Sprintf("R%d", r.New)
}

// Line is the number that a comment on this row carries.
func (r DiffRow) Line() int {
	if r.Kind == "del" {
		return r.Old
	}
	return r.New
}

// Squares shows additions and deletions as five boxes.
func (f *DiffFile) Squares() []string {
	out := make([]string, 5)
	n := f.Changes()
	if n == 0 {
		return out
	}
	a := (f.Additions*5 + n/2) / n
	if f.Additions > 0 {
		a = max(1, a)
	}
	if f.Deletions > 0 {
		a = min(4, a)
	}
	for i := range out {
		if i < a {
			out[i] = "p"
		} else {
			out[i] = "m"
		}
	}
	return out
}

// lines sends the unchanged lines around a change.
func (w *Web) lines(p *Page) error {
	id, err := w.S.Resolve(p.Ctx, p.Repo, p.V("id"))
	if err != nil {
		return core.ErrNotFound
	}
	file := p.V("rest")
	o, err := w.S.Git(p.Repo).Blob(id, file)
	if err != nil {
		return core.ErrNotFound
	}
	from, _ := strconv.Atoi(p.Q("from"))
	to, _ := strconv.Atoi(p.Q("to"))
	shift, _ := strconv.Atoi(p.Q("shift"))
	l := markup.Highlight(file, "", string(o.Data))
	from, to = max(1, from), min(to, len(l))
	var rows []DiffRow
	for n := from; n <= to; n++ {
		rows = append(rows, DiffRow{Kind: "ctx", New: n, Old: n + shift, HTML: l[n-1], Side: "RIGHT"})
	}
	return p.Partial("repo/commit", "more-lines", M{"Rows": rows, "Split": p.Q("split") == "1"})
}
