package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/markup"
)

// num is a number, also when an agent puts it in quotes.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"# `)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // as if it weren't there
	}
	*n = num(f)
	return nil
}

type answer struct {
	Summary  string `json:"summary"`
	Comments []struct {
		Path  string `json:"path"`
		Line  num    `json:"line"`
		Start num    `json:"start_line"`
		Side  string `json:"side"`
		Body  string `json:"body"`
	} `json:"comments"`
}

type found struct {
	Text       string   `json:"text"`
	Labels     []string `json:"labels"`
	Duplicates []num    `json:"duplicates"`
}

// block finds the last JSON object of a text that is of use. Agents put words
// before and after it, whatever they are told.
func block(s string, try func(raw []byte) bool) bool {
	for at := len(s); at > 0; {
		if at = strings.LastIndexByte(s[:at], '{'); at < 0 {
			return false
		}
		// Only one that starts a line can be the outermost.
		if head := s[strings.LastIndexByte(s[:at], '\n')+1 : at]; strings.TrimSpace(head) != "" {
			continue
		}
		for _, t := range []string{s[at:], mend(s[at:])} {
			var raw json.RawMessage
			if json.NewDecoder(strings.NewReader(t)).Decode(&raw) == nil && try(raw) {
				return true
			}
		}
	}
	return false
}

// mend writes line breaks inside of JSON strings the way JSON wants them.
func mend(s string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case in && c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			i++
			b.WriteByte(s[i])
		case in && c == '\n':
			b.WriteString(`\n`)
		case in && c == '\t':
			b.WriteString(`\t`)
		case c == '"':
			in = !in
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func has(raw []byte, keys ...string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func readReview(s string) (a answer) {
	if !block(s, func(raw []byte) bool {
		a = answer{}
		return has(raw, "summary", "comments") && !has(raw, "path") && json.Unmarshal(raw, &a) == nil
	}) {
		a = answer{Summary: s}
	}
	return a
}

func readFind(s string) (f found, ok bool) {
	ok = block(s, func(raw []byte) bool {
		f = found{}
		return has(raw, "text", "labels", "duplicates") && json.Unmarshal(raw, &f) == nil
	})
	return f, ok
}

var reColor = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|.)`)

// plain takes out what doesn't show: colours of a terminal, control
// characters, and characters that hide or reorder text.
func plain(s string) string {
	s = reColor.ReplaceAllString(strings.ToValidUTF8(s, ""), "")
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return c
		case c == '\r', unicode.IsControl(c), unicode.Is(unicode.Cf, c) && c != '\u200d', c >= 0xE0000 && c <= 0xE0FFF, c >= 0xE000 && c <= 0xF8FF:
			return -1
		}
		return c
	}, s)
}

var (
	reLink = regexp.MustCompile(`!?\[([^\[\]]*)\]\(\s*<?([^\s<>()]*)>?[^()]*\)`)
	reRef  = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:`)
	reBare = regexp.MustCompile(`(?i)\b(?:https?://|ftp://|mailto:|www\.)[^\s<>()\[\]` + "`" + `"']+`)
	reSpan = regexp.MustCompile("`+")

	// What would make the reader's browser fetch something, or lead away.
	reLoads = regexp.MustCompile(`(?i)<(?:img|picture|source|video|audio|iframe|object|embed|svg|form|input|link|style|script)\b[^>]*>|class="mermaid"`)
	reHref  = regexp.MustCompile(`(?i)<a\b[^>]*\shref="([^"]*)"`)
	reImg   = regexp.MustCompile(`(?i)^<img\b[^>]*\ssrc="/[^/]`)
)

// tidy makes an answer safe to show. A picture from somewhere else could carry
// what the agent has read away as soon as somebody opens the page, so there
// are none, and addresses are shown as text.
func (x *AI) tidy(ctx context.Context, r *core.Repo, s string) string {
	s = strings.TrimSpace(plain(s))
	if s == "" {
		return ""
	}
	if len(s) > 60000 {
		s = strings.ToValidUTF8(s[:60000], "") + " …"
	}
	own := func(u string) bool {
		return strings.HasPrefix(u, x.S.Cfg.Instance.URL+"/") || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//")
	}
	var out []string
	fence := ""
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimLeft(l, " >*-+0123456789.")
		if fence != "" {
			if t := strings.TrimSpace(l); strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
			}
			out = append(out, l)
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			n := len(t) - len(strings.TrimLeft(t, t[:1]))
			fence = t[:n]
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(t[n:])), "mermaid") {
				l = strings.TrimSuffix(l, t[n:])
			}
			out = append(out, l)
			continue
		}
		if reRef.MatchString(l) {
			l = "`" + strings.ReplaceAll(strings.TrimSpace(l), "`", "'") + "`"
		} else {
			l = outside(l, func(p string) string {
				p = reLink.ReplaceAllStringFunc(p, func(m string) string {
					k := reLink.FindStringSubmatch(m)
					if m[0] != '!' && own(k[2]) {
						return m
					}
					if k[2] == "" {
						return k[1]
					}
					return k[1] + " (`" + k[2] + "`)"
				})
				p = strings.ReplaceAll(p, "![", "[")
				p = outside(p, func(p string) string {
					return reBare.ReplaceAllStringFunc(p, func(u string) string {
						if own(u) {
							return u
						}
						return "`" + u + "`"
					})
				})
				return outside(p, func(p string) string { return strings.ReplaceAll(p, "<", "&lt;") })
			})
		}
		out = append(out, l)
	}
	s = strings.Join(out, "\n")
	if fence != "" {
		s += "\n" + fence
	}
	// The renderer has the last word on what is a picture or a link.
	h := string(x.Web.Mark.Markdown(ctx, s, markup.Options{Repo: r, Breaks: true}))
	bad := false
	for _, m := range reLoads.FindAllString(h, -1) {
		bad = bad || !reImg.MatchString(m)
	}
	for _, m := range reHref.FindAllStringSubmatch(h, -1) {
		bad = bad || !own(m[1])
	}
	if bad {
		f := "~~~~"
		for strings.Contains(s, f) {
			f += "~"
		}
		return fmt.Sprintf("%stext\n%s\n%s", f, s, f)
	}
	return s
}

// outside changes the parts of a line that aren't code.
func outside(l string, f func(string) string) string {
	var b bytes.Buffer
	for l != "" {
		at := reSpan.FindStringIndex(l)
		if at == nil {
			break
		}
		tick := l[at[0]:at[1]]
		end := -1
		for _, m := range reSpan.FindAllStringIndex(l[at[1]:], -1) {
			if m[1]-m[0] == len(tick) {
				end = at[1] + m[1]
				break
			}
		}
		if end < 0 {
			break
		}
		b.WriteString(f(l[:at[0]]))
		b.WriteString(l[at[0]:end])
		l = l[end:]
	}
	b.WriteString(f(l))
	return b.String()
}
