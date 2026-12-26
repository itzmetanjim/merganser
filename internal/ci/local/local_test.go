package local

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		dir := t.TempDir()
		put := func(name, text string) {
			p := filepath.Join(dir, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		put("README.md", "old")
		put("w/main.yml", `on: {workflow_dispatch: {inputs: {who: {default: all}}}}
jobs:
  end:
    needs: [part, each]
    runs-on: x
    steps: [{run: "echo sum=${{ needs.part.outputs.sum }} ${{ needs.each.result }}"}]
  each:
    runs-on: x
    strategy: {matrix: {v: [1, 2]}}
    steps:
      - uses: actions/checkout@v4
      - run: cat README.md new.txt; echo "to ${{ inputs.who }} at ${{ vars.PLACE }}, ${{ matrix.v }}"; test "${{ secrets.KEY }}" = hush-hush
  part:
    uses: ./w/part.yml
    with: {n: 3}
  not:
    if: github.event_name == 'push'
    runs-on: x
    steps: [{run: echo no}]
`)
		put("w/part.yml", `on:
  workflow_call:
    inputs: {n: {type: number}}
    outputs: {sum: {value: "${{ jobs.a.outputs.s }}"}}
jobs:
  a:
    runs-on: x
    outputs: {s: "${{ steps.s.outputs.s }}"}
    steps: [{id: s, run: "echo s=$(( ${{ inputs.n }} + 1 )) >> $GITHUB_OUTPUT"}]
`)
		for _, a := range [][]string{{"init", "-q", "-b", "main", "--object-format=" + format}, {"add", "."}, {"-c", "commit.gpgsign=false", "-c", "user.name=a", "-c", "user.email=a@example.org", "commit", "-qm", "x"}} {
			x := exec.Command("git", a...)
			x.Dir = dir
			if b, err := x.CombinedOutput(); err != nil {
				t.Fatalf("%s", b)
			}
		}
		put("README.md", "changed\n")
		put("new.txt", "brand new\n")
		var b strings.Builder
		ok, err := Run(context.Background(), Options{Dir: dir, File: "w/main.yml", Event: "workflow_dispatch", Repo: "a/b", Inputs: M{"who": "tess"}, Vars: map[string]string{"PLACE": "sea"}, Secrets: map[string]string{"KEY": "hush-hush"}, Dirty: true, Out: &b, Paint: func(_, s string) string { return s }})
		if err != nil || !ok {
			t.Fatalf("%v %v\n%s", ok, err, &b)
		}
		for _, s := range []string{"changed", "brand new", "to tess at sea, 2", "sum=4 success", "part / a", "not is skipped"} {
			if !strings.Contains(b.String(), s) {
				t.Errorf("%q is missing in\n%s", s, &b)
			}
		}
		if strings.Contains(b.String(), "hush-hush") {
			t.Error("the secret shows")
		}
		x := exec.Command("git", "status", "--porcelain")
		x.Dir = dir
		if s, _ := x.Output(); string(s) != " M README.md\n?? new.txt\n" {
			t.Errorf("the working tree was touched: %s", s)
		}
	}
}
