package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/glob"
)

// files are the ones that a step writes to tell something.
type files struct {
	dir string
	j   *job
}

var fileVars = map[string]string{"OUTPUT": "output", "ENV": "env", "PATH": "path", "STATE": "state", "STEP_SUMMARY": "summary"}

func (j *job) files() (*files, error) {
	f := &files{filepath.Join(j.temp, "_step", short()), j}
	if err := os.MkdirAll(f.dir, 0o777); err != nil {
		return nil, err
	}
	for _, n := range fileVars {
		p := filepath.Join(f.dir, n)
		if err := os.WriteFile(p, nil, 0o666); err != nil {
			return nil, err
		}
		os.Chmod(p, 0o666)
	}
	return f, nil
}

func (f *files) env(env map[string]string, path func(string) string) {
	for k, n := range fileVars {
		p := path(filepath.Join(f.dir, n))
		env["GITHUB_"+k], env["FORGE_"+k] = p, p
	}
}

func (f *files) collect(fx *effects) error {
	defer os.RemoveAll(f.dir)
	read := func(n string) string {
		p := filepath.Join(f.dir, n)
		if s, err := os.Lstat(p); err != nil || !s.Mode().IsRegular() || s.Size() > 16<<20 {
			return ""
		}
		b, _ := os.ReadFile(p)
		return strings.TrimPrefix(string(b), "\ufeff")
	}
	for n, to := range map[string]map[string]string{"output": fx.outputs, "env": fx.env, "state": fx.state} {
		if err := parseFile(read(n), to); err != nil {
			return fmt.Errorf("the file for %s can't be read: %w", n, err)
		}
	}
	delete(fx.env, "NODE_OPTIONS") // would run code in actions that follow
	for k := range fx.env {
		if u := strings.ToUpper(k); strings.HasPrefix(u, "GITHUB_") || strings.HasPrefix(u, "FORGE_") || strings.HasPrefix(u, "RUNNER_") {
			delete(fx.env, k)
		}
	}
	for _, l := range strings.Split(read("path"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			fx.paths = append(fx.paths, l)
		}
	}
	f.j.pub.addSummary(read("summary"))
	return nil
}

// parseFile reads lines like name=value and name<<END ... END.
func parseFile(s string, to map[string]string) error {
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSuffix(lines[i], "\r")
		if l == "" {
			continue
		}
		eq, here := strings.IndexByte(l, '='), strings.Index(l, "<<")
		switch {
		case here > 0 && (eq < 0 || here < eq):
			end := l[here+2:]
			var v []string
			for i++; ; i++ {
				if i >= len(lines) {
					return fmt.Errorf("the end %q is missing", end)
				}
				x := strings.TrimSuffix(lines[i], "\r")
				if x == end {
					break
				}
				v = append(v, x)
			}
			to[l[:here]] = strings.Join(v, "\n")
		case eq > 0:
			to[l[:eq]] = l[eq+1:]
		default:
			return fmt.Errorf("the line %q has no =", l)
		}
	}
	return nil
}

