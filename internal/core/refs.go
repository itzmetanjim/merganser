package core

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// IssueRef is a mention of an issue in text.
type IssueRef struct {
	Owner, Repo string // empty for the same repository
	Number      int64
	Closes      bool
}

var (
	reCode    = regexp.MustCompile("(?s)```.*?(?:```|$)|~~~.*?(?:~~~|$)|`[^`\n]*`|<!--.*?(?:-->|$)")
	reRef     = regexp.MustCompile(`(?i)(?:\b(clos(?:e|es|ed)|fix(?:es|ed)?|resolv(?:e|es|ed)):?\s+)?(?:(?:^|[\s(\[{,;:"'])(?:([a-z0-9][a-z0-9-]*)/([a-z0-9._-]+))?#(\d{1,10})\b|(?:^|[\s(\[{])GH-(\d{1,10})\b|https?://[^\s/]+/([a-z0-9][a-z0-9-]*)/([a-z0-9._-]+)/(?:issues|pull)/(\d{1,10})\b)`)
	reKeyword = regexp.MustCompile(`(?i)\b(clos(?:e|es|ed)|fix(?:es|ed)?|resolv(?:e|es|ed)):?\s*$`)
	reMention = regexp.MustCompile(`(?:^|[^A-Za-z0-9_/@.` + "`" + `-])@([A-Za-z0-9][A-Za-z0-9-]*(?:/[A-Za-z0-9][A-Za-z0-9_-]*|\[bot\])?)`)
)

// FindRefs finds mentions of issues, with those that a merge closes marked.
func FindRefs(s string) []IssueRef {
	s = reCode.ReplaceAllStringFunc(s, func(c string) string { return strings.Repeat("\x01", 1) })
	var out []IssueRef
	for _, m := range reRef.FindAllStringSubmatchIndex(s, -1) {
		g := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return s[m[2*i]:m[2*i+1]]
		}
		r := IssueRef{Owner: g(2) + g(6), Repo: g(3) + g(7)}
		r.Number, _ = strconv.ParseInt(g(4)+g(5)+g(8), 10, 64)
		r.Closes = g(1) != "" || reKeyword.MatchString(s[max(0, m[0]-12):m[0]+min(1, m[1]-m[0])])
		if r.Number == 0 {
			continue
		}
		if i := slices.IndexFunc(out, func(o IssueRef) bool {
			return strings.EqualFold(o.Owner, r.Owner) && strings.EqualFold(o.Repo, r.Repo) && o.Number == r.Number
		}); i >= 0 {
			out[i].Closes = out[i].Closes || r.Closes
			continue
		}
		out = append(out, r)
	}
	return out
}

var reFar = regexp.MustCompile(`(?:^|[^A-Za-z0-9_/@.` + "`" + `-])@([A-Za-z0-9_][A-Za-z0-9_.-]*@[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::[0-9]+)?)`)

// FindFar lists the accounts on other servers that a text calls.
func FindFar(s string) []string {
	var out []string
	for _, m := range reFar.FindAllStringSubmatch(reCode.ReplaceAllString(s, "\x01"), -1) {
		if n := lower(m[1]); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// FindMentions finds the people and teams that text calls.
func FindMentions(s string) []string {
	s = reCode.ReplaceAllString(s, "\x01")
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), ">") {
			lines = append(lines, l) // people quoted in a reply aren't called again
		}
	}
	var out []string
	s = strings.Join(lines, "\n")
	for _, m := range reMention.FindAllStringSubmatchIndex(s, -1) {
		if strings.HasPrefix(s[m[1]:], "@") {
			continue // somebody on another server
		}
		if n := lower(s[m[2]:m[3]]); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
