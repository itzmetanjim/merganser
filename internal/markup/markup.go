// Package markup turns what people write into safe HTML: Markdown, commit
// messages, titles and source code.
package markup

import (
	"bytes"
	"context"
	"encoding/base64"
	"html"
	"html/template"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	ghtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	nethtml "golang.org/x/net/html"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/emoji"
)

// Renderer renders text in the light of what is on the instance.
type Renderer struct{ S *core.Service }

// Options say where a text stands.
type Options struct {
	Repo     *core.Repo
	Rev, Dir string // for links in files; Rev is empty elsewhere
	Wiki     bool
	Breaks   bool     // a newline is a line break, as in comments
	Tasks    bool     // the boxes of task lists can be ticked
	Old      []string // the lines that a suggestion replaces
}

var (
	block  = build(true)
	breaks = build(true, ghtml.WithHardWraps())
	policy = sanitizer()
)

func build(_ bool, opts ...renderer.Option) goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.NewFootnote(extension.WithFootnoteBacklinkHTML("↩"))),
		goldmark.WithParserOptions(parser.WithAutoHeadingID(),
			parser.WithInlineParsers(util.Prioritized(mathParser{}, 150)),
			parser.WithASTTransformers(util.Prioritized(alerts{}, 100))),
		goldmark.WithRendererOptions(append(opts, ghtml.WithUnsafe(),
			renderer.WithNodeRenderers(util.Prioritized(blocks{}, 50)))...),
	)
}

func sanitizer() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowElements("details", "summary", "picture", "source", "video", "audio", "kbd", "samp", "var", "s", "strike", "tt", "ruby", "rt", "rp", "wbr", "center", "section", "hgroup")
	p.AllowAttrs("open").OnElements("details")
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^(?:(?:hl|line|gd|gi|math|math-block|mermaid|alert|alert-[a-z]+|alert-title|contains-task-list|task-list-item|footnotes|footnote-ref|footnote-backref|code|suggestion|old|new|[a-z][a-z0-9]{0,2})(?: |$))+$`)).OnElements("span", "div", "pre", "code", "ul", "ol", "li", "p", "a", "section", "sup", "table", "td", "tr")
	p.AllowAttrs("data-lang").Matching(regexp.MustCompile(`^[\w.+#-]*$`)).OnElements("div", "pre")
	p.AllowAttrs("align").Matching(regexp.MustCompile(`(?i)^(left|right|center|justify)$`)).OnElements("p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "table", "tr", "td", "th", "img")
	p.AllowAttrs("width", "height").Matching(regexp.MustCompile(`^\d+(\.\d+)?(%|px|em)?$`)).OnElements("img", "video", "td", "th", "table", "source")
	p.AllowAttrs("srcset", "media", "type", "src", "sizes").OnElements("source")
	p.AllowAttrs("src", "poster", "controls", "muted", "loop").OnElements("video", "audio")
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.AllowAttrs("checked", "disabled").OnElements("input")
	p.AllowAttrs("style").Matching(regexp.MustCompile(`^text-align:(left|right|center)$`)).OnElements("td", "th")
	p.AllowStyles("text-align").MatchingEnum("left", "right", "center").OnElements("td", "th")
	p.AllowAttrs("role").Matching(regexp.MustCompile(`^doc-[a-z]+$`)).OnElements("a", "div", "section")
	p.AllowAttrs("name").OnElements("a")
	p.AllowURLSchemes("http", "https", "mailto", "tel", "irc", "ircs", "xmpp", "ftp", "sftp", "ssh", "git", "matrix", "magnet", "geo", "vscode")
	p.AllowDataURIImages()
	p.RequireNoFollowOnLinks(false)
	p.RequireNoFollowOnFullyQualifiedLinks(true)
	return p
}

// Clean makes HTML from another server safe to show. Its links stay as they are.
func Clean(s string) template.HTML { return template.HTML(policy.Sanitize(s)) }

// Markdown renders a document or a comment.
func (m *Renderer) Markdown(ctx context.Context, src string, o Options) template.HTML {
	if strings.TrimSpace(src) == "" {
		return ""
	}
	if len(src) > 2<<20 {
		return template.HTML("<pre>" + html.EscapeString(src[:2<<20]) + "</pre>")
	}
	src = strings.ReplaceAll(src, "\r\n", "\n")
	if o.Rev != "" || o.Wiki {
		if head, body := core.FrontMatter(src); head != "" {
			src = "```yaml\n" + strings.Trim(head, "\n") + "\n```\n\n" + body
		}
	}
	md := block
	if o.Breaks {
		md = breaks
	}
	var b bytes.Buffer
	pc := parser.NewContext(parser.WithIDs(&ids{used: map[string]int{}}))
	pc.Set(oldKey, o.Old)
	if err := md.Convert([]byte(src), &b, parser.WithContext(pc)); err != nil {
		return template.HTML("<pre>" + html.EscapeString(src) + "</pre>")
	}
	return template.HTML(m.link(ctx, policy.Sanitize(b.String()), o))
}

// Title renders the little that a title may hold: code, emoji and nothing else.
func Title(s string) template.HTML {
	var b strings.Builder
	for i, p := range strings.Split(s, "`") {
		if i%2 == 1 && strings.Count(s, "`")%2 == 0 {
			b.WriteString("<code>" + html.EscapeString(p) + "</code>")
			continue
		}
		if i > 0 && strings.Count(s, "`")%2 == 1 {
			b.WriteByte('`')
		}
		b.WriteString(emojis(html.EscapeString(p)))
	}
	return template.HTML(b.String())
}

// Commit renders a commit message: plain text with links.
func (m *Renderer) Commit(ctx context.Context, src string, r *core.Repo) template.HTML {
	return template.HTML(m.link(ctx, html.EscapeString(src), Options{Repo: r}))
}

// Line renders one line, such as a repository's description, with links.
func (m *Renderer) Line(ctx context.Context, src string, r *core.Repo) template.HTML {
	return template.HTML(m.link(ctx, string(Title(src)), Options{Repo: r}))
}

// For answers the API's requests for rendered text.
func (m *Renderer) For(ctx context.Context, r *core.Repo, src, mode string) string {
	switch {
	case mode == "line":
		return string(m.Line(ctx, src, r))
	case mode == "commit":
		return string(m.Commit(ctx, src, r))
	case strings.HasPrefix(mode, "file:"):
		name := mode[5:]
		o := Options{Repo: r, Dir: path.Dir(name)}
		if r != nil {
			o.Rev = r.Branch
		}
		if IsMarkdown(name) {
			return `<div id="file"><article class="prose">` + string(m.Markdown(ctx, src, o)) + `</article></div>`
		}
		return `<div id="file" class="plain"><pre>` + html.EscapeString(src) + `</pre></div>`
	}
	return string(m.Markdown(ctx, src, Options{Repo: r, Breaks: mode == "gfm" || mode == "comment"}))
}

// IsMarkdown reports whether a file is rendered.
func IsMarkdown(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".mdown", ".mkd", ".mkdn", ".mdwn":
		return true
	}
	return false
}

