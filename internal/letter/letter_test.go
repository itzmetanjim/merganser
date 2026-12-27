package letter

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// box is an instance that keeps its mails.
func box(t *testing.T, change ...func(*config.Config)) (*core.Service, func() []*core.Mail) {
	t.Helper()
	s := testkit.Service(t, append(change, func(c *config.Config) { c.Mail.Host = "mail.test" })...)
	New(s)
	var l []*core.Mail
	s.Mailer = func(_ context.Context, m *core.Mail) error { l = append(l, m); return nil }
	return s, func() []*core.Mail {
		s.Quiet(context.Background())
		out := l
		l = nil
		return out
	}
}

var (
	reLoads = regexp.MustCompile(`(?i)<(img|link|script|iframe|object|embed|video|audio|source|input)\b[^>]*>|url\(|@import|\bbackground=`)
	reRef   = regexp.MustCompile(`(?:href|src)="([^"]*)"`)
	reOn    = regexp.MustCompile(`(?i)<[^>]*\son\w+=`)
)

// check looks at what must hold for every mail.
func check(t *testing.T, m *core.Mail, has ...string) {
	t.Helper()
	if m.Text == "" || !strings.HasPrefix(m.HTML, "<!DOCTYPE html>") {
		t.Fatalf("%s: text %q, HTML %d bytes", m.Subject, m.Text, len(m.HTML))
	}
	for _, x := range reLoads.FindAllString(m.HTML, -1) {
		if !strings.HasPrefix(x, `<img src="cid:logo@`) {
			t.Errorf("%s loads something: %s", m.Subject, x)
		}
	}
	for _, x := range reRef.FindAllStringSubmatch(m.HTML, -1) {
		if !strings.HasPrefix(x[1], "http://") && !strings.HasPrefix(x[1], "https://") && !strings.HasPrefix(x[1], "cid:") && !strings.HasPrefix(x[1], "mailto:") {
			t.Errorf("%s has the address %q", m.Subject, x[1])
		}
	}
	if reOn.MatchString(m.HTML) || strings.Contains(m.HTML, "ZgotmplZ") || len(m.HTML) > 100<<10 {
		t.Errorf("%s: %d bytes %s", m.Subject, len(m.HTML), m.HTML[:min(len(m.HTML), 3000)])
	}
	l := m.Letter
	for _, s := range append(has, l.URL) {
		if !strings.Contains(m.Text, s) {
			t.Errorf("the text of %q has no %q:\n%s", m.Subject, s, m.Text)
		}
	}
	if n := strings.Count(m.HTML, `href="`+strings.ReplaceAll(l.URL, "&", "&amp;")+`"`); n != 2 {
		t.Errorf("%s: %d times the address, not on the button and below it", m.Subject, n)
	}
}

