package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
)

type result struct {
	end   string
	log   string
	steps map[string]string
	order []string
	*Update
}

func do(t *testing.T, yml string, change ...func(*Task)) result {
	t.Helper()
	w, err := flow.Read([]byte("on: push\n" + yml))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	h := &Here{Dir: t.TempDir(), Print: func(s *Step, l string) { fmt.Fprintf(&b, "%d %s\n", s.Number, l) }}
	k := &Task{Job: w.Jobs[0], Env: w.Env, Default: w.Defaults, Minutes: 1, Token: "tok-secret", Runtime: "run-secret",
		Secrets: map[string]string{"DEEP": "low water"},
		Context: map[string]any{"github": map[string]any{"repository": "harbor/tidepool", "ref": "refs/heads/main", "actor": "mira", "event": map[string]any{"n": 1.0}}, "matrix": map[string]any{"v": 3.0}, "inputs": map[string]any{"who": "tess"}}}
	for _, f := range change {
		f(k)
	}
	work := t.TempDir()
	end := Do(context.Background(), h, k, Options{Work: work, Name: "test"})
	r := result{end: end, log: b.String(), steps: map[string]string{}, Update: h.Last()}
	for _, s := range r.Steps {
		r.steps[s.Name] = s.Conclusion
		r.order = append(r.order, s.Name)
	}
	return r
}

func (r result) has(t *testing.T, l ...string) {
	t.Helper()
	for _, s := range l {
		if n, ok := strings.CutPrefix(s, "!"); ok == strings.Contains(r.log, n) {
			t.Errorf("%q in the log is wrong:\n%s", s, r.log)
		}
	}
}

func TestSteps(t *testing.T) {
	r := do(t, `
env: {TOP: from the top}
jobs:
  a:
    runs-on: x
    env: {JOB: "${{ matrix.v }}"}
    outputs:
      word: ${{ steps.one.outputs.word }}
      leak: ${{ secrets.DEEP }}
    steps:
      - id: one
        name: One for ${{ inputs.who }}
        run: |
          echo "word=low" >> "$GITHUB_OUTPUT"
          echo "LATER<<X
          a
          b
          X" >> $FORGE_ENV
          echo "$RUNNER_TEMP/bin" >> $GITHUB_PATH
          mkdir -p $RUNNER_TEMP/bin; printf '#!/bin/sh\necho from the path' > $RUNNER_TEMP/bin/mytool; chmod +x $RUNNER_TEMP/bin/mytool
          echo "$TOP $JOB $GITHUB_ACTOR ${{ secrets.DEEP }}"
          echo '# Summary' >> $GITHUB_STEP_SUMMARY
          echo "::warning file=a.go,line=3::Careful%0Anow"
          echo "::add-mask::hush"; echo "say hush"
      - run: mytool; echo "[$LATER] ${{ env.LATER == 'a
          ' }} ${{ steps.one.outputs.word }}"
      - {id: bad, run: exit 3, continue-on-error: true}
      - run: echo "${{ steps.bad.outcome }} ${{ steps.bad.conclusion }}"
      - {name: Breaks, run: exit 4}
      - {name: Not this, run: echo never}
      - {name: But this, if: failure(), run: 'echo state ${{ job.status }}'}
      - {name: Always, if: "always() && github.ref == 'refs/heads/main'", run: cat $GITHUB_EVENT_PATH}
      - {name: Python, if: always(), shell: python, run: "import os; print('py', os.environ['TOP'])"}
      - {name: Slow, if: always(), timeout-minutes: 0.02, run: sleep 20}
`)
	if r.end != "failure" || r.Outputs["word"] != "low" || r.Outputs["leak"] != "" || r.Summary != "# Summary" {
		t.Errorf("%s %+v %q", r.end, r.Outputs, r.Summary)
	}
	r.has(t, "from the top 3 mira ***", "!low water", "say ***", "from the path", "failure success", "!never", "state failure", `{"n":1}`, "py from the top", "##[error]Process completed with exit code 4", "time limit")
	want := map[string]string{"One for tess": "success", "Breaks": "failure", "Not this": "skipped", "But this": "success", "Always": "success", "Python": "success", "Slow": "failure"}
	for k, v := range want {
		if r.steps[k] != v {
			t.Errorf("the step %s is %q", k, r.steps[k])
		}
	}
	if n := r.Notes[0]; n.Level != "warning" || n.Message != "Careful\nnow" || n.File != "a.go" || n.Line != 3 {
		t.Errorf("%+v", n)
	}
}

