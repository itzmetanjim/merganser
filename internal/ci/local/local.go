// Package local runs workflows on one's own computer, without a server.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/ci/runner"
)

type M = map[string]any

// Options say what to run and with what.
type Options struct {
	Dir     string // of the repository
	File    string // the workflow, from the top of the repository
	Job     string // only this one, with what it needs
	Event   string
	Payload M
	Repo    string // owner/name
	Actor   string
	Inputs  M
	Secrets map[string]string
	Vars    map[string]string
	Image   string // do jobs in containers of this image
	Actions string // where actions come from
	Keep    string // directory for caches and artifacts
	Dirty   bool   // take changes that aren't committed

	Out   io.Writer
	Paint func(code, s string) string
}

type session struct {
	Options
	tmp, clone string
	github     M
	n          int64
	host       *runner.Here
}

// done is a job that is over.
type done struct {
	key, name, result string
	outputs           M
	needs             []string
	soft              bool
}

func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	x := exec.CommandContext(ctx, "git", args...)
	x.Dir, x.Env = dir, append(os.Environ(), env...)
	b, err := x.Output()
	var e *exec.ExitError
	if errors.As(err, &e) && len(e.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(e.Stderr)))
	}
	return strings.TrimSpace(string(b)), err
}

// Run does a workflow and says whether it went well.
func Run(ctx context.Context, o Options) (bool, error) {
	src, err := os.ReadFile(filepath.Join(o.Dir, o.File))
	if err != nil {
		return false, err
	}
	w, err := flow.Read(src)
	if err != nil {
		return false, fmt.Errorf("%s: %w", o.File, err)
	}
	s := &session{Options: o}
	if s.tmp, err = os.MkdirTemp("", "merg-run-"); err != nil {
		return false, err
	}
	defer os.RemoveAll(s.tmp)
	if s.Keep == "" {
		s.Keep = filepath.Join(s.tmp, "kept")
	}
	if err := s.prepare(ctx); err != nil {
		return false, err
	}
	s.github["workflow"] = or(w.Name, o.File)
	s.host = &runner.Here{Dir: s.Keep}
	in, err := flow.Inputs(w.Inputs, o.Inputs, o.Event == "workflow_dispatch")
	if err != nil {
		return false, err
	}
	res, _, err := s.workflow(ctx, w, in, o.Secrets, "", o.Job)
	return res == "success", err
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// prepare makes a copy for the jobs to check out: the commit, with the
// changes in the working tree on top.
func (s *session) prepare(ctx context.Context) error {
	head, err := git(ctx, s.Dir, nil, "rev-parse", "HEAD")
	if err != nil {
		return errors.New("there is no commit here yet")
	}
	ref, err := git(ctx, s.Dir, nil, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		ref = "refs/heads/detached"
	}
	common, err := git(ctx, s.Dir, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	format := "sha1"
	if len(head) == 64 {
		format = "sha256"
	}
	s.clone = filepath.Join(s.tmp, "repo.git")
	if _, err := git(ctx, s.tmp, nil, "init", "-q", "--bare", "--object-format="+format, s.clone); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.clone, "objects", "info", "alternates"), []byte(filepath.Join(common, "objects")+"\n"), 0o644); err != nil {
		return err
	}
	if s.Dirty {
		// An index of its own keeps the real one as it is, and the objects
		// go to the copy.
		env := []string{"GIT_INDEX_FILE=" + filepath.Join(s.tmp, "index"), "GIT_OBJECT_DIRECTORY=" + filepath.Join(s.clone, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(common, "objects"),
			"GIT_AUTHOR_NAME=merg", "GIT_AUTHOR_EMAIL=merg@localhost", "GIT_COMMITTER_NAME=merg", "GIT_COMMITTER_EMAIL=merg@localhost"}
		if _, err := git(ctx, s.Dir, env, "read-tree", "HEAD"); err != nil {
			return err
		}
		if _, err := git(ctx, s.Dir, env, "add", "-A"); err != nil {
			return err
		}
		tree, err := git(ctx, s.Dir, env, "write-tree")
		if err != nil {
			return err
		}
		if old, err := git(ctx, s.Dir, nil, "rev-parse", "HEAD^{tree}"); err == nil && old != tree {
			if head, err = git(ctx, s.Dir, env, "commit-tree", "--no-gpg-sign", "-p", head, "-m", "Changes that aren't committed yet", tree); err != nil {
				return err
			}
			fmt.Fprintln(s.Out, s.Paint("90", "Changes that aren't committed are taken along."))
		}
	}
	for _, a := range [][]string{{"update-ref", ref, head}, {"config", "uploadpack.allowAnySHA1InWant", "true"}, {"symbolic-ref", "HEAD", ref}} {
		if _, err := git(ctx, s.clone, nil, a...); err != nil {
			return err
		}
	}
	kind, name := "branch", strings.TrimPrefix(ref, "refs/heads/")
	if t, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		kind, name = "tag", t
	}
	owner, _, _ := strings.Cut(s.Repo, "/")
	if s.Payload == nil {
		s.Payload = M{}
	}
	if s.Event == "workflow_dispatch" {
		s.Payload["inputs"] = s.Inputs
	}
	s.github = M{"actor": s.Actor, "triggering_actor": s.Actor, "event": s.Payload, "event_name": s.Event, "ref": ref, "ref_name": name, "ref_type": kind, "sha": head, "repository": s.Repo, "repository_owner": owner,
		"run_id": fmt.Sprint(time.Now().Unix()), "run_number": "1", "run_attempt": "1", "server_url": "", "api_url": "", "graphql_url": "", "base_ref": "", "head_ref": "", "clone_from": s.clone, "workflow_ref": s.Repo + "/" + s.File + "@" + ref, "workflow_sha": head, "retention_days": "90"}
	return nil
}

