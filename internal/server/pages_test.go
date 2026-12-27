package server

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

var reNext = regexp.MustCompile(`rel="next"[^>]* href="([^"]+)"|href="([^"]+)"[^>]* rel="next"`)

// Every list goes on: from the first page to the last one and back.
func TestLongLists(t *testing.T) {
	f := plant(t, nil)
	s, ctx := f.x.S, f.ctx
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := db.Now()
	r.Settings.V.Discussions = true
	must(s.SaveRepo(ctx, r, "settings"))
	mile := &core.Milestone{RepoID: r.ID, Number: 1, Title: "One", State: "open", CreatorID: f.u.ID, CreatedAt: now, UpdatedAt: now}
	must(db.Insert(ctx, s.DB, mile))
	for i := range 52 {
		x, err := s.CreateIssue(ctx, r, core.NewIssue{Title: fmt.Sprint("Ice ", i), Milestone: mile.Number, Assignees: []string{"ada"}})
		must(err)
		must(db.Insert(ctx, s.DB, &core.Notification{UserID: f.u.ID, RepoID: r.ID, Kind: "Issue", SubjectID: x.ID, Title: x.Title, Reason: "mention", Unread: true, UpdatedAt: now}))
		must(db.Insert(ctx, s.DB, &core.Activity{RepoID: r.ID, ActorID: f.u.ID, Ref: "refs/heads/main", Before: strings.Repeat("0", 40), After: strings.Repeat("0", 40), Kind: "push", CreatedAt: now}))
		s.Audit(ctx, 0, r.ID, "repo.edit", map[string]any{"n": i})
		name := fmt.Sprint("p", i)
		u := &core.User{Login: name, Lower: name, Kind: "user", Status: "active", CreatedAt: now, UpdatedAt: now}
		must(db.Insert(ctx, s.DB, u))
		_, err = s.DB.Exec(ctx, "INSERT INTO follows (user_id,target_id,created_at) VALUES (?,?,?)", u.ID, f.u.ID, now)
		must(err)
		_, err = s.DB.Exec(ctx, "INSERT INTO stars (user_id,repo_id,created_at) VALUES (?,?,?)", u.ID, r.ID, now)
		must(err)
		for _, k := range []string{"dependency", "secret", "code"} {
			must(db.Insert(ctx, s.DB, &core.Alert{Kind: k, RepoID: r.ID, Number: int64(i + 1), Key: name, State: "open", Title: "A finding", Severity: "high", CreatedAt: now, UpdatedAt: now}))
		}
		x2 := *r
		x2.ID, x2.Name, x2.Lower, x2.ForkOf = 0, name, name, r.ID
		must(db.Insert(ctx, s.DB, &x2))
	}
	head, err := s.Git(r).Branch("main")
	must(err)
	flow := &core.Workflow{RepoID: r.ID, Path: ".forge/workflows/x.yml", Name: "X", State: "active", CreatedAt: now, UpdatedAt: now}
	must(db.Insert(ctx, s.DB, flow))
	pack := &core.Package{OwnerID: f.u.ID, Kind: "npm", Name: "base", Lower: "base", Visibility: "public", CreatedAt: now, UpdatedAt: now}
	must(db.Insert(ctx, s.DB, pack))
	deps := ""
	for i := range 110 {
		deps += fmt.Sprintf(`,"node_modules/dep%d":{"version":"1.0.0"}`, i)
		if i < 52 {
			must(db.Insert(ctx, s.DB, &core.Run{RepoID: r.ID, WorkflowID: flow.ID, Number: int64(i + 1), Attempt: 1, Title: "A run", Event: "push", Ref: "refs/heads/main", HeadBranch: "main", HeadID: head, Path: flow.Path, Status: "completed", Conclusion: "success", ActorID: f.u.ID, TriggerID: f.u.ID, CreatedAt: now, UpdatedAt: now}))
			name := fmt.Sprint("pack", i)
			k := &core.Package{OwnerID: f.u.ID, Kind: "npm", Name: name, Lower: name, Visibility: "public", CreatedAt: now, UpdatedAt: now}
			must(db.Insert(ctx, s.DB, k))
			must(db.Insert(ctx, s.DB, &core.PackageVersion{PackageID: k.ID, Version: "1.0.0", CreatorID: f.u.ID, CreatedAt: now, UpdatedAt: now}))
			must(db.Insert(ctx, s.DB, &core.PackageVersion{PackageID: pack.ID, Version: fmt.Sprintf("1.0.%d", i), CreatorID: f.u.ID, CreatedAt: now, UpdatedAt: now}))
		}
	}
	testkit.Put(t, s, ctx, r, "main", "", "Lock", "package-lock.json", `{"lockfileVersion":3,"packages":{"":{}`+deps+`}}`)
	s.Quiet(ctx)
	cats, err := s.Categories(ctx, r)
	must(err)
	text := "one\n"
	for i := range 31 {
		_, err := s.CreateDiscussion(ctx, r, core.NewDiscussion{Title: fmt.Sprint("Talk ", i), Category: cats[0].ID})
		must(err)
		if i < 12 {
			_, err = s.CreateSnippet(ctx, "", true, []core.SnippetFile{{Name: "a.txt", Text: &text}}, "")
			must(err)
			must(s.SaveRelease(ctx, r, &core.Release{RepoID: r.ID, Tag: fmt.Sprint("v", i), Target: "main"}))
		}
		_, err = s.CreateBranch(ctx, r, fmt.Sprint("b", i), head)
		must(err)
		_, err = s.Git(r).Run(ctx, "tag", fmt.Sprint("t", i), head)
		must(err)
		testkit.Put(t, s, ctx, r, "main", "", "More", "README.md", fmt.Sprint("# Lake ", i, "\n"))
	}
	p := f.enter("ada")
	for _, at := range []string{"/issues", "/notifications", "/explore", "/ada?tab=repositories", "/ada?tab=followers", "/gist/all", "/admin/people", "/admin/repositories",
		"/search?type=repositories&q=p", "/search?type=issues&q=ice", "/search?type=users&q=p", "/search?type=discussions&q=talk",
		"/ada/lake/issues", "/ada/lake/milestone/1", "/ada/lake/discussions", "/ada/lake/releases", "/ada/lake/tags", "/ada/lake/branches?view=all", "/ada/lake/activity", "/ada/lake/forks", "/ada/lake/stargazers",
		"/ada/lake/security/dependencies", "/ada/lake/security/code-scanning", "/ada/lake/security/secret-scanning", "/ada/lake/settings/log", "/ada/lake/actions", "/ada/lake/network/dependencies", "/ada?tab=packages", "/users/ada/packages/npm/package/base/versions"} {
		n := 0
		for to := at; to != "" && n < 40; n++ {
			q, err := p.c.Get(p.url + to)
			must(err)
			b, _ := io.ReadAll(q.Body)
			q.Body.Close()
			if q.StatusCode != 200 {
				t.Errorf("%s gave %d", to, q.StatusCode)
				break
			}
			m := reNext.FindStringSubmatch(string(b))
			if to = ""; m != nil {
				to = strings.ReplaceAll(m[1]+m[2], "&amp;", "&")
				if strings.HasPrefix(to, "?") {
					path, _, _ := strings.Cut(at, "?")
					to = path + to
				}
			}
		}
		if n < 2 {
			t.Errorf("%s has only one page", at)
		}
	}
}
