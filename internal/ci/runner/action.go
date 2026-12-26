package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
)

// action is the file that describes an action.
type action struct {
	Name   string `yaml:"name"`
	Inputs map[string]struct {
		Default  any  `yaml:"default"`
		Required bool `yaml:"required"`
	} `yaml:"inputs"`
	Outputs map[string]struct {
		Value string `yaml:"value"`
	} `yaml:"outputs"`
	Runs struct {
		Using          string            `yaml:"using"`
		Main           string            `yaml:"main"`
		Pre            string            `yaml:"pre"`
		PreIf          string            `yaml:"pre-if"`
		Post           string            `yaml:"post"`
		PostIf         string            `yaml:"post-if"`
		Image          string            `yaml:"image"`
		Entrypoint     string            `yaml:"entrypoint"`
		PreEntrypoint  string            `yaml:"pre-entrypoint"`
		PostEntrypoint string            `yaml:"post-entrypoint"`
		Args           []any             `yaml:"args"`
		Env            map[string]string `yaml:"env"`
		Steps          yaml.Node         `yaml:"steps"`
	} `yaml:"runs"`
	steps []*flow.Step
}

func readAction(dir string) (*action, error) {
	for _, n := range []string{"action.yml", "action.yaml"} {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		a := &action{}
		if err := yaml.Unmarshal(b, a); err != nil {
			return nil, err
		}
		if a.Runs.Using == "composite" {
			if a.steps, err = flow.Steps(&a.Runs.Steps); err != nil {
				return nil, err
			}
		}
		return a, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil {
		a := &action{Name: filepath.Base(dir)}
		a.Runs.Using, a.Runs.Image = "docker", "Dockerfile"
		return a, nil
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, errors.New("there is nothing there; is the repository checked out?")
	}
	return nil, errors.New("there is no action.yml")
}

var reUses = regexp.MustCompile(`^([\w.-]+/[\w.-]+)((?:/[^@]+)?)@([\w./+-]+)$`)

var fetching sync.Mutex

// fetchAction gets a repository with an action: from this server if it is
// here, and otherwise from where the server says.
func (j *job) fetchAction(ctx context.Context, l *stepLog, uses string) (string, error) {
	m := reUses.FindStringSubmatch(uses)
	if m == nil || strings.Contains(uses, "..") {
		return "", fmt.Errorf("%q isn't an action; write owner/name@version", uses)
	}
	repo, sub, ref := m[1], m[2], m[3]
	fetching.Lock()
	defer fetching.Unlock()
	dir := filepath.Join(j.work, "_actions", filepath.FromSlash(repo), strings.ReplaceAll(ref, "/", "~"))
	if _, err := os.Stat(filepath.Join(dir, ".done")); err == nil {
		if s, _ := os.Stat(filepath.Join(dir, ".done")); isCommit(ref) || time.Since(s.ModTime()) < time.Hour {
			return filepath.Join(dir, filepath.FromSlash(sub)), nil
		}
	}
	base, auth := "", ""
	if j.t.URL != "" {
		q, _ := http.NewRequestWithContext(ctx, "GET", outer(j.t.URL)+"/api/v3/repos/"+repo, nil)
		q.Header.Set("Authorization", "Bearer "+j.t.Token)
		if r, err := client.Do(q); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				base, auth = outer(j.t.URL), j.t.Token
			}
		}
	}
	if base == "" {
		if base = strings.TrimSuffix(j.t.Actions, "/"); base == "" {
			return "", fmt.Errorf("there is no repository %s here", repo)
		}
	}
	fmt.Fprintf(l, "Fetch %s from %s\n", uses, base)
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var err error
	for i := range 3 {
		if err = Fetch(ctx, dir, base+"/"+repo, ref, auth); err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(i) * 2 * time.Second)
	}
	if err != nil {
		return "", fmt.Errorf("%s can't be fetched: %w", uses, err)
	}
	return filepath.Join(dir, filepath.FromSlash(sub)), os.WriteFile(filepath.Join(dir, ".done"), nil, 0o644)
}

