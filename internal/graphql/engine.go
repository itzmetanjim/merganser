// Package graphql is the GraphQL API. The types and fields follow the public
// schema that existing clients are written against, cut down to what has an
// implementation here, so introspection never promises more than there is.
package graphql

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

//go:generate go run ./gen

//go:embed schema.graphql
var source string

var schema = sync.OnceValue(func() *ast.Schema {
	s, err := gqlparser.LoadSchema(&ast.Source{Name: "schema.graphql", Input: source})
	if err != nil {
		panic(err)
	}
	return s
})

// Source is the schema as text.
func Source() string { return source }

const (
	maxNodes  = 100000 // records that one query may load
	maxValues = 1500000
	timeout   = 20 * time.Second
)

// E is one running request.
type E struct {
	S   *core.Service
	API *api.API
	R   api.Render
	ctx context.Context

	vars   map[string]any
	errs   []*Error
	nodes  int
	values int

	users  map[int64]*core.User
	repos  map[int64]*core.Repo
	issues map[int64]*core.Issue
	pulls  map[int64]*core.Pull
	memo   map[string]any
}

// Error is an entry of the errors list.
type Error struct {
	Type       string         `json:"type,omitempty"`
	Path       []any          `json:"path,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
	Locations  []Location     `json:"locations,omitempty"`
	Message    string         `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Location is a place in the query.
type Location struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

func fail(kind, format string, args ...any) *Error {
	return &Error{Type: kind, Message: fmt.Sprintf(format, args...)}
}

// Request is what a client sends.
type Request struct {
	Query     string         `json:"query"`
	Operation string         `json:"operationName"`
	Variables map[string]any `json:"variables"`
}

// maxTokens limits the length of a query.
var maxTokens = 50000

// Run answers a request.
func Run(ctx context.Context, a *api.API, req Request) any {
	if strings.TrimSpace(req.Query) == "" {
		return failed(&Error{Message: "A query attribute must be specified and must be a string."})
	}
	s := schema()
	doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: req.Query}, maxTokens)
	if err != nil {
		var g *gqlerror.Error
		if errors.As(err, &g) {
			return failed(translate(g))
		}
		return failed(&Error{Message: err.Error()})
	}
	l := validator.ValidateWithRules(s, doc, nil)
	// Clients ask for fields of the same name on different types, such as the
	// state of an issue and of a pull request. Each object is only one of them,
	// so that is fine, though the letter of the specification forbids it.
	l = slices.DeleteFunc(l, func(e *gqlerror.Error) bool {
		return strings.Contains(e.Message, "because they return conflicting types")
	})
	if len(l) > 0 {
		out := []*Error{}
		for _, g := range l {
			out = append(out, translate(g))
		}
		return failed(out...)
	}
	op := doc.Operations.ForName(req.Operation)
	if op == nil {
		return failed(&Error{Message: "No operation named \"" + req.Operation + "\""})
	}
	for _, d := range op.VariableDefinitions {
		prune(s, d.Type, req.Variables[d.Variable])
	}
	vars, err := validator.VariableValues(s, op, req.Variables)
	if err != nil {
		var g *gqlerror.Error
		if errors.As(err, &g) {
			return failed(translate(g))
		}
		return failed(&Error{Message: err.Error()})
	}
	if op.Operation == ast.Mutation {
		ctx = context.WithoutCancel(ctx) // what was begun is finished
	}
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	e := &E{S: a.S, API: a, R: api.Render{S: a.S, Ctx: ctx}, ctx: ctx, vars: vars, users: map[int64]*core.User{}, repos: map[int64]*core.Repo{}, issues: map[int64]*core.Issue{}, pulls: map[int64]*core.Pull{}, memo: map[string]any{}}
	root := s.Query
	if op.Operation == ast.Mutation {
		root = s.Mutation
	}
	if root == nil || op.Operation == ast.Subscription {
		return failed(&Error{Message: "This schema has no subscriptions."})
	}
	data, ok := e.object(root, op.SelectionSet, struct{}{}, nil)
	out := &object{}
	if ok {
		out.set("data", data)
	} else {
		out.set("data", nil)
	}
	if len(e.errs) > 0 {
		out.set("errors", e.errs)
	}
	return out
}

func failed(l ...*Error) any { return map[string]any{"errors": l} }

