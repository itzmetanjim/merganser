package web

import (
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"html"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/emoji"
	"github.com/itzmetanjim/merganser/internal/markup"
)

//go:embed all:templates
var templates embed.FS

//go:embed assets
var assets embed.FS

type asset struct {
	name, ctype string
	raw, gz     []byte
	hash        string
}

// files are read when the first page needs one. The program also runs as a
// hook of git, for every push, where nothing of this is of use.
var files = sync.OnceValue(loadAssets)

func loadAssets() map[string]*asset {
	out := map[string]*asset{}
	fs.WalkDir(assets, "assets", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := assets.ReadFile(p)
		s := sha256.Sum256(b)
		a := &asset{name: strings.TrimPrefix(p, "assets/"), raw: b, hash: hex.EncodeToString(s[:6])}
		a.ctype = mime.TypeByExtension(path.Ext(p))
		switch path.Ext(p) {
		case ".woff2":
			a.ctype = "font/woff2"
		case ".js":
			a.ctype = "text/javascript; charset=utf-8"
		case ".txt":
			a.ctype = "text/plain; charset=utf-8"
		}
		out[a.name] = a
		return nil
	})
	return out
}

// Asset is the address of a bundled file. It changes when the file does.
func Asset(name string) string {
	a := files()[name]
	if a == nil {
		panic("no asset " + name)
	}
	return "/assets/" + a.hash + "/" + name
}

func (w *Web) asset(p *Page) error {
	a := files()[p.V("name")]
	if a == nil {
		return core.ErrNotFound
	}
	h := p.W.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	if p.V("hash") != a.hash {
		h.Set("Cache-Control", "public, max-age=300")
	}
	b := a.raw
	if len(b) > 1000 && !strings.HasSuffix(a.name, ".woff2") && strings.Contains(p.R.Header.Get("Accept-Encoding"), "gzip") {
		unlock := w.S.Lock("asset/" + a.name)
		if a.gz == nil {
			var z strings.Builder
			g, _ := gzip.NewWriterLevel(&z, 9)
			g.Write(a.raw)
			g.Close()
			a.gz = []byte(z.String())
		}
		unlock()
		h.Set("Content-Encoding", "gzip")
		h.Set("Vary", "Accept-Encoding")
		b = a.gz
	}
	h.Set("Content-Length", fmt.Sprint(len(b)))
	if p.R.Method != "HEAD" {
		p.W.Write(b)
	}
	return nil
}

// visIcons tell at a glance who can see something.
var visIcons = map[string]string{"public": "globe", "internal": "building", "private": "lock"}

