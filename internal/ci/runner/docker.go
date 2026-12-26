package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
)

// inside is where containers see the work directory of the runner.
const inside = "/__w"

// box is a container that the steps of a job run in.
type box struct {
	id, work, homeDir string
	user              string
}

func docker(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	x := exec.Command("docker", args...)
	x.Stdin, x.Stdout, x.Stderr = in, out, out
	n, err := start(ctx, x, 0)
	if err == nil && n != 0 {
		err = fmt.Errorf("docker %s ended with %d", args[0], n)
	}
	return err
}

func dockerOut(ctx context.Context, args ...string) (string, error) {
	var o, e bytes.Buffer
	x := exec.CommandContext(ctx, "docker", args...)
	x.Stdout, x.Stderr = &o, &e
	if err := x.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %s", args[0], strings.TrimSpace(e.String()))
	}
	return strings.TrimSpace(o.String()), nil
}

func (b *box) path(p string) string {
	if r, err := filepath.Rel(b.work, p); err == nil && !strings.HasPrefix(r, "..") {
		return path.Join(inside, filepath.ToSlash(r))
	}
	return p
}

func (b *box) host(p string) string {
	if r, ok := strings.CutPrefix(path.Clean(p), inside); ok && (r == "" || r[0] == '/') {
		return filepath.Join(b.work, filepath.FromSlash(r))
	}
	return ""
}

func (b *box) home() string { return b.homeDir }
func (b *box) close()       {}

func (b *box) has(ctx context.Context, p string) bool {
	return exec.CommandContext(ctx, "docker", "exec", b.id, "sh", "-c", "command -v "+p).Run() == nil
}

func (b *box) run(ctx context.Context, c command) (int, error) {
	// The environment goes through a file, so that no other process sees it.
	args := []string{"exec", "-i"}
	if c.dir != "" {
		args = append(args, "-w", c.dir)
	}
	env := map[string]string{}
	for k, v := range c.env {
		env[k] = v
	}
	if len(c.path) > 0 {
		p, _ := dockerOut(ctx, "exec", b.id, "printenv", "PATH")
		env["PATH"] = strings.Join(append(slices.Clone(c.path), p), ":")
	}
	x := exec.Command("docker")
	x.Env = os.Environ()
	for _, k := range flow.Keys(env) {
		// With only a name, docker takes the value from its own environment.
		args = append(args, "-e", k)
		x.Env = append(x.Env, k+"="+env[k])
	}
	// The process group is noted, as docker exec doesn't pass signals on.
	tag := "/tmp/.pid-" + short()
	args = append(args, b.id, "sh", "-c", `echo $$ >"$0"; exec "$@"`, tag)
	x.Args = append(append([]string{"docker"}, args...), c.args...)
	x.Stdin, x.Stdout, x.Stderr = c.in, c.out, c.out
	stop := context.AfterFunc(ctx, func() {
		kill := func(s string) {
			exec.Command("docker", "exec", b.id, "sh", "-c", `p=$(cat "$0") && { kill -`+s+` -$p 2>/dev/null || kill -`+s+` $p; }`, tag).Run()
		}
		kill("INT")
		time.Sleep(c.grace + 5*time.Second)
		kill("TERM")
		time.Sleep(2 * time.Second)
		kill("KILL")
	})
	defer stop()
	n, err := start(context.WithoutCancel(ctx), x, 0)
	return n, err
}

func short() string { b := make([]byte, 5); rand.Read(b); return hex.EncodeToString(b) }

// spec is a container as a workflow describes it.
type spec struct {
	image, user, password string
	env                   map[string]string
	ports, volumes        []string
	options, command      string
	entrypoint            string
}

