package core

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/db"
)

type column struct {
	table, name, kind string
	need              bool // it can't stay out of an INSERT
}

// columns reads the tables out of the schema.
func columns(t *testing.T) []column {
	t.Helper()
	var out []column
	table := regexp.MustCompile(`(?s)^CREATE TABLE (\w+) \((.*)\)$`)
	added := regexp.MustCompile(`ALTER TABLE (\w+) ADD COLUMN (\w+) (\w+)`)
	part := regexp.MustCompile(`,\s*(?:PRIMARY KEY|UNIQUE)\s*\([^)]*\)`)
	for _, s := range strings.Split(schema[0], ";\n") {
		m := table.FindStringSubmatch(strings.TrimSpace(s))
		if m == nil {
			continue
		}
		for _, c := range strings.Split(part.ReplaceAllString(m[2], ""), ",") {
			f := strings.Fields(c)
			if len(f) < 2 {
				t.Fatalf("%s: %q", m[1], c)
			}
			need := strings.Contains(c, "NOT NULL") && !strings.Contains(c, "DEFAULT") || strings.Contains(c, "PRIMARY KEY")
			out = append(out, column{m[1], f[0], f[1], need && f[1] != "{id}"})
		}
	}
	for _, m := range added.FindAllStringSubmatch(strings.Join(schema[1:], ""), -1) {
		out = append(out, column{m[1], m[2], m[3], false})
	}
	if len(out) < 500 {
		t.Fatalf("only %d columns", len(out))
	}
	return out
}

// Whoever adds a column that names an account has to say what becomes of it
// when the account goes.
func TestEveryAccountColumn(t *testing.T) {
	names := regexp.MustCompile(`^(\w+_)?(user|owner|author|actor|creator|editor|pusher|uploader|inviter|trigger|target)_id$|^\w+_by$`)
	lists := slices.Concat(ownColumns, didColumns, hasColumns, []string{"redirects.target_id"})
	have := map[string]bool{}
	for _, c := range columns(t) {
		at := c.table + "." + c.name
		have[at] = true
		if c.kind == "BIGINT" && names.MatchString(c.name) && !slices.Contains(lists, at) {
			t.Errorf("%s is in none of the lists in leave.go", at)
		}
	}
	for i, at := range lists {
		if !have[at] || slices.Index(lists, at) != i {
			t.Errorf("%s doesn't exist or is listed twice", at)
		}
	}
}

// fill puts a row that names the account into every table that can.
func fill(t *testing.T, a *Service, id int64) {
	t.Helper()
	cols := columns(t)
	lists := slices.Concat(ownColumns, didColumns, hasColumns)
	n := id * 10
	for _, at := range lists {
		table, name, _ := strings.Cut(at, ".")
		if table == "users" {
			continue
		}
		var into, marks []string
		var args []any
		for _, c := range cols {
			used := c.table == "invites" && c.name == "used_by" // others end with the one who made them
			if c.table != table || !c.need && c.name != name && !used {
				continue
			}
			n++
			var v any = n
			switch {
			case c.name == name:
				v = id
			case c.kind == "TEXT":
				v = fmt.Sprintf("x%d", n)
			case c.kind == "{blob}":
				v = []byte("x")
			}
			into, marks, args = append(into, c.name), append(marks, "?"), append(args, v)
		}
		if _, err := a.DB.Exec(context.Background(), "INSERT INTO "+table+" ("+strings.Join(into, ",")+") VALUES ("+strings.Join(marks, ",")+")", args...); err != nil {
			t.Fatalf("%s: %v", at, err)
		}
	}
}

// left counts the rows that still name an account.
func left(t *testing.T, a *Service, id int64, but ...string) {
	t.Helper()
	ctx := context.Background()
	for _, at := range slices.Concat(ownColumns, didColumns, hasColumns, []string{"redirects.target_id", "fed_follows.local_id"}) {
		table, name, _ := strings.Cut(at, ".")
		if n := must1(a.DB.Int(ctx, "SELECT COUNT(*) FROM "+table+" WHERE "+name+"=?", id))(t); n > 0 && !slices.Contains(but, at) {
			t.Errorf("%s has %d rows of the account", at, n)
		}
	}
}

