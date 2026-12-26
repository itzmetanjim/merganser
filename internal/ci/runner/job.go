package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
)

// job is a job that is being done.
type job struct {
	t       *Task
	h       Host
	m       machine
	work    string // everything of this runner
	space   string // the checked out repository
	temp    string // for this job
	name    string // of the runner
	boxes   []string
	network string
	jobCtx  map[string]any
	pub     *publisher
	posts   []*post
	slots   chan struct{}

	mu     sync.Mutex
	env    map[string]string
	paths  []string
	failed bool
	stop   bool // cancelled
	cur    *stepLog
	envURL string
}

// post is something to do at the end of the job.
type post struct {
	name string
	cond string
	s    *scope
	run  func(ctx context.Context, l *stepLog) error
	step *Step
}

// scope is what a list of steps shares: those of the job, or those of a
// composite action.
type scope struct {
	j      *job
	up     *scope
	inputs map[string]any
	steps  map[string]any
	env    map[string]string // that the step around the action set
	failed bool
	action map[string]any // what the github context has besides
	bg     map[string]*background
	depth  int
}

type background struct {
	id     string
	soft   bool
	done   chan struct{}
	cancel context.CancelFunc
	finish func() bool // reports success
}

// Options are how a runner is set up.
type Options struct {
	Work string // directory for everything
	Name string
}

// Do does a job from start to end. The context ends it at once.
func Do(ctx context.Context, h Host, t *Task, o Options) string {
	j := &job{t: t, h: h, work: o.Work, name: o.Name, env: map[string]string{}, jobCtx: map[string]any{}, slots: make(chan struct{}, 10)}
	j.pub = newPublisher(h, t)
	repo := flow.Text(j.github()["repository"])
	name := repo[strings.LastIndex(repo, "/")+1:]
	if name == "" {
		name = "work"
	}
	j.space = filepath.Join(o.Work, name, name)
	j.temp = filepath.Join(o.Work, "_temp")
	j.m = &local{}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(1, t.Minutes)*float64(time.Minute)))
	defer cancel()
	steps, stopSteps := context.WithCancel(ctx)
	defer stopSteps()
	j.pub.onCancel = func(kill bool) {
		j.mu.Lock()
		j.stop = true
		j.mu.Unlock()
		stopSteps()
		if kill {
			cancel()
		}
	}
	// What always() asks for after a cancel gets five minutes.
	after, stopAfter := context.WithCancel(ctx)
	defer stopAfter()
	context.AfterFunc(steps, func() { time.AfterFunc(5*time.Minute, stopAfter) })
	go j.pub.loop(ctx)

	s := &scope{j: j, inputs: object(t.Context["inputs"]), steps: map[string]any{}, bg: map[string]*background{}}
	head := j.pub.add("Set up job")
	for _, x := range t.Job.Steps {
		j.pub.add(stepName(s, x))
	}
	ok := j.phase(head, func(l *stepLog) error { return j.setup(steps, l) })
	if !ok {
		j.failed = true
		j.pub.skipQueued()
	} else {
		for i, x := range t.Job.Steps {
			s.step(steps, after, x, j.pub.steps[i+1])
		}
		s.waitAll(steps, nil)
	}
	outputs := map[string]string{}
	if ok {
		e := s.expr(nil)
		if u := flow.Text(object(t.Job.Environment)["url"]); u != "" {
			if v, err := flow.Fill(u, e); err != nil {
				j.pub.note(Note{Level: "warning", Message: "The address of the environment can't be worked out: " + err.Error()})
			} else if x := strings.ToLower(v); strings.HasPrefix(x, "http://") || strings.HasPrefix(x, "https://") {
				j.envURL = j.pub.mask(v)
			}
		}
		for k, v := range t.Job.Outputs {
			x, err := flow.Fill(v, e)
			if err != nil {
				j.pub.note(Note{Level: "warning", Message: fmt.Sprintf("The output %s can't be worked out: %v", k, err)})
				continue
			}
			if j.pub.mask(x) != x {
				j.pub.note(Note{Level: "warning", Message: fmt.Sprintf("The output %s is left out, as it may hold a secret.", k)})
				continue
			}
			outputs[k] = x
		}
	}
	for i := len(j.posts) - 1; i >= 0; i-- {
		p := j.posts[i]
		p.step = j.pub.add("Post " + p.name)
		if yes, err := flow.If(or(p.cond, "always()"), p.s.expr(nil)); err != nil || !yes {
			j.pub.finish(p.step, "skipped")
			continue
		}
		if !j.phase(p.step, func(l *stepLog) error { return p.run(after, l) }) {
			j.failed = true
		}
	}
	tail := j.pub.add("Complete job")
	j.phase(tail, func(l *stepLog) error {
		if len(j.boxes) > 0 || j.network != "" {
			fmt.Fprintln(l, "Remove the containers")
			j.removeContainers()
		}
		os.RemoveAll(j.temp)
		return nil
	})
	end := "success"
	switch {
	case j.isStopped():
		end = "cancelled"
	case ctx.Err() != nil:
		end = "cancelled"
		j.pub.note(Note{Level: "failure", Message: fmt.Sprintf("The job has exceeded its time limit of %g minutes.", t.Minutes)})
	case j.failed:
		end = "failure"
	}
	j.pub.end(end, outputs, j.envURL)
	return end
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func (j *job) github() map[string]any { return object(j.t.Context["github"]) }

