package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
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
		l, err := db.Many[core.Alert](f.ctx, s.DB, "WHERE t.repo_id=? AND t.kind='secret' AND t.state=? ORDER BY t.number DESC", r.ID, state)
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
	ada.see(fmt.Sprintf("/ada/lake/security/secret-scanning/%d", x.Number), "bypassed push protection", "ada")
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

// Pages and programs can let a credential in too, each in its own way.
func TestSecretsLetIn(t *testing.T) {
	f := plant(t, nil)
	s := f.x.S
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	secret := func() string { return core.MakeToken(core.TokenPersonal) }
	alert := func(r *core.Repo, path, state, why string, bypassed bool) {
		t.Helper()
		var l []*core.Alert
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
			var err error
			l, err = db.Many[core.Alert](f.ctx, s.DB, "WHERE t.repo_id=? AND t.path=?", r.ID, path)
			must(err)
			if len(l) > 0 {
				break
			}
		}
		if len(l) != 1 {
			t.Fatalf("%d alerts for %s", len(l), path)
		}
		if x := l[0]; x.State != state || x.Resolution != why || (x.Data.V["bypassed"] == true) != bypassed || fmt.Sprint(x.Data.V["bypassed_by"]) != fmt.Sprint(f.u.ID) {
			t.Errorf("the alert for %s is %s, %s, %v", path, x.State, x.Resolution, x.Data.V)
		}
	}

	// The editor and the upload page.
	ada := f.enter("ada")
	page := func(path, why string, kv ...string) (int, string) {
		t.Helper()
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		for i := 0; i < len(kv); i += 2 {
			if name, ok := strings.CutPrefix(kv[i], "file:"); ok {
				p, err := w.CreateFormFile("files", name)
				must(err)
				p.Write([]byte(kv[i+1]))
			} else {
				must(w.WriteField(kv[i], kv[i+1]))
			}
		}
		w.Close()
		q, err := http.NewRequest("POST", f.url+path, &b)
		must(err)
		q.Header.Set("Content-Type", w.FormDataContentType())
		q.Header.Set("X-Requested-With", "fetch")
		if why != "" {
			q.Header.Set("X-Allow-Secret", why)
		}
		a, err := ada.c.Do(q)
		must(err)
		defer a.Body.Close()
		o, _ := io.ReadAll(a.Body)
		return a.StatusCode, string(o)
	}
	for _, x := range []struct{ path, file, why string }{{"/ada/lake/new/main", "edited", "used_in_tests"}, {"/ada/lake/upload/main", "sent", "will_fix_later"}} {
		kv := []string{"path", x.file, "text", "a\nkey " + secret() + "\n", "title", "Add it", "where", "here"}
		if x.file == "sent" {
			kv = []string{"file:sent", "a\nkey " + secret() + "\n", "title", "Add it", "where", "here"}
		}
		code, o := page(x.path, "", kv...)
		if code != 409 || !strings.Contains(o, `"secrets":[{`) || !strings.Contains(o, `"line":2`) || !strings.Contains(o, `"path":"`+x.file) || strings.Contains(o, "git push") || strings.Contains(o, "placeholder") {
			t.Errorf("%s gave %d %s", x.path, code, o)
		}
		if code, o := page(x.path, "because", kv...); code != 422 {
			t.Errorf("%s with an unknown reason gave %d %s", x.path, code, o)
		}
		if code, o := page(x.path, x.why, kv...); code != 200 {
			t.Fatalf("%s with a reason gave %d %s", x.path, code, o)
		}
		if x.why == "used_in_tests" {
			alert(r, x.file, "resolved", x.why, true)
		} else {
			alert(r, x.file, "open", "", true)
		}
	}

	// The API: a file, and commits made piece by piece.
	bob, bobs := testkit.User(t, s, "bob")
	in, err := s.SetCollaborator(f.ctx, r, bob, core.Write)
	must(err)
	must(s.AnswerRepoInvite(bobs, in.ID, true))
	key, his := f.key(f.u, "repo"), f.key(bob, "repo")
	const at = "/api/v3/repos/ada/lake"
	ask := func(token, method, path string, body any) answer {
		t.Helper()
		b, err := json.Marshal(body)
		must(err)
		return f.call(token, method, path, b)
	}
	held := func(a answer) string {
		t.Helper()
		var v struct {
			Metadata struct {
				Scanning struct {
					L []struct {
						ID   string `json:"placeholder_id"`
						Type string `json:"token_type"`
					} `json:"bypass_placeholders"`
				} `json:"secret_scanning"`
			}
		}
		must(json.Unmarshal([]byte(a.body), &v))
		if l := v.Metadata.Scanning.L; a.code != 409 || len(l) != 1 || l[0].Type != "instance_token" {
			t.Fatalf("the API gave %d %s", a.code, a.body)
		}
		return v.Metadata.Scanning.L[0].ID
	}
	put := map[string]any{"message": "Add it", "content": []byte("key " + secret() + "\n")}
	id := held(ask(key, "PUT", at+"/contents/api", put))
	let := func(token, id, reason string) answer {
		return ask(token, "POST", at+"/secret-scanning/push-protection-bypasses", map[string]any{"reason": reason, "placeholder_id": id})
	}
	f.want("somebody else's credential", let(his, id, "false_positive"), 404)
	f.want("an unknown reason", let(key, id, "because"), 422)
	f.want("an unknown credential", let(key, "nothing", "false_positive"), 404)
	f.want("letting it in", let(key, id, "false_positive"), 200, `"reason":"false_positive"`, `"token_type":"instance_token"`, `"expire_at":"20`)
	held(ask(his, "PUT", at+"/contents/api", put)) // for nobody else
	f.want("a file with a credential", ask(key, "PUT", at+"/contents/api", put), 201)
	alert(r, "api", "resolved", "false_positive", true)

	tip := s.Git(r)
	main, err := tip.Branch("main")
	must(err)
	made := func(path string, body map[string]any) string {
		t.Helper()
		a := ask(key, "POST", at+path, body)
		var v struct{ SHA string }
		json.Unmarshal([]byte(a.body), &v)
		if a.code != 201 || v.SHA == "" {
			t.Fatalf("%s gave %d %s", path, a.code, a.body)
		}
		return v.SHA
	}
	tree := made("/git/trees", map[string]any{"base_tree": main, "tree": []any{map[string]any{"path": "piece", "mode": "100644", "type": "blob", "content": "key " + secret() + "\n"}}})
	commit := made("/git/commits", map[string]any{"message": "By pieces", "tree": tree, "parents": []string{main}})
	ref := map[string]any{"ref": "refs/heads/pieces", "sha": commit}
	id = held(ask(key, "POST", at+"/git/refs", ref))
	f.want("letting it in", let(key, id, "will_fix_later"), 200)
	f.want("a branch with a credential", ask(key, "POST", at+"/git/refs", ref), 201)
	alert(r, "piece", "open", "", true)

	// GraphQL answers with the same.
	node := strings.Split(strings.SplitAfter(ask(key, "POST", "/api/graphql", map[string]any{"query": `{repository(owner:"ada",name:"lake"){id ref(qualifiedName:"refs/heads/main"){target{oid}}}}`}).body, `"oid":"`)[1], `"`)[0]
	graph := map[string]any{"query": `mutation($c:Base64String!){createCommitOnBranch(input:{branch:{repositoryNameWithOwner:"ada/lake",branchName:"main"},expectedHeadOid:"` + node + `",message:{headline:"Graph"},fileChanges:{additions:[{path:"graph",contents:$c}]}}){commit{oid}}}`, "variables": map[string]any{"c": []byte("key " + secret() + "\n")}}
	a := ask(key, "POST", "/api/graphql", graph)
	_, rest, ok := strings.Cut(a.body, `"placeholder_id":"`)
	if !ok || !strings.Contains(a.body, "looks like credentials") {
		t.Fatalf("GraphQL gave %s", a.body)
	}
	f.want("letting it in", let(key, strings.Split(rest, `"`)[0], "used_in_tests"), 200)
	f.want("a commit with a credential", ask(key, "POST", "/api/graphql", graph), 200, `"commit":{"oid":"`)
	alert(r, "graph", "resolved", "used_in_tests", true)

	// Nobody is asked about what a repository here has already.
	fork, err := s.Fork(bobs, r, bob, core.ForkOptions{})
	must(err)
	f.want("a file upstream", ask(key, "PUT", at+"/contents/later", map[string]any{"message": "Later", "content": []byte("x\n")}), 201)
	put = map[string]any{"message": "Another", "content": []byte("key " + secret() + "\n")}
	id = held(ask(key, "PUT", at+"/contents/upstream", put))
	f.want("letting it in", let(key, id, "used_in_tests"), 200)
	f.want("a credential upstream", ask(key, "PUT", at+"/contents/upstream", put), 201)
	f.want("bringing a fork up to date", ask(his, "POST", "/api/v3/repos/"+fork.Full()+"/merge-upstream", map[string]any{"branch": "main"}), 200, "fast-forward")
}

