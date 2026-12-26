package flow

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What happened, as far as filters care.
type What struct {
	Event  string
	Action string
	Ref    string                  // full name of what was pushed, or the base branch of a pull request
	Paths  func() ([]string, bool) // changed files; false if there are too many to tell
	From   string                  // name of the workflow that ran
}

// defaultTypes are the actions that start a workflow when it names none.
var defaultTypes = map[string][]string{
	"pull_request":        {"opened", "synchronize", "reopened"},
	"pull_request_target": {"opened", "synchronize", "reopened"},
	"merge_group":         {"checks_requested"},
}

// Fits gives the trigger that fits what happened, or nil.
func (w *Workflow) Fits(x What) *Trigger {
	for _, t := range w.On {
		if t.Event == x.Event && t.fits(x) {
			return t
		}
	}
	return nil
}

func (t *Trigger) fits(x What) bool {
	types := t.Types
	if types == nil {
		types = defaultTypes[t.Event]
	}
	if types != nil && x.Action != "" && !slices.Contains(types, x.Action) {
		return false
	}
	if t.Event == "workflow_run" && !Match(t.Workflows, x.From) {
		return false
	}
	branch, isBranch := strings.CutPrefix(x.Ref, "refs/heads/")
	tag, isTag := strings.CutPrefix(x.Ref, "refs/tags/")
	switch {
	case isTag && t.Event == "push":
		if t.hasBranches && !t.hasTags || t.Tags != nil && !Match(t.Tags, tag) || len(t.NotTags) > 0 && Match(t.NotTags, tag) {
			return false
		}
		return true // paths don't count for tags
	case isBranch:
		if t.hasTags && !t.hasBranches || t.Branches != nil && !Match(t.Branches, branch) || len(t.NotBranches) > 0 && Match(t.NotBranches, branch) {
			return false
		}
	}
	if !t.hasPaths || x.Paths == nil {
		return true
	}
	l, ok := x.Paths()
	if !ok {
		return true
	}
	for _, p := range l {
		if t.Paths != nil && Match(t.Paths, p) || t.Paths == nil && !Match(t.NotPaths, p) {
			return true
		}
	}
	return false
}

var patterns sync.Map

// Match reports whether a name fits a list of patterns, of which later ones
// win and those with ! take back.
func Match(l []string, s string) bool {
	ok := false
	for _, p := range l {
		p, not := strings.CutPrefix(p, "!")
		re, have := patterns.Load(p)
		if !have {
			x, err := regexp.Compile(pattern(p))
			if err != nil {
				x = regexp.MustCompile("^" + regexp.QuoteMeta(p) + "$")
			}
			re, _ = patterns.LoadOrStore(p, x)
		}
		if re.(*regexp.Regexp).MatchString(s) {
			ok = !not
		}
	}
	return ok
}

