package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/browsertest"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/fed"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func verifying(c *config.Config) { c.Accounts.VerifyEmail = true }

// waits is what everybody hears who still has to confirm an address.
const waits = "Confirm your email address first"

// link gives the newest link that an address was mailed.
func (p *post) link(t *testing.T, to string) string {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		p.mu.Lock()
		for i := len(p.l) - 1; i >= 0; i-- {
			if m := p.l[i]; m.To == to && m.Letter != nil && strings.Contains(m.Letter.URL, "/account/verify/") {
				p.l = append(p.l[:i:i], p.l[i+1:]...)
				p.mu.Unlock()
				return m.Letter.URL
			}
		}
		p.mu.Unlock()
	}
	t.Fatalf("no link for %s", to)
	return ""
}

// try posts a form and gives what came of it.
func (p *person) try(path string, kv ...string) (int, string) {
	p.Helper()
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	r, err := p.c.PostForm(p.url+path, v)
	if err != nil {
		p.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

// An account without a confirmed address meets the same limits on every way
// in, and loses them all at once.
func TestUnconfirmed(t *testing.T) {
	f, box := withMail(t, verifying)
	s := f.x.S
	r := f.repo("lake", "sha1", "README.md", "# Lake\n", ".forge/workflows/x.yml", "on: [push, workflow_dispatch, repository_dispatch]\njobs: {a: {runs-on: none, steps: [{run: 'true'}]}}\n")
	testkit.Put(t, s, f.ctx, r, "side", "main", "Side", "side.txt", "side\n")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	i, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Ice"})
	must(err)
	pr, err := s.CreatePull(f.ctx, r, core.NewPull{NewIssue: core.NewIssue{Title: "Side"}, Head: "side", Base: "main"})
	must(err)
	org, err := s.CreateOrg(f.ctx, "harbor", "", "")
	must(err)

	nell := &person{f, browser()}
	nell.send("/join", "login", "nell", "email", "nell@example.com", "password", "correct horse battery")
	link := box.link(t, "nell@example.com")
	u, err := s.UserByLogin(f.ctx, "nell")
	must(err)
	_, err = s.SetMember(f.ctx, org, u, "member", false)
	must(err)
	in, err := s.SetCollaborator(f.ctx, r, u, core.Write)
	must(err)
	must(s.AnswerRepoInvite(core.As(f.ctx, u), in.ID, true))
	text := "one\n"
	gist, err := s.CreateSnippet(f.ctx, "", true, []core.SnippetFile{{Name: "a.txt", Text: &text}}, "")
	must(err)
	if _, err := s.DB.Exec(f.ctx, "UPDATE snippets SET owner_id=? WHERE id=?", u.ID, gist.ID); err != nil {
		t.Fatal(err)
	}
	token := f.key(u) // from the command line; the page gives none
	runs := func() int64 {
		s.Quiet(f.ctx)
		n, err := s.DB.Int(f.ctx, "SELECT COUNT(*) FROM runs WHERE repo_id=? AND trigger_id=?", r.ID, u.ID)
		must(err)
		return n
	}

	// On the web.
	for _, at := range []string{"/", "/ada/lake", "/new", "/explore"} {
		nell.see(at, "Confirm your email address to go further", "nell@example.com")
	}
	nell.see("/settings/emails", "Unverified", "Resend verification", "You can't make or fork repositories")
	nell.see("/settings/keys")
	forms := [][]string{{"/new", "name", "boat", "owner", "nell"}, {"/ada/lake/star", "on", "1"}, {"/ada/lake/issues", "title", "Leak"}, {f.path("/ada/lake/issues/%d/comment", i.Number), "body", "Yes"}, {"/gist", "name", "a.txt", "text", "one"},
		{"/ada/lake/fork", "owner", "nell", "name", "lake"}, {"/settings/tokens/new", "name", "x"}, {"/orgs/harbor/invitation", "do", "yes"}}
	for _, x := range forms {
		if code, b := nell.try(x[0], x[1:]...); code != 403 || !strings.Contains(b, waits) || strings.Contains(b, "at http://") {
			t.Errorf("%v gave %d: %s", x, code, plainText(b))
		}
	}
	for _, at := range []string{"/settings/tokens/new", "/settings/tokens/new/fine", "/login/oauth/authorize?client_id=178c6fc778ccc68e1d6a&redirect_uri=http://127.0.0.1/callback"} {
		q, err := nell.c.Get(f.url + at)
		must(err)
		b, _ := io.ReadAll(q.Body)
		q.Body.Close()
		if q.StatusCode != 403 || !strings.Contains(string(b), waits) {
			t.Errorf("%s gave %d: %s", at, q.StatusCode, plainText(string(b)))
		}
	}

	// Through the API.
	body := func(v any) []byte { b, _ := json.Marshal(v); return b }
	api := func(method, path string, v any) answer {
		t.Helper()
		return f.call(token, method, "/api/v3"+path, body(v))
	}
	type m = map[string]any
	rest := []struct {
		method, path string
		body         any
		code         int // afterwards
	}{
		{"POST", "/user/repos", m{"name": "boat"}, 201},
		{"POST", "/repos/ada/lake/forks", m{}, 202},
		{"POST", "/repos/ada/lake/issues", m{"title": "Leak"}, 201},
		{"POST", f.path("/repos/ada/lake/issues/%d/comments", i.Number), m{"body": "Yes"}, 201},
		{"POST", "/repos/ada/lake/pulls", m{"title": "Hers", "head": "hers", "base": "main"}, 201},
		{"POST", f.path("/repos/ada/lake/pulls/%d/reviews", pr.Issue.Number), m{"event": "COMMENT", "body": "Fine"}, 200},
		{"POST", "/repos/ada/lake/commits/main/comments", m{"body": "Nice"}, 201},
		{"PUT", "/user/starred/ada/lake", nil, 204},
		{"POST", "/gists", m{"files": m{"a.txt": m{"content": "one"}}}, 201},
		{"PATCH", "/gists/" + gist.UID, m{"description": "Changed"}, 200},
		{"POST", "/repos/ada/lake/dispatches", m{"event_type": "tide"}, 204},
		{"POST", "/repos/ada/lake/actions/workflows/x.yml/dispatches", m{"ref": "main"}, 204},
		{"PATCH", "/user/memberships/orgs/harbor", m{"state": "active"}, 200},
	}
	for _, x := range rest {
		f.want(x.method+" "+x.path, api(x.method, x.path, x.body), 403, waits, f.url+"/settings/emails")
	}
	f.want("reading", api("GET", "/repos/ada/lake/issues", nil), 200, "Ice")
	f.want("the list of addresses", api("GET", "/user/emails", nil), 200, `"verified":false`)
	f.want("following", api("PUT", "/user/following/ada", nil), 204)
	graph := func(q string) string {
		t.Helper()
		return f.call(token, "POST", "/api/graphql", body(m{"query": q})).body
	}
	node := strings.Split(strings.SplitAfter(graph(`{repository(owner:"ada",name:"lake"){id}}`), `"id":"`)[1], `"`)[0]
	ask := fmt.Sprintf(`mutation{createIssue(input:{repositoryId:%q,title:"By graph"}){issue{number}}}`, node)
	if b := graph(ask); !strings.Contains(b, waits) || !strings.Contains(b, `"FORBIDDEN"`) || !strings.Contains(b, "/settings/emails") {
		t.Errorf("GraphQL says %s", b)
	}

	// With git, a repository that lets them in takes a push. No workflow
	// starts from it.
	dir := t.TempDir()
	git := func(want bool, args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir, "GIT_AUTHOR_NAME=Nell", "GIT_AUTHOR_EMAIL=nell@example.com", "GIT_COMMITTER_NAME=Nell", "GIT_COMMITTER_EMAIL=nell@example.com")
		b, err := c.CombinedOutput()
		if (err == nil) != want {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
		return string(b)
	}
	with := func(p string) string { return strings.Replace(f.url, "://", "://nell:"+token+"@", 1) + p }
	git(true, "clone", "-q", with("/ada/lake.git"), "lake")
	push := func() {
		git(true, "-C", "lake", "checkout", "-q", "-B", "hers")
		git(true, "-C", "lake", "commit", "-q", "--allow-empty", "-m", "Hers")
		git(true, "-C", "lake", "push", "-q", "origin", "hers")
	}
	push()
	if n := runs(); n != 0 {
		t.Errorf("%d workflows ran for an account without a confirmed address", n)
	}
	git(true, "clone", "-q", with("/gist/"+gist.UID+".git"), "gist")
	git(true, "-C", "gist", "commit", "-q", "--allow-empty", "-m", "More")
	if o := git(false, "-C", "gist", "push", "origin", "HEAD"); !strings.Contains(o, waits) {
		t.Errorf("git over HTTPS says %s", o)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	go f.x.SSH.Serve(l)
	t.Cleanup(f.x.SSH.Close)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	signer, err := ssh.NewSignerFromKey(key)
	must(err)
	nell.send("/settings/keys", "do", "add", "title", "Boat", "use", "auth", "key", string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	overSSH := func(cmd string) string {
		t.Helper()
		c, err := ssh.Dial("tcp", l.Addr().String(), &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
		must(err)
		defer c.Close()
		x, err := c.NewSession()
		must(err)
		var o, e bytes.Buffer
		x.Stdout, x.Stderr, x.Stdin = &o, &e, strings.NewReader("0000")
		x.Run(cmd)
		return o.String() + e.String()
	}
	if o := overSSH("git-receive-pack 'gist/" + gist.UID + ".git'"); !strings.Contains(o, "ERROR: "+waits) {
		t.Errorf("git over SSH says %q", o)
	}
	for _, cmd := range []string{"git-receive-pack 'ada/lake.git'", "git-upload-pack 'gist/" + gist.UID + ".git'"} {
		if o := overSSH(cmd); !strings.Contains(o, "refs/heads/main") {
			t.Errorf("%s says %q", cmd, o)
		}
	}

	// A link opened elsewhere asks first, so that a program that looks through
	// the mail confirms nothing.
	path := strings.TrimPrefix(link, f.url)
	far := &person{f, browser()}
	far.see(path, "Confirm your email address", "nell@example.com")
	if !s.Held(f.ctx, u) {
		t.Fatal("looking at the page confirmed the address")
	}
	if to := far.send(path); to != "/login" {
		t.Errorf("confirming led to %s", to)
	}
	if strings.Contains(nell.see("/"), "to go further") {
		t.Error("the note is still there")
	}
	for _, x := range rest {
		f.want("afterwards "+x.method+" "+x.path, api(x.method, x.path, x.body), x.code)
	}
	if b := graph(ask); !strings.Contains(b, `"number":`) {
		t.Errorf("GraphQL says %s", b)
	}
	git(true, "-C", "gist", "push", "-q", "origin", "HEAD")
	was := runs()
	push()
	if n := runs(); n <= was {
		t.Errorf("no workflow ran for the push (%d, %d)", was, n)
	}
}

// Links that don't work say why, and an administrator confirms an address
// without one.
func TestConfirmPages(t *testing.T) {
	f, box := withMail(t, verifying, func(c *config.Config) { c.Instance.Private = true })
	s := f.x.S
	nell := &person{f, browser()}
	nell.send("/join", "login", "nell", "email", "nell@example.com", "password", "correct horse battery")
	open := func(p *person, l string) (int, string) {
		t.Helper()
		q, err := p.c.Get(l)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Body.Close()
		b, _ := io.ReadAll(q.Body)
		return q.StatusCode, string(b)
	}
	shows := func(p *person, l string, code int, has ...string) {
		t.Helper()
		n, b := open(p, l)
		if n != code {
			t.Errorf("%s gave %d, not %d", l, n, code)
		}
		for _, x := range has {
			if !strings.Contains(b, x) {
				t.Errorf("%s has no %q: %s", l, x, plainText(b))
			}
		}
	}
	first := box.link(t, "nell@example.com")
	far := &person{f, browser()} // a private instance still shows this page
	shows(far, first, 200, "Confirm your email address")
	if _, err := s.DB.Exec(f.ctx, "UPDATE emails SET sent_at=sent_at-86401 WHERE email='nell@example.com'"); err != nil {
		t.Fatal(err)
	}
	shows(far, first, 410, "This link has run out", "/login?return_to=/settings/emails")
	shows(nell, first, 410, "Send a new one")
	if code, _ := far.try(strings.TrimPrefix(first, f.url)); code != 410 {
		t.Errorf("confirming with it gave %d", code)
	}
	if to := nell.send("/settings/emails", "do", "again", "email", "nell@example.com", "return_to", "/settings/emails"); to != "/settings/emails" {
		t.Errorf("a new link led to %s", to)
	}
	second := box.link(t, "nell@example.com")
	shows(nell, first, 404, "doesn't work any more", "Look at your addresses")
	shows(f.enter("ada"), second, 200, "You are signed in as <b>ada</b>")
	if code, _ := open(nell, second); code != 303 { // signed in as the right one, it is enough to open it
		t.Errorf("the link gave %d", code)
	}
	u, _ := s.UserByLogin(f.ctx, "nell")
	if s.Held(f.ctx, u) {
		t.Error("nell is still held back")
	}
	if code, _ := open(nell, second); code != 303 {
		t.Errorf("opening it again gave %d", code)
	}

	// By hand.
	(&person{f, browser()}).send("/join", "login", "ora", "email", "ora@example.com", "password", "correct horse battery")
	ora, _ := s.UserByLogin(f.ctx, "ora")
	ada := f.enter("ada")
	if b := ada.see("/admin/people?status=unconfirmed", "Email not verified", "ora@example.com"); strings.Contains(b, "nell@example.com") {
		t.Error("nell is in the list")
	}
	if code, _ := nell.try("/admin/people", "do", "confirm", "id", fmt.Sprint(ora.ID)); code != 404 {
		t.Errorf("anybody can confirm addresses: %d", code)
	}
	ada.send("/admin/people", "do", "confirm", "id", fmt.Sprint(ora.ID))
	if s.Held(f.ctx, ora) {
		t.Error("ora is still held back")
	}
	// An account that an administrator makes is confirmed from the start.
	ada.send("/admin/people", "do", "add", "login", "pip", "email", "pip@example.com")
	if pip, _ := s.UserByLogin(f.ctx, "pip"); s.Held(f.ctx, pip) {
		t.Error("pip is held back")
	}

	// Trouble with mail shows up where it can be helped.
	box.mu.Lock()
	box.fail = true
	box.mu.Unlock()
	(&person{f, browser()}).send("/join", "login", "quin", "email", "quin@example.com", "password", "correct horse battery")
	for end := time.Now().Add(15 * time.Second); !s.DB.Has(f.ctx, "SELECT 1 FROM queue WHERE kind='mail' AND tries>0") && time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
	}
	ada.see("/admin", "the mail server is asleep", "People")
}

// Somebody who signs in through a provider that doesn't vouch for the address
// has to confirm it here.
func TestUnconfirmedOutside(t *testing.T) {
	out := newProvider(t)
	f, box := withMail(t, verifying, func(c *config.Config) {
		c.Components.OIDCLogin = true
		c.OIDC = []config.OIDC{{ID: "club", Name: "The club", Issuer: out.URL, ClientID: "forge", ClientSecret: "s", Create: true}}
	})
	for _, sure := range []bool{false, true} {
		out.sub = map[bool]string{false: "vic", true: "wes"}[sure]
		out.unsure = !sure
		login := "out-" + out.sub
		c := browser()
		at := f.url + "/login/with/club"
		for range 8 {
			r, err := c.Get(at)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if r.StatusCode < 300 || r.StatusCode > 399 {
				break
			}
			u, _ := r.Request.URL.Parse(r.Header.Get("Location"))
			at = u.String()
		}
		u, err := f.x.S.UserByLogin(f.ctx, login)
		if err != nil {
			t.Fatalf("%s isn't here: %v, at %s", login, err, at)
		}
		if f.x.S.Held(f.ctx, u) == sure {
			t.Errorf("%s with email_verified %v: held back is %v", login, sure, !sure)
		}
		if !sure {
			box.link(t, out.sub+"@example.net")
		}
	}
}

// In a browser: the note, a mistyped address, and the way out.
func TestConfirmInBrowser(t *testing.T) {
	b := browsertest.Start(t)
	box := &post{}
	x, _, _ := start(t, named, verifying, func(c *config.Config) { c.Mail.Host = "mail.test" })
	x.S.Mailer = box.send
	base := x.S.Cfg.Instance.URL
	p := tab{b.Person(t, base), x}
	p.Open("/join")
	p.Fill("[name=login]", "nell")
	p.Fill("[name=email]", "nel@harbor.example")
	p.Fill("[name=password]", demo.Password)
	p.Go("form button.main")
	p.says("A mail to confirm your address is on its way to nel@harbor.example")
	for _, w := range []int{1180, 390} {
		p.Size(w, 900)
		for _, at := range []string{"/", "/harbor/tidepool", "/settings/emails", "/new"} {
			p.Open(at)
			if n := p.Count(".hold") + p.Count("main .note.warn"); n != 1 {
				t.Errorf("%s has %d notes at %d pixels", at, n, w)
			}
			p.clean(at)
		}
	}
	p.Size(1180, 900)
	p.Open("/harbor/tidepool")
	p.Click(".repo-acts button[name=on]")
	p.says(waits)
	p.Open("/new")
	p.Fill("[name=name]", "boat")
	p.Click("main form button.main")
	p.says(waits)
	if p.At() != "/new" || p.Str("document.querySelector('[name=name]').value") != "boat" {
		t.Errorf("what was typed is gone, at %s", p.At())
	}
	p.Go(".hold button", "Send it again")
	p.says("A new mail is on its way to nel@harbor.example")

	p.Go(".hold a", "Use another address")
	p.Fill("[name=email][type=email]", "nell@harbor.example")
	p.Go("button[value=add]")
	p.says("on its way to nell@harbor.example")
	link := strings.TrimPrefix(box.link(t, "nell@harbor.example"), base)

	q := tab{b.Person(t, base), x} // the mail is read on another device
	q.Open(link)
	if s := q.Text("main"); !strings.Contains(s, "nell@harbor.example") || !strings.Contains(s, "Confirm your email address") {
		t.Fatalf("the link shows %s", s)
	}
	q.clean("the page of the link")
	q.Go("main button.main", "Confirm")
	q.says("Thank you, nell@harbor.example is confirmed")

	p.Open("/settings/emails")
	if s := p.Text("main .rows li"); !strings.Contains(s, "nell@harbor.example") || !strings.Contains(s, "Primary") || strings.Contains(s, "Unverified") {
		t.Errorf("the main address is %s", s)
	}
	p.Go("button[value=remove]")
	if n := p.Count(".hold") + p.Count("main .note.warn") + p.Count(".tag.wait"); n != 0 {
		t.Errorf("%d notes are left", n)
	}
	p.Open("/new")
	p.Fill("[name=name]", "boat")
	p.Go("main form button.main")
	if p.At() != "/nell/boat" {
		t.Errorf("making a repository led to %s", p.At())
	}
	p.clean("the end")
	if u, err := x.S.UserByLogin(context.Background(), "jonas"); err != nil || x.S.Held(context.Background(), u) {
		t.Error("jonas was here before", err)
	}
}

// What people do on other servers waits as well, as it goes out in the name
// of this one.
func TestUnconfirmedElsewhere(t *testing.T) {
	f, _ := withMail(t, verifying, open)
	_, ctx := testkit.User(t, f.x.S, "nell")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	doc := fed.M{"id": "http://far.example/lake"}
	for what, do := range map[string]func() error{
		"open an issue":        func() error { return f.x.Fed.Open(ctx, doc, "Ice", "") },
		"comment":              func() error { return f.x.Fed.Say(ctx, doc, "Yes") },
		"star":                 func() error { return f.x.Fed.Star(ctx, doc, true) },
		"offer a pull request": func() error { return f.x.Fed.Propose(ctx, r, "main", doc, "main", "Hers", "") },
	} {
		if err := do(); core.StatusOf(err) != 403 || !strings.Contains(err.Error(), waits) {
			t.Errorf("%s gave %v", what, err)
		}
	}
	if err := f.x.Fed.Star(ctx, doc, false); err != nil {
		t.Errorf("taking a star back gave %v", err)
	}
}