func readSpec(v any) (*spec, error) {
	if s, ok := v.(string); ok {
		v = map[string]any{"image": s}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("a container is a name or an object")
	}
	s := &spec{image: flow.Text(m["image"]), options: flow.Text(m["options"]), command: flow.Text(m["command"]), entrypoint: flow.Text(m["entrypoint"]), env: map[string]string{}}
	s.image = strings.TrimPrefix(s.image, "docker://")
	if e, ok := m["env"].(map[string]any); ok {
		for k, v := range e {
			s.env[k] = flow.Text(v)
		}
	}
	if c, ok := m["credentials"].(map[string]any); ok {
		s.user, s.password = flow.Text(c["username"]), flow.Text(c["password"])
	}
	for k, to := range map[string]*[]string{"ports": &s.ports, "volumes": &s.volumes} {
		if l, ok := m[k].([]any); ok {
			for _, x := range l {
				*to = append(*to, flow.Text(x))
			}
		}
	}
	return s, nil
}

// fine are options that can't be used to get out of a container.
var fine = regexp.MustCompile(`^--?(health-[a-z-]+|no-healthcheck|user|u|hostname|h|env|e|shm-size|memory|m|cpus|cpu-shares|tmpfs|ulimit|entrypoint|label|l|workdir|w|init|platform|stop-signal|network-alias|tty|t|rm)(=|$)`)

// checkOptions splits options like a shell and refuses what could reach the
// machine around the container, where that isn't there for this job alone.
func (s *spec) checkOptions(strict bool) ([]string, error) {
	l, err := words(s.options)
	if err != nil || !strict {
		return l, err
	}
	for _, v := range s.volumes {
		if src, _, ok := strings.Cut(v, ":"); ok && strings.ContainsAny(src, "/.~") {
			return nil, fmt.Errorf("the volume %q would reach the machine outside, which isn't allowed here", v)
		}
	}
	for i, x := range l {
		if strings.HasPrefix(x, "-") {
			if !fine.MatchString(x) {
				return nil, fmt.Errorf("the container option %q isn't allowed here", x)
			}
		} else if i == 0 || !strings.HasPrefix(l[i-1], "-") {
			return nil, fmt.Errorf("the container option %q isn't allowed here", x)
		}
	}
	return l, nil
}

func words(s string) ([]string, error) {
	var out []string
	var b strings.Builder
	in, q := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0 && c == q:
			q = 0
		case q != '\'' && c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
			in = true
		case q == 0 && (c == '"' || c == '\''):
			q, in = c, true
		case q == 0 && (c == ' ' || c == '\t' || c == '\n'):
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if q != 0 {
		return nil, errors.New("a quote isn't closed")
	}
	if in {
		out = append(out, b.String())
	}
	return out, nil
}

func (j *job) pull(ctx context.Context, s *spec) error {
	if s.password != "" {
		reg := "docker.io"
		if h, _, ok := strings.Cut(s.image, "/"); ok && strings.ContainsAny(h, ".:") {
			reg = h
		}
		if err := docker(ctx, strings.NewReader(s.password), j.w(), "login", reg, "-u", s.user, "--password-stdin"); err != nil {
			return err
		}
	}
	if _, err := dockerOut(ctx, "image", "inspect", "-f", "x", s.image); err == nil && !strings.HasSuffix(s.image, ":latest") {
		return nil
	}
	fmt.Fprintf(j.w(), "##[command]docker pull %s\n", s.image)
	var err error
	for i := range 3 {
		if err = docker(ctx, nil, j.w(), "pull", "-q", s.image); err == nil || ctx.Err() != nil {
			return err
		}
		time.Sleep(time.Duration(i+1) * 2 * time.Second)
	}
	if _, e := dockerOut(ctx, "image", "inspect", "-f", "x", s.image); e == nil {
		return nil // an older copy is better than nothing
	}
	return err
}

