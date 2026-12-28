package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/importer"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// ask reads a list or an object from the API of an instance.
func ask(t *testing.T, base, token, path string) any {
	t.Helper()
	q, _ := http.NewRequest("GET", base+"/api/v3"+path, nil)
	q.Header.Set("Authorization", "Bearer "+token)
	r, err := http.DefaultClient.Do(q)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var v any
	json.NewDecoder(r.Body).Decode(&v)
	if r.StatusCode != 200 {
		t.Fatalf("%s gave %d: %v", path, r.StatusCode, v)
	}
	return v
}

// gist picks what has to be the same on both sides.
func gist(v any, hosts ...string) string {
	drop := map[string]bool{"id": true, "node_id": true, "url": true, "author_association": true, "gravatar_id": true, "site_admin": true, "avatar_url": true, "type": true, "user_view_type": true, "last_edited_at": true, "updated_at": true,
		"performed_via_github_app": true, "pull_request_review_id": true, "position": true, "original_position": true, "html_url": true, "score": true, "browser_download_url": true, "permissions": true, "pushed_at": true, "size": true, "forks": true, "forks_count": true,
		"stargazers_count": true, "watchers_count": true, "watchers": true, "network_count": true, "subscribers_count": true, "in_reply_to_id": true, "repo": true, "auto_merge": true, "_links": true, "type_id": true, "default": true, "latest": true, "label": true, "assignees_url": true, "issue_dependencies_summary": true, "sub_issues_summary": true, "issue_field_values": true, "parent_issue_url": true, "requested_teams": true, "issue_type": true, "creator": true, "closed_by": true, "mergeable_state": true, "download_count": true, "verification": true}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			if l, ok := v["login"].(string); ok {
				n, _, _ := strings.Cut(l, "@")
				if n == "mira" || n == "harbor" {
					n = "ada" // who asked for the import, and where it went
				}
				return n
			}
			if v["merged_at"] == nil {
				delete(v, "merge_commit_sha") // a test merge, which every server does itself
			}
			if v["commit"] != nil {
				delete(v, "author") // found by the email of an account
				delete(v, "committer")
			}
			for k, x := range v {
				if drop[k] || strings.HasSuffix(k, "_url") {
					delete(v, k)
					continue
				}
				v[k] = walk(x)
			}
		case []any:
			for i, x := range v {
				v[i] = walk(x)
			}
		case string:
			for _, h := range hosts {
				v = strings.ReplaceAll(v, h, "HOST")
			}
			return reUpload.ReplaceAllString(v, "/files/X/")
		}
		return v
	}
	b, _ := json.MarshalIndent(walk(v), "", " ")
	return string(b)
}

var reUpload = regexp.MustCompile(`(HOST)?/files/\w+/`)

func same(t *testing.T, what, a, b string) {
	t.Helper()
	if a == b {
		return
	}
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range la {
		if i >= len(lb) || la[i] != lb[i] {
			end := min(i+4, len(lb))
			t.Errorf("%s differ at line %d of %d/%d:\nthere %s\nhere  %s", what, i, len(la), len(lb), strings.Join(la[max(0, i-6):min(i+4, len(la))], "\n"), strings.Join(lb[max(0, min(i-6, end)):end], "\n"))
			return
		}
	}
	t.Errorf("%s: here is more, %d lines instead of %d", what, len(lb), len(la))
}