// ids makes the anchors of headings the way people expect them.
type ids struct{ used map[string]int }

// Anchor is a heading as the fragment of an address.
func Anchor(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), unicode.Is(unicode.M, r), r == '_', r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

func (x *ids) Generate(v []byte, kind ast.NodeKind) []byte {
	s := Anchor(string(v))
	if s == "" {
		s = "section"
	}
	n := x.used[s]
	x.used[s]++
	if n > 0 {
		s += "-" + strconv.Itoa(n)
	}
	return []byte("user-content-" + s)
}
func (x *ids) Put(v []byte) {}

// alerts turns quotes that start with [!NOTE] into boxes.
type alerts struct{}

var (
	kindAlert = ast.NewNodeKind("Alert")
	reAlert   = regexp.MustCompile(`(?i)^\[!(note|tip|important|warning|caution)\]\s*$`)
	oldKey    = parser.NewContextKey()
)

type alert struct {
	ast.BaseBlock
	kind string
}

func (*alert) Kind() ast.NodeKind         { return kindAlert }
func (a *alert) Dump(src []byte, lvl int) { ast.DumpHelper(a, src, lvl, nil, nil) }

func (alerts) Transform(doc *ast.Document, r text.Reader, pc parser.Context) {
	src := r.Source()
	var quotes []*ast.Blockquote
	old, _ := pc.Get(oldKey).([]string)
	ast.Walk(doc, func(n ast.Node, in bool) (ast.WalkStatus, error) {
		if !in {
			return ast.WalkContinue, nil
		}
		switch x := n.(type) {
		case *ast.Blockquote:
			quotes = append(quotes, x)
		case *ast.FencedCodeBlock:
			if old != nil {
				x.SetAttributeString("old", old)
			}
		case *ast.Heading:
			// The anchor comes from the text and not from the source of a link.
			var b strings.Builder
			plain(x, src, &b)
			if v, ok := x.AttributeString("id"); ok && v != nil {
				if g, ok := pc.IDs().(*ids); ok {
					x.SetAttributeString("id", g.again(b.String(), string(v.([]byte))))
				}
			}
		}
		return ast.WalkContinue, nil
	})
	for _, q := range quotes {
		p, ok := q.FirstChild().(*ast.Paragraph)
		if !ok || p.Lines().Len() == 0 {
			continue
		}
		first := p.Lines().At(0)
		m := reAlert.FindSubmatch(bytes.TrimSpace(first.Value(src)))
		if m == nil {
			continue
		}
		// Drop the marker's line from the paragraph.
		for c := p.FirstChild(); c != nil; {
			next := c.NextSibling()
			t, ok := c.(*ast.Text)
			end := ok && (t.SoftLineBreak() || t.HardLineBreak()) || next == nil
			if ok && t.Segment.Start >= first.Stop {
				break
			}
			p.RemoveChild(p, c)
			if end {
				break
			}
			c = next
		}
		a := &alert{kind: strings.ToLower(string(m[1]))}
		if p.ChildCount() == 0 {
			q.RemoveChild(q, p)
		}
		for c := q.FirstChild(); c != nil; {
			next := c.NextSibling()
			a.AppendChild(a, c)
			c = next
		}
		q.Parent().ReplaceChild(q.Parent(), q, a)
	}
}

