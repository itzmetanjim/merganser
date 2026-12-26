package ci

import (
	"bytes"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"strconv"
	"strings"
)

// view turns the text of a log into lines for the page. first is the number
// of the first line. Groups fold when whole says that the text has all of a
// step, else their names are plain lines.
func view(b []byte, step, first int, whole bool) (template.HTML, int) {
	var o strings.Builder
	n, open := first, false
	for len(b) > 0 {
		l, rest, _ := bytes.Cut(b, []byte("\n"))
		b = rest
		s := string(l)
		at := ""
		if len(s) > 20 && s[4] == '-' && s[10] == 'T' {
			if i := strings.IndexByte(s, ' '); i > 0 {
				at, s = s[11:min(19, i)], s[i+1:]
			} else if strings.HasSuffix(s, "Z") {
				at, s = s[11:19], ""
			}
		}
		s = strings.TrimSuffix(s, "\r")
		if i := strings.LastIndexByte(s, '\r'); i >= 0 {
			s = s[i+1:] // a progress bar that wrote over itself
		}
		class := ""
		if t, ok := strings.CutPrefix(s, "##["); ok {
			if k, t, ok := strings.Cut(t, "]"); ok {
				switch k {
				case "group":
					if whole {
						if open {
							o.WriteString("</details>")
						}
						fmt.Fprintf(&o, `<details class="g"><summary>%s</summary>`, paint(t))
						open = true
						continue
					}
					s, class = t, "grp"
				case "endgroup":
					if open {
						o.WriteString("</details>")
						open = false
					}
					continue
				case "command":
					s, class = t, "cmd"
				case "error":
					s, class = "Error: "+t, "bad"
				case "warning":
					s, class = "Warning: "+t, "warn"
				case "notice":
					s, class = "Notice: "+t, "note1"
				case "debug":
					s, class = t, "dbg"
				case "section":
					s, class = t, "grp"
				}
			}
		}
		if len(s) > 20000 {
			s = s[:20000] + "…"
		}
		id := fmt.Sprintf("s%d-l%d", step, n)
		fmt.Fprintf(&o, `<div class="l" id="%s"><a href="#%s" title="%s">%d</a><span`, id, id, html.EscapeString(at), n)
		if class != "" {
			o.WriteString(` class="` + class + `"`)
		}
		o.WriteString(">" + paint(s) + "</span></div>")
		n++
	}
	if open {
		o.WriteString("</details>")
	}
	return template.HTML(o.String()), n
}

var (
	reEsc = regexp.MustCompile("\x1b(?:\\[([0-9;:]*)([A-Za-z])|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|.)")
	reURL = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `\x1b]+[^\s<>"'` + "`" + `\x1b.,;:!?)\]}]`)
)

// plain escapes text and links the addresses in it.
func plain(s string) string {
	var o strings.Builder
	last := 0
	for _, m := range reURL.FindAllStringIndex(s, -1) {
		o.WriteString(html.EscapeString(s[last:m[0]]))
		u := html.EscapeString(s[m[0]:m[1]])
		o.WriteString(`<a class="u" href="` + u + `" rel="nofollow noopener">` + u + "</a>")
		last = m[1]
	}
	o.WriteString(html.EscapeString(s[last:]))
	return o.String()
}

// paint turns the colors of a terminal into classes.
func paint(s string) string {
	if !strings.ContainsRune(s, 0x1b) {
		return plain(s)
	}
	var o strings.Builder
	var bold, dim, italic, under, inverse bool
	fg, bg := "", ""
	span := func(t string) {
		if t == "" {
			return
		}
		var c, st []string
		for _, x := range []struct {
			on   bool
			name string
		}{{bold, "ab"}, {dim, "ad"}, {italic, "ai"}, {under, "au"}, {inverse, "av"}} {
			if x.on {
				c = append(c, x.name)
			}
		}
		for i, v := range []string{fg, bg} {
			switch {
			case v == "":
			case v[0] == '#':
				st = append(st, []string{"color:", "background:"}[i]+v)
			default:
				c = append(c, []string{"f", "b"}[i]+v)
			}
		}
		if len(c)+len(st) == 0 {
			o.WriteString(plain(t))
			return
		}
		o.WriteString("<span")
		if len(c) > 0 {
			o.WriteString(` class="` + strings.Join(c, " ") + `"`)
		}
		if len(st) > 0 {
			o.WriteString(` style="` + strings.Join(st, ";") + `"`)
		}
		o.WriteString(">" + plain(t) + "</span>")
	}
	last := 0
	for _, m := range reEsc.FindAllStringSubmatchIndex(s, -1) {
		span(s[last:m[0]])
		last = m[1]
		if m[2] < 0 || s[m[4]:m[5]] != "m" {
			continue
		}
		var p []int
		for _, x := range strings.FieldsFunc(s[m[2]:m[3]]+";", func(r rune) bool { return r == ';' || r == ':' }) {
			n, _ := strconv.Atoi(x)
			p = append(p, n)
		}
		if len(p) == 0 {
			p = []int{0}
		}
		for i := 0; i < len(p); i++ {
			switch n := p[i]; {
			case n == 0:
				bold, dim, italic, under, inverse, fg, bg = false, false, false, false, false, "", ""
			case n == 1:
				bold = true
			case n == 2:
				dim = true
			case n == 3:
				italic = true
			case n == 4:
				under = true
			case n == 7:
				inverse = true
			case n == 22:
				bold, dim = false, false
			case n == 23:
				italic = false
			case n == 24:
				under = false
			case n == 27:
				inverse = false
			case n >= 30 && n <= 37:
				fg = strconv.Itoa(n - 30)
			case n >= 90 && n <= 97:
				fg = strconv.Itoa(n - 82)
			case n == 39:
				fg = ""
			case n >= 40 && n <= 47:
				bg = strconv.Itoa(n - 40)
			case n >= 100 && n <= 107:
				bg = strconv.Itoa(n - 92)
			case n == 49:
				bg = ""
			case n == 38 || n == 48:
				v := ""
				if i+2 < len(p) && p[i+1] == 5 {
					v = color(p[i+2])
					i += 2
				} else if i+4 < len(p) && p[i+1] == 2 {
					v = fmt.Sprintf("#%02x%02x%02x", p[i+2]&255, p[i+3]&255, p[i+4]&255)
					i += 4
				}
				if n == 38 {
					fg = v
				} else {
					bg = v
				}
			}
		}
	}
	span(s[last:])
	return o.String()
}

// color gives one of the 256 colors that terminals number.
func color(n int) string {
	switch {
	case n < 0 || n > 255:
		return ""
	case n < 16:
		return strconv.Itoa(n)
	case n >= 232:
		v := 8 + (n-232)*10
		return fmt.Sprintf("#%02x%02x%02x", v, v, v)
	}
	n -= 16
	l := []int{0, 95, 135, 175, 215, 255}
	return fmt.Sprintf("#%02x%02x%02x", l[n/36], l[n/6%6], l[n%6])
}