func TestImport(t *testing.T) {
	there, h, d := start(t)
	here := plant(t, nil)
	mira := d.People["mira"]
	token := testkit.Token(t, there.S, mira)
	mine := testkit.Token(t, here.x.S, here.u)
	// Something that points to itself, and something attached.
	r := d.Tidepool
	ctx := core.As(t.Context(), mira)
	up, err := there.S.AddUpload(ctx, r.ID, "gauge.txt", strings.NewReader("12 cm"))
	if err != nil {
		t.Fatal(err)
	}
	i, err := there.S.IssueByNumber(ctx, r, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := there.S.AddComment(ctx, r, i, fmt.Sprintf("See %s/harbor/tidepool/issues/4 and [this](%s/files/%s/gauge.txt).", h.URL, h.URL, up.Token)); err != nil {
		t.Fatal(err)
	}
	there.S.Quiet(ctx)

	bring := func(q importer.Ask) (*importer.Import, *core.Repo) {
		t.Helper()
		i, r, err := here.x.Import.Start(here.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		here.x.S.Quiet(here.ctx)
		if i, err = db.ByID[importer.Import](here.ctx, here.x.S.DB, i.ID); err != nil {
			t.Fatal(err)
		}
		if i.Status != "complete" || i.Secret != "" && !q.Keep {
			t.Fatalf("the import is %s: %s", i.Status, i.Message)
		}
		for _, l := range i.Report.V {
			if l.Bad {
				t.Errorf("trouble with %s: %s", l.What, l.Note)
			}
		}
		if r, err = here.x.S.RepoByID(here.ctx, r.ID); err != nil {
			t.Fatal(err)
		}
		here.x.S.Owner(here.ctx, r)
		return i, r
	}
	im, to := bring(importer.Ask{URL: h.URL + "/harbor/tidepool", Token: token, Options: importer.Options{Keep: true}})
	if to.Full() != "ada/tidepool" || to.Visibility != "public" || to.Desc != r.Desc || !to.Settings.V.NoCI {
		t.Errorf("the repository is %+v", to)
	}
	check := func() {
		t.Helper()
		for _, p := range []string{"/branches?per_page=100", "/tags?per_page=100", "/labels?per_page=100", "/milestones?state=all", "/issues?state=all&sort=created&direction=asc&per_page=100", "/pulls?state=all&sort=created&direction=asc&per_page=100",
			"/issues/comments?per_page=100", "/pulls/comments?per_page=100", "/pulls/9/reviews", "/pulls/11/reviews", "/pulls/8/reviews", "/pulls/8", "/pulls/9", "/pulls/10", "/pulls/11", "/pulls/9/commits", "/pulls/9/files", "/pulls/8/files", "/releases", "/topics", "/issues/2/reactions", "/rulesets", "/actions/variables", "/issues/8/events"} {
			a := gist(ask(t, h.URL, token, "/repos/harbor/tidepool"+p), h.URL, "harbor/tidepool")
			b := gist(ask(t, here.url, mine, "/repos/ada/tidepool"+p), here.url, "ada/tidepool")
			same(t, p, a, b)
		}
	}
	check()
	me := here.enter("ada")
	me.see("/ada/tidepool/issues/2", "oyelaran@"+strings.TrimPrefix(h.URL, "http://"), "/ada/tidepool/issues/4", "/files/")
	me.see("/ada/tidepool/pull/9/files", "Keep the last")
	me.see("/ada/tidepool/pull/8", "Merged")
	me.see("/ada/tidepool/discussions")
	me.see("/ada/tidepool/wiki")
	me.see(fmt.Sprintf("/imports/%d", im.ID), "Everything is here", "Wiki pages", "Discussions")
	me.see("/new/import", h.URL)
	for _, q := range []string{"SELECT COUNT(*) FROM discussions WHERE repo_id=?", "SELECT COUNT(*) FROM comments WHERE repo_id=?", "SELECT COUNT(*) FROM reviews WHERE repo_id=?", "SELECT COUNT(*) FROM threads WHERE repo_id=?", "SELECT COUNT(*) FROM threads WHERE repo_id=? AND resolved_by>0", "SELECT COUNT(*) FROM reactions x JOIN issues i ON i.id=x.subject_id WHERE x.kind='issue' AND i.repo_id=?", "SELECT COUNT(*) FROM lfs_objects WHERE repo_id=?", "SELECT next_number FROM repos WHERE id=?", "SELECT open_issues FROM repos WHERE id=?", "SELECT SUM(e.created_at) FROM issue_events e JOIN issues s ON s.repo_id=e.repo_id AND e.data LIKE '%\"source\":' || s.id || '}%' WHERE e.event='cross-referenced' AND e.repo_id=?"} {
		a, _ := there.S.DB.Int(ctx, q, r.ID)
		b, _ := here.x.S.DB.Int(here.ctx, q, to.ID)
		// A mention gets the time of the text that it is in, which may be a second off.
		if d := a - b; d != 0 && (!strings.Contains(q, "SUM(") || d < -3 || d > 3) {
			t.Errorf("%s gives %d there and %d here", q, a, b)
		}
	}

	// News over there come with a second go, and nothing comes twice.
	if _, err := there.S.CreateIssue(ctx, r, core.NewIssue{Title: "Newest", Body: "Just now"}); err != nil {
		t.Fatal(err)
	}
	if _, err := there.S.AddComment(ctx, r, i, "One more."); err != nil {
		t.Fatal(err)
	}
	if err := there.S.SetState(ctx, r, i, "closed", "completed"); err != nil {
		t.Fatal(err)
	}
	testkit.Put(t, there.S, ctx, r, "later", "main", "Later", "later.txt", "x\n")
	there.S.Quiet(ctx)
	if err := here.x.Import.Again(here.ctx, im, ""); err != nil {
		t.Fatal(err)
	}
	here.x.S.Quiet(here.ctx)
	check()

	// What somebody did elsewhere can be given to an account.
	tess, ctess := testkit.User(t, here.x.S, "tessa")
	_ = ctess
	old, err := here.x.S.UserByLogin(here.ctx, "tess@"+strings.TrimPrefix(h.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	here.x.S.DB.Exec(here.ctx, "UPDATE users SET admin=1 WHERE id=?", here.u.ID)
	boss := here.enter("ada")
	boss.see("/admin/imported", old.Login)
	boss.send("/admin/imported", "from", fmt.Sprint(old.ID), "to", "tessa")
	if p, err := here.x.S.Pull(here.ctx, to, 9); err != nil || p.Issue.AuthorID != tess.ID {
		t.Errorf("the pull request belongs to %d: %v", p.Issue.AuthorID, err)
	}

	// The same with another format on the way.
	_, big := bring(importer.Ask{URL: h.URL + "/harbor/tidepool", Token: token, Name: "again", Options: importer.Options{Format: "sha256", People: map[string]string{"jonas": "ada"}}})
	if big.Format != "sha256" {
		t.Errorf("the format is %s", big.Format)
	}
	p, err := here.x.S.Pull(here.ctx, big, 9)
	if err != nil || len(p.HeadID) != 64 || p.Issue.AuthorID != tess.ID {
		t.Errorf("the pull request is %+v: %v", p, err)
	}
	me.see("/ada/again/pull/9/files", "Keep the last")
	me.see("/ada/again/commit/"+headOf(t, there, r), "main")

}

// A server without an API still gives the code and the wiki.
func TestImportPlainGit(t *testing.T) {
	there, _, d := start(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/harbor/kelp.") {
			http.NotFound(w, r)
			return
		}
		there.ServeHTTP(w, r)
	}))
	defer plain.Close()
	here := plant(t, nil)
	i, r, err := here.x.Import.Start(here.ctx, importer.Ask{URL: plain.URL + "/harbor/kelp.git", Visibility: "internal"})
	if err != nil {
		t.Fatal(err)
	}
	here.x.S.Quiet(here.ctx)
	if i, _ = db.ByID[importer.Import](here.ctx, here.x.S.DB, i.ID); i.Status != "complete" {
		t.Fatalf("%s: %s", i.Status, i.Message)
	}
	if r, _ = here.x.S.RepoByID(here.ctx, r.ID); r.Name != "kelp" || r.Format != "sha256" || r.Visibility != "internal" {
		t.Errorf("the repository is %+v", r)
	}
	a, _ := there.S.Git(d.Kelp).Branch("main")
	if b, err := here.x.S.Git(r).Branch("main"); err != nil || a != b {
		t.Errorf("the branch is at %s, not %s: %v", b, a, err)
	}
	// Nothing at all, and an address of the server itself.
	for _, u := range []string{plain.URL + "/harbor/nothing", here.url + "/ada/kelp", "ftp://example.org/x/y", ""} {
		if _, _, err := here.x.Import.Start(here.ctx, importer.Ask{URL: u, Name: "no"}); err == nil {
			t.Errorf("%q was taken", u)
		}
	}
}

func headOf(t *testing.T, x *Server, r *core.Repo) string {
	t.Helper()
	id, err := x.S.Git(r).Branch("main")
	if err != nil {
		t.Fatal(err)
	}
	return id
}