var funcs = template.FuncMap{
	"asset": Asset,
	"icon": func(name string, class ...string) template.HTML {
		c := "i"
		if len(class) > 0 {
			c += " " + class[0]
		}
		return template.HTML(`<svg class="` + c + `" aria-hidden="true"><use href="` + Asset("vendor/icons.svg") + `#` + name + `"/></svg>`)
	},
	"avatar": func(u *core.User, size int) template.HTML {
		if u == nil {
			return ""
		}
		return template.HTML(fmt.Sprintf(`<img class="avatar%s" src="%s" width="%d" height="%d" alt="" loading="lazy">`, map[bool]string{true: " org"}[u.IsOrg()], avatarURL(u), size, size))
	},
	"face": func(mail, name string, size int) template.HTML {
		return template.HTML(fmt.Sprintf(`<img class="avatar" src="/avatars/e/%s" width="%d" height="%d" alt="" loading="lazy">`, base64.RawURLEncoding.EncodeToString([]byte(name)), size, size))
	},
	"when": func(t any) template.HTML { return When(unix(t)) },
	"date": func(t any) template.HTML {
		n := unix(t)
		if n == 0 {
			return ""
		}
		x := time.Unix(n, 0).UTC()
		return template.HTML(`<time datetime="` + x.Format(time.RFC3339) + `" data-date>` + x.Format("2 Jan 2006") + `</time>`)
	},
	"iso":  func(t any) string { return time.Unix(unix(t), 0).UTC().Format(time.RFC3339) },
	"day":  func(t any) string { return dayOf(unix(t)) },
	"took": took,
	"licence": func(k string) string {
		if l := core.LicenseByKey(k); l != nil {
			return l.SPDX
		}
		return k
	},
	"bytes":  Bytes,
	"num":    Num,
	"plural": Plural,
	"whySub": func(s string) string {
		if t := map[string]string{"author": "you opened this", "assign": "you're assigned", "mention": "you were mentioned", "team_mention": "your team was mentioned", "comment": "you commented", "review_requested": "your review was requested", "state_change": "you changed the state", "manual": "you subscribed"}[s]; t != "" {
			return t
		}
		return "you're watching this repository"
	},
	"dict": dict,
	"pkgkind": func(k string) string {
		if n := map[string]string{"container": "Container", "npm": "npm", "maven": "Maven", "nuget": "NuGet", "rubygems": "RubyGems", "pypi": "PyPI", "cargo": "Cargo", "go": "Go", "generic": "Files"}[k]; n != "" {
			return n
		}
		return k
	},
	"hasPrefix": strings.HasPrefix,
	"list":      func(x ...any) []any { return x },
	"strs":      func(x ...string) []string { return x },
	"title":     markup.Title,
	"excerpt":   func(s string, n int) string { return markup.Excerpt(s, n) },
	"short": func(s string) string {
		if len(s) > 7 && strings.Trim(s, "0123456789abcdef") == "" {
			return s[:7]
		}
		return s
	},
	"pathesc":  func(s string) string { return escPath(s) },
	"queryesc": url.QueryEscape,
	"add":      func(a, b any) int64 { return whole(a) + whole(b) },
	"sub":      func(a, b any) int64 { return whole(a) - whole(b) },
	"mul":      func(a, b any) int64 { return whole(a) * whole(b) },
	"div":      func(a, b any) int64 { return whole(a) / max(1, whole(b)) },
	"pct": func(a, b any) int64 {
		if whole(b) == 0 {
			return 0
		}
		return whole(a) * 100 / whole(b)
	},
	"json":      func(v any) string { b, _ := json.Marshal(v); return string(b) },
	"lower":     strings.ToLower,
	"upper":     strings.ToUpper,
	"replace":   strings.ReplaceAll,
	"cap":       capital,
	"hasprefix": strings.HasPrefix,
	"after":     func(s, sep string) string { _, a, _ := strings.Cut(s, sep); return a },
	"visicon":   func(v string) string { return visIcons[v] },
	"before":    func(s, sep string) string { b, _, _ := strings.Cut(s, sep); return b },
	"join":      func(l []string, sep string) string { return strings.Join(l, sep) },
	"split":     func(s, sep string) []string { return strings.Split(s, sep) },
	"lines":     func(s string) []string { return strings.Split(strings.TrimSpace(s), "\n") },
	"has": func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	},
	"starts": strings.HasPrefix,
	"base":   path.Base,
	"dir":    path.Dir,
	"trim":   strings.TrimSpace,
	"int":    whole,
	"until": func(n any) []int {
		out := make([]int, whole(n))
		for i := range out {
			out[i] = i
		}
		return out
	},
	"or0": func(a, b any) any {
		if empty(a) {
			return b
		}
		return a
	},
	"html":  func(s string) template.HTML { return template.HTML(s) },
	"css":   func(s string) template.CSS { return template.CSS(s) },
	"ink":   Ink,
	"label": Label,
	"emoji": func(n string) string {
		return map[string]string{"+1": "👍", "-1": "👎", "laugh": "😄", "hooray": "🎉", "confused": "😕", "heart": "❤️", "rocket": "🚀", "eyes": "👀"}[n]
	},
	"langcolor": func(s string) template.CSS { return template.CSS(core.LanguageColor(s)) },
	"tone":      tone,
	"shade": func(s string) template.CSS {
		if c := optionColors[strings.ToUpper(s)]; c != "" {
			return template.CSS(c)
		}
		return "#7d8a83"
	},
	"partname": func(s string) string { return cmp.Or(partNames[s], capital(strings.ReplaceAll(s, "_", " "))) },
	"queueWhy": func(s string) string { t, _ := core.QueueWhy(s); return t },
	"queueOut": func(s string) bool { _, auto := core.QueueWhy(s); return auto },
	"humanize": func(s string) string { return capital(strings.ReplaceAll(strings.ReplaceAll(s, "_", " "), "-", " ")) },
	"host": func(s string) string {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return u.Host + strings.TrimSuffix(u.Path, "/")
		}
		return s
	},
	"safeurl": func(s string) string {
		if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "" && strings.HasPrefix(s, "/")) {
			return s
		}
		return "#"
	},
}