func TestDeleteUserEverywhere(t *testing.T) {
	a := newService(t)
	ctx := context.Background()
	for range 5 {
		_, _ = user(t, a, "x"+RandHex(4)) // so that no other number is the same
	}
	u, _ := user(t, a, "tess")
	const id = 987654
	for _, q := range []string{"UPDATE users SET id=? WHERE id=?", "UPDATE emails SET user_id=? WHERE user_id=?"} {
		must1(a.DB.Exec(ctx, q, id, u.ID))(t)
	}
	a.users.Clear()
	u = must1(a.UserByLogin(ctx, "tess"))(t)
	fill(t, a, u.ID)
	ok(t, a.DeleteUser(ctx, u))
	left(t, a, u.ID)
	for _, at := range didColumns {
		table, name, _ := strings.Cut(at, ".")
		if n := must1(a.DB.Int(ctx, "SELECT COUNT(*) FROM "+table+" WHERE "+name+"=?", Gone))(t); n == 0 {
			t.Errorf("%s doesn't say that somebody who is gone did it", at)
		}
	}
	if n := must1(a.DB.Int(ctx, "SELECT COUNT(*) FROM audit WHERE actor='tess' AND actor_id=?", Gone))(t); n != 1 {
		t.Errorf("the log forgot who it was: %d", n)
	}
	if x := a.UserByID(ctx, u.ID); x != Ghost {
		t.Errorf("%+v is still there", x)
	}

	// The same for an account that somebody took out of the database by hand.
	fill(t, a, 987655)
	a.DB.Exec(ctx, "DELETE FROM kv WHERE k='strays'")
	// The log gets this. Tokens name an account in two columns.
	gone, stays, err := a.leftOf(ctx, 987655)
	if err != nil || !strings.Contains(gone, "1 in sessions") || !strings.Contains(gone, "2 in tokens") || strings.Contains(gone, "repos") && !strings.Contains(gone, "repo_invites") || !strings.Contains(stays, "1 in comments") {
		t.Errorf("%v: removed %q, kept %q", err, gone, stays)
	}
	ok(t, a.strays(ctx, nil))
	left(t, a, 987655, "repos.owner_id")
	if a.Get(ctx, "strays") == "" {
		t.Error("it would run again")
	}
}

