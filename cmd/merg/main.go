// Command merg works with a git host from the command line: issues, pull
// requests, releases, workflows and everything else the API offers. Its
// commands and flags are the ones that people and agents know from gh.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/itzmetanjim/merganser/internal/brand"
)

// app is what all commands share.
type app struct {
	conf  *conf
	repo  string // --repo
	host  string // --hostname, where a command has it
	in    io.Reader
	out   io.Writer
	err   io.Writer
	tty   bool // the output goes to a person
	ask   bool // questions can be asked
	color bool
	pager io.Closer

	at *site // the host in use
}

// quiet ends the program with a code and without a message.
type quiet int

func (q quiet) Error() string { return fmt.Sprintf("exit %d", int(q)) }

func main() {
	signal.Reset(os.Interrupt)
	a := &app{in: os.Stdin, out: os.Stdout, err: os.Stderr}
	a.tty = term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("MERG_FORCE_TTY") != ""
	a.ask = a.tty && term.IsTerminal(int(os.Stdin.Fd())) && os.Getenv("MERG_PROMPT_DISABLED") == "" && os.Getenv("CI") == ""
	a.color = a.tty && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" || os.Getenv("CLICOLOR_FORCE") == "1"
	os.Exit(a.run(os.Args[1:]))
}

func (a *app) run(args []string) int {
	var err error
	if a.conf, err = loadConf(); err != nil {
		fmt.Fprintln(a.err, err)
		return 1
	}
	root := a.root()
	args, shell, err := a.expand(root, args)
	if err != nil {
		fmt.Fprintln(a.err, err)
		return 1
	}
	if shell != nil {
		shell.Stdin, shell.Stdout, shell.Stderr = os.Stdin, os.Stdout, os.Stderr
		return code(shell.Run())
	}
	root.SetArgs(args)
	c, err := root.ExecuteC()
	if a.pager != nil {
		a.pager.Close()
	}
	if err == nil {
		return 0
	}
	var q quiet
	if errors.As(err, &q) {
		return int(q)
	}
	fmt.Fprintln(a.err, err)
	var u usage
	if errors.As(err, &u) || strings.HasPrefix(err.Error(), "unknown command") || strings.HasPrefix(err.Error(), "unknown flag") || strings.HasPrefix(err.Error(), "unknown shorthand") {
		fmt.Fprintln(a.err)
		fmt.Fprint(a.err, c.UsageString())
	}
	var need needLogin
	if errors.As(err, &need) {
		return 4
	}
	return 1
}

func code(err error) int {
	var x *exec.ExitError
	if errors.As(err, &x) {
		return x.ExitCode()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// usage is a mistake in how a command was called.
type usage string

func (u usage) Error() string { return string(u) }

func bad(format string, args ...any) error { return usage(fmt.Sprintf(format, args...)) }

type runner func(c *cobra.Command, args []string) error

// cmd makes a command. Its use line says how many arguments it takes.
func cmd(use, short string, run runner, flags ...func(c *cobra.Command)) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, RunE: run, SilenceErrors: true, SilenceUsage: true}
	lo, hi := 0, 0
	or := false // the word before was a |, so this one is the same argument
	for _, w := range strings.Fields(use)[1:] {
		was := or
		or = w == "|"
		switch {
		case was || w == "[flags]" || w == "|" || strings.HasPrefix(w, "--") || strings.HasPrefix(w, "[--"):
		case strings.Contains(w, "..."):
			if hi = 1 << 20; strings.HasPrefix(w, "<") {
				lo++
			}
		case strings.HasPrefix(w, "["):
			hi++
		case strings.HasPrefix(w, "<"):
			lo, hi = lo+1, hi+1
		}
	}
	c.Args = func(c *cobra.Command, args []string) error {
		if d := c.ArgsLenAtDash(); d >= 0 {
			args = args[:d]
		}
		if len(args) < lo {
			return bad("this needs %d more argument(s): merg %s", lo-len(args), strings.TrimPrefix(c.UseLine(), "merg "))
		}
		if len(args) > hi {
			return bad("unknown argument %q", args[hi])
		}
		return nil
	}
	for _, f := range flags {
		f(c)
	}
	return c
}

