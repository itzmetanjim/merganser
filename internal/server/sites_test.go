package server

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/sites"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// look asks for a page of a site under a host name.
func (f *forge) look(c *http.Client, name, path string) (int, string, http.Header) {
	f.Helper()
	q, _ := http.NewRequest("GET", f.url+path, nil)
	q.Host = name
	r, err := c.Do(q)
	if err != nil {
		f.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header
}

func (f *forge) built(r *core.Repo, want string) *sites.Site {
	f.Helper()
	for range 300 {
		s, err := f.x.Sites.Of(f.ctx, r.ID)
		if err == nil && s.Status == want {
			return s
		}
		time.Sleep(50 * time.Millisecond)
	}
	s, err := f.x.Sites.Of(f.ctx, r.ID)
	f.Fatalf("the site of %s isn't %s: %+v %v", r.Name, want, s, err)
	return nil
}

func TestSites(t *testing.T) {
	f := plant(t, func(c *config.Config) { host(c); c.Pages.Domain = "sites.test" })
	at, _ := url.Parse(f.url)
	port := ":" + at.Port()
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r := f.repo("tool", "sha256", "docs/index.md", "---\ntitle: The tool\n---\n# Hello {{ page.title }}\n\n[more](sub/more.md#x) at {{ '/a.css' | relative_url }}\n", "docs/sub/more.md", "More", "docs/a.css", "b{}", "docs/_hidden/x.txt", "no", "docs/404.html", "lost", "docs/sub/README.md", "folder", "secret.txt", "no")
	if err := f.x.Sites.Save(f.ctx, r, &sites.Site{Source: "branch", Branch: "main", Path: "docs", Public: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := f.x.Sites.Of(f.ctx, r.ID)
	if _, err := f.x.Sites.Rebuild(f.ctx, r, s, f.u.ID); err != nil {
		t.Fatal(err)
	}
	f.built(r, "built")
	for _, v := range []struct {
		path string
		code int
		has  string
	}{{"/tool/", 200, `<h1 id="hello-the-tool">Hello The tool</h1>`}, {"/tool/", 200, `href="sub/more.html#x">more</a> at /tool/a.css`}, {"/tool/sub/more", 200, "More"}, {"/tool/a.css", 200, "b{}"}, {"/tool/sub/", 200, "folder"}, {"/tool/_hidden/x.txt", 404, "lost"}, {"/tool/../secret.txt", 404, ""}, {"/tool/nope", 404, "lost"}, {"/other/", 404, "no site"}} {
		if code, b, _ := f.look(plain, "ada.sites.test"+port, v.path); code != v.code || !strings.Contains(b, v.has) {
			t.Errorf("%s gave %d: %s", v.path, code, b)
		}
	}
	for from, to := range map[string]string{"/tool": "/tool/", "/tool/sub": "/tool/sub/"} {
		if code, _, h := f.look(plain, "ada.sites.test"+port, from); code != 301 || h.Get("Location") != to {
			t.Errorf("%s gave %d %s", from, code, h.Get("Location"))
		}
	}
	// A push changes it.
	testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Change", "docs/a.css", "i{}")
	ok := false
	for range 100 {
		if _, b, _ := f.look(plain, "ada.sites.test"+port, "/tool/a.css"); b == "i{}" {
			ok = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ok {
		t.Error("the push didn't change the site")
	}
	// Domains.
	s, _ = f.x.Sites.Of(f.ctx, r.ID)
	for _, d := range []string{"sites.test", "x.sites.test", "127.0.0.1", "no", "a b.org"} {
		if s.Domain = d; f.x.Sites.Save(f.ctx, r, s) == nil {
			t.Errorf("%s could be claimed", d)
		}
	}
	s.Domain = "Tool.Example.org"
	if err := f.x.Sites.Save(f.ctx, r, s); err != nil {
		t.Fatal(err)
	}
	if code, b, _ := f.look(plain, "tool.example.org"+port, "/a.css"); code != 200 || b != "i{}" {
		t.Error("the domain gave", code, b)
	}
	if code, _, h := f.look(plain, "ada.sites.test"+port, "/tool/a.css"); code != 301 || h.Get("Location") != "http://tool.example.org"+port+"/a.css" {
		t.Error("the old address gave", code, h)
	}

	// The site of the account, made by a workflow, and private.
	home := f.repo("ada.github.io", "")
	home.Visibility = "private"
	if err := db.Save(f.ctx, f.x.S.DB, home, "visibility"); err != nil {
		t.Fatal(err)
	}
	testkit.Put(t, f.x.S, f.ctx, home, "main", "", "Begin", "web/index.html", "<p>my own</p>", ".github/workflows/site.yml", `on: push
permissions: {pages: write, contents: read, id-token: write}
jobs:
  d:
    runs-on: ubuntu-latest
    environment: {name: github-pages, url: "${{ steps.x.outputs.page_url }}"}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/configure-pages@v5
      - uses: actions/upload-pages-artifact@v3
        with: {path: web}
      - {id: x, uses: actions/deploy-pages@v4}
`)
	f.run(home, 1, "success")
	if !f.x.S.DB.Has(f.ctx, "SELECT 1 FROM deployment_statuses WHERE environment_url LIKE '%ada.sites.test%' AND state='success'") {
		t.Error("the deployment doesn't say where the site is")
	}
	code, _, h := f.look(plain, "ada.sites.test"+port, "/")
	if code != 302 || !strings.HasPrefix(h.Get("Location"), f.url+"/_sites/enter?") {
		t.Fatal("a private site gave", code, h)
	}
	// Signing in at the instance leads back with a pass.
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: plain.CheckRedirect}
	if r, err := c.PostForm(f.url+"/login", url.Values{"login": {"ada"}, "password": {"correct horse battery"}}); err != nil || r.StatusCode != 303 {
		t.Fatal("signing in", err)
	}
	q, _ := c.Get(h.Get("Location"))
	back, err := url.Parse(q.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(back.Host, "ada.sites.test"+port) {
		t.Fatal("no way back", q.StatusCode, back)
	}
	code, _, h = f.look(plain, "ada.sites.test"+port, back.RequestURI())
	if code != 302 || h.Get("Location") != "/" {
		t.Fatal("the pass gave", code, h)
	}
	k := h.Get("Set-Cookie")
	see := func(cookie string) (int, string) {
		q, _ := http.NewRequest("GET", f.url+"/", nil)
		q.Host = "ada.sites.test" + port
		q.Header.Set("Cookie", strings.Split(cookie, ";")[0])
		r, err := plain.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if code, b := see(k); code != 200 || !strings.Contains(b, "my own") {
		t.Error("with the cookie", code, b)
	}
	if code, _ := see(strings.Replace(k, "=", "=1", 1)); code == 200 {
		t.Error("a made-up cookie was taken")
	}
	// Somebody else gets no pass.
	testkit.User(t, f.x.S, "eve")
	jar, _ = cookiejar.New(nil)
	c = &http.Client{Jar: jar, CheckRedirect: plain.CheckRedirect}
	c.PostForm(f.url+"/login", url.Values{"login": {"eve"}, "password": {"correct horse battery"}})
	_, _, h = f.look(plain, "ada.sites.test"+port, "/")
	if q, _ := c.Get(h.Get("Location")); q.StatusCode != 404 {
		t.Error("eve got", q.StatusCode, q.Header.Get("Location"))
	}
	if q, _ := c.Get(f.url + "/_sites/known?domain=tool.example.org"); q.StatusCode != 200 {
		t.Error("known", q.StatusCode)
	}
	if q, _ := c.Get(f.url + "/_sites/known?domain=evil.example.org"); q.StatusCode != 404 {
		t.Error("unknown", q.StatusCode)
	}
}
