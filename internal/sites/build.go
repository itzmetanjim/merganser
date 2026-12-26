package sites

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"html/template"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	ghtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"gopkg.in/yaml.v3"

	"github.com/itzmetanjim/merganser/internal/core"
)

// fromBranch makes a site from the files of a branch. HTML and everything else
// is taken as it is. Markdown becomes pages, unless there is a file .nojekyll,
// which says that the files are finished.
func (x *Sites) fromBranch(ctx context.Context, r *core.Repo, s *Site, commit string) (string, error) {
	g := x.S.Git(r)
	dir := strings.Trim(s.Path, "/")
	l, err := g.Tree(ctx, commit, dir, true)
	if err != nil {
		return "", core.Bad(422, "There is nothing at %s on the branch %s.", s.Path, s.Branch)
	}
	in := func(p string) string {
		if dir == "" {
			return p
		}
		return strings.TrimPrefix(p, dir+"/")
	}
	have := map[string]string{} // path in the site to object
	for _, e := range l {
		if e.Type == "blob" && e.Mode != "120000" {
			have[in(e.Path)] = e.ID
		}
	}
	if len(have) == 0 {
		return "", core.Bad(422, "There is nothing at %s on the branch %s.", s.Path, s.Branch)
	}
	_, plain := have[".nojekyll"]
	conf := M{}
	if id := have["_config.yml"]; id != "" && !plain {
		if o, err := g.Read(id); err == nil {
			if err := yaml.Unmarshal(o.Data, &conf); err != nil {
				return "", core.Bad(422, "_config.yml can't be read: %v", err)
			}
		}
	}
	if conf["title"] == nil {
		conf["title"] = r.Name
	}
	home := "/"
	if s.Domain == "" && !x.isHome(r) {
		home = "/" + r.Name + "/"
		if x.S.Cfg.Pages.Domain == "" {
			home = "/" + r.Owner.Login + home
		}
	} else if s.Domain == "" && x.S.Cfg.Pages.Domain == "" {
		home = "/" + r.Owner.Login + "/"
	}
	return x.keep(ctx, func(b *box) error {
		if id := have["CNAME"]; id != "" && s.Domain == "" {
			// A repository that moves here brings its domain along.
			if o, err := g.Read(id); err == nil {
				if d, err := x.checkDomain(ctx, r.ID, string(o.Data)); err == nil && d != "" {
					s.Domain, home = d, "/"
					x.S.DB.Exec(ctx, "UPDATE sites SET domain=? WHERE id=?", d, s.ID)
				}
			}
		}
		for p, id := range have {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ext := strings.ToLower(path.Ext(p))
			if !plain && skipped(p, conf) {
				continue
			}
			page := !plain && (ext == ".md" || ext == ".markdown" || ext == ".html" || ext == ".htm" || ext == ".xml" || ext == ".css")
			if !page {
				pr, pw := io.Pipe()
				go func() { pw.CloseWithError(g.Stream(ctx, id, pw)) }()
				err := b.add(p, pr)
				pr.Close()
				if err != nil {
					return err
				}
				continue
			}
			o, err := g.Read(id)
			if err != nil {
				return err
			}
			front, body, ok := split(o.Data)
			if ext != ".md" && ext != ".markdown" {
				if ok {
					body = []byte(fill(string(body), conf, front, home))
				}
				if err := b.add(p, bytes.NewReader(body)); err != nil {
					return err
				}
				continue
			}
			out := strings.TrimSuffix(p, path.Ext(p)) + ".html"
			if n := strings.ToLower(path.Base(out)); n == "readme.html" {
				d := path.Dir(p)
				if have[path.Join(d, "index.html")] == "" && have[path.Join(d, "index.md")] == "" {
					out = path.Join(d, "index.html")
				}
			}
			t, err := render(fill(string(body), conf, front, home), conf, front, home)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			if err := b.add(out, strings.NewReader(t)); err != nil {
				return err
			}
		}
		return nil
	})
}

// skipped are files that a site doesn't show.
func skipped(p string, conf M) bool {
	keep, _ := conf["include"].([]any)
	for _, s := range strings.Split(p, "/") {
		if s != "" && (s[0] == '_' || s[0] == '.' || strings.HasSuffix(s, "~")) && s != ".well-known" {
			for _, k := range keep {
				if fmt.Sprint(k) == s {
					return false
				}
			}
			return true
		}
	}
	no, _ := conf["exclude"].([]any)
	for _, k := range no {
		if n := strings.Trim(fmt.Sprint(k), "/"); p == n || strings.HasPrefix(p, n+"/") {
			return true
		}
	}
	return p == "Gemfile" || p == "Gemfile.lock" || strings.HasPrefix(p, "node_modules/") || strings.HasPrefix(p, "vendor/")
}

// split takes the settings off the top of a page.
func split(b []byte) (M, []byte, bool) {
	s := bytes.TrimPrefix(b, []byte("\ufeff"))
	if !bytes.HasPrefix(s, []byte("---\n")) && !bytes.HasPrefix(s, []byte("---\r\n")) {
		return M{}, b, false
	}
	_, rest, _ := bytes.Cut(s, []byte("\n"))
	m := reEnd.FindIndex(rest)
	if m == nil {
		return M{}, b, false
	}
	f := M{}
	if yaml.Unmarshal(rest[:m[0]], &f) != nil {
		return M{}, b, false
	}
	return f, rest[m[1]:], true
}

var (
	reEnd = regexp.MustCompile(`(?m)^---[ \t]*\r?(\n|$)`)
	reVar = regexp.MustCompile(`\{\{-?\s*(site|page)\.([\w.-]+)\s*(?:\|\s*(?:relative_url|escape|default:[^}]*))?\s*-?\}\}`)
	reURL = regexp.MustCompile(`\{\{-?\s*["']([^"']*)["']\s*\|\s*(?:relative_url|absolute_url)\s*-?\}\}`)
)

