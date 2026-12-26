package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// The client that every instance knows merg by.
const clientID = "merg-command-line"

var baseScopes = []string{"repo", "read:org", "gist", "workflow"}

func (a *app) auth() *cobra.Command {
	var scopes, remove []string
	var user, proto string
	var web, clip, token, noKey, show, active, reset, force, insecure bool
	o := output{long: true}
	host := func(c *cobra.Command) {
		c.Flags().Bool("help", false, "show help")
		c.Flags().StringVarP(&a.host, "hostname", "h", "", "the `host`, such as git.example.org")
	}
	who := func(c *cobra.Command) { c.Flags().StringVarP(&user, "user", "u", "", "the `account`") }
	login := func(s []string) error {
		h := a.host
		if h == "" {
			var err error
			was := a.conf.Default
			if e := os.Getenv("MERG_HOST"); e != "" {
				was = e
			}
			if h, err = a.question("Which host?", was); err != nil {
				return err
			}
			if h == "" {
				return bad("name the host with --hostname")
			}
		}
		u, name := hostURL(h)
		a.at = &site{url: u, name: name}
		var t string
		var err error
		switch {
		case token:
			b, err := io.ReadAll(a.in)
			if err != nil {
				return err
			}
			if t = strings.TrimSpace(string(b)); t == "" {
				return bad("nothing came on standard input")
			}
		case a.ask && !web:
			w, err := a.question("Sign in with a browser or a token? [browser/token]", "browser")
			if err != nil {
				return err
			}
			if strings.HasPrefix(w, "t") {
				fmt.Fprintf(a.err, "Make a token at %s/settings/tokens/new?scopes=%s&description=merg\n", u, strings.Join(s, ","))
				if t, err = a.secret("Paste it here:"); err != nil {
					return err
				}
			}
		}
		if t == "" {
			if t, err = a.device(s, clip); err != nil {
				return err
			}
		}
		a.at.token = t
		var me M
		if err := a.get("user", &me); err != nil {
			return err
		}
		l := a.conf.Hosts[name]
		if l == nil {
			l = &login2{}
			a.conf.Hosts[name] = l
		}
		if l.Tokens == nil {
			l.Tokens = map[string]string{}
		}
		l.URL, l.User, l.Tokens[str(me, "login")] = u, str(me, "login"), t
		if proto != "" {
			l.Protocol = proto
		}
		a.conf.Default = name
		if err := a.conf.save(); err != nil {
			return err
		}
		a.note("Signed in to %s as %s", name, a.bold(l.User))
		if a.ask {
			y, _ := a.question("Let git use this account for "+name+" too? [Y/n]", "y")
			if strings.HasPrefix(strings.ToLower(y), "y") {
				return a.setupGit(name, u)
			}
		}
		return nil
	}
	lf := func(c *cobra.Command) {
		c.Flags().StringSliceVarP(&scopes, "scopes", "s", nil, "more `scopes` to ask for")
		c.Flags().BoolVarP(&clip, "clipboard", "c", false, "copy the code")
		c.Flags().BoolVar(&insecure, "insecure-storage", false, "")
		c.Flags().MarkHidden("insecure-storage")
	}
	return group("auth <command>", "Sign in and out",
		cmd("login", "Sign in to a host", func(*cobra.Command, []string) error { return login(append(slices.Clone(baseScopes), scopes...)) }, host, lf, func(c *cobra.Command) {
			c.Flags().BoolVar(&token, "with-token", false, "read a token from standard input")
			c.Flags().BoolVarP(&web, "web", "w", false, "sign in with a browser, without asking")
			c.Flags().StringVarP(&proto, "git-protocol", "p", "", "clone and push with https or ssh")
			c.Flags().BoolVar(&noKey, "skip-ssh-key", false, "")
			c.Flags().MarkHidden("skip-ssh-key")
		}),
		cmd("refresh", "Sign in again, with other scopes", func(*cobra.Command, []string) error {
			t, err := a.site()
			if err != nil {
				return err
			}
			a.host = t.url
			s := slices.Clone(baseScopes)
			if !reset {
				r, err := a.send("GET", "user", nil, nil)
				if err != nil {
					return err
				}
				r.Body.Close()
				for _, x := range strings.Split(r.Header.Get("X-OAuth-Scopes"), ",") {
					s = append(s, strings.TrimSpace(x))
				}
			}
			s = append(s, scopes...)
			s = slices.DeleteFunc(s, func(x string) bool { return x == "" || slices.Contains(remove, x) })
			slices.Sort(s)
			web = true
			return login(slices.Compact(s))
		}, host, lf, func(c *cobra.Command) {
			c.Flags().StringSliceVarP(&remove, "remove-scopes", "r", nil, "`scopes` to give up")
			c.Flags().BoolVar(&reset, "reset-scopes", false, "go back to the usual scopes")
		}),
		cmd("logout", "Sign out of a host", func(*cobra.Command, []string) error {
			t, err := a.site()
			if err != nil {
				return err
			}
			l := a.conf.Hosts[t.name]
			if l == nil {
				return fmt.Errorf("you aren't signed in to %s", t.name)
			}
			if user == "" {
				user = l.User
			}
			if l.Tokens[user] == "" {
				return fmt.Errorf("%s isn't signed in to %s", user, t.name)
			}
			delete(l.Tokens, user)
			if left := slices.Sorted(maps.Keys(l.Tokens)); len(left) > 0 {
				l.User = left[0]
			} else {
				delete(a.conf.Hosts, t.name)
				if a.conf.Default == t.name {
					a.conf.Default = ""
				}
			}
			a.note("Signed out of %s as %s", t.name, user)
			return a.conf.save()
		}, host, who),
		cmd("switch", "Use another account at a host", func(*cobra.Command, []string) error {
			t, err := a.site()
			if err != nil {
				return err
			}
			l := a.conf.Hosts[t.name]
			if l == nil {
				return needLogin{t.name}
			}
			if user == "" {
				for _, u := range sorted(l.Tokens) {
					if u != l.User {
						user = u
						break
					}
				}
			}
			if l.Tokens[user] == "" {
				return fmt.Errorf("there is no other account at %s", t.name)
			}
			l.User, a.conf.Default = user, t.name
			a.note("Now %s at %s", user, t.name)
			return a.conf.save()
		}, host, who),
		cmd("status", "Show where you are signed in", func(*cobra.Command, []string) error {
			want, err := o.want()
			if err != nil {
				return err
			}
			if t, err := a.site(); err == nil && t.env {
				if a.conf.Hosts[t.name] == nil {
					a.conf.Hosts[t.name] = &login2{URL: t.url}
				}
				a.conf.Hosts[t.name].User = "$"
				a.conf.Hosts[t.name].Tokens = map[string]string{"$": t.token}
			}
			if len(a.conf.Hosts) == 0 {
				return needLogin{}
			}
			hosts, wrong := M{}, false
			only := ""
			if a.host != "" {
				_, only = hostURL(a.host)
			}
			for _, h := range sorted(a.conf.Hosts) {
				l := a.conf.Hosts[h]
				if only != "" && h != only {
					continue
				}
				if want == nil {
					fmt.Fprintln(a.out, a.bold(h))
				}
				var rows []any
				for _, u := range sorted(l.Tokens) {
					if active && u != l.User {
						continue
					}
					a.at = &site{url: l.URL, name: h, token: l.Tokens[u]}
					name, sc, e := u, "", error(nil)
					r, err := a.send("GET", "user", nil, nil)
					if err != nil {
						e = err
					} else {
						if r.StatusCode != 200 {
							e = a.fail(r)
						} else {
							var me M
							e = decode(r.Body, &me)
							name, sc = str(me, "login"), r.Header.Get("X-OAuth-Scopes")
						}
						r.Body.Close()
					}
					from := a.conf.file
					if u == "$" {
						from = "MERG_TOKEN"
					}
					t := l.Tokens[u]
					if !show {
						t = t[:min(4, len(t))] + "********"
					}
					row := M{"active": u == l.User, "host": h, "login": name, "tokenSource": from, "scopes": sc, "gitProtocol": or(l.Protocol, a.conf.get("git_protocol")), "state": "success"}
					if show {
						row["token"] = t
					}
					if e != nil {
						row["state"], row["error"], wrong = "error", e.Error(), true
					}
					rows = append(rows, row)
					if want != nil {
						continue
					}
					if e != nil {
						fmt.Fprintf(a.out, "  %s %s: %v\n", a.wrong("X"), u, e)
						continue
					}
					fmt.Fprintf(a.out, "  %s Signed in as %s (%s)\n", a.good("✓"), a.bold(name), from)
					fmt.Fprintf(a.out, "  - Active account: %v\n  - Git operations: %s\n  - Token: %s\n", u == l.User, row["gitProtocol"], t)
					if sc != "" {
						fmt.Fprintf(a.out, "  - Scopes: %s\n", sc)
					}
				}
				hosts[h] = rows
			}
			if want != nil {
				return o.print(a, M{"hosts": hosts})
			}
			if wrong {
				return quiet(1)
			}
			return nil
		}, host, o.flags("hosts"), func(c *cobra.Command) {
			c.Flags().BoolVarP(&show, "show-token", "t", false, "show the whole token")
			c.Flags().BoolVarP(&active, "active", "a", false, "only the account in use")
		}),
		cmd("token", "Print the token", func(*cobra.Command, []string) error {
			t, err := a.site()
			if err != nil {
				return err
			}
			if l := a.conf.Hosts[t.name]; user != "" && l != nil {
				t.token = l.Tokens[user]
			}
			if t.token == "" {
				return needLogin{t.name}
			}
			fmt.Fprintln(a.out, t.token)
			return nil
		}, host, who),
		cmd("setup-git", "Let git sign in with merg", func(*cobra.Command, []string) error {
			if a.host != "" {
				u, n := hostURL(a.host)
				if a.conf.Hosts[n] == nil && !force {
					return needLogin{n}
				}
				return a.setupGit(n, u)
			}
			if len(a.conf.Hosts) == 0 {
				return needLogin{}
			}
			for h, l := range a.conf.Hosts {
				if err := a.setupGit(h, l.URL); err != nil {
					return err
				}
			}
			return nil
		}, host, func(c *cobra.Command) {
			c.Flags().BoolVarP(&force, "force", "f", false, "even without being signed in")
		}),
		hidden(cmd("git-credential <operation>", "Answers git", func(_ *cobra.Command, args []string) error { return a.gitCredential(args[0]) })),
	)
}