var (
	noField = regexp.MustCompile(`^Cannot query field "([^"]+)" on type "([^"]+)"`)
	noArg   = regexp.MustCompile(`^Unknown argument "([^"]+)" on field "([^".]+)\.([^"]+)"`)
)

// translate puts an error of the parser into the words clients look for.
func translate(g *gqlerror.Error) *Error {
	e := &Error{Message: g.Message}
	for _, l := range g.Locations {
		e.Locations = append(e.Locations, Location{l.Line, l.Column})
	}
	if m := noField.FindStringSubmatch(g.Message); m != nil {
		e.Message = fmt.Sprintf("Field '%s' doesn't exist on type '%s'", m[1], m[2])
		e.Extensions = map[string]any{"code": "undefinedField", "typeName": m[2], "fieldName": m[1]}
	} else if m := noArg.FindStringSubmatch(g.Message); m != nil {
		e.Message = fmt.Sprintf("Field '%s' doesn't accept argument '%s'", m[3], m[1])
		e.Extensions = map[string]any{"code": "argumentNotAccepted", "typeName": "Field", "name": m[3], "argumentName": m[1]}
	}
	if l := strings.Split(g.Path.String(), "."); len(l) > 1 && l[0] == "variable" {
		e.Message = fmt.Sprintf("Variable $%s was provided invalid value for %s (%s)", l[1], strings.Join(l[2:], "."), g.Message)
	}
	return e
}

// object keeps the order in which fields were asked for.
type object struct {
	keys []string
	vals []any
}

func (o *object) set(k string, v any) { o.keys, o.vals = append(o.keys, k), append(o.vals, v) }

func (o *object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	err := write(&b, o)
	return b.Bytes(), err
}

func write(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case *object:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Quote(k))
			b.WriteByte(':')
			if err := write(b, x.vals[i]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, y := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := write(b, y); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	default:
		j := json.NewEncoder(b)
		j.SetEscapeHTML(false)
		if err := j.Encode(v); err != nil {
			return err
		}
		b.Truncate(b.Len() - 1)
	}
	return nil
}

type slot struct {
	key    string
	def    *ast.FieldDefinition
	fields []*ast.Field
}

// collect gathers the fields to run on an object of a type.
func (e *E) collect(t *ast.Definition, set ast.SelectionSet, out []*slot, seen map[string]*slot) []*slot {
	for _, s := range set {
		switch x := s.(type) {
		case *ast.Field:
			if !e.included(x.Directives) {
				continue
			}
			if have := seen[x.Alias]; have != nil {
				have.fields = append(have.fields, x)
				continue
			}
			n := &slot{key: x.Alias, def: x.Definition, fields: []*ast.Field{x}}
			seen[x.Alias] = n
			out = append(out, n)
		case *ast.InlineFragment:
			if e.included(x.Directives) && fits(t, x.TypeCondition) {
				out = e.collect(t, x.SelectionSet, out, seen)
			}
		case *ast.FragmentSpread:
			if e.included(x.Directives) && x.Definition != nil && fits(t, x.Definition.TypeCondition) {
				out = e.collect(t, x.Definition.SelectionSet, out, seen)
			}
		}
	}
	return out
}

func (e *E) included(l ast.DirectiveList) bool {
	if d := l.ForName("skip"); d != nil {
		if v, _ := d.ArgumentMap(e.vars)["if"].(bool); v {
			return false
		}
	}
	if d := l.ForName("include"); d != nil {
		if v, ok := d.ArgumentMap(e.vars)["if"].(bool); ok && !v {
			return false
		}
	}
	return true
}

func fits(t *ast.Definition, cond string) bool {
	if cond == "" || cond == t.Name {
		return true
	}
	for _, p := range schema().PossibleTypes[cond] {
		if p.Name == t.Name {
			return true
		}
	}
	return false
}

