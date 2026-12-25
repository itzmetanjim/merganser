package markup

import (
	"html"
	"html/template"
	"path"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
)

// Lexer finds the language of a file, or nil.
func Lexer(name, lang string) chroma.Lexer {
	var l chroma.Lexer
	if lang != "" {
		l = lexers.Get(lang)
	}
	if l == nil && name != "" {
		l = lexers.Match(path.Base(name))
	}
	if l == nil {
		return nil
	}
	return chroma.Coalesce(l)
}

const most = 768 << 10 // longer texts stay plain

// Highlight colours a text and gives its lines.
func Highlight(name, lang, src string) []template.HTML {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.TrimSuffix(src, "\n")
	if l := Lexer(name, lang); l != nil && len(src) < most {
		if it, err := l.Tokenise(nil, src); err == nil {
			if out := lines(it.Tokens()); len(out) >= strings.Count(src, "\n")+1 {
				return out[:strings.Count(src, "\n")+1]
			}
		}
	}
	p := strings.Split(src, "\n")
	out := make([]template.HTML, len(p))
	for i, s := range p {
		out[i] = template.HTML(html.EscapeString(s))
	}
	return out
}

func lines(tokens []chroma.Token) []template.HTML {
	var out []template.HTML
	var b strings.Builder
	for _, t := range tokens {
		c := class(t.Type)
		for {
			s, rest, more := strings.Cut(t.Value, "\n")
			if s != "" {
				if c != "" {
					b.WriteString(`<span class="` + c + `">` + html.EscapeString(s) + "</span>")
				} else {
					b.WriteString(html.EscapeString(s))
				}
			}
			if !more {
				break
			}
			out = append(out, template.HTML(b.String()))
			b.Reset()
			t.Value = rest
		}
	}
	return append(out, template.HTML(b.String()))
}

// class names the few colours that code has.
func class(t chroma.TokenType) string {
	switch {
	case t.InCategory(chroma.Comment):
		if t == chroma.CommentPreproc || t == chroma.CommentPreprocFile {
			return "p"
		}
		return "c"
	case t.InSubCategory(chroma.LiteralString):
		if t == chroma.LiteralStringEscape || t == chroma.LiteralStringInterpol {
			return "e"
		}
		return "s"
	case t.InSubCategory(chroma.LiteralNumber):
		return "n"
	case t == chroma.KeywordType:
		return "t"
	case t == chroma.KeywordConstant:
		return "n"
	case t.InCategory(chroma.Keyword), t == chroma.OperatorWord:
		return "k"
	}
	switch t {
	case chroma.NameFunction, chroma.NameFunctionMagic:
		return "f"
	case chroma.NameClass, chroma.NameNamespace, chroma.NameException, chroma.NameBuiltin, chroma.NameBuiltinPseudo:
		return "t"
	case chroma.NameTag:
		return "g"
	case chroma.NameAttribute, chroma.NameProperty, chroma.NameDecorator:
		return "a"
	case chroma.NameVariable, chroma.NameVariableClass, chroma.NameVariableGlobal, chroma.NameVariableInstance, chroma.NameVariableMagic, chroma.NameConstant, chroma.NameEntity:
		return "v"
	case chroma.GenericDeleted:
		return "gd"
	case chroma.GenericInserted:
		return "gi"
	case chroma.GenericHeading, chroma.GenericSubheading:
		return "k"
	case chroma.GenericEmph:
		return "em"
	case chroma.GenericStrong:
		return "st"
	}
	return ""
}