// group makes a command that only holds others.
func group(use, short string, kids ...*cobra.Command) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, SilenceErrors: true, SilenceUsage: true}
	c.RunE = func(c *cobra.Command, args []string) error {
		if len(args) > 0 {
			return bad("unknown command %q for %q", args[0], c.CommandPath())
		}
		return c.Help()
	}
	c.AddCommand(kids...)
	return c
}

func (a *app) root() *cobra.Command {
	c := &cobra.Command{Use: "merg <command> <subcommand> [flags]", Short: "Work with a git host from the command line", SilenceErrors: true, SilenceUsage: true, Version: brand.Version}
	c.SetOut(a.out)
	c.SetErr(a.err)
	c.CompletionOptions.HiddenDefaultCmd = true
	c.SetVersionTemplate("merg version {{.Version}}\n")
	c.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if f := c.Annotations["fields"]; f != "" && strings.HasSuffix(err.Error(), "needs an argument: --json") {
			return fieldHint("Name the fields to print, separated by commas:", strings.Fields(f))
		}
		return usage(err.Error())
	})
	repo := func(l ...*cobra.Command) []*cobra.Command {
		for _, x := range l {
			x.PersistentFlags().StringVarP(&a.repo, "repo", "R", "", "another repository, as `[HOST/]OWNER/REPO`")
		}
		return l
	}
	c.AddCommand(repo(a.issues(), a.pulls(), a.releases(), a.runs(), a.workflows(), a.caches(), a.labels(), a.secrets(), a.variables(), a.rulesets(), a.discussions(), a.browse())...)
	c.AddCommand(a.auth(), a.repos(), a.snippets(), a.projects(), a.search(), a.orgs(), a.sshKeys(), a.gpgKeys(), a.status(), a.api(), a.aliases(), a.config(), a.completion(), a.extensions(), a.versionCmd())
	return c
}

func (a *app) versionCmd() *cobra.Command {
	return cmd("version", "Show the version", func(*cobra.Command, []string) error {
		fmt.Fprintf(a.out, "merg version %s\n", brand.Version)
		return nil
	})
}

func first(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// expand replaces an alias or an extension by what it stands for.
func (a *app) expand(root *cobra.Command, args []string) ([]string, *exec.Cmd, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return args, nil, nil
	}
	if c, _, err := root.Find(args[:1]); err == nil && c != root {
		return args, nil, nil
	}
	if s, ok := a.conf.Aliases[args[0]]; ok {
		rest := args[1:]
		if x, ok := strings.CutPrefix(s, "!"); ok {
			return nil, exec.Command("sh", append([]string{"-c", x, "--"}, rest...)...), nil
		}
		for i := len(rest); i > 0; i-- {
			if p := fmt.Sprintf("$%d", i); strings.Contains(s, p) {
				s = strings.ReplaceAll(s, p, quoteWord(rest[i-1]))
				rest = slices.Delete(slices.Clone(rest), i-1, i)
			}
		}
		l, err := words(s)
		return append(l, rest...), nil, err
	}
	if p := extensionPath(args[0]); p != "" {
		x := exec.Command(p, args[1:]...)
		x.Env = os.Environ()
		if t, err := a.site(); err == nil {
			x.Env = append(x.Env, "MERG_HOST="+t.url, "MERG_TOKEN="+t.token)
		}
		return nil, x, nil
	}
	return args, nil, nil
}

func quoteWord(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// words splits a line like a shell does, without expanding anything.
func words(s string) ([]string, error) {
	var out []string
	var b strings.Builder
	var q rune
	in, esc := false, false
	for _, c := range s {
		switch {
		case esc:
			b.WriteRune(c)
			esc = false
		case c == '\\' && q != '\'':
			esc, in = true, true
		case q != 0:
			if c == q {
				q = 0
			} else {
				b.WriteRune(c)
			}
		case c == '"' || c == '\'':
			q, in = c, true
		case c == ' ' || c == '\t' || c == '\n':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(c)
			in = true
		}
	}
	if q != 0 || esc {
		return nil, bad("a quote isn't closed in %q", s)
	}
	if in {
		out = append(out, b.String())
	}
	return out, nil
}
