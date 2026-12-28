package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/browsertest"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// refuse posts a form that mustn't be taken, and wants some words.
func (p *person) refuse(path, words string, kv ...string) {
	p.Helper()
	code, b := p.try(path, kv...)
	if code < 400 || code >= 500 || !strings.Contains(b, words) {
		p.Errorf("%s %v gave %d without %q: %s", path, kv, code, words, plainText(b))
	}
}

// Forms take what fits, say what doesn't, and say when something was saved.
func TestFormsAnswer(t *testing.T) {
	f := plant(t, nil)
	p, s := f.enter("ada"), f.x.S
	f.repo("lake", "sha1", "README.md", "# Lake\n", "a.txt", "a\n", "b.txt", "b\n", "empty", "")
	// The session ended while somebody was writing.
	(&person{f, browser()}).refuse("/ada/lake/issues", "You aren&#39;t signed in any more", "title", "Leak")
	long := strings.Repeat("x", 3000)
	for _, x := range [][]string{{"/settings/profile", "name", "bio", "company", "location"}} {
		for _, k := range x[1:] {
			if k != "" {
				p.refuse(x[0], "too long", k, long)
			}
		}
	}
	p.refuse("/new", "too long", "name", "far", "owner", "ada", "description", long)
	p.refuse("/ada/lake/issues", "too long", "title", long)
	p.refuse("/ada/lake/labels", "too long", "name", long, "color", "ff0000")
	p.refuse("/organizations/new", "too long", "login", "harbor", "name", long)
	p.refuse("/settings/profile", "address", "website", "not a url")
	p.refuse("/settings/profile", "address", "website", "javascript:alert(1)")
	p.send("/settings/profile", "name", "Ada", "website", "ada.example")
	p.see("/settings/profile", "Saved.", "https://ada.example")
	if strings.Contains(p.see("/settings/profile"), "Saved.") {
		t.Error("it is said twice")
	}
	p.refuse("/settings/blocked", "yourself", "login", "ada")

	// Files.
	blob := func(name string) string {
		o, err := s.Git(f.at("ada", "lake")).Blob("main", name)
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	p.refuse("/ada/lake/edit/main/a.txt", "Nothing is different", "path", "a.txt", "text", "a\n", "blob", blob("a.txt"))
	p.refuse("/ada/lake/edit/main/a.txt", "already is a file called b.txt", "path", "b.txt", "text", "a\n", "blob", blob("a.txt"))
	p.send("/ada/lake/edit/main/a.txt", "path", "c.txt", "text", "a\n", "blob", blob("a.txt"))
	if strings.Contains(p.see("/ada/lake/blob/main/empty"), "1 line") {
		t.Error("an empty file has a line")
	}

	// What the form says counts, not what the address says.
	b := "--x\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nFrom the form\r\n--x--\r\n"
	r, err := p.c.Post(p.url+"/ada/lake/issues?title=From+the+address", "multipart/form-data; boundary=x", strings.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	p.see("/ada/lake/issues", "From the form")

	// The wiki keeps what others wrote.
	p.send("/ada/lake/wiki/new", "title", "Home", "text", "One")
	p.refuse("/ada/lake/wiki/new", "already", "title", "Home", "text", "Two")
	p.refuse("/ada/lake/wiki/edit/Home", "text", "title", "Home", "text", "")
	form := p.see("/ada/lake/wiki/edit/Home")
	_, id, _ := strings.Cut(form, `name="blob" value="`)
	id, _, _ = strings.Cut(id, `"`)
	p.send("/ada/lake/wiki/edit/Home", "title", "Home", "text", "Two", "blob", id)
	p.refuse("/ada/lake/wiki/edit/Home", "changed", "title", "Home", "text", "Three", "blob", id)
	p.see("/ada/lake/wiki", "Two")

	// A draft of a release has no tag yet, and can still be opened again.
	p.send("/ada/lake/releases/new", "tag", "v1", "name", "First", "body", "Hello", "do", "draft")
	l := p.see("/ada/lake/releases")
	_, to, ok := strings.Cut(l, `href="/ada/lake/releases/edit/`)
	if to, _, _ = strings.Cut(to, `"`); !ok || !strings.Contains(to, "draft=") {
		t.Fatal("the draft leads to", to)
	}
	p.see("/ada/lake/releases/edit/"+strings.ReplaceAll(to, "&amp;", "&"), "Hello", "First")
	q, _ := http.NewRequest("GET", p.url+"/ada/lake/releases/edit/"+strings.ReplaceAll(to, "&amp;", "&")+"&notes=1&tag=v1&target=main", nil)
	q.Header.Set("X-Requested-With", "fetch")
	if r, err = p.c.Do(q); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !strings.HasPrefix(string(got), "{") || !strings.Contains(string(got), "/ada/lake/commits/v1") {
		t.Errorf("the notes: %d %s", r.StatusCode, got)
	}

	// Snippets.
	at := p.send("/gist", "name", "one.txt", "text", "1", "name", "two.txt", "text", "2")
	p.refuse(at+"/edit", "one.txt", "name", "one.txt", "text", "1", "name", "one.txt", "text", "2")
	p.send(at+"/edit", "name", "two.txt", "text", "2", "old", "two.txt", "old", "one.txt")
	if x := p.see(at, "two.txt"); strings.Contains(x, "one.txt") {
		t.Error("a file that was taken out of the snippet is still there")
	}

	// A label may have a slash in its name, and an empty repository no files.
	p.send("/ada/lake/labels", "name", "area/docs", "color", "ff0000")
	p.see("/ada/lake/labels", `href="/ada/lake/labels/area/docs"`)
	if code, _ := p.get("/ada/lake/labels/area/docs"); code != 200 && code != 303 {
		t.Error("the label with a slash gave", code)
	}
	f.repo("bare", "sha1")
	if code, to := p.get("/ada/bare/tree/main"); code != 303 || to != "/ada/bare" {
		t.Error("the files of an empty repository gave", code, to)
	}

	// What was released is still told once the release is gone, without a link.
	x := &core.Release{RepoID: f.at("ada", "lake").ID, Tag: "v2", Target: "main"}
	if err := s.SaveRelease(f.ctx, f.at("ada", "lake"), x); err != nil {
		t.Fatal(err)
	}
	p.see("/", `href="/ada/lake/releases/tag/v2"`)
	if err := s.DeleteRelease(f.ctx, f.at("ada", "lake"), x); err != nil {
		t.Fatal(err)
	}
	if h := p.see("/", "<b>v2</b>"); strings.Contains(h, "/releases/tag/") {
		t.Error("the feed links a release that is gone")
	}

	// Whoever signs in was seen.
	u, err := s.UserByLogin(f.ctx, "ada")
	if err != nil || db.Now()-u.SeenAt > 60 {
		t.Error("ada was never seen", err, u.SeenAt)
	}
	// A word that no repository has finds the issue that does.
	p.see("/search?q=form", "From the form")
	p.see("/issues", `aria-current="page">Assigned`)
}

// get opens a page and gives the status and where it leads.
func (p *person) get(path string) (int, string) {
	p.Helper()
	r, err := p.c.Get(p.url + path)
	if err != nil {
		p.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode, r.Header.Get("Location")
}

func (f *forge) at(owner, name string) *core.Repo {
	f.Helper()
	r, err := f.x.S.Repo(f.ctx, owner, name, core.Read, "")
	if err != nil {
		f.Fatal(err)
	}
	return r
}

// What was begun is finished, also when the browser goes away.
func TestGoneBrowser(t *testing.T) {
	f := plant(t, nil)
	p := f.enter("ada")
	tok := f.key(f.u)
	for name, q := range map[string]*http.Request{
		"web": ask2(t, p.url+"/new", "application/x-www-form-urlencoded", url.Values{"name": {"web"}, "owner": {"ada"}, "readme": {"1"}}.Encode(), ""),
		"api": ask2(t, p.url+"/api/v3/user/repos", "application/json", `{"name":"api","auto_init":true}`, tok),
		"gql": ask2(t, p.url+"/api/graphql", "application/json", `{"query":"mutation { createRepository(input: {name: \"gql\", visibility: PUBLIC}) { repository { id } } }"}`, tok),
	} {
		ctx, stop := context.WithTimeout(f.ctx, 8*time.Millisecond)
		if r, err := p.c.Do(q.WithContext(ctx)); err == nil {
			r.Body.Close()
		}
		stop()
		var r *core.Repo
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if r, _ = f.x.S.Repo(f.ctx, "ada", name, core.Read, ""); r != nil && (name == "gql" || !f.x.S.Git(r).IsEmpty(f.ctx)) {
				break
			}
		}
		if r == nil {
			t.Log(name, "wasn't begun") // too slow to reach the server at all
		} else if name != "gql" && f.x.S.Git(r).IsEmpty(f.ctx) {
			t.Error(name, "has no first commit")
		}
	}
}

func ask2(t *testing.T, at, kind, body, token string) *http.Request {
	t.Helper()
	q, err := http.NewRequest("POST", at, io.NopCloser(strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	q.Header.Set("Content-Type", kind)
	if token != "" {
		q.Header.Set("Authorization", "Bearer "+token)
	}
	return q
}

// The security page turns things on, or says who can.
func TestTurnOn(t *testing.T) {
	f := plant(t, func(c *config.Config) { c.Dependencies.Database = "https://weak.example" })
	s := f.x.S
	p := f.enter("ada")
	bo, _ := testkit.User(t, s, "bo")
	r, err := s.CreateRepo(f.ctx, f.u, core.NewRepo{Name: "quiet", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.SetCollaborator(f.ctx, r, bo, core.Write)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerRepoInvite(core.As(f.ctx, bo), in.ID, true); err != nil {
		t.Fatal(err)
	}
	p.see("/ada/quiet/security", "Turn on Vulnerable dependencies", "weak.example", "Turn on Private vulnerability reporting")
	b := f.enter("bo")
	if x := b.see("/ada/quiet/security", "can turn it on"); strings.Contains(x, "Turn on") {
		t.Error("bo gets a button that does nothing")
	}
	if code, _ := b.try("/ada/quiet/settings/security", "on", "dependency_alerts"); code != 404 && code != 403 {
		t.Error("bo turned it on:", code)
	}
	p.send("/ada/quiet/settings/security", "secret_scanning", "", "push_protection", "")
	for _, k := range []string{"dependency_alerts", "push_protection", "private_reports"} {
		if to := p.send("/ada/quiet/settings/security", "on", k); to != "/ada/quiet/security" {
			t.Error(k, "leads to", to)
		}
		p.see("/ada/quiet/security", " is on.")
	}
	r = f.at("ada", "quiet")
	if !s.AlertsOn(r, "dependency") || !s.ProtectionOn(r) || !r.Settings.V.PrivateReports {
		t.Error("not all is on", r.Settings.V)
	}
	// What the server doesn't have keeps its setting.
	s.Cfg.Components.Dependencies = false
	p.see("/ada/quiet/security", "Not on this server")
	p.send("/ada/quiet/settings/security", "secret_scanning", "1")
	s.Cfg.Components.Dependencies = true
	if r = f.at("ada", "quiet"); !s.AlertsOn(r, "dependency") || s.ProtectionOn(r) {
		t.Error("saving changed what wasn't shown", r.Settings.V)
	}
	p.see("/ada/quiet/security/dependencies", "Nothing open")
}

// Organizations and projects with names from anywhere.
func TestNamesFromAnywhere(t *testing.T) {
	f, box := withMail(t)
	s, p := f.x.S, f.enter("ada")
	o, err := s.CreateOrg(f.ctx, "harbor", "", "")
	if err != nil {
		t.Fatal(err)
	}
	p.send("/orgs/harbor/new-team", "name", "漢字 Team", "secret", "0")
	p.send("/orgs/harbor/new-team", "name", "Crème Brûlée", "secret", "0")
	p.see("/orgs/harbor/teams/%E6%BC%A2%E5%AD%97-team", "漢字 Team")
	p.see("/orgs/harbor/teams/creme-brulee", "Crème Brûlée")

	// Those invited by mail are listed, and can be uninvited.
	p.refuse("/orgs/harbor/people/invite", "address", "who", "not@an@address", "role", "member")
	p.send("/orgs/harbor/people/invite", "who", "new@example.com", "role", "member")
	p.send("/orgs/harbor/people/invite", "who", "new@example.com", "role", "member")
	l := p.see("/orgs/harbor/people", "new@example.com", "Cancel invitation")
	if n, _ := s.DB.Int(f.ctx, "SELECT COUNT(*) FROM invites WHERE org_id=? AND used_by=0", o.ID); n != 1 {
		t.Error(n, "open invitations")
	}
	_, id, _ := strings.Cut(l, `name="id" value="`)
	id, _, _ = strings.Cut(id, `"`)
	p.send("/orgs/harbor/people/uninvite", "id", id)
	if strings.Contains(p.see("/orgs/harbor/people"), "new@example.com") {
		t.Error("the invitation is still there")
	}
	box.take()

	// Adding to a project.
	x, err := s.CreateProject(f.ctx, f.u, "Plan 漢字")
	if err != nil {
		t.Fatal(err)
	}
	at := f.path("/users/ada/projects/%d", x.Number)
	p.refuse(at+"/add", "owner/name#9", "what", "#9")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	i, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Ice"})
	if err != nil {
		t.Fatal(err)
	}
	p.send(at+"/add", "what", f.path("ada/lake#%d", i.Number))
	p.see(at, "Ice")
	if got := core.CleanFileName("../app ü (1).zip"); got != "app.ü.1.zip" {
		t.Error("the file is called", got)
	}
	if got := core.CleanFileName("漢字.zip"); got != "漢字.zip" {
		t.Error("the file is called", got)
	}
}

// A repository goes to another person when they say yes.
func TestGive(t *testing.T) {
	f, box := withMail(t)
	s, p := f.x.S, f.enter("ada")
	bo, bctx := testkit.User(t, s, "bo")
	cy, _ := testkit.User(t, s, "cy")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	i, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Ice"})
	if err != nil {
		t.Fatal(err)
	}
	// Whoever runs the instance needs nobody's yes, so ada stops doing that.
	if _, err := s.DB.Exec(f.ctx, "UPDATE users SET admin=0"); err != nil {
		t.Fatal(err)
	}
	give := func(to string) { t.Helper(); p.send("/ada/lake/settings/transfer", "owner", to, "confirm", "ada/lake") }
	p.refuse("/ada/lake/settings/transfer", "", "owner", "nobody", "confirm", "ada/lake")
	p.refuse("/ada/lake/settings/transfer", "confirm", "owner", "bo", "confirm", "ada/lak")
	p.refuse("/ada/lake/settings/transfer", "already", "owner", "ada", "confirm", "ada/lake")
	s.Quiet(f.ctx)
	box.take()
	give("bo")
	give("cy") // instead
	s.Quiet(f.ctx)
	if l := box.take(); len(l) != 2 || !strings.Contains(l[1].Subject, "wants to transfer ada/lake to you") || !strings.HasSuffix(l[1].Letter.URL, "/ada/lake/invitations") {
		for _, m := range l {
			t.Log(m.To, m.Subject)
		}
		t.Error("mails:", len(l))
	}
	p.see("/ada/lake/settings", "cy has to accept the transfer")
	p.see("/ada/lake/settings", "<b>cy</b></a> to accept it", "Cancel transfer")
	p.see("/ada/lake/settings/access", "Transfer pending", "Cancel transfer")
	b, c := f.enter("bo"), f.enter("cy")
	if code, _ := b.get("/ada/lake/invitations"); code != 404 {
		t.Error("the first offer still stands:", code)
	}
	// Tools that ask for invitations don't take it for one to collaborate.
	f.want("invitations", f.call(f.key(cy, "repo"), "GET", "/api/v3/user/repository_invitations", nil), 200, "[]")
	c.see("/", "wants to transfer to you", "/ada/lake/invitations")
	c.see("/ada/lake/invitations", "Accept ownership of ada/lake?")
	c.send("/ada/lake/invitations", "do", "no")
	if f.at("ada", "lake").OwnerID != f.u.ID {
		t.Fatal("no means yes")
	}
	f.want("through the API", f.call(f.key(f.u, "repo"), "POST", "/api/v3/repos/ada/lake/transfer", []byte(`{"new_owner":"bo","new_name":"pond"}`)), 202, `"full_name":"ada/lake"`)
	if to := b.send("/ada/lake/invitations", "do", "yes"); to != "/bo/pond" {
		t.Error("it leads to", to)
	}
	b.see("/bo/pond", "bo/pond is yours now")
	b.see(f.path("/bo/pond/issues/%d", i.Number), "Ice")
	if code, to := p.get("/ada/lake"); code < 300 || code > 399 || !strings.HasSuffix(to, "/bo/pond") {
		t.Error("the old address gave", code, to)
	}
	f.u.Admin = false
	if r = f.at("bo", "pond"); r.OwnerID != bo.ID || s.Role(bctx, &core.Viewer{User: f.u}, r) != core.Write {
		t.Error("whoever gave it can't work on it any more")
	}
}

// Who can't take part is told before they write something.
func TestTold(t *testing.T) {
	f := plant(t, nil)
	s := f.x.S
	testkit.User(t, s, "bo")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	i, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Ice"})
	if err != nil {
		t.Fatal(err)
	}
	at := f.path("/ada/lake/issues/%d", i.Number)
	p, b := f.enter("ada"), f.enter("bo")
	b.see(at, `id="reply"`)
	p.send("/ada/lake/settings/limits", "limit", "collaborators_only", "days", "1")
	if x := b.see(at, "have limited who can interact"); strings.Contains(x, `id="reply"`) {
		t.Error("bo can write what is refused then")
	}
	if code, _ := b.get("/ada/lake/issues/new"); code != 403 {
		t.Error("a new issue gave", code)
	}
	p.see(at, `id="reply"`)
}

// TestHands uses what needs scripts: menus in boxes that scroll, fields that
// come and go, and passwords one can look at.
func TestHands(t *testing.T) {
	b := browsertest.Start(t)
	x, _, _ := start(t)
	base := x.S.Cfg.Instance.URL
	page := func(t *testing.T) tab { return tab{b.Person(t, base), x} }
	r, err := x.S.Repo(core.As(context.Background(), must2(x.S.UserByLogin(context.Background(), "mira"))), "harbor", "tidepool", core.Read, "")
	if err != nil {
		t.Fatal(err)
	}

	p := page(t)
	p.Open("/login")
	p.Fill("[name=password]", "secret")
	p.Click("[data-peek]")
	if p.Count("input[name=password][type=text]") != 1 || p.At() != "/login" {
		t.Error("the password isn't shown")
	}
	p.Click("[data-peek]")
	if p.Count("input[name=password][type=password]") != 1 {
		t.Error("the password isn't hidden again")
	}
	p.signIn("mira", demo.Password)

	// The menu of a row in a table that scrolls is all there.
	p.Open("/orgs/harbor/projects/1/views/2")
	p.Click("tbody tr:last-child details.menu > summary")
	p.Wait(`document.querySelector("tbody details[open] .pop").style.position == "fixed"`)
	if s := p.Str(`(() => { const b = document.querySelector("tbody details[open] .pop button"); if (!b) return "no menu"; const r = b.getBoundingClientRect(), at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return b.contains(at) ? "" : "covered by " + at?.outerHTML.slice(0, 80); })()`); s != "" {
		t.Error("the menu of the last row:", s)
	}
	p.clean("the table of a project")

	// Menus go by the arrow keys too, around and back.
	p.Open("/harbor/tidepool")
	p.Click("details.menu > summary", "main")
	for _, x := range [][2]string{{"ArrowDown", "true"}, {"ArrowUp", "true"}, {"Escape", "false"}} {
		p.Key(x[0])
		if s := p.Str(`String(!!document.activeElement.closest("details.menu[open] .pop"))`); s != x[1] {
			t.Errorf("after %s the focus is in the menu: %s", x[0], s)
		}
	}

	// On a phone they stay on the screen, wherever their button is.
	p.Size(390, 800)
	for _, at := range []string{"/harbor/tidepool", "/harbor/tidepool/issues", "/harbor/tidepool/issues/1", "/admin/people"} {
		p.Open(at)
		p.Do("Runtime.evaluate", map[string]any{"expression": `for (const d of document.querySelectorAll("details.menu")) d.open = true`})
		p.Settle()
		if s := p.Str(`[...document.querySelectorAll("details.menu[open] > .pop")].filter(m => { const r = m.getBoundingClientRect(); return r.width && (r.left < 0 || r.right > innerWidth); }).map(m => m.parentElement.innerText.slice(0, 20)).join("; ")`); s != "" {
			t.Errorf("%s: menus leave the screen: %s", at, s)
		}
	}
	p.Size(1180, 900)

	// What takes something away asks first, also when it is a choice in a list.
	p.Open("/orgs/harbor/teams/data/repositories")
	had := p.Str(`document.querySelector("li select[name=permission]").value`)
	p.JS(`(() => { const s = document.querySelector("li select[name=permission]"); s.value = "none"; s.dispatchEvent(new Event("change", { bubbles: true })); })()`)
	p.Wait(`document.querySelector("dialog[open]")?.innerText.includes("Take this repository away from Data?")`)
	p.Click("dialog[open] button", "No")
	p.Wait(`!document.querySelector("dialog[open]") && document.querySelector("li select[name=permission]").value == "` + had + `"`)
	p.clean("the repositories of a team")

	// A quoted comment keeps its Markdown, whether one may edit it or not.
	guest := page(t)
	guest.signIn("oyelaran", demo.Password)
	for who, p := range map[string]tab{"mira": p, "oyelaran": guest} {
		p.Open("/harbor/tidepool/issues/1")
		p.JS(`[...document.querySelectorAll("[data-quote]")].find(x => x.closest("article").innerText.includes("is all it takes")).click()`)
		if s := p.Str(`document.querySelector("#reply textarea").value`); !strings.HasPrefix(s, "> Agreed. `t.Local()` is all it takes.\n\n") {
			t.Errorf("%s quotes %q", who, s)
		}
		p.JS(`document.querySelector("#reply textarea").value = ""`)
	}

	// A card moves without a mouse.
	p.Open("/orgs/harbor/projects/1/views/1")
	if p.Num(`document.querySelectorAll("[data-card] select").length`) == 0 {
		t.Error("cards can't be moved without a mouse")
	}

	// Files of a snippet come and go.
	p.Open("/gist")
	p.Fill("[name=name]", "one.txt")
	p.Fill("[name=text]", "1")
	p.Click("button", "Add file")
	p.Fill(".card:last-of-type [name=name]", "two.txt")
	p.Fill(".card:last-of-type [name=text]", "2")
	p.Go("form.stack button.main, main form button.main")
	at := p.At()
	p.Open(at + "/edit")
	p.Click("[data-list-drop]")
	p.Go("main form button.main")
	if s := p.Text("main"); strings.Contains(s, "one.txt") || !strings.Contains(s, "two.txt") {
		t.Errorf("after taking one out: %s", s)
	}

	// Notes for a release go into the form, which stays as it was.
	p.Open("/" + r.Full() + "/releases/new")
	p.Fill("[name=tag]", "v99.0.0")
	p.Click("[data-notes]")
	p.Wait(`document.querySelector("[data-composer] textarea").value.includes("v99.0.0")`)
	if p.Str(`document.querySelector("[name=tag]").value`) != "v99.0.0" {
		t.Error("the tag is gone")
	}
	p.clean("release notes")

	// Editors fit on a phone.
	p.Size(390, 800)
	for _, at := range []string{"/issues/new", "/releases/new", "/pull/1", "/wiki/new"} {
		p.Open("/" + r.Full() + at)
		p.clean(at + " on a phone")
	}
	p.Open("/")
	p.clean("the start on a phone")
}

func must2[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Servers and scripts fetch somebody's keys at the address that they know from
// elsewhere.
func TestPublicKeys(t *testing.T) {
	f := plant(t, nil)
	p := f.enter("ada")
	key := sshKey(t, "ed25519")
	p.send("/settings/keys", "do", "add", "title", "Boat", "use", "auth", "key", key)
	p.send("/settings/keys", "do", "add", "title", "Pen", "use", "signing", "key", sshKey(t, "ed25519"))
	a := f.call("", "GET", "/ada.keys", nil)
	f.want("the keys", a, 200, strings.Join(strings.Fields(key)[:2], " "))
	if n := strings.Count(a.body, "ssh-ed25519"); n != 1 || !strings.HasPrefix(a.h.Get("Content-Type"), "text/plain") {
		t.Errorf("%d keys as %s", n, a.h.Get("Content-Type"))
	}
	f.want("no keys", f.call("", "GET", "/ada.gpg", nil), 200)
	f.want("nobody", f.call("", "GET", "/nobody.keys", nil), 404)
}

// Commits are found by whoever wrote them, whichever of their addresses is in
// them.
func TestWhoseCommits(t *testing.T) {
	f := plant(t, nil)
	s, ada := f.x.S, f.enter("ada")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	if _, err := s.DB.Exec(f.ctx, "INSERT INTO emails (user_id,email,lower_email,verified,main) VALUES (?,'Ada@Work.example','ada@work.example',1,0)", f.u.ID); err != nil {
		t.Fatal(err)
	}
	testkit.User(t, s, "ada-lee")
	for n, m := range []string{"ada@work.example", s.Noreply(f.u), "ada@users.noreply." + s.Cfg.Hostname(), "ada-lee@example.com", "else@else.example"} {
		if _, err := s.CommitFiles(f.ctx, r, core.FileCommit{Message: "Number " + strconv.Itoa(n), Changes: []git.Change{{Path: "a", Data: []byte(m)}}, Author: &git.Person{Name: "Someone", Email: m, When: time.Unix(1.7e9, 0)}}); err != nil {
			t.Fatal(err)
		}
	}
	only := func(what, body string) {
		t.Helper()
		for n := range 5 {
			if want := n < 3; strings.Contains(body, "Number "+strconv.Itoa(n)) != want {
				t.Errorf("%s has number %d: %v, want %v", what, n, !want, want)
			}
		}
	}
	only("the page", ada.see("/ada/lake/commits/main?author=%40ada"))
	key := f.key(f.u, "repo")
	only("the API", f.call(key, "GET", "/api/v3/repos/ada/lake/commits?author=ada", nil).body)
	only("the search", f.call(key, "GET", "/api/v3/search/commits?q=repo:ada/lake+author:ada", nil).body)
	b, _ := json.Marshal(map[string]any{"query": `query($id:ID!){repository(owner:"ada",name:"lake"){defaultBranchRef{target{... on Commit{history(first:20,author:{id:$id}){nodes{message}}}}}}}`, "variables": map[string]any{"id": node.ID("U", f.u.ID)}})
	only("GraphQL", f.call(key, "POST", "/api/graphql", b).body)
	if x := ada.see("/ada/lake/commits/main?author=else"); !strings.Contains(x, "Number 4") || strings.Contains(x, "Number 3") {
		t.Error("a part of an address isn't enough")
	}

	// Commits from the web are linked to who made them, also when they never
	// confirmed their address.
	cy, cctx := testkit.User(t, s, "cy")
	if _, err := s.DB.Exec(f.ctx, "UPDATE emails SET verified=0 WHERE user_id=?", cy.ID); err != nil {
		t.Fatal(err)
	}
	if m := s.CommitPerson(cctx, cy).Email; m != s.Noreply(cy) {
		t.Errorf("cy commits as %s", m)
	}

	// Names come with an @ as well.
	testkit.User(t, s, "bo")
	ada.send("/ada/lake/settings/access", "login", "@bo", "level", "write")
	ada.send("/settings/blocked", "login", "@ada-lee")
	ada.see("/settings/blocked", "ada-lee")

	// The token for repositories is enough for the inbox.
	f.want("the inbox", f.call(key, "GET", "/api/v3/notifications", nil), 200)
	f.want("the inbox without it", f.call(f.key(f.u, "read:user"), "GET", "/api/v3/notifications", nil), 403)
}

// What an issue form asks ends up in the issue, check boxes included.
func TestIssueForm(t *testing.T) {
	f := plant(t, nil)
	f.repo("lake", "sha1", "README.md", "# Lake\n", ".github/ISSUE_TEMPLATE/bug.yml", `name: Bug
description: It broke
body:
  - type: dropdown
    id: version
    attributes:
      label: Version
      multiple: true
      options: ["1.0", "2.0 漢", "3.0"]
    validations:
      required: true
  - type: dropdown
    id: os
    attributes:
      label: System
      default: 1
      options: [Linux, "Mac & Co"]
  - type: checkboxes
    id: terms
    attributes:
      label: Before you send it
      options:
        - label: I searched **first**
          required: true
        - label: I am nice
  - type: upload
    id: log
    attributes:
      label: The log
`)
	ada := f.enter("ada")
	page := ada.see("/ada/lake/issues/new?template=bug.yml", `value="2.0 漢"`, "<option selected>Mac &amp; Co</option>", `name="form.log"`)
	if strings.Contains(page, "multiple required") {
		t.Error("a list that needs a key held down to pick two")
	}
	at := "/ada/lake/issues"
	ada.refuse(at, "Please tick", "template", "bug.yml", "title", "One", "form.version", "1.0")
	ada.refuse(at, "Please fill in", "template", "bug.yml", "title", "One", "form.terms", "I searched **first**")
	ada.send(at, "template", "bug.yml", "title", "One", "form.version", "1.0", "form.version", "2.0 漢", "form.os", "Linux", "form.terms", "I searched **first**", "form.log", "see here")
	i, err := f.x.S.IssueByNumber(f.ctx, f.at("ada", "lake"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "### Version\n\n1.0, 2.0 漢\n\n### System\n\nLinux\n\n### Before you send it\n\n- [x] I searched **first**\n- [ ] I am nice\n\n### The log\n\nsee here"; i.Body != want {
		t.Errorf("the issue says %q", i.Body)
	}
}