// pattern turns a filter into a regular expression: * stays within a level,
// ** crosses levels, and ?, + and [] work on the character before.
func pattern(p string) string {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch c := p[i]; c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				i++
				if i+1 < len(p) && p[i+1] == '/' && (i == 1 || p[i-2] == '/') {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?', '+':
			if i == 0 {
				b.WriteString(regexp.QuoteMeta(string(c)))
			} else {
				b.WriteByte(c)
			}
		case '[':
			j := strings.IndexByte(p[i:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			b.WriteString(strings.ReplaceAll(p[i:i+j+1], `\`, `\\`))
			i += j
		case '\\':
			if i+1 < len(p) {
				i++
				b.WriteString(regexp.QuoteMeta(p[i : i+1]))
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String() + "$"
}

var cronNames = [5]map[string]int{3: {"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6, "JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12}, 4: {"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6}}

func cronSet(s string, i int) (uint64, bool, error) {
	lo, hi := []int{0, 0, 1, 1, 0}[i], []int{59, 23, 31, 12, 6}[i]
	num := func(s string) (int, error) {
		if n, ok := cronNames[i][strings.ToUpper(s)]; ok {
			return n, nil
		}
		n, err := strconv.Atoi(s)
		if i == 4 && n == 7 {
			n = 0
		}
		if err != nil || n < lo || n > hi {
			return 0, fmt.Errorf("%q can't stand in a cron line there", s)
		}
		return n, nil
	}
	set := uint64(0)
	for _, p := range strings.Split(s, ",") {
		r, step, has := strings.Cut(p, "/")
		n := 1
		if has {
			var err error
			if n, err = strconv.Atoi(step); err != nil || n < 1 {
				return 0, false, fmt.Errorf("%q can't stand in a cron line", p)
			}
		}
		a, b := lo, hi
		if r != "*" {
			f, t, span := strings.Cut(r, "-")
			var err error
			if a, err = num(f); err != nil {
				return 0, false, err
			}
			if b = a; span {
				if b, err = num(t); err != nil {
					return 0, false, err
				}
				if i == 4 && b == 0 {
					set |= 1
					b = 6
				}
				if b < a {
					return 0, false, fmt.Errorf("%q runs backwards", r)
				}
			} else if has {
				b = hi
			}
		}
		for x := a; x <= b; x += n {
			set |= 1 << x
		}
	}
	return set, strings.HasPrefix(s, "*"), nil
}

// Next gives the next time a cron line is due.
func (c Cron) Next(after time.Time) (time.Time, error) {
	f := strings.Fields(c.Expr)
	if len(f) != 5 {
		return time.Time{}, fmt.Errorf("the cron line %q needs five parts: minute, hour, day, month, weekday", c.Expr)
	}
	loc := time.UTC
	if c.Zone != "" {
		l, err := time.LoadLocation(c.Zone)
		if err != nil {
			return time.Time{}, fmt.Errorf("there is no time zone %q", c.Zone)
		}
		loc = l
	}
	var set [5]uint64
	var any [5]bool
	for i, s := range f {
		var err error
		if set[i], any[i], err = cronSet(s, i); err != nil {
			return time.Time{}, err
		}
	}
	has := func(i, v int) bool { return set[i]&(1<<v) != 0 }
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	for limit := t.AddDate(5, 0, 0); t.Before(limit); {
		day := has(2, t.Day()) && has(4, int(t.Weekday()))
		if !any[2] && !any[4] {
			day = has(2, t.Day()) || has(4, int(t.Weekday()))
		}
		if !has(3, int(t.Month())) || !day {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !has(1, t.Hour()) {
			// Walk in real time, as the hour may not exist or come twice.
			h, d := t.Hour(), t.Day()
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
			if t.Day() == d && t.Hour() == h+2 && has(1, h+1) {
				return t, nil // the clock jumped over the hour
			}
			continue
		}
		if !has(0, t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t, nil
	}
	return time.Time{}, errors.New("that cron line never comes due")
}

// Matrix works out the jobs of a matrix. The order is that of the names in the
// file.
func Matrix(v any, order []string) ([]map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("the matrix has to be an object")
	}
	list := func(k string) ([]map[string]any, error) {
		if m[k] == nil {
			return nil, nil
		}
		l, ok := m[k].([]any)
		if !ok {
			return nil, fmt.Errorf("%s has to be a list", k)
		}
		var out []map[string]any
		for _, x := range l {
			o, ok := x.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s has to be a list of objects", k)
			}
			out = append(out, o)
		}
		return out, nil
	}
	inc, err := list("include")
	if err != nil {
		return nil, err
	}
	exc, err := list("exclude")
	if err != nil {
		return nil, err
	}
	out := []map[string]any{{}}
	axes := map[string]bool{}
	names := slices.DeleteFunc(slices.Clone(order), func(k string) bool { return m[k] == nil })
	for _, k := range append(names, Keys(m)...) {
		if k == "include" || k == "exclude" || axes[k] {
			continue
		}
		l, ok := m[k].([]any)
		if !ok {
			return nil, fmt.Errorf("%q in the matrix has to be a list", k)
		}
		axes[k] = true
		var next []map[string]any
		for _, o := range out {
			for _, x := range l {
				c := map[string]any{k: x}
				for a, b := range o {
					c[a] = b
				}
				next = append(next, c)
			}
		}
		if out = next; len(out) > 1024 {
			return nil, errors.New("a matrix can make 256 jobs at most")
		}
	}
	if len(axes) == 0 {
		out = nil
	}
	out = slices.DeleteFunc(out, func(o map[string]any) bool {
		return slices.ContainsFunc(exc, func(e map[string]any) bool {
			for k, v := range e {
				if !covers(o[k], v) {
					return false
				}
			}
			return true
		})
	})
	base := len(out)
	for _, i := range inc {
		used := false
		for _, o := range out[:base] {
			fits := true
			for k, v := range i {
				if axes[k] && !same(o[k], v) {
					fits = false
				}
			}
			if fits {
				used = true
				for k, v := range i {
					o[k] = v
				}
			}
		}
		if !used {
			c := map[string]any{}
			for k, v := range i {
				c[k] = v
			}
			out = append(out, c)
		}
	}
	if len(out) > 256 {
		return nil, errors.New("a matrix can make 256 jobs at most")
	}
	return out, nil
}

// covers reports whether an exclude value fits: an object may name some of
// the fields only.
func covers(have, want any) bool {
	w, ok := want.(map[string]any)
	h, ok2 := have.(map[string]any)
	if !ok || !ok2 {
		return same(have, want)
	}
	for k, v := range w {
		if !covers(h[k], v) {
			return false
		}
	}
	return true
}

func same(a, b any) bool {
	switch x := a.(type) {
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !same(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k := range x {
			if !same(x[k], y[k]) {
				return false
			}
		}
		return true
	case string:
		y, ok := b.(string)
		return ok && x == y
	}
	switch b.(type) {
	case []any, map[string]any, string:
		return false
	}
	return a == b
}

// MatrixName is what stands in brackets behind the name of a job.
func MatrixName(order []string, m map[string]any) string {
	var l []string
	add := func(v any) {
		if s := leafs(v); s != "" {
			l = append(l, s)
		}
	}
	done := map[string]bool{}
	for _, k := range order {
		if v, ok := m[k]; ok {
			add(v)
			done[k] = true
		}
	}
	for _, k := range Keys(m) {
		if !done[k] {
			add(m[k])
		}
	}
	return strings.Join(l, ", ")
}

func leafs(v any) string {
	switch v := v.(type) {
	case map[string]any:
		var l []string
		for _, k := range Keys(v) {
			if s := leafs(v[k]); s != "" {
				l = append(l, s)
			}
		}
		return strings.Join(l, ", ")
	case []any:
		var l []string
		for _, x := range v {
			if s := leafs(x); s != "" {
				l = append(l, s)
			}
		}
		return strings.Join(l, ", ")
	}
	return Text(v)
}
