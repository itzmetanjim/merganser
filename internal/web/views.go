package web

import (
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"strings"
	"sync"
	"text/template/parse"
)

// A view is one template with all that it uses. It is put together when it is
// first shown, and holds nothing else, since a copy of every shared piece for
// every page would take more memory than all the rest of the server.
var views struct {
	sync.Mutex
	m map[string]func() (*template.Template, error)
}

// view finds a template of a page. An empty page stands for the shared ones.
func view(page, name string) (*template.Template, error) {
	k := page + "\x00" + name
	views.Lock()
	f := views.m[k]
	if f == nil {
		if views.m == nil {
			views.m = map[string]func() (*template.Template, error){}
		}
		f = sync.OnceValues(func() (*template.Template, error) { return build(page, name) })
		if _, err := fs.Stat(templates, "templates/"+page+".html"); page == "" || err == nil {
			views.m[k] = f
		}
	}
	views.Unlock()
	return f()
}

// shared are the templates in the files whose names begin with a line.
var shared = sync.OnceValues(func() (*template.Template, error) {
	t := template.New("").Funcs(funcs)
	return t, fs.WalkDir(templates, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(path.Base(p), "_") {
			return err
		}
		b, err := templates.ReadFile(p)
		if err == nil {
			_, err = t.New(p).Parse(string(b))
		}
		return err
	})
})

func build(page, name string) (*template.Template, error) {
	all, err := shared()
	if err != nil {
		return nil, err
	}
	own := template.New("").Funcs(funcs)
	if page != "" {
		b, err := templates.ReadFile("templates/" + page + ".html")
		if err != nil {
			return nil, fmt.Errorf("no template %s", page)
		}
		if _, err := own.Parse(string(b)); err != nil {
			return nil, fmt.Errorf("template %s: %w", page, err)
		}
	}
	out := template.New("").Funcs(funcs)
	seen := map[string]bool{}
	var add func(name string) error
	add = func(name string) error {
		if seen[name] {
			return nil
		}
		seen[name] = true
		var tree *parse.Tree
		if t := own.Lookup(name); t != nil && t.Tree != nil {
			tree = t.Tree
		} else if t := all.Lookup(name); t != nil && t.Tree != nil {
			tree = t.Tree.Copy() // a template changes when it is first used
		} else {
			return fmt.Errorf("template %s: there is no %q", page, name)
		}
		if _, err := out.AddParseTree(name, tree); err != nil {
			return err
		}
		for _, n := range uses(tree.Root, nil) {
			if err := add(n); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add(name); err != nil {
		return nil, err
	}
	return out.Lookup(name), nil
}

// uses lists the templates that a piece of one calls.
func uses(n parse.Node, out []string) []string {
	branch := func(b *parse.BranchNode) {
		out = uses(b.List, out)
		if b.ElseList != nil {
			out = uses(b.ElseList, out)
		}
	}
	switch n := n.(type) {
	case *parse.ListNode:
		for _, x := range n.Nodes {
			out = uses(x, out)
		}
	case *parse.IfNode:
		branch(&n.BranchNode)
	case *parse.RangeNode:
		branch(&n.BranchNode)
	case *parse.WithNode:
		branch(&n.BranchNode)
	case *parse.TemplateNode:
		out = append(out, n.Name)
	}
	return out
}
