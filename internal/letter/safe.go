package letter

import (
	"html"
	"html/template"
	"net/url"
	"strings"

	"golang.org/x/net/html/atom"

	xhtml "golang.org/x/net/html"
)

// limit is how much of a text goes into a mail. Gmail cuts mails at 102 KB.
const limit = 60 << 10

// styles are what elements look like. The class carries the dark colours.
var styles = map[atom.Atom][2]string{
	atom.P:          {"", "margin:0 0 14px"},
	atom.H1:         {"ink", "margin:20px 0 10px;font-size:19px;line-height:1.35;font-weight:700;color:#16211d"},
	atom.H2:         {"ink", "margin:20px 0 10px;font-size:17px;line-height:1.35;font-weight:700;color:#16211d"},
	atom.H3:         {"ink", "margin:18px 0 8px;font-size:15px;line-height:1.4;font-weight:700;color:#16211d"},
	atom.H4:         {"ink", "margin:16px 0 8px;font-size:15px;line-height:1.4;font-weight:700;color:#16211d"},
	atom.H5:         {"ink", "margin:16px 0 8px;font-size:14px;line-height:1.4;font-weight:700;color:#16211d"},
	atom.H6:         {"ink", "margin:16px 0 8px;font-size:14px;line-height:1.4;font-weight:700;color:#16211d"},
	atom.Ul:         {"", "margin:0 0 14px;padding:0 0 0 24px"},
	atom.Ol:         {"", "margin:0 0 14px;padding:0 0 0 24px"},
	atom.Li:         {"", "margin:0 0 4px"},
	atom.Blockquote: {"dim line", "margin:0 0 14px;padding:0 0 0 14px;border-left:3px solid #d8ddd5;color:#64726b"},
	atom.Pre:        {"sunk ink", "margin:0 0 14px;padding:12px 14px;background-color:#f1f3ee;border-radius:7px;font-family:" + mono + ";font-size:13px;line-height:1.5;color:#16211d;white-space:pre-wrap;tab-size:4;overflow-wrap:anywhere;word-break:break-word"},
	atom.Code:       {"sunk ink", "padding:1px 5px;background-color:#ebeee8;border-radius:4px;font-family:" + mono + ";font-size:13px;color:#16211d"},
	atom.Table:      {"", "margin:0 0 14px;border-collapse:collapse"},
	atom.Th:         {"line", "padding:5px 10px;border:1px solid #d8ddd5;font-size:14px;text-align:left"},
	atom.Td:         {"line", "padding:5px 10px;border:1px solid #d8ddd5;font-size:14px"},
	atom.Hr:         {"line", "margin:18px 0;border:0;border-top:1px solid #d8ddd5"},
	atom.Strong:     {}, atom.B: {}, atom.Em: {}, atom.I: {}, atom.Del: {}, atom.S: {}, atom.Sub: {}, atom.Sup: {}, atom.Br: {}, atom.Thead: {}, atom.Tbody: {}, atom.Tr: {},
}

const mono = "SFMono-Regular,Menlo,Consolas,'Liberation Mono',monospace"