func (s *session) env(in M, more M) *flow.Env {
	vars := M{}
	for k, v := range s.Vars {
		vars[k] = v
	}
	return &flow.Env{Context: func(n string) (any, bool) {
		switch n {
		case "github", "forge":
			return s.github, true
		case "inputs":
			return in, true
		case "vars":
			return vars, true
		}
		v, ok := more[n]
		return v, ok
	}, Status: map[string]func() bool{}}
}

func sum(l []*done) string {
	res := "success"
	skipped := len(l) > 0
	for _, d := range l {
		if d.result != "skipped" {
			skipped = false
		}
		if d.soft {
			continue
		}
		switch d.result {
		case "failure":
			return "failure"
		case "cancelled":
			res = "cancelled"
		}
	}
	if skipped && res == "success" {
		return "skipped"
	}
	return res
}

// wanted gives a job and all that it needs.
func wanted(w *flow.Workflow, only string) (map[string]bool, error) {
	out := map[string]bool{}
	var take func(id string) bool
	take = func(id string) bool {
		if out[id] {
			return true
		}
		for _, j := range w.Jobs {
			if j.ID == id {
				out[id] = true
				for _, n := range j.Needs {
					take(n)
				}
				return true
			}
		}
		return false
	}
	if only == "" {
		for _, j := range w.Jobs {
			out[j.ID] = true
		}
		return out, nil
	}
	if !take(only) {
		return nil, fmt.Errorf("there is no job %s", only)
	}
	return out, nil
}

// workflow does the jobs one after the other, in an order that suits what
// they need.
func (s *session) workflow(ctx context.Context, w *flow.Workflow, in M, secrets map[string]string, prefix, only string) (string, M, error) {
	want, err := wanted(w, only)
	if err != nil {
		return "", nil, err
	}
	over := map[string][]*done{}
	var all []*done
	left := slices.DeleteFunc(slices.Clone(w.Jobs), func(j *flow.Job) bool { return !want[j.ID] })
	for len(left) > 0 {
		i := slices.IndexFunc(left, func(j *flow.Job) bool {
			return !slices.ContainsFunc(j.Needs, func(n string) bool { return over[n] == nil })
		})
		if i < 0 {
			return "", nil, errors.New("the jobs wait for each other")
		}
		j := left[i]
		left = slices.Delete(left, i, i+1)
		l, err := s.job(ctx, w, j, in, secrets, over, prefix)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", j.ID, err)
		}
		over[j.ID] = l
		all = append(all, l...)
	}
	outputs := M{}
	if w.Call != nil {
		jobs := M{}
		for k, l := range over {
			jobs[k] = M{"outputs": merged(l), "result": sum(l)}
		}
		for k, v := range w.Call.Outputs {
			x, err := flow.Fill(v, s.env(in, M{"jobs": jobs}))
			if err != nil {
				return "", nil, fmt.Errorf("the output %s: %w", k, err)
			}
			outputs[k] = x
		}
	}
	return sum(all), outputs, nil
}

