package webhook

import (
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestDelivery(t *testing.T) {
	type got struct {
		h http.Header
		b string
	}
	var all []got
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		all = append(all, got{r.Header, string(b)})
		if fail {
			w.WriteHeader(503)
		}
		io.WriteString(w, "thanks")
	}))
	defer srv.Close()
	s := testkit.Service(t)
	w := New(s, api.New(s))
	w.Retry = []time.Duration{0}
	ada, ctx := testkit.User(t, s, "ada")
	r, err := s.CreateRepo(ctx, ada, core.NewRepo{Name: "duck", Visibility: "private", Init: true})
	if err != nil {
		t.Fatal(err)
	}
	h := &core.Hook{RepoID: r.ID, URL: srv.URL + "/hook", ContentType: "json", Secret: s.Seal("hush"), Active: true, Events: core.Strings{V: []string{"push", "issues"}}}
	if err := s.SaveHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := w.Ping(ctx, h); err != nil {
		t.Fatal(err)
	}
	s.Drain(ctx)
	testkit.Put(t, s, ctx, r, r.Branch, "", "Add a file", "a/b.txt", "hello\n")
	s.Drain(ctx)
	if _, err := s.CreateIssue(ctx, r, core.NewIssue{Title: "It leaks"}); err != nil {
		t.Fatal(err)
	}
	s.Drain(ctx)
	if len(all) != 3 {
		t.Fatalf("%d requests, want 3", len(all))
	}
	p := all[1]
	if p.h.Get("X-GitHub-Event") != "push" || p.h.Get("X-Forge-Event") != "push" || p.h.Get("X-Hub-Signature-256") != "sha256="+sign(sha256.New, "hush", p.b) {
		t.Errorf("headers %v", p.h)
	}
	for _, x := range []string{`"added":["a/b.txt"]`, `"ref":"refs/heads/main"`, `"full_name":"ada/duck"`, `"username":"ada"`} {
		if !strings.Contains(p.b, x) {
			t.Errorf("no %s in %s", x, p.b)
		}
	}
	if !strings.Contains(all[2].b, `"action":"opened"`) || all[2].h.Get("X-GitHub-Event") != "issues" {
		t.Errorf("%v", all[2])
	}
	fail = true
	if _, err := s.CreateIssue(ctx, r, core.NewIssue{Title: "Again"}); err != nil {
		t.Fatal(err)
	}
	s.Drain(ctx)
	ds, _ := db.Many[core.Delivery](ctx, s.DB, "WHERE t.hook_id=? ORDER BY t.id", h.ID)
	if len(ds) != 5 || ds[4].Code != 503 || !ds[4].Redelivery || ds[3].GUID != ds[4].GUID || ds[0].Code != 200 || ds[0].Response != "thanks" {
		t.Errorf("deliveries %+v", ds)
	}
}
