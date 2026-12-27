package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// What an organization sets for its repositories and its people.
func TestOrgSettings(t *testing.T) {
	f := plant(t, nil)
	s, p := f.x.S, f.enter("ada")
	bo, bctx := testkit.User(t, s, "bo")
	testkit.User(t, s, "cy")
	o, err := s.CreateOrg(f.ctx, "reeds", "Reeds", "reeds@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMember(f.ctx, o, bo, "member", true); err != nil {
		t.Fatal(err)
	}
	p.see("/reeds", "Everything starts with one.")
	make := func(name string) *core.Repo {
		t.Helper()
		r, err := s.CreateRepo(bctx, o, core.NewRepo{Name: name, Visibility: "public"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	old := make("old")

	// Properties say what is wrong with them, and what is required is there.
	at := "/orgs/reeds/settings/properties"
	p.refuse(at, "without spaces", "name", "a b", "type", "string")
	p.refuse(at, "which values", "name", "level", "type", "single_select")
	p.refuse(at, "allowed for level. It can be high, low.", "name", "level", "type", "single_select", "allowed", "high\nlow", "required", "1", "default", "mid")
	p.refuse(at, "say what it is", "name", "level", "type", "single_select", "allowed", "high\nlow", "required", "1")
	p.send(at, "name", "level", "type", "single_select", "allowed", "high\nlow", "required", "1", "default", "low", "who", "org_actors")
	p.refuse(at, "already a property", "name", "level", "type", "string")
	p.send(at, "name", "tags", "type", "multi_select", "allowed", "a\nb", "who", "org_and_repo_actors")
	p.send(at, "name", "site", "type", "url", "who", "org_and_repo_actors")
	for _, r := range []*core.Repo{old, make("fresh")} {
		if r = f.at("reeds", r.Name); fmt.Sprint(r.Properties.V) != "map[level:low]" {
			t.Errorf("%s has %v", r.Name, r.Properties.V)
		}
	}
	// Whoever looks after a repository sets what they may, and keeps the rest.
	b := f.enter("bo")
	b.see("/reeds/old/settings/properties", "Only owners of the organization can change this.", `name="p.tags"`)
	b.refuse("/reeds/old/settings/properties", "https://", "p.site", "nope")
	b.send("/reeds/old/settings/properties", "p.tags", "a", "p.tags", "b", "p.level", "high")
	if r := f.at("reeds", "old"); fmt.Sprint(r.Properties.V) != "map[level:low tags:[a b]]" {
		t.Error("old has", r.Properties.V)
	}
	p.send("/reeds/old/settings/properties", "p.level", "high", "p.tags", "b")
	for q, want := range map[string]string{"props.level:HIGH": "reeds/old", "props.level:low": "reeds/fresh", "props.tags:b": "reeds/old", "-props.level:low props.level:high": "reeds/old", "props.tags:a": ""} {
		l, _, err := s.SearchRepos(f.ctx, q, "", false, 1, 9)
		got := []string{}
		for _, r := range l {
			got = append(got, r.Full())
		}
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s finds %v: %v", q, got, err)
		}
	}
	// They stay behind when a repository leaves.
	if err := s.TransferRepo(f.ctx, f.at("reeds", "old"), f.u, ""); err != nil {
		t.Fatal(err)
	}
	if r := f.at("ada", "old"); len(r.Properties.V) != 0 {
		t.Error("it took along", r.Properties.V)
	}

	// Types of issues.
	p.refuse("/orgs/reeds/settings/issue-types", "already a type called bug", "name", "bug", "color", "red")
	p.refuse("/orgs/reeds/settings/issue-types", "color", "name", "Riddle", "color", "beige")
	p.send("/orgs/reeds/settings/issue-types", "name", "Riddle", "color", "pink")
	f.want("types", f.call(f.key(f.u, "admin:org"), "GET", "/api/v3/orgs/reeds/issue-types", nil), 200, `"name":"Riddle"`)

	// Members leave before they are blocked, and the log tells it all.
	p.refuse("/orgs/reeds/settings/blocked", "Remove them from it first", "login", "bo")
	p.send("/orgs/reeds/settings/blocked", "login", "cy")
	p.send("/orgs/reeds/settings/blocked", "login", "cy", "on", "0")
	p.send("/orgs/reeds/settings/general", "name", "Reeds and more", "email", "", "website", "reeds.example")
	p.send("/orgs/reeds/settings/members", "default", "read", "create", "1", "public", "1")
	p.see("/orgs/reeds/settings/log", "org.block_user", "org.unblock_user", "org.update_member_rights", "custom_property.create", "issue_type.create")
}

// The first file of a repository goes to its branch, whatever the rules say
// about changes.
func TestFirstFile(t *testing.T) {
	f := plant(t, nil)
	p := f.enter("ada")
	r := f.repo("bare", "")
	for _, x := range []string{"bare", "full"} {
		if x == "full" {
			r = f.repo("full", "", "README.md", "# Full\n")
		}
		if err := f.x.S.SaveRuleset(f.ctx, &core.Ruleset{RepoID: r.ID, Name: "Reviewed", Target: "branch", Enforcement: "active", Conditions: db.J[core.Cond]{V: core.Cond{RefName: &core.CondNames{Include: []string{"~DEFAULT_BRANCH"}}}}, Rules: db.J[[]core.Rule]{V: []core.Rule{{Type: "pull_request"}}}}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(p.see("/ada/"+x+"/new/main", "Commit"), "only takes pull requests"); got != (x == "full") {
			t.Errorf("%s: guarded is %v", x, got)
		}
	}
	p.send("/ada/bare/new/main", "path", "a.txt", "text", "a")
	p.see("/ada/bare", "a.txt")
}

// Whoever decides about a deployment hears of it.
func TestApprovalNote(t *testing.T) {
	f, box := withMail(t, host)
	s := f.x.S
	bo, bctx := testkit.User(t, s, "bo")
	r := f.repo("ship", "")
	in, err := s.SetCollaborator(f.ctx, r, bo, core.Write)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerRepoInvite(bctx, in.ID, true); err != nil {
		t.Fatal(err)
	}
	e := &core.Environment{RepoID: r.ID, Name: "prod", NoSelfReview: true, Reviewers: db.J[[]core.EnvReviewer]{V: []core.EnvReviewer{{Type: "User", ID: f.u.ID}, {Type: "User", ID: bo.ID}}}}
	if err := s.SaveEnvironment(f.ctx, r, e); err != nil {
		t.Fatal(err)
	}
	s.Quiet(f.ctx)
	box.take()
	testkit.Put(t, s, f.ctx, r, "main", "", "Begin", ".forge/workflows/a.yml", "name: Ship\non: push\njobs:\n  ship: {runs-on: ubuntu-latest, environment: prod, steps: [{run: \"true\"}]}\n")
	run := f.run(r, 1, "waiting")
	s.Quiet(f.ctx)
	var got []string
	for _, m := range box.take() {
		if strings.Contains(m.Subject, "approval") {
			got = append(got, m.To+" "+m.Subject)
		}
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], bo.Email) || !strings.Contains(got[0], "waits for your approval to deploy to prod") {
		t.Error("mails:", got)
	}
	b := f.enter("bo")
	b.see("/notifications", "waits for your approval to deploy to prod", "Your approval is needed")
	at := f.path("/ada/ship/actions/runs/%d", run.ID)
	b.see(at, "Waits for a review")
	b.send(at, "do", "let", "env", fmt.Sprint(e.ID), "comment", "Fine by me")
	b.see(at, "The deployment is approved.")
	f.enter("ada").see(at, "approved", "Fine by me")
	f.run(r, 1, "success")
}

// Apps: their webhook, their keys, and what whoever installed them agreed to.
func TestAppSettings(t *testing.T) {
	f := plant(t, nil)
	s, p := f.x.S, f.enter("ada")
	r := f.repo("lake", "", "README.md", "# Lake\n")
	q := f.repo("pond", "", "README.md", "# Pond\n")
	add := func(kv ...string) *core.App {
		t.Helper()
		p.send("/settings/apps/new", append([]string{"kind", core.AppInstallable, "name", "Otter", "perm.issues", "write"}, kv...)...)
		l, _ := db.Many[core.App](f.ctx, s.DB, "WHERE t.name='Otter' ORDER BY t.id DESC")
		return l[0]
	}
	p.refuse("/settings/apps/new", "http", "kind", core.AppInstallable, "name", "Otter", "hook_url", "nonsense")
	if s.DB.Has(f.ctx, "SELECT 1 FROM apps WHERE name='Otter'") {
		t.Error("half an app was made")
	}
	x := add("hook_url", "https://otter.example/hook", "events", "issues")
	if x.HookID == 0 {
		t.Fatal("it has no webhook")
	}
	at := "/settings/apps/" + x.Slug
	p.send(at, "name", "Otter", "perm.issues", "write", "hook_url", "")
	if n, _ := s.DB.Int(f.ctx, "SELECT COUNT(*) FROM hooks"); n != 0 {
		t.Error("the webhook stays")
	}
	p.send(at, "do", "key")
	p.see(at, "BEGIN RSA PRIVATE KEY", "Made a private key.")
	p.send(at, "do", "key")
	x, _ = s.AppBySlug(f.ctx, x.Slug)
	if len(x.Keys.V) != 2 {
		t.Fatal("keys:", len(x.Keys.V))
	}
	for k := range x.Keys.V {
		p.send(at, "do", "drop-key", "key", k)
	}
	if x, _ = s.AppBySlug(f.ctx, x.Slug); len(x.Keys.V) != 0 {
		t.Error("a key stays")
	}
	// Installed on one repository, then on another one, and asked for more.
	p.send("/apps/"+x.Slug, "owner", "ada", "repos", "some", "repo", fmt.Sprint(r.ID))
	if b := p.see("/apps/"+x.Slug+"?on=ada", "Save"); !strings.Contains(b, fmt.Sprintf(`value="%d" checked`, r.ID)) || strings.Contains(b, fmt.Sprintf(`value="%d" checked`, q.ID)) {
		t.Error("it doesn't show where it is installed")
	}
	p.send("/apps/"+x.Slug, "owner", "ada", "repos", "some", "repo", fmt.Sprint(q.ID))
	if strings.Contains(p.see("/settings/applications", "Otter"), "asks for more") {
		t.Error("nothing new was asked")
	}
	p.send(at, "name", "Otter", "perm.issues", "write", "perm.contents", "read")
	p.see("/settings/applications", "It asks for more than you agreed to.")
	p.send("/apps/"+x.Slug, "owner", "ada", "repos", "all")
	if strings.Contains(p.see("/settings/applications", "All repositories"), "asks for more") {
		t.Error("it was agreed to")
	}
	// A new app after a deleted one of the same name.
	p.send(at, "do", "delete")
	if y := add(); y.Slug == x.Slug {
		t.Error("it got the account of the deleted one")
	}
	// What programs that were let in may do is said in words.
	p.send("/settings/apps/new", "kind", core.AppOAuth, "name", "Heron", "callbacks", "https://heron.example/back")
	o, err := s.AppBySlug(f.ctx, "heron")
	if err != nil {
		t.Fatal(err)
	}
	p.send("/login/oauth/authorize", "client_id", o.ClientID, "redirect_uri", "https://heron.example/back", "scope", "repo read:user", "do", "allow")
	if b := p.see("/settings/applications", "Heron", "Read your profile"); strings.Contains(b, "map[") {
		t.Error("the page shows the insides of the program")
	}
	p.send("/settings/apps/heron", "do", "secret")
	if strings.Contains(p.see("/settings/apps/heron", "Made a secret."), "Made a new") {
		t.Error("there was no old secret")
	}
}

// What those who run the instance do is in the log, and secrets can be copied.
func TestAdminPages(t *testing.T) {
	f := plant(t, nil)
	p := f.enter("ada")
	r := f.repo("gone", "")
	p.send("/admin/repositories", "id", fmt.Sprint(r.ID), "do", "delete")
	p.see("/admin/repositories", "Deleted ada/gone.")
	p.see("/admin/log", "repo.destroy", "ada/gone")
	p.send("/admin/people", "do", "add", "login", "bo", "email", "bo@example.org")
	if b := p.see("/admin/people", "The first password of bo"); strings.Count(b, "data-copy=") != 1 {
		t.Error("the password can't be copied")
	}
	p.refuse("/admin/invitations", "belongs to bo", "email", "BO@example.org")
	p.send("/admin/invitations", "email", "")
}

// Somebody whom another server knows from a third one.
func TestPersonFromThird(t *testing.T) {
	f := plant(t, nil)
	u, err := f.x.S.Person(f.ctx, "zoe@third.example:8443", "there.example", "https://there.example/zoe@third.example:8443")
	if err != nil {
		t.Fatal(err)
	}
	if u.Login != "zoe-third.example-8443@there.example" {
		t.Error("they are called", u.Login)
	}
}

// Who can see something has a picture of its own, wherever it is said.
func TestVisibilityIcons(t *testing.T) {
	f := plant(t, nil)
	p := f.enter("ada")
	for v, icon := range map[string]string{"public": "globe", "internal": "building", "private": "lock"} {
		if _, err := f.x.S.CreateRepo(f.ctx, f.u, core.NewRepo{Name: "is-" + v, Visibility: v}); err != nil {
			t.Fatal(err)
		}
		said := `#` + icon + `"/></svg>` + strings.ToUpper(v[:1]) + v[1:] + "<"
		for _, at := range []string{"/ada?tab=repositories", "/ada/is-" + v, "/search?type=repositories&q=is-" + v} {
			p.see(at, said)
		}
		p.see("/new", `#`+icon+`"/></svg> `+strings.ToUpper(v[:1])+v[1:]+"<")
		if b := p.see("/ada?tab=repositories&type="+v, "is-"+v); strings.Count(b, `href="/ada/is-`) != 1 {
			t.Error("the list of", v, "ones has others")
		}
	}
}