func hashFiles(root string, patterns []string) (string, error) {
	l, err := find(root, patterns)
	if err != nil || len(l) == 0 {
		return "", err
	}
	all := sha256.New()
	for _, p := range l {
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		all.Write(h.Sum(nil))
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}

// find lists the files below a directory that fit patterns.
func find(root string, patterns []string) ([]string, error) {
	type rule struct {
		p   string
		not bool
	}
	var rules []rule
	for _, p := range patterns {
		for _, l := range strings.Split(p, "\n") {
			if l = strings.TrimSpace(l); l == "" || l[0] == '#' {
				continue
			}
			l, not := strings.CutPrefix(l, "!")
			l = strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(l), filepath.ToSlash(root)+"/"), "./")
			rules = append(rules, rule{strings.TrimSuffix(l, "/"), not})
		}
	}
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		r, _ := filepath.Rel(root, p)
		r = filepath.ToSlash(r)
		ok := false
		for _, x := range rules {
			if glob.Match(x.p, r) || glob.Match(x.p+"/**", r) || x.p == "." {
				ok = !x.not
			}
		}
		if ok {
			if s, err := os.Stat(p); err == nil && s.Mode().IsRegular() {
				out = append(out, p)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// vars puts the environment of a step together.
func (s *scope) vars(step map[string]string) map[string]string {
	env := s.j.system(s)
	maps.Copy(env, s.j.environ(s, step))
	if _, ok := env["HOME"]; !ok && s.j.m.home() != "" {
		env["HOME"] = s.j.m.home()
	}
	return env
}

func (j *job) pathList() []string { j.mu.Lock(); defer j.mu.Unlock(); return slices.Clone(j.paths) }

func (s *scope) script(ctx context.Context, x *flow.Step, step map[string]string, l *stepLog, fx *effects) error {
	j := s.j
	e := s.expr(step)
	run, err := flow.Fill(x.Run, e)
	if err != nil {
		return err
	}
	shell, dir := x.Shell, x.Dir
	if s.up == nil {
		shell = or(or(shell, j.t.Job.Defaults.Shell), j.t.Default.Shell)
		dir = or(or(dir, j.t.Job.Defaults.Dir), j.t.Default.Dir)
	}
	if shell, err = flow.Fill(shell, e); err != nil {
		return err
	}
	if dir, err = flow.Fill(dir, e); err != nil {
		return err
	}
	at := j.m.path(j.space)
	if dir != "" {
		if path.IsAbs(dir) || filepath.IsAbs(dir) {
			at = dir
		} else {
			at = path.Join(at, dir)
		}
	}
	name, args, before, err := j.shell(ctx, shell)
	if err != nil {
		return err
	}
	file := filepath.Join(j.temp, short()+name)
	if err := os.WriteFile(file, []byte(before+run+"\n"), 0o755); err != nil {
		return err
	}
	defer os.Remove(file)
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "{0}", j.m.path(file))
	}
	env := s.vars(step)
	f, err := j.files()
	if err != nil {
		return err
	}
	f.env(env, j.m.path)
	head, _, more := strings.Cut(strings.TrimSpace(run), "\n")
	fmt.Fprintf(l, "##[group]Run %s\n", head)
	if more {
		for _, y := range strings.Split(strings.TrimRight(run, "\n"), "\n") {
			fmt.Fprintln(l, "\x1b[36;1m"+strings.TrimSuffix(y, "\r")+"\x1b[0m")
		}
	}
	fmt.Fprintf(l, "shell: %s\n", strings.ReplaceAll(strings.Join(args, " "), j.m.path(file), "{0}"))
	if vis := j.environ(s, step); len(vis) > 0 {
		fmt.Fprintln(l, "env:")
		for _, k := range flow.Keys(vis) {
			fmt.Fprintf(l, "  %s: %s\n", k, strings.ReplaceAll(vis[k], "\n", "\n    "))
		}
	}
	fmt.Fprintln(l, "##[endgroup]")
	l.fx = fx
	n, err := j.m.run(ctx, command{args: args, env: env, dir: at, path: j.pathList(), out: l})
	l.close()
	l.fx = nil
	if e := f.collect(fx); e != nil && err == nil {
		err = e
	}
	if err == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && n != 0 {
		err = fmt.Errorf("process completed with exit code %d", n)
	}
	return err
}

