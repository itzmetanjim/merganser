package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/browsertest"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/demo"
)

// tab is a page in a real browser, with the shortcuts of these tests.
type tab struct {
	*browsertest.Page
	x *Server
}

// named gives the instance a name, as browsers allow no passkeys at an IP
// address.
func named(c *config.Config) {
	c.Instance.URL = strings.Replace(c.Instance.URL, "127.0.0.1", "localhost", 1)
}

func (p tab) signIn(login, password string) {
	p.T.Helper()
	p.Open("/login")
	p.Fill("[name=login]", login)
	p.Fill("[name=password]", password)
	p.Go("form button.main")
}

// clean reports what went wrong in scripts, and pages that are wider than the
// window.
func (p tab) clean(where string) {
	p.T.Helper()
	for _, e := range p.Errors() {
		p.T.Errorf("%s: %s", where, e)
	}
	if n := p.Num("document.documentElement.scrollWidth - innerWidth"); n > 0 {
		p.T.Errorf("%s: %d pixels too wide", where, n)
	}
}

// says waits for a message that has some words in it.
func (p tab) says(words string) {
	p.T.Helper()
	ok := false
	for end := time.Now().Add(15 * time.Second); !ok && time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		ok = strings.Contains(p.Text(".err.js, .flash"), words)
	}
	if !ok {
		p.T.Fatalf("at %s it says %q, not %q", p.At(), p.Text(".err.js, .flash"), words)
	}
}

// long makes the sign-in of somebody old, so that they have to confirm.
func (p tab) long(login string) {
	p.T.Helper()
	if n, err := p.x.S.DB.Exec(context.Background(), "UPDATE sessions SET sudo_at=1 WHERE user_id=(SELECT id FROM users WHERE login=?)", login); err != nil || n == 0 {
		p.T.Fatal("no session to make old", err)
	}
}

