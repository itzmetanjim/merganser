package markup

import (
	"context"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestMarkdown(t *testing.T) {
	s := testkit.Service(t)
	d, err := demo.Fill(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	m := &Renderer{s}
	ctx := core.As(context.Background(), d.People["mira"])
	head, _ := s.Git(d.Tidepool).Branch("main")
	khead, _ := s.Git(d.Kelp).Branch("main")
	in := Options{Repo: d.Tidepool, Breaks: true}
	file := Options{Repo: d.Tidepool, Rev: "main", Dir: "docs"}
	for _, c := range []struct {
		o         Options
		src, want string
	}{
		{in, "# Hi `there`", `<h1 id="user-content-hi-there"><a class="anchor" href="#hi-there" aria-label="Link to this heading"></a>Hi <code>there</code></h1>`},
		{in, "see #3, not #999", `<p>see <a class="ref" href="/harbor/tidepool/issues/3" title="Correct for the nodal cycle">#3</a>, not #999</p>`},
		{in, "harbor/tidepool#9 and GH-9", `<a class="ref" href="/harbor/tidepool/pull/9" title="Keep the last high water of the day">harbor/tidepool#9</a> and <a class="ref" href="/harbor/tidepool/pull/9" title="Keep the last high water of the day">GH-9</a>`},
		{in, "@jonas and @nobody, mail a@jonas.example", `<a class="mention" href="/jonas">@jonas</a> and @nobody, mail <a href="mailto:a@jonas.example">a@jonas.example</a>`},
		{in, "@harbor/data", `<a class="mention" href="/orgs/harbor/teams/data">@harbor/data</a>`},
		{in, head[:9] + " and harbor/kelp@" + khead, `<a class="ref" href="/harbor/tidepool/commit/` + head},
		{in, "harbor/kelp@" + khead, `/harbor/kelp/commit/` + khead + `" title="Fit constituents with least squares">harbor/kelp@<code>` + khead[:7] + `</code></a>`},
		{in, s.Cfg.Instance.URL + "/harbor/tidepool/issues/2", `>#2</a>`},
		{in, "`#3 @jonas`", `<code>#3 @jonas</code>`},
		{in, "a\nb :tada:", "a<br>\nb 🎉"},
		{file, "a\nb", "a\nb"},
		{file, "[x](../LICENSE) ![i](a.png) [y](/tide.go#L3)", `<a href="/harbor/tidepool/blob/main/LICENSE">x</a> <img src="/harbor/tidepool/raw/main/docs/a.png" alt="i" loading="lazy"> <a href="/harbor/tidepool/blob/main/tide.go#L3">y</a>`},
		{Options{Repo: d.Tidepool, Rev: "main"}, "[i](../../issues)", `<a href="/harbor/tidepool/issues">i</a>`},
		{in, "> [!WARNING]\n> Mind *this*", `<div class="alert alert-warning"><p class="alert-title">Warning</p>` + "\n<p>Mind <em>this</em></p>"},
		{in, "- [x] a\n- [ ] b", `<input type="checkbox" disabled="" checked="" data-task="0" aria-label="Task">`},
		{in, "$a_1^2$ costs $5 and $6", `<span class="math">a_1^2</span> costs $5 and $6`},
		{in, "$$\nx < y\n$$", `<span class="math math-block">x &lt; y</span>`},
		{in, "```go\nfunc main() {}\n```", `<div class="hl" data-lang="go"><pre><code><span class="k">func</span> <span class="f">main</span>() {}`},
		{Options{Repo: d.Tidepool, Old: []string{"old <b>"}}, "```suggestion\nnew #3\n```", `<div class="suggestion"><div class="old">old &lt;b&gt;</div><div class="new">new #3</div></div>`},
		{in, "```mermaid\ngraph TD\n```", `<pre class="mermaid">graph TD`},
		{in, "<script>alert(1)</script><img src=x onerror=alert(1)><a href='javascript:alert(1)'>x</a>", `<img src="x" loading="lazy">`},
		{in, "<details><summary>More</summary>\n\nText\n</details>", "<details><summary>More</summary>\n<p>Text</p>"},
		{Options{Repo: d.Tidepool, Wiki: true}, "[[The data]] [[here|The data]]", `<a href="/harbor/tidepool/wiki/The-data">The data</a> <a href="/harbor/tidepool/wiki/The-data">here</a>`},
		{in, "one[^1]\n\n[^1]: two", `<sup id="fnref:1"><a href="#fn:1" class="footnote-ref" role="doc-noteref">1</a></sup>`},
		{in, "| a |\n| --: |\n| #3 |", `<td style="text-align: right"><a class="ref"`},
	} {
		got := string(m.Markdown(ctx, c.src, c.o))
		if !strings.Contains(got, c.want) {
			t.Errorf("%q\n got %s\nwant %s", c.src, got, c.want)
		}
		if strings.Contains(got, "alert(1)") {
			t.Errorf("%q isn't safe: %s", c.src, got)
		}
	}
	if got := Title("Fix `a<b` & :bug:"); got != "Fix <code>a&lt;b</code> &amp; 🐛" {
		t.Errorf("title: %s", got)
	}
	if got, ok := Tick("- [ ] a\n  - [ ] b\n- [x] c", 1, true); !ok || got != "- [ ] a\n  - [x] b\n- [x] c" {
		t.Errorf("tick: %q", got)
	}
	if got := Excerpt("# A\n\nSome *text* with `code`.\n\n<b>x</b>", 100); got != "A Some text with code. x" {
		t.Errorf("excerpt: %q", got)
	}
}