// again gives a heading's anchor from its visible text.
func (x *ids) again(text, was string) []byte {
	want := Anchor(text)
	base := strings.TrimPrefix(was, "user-content-")
	if want == "" || base == want || strings.HasPrefix(base, want+"-") {
		return []byte(was)
	}
	return x.Generate([]byte(text), ast.KindHeading)
}

func plain(n ast.Node, src []byte, b *strings.Builder) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			b.Write(t.Segment.Value(src))
		case *ast.String:
			b.Write(t.Value)
		default:
			plain(c, src, b)
		}
	}
}

// mathParser reads $x$, $`x`$ and $$x$$.
type mathParser struct{}

var kindMath = ast.NewNodeKind("Math")

type mathNode struct {
	ast.BaseInline
	text  string
	block bool
}

func (*mathNode) Kind() ast.NodeKind         { return kindMath }
func (m *mathNode) Dump(src []byte, lvl int) { ast.DumpHelper(m, src, lvl, nil, nil) }

func (mathParser) Trigger() []byte { return []byte{'$'} }

func (mathParser) Parse(parent ast.Node, r text.Reader, pc parser.Context) ast.Node {
	before := r.PrecendingCharacter()
	line, _ := r.PeekLine()
	if len(line) > 2 && line[1] == '$' {
		// A block may go over several lines.
		l, pos := r.Position()
		r.Advance(2)
		var b bytes.Buffer
		for {
			line, _ := r.PeekLine()
			if line == nil {
				r.SetPosition(l, pos)
				return nil
			}
			if i := bytes.Index(line, []byte("$$")); i >= 0 {
				b.Write(line[:i])
				r.Advance(i + 2)
				return &mathNode{text: strings.TrimSpace(b.String()), block: true}
			}
			b.Write(line)
			r.AdvanceLine()
		}
	}
	if unicode.IsLetter(before) || unicode.IsDigit(before) {
		return nil
	}
	if len(line) > 3 && line[1] == '`' {
		if i := bytes.Index(line[2:], []byte("`$")); i > 0 {
			r.Advance(i + 4)
			return &mathNode{text: string(line[2 : 2+i])}
		}
		return nil
	}
	if len(line) < 3 || line[1] == ' ' || line[1] == '\n' {
		return nil
	}
	for i := 1; i < len(line); i++ {
		if line[i] == '$' && line[i-1] != '\\' {
			if line[i-1] == ' ' || i+1 < len(line) && line[i+1] >= '0' && line[i+1] <= '9' {
				return nil
			}
			r.Advance(i + 1)
			return &mathNode{text: string(line[1:i])}
		}
	}
	return nil
}

// blocks renders code with colours, boxes and formulas.
type blocks struct{}

