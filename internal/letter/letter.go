// Package letter lays out the mails that an instance sends.
//
// Programs that show mail understand little: tables, inline styles, and a style
// sheet at best. So everything works with inline styles alone. The style
// sheets only add the dark colours and the layout for phones. Nothing is
// loaded from anywhere, and nothing tells the sender that a mail was read.
package letter

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/markup"
)

//go:embed layout.html
var layout string

//go:embed mark.png
var mark []byte

var page = template.Must(template.New("letter").Funcs(template.FuncMap{"last": func(n int, l [][2]string) bool { return n == len(l)-1 }}).Parse(layout))

// Writer lays out letters.
type Writer struct {
	S    *core.Service
	Mark *markup.Renderer
}

// New makes the mails of an instance look like it.
func New(s *core.Service) *Writer {
	w := &Writer{S: s, Mark: &markup.Renderer{S: s}}
	s.Dress = w.Dress
	return w
}

const sans = "-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif"

// Outlook on Windows draws with Word, which knows no padding on links and no
// largest width.
const oldOutlook = `<!--[if mso]><xml><o:OfficeDocumentSettings><o:PixelsPerInch>96</o:PixelsPerInch></o:OfficeDocumentSettings></xml><style>.btn{padding:11px 22px}.btn a{padding:0!important}td,p,h1,a,span,b{font-family:'Segoe UI',Arial,sans-serif!important}</style><![endif]-->`

// colours are those that depend on the accent of the instance.
type colours struct{ Link, Fill, OnFill, DarkLink, DarkFill, OnDarkFill template.CSS }

// reSuggest finds suggested changes, which need the lines around them to be
// shown as such.
var reSuggest = regexp.MustCompile("(?m)^( {0,3})(`{3,}|~{3,})suggestion[^\n`]*$")

var reHex = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

func paint(accent string) colours {
	c := colours{"#0b6e5f", "#0b6e5f", "#ffffff", "#5cc9b4", "#3fb8a1", "#06201b"}
	if !reHex.MatchString(accent) {
		return c // programs for mail don't know the newer ways to write a colour
	}
	x := accent[1:]
	if len(x) == 3 {
		x = string([]byte{x[0], x[0], x[1], x[1], x[2], x[2]})
	}
	n, _ := strconv.ParseUint(x, 16, 32)
	r, g, b := int(n>>16), int(n>>8&255), int(n&255)
	hex := func(r, g, b int) template.CSS { return template.CSS(fmt.Sprintf("#%02x%02x%02x", r, g, b)) }
	light := func(r, g, b int) int { return (299*r + 587*g + 114*b) / 1000 }
	mix := func(v, to, part int) int { return v + (to-v)*part/100 }
	on := func(r, g, b int) template.CSS {
		if light(r, g, b) > 150 {
			return "#10201c"
		}
		return "#ffffff"
	}
	c.Fill, c.OnFill = hex(r, g, b), on(r, g, b)
	// Links have to be readable on white, and on nearly black.
	lr, lg, lb := r, g, b
	for light(lr, lg, lb) > 115 {
		lr, lg, lb = mix(lr, 0, 10), mix(lg, 0, 10), mix(lb, 0, 10)
	}
	c.Link = hex(lr, lg, lb)
	dr, dg, db := r, g, b
	for light(dr, dg, db) < 150 {
		dr, dg, db = mix(dr, 255, 12)+1, mix(dg, 255, 12)+1, mix(db, 255, 12)+1
	}
	c.DarkLink, c.DarkFill, c.OnDarkFill = hex(min(dr, 255), min(dg, 255), min(db, 255)), hex(min(dr, 255), min(dg, 255), min(db, 255)), "#10201c"
	return c
}

// logo is the picture at the top, which travels with the mail. A mark that is
// an SVG can't be shown there, so the name stands alone then.
func (w *Writer) logo() *core.MailFile {
	f := w.S.Cfg.Instance.Logo
	if f == "" {
		return &core.MailFile{ID: "logo", Name: "logo.png", Type: "image/png", Data: mark}
	}
	b, err := os.ReadFile(f)
	if err != nil || len(b) > 200<<10 {
		return nil
	}
	switch t := http.DetectContentType(b); t {
	case "image/png", "image/jpeg", "image/gif":
		return &core.MailFile{ID: "logo", Name: "logo." + strings.TrimPrefix(t, "image/"), Type: t, Data: b}
	}
	return nil
}

var faces = []string{"#0b6e5f", "#1f5f99", "#7a3f8c", "#a4472b", "#7a5600", "#3f6b2a", "#5b4fa8", "#9a3560"}

// Dress gives a mail its HTML.
func (w *Writer) Dress(ctx context.Context, m *core.Mail) error {
	l, in := m.Letter, w.S.Cfg.Instance
	d := map[string]any{"L": l, "Subject": m.Subject, "Name": in.Name, "Home": in.URL, "Host": w.S.Cfg.Host(), "Sans": template.CSS(sans), "C": paint(in.Accent), "OldOutlook": template.HTML(oldOutlook),
		"Blank": template.HTML(strings.Repeat("&#847;&zwnj;&nbsp;", 60))}
	if f := w.logo(); f != nil {
		f.ID += "@" + w.S.Cfg.Hostname()
		m.Files = append(m.Files, *f)
		d["Logo"] = template.URL("cid:" + f.ID)
	}
	if l.By != "" {
		h := fnv.New32a()
		h.Write([]byte(strings.ToLower(l.By)))
		d["Face"] = template.CSS(faces[h.Sum32()%uint32(len(faces))])
		d["Initial"] = strings.ToUpper(string([]rune(l.By)[:1]))
	}
	tone, style := "good", "background-color:#dcf1e2;color:#1f7a45"
	switch l.Tone {
	case "bad":
		tone, style = "bad", "background-color:#f9e2db;color:#a83420"
	case "plum":
		tone, style = "plum", "background-color:#f0e2f4;color:#7a3f8c"
	}
	d["Tone"], d["ToneStyle"] = tone, template.CSS(style)
	d["Preview"] = preview(l)
	if l.Body != "" {
		// The reader sees what they may see, so links to things that are
		// private for them give nothing away.
		ctx = core.As(ctx, w.S.UserByID(ctx, l.For))
		o := markup.Options{Breaks: true}
		if r, err := w.S.RepoByID(ctx, l.Repo); err == nil {
			w.S.Owner(ctx, r)
			o.Repo = r
		}
		d["Body"] = safe(string(w.Mark.Markdown(ctx, reSuggest.ReplaceAllString(l.Body, "${1}Change it to:\n\n$1$2"), o)), in.URL, l.URL, paint(in.Accent).Link)
	}
	var b bytes.Buffer
	if err := page.Execute(&b, d); err != nil {
		return err
	}
	m.HTML = b.String()
	return nil
}

// preview is what lists of mails show after the subject.
func preview(l *core.Letter) string {
	var s string
	switch {
	case l.By != "" && l.Body != "":
		s = l.By + " " + l.Did + ": " + l.Body
	case l.By != "":
		s = l.By + " " + l.Did + "."
	case len(l.Text) > 0:
		s = strings.Join(l.Text, " ")
	default:
		for _, f := range l.Facts {
			s += f[0] + " " + f[1] + ". "
		}
		if l.Mark != "" {
			s = l.Mark + ". " + s
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 140 {
		s = string(r[:139]) + "…"
	}
	if r := []rune(s); len(r) > 0 {
		s = string(unicode.ToUpper(r[0])) + string(r[1:])
	}
	return s
}
