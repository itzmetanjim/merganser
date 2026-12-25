package graphql

import (
	"encoding/base64"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
)

func base64Text(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func unbase64(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, _ = base64.RawURLEncoding.DecodeString(s)
	}
	return string(b)
}

func typeRef(t *ast.Type) any {
	switch {
	case t == nil:
		return nil
	case t.NonNull:
		u := *t
		u.NonNull = false
		return F{"kind": "NON_NULL", "ofType": func() any { return typeRef(&u) }}
	case t.Elem != nil:
		return F{"kind": "LIST", "ofType": func() any { return typeRef(t.Elem) }}
	}
	return typeInfo(schema().Types[t.NamedType])
}

func reason(l ast.DirectiveList) (bool, any) {
	d := l.ForName("deprecated")
	if d == nil {
		return false, nil
	}
	if r := d.Arguments.ForName("reason"); r != nil {
		return true, r.Value.Raw
	}
	return true, "No longer supported"
}

func inputs(l ast.ArgumentDefinitionList) []any {
	out := []any{}
	for _, x := range l {
		out = append(out, inputValue(x.Name, x.Description, x.Type, x.DefaultValue, x.Directives))
	}
	return out
}

func inputValue(name, desc string, t *ast.Type, def *ast.Value, l ast.DirectiveList) F {
	old, why := reason(l)
	f := F{"name": name, "description": desc, "type": func() any { return typeRef(t) }, "isDeprecated": old, "deprecationReason": why}
	if def != nil {
		f["defaultValue"] = def.String()
	}
	return f
}

// old filters deprecated members unless they were asked for.
func old(l []any, a A) []any {
	if a.bool("includeDeprecated") {
		return l
	}
	out := []any{}
	for _, x := range l {
		if x.(F)["isDeprecated"] != true {
			out = append(out, x)
		}
	}
	return out
}

func typeInfo(d *ast.Definition) any {
	if d == nil {
		return nil
	}
	f := F{"kind": string(d.Kind), "name": d.Name, "description": d.Description}
	switch d.Kind {
	case ast.Object, ast.Interface:
		f["fields"] = func() any {
			out := []any{}
			for _, x := range d.Fields {
				if strings.HasPrefix(x.Name, "__") {
					continue
				}
				gone, why := reason(x.Directives)
				out = append(out, F{"name": x.Name, "description": x.Description, "args": inputs(x.Arguments), "type": func() any { return typeRef(x.Type) }, "isDeprecated": gone, "deprecationReason": why})
			}
			return out
		}
		f["interfaces"] = func() any {
			out := []any{}
			for _, n := range d.Interfaces {
				out = append(out, typeInfo(schema().Types[n]))
			}
			return out
		}
	case ast.InputObject:
		f["inputFields"] = func() any {
			out := []any{}
			for _, x := range d.Fields {
				out = append(out, inputValue(x.Name, x.Description, x.Type, x.DefaultValue, x.Directives))
			}
			return out
		}
	case ast.Enum:
		f["enumValues"] = func() any {
			out := []any{}
			for _, x := range d.EnumValues {
				gone, why := reason(x.Directives)
				out = append(out, F{"name": x.Name, "description": x.Description, "isDeprecated": gone, "deprecationReason": why})
			}
			return out
		}
	}
	if d.Kind == ast.Interface || d.Kind == ast.Union {
		f["possibleTypes"] = func() any {
			out := []any{}
			for _, x := range schema().PossibleTypes[d.Name] {
				out = append(out, typeInfo(x))
			}
			return out
		}
	}
	return f
}

func init() {
	def[any]("Query", map[string]any{
		"__schema": func(e *E) any {
			s := schema()
			return F{
				"queryType": typeInfo(s.Query), "mutationType": typeInfo(s.Mutation), "subscriptionType": nil,
				"types": func() any {
					names := []string{}
					for n := range s.Types {
						names = append(names, n)
					}
					sort.Strings(names)
					out := []any{}
					for _, n := range names {
						out = append(out, typeInfo(s.Types[n]))
					}
					return out
				},
				"directives": func() any {
					names := []string{}
					for n := range s.Directives {
						names = append(names, n)
					}
					sort.Strings(names)
					out := []any{}
					for _, n := range names {
						d := s.Directives[n]
						if n == "goModel" || n == "goField" || n == "goTag" || n == "goEnum" {
							continue
						}
						at := []string{}
						for _, l := range d.Locations {
							at = append(at, string(l))
						}
						out = append(out, F{"name": d.Name, "description": d.Description, "locations": at, "args": inputs(d.Arguments), "isRepeatable": d.IsRepeatable})
					}
					return out
				},
			}
		},
		"__type": func(e *E, _ any, a A) any { return typeInfo(schema().Types[a.str("name")]) },
	})
	get := func(k string) any {
		return func(e *E, o any, a A) any {
			v := call(o.(F)[k])
			if l, ok := v.([]any); ok && (k == "fields" || k == "enumValues" || k == "args" || k == "inputFields") {
				return old(l, a)
			}
			return v
		}
	}
	for t, l := range map[string]string{
		"__Schema": "description types queryType mutationType subscriptionType directives", "__Type": "kind name description fields interfaces possibleTypes enumValues inputFields ofType specifiedByURL isOneOf",
		"__Field": "name description args type isDeprecated deprecationReason", "__InputValue": "name description type defaultValue isDeprecated deprecationReason",
		"__EnumValue": "name description isDeprecated deprecationReason", "__Directive": "name description locations args isRepeatable",
	} {
		m := map[string]any{}
		for _, f := range strings.Fields(l) {
			m[f] = get(f)
		}
		def[any](t, m)
	}
}
