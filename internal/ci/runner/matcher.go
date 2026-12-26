package runner

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// matcher finds problems in the output of tools.
type matcher struct {
	owner, severity string
	patterns        []pattern
	at              int
	found           map[string]string
	host            func(string) string
	root            string
}

type pattern struct {
	re     *regexp.Regexp
	groups map[string]int
	loop   bool
}

// matchFiles is how a stepLog reaches files that steps name.
type matchFiles struct {
	host func(string) string
	root string
}

func (l *stepLog) addMatcher(file string) {
	h := file
	if l.p.files.host != nil {
		h = l.p.files.host(file)
	}
	b, err := os.ReadFile(h)
	if err != nil {
		return
	}
	var f struct {
		ProblemMatcher []struct {
			Owner, Severity string
			Pattern         json.RawMessage
		}
	}
	if json.Unmarshal(b, &f) != nil {
		return
	}
	for _, x := range f.ProblemMatcher {
		var ps []map[string]any
		if json.Unmarshal(x.Pattern, &ps) != nil {
			var one map[string]any
			if json.Unmarshal(x.Pattern, &one) != nil {
				continue
			}
			ps = []map[string]any{one}
		}
		m := &matcher{owner: x.Owner, severity: x.Severity, found: map[string]string{}, host: l.p.files.host, root: l.p.files.root}
		for _, p := range ps {
			s, _ := p["regexp"].(string)
			re, err := regexp.Compile(s)
			if err != nil {
				m = nil // it needs something that Go's expressions don't have
				break
			}
			g := map[string]int{}
			for k, v := range p {
				if n, ok := v.(float64); ok {
					g[k] = int(n)
				}
			}
			loop, _ := p["loop"].(bool)
			m.patterns = append(m.patterns, pattern{re, g, loop})
		}
		if m != nil && len(m.patterns) > 0 {
			l.p.mu.Lock()
			l.p.matchers = append(l.p.matchers, m)
			l.p.mu.Unlock()
		}
	}
}

func (l *stepLog) match(s string) {
	l.p.mu.Lock()
	ms := l.p.matchers
	l.p.mu.Unlock()
	if len(ms) == 0 {
		return
	}
	s = reColor.ReplaceAllString(s, "")
	for _, m := range ms {
		if n, ok := m.line(s); ok {
			n.Step = l.st.Number
			l.p.note(n)
		}
	}
}

var reColor = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")

func (m *matcher) line(s string) (Note, bool) {
	p := m.patterns[m.at]
	x := p.re.FindStringSubmatch(s)
	if x == nil {
		looping := m.at == len(m.patterns)-1 && p.loop
		m.at = 0
		if looping || len(m.patterns) > 1 {
			m.found = map[string]string{}
		}
		return Note{}, false
	}
	if m.at == 0 {
		m.found = map[string]string{}
	}
	for k, i := range p.groups {
		if i < len(x) {
			m.found[k] = x[i]
		}
	}
	if m.at < len(m.patterns)-1 {
		m.at++
		return Note{}, false
	}
	if !p.loop {
		m.at = 0
	}
	n := Note{Message: m.found["message"], File: m.found["file"]}
	n.Line, _ = strconv.Atoi(m.found["line"])
	n.Col, _ = strconv.Atoi(m.found["column"])
	n.End, _ = strconv.Atoi(m.found["endLine"])
	n.EndCol, _ = strconv.Atoi(m.found["endColumn"])
	if c := m.found["code"]; c != "" {
		n.Title = c
	}
	switch strings.ToLower(or(m.found["severity"], m.severity)) {
	case "warning":
		n.Level = "warning"
	case "notice", "info":
		n.Level = "notice"
	default:
		n.Level = "failure"
	}
	n.File = path.Clean(strings.TrimPrefix(strings.TrimPrefix(n.File, m.root), "/"))
	return n, n.Message != ""
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