func merged(l []*done) M {
	out := M{}
	for _, d := range l {
		for k, v := range d.outputs {
			if t := flow.Text(v); t != "" || out[k] == nil {
				out[k] = v
			}
		}
	}
	return out
}

func (s *session) job(ctx context.Context, w *flow.Workflow, j *flow.Job, in M, secrets map[string]string, over map[string][]*done, prefix string) ([]*done, error) {
	needs := M{}
	failed, lost := false, ctx.Err() != nil
	seen := map[string]bool{}
	var walk func(l []string, direct bool)
	walk = func(l []string, direct bool) {
		for _, n := range l {
			res := sum(over[n])
			if direct {
				needs[n] = M{"result": res, "outputs": merged(over[n])}
			}
			failed, lost = failed || res == "failure", lost || res == "skipped" || res == "cancelled"
			if !seen[n] && len(over[n]) > 0 {
				seen[n] = true
				walk(over[n][0].needs, false)
			}
		}
	}
	walk(j.Needs, true)
	e := s.env(in, M{"needs": needs})
	e.Status = map[string]func() bool{"always": func() bool { return true }, "cancelled": func() bool { return ctx.Err() != nil }, "success": func() bool { return !failed && !lost }, "failure": func() bool { return failed && ctx.Err() == nil }}
	run, err := flow.If(j.If, e)
	if err != nil {
		return nil, fmt.Errorf("if: %w", err)
	}
	if !run {
		fmt.Fprintf(s.Out, "%s %s\n\n", s.Paint("90", "-"), s.Paint("90", prefix+or(j.Name, j.ID)+" is skipped"))
		return []*done{{key: j.ID, result: "skipped", needs: j.Needs}}, nil
	}
	ms := []M{nil}
	var order []string
	if j.Strategy != nil && j.Strategy.Matrix != nil {
		order = j.Strategy.Order
		m, err := flow.Deep(j.Strategy.Matrix, e)
		if err != nil {
			return nil, fmt.Errorf("matrix: %w", err)
		}
		if ms, err = flow.Matrix(m, order); err != nil {
			return nil, err
		}
	}
	var out []*done
	for i, m := range ms {
		strategy := M{"fail-fast": true, "job-index": float64(i), "job-total": float64(len(ms)), "max-parallel": 1.0}
		e := s.env(in, M{"needs": needs, "matrix": m, "strategy": strategy})
		name := or(j.Name, j.ID)
		if strings.Contains(name, "${{") {
			if name, err = flow.Fill(name, e); err != nil {
				return nil, fmt.Errorf("name: %w", err)
			}
		} else if n := flow.MatrixName(order, m); m != nil && n != "" {
			name += " (" + n + ")"
		}
		soft, err := flow.Deep(j.ContinueOnError, e)
		if err != nil {
			return nil, fmt.Errorf("continue-on-error: %w", err)
		}
		d := &done{key: j.ID, name: prefix + name, needs: j.Needs, soft: flow.Truth(soft)}
		out = append(out, d)
		if j.Uses != "" {
			if err := s.call(ctx, j, d, e, secrets); err != nil {
				return nil, err
			}
			continue
		}
		mins, err := flow.Deep(j.Timeout, e)
		if err != nil {
			return nil, fmt.Errorf("timeout-minutes: %w", err)
		}
		t := &runner.Task{Name: d.name, Job: j, Env: w.Env, Default: w.Defaults, Secrets: secrets, Actions: s.Actions, Minutes: flow.Number(mins), Image: s.Image, Cache: "write",
			Context: M{"github": s.github, "vars": M{}, "needs": needs, "matrix": m, "strategy": strategy, "inputs": in}}
		for k, v := range s.Vars {
			t.Context["vars"].(M)[k] = v
		}
		if t.Minutes <= 0 {
			t.Minutes = 360
		}
		s.do(ctx, t, d)
		if d.result == "failure" && !d.soft && j.Strategy != nil && j.Strategy.FailFast != false {
			break
		}
	}
	return out, nil
}