// containers starts the network, the services and the job's own container.
func (j *job) containers(ctx context.Context, own any, services map[string]any) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("this job needs containers, and the runner has no docker")
	}
	label := fmt.Sprintf("forge.job=%d", j.t.JobID)
	j.network = "job-" + short()
	if _, err := dockerOut(ctx, "network", "create", "--label", label, j.network); err != nil {
		return err
	}
	ctxs := map[string]any{}
	for _, n := range flow.Keys(services) {
		s, err := readSpec(services[n])
		if err != nil {
			return fmt.Errorf("service %s: %w", n, err)
		}
		if s.image == "" {
			continue // an expression that gave nothing switches a service off
		}
		if j.t.Strict && len(s.ports) > 0 && own == nil {
			return fmt.Errorf("service %s: ports can't be opened here", n)
		}
		id, err := j.create(ctx, s, n, label, nil)
		if err != nil {
			return fmt.Errorf("service %s: %w", n, err)
		}
		j.boxes = append(j.boxes, id)
		if _, err := dockerOut(ctx, "start", id); err != nil {
			return fmt.Errorf("service %s: %w", n, err)
		}
		ports := map[string]any{}
		if out, err := dockerOut(ctx, "port", id); err == nil {
			for _, l := range strings.Split(out, "\n") {
				if a, b, ok := strings.Cut(l, " -> "); ok {
					p, _, _ := strings.Cut(a, "/")
					ports[p] = b[strings.LastIndex(b, ":")+1:]
				}
			}
		}
		ctxs[n] = map[string]any{"id": id, "network": j.network, "ports": ports}
		if err := j.healthy(ctx, n, id); err != nil {
			docker(ctx, nil, j.w(), "logs", "--tail", "50", id)
			return err
		}
	}
	j.jobCtx["services"] = ctxs
	if own == nil {
		return nil
	}
	s, err := readSpec(own)
	if err != nil {
		return err
	}
	if s.image == "" {
		return nil
	}
	id, err := j.create(ctx, s, "", label, []string{"-v", j.work + ":" + inside, "-w", inside, "--entrypoint", "tail"})
	if err != nil {
		return err
	}
	j.boxes = append(j.boxes, id)
	if _, err := dockerOut(ctx, "start", id); err != nil {
		return err
	}
	j.jobCtx["container"] = map[string]any{"id": id, "network": j.network}
	h, _ := dockerOut(ctx, "exec", id, "sh", "-c", "echo ~")
	j.m = &box{id: id, work: j.work, homeDir: h}
	return nil
}

func (j *job) create(ctx context.Context, s *spec, name, label string, more []string) (string, error) {
	opts, err := s.checkOptions(j.t.Strict)
	if err != nil {
		return "", err
	}
	if err := j.pull(ctx, s); err != nil {
		return "", err
	}
	args := []string{"create", "--label", label, "--network", j.network, "--pids-limit", "4096", "--add-host", "host.docker.internal:host-gateway"}
	if name != "" {
		args = append(args, "--network-alias", name)
	}
	for _, p := range s.ports {
		args = append(args, "-p", p)
	}
	for _, v := range s.volumes {
		args = append(args, "-v", v)
	}
	x := exec.CommandContext(ctx, "docker")
	x.Env = os.Environ()
	for _, k := range flow.Keys(s.env) {
		args = append(args, "-e", k)
		x.Env = append(x.Env, k+"="+s.env[k])
	}
	if more == nil && s.entrypoint != "" {
		args = append(args, "--entrypoint", s.entrypoint)
	}
	args = append(append(append(args, opts...), more...), s.image)
	if more != nil {
		args = append(args, "-f", "/dev/null")
	} else if s.command != "" {
		w, err := words(s.command)
		if err != nil {
			return "", err
		}
		args = append(args, w...)
	}
	x.Args = append([]string{"docker"}, args...)
	var o, e bytes.Buffer
	x.Stdout, x.Stderr = &o, &e
	if err := x.Run(); err != nil {
		return "", errors.New(strings.TrimSpace(e.String()))
	}
	return strings.TrimSpace(o.String()), nil
}

func (j *job) healthy(ctx context.Context, name, id string) error {
	for i := 0; ; i++ {
		s, err := dockerOut(ctx, "inspect", "-f", "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}", id)
		switch {
		case err != nil:
			return err
		case s == "healthy" || s == "running":
			return nil
		case s != "starting":
			return fmt.Errorf("the service %s is %s", name, s)
		case i > 60:
			return fmt.Errorf("the service %s doesn't get healthy", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (j *job) removeContainers() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, id := range j.boxes {
		dockerOut(ctx, "rm", "-f", "-v", id)
	}
	if j.network != "" {
		dockerOut(ctx, "network", "rm", j.network)
	}
}
