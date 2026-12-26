package ai

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// file is a file for the agent, by its place in the folder.
type file struct {
	name string
	data []byte
}

// How much of an answer is read. The rest is thrown away.
const most = 2 << 20

type bounded struct {
	b   bytes.Buffer
	max int
}

func (w *bounded) Write(p []byte) (int, error) {
	if room := w.max - w.b.Len(); room > 0 {
		w.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// command puts the arguments together. The task goes to the input, unless the
// command has a place for it.
func (g *Agent) command(task string) (args []string, in string) {
	in = task
	args = slices.Clone(g.Command)
	at := len(args)
	for i, a := range args {
		if a == "-" || strings.Contains(a, "{task}") {
			at = min(at, i)
		}
		if strings.Contains(a, "{task}") {
			args[i], in = strings.ReplaceAll(a, "{task}", task), ""
		}
	}
	return slices.Insert(args, at, g.Args...), in
}

// run gives the agent a folder and a task and returns what it answers.
func (x *AI) run(ctx context.Context, g *Agent, id int64, files []file, task string) (string, error) {
	args, in := g.command(task)
	out, errs := &bounded{max: most}, &bounded{max: 64 << 10}
	var err error
	if g.OnServer {
		err = x.here(ctx, g, files, args, in, out, errs)
	} else {
		err = x.contained(ctx, g, id, files, args, in, out, errs)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var code *exec.ExitError
		if !errors.As(err, &code) {
			return "", err
		}
		// Agents say what is wrong, like a key that doesn't work, in either
		// place.
		say := tail(errs.b.String(), 600)
		if strings.TrimSpace(say) == "" {
			say = tail(out.b.String(), 600)
		}
		return "", sorry(strings.TrimSpace(fmt.Sprintf("%s ended with code %d. %s", g.Name, code.ExitCode(), g.redact(plain(say)))))
	}
	s := g.redact(out.b.String())
	if strings.TrimSpace(s) == "" {
		return "", sorry(g.Name + " gave no answer.")
	}
	return s, nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "… " + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

// redact takes the values that the agent was given out of what it said.
func (g *Agent) redact(s string) string {
	for _, v := range g.Env {
		if len(v) >= 8 {
			s = strings.ReplaceAll(s, v, "(hidden)")
		}
	}
	return s
}

func (g *Agent) env() []string {
	var l []string
	for k, v := range g.Env {
		l = append(l, k+"="+v)
	}
	sort.Strings(l)
	return l
}

func (x *AI) label() string { return "forge.agent=" + x.S.Cfg.Host() }

// contained runs the agent in a container that is thrown away afterwards. It
// has no part of this machine in it: the files are copied in, and they belong
// to root there, while the agent is somebody else.
func (x *AI) contained(ctx context.Context, g *Agent, id int64, files []file, args []string, in string, out, errs io.Writer) error {
	name := fmt.Sprintf("agent-%d-%d", id, time.Now().UnixNano())
	c := []string{"create", "-i", "--name", name, "--label", x.label(), "--user", "10001:10001", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--pids-limit", "1024", "--memory", "4g", "--cpus", "2",
		"--workdir", "/work", "-e", "HOME=/agent", "-e", "TMPDIR=/tmp"}
	if g.Network != "" {
		c = append(c, "--network", g.Network)
	}
	mk := exec.CommandContext(ctx, "docker")
	mk.Env = append(os.Environ(), g.env()...)
	for _, kv := range g.env() {
		// With only the name, docker takes the value from its environment, so
		// that it doesn't show in the list of processes.
		k, _, _ := strings.Cut(kv, "=")
		c = append(c, "-e", k)
	}
	c = append(append(c, "--entrypoint", args[0], g.Image), args[1:]...)
	mk.Args = append([]string{"docker"}, c...)
	if b, err := mk.CombinedOutput(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return sorry("This server has no docker to run an agent in.")
		}
		return fmt.Errorf("docker create: %w: %s", err, tail(string(b), 400))
	}
	defer exec.Command("docker", "rm", "-f", "-v", name).Run()

	var t bytes.Buffer
	if err := pack(&t, files); err != nil {
		return err
	}
	cp := exec.CommandContext(ctx, "docker", "cp", "-", name+":/")
	cp.Stdin = &t
	if b, err := cp.CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp: %w: %s", err, tail(string(b), 400))
	}
	do := exec.CommandContext(ctx, "docker", "start", "-a", "-i", name)
	do.Stdin, do.Stdout, do.Stderr = strings.NewReader(in), out, errs
	do.WaitDelay = 5 * time.Second
	stop := context.AfterFunc(ctx, func() { exec.Command("docker", "kill", name).Run() })
	defer stop()
	return do.Run()
}

// pack makes the archive that is unpacked in the container.
func pack(w io.Writer, files []file) error {
	t := tar.NewWriter(w)
	have := map[string]bool{}
	dir := func(name string, mode int64) error {
		if have[name] {
			return nil
		}
		have[name] = true
		return t.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: mode, Format: tar.FormatPAX})
	}
	if err := errors.Join(dir("work", 0o755), dir("agent", 0o1777), dir("tmp", 0o1777)); err != nil {
		return err
	}
	for _, f := range files {
		name := "work/" + f.name
		for i, c := range name {
			if c == '/' {
				if err := dir(name[:i], 0o755); err != nil {
					return err
				}
			}
		}
		if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(f.data)), Format: tar.FormatPAX}); err != nil {
			return err
		}
		if _, err := t.Write(f.data); err != nil {
			return err
		}
	}
	return t.Close()
}

// here runs the agent on this machine, as the user that the server runs as.
// Whoever sets this up was told that it can then read what the server can.
func (x *AI) here(ctx context.Context, g *Agent, files []file, args []string, in string, out, errs io.Writer) error {
	base := filepath.Join(x.S.Cfg.Instance.Data, "tmp")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(base, "agent-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Mkdir(filepath.Join(dir, "home"), 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		if d := filepath.Dir(f.name); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		if err := root.WriteFile(f.name, f.data, 0o644); err != nil {
			return err
		}
	}
	p, err := exec.LookPath(args[0])
	if err != nil {
		return sorry(fmt.Sprintf("The command %q isn't on this server.", args[0]))
	}
	c := exec.CommandContext(ctx, p, args[1:]...)
	c.Dir = dir
	c.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + filepath.Join(dir, "home"), "LANG=C.UTF-8"}, g.env()...)
	c.Stdin, c.Stdout, c.Stderr = strings.NewReader(in), out, errs
	c.WaitDelay = 5 * time.Second
	group(c)
	return c.Run()
}

// sweep removes containers that an earlier run of the server left.
func (x *AI) sweep() {
	if !slices.ContainsFunc(x.agents, func(g *Agent) bool { return !g.OnServer }) {
		return
	}
	b, err := exec.Command("docker", "ps", "-aq", "--filter", "label="+x.label()).Output()
	if l := strings.Fields(string(b)); err == nil && len(l) > 0 {
		exec.Command("docker", append([]string{"rm", "-f", "-v"}, l...)...).Run()
	}
}