func TestBackground(t *testing.T) {
	at := time.Now()
	r := do(t, `
jobs:
  a:
    runs-on: x
    steps:
      - {id: a, background: true, run: 'sleep 1; echo "v=1" >> $GITHUB_OUTPUT'}
      - {id: server, background: true, run: 'trap "echo bye; exit 0" INT TERM; echo up; while :; do sleep 0.1; done'}
      - {run: 'echo "before [${{ steps.a.outputs.v }}]"'}
      - wait: [a]
      - {run: 'echo "after [${{ steps.a.outputs.v }}]"'}
      - cancel: server
      - parallel:
          - {name: P1, run: sleep 1}
          - {name: P2, run: sleep 1}
          - {name: P3, run: 'sleep 1; false'}
      - {name: Never, run: echo never}
`)
	r.has(t, "before []", "after [1]", "up", "!never")
	if r.end != "failure" || r.steps["P3"] != "failure" || r.steps["P1"] != "success" || time.Since(at) > 9*time.Second {
		t.Errorf("%s %v after %v", r.end, r.steps, time.Since(at))
	}
}

// repo makes a repository with files and gives its address.
func repo(t *testing.T, format string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, s := range files {
		p := filepath.Join(dir, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o755)
	}
	for _, a := range [][]string{{"init", "-q", "-b", "main", "--object-format=" + format}, {"add", "."}, {"-c", "commit.gpgsign=false", "commit", "-qm", "x"}, {"tag", "v1"}, {"config", "uploadpack.allowAnySHA1InWant", "true"}} {
		x := exec.Command("git", a...)
		x.Dir = dir
		x.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.org", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.org")
		if b, err := x.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
	}
	return dir
}

func TestActionsAndCheckout(t *testing.T) {
	composite := `
inputs: {who: {default: nobody}, loud: {default: "${{ github.actor }}"}}
outputs: {said: {value: "${{ steps.s.outputs.said }}"}}
runs:
  using: composite
  steps:
    - {id: s, shell: bash, run: 'echo "said=hi ${{ inputs.who }} ${{ inputs.loud }}" >> $GITHUB_OUTPUT; ls "$GITHUB_ACTION_PATH"; echo "FROM_ACTION=1" >> $GITHUB_ENV'}
    - {shell: bash, if: "inputs.who == 'x'", run: echo never}
`
	js := `
const fs = require('fs')
console.log('input ' + process.env.INPUT_NAME)
fs.appendFileSync(process.env.GITHUB_OUTPUT, 'js=yes\n')
fs.appendFileSync(process.env.GITHUB_STATE, 'kept=it\n')
`
	for _, format := range []string{"sha1", "sha256"} {
		dir := repo(t, format, map[string]string{"act/action.yml": composite, "README.md": "hello\n", "node/action.yml": "inputs: {name: {default: d}}\nruns: {using: node20, main: main.js, post: post.js}\n", "node/main.js": js, "node/post.js": "console.log('post ' + process.env.STATE_kept)", "a/b.txt": "b"})
		b, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		// The branch has moved on since, and there is another one.
		for _, a := range [][]string{{"-c", "user.name=T", "-c", "user.email=t@example.org", "commit", "-q", "--allow-empty", "-m", "later"}, {"branch", "side"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, a...)...).CombinedOutput(); err != nil {
				t.Fatal(string(out))
			}
		}
		r := do(t, `
jobs:
  a:
    runs-on: x
    steps:
      - {uses: actions/checkout@v4, with: {path: all, fetch-depth: 0}}
      - {uses: actions/checkout@v4, with: {path: all, fetch-depth: 0, clean: false}}
      - run: cd all; echo "all is at $(git rev-parse HEAD) with $(git branch -r | tr -d '\n') and $(git tag)"
      - uses: actions/checkout@v4
      - run: cat README.md; git status -sb | head -1; git log --oneline | wc -l
      - {id: c, uses: ./act, with: {who: "${{ hashFiles('README.md') == '' }}"}}
      - run: 'echo "${{ steps.c.outputs.said }} $FROM_ACTION"'
      - {id: n, uses: ./node, with: {name: x y}}
      - {uses: checkout, with: {path: other, ref: v1, fetch-depth: 0}}
      - run: cat other/README.md; echo "js ${{ steps.n.outputs.js }}"
      - {uses: actions/upload-artifact@v4, with: {name: out, path: "a\nREADME.md"}}
      - {uses: actions/download-artifact@v4, with: {name: out, path: got}}
      - run: find got -type f | sort
`, func(k *Task) {
			g := k.Context["github"].(map[string]any)
			g["clone_from"], g["sha"] = dir, strings.TrimSpace(string(b))
		})
		if r.end != "success" {
			t.Errorf("%s:\n%s", format, r.log)
		}
		r.has(t, "hello", "## main", "hi false mira 1", "action.yml", "!never", "input x y", "js yes", "post it", "got/README.md", "got/a/b.txt", "all is at "+strings.TrimSpace(string(b))+" with   origin/main  origin/side and v1", "HEAD is now at "+strings.TrimSpace(string(b)))
	}
}