func TestDeleteUser(t *testing.T) {
	a := newService(t)
	root := context.Background()
	ada, asAda := user(t, a, "ada")
	ada.Admin = true
	ok(t, a.SaveUser(root, ada, "admin"))
	bob, asBob := user(t, a, "bob")
	cleo, asCleo := user(t, a, "cleo")

	r := must1(a.CreateRepo(asAda, ada, NewRepo{Name: "duck", Init: true}))(t)
	own := must1(a.CreateRepo(asBob, bob, NewRepo{Name: "mine", Init: true}))(t)
	dir := a.GitPath(own.Dir)
	inv := must1(a.SetCollaborator(asAda, r, bob, Write))(t)
	if inv != nil {
		must1(a.DB.Exec(root, "INSERT INTO collaborators VALUES (?,?,'write') ON CONFLICT DO NOTHING", r.ID, bob.ID))(t)
	}
	put(t, a, asBob, r, "one", "main", "First", "1", "1\n")
	put(t, a, asAda, r, "two", "main", "Second", "2", "2\n")

	// What Bob does in Ada's repository.
	i := must1(a.CreateIssue(asBob, r, NewIssue{Title: "It leaks"}))(t)
	c := must1(a.AddComment(asBob, r, i, "Still does."))(t)
	mine := must1(a.CreatePull(asBob, r, NewPull{NewIssue: NewIssue{Title: "One"}, Head: "one", Base: "main"}))(t)
	hers := must1(a.CreatePull(asAda, r, NewPull{NewIssue: NewIssue{Title: "Two"}, Head: "two", Base: "main"}))(t)
	done := must1(a.CreateReview(asBob, r, hers, NewReview{Event: "APPROVE", Body: "Good"}))(t)
	line := must1(a.CreateReview(asBob, r, hers, NewReview{Event: "COMMENT", Comments: []LineComment{{Path: "2", Line: 1, Side: "RIGHT", Body: "Why?"}}}))(t)
	threads := must1(db.Many[Thread](root, a.DB, "WHERE t.issue_id=?", hers.IssueID))(t)
	ok(t, a.ResolveThread(asBob, r, hers, threads[0], true))
	draft := must1(a.CreateReview(asBob, r, hers, NewReview{Comments: []LineComment{{Path: "2", Line: 1, Side: "RIGHT", Body: "A secret thought"}}}))(t)
	_, _, err := a.React(asBob, r, OnIssue, c.ID, "heart", true)
	ok(t, err)
	ok(t, a.Star(asBob, r, true))
	hers.AutoMerge.V = &AutoMerge{By: bob.ID, Method: "merge"}
	ok(t, db.Save(root, a.DB, hers, "auto_merge"))
	ok(t, db.Insert(root, a.DB, &Ruleset{RepoID: r.ID, Name: "x", Target: "branch", Enforcement: "active", Classic: true, Bypass: db.J[[]Bypass]{V: []Bypass{{ActorType: "User", ActorID: bob.ID, Mode: "always"}, {ActorType: "User", ActorID: cleo.ID, Mode: "always"}}}, Rules: db.J[[]Rule]{V: []Rule{{Type: "restrict_pushes", Params: map[string]any{"users": []any{"Bob", "cleo"}}}}}}))
	for name, l := range map[string][]EnvReviewer{"both": {{"User", bob.ID}, {"User", cleo.ID}}, "bob": {{"User", bob.ID}}} {
		ok(t, db.Insert(root, a.DB, &Environment{RepoID: r.ID, Name: name, Reviewers: db.J[[]EnvReviewer]{V: l}, CreatedAt: 1, UpdatedAt: 1}))
	}

	// What is Bob's.
	text := "a"
	s := must1(a.CreateSnippet(asBob, "notes", true, []SnippetFile{{Name: "a.txt", Text: &text}}, ""))(t)
	must1(a.CreateProject(asBob, bob, "Plans"))(t)
	app := &App{Kind: AppOAuth, Name: "Tool", Callbacks: Strings{V: []string{"http://127.0.0.1/x"}}}
	ok(t, a.CreateApp(asBob, bob, app))
	theirs := must1(a.IssueToken(asCleo, &Token{UserID: cleo.ID, Kind: TokenOAuth, AppID: app.ID, Scopes: Strings{V: []string{"repo"}}}))(t)
	tok := must1(a.IssueToken(asBob, &Token{UserID: bob.ID, Kind: TokenPersonal, Name: "x", Scopes: Strings{V: []string{"repo"}}}))(t)
	link := must1(a.ResetLink(root, bob))(t)
	cookie, _, err := a.NewSession(root, bob, "", "")
	ok(t, err)
	must1(a.InviteUser(As(root, ada), "new@example.com", nil, ""))(t)
	must1(a.DB.Exec(root, "UPDATE invites SET inviter_id=?", bob.ID))(t)

	// Bob owns an organization alone, so he can't go.
	org := must1(a.CreateOrg(asBob, "acme", "", ""))(t)
	fails(t, a.DeleteUser(root, bob), 422, "bob is the only owner of acme. Give it another owner or delete it first.")
	if x := a.UserByID(root, bob.ID); x.Status != "active" || !a.DB.Has(root, "SELECT 1 FROM repos WHERE id=?", own.ID) {
		t.Fatal("something went although the account couldn't")
	}
	must1(a.SetMember(asBob, org, cleo, "admin", true))(t)
	// Ada is the only one who runs the instance.
	fails(t, a.DeleteUser(root, ada), 422, "Nobody else runs this instance")
	fails(t, a.DeleteUser(root, org), 422, "isn't somebody's account")
	fails(t, a.DeleteUser(root, Ghost), 422, "isn't somebody's account")

	f := must1(a.Farewell(root, bob))(t)
	if f.Repos != 1 || f.Snippets != 1 || f.Projects != 1 || f.Apps != 1 || f.Stays != 4 || f.Stop(bob) != nil {
		t.Errorf("%+v", f)
	}
	ok(t, a.DeleteUser(asAda, bob))
	fails(t, a.DeleteUser(asAda, bob), 404, "")
	left(t, a, bob.ID)

	// Nothing of his opens a door any more.
	for _, x := range []string{tok, theirs} {
		_, err := a.ViewerByToken(root, x)
		fails(t, err, 401, "")
	}
	if u, _, _ := a.SessionUser(root, cookie); u != nil {
		t.Error("the session still works")
	}
	if a.Get(root, "reset:"+HashToken(link[strings.LastIndex(link, "/")+1:])) != "" {
		t.Error("the link for a new password still works")
	}
	if a.DB.Has(root, "SELECT 1 FROM invites WHERE used_by=0") {
		t.Error("an invitation of his still works")
	}
	for _, p := range []string{dir, a.GitPath(s.Dir)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}

	// What he wrote stays, under the ghost.
	i = must1(db.ByID[Issue](root, a.DB, i.ID))(t)
	c = must1(db.ByID[Comment](root, a.DB, c.ID))(t)
	done = must1(db.ByID[Review](root, a.DB, done.ID))(t)
	line = must1(db.ByID[Review](root, a.DB, line.ID))(t)
	mine = must1(a.Pull(asAda, r, mine.Issue.Number))(t)
	for what, id := range map[string]int64{"issue": i.AuthorID, "comment": c.AuthorID, "review": done.AuthorID, "remark": line.AuthorID, "pull request": mine.Issue.AuthorID} {
		if id != Gone || a.UserByID(root, id).Login != "ghost" {
			t.Errorf("the %s is by %d", what, id)
		}
	}
	if threads, _ = db.Many[Thread](root, a.DB, "WHERE t.issue_id=?", hers.IssueID); len(threads) != 1 || threads[0].ResolvedBy != Gone {
		t.Errorf("threads: %+v", threads)
	}
	// But not what he hadn't sent, which nobody may see now.
	if a.DB.Has(root, "SELECT 1 FROM reviews WHERE id=?", draft.ID) || a.DB.Has(root, "SELECT 1 FROM comments WHERE body='A secret thought'") {
		t.Error("the draft is still there")
	}
	for _, ctx := range []context.Context{As(root, nil), asCleo} {
		if l, _ := a.Reviews(ctx, hers.IssueID); len(l) != 2 {
			t.Errorf("%d reviews", len(l))
		}
	}

	r = must1(a.RepoByID(root, r.ID))(t)
	if r.Stars != 0 {
		t.Errorf("%d stars", r.Stars)
	}
	if hers = must1(a.Pull(asAda, r, hers.Issue.Number))(t); hers.AutoMerge.V != nil {
		t.Error("it would merge in the name of nobody")
	}
	q := must1(db.One[Ruleset](root, a.DB, "WHERE t.repo_id=?", r.ID))(t)
	if len(q.Bypass.V) != 1 || q.Bypass.V[0].ActorID != cleo.ID || len(q.Rules.V[0].List("users")) != 1 {
		t.Errorf("rules: %+v %+v", q.Bypass.V, q.Rules.V)
	}
	// An environment that only he could open stays shut.
	for name, want := range map[string]int64{"both": cleo.ID, "bob": Gone} {
		e := must1(a.Environment(root, r.ID, name))(t)
		if len(e.Reviewers.V) != 1 || e.Reviewers.V[0].ID != want {
			t.Errorf("%s: %+v", name, e.Reviewers.V)
		}
	}
	if m := must1(a.Members(root, org, "admin", true))(t); len(m) != 1 || m[0].ID != cleo.ID {
		t.Errorf("owners: %v", m)
	}

	// The name and the address are free, and whoever takes them gets nothing.
	next, asNext := user(t, a, "bob")
	if next.ID == bob.ID {
		t.Error("the number came back")
	}
	if a.UserRole(root, next, r) != None && a.UserRole(root, next, r) != Read {
		t.Errorf("the new bob has %s", a.UserRole(root, next, r))
	}
	if From(asNext).Is(i.AuthorID) || a.DB.Has(root, "SELECT 1 FROM notifications WHERE user_id=?", next.ID) {
		t.Error("the new bob has something of the old one")
	}
	_, err = a.CreateUser(root, NewUser{Login: "ghost", Email: "g@example.com", Password: "correct horse battery"})
	fails(t, err, 422, "reserved")
}

