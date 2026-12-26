package web

import (
	"io/fs"
	"path"
	"strings"
	"testing"
)

// TestViews puts every template of every page together, since the server does
// so only when somebody looks.
func TestViews(t *testing.T) {
	n := 0
	fs.WalkDir(templates, "templates", func(p string, d fs.DirEntry, err error) error {
		if d.IsDir() || strings.HasPrefix(path.Base(p), "_") {
			return err
		}
		page := strings.TrimSuffix(strings.TrimPrefix(p, "templates/"), ".html")
		b, _ := templates.ReadFile(p)
		names := []string{}
		if strings.Contains(string(b), `{{define "main"}}`) {
			names = append(names, "layout")
		}
		for _, x := range strings.Split(string(b), `{{define "`)[1:] {
			x, _, _ = strings.Cut(x, `"`)
			names = append(names, x)
		}
		for _, x := range names {
			if _, err := view(page, x); err != nil {
				t.Error(err)
			}
			n++
		}
		return nil
	})
	if n < 200 {
		t.Errorf("only %d templates", n)
	}
	if _, err := view("nothing/here", "layout"); err == nil {
		t.Error("a page that isn't there has a view")
	}
}
