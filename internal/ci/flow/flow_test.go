package flow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func env() *Env {
	c := map[string]any{
		"github": map[string]any{"ref": "refs/heads/main", "event": map[string]any{"issue": map[string]any{"labels": []any{map[string]any{"name": "bug"}, map[string]any{"name": "sea"}}, "number": 7.0}}},
		"env":    map[string]any{"Name": "tide"},
		"fruits": []any{map[string]any{"name": "apple", "n": 1.0}, map[string]any{"name": "pear"}},
	}
	ok := func(b bool) func() bool { return func() bool { return b } }
	return &Env{Context: func(n string) (any, bool) { v, ok := c[n]; return v, ok }, Status: map[string]func() bool{"success": ok(true), "failure": ok(false), "always": ok(true), "cancelled": ok(false)}}
}

func TestExpressions(t *testing.T) {
	for in, want := range map[string]string{
		`1`: `1`, `-9.2`: `-9.2`, `0xff`: `255`, `0o17`: `15`, `-2.99e-2`: `-0.0299`, `null`: `null`, `'It''s'`: `"It's"`,
		`1 == '1'`: `true`, `'a' == 'A'`: `true`, `null == 0`: `true`, `'' == 0`: `true`, `true == 1`: `true`, `'x' == 1`: `false`, `'x' != 1`: `true`,
		`2 > 10`: `false`, `'2' > '10'`: `true`, `!true || 1 < 2 && 'b' >= 'A'`: `true`, `!!'x'`: `true`,
		`github.ref == 'refs/heads/main' && 'yes' || 'no'`: `"yes"`, `false && 'yes' || 'no'`: `"no"`,
		`GitHub.Event.issue.number`: `7`, `github['event']['issue'].number + `: `error`, `github.nothing.at.all`: `null`,
		`github.event.issue.labels.*.name`: `["bug","sea"]`, `contains(github.event.issue.labels.*.name, 'SEA')`: `true`, `fruits[0].name`: `"apple"`, `fruits.*.n`: `[1]`, `fruits[5]`: `null`,
		`env.name`: `"tide"`, `contains('Hello world', 'LLO')`: `true`, `startsWith('abc','AB')`: `true`, `endsWith('abc','BC')`: `true`,
		`format('{{Hello {0} {1}}}', 'a', 2)`: `"{Hello a 2}"`, `join(fruits.*.name, ', ')`: `"apple, pear"`, `fromJSON('[1,2]')[1]`: `2`, `toJSON(fromJSON('{"a":[1]}'))`: `"{\n  \"a\": [\n    1\n  ]\n}"`,
		`case(false, 'a', true, 'b', 'c')`: `"b"`, `case(false, 'a', 'c')`: `"c"`, `case(1, 'a', 'c')`: `error`, `success()`: `true`,
		`unknown.x`: `error`, `foo()`: `error`, `"x"`: `error`, `1 +`: `error`, `(1`: `error`, `contains('a')`: `error`, `NaN < 1`: `false`,
	} {
		got := "error"
		x, err := Parse(in)
		if err == nil {
			var v any
			if v, err = x.Eval(env()); err == nil {
				b, _ := json.Marshal(v)
				got = string(b)
			}
		}
		if got != want {
			t.Errorf("%s gave %s (%v), not %s", in, got, err, want)
		}
	}
}

func TestTexts(t *testing.T) {
	for in, want := range map[string]string{"a ${{ 1 }} b ${{ '}}' }}": "a 1 b }}", "plain": "plain", "${{ null }}x": "x", "${{ fruits }}!": "Array!"} {
		if got, err := Fill(in, env()); got != want || err != nil {
			t.Errorf("%q gave %q %v", in, got, err)
		}
	}
	bad := env()
	bad.Status["success"] = func() bool { return false }
	bad.Status["failure"] = func() bool { return true }
	for in, want := range map[string][2]bool{"": {true, false}, "true": {true, false}, "always()": {true, true}, "failure() && github.ref != ''": {false, true}, "${{ !cancelled() }}": {true, true}, "${{ github.ref }} == 'x'": {true, false}, "github.ref == 'x'": {false, false}} {
		a, e1 := If(in, env())
		b, e2 := If(in, bad)
		if a != want[0] || b != want[1] || e1 != nil || e2 != nil {
			t.Errorf("if: %q gave %v %v (%v %v)", in, a, b, e1, e2)
		}
	}
}