// What a push is checked for: all of its commits, and only what they add.
func TestSecretsFound(t *testing.T) {
	f := plant(t, nil)
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	c := f.over(r)["https, version 2"]
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(c.dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		c.must("add", "-A")
		c.must("commit", "-q", "-m", "Write "+name)
	}
	push := func(what string, want ...string) {
		t.Helper()
		o, err := c.git("push", "origin", "HEAD")
		if (err != nil) != (len(want) > 0) {
			t.Fatalf("%s: %v %s", what, err, o)
		}
		for _, w := range want {
			if !strings.Contains(o, w) {
				t.Errorf("%s: no %q in %s", what, w, o)
			}
		}
		if n := strings.Count(o, " (commit "); err != nil && n != len(want) {
			t.Errorf("%s: %d were found, not %d: %s", what, n, len(want), o)
		}
	}
	secret := func() string { return core.MakeToken(core.TokenPersonal) }

	// On a branch that was merged before the push, and gone again there.
	c.must("checkout", "-q", "-b", "side")
	write("side", "one\n"+secret()+"\n")
	write("side", "one\n")
	c.must("checkout", "-q", "main")
	write("main", "main\n")
	c.must("merge", "-q", "--no-edit", "side")
	push("a merged branch", "in side:2")
	c.must("push", "-q", "-o", "allow-secret", "origin", "HEAD")

	// Merging what is here already isn't adding it.
	c.must("checkout", "-q", "-b", "old", "HEAD~1")
	write("old", "old\n")
	c.must("merge", "-q", "--no-edit", "main")
	push("a merge of the main branch")
	c.must("checkout", "-q", "main")

	// What the author of a merge adds in it counts.
	c.must("checkout", "-q", "-b", "left")
	write("both", "left\n")
	c.must("checkout", "-q", "-b", "right", "main")
	write("both", "right\n")
	if o, err := c.git("merge", "left"); err == nil {
		t.Fatal("no conflict:", o)
	}
	write("both", "left and right\n"+secret()+"\n")
	push("a conflict that was solved", "in both:2")
	c.must("checkout", "-q", "main")

	// Names and lines that look like the frame of a diff.
	write("a \"quoted\"\tname", "x\n"+secret()+"\n")
	push("an odd name", "in a \"quoted\"\tname:2")
	c.must("reset", "-q", "--hard", "origin/main")
	write("frame", "x\n++ b/"+secret()+"\n@@ -1 +900 @@\n"+secret()+"\n")
	push("a frame", "in frame:2", "in frame:4")
	c.must("reset", "-q", "--hard", "origin/main")

	// A private key is one by its lines, not by the words above them.
	key := func() string {
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		b, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
	}
	write("about", "Files that begin with -----BEGIN PRIVATE KEY----- are secret.\nif has(s, \"-----BEGIN PRIVATE KEY-----\") {}\n")
	push("a text about keys")
	first := key()
	write("first.pem", first)
	push("a private key", "Private key in first.pem:1")
	c.must("push", "-q", "-o", "allow-secret=used_in_tests", "origin", "HEAD")
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && !f.x.S.DB.Has(f.ctx, "SELECT 1 FROM alerts WHERE repo_id=? AND path='first.pem'", r.ID); time.Sleep(30 * time.Millisecond) {
	}
	write("copy.pem", first)
	push("the same key again")
	write("second.pem", key())
	push("another key", "Private key in second.pem:1")
	c.must("reset", "-q", "--hard", "origin/main")
	write("key.json", `{"key": "`+strings.ReplaceAll(key(), "\n", `\n`)+"\"}\n")
	push("a key in one line", "Private key in key.json:1")
}
