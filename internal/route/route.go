// Package route finds the handler of a path. Literal steps win over
// parameters, and {name*} takes one or more steps.
package route

import (
	"net/http"
	"strings"
)

// Table maps methods and paths to handlers of type H.
type Table[H any] struct{ root trie[H] }

// Route is one entry.
type Route[H any] struct {
	Method, Pattern string
	Names           []string
	H               H
}

type trie[H any] struct {
	next  map[string]*trie[H]
	param *trie[H] // {name}
	rest  *trie[H] // {name*}
	ends  map[string]*Route[H]
}

func split(p string) []string { return strings.Split(strings.TrimPrefix(p, "/"), "/") }

// Add registers a handler.
func (t *Table[H]) Add(method, pattern string, h H) {
	t.root.add(split(pattern), &Route[H]{Method: method, Pattern: pattern, H: h})
}

func (n *trie[H]) add(segs []string, r *Route[H]) {
	if len(segs) == 0 {
		if n.ends == nil {
			n.ends = map[string]*Route[H]{}
		}
		if n.ends[r.Method] != nil {
			panic("two handlers for " + r.Method + " " + r.Pattern)
		}
		n.ends[r.Method] = r
		return
	}
	s := segs[0]
	switch {
	case strings.HasPrefix(s, "{") && strings.HasSuffix(s, "*}"):
		if n.rest == nil {
			n.rest = &trie[H]{}
		}
		r.Names = append(r.Names, s[1:len(s)-2])
		n.rest.add(segs[1:], r)
	case strings.HasPrefix(s, "{"):
		if n.param == nil {
			n.param = &trie[H]{}
		}
		r.Names = append(r.Names, s[1:len(s)-1])
		n.param.add(segs[1:], r)
	default:
		if n.next == nil {
			n.next = map[string]*trie[H]{}
		}
		if n.next[s] == nil {
			n.next[s] = &trie[H]{}
		}
		n.next[s].add(segs[1:], r)
	}
}

// Find looks a path up, given in steps that are already unescaped.
func (t *Table[H]) Find(method string, segs []string) (*Route[H], []string) {
	return t.root.find(method, segs, nil)
}

func (n *trie[H]) find(method string, segs, vals []string) (*Route[H], []string) {
	if len(segs) == 0 {
		r := n.ends[method]
		if r == nil && method == http.MethodHead {
			r = n.ends[http.MethodGet]
		}
		return r, vals
	}
	if x := n.next[segs[0]]; x != nil {
		if r, v := x.find(method, segs[1:], vals); r != nil {
			return r, v
		}
	}
	if n.param != nil && segs[0] != "" {
		if r, v := n.param.find(method, segs[1:], append(vals[:len(vals):len(vals)], segs[0])); r != nil {
			return r, v
		}
	}
	if n.rest != nil {
		// What can follow a name wins over the name alone, and after that the
		// longest name does.
		for n1 := len(segs); n1 > 0; n1-- {
			i := n1 - 1
			if i == 0 {
				i = len(segs)
			}
			if r, v := n.rest.find(method, segs[i:], append(vals[:len(vals):len(vals)], strings.Join(segs[:i], "/"))); r != nil {
				return r, v
			}
		}
	}
	return nil, nil
}

// All lists what is served, as "GET /path".
func (t *Table[H]) All() []string {
	var out []string
	var walk func(*trie[H])
	walk = func(n *trie[H]) {
		if n == nil {
			return
		}
		for m, r := range n.ends {
			out = append(out, m+" "+r.Pattern)
		}
		for _, x := range n.next {
			walk(x)
		}
		walk(n.param)
		walk(n.rest)
	}
	walk(&t.root)
	return out
}
