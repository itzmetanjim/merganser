package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// conf is what is kept between runs.
type conf struct {
	Default  string            `yaml:"default,omitempty"`
	Hosts    map[string]*login `yaml:"hosts,omitempty"`
	Aliases  map[string]string `yaml:"aliases,omitempty"`
	Settings map[string]string `yaml:"settings,omitempty"`
	file     string
}

// login holds the accounts at one host.
type login struct {
	URL      string            `yaml:"url"`
	User     string            `yaml:"user"`
	Protocol string            `yaml:"git_protocol,omitempty"`
	Tokens   map[string]string `yaml:"tokens"`
}

func confDir() string {
	if d := os.Getenv("MERG_CONFIG_DIR"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return ".merg"
	}
	return filepath.Join(d, "merg")
}

func loadConf() (*conf, error) {
	c := &conf{file: filepath.Join(confDir(), "config.yml"), Hosts: map[string]*login{}, Aliases: map[string]string{}, Settings: map[string]string{}}
	b, err := os.ReadFile(c.file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s can't be read: %w", c.file, err)
	}
	if c.Aliases == nil {
		c.Aliases = map[string]string{}
	}
	if c.Aliases["co"] == "" {
		c.Aliases["co"] = "pr checkout"
	}
	return c, nil
}

// save writes the file so that nobody else can read the tokens in it.
func (c *conf) save() error {
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0o700); err != nil {
		return err
	}
	tmp := c.file + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.file)
}

var settings = [][3]string{
	{"git_protocol", "https", "how to clone and push: https or ssh"},
	{"editor", "", "program to write texts with"},
	{"prompt", "enabled", "ask questions: enabled or disabled"},
	{"pager", "", "program that long output goes through"},
	{"browser", "", "program that opens web pages"},
}

func (c *conf) get(k string) string {
	if v := c.Settings[k]; v != "" {
		return v
	}
	for _, s := range settings {
		if s[0] == k {
			return s[1]
		}
	}
	return ""
}

func (a *app) config() *cobra.Command {
	var host string
	h := func(c *cobra.Command) {
		c.Flags().StringVarP(&host, "host", "h", "", "only for this `host`")
		c.Flags().Bool("help", false, "help")
	}
	known := func(k string) error {
		if !slices.ContainsFunc(settings, func(s [3]string) bool { return s[0] == k }) {
			return bad("there is no setting called %q", k)
		}
		return nil
	}
	of := func(k string) string {
		if l := a.conf.Hosts[host]; l != nil && k == "git_protocol" && l.Protocol != "" {
			return l.Protocol
		}
		return a.conf.get(k)
	}
	return group("config <command>", "Change how merg works",
		cmd("get <key>", "Show a setting", func(_ *cobra.Command, args []string) error {
			if err := known(args[0]); err != nil {
				return err
			}
			fmt.Fprintln(a.out, of(args[0]))
			return nil
		}, h),
		cmd("set <key> <value>", "Change a setting", func(_ *cobra.Command, args []string) error {
			if err := known(args[0]); err != nil {
				return err
			}
			if args[0] == "git_protocol" && args[1] != "https" && args[1] != "ssh" {
				return bad("git_protocol is https or ssh")
			}
			if l := a.conf.Hosts[host]; l != nil && args[0] == "git_protocol" {
				l.Protocol = args[1]
			} else {
				if a.conf.Settings == nil {
					a.conf.Settings = map[string]string{}
				}
				a.conf.Settings[args[0]] = args[1]
			}
			return a.conf.save()
		}, h),
		alias(cmd("list", "Show all settings", func(*cobra.Command, []string) error {
			for _, s := range settings {
				fmt.Fprintf(a.out, "%s=%s\n", s[0], of(s[0]))
			}
			return nil
		}, h), "ls"),
	)
}

func alias(c *cobra.Command, names ...string) *cobra.Command { c.Aliases = names; return c }