func (e *E) report(f *ast.Field, path []any, err error) {
	x := &Error{Message: err.Error()}
	var g *Error
	var c *core.Err
	switch {
	case errors.As(err, &g):
		x.Type, x.Message, x.Extensions = g.Type, g.Message, g.Extensions
	case errors.As(err, &c):
		x.Type = map[int]string{404: "NOT_FOUND", 403: "FORBIDDEN", 401: "FORBIDDEN", 422: "UNPROCESSABLE", 409: "UNPROCESSABLE"}[c.Status]
		x.Message = c.Message + c.More
		if l := api.Held(c); l != nil {
			x.Extensions = map[string]any{"secret_scanning": map[string]any{"bypass_placeholders": l}}
		}
		if len(c.Fields) > 0 {
			l := []string{}
			for _, y := range c.Fields {
				if y.Message != "" {
					l = append(l, y.Message)
				}
			}
			if len(l) > 0 && c.Message == "Validation Failed" {
				x.Message = strings.Join(l, ", ")
			}
		}
	case errors.Is(err, context.DeadlineExceeded):
		x.Message = "Something went wrong while executing your query. The query took too long; ask for fewer nodes at once."
	default:
		e.S.Log.Error("graphql", "field", f.Name, "error", err)
		x.Message = "Something went wrong while executing your query."
	}
	x.Path = append([]any{}, path...)
	if f.Position != nil {
		x.Locations = []Location{{f.Position.Line, f.Position.Column}}
	}
	e.errs = append(e.errs, x)
}

// object runs a selection on a value. It gives false when a field that can't
// be null failed.
func (e *E) object(t *ast.Definition, set ast.SelectionSet, v any, path []any) (*object, bool) {
	out := &object{}
	for _, s := range e.collect(t, set, nil, map[string]*slot{}) {
		f := s.fields[0]
		if f.Name == "__typename" {
			out.set(s.key, t.Name)
			continue
		}
		p := append(path[:len(path):len(path)], s.key)
		x, ok := e.field(t, s, f, v, p)
		if !ok {
			return nil, false
		}
		out.set(s.key, x)
	}
	return out, true
}

func (e *E) field(t *ast.Definition, s *slot, f *ast.Field, v any, path []any) (res any, ok bool) {
	def := t.Fields.ForName(f.Name)
	if def == nil {
		def = f.Definition
	}
	if e.values++; e.values > maxValues || e.ctx.Err() != nil {
		if e.values >= 0 {
			err := e.ctx.Err()
			if err == nil {
				err = fail("MAX_NODE_LIMIT_EXCEEDED", "This query asks for too much at once.")
			}
			e.report(f, path, err)
			e.values = -1 << 60
		}
		return nil, !def.Type.NonNull
	}
	defer func() {
		if p := recover(); p != nil {
			e.S.Log.Error("panic", "in", "graphql", "type", t.Name, "field", f.Name, "error", p, "stack", string(debug.Stack()))
			e.report(f, path, fail("", "Something went wrong while executing your query."))
			res, ok = nil, !def.Type.NonNull
		}
	}()
	var set ast.SelectionSet
	for _, x := range s.fields {
		set = append(set, x.SelectionSet...)
	}
	fn := lookup(t.Name, f.Name)
	if fn == nil {
		e.report(f, path, fail("", "%s.%s has no implementation.", t.Name, f.Name))
		return nil, !def.Type.NonNull
	}
	x := fn(e, v, A{m: f.ArgumentMap(e.vars), sel: set, e: e})
	if err, bad := x.(error); bad && err != nil {
		e.report(f, path, err)
		return nil, !def.Type.NonNull
	}
	return e.complete(f, def.Type, set, x, path)
}

func empty(v any) bool {
	if v == nil {
		return true
	}
	switch reflect.TypeOf(v).Kind() {
	case reflect.Pointer, reflect.Map, reflect.Interface, reflect.Func:
		return reflect.ValueOf(v).IsNil()
	}
	return false
}

// complete turns what a resolver gave into what the client gets.
func (e *E) complete(f *ast.Field, t *ast.Type, set ast.SelectionSet, v any, path []any) (any, bool) {
	if t.Elem != nil {
		if empty(v) {
			if t.NonNull {
				return []any{}, true
			}
			return nil, true
		}
		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Slice {
			return e.complete(f, t, set, []any{v}, path)
		}
		out := make([]any, 0, rv.Len())
		for i := range rv.Len() {
			x, ok := e.complete(f, t.Elem, set, rv.Index(i).Interface(), append(path[:len(path):len(path)], i))
			if !ok {
				return nil, !t.NonNull
			}
			out = append(out, x)
		}
		return out, true
	}
	d := schema().Types[t.NamedType]
	if d.IsLeafType() {
		x, ok := leaf(e, d, v, t.NonNull)
		if ok && x == nil && t.NonNull {
			ok = false
		}
		if !ok {
			e.report(f, path, fmt.Errorf("bad value %v (%T) for %s", v, v, t))
			return nil, !t.NonNull
		}
		return x, true
	}
	if empty(v) {
		if t.NonNull {
			e.report(f, path, fail("", "Cannot return null for non-nullable field %s.%s", f.ObjectDefinition.Name, f.Name))
		}
		return nil, !t.NonNull
	}
	if d.IsAbstractType() {
		name, x := e.typeOf(v)
		if x == nil {
			if t.NonNull {
				e.report(f, path, fail("NOT_FOUND", "Could not resolve %s.", f.Name))
			}
			return nil, !t.NonNull
		}
		if d = schema().Types[name]; d == nil || !fits(d, t.NamedType) {
			if t.NonNull {
				e.report(f, path, fmt.Errorf("%s is no %s", name, t.NamedType))
			}
			return nil, !t.NonNull
		}
		v = x
	}
	x, ok := e.object(d, set, v, path)
	if !ok {
		return nil, !t.NonNull
	}
	return x, true
}