// do shows a job while it runs.
func (s *session) do(ctx context.Context, t *runner.Task, d *done) {
	s.n++
	t.JobID = s.n
	work := filepath.Join(s.tmp, "work", fmt.Sprint(s.n))
	os.MkdirAll(work, 0o755)
	fmt.Fprintf(s.Out, "%s %s\n", s.Paint("1;36", ">"), s.Paint("1", d.name))
	shown := map[int]bool{}
	title := func(x *runner.Step) {
		if !shown[x.Number] {
			shown[x.Number] = true
			fmt.Fprintf(s.Out, "  %s\n", s.Paint("1", x.Name))
		}
	}
	s.host.Print = func(x *runner.Step, l string) {
		if k, v, ok := strings.Cut(strings.TrimPrefix(l, "##["), "]"); ok && strings.HasPrefix(l, "##[") {
			switch k {
			case "endgroup":
				return
			case "group":
				l = s.Paint("90", v)
			case "command":
				l = s.Paint("34", v)
			case "error":
				l = s.Paint("31", "Error: "+v)
			case "warning":
				l = s.Paint("33", "Warning: "+v)
			case "notice":
				l = s.Paint("34", "Notice: "+v)
			case "debug":
				l = s.Paint("90", v)
			}
		}
		if x.Name == "Set up job" || x.Name == "Complete job" {
			return
		}
		title(x)
		fmt.Fprintf(s.Out, "    %s\n", l)
	}
	s.host.Ended = func(x *runner.Step) {
		if x.Conclusion == "failure" {
			title(x)
			fmt.Fprintf(s.Out, "  %s\n", s.Paint("31", "X "+x.Name+" failed"))
		}
	}
	start := time.Now()
	d.result = runner.Do(ctx, s.host, t, runner.Options{Work: work, Name: "local"})
	d.outputs = M{}
	if u := s.host.Last(); u != nil {
		for k, v := range u.Outputs {
			d.outputs[k] = v
		}
	}
	sign := map[string]string{"success": s.Paint("32", "✓"), "failure": s.Paint("31", "X")}[d.result]
	fmt.Fprintf(s.Out, "%s %s: %s after %s\n\n", or(sign, "-"), d.name, d.result, time.Since(start).Round(100*time.Millisecond))
}

// call does another workflow in place of a job.
func (s *session) call(ctx context.Context, j *flow.Job, d *done, e *flow.Env, secrets map[string]string) error {
	var src []byte
	var err error
	if p, ok := strings.CutPrefix(j.Uses, "./"); ok {
		if strings.Contains(p, "..") {
			return fmt.Errorf("%s isn't in the repository", j.Uses)
		}
		src, err = os.ReadFile(filepath.Join(s.Dir, filepath.FromSlash(p)))
	} else {
		at, ref, ok := strings.Cut(j.Uses, "@")
		seg := strings.SplitN(at, "/", 3)
		if !ok || len(seg) < 3 {
			return fmt.Errorf("%s doesn't name a workflow", j.Uses)
		}
		dir := filepath.Join(s.tmp, fmt.Sprintf("other%d", s.n))
		s.n++
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := runner.Fetch(ctx, dir, strings.TrimSuffix(s.Actions, "/")+"/"+seg[0]+"/"+seg[1], ref, ""); err != nil {
			return fmt.Errorf("%s can't be fetched: %w", j.Uses, err)
		}
		src, err = os.ReadFile(filepath.Join(dir, filepath.FromSlash(seg[2])))
	}
	if err != nil {
		return err
	}
	w, err := flow.Read(src)
	if err != nil {
		return fmt.Errorf("%s: %w", j.Uses, err)
	}
	if w.Call == nil {
		return fmt.Errorf("%s can't be called, as it has no workflow_call", j.Uses)
	}
	with, err := flow.Deep(any(j.With), e)
	if err != nil {
		return fmt.Errorf("with: %w", err)
	}
	have, _ := with.(M)
	in, err := flow.Inputs(w.Call.Inputs, have, true)
	if err != nil {
		return err
	}
	give := map[string]string{}
	if m, ok := j.Secrets.(M); ok {
		more := M{}
		for k, v := range secrets {
			more[k] = v
		}
		x := s.env(nil, M{"secrets": more})
		old := e.Context
		x.Context = func(n string) (any, bool) {
			if n == "secrets" {
				return more, true
			}
			return old(n)
		}
		for k, v := range m {
			t, err := flow.Fill(flow.Text(v), x)
			if err != nil {
				return fmt.Errorf("secrets: %w", err)
			}
			give[k] = t
		}
	} else if j.Secrets == "inherit" {
		give = secrets
	}
	res, out, err := s.workflow(ctx, w, in, give, d.name+" / ", "")
	d.result, d.outputs = res, out
	return err
}