func (j *job) isStopped() bool { j.mu.Lock(); defer j.mu.Unlock(); return j.stop }

func (j *job) w() io.Writer { return j.cur }

// phase runs something that the runner itself does, with a log of its own.
func (j *job) phase(st *Step, f func(l *stepLog) error) bool {
	j.pub.start(st)
	l := j.pub.log(st)
	j.cur = l
	err := f(l)
	if err != nil {
		l.errorf("%v", err)
	}
	l.close()
	j.pub.finish(st, map[bool]string{true: "success", false: "failure"}[err == nil])
	return err == nil
}

func (j *job) setup(ctx context.Context, l *stepLog) error {
	host, _ := os.Hostname()
	fmt.Fprintf(l, "Runner: %s on %s (%s/%s)\n", j.name, host, runtime.GOOS, runtime.GOARCH)
	perms := flow.Keys(j.t.Job.Permissions)
	fmt.Fprintln(l, "##[group]Permissions of the token")
	for _, p := range perms {
		fmt.Fprintf(l, "%s: %s\n", p, j.t.Job.Permissions[p])
	}
	fmt.Fprintln(l, "##[endgroup]")
	for _, d := range []string{j.space, j.temp, filepath.Join(j.work, "_actions"), filepath.Join(j.work, "_tool"), filepath.Join(j.temp, "_home")} {
		if d == j.temp || d == j.space {
			if err := os.RemoveAll(d); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	b, err := json.Marshal(j.github()["event"])
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(j.temp, "event.json"), b, 0o644); err != nil {
		return err
	}
	e := (&scope{j: j, inputs: object(j.t.Context["inputs"])}).expr(nil)
	for _, v := range []any{j.t.Env, j.t.Job.Env} {
		m, err := envMap(v, e)
		if err != nil {
			return fmt.Errorf("env: %w", err)
		}
		maps.Copy(j.env, m)
	}
	own, err := flow.Deep(j.t.Job.Container, e)
	if err != nil {
		return fmt.Errorf("container: %w", err)
	}
	implied := false // the workflow didn't ask for a container of its own
	if own == nil || own == "" {
		own = nil
		if implied = j.t.Image != ""; implied {
			own = j.t.Image
		}
	}
	services, err := flow.Deep(j.t.Job.Services, e)
	if err != nil {
		return fmt.Errorf("services: %w", err)
	}
	if sv := object(services); own != nil || len(sv) > 0 {
		if err := j.containers(ctx, own, implied, sv); err != nil {
			return err
		}
	}
	// The actions are fetched now, so that a missing one stops the job early.
	seen := map[string]bool{}
	for _, s := range j.t.Job.Steps {
		if s.Uses == "" || strings.HasPrefix(s.Uses, "./") || strings.HasPrefix(s.Uses, "docker://") || builtin(s.Uses) != nil || seen[s.Uses] || strings.Contains(s.Uses, "${{") {
			continue
		}
		seen[s.Uses] = true
		if _, err := j.fetchAction(ctx, l, s.Uses); err != nil {
			return err
		}
	}
	return nil
}

func envMap(v any, e *flow.Env) (map[string]string, error) {
	x, err := flow.Deep(v, e)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, y := range object(x) {
		out[k] = flow.Text(y)
	}
	return out, nil
}

// expr is what expressions see in a scope. env are variables of the step.
func (s *scope) expr(env map[string]string) *flow.Env {
	j := s.j
	return &flow.Env{
		Context: func(n string) (any, bool) {
			switch n {
			case "github", "forge":
				g := maps.Clone(j.github())
				g["token"] = j.t.Token
				g["workspace"] = j.m.path(j.space)
				g["event_path"] = j.m.path(filepath.Join(j.temp, "event.json"))
				for x := s; x != nil; x = x.up {
					for k, v := range x.action {
						if _, has := x.action[k]; has {
							g[k] = v
						}
					}
					if x.action != nil {
						break
					}
				}
				return g, true
			case "env":
				out := map[string]any{}
				for k, v := range j.environ(s, env) {
					out[k] = v
				}
				return out, true
			case "job":
				j.mu.Lock()
				defer j.mu.Unlock()
				c := maps.Clone(j.jobCtx)
				c["status"] = map[bool]string{true: "failure", false: "success"}[j.failed]
				if j.stop {
					c["status"] = "cancelled"
				}
				c["check_run_id"] = j.t.Context["check_run_id"]
				return c, true
			case "steps":
				j.mu.Lock()
				defer j.mu.Unlock()
				return maps.Clone(s.steps), true
			case "runner":
				return map[string]any{"name": j.name, "os": osName(), "arch": archName(), "temp": j.m.path(j.temp), "tool_cache": j.m.path(filepath.Join(j.work, "_tool")), "debug": map[bool]string{true: "1"}[j.t.Debug], "environment": "self-hosted", "workspace": j.m.path(filepath.Dir(j.space))}, true
			case "secrets":
				out := map[string]any{"GITHUB_TOKEN": j.t.Token, "FORGE_TOKEN": j.t.Token}
				for k, v := range j.t.Secrets {
					out[k] = v
				}
				return out, s.up == nil
			case "inputs":
				return s.inputs, true
			case "strategy", "matrix", "needs", "vars":
				return object(j.t.Context[n]), true
			}
			return nil, false
		},
		Status: map[string]func() bool{
			"always":    func() bool { return true },
			"cancelled": j.isStopped,
			"success":   func() bool { return !s.isFailed() && !j.isStopped() },
			"failure":   func() bool { return s.isFailed() && !j.isStopped() },
		},
		Hash: func(p []string) (string, error) { return hashFiles(j.space, p) },
	}
}

func (s *scope) isFailed() bool {
	s.j.mu.Lock()
	defer s.j.mu.Unlock()
	if s.up == nil {
		return s.j.failed
	}
	return s.failed
}

func (s *scope) fail() {
	s.j.mu.Lock()
	defer s.j.mu.Unlock()
	if s.up == nil {
		s.j.failed = true
	}
	s.failed = true
}

func osName() string {
	return map[string]string{"linux": "Linux", "darwin": "macOS", "windows": "Windows"}[runtime.GOOS]
}

func archName() string {
	return map[string]string{"amd64": "X64", "arm64": "ARM64", "386": "X86", "arm": "ARM"}[runtime.GOARCH]
}

// environ is the environment that the workflow made: from the workflow, the
// job, earlier steps, actions around this one, and the step itself.
func (j *job) environ(s *scope, step map[string]string) map[string]string {
	j.mu.Lock()
	out := maps.Clone(j.env)
	j.mu.Unlock()
	var l []map[string]string
	for x := s; x != nil; x = x.up {
		l = append(l, x.env)
	}
	for i := len(l) - 1; i >= 0; i-- {
		maps.Copy(out, l[i])
	}
	maps.Copy(out, step)
	return out
}

// system are the variables that every step gets.
func (j *job) system(s *scope) map[string]string {
	g := object(first(s.expr(nil).Context("github")))
	x := map[string]string{"CI": "true", "GITHUB_ACTIONS": "true", "FORGE_ACTIONS": "true"}
	set := func(k string, v any) {
		x["GITHUB_"+k], x["FORGE_"+k] = flow.Text(v), flow.Text(v)
	}
	for _, k := range []string{"action", "action_path", "action_ref", "action_repository", "actor", "actor_id", "api_url", "base_ref", "event_name", "graphql_url", "head_ref", "job", "ref", "ref_name", "ref_protected", "ref_type", "repository", "repository_id", "repository_owner", "repository_owner_id", "retention_days", "run_attempt", "run_id", "run_number", "server_url", "sha", "triggering_actor", "workflow", "workflow_ref", "workflow_sha", "workspace", "event_path"} {
		if v, ok := g[k]; ok {
			set(strings.ToUpper(k), v)
		}
	}
	r := object(first(s.expr(nil).Context("runner")))
	for _, k := range []string{"name", "os", "arch", "temp", "tool_cache", "debug", "environment", "workspace"} {
		if v := flow.Text(r[k]); v != "" {
			x["RUNNER_"+strings.ToUpper(k)] = v
		}
	}
	if j.t.IDToken {
		x["ACTIONS_ID_TOKEN_REQUEST_URL"] = j.t.URL + "/_ci/idtoken?v=1"
		x["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] = j.t.Runtime
	}
	return x
}

func first[A, B any](a A, _ B) A { return a }

func stepName(s *scope, x *flow.Step) string {
	n := x.Name
	switch {
	case n != "":
	case x.Uses != "":
		n = "Run " + x.Uses
	case x.Run != "":
		l, _, _ := strings.Cut(strings.TrimSpace(x.Run), "\n")
		n = "Run " + l
	case x.WaitAll:
		n = "Wait for all steps in the background"
	case x.Wait != nil:
		n = "Wait for " + strings.Join(x.Wait, ", ")
	case x.Cancel != "":
		n = "Stop " + x.Cancel
	}
	if v, err := flow.Fill(n, s.expr(nil)); err == nil {
		n = v
	}
	n, _, _ = strings.Cut(n, "\n")
	if r := []rune(n); len(r) > 200 {
		n = string(r[:199]) + "…"
	}
	return n
}

// step does one step of a job. now ends when the job is cancelled, after a
// little later.
func (s *scope) step(now, after context.Context, x *flow.Step, st *Step) {
	j := s.j
	if strings.Contains(x.Name+x.Run, "${{") {
		j.pub.rename(st, j.pub.mask(stepName(s, x)))
	}
	if x.Wait != nil || x.WaitAll || x.Cancel != "" {
		if j.isStopped() {
			j.pub.finish(st, "skipped")
			return
		}
		j.pub.start(st)
		l := j.pub.log(st)
		var bad []string
		switch {
		case x.Cancel != "":
			if b := s.bg[x.Cancel]; b != nil {
				b.cancel()
				<-b.done
				b.finish()
				delete(s.bg, x.Cancel)
			}
		case x.WaitAll:
			bad = s.waitAll(now, nil)
		default:
			bad = s.waitAll(now, x.Wait)
		}
		soft, _ := flow.Deep(x.ContinueOnError, s.expr(nil))
		if len(bad) > 0 {
			l.errorf("Failed: %s", strings.Join(bad, ", "))
		}
		l.close()
		if len(bad) > 0 && !flow.Truth(soft) {
			s.fail()
			j.pub.finish(st, "failure")
		} else {
			j.pub.finish(st, "success")
		}
		return
	}
	env, err := envMap(x.Env, s.expr(nil))
	run := false
	if err == nil {
		run, err = flow.If(x.If, s.expr(env))
	}
	if err != nil {
		j.pub.start(st)
		l := j.pub.log(st)
		l.errorf("%v", err)
		l.close()
		s.fail()
		s.record(x.ID, nil, "failure", "failure")
		j.pub.finish(st, "failure")
		return
	}
	if !run {
		s.record(x.ID, nil, "skipped", "skipped")
		j.pub.finish(st, "skipped")
		return
	}
	ctx := now
	if now.Err() != nil {
		ctx = after
	}
	if !x.Background {
		j.pub.start(st)
		fx := s.perform(ctx, x, env, st)
		s.settle(x, st, fx)
		return
	}
	if j.t.Job == nil || s.up != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	b := &background{id: x.ID, done: make(chan struct{}), cancel: cancel}
	if b.id == "" {
		b.id = fmt.Sprintf("#%d", st.Number)
	}
	s.bg[b.id] = b
	var fx *effects
	go func() {
		defer close(b.done)
		j.slots <- struct{}{}
		defer func() { <-j.slots }()
		j.pub.start(st)
		fx = s.perform(ctx, x, env, st)
		if ctx.Err() != nil && now.Err() == nil {
			fx.err = nil // stopped on purpose
		}
		j.pub.finish(st, map[bool]string{true: "success", false: "failure"}[fx.err == nil])
	}()
	b.finish = func() bool { return s.settle(x, st, fx) }
}

// waitAll waits for steps in the background and names those that failed.
func (s *scope) waitAll(ctx context.Context, ids []string) []string {
	var bad []string
	if ids == nil {
		ids = flow.Keys(s.bg)
	}
	for _, id := range ids {
		b := s.bg[id]
		if b == nil {
			continue
		}
		select {
		case <-b.done:
		case <-ctx.Done():
			b.cancel()
			<-b.done
		}
		if !b.finish() {
			bad = append(bad, id)
		}
		delete(s.bg, id)
	}
	return bad
}

// settle lets what a step did count for the steps after it.
func (s *scope) settle(x *flow.Step, st *Step, fx *effects) bool {
	j := s.j
	j.apply(fx)
	outcome, conclusion := "success", "success"
	if fx.err != nil {
		outcome, conclusion = "failure", "failure"
		if j.isStopped() {
			outcome, conclusion = "cancelled", "cancelled"
		}
		soft, err := flow.Deep(x.ContinueOnError, s.expr(nil))
		if err == nil && flow.Truth(soft) {
			conclusion = "success"
		} else {
			s.fail()
		}
	}
	s.record(x.ID, fx.outputs, outcome, conclusion)
	if st != nil && !x.Background {
		j.pub.finish(st, conclusion)
	}
	return conclusion == "success"
}

func (j *job) apply(fx *effects) {
	j.mu.Lock()
	defer j.mu.Unlock()
	maps.Copy(j.env, fx.env)
	for _, p := range fx.paths {
		j.paths = append([]string{p}, slices.DeleteFunc(j.paths, func(q string) bool { return q == p })...)
	}
}

func (s *scope) record(id string, out map[string]string, outcome, conclusion string) {
	if id == "" {
		return
	}
	o := map[string]any{}
	for k, v := range out {
		o[k] = v
	}
	s.j.mu.Lock()
	s.steps[id] = map[string]any{"outputs": o, "outcome": outcome, "conclusion": conclusion}
	s.j.mu.Unlock()
}

// effects is what a step leaves behind.
type effects struct {
	env     map[string]string
	paths   []string
	outputs map[string]string
	state   map[string]string
	err     error
}

// perform carries out a step that has something to run.
func (s *scope) perform(ctx context.Context, x *flow.Step, env map[string]string, st *Step) *effects {
	j := s.j
	fx := &effects{env: map[string]string{}, outputs: map[string]string{}, state: map[string]string{}}
	l := j.pub.log(st)
	if s.up == nil {
		defer l.close()
	}
	if t, err := flow.Deep(x.Timeout, s.expr(env)); err != nil {
		fx.err = fmt.Errorf("timeout-minutes: %w", err)
	} else if n := flow.Number(t); n > 0 {
		c, cancel := context.WithTimeoutCause(ctx, time.Duration(n*float64(time.Minute)), errTimeout)
		defer cancel()
		ctx = c
	}
	if fx.err == nil {
		if x.Run != "" {
			fx.err = s.script(ctx, x, env, l, fx)
		} else {
			fx.err = s.uses(ctx, x, env, l, fx)
		}
	}
	if fx.err != nil {
		if errors.Is(context.Cause(ctx), errTimeout) {
			fx.err = errors.New("the step has exceeded its time limit")
		} else if j.isStopped() {
			fx.err = errors.New("the operation was cancelled")
		}
		l.errorf("%s", upper(fx.err.Error()))
	}
	return fx
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

var errTimeout = errors.New("time limit")

func link(s string) string {
	if u, err := url.Parse(s); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		return s
	}
	return ""
}
