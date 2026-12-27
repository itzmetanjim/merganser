// Package config reads the instance configuration.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the whole configuration of an instance.
type Config struct {
	Instance     Instance     `toml:"instance"`
	HTTP         HTTP         `toml:"http"`
	SSH          SSH          `toml:"ssh"`
	Database     Database     `toml:"database"`
	Storage      Storage      `toml:"storage"`
	Mail         Mail         `toml:"mail"`
	Accounts     Accounts     `toml:"accounts"`
	Components   Components   `toml:"components"`
	CI           CI           `toml:"ci"`
	Packages     Packages     `toml:"packages"`
	Dependencies Dependencies `toml:"dependencies"`
	Pages        Pages        `toml:"pages"`
	Federation   Federation   `toml:"federation"`
	AI           AI           `toml:"ai"`
	Limits       Limits       `toml:"limits"`
	Compat       Compat       `toml:"compat"`
	OIDC         []OIDC       `toml:"oidc"`

	path string
	base *url.URL
}

// Instance is what makes this installation recognisable.
type Instance struct {
	Name         string `toml:"name"`          // shown everywhere a product name would be
	Tagline      string `toml:"tagline"`       // one line on the front page
	URL          string `toml:"url"`           // public address, without a trailing slash
	Data         string `toml:"data"`          // directory for everything that is stored
	Accent       string `toml:"accent"`        // CSS colour of buttons and links
	Logo         string `toml:"logo"`          // path of an SVG or PNG file that replaces the mark
	ObjectFormat string `toml:"object_format"` // sha1 or sha256, for new repositories
	Branch       string `toml:"branch"`        // name of the first branch
	Footer       string `toml:"footer"`        // Markdown at the bottom of each page
	Private      bool   `toml:"private"`       // nothing is visible without signing in
}

// HTTP is the web listener.
type HTTP struct {
	Listen       string   `toml:"listen"`
	TLSCert      string   `toml:"tls_cert"`
	TLSKey       string   `toml:"tls_key"`
	TrustedProxy []string `toml:"trusted_proxies"` // addresses whose X-Forwarded-For is believed
}

// SSH is the built-in SSH server.
type SSH struct {
	Listen string `toml:"listen"`
	Host   string `toml:"host"` // name in clone addresses, defaults to the URL's host
	Port   int    `toml:"port"` // port in clone addresses, defaults to the listener's
	User   string `toml:"user"`
}

// Database picks where records go.
type Database struct {
	URL string `toml:"url"` // sqlite:PATH or postgres://...
}

// Storage picks where files go.
type Storage struct {
	Type      string `toml:"type"` // file or s3
	Endpoint  string `toml:"endpoint"`
	Region    string `toml:"region"`
	Bucket    string `toml:"bucket"`
	AccessKey string `toml:"access_key"`
	SecretKey string `toml:"secret_key"`
	PathStyle bool   `toml:"path_style"`
}

// Mail is the outgoing mail server. No host means no mail.
type Mail struct {
	Host     string `toml:"host"`
	Port     int    `toml:"port"`
	User     string `toml:"user"`
	Password string `toml:"password"`
	From     string `toml:"from"`
	TLS      string `toml:"tls"` // starttls, tls or none
}

// Accounts says who can join and how sign-in works.
type Accounts struct {
	Registration   string   `toml:"registration"` // open, approval, invite or closed
	VerifyEmail    bool     `toml:"verify_email"` // see core.Held
	RequireTwoStep bool     `toml:"require_two_factor"`
	SessionDays    int      `toml:"session_days"`
	DefaultPrivate bool     `toml:"default_private_repositories"`
	CreateOrgs     bool     `toml:"users_can_create_organizations"`
	ReservedNames  []string `toml:"reserved_names"`
	// LeakedPasswords is an address that speaks the API of Pwned Passwords.
	// It is asked when somebody chooses a password, and gets the first 5 of
	// the 40 digits of its SHA-1. Empty asks nobody.
	LeakedPasswords string `toml:"leaked_passwords"`
}

