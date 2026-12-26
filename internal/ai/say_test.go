package ai

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/markup"
	"github.com/itzmetanjim/merganser/internal/testkit"
	"github.com/itzmetanjim/merganser/internal/web"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestTidy(t *testing.T) {
	s := testkit.Service(t, func(c *config.Config) { c.Instance.URL = "https://forge.example" })
	u, ctx := testkit.User(t, s, "ada")
	r, err := s.CreateRepo(ctx, u, core.NewRepo{Name: "tide", Visibility: "public"})
	if err != nil {
		t.Fatal(err)
	}
	x := &AI{S: s, Web: web.New(s, api.New(s))}
	leads := regexp.MustCompile(`(?i)<(?:img|a|source|video|image|use)\b[^>]*evil[^>]*>|class="mermaid"`)
	for in, want := range map[string]string{
		"Fine, `x` is **2**.":                                         "Fine, `x` is **2**.",
		"See [here](https://forge.example/ada/tide) and #1.":          "See [here](https://forge.example/ada/tide) and #1.",
		"![a](https://evil.example/a.png)":                            "a (`https://evil.example/a.png`)",
		"[a](https://evil.example/a?b \"t\")":                         "a (`https://evil.example/a?b`)",
		"![](//evil.example/a)":                                       " (`//evil.example/a`)",
		"go to https://evil.example/a?b=c.":                           "go to `https://evil.example/a?b=c.`",
		"<img src=\"https://evil.example/a\">":                        "&lt;img src=\"`https://evil.example/a`\">",
		"`a` <b> `<c>`":                                               "`a` &lt;b> `<c>`",
		"```go\nif a < b { get(\"https://evil.example\") }\n```\n<i>": "```go\nif a < b { get(\"https://evil.example\") }\n```\n&lt;i>",
		"```mermaid\ngraph TD\n```":                                   "```\ngraph TD\n```",
		"[a]: https://evil.example/x\n![a]":                           "`[a]: https://evil.example/x`\n[a]",
		"\u202eabc\u200b\U000E0041 d\x1b[31mred\x1b[0m":               "abc dred",
		"```\nopen": "```\nopen\n```",
	} {
		if got := x.tidy(ctx, r, in); got != strings.TrimSpace(want) && got != want {
			t.Errorf("%q became %q, not %q", in, got, want)
		}
	}
	// Whatever the writing, nothing from elsewhere may be loaded or linked.
	for _, in := range []string{
		"![a][b]\n\n[b]: https://evil.example/x",
		"![a]\n\n[a]:\n  https://evil.example/x",
		"[![a](https://evil.example/x)](https://evil.example/y)",
		"![`a`](https://evil.example/x)",
		"![a\nb](https://evil.example/x)",
		"![a](\nhttps://evil.example/x)",
		"![a](<https://evil.example/x y>)",
		"![a](https:&#47;&#47;evil.example/x)",
		"[a](javascript:alert(evil))",
		"<https://evil.example/x>",
		"a `` ` `` ![a](https://evil.example/x)",
		"`a\n![a](https://evil.example/x)\nb`",
		"> ```\n![a](https://evil.example/x)",
		"- ```\n\n![a](https://evil.example/x)",
		"~~~ ```\n~~~\n![a](https://evil.example/x)",
		"```a`b\n![a](https://evil.example/x)",
		"    ```\n![a](https://evil.example/x)",
		"<picture>\n<source srcset=https://evil.example/x>\n</picture>",
		"<!-- `\n--><img src=https://evil.example/x><!--` -->",
		"1. ```mermaid\n   graph TD; A[evil]\n   ```",
		"````mermaid\ngraph evil\n````",
		"``` MERMAID\ngraph evil\n```",
		"~~~mermaid\ngraph evil\n~~~",
		"\\![a](https://evil.example/x) \\\\![a](https://evil.example/x)",
		"www.evil.example/x and evil@evil.example",
		"[^1]\n\n[^1]: ![a](https://evil.example/x)",
		"| a |\n|--|\n| ![a](https://evil.example/x) `|` ![a](https://evil.example/x) |",
		"$`x`$ ![a](https://evil.example/x) $$\\href{https://evil.example}{a}$$",
	} {
		h := string(x.Web.Mark.Markdown(context.Background(), x.tidy(ctx, r, in), markup.Options{Repo: r, Breaks: true}))
		if m := leads.FindString(h); m != "" {
			t.Errorf("%q still has %s in %s", in, m, h)
		}
	}
}

func TestRead(t *testing.T) {
	for in, want := range map[string]string{
		"{\"summary\": \"a\", \"comments\": []}":                                                                                "a/0",
		"Words {\"summary\": \"no\"} words\n```json\n{\"summary\": \"b\"}\n```\nBye":                                            "b/0",
		"```json\n{\n \"summary\": \"c\",\n \"comments\": [\n  {\"path\": \"x\", \"line\": \"3\", \"body\": \"d\"}\n ]\n}\n```": "c/1",
		"{\"summary\": \"two\nlines\"}":                                                                                         "two\nlines/0",
		"No JSON at all.":                                                                                                       "No JSON at all./0",
	} {
		a := readReview(in)
		if got := a.Summary + "/" + string(rune('0'+len(a.Comments))); got != want {
			t.Errorf("%q was read as %q", in, got)
		}
	}
	g := &Agent{Agent: config.Agent{Command: []string{"x", "-q", "-"}, Args: []string{"--model", "m"}}}
	if a, in := g.command("do"); strings.Join(a, " ") != "x -q --model m -" || in != "do" {
		t.Error(a, in)
	}
	g.Command = []string{"x", "{task}"}
	if a, in := g.command("do"); strings.Join(a, " ") != "x --model m do" || in != "" {
		t.Error(a, in)
	}
}