func TestPatterns(t *testing.T) {
	for _, x := range []struct {
		p       string
		yes, no string
	}{
		{"feature/*", "feature/my-branch feature/your-branch", "feature/a/b main"},
		{"feature/**", "feature/beta-a/my-branch feature/x", "feature"},
		{"main", "main", "maint"},
		{"*", "main releases", "all/the/branches"},
		{"**", "all/the/branches every/tag", ""},
		{"*feature", "mona-feature feature ver-10-feature", "feature/x"},
		{"v2*", "v2 v2.0 v2.9", "v1"},
		{"v[12].[0-9]+.[0-9]+", "v1.10.1 v2.0.0", "v3.0.0 v1.1"},
		{"*.jsx?", "page.js page.jsx", "page.ts"},
		{"**.js", "index.js js/index.js src/js/app.js", "a.jsx"},
		{"docs/**/*.md", "docs/README.md docs/mona/hello-world.md docs/a/markdown/file.md", "README.md"},
		{"**/README.md", "README.md js/README.md", "xREADME.md"},
		{"**/*-post.md", "my-post.md path/their-post.md", "post.md"},
	} {
		for _, s := range strings.Fields(x.yes) {
			if !Match([]string{x.p}, s) {
				t.Errorf("%s doesn't fit %s", s, x.p)
			}
		}
		for _, s := range strings.Fields(x.no) {
			if Match([]string{x.p}, s) {
				t.Errorf("%s fits %s", s, x.p)
			}
		}
	}
	if Match([]string{"releases/**", "!releases/**-alpha"}, "releases/beta/3-alpha") || !Match([]string{"releases/**", "!releases/**-alpha"}, "releases/10") {
		t.Error("! doesn't take back")
	}
}

func TestCron(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse("2006-01-02 15:04", s); return x }
	for _, x := range [][4]string{
		{"*/15 * * * *", "", "2026-12-25 10:07", "2026-12-25 10:15"}, {"0 0 1 * *", "", "2026-12-25 10:07", "2027-01-01 00:00"},
		{"30 5 * * 1-5", "", "2026-12-25 10:07", "2026-12-28 05:30"}, {"0 12 * JAN SUN", "", "2026-12-25 10:07", "2027-01-03 12:00"},
		{"0 9 * * *", "Asia/Dhaka", "2026-12-25 10:07", "2026-12-26 03:00"}, {"0 0 13 * 5", "", "2026-12-25 10:07", "2027-01-01 00:00"},
		{"30 2 * * *", "America/New_York", "2027-03-14 01:00", "2027-03-14 07:00"}, {"0 0 29 2 *", "", "2026-12-25 10:07", "2028-02-29 00:00"},
	} {
		got, err := Cron{x[0], x[1]}.Next(at(x[2]))
		if err != nil || !got.Equal(at(x[3])) {
			t.Errorf("%s %s after %s is %v (%v), not %s", x[0], x[1], x[2], got.UTC(), err, x[3])
		}
	}
	for _, s := range []string{"* * * *", "60 * * * *", "0 0 31 2 *", "x * * * *", "*/0 * * * *"} {
		if _, err := (Cron{s, ""}).Next(at("2026-12-25 10:07")); err == nil {
			t.Errorf("%q was taken", s)
		}
	}
}

func TestMatrix(t *testing.T) {
	for in, want := range map[string]string{
		// The example from the documentation of the format.
		`{"fruit":["apple","pear"],"animal":["cat","dog"],"include":[{"color":"green"},{"color":"pink","animal":"cat"},{"fruit":"apple","shape":"circle"},{"fruit":"banana"},{"fruit":"banana","animal":"cat"}]}`: `[{"animal":"cat","color":"pink","fruit":"apple","shape":"circle"},{"animal":"dog","color":"green","fruit":"apple","shape":"circle"},{"animal":"cat","color":"pink","fruit":"pear"},{"animal":"dog","color":"green","fruit":"pear"},{"fruit":"banana"},{"animal":"cat","fruit":"banana"}]`,
		`{"os":["a","b"],"v":[1,2],"exclude":[{"os":"a","v":1},{"os":"b"}]}`: `[{"os":"a","v":2}]`,
		`{"include":[{"a":1},{"b":2}]}`:                                      `[{"a":1},{"b":2}]`,
	} {
		var v any
		json.Unmarshal([]byte(in), &v)
		l, err := Matrix(v, []string{"fruit", "animal"})
		b, _ := json.Marshal(l)
		if err != nil || string(b) != want {
			t.Errorf("%s gave %s (%v)", in, b, err)
		}
	}
}