func empty(v any) bool {
	return v == nil || reflect.ValueOf(v).IsZero()
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// escPath escapes each step of a path.
func escPath(s string) string {
	l := strings.Split(s, "/")
	for i, x := range l {
		l[i] = url.PathEscape(x)
	}
	return strings.Join(l, "/")
}

func whole(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case int32:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		var n int64
		fmt.Sscan(x, &n)
		return n
	}
	return 0
}

func unix(v any) int64 {
	if t, ok := v.(time.Time); ok {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	return whole(v)
}

func dict(kv ...any) M {
	m := M{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func avatarURL(u *core.User) string {
	v := ""
	if u.Avatar != "" {
		v = "?v=" + url.QueryEscape(u.Avatar[max(0, len(u.Avatar)-6):])
	}
	return fmt.Sprintf("/avatars/u/%d%s", u.ID, v)
}

// When writes a time the way people say it. The script keeps it current.
func When(n int64) template.HTML {
	if n == 0 {
		return "never"
	}
	t := time.Unix(n, 0).UTC()
	return template.HTML(`<time datetime="` + t.Format(time.RFC3339) + `" title="` + t.Format("2 Jan 2006, 15:04 UTC") + `">` + Ago(time.Since(t)) + `</time>`)
}

// Ago says how long something is past, or ahead.
func Ago(d time.Duration) string {
	future := d < -time.Second
	if d < 0 {
		d = -d
	}
	s := ""
	switch m := int(d.Minutes()); {
	case d < 45*time.Second:
		return "just now"
	case m < 60:
		s = Plural(max(1, m), "minute", "minutes")
	case m < 60*24:
		s = Plural(m/60, "hour", "hours")
	case m < 60*24*2:
		if !future {
			return "yesterday"
		}
		return "tomorrow"
	case m < 60*24*30:
		s = Plural(m/60/24, "day", "days")
	case m < 60*24*365:
		s = Plural(m/60/24/30, "month", "months")
	default:
		s = Plural(m/60/24/365, "year", "years")
	}
	if future {
		return "in " + s
	}
	return s + " ago"
}

func dayOf(n int64) string { return time.Unix(n, 0).UTC().Format("Monday, 2 January 2006") }

func took(from, to any) string {
	d := time.Duration(max(0, unix(to)-unix(from))) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}

// Bytes writes a size.
func Bytes(v any) string {
	n := float64(whole(v))
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if n < 1000 {
			if u == "B" || n >= 100 {
				return fmt.Sprintf("%.0f %s", n, u)
			}
			return fmt.Sprintf("%.1f %s", n, u)
		}
		n /= 1024
	}
	return fmt.Sprintf("%.1f TB", n)
}

// Num shortens big numbers.
func Num(v any) string {
	n := whole(v)
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 100000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + "k"
	case n < 1000000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000000), ".0") + "M"
}

// Plural writes a number with its noun.
func Plural(n any, one, many string) string {
	if whole(n) == 1 {
		return "1 " + one
	}
	return Num(n) + " " + many
}

// Ink picks black or white for text on a colour.
func Ink(hex string) string {
	hex = strings.TrimPrefix(hex, "#")
	var r, g, b int
	if _, err := fmt.Sscanf(hex, "%02x%02x%02x", &r, &g, &b); err != nil {
		return "#111"
	}
	if (r*299+g*587+b*114)/1000 > 140 {
		return "#14201c"
	}
	return "#fff"
}

// Label draws a label.
func Label(l *core.Label, link ...string) template.HTML {
	c := html.EscapeString(strings.TrimPrefix(l.Color, "#"))
	s := `class="label" style="--c:#` + c + `" title="` + html.EscapeString(l.Desc) + `">` + string(markup.Title(l.Name))
	if len(link) > 0 {
		return template.HTML(`<a href="` + html.EscapeString(link[0]) + `" ` + s + "</a>")
	}
	return template.HTML(`<span ` + s + "</span>")
}

// tone is the colour of a result.
func tone(s string) string {
	switch strings.ToLower(s) {
	case "success", "completed", "approved", "active", "fixed", "published", "clean", "open":
		return "good"
	case "failure", "error", "timed_out", "startup_failure", "changes_requested", "conflict", "critical", "high":
		return "bad"
	case "pending", "queued", "in_progress", "waiting", "action_required", "requested", "expected", "medium", "moderate":
		return "wait"
	}
	return "dull"
}

