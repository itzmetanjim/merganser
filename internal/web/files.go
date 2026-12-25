package web

import (
	"encoding/csv"
	"encoding/json"
	"html/template"
	"path"
	"strings"

	"github.com/itzmetanjim/merganser/internal/markup"
)

// readTable reads a table of values, or gives nil when it isn't one.
func readTable(name, text string) [][]string {
	r := csv.NewReader(strings.NewReader(text))
	if strings.EqualFold(path.Ext(name), ".tsv") {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	l, err := r.ReadAll()
	if err != nil || len(l) == 0 || len(l) > 5000 {
		return nil
	}
	return l
}

// notebook renders a Jupyter notebook without running anything.
func (p *Page) notebook(text string) template.HTML {
	var n struct {
		Cells []struct {
			Type    string `json:"cell_type"`
			Source  any    `json:"source"`
			Count   any    `json:"execution_count"`
			Outputs []struct {
				Type  string         `json:"output_type"`
				Text  any            `json:"text"`
				Data  map[string]any `json:"data"`
				Trace []string       `json:"traceback"`
			} `json:"outputs"`
		} `json:"cells"`
		Meta struct {
			Lang struct {
				Name string `json:"name"`
			} `json:"language_info"`
		} `json:"metadata"`
	}
	if json.Unmarshal([]byte(text), &n) != nil || len(n.Cells) == 0 {
		return ""
	}
	str := func(v any) string {
		switch x := v.(type) {
		case string:
			return x
		case []any:
			var b strings.Builder
			for _, s := range x {
				if t, ok := s.(string); ok {
					b.WriteString(t)
				}
			}
			return b.String()
		}
		return ""
	}
	lang := n.Meta.Lang.Name
	if lang == "" {
		lang = "python"
	}
	var b strings.Builder
	for _, c := range n.Cells {
		switch c.Type {
		case "markdown":
			b.WriteString(string(p.Mark.Markdown(p.Ctx, str(c.Source), markup.Options{Repo: p.Repo})))
		case "code":
			b.WriteString(`<div class="hl"><pre><code>`)
			for _, l := range markup.Highlight("", lang, str(c.Source)) {
				b.WriteString(string(l) + "\n")
			}
			b.WriteString("</code></pre></div>")
			for _, o := range c.Outputs {
				out := str(o.Text)
				if len(o.Trace) > 0 {
					out = plainANSI(strings.Join(o.Trace, "\n"))
				}
				if s := str(o.Data["image/png"]); s != "" {
					b.WriteString(`<p><img alt="Output" src="data:image/png;base64,` + template.HTMLEscapeString(strings.Join(strings.Fields(s), "")) + `"></p>`)
					continue
				}
				if s := str(o.Data["text/html"]); s != "" {
					b.WriteString(string(p.Mark.Markdown(p.Ctx, s, markup.Options{})))
					continue
				}
				if out == "" {
					out = str(o.Data["text/plain"])
				}
				if out != "" {
					b.WriteString("<pre>" + template.HTMLEscapeString(out) + "</pre>")
				}
			}
		}
	}
	return template.HTML(b.String())
}

// plainANSI drops the colours of a terminal.
func plainANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < '@' || s[j] > '~') {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