// fill puts in the few values that pages ask for most. Whoever needs more of a
// site generator runs one in a workflow.
func fill(s string, conf, front M, home string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	s = reURL.ReplaceAllStringFunc(s, func(t string) string {
		return strings.TrimSuffix(home, "/") + "/" + strings.TrimPrefix(reURL.FindStringSubmatch(t)[1], "/")
	})
	return reVar.ReplaceAllStringFunc(s, func(t string) string {
		m := reVar.FindStringSubmatch(t)
		from := conf
		if m[1] == "page" {
			from = front
		} else if m[2] == "baseurl" {
			return strings.TrimSuffix(home, "/")
		}
		var v any = from
		for _, k := range strings.Split(m[2], ".") {
			x, _ := v.(M)
			v = x[k]
		}
		if v == nil {
			return ""
		}
		return html.EscapeString(fmt.Sprint(v))
	})
}

// links lets links between Markdown files lead to the pages made from them.
type links struct{}

func (links) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	ast.Walk(doc, func(n ast.Node, in bool) (ast.WalkStatus, error) {
		l, ok := n.(*ast.Link)
		if !in || !ok {
			return ast.WalkContinue, nil
		}
		d, hash, _ := strings.Cut(string(l.Destination), "#")
		if strings.Contains(d, "://") || strings.HasPrefix(d, "//") {
			return ast.WalkContinue, nil
		}
		for _, e := range []string{".md", ".markdown"} {
			t, ok := strings.CutSuffix(d, e)
			if !ok {
				continue
			}
			if strings.EqualFold(path.Base(t), "readme") {
				if t = t[:len(t)-6]; t == "" {
					t = "./"
				}
			} else {
				t += ".html"
			}
			if hash != "" {
				t += "#" + hash
			}
			l.Destination = []byte(t)
			break
		}
		return ast.WalkContinue, nil
	})
}

var md = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote, extension.DefinitionList),
	goldmark.WithParserOptions(parser.WithAutoHeadingID(), parser.WithAttribute(), parser.WithASTTransformers(util.Prioritized(links{}, 100))),
	goldmark.WithRendererOptions(ghtml.WithUnsafe()))

var reHead = regexp.MustCompile(`(?s)<h1[^>]*>(.*?)</h1>`)
var reTag = regexp.MustCompile(`<[^>]*>`)

func render(src string, conf, front M, home string) (string, error) {
	var b bytes.Buffer
	if err := md.Convert([]byte(src), &b); err != nil {
		return "", err
	}
	if l, ok := front["layout"]; ok && (l == nil || l == "none" || l == "null") {
		return b.String(), nil
	}
	title, _ := front["title"].(string)
	head := title
	if m := reHead.FindStringSubmatch(b.String()); m != nil {
		head = ""
		if title == "" {
			title = html.UnescapeString(reTag.ReplaceAllString(m[1], ""))
		}
	}
	str := func(m M, k string) string { s, _ := m[k].(string); return s }
	site := fmt.Sprint(conf["title"])
	if title == "" {
		title = site
	}
	lang := str(conf, "lang")
	if lang == "" {
		lang = "en"
	}
	about := str(front, "description")
	if about == "" {
		about = str(conf, "description")
	}
	var out bytes.Buffer
	err := layout.Execute(&out, M{"Lang": lang, "Title": title, "Site": site, "About": about, "Head": head, "Home": home, "Body": template.HTML(b.String())})
	return out.String(), err
}

var layout = template.Must(template.New("").Parse(`<!doctype html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}{{if ne .Title .Site}} · {{.Site}}{{end}}</title>
{{with .About}}<meta name="description" content="{{.}}">
{{end}}<style>
:root{color-scheme:light dark;--ink:light-dark(#1b2421,#e4ebe6);--soft:light-dark(#5b6963,#97a69e);--line:light-dark(#d8ddd5,#2f3b36);--bg:light-dark(#fbfbf8,#121917);--box:light-dark(#eff1ec,#1c2522);--link:light-dark(#0b6e5f,#5cc7b2)}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:17px/1.65 ui-serif,Charter,"Iowan Old Style",Georgia,serif}
header,main{max-width:44rem;margin:0 auto;padding:0 1.25rem}header{padding-block:1.6rem;font:600 .95rem ui-sans-serif,system-ui,sans-serif}header a{color:var(--soft);text-decoration:none}main{padding-bottom:4rem}
h1,h2,h3,h4{font-family:ui-sans-serif,system-ui,sans-serif;line-height:1.25;letter-spacing:-.012em;margin:2.1em 0 .6em;text-wrap:balance}h1{font-size:2.1rem;margin-top:.4em}h2{font-size:1.45rem}h3{font-size:1.15rem}
a{color:var(--link);text-underline-offset:.16em}img,video{max-width:100%;height:auto}hr{border:0;border-top:1px solid var(--line);margin:2.5em 0}
code,pre{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:.88em}code{background:var(--box);padding:.12em .35em;border-radius:4px}pre{background:var(--box);padding:1em 1.15em;border-radius:8px;overflow-x:auto;line-height:1.5}pre code{background:none;padding:0}
blockquote{margin:1.4em 0;padding:.1em 1.2em;border-left:3px solid var(--line);color:var(--soft)}table{border-collapse:collapse;display:block;overflow-x:auto}th,td{border-bottom:1px solid var(--line);padding:.45em .9em .45em 0;text-align:left}
</style>
</head>
<body>
<header><a href="{{.Home}}">{{.Site}}</a></header>
<main>
{{with .Head}}<h1>{{.}}</h1>
{{end}}{{.Body}}
</main>
</body>
</html>
`))
