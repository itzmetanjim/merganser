// Package flow reads workflow files: their YAML, the expressions in them, and
// what starts them. It knows nothing about servers or runners, which both use
// it.
package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Env is what an expression can see. Values are what encoding/json makes:
// nil, bool, float64, string, []any and map[string]any.
type Env struct {
	Context func(name string) (any, bool)
	// Status answers success(), failure(), cancelled() and always().
	Status map[string]func() bool
	// Hash answers hashFiles().
	Hash func(patterns []string) (string, error)
}

// node is a part of a parsed expression.
type node interface {
	eval(e *Env) (any, error)
}

type (
	lit   struct{ v any }
	name  struct{ s string }
	index struct{ x, i node }
	star  struct{ x node }
	call  struct {
		f    string
		args []node
	}
	unary  struct{ x node }
	binary struct {
		op   string
		l, r node
	}
)

// filtered is what .* gives. A later index applies to each entry.
type filtered []any

type token struct {
	kind string // num, str, id, op, end
	s    string
	v    any
	at   int
}

func lex(s string) ([]token, error) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'':
			var b strings.Builder
			j := i + 1
			for {
				k := strings.IndexByte(s[j:], '\'')
				if k < 0 {
					return nil, fmt.Errorf("a text at position %d has no closing quote", i+1)
				}
				b.WriteString(s[j : j+k])
				j += k + 1
				if j < len(s) && s[j] == '\'' {
					b.WriteByte('\'')
					j++
					continue
				}
				break
			}
			out = append(out, token{"str", b.String(), b.String(), i})
			i = j
		case c == '"':
			return nil, fmt.Errorf("unexpected \" at position %d; texts are written in single quotes", i+1)
		case c >= '0' && c <= '9' || (c == '-' || c == '+' || c == '.') && i+1 < len(s) && (s[i+1] >= '0' && s[i+1] <= '9' || s[i+1] == '.') && !(c == '.' && len(out) > 0 && (out[len(out)-1].kind == "id" || out[len(out)-1].s == "]" || out[len(out)-1].s == ")" || out[len(out)-1].s == "*")):
			j := i + 1
			for j < len(s) && (isWord(s[j]) || s[j] == '.' || (s[j] == '-' || s[j] == '+') && (s[j-1] == 'e' || s[j-1] == 'E') && !strings.HasPrefix(s[i:], "0x")) {
				j++
			}
			n := number(s[i:j])
			if math.IsNaN(n) {
				return nil, fmt.Errorf("%q is not a number", s[i:j])
			}
			out = append(out, token{"num", s[i:j], n, i})
			i = j
		case isWord(c):
			j := i
			for j < len(s) && (isWord(s[j]) || s[j] == '-') {
				j++
			}
			out = append(out, token{"id", s[i:j], nil, i})
			i = j
		default:
			op := ""
			for _, o := range []string{"&&", "||", "==", "!=", "<=", ">=", "<", ">", "!", "(", ")", "[", "]", ".", ",", "*"} {
				if strings.HasPrefix(s[i:], o) {
					op = o
					break
				}
			}
			if op == "" {
				return nil, fmt.Errorf("unexpected %q at position %d", c, i+1)
			}
			out = append(out, token{"op", op, nil, i})
			i += len(op)
		}
	}
	return append(out, token{kind: "end", at: len(s)}), nil
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

type parser struct {
	t     []token
	depth int
}

func (p *parser) op(s string) bool {
	if p.t[0].kind == "op" && p.t[0].s == s {
		p.t = p.t[1:]
		return true
	}
	return false
}

func (p *parser) unexpected() error {
	if p.t[0].kind == "end" {
		return errors.New("the expression ends too early")
	}
	return fmt.Errorf("unexpected %q at position %d", p.t[0].s, p.t[0].at+1)
}

// Expr is an expression that has been read.
type Expr struct {
	n    node
	uses map[string]bool // functions
}

var arity = map[string][2]int{"contains": {2, 2}, "startswith": {2, 2}, "endswith": {2, 2}, "format": {1, 255}, "join": {1, 2}, "tojson": {1, 1}, "fromjson": {1, 1}, "hashfiles": {1, 255}, "success": {0, 0}, "failure": {0, 0}, "always": {0, 0}, "cancelled": {0, 0}, "case": {3, 255}}