// login2 names the type inside of functions that have a variable login.
type login2 = login

func hidden(c *cobra.Command) *cobra.Command { c.Hidden = true; return c }

func or(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}

// device signs in with a code that is typed in a browser.
func (a *app) device(scopes []string, clip bool) (string, error) {
	post := func(path string, f url.Values) (M, error) {
		r, err := http.NewRequest("POST", a.at.url+path, strings.NewReader(f.Encode()))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", "application/json")
		x, err := http.DefaultClient.Do(r)
		if err != nil {
			return nil, fmt.Errorf("%s can't be reached: %w", a.at.name, err)
		}
		defer x.Body.Close()
		if x.StatusCode >= 500 || x.StatusCode == 404 {
			return nil, fmt.Errorf("%s doesn't let merg sign in with a browser (HTTP %d); use --with-token", a.at.name, x.StatusCode)
		}
		var m M
		return m, decode(x.Body, &m)
	}
	m, err := post("/login/device/code", url.Values{"client_id": {clientID}, "scope": {strings.Join(scopes, " ")}})
	if err != nil {
		return "", err
	}
	if e := str(m, "error"); e != "" {
		return "", errors.New(or(str(m, "error_description"), e))
	}
	code := str(m, "user_code")
	fmt.Fprintf(a.err, "%s Your one-time code: %s\n", a.wait("!"), a.bold(code))
	if clip {
		if err := a.copy(code); err != nil {
			a.warn("%v", err)
		}
	}
	u := str(m, "verification_uri")
	if a.ask {
		if _, err := a.question("Press Enter to open "+u, ""); err != nil {
			return "", err
		}
		if err := a.open(u); err != nil {
			a.warn("%v", err)
		}
	} else {
		fmt.Fprintf(a.err, "Open %s and type it in.\n", u)
	}
	pause := time.Duration(max(1, num(m, "interval"))) * time.Second
	end := time.Now().Add(time.Duration(num(m, "expires_in")) * time.Second)
	for time.Now().Before(end) {
		time.Sleep(pause)
		x, err := post("/login/oauth/access_token", url.Values{"client_id": {clientID}, "device_code": {str(m, "device_code")}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}})
		if err != nil {
			return "", err
		}
		switch e := str(x, "error"); e {
		case "":
			return str(x, "access_token"), nil
		case "authorization_pending":
		case "slow_down":
			pause += 5 * time.Second
		default:
			return "", errors.New(or(str(x, "error_description"), e))
		}
	}
	return "", errors.New("the code isn't valid any more; start again")
}