// Components switches whole features on or off.
type Components struct {
	SSH            bool `toml:"ssh"`
	LFS            bool `toml:"lfs"`
	Mirrors        bool `toml:"mirrors"`
	Insights       bool `toml:"insights"`
	Issues         bool `toml:"issues"`
	Pulls          bool `toml:"pulls"`
	MergeQueue     bool `toml:"merge_queue"`
	Discussions    bool `toml:"discussions"`
	Projects       bool `toml:"projects"`
	Wiki           bool `toml:"wiki"`
	Snippets       bool `toml:"snippets"`
	Social         bool `toml:"social"`
	Orgs           bool `toml:"orgs"`
	Apps           bool `toml:"apps"`
	OIDCLogin      bool `toml:"oidc_login"`
	GraphQL        bool `toml:"graphql"`
	Webhooks       bool `toml:"webhooks"`
	CI             bool `toml:"ci"`
	Releases       bool `toml:"releases"`
	Packages       bool `toml:"packages"`
	Pages          bool `toml:"pages"`
	SecretScanning bool `toml:"secret_scanning"`
	Dependencies   bool `toml:"dependencies"`
	CodeScanning   bool `toml:"code_scanning"`
	Advisories     bool `toml:"advisories"`
	Federation     bool `toml:"federation"`
	Import         bool `toml:"import"`
}

// Map gives the switches by name.
func (c Components) Map() map[string]bool {
	out := map[string]bool{}
	v := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		out[v.Type().Field(i).Tag.Get("toml")] = v.Field(i).Bool()
	}
	return out
}

