package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// client is somebody's git, with a directory of its own.
type client struct {
	*testing.T
	dir string
	env []string
}

func (c *client) git(args ...string) (string, error) {
	x := exec.Command("git", args...)
	x.Dir = c.dir
	x.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "HOME="+filepath.Dir(c.dir), "GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com", "GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@example.com")
	x.Env = append(x.Env, c.env...)
	b, err := x.CombinedOutput()
	return string(b), err
}

func (c *client) must(args ...string) string {
	c.Helper()
	o, err := c.git(args...)
	if err != nil {
		c.Fatalf("git %v: %v\n%s", args, err, o)
	}
	return o
}

// leak commits a new made-up credential and gives it.
func (c *client) leak(file string) string {
	c.Helper()
	s := core.MakeToken(core.TokenPersonal)
	if err := os.WriteFile(filepath.Join(c.dir, file), []byte("first\ntoken = "+s+"\n"), 0o600); err != nil {
		c.Fatal(err)
	}
	c.must("add", file)
	c.must("commit", "-q", "-m", "Add "+file)
	return s
}

// over makes a clone for each way to push.
func (f *forge) over(r *core.Repo) map[string]*client {
	f.Helper()
	must := func(err error) {
		f.Helper()
		if err != nil {
			f.Fatal(err)
		}
	}
	home := f.TempDir()
	token := f.key(f.u, "repo")
	ways := map[string][]string{"https": {strings.Replace(f.url, "://", "://ada:"+token+"@", 1) + "/" + r.Full() + ".git"}}
	if _, err := exec.LookPath("ssh"); err == nil {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		must(err)
		go f.x.SSH.Serve(l)
		f.Cleanup(f.x.SSH.Close)
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		must(err)
		b, err := ssh.MarshalPrivateKey(key, "")
		must(err)
		must(os.WriteFile(filepath.Join(home, "key"), pem.EncodeToMemory(b), 0o600))
		p, err := ssh.NewPublicKey(pub)
		must(err)
		f.enter("ada").send("/settings/keys", "do", "add", "title", "Boat", "use", "auth", "key", string(ssh.MarshalAuthorizedKey(p)))
		_, port, _ := net.SplitHostPort(l.Addr().String())
		ways["ssh"] = []string{"ssh://git@127.0.0.1:" + port + "/" + r.Full() + ".git", "GIT_SSH_COMMAND=ssh -F none -i " + home + "/key -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"}
	}
	out := map[string]*client{}
	for way, x := range ways {
		for _, v := range []string{"0", "2"} {
			c := &client{f.T, filepath.Join(home, way+v), append([]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.version", "GIT_CONFIG_VALUE_0=" + v}, x[1:]...)}
			must(os.Mkdir(c.dir, 0o755))
			c.must("clone", "-q", x[0], ".")
			out[way+", version "+v] = c
		}
	}
	return out
}

// A push with credentials in it is refused, and the option that the message
// names lets it in, whatever is pushed and however.
func TestPushOptions(t *testing.T) {
	f := plant(t, nil)
	s := f.x.S
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	alerts := func(state string) []*core.Alert {
		l, err := db.Many[core.Alert](f.ctx, s.DB, "WHERE t.repo_id=? AND t.kind='secret' AND t.state=?", r.ID, state)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	wait := func(state string, n int) []*core.Alert {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(30 * time.Millisecond) {
			if l := alerts(state); len(l) == n || time.Now().After(end) {
				if len(l) != n {
					t.Fatalf("%d %s alerts, want %d", len(l), state, n)
				}
				return l
			}
		}
	}
	open, total := 0, 0
	for name, c := range f.over(r) {
		own := strings.NewReplacer(", version ", "", " ", "").Replace(name)
		refused := func(what string, args ...string) {
			t.Helper()
			o, err := c.git(append([]string{"push"}, args...)...)
			if err == nil || !strings.Contains(o, "what looks like credentials") || !strings.Contains(o, "git push -o allow-secret") {
				t.Fatalf("%s: %s got in without the option: %s", name, what, o)
			}
		}
		accepted := func(what string, n int, args ...string) {
			t.Helper()
			if o, err := c.git(append([]string{"push"}, args...)...); err != nil {
				t.Fatalf("%s: %s didn't get in with the option: %s", name, what, o)
			}
			total += n
		}

		// A branch that is there already.
		c.must("checkout", "-q", "-b", own)
		c.must("push", "-q", "-u", "origin", own)
		c.leak(own + "-1")
		refused("a commit")
		refused("another option", "-o", "allow-secretary", "-o", "ci.skip")
		if o, err := c.git("push", "-o", "allow-secret=because"); err == nil || !strings.Contains(o, "used_in_tests, false_positive, will_fix_later") {
			t.Errorf("%s: an unknown reason: %s", name, o)
		}
		accepted("a commit", 1, "-o", "allow-secret")

		// A new branch and tags, several at once, with several options.
		c.must("checkout", "-q", "-b", own+"-new")
		c.leak(own + "-2")
		refused("a new branch", "origin", own+"-new")
		accepted("a new branch", 1, "-o", "ci.skip", "-o", "allow-secret", "-o", "title=Ünï code \"quoted\" \\n", "origin", own+"-new")
		c.leak(own + "-3")
		c.must("tag", own+"-light")
		refused("a tag", "origin", own+"-light")
		accepted("a tag", 1, "-o", "allow-secret", "origin", own+"-light")
		c.must("checkout", "-q", "-b", own+"-b1", "origin/main")
		c.leak(own + "-4")
		c.must("tag", "-a", "-m", "One", own+"-one")
		c.must("checkout", "-q", "-b", own+"-b2", "origin/main")
		c.leak(own + "-5")
		all := []string{"origin", own + "-b1", own + "-b2", own + "-one"}
		refused("several at once", all...)
		if o := c.must("ls-remote", "origin", own+"-*"); strings.Contains(o, own+"-b1") {
			t.Errorf("%s: a part of a refused push got in: %s", name, o)
		}
		accepted("several at once", 2, append([]string{"--atomic", "-o", "allow-secret"}, all...)...)

		// Only an older commit has it.
		c.must("checkout", "-q", "-b", own+"-old", "origin/main")
		was := c.leak(own + "-6")
		c.must("rm", "-q", own+"-6")
		c.must("commit", "-q", "-m", "Take it out again")
		refused("an older commit", "origin", own+"-old")
		accepted("an older commit", 1, "-o", "allow-secret", "origin", own+"-old")

		// A forced push, with the option from the configuration.
		c.must("reset", "-q", "--hard", "origin/main")
		c.leak(own + "-7")
		refused("a forced push", "--force", "origin", own+"-old")
		c.must("config", "push.pushOption", "allow-secret=will_fix_later")
		accepted("a forced push", 1, "--force", "origin", own+"-old")
		c.must("config", "--unset", "push.pushOption")
		open += 7

		// What was let in once doesn't come up again.
		if err := os.WriteFile(filepath.Join(c.dir, "again"), []byte(was+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.must("add", "again")
		c.must("commit", "-q", "-m", "The same again")
		wait("open", open)
		accepted("a known one", 0, "origin", own+"-old")

		// With a reason that settles it.
		c.leak(own + "-8")
		accepted("one for tests", 1, "-o", "allow-secret=used_in_tests", "origin", own+"-old")
		if l := wait("resolved", total-open); !slices.ContainsFunc(l, func(x *core.Alert) bool {
			return x.Path == own+"-8" && x.Resolution == "used_in_tests" && x.ResolvedBy == f.u.ID
		}) {
			t.Errorf("%s: no alert is resolved as used in tests", name)
		}
	}

	// All of them are on record, with who let them in.
	for _, x := range append(alerts("open"), alerts("resolved")...) {
		if x.Data.V["bypassed"] != true || fmt.Sprint(x.Data.V["bypassed_by"]) != fmt.Sprint(f.u.ID) {
			t.Errorf("alert %d on %s doesn't say who let it in: %v", x.Number, x.Path, x.Data.V["bypassed_by"])
		}
	}
	ada := f.enter("ada")
	x := alerts("open")[0]
	ada.see("/ada/lake/security/secret-scanning", x.Path)
	ada.see(fmt.Sprintf("/ada/lake/security/secret-scanning/%d", x.Number), "pushed it although", "ada")
	f.want("the API", f.call(f.key(f.u, "repo"), "GET", fmt.Sprintf("/api/v3/repos/ada/lake/secret-scanning/alerts/%d", x.Number), nil), 200, `"push_protection_bypassed":true`, `"login":"ada"`)
	n, err := s.DB.Int(f.ctx, "SELECT COUNT(*) FROM audit WHERE repo_id=? AND action='secret_scanning_push_protection.bypass' AND actor_id=?", r.ID, f.u.ID)
	if err != nil || n == 0 {
		t.Errorf("the log has %d entries about it: %v", n, err)
	}

	// The option is no way around the right to push.
	bob, _ := testkit.User(t, s, "bob")
	c := &client{t, filepath.Join(t.TempDir(), "bob"), nil}
	if err := os.Mkdir(c.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c.must("clone", "-q", strings.Replace(f.url, "://", "://bob:"+f.key(bob, "repo")+"@", 1)+"/ada/lake.git", ".")
	c.leak("bob")
	if o, err := c.git("push", "-o", "allow-secret"); err == nil {
		t.Errorf("a stranger pushed: %s", o)
	}
}
