package core

import (
	"context"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// IssueTemplate is a prepared text or form for a new issue.
type IssueTemplate struct {
	File      string
	Name      string
	About     string
	Title     string
	Body      string
	Labels    []string
	Assignees []string
	Type      string
	Projects  []string
	Fields    []FormField // only for forms
}

// Form reports whether the template asks questions.
func (t *IssueTemplate) Form() bool { return len(t.Fields) > 0 }

// FormField is an element of an issue form.
type FormField struct {
	Type  string `yaml:"type"` // markdown, input, textarea, dropdown, checkboxes, upload
	ID    string `yaml:"id"`
	Attrs struct {
		Label       string    `yaml:"label"`
		Description string    `yaml:"description"`
		Placeholder string    `yaml:"placeholder"`
		Value       string    `yaml:"value"`
		Render      string    `yaml:"render"`
		Multiple    bool      `yaml:"multiple"`
		Default     *int      `yaml:"default"`
		RawOptions  yaml.Node `yaml:"options"`
	} `yaml:"attributes"`
	Validations struct {
		Required bool `yaml:"required"`
	} `yaml:"validations"`
}

// FormOption is a choice of a dropdown or a check box.
type FormOption struct {
	Label    string `yaml:"label"`
	Required bool   `yaml:"required"`
}

// Options lists the choices.
func (f *FormField) Options() []FormOption {
	var out []FormOption
	if f.Attrs.RawOptions.Kind != yaml.SequenceNode {
		return nil
	}
	for _, n := range f.Attrs.RawOptions.Content {
		var o FormOption
		if n.Kind == yaml.ScalarNode {
			o.Label = n.Value
		} else if n.Decode(&o) != nil {
			continue
		}
		out = append(out, o)
	}
	return out
}

// Picked reports whether a choice is the one that a dropdown starts with.
func (f *FormField) Picked(n int) bool { return f.Attrs.Default != nil && *f.Attrs.Default == n }

// Key names the field in the submitted form.
func (f *FormField) Key(i int) string {
	if f.ID != "" {
		return f.ID
	}
	return fmt.Sprintf("field-%d", i)
}

// ContactLink sends people elsewhere instead of opening an issue.
type ContactLink struct {
	Name  string `yaml:"name"`
	URL   string `yaml:"url"`
	About string `yaml:"about"`
}

// words is a list in YAML that may also be written with commas.
type words []string

func (w *words) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		for _, s := range strings.Split(n.Value, ",") {
			if s = strings.TrimSpace(s); s != "" {
				*w = append(*w, s)
			}
		}
		return nil
	}
	return n.Decode((*[]string)(w))
}

type templateHead struct {
	Name      string      `yaml:"name"`
	About     string      `yaml:"about"`
	Desc      string      `yaml:"description"`
	Title     string      `yaml:"title"`
	Labels    words       `yaml:"labels"`
	Assignees words       `yaml:"assignees"`
	Projects  words       `yaml:"projects"`
	Type      string      `yaml:"type"`
	Body      []FormField `yaml:"body"`
}

// FrontMatter splits a file into the YAML between its --- lines and the rest.
func FrontMatter(s string) (head, body string) {
	s = strings.ReplaceAll(strings.TrimPrefix(s, "\ufeff"), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return "", s
	}
	i := strings.Index(s[4:], "\n---")
	if i < 0 {
		return "", s
	}
	rest := s[4+i+4:]
	if j := strings.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[j+1:]
	} else {
		rest = ""
	}
	return s[4 : 4+i], strings.TrimLeft(rest, "\n")
}