// sshKey makes a public key of a kind.
func sshKey(t *testing.T, kind string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var k ssh.PublicKey
	switch kind {
	case "ed25519":
		k, err = ssh.NewPublicKey(pub)
	case "sk-ed25519": // as a security key gives it
		var b []byte
		for _, s := range []string{"sk-ssh-ed25519@openssh.com", string(pub), "ssh:"} {
			b = append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...)
		}
		k, err = ssh.ParsePublicKey(b)
	case "mldsa":
		var s any
		if s, err = ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519); err == nil {
			var x ssh.Signer
			if x, err = ssh.NewSignerFromKey(s); err == nil {
				k = x.PublicKey()
			}
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// TestSafety clicks through all that has to do with getting in.
func TestSafety(t *testing.T) {
	b := browsertest.Start(t)
	x, _, _ := start(t, named)
	base := x.S.Cfg.Instance.URL
	page := func(t *testing.T) tab { return tab{b.Person(t, base), x} }

	t.Run("passkeys", func(t *testing.T) {
		p := page(t)
		dev := p.Authenticator()
		p.signIn("jonas", demo.Password)
		p.Open("/settings/security")
		p.Go("[data-new-passkey]")
		p.says("The passkey is ready")
		if n := p.Count("#passkeys li button"); n != 1 || p.Held(dev) != 1 {
			t.Fatalf("%d passkeys in the list, %d in the device", n, p.Held(dev))
		}
		p.Click("[data-new-passkey]")
		p.says("has a passkey for your account already")

		p.Click("#passkeys summary")
		p.Fill("#passkeys [name=name]", "Laptop & <b>me</b>")
		p.Go("#passkeys .pop button")
		if s := p.Text("#passkeys li b"); s != "Laptop & <b>me</b>" {
			t.Errorf("it is called %q now", s)
		}
		p.clean("with a passkey")

		p.Do("Network.clearBrowserCookies", nil)
		p.Open("/login?return_to=/settings/security")
		p.Go("[data-passkey]")
		if p.At() != "/settings/security" || !strings.Contains(p.Text("#passkeys"), "last used") {
			t.Fatalf("signing in with it led to %s: %s", p.At(), p.Text("#passkeys"))
		}

		p.Click("#passkeys button", "Remove")
		p.Go("dialog button[value=yes]")
		if s := p.Text("#passkeys ul"); !strings.HasPrefix(s, "None.") {
			t.Errorf("after removing it: %s", s)
		}
		p.Do("Network.clearBrowserCookies", nil)
		p.Open("/login")
		p.Click("[data-passkey]")
		p.Wait("document.querySelector('.flash.js')")
		if p.At() != "/login" {
			t.Errorf("a removed passkey led to %s", p.At())
		}
		p.clean("without a passkey")
	})

	t.Run("second step", func(t *testing.T) {
		p := page(t)
		p.signIn("tess", demo.Password)
		for _, w := range []int{1180, 390} {
			p.Size(w, 900)
			p.Open("/settings/security")
			p.Click("summary", "Enable")
			if p.Count("svg.qr") != 1 || p.Num("Math.min(...[...document.querySelectorAll('svg.qr')].map(x => Math.min(x.getBoundingClientRect().width, x.getBoundingClientRect().height)))") < 150 {
				t.Errorf("there is no picture to scan at %d pixels", w)
			}
			if s := p.Text("form:has([name=secret])"); strings.Contains(s, "data:") || strings.Contains(s, "<") {
				t.Errorf("the page shows code: %.200s", s)
			}
			p.clean("turning it on")
		}
		const f = "form:has([name=secret]) "
		secret := p.Str("document.querySelector('[name=secret]').value")
		if s := strings.ReplaceAll(p.Text("[data-secret]"), " ", ""); s != secret {
			t.Errorf("it shows the secret %q instead of %q", s, secret)
		}
		p.Fill(f+"[name=code]", "000000")
		p.Click(f + "button.main")
		p.says("doesn't match")
		c := core.TOTPCode(secret, time.Now())
		p.Fill(f+"[name=code]", c[:3]+" "+c[3:]) // as phones show it
		p.Go(f + "button.main")
		p.says("Two-factor authentication is on")
		codes := strings.Fields(p.Text("[data-codes]"))
		if len(codes) != 10 || len(codes[0]) != 19 {
			t.Fatalf("recovery codes: %q", codes)
		}
		p.clean("with recovery codes")

		q := page(t)
		for i, code := range []string{strings.ToUpper(codes[3]), codes[3]} {
			q.Do("Network.clearBrowserCookies", nil)
			q.signIn("tess", demo.Password)
			if !strings.HasPrefix(q.At(), "/login/code") {
				t.Fatalf("no second step, but %s", q.At())
			}
			q.Fill("[name=code]", code)
			if i == 0 {
				q.Go("form button")
				if q.At() != "/" {
					t.Errorf("a recovery code led to %s", q.At())
				}
			} else {
				q.Click("form button")
				q.says("wrong or was used already")
			}
		}

		p.Click("summary", "Disable")
		const off = "form:has([value=off]) "
		p.Fill(off+"[name=password]", "nope")
		p.Click(off + "button.danger")
		p.says("isn't your current password")
		p.Fill(off+"[name=password]", demo.Password)
		p.Go(off + "button.danger")
		p.says("Two-factor authentication is off")
		p.clean("off again")
	})

	t.Run("SSH keys", func(t *testing.T) {
		p := page(t)
		p.signIn("jonas", demo.Password)
		p.Open("/settings/keys")
		p.clean("no keys")
		const f = "form:has([name=use]) "
		add := func(name, key, use string) {
			t.Helper()
			p.Fill(f+"[name=title]", name)
			p.Fill(f+"[name=key]", key)
			p.Fill(f+"[name=use]", use)
			p.Click(f + "button.main")
		}
		list := func() int { return p.Count("form[action='/settings/keys'] [value=remove] + button") }
		one := sshKey(t, "ed25519")
		add("Boat", one, "auth")
		p.says("The key was added")
		p.Settle()
		if list() != 1 || !strings.Contains(p.Text("section ul"), "Boat") {
			t.Fatalf("a key that was added isn't in the list: %s", p.Text("section ul"))
		}
		add("Boat again", one, "auth")
		p.says("You have this key already: it is called Boat")
		add("Boat signs", one, "both") // only the other use is missing
		p.says("The key was added")
		p.Settle()
		for _, k := range []string{"sk-ed25519", "mldsa"} {
			add(k, sshKey(t, k), "both")
			p.says("The key was added")
			p.Settle()
		}
		if n := list(); n != 6 {
			t.Errorf("%d rows for three keys with two uses: %s", n, p.Text("section ul"))
		}
		p.Size(390, 800)
		p.clean("keys on a phone")
		p.Size(1180, 900)

		q := page(t)
		q.signIn("tess", demo.Password)
		q.Open("/settings/keys")
		q.Fill(f+"[name=key]", one)
		q.Click(f + "button.main")
		q.says("but not by you")
		if s := q.Text("main"); strings.Contains(s, "jonas") || strings.Contains(s, "Boat") {
			t.Errorf("it says who has the key: %s", s)
		}

		p.Click("section button", "Remove")
		p.Go("dialog button[value=yes]")
		if n := list(); n != 5 {
			t.Errorf("%d rows after removing one", n)
		}
		p.clean("keys")
	})

	t.Run("confirming", func(t *testing.T) {
		p := page(t)
		p.signIn("oyelaran", demo.Password)
		p.Open("/settings/keys")
		p.long("oyelaran")
		const f = "form:has([name=use]) "
		p.Fill(f+"[name=title]", "Shed")
		p.Fill(f+"[name=key]", sshKey(t, "ed25519"))
		p.Click(f + "button.main")
		p.Wait("document.querySelector('dialog.sure [name=password]')")
		p.Key("Escape")
		p.Wait("!document.querySelector('dialog.sure')")
		if s := p.Str("s => document.querySelector(s).value", f+"[name=title]"); s != "Shed" || p.Count("section button") > 0 {
			t.Errorf("after closing the window the form has %q, and there are %d keys", s, p.Count("section button"))
		}
		p.Click(f + "button.main")
		p.Wait("document.querySelector('dialog.sure [name=password]')")
		p.clean("the window")
		p.Fill("dialog [name=password]", "nope")
		p.Key("Enter")
		p.says("isn't your current password")
		p.Fill("dialog [name=password]", demo.Password)
		p.Key("Enter")
		p.says("The key was added")

		p.long("oyelaran")
		p.Open("/settings/tokens/new")
		if !strings.HasPrefix(p.At(), "/login/confirm") {
			t.Fatalf("the page for tokens asks nothing: %s", p.At())
		}
		p.Fill("main [name=password], .gate [name=password]", demo.Password)
		p.Go(".gate button.main")
		if p.At() != "/settings/tokens/new" {
			t.Errorf("confirming led to %s", p.At())
		}
		p.clean("confirming")
	})

	t.Run("scopes", func(t *testing.T) {
		p := page(t)
		p.signIn("mira", demo.Password)
		on := func() string {
			return p.Str("[...document.querySelectorAll('[name=scope]')].filter(x => x.checked || x.disabled).map(x => x.value + (x.disabled ? '*' : '') + (x.checked ? '' : '?')).join(' ')")
		}
		is := func(what, want string) {
			t.Helper()
			if s := on(); s != want {
				t.Errorf("%s: %s\nwant %s", what, s, want)
			}
		}
		const repo = "repo repo:status* repo_deployment* public_repo* repo:invite* security_events*"
		p.Open("/settings/tokens/new")
		is("at first", "")
		p.Click("[value=repo]")
		is("with repo", repo)
		p.Click("[value=repo]")
		is("without it again", "")
		p.Click("[value='write:org']")
		is("with write:org", "write:org read:org*")
		p.Click("[value='admin:org']")
		is("with admin:org", "admin:org write:org* read:org* manage_runners:org*")
		p.Click("[value='admin:org']")
		p.JS("document.querySelector('[value=user]').focus()")
		p.Key(" ")
		is("by keyboard", "user read:user* user:email* user:follow*")
		// Every scope that includes others takes them along.
		if s := p.Str(`(() => { const all = [...document.querySelectorAll("[name=scope]")], by = Object.fromEntries(all.map(x => [x.value, x])), wrong = [];
			for (const x of all) { all.filter(y => y.checked && !y.disabled).forEach(y => y.click()); x.click(); for (const w of (x.dataset.with || "").split(" ").filter(Boolean)) if (!by[w]?.checked || !by[w].disabled) wrong.push(x.value + " without " + w); if (x.closest("div").querySelector(".kids") && !x.closest(".kids") && !x.dataset.with) wrong.push(x.value + " takes nothing along"); }
			return wrong.join(", "); })()`); s != "" {
			t.Error(s)
		}
		p.clean("scopes")

		p.Open("/settings/tokens/new?scopes=read:org,repo:status,repo,gist&description=From+a+link")
		is("from a link", repo+" read:org gist")
		p.Go(".form button.main")
		tok := regexp.MustCompile(`mgp_\w{36}`).FindString(p.Str("document.body.innerText"))
		q, _ := http.NewRequest("GET", base+"/api/v3/user", nil)
		q.Header.Set("Authorization", "token "+tok)
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if s := r.Header.Get("X-OAuth-Scopes"); s != "gist, read:org, repo" {
			t.Errorf("the token has the scopes %q", s)
		}
		if s := p.Text("ul.rows li"); !strings.Contains(s, "gist") || strings.Contains(s, "repo:status") {
			t.Errorf("the list shows %s", s)
		}
	})

	t.Run("sessions and addresses", func(t *testing.T) {
		if _, err := x.S.CreateUser(context.Background(), core.NewUser{Login: "sana", Email: "sana@example.org", Password: demo.Password}); err != nil {
			t.Fatal(err)
		}
		p, q := page(t), page(t)
		p.signIn("sana", demo.Password)
		q.signIn("sana", demo.Password)
		p.Open("/settings/sessions")
		if n := p.Count("li"); n < 2 {
			t.Fatalf("%d sessions", n)
		}
		p.Go("li button")
		q.Open("/settings/sessions")
		if !strings.HasPrefix(q.At(), "/login") {
			t.Errorf("the other browser is still at %s", q.At())
		}
		p.Open("/settings/emails")
		p.Fill("[type=email]", "sana2@example.org")
		p.Go("button", "Add")
		p.Go("button", "Make primary")
		if s := p.Text("ul.rows li"); !strings.HasPrefix(s, "sana2@example.org Primary") {
			t.Errorf("the main address is %s", s)
		}
		p.Go("ul button", "Remove")
		p.clean("addresses")
	})
}

// TestPress opens a page of each kind and presses everything on it, on a wide
// screen and on a phone. Nothing is sent. It finds scripts that break, code that
// shows as text and pages that are too wide.
func TestPress(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a while")
	}
	b := browsertest.Start(t)
	x, _, _ := start(t, named, open)
	p := tab{b.Person(t, x.S.Cfg.Instance.URL), x}
	p.signIn("mira", demo.Password)
	seen, done := map[string]int{}, map[string]bool{}
	todo := []string{"/", "/harbor/tidepool", "/settings/profile", "/admin", "/explore", "/mira", "/harbor"}
	pages := 0
	for len(todo) > 0 {
		u := todo[0]
		todo = todo[1:]
		k := shape(u)
		if done[u] || seen[k] > 0 {
			continue
		}
		done[u] = true
		seen[k]++
		if !strings.Contains(p.Str(`u => fetch(u, { method: "HEAD" }).then(r => r.headers.get("Content-Type") || "")`, u), "html") {
			continue // a file
		}
		pages++
		p.Size(map[bool]int{true: 390, false: 1180}[pages%2 == 0], 900)
		p.Open(u)
		p.clean(u)
		if s := p.Str(oddText); s != "" {
			t.Errorf("%s shows code: %s", u, s)
		}
		l, _ := p.JS(`[...document.querySelectorAll("a[href]")].filter(a => a.origin === location.origin).map(a => a.pathname + a.search)`).([]any)
		for _, a := range l {
			if s := a.(string); !done[s] && !reSkip.MatchString(s) {
				todo = append(todo, s)
			}
		}
		s, err := p.press()
		if err != nil {
			t.Errorf("%s: %v", u, err)
		}
		if l := p.Errors(); len(l) > 0 {
			t.Errorf("%s: pressing %s\n%s", u, s, strings.Join(slices.Compact(l), "\n"))
		}
	}
	t.Logf("%d pages", pages)
	if pages < 100 {
		t.Errorf("only %d pages", pages)
	}
}