// face draws an avatar for an account without a picture: a few tiles whose
// pattern comes from the name.
func face(name string) string {
	h := crc32.ChecksumIEEE([]byte(name))
	sum := sha256.Sum256([]byte(name))
	hue := int(h % 360)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 80 80"><rect width="80" height="80" fill="hsl(%d 38%% 88%%)"/>`, hue)
	dark, mid := fmt.Sprintf("hsl(%d 45%% 36%%)", hue), fmt.Sprintf("hsl(%d 50%% 58%%)", (hue+38)%360)
	for i := range 8 {
		x, y := i%4, i/4
		fill := dark
		if sum[i]&1 == 1 {
			fill = mid
		}
		// Each tile is a quarter disc, a leaf or empty, mirrored below.
		for _, m := range []int{0, 1} {
			px, py := x*20, y*20
			t := fmt.Sprintf("translate(%d %d)", px, py)
			if m == 1 {
				t = fmt.Sprintf("translate(%d %d) scale(1 -1)", px, 80-py)
			}
			switch sum[i+8] % 5 {
			case 0:
				fmt.Fprintf(&b, `<path transform="%s" fill="%s" d="M0 0h20A20 20 0 0 1 0 20z"/>`, t, fill)
			case 1:
				fmt.Fprintf(&b, `<path transform="%s" fill="%s" d="M20 0v20A20 20 0 0 1 0 0z"/>`, t, fill)
			case 2:
				fmt.Fprintf(&b, `<path transform="%s" fill="%s" d="M0 0A20 20 0 0 0 20 20A20 20 0 0 0 0 0z"/>`, t, fill)
			case 3:
				fmt.Fprintf(&b, `<circle transform="%s" fill="%s" cx="10" cy="10" r="7"/>`, t, fill)
			}
		}
	}
	return b.String() + "</svg>"
}

func (w *Web) userAvatar(p *Page) error {
	u := w.S.UserByID(p.Ctx, p.N("id"))
	if u == nil {
		return core.ErrNotFound
	}
	p.W.Header().Set("Cache-Control", "public, max-age=86400")
	if u.Avatar != "" {
		r, n, err := w.S.Blobs.Get(p.Ctx, u.Avatar)
		if err == nil {
			defer r.Close()
			b := make([]byte, 512)
			k, _ := io.ReadFull(r, b)
			ct := http.DetectContentType(b[:k])
			if !strings.HasPrefix(ct, "image/") {
				ct = "application/octet-stream"
			}
			return p.file(u.Login, ct, n, io.MultiReader(strings.NewReader(string(b[:k])), r), false)
		}
	}
	return p.file(u.Login+".svg", "image/svg+xml", -1, strings.NewReader(face(u.Lower)), false)
}

func (w *Web) nameAvatar(p *Page) error {
	b, _ := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(p.V("name"), ".svg"))
	p.W.Header().Set("Cache-Control", "public, max-age=604800")
	return p.file("avatar.svg", "image/svg+xml", -1, strings.NewReader(face(string(b))), false)
}

// logo is the mark of the instance, which the configuration can replace.
func (w *Web) logo(p *Page) error {
	p.W.Header().Set("Cache-Control", "public, max-age=3600")
	if f := w.S.Cfg.Instance.Logo; f != "" {
		if b, err := os.ReadFile(f); err == nil {
			ct := mime.TypeByExtension(path.Ext(f))
			return p.file(path.Base(f), ct, int64(len(b)), strings.NewReader(string(b)), false)
		}
	}
	return p.file("logo.svg", "image/svg+xml", -1, strings.NewReader(string(files()["mark.svg"].raw)), false)
}

func (w *Web) emojiImage(p *Page) error {
	s := emoji.Get(strings.TrimSuffix(p.V("name"), ".svg"))
	if s == "" {
		return core.ErrNotFound
	}
	p.W.Header().Set("Cache-Control", "public, max-age=604800")
	return p.file("emoji.svg", "image/svg+xml", -1, strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><text x="32" y="50" font-size="50" text-anchor="middle">`+html.EscapeString(s)+`</text></svg>`), false)
}

func escHTML(s string) template.HTML { return template.HTML(html.EscapeString(s)) }

// partNames are components whose key alone doesn't say it.
var partNames = map[string]string{"ssh": "Git over SSH", "lfs": "Git LFS", "pulls": "Pull requests", "social": "Stars, follows and the feed", "orgs": "Organizations", "apps": "OAuth and installable apps", "oidc_login": "Sign in with another provider (OIDC)", "graphql": "GraphQL API", "ci": "Workflows", "pages": "Pages", "dependencies": "Dependencies and their alerts", "advisories": "Security advisories", "import": "Imports"}