func (blocks) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		if !in {
			return ast.WalkContinue, nil
		}
		x := n.(*ast.FencedCodeBlock)
		lang := strings.ToLower(string(x.Language(src)))
		var b bytes.Buffer
		for i := range x.Lines().Len() {
			s := x.Lines().At(i)
			b.Write(s.Value(src))
		}
		body := b.String()
		switch lang {
		case "math":
			w.WriteString(`<div class="math math-block">` + html.EscapeString(strings.TrimSpace(body)) + "</div>\n")
		case "mermaid":
			w.WriteString(`<pre class="mermaid">` + html.EscapeString(body) + "</pre>\n")
		case "suggestion":
			w.WriteString(`<div class="suggestion">`)
			if v, ok := x.AttributeString("old"); ok {
				for _, l := range v.([]string) {
					w.WriteString(`<div class="old">` + html.EscapeString(l) + "</div>")
				}
			}
			for _, l := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
				if body != "" {
					w.WriteString(`<div class="new">` + html.EscapeString(l) + "</div>")
				}
			}
			w.WriteString("</div>\n")
		default:
			w.WriteString(`<div class="hl" data-lang="` + html.EscapeString(lang) + `"><pre><code>`)
			for _, l := range Highlight("", lang, body) {
				w.WriteString(string(l) + "\n")
			}
			w.WriteString("</code></pre></div>\n")
		}
		return ast.WalkSkipChildren, nil
	})
	reg.Register(kindAlert, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		k := n.(*alert).kind
		if in {
			w.WriteString(`<div class="alert alert-` + k + `"><p class="alert-title">` + strings.ToUpper(k[:1]) + k[1:] + "</p>\n")
		} else {
			w.WriteString("</div>\n")
		}
		return ast.WalkContinue, nil
	})
	reg.Register(kindMath, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		if in {
			m := n.(*mathNode)
			c := "math"
			if m.block {
				c = "math math-block"
			}
			w.WriteString(`<span class="` + c + `">` + html.EscapeString(m.text) + "</span>")
		}
		return ast.WalkSkipChildren, nil
	})
	reg.Register(east.KindTaskCheckBox, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		if in {
			w.WriteString(`<input type="checkbox" disabled=""`)
			if n.(*east.TaskCheckBox).IsChecked {
				w.WriteString(` checked=""`)
			}
			w.WriteString("> ")
		}
		return ast.WalkContinue, nil
	})
}

var (
	reEmoji = regexp.MustCompile(`:([a-z0-9_+-]+):`)
	reShort = regexp.MustCompile(`(^|[^A-Za-z0-9_/@.&;` + "`" + `#-])(?:@([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:/[A-Za-z0-9][A-Za-z0-9_-]*|@[a-z0-9.-]+\.[a-z]{2,}|\[bot\])?)|(?:([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9._-]+))?(#|@)([0-9]{1,10}\b|[0-9a-f]{7,64}\b)|(GH-)([0-9]{1,10})\b|\b([0-9a-f]{7,64})\b)`)
	reAuto  = regexp.MustCompile(`https?://[^\s<>"']+`)
	reWiki  = regexp.MustCompile(`\[\[([^\]|\n]+)(?:\|([^\]\n]+))?\]\]`)
)

func emojis(s string) string {
	if !strings.Contains(s, ":") {
		return s
	}
	return reEmoji.ReplaceAllStringFunc(s, func(m string) string {
		if e := emoji.Get(m[1 : len(m)-1]); e != "" {
			return e
		}
		return m
	})
}