// Names lists the components in a stable order.
func (c Components) Names() []string {
	var out []string
	for n := range c.Map() {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// CI sets how jobs run.
type CI struct {
	// Runner is where jobs go when nobody registered a runner for their
	// labels: none, host, docker, e2b, vercel, modal, daytona or command.
	Runner           string   `toml:"runner"`
	URL              string   `toml:"url"`         // address of this server for jobs, if it isn't the public one
	Labels           []string `toml:"labels"`      // labels the built-in runner answers to
	Capacity         int      `toml:"capacity"`    // jobs at once on the built-in runner
	Image            string   `toml:"image"`       // container image for docker
	ActionsURL       string   `toml:"actions_url"` // where "uses: owner/name" is looked up when it isn't here
	JobMinutes       int      `toml:"job_minutes"`
	LogDays          int      `toml:"log_days"`
	ArtifactDays     int      `toml:"artifact_days"`
	CacheMegabytes   int      `toml:"cache_megabytes"` // per repository
	E2BKey           string   `toml:"e2b_api_key"`
	E2BTemplate      string   `toml:"e2b_template"`
	E2BURL           string   `toml:"e2b_url"`
	VercelToken      string   `toml:"vercel_token"`
	VercelTeam       string   `toml:"vercel_team"`
	VercelProject    string   `toml:"vercel_project"`
	VercelURL        string   `toml:"vercel_url"`
	ModalTokenID     string   `toml:"modal_token_id"`
	ModalTokenSecret string   `toml:"modal_token_secret"`
	ModalApp         string   `toml:"modal_app"`
	ModalImage       string   `toml:"modal_image"`
	ModalEnvironment string   `toml:"modal_environment"`
	DaytonaKey       string   `toml:"daytona_api_key"`
	DaytonaImage     string   `toml:"daytona_image"`
	DaytonaRegion    string   `toml:"daytona_region"`
	DaytonaURL       string   `toml:"daytona_url"`
	Command          []string `toml:"command"` // started with RUNNER_URL and RUNNER_TOKEN set
}

// Packages switches the registries one by one.
type Packages struct {
	Container bool `toml:"container"`
	NPM       bool `toml:"npm"`
	Maven     bool `toml:"maven"`
	NuGet     bool `toml:"nuget"`
	RubyGems  bool `toml:"rubygems"`
	PyPI      bool `toml:"pypi"`
	Cargo     bool `toml:"cargo"`
	Go        bool `toml:"go"`
	Generic   bool `toml:"generic"`
}

// Dependencies says where weaknesses of packages are looked up.
type Dependencies struct {
	// Database is an address that speaks the API of OSV. The names and
	// versions of packages go there. Empty looks nothing up.
	Database string `toml:"database"`
}

// Pages says where published sites live.
type Pages struct {
	// Domain serves sites at OWNER.DOMAIN/REPO. Empty means a separate
	// listener is needed.
	Domain string `toml:"domain"`
	// Listen serves sites at /OWNER/REPO on another port, for setups without
	// a second domain.
	Listen string `toml:"listen"`
	URL    string `toml:"url"` // public address of Listen
}

// Federation says which other instances are talked to.
type Federation struct {
	Mode  string   `toml:"mode"` // open, or allow for listed hosts only
	Allow []string `toml:"allow"`
	Block []string `toml:"block"`
	// AllowPrivateHosts permits plain HTTP and private addresses, for tests
	// and closed networks.
	AllowPrivateHosts bool `toml:"allow_private_hosts"`
}

// Limits protects the instance.
type Limits struct {
	APIPerHour     int  `toml:"api_requests_per_hour"`
	AnonPerHour    int  `toml:"anonymous_api_requests_per_hour"`
	GraphQLPoints  int  `toml:"graphql_points_per_hour"`
	SearchPerMin   int  `toml:"search_requests_per_minute"`
	UploadMB       int  `toml:"upload_megabytes"`
	FileMB         int  `toml:"web_file_megabytes"`
	PushFileMB     int  `toml:"push_file_megabytes"`    // biggest single file in a push, 0 is no limit
	PackageMB      int  `toml:"package_file_megabytes"` // biggest single file of a package, 0 is no limit
	ReposPerUser   int  `toml:"repositories_per_user"`
	DiffFiles      int  `toml:"diff_files"`
	DiffLines      int  `toml:"diff_lines"`
	WebhookPrivate bool `toml:"webhooks_to_private_addresses"`
}

// Compat controls names that exist only for programs written for GitHub.
type Compat struct {
	Version string `toml:"version"` // the server version /meta reports, which gh reads to pick features
	Headers bool   `toml:"headers"` // send X-GitHub-* webhook headers
}

// OIDC is an outside login provider.
type OIDC struct {
	ID           string   `toml:"id"`
	Name         string   `toml:"name"`
	Issuer       string   `toml:"issuer"`
	ClientID     string   `toml:"client_id"`
	ClientSecret string   `toml:"client_secret"`
	Scopes       []string `toml:"scopes"`
	Create       bool     `toml:"create_accounts"`
}

// Default gives a configuration that works for trying things out.
func Default() *Config {
	c := &Config{}
	c.Instance = Instance{Name: "Merganser", Tagline: "A home for your code that you can take with you.", URL: "http://localhost:3000", Data: "./data", ObjectFormat: "sha1", Branch: "main"}
	c.HTTP.Listen = ":3000"
	c.SSH = SSH{Listen: ":2222", User: "git"}
	c.Storage.Type = "file"
	c.Storage.PathStyle = true
	c.Mail = Mail{Port: 587, TLS: "starttls"}
	c.Accounts = Accounts{Registration: "open", SessionDays: 30, CreateOrgs: true, LeakedPasswords: "https://api.pwnedpasswords.com"}
	v := reflect.ValueOf(&c.Components).Elem()
	for i := 0; i < v.NumField(); i++ {
		v.Field(i).SetBool(true)
	}
	// These reach out to other machines or need more setup, so they wait for
	// a decision.
	c.Components.Federation = false
	c.Components.OIDCLogin = false
	c.CI = CI{Runner: "none", Labels: []string{"ubuntu-latest", "self-hosted", "linux"}, Capacity: 2, Image: "ghcr.io/catthehacker/ubuntu:act-24.04", ActionsURL: "https://github.com", JobMinutes: 360, LogDays: 90, ArtifactDays: 90, CacheMegabytes: 10240, E2BTemplate: "base", E2BURL: "https://api.e2b.app", VercelURL: "https://api.vercel.com", ModalApp: "merganser-ci", DaytonaURL: "https://api.daytona.com"}
	c.Dependencies.Database = "https://api.osv.dev"
	c.Packages = Packages{true, true, true, true, true, true, true, true, true}
	c.Federation.Mode = "allow"
	c.AI = AI{Minutes: 20, AtOnce: 2, PerDay: 50, DiffKB: 600, CodeMB: 100}
	c.Limits = Limits{APIPerHour: 15000, AnonPerHour: 600, GraphQLPoints: 15000, SearchPerMin: 60, UploadMB: 2048, FileMB: 25, PushFileMB: 0, PackageMB: 10240, DiffFiles: 300, DiffLines: 20000}
	c.Compat = Compat{Version: "3.21.0", Headers: true}
	return c
}

// Load reads a file over the defaults. An empty path uses defaults and the
// environment only.
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		md, err := toml.DecodeFile(path, c)
		if err != nil {
			return nil, err
		}
		if u := md.Undecoded(); len(u) > 0 {
			return nil, fmt.Errorf("%s: unknown setting %s", path, u[0])
		}
		c.path = path
	}
	if err := c.env(os.Environ()); err != nil {
		return nil, err
	}
	return c, c.finish()
}

