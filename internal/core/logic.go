package core

import (
	"context"
	"strings"
)

// Searches with AND, OR, NOT and parentheses.

type logic struct {
	op   string   // and, or, not, words
	kids []*logic // of and, or, not
	text []string // of words
}

// logicTokens splits a search into words, parentheses and operators. A
// parenthesis inside a word, as in f(x), belongs to the word.
func logicTokens(s string) ([]string, bool) {
	var out []string
	open, special := 0, false
	for _, w := range splitQuery(s) {
		for strings.HasPrefix(w, "(") {
			out, w, open, special = append(out, "("), w[1:], open+1, true
		}
		end := 0
		for strings.HasSuffix(w, ")") && open-end > 0 && strings.Count(w, "(") < strings.Count(w, ")") {
			w, end = w[:len(w)-1], end+1
		}
		if w != "" {
			out = append(out, w)
			special = special || w == "OR" || w == "NOT"
		}
		for range end {
			out = append(out, ")")
		}
		open -= end
	}
	return out, special && open == 0
}

type logicParser struct {
	l     []string
	depth int
}

func (p *logicParser) peek() string {
	if len(p.l) == 0 {
		return ""
	}
	return p.l[0]
}

func (p *logicParser) or() *logic {
	n := &logic{op: "or", kids: []*logic{p.and()}}
	for p.peek() == "OR" {
		p.l = p.l[1:]
		n.kids = append(n.kids, p.and())
	}
	if len(n.kids) == 1 {
		return n.kids[0]
	}
	return n
}

func (p *logicParser) and() *logic {
	n := &logic{op: "and"}
	words := &logic{op: "words"}
	put := func(k *logic) {
		// Plain words in parentheses need none.
		if k.op == "words" {
			words.text = append(words.text, k.text...)
		} else if k.op == "and" {
			for _, x := range k.kids {
				if x.op == "words" {
					words.text = append(words.text, x.text...)
				} else {
					n.kids = append(n.kids, x)
				}
			}
		} else {
			n.kids = append(n.kids, k)
		}
	}
	for len(p.l) > 0 {
		switch t := p.peek(); t {
		case ")", "OR":
			goto done
		case "AND":
			p.l = p.l[1:]
		default:
			put(p.item())
		}
	}
done:
	if len(n.kids) == 0 {
		return words
	}
	if len(words.text) > 0 {
		n.kids = append(n.kids, words)
	}
	return n
}

func (p *logicParser) item() *logic {
	t := p.l[0]
	p.l = p.l[1:]
	switch t {
	case "(":
		if p.depth++; p.depth > 20 {
			return &logic{op: "words"}
		}
		x := p.or()
		if p.peek() == ")" {
			p.l = p.l[1:]
		}
		p.depth--
		return x
	case "NOT":
		if p.peek() == "" || p.peek() == ")" {
			return &logic{op: "words"}
		}
		return &logic{op: "not", kids: []*logic{p.item()}}
	}
	return &logic{op: "words", text: []string{t}}
}

// IssueSearch turns a search as people type it into a filter.
func (a *Service) IssueSearch(ctx context.Context, s string, repo int64) (IssueFilter, error) {
	l, special := logicTokens(s)
	if !special {
		return a.plainSearch(ctx, s, repo)
	}
	x := (&logicParser{l: l}).or()
	words := ""
	var rest []*logic
	switch x.op {
	case "words":
		words = strings.Join(x.text, " ")
	case "and":
		for _, k := range x.kids {
			if k.op == "words" {
				words = strings.Join(k.text, " ")
			} else {
				rest = append(rest, k)
			}
		}
	default:
		rest = []*logic{x}
	}
	f, err := a.plainSearch(ctx, words, repo)
	if err != nil {
		return f, err
	}
	for _, k := range rest {
		c, args, err := a.logicWhere(ctx, k)
		if err != nil {
			return f, err
		}
		if f.Where != "" {
			f.Where += " AND "
		}
		f.Where += c
		f.Args = append(f.Args, args...)
	}
	return f, nil
}

func (a *Service) logicWhere(ctx context.Context, x *logic) (string, []any, error) {
	if x.op == "words" {
		f, err := a.plainSearch(ctx, strings.Join(x.text, " "), 0)
		if err != nil {
			return "", nil, err
		}
		f.All = true
		q, args := a.issueQuery(ctx, f)
		return "(" + strings.TrimPrefix(q, "WHERE ") + ")", args, nil
	}
	var parts []string
	var args []any
	for _, k := range x.kids {
		c, b, err := a.logicWhere(ctx, k)
		if err != nil {
			return "", nil, err
		}
		parts, args = append(parts, c), append(args, b...)
	}
	if x.op == "not" {
		return "NOT " + parts[0], args, nil
	}
	return "(" + strings.Join(parts, map[string]string{"and": " AND ", "or": " OR "}[x.op]) + ")", args, nil
}