var (
	reSkip = regexp.MustCompile(`^/logout|/archive/|^/avatars/|^/assets/|^/login/with/`)
	reSHA  = regexp.MustCompile(`[0-9a-f]{40,64}`)
	reOwn  = regexp.MustCompile(`^/(settings|admin|orgs|login|explore|search|help|new|notifications|issues|pulls|apps|about)\b`)
)

// shape is what kind of page an address leads to: names of accounts,
// repositories, branches and files don't make a difference.
func shape(u string) string {
	path, q, _ := strings.Cut(reNum.ReplaceAllString(reSHA.ReplaceAllString(u, "SHA"), "N"), "?")
	f := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case f[0] == "orgs" && len(f) > 1:
		f[1] = "NAME"
		f = f[:min(len(f), 5)]
	case reOwn.MatchString(path):
		f = f[:min(len(f), 4)]
	case f[0] != "":
		f[0] = "OWNER"
		if len(f) > 1 {
			f[1] = "REPO"
		}
		most := 4
		if len(f) > 2 && slices.Contains([]string{"tree", "blob", "blame", "commits", "edit", "new", "upload", "find", "delete", "compare", "branches", "tags"}, f[2]) {
			most = 3
		}
		f = f[:min(len(f), most)]
	}
	name, _, _ := strings.Cut(q, "=")
	return strings.Join(f, "/") + "?" + name
}