func (a *app) aliases() *cobra.Command {
	var shell, clobber, all bool
	set := func(k, v string) error {
		if v == "-" {
			b, err := io.ReadAll(a.in)
			if err != nil {
				return err
			}
			v = strings.TrimSpace(string(b))
		}
		if shell && !strings.HasPrefix(v, "!") {
			v = "!" + v
		}
		if c, _, err := a.root().Find([]string{k}); err == nil && c.Name() == k {
			return bad("%q is already a command", k)
		}
		if _, ok := a.conf.Aliases[k]; ok && !clobber {
			return fmt.Errorf("%q is an alias already; use --clobber to replace it", k)
		}
		a.conf.Aliases[k] = v
		a.note("%s stands for %s", k, v)
		return nil
	}
	cl := func(c *cobra.Command) {
		c.Flags().BoolVar(&clobber, "clobber", false, "replace aliases that are there")
	}
	return group("alias <command>", "Shorthands for commands",
		alias(cmd("list", "Show the aliases", func(*cobra.Command, []string) error {
			for _, k := range sorted(a.conf.Aliases) {
				fmt.Fprintf(a.out, "%s: %s\n", k, a.conf.Aliases[k])
			}
			return nil
		}), "ls"),
		cmd("set <alias> <expansion>", "Make an alias", func(_ *cobra.Command, args []string) error {
			if err := set(args[0], args[1]); err != nil {
				return err
			}
			return a.conf.save()
		}, cl, func(c *cobra.Command) { c.Flags().BoolVarP(&shell, "shell", "s", false, "run it with a shell") }),
		cmd("delete [<alias>]", "Remove an alias", func(_ *cobra.Command, args []string) error {
			if all {
				a.conf.Aliases = map[string]string{}
				return a.conf.save()
			}
			if len(args) == 0 {
				return bad("name an alias, or use --all")
			}
			if _, ok := a.conf.Aliases[args[0]]; !ok {
				return fmt.Errorf("there is no alias %q", args[0])
			}
			delete(a.conf.Aliases, args[0])
			return a.conf.save()
		}, func(c *cobra.Command) { c.Flags().BoolVar(&all, "all", false, "remove all of them") }),
		cmd("import [<filename>]", "Read aliases from a YAML file", func(_ *cobra.Command, args []string) error {
			var r io.Reader = a.in
			if len(args) > 0 && args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer f.Close()
				r = f
			}
			var m map[string]string
			if err := yaml.NewDecoder(r).Decode(&m); err != nil {
				return err
			}
			for _, k := range sorted(m) {
				if err := set(k, m[k]); err != nil {
					fmt.Fprintln(a.err, err)
				}
			}
			return a.conf.save()
		}, cl))
}

// site is a host with an account.
type site struct {
	url   string // https://git.example.org
	name  string // git.example.org
	user  string
	token string
	proto string
	env   bool // the token came from the environment
}

type needLogin struct{ host string }

func (n needLogin) Error() string {
	if n.host == "" {
		return "To get started, run: merg auth login --hostname <host>\nOr set MERG_HOST and MERG_TOKEN."
	}
	return "You aren't signed in to " + n.host + ". Run: merg auth login --hostname " + n.host
}

// hostURL turns what people type into an address.
func hostURL(s string) (string, string) {
	s = strings.TrimSuffix(s, "/")
	if !strings.Contains(s, "://") {
		h, _, _ := strings.Cut(s, ":")
		if h == "localhost" || h == "127.0.0.1" || strings.HasSuffix(h, ".localhost") {
			s = "http://" + s
		} else {
			s = "https://" + s
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s, s
	}
	return u.Scheme + "://" + u.Host, strings.ToLower(u.Host)
}

// site finds the host that a command works with: named by a flag, by the
// environment, by the remotes of the repository here, or the one signed in to
// last.
func (a *app) site() (*site, error) {
	if a.at != nil {
		return a.at, nil
	}
	name := a.host
	if name == "" && strings.Count(a.repo, "/") == 2 && !strings.Contains(a.repo, "://") {
		name, _, _ = strings.Cut(a.repo, "/")
	}
	if name == "" && strings.Contains(a.repo, "://") {
		if u, err := url.Parse(a.repo); err == nil {
			name = u.Scheme + "://" + u.Host
		}
	}
	for _, k := range []string{"MERG_HOST", "FORGE_SERVER_URL"} {
		if name == "" {
			name = os.Getenv(k)
		}
	}
	if name == "" && a.repo == "" {
		for _, r := range remotes() {
			if l := a.conf.find(r.host); l != "" {
				name = l
				break
			}
		}
	}
	if name == "" {
		name = a.conf.Default
	}
	if name == "" {
		for _, k := range sorted(a.conf.Hosts) {
			name = k
			break
		}
	}
	if name == "" {
		return nil, needLogin{}
	}
	u, n := hostURL(name)
	s := &site{url: u, name: n, proto: a.conf.get("git_protocol")}
	if l := a.conf.Hosts[n]; l != nil {
		s.url, s.user, s.token = l.URL, l.User, l.Tokens[l.User]
		if l.Protocol != "" {
			s.proto = l.Protocol
		}
	}
	for _, k := range []string{"MERG_TOKEN", "FORGE_TOKEN"} {
		if t := os.Getenv(k); t != "" {
			s.token, s.env = t, true
			break
		}
	}
	a.at = s
	return s, nil
}

// find gives the name of a host that a remote belongs to. SSH may answer on
// another port, or on a name of its own, than the web.
func (c *conf) find(host string) string {
	if c.Hosts[host] != nil {
		return host
	}
	h, _, _ := strings.Cut(host, ":")
	for _, k := range sorted(c.Hosts) {
		if n, _, _ := strings.Cut(k, ":"); n == h || "ssh."+n == h {
			return k
		}
	}
	return ""
}

// remote is a place that the repository here is pushed to.
type remote struct{ name, host, path, url string }

func git(args ...string) (string, error) {
	c := exec.Command("git", args...)
	b, err := c.Output()
	var x *exec.ExitError
	if errors.As(err, &x) && len(x.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(x.Stderr)))
	}
	return strings.TrimSpace(string(b)), err
}