func (j *job) shell(ctx context.Context, s string) (ending string, args []string, before string, err error) {
	switch s {
	case "":
		if runtime.GOOS == "windows" {
			return j.shell(ctx, "pwsh")
		}
		if j.m.has(ctx, "bash") {
			return ".sh", []string{"bash", "-e", "{0}"}, "", nil
		}
		return ".sh", []string{"sh", "-e", "{0}"}, "", nil
	case "bash":
		return ".sh", []string{"bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "{0}"}, "", nil
	case "sh":
		return ".sh", []string{"sh", "-e", "{0}"}, "", nil
	case "python":
		if !j.m.has(ctx, "python") && j.m.has(ctx, "python3") {
			return ".py", []string{"python3", "{0}"}, "", nil
		}
		return ".py", []string{"python", "{0}"}, "", nil
	case "node":
		return ".mjs", []string{"node", "{0}"}, "", nil
	case "pwsh", "powershell":
		return ".ps1", []string{s, "-command", ". '{0}'"}, "$ErrorActionPreference = 'stop'\n", nil
	case "cmd":
		return ".cmd", []string{"cmd", "/D", "/E:ON", "/V:OFF", "/S", "/C", "CALL {0}"}, "@echo off\n", nil
	}
	w, err := words(s)
	if err != nil {
		return "", nil, "", err
	}
	if !strings.Contains(s, "{0}") {
		return "", nil, "", fmt.Errorf("the shell %q has no {0} for the script", s)
	}
	return ".script", w, "", nil
}

func (s *scope) uses(ctx context.Context, x *flow.Step, step map[string]string, l *stepLog, fx *effects) error {
	j := s.j
	if s.depth >= 10 {
		return errors.New("actions use each other more than ten levels deep")
	}
	e := s.expr(step)
	with := map[string]string{}
	for k, v := range x.With {
		y, err := flow.Deep(v, e)
		if err != nil {
			return fmt.Errorf("with %s: %w", k, err)
		}
		with[strings.ToLower(k)] = flow.Text(y)
	}
	show := func(name string) {
		fmt.Fprintf(l, "##[group]Run %s\n", name)
		if len(with) > 0 {
			fmt.Fprintln(l, "with:")
			for _, k := range flow.Keys(with) {
				if with[k] != "" {
					fmt.Fprintf(l, "  %s: %s\n", k, strings.ReplaceAll(with[k], "\n", "\n    "))
				}
			}
		}
		fmt.Fprintln(l, "##[endgroup]")
	}
	if f := builtin(x.Uses); f != nil {
		show(x.Uses)
		l.fx = fx
		defer func() { l.fx = nil }()
		return f(ctx, &inner{s: s, l: l, with: with, step: step, fx: fx, name: stepName(s, x)})
	}
	if img, ok := strings.CutPrefix(x.Uses, "docker://"); ok {
		show(x.Uses)
		a := &action{Name: x.Uses}
		a.Runs.Image, a.Runs.Entrypoint = "docker://"+img, with["entrypoint"]
		if w, err := words(with["args"]); err != nil {
			return err
		} else {
			for _, y := range w {
				a.Runs.Args = append(a.Runs.Args, y)
			}
		}
		return s.dockerAction(ctx, a, "", with, step, l, fx, "")
	}
	dir, repo, ref := "", "", ""
	if strings.HasPrefix(x.Uses, "./") || strings.HasPrefix(x.Uses, ".\\") {
		dir = filepath.Join(j.space, filepath.FromSlash(x.Uses))
		if s.up != nil {
			// Inside an action, ./ is still the repository that is checked out.
			repo, ref = "", ""
		}
	} else {
		d, err := j.fetchAction(ctx, l, x.Uses)
		if err != nil {
			return err
		}
		dir = d
		n, r, _ := strings.Cut(x.Uses, "@")
		if p := strings.SplitN(n, "/", 3); len(p) > 1 {
			repo = p[0] + "/" + p[1]
		}
		ref = r
	}
	a, err := readAction(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", x.Uses, err)
	}
	for k, i := range a.Inputs {
		if _, ok := with[strings.ToLower(k)]; !ok && i.Default != nil {
			y, err := flow.Deep(i.Default, e)
			if err != nil {
				return fmt.Errorf("the default of %s: %w", k, err)
			}
			with[strings.ToLower(k)] = flow.Text(y)
		}
	}
	show(x.Uses)
	in := &scope{j: j, up: s, inputs: map[string]any{}, steps: map[string]any{}, env: step, depth: s.depth + 1, bg: map[string]*background{},
		action: map[string]any{"action_path": j.m.path(dir), "action_repository": repo, "action_ref": ref, "action": or(x.ID, strings.Map(func(r rune) rune {
			if r == '/' || r == '.' || r == '@' {
				return '_'
			}
			return r
		}, "__"+repo))}}
	for k, v := range with {
		in.inputs[k] = v
	}
	switch u := a.Runs.Using; {
	case u == "composite":
		return in.composite(ctx, a, l, fx)
	case strings.HasPrefix(u, "node"):
		return in.nodeAction(ctx, x, a, dir, with, step, l, fx)
	case u == "docker":
		return in.dockerAction(ctx, a, dir, with, step, l, fx, stepName(s, x))
	default:
		return fmt.Errorf("%s runs with %q, which isn't known here", x.Uses, u)
	}
}

func inputEnv(env, with map[string]string) {
	for k, v := range with {
		env["INPUT_"+strings.ToUpper(strings.ReplaceAll(k, " ", "_"))] = v
	}
}

// runtimeEnv is what the libraries that actions are written with look for.
func (j *job) runtimeEnv(env map[string]string) {
	env["ACTIONS_RUNTIME_URL"] = j.t.URL + "/_ci/"
	env["ACTIONS_RUNTIME_TOKEN"] = j.t.Runtime
	env["ACTIONS_CACHE_URL"] = j.t.URL + "/_ci/"
	env["ACTIONS_RESULTS_URL"] = j.t.URL + "/_ci/"
}

// composite runs the steps of an action within the log of the step around it.
func (s *scope) composite(ctx context.Context, a *action, l *stepLog, fx *effects) error {
	var wrong error
	for _, x := range a.steps {
		env, err := envMap(x.Env, s.expr(nil))
		run := false
		if err == nil {
			run, err = flow.If(x.If, s.expr(env))
		}
		if err != nil {
			return err
		}
		if !run {
			s.record(x.ID, nil, "skipped", "skipped")
			continue
		}
		c := &effects{env: map[string]string{}, outputs: map[string]string{}, state: map[string]string{}}
		if x.Run != "" {
			c.err = s.script(ctx, x, env, l, c)
		} else {
			c.err = s.uses(ctx, x, env, l, c)
		}
		if !s.settle(x, nil, c) && wrong == nil {
			wrong = c.err
		} else if c.err != nil {
			l.errorf("%s", upper(c.err.Error()))
		}
	}
	for k, o := range a.Outputs {
		v, err := flow.Fill(o.Value, s.expr(nil))
		if err != nil {
			return fmt.Errorf("the output %s: %w", k, err)
		}
		fx.outputs[k] = v
	}
	return wrong
}