func isCommit(s string) bool {
	return regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`).MatchString(s)
}

// outer is how the machine around the containers reaches itself.
func outer(url string) string {
	return strings.Replace(url, "://host.docker.internal", "://127.0.0.1", 1)
}

// gitEnv gives git a token without writing it anywhere others can read.
func gitEnv(base, token string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
	for _, k := range keepEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if token != "" {
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http."+base+"/.extraheader", "GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+basic(token))
	}
	return env
}

// Fetch checks out one version of a repository, without its history.
func Fetch(ctx context.Context, dir, url, ref, token string) error {
	base := url
	if i := strings.Index(url, "://"); i > 0 {
		if k := strings.IndexByte(url[i+3:], '/'); k > 0 {
			base = url[:i+3+k]
		}
	}
	env := gitEnv(base, token)
	git := func(args ...string) (string, error) {
		x := exec.CommandContext(ctx, "git", args...)
		x.Dir, x.Env = dir, env
		b, err := x.CombinedOutput()
		if err != nil {
			err = errors.New(strings.TrimSpace(string(b)))
		}
		return string(b), err
	}
	format := "sha1"
	if out, err := git("ls-remote", url, "HEAD"); err != nil {
		return err
	} else if f := strings.Fields(out); len(f) > 0 && len(f[0]) == 64 {
		format = "sha256"
	}
	if _, err := git("init", "-q", "--object-format="+format, "."); err != nil {
		return err
	}
	if _, err := git("fetch", "-q", "--depth=1", "--no-tags", url, ref); err != nil {
		return err
	}
	_, err := git("-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD")
	return err
}

// node finds a Node.js that steps can use, and fetches one if there is none.
func (j *job) node(ctx context.Context, l *stepLog, using string) (string, error) {
	if j.m.has(ctx, "node") {
		return "node", nil
	}
	major := map[string]string{"node20": "20", "node24": "24"}[using]
	if major == "" {
		major = "24"
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" || runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return "", errors.New("the action needs Node.js, which isn't installed")
	}
	dir := filepath.Join(j.work, "_tool", "_node"+major)
	exe := filepath.Join(dir, "bin", "node")
	fetching.Lock()
	defer fetching.Unlock()
	if _, err := os.Stat(exe); err == nil {
		return j.m.path(exe), nil
	}
	const site = "https://nodejs.org/dist/"
	r, err := get(ctx, site+"index.json")
	if err != nil {
		return "", fmt.Errorf("the action needs Node.js, and none can be fetched: %w", err)
	}
	var vs []struct{ Version string }
	err = json.NewDecoder(r).Decode(&vs)
	r.Close()
	if err != nil {
		return "", err
	}
	for _, v := range vs {
		if !strings.HasPrefix(v.Version, "v"+major+".") {
			continue
		}
		n := fmt.Sprintf("node-%s-%s-%s", v.Version, runtime.GOOS, arch)
		fmt.Fprintf(l, "Fetch Node.js %s\n", v.Version)
		r, err := get(ctx, site+v.Version+"/"+n+".tar.gz")
		if err != nil {
			return "", err
		}
		defer r.Close()
		z, err := gzip.NewReader(r)
		if err != nil {
			return "", err
		}
		t := tar.NewReader(z)
		for {
			h, err := t.Next()
			if err != nil {
				return "", fmt.Errorf("the archive of Node.js: %w", err)
			}
			if h.Name != n+"/bin/node" {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
				return "", err
			}
			f, err := os.OpenFile(exe+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(f, t)
			if e := f.Close(); err == nil {
				err = e
			}
			if err == nil {
				err = os.Rename(exe+".new", exe)
			}
			return j.m.path(exe), err
		}
	}
	return "", errors.New("the action needs a version of Node.js that isn't there")
}

var client = &http.Client{Timeout: 30 * time.Minute}

func get(ctx context.Context, url string) (io.ReadCloser, error) {
	q, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	r, err := client.Do(q)
	if err != nil {
		return nil, err
	}
	if r.StatusCode != 200 {
		r.Body.Close()
		return nil, fmt.Errorf("%s answered %s", url, r.Status)
	}
	return r.Body, nil
}

func (s *scope) nodeAction(ctx context.Context, x *flow.Step, a *action, dir string, with, step map[string]string, l *stepLog, fx *effects) error {
	j := s.j
	node, err := j.node(ctx, l, a.Runs.Using)
	if err != nil {
		return err
	}
	state := map[string]string{}
	do := func(ctx context.Context, file string, l *stepLog, fx *effects) error {
		env := s.vars(nil)
		inputEnv(env, with)
		j.runtimeEnv(env)
		for k, v := range state {
			env["STATE_"+k] = v
		}
		f, err := j.files()
		if err != nil {
			return err
		}
		f.env(env, j.m.path)
		l.fx = fx
		n, err := j.m.run(ctx, command{args: []string{node, j.m.path(filepath.Join(dir, filepath.FromSlash(file)))}, env: env, dir: j.m.path(j.space), path: j.pathList(), out: l})
		l.close()
		l.fx = nil
		if e := f.collect(fx); e != nil && err == nil {
			err = e
		}
		for k, v := range fx.state {
			state[k] = v
		}
		if err == nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && n != 0 {
			err = fmt.Errorf("the action ended with exit code %d", n)
		}
		return err
	}
	if a.Runs.Pre != "" {
		if yes, err := flow.If(or(a.Runs.PreIf, "always()"), s.expr(nil)); err == nil && yes {
			if err := do(ctx, a.Runs.Pre, l, fx); err != nil {
				return err
			}
		}
	}
	if a.Runs.Post != "" {
		j.after(&post{name: stepName(s.up, x), cond: a.Runs.PostIf, s: s, run: func(ctx context.Context, l *stepLog) error {
			c := &effects{env: map[string]string{}, outputs: map[string]string{}, state: map[string]string{}}
			err := do(ctx, a.Runs.Post, l, c)
			j.apply(c)
			return err
		}})
	}
	return do(ctx, a.Runs.Main, l, fx)
}

func (j *job) after(p *post) { j.mu.Lock(); j.posts = append(j.posts, p); j.mu.Unlock() }

// dockerAction runs an action that is a container.
func (s *scope) dockerAction(ctx context.Context, a *action, dir string, with, step map[string]string, l *stepLog, fx *effects, name string) error {
	j := s.j
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("this action is a container, and the runner has no docker")
	}
	img, ok := strings.CutPrefix(a.Runs.Image, "docker://")
	if ok {
		j.cur = l
		if err := j.pull(ctx, &spec{image: img}); err != nil {
			return err
		}
	} else {
		img = "forge-action-" + short()
		fmt.Fprintln(l, "##[group]Build the container")
		file := filepath.Join(dir, filepath.FromSlash(a.Runs.Image))
		err := docker(ctx, nil, l, "build", "-t", img, "-f", file, filepath.Dir(file))
		fmt.Fprintln(l, "##[endgroup]")
		if err != nil {
			return err
		}
		j.after(&post{name: "containers of " + or(name, a.Name), s: s, run: func(ctx context.Context, _ *stepLog) error {
			dockerOut(ctx, "rmi", "-f", img)
			return nil
		}})
	}
	e := s.expr(step)
	var args []string
	for _, x := range a.Runs.Args {
		v, err := flow.Deep(x, e)
		if err != nil {
			return err
		}
		args = append(args, flow.Text(v))
	}
	state := map[string]string{}
	const ws = "/github/workspace"
	do := func(ctx context.Context, entry string, args []string, l *stepLog, fx *effects) error {
		env := s.vars(step)
		for k, v := range a.Runs.Env {
			y, err := flow.Fill(v, e)
			if err != nil {
				return err
			}
			env[k] = y
		}
		inputEnv(env, with)
		j.runtimeEnv(env)
		for k, v := range state {
			env["STATE_"+k] = v
		}
		f, err := j.files()
		if err != nil {
			return err
		}
		at := (&box{work: j.work}).path
		f.env(env, at)
		env["GITHUB_WORKSPACE"], env["FORGE_WORKSPACE"], env["HOME"] = ws, ws, at(filepath.Join(j.temp, "_home"))
		env["GITHUB_EVENT_PATH"], env["RUNNER_TEMP"] = at(filepath.Join(j.temp, "event.json")), at(j.temp)
		c := []string{"run", "--rm", "-i", "--label", fmt.Sprintf("forge.job=%d", j.t.JobID), "-v", j.work + ":" + inside, "-v", j.space + ":" + ws, "-w", ws, "--pids-limit", "4096"}
		if j.network != "" {
			c = append(c, "--network", j.network)
		}
		if entry != "" {
			c = append(c, "--entrypoint", entry)
		}
		x := exec.Command("docker")
		x.Env = os.Environ()
		for _, k := range flow.Keys(env) {
			if k == "PATH" {
				continue
			}
			c = append(c, "-e", k)
			x.Env = append(x.Env, k+"="+env[k])
		}
		x.Args = append(append(append([]string{"docker"}, c...), img), args...)
		x.Stdout, x.Stderr = l, l
		l.fx = fx
		n, err := start(ctx, x, 0)
		l.close()
		l.fx = nil
		if e := f.collect(fx); e != nil && err == nil {
			err = e
		}
		for k, v := range fx.state {
			state[k] = v
		}
		if err == nil && n != 0 {
			err = fmt.Errorf("the action ended with exit code %d", n)
		}
		return err
	}
	if a.Runs.PreEntrypoint != "" {
		if err := do(ctx, a.Runs.PreEntrypoint, nil, l, fx); err != nil {
			return err
		}
	}
	if a.Runs.PostEntrypoint != "" {
		j.after(&post{name: or(name, a.Name), cond: a.Runs.PostIf, s: s, run: func(ctx context.Context, l *stepLog) error {
			return do(ctx, a.Runs.PostEntrypoint, nil, l, &effects{env: map[string]string{}, outputs: map[string]string{}, state: map[string]string{}})
		}})
	}
	return do(ctx, a.Runs.Entrypoint, args, l, fx)
}
