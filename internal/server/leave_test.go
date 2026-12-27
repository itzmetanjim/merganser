package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// Somebody who has done all sorts of things is deleted, through the API and
// in the browser. No page and no link may break.
func TestDeletedUser(t *testing.T) {
	x, h, _ := start(t, open)
	s, ctx := x.S, t.Context()
	who := func(login string) *core.User {
		t.Helper()
		u, err := s.UserByLogin(ctx, login)
		if err != nil {
			t.Fatal(login, err)
		}
		return u
	}
	mira, tess, jonas := who("mira"), who("tess"), who("jonas")
	call := func(token, method, path string, body any) (int, string) {
		t.Helper()
		b, _ := json.Marshal(body)
		q, _ := http.NewRequest(method, h.URL+path, bytes.NewReader(b))
		if token != "" {
			q.Header.Set("Authorization", "Bearer "+token)
		}
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(out)
	}
	want := func(code int, text, token, method, path string) {
		t.Helper()
		if c, b := call(token, method, path, nil); c != code || !strings.Contains(b, text) {
			t.Errorf("%s %s gave %d %s, not %d %q", method, path, c, b, code, text)
		}
	}
	admin, plain := testkit.Token(t, s, mira, "repo", "site_admin"), testkit.Token(t, s, mira, "repo")
	hers := testkit.Token(t, s, tess, "repo", "site_admin")

	want(401, "", "", "DELETE", "/api/v3/admin/users/tess")
	want(404, "", hers, "DELETE", "/api/v3/admin/users/tess") // the scope alone is not enough
	want(404, "", plain, "DELETE", "/api/v3/admin/users/tess")
	want(404, "", admin, "DELETE", "/api/v3/admin/users/nobody")
	want(404, "", admin, "DELETE", "/api/v3/admin/users/harbor")
	want(403, "your own account", admin, "DELETE", "/api/v3/admin/users/mira")
	if err := s.RenameUser(ctx, tess, "tessa"); err != nil {
		t.Fatal(err)
	}
	want(404, "", admin, "DELETE", "/api/v3/admin/users/tess") // an old name
	var issue struct {
		User struct{ Login string }
	}
	first, err := db.One[core.Issue](ctx, s.DB, "WHERE t.author_id=? ORDER BY t.id", tess.ID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.RepoByID(ctx, first.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	s.Owner(ctx, r)
	want(204, "", admin, "DELETE", "/api/v3/admin/users/tessa")
	want(401, "Bad credentials", hers, "GET", "/api/v3/user")
	want(404, "", admin, "GET", "/api/v3/users/tessa")
	want(200, `"login":"ghost"`, "", "GET", "/api/v3/users/ghost")
	want(404, "", admin, "DELETE", "/api/v3/admin/users/tessa")

	_, b := call(admin, "GET", fmt.Sprintf("/api/v3/repos/%s/issues/%d", r.Full(), first.Number), nil)
	if json.Unmarshal([]byte(b), &issue); issue.User.Login != "ghost" {
		t.Errorf("the issue is by %q: %s", issue.User.Login, b)
	}
	_, b = call(admin, "POST", "/api/graphql", map[string]string{"query": fmt.Sprintf(`{repository(owner:%q,name:%q){issueOrPullRequest(number:%d){... on Issue{title author{login}} ... on PullRequest{title author{login}}}}}`, r.Owner.Login, r.Name, first.Number)})
	if !strings.Contains(b, `"author":null`) || !strings.Contains(b, first.Title[:10]) {
		t.Errorf("GraphQL: %s", b)
	}

	// The same in the browser.
	c := browser()
	signIn(t, c, h.URL, "mira")
	page := func(path string, has ...string) string {
		t.Helper()
		r, err := c.Get(h.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode != 200 {
			t.Errorf("%s gave %d", path, r.StatusCode)
		}
		for _, s := range has {
			if !strings.Contains(string(b), s) {
				t.Errorf("%s doesn't have %q: %s", path, s, plainText(string(b)))
			}
		}
		return string(b)
	}
	send := func(c *http.Client, path string, code int, kv ...string) string {
		t.Helper()
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		r, err := c.PostForm(h.URL+path, v)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode != code {
			t.Errorf("%s %v gave %d, not %d: %s", path, kv, r.StatusCode, code, plainText(string(b)))
		}
		return string(b)
	}
	page("/admin/people", "/admin/people/jonas/delete")
	page("/jonas", "/admin/people/jonas/delete")
	page("/admin/people/jonas/delete", "Type jonas to confirm", "under the name ghost", "Lock out")
	if b := page("/admin/people/mira/delete", "This is your own account"); strings.Contains(b, "to confirm") {
		t.Error("mira can delete herself there")
	}
	id := fmt.Sprint(jonas.ID)
	send(c, "/admin/people", 422, "id", id, "do", "delete")
	send(c, "/admin/people", 422, "id", id, "do", "delete", "confirm", "tess")
	send(c, "/admin/people", 422, "id", fmt.Sprint(mira.ID), "do", "delete", "confirm", "mira")
	if who("jonas").Status != "active" {
		t.Error("jonas is locked out although nothing was confirmed")
	}
	send(c, "/admin/people", 303, "id", id, "do", "delete", "confirm", "jonas")
	if s.DB.Has(ctx, "SELECT 1 FROM users WHERE id=?", jonas.ID) {
		t.Error("jonas is still there")
	}
	page("/admin/log?q=jonas")

	// People delete their own accounts too, with their password.
	c2 := browser()
	signIn(t, c2, h.URL, "oyelaran")
	send(c2, "/settings/delete", 422, "password", demo.Password)
	send(c2, "/settings/delete", 403, "confirm", "oyelaran", "password", "wrong")
	send(c2, "/settings/delete", 303, "confirm", "oyelaran", "password", demo.Password)
	if q, err := c2.Get(h.URL + "/settings/profile"); err != nil || q.StatusCode != 303 {
		t.Error("the browser is still signed in")
	}

	// Mira runs the instance alone and owns an organization alone.
	page("/settings/account", "mira is the only owner of")
	send(c, "/settings/delete", 422, "confirm", "mira", "password", demo.Password)

	s.Quiet(ctx)
	crawl(t, h.URL, "mira")
	crawl(t, h.URL, "")
}