// The last owner of an organization leaves nothing of it behind either.
func TestDeleteOrgEverywhere(t *testing.T) {
	a := newService(t)
	_, ctx := user(t, a, "ada")
	org := must1(a.CreateOrg(ctx, "acme", "", ""))(t)
	must1(a.CreateProject(ctx, org, "Plans"))(t)
	for _, q := range []string{
		"INSERT INTO secrets (kind,owner_id,name,value,created_at,updated_at) VALUES ('secret',?,'A','x',1,1)",
		"INSERT INTO runners (owner_id,name,token_hash,seen_at,created_at) VALUES (?,'r','h',1,1)",
		"INSERT INTO installations (app_id,owner_id,all_repos,created_at,updated_at) VALUES (1,?,1,1,1)",
		"INSERT INTO packages (owner_id,kind,name,lower_name,visibility,created_at,updated_at) VALUES (?,'npm','a','a','public',1,1)",
		"INSERT INTO tokens (owner_id,hash,last_eight,user_id,kind,name,created_at) VALUES (?,'h','x',1,'fine','t',1)",
	} {
		must1(a.DB.Exec(ctx, q, org.ID))(t)
	}
	ok(t, a.DeleteOrg(ctx, org))
	for _, at := range append(slices.Clone(hasColumns), "tokens.owner_id") {
		table, name, _ := strings.Cut(at, ".")
		if n := must1(a.DB.Int(ctx, "SELECT COUNT(*) FROM "+table+" WHERE "+name+"=?", org.ID))(t); n > 0 {
			t.Errorf("%s still has %d rows", at, n)
		}
	}
}