// Parse reads an expression, without ${{ and }}.
func Parse(s string) (*Expr, error) {
	t, err := lex(s)
	if err != nil {
		return nil, err
	}
	p := &parser{t: t}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.t[0].kind != "end" {
		return nil, p.unexpected()
	}
	x := &Expr{n, map[string]bool{}}
	x.walk(n)
	return x, nil
}

func (x *Expr) walk(n node) {
	switch n := n.(type) {
	case *call:
		x.uses[n.f] = true
		for _, a := range n.args {
			x.walk(a)
		}
	case *index:
		x.walk(n.x)
		x.walk(n.i)
	case *star:
		x.walk(n.x)
	case *unary:
		x.walk(n.x)
	case *binary:
		x.walk(n.l)
		x.walk(n.r)
	}
}

// AsksStatus reports whether the expression asks how things went so far.
func (x *Expr) AsksStatus() bool {
	return x.uses["success"] || x.uses["failure"] || x.uses["always"] || x.uses["cancelled"]
}

func (p *parser) level(ops []string, next func() (node, error)) (node, error) {
	l, err := next()
	if err != nil {
		return nil, err
	}
	for {
		found := ""
		for _, o := range ops {
			if p.op(o) {
				found = o
				break
			}
		}
		if found == "" {
			return l, nil
		}
		r, err := next()
		if err != nil {
			return nil, err
		}
		l = &binary{found, l, r}
	}
}

func (p *parser) or() (node, error) {
	if p.depth++; p.depth > 50 {
		return nil, errors.New("the expression is nested too deeply")
	}
	defer func() { p.depth-- }()
	return p.level([]string{"||"}, p.and)
}
func (p *parser) and() (node, error)   { return p.level([]string{"&&"}, p.equal) }
func (p *parser) equal() (node, error) { return p.level([]string{"==", "!="}, p.compare) }
func (p *parser) compare() (node, error) {
	return p.level([]string{"<=", ">=", "<", ">"}, p.not)
}

func (p *parser) not() (node, error) {
	n := 0
	for p.op("!") {
		n++
	}
	x, err := p.postfix()
	for ; n > 0 && err == nil; n-- {
		x = &unary{x}
	}
	return x, err
}

func (p *parser) postfix() (node, error) {
	x, err := p.primary()
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.op("."):
			if p.op("*") {
				x = &star{x}
				continue
			}
			if p.t[0].kind != "id" && p.t[0].kind != "num" {
				return nil, p.unexpected()
			}
			x = &index{x, &lit{p.t[0].s}}
			p.t = p.t[1:]
		case p.op("["):
			if p.t[0].s == "*" && p.t[1].s == "]" {
				p.t = p.t[2:]
				x = &star{x}
				continue
			}
			i, err := p.or()
			if err != nil {
				return nil, err
			}
			if !p.op("]") {
				return nil, p.unexpected()
			}
			x = &index{x, i}
		default:
			return x, nil
		}
	}
}

func (p *parser) primary() (node, error) {
	t := p.t[0]
	switch t.kind {
	case "num", "str":
		p.t = p.t[1:]
		return &lit{t.v}, nil
	case "id":
		p.t = p.t[1:]
		if p.op("(") {
			f := strings.ToLower(t.s)
			n, ok := arity[f]
			if !ok {
				return nil, fmt.Errorf("there is no function %q", t.s)
			}
			c := &call{f: f}
			for !p.op(")") {
				if len(c.args) > 0 && !p.op(",") {
					return nil, p.unexpected()
				}
				a, err := p.or()
				if err != nil {
					return nil, err
				}
				c.args = append(c.args, a)
			}
			if len(c.args) < n[0] || len(c.args) > n[1] || f == "case" && len(c.args)%2 == 0 {
				return nil, fmt.Errorf("%s() can't take %d arguments", t.s, len(c.args))
			}
			return c, nil
		}
		switch strings.ToLower(t.s) {
		case "true":
			return &lit{true}, nil
		case "false":
			return &lit{false}, nil
		case "null":
			return &lit{nil}, nil
		case "nan":
			return &lit{math.NaN()}, nil
		case "infinity":
			return &lit{math.Inf(1)}, nil
		}
		return &name{strings.ToLower(t.s)}, nil
	}
	if p.op("(") {
		x, err := p.or()
		if err == nil && !p.op(")") {
			err = p.unexpected()
		}
		return x, err
	}
	return nil, p.unexpected()
}