// leaf writes a scalar or an enum. Empty text and a zero time are null where
// the schema allows it.
func leaf(e *E, d *ast.Definition, v any, need bool) (any, bool) {
	if v == nil {
		return nil, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, true
		}
		if _, ok := v.(fmt.Stringer); !ok {
			rv = rv.Elem()
			v = rv.Interface()
		}
	}
	if d.Kind == ast.Enum {
		s := strings.ToUpper(strings.NewReplacer("-", "_", " ", "_").Replace(fmt.Sprint(v)))
		if s == "" {
			return nil, true
		}
		return s, d.EnumValues.ForName(s) != nil
	}
	switch d.Name {
	case "Int":
		switch rv.Kind() {
		case reflect.Int, reflect.Int64, reflect.Int32:
			return rv.Int(), true
		case reflect.Float64:
			return int64(rv.Float()), true
		}
		return nil, false
	case "BigInt":
		if rv.CanInt() {
			return strconv.FormatInt(rv.Int(), 10), true
		}
		return fmt.Sprint(v), true
	case "Float":
		if rv.CanInt() {
			return float64(rv.Int()), true
		}
		return v, rv.CanFloat()
	case "Boolean":
		return v, rv.Kind() == reflect.Bool
	case "DateTime", "PreciseDateTime":
		switch x := v.(type) {
		case int64:
			if x == 0 && !need {
				return nil, true
			}
			return time.Unix(x, 0).UTC().Format("2006-01-02T15:04:05Z"), true
		case time.Time:
			if x.IsZero() {
				return nil, true
			}
			return x.UTC().Format("2006-01-02T15:04:05Z"), true
		}
		return fmt.Sprint(v), true
	case "GitTimestamp":
		if x, ok := v.(time.Time); ok {
			return x.Format("2006-01-02T15:04:05Z07:00"), true
		}
		return fmt.Sprint(v), true
	case "Date":
		if x, ok := v.(int64); ok {
			if x == 0 {
				return nil, true
			}
			return time.Unix(x, 0).UTC().Format("2006-01-02"), true
		}
	case "URI":
		s := fmt.Sprint(v)
		if s == "" && !need {
			return nil, true
		}
		return s, true
	}
	if x, ok := v.(kept); ok {
		return string(x), true
	}
	s := fmt.Sprint(v)
	if s == "" && !need {
		return nil, true
	}
	return s, true
}

// kept is text that stays "" where it would become null.
type kept string

// A holds the arguments of a field.
type A struct {
	m   map[string]any
	sel ast.SelectionSet
	e   *E
}

