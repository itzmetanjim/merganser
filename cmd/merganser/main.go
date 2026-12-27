// Command merganser is the server: a git host for repositories, issues, pull
// requests and what belongs to them.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/itzmetanjim/merganser/internal/brand"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/server"
)

func main() {
	// Git calls this for every push, so it takes the short way.
	if len(os.Args) > 2 && os.Args[1] == "hook" {
		os.Exit(core.HookClient(os.Args[2], os.Stdin, os.Stderr))
	}
	if err := root().ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "merganser:", err)
		os.Exit(1)
	}
}

type options struct {
	config string
	debug  bool
	json   bool
}

func (o *options) log() *slog.Logger {
	h := &slog.HandlerOptions{Level: slog.LevelInfo}
	if o.debug {
		h.Level = slog.LevelDebug
	}
	if o.json {
		return slog.New(slog.NewJSONHandler(os.Stderr, h))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, h))
}

// load finds the configuration: the flag, FORGE_CONFIG, the working
// directory, then /etc.
func (o *options) load() (*config.Config, error) {
	p := o.config
	if p == "" {
		p = os.Getenv("FORGE_CONFIG")
	}
	if p == "" {
		for _, x := range []string{"merganser.toml", "/etc/merganser/merganser.toml"} {
			if _, err := os.Stat(x); err == nil {
				p = x
				break
			}
		}
	}
	return config.Load(p)
}

func (o *options) open() (*core.Service, error) {
	c, err := o.load()
	if err != nil {
		return nil, err
	}
	return core.New(c, o.log())
}

func root() *cobra.Command {
	o := &options{}
	c := &cobra.Command{Use: "merganser", Short: "A git host of your own", Version: brand.Version, SilenceUsage: true, SilenceErrors: true}
	c.PersistentFlags().StringVarP(&o.config, "config", "c", "", "configuration `file`")
	c.PersistentFlags().BoolVar(&o.debug, "debug", false, "log more")
	c.PersistentFlags().BoolVar(&o.json, "json-log", false, "log as JSON")
	c.AddCommand(serveCmd(o), demoCmd(o), configCmd(o), userCmd(o), tokenCmd(o), runnerCmd(o), dbCmd(o))
	return c
}

func run(o *options, c *config.Config, before func(*server.Server) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	x, err := server.New(c, o.log())
	if err != nil {
		return err
	}
	if before != nil {
		if err := before(x); err != nil {
			x.S.Close()
			return err
		}
	}
	return x.Run(ctx)
}

func serveCmd(o *options) *cobra.Command {
	return &cobra.Command{Use: "serve", Short: "Run the instance", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := o.load()
		if err != nil {
			return err
		}
		return run(o, c, nil)
	}}
}

func demoCmd(o *options) *cobra.Command {
	var data string
	c := &cobra.Command{Use: "demo", Short: "Run an instance with made-up people and projects", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := o.load()
		if err != nil {
			return err
		}
		if data == "" {
			if data, err = os.MkdirTemp("", "merganser-demo-"); err != nil {
				return err
			}
			defer os.RemoveAll(data)
		}
		c.Instance.Data, c.Database.URL = data, ""
		// The password is known to everybody, so only this machine gets in
		// unless the configuration says otherwise.
		if c.HTTP.Listen == ":3000" {
			c.HTTP.Listen = "127.0.0.1:3000"
		}
		if c.SSH.Listen == ":2222" {
			c.SSH.Listen = "127.0.0.1:2222"
		}
		if c.Dependencies.Database == config.Default().Dependencies.Database {
			c.Dependencies.Database = "" // a try shouldn't talk to anybody else
		}
		if c.Accounts.LeakedPasswords == config.Default().Accounts.LeakedPasswords {
			c.Accounts.LeakedPasswords = ""
		}
		if c.Pages.Domain == "" && c.Pages.Listen == "" {
			c.Pages.Listen = "127.0.0.1:3001"
		}
		if err := c.Reload(); err != nil {
			return err
		}
		return run(o, c, func(x *server.Server) error {
			if x.S.DB.Has(context.Background(), "SELECT 1 FROM users WHERE login='mira'") {
				return nil
			}
			if _, err := demo.Fill(context.Background(), x.S, x.Fakes()...); err != nil {
				return err
			}
			fmt.Printf("\n  Open %s and sign in as mira, jonas, tess or oyelaran.\n  The password is: %s\n\n", c.Instance.URL, demo.Password)
			if c.CI.Runner == "none" {
				fmt.Printf("  New workflows only wait, as there is no runner. To let them run commands right\n  on this computer, start with FORGE_CI__RUNNER=host in the environment.\n\n")
			}
			return nil
		})
	}}
	c.Flags().StringVar(&data, "data", "", "keep the content in this `directory`")
	return c
}

func configCmd(o *options) *cobra.Command {
	c := &cobra.Command{Use: "config", Short: "Work with the configuration"}
	c.AddCommand(
		&cobra.Command{Use: "check", Short: "Read the configuration and say what it is", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := o.load()
			if err != nil {
				return err
			}
			p := c.Path()
			if p == "" {
				p = "defaults and the environment"
			}
			fmt.Printf("%s: fine\nname  %s\nurl   %s\ndata  %s\n", p, c.Instance.Name, c.Instance.URL, c.Instance.Data)
			var on, off []string
			m := c.Components.Map()
			for _, n := range c.Components.Names() {
				if m[n] {
					on = append(on, n)
				} else {
					off = append(off, n)
				}
			}
			fmt.Printf("on    %s\noff   %s\n", strings.Join(on, ", "), strings.Join(off, ", "))
			for _, s := range c.Warnings() {
				fmt.Printf("\nBut: %s\n", s)
			}
			return nil
		}},
		&cobra.Command{Use: "init [file]", Short: "Write a configuration to start from", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
			p := "merganser.toml"
			if len(a) > 0 {
				p = a[0]
			}
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%s exists already", p)
			}
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := f.WriteString(config.Example); err != nil {
				return err
			}
			abs, _ := filepath.Abs(p)
			fmt.Println("Wrote", abs)
			return nil
		}},
	)
	return c
}

// dbCmd gives the commands that work with the database itself, as opposed
// to what the database holds.
func dbCmd(o *options) *cobra.Command {
	c := &cobra.Command{Use: "db", Short: "Work with the database"}
	c.AddCommand(&cobra.Command{
		Use:   "copy <target-database-url>",
		Short: "Copy the records of this instance into another, empty database",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := cmd.Context()
			c, err := o.load()
			if err != nil {
				return err
			}
			src, err := db.Open(c.Database.URL)
			if err != nil {
				return fmt.Errorf("source: %w", err)
			}
			defer src.Close()
			dst, err := db.Open(a[0])
			if err != nil {
				return fmt.Errorf("target: %w", err)
			}
			defer dst.Close()
			if err := core.Migrate(ctx, dst); err != nil {
				return fmt.Errorf("target: %w", err)
			}
			if err := db.Copy(ctx, src, dst, func(t string, n int64) {
				fmt.Printf("%s: %d\n", t, n)
			}); err != nil {
				return err
			}
			fmt.Printf("\nThe copy is done. Point database.url in the configuration at\n%s and start the server again.\nThe repositories, files and secret.key in the data directory stay where\nthey are: only the database moves.\n", a[0])
			return nil
		},
	})
	return c
}