func (n *lit) eval(*Env) (any, error) { return n.v, nil }

func (n *name) eval(e *Env) (any, error) {
	if e.Context != nil {
		if v, ok := e.Context(n.s); ok {
			return v, nil
		}
	}
	return nil, fmt.Errorf("%q can't be used here", n.s)
}

func (n *index) eval(e *Env) (any, error) {
	x, err := n.x.eval(e)
	if err != nil {
		return nil, err
	}
	i, err := n.i.eval(e)
	if err != nil {
		return nil, err
	}
	if f, ok := x.(filtered); ok {
		out := filtered{}
		for _, v := range f {
			if y, ok := at(v, i); ok {
				out = append(out, y)
			}
		}
		return out, nil
	}
	v, _ := at(x, i)
	return v, nil
}

func at(x, i any) (any, bool) {
	switch x := x.(type) {
	case map[string]any:
		return Get(x, Text(i))
	case []any:
		if n := Number(i); n >= 0 && int(n) < len(x) {
			return x[int(n)], true
		}
	}
	return nil, false
}

// Get looks up a name without regard to case, as expressions do.
func Get(m map[string]any, k string) (any, bool) {
	if v, ok := m[k]; ok {
		return v, true
	}
	for n, v := range m {
		if strings.EqualFold(n, k) {
			return v, true
		}
	}
	return nil, false
}

func (n *star) eval(e *Env) (any, error) {
	x, err := n.x.eval(e)
	if err != nil {
		return nil, err
	}
	out := filtered{}
	add := func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, k := range Keys(v) {
				out = append(out, v[k])
			}
		case []any:
			out = append(out, v...)
		}
	}
	if f, ok := x.(filtered); ok {
		for _, v := range f {
			add(v)
		}
	} else {
		add(x)
	}
	return out, nil
}

func (n *unary) eval(e *Env) (any, error) {
	x, err := n.x.eval(e)
	return !Truth(x), err
}

func (n *binary) eval(e *Env) (any, error) {
	l, err := n.l.eval(e)
	if err != nil {
		return nil, err
	}
	switch {
	case n.op == "&&" && !Truth(l), n.op == "||" && Truth(l):
		return l, nil
	}
	r, err := n.r.eval(e)
	if err != nil {
		return nil, err
	}
	switch n.op {
	case "&&", "||":
		return r, nil
	case "==":
		return equal(l, r), nil
	case "!=":
		return !equal(l, r), nil
	}
	if a, ok := l.(string); ok {
		if b, ok := r.(string); ok {
			c := strings.Compare(strings.ToUpper(a), strings.ToUpper(b))
			return map[string]bool{"<": c < 0, "<=": c <= 0, ">": c > 0, ">=": c >= 0}[n.op], nil
		}
	}
	a, b := Number(l), Number(r)
	return map[string]bool{"<": a < b, "<=": a <= b, ">": a > b, ">=": a >= b}[n.op], nil
}

func equal(l, r any) bool {
	switch a := l.(type) {
	case nil:
		if r == nil {
			return true
		}
	case string:
		if b, ok := r.(string); ok {
			return strings.EqualFold(a, b)
		}
	case bool:
		if b, ok := r.(bool); ok {
			return a == b
		}
	case map[string]any, []any, filtered:
		return false
	}
	switch r.(type) {
	case map[string]any, []any, filtered:
		return false
	}
	return Number(l) == Number(r)
}