// link walks over clean HTML, fixes addresses and links what the text names.
func (m *Renderer) link(ctx context.Context, src string, o Options) string {
	z := nethtml.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	quiet := 0 // inside a link, code or a formula
	var stack []bool
	href := ""
	task := 0
	var autolinks []*core.Autolink
	if o.Repo != nil {
		autolinks = m.S.Autolinks(ctx, o.Repo.ID)
	}
	for {
		switch z.Next() {
		case nethtml.ErrorToken:
			return b.String()
		case nethtml.TextToken:
			t := string(z.Raw())
			if quiet > 0 {
				if t == href {
					t = m.short(t, o)
				}
				b.WriteString(t)
				continue
			}
			b.WriteString(m.words(ctx, t, o, autolinks))
		case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
			t := z.Token()
			q := false
			href = ""
			if t.Data == "a" {
				href = html.EscapeString(attr(&t, "href"))
			}
			switch t.Data {
			case "a", "pre", "code", "tt", "kbd", "samp":
				q = true
			case "span", "div":
				c := attr(&t, "class")
				q = strings.HasPrefix(c, "math") || c == "suggestion"
			}
			m.address(&t, o)
			if t.Data == "input" {
				if attr(&t, "type") != "checkbox" {
					continue
				}
				if o.Tasks {
					drop(&t, "disabled")
				}
				t.Attr = append(t.Attr, nethtml.Attribute{Key: "data-task", Val: strconv.Itoa(task)}, nethtml.Attribute{Key: "aria-label", Val: "Task"})
				task++
			}
			b.WriteString(t.String())
			switch t.Data {
			case "input", "img", "br", "hr", "source", "wbr", "col":
				continue
			}
			stack = append(stack, q)
			if q {
				quiet++
			}
			if len(t.Data) == 2 && t.Data[0] == 'h' && t.Data != "hr" {
				if id := attr(&t, "id"); id != "" {
					b.WriteString(`<a class="anchor" href="#` + html.EscapeString(strings.TrimPrefix(id, "user-content-")) + `" aria-label="Link to this heading"></a>`)
				}
			}
		case nethtml.EndTagToken:
			if n := len(stack); n > 0 {
				if stack[n-1] {
					quiet--
				}
				stack = stack[:n-1]
			}
			b.Write(z.Raw())
		default:
			b.Write(z.Raw())
		}
	}
}

func attr(t *nethtml.Token, k string) string {
	for _, a := range t.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func drop(t *nethtml.Token, k string) {
	for i, a := range t.Attr {
		if a.Key == k {
			t.Attr = append(t.Attr[:i], t.Attr[i+1:]...)
			return
		}
	}
}

// address turns the relative addresses of a file into those of its pages.
func (m *Renderer) address(t *nethtml.Token, o Options) {
	for i, a := range t.Attr {
		switch a.Key {
		case "href", "src", "poster":
			t.Attr[i].Val = m.relative(a.Val, o, a.Key != "href")
		case "srcset":
			var l []string
			for _, p := range strings.Split(a.Val, ",") {
				f := strings.Fields(p)
				if len(f) > 0 {
					f[0] = m.relative(f[0], o, true)
					l = append(l, strings.Join(f, " "))
				}
			}
			t.Attr[i].Val = strings.Join(l, ", ")
		}
	}
	if t.Data == "img" {
		t.Attr = append(t.Attr, nethtml.Attribute{Key: "loading", Val: "lazy"})
	}
}

func (m *Renderer) relative(s string, o Options, raw bool) string {
	if strings.HasPrefix(s, "#") || o.Repo == nil || o.Rev == "" && !o.Wiki {
		return s
	}
	u, err := url.Parse(s)
	if err != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(s, "//") {
		return s
	}
	base := "/" + o.Repo.Full()
	p := u.Path
	if o.Wiki {
		if strings.HasPrefix(p, "/") {
			return s
		}
		u.Path = path.Clean(base + "/wiki/" + p)
		return u.String()
	}
	kind := "/blob/"
	if raw {
		kind = "/raw/"
	}
	if strings.HasPrefix(p, "/") {
		p = path.Clean(p)
	} else {
		p = path.Clean("/" + o.Dir + "/" + p)
		if up := strings.Count(u.Path, "../"); up > depth(o.Dir) {
			// Past the top of the repository, so it means a page such as
			// ../../issues.
			q := path.Clean(base + "/blob/" + o.Rev + "/" + o.Dir + "/" + u.Path)
			u.Path = q
			return u.String()
		}
	}
	u.Path = base + kind + o.Rev + p
	if strings.HasSuffix(s, "/") {
		u.Path = base + "/tree/" + o.Rev + p
	}
	return u.String()
}

func depth(dir string) int {
	if dir = strings.Trim(dir, "/."); dir == "" {
		return 0
	}
	return strings.Count(dir, "/") + 1
}

// words links the names in a stretch of escaped text.
func (m *Renderer) words(ctx context.Context, s string, o Options, autolinks []*core.Autolink) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	var out strings.Builder
	last := 0
	// Addresses in commit messages aren't links yet.
	for _, x := range reAuto.FindAllStringIndex(s, -1) {
		out.WriteString(m.names(ctx, s[last:x[0]], o, autolinks))
		u := s[x[0]:x[1]]
		tail := len(strings.TrimRight(u, ".,;:!?)'"))
		out.WriteString(`<a href="` + u[:tail] + `" rel="nofollow">` + m.short(u[:tail], o) + "</a>")
		out.WriteString(u[tail:])
		last = x[1]
	}
	out.WriteString(m.names(ctx, s[last:], o, autolinks))
	return out.String()
}

