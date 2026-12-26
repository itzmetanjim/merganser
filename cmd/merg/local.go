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
	"time"

	"github.com/spf13/cobra"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/ci/local"
)

// importWait shows how an import gets on until it is done.
func (a *app) importWait(m M) error {
	last := ""
	for {
		if s := str(m, "status_text"); s != last && s != "" {
			last = s
			fmt.Fprintln(a.err, s)
		}
		switch str(m, "status") {
		case "complete":
			fmt.Fprintln(a.out, str(m, "html_url"))
			return nil
		case "error":
			return errors.New(or(str(m, "message"), "the import failed"))
		}
		time.Sleep(2 * time.Second)
		if err := a.get(str(m, "url"), &m); err != nil {
			return err
		}
	}
}

func (a *app) runLocal() *cobra.Command {
	var job, event, image, actions, payload string
	var secrets, vars, fields []string
	var committed bool
	return cmd("local [<workflow>]", "Run a workflow on this computer", func(c *cobra.Command, args []string) error {
		top, err := git("rev-parse", "--show-toplevel")
		if err != nil {
			return errors.New("this isn't a git repository")
		}
		file, err := a.localFile(top, first(args))
		if err != nil {
			return err
		}
		o := local.Options{Dir: top, File: file, Job: job, Event: event, Image: image, Actions: actions, Dirty: !committed, Secrets: map[string]string{}, Vars: map[string]string{}, Inputs: M{}, Out: a.out, Paint: a.paint, Repo: "local/" + filepath.Base(top)}
		if r, err := a.base(); err == nil {
			o.Repo = r
		}
		if n, err := git("config", "user.name"); err == nil {
			o.Actor = strings.ReplaceAll(strings.ToLower(n), " ", "-")
		}
		if d, err := os.UserCacheDir(); err == nil {
			o.Keep = filepath.Join(d, "merg", "run", strings.ReplaceAll(o.Repo, "/", "-"))
		}
		for _, v := range []struct {
			l  []string
			to map[string]string
		}{{secrets, o.Secrets}, {vars, o.Vars}} {
			for _, x := range v.l {
				k, val, ok := strings.Cut(x, "=")
				if !ok {
					val = os.Getenv(k)
				}
				v.to[strings.ToUpper(k)] = val
			}
		}
		for _, x := range fields {
			k, val, ok := strings.Cut(x, "=")
			if !ok {
				return fmt.Errorf("%q has to be key=value", x)
			}
			o.Inputs[k] = val
			if !c.Flags().Changed("event") {
				o.Event = "workflow_dispatch"
			}
		}
		if payload != "" {
			b, err := os.ReadFile(payload)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &o.Payload); err != nil {
				return fmt.Errorf("%s: %w", payload, err)
			}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ok, err := local.Run(ctx, o)
		if err != nil {
			return err
		}
		if !ok {
			return quiet(1)
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		c.Long = `Run a workflow on this computer, before anything is pushed.

Jobs run one after the other, in the order that they need each other, with
what is in the working tree. They run as you, with your files in reach, unless
--image puts them into containers. There is no server behind them: they get no
token, and steps that ask for one fail.`
		c.Example = "  merg run local\n  merg run local test.yml --job unit\n  merg run local deploy.yml -f target=staging -s DEPLOY_KEY"
		f.StringVarP(&job, "job", "j", "", "only this `job` and what it needs")
		f.StringVarP(&event, "event", "e", "push", "pretend that this `event` happened")
		f.StringVar(&payload, "payload", "", "`file` with the event as JSON")
		f.StringArrayVarP(&fields, "field", "f", nil, "input for the workflow, as `key=value`")
		f.StringArrayVarP(&secrets, "secret", "s", nil, "`name=value`, or a name to take it from the environment")
		f.StringArrayVar(&vars, "var", nil, "variable, as `name=value`")
		f.StringVar(&image, "image", "", "run jobs in containers of this `image`")
		f.StringVar(&actions, "actions-url", "https://github.com", "`address` that actions come from")
		f.BoolVar(&committed, "committed", false, "leave out changes that aren't committed")
	})
}

// localFile finds a workflow by its file or its name.
func (a *app) localFile(top, want string) (string, error) {
	for _, d := range []string{".forge/workflows", ".github/workflows"} {
		l, err := os.ReadDir(filepath.Join(top, d))
		if err != nil {
			continue
		}
		var all, fit []string
		for _, e := range l {
			if x := filepath.Ext(e.Name()); e.IsDir() || x != ".yml" && x != ".yaml" {
				continue
			}
			p := d + "/" + e.Name()
			all = append(all, p)
			b, _ := os.ReadFile(filepath.Join(top, p))
			w, err := flow.Read(b)
			if want == e.Name() || want == p || want+filepath.Ext(p) == e.Name() || err == nil && strings.EqualFold(w.Name, want) {
				fit = append(fit, p)
			}
		}
		switch {
		case len(fit) > 0:
			return fit[0], nil
		case want != "":
			return "", fmt.Errorf("there is no workflow %s in %s", want, d)
		case len(all) == 1:
			return all[0], nil
		case len(all) > 1:
			return "", fmt.Errorf("name a workflow: %s", strings.Join(all, ", "))
		}
	}
	return "", errors.New("there are no workflows here")
}