// IssueTemplates reads the templates of a repository. blank says whether an
// issue may also be started from nothing.
func (a *Service) IssueTemplates(ctx context.Context, r *Repo) (l []*IssueTemplate, links []ContactLink, blank bool) {
	blank = true
	g := a.Git(r)
	for _, e := range a.ConfigList(ctx, r, r.Branch, "ISSUE_TEMPLATE") {
		o, err := g.Blob(r.Branch, e.Path)
		if err != nil || o.Size > 200<<10 {
			continue
		}
		ext := strings.ToLower(path.Ext(e.Path))
		if n := strings.ToLower(path.Base(e.Path)); n == "config.yml" || n == "config.yaml" {
			var c struct {
				Blank *bool         `yaml:"blank_issues_enabled"`
				Links []ContactLink `yaml:"contact_links"`
			}
			if yaml.Unmarshal(o.Data, &c) == nil {
				links = c.Links
				blank = c.Blank == nil || *c.Blank
			}
			continue
		}
		var h templateHead
		t := &IssueTemplate{File: path.Base(e.Path)}
		switch ext {
		case ".yml", ".yaml":
			if yaml.Unmarshal(o.Data, &h) != nil || h.Name == "" || len(h.Body) == 0 {
				continue
			}
			t.Fields = h.Body
		case ".md":
			head, body := FrontMatter(string(o.Data))
			if head == "" || yaml.Unmarshal([]byte(head), &h) != nil || h.Name == "" {
				continue
			}
			t.Body = body
		default:
			continue
		}
		t.Name, t.About, t.Title, t.Labels, t.Assignees, t.Projects, t.Type = h.Name, h.About+h.Desc, h.Title, h.Labels, h.Assignees, h.Projects, h.Type
		l = append(l, t)
	}
	if len(l) == 0 {
		if p, b := a.Config(r, r.Branch, "ISSUE_TEMPLATE.md"); p != "" {
			l = append(l, &IssueTemplate{File: path.Base(p), Name: "", Body: string(b)})
		}
	}
	return l, links, blank
}

// PullTemplates reads the prepared texts for pull requests, by file name.
func (a *Service) PullTemplates(ctx context.Context, r *Repo) (names []string, text map[string]string) {
	text = map[string]string{}
	add := func(p string, b []byte) {
		if text[p] == "" {
			names = append(names, p)
			_, body := FrontMatter(string(b))
			text[p] = body
		}
	}
	for _, n := range []string{"pull_request_template.md", "PULL_REQUEST_TEMPLATE.md"} {
		if p, b := a.Config(r, r.Branch, n); p != "" {
			add(path.Base(p), b)
			break
		}
	}
	for _, e := range a.ConfigList(ctx, r, r.Branch, "PULL_REQUEST_TEMPLATE") {
		if strings.EqualFold(path.Ext(e.Path), ".md") {
			if o, err := a.Git(r).Blob(r.Branch, e.Path); err == nil {
				add(path.Base(e.Path), o.Data)
			}
		}
	}
	return names, text
}

// FillForm turns the answers of a form into the text of an issue.
func (t *IssueTemplate) FillForm(get func(key string) []string) (string, error) {
	var b strings.Builder
	for i, f := range t.Fields {
		if f.Type == "markdown" {
			continue
		}
		v := get(f.Key(i))
		title := f.Attrs.Label
		text := strings.TrimSpace(strings.ReplaceAll(strings.Join(v, ", "), "\r\n", "\n"))
		switch f.Type {
		case "checkboxes":
			text = ""
			for _, o := range f.Options() {
				on := false
				for _, x := range v {
					on = on || x == o.Label
				}
				if o.Required && !on {
					return "", Invalid("Issue", title, "missing_field", "Please tick %q.", o.Label)
				}
				text += fmt.Sprintf("- [%s] %s\n", map[bool]string{true: "x", false: " "}[on], o.Label)
			}
			text = strings.TrimSpace(text)
		default:
			if text == "" && f.Validations.Required {
				return "", Invalid("Issue", title, "missing_field", "Please fill in %q.", title)
			}
			if text != "" && f.Attrs.Render != "" {
				text = "```" + f.Attrs.Render + "\n" + text + "\n```"
			}
		}
		if text == "" {
			text = "_No response_"
		}
		fmt.Fprintf(&b, "### %s\n\n%s\n\n", title, text)
	}
	return strings.TrimSpace(b.String()), nil
}
