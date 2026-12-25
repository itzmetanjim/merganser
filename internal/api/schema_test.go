package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// openapi is a published description of the API, read from the file that
// FORGE_OPENAPI names. It is too big to keep in the repository.
type openapi struct {
	doc   M
	paths map[string]M
}

func loadOpenAPI(t testing.TB) *openapi {
	f := os.Getenv("FORGE_OPENAPI")
	if f == "" {
		return nil
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	o := &openapi{paths: map[string]M{}}
	if err := json.Unmarshal(b, &o.doc); err != nil {
		t.Fatal(err)
	}
	for p, v := range o.doc["paths"].(M) {
		o.paths[p] = v.(M)
	}
	return o
}

func (o *openapi) ref(s M) M {
	for {
		r, ok := s["$ref"].(string)
		if !ok {
			return s
		}
		var v any = o.doc
		for _, k := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
			v = v.(M)[k]
		}
		s = v.(M)
	}
}

// response gives the schema of a response, or nil when it has no JSON body.
// The second result is false when the operation has no such status.
func (o *openapi) response(op M, code int) (M, bool) {
	r, ok := op["responses"].(M)[fmt.Sprint(code)].(M)
	if !ok {
		return nil, false
	}
	r = o.ref(r)
	c, _ := r["content"].(M)
	j, _ := c["application/json"].(M)
	s, _ := j["schema"].(M)
	return s, true
}

// check lists where a value doesn't fit a schema.
func (o *openapi) check(s M, v any, at string, depth int) []string {
	if s == nil || depth > 40 {
		return nil
	}
	s = o.ref(s)
	if v == nil {
		if s["nullable"] == true || len(s) == 0 {
			return nil
		}
		for _, k := range []string{"anyOf", "oneOf"} {
			if l, ok := s[k].([]any); ok {
				for _, x := range l {
					if len(o.check(x.(M), v, at, depth+1)) == 0 {
						return nil
					}
				}
			}
		}
		if t, ok := s["type"]; ok && t != "null" {
			return []string{at + ": null"}
		}
		return nil
	}
	var bad []string
	if l, ok := s["allOf"].([]any); ok {
		for _, x := range l {
			bad = append(bad, o.check(x.(M), v, at, depth+1)...)
		}
	}
	for _, k := range []string{"anyOf", "oneOf"} {
		l, ok := s[k].([]any)
		if !ok {
			continue
		}
		var best []string
		for i, x := range l {
			e := o.check(x.(M), v, at, depth+1)
			if len(e) == 0 {
				best = nil
				break
			}
			if i == 0 || len(e) < len(best) {
				best = e
			}
		}
		bad = append(bad, best...)
	}
	if e, ok := s["enum"].([]any); ok {
		found := false
		for _, x := range e {
			found = found || fmt.Sprint(x) == fmt.Sprint(v)
		}
		if !found {
			bad = append(bad, fmt.Sprintf("%s: %v is not one of %v", at, v, e))
		}
	}
	switch s["type"] {
	case "string":
		if _, ok := v.(string); !ok {
			return append(bad, fmt.Sprintf("%s: %T instead of string", at, v))
		}
	case "integer", "number":
		if _, ok := v.(float64); !ok {
			return append(bad, fmt.Sprintf("%s: %T instead of number", at, v))
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return append(bad, fmt.Sprintf("%s: %T instead of boolean", at, v))
		}
	case "array":
		l, ok := v.([]any)
		if !ok {
			return append(bad, fmt.Sprintf("%s: %T instead of array", at, v))
		}
		it, _ := s["items"].(M)
		for i, x := range l {
			if i > 5 {
				break
			}
			bad = append(bad, o.check(it, x, at+"[]", depth+1)...)
		}
	case "object":
		if _, ok := v.(M); !ok {
			return append(bad, fmt.Sprintf("%s: %T instead of object", at, v))
		}
	}
	if m, ok := v.(M); ok {
		ps, _ := s["properties"].(M)
		if r, ok := s["required"].([]any); ok {
			for _, k := range r {
				if _, ok := m[k.(string)]; !ok {
					bad = append(bad, at+"."+k.(string)+": missing")
				}
			}
		}
		for k, x := range m {
			if p, ok := ps[k].(M); ok {
				bad = append(bad, o.check(p, x, at+"."+k, depth+1)...)
			} else if p, ok := s["additionalProperties"].(M); ok && ps == nil {
				bad = append(bad, o.check(p, x, at+"."+k, depth+1)...)
			}
		}
	}
	return bad
}
