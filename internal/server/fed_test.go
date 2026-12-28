package server

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/fed"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func open(c *config.Config) {
	c.Components.Federation = true
	c.Federation.Mode, c.Federation.AllowPrivateHosts = "open", true
}

// quiet waits until no instance has anything left to do.
func quiet(l ...*forge) {
	for range 4 {
		for _, f := range l {
			f.x.S.Quiet(f.ctx)
		}
	}
}

type person struct {
	*forge
	c *http.Client
}

func (f *forge) enter(login string) *person {
	c := browser()
	r, err := c.PostForm(f.url+"/login", url.Values{"login": {login}, "password": {"correct horse battery"}})
	if err != nil || r.StatusCode != 303 {
		f.Fatal("signing in:", err, r)
	}
	r.Body.Close()
	return &person{f, c}
}

func (p *person) see(path string, has ...string) string {
	p.Helper()
	r, err := p.c.Get(p.url + path)
	if err != nil {
		p.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 {
		p.Fatalf("%s gave %d %s", path, r.StatusCode, plainText(string(b)))
	}
	for _, s := range has {
		if !strings.Contains(string(b), s) {
			p.Errorf("%s doesn't have %q: %s", path, s, plainText(string(b)))
		}
	}
	return string(b)
}

func plainText(s string) string {
	if _, r, ok := strings.Cut(s, "<main"); ok {
		s = r
	}
	if len(s) > 1500 {
		s = s[:1500]
	}
	return s
}

func (p *person) send(path string, kv ...string) string {
	p.Helper()
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	r, err := p.c.PostForm(p.url+path, v)
	if err != nil {
		p.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 303 {
		p.Fatalf("%s %v gave %d: %s", path, kv, r.StatusCode, plainText(string(b)))
	}
	return r.Header.Get("Location")
}

func (f *forge) news(kind string) *fed.News {
	f.Helper()
	n, err := db.One[fed.News](f.ctx, f.x.S.DB, "WHERE t.user_id=? ORDER BY t.id DESC", f.u.ID)
	if err != nil || n.Kind != kind {
		f.Fatalf("the news is %+v, not %s", n, kind)
	}
	return n
}

func TestFederation(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			a, b, c := plant(t, open), plant(t, open), plant(t, open)
			quietAll := func() { quiet(a, b, c) }
			r := b.repo("tide", format, "tide.txt", "low\n")
			hostA, hostC := strings.TrimPrefix(a.url, "http://"), strings.TrimPrefix(c.url, "http://")
			me := a.enter("ada")
			page := b.url + "/ada/tide"

			// The page of the repository leads to it, and so does its name.
			body := me.see("/remote/view?uri="+url.QueryEscape(page), "ada/tide", format+" object IDs", "Copy to this server")
			_ = body
			d, err := a.x.Fed.Find(a.ctx, "@ada.tide@"+strings.TrimPrefix(b.url, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			if w := fmt.Sprintf("%s/_fed/repos/%d", b.url, r.ID); d != w {
				t.Fatalf("found %s instead of %s", d, w)
			}
			uri := d
			me.send("/remote/do", "do", "star", "uri", uri)
			me.send("/remote/do", "do", "follow", "uri", uri)
			quietAll()
			if r, _ = b.x.S.RepoByID(b.ctx, r.ID); r.Stars != 1 {
				t.Errorf("%d stars", r.Stars)
			}
			if s, _ := a.x.S.DB.Str(a.ctx, "SELECT state FROM fed_follows WHERE kind='out'"); s != "" {
				t.Errorf("the follow is still %s", s)
			}
			me.see("/remote/view?uri="+url.QueryEscape(uri), "Following", "Starred")
			me.see("/remote", "ada/tide@")
			me.send("/remote/do", "do", "unstar", "uri", uri)
			quietAll()
			if r, _ = b.x.S.RepoByID(b.ctx, r.ID); r.Stars != 0 {
				t.Errorf("%d stars after taking it back", r.Stars)
			}

			// A release reaches the followers.
			if err := b.x.S.SaveRelease(b.ctx, r, &core.Release{Tag: "v1", Target: "main", Name: "First tide", Body: "All of it."}); err != nil {
				t.Fatal(err)
			}
			quietAll()
			if n := a.news("post"); !strings.Contains(n.Title, "First tide") || !strings.Contains(n.Body, "All of it.") {
				t.Errorf("news of the release: %+v", n)
			}

			// An issue from elsewhere, and a talk between three servers.
			me.send("/remote/do", "do", "issue", "uri", uri, "title", "The tide is <late>", "body", "By *two* hours.")
			quietAll()
			i, err := b.x.S.IssueByNumber(b.ctx, r, 1)
			if err != nil {
				t.Fatal(err)
			}
			if u := b.x.S.UserByID(b.ctx, i.AuthorID); u.Login != "ada@"+hostA || i.Title != "The tide is <late>" || i.Body != "By *two* hours." {
				t.Fatalf("the issue is %+v by %s", i, u.Login)
			}
			n := a.news("accepted")
			ticket := n.Context
			you := b.enter("ada")
			you.see("/ada/tide/issues/1", "ada@"+hostA, a.url)
			third := c.enter("ada")
			third.see("/remote/view?uri="+url.QueryEscape(page+"/issues/1"), "The tide is &lt;late&gt;", "<em>two</em>")
			third.send("/remote/do", "do", "say", "uri", ticket, "body", "Here too.")
			quietAll()
			if n = a.news("comment"); n.Actor != "ada@"+hostC || n.Body != "Here too." || n.Title != "The tide is <late>" {
				t.Errorf("news of the comment: %+v", n)
			}
			if _, err := b.x.S.AddComment(b.ctx, r, i, "I'll look at the moon."); err != nil {
				t.Fatal(err)
			}
			quietAll()
			for _, f := range []*forge{a, c} {
				if n := f.news("comment"); n.Body != "I'll look at the moon." {
					t.Errorf("news of the answer: %+v", n)
				}
			}
			at := "/remote/view?uri=" + url.QueryEscape(ticket)
			me.see(at, "Here too.", "look at the moon", "Open")
			me.see("/remote", "The tide is &lt;late&gt;")
			me.send("/remote/do", "do", "say", "uri", ticket, "body", "Thnaks!")
			quietAll()
			l, _ := db.Many[core.Comment](b.ctx, b.x.S.DB, "WHERE t.subject_id=? AND t.kind='issue' ORDER BY t.id", i.ID)
			if len(l) != 3 || l[2].Body != "Thnaks!" {
				t.Fatalf("comments: %d", len(l))
			}
			uid := l[2].RemoteURL[strings.LastIndex(l[2].RemoteURL, "/")+1:]
			me.see(at, uid)
			me.send("/remote/do", "do", "edit", "uri", ticket, "uid", uid, "body", "Thanks!")
			quietAll()
			if l, _ = db.Many[core.Comment](b.ctx, b.x.S.DB, "WHERE t.id=?", l[2].ID); l[0].Body != "Thanks!" {
				t.Errorf("after the edit: %q", l[0].Body)
			}
			me.send("/remote/do", "do", "delete", "uri", ticket, "uid", uid)
			quietAll()
			if b.x.S.DB.Has(b.ctx, "SELECT 1 FROM comments WHERE id=?", l[0].ID) {
				t.Error("the comment is still there")
			}
			if err := b.x.S.SetState(b.ctx, r, i, "closed", "completed"); err != nil {
				t.Fatal(err)
			}
			quietAll()
			a.news("closed")
			me.see(at+"&fresh=1", "Closed")

			// A pull request from a copy.
			to := me.send("/remote/do", "do", "copy", "uri", uri, "name", "tide")
			quietAll()
			mine, err := a.x.S.FindRepo(a.ctx, "ada", "tide")
			if err != nil || to != "/ada/tide" {
				t.Fatal(to, err)
			}
			if string(mine.Format) != format {
				t.Errorf("the copy uses %s", mine.Format)
			}
			me.see("/ada/tide", "copied from", "tide.txt")
			first := testkit.Put(t, a.x.S, a.ctx, mine, "later", "main", "Say when", "when.txt", "12:40\n")
			me.see("/ada/tide/offer?branch=later", "Say when", page)
			me.send("/ada/tide/offer", "branch", "later", "to", uri, "title", "Say when", "body", "See the *almanac*.")
			quietAll()
			p, err := b.x.S.Pull(b.ctx, r, 2)
			if err != nil {
				t.Fatal(err, a.news("rejected"))
			}
			if p.HeadID != first || p.Commits != 1 || p.Files != 1 || p.HeadRef != "later" {
				t.Errorf("the pull request is %+v", p)
			}
			you.see("/ada/tide/pull/2", "Say when", "ada@"+hostA)
			you.see("/ada/tide/pull/2/files", "12:40")
			you.see("/ada/tide/pulls", "Say when")
			a.news("accepted")
			second := testkit.Put(t, a.x.S, a.ctx, mine, "later", "later", "Say where", "where.txt", "pier\n")
			quietAll()
			if p, _ = b.x.S.Pull(b.ctx, r, 2); p.HeadID != second || p.Commits != 2 {
				t.Errorf("after the push it is at %s with %d commits, not %s", p.HeadID, p.Commits, second)
			}
			if _, err := b.x.S.Merge(b.ctx, r, p, core.MergeOptions{Method: "merge"}); err != nil {
				t.Fatal(err)
			}
			quietAll()
			a.news("merged")
			if _, err := b.x.S.Git(r).Blob("main", "where.txt"); err != nil {
				t.Error("the merge didn't bring the file:", err)
			}

			// People follow each other.
			who := fmt.Sprintf("%s/_fed/users/%d", b.url, b.u.ID)
			me.see("/remote/view?uri="+url.QueryEscape(b.url+"/ada"), "Follow")
			me.send("/remote/do", "do", "follow", "uri", who)
			quietAll()
			if !b.x.S.DB.Has(b.ctx, "SELECT 1 FROM follows f JOIN users u ON u.id=f.user_id WHERE f.target_id=? AND u.host=?", b.u.ID, hostA) {
				t.Error("nobody follows")
			}
			me.send("/remote/do", "do", "unfollow", "uri", who)
			quietAll()
			if b.x.S.DB.Has(b.ctx, "SELECT 1 FROM follows WHERE target_id=?", b.u.ID) {
				t.Error("somebody still follows")
			}

			// Anybody can say that somebody is gone, so their server is asked.
			gone := func() (n int) {
				for _, k := range []string{"SELECT author_id FROM issues WHERE repo_id=? AND number=1", "SELECT author_id FROM issues WHERE repo_id=? AND number=2"} {
					if id, _ := b.x.S.DB.Int(b.ctx, k, r.ID); id == core.Gone {
						n++
					}
				}
				return n
			}
			me.send("/remote/do", "do", "follow", "uri", who)
			quietAll()
			act := fmt.Sprintf(`{"type":"Delete","actor":"%[1]s/_fed/users/%[2]d","object":"%[1]s/_fed/users/%[2]d"}`, a.url, a.u.ID)
			if q, err := http.Post(b.url+"/_fed/inbox", "application/activity+json", strings.NewReader(act)); err != nil || q.StatusCode != 202 {
				t.Fatal(q, err)
			}
			quietAll()
			if n := gone(); n != 0 || !b.x.S.DB.Has(b.ctx, "SELECT 1 FROM follows WHERE target_id=?", b.u.ID) {
				t.Errorf("a stranger made ada disappear from %d places", n)
			}
			next, _ := testkit.User(t, a.x.S, "bea")
			next.Admin = true
			if err := a.x.S.SaveUser(a.ctx, next, "admin"); err != nil {
				t.Fatal(err)
			}
			if err := a.x.S.DeleteUser(a.ctx, a.u); err != nil {
				t.Fatal(err)
			}
			quietAll()
			if gone() != 2 || b.x.S.DB.Has(b.ctx, "SELECT 1 FROM users WHERE host=?", hostA) || b.x.S.DB.Has(b.ctx, "SELECT 1 FROM follows WHERE target_id=?", b.u.ID) {
				t.Errorf("the other side didn't notice, %d", gone())
			}
			if q, err := http.Get(fmt.Sprintf("%s/_fed/users/%d", a.url, a.u.ID)); err != nil || q.StatusCode != 410 {
				t.Error("the old address:", q, err)
			}
			you.see("/ada/tide/pull/2", "Say when", "ghost")
		})
	}
}

func TestFederationLimits(t *testing.T) {
	a, b := plant(t, open), plant(t, open)
	r := b.repo("open", "sha1", "a", "a\n")
	hidden, err := b.x.S.CreateRepo(b.ctx, b.u, core.NewRepo{Name: "hidden", Visibility: "private", Init: true})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) int {
		q, _ := http.NewRequest("GET", b.url+path, nil)
		q.Header.Set("Accept", "application/activity+json")
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	for path, want := range map[string]int{
		fmt.Sprintf("/_fed/repos/%d", r.ID): 200, fmt.Sprintf("/_fed/repos/%d", hidden.ID): 404, "/ada/open": 200, "/ada/hidden": 404, "/ada": 200, "/_fed/instance": 200, "/nodeinfo/2.1": 200,
		"/.well-known/webfinger?resource=" + url.QueryEscape("acct:ada@"+strings.TrimPrefix(b.url, "http://")): 200, "/.well-known/webfinger?resource=acct:ada.hidden@" + strings.TrimPrefix(b.url, "http://"): 404,
	} {
		if n := get(path); n != want {
			t.Errorf("%s gave %d, not %d", path, n, want)
		}
	}
	// Nothing goes in without a good signature.
	post := func(body string, head ...string) int {
		q, _ := http.NewRequest("POST", b.url+"/_fed/inbox", bytes.NewBufferString(body))
		for i := 0; i < len(head); i += 2 {
			q.Header.Set(head[i], head[i+1])
		}
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	like := fmt.Sprintf(`{"type":"Like","actor":"%s/_fed/users/%d","object":"%s/_fed/repos/%d"}`, a.url, a.u.ID, b.url, r.ID)
	if n := post(like); n != 401 {
		t.Errorf("an unsigned activity gave %d", n)
	}
	if n := post(like, "Signature", fmt.Sprintf(`keyId="%s/_fed/users/%d#key",headers="(request-target) host date digest",signature="AAAA"`, a.url, a.u.ID), "Date", "Sat, 26 Dec 2026 00:00:00 GMT", "Digest", "SHA-256=AAAA"); n != 401 {
		t.Errorf("a wrong signature gave %d", n)
	}
	// A server can't speak for the people of another.
	c := plant(t, open)
	err = c.x.Fed.Send(c.ctx, fmt.Sprintf("%s/_fed/users/%d", a.url, a.u.ID), fed.M{"type": "Like", "object": fmt.Sprintf("%s/_fed/repos/%d", b.url, r.ID)}, b.url+"/_fed/inbox")
	if err != nil {
		t.Fatal(err)
	}
	quiet(a, b, c)
	if r, _ = b.x.S.RepoByID(b.ctx, r.ID); r.Stars != 0 {
		t.Error("the star of a liar counted")
	}
	// Blocked people and servers.
	uri := fmt.Sprintf("%s/_fed/repos/%d", b.url, r.ID)
	me := a.enter("ada")
	me.send("/remote/do", "do", "issue", "uri", uri, "title", "One", "body", "")
	quiet(a, b)
	u, err := b.x.S.UserByLogin(b.ctx, "ada@"+strings.TrimPrefix(a.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.x.S.Block(b.ctx, b.u.ID, u.ID, true); err != nil {
		t.Fatal(err)
	}
	me.send("/remote/do", "do", "issue", "uri", uri, "title", "Two", "body", "")
	quiet(a, b)
	if a.news("rejected"); b.x.S.DB.Has(b.ctx, "SELECT 1 FROM issues WHERE title='Two'") {
		t.Error("a blocked person opened an issue")
	}
	b.x.S.Block(b.ctx, b.u.ID, u.ID, false)
	b.x.S.DB.Exec(b.ctx, "UPDATE users SET admin=1 WHERE id=?", b.u.ID)
	boss := b.enter("ada")
	boss.send("/admin/servers", "host", strings.TrimPrefix(a.url, "http://"), "block", "1")
	boss.see("/admin/servers", "Blocked")
	me.send("/remote/do", "do", "issue", "uri", uri, "title", "Three", "body", "")
	quiet(a, b)
	if b.x.S.DB.Has(b.ctx, "SELECT 1 FROM issues WHERE title='Three'") {
		t.Error("a blocked server opened an issue")
	}
	// Different formats can't be mixed.
	d := plant(t, open)
	other := d.repo("other", "sha256", "a", "a\n")
	testkit.Put(t, d.x.S, d.ctx, other, "x", "main", "X", "b", "b\n")
	o, err := d.x.Fed.Get(d.ctx, uri, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.x.Fed.Propose(d.ctx, other, "x", o, "", "X", ""); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("a sha256 branch for a sha1 repository gave %v", err)
	}
	// By default an instance talks to nobody that isn't listed.
	e := plant(t, func(c *config.Config) { open(c); c.Federation.Mode = "allow" })
	if _, err := e.x.Fed.Get(e.ctx, uri, false); err == nil {
		t.Error("a server that isn't on the list was asked")
	}
}

func TestMirror(t *testing.T) {
	a, b := plant(t, nil), plant(t, nil)
	src := a.repo("src", "sha256", "a", "a\n")
	dst := b.repo("dst", "sha256")
	if err := b.x.S.SetMirror(b.ctx, dst, &core.Mirror{URL: a.url + "/ada/src.git"}, "", ""); err != nil {
		t.Fatal(err)
	}
	quiet(a, b)
	want, _ := a.x.S.Git(src).Branch("main")
	if got, err := b.x.S.Git(dst).Branch("main"); err != nil || got != want {
		r, _ := b.x.S.RepoByID(b.ctx, dst.ID)
		t.Fatalf("the mirror is at %q (%v), not %s: %+v", got, err, want, r.Mirror.V)
	}
	// A private one needs a token, and nothing else can read it.
	secret, err := a.x.S.CreateRepo(a.ctx, a.u, core.NewRepo{Name: "secret", Visibility: "private", Init: true})
	if err != nil {
		t.Fatal(err)
	}
	to := b.repo("copy", string(secret.Format))
	if _, err := b.x.S.Reach(b.ctx, a.url+"/ada/secret", "", "", false); err == nil {
		t.Error("a private repository was read without a token")
	}
	if err := b.x.S.SetMirror(b.ctx, to, &core.Mirror{URL: a.url + "/ada/secret"}, "ada", testkit.Token(t, a.x.S, a.u)); err != nil {
		t.Fatal(err)
	}
	quiet(a, b)
	if _, err := b.x.S.Git(to).Branch("main"); err != nil {
		t.Error("the private mirror is empty:", err)
	}
	// Pushing the other way.
	back := a.repo("back", "sha256")
	out := b.repo("out", "sha256", "b", "b\n")
	if err := b.x.S.SetMirror(b.ctx, out, &core.Mirror{URL: a.url + "/ada/back", Push: true}, "ada", testkit.Token(t, a.x.S, a.u)); err != nil {
		t.Fatal(err)
	}
	quiet(a, b)
	if _, err := a.x.S.Git(back).Branch("main"); err != nil {
		r, _ := b.x.S.RepoByID(b.ctx, out.ID)
		t.Errorf("nothing was pushed: %v %+v", err, r.Mirror.V)
	}
}

// path fills in the address of a page.
func (f *forge) path(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// look2 is a page as somebody who isn't signed in sees it.
func (f *forge) look2(path string) string { return (&person{f, browser()}).see(path) }