func (a *app) setupGit(name, u string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	k := "credential." + u + ".helper"
	if _, err := git("config", "--global", "--replace-all", k, ""); err != nil {
		return err
	}
	_, err = git("config", "--global", "--add", k, "!"+shellWord(exe)+" auth git-credential")
	if err == nil {
		a.note("git signs in to %s with merg", name)
	}
	return err
}

func shellWord(s string) string {
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (a *app) gitCredential(op string) error {
	if op != "get" {
		return nil
	}
	m := map[string]string{}
	for {
		l, err := readLine(a.in)
		if err != nil || l == "" {
			break
		}
		k, v, _ := strings.Cut(l, "=")
		m[k] = v
	}
	if u, err := url.Parse(m["url"]); m["url"] != "" && err == nil {
		m["protocol"], m["host"] = u.Scheme, u.Host
	}
	h := a.conf.Hosts[strings.ToLower(m["host"])]
	user, tok := "", ""
	if h != nil {
		user, tok = h.User, h.Tokens[h.User]
		if t := h.Tokens[m["username"]]; t != "" {
			user, tok = m["username"], t
		}
		if u, _ := url.Parse(h.URL); u == nil || u.Scheme != m["protocol"] {
			return quiet(1)
		}
	}
	if _, n := hostURL(os.Getenv("MERG_HOST")); os.Getenv("MERG_TOKEN") != "" && n == strings.ToLower(m["host"]) {
		user, tok = "x-access-token", os.Getenv("MERG_TOKEN")
	}
	if tok == "" {
		return quiet(1)
	}
	fmt.Fprintf(a.out, "protocol=%s\nhost=%s\nusername=%s\npassword=%s\n", m["protocol"], m["host"], user, tok)
	return nil
}