var reOwn = regexp.MustCompile(`^/([^/]+)/([^/]+)/(issues|pull|discussions|commit)/([0-9a-f]+)(?:[/#?].*)?$`)

// short makes an address on this instance easier to read.
func (m *Renderer) short(u string, o Options) string {
	rest, ok := strings.CutPrefix(u, m.S.Cfg.Instance.URL)
	if !ok {
		return u
	}
	x := reOwn.FindStringSubmatch(rest)
	if x == nil {
		return u
	}
	name := x[1] + "/" + x[2]
	if o.Repo != nil && strings.EqualFold(name, o.Repo.Full()) {
		name = ""
	}
	if x[3] == "commit" {
		if name != "" {
			name += "@"
		}
		return name + "<code>" + x[4][:min(7, len(x[4]))] + "</code>"
	}
	return name + "#" + x[4]
}

func (m *Renderer) names(ctx context.Context, s string, o Options, autolinks []*core.Autolink) string {
	s = emojis(s)
	if o.Wiki {
		s = reWiki.ReplaceAllStringFunc(s, func(x string) string {
			g := reWiki.FindStringSubmatch(x)
			t, to := g[1], g[1]
			if g[2] != "" {
				to = g[2]
			}
			return `<a href="` + html.EscapeString("/"+o.Repo.Full()+"/wiki/"+url.PathEscape(strings.ReplaceAll(strings.TrimSpace(html.UnescapeString(to)), " ", "-"))) + `">` + t + "</a>"
		})
		if strings.Contains(s, "<a ") {
			return s
		}
	}
	for _, a := range autolinks {
		s = m.autolink(s, a)
	}
	if strings.Contains(s, "<a ") {
		return s
	}
	var out strings.Builder
	for {
		x := reShort.FindStringSubmatchIndex(s)
		if x == nil {
			break
		}
		g := func(i int) string {
			if x[2*i] < 0 {
				return ""
			}
			return s[x[2*i]:x[2*i+1]]
		}
		out.WriteString(s[:x[0]] + g(1))
		whole := s[x[0]+len(g(1)) : x[1]]
		link := ""
		switch {
		case g(2) != "":
			link = m.who(ctx, g(2))
		case g(5) == "#" || g(7) != "":
			n, _ := strconv.ParseInt(g(6)+g(8), 10, 64)
			if n > 0 && !(g(5) == "#" && strings.Trim(g(6), "0123456789") != "") {
				link = m.issue(ctx, o, g(3), g(4), n, whole)
			}
		case g(5) == "@" || g(9) != "":
			link = m.commit(ctx, o, g(3), g(4), g(6)+g(9), whole)
		}
		if link == "" {
			link = whole
		}
		out.WriteString(link)
		s = s[x[1]:]
	}
	out.WriteString(s)
	return out.String()
}

func (m *Renderer) autolink(s string, a *core.Autolink) string {
	set := `[0-9]+`
	if a.Alphanumeric {
		set = `[0-9A-Za-z-]+`
	}
	re, err := regexp.Compile(`(^|[^\w-])(` + regexp.QuoteMeta(html.EscapeString(a.Prefix)) + `)(` + set + `)\b`)
	if err != nil {
		return s
	}
	return re.ReplaceAllStringFunc(s, func(x string) string {
		g := re.FindStringSubmatch(x)
		return g[1] + `<a href="` + html.EscapeString(strings.ReplaceAll(a.Template, "<num>", g[3])) + `" rel="nofollow">` + g[2] + g[3] + "</a>"
	})
}

func (m *Renderer) who(ctx context.Context, name string) string {
	if org, team, ok := strings.Cut(name, "/"); ok {
		o, err := m.S.Org(ctx, org)
		if err != nil || !m.S.IsMember(ctx, o.ID, core.From(ctx).ID()) {
			return ""
		}
		t, err := m.S.Team(ctx, o, team)
		if err != nil {
			return ""
		}
		return `<a class="mention" href="` + "/orgs/" + o.Login + "/teams/" + t.Slug + `">@` + o.Login + "/" + t.Slug + "</a>"
	}
	u, err := m.S.UserByLogin(ctx, name)
	if err != nil {
		return ""
	}
	return `<a class="mention" href="` + html.EscapeString("/"+u.Login) + `">@` + html.EscapeString(name) + "</a>"
}