// safe turns the HTML of a comment into HTML for a mail: few elements, all
// with their own styles, whole addresses, and links in place of pictures.
func safe(s, home, here string, link template.CSS) template.HTML {
	l, err := xhtml.ParseFragment(strings.NewReader(s), &xhtml.Node{Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return template.HTML("<p>" + html.EscapeString(s) + "</p>")
	}
	w := &writer{home: home, here: here, link: string(link)}
	for _, n := range l {
		w.node(n, false)
	}
	if w.full {
		w.b.WriteString(`<p class="dim" style="margin:0 0 14px;color:#64726b">There is more, which the page shows.</p>`)
	}
	return template.HTML(w.b.String())
}

type writer struct {
	b                strings.Builder
	home, here, link string
	full             bool
}

// ticks reports whether an entry of a list starts with a box to tick.
func ticks(n *xhtml.Node) bool {
	for n = n.FirstChild; n != nil; n = n.NextSibling {
		if n.DataAtom == atom.Input || n.DataAtom == atom.P && ticks(n) || n.DataAtom == atom.Label && ticks(n) {
			return true
		}
		if n.Type != xhtml.TextNode || strings.TrimSpace(n.Data) != "" {
			return false
		}
	}
	return false
}

func attr(n *xhtml.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

// address makes an address whole, or empty when a mail can't have it.
func (w *writer) address(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || s == "" {
		return ""
	}
	switch {
	case u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "mailto":
		return u.String()
	case u.Scheme != "":
		return ""
	case strings.HasPrefix(s, "#"):
		return "" // the place is in the page, not in the mail
	}
	at, err := url.Parse(w.here)
	if err != nil {
		return ""
	}
	return at.ResolveReference(u).String()
}

func (w *writer) node(n *xhtml.Node, pre bool) {
	if w.full {
		return
	}
	if w.b.Len() > limit {
		w.full = true
		return
	}
	switch n.Type {
	case xhtml.TextNode:
		w.b.WriteString(html.EscapeString(n.Data))
		return
	case xhtml.ElementNode:
	default:
		return
	}
	in := func() {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.node(c, pre || n.DataAtom == atom.Pre)
		}
	}
	anchor := func(to, text string) {
		w.b.WriteString(`<a class="link" href="` + html.EscapeString(to) + `" style="color:` + w.link + `;text-decoration:none">`)
		if text != "" {
			w.b.WriteString(html.EscapeString(text))
		} else {
			in()
		}
		w.b.WriteString("</a>")
	}
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Svg, atom.Button, atom.Form, atom.Textarea, atom.Select, atom.Template, atom.Object, atom.Iframe:
		return
	case atom.A:
		if n.FirstChild == nil {
			return
		}
		if n.FirstChild.DataAtom == atom.Img && n.FirstChild.NextSibling == nil {
			in() // a picture that links to itself
		} else if to := w.address(attr(n, "href")); to != "" {
			anchor(to, "")
		} else if !strings.HasPrefix(attr(n, "href"), "#") || !strings.Contains(attr(n, "class"), "anchor") {
			in()
		}
		return
	case atom.Img, atom.Video:
		name := attr(n, "alt")
		if name == "" {
			name = map[atom.Atom]string{atom.Img: "picture", atom.Video: "video"}[n.DataAtom]
		}
		if to := w.address(attr(n, "src")); to != "" {
			anchor(to, "["+name+"]")
		} else {
			w.b.WriteString(html.EscapeString("[" + name + "]"))
		}
		return
	case atom.Input:
		if attr(n, "type") == "checkbox" {
			box := "☐"
			for _, a := range n.Attr {
				if a.Key == "checked" {
					box = "☑"
				}
			}
			w.b.WriteString(box + " ")
		}
		return
	case atom.Summary:
		w.b.WriteString(`<p style="margin:0 0 6px"><b>`)
		in()
		w.b.WriteString("</b></p>")
		return
	}
	st, ok := styles[n.DataAtom]
	if !ok {
		in()
		return
	}
	if n.DataAtom == atom.Code && pre {
		in()
		return
	}
	if n.DataAtom == atom.Li && ticks(n) {
		st[1] += ";list-style:none"
	}
	w.b.WriteString("<" + n.Data)
	if st[0] != "" {
		w.b.WriteString(` class="` + st[0] + `"`)
	}
	if n.DataAtom == atom.Ol {
		if s := attr(n, "start"); s != "" {
			w.b.WriteString(` start="` + html.EscapeString(s) + `"`)
		}
	}
	if st[1] != "" {
		w.b.WriteString(` style="` + html.EscapeString(st[1]) + `"`)
	}
	w.b.WriteString(">")
	if n.DataAtom == atom.Br || n.DataAtom == atom.Hr {
		return
	}
	in()
	w.b.WriteString("</" + n.Data + ">")
}
