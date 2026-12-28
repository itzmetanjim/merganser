package core

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "hook" {
		os.Exit(HookClient(os.Args[2], os.Stdin, os.Stderr))
	}
	os.Exit(m.Run())
}

func newService(t *testing.T) *Service {
	t.Helper()
	c := config.Default()
	c.Instance.Data = t.TempDir()
	c.Instance.URL = "http://forge.test"
	c.Database.URL = "sqlite:" + c.Instance.Data + "/forge.db"
	if u := dbtest.URL(t); u != "" {
		c.Database.URL = u
	}
	c.Accounts.LeakedPasswords = ""
	c.Reload()
	a, err := New(c, slog.New(slog.NewTextHandler(testLog{t}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

type testLog struct{ t *testing.T }

func (l testLog) Write(b []byte) (int, error) { l.t.Logf("%s", bytes.TrimSpace(b)); return len(b), nil }

func must1[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatalf("%v", err)
		}
		return v
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fails(t *testing.T, err error, status int, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %d %q", status, text)
	}
	if StatusOf(err) != status || !strings.Contains(err.Error(), text) {
		t.Fatalf("got %d %v, want %d %q", StatusOf(err), err, status, text)
	}
}

func user(t *testing.T, a *Service, login string) (*User, context.Context) {
	t.Helper()
	u := must1(a.CreateUser(context.Background(), NewUser{Login: login, Email: login + "@example.com", Password: "correct horse battery"}))(t)
	return u, As(context.Background(), u)
}

func formats(t *testing.T, f func(t *testing.T, format string)) {
	for _, x := range oid.Formats {
		t.Run(string(x), func(t *testing.T) { f(t, string(x)) })
	}
}

func put(t *testing.T, a *Service, ctx context.Context, r *Repo, branch, from, msg string, files ...string) string {
	t.Helper()
	var ch []git.Change
	for i := 0; i < len(files); i += 2 {
		ch = append(ch, git.Change{Path: files[i], Data: []byte(files[i+1])})
	}
	return must1(a.CommitFiles(ctx, r, FileCommit{Branch: branch, From: from, Message: msg, Changes: ch}))(t)
}

func TestPullRequest(t *testing.T) {
	formats(t, func(t *testing.T, format string) {
		a := newService(t)
		_, admin := user(t, a, "root")
		_ = admin
		alice, ctx := user(t, a, "alice")
		bob, bctx := user(t, a, "bob")
		r := must1(a.CreateRepo(ctx, alice, NewRepo{Name: "demo", Format: format, Init: true}))(t)
		if string(r.Format) != format {
			t.Fatalf("format %s", r.Format)
		}
		put(t, a, ctx, r, "main", "", "Add a file", "a.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n")
		i := must1(a.CreateIssue(ctx, r, NewIssue{Title: "It breaks", Body: "Look at @bob", Labels: []string{"bug"}, Assignees: []string{"alice"}}))(t)

		// Bob forks it and proposes a change.
		f := must1(a.Fork(bctx, r, bob, ForkOptions{}))(t)
		head := put(t, a, bctx, f, "fix", "main", "Fix it\n\nFixes #1", "a.txt", "one\nTWO\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n")
		p := must1(a.CreatePull(bctx, r, NewPull{NewIssue: NewIssue{Title: "Fix it", Body: "Fixes #1"}, Head: "bob:fix", Base: "main", MaintEdit: true}))(t)
		if p.HeadID != head || p.Issue.Number != 2 || p.Commits != 1 || p.Additions != 1 || p.Deletions != 1 || p.Mergeable != "clean" {
			t.Fatalf("%+v", p)
		}
		_, err := a.CreatePull(bctx, r, NewPull{NewIssue: NewIssue{Title: "Again"}, Head: "bob:fix", Base: "main"})
		fails(t, err, 422, "already exists")
		if l := a.ClosingIssues(ctx, r, p.Issue); len(l) != 1 || l[0].ID != i.ID {
			t.Fatalf("closing %v", l)
		}

		// Alice reviews.
		v := must1(a.CreateReview(ctx, r, p, NewReview{Event: "REQUEST_CHANGES", Body: "Not yet", Comments: []LineComment{{Path: "a.txt", Line: 2, Side: "RIGHT", Body: "```suggestion\n2\n```"}}}))(t)
		if v.State != "CHANGES_REQUESTED" {
			t.Fatal(v.State)
		}
		_, err = a.CreateReview(bctx, r, p, NewReview{Event: "APPROVE"})
		fails(t, err, 422, "approve your own")
		cs := must1(a.ReviewComments(ctx, p.IssueID))(t)
		if len(cs) != 1 || cs[0].Hunk == "" {
			t.Fatalf("%+v", cs)
		}
		// A push above the comment moves it.
		put(t, a, bctx, f, "fix", "", "More", "a.txt", "zero\none\nTWO\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n")
		p = must1(a.Pull(ctx, r, 2))(t)
		if p.HeadID == head || p.Commits != 2 {
			t.Fatalf("not updated: %+v", p)
		}
		if vs := must1(a.Versions(ctx, p))(t); len(vs) != 2 || vs[1].Forced {
			t.Fatalf("versions %+v", vs)
		}
		cs = must1(a.ReviewComments(ctx, p.IssueID))(t)
		if cs[0].Line != 3 || cs[0].OrigLine != 2 {
			t.Fatalf("comment at %d", cs[0].Line)
		}
		_, err = a.CommitFiles(ctx, f, FileCommit{Branch: "main", Message: "x", Changes: []git.Change{{Path: "x", Data: []byte("x")}}})
		fails(t, err, 403, "write access")
		// Bob lets maintainers push to his branch, but only to that one.
		must1(a.ApplySuggestions(ctx, r, p, []int64{cs[0].ID}, ""))(t)
		p = must1(a.Pull(ctx, r, 2))(t)
		if b := must1(a.Git(r).Blob(p.HeadID, "a.txt"))(t); !strings.Contains(string(b.Data), "\n2\n") {
			t.Fatalf("suggestion: %q", b.Data)
		}

		// Bob may not merge, and rules hold Alice back until she approves.
		_, err = a.Merge(bctx, r, p, MergeOptions{})
		fails(t, err, 403, "")
		must1(a.SetClassic(ctx, r, "main", &ClassicSettings{}))(t)
		must1(a.CreateReview(ctx, r, p, NewReview{Event: "APPROVE"}))(t)
		q := must1(a.Requirements(ctx, r, p))(t)
		if q.State != "CLEAN" || q.Decision != "" && q.Decision != "APPROVED" {
			t.Fatalf("%+v", q)
		}
		id := must1(a.Merge(ctx, r, p, MergeOptions{Method: "squash"}))(t)
		c := must1(a.Git(r).Commit(id))(t)
		if c.Title() != "Fix it (#2)" || len(c.Parents) != 1 || c.Author.Name != "bob" {
			t.Fatalf("%+v", c)
		}
		if !a.VerifyCommit(ctx, c).Verified {
			t.Fatalf("web commit isn't verified: %+v", a.VerifyCommit(ctx, c))
		}
		p = must1(a.Pull(ctx, r, 2))(t)
		if !p.Merged() || p.Issue.Open() {
			t.Fatal("not merged")
		}
		if i = must1(a.IssueByNumber(ctx, r, 1))(t); i.Open() || i.Reason != "completed" {
			t.Fatalf("issue still %s", i.State)
		}

		// Undo it.
		rv := must1(a.Revert(ctx, r, p, "", "", false))(t)
		must1(a.Merge(ctx, r, rv, MergeOptions{Method: "merge"}))(t)
		if b := must1(a.Git(r).Blob("main", "a.txt"))(t); !strings.HasPrefix(string(b.Data), "one\ntwo\n") {
			t.Fatalf("revert: %q", b.Data)
		}

		// Bob got told about the mention and the review.
		l, n, err := a.Notifications(bctx, NoteFilter{All: true})
		ok(t, err)
		if n < 2 {
			t.Fatalf("%d notifications %+v", n, l)
		}
	})
}

func TestStackAndQueue(t *testing.T) {
	formats(t, func(t *testing.T, format string) {
		a := newService(t)
		alice, ctx := user(t, a, "alice")
		r := must1(a.CreateRepo(ctx, alice, NewRepo{Name: "demo", Format: format, Init: true}))(t)
		put(t, a, ctx, r, "one", "main", "First", "1", "1\n")
		put(t, a, ctx, r, "two", "one", "Second", "2", "2\n")
		put(t, a, ctx, r, "three", "two", "Third", "3", "3\n")
		pull := func(head, base string) *Pull {
			return must1(a.CreatePull(ctx, r, NewPull{NewIssue: NewIssue{Title: head}, Head: head, Base: base}))(t)
		}
		p1, p2, p3 := pull("one", "main"), pull("two", "one"), pull("three", "two")
		_, err := a.CreateStack(ctx, r, []int64{p1.Issue.Number, p3.Issue.Number})
		fails(t, err, 422, "should go into")
		s := must1(a.CreateStack(ctx, r, []int64{p1.Issue.Number, p2.Issue.Number}))(t)
		ok(t, a.AddToStack(ctx, r, s, []int64{p3.Issue.Number}))
		p2 = must1(a.Pull(ctx, r, p2.Issue.Number))(t)
		q := must1(a.Requirements(ctx, r, p2))(t)
		if len(q.Below) != 1 {
			t.Fatalf("below %d", len(q.Below))
		}
		// Merging the second takes the first along, and the third is moved.
		must1(a.Merge(ctx, r, p2, MergeOptions{Method: "squash"}))(t)
		for _, p := range []*Pull{p1, p2} {
			if x := must1(a.Pull(ctx, r, p.Issue.Number))(t); !x.Merged() {
				t.Fatalf("#%d isn't merged", p.Issue.Number)
			}
		}
		x := must1(a.Pull(ctx, r, p3.Issue.Number))(t)
		if x.BaseRef != "main" || x.Commits != 1 || x.Mergeable != "clean" {
			t.Fatalf("third: base %s, %d commits, %s", x.BaseRef, x.Commits, x.Mergeable)
		}
		must1(a.Merge(ctx, r, x, MergeOptions{Method: "rebase"}))(t)

		// A queue with a required check.
		ok(t, a.SaveRuleset(ctx, &Ruleset{RepoID: r.ID, Name: "queue", Target: "branch", Enforcement: "active", Conditions: db.J[Cond]{V: Cond{RefName: &CondNames{Include: []string{"~DEFAULT_BRANCH"}}}}, Rules: db.J[[]Rule]{V: []Rule{{Type: "merge_queue"}, {Type: "required_status_checks", Params: map[string]any{"required_status_checks": []any{map[string]any{"context": "ci"}}}}}}}))
		put(t, a, ctx, r, "four", "main", "Fourth", "4", "4\n")
		p4 := pull("four", "main")
		_, err = a.Merge(ctx, r, p4, MergeOptions{})
		fails(t, err, 405, "ci")
		ok(t, a.AddStatus(ctx, r, &Status{CommitID: p4.HeadID, State: "success", Context: "ci"}))
		must1(a.Merge(ctx, r, p4, MergeOptions{}))(t)
		a.Drain(ctx)
		es := must1(a.Queue(ctx, r.ID, "main"))(t)
		if len(es) != 1 || es[0].State != "AWAITING_CHECKS" {
			t.Fatalf("queue %+v", es)
		}
		ok(t, a.AddStatus(ctx, r, &Status{CommitID: es[0].GroupID, State: "success", Context: "ci"}))
		a.Drain(ctx)
		if x := must1(a.Pull(ctx, r, p4.Issue.Number))(t); !x.Merged() || must1(a.Git(r).Branch("main"))(t) != es[0].GroupID {
			t.Fatal("the queue didn't merge")
		}
	})
}

// The queue does what its rule says: how it merges, how many it tests and
// merges at a time, and who has to leave it.
func TestQueue(t *testing.T) {
	a := newService(t)
	alice, ctx := user(t, a, "alice")
	bob, bctx := user(t, a, "bob")
	r := must1(a.CreateRepo(ctx, alice, NewRepo{Name: "demo", Init: true}))(t)
	in := must1(a.SetCollaborator(ctx, r, bob, Write))(t)
	ok(t, a.AnswerRepoInvite(bctx, in.ID, true))
	rule := func(params map[string]any) {
		t.Helper()
		must1(a.DB.Exec(ctx, "DELETE FROM rulesets"))(t)
		ok(t, a.SaveRuleset(ctx, &Ruleset{RepoID: r.ID, Name: "queue", Target: "branch", Enforcement: "active", Conditions: db.J[Cond]{V: Cond{RefName: &CondNames{Include: []string{"~DEFAULT_BRANCH"}}}},
			Rules: db.J[[]Rule]{V: []Rule{{Type: "merge_queue", Params: params}, {Type: "required_status_checks", Params: map[string]any{"required_status_checks": []any{map[string]any{"context": "ci"}}}}}}}))
	}
	say := func(id, state string) {
		t.Helper()
		ok(t, a.AddStatus(ctx, r, &Status{CommitID: id, State: state, Context: "ci"}))
		a.Drain(ctx)
	}
	made := 0
	queue := func(n int) (l []*Pull) {
		t.Helper()
		for range n {
			made++
			name := fmt.Sprintf("f%d", made)
			put(t, a, bctx, r, name, "main", "Add "+name, name, name+"\n")
			put(t, a, bctx, r, name, name, "More "+name, name+"b", name+"\n")
			p := must1(a.CreatePull(bctx, r, NewPull{NewIssue: NewIssue{Title: name}, Head: name, Base: "main"}))(t)
			say(p.HeadID, "success")
			must1(a.Merge(ctx, r, p, MergeOptions{Method: "merge"}))(t)
			l = append(l, p)
		}
		a.Drain(ctx)
		return l
	}
	entries := func(n int) []*QueueEntry {
		t.Helper()
		l := must1(a.Queue(ctx, r.ID, "main"))(t)
		if len(l) != n {
			t.Fatalf("%d in the queue, want %d", len(l), n)
		}
		return l
	}
	merged := func(p *Pull, want bool) *Pull {
		t.Helper()
		x := must1(a.Pull(ctx, r, p.Issue.Number))(t)
		if x.Merged() != want {
			t.Fatalf("%s merged: %v, want %v", x.Issue.Title, x.Merged(), want)
		}
		return x
	}
	g := a.Git(r)
	main := func() string { return must1(g.Branch("main"))(t) }
	parents := func(id string) []string { return must1(g.Commit(id))(t).Parents }
	left := func(p *Pull, reason string) {
		t.Helper()
		es, err := db.Many[IssueEvent](ctx, a.DB, "WHERE t.issue_id=? AND t.event='removed_from_merge_queue' ORDER BY t.id DESC", p.IssueID)
		ok(t, err)
		if x := merged(p, false); x.QueuedAt != 0 || len(es) == 0 || es[0].Str("reason") != reason {
			t.Fatalf("queued at %d, %d events, want %s", x.QueuedAt, len(es), reason)
		}
	}

	// Two are tested at once, each on top of the one before; the third waits.
	rule(map[string]any{"merge_method": "SQUASH", "max_entries_to_build": 2, "max_entries_to_merge": 5})
	tip := main()
	ps := queue(3)
	es := entries(3)
	if es[0].Method != "squash" || es[1].State != "AWAITING_CHECKS" || es[2].State != "QUEUED" {
		t.Fatalf("%+v %+v %+v", es[0], es[1], es[2])
	}
	if x, y := parents(es[0].GroupID), parents(es[1].GroupID); len(x) != 1 || x[0] != tip || len(y) != 1 || y[0] != es[0].GroupID {
		t.Fatalf("built on %v and %v", x, y)
	}
	// The second passes first and has to wait. Then both go in.
	say(es[1].GroupID, "success")
	merged(ps[1], false)
	say(es[0].GroupID, "success")
	if merged(ps[0], true); main() != es[1].GroupID || merged(ps[1], true).MergeMethod != "squash" {
		t.Fatal("the first two didn't go in together")
	}

	// One that fails goes, and what was built on it is built again.
	ps = append(ps, queue(1)...)
	es = entries(2)
	was := es[1].GroupID
	must1(a.DB.Exec(ctx, "DELETE FROM notifications"))(t)
	say(es[0].GroupID, "failure")
	left(ps[2], "CI_FAILURE")
	for _, u := range []context.Context{ctx, bctx} { // who queued it, and whose it is
		if l, n, err := a.Notifications(u, NoteFilter{}); err != nil || n != 1 || l[0].Title != ps[2].Issue.Title {
			t.Fatalf("%d told, %v", n, err)
		}
	}
	if es = entries(1); es[0].GroupID == was || parents(es[0].GroupID)[0] != main() {
		t.Fatal("the next one still has the failed one in it")
	}
	say(es[0].GroupID, "success")
	merged(ps[3], true)

	// New commits, closing, a draft and another base take one out.
	put(t, a, bctx, r, "other", "main", "Other", "other", "other\n")
	ps = queue(4)
	put(t, a, bctx, r, "f5", "f5", "Even more", "f5c", "f5\n")
	ok(t, a.SetState(bctx, r, merged(ps[1], false).Issue, "closed", ""))
	ok(t, a.SetDraft(bctx, r, merged(ps[2], false), true))
	ok(t, a.SetBase(bctx, r, merged(ps[3], false), "other"))
	a.Drain(ctx)
	entries(0)
	for n, why := range []string{"NEW_COMMITS", "CLOSED", "DRAFT", "BASE_CHANGED"} {
		left(ps[n], why)
	}
	if l := must1(g.Refs(ctx, "", 0, "refs/heads/merge-queue/"))(t); len(l) != 0 {
		t.Fatalf("left behind: %v", l)
	}

	// Only one merges at a time, and a group waits until it is large enough.
	rule(map[string]any{"merge_method": "MERGE", "max_entries_to_build": 5, "max_entries_to_merge": 2, "min_entries_to_merge": 2, "min_entries_to_merge_wait_minutes": 30, "grouping_strategy": "HEADGREEN"})
	ps = queue(1)
	say(entries(1)[0].GroupID, "success")
	merged(ps[0], false)
	ps = append(ps, queue(2)...)
	es = entries(3)
	// The first of the two fails, but only the last one has to pass.
	say(es[0].GroupID, "failure")
	entries(3)
	say(es[1].GroupID, "success")
	merged(ps[0], true)
	merged(ps[1], true)
	merged(ps[2], false)
	if main() != es[1].GroupID {
		t.Fatal("more than two went in")
	}
	es = entries(1)
	say(es[0].GroupID, "success")
	merged(ps[2], false)
	must1(a.DB.Exec(ctx, "UPDATE merge_queue SET created_at=created_at-1801"))(t)
	a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, 0)
	a.Drain(ctx)
	merged(ps[2], true)

	// What doesn't fit with one before it stays until that one is through.
	rule(map[string]any{"merge_method": "MERGE"})
	put(t, a, bctx, r, "c1", "main", "Mine", "same", "1\n")
	put(t, a, bctx, r, "c2", "main", "Yours", "same", "2\n")
	var cs []*Pull
	for _, n := range []string{"c1", "c2"} {
		p := must1(a.CreatePull(bctx, r, NewPull{NewIssue: NewIssue{Title: n}, Head: n, Base: "main"}))(t)
		say(p.HeadID, "success")
		must1(a.Merge(ctx, r, p, MergeOptions{}))(t)
		cs = append(cs, p)
	}
	a.Drain(ctx)
	if es = entries(2); es[1].State != "QUEUED" {
		t.Fatalf("%+v", es[1])
	}
	say(es[0].GroupID, "failure")
	left(cs[0], "CI_FAILURE")
	say(entries(1)[0].GroupID, "success")
	merged(cs[1], true)
}

func TestMisc(t *testing.T) {
	a := newService(t)
	alice, ctx := user(t, a, "alice")
	bob, bctx := user(t, a, "bob")
	r := must1(a.CreateRepo(ctx, alice, NewRepo{Name: "secret", Visibility: "private", Init: true}))(t)
	_, err := a.Repo(bctx, "alice", "secret", Read, "metadata")
	fails(t, err, 404, "")
	must1(a.SetCollaborator(ctx, r, bob, Triage))(t)
	r.Settings.V.Discussions = true
	ok(t, a.SaveRepo(ctx, r, "settings"))
	cats := must1(a.Categories(ctx, r))(t)
	d := must1(a.CreateDiscussion(ctx, r, NewDiscussion{Title: "How?", Body: "I wonder", Category: cats[4].ID}))(t)
	c := must1(a.AddDiscussionComment(ctx, r, d, "Like this", 0))(t)
	ok(t, a.SetAnswer(ctx, r, d, c, true))
	yes := true
	if l, n, err := a.Discussions(ctx, r, DiscussionFilter{Answered: &yes, Text: "wonder"}); err != nil || n != 1 || l[0].AnswerID != c.ID {
		t.Fatal(l, n, err)
	}

	p := must1(a.CreateProject(ctx, alice, "Plan"))(t)
	i := must1(a.CreateIssue(ctx, r, NewIssue{Title: "Do it"}))(t)
	x := must1(a.AddItem(ctx, p, i, "", ""))(t)
	fs := must1(a.ProjectFields(ctx, p.ID))(t)
	ok(t, a.SetItem(ctx, p, x, fs[2], "in progress"))
	ok(t, a.SetState(ctx, r, i, "closed", ""))
	is := must1(a.ProjectItems(ctx, p.ID, false))(t)
	if v := is[0].Value(fs[2]); v != "Done" {
		t.Fatalf("status %q", v)
	}
	_, err = a.Project(bctx, alice.ID, 1)
	fails(t, err, 404, "")

	text := "print('hi')\n"
	s := must1(a.CreateSnippet(ctx, "greeting", false, []SnippetFile{{Name: "a.py", Text: &text}}, "sha256"))(t)
	fk := must1(a.ForkSnippet(bctx, s))(t)
	if l := must1(a.SnippetFiles(bctx, fk, ""))(t); len(l) != 1 || *l[0].Text != text {
		t.Fatalf("%+v", l)
	}
	if _, n, _ := a.Snippets(context.Background(), SnippetFilter{}); n != 0 {
		t.Fatal("a secret snippet is listed")
	}
	// Files are found by name, also of snippets that are older than that.
	if _, err := a.DB.Exec(ctx, "UPDATE snippets SET files='' WHERE id=?", s.ID); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[SnippetFilter]int{{Text: "A.py"}: 1, {Text: "greet"}: 1, {Text: "a.rb"}: 0, {Text: "a.py", Public: true}: 0} {
		if _, n, err := a.Snippets(ctx, q); err != nil || n != want {
			t.Errorf("snippets with %+v: %d %v", q, n, err)
		}
	}

	// Searching.
	for q, want := range map[string]int{
		"is:issue": 1, "is:open": 0, "is:closed author:alice": 1, "author:@me do": 1, "is:pr": 0, "-is:pr repo:alice/secret": 1,
		"created:>2020-01-01": 1, "created:2020-01-01..2021-01-01": 0, "no:label": 1, "label:bug": 0, "project:alice/1": 1, "involves:@me it in:title": 1,
		"( do ) repo:alice/secret type:issue": 1, "is:issue (author:alice OR author:bob)": 1, "(is:pr OR is:open) author:alice": 0, "is:issue NOT (is:closed AND author:alice)": 0, "is:issue NOT is:open": 1, "do (or so": 0, "is:pr OR (is:issue AND (label:bug OR no:label))": 1,
	} {
		f := must1(a.IssueSearch(ctx, q, 0))(t)
		if _, n, err := a.Issues(ctx, f); err != nil || n != want {
			t.Errorf("%s: %d %v, want %d", q, n, err, want)
		}
	}
	if _, n, err := a.SearchRepos(bctx, "sec user:alice is:private stars:0..5", "", false, 1, 10); err != nil || n != 0 {
		t.Errorf("bob hasn't accepted yet: %d %v", n, err)
	}
	if _, n, err := a.SearchRepos(ctx, "sec user:alice is:private stars:0..5", "", false, 1, 10); err != nil || n != 1 {
		t.Errorf("repos: %d %v", n, err)
	}
	for _, n := range []string{"secret-notes", "drawer"} { // both newer, and one more popular
		x := must1(a.CreateRepo(ctx, alice, NewRepo{Name: n, Desc: "Not secret"}))(t)
		a.DB.Exec(ctx, "UPDATE repos SET stars=9 WHERE id=?", x.ID)
	}
	if l, _, err := a.SearchRepos(ctx, "secret user:alice", "", false, 1, 10); err != nil || len(l) != 3 || l[0].Name != "secret" || l[1].Name != "secret-notes" {
		t.Errorf("what is called like that isn't first: %v %v", l, err)
	}
	if _, n, err := a.SearchUsers(ctx, "ali repos:0..9", "", false, 1, 10); err != nil || n != 1 {
		t.Errorf("users: %d %v", n, err)
	}
	put(t, a, ctx, r, "main", "", "Say hello", "src/hello.go", "package main // greeting\n")
	if l, _, err := a.SearchCode(ctx, "greeting path:src", 10); err != nil || len(l) != 1 {
		t.Errorf("code: %v %v", l, err)
	}
	if l, err := a.SearchCommits(ctx, "hello", 10); err != nil || len(l) != 1 {
		t.Errorf("commits: %v %v", l, err)
	}

	// Credentials don't get in unnoticed.
	_, err = a.CommitFiles(ctx, r, FileCommit{Message: "oops", Changes: []git.Change{{Path: "key", Data: []byte("token = \"" + MakeToken(TokenPersonal) + "\"\n")}}})
	fails(t, err, 409, "credentials")

	// Releases with notes.
	put(t, a, ctx, r, "feat", "main", "Feature", "f", "f\n")
	pl := must1(a.CreatePull(ctx, r, NewPull{NewIssue: NewIssue{Title: "A feature"}, Head: "feat", Base: "main"}))(t)
	must1(a.Merge(ctx, r, pl, MergeOptions{}))(t)
	_, notes, err := a.Notes(ctx, r, "v1", "main", "")
	ok(t, err)
	if !strings.Contains(notes, "A feature by @alice") || !strings.Contains(notes, "first contribution") {
		t.Fatal(notes)
	}
	rel := &Release{Tag: "v1", Name: "One"}
	ok(t, a.SaveRelease(ctx, r, rel))
	as := must1(a.AddAsset(ctx, r, rel, "x y.zip", "", "", strings.NewReader("zip")))(t)
	if as.Name != "x.y.zip" || as.Size != 3 {
		t.Fatalf("%+v", as)
	}
	_, err = a.Git(r).RefID("refs/tags/v1")
	ok(t, err)

	// Another format, with the old IDs still found.
	old := must1(a.Git(r).Branch("main"))(t)
	ok(t, a.ConvertFormat(ctx, r, oid.SHA256))
	r = must1(a.Repo(ctx, "alice", "secret", Read, "metadata"))(t)
	if r.Format != oid.SHA256 {
		t.Fatal(r.Format)
	}
	id := must1(a.Resolve(ctx, r, old))(t)
	if id != must1(a.Git(r).Branch("main"))(t) || len(id) != 64 {
		t.Fatalf("%s became %s", old, id)
	}
	if pl = must1(a.Pull(ctx, r, pl.Issue.Number))(t); len(pl.MergeID) != 64 || pl.MergeID != id {
		t.Fatalf("merge ID %s, want %s", pl.MergeID, id)
	}
	a.Drain(ctx)
	_ = fmt.Sprint()
}

func TestApps(t *testing.T) {
	a := newService(t)
	alice, ctx := user(t, a, "alice")
	gh := must1(a.AppByClient(ctx, ghClientID))(t)
	if !gh.SecretOK(ghClientSecret) || gh.SecretOK("x") {
		t.Fatal("secret")
	}
	dev, code, err := a.StartDevice(ctx, gh, CleanScopes("repo read:org gist nonsense"))
	ok(t, err)
	_, _, err = a.PollDevice(ctx, gh, dev)
	fails(t, err, 400, "authorization_pending")
	ok(t, a.AnswerDevice(ctx, strings.ToLower(code), true))
	tok, scopes, err := a.PollDevice(ctx, gh, dev)
	ok(t, err)
	if strings.Join(scopes, " ") != "repo read:org gist" {
		t.Fatal(scopes)
	}
	v := must1(a.ViewerByToken(ctx, tok))(t)
	if v.User.ID != alice.ID || !v.HasScope("repo:status") || v.HasScope("admin:org") {
		t.Fatalf("%+v", v)
	}
	_, _, err = a.PollDevice(ctx, gh, dev)
	fails(t, err, 400, "expired_token")
	for u, want := range map[string]bool{"http://127.0.0.1:41234/callback": true, "http://127.0.0.1:80/callback/x": true, "http://127.0.0.1.evil.test/callback": false, "https://127.0.0.1/callback": false, "http://x@127.0.0.1/callback": false} {
		if gh.CallbackOK(u) != want {
			t.Errorf("%s: %v", u, !want)
		}
	}
}

func TestMapLine(t *testing.T) {
	for _, s := range []string{"key: " + MakeToken(TokenOAuth), "AKIAQYLPMN5HHHFPZAM2", "-----BEGIN OPENSSH PRIVATE KEY-----"} {
		if len(FindSecrets(s)) != 1 {
			t.Errorf("missed %q", s)
		}
	}
	if l := FindSecrets("mgp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx AKIAIOSFODNN7EXAMPLE2x"); len(l) != 0 {
		t.Errorf("%+v", l)
	}
}

// TestOneFarPerson has an import and federation name the same person, in
// either order: that is one account here, whoever comes first.
func TestOneFarPerson(t *testing.T) {
	a := newService(t)
	far := func(name, about string) *User {
		return &User{Login: name + "@far.test", Host: "far.test", Name: "Real", Website: about, ActorURL: "https://far.test/_fed/users/" + name, ActorKey: "key"}
	}
	ada, _ := user(t, a, "ada")
	ada.Admin = true
	ctx := As(context.Background(), ada)
	in := must1(a.Person(ctx, "nell", "far.test", "https://far.test/nell"))(t)
	nell := must1(a.SaveRemote(ctx, far("nell", "https://far.test/nell")))(t)
	if nell.ID != in.ID || nell.Login != "nell@far.test" || nell.ActorKey != "key" {
		t.Errorf("an imported person who writes is somebody new: %+v", nell)
	}
	finn := must1(a.SaveRemote(ctx, far("finn", "https://github.test/torvalds")))(t)
	if in = must1(a.Person(ctx, "finn", "far.test", "https://far.test/finn"))(t); in.ID != finn.ID {
		t.Errorf("importing somebody who is known makes %s", in.Login)
	}
	if in = must1(a.UserByLogin(ctx, "finn@far.test"))(t); in.ID != finn.ID {
		t.Errorf("finn is called %s now", finn.Login)
	}

	// What they did can be given away; they stay who they are, and what they
	// say about other servers counts for nothing.
	if err := a.HandOver(ctx, nell, ada); err != nil {
		t.Fatal(err)
	}
	if err := a.HandOver(ctx, finn, ada); err != nil {
		t.Fatal(err)
	}
	if in = must1(a.Person(ctx, "nell", "far.test", "https://far.test/nell"))(t); in.ID != ada.ID {
		t.Errorf("a later import gives it to %s", in.Login)
	}
	if in = must1(a.Person(ctx, "torvalds", "github.test", "https://github.test/torvalds"))(t); in.ID == ada.ID {
		t.Error("a profile claims somebody of another server")
	}
	if u := must1(a.SaveRemote(ctx, far("nell", "https://far.test/nell")))(t); u.ID != nell.ID {
		t.Error("nell is somebody new after that")
	}
}
