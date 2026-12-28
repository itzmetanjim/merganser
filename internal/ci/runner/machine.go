package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// command is a program to start for a step.
type command struct {
	args  []string
	env   map[string]string
	dir   string // as the program sees it
	path  []string
	in    io.Reader
	out   io.Writer
	grace time.Duration
}

// machine is where the steps of a job run.
type machine interface {
	run(ctx context.Context, c command) (int, error)
	// path turns a path of the runner into one that steps can use, and host
	// the other way around. host gives "" for what only the steps can see.
	path(p string) string
	host(p string) string
	has(ctx context.Context, program string) bool
	home() string
	close()
}

// local runs steps directly.
type local struct{ dir string }

func (l *local) path(p string) string { return p }
func (l *local) host(p string) string { return p }
func (l *local) home() string         { h, _ := os.UserHomeDir(); return h }
func (l *local) close()               {}
func (l *local) has(_ context.Context, p string) bool {
	_, err := exec.LookPath(p)
	return err == nil
}

func (l *local) run(ctx context.Context, c command) (int, error) {
	env := map[string]string{}
	for _, k := range keepEnv {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	for k, v := range c.env {
		env[k] = v
	}
	if len(c.path) > 0 {
		env["PATH"] = strings.Join(append(c.path, env["PATH"]), string(os.PathListSeparator))
	}
	name := c.args[0]
	if !strings.ContainsAny(name, `/\`) {
		// Look in the PATH that the step has, not in the one of the runner.
		for _, d := range filepath.SplitList(env["PATH"]) {
			if s, err := os.Stat(filepath.Join(d, name)); err == nil && !s.IsDir() && (s.Mode()&0o111 != 0 || runtime.GOOS == "windows") {
				name = filepath.Join(d, name)
				break
			}
		}
	}
	x := exec.Command(name, c.args[1:]...)
	x.Dir, x.Stdin, x.Stdout, x.Stderr = c.dir, c.in, c.out, c.out
	for k, v := range env {
		x.Env = append(x.Env, k+"="+v)
	}
	return start(ctx, x, c.grace)
}

// keepEnv are variables of the runner that steps get. Nothing else leaks, as
// the runner may run next to things that keep secrets in theirs.
var keepEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TERM", "TMPDIR", "SHELL", "SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS", "GOPROXY", "PIP_INDEX_URL", "ImageOS", "JAVA_HOME", "SystemRoot", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramFiles", "ProgramData", "TEMP", "TMP", "PATHEXT", "ComSpec", "PSModulePath", "DOCKER_HOST"}

// start runs a program. When the context ends it asks nicely first, then
// firmly, and in the end stops it with all it started.
func start(ctx context.Context, x *exec.Cmd, grace time.Duration) (int, error) {
	group(x)
	x.WaitDelay = 5 * time.Second // for children that keep the output open
	if err := x.Start(); err != nil {
		return 127, err
	}
	done := make(chan error, 1)
	go func() { done <- x.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		if grace == 0 {
			grace = 7500 * time.Millisecond
		}
		signal(x, "int")
		select {
		case err = <-done:
		case <-time.After(grace):
			signal(x, "term")
			select {
			case err = <-done:
			case <-time.After(2500 * time.Millisecond):
				signal(x, "kill")
				err = <-done
			}
		}
		signal(x, "kill")
	}
	var e *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return 0, nil
	case errors.As(err, &e):
		if n := e.ExitCode(); n >= 0 {
			return n, nil
		}
		return 137, nil
	}
	return 1, err
}