// Truth turns a value into yes or no.
func Truth(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

func number(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	for p, base := range map[string]int{"0x": 16, "0o": 8} {
		if d, ok := strings.CutPrefix(s, p); ok {
			if n, err := strconv.ParseUint(d, base, 64); err == nil {
				return float64(n)
			}
			return math.NaN()
		}
	}
	switch s {
	case "Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if strings.ContainsAny(s, "xXpP_iInN") {
		return math.NaN()
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return n
}

// Number turns a value into a number, and into NaN if it isn't one.
func Number(v any) float64 {
	switch v := v.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		return number(v)
	}
	return math.NaN()
}

// Text turns a value into what it looks like in a longer text.
func Text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case bool:
		return strconv.FormatBool(v)
	case string:
		return v
	case float64:
		switch {
		case math.IsNaN(v):
			return "NaN"
		case math.IsInf(v, 1):
			return "Infinity"
		case math.IsInf(v, -1):
			return "-Infinity"
		case v == math.Trunc(v) && math.Abs(v) < 1e15:
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'g', 15, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case []any, filtered:
		return "Array"
	}
	return "Object"
}

func (n *call) eval(e *Env) (any, error) {
	if f := e.Status[n.f]; f != nil {
		return f(), nil
	}
	switch n.f {
	case "success", "failure", "always", "cancelled":
		return nil, fmt.Errorf("%s() can't be used here", n.f)
	case "case":
		for i := 0; i+1 < len(n.args); i += 2 {
			p, err := n.args[i].eval(e)
			if err != nil {
				return nil, err
			}
			b, ok := p.(bool)
			if !ok {
				return nil, errors.New("the conditions of case() have to be true or false")
			}
			if b {
				return n.args[i+1].eval(e)
			}
		}
		return n.args[len(n.args)-1].eval(e)
	}
	a := make([]any, len(n.args))
	for i, x := range n.args {
		v, err := x.eval(e)
		if err != nil {
			return nil, err
		}
		if f, ok := v.(filtered); ok {
			v = []any(f)
		}
		a[i] = v
	}
	switch n.f {
	case "contains":
		if l, ok := a[0].([]any); ok {
			for _, v := range l {
				if equal(v, a[1]) {
					return true, nil
				}
			}
			return false, nil
		}
		if _, ok := a[0].(map[string]any); ok {
			return false, nil
		}
		return strings.Contains(strings.ToLower(Text(a[0])), strings.ToLower(Text(a[1]))), nil
	case "startswith":
		return strings.HasPrefix(strings.ToLower(Text(a[0])), strings.ToLower(Text(a[1]))), nil
	case "endswith":
		return strings.HasSuffix(strings.ToLower(Text(a[0])), strings.ToLower(Text(a[1]))), nil
	case "format":
		return format(Text(a[0]), a[1:])
	case "join":
		sep := ","
		if len(a) > 1 {
			sep = Text(a[1])
		}
		l, ok := a[0].([]any)
		if !ok {
			return Text(a[0]), nil
		}
		var s []string
		for _, v := range l {
			s = append(s, Text(v))
		}
		return strings.Join(s, sep), nil
	case "tojson":
		var b bytes.Buffer
		j := json.NewEncoder(&b)
		j.SetEscapeHTML(false)
		j.SetIndent("", "  ")
		if err := j.Encode(a[0]); err != nil {
			return nil, err
		}
		return strings.TrimSuffix(b.String(), "\n"), nil
	case "fromjson":
		s := Text(a[0])
		if strings.TrimSpace(s) == "" {
			return nil, errors.New("fromJSON() was given an empty text")
		}
		var v any
		d := json.NewDecoder(strings.NewReader(s))
		if err := d.Decode(&v); err != nil {
			return nil, fmt.Errorf("fromJSON() can't read its input: %w", err)
		}
		return v, nil
	case "hashfiles":
		if e.Hash == nil {
			return nil, errors.New("hashFiles() can't be used here")
		}
		var l []string
		for _, v := range a {
			l = append(l, Text(v))
		}
		return e.Hash(l)
	}
	return nil, fmt.Errorf("there is no function %q", n.f)
}

