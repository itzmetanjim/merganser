// Package api serves the REST API under /api/v3. Paths, parameters and
// answers follow the API that existing clients are written for.
package api

import (
	"net/http"
	"strings"
)

// Handler answers one operation.
type Handler func(c *Ctx) error

// trie is a step of a path. Literal steps win over parameters.
type trie struct {
	next  map[string]*trie
	param *trie  // {name}
	name  string // of the parameter
	rest  *trie  // {name*}, one or more segments
	ends  map[string]*route
}

type route struct {
	method, pattern string
	names           []string
	h               Handler
}

func (n *trie) add(segs []string, r *route) {
	if len(segs) == 0 {
		if n.ends == nil {
			n.ends = map[string]*route{}
		}
		if n.ends[r.method] != nil {
			panic("two handlers for " + r.method + " " + r.pattern)
		}
		n.ends[r.method] = r
		return
	}
	s := segs[0]
	switch {
	case strings.HasPrefix(s, "{") && strings.HasSuffix(s, "*}"):
		if n.rest == nil {
			n.rest = &trie{}
		}
		r.names = append(r.names, s[1:len(s)-2])
		n.rest.add(segs[1:], r)
	case strings.HasPrefix(s, "{"):
		if n.param == nil {
			n.param = &trie{}
		}
		r.names = append(r.names, s[1:len(s)-1])
		n.param.add(segs[1:], r)
	default:
		if n.next == nil {
			n.next = map[string]*trie{}
		}
		if n.next[s] == nil {
			n.next[s] = &trie{}
		}
		n.next[s].add(segs[1:], r)
	}
}

func (n *trie) find(method string, segs, vals []string) (*route, []string) {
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

// Routes lists what is served, as "GET /path".
func (a *API) Routes() []string {
	var out []string
	var walk func(*trie)
	walk = func(n *trie) {
		if n == nil {
			return
		}
		for m, r := range n.ends {
			out = append(out, m+" "+r.pattern)
		}
		for _, x := range n.next {
			walk(x)
		}
		walk(n.param)
		walk(n.rest)
	}
	walk(&a.root)
	return out
}

func (a *API) handle(method, pattern string, h Handler) {
	a.root.add(strings.Split(strings.TrimPrefix(pattern, "/"), "/"), &route{method: method, pattern: pattern, h: h})
}
