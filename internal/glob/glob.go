// Package glob matches the patterns used for branches, paths and code owners.
package glob

import (
	"regexp"
	"strings"
	"sync"
)

var cache sync.Map

// Match reports whether s matches a pattern. * stays inside one path segment,
// ** crosses them, and ?, [set] and {a,b} work as in a shell.
func Match(pattern, s string) bool {
	if pattern == s {
		return true
	}
	re, ok := cache.Load(pattern)
	if !ok {
		re = regexp.MustCompile("^" + toRegexp(pattern) + "$")
		cache.Store(pattern, re)
	}
	return re.(*regexp.Regexp).MatchString(s)
}

func toRegexp(p string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(p); i++ {
		switch c := p[i]; c {
		case '*':
			if strings.HasPrefix(p[i:], "**/") {
				b.WriteString("(?:.*/)?")
				i += 2
			} else if strings.HasPrefix(p[i:], "**") {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			j := strings.IndexByte(p[i+1:], ']')
			if j <= 0 || strings.Contains(p[i+1:i+1+j], "[") {
				b.WriteString(`\[`)
				continue
			}
			set := p[i+1 : i+1+j]
			if set[0] == '!' {
				set = "^" + set[1:]
			}
			set = strings.ReplaceAll(set, `\`, `\\`)
			if _, err := regexp.Compile("[" + set + "]"); err != nil {
				b.WriteString(`\[`)
				continue
			}
			b.WriteString("[" + set + "]")
			i += j + 1
		case '{':
			if strings.IndexByte(p[i:], '}') < 0 {
				b.WriteString(`\{`)
				continue
			}
			b.WriteString("(?:")
			depth++
		case '}':
			if depth == 0 {
				b.WriteString(`\}`)
				continue
			}
			b.WriteString(")")
			depth--
		case ',':
			if depth > 0 {
				b.WriteString("|")
			} else {
				b.WriteString(",")
			}
		case '\\':
			if i+1 < len(p) {
				i++
				b.WriteString(regexp.QuoteMeta(p[i : i+1]))
			}
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	for ; depth > 0; depth-- {
		b.WriteString(")")
	}
	return b.String()
}

// Path matches as a line of .gitignore or CODEOWNERS does: a pattern without a
// slash matches at any depth, a leading slash ties it to the root, and a
// directory matches everything inside it.
func Path(pattern, p string) bool {
	dir := strings.HasSuffix(pattern, "/")
	pattern = strings.TrimSuffix(pattern, "/")
	if rest, ok := strings.CutPrefix(pattern, "/"); ok {
		pattern = rest
	} else if !strings.Contains(pattern, "/") {
		pattern = "**/" + pattern
	}
	if !dir && Match(pattern, p) {
		return true
	}
	// A star at the end of a path, as in docs/*, doesn't reach deeper.
	if !dir && strings.HasSuffix(pattern, "/*") && !strings.HasSuffix(pattern, "**/*") {
		return false
	}
	return Match(pattern+"/**", p)
}