// env applies FORGE_SECTION__KEY variables, for example FORGE_HTTP__LISTEN.
func (c *Config) env(vars []string) error {
	v := reflect.ValueOf(c).Elem()
	for _, kv := range vars {
		k, val, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(k, "FORGE_")
		sec, key, ok2 := strings.Cut(rest, "__")
		if !ok || !ok2 {
			continue
		}
		f := fieldByTag(v, strings.ToLower(sec))
		if f.IsValid() && f.Kind() == reflect.Struct {
			f = fieldByTag(f, strings.ToLower(key))
		}
		if !f.IsValid() {
			return fmt.Errorf("environment variable %s matches no setting", k)
		}
		switch f.Kind() {
		case reflect.String:
			f.SetString(val)
		case reflect.Bool:
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			f.SetBool(b)
		case reflect.Int:
			n, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			f.SetInt(int64(n))
		case reflect.Slice:
			f.Set(reflect.ValueOf(splitList(val)))
		}
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func fieldByTag(v reflect.Value, tag string) reflect.Value {
	for i := 0; i < v.NumField(); i++ {
		if v.Type().Field(i).Tag.Get("toml") == tag {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}

func (c *Config) finish() error {
	c.Instance.URL = strings.TrimRight(c.Instance.URL, "/")
	u, err := url.Parse(c.Instance.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("instance.url must be a full http or https address, not %q", c.Instance.URL)
	}
	if u.Path != "" {
		return errors.New("instance.url can't have a path, because existing clients expect the server at the root")
	}
	c.base = u
	if c.Instance.Data, err = filepath.Abs(c.Instance.Data); err != nil {
		return err
	}
	if c.Database.URL == "" {
		c.Database.URL = "sqlite:" + filepath.Join(c.Instance.Data, "forge.db")
	}
	if c.SSH.Host == "" {
		c.SSH.Host = u.Hostname()
	}
	if c.SSH.Port == 0 {
		if i := strings.LastIndex(c.SSH.Listen, ":"); i >= 0 {
			c.SSH.Port, _ = strconv.Atoi(c.SSH.Listen[i+1:])
		}
	}
	if f := c.Instance.ObjectFormat; f != "sha1" && f != "sha256" {
		return fmt.Errorf("instance.object_format must be sha1 or sha256, not %q", f)
	}
	switch c.Accounts.Registration {
	case "open", "approval", "invite", "closed":
	default:
		return fmt.Errorf("accounts.registration must be open, approval, invite or closed, not %q", c.Accounts.Registration)
	}
	switch c.CI.Runner {
	case "none", "host", "docker", "e2b", "vercel", "modal", "daytona", "command":
	default:
		return fmt.Errorf("ci.runner must be none, host, docker, e2b, vercel, modal, daytona or command, not %q", c.CI.Runner)
	}
	if c.Federation.Mode != "open" && c.Federation.Mode != "allow" {
		return fmt.Errorf("federation.mode must be open or allow, not %q", c.Federation.Mode)
	}
	return c.AI.check()
}

// Warnings are settings that don't work together.
func (c *Config) Warnings() []string {
	var out []string
	if c.Accounts.VerifyEmail && c.Mail.Host == "" {
		out = append(out, "accounts.verify_email is on, but there is no mail server in [mail], so nobody could confirm an address. Until there is one, new addresses count as confirmed and nothing is held back.")
	}
	return out
}

// Path is the file the configuration came from.
func (c *Config) Path() string { return c.path }

// Host is the public host name with its port, if any.
func (c *Config) Host() string { return c.base.Host }

// Hostname is the public host name alone.
func (c *Config) Hostname() string { return c.base.Hostname() }

// Secure reports whether the public address is HTTPS.
func (c *Config) Secure() bool { return c.base.Scheme == "https" }

// SessionLife is how long a sign-in lasts.
func (c *Config) SessionLife() time.Duration {
	return time.Duration(c.Accounts.SessionDays) * 24 * time.Hour
}

// CloneHTTP is the HTTP address of a repository.
func (c *Config) CloneHTTP(full string) string { return c.Instance.URL + "/" + full + ".git" }

// CloneSSH is the SSH address of a repository. The short form only works on
// the standard port.
func (c *Config) CloneSSH(full string) string {
	if c.SSH.Port == 22 || c.SSH.Port == 0 {
		return fmt.Sprintf("%s@%s:%s.git", c.SSH.User, c.SSH.Host, full)
	}
	return fmt.Sprintf("ssh://%s@%s:%d/%s.git", c.SSH.User, c.SSH.Host, c.SSH.Port, full)
}

// Reload checks the settings again after a program changed them.
func (c *Config) Reload() error { return c.finish() }

// Shown is the configuration as text, without anything secret.
func (c *Config) Shown() string {
	x := *c
	x.OIDC = append([]OIDC(nil), c.OIDC...)
	x.AI.Agents = append([]Agent(nil), c.AI.Agents...)
	for i, a := range x.AI.Agents {
		m := map[string]string{}
		for k := range a.Env {
			m[k] = "(hidden)"
		}
		x.AI.Agents[i].Env = m
	}
	var hide func(v reflect.Value)
	hide = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Slice:
			for i := range v.Len() {
				hide(v.Index(i))
			}
		case reflect.Struct:
			for i := range v.NumField() {
				f, t := v.Field(i), v.Type().Field(i).Tag.Get("toml")
				if f.Kind() != reflect.String {
					if f.CanSet() {
						hide(f)
					}
					continue
				}
				if f.CanSet() && f.String() != "" && (strings.Contains(t, "password") || strings.Contains(t, "secret") || strings.Contains(t, "token") || strings.HasSuffix(t, "_key")) {
					f.SetString("(hidden)")
				}
			}
		}
	}
	hide(reflect.ValueOf(&x).Elem())
	if u, err := url.Parse(x.Database.URL); err == nil && u.User != nil {
		if _, ok := u.User.Password(); ok {
			u.User = url.UserPassword(u.User.Username(), "hidden")
			x.Database.URL = u.String()
		}
	}
	b, err := toml.Marshal(&x)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