func (m *Renderer) repo(ctx context.Context, o Options, owner, name string) *core.Repo {
	if owner == "" {
		return o.Repo
	}
	r, err := m.S.Repo(ctx, owner, name, core.Read, "")
	if err != nil {
		return nil
	}
	return r
}

func (m *Renderer) issue(ctx context.Context, o Options, owner, name string, n int64, whole string) string {
	r := m.repo(ctx, o, owner, name)
	if r == nil {
		return ""
	}
	page, title := "issues", ""
	if i, err := m.S.IssueByNumber(ctx, r, n); err == nil {
		title = i.Title
		if i.IsPull {
			page = "pull"
		}
	} else if d, err := m.S.Discussion(ctx, r, n); err == nil {
		page, title = "discussions", d.Title
	} else {
		return ""
	}
	return `<a class="ref" href="` + "/" + r.Full() + "/" + page + "/" + strconv.FormatInt(n, 10) + `" title="` + html.EscapeString(title) + `">` + whole + "</a>"
}

func (m *Renderer) commit(ctx context.Context, o Options, owner, name, id, whole string) string {
	r := m.repo(ctx, o, owner, name)
	if r == nil || strings.Trim(id, "0123456789") == "" && len(id) < 12 {
		return ""
	}
	id = m.S.MapOr(ctx, r, id)
	c, err := m.S.Git(r).Commit(id)
	if err != nil {
		return ""
	}
	pre := ""
	if owner != "" {
		pre = html.EscapeString(owner+"/"+name) + "@"
	}
	return `<a class="ref" href="` + "/" + r.Full() + "/commit/" + c.ID + `" title="` + html.EscapeString(c.Title()) + `">` + pre + "<code>" + c.ID[:7] + "</code></a>"
}

// Tick changes the nth box of the task lists in a text.
func Tick(src string, n int, on bool) (string, bool) {
	doc := block.Parser().Parse(text.NewReader([]byte(src)))
	at := -1
	i := 0
	ast.Walk(doc, func(x ast.Node, in bool) (ast.WalkStatus, error) {
		if in && x.Kind() == east.KindTaskCheckBox {
			if i == n {
				// The box stands at the start of its paragraph's first line.
				p := x.Parent()
				if l := p.Lines(); l != nil && l.Len() > 0 {
					s := l.At(0)
					if k := strings.IndexByte(src[s.Start:], '['); k >= 0 {
						at = s.Start + k
					}
				}
				return ast.WalkStop, nil
			}
			i++
		}
		return ast.WalkContinue, nil
	})
	if at < 0 || at+2 >= len(src) || src[at+2] != ']' {
		return src, false
	}
	c := " "
	if on {
		c = "x"
	}
	return src[:at+1] + c + src[at+2:], true
}

// Tasks counts the boxes of a text.
func Tasks(src string) (done, all int) {
	if !strings.Contains(src, "[ ]") && !strings.Contains(strings.ToLower(src), "[x]") {
		return
	}
	for _, m := range reTask.FindAllStringSubmatch(src, -1) {
		all++
		if m[1] != " " {
			done++
		}
	}
	return
}

var reTask = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+[.)])\s+\[([ xX])\]\s`)

// Excerpt is the start of a Markdown text without its marks.
func Excerpt(src string, n int) string {
	doc := block.Parser().Parse(text.NewReader([]byte(src)))
	var b strings.Builder
	ast.Walk(doc, func(x ast.Node, in bool) (ast.WalkStatus, error) {
		if b.Len() > 4*n {
			return ast.WalkStop, nil
		}
		switch t := x.(type) {
		case *ast.Text:
			if in {
				b.Write(t.Segment.Value([]byte(src)))
				if t.SoftLineBreak() || t.HardLineBreak() {
					b.WriteByte(' ')
				}
			}
		case *ast.String:
			if in {
				b.Write(t.Value)
			}
		case *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		default:
			if !in && x.Type() == ast.TypeBlock {
				b.WriteByte(' ')
			}
		}
		return ast.WalkContinue, nil
	})
	r := []rune(strings.Join(strings.Fields(b.String()), " "))
	if len(r) > n {
		return strings.TrimRight(string(r[:n]), " .,;") + "…"
	}
	return string(r)
}

// EmojiName is the name of an emoji image in an address.
func EmojiName(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