func TestEveryMail(t *testing.T) {
	s, mails := box(t, func(c *config.Config) { c.Instance.Name = `Ada's <b>forge</b>` })
	bg := context.Background()
	one := func(subject string, has ...string) *core.Mail {
		t.Helper()
		l := mails()
		if len(l) != 1 || l[0].Subject != subject {
			for _, m := range l {
				t.Log(m.To, m.Subject)
			}
			t.Fatalf("%d mails, not one with %q", len(l), subject)
		}
		check(t, l[0], has...)
		return l[0]
	}
	try := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ada, asAda := testkit.User(t, s, "ada") // the first account runs the instance and needs no mail
	if l := mails(); len(l) != 0 {
		t.Fatalf("%d mails", len(l))
	}
	bob, err := s.CreateUser(bg, core.NewUser{Login: "bob", Email: "bob@example.com", Name: `Bob "<script>alert(1)</script>"`, Password: "correct horse battery"})
	try(nil, err)
	m := one("Confirm your email address", "bob@example.com", "/account/verify/")
	if strings.Contains(m.HTML, "<script") || strings.Contains(m.HTML, "<b>forge") || !strings.Contains(m.HTML, "&lt;b&gt;forge") {
		t.Error("a name was taken for HTML")
	}
	try(s.DB.Exec(bg, "UPDATE emails SET verified=1"))
	asBob := core.As(bg, bob)
	try(nil, s.StartReset(asAda, "bob@example.com"))
	one("Choose a new password", "/password/reset/", "within the next hour")
	try(s.InviteUser(asAda, "new@example.com", nil, ""))
	one("You're invited to Ada's <b>forge</b>", "/invite/")
	org, err := s.CreateOrg(asAda, "acme", "", "")
	try(nil, err)
	try(s.InviteUser(asAda, "new@example.com", org, "admin"))
	one("You're invited to Ada's <b>forge</b>", "join the organization acme")
	try(s.SetMember(asAda, org, bob, "admin", false))
	one("You're invited to acme", "ada invited you to be an owner", "/orgs/acme/invitation")
	r, err := s.CreateRepo(asAda, ada, core.NewRepo{Name: "duck", Init: true})
	try(nil, err)
	try(s.SetCollaborator(asAda, r, bob, core.Write))
	one("You're invited to ada/duck", "Access: Write", "/ada/duck/invitations")
	try(nil, s.AddSSHKey(asBob, &core.SSHKey{UserID: bob.ID, Use: "auth", Title: "<i>boat</i>", PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsABgH5C9okWi0dh2l9GKJl"}))
	if m = one("A new SSH key was added to your account", "SHA256:", "/settings/keys"); !strings.Contains(m.HTML, "&lt;i&gt;boat") {
		t.Error("the name of the key")
	}

	// Notifications.
	try(s.DB.Exec(bg, "INSERT INTO collaborators VALUES (?,?,'write') ON CONFLICT DO NOTHING", r.ID, bob.ID))
	i, err := s.CreateIssue(asAda, r, core.NewIssue{Title: "It <leaks>", Body: "Look, @bob"})
	try(nil, err)
	m = one("[ada/duck] It <leaks> (#1)", "ada opened this issue:", "you were mentioned")
	if m.Headers["Message-ID"] == "" || !strings.Contains(m.HTML, "It &lt;leaks&gt;") {
		t.Error(m.Headers)
	}
	try(s.AddComment(asBob, r, i, "Yes. ![chart](/x.png) [bad](javascript:alert(1)) [wiki](/ada/duck/wiki)\n\n```suggestion\nx := 1\n```"))
	if m = one("[ada/duck] It <leaks> (#1)", "bob commented:"); !strings.Contains(m.HTML, `href="http://forge.test/ada/duck/wiki"`) || !strings.Contains(m.HTML, ">[chart]</a>") || !strings.Contains(m.HTML, "Change it to:") || m.Headers["In-Reply-To"] == "" {
		t.Error(m.HTML)
	}
	testkit.Put(t, s, asAda, r, "one", "main", "First", "1.txt", "1\n")
	p, err := s.CreatePull(asAda, r, core.NewPull{NewIssue: core.NewIssue{Title: "One"}, Head: "one", Base: "main"})
	try(nil, err)
	mails()
	try(s.CreateReview(asBob, r, p, core.NewReview{Event: "REQUEST_CHANGES", Body: "Nearly.", Comments: []core.LineComment{{Path: "1.txt", Line: 1, Side: "RIGHT", Body: "Why?"}}}))
	if m = one("[ada/duck] One (#2)", "bob asked for changes:", "Nearly.", "On `1.txt`, line 1", "Why?"); !strings.Contains(m.HTML, ">Changes wanted</span>") {
		t.Error(m.HTML)
	}
	try(s.CreateReview(asBob, r, p, core.NewReview{Event: "APPROVE"}))
	one("[ada/duck] One (#2)", "bob approved these changes.")
	try(s.Merge(asBob, r, p, core.MergeOptions{Method: "merge"}))
	one("[ada/duck] One (#2)", "bob merged this into main.", "you started this")
}

// Without somebody who does something, facts tell the story.
func TestFacts(t *testing.T) {
	s, _ := box(t, func(c *config.Config) { c.Instance.Accent = "#fd4" })
	m := &core.Mail{Subject: "x", Letter: &core.Letter{Title: "Tests failed on main", About: "a/b", AboutURL: "http://forge.test/a/b", Mark: "Failed", Tone: "bad", Facts: [][2]string{{"Branch", "main"}}, Button: "View the run", URL: "http://forge.test/a/b/workflows/runs/1?a=1&b=2"}}
	m.Text = "Failed http://forge.test/a/b/workflows/runs/1?a=1&b=2"
	if err := s.Dress(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	check(t, m)
	if !strings.Contains(m.HTML, "background-color:#ffdd44") || !strings.Contains(m.HTML, "color:#10201c") {
		t.Error("the colour of the instance is missing")
	}
}

func TestSafe(t *testing.T) {
	x := func(s string) string {
		return string(safe(s, "https://a.test", "https://a.test/o/r/issues/1", "#123456"))
	}
	for in, not := range map[string]string{
		`<p onclick="x()">a</p>`: "onclick", `<a href="javascript:x()">a</a>`: "javascript", `<a href=" java&#10;script:x()">a</a>`: "script:", `<script>x</script>`: "x", `<style>x</style>`: "x",
		`<img src="https://track.test/1.gif">`: "<img", `<p style="background:url(https://track.test/1.gif)">a</p>`: "track", `<a href="data:text/html,x">a</a>`: "data:", `<iframe src="https://t.test"></iframe>`: "t.test",
		`<svg><a href="https://t.test">a</a></svg>`: "t.test", `<a class="anchor" href="#x"><span>#</span></a>`: "#</", `<div class="x" id="y">a</div>`: "id=",
	} {
		if out := x(in); strings.Contains(out, not) {
			t.Errorf("%s became %s", in, out)
		}
	}
	for in, want := range map[string]string{
		`<a href="../pull/2">b</a>`: `href="https://a.test/o/r/pull/2"`, `<a href="/x?a=1&amp;b=2">b</a>`: `href="https://a.test/x?a=1&amp;b=2"`, `a &lt;b&gt; c`: "a &lt;b&gt; c",
		`<ul><li><input type="checkbox" checked disabled> a</li></ul>`: "☑", `<pre><code><span class="c-k">if</span> &lt;x</code></pre>`: `">if &lt;x</pre>`, `<ol start="3"><li>a</li></ol>`: `start="3"`,
		`<a href="/big.png"><img src="/big.png" alt="A &quot;chart&quot;"></a>`: `>[A &#34;chart&#34;]</a>`,
	} {
		if out := x(in); !strings.Contains(out, want) {
			t.Errorf("%s became %s", in, out)
		}
	}
	if out := x("<p>" + strings.Repeat("<b>very</b> long ", 40000) + "</p>"); len(out) > 70<<10 || !strings.Contains(out, "There is more") {
		t.Errorf("%d bytes", len(out))
	}
}

func lines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// Programs find the text, the HTML and the logo in the bytes that are sent.
func TestBytes(t *testing.T) {
	svg := filepath.Join(t.TempDir(), "logo.svg")
	os.WriteFile(svg, []byte("<svg/>"), 0o600)
	for _, logo := range []string{"", svg} {
		s, _ := box(t, func(c *config.Config) { c.Instance.Logo = logo })
		in := &core.Mail{To: "ada@example.com", Subject: "Grüße\r\nBcc: x@example.com", Text: "Text", Letter: &core.Letter{Title: "Grüße", Button: "Go", URL: "http://forge.test/x"}}
		if err := s.Dress(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		m, err := mail.ReadMessage(strings.NewReader(string(in.Bytes(mail.Address{Name: "F", Address: "f@forge.test"}, "forge.test"))))
		if err != nil {
			t.Fatal(err)
		}
		if m.Header.Get("Bcc") != "" || m.Header.Get("Auto-Submitted") != "auto-generated" {
			t.Errorf("%v", m.Header)
		}
		got := map[string]string{}
		var walk func(kind string, r io.Reader, enc string)
		walk = func(kind string, r io.Reader, enc string) {
			k, p, err := mime.ParseMediaType(kind)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(k, "multipart/") {
				for mr := multipart.NewReader(r, p["boundary"]); ; {
					x, err := mr.NextRawPart()
					if err == io.EOF {
						return
					} else if err != nil {
						t.Fatal(err)
					}
					walk(x.Header.Get("Content-Type"), x, x.Header.Get("Content-Transfer-Encoding"))
				}
			}
			if r = map[string]func() io.Reader{"quoted-printable": func() io.Reader { return quotedprintable.NewReader(r) }, "base64": func() io.Reader { return base64.NewDecoder(base64.StdEncoding, r) }}[enc](); r != nil {
				b, err := io.ReadAll(r)
				if err != nil {
					t.Fatal(err)
				}
				got[k] = string(b)
			}
		}
		walk(m.Header.Get("Content-Type"), m.Body, "")
		if strings.TrimSpace(got["text/plain"]) != "Text" || lines(got["text/html"]) != lines(in.HTML) || !strings.Contains(in.HTML, "Grüße") {
			t.Errorf("text %q, HTML %d of %d", got["text/plain"], len(got["text/html"]), len(in.HTML))
		}
		if want := map[bool]string{true: string(mark), false: ""}[logo == ""]; got["image/png"] != want || strings.Contains(in.HTML, "cid:") != (logo == "") {
			t.Errorf("the logo has %d bytes", len(got["image/png"]))
		}
	}
}