func TestCache(t *testing.T) {
	yml := `
jobs:
  a:
    runs-on: x
    steps:
      - {id: c, uses: actions/cache@v4, with: {path: "deep/cache\nnode_modules", key: "k-${{ matrix.v }}", restore-keys: k-}}
      - run: 'echo "hit [${{ steps.c.outputs.cache-hit }}] $(cat deep/cache/x)"; mkdir -p deep/cache; echo "${{ matrix.v }}" > deep/cache/x'
`
	dir := t.TempDir()
	w, _ := flow.Read([]byte("on: push\n" + yml))
	var b strings.Builder
	for _, v := range []float64{1, 1, 2} {
		h := &Here{Dir: dir, Print: func(_ *Step, l string) { b.WriteString(l + "\n") }}
		Do(context.Background(), h, &Task{Job: w.Jobs[0], Minutes: 1, Context: map[string]any{"matrix": map[string]any{"v": v}, "github": map[string]any{"repository": "a/b"}}}, Options{Work: filepath.Join(dir, "work"), Name: "t"})
	}
	if s := b.String(); !strings.Contains(s, "hit [] ") || !strings.Contains(s, "hit [true] 1") || !strings.Contains(s, "hit [false] 1") {
		t.Error(s)
	}
}

func TestCancel(t *testing.T) {
	w, _ := flow.Read([]byte("on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - {run: sleep 30}\n      - {name: No, run: echo no}\n      - {name: Yes, if: cancelled(), run: echo cleaned}\n"))
	h := &stopper{Here: Here{Dir: t.TempDir()}}
	var b strings.Builder
	h.Print = func(_ *Step, l string) { b.WriteString(l + "\n") }
	at := time.Now()
	end := Do(context.Background(), h, &Task{Job: w.Jobs[0], Minutes: 1, Context: map[string]any{}}, Options{Work: t.TempDir(), Name: "t"})
	if end != "cancelled" || !strings.Contains(b.String(), "cleaned") || time.Since(at) > 15*time.Second {
		t.Errorf("%s after %v\n%s", end, time.Since(at), b.String())
	}
}

type stopper struct{ Here }

func (s *stopper) Sync(ctx context.Context, u *Update) (Reply, error) {
	r, err := s.Here.Sync(ctx, u)
	r.Cancel = u.Steps[1].Status == "in_progress"
	return r, err
}

func TestFiles(t *testing.T) {
	m := map[string]string{}
	if err := parseFile("A=1\nB<<EOF\nx=y\n\nz\nEOF\nC=a=b\r\n", m); err != nil || m["A"] != "1" || m["B"] != "x=y\n\nz" || m["C"] != "a=b" {
		t.Errorf("%v %q", err, m)
	}
	for _, s := range []string{"A<<E\nx", "nothing"} {
		if parseFile(s, m) == nil {
			t.Errorf("%q was taken", s)
		}
	}
	for s, ok := range map[string]bool{"--health-cmd pg_isready --health-interval 10s": true, "--privileged": false, "-v /:/x": false, "--user 1000": true, "--pid=host": false, "--network host": false, "x": false} {
		if _, err := (&spec{options: s}).checkOptions(true); (err == nil) != ok {
			t.Errorf("%q: %v", s, err)
		}
	}
}