// oddText finds pieces of code between the words of a page.
const oddText = `(() => {
	const c = document.body.cloneNode(true);
	c.querySelectorAll("pre, code, .code, .prose, textarea, [data-lines], .diff-file, .log, script, style, template").forEach(x => x.remove());
	const m = c.textContent.match(/.{0,60}(data:[a-z]+\/|ZgotmplZ|%!\w?\(|<no value>|<nil>|map\[\w*:|\{\{|\bundefined\b|\[object |&lt;|&amp;|&#\d+;|<svg|<\/(b|a|p|code|span)>).{0,60}/s);
	return m ? m[0].replace(/\s+/g, " ") : "";
})()`

// press presses all that a page has, and answers what the page would send
// itself. It says what broke.
func (p tab) press() (string, error) {
	p.T.Helper()
	v, err := p.Try(`(async () => {
		const real = fetch, broke = [];
		window.fetch = (u, o) => o?.method === "POST" ? Promise.resolve(new Response('{"error":"not now"}', { status: 422, headers: { "Content-Type": "application/json" } })) : real(u, o);
		navigator.sendBeacon = () => true;
		addEventListener("beforeunload", e => e.stopImmediatePropagation(), true);
		addEventListener("error", e => broke.push(now + ": " + e.message));
		addEventListener("unhandledrejection", e => broke.push(now + ": " + e.reason));
		document.addEventListener("click", e => { const a = e.target.closest("a"); if (a) e.preventDefault(); });
		document.addEventListener("submit", e => { const f = e.target; if ((e.submitter?.getAttribute("formmethod") || f.getAttribute("method") || "get") !== "post" || f.closest("[data-plain]")) e.preventDefault(); }, true);
		HTMLFormElement.prototype.submit = () => {};
		history.back = () => {};
		window.navigation?.addEventListener("navigate", e => e.preventDefault());
		let now = "";
		const all = [...document.querySelectorAll("button, summary, [data-spot], [data-gap], [data-copy], [data-sort] th, input[type=checkbox], input[type=radio]")].filter(x => !x.matches("[data-new-passkey], [data-passkey]")).slice(0, 150);
		for (const x of all) {
			if (!x.isConnected || x.disabled) continue;
			x.closest("details:not([open])")?.setAttribute("open", "");
			now = x.outerHTML.slice(0, 160).replace(/\s+/g, " ");
			x.click();
			await new Promise(r => setTimeout(r));
			document.querySelector("dialog button[value=yes]")?.click();
			document.querySelectorAll("dialog").forEach(d => d.close());
		}
		await new Promise(r => setTimeout(r, 60));
		return broke.join("\n");
	})()`)
	s, _ := v.(string)
	return s, err
}
