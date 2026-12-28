package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// Elements without an end, and those whose end may be left out.
var (
	voidTags  = strings.Fields("area base br col embed hr img input link meta source track wbr")
	looseTags = strings.Fields("li dt dd p tr td th tbody thead tfoot option optgroup colgroup")
	blockTags = strings.Fields("address article aside blockquote details dialog div dl fieldset figure footer form h1 h2 h3 h4 h5 h6 header hr main nav ol p pre section table ul")
)

// misshapen finds what a browser would quietly put together in another way
// than it was written: ends without a start, blocks inside a paragraph, and
// buttons whose value never arrives because a field of the same name is read
// first.
func misshapen(page string) (out []string) {
	say := func(format string, a ...any) {
		if s := fmt.Sprintf(format, a...); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	type form struct{ fields, buttons map[string]bool }
	var stack []string
	var forms []*form
	z := xhtml.NewTokenizer(strings.NewReader(page))
	for {
		k := z.Next()
		if k == xhtml.ErrorToken {
			break
		}
		x := z.Token()
		attr := func(n string) string {
			for _, a := range x.Attr {
				if a.Key == n {
					return a.Val
				}
			}
			return ""
		}
		switch k {
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			if slices.Contains(blockTags, x.Data) && slices.Contains(stack, "p") {
				say("<%s> inside <p>, near %q", x.Data, attr("class")+attr("action"))
				stack = stack[:slices.Index(stack, "p")]
			}
			if x.Data == "form" {
				if slices.Contains(stack, "form") {
					say("a form inside a form: %s", attr("action"))
				}
				forms = append(forms, &form{map[string]bool{}, map[string]bool{}})
			}
			if n := attr("name"); n != "" && slices.Contains(stack, "form") && attr("form") == "" {
				f := forms[len(forms)-1]
				switch {
				case x.Data == "button" && attr("type") != "button":
					if f.buttons[n] = true; f.fields[n] {
						say("the button %s=%s comes after a field with that name", n, attr("value"))
					}
				case x.Data == "input" || x.Data == "select" || x.Data == "textarea":
					f.fields[n] = true
				}
			}
			if !slices.Contains(voidTags, x.Data) && k == xhtml.StartTagToken {
				stack = append(stack, x.Data)
			}
		case xhtml.EndTagToken:
			i := len(stack) - 1
			for i >= 0 && stack[i] != x.Data && slices.Contains(looseTags, stack[i]) {
				i--
			}
			if i < 0 || stack[i] != x.Data {
				in := ""
				if len(stack) > 0 {
					in = stack[len(stack)-1]
				}
				say("</%s> doesn't end the <%s> it is in", x.Data, in)
				if j := slices.Index(stack, x.Data); j < 0 {
					continue
				}
				for i = len(stack) - 1; stack[i] != x.Data; i-- {
				}
			}
			stack = stack[:i]
		}
	}
	return out
}

func TestMisshapen(t *testing.T) {
	for page, want := range map[string]string{
		`<div><p>a<ul><li>b<li>c</ul></p></div>`: "<ul> inside <p>",
		`<section><div>Nobody.</p></section>`:    "</p> doesn't end the <div>",
		`<form><input type="radio" name="event" value="A"><button name="event" value="B">x</button></form>`:                       "the button event=B",
		`<div><p>a</p><form><input name="a"><button name="b">x</button></form><form><button name="a">x</button></form><br></div>`: "",
	} {
		if got := strings.Join(misshapen(page), "; "); !strings.HasPrefix(got, want) || want == "" && got != "" {
			t.Errorf("%s: %q, want %q", page, got, want)
		}
	}
}

// TestPagesOnDisk looks at pages that were kept elsewhere: FORGE_PAGES names
// their directory.
func TestPagesOnDisk(t *testing.T) {
	l, _ := filepath.Glob(filepath.Join(os.Getenv("FORGE_PAGES"), "*.html"))
	if os.Getenv("FORGE_PAGES") == "" || len(l) == 0 {
		t.Skip("no pages")
	}
	for _, f := range l {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range misshapen(string(b)) {
			t.Errorf("%s: %s", filepath.Base(f), m)
		}
	}
}