// gitRun lets git talk to the person.
func (a *app) gitRun(args ...string) error {
	c := exec.Command("git", args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, a.err, a.err
	return c.Run()
}

func parseRemote(u string) (host, path string) {
	if !strings.Contains(u, "://") {
		// git@host:owner/name.git
		h, p, ok := strings.Cut(u, ":")
		if !ok {
			return "", ""
		}
		if _, x, ok := strings.Cut(h, "@"); ok {
			h = x
		}
		return strings.ToLower(h), strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	}
	x, err := url.Parse(u)
	if err != nil {
		return "", ""
	}
	return strings.ToLower(x.Host), strings.TrimSuffix(strings.Trim(x.Path, "/"), ".git")
}

var remotesHere []remote

// remotes lists them, with those that usually stand for the main repository
// first.
func remotes() []remote {
	if remotesHere != nil {
		return remotesHere
	}
	out, err := git("remote", "-v")
	if err != nil {
		return nil
	}
	l := []remote{}
	for _, x := range strings.Split(out, "\n") {
		f := strings.Fields(x)
		if len(f) != 3 || f[2] != "(fetch)" {
			continue
		}
		h, p := parseRemote(f[1])
		l = append(l, remote{f[0], h, p, f[1]})
	}
	rank := func(n string) int {
		if i := slices.Index([]string{"upstream", "forge", "origin"}, n); i >= 0 {
			return i
		}
		return 9
	}
	slices.SortStableFunc(l, func(x, y remote) int { return rank(x.name) - rank(y.name) })
	remotesHere = l
	return l
}

func sorted[V any](m map[string]V) []string {
	l := make([]string, 0, len(m))
	for k := range m {
		l = append(l, k)
	}
	slices.Sort(l)
	return l
}

// base is the repository that a command works with.
func (a *app) base() (string, error) {
	r := a.repo
	if r == "" {
		r = os.Getenv("MERG_REPO")
	}
	if r != "" {
		return repoName(r)
	}
	t, err := a.site()
	if err != nil {
		return "", err
	}
	l := remotes()
	for _, x := range l {
		if v, _ := git("config", "--get", "remote."+x.name+".merg-resolved"); v != "" {
			if v == "base" {
				return x.path, nil
			}
			return v, nil
		}
	}
	for _, x := range l {
		if a.conf.find(x.host) == t.name || x.host == t.name || strings.Split(x.host, ":")[0] == strings.Split(t.name, ":")[0] {
			return x.path, nil
		}
	}
	if s := os.Getenv("FORGE_REPOSITORY"); s != "" {
		return s, nil
	}
	if len(l) == 0 {
		return "", errors.New("no repository here has a remote on " + t.name + "; name one with --repo OWNER/REPO")
	}
	return "", errors.New("none of the remotes here is on " + t.name + "; name a repository with --repo OWNER/REPO")
}

func repoName(s string) (string, error) {
	if strings.Contains(s, "://") || strings.HasPrefix(s, "git@") {
		_, s = parseRemote(s)
	}
	p := strings.Split(strings.Trim(s, "/"), "/")
	if len(p) == 3 && strings.ContainsAny(p[0], ".:") || len(p) == 3 && p[0] == "localhost" {
		p = p[1:]
	}
	if len(p) != 2 || p[0] == "" || p[1] == "" {
		return "", bad("a repository is written OWNER/REPO, not %q", s)
	}
	return p[0] + "/" + strings.TrimSuffix(p[1], ".git"), nil
}
