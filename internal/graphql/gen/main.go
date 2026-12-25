// Command gen cuts the public GraphQL schema down to what has a resolver here
// and writes schema.graphql. Run it as
//
//	go run ./internal/graphql/gen path/to/public/schema.graphql
//
// with the schema from the npm package @octokit/graphql-schema (MIT). It
// complains about every resolver whose field the public schema doesn't know,
// apart from the additions in extra.
package main

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/formatter"
	"github.com/vektah/gqlparser/v2/parser"

	"github.com/itzmetanjim/merganser/internal/graphql"
)

// extra are fields that only this server has.
const extra = `
extend type Repository {
  objectFormat: String!
}
`

func main() {
	src := "schema.docs.graphql"
	if len(os.Args) > 1 {
		src = os.Args[1]
	}
	out := "internal/graphql/schema.graphql"
	if len(os.Args) > 2 {
		out = os.Args[2]
	}
	b, err := os.ReadFile(src)
	check(err)
	doc, err := parser.ParseSchema(&ast.Source{Name: src, Input: string(b)})
	check(err)
	more, err := parser.ParseSchema(&ast.Source{Name: "extra", Input: extra})
	check(err)
	all := map[string]*ast.Definition{}
	for _, d := range doc.Definitions {
		all[d.Name] = d
	}
	for _, x := range more.Extensions {
		all[x.Name].Fields = append(all[x.Name].Fields, x.Fields...)
	}
	fields := graphql.Fields()
	keep := map[string]*ast.Definition{}
	bad := []string{}
	auto := func(n string) bool {
		return strings.HasSuffix(n, "Connection") || strings.HasSuffix(n, "Edge") || n == "PageInfo"
	}
	builtin := map[string]bool{"Int": true, "Float": true, "String": true, "Boolean": true, "ID": true}

	// 1. Objects with resolvers, cut to those fields.
	for t, fs := range fields {
		if strings.HasPrefix(t, "__") {
			continue
		}
		d := all[t]
		if d == nil {
			bad = append(bad, "type "+t)
			continue
		}
		n := *d
		n.Fields = nil
		for _, f := range d.Fields {
			if slices.Contains(fs, f.Name) || strings.HasSuffix(t, "Payload") && f.Name == "clientMutationId" {
				n.Fields = append(n.Fields, f)
			}
		}
		for _, f := range fs {
			if !strings.HasPrefix(f, "__") && d.Fields.ForName(f) == nil {
				bad = append(bad, t+"."+f)
			}
		}
		keep[t] = &n
	}

	// 2. What those fields need: connections, interfaces, unions, inputs.
	var need func(t, from string) bool
	var input func(t string)
	busy := map[string]bool{}
	input = func(t string) {
		if builtin[t] || keep[t] != nil {
			return
		}
		d := all[t]
		if d == nil {
			bad = append(bad, "input "+t)
			return
		}
		n := *d
		keep[t] = &n
		if d.Kind == ast.InputObject {
			if m, ok := strings.CutSuffix(t, "Input"); ok {
				if g, ok := graphql.Mutations[strings.ToLower(m[:1])+m[1:]]; ok {
					n.Fields = nil
					for _, f := range d.Fields {
						if slices.Contains(g.Inputs, f.Name) || f.Name == "clientMutationId" {
							n.Fields = append(n.Fields, f)
						} else if f.Type.NonNull && f.DefaultValue == nil {
							bad = append(bad, t+"."+f.Name+" is required")
						}
					}
					for _, f := range g.Inputs {
						if d.Fields.ForName(f) == nil {
							bad = append(bad, t+"."+f)
						}
					}
				}
			}
			for _, f := range n.Fields {
				input(f.Type.Name())
			}
		}
	}
	need = func(t, from string) bool {
		if builtin[t] {
			return true
		}
		if d := keep[t]; d != nil {
			return true
		}
		if busy[t] {
			return true
		}
		d := all[t]
		if d == nil {
			bad = append(bad, from+": no type "+t)
			return false
		}
		switch d.Kind {
		case ast.Scalar, ast.Enum:
			keep[t] = d
			return true
		case ast.Object:
			if !auto(t) {
				bad = append(bad, from+": "+t+" has no resolvers")
				return false
			}
			busy[t] = true
			n := *d
			n.Fields = nil
			for _, f := range d.Fields {
				if slices.Contains([]string{"nodes", "edges", "node", "cursor", "pageInfo", "totalCount", "startCursor", "endCursor", "hasNextPage", "hasPreviousPage"}, f.Name) || graphql.Beside(t, f.Name) {
					if need(f.Type.Name(), t+"."+f.Name) {
						n.Fields = append(n.Fields, f)
					}
				}
			}
			busy[t] = false
			keep[t] = &n
			return true
		case ast.Union:
			n := *d
			n.Types = slices.DeleteFunc(slices.Clone(d.Types), func(m string) bool { return keep[m] == nil && fields[m] == nil })
			if len(n.Types) == 0 {
				bad = append(bad, from+": nothing in "+t)
				return false
			}
			keep[t] = &n
			return true
		case ast.Interface:
			busy[t] = true
			n := *d
			var by []*ast.Definition
			for name := range fields {
				if x := all[name]; x != nil && slices.Contains(x.Interfaces, t) {
					by = append(by, keep[name])
				}
			}
			n.Fields = nil
			for _, f := range d.Fields {
				ok := len(by) > 0
				for _, x := range by {
					if x.Fields.ForName(f.Name) == nil {
						ok = false
					}
				}
				if ok {
					n.Fields = append(n.Fields, f)
				}
			}
			busy[t] = false
			if len(n.Fields) == 0 {
				bad = append(bad, from+": nothing in "+t)
				return false
			}
			keep[t] = &n
			return true
		}
		bad = append(bad, from+": "+t+" is an input")
		return false
	}
	done := map[string]bool{}
	for {
		var names []string
		for t := range keep {
			if !done[t] {
				names = append(names, t)
			}
		}
		if len(names) == 0 {
			break
		}
		sort.Strings(names)
		for _, t := range names {
			done[t] = true
			d := keep[t]
			if d.Kind != ast.Object && d.Kind != ast.Interface {
				continue
			}
			for _, i := range d.Interfaces {
				if len(graphql.Fields()[t]) > 0 && i != "Starrable" || i == "Starrable" {
					useful := false
					for name := range fields {
						if x := all[name]; x != nil && name != t && slices.Contains(x.Interfaces, i) {
							useful = true
						}
					}
					if useful && keep[i] == nil && len(shared(all, fields, keep, i)) > 0 {
						need(i, t)
					}
				}
			}
			var fs ast.FieldList
			for _, f := range d.Fields {
				if need(f.Type.Name(), t+"."+f.Name) {
					fs = append(fs, f)
					for _, a := range f.Arguments {
						input(a.Type.Name())
					}
				}
			}
			d.Fields = fs
		}
	}
	// 3. Drop interfaces that didn't make it.
	for _, d := range keep {
		d.Interfaces = slices.DeleteFunc(slices.Clone(d.Interfaces), func(i string) bool { return keep[i] == nil })
	}

	res := &ast.SchemaDocument{}
	var names []string
	for n := range keep {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		d := keep[n]
		d.Description, d.Directives = "", nil
		d.BeforeDescriptionComment, d.AfterDescriptionComment, d.EndOfDefinitionComment = nil, nil, nil
		for _, f := range d.Fields {
			f.Description = ""
			f.Directives = clean(f.Directives, d.Kind != ast.InputObject && d.Kind != ast.Interface && required(keep, d, f.Name))
			f.BeforeDescriptionComment, f.AfterDescriptionComment = nil, nil
			for _, a := range f.Arguments {
				a.Description, a.Directives = "", clean(a.Directives, false)
			}
		}
		for _, v := range d.EnumValues {
			v.Description, v.Directives = "", clean(v.Directives, false)
		}
		res.Definitions = append(res.Definitions, d)
	}
	var buf bytes.Buffer
	buf.WriteString("# Made by gen from the public schema. Do not edit.\n")
	formatter.NewFormatter(&buf, formatter.WithIndent("  ")).FormatSchemaDocument(res)
	if len(bad) > 0 {
		sort.Strings(bad)
		fmt.Fprintln(os.Stderr, strings.Join(slices.Compact(bad), "\n"))
	}
	if _, err := gqlparser.LoadSchema(&ast.Source{Name: out, Input: buf.String()}); err != nil {
		os.WriteFile("/tmp/bad.graphql", buf.Bytes(), 0o644)
		check(err)
	}
	check(os.WriteFile(out, buf.Bytes(), 0o644))
	fmt.Println(len(names), "types,", buf.Len(), "bytes")
}

// shared lists the fields of an interface that every kept type has.
func shared(all map[string]*ast.Definition, fields map[string][]string, keep map[string]*ast.Definition, i string) []string {
	var out []string
	for _, f := range all[i].Fields {
		ok := true
		for name := range fields {
			if x := all[name]; x != nil && slices.Contains(x.Interfaces, i) && keep[name].Fields.ForName(f.Name) == nil {
				ok = false
			}
		}
		if ok {
			out = append(out, f.Name)
		}
	}
	return out
}

// required reports whether an interface of the type wants the field.
func required(keep map[string]*ast.Definition, d *ast.Definition, f string) bool {
	for _, i := range d.Interfaces {
		if x := keep[i]; x != nil && x.Fields.ForName(f) != nil {
			return true
		}
	}
	return false
}

// clean keeps only the mark that something is deprecated, without the reason,
// which speaks of another product.
func clean(l ast.DirectiveList, drop bool) ast.DirectiveList {
	d := l.ForName("deprecated")
	if d == nil || drop {
		return nil
	}
	return ast.DirectiveList{{Name: "deprecated"}}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
