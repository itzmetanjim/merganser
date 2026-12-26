package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/itzmetanjim/merganser/internal/brand"
	"github.com/itzmetanjim/merganser/internal/ci/runner"
)

// known is what a runner keeps about its server.
type known struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Name  string `json:"name"`
}

func runnerCmd(o *options) *cobra.Command {
	var url, token, name, work, image string
	var labels []string
	var once bool
	c := &cobra.Command{Use: "runner", Short: "Do the jobs of workflows on this machine", Args: cobra.NoArgs,
		Long: `Do the jobs of workflows on this machine.

The settings of a repository, an organization or the instance have a page for
runners, which gives a token for the first start. After that the runner knows
its server and starts without one. Everything can also come from RUNNER_URL,
RUNNER_TOKEN, RUNNER_NAME, RUNNER_LABELS, RUNNER_WORK and RUNNER_IMAGE.

Jobs run with the rights of whoever starts this. Use a machine, or a user, that
has nothing that the people who can push shouldn't have.`}
	f := c.PersistentFlags()
	f.StringVar(&url, "url", os.Getenv("RUNNER_URL"), "address of the server")
	f.StringVar(&token, "token", "", "registration token")
	f.StringVar(&work, "work", os.Getenv("RUNNER_WORK"), "`directory` for jobs (default ~/.merganser-runner)")
	host, _ := os.Hostname()
	f.StringVar(&name, "name", or(os.Getenv("RUNNER_NAME"), host), "name of the runner")
	f.StringSliceVar(&labels, "labels", split(os.Getenv("RUNNER_LABELS")), "labels that jobs can ask for")
	f.StringVar(&image, "image", os.Getenv("RUNNER_IMAGE"), "run jobs in containers of this image")
	f.BoolVar(&once, "once", false, "leave after one job")

	start := func() (*runner.Remote, string, error) {
		if work == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, "", err
			}
			work = filepath.Join(home, ".merganser-runner")
		}
		dir, err := filepath.Abs(work)
		if err != nil {
			return nil, "", err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, "", err
		}
		return &runner.Remote{URL: strings.TrimSuffix(url, "/"), Work: dir, Name: name, Image: image, Log: o.log()}, filepath.Join(dir, "runner.json"), nil
	}
	saved := func(r *runner.Remote, file string) bool {
		var k known
		b, err := os.ReadFile(file)
		if err != nil || json.Unmarshal(b, &k) != nil || (r.URL != "" && r.URL != k.URL) {
			return false
		}
		r.URL, r.Token, r.Name = k.URL, k.Token, k.Name
		return true
	}
	c.RunE = func(*cobra.Command, []string) error {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if token == "" {
			token = os.Getenv("RUNNER_TOKEN")
		}
		// Jobs don't need to see these.
		os.Unsetenv("RUNNER_TOKEN")
		r, file, err := start()
		if err != nil {
			return err
		}
		if token == "" {
			if !saved(r, file) {
				return errors.New("a first start needs --url and --token")
			}
		} else {
			if r.URL == "" {
				return errors.New("--url is needed")
			}
			r.Token = token
			if once {
				// The token may be for one job that already waits.
				t, err := r.Claim(ctx)
				var s *runner.StatusError
				if err == nil {
					r.Log.Info("job", "name", t.Name, "id", t.JobID)
					r.Log.Info("done", "conclusion", r.Do(context.WithoutCancel(ctx), t))
					return nil
				}
				if !errors.As(err, &s) || s.Code != 401 {
					return err
				}
			}
			me := runner.Me(name, labels)
			me.Version, me.Ephemeral = brand.Version, once
			if r.Token, err = runner.Register(ctx, r.URL, token, me); err != nil {
				return fmt.Errorf("can't register: %w", err)
			}
			if !once {
				b, _ := json.Marshal(known{r.URL, r.Token, r.Name})
				if err := os.WriteFile(file, b, 0o600); err != nil {
					return err
				}
			}
		}
		r.Log.Info("waiting for jobs", "server", r.URL, "name", r.Name)
		return r.Loop(ctx, once)
	}
	c.AddCommand(&cobra.Command{Use: "remove", Short: "Take this runner off its server", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error {
		r, file, err := start()
		if err != nil {
			return err
		}
		if !saved(r, file) {
			return errors.New("this runner isn't registered anywhere")
		}
		ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		var s *runner.StatusError
		if err := r.Leave(ctx); err != nil && (!errors.As(err, &s) || s.Code != 401) {
			return err
		}
		return os.Remove(file)
	}})
	return c
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func split(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}