func (a A) has(k string) bool { v, ok := a.m[k]; return ok && v != nil }
func (a A) str(k string) string {
	switch x := a.m[k].(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}
func (a A) int(k string) int64 {
	switch x := a.m[k].(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}
func (a A) bool(k string) bool { v, _ := a.m[k].(bool); return v }

// ptr is nil when the argument is missing or null.
func (a A) ptr(k string) *string {
	if !a.has(k) {
		return nil
	}
	s := a.str(k)
	return &s
}
func (a A) flag(k string) *bool {
	if v, ok := a.m[k].(bool); ok {
		return &v
	}
	return nil
}
func (a A) list(k string) []any {
	switch x := a.m[k].(type) {
	case nil:
		return nil
	case []any:
		return x
	default:
		return []any{x}
	}
}
func (a A) strs(k string) []string {
	var out []string
	for _, v := range a.list(k) {
		if v != nil {
			out = append(out, fmt.Sprint(v))
		}
	}
	return out
}

// in reads an input object.
func (a A) in(k string) A {
	m, _ := a.m[k].(map[string]any)
	return A{m: m, e: a.e}
}
func (a A) ins(k string) []A {
	var out []A
	for _, v := range a.list(k) {
		if m, ok := v.(map[string]any); ok {
			out = append(out, A{m: m, e: a.e})
		}
	}
	return out
}

// F is an object made on the spot. Its values may be functions without
// arguments, called when somebody asks.
type F map[string]any

// Conn is a list that is read page by page.
type Conn struct {
	total func() (int, error)
	fetch func(off, n int) ([]any, error)
	extra F
	edge  func(i int, node any) F
	all   []any
}

// mem pages through a list that is already here.
func mem[T any](l []T) *Conn {
	out := make([]any, len(l))
	for i, x := range l {
		out[i] = x
	}
	return &Conn{all: out, total: func() (int, error) { return len(out), nil }, fetch: func(off, n int) ([]any, error) {
		off = min(off, len(out))
		return out[off:min(off+n, len(out))], nil
	}}
}

func memOr[T any](l []T, err error) any {
	if err != nil {
		return err
	}
	return mem(l)
}

// paged pages through a query that takes a page and a size.
func paged[T any](get func(page, per int) ([]T, int, error)) *Conn {
	total := -1
	return &Conn{total: func() (int, error) {
		if total >= 0 {
			return total, nil
		}
		_, t, err := get(1, 1)
		total = t
		return t, err
	}, fetch: func(off, n int) ([]any, error) {
		if n == 0 {
			return nil, nil
		}
		per := n
		for off/per != (off+n-1)/per {
			per++
		}
		l, t, err := get(off/per+1, per)
		if err != nil {
			return nil, err
		}
		total = t
		var out []any
		for i := off % per; i < len(l) && i < off%per+n; i++ {
			out = append(out, l[i])
		}
		return out, nil
	}}
}

// with adds fields beside the nodes.
func (c *Conn) with(f F) *Conn { c.extra = f; return c }

// window is the part of a list that was asked for.
type window struct {
	c      *Conn
	off, n int
	items  []any
	done   bool
	err    error
}

type edge struct {
	w     *window
	i     int
	node  any
	extra F
}

func cursor(i int) string {
	return base64Text("cursor:v2:" + strconv.Itoa(i+1))
}

func fromCursor(s string) (int, error) {
	b := unbase64(s)
	n, err := strconv.Atoi(strings.TrimPrefix(b, "cursor:v2:"))
	if err != nil || n < 1 {
		return 0, fail("INVALID_CURSOR_ARGUMENTS", "`%s` does not appear to be a valid cursor.", s)
	}
	return n - 1, nil
}

func (e *E) window(c *Conn, a A, field string) any {
	first, last := a.has("first"), a.has("last")
	w := &window{c: c}
	if !first && !last {
		if c.all == nil || len(c.all) > 100 {
			for _, s := range a.sel {
				if f, ok := s.(*ast.Field); ok && (f.Name == "nodes" || f.Name == "edges") {
					return fail("MISSING_PAGINATION_BOUNDARIES", "You must provide a `first` or `last` value to properly paginate the `%s` connection.", field)
				}
			}
		}
		w.n = len(c.all)
		return w
	}
	k := "first"
	if !first {
		k = "last"
	}
	n := int(a.int(k))
	if n < 0 || n > 100 {
		return fail("EXCESSIVE_PAGINATION", "Requesting %d records on the `%s` connection exceeds the `%s` limit of 100 records.", n, field, k)
	}
	lo, hi := 0, -1
	if a.has("after") && a.str("after") != "" {
		i, err := fromCursor(a.str("after"))
		if err != nil {
			return err
		}
		lo = i + 1
	}
	if a.has("before") && a.str("before") != "" {
		i, err := fromCursor(a.str("before"))
		if err != nil {
			return err
		}
		hi = i
	}
	if first {
		if w.off, w.n = lo, n; hi >= 0 {
			w.n = max(0, min(n, hi-lo))
		}
		if last {
			if m := int(a.int("last")); m < w.n {
				w.off, w.n = w.off+w.n-m, m
			}
		}
	} else {
		if hi < 0 {
			t, err := c.total()
			if err != nil {
				return err
			}
			hi = t
		}
		w.off = max(lo, hi-n)
		w.n = max(0, hi-w.off)
	}
	return w
}

func (w *window) load(e *E) error {
	if !w.done {
		w.done = true
		w.items, w.err = w.c.fetch(w.off, w.n)
		if e.nodes += len(w.items); e.nodes > maxNodes && w.err == nil {
			w.err = fail("MAX_NODE_LIMIT_EXCEEDED", "This query asks for more than %d records.", maxNodes)
		}
	}
	return w.err
}

func (w *window) get(e *E, name string) any {
	switch name {
	case "totalCount":
		t, err := w.c.total()
		if err != nil {
			return err
		}
		return t
	case "nodes":
		if err := w.load(e); err != nil {
			return err
		}
		return w.items
	case "edges":
		if err := w.load(e); err != nil {
			return err
		}
		l := []any{}
		for i, x := range w.items {
			d := &edge{w: w, i: w.off + i, node: x}
			if w.c.edge != nil {
				d.extra = w.c.edge(w.off+i, x)
			}
			l = append(l, d)
		}
		return l
	case "pageInfo":
		if err := w.load(e); err != nil {
			return err
		}
		return w
	}
	return nil
}

// ends says where a window starts and stops.
func (w *window) ends(f string) any {
	n := len(w.items)
	switch f {
	case "hasPreviousPage":
		return w.off > 0
	case "hasNextPage":
		if n == 0 && w.n > 0 {
			return false
		}
		t, err := w.c.total()
		if err != nil {
			return err
		}
		return w.off+n < t
	case "startCursor":
		if n > 0 {
			return cursor(w.off)
		}
	case "endCursor":
		if n > 0 {
			return cursor(w.off + n - 1)
		}
	}
	return nil
}

// reg is the table of resolvers.
type fnc = func(e *E, o any, a A) any

var types = map[string]map[string]fnc{}

func lookup(t, f string) fnc {
	if m := types[t]; m != nil {
		if fn := m[f]; fn != nil {
			return fn
		}
	}
	switch {
	case t == "PageInfo":
		return func(e *E, o any, a A) any { return o.(*window).ends(f) }
	case strings.HasSuffix(t, "Payload") && f == "clientMutationId":
		return func(e *E, o any, a A) any { return o.(F)[f] }
	case strings.HasSuffix(t, "Connection"):
		return func(e *E, o any, a A) any {
			w := o.(*window)
			if x, ok := w.c.extra[f]; ok {
				return call(x)
			}
			return w.get(e, f)
		}
	case strings.HasSuffix(t, "Edge"):
		return func(e *E, o any, a A) any {
			d := o.(*edge)
			switch f {
			case "node":
				return d.node
			case "cursor":
				return cursor(d.i)
			}
			return call(d.extra[f])
		}
	}
	return func(e *E, o any, a A) any {
		if m, ok := o.(F); ok {
			return call(m[f])
		}
		return nil
	}
}

func call(v any) any {
	if f, ok := v.(func() any); ok {
		return f()
	}
	return v
}

// def registers the fields of a type. A value is the name of a struct field,
// or a function in one of a few shapes.
func def[T any](names string, fields map[string]any) {
	for _, name := range strings.Fields(names) {
		m := types[name]
		if m == nil {
			m = map[string]fnc{}
			types[name] = m
		}
		for k, v := range fields {
			var fn fnc
			switch x := v.(type) {
			case string:
				var zero T
				rt := reflect.TypeOf(zero)
				for rt.Kind() == reflect.Pointer {
					rt = rt.Elem()
				}
				sf, ok := rt.FieldByName(x)
				if !ok {
					panic(name + "." + k + ": " + rt.Name() + " has no field " + x)
				}
				ix := sf.Index
				fn = func(e *E, o any, a A) any { return reflect.ValueOf(o).Elem().FieldByIndex(ix).Interface() }
			case func(T) any:
				fn = func(e *E, o any, a A) any { return x(o.(T)) }
			case func(*E, T) any:
				fn = func(e *E, o any, a A) any { return x(e, o.(T)) }
			case func(*E, T, A) any:
				fn = func(e *E, o any, a A) any { return x(e, o.(T), a) }
			case func(*E, any) any:
				fn = func(e *E, o any, a A) any { return x(e, o) }
			case func(*E, any, A) any:
				fn = x
			case func(*E) any:
				fn = func(e *E, o any, a A) any { return x(e) }
			case bool, int:
				fn = func(e *E, o any, a A) any { return x }
			case nil:
				fn = func(e *E, o any, a A) any { return nil }
			default:
				panic(fmt.Sprintf("%s.%s: %T", name, k, v))
			}
			f := k
			m[k] = func(e *E, o any, a A) any {
				r := fn(e, o, a)
				if c, ok := r.(*Conn); ok {
					if c == nil {
						return nil
					}
					return e.window(c, a, f)
				}
				return r
			}
		}
	}
}

// made names types whose values are made on the spot, with their fields.
func made(name, fields string) {
	m := map[string]any{}
	for _, f := range strings.Fields(fields) {
		m[f] = func(e *E, o any, a A) any { return call(o.(F)[f]) }
	}
	def[F](name, m)
}

// Mutation is a registered mutation, for the generator.
type Mutation struct{ Inputs, Outputs []string }

// Mutations and Extra are what the generator needs to know.
var Mutations = map[string]Mutation{}

// prune takes out empty inputs that the schema doesn't have. Clients send null
// for all that they know of, also for what isn't here.
func prune(s *ast.Schema, t *ast.Type, v any) {
	if t == nil {
		return
	}
	if t.Elem != nil {
		if l, ok := v.([]any); ok {
			for _, x := range l {
				prune(s, t.Elem, x)
			}
		}
		return
	}
	d, m := s.Types[t.NamedType], map[string]any(nil)
	if x, ok := v.(map[string]any); ok {
		m = x
	}
	if d == nil || d.Kind != ast.InputObject {
		return
	}
	for k, x := range m {
		if f := d.Fields.ForName(k); f != nil {
			prune(s, f.Type, x)
			continue
		}
		if l, ok := x.([]any); x == nil || ok && len(l) == 0 {
			delete(m, k)
		}
	}
}

// mut registers a mutation with the inputs it understands and the fields of
// its answer.
func mut(name, inputs, outputs string, fn func(e *E, in A) (F, error)) {
	Mutations[name] = Mutation{strings.Fields(inputs), strings.Fields(outputs)}
	def[any]("Mutation", map[string]any{name: func(e *E, _ any, a A) any {
		if _, err := core.NeedUser(e.ctx); err != nil && core.From(e.ctx).Install == nil {
			return err
		}
		in := a.in("input")
		out, err := fn(e, in)
		if err != nil {
			return err
		}
		if out == nil {
			out = F{}
		}
		out["clientMutationId"] = in.m["clientMutationId"]
		return out
	}})
	payload := strings.ToUpper(name[:1]) + name[1:] + "Payload"
	made(payload, outputs)
}

// Fields lists what has a resolver, by type.
func Fields() map[string][]string {
	out := map[string][]string{}
	for t, m := range types {
		out[t] = nil
		for f := range m {
			out[t] = append(out[t], f)
		}
	}
	return out
}

// two turns a value with an error into one of them.
func two[T any](v T, err error) any {
	if err != nil {
		return err
	}
	return v
}

func now() int64 { return db.Now() }

// beside lists what connections and edges carry next to the nodes.
var beside = map[string]string{
	"ReactionConnection": "viewerHasReacted", "StatusCheckRollupContextConnection": "checkRunCount statusContextCount checkRunCountsByState statusContextCountsByState", "RepositoryConnection": "totalDiskUsage", "LanguageConnection": "totalSize", "LanguageEdge": "size",
	"SearchResultItemConnection": "issueCount repositoryCount userCount discussionCount codeCount wikiCount", "StarredRepositoryConnection": "isOverLimit", "StargazerEdge": "starredAt", "RepositoryCollaboratorEdge": "permission", "TeamMemberEdge": "role memberAccessUrl memberAccessResourcePath", "TeamRepositoryEdge": "permission",
	"OrganizationMemberEdge": "role hasTwoFactorEnabled", "ReactorEdge": "reactedAt", "ReactingUserEdge": "reactedAt", "IssueTimelineItemsConnection": "filteredCount pageCount updatedAt", "PullRequestTimelineItemsConnection": "filteredCount pageCount updatedAt",
}

// Beside tells the generator about them.
func Beside(t, f string) bool {
	for _, x := range strings.Fields(beside[t]) {
		if x == f {
			return true
		}
	}
	return false
}