func format(f string, args []any) (any, error) {
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		switch f[i] {
		case '{':
			if i+1 < len(f) && f[i+1] == '{' {
				b.WriteByte('{')
				i++
				continue
			}
			j := strings.IndexByte(f[i:], '}')
			if j < 0 {
				return nil, errors.New("format() was given a { without }")
			}
			n, err := strconv.Atoi(f[i+1 : i+j])
			if err != nil || n < 0 || n >= len(args) {
				return nil, fmt.Errorf("format() has nothing for %s", f[i:i+j+1])
			}
			b.WriteString(Text(args[n]))
			i += j
		case '}':
			if i+1 < len(f) && f[i+1] == '}' {
				i++
			}
			b.WriteByte('}')
		default:
			b.WriteByte(f[i])
		}
	}
	return b.String(), nil
}

// Eval works out an expression.
func (x *Expr) Eval(e *Env) (any, error) {
	v, err := x.n.eval(e)
	if f, ok := v.(filtered); ok {
		v = []any(f)
	}
	return v, err
}

// part is a piece of a text: either plain or an expression.
type part struct {
	s string
	x *Expr
}

func split(s string) ([]part, error) {
	var out []part
	for {
		i := strings.Index(s, "${{")
		if i < 0 {
			if s != "" || len(out) == 0 {
				out = append(out, part{s: s})
			}
			return out, nil
		}
		if i > 0 {
			out = append(out, part{s: s[:i]})
		}
		// The end is the first }} that isn't in a quoted text.
		j, quoted := i+3, false
		for ; j < len(s); j++ {
			if s[j] == '\'' {
				quoted = !quoted
			}
			if !quoted && strings.HasPrefix(s[j:], "}}") {
				break
			}
		}
		if j >= len(s) {
			return nil, errors.New("an expression has no closing }}")
		}
		x, err := Parse(s[i+3 : j])
		if err != nil {
			return nil, err
		}
		out = append(out, part{s: s[i : j+2], x: x})
		s = s[j+2:]
	}
}

// Expand fills in the expressions of a text. A text that is one expression
// keeps the kind of its value.
func Expand(s string, e *Env) (any, error) {
	if !strings.Contains(s, "${{") {
		return s, nil
	}
	l, err := split(s)
	if err != nil {
		return nil, err
	}
	if len(l) == 1 {
		return l[0].x.Eval(e)
	}
	var b strings.Builder
	for _, p := range l {
		if p.x == nil {
			b.WriteString(p.s)
			continue
		}
		v, err := p.x.Eval(e)
		if err != nil {
			return nil, err
		}
		b.WriteString(Text(v))
	}
	return b.String(), nil
}

// Fill is Expand for a text that stays a text.
func Fill(s string, e *Env) (string, error) {
	v, err := Expand(s, e)
	return Text(v), err
}

// Deep fills in the expressions everywhere in a value.
func Deep(v any, e *Env) (any, error) {
	switch v := v.(type) {
	case string:
		return Expand(v, e)
	case []any:
		out := make([]any, 0, len(v))
		for _, x := range v {
			y, err := Deep(x, e)
			if err != nil {
				return nil, err
			}
			out = append(out, y)
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			y, err := Deep(x, e)
			if err != nil {
				return nil, err
			}
			k, err := Fill(k, e)
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	}
	return v, nil
}

// If answers an if: line. Without a word about the status it means "and all
// went well so far".
func If(s string, e *Env) (bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return e.Status["success"](), nil
	}
	l, err := split(s)
	if err != nil {
		return false, err
	}
	asks := false
	var v any
	if len(l) == 1 && l[0].x == nil {
		x, err := Parse(s)
		if err != nil {
			return false, err
		}
		l[0].x = x
	}
	for _, p := range l {
		asks = asks || p.x != nil && p.x.AsksStatus()
	}
	if !asks && !e.Status["success"]() {
		return false, nil
	}
	if len(l) == 1 {
		v, err = l[0].x.Eval(e)
	} else {
		v, err = Expand(s, e)
	}
	return Truth(v), err
}

// Check reads the expressions of a text without working them out.
func Check(s string, isIf bool) error {
	if isIf && !strings.Contains(s, "${{") {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		_, err := Parse(s)
		return err
	}
	_, err := split(s)
	return err
}