func TestRead(t *testing.T) {
	w, err := Read([]byte(`
name: Test
run-name: By ${{ github.actor }}
on:
  push: {branches: [main], paths: ['**.go']}
  pull_request:
  schedule: [{cron: '5 4 * * *', timezone: Europe/Berlin}]
  workflow_dispatch:
    inputs:
      level: {type: choice, options: [low, high], default: low, required: true}
permissions: read-all
env: &e {A: 1, B: yes}
concurrency: {group: "x-${{ github.ref }}", cancel-in-progress: true}
jobs:
  build:
    strategy: {matrix: {zone: [a, b], arch: [x], include: [{late: 1}]}}
    runs-on: [self-hosted, "${{ matrix.zone }}"]
    env: {<<: *e, C: 2.50}
    steps:
      - uses: actions/checkout@v4
      - {id: one, run: go test ./..., background: true}
      - wait: one
      - parallel: [{run: a}, {run: b}]
  deploy:
    needs: build
    if: github.ref == 'refs/heads/main'
    uses: ./.forge/workflows/deploy.yml
    secrets: inherit
    with: {level: 3}
`))
	if err != nil {
		t.Fatal(err)
	}
	b := w.Jobs[0]
	if len(b.Steps) != 6 || !b.Steps[3].Background || len(b.Steps[5].Wait) != 2 || strings.Join(b.Strategy.Order, " ") != "zone arch late" {
		t.Errorf("%+v %+v", b, b.Strategy)
	}
	if e := b.Env.(map[string]any); Text(e["A"]) != "1" || Text(e["C"]) != "2.5" || Text(e["B"]) != "yes" {
		t.Errorf("%v", e)
	}
	paths := func(l ...string) func() ([]string, bool) { return func() ([]string, bool) { return l, true } }
	for i, x := range []struct {
		w    What
		fits bool
	}{
		{What{Event: "push", Ref: "refs/heads/main", Paths: paths("a/b.go")}, true},
		{What{Event: "push", Ref: "refs/heads/main", Paths: paths("a/b.md")}, false},
		{What{Event: "push", Ref: "refs/heads/dev", Paths: paths("b.go")}, false},
		{What{Event: "push", Ref: "refs/tags/v1"}, false},
		{What{Event: "pull_request", Action: "opened", Ref: "refs/heads/dev"}, true},
		{What{Event: "pull_request", Action: "labeled", Ref: "refs/heads/dev"}, false},
		{What{Event: "issues", Action: "opened"}, false},
	} {
		if (w.Fits(x.w) != nil) != x.fits {
			t.Errorf("%d: %+v", i, x.w)
		}
	}
	const steps = "\n    runs-on: x\n    steps: [{run: a}]\n"
	for in, want := range map[string]string{
		"on: push": "no jobs", "jobs: {}": `add "on"`, "on: pus\njobs:\n  a:" + steps: `no event "pus"`, "on: push\njobs:\n  a:\n    steps: [{run: a}]": "runs-on",
		"on: push\njobs:\n  a:\n    needs: b" + steps: "isn't there", "on: push\njobs:\n  a:\n    needs: b" + steps + "  b:\n    needs: a" + steps: "waits for itself",
		"on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a, uses: b}]": "one of run and uses", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ foo( }}\n": "line 6: there is no function",
		"on: push\njobs:\n  a:\n    if: 1 =" + steps: "line 4", "on: [push\n": "valid YAML", "on: push\nfoo: 1\njobs:\n  a:" + steps: `can't have "foo"`,
	} {
		if _, err := Read([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q gave %v, not %q", in, err, want)
		}
	}
}
