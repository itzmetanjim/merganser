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
// A secret team stands alone, and says so instead of becoming visible.
func TestSecretTeams(t *testing.T) {
	f := plant(t, nil)
	s, p := f.x.S, f.enter("ada")
	team := func(org, name, privacy string) *core.Team {
		t.Helper()
		o, err := s.UserByLogin(f.ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		x := &core.Team{Name: name, Privacy: privacy}
		if err := s.CreateTeam(f.ctx, o, x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, o := range []string{"reeds", "sedge"} {
		if _, err := s.CreateOrg(f.ctx, o, o, ""); err != nil {
			t.Fatal(err)
		}
	}
	open, quiet, far := team("reeds", "Open", "closed"), team("reeds", "Quiet", "secret"), team("sedge", "Far", "closed")
	id := func(x *core.Team) string { return fmt.Sprint(x.ID) }

	at := "/orgs/reeds/new-team"
	p.refuse(at, "A secret team can", "name", "Radar", "privacy", "secret", "parent", id(open))
	p.refuse(at, "Quiet is secret", "name", "Radar", "privacy", "closed", "parent", id(quiet))
	p.refuse(at, "no such parent", "name", "Radar", "privacy", "closed", "parent", id(far))
	p.refuse(at, "secret or closed", "name", "Radar", "privacy", "loud")
	if html := p.see(at, ">Open</option>"); strings.Contains(html, ">Quiet</option>") {
		t.Error("a secret team is offered as a parent")
	}
	p.send(at, "name", "Radar", "privacy", "closed", "parent", id(open))
	p.refuse("/orgs/reeds/teams/open/settings", "teams below it", "name", "Open", "privacy", "secret")
	p.refuse("/orgs/reeds/teams/radar/settings", "A secret team can", "name", "Radar", "privacy", "secret", "parent", id(open))
	p.refuse("/orgs/reeds/teams/radar/settings", "no such parent", "name", "Radar", "privacy", "closed", "parent", id(far))
	p.send("/orgs/reeds/teams/radar/settings", "name", "Radar", "privacy", "secret", "parent", "0")

	key := f.key(f.u, "admin:org")
	f.want("a child is visible by itself", f.call(key, "POST", "/api/v3/orgs/reeds/teams", []byte(`{"name":"Sonar","parent_team_id":`+id(open)+`}`)), 201, `"privacy":"closed"`)
	f.want("a secret child", f.call(key, "POST", "/api/v3/orgs/reeds/teams", []byte(`{"name":"Lidar","privacy":"secret","parent_team_id":`+id(open)+`}`)), 422, "can't have a parent team")
	f.want("a team alone", f.call(key, "POST", "/api/v3/orgs/reeds/teams", []byte(`{"name":"Lidar"}`)), 201, `"privacy":"secret"`)
}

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
	p.see(at, "BEGIN RSA PRIVATE KEY", "Created a private key.")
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
	p.see("/settings/applications", "It requests new permissions.")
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
	if strings.Contains(p.see("/settings/apps/heron", "Created a secret."), "Made a new") {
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

// Names that lead somewhere go on doing so when the thing gets another one.
func TestOldNames(t *testing.T) {
	f := plant(t, nil)
	s := f.x.S
	r := f.repo("lake", "sha1", "README.md", "# Lake\n", "docs/main", "text\n")
	f.repo("sea", "sha1", "README.md", "# Sea\n")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ada := f.enter("ada")
	leads := func(from, to string) {
		t.Helper()
		a, err := ada.c.Get(f.url + from)
		must(err)
		a.Body.Close()
		if a.StatusCode/100 != 3 || a.Header.Get("Location") != to {
			t.Errorf("%s gave %d and leads to %q, not %q", from, a.StatusCode, a.Header.Get("Location"), to)
		}
	}

	// Branches, also when git can't have both names at once.
	testkit.Put(t, s, f.ctx, r, "x", "main", "X", "x.txt", "x\n")
	must(s.SaveRuleset(f.ctx, &core.Ruleset{RepoID: r.ID, Name: "Main", Target: "branch", Enforcement: "active", Conditions: db.J[core.Cond]{V: core.Cond{RefName: &core.CondNames{Include: []string{"refs/heads/main"}, Exclude: []string{}}}}, Rules: db.J[[]core.Rule]{V: []core.Rule{{Type: "deletion"}}}}))
	ada.see("/ada/lake/branches", "New branch")
	ada.send("/ada/lake/branches/rename", "name", "x", "to", "x/y")
	leads("/ada/lake/blob/x/x.txt", "/ada/lake/blob/x/y/x.txt")
	ada.send("/ada/lake/branches/rename", "name", "x/y", "to", "x")
	ada.see("/ada/lake/blob/x/x.txt")
	ada.refuse("/ada/lake/branches", "There is x already", "name", "x/z", "from", "main")
	ada.refuse("/ada/lake/branches/rename", "There is x already", "name", "main", "to", "x/main")
	ada.refuse("/ada/lake/branches/rename", "already exists", "name", "x", "to", "main")
	ada.send("/ada/lake/branches/rename", "name", "main", "to", "trunk/漢")
	leads("/ada/lake/blob/main/docs/main?plain=1", "/ada/lake/blob/trunk/%E6%BC%A2/docs/main?plain=1")
	ada.see("/ada/lake", "trunk/漢")
	f.want("the old name in the API", f.call("", "GET", "/api/v3/repos/ada/lake/branches/main", nil), 200, `"name":"trunk/漢"`)
	if !s.Protected(f.ctx, f.at("ada", "lake"), "trunk/漢") {
		t.Error("the rule stayed with the old name")
	}
	bo, bctx := testkit.User(t, s, "bo")
	in, err := s.SetCollaborator(f.ctx, r, bo, core.Write)
	must(err)
	must(s.AnswerRepoInvite(bctx, in.ID, true))
	bob := f.enter("bo")
	bob.refuse("/ada/lake/branches/rename", "Only administrators", "name", "trunk/漢", "to", "mine")
	bob.send("/ada/lake/branches/rename", "name", "x", "to", "mine")
	bob.see("/ada/lake/branches?q=nothing", "No branch has")

	// Issues that went to another repository.
	r = f.at("ada", "lake")
	_, err = s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Leak: it's raining, 漢!"})
	must(err)
	ada.see("/ada/lake/issues/1", `value="1-leak-it-s-raining-漢"`)
	ada.send("/ada/lake/issues/1/branch", "name", "1-leak", "from", "mine")
	ada.see("/ada/lake/issues/1", "/tree/1-leak")
	ada.send("/ada/lake/branches/rename", "name", "1-leak", "to", "leak")
	ada.see("/ada/lake/issues/1", "/tree/leak")
	ada.send("/ada/lake/branches/delete", "name", "leak")
	ada.see("/ada/lake/issues/1", "No branch or pull request yet")
	ada.send("/ada/lake/issues/1/transfer", "to", "sea")
	leads("/ada/lake/issues/1", "/ada/sea/issues/1")
	f.want("the old number in the API", f.call("", "GET", "/api/v3/repos/ada/lake/issues/1/comments?per_page=5", nil), 200, "[]")
	f.want("the old number in the API", f.call("", "GET", "/api/v3/repos/ada/lake/issues/1", nil), 200, `"title":"Leak: it's raining`, "ada/sea/issues/1")
	f.want("a number that nothing had", f.call("", "GET", "/api/v3/repos/ada/lake/issues/9", nil), 404)

	// What waits for what reads the same everywhere.
	first, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "First"})
	must(err)
	then, err := s.CreateIssue(f.ctx, r, core.NewIssue{Title: "Then"})
	must(err)
	ada.send(fmt.Sprintf("/ada/lake/issues/%d/link", then.Number), "kind", "blocked", "issue", fmt.Sprint(first.Number))
	order := func(i, o *core.Issue, words string) {
		t.Helper()
		_, side, _ := strings.Cut(ada.see(fmt.Sprintf("/ada/lake/issues/%d", i.Number)), "<h2>Relationships")
		if side, _, _ = strings.Cut(side, "</section>"); !strings.Contains(side, words+"</p>") || !strings.Contains(side, o.Title) {
			t.Errorf("%s doesn't say %s: %s", i.Title, words, side)
		}
	}
	order(then, first, "Blocked by")
	order(first, then, "Blocking")
	f.want("GraphQL", f.call(f.key(f.u, "repo"), "POST", "/api/graphql", []byte(fmt.Sprintf(`{"query":"{repository(owner:\"ada\",name:\"lake\"){issue(number:%d){blockedBy(first:5){nodes{title}} blocking(first:5){nodes{title}}}}}"}`, then.Number))), 200, `"blockedBy":{"nodes":[{"title":"First"}]}`, `"blocking":{"nodes":[]}`)
	ada.send(fmt.Sprintf("/ada/lake/issues/%d/link", then.Number), "kind", "blocked", "issue", fmt.Sprintf("ada/lake#%d", first.Number), "remove", "1")
	if strings.Contains(ada.see(fmt.Sprintf("/ada/lake/issues/%d", then.Number)), "Blocked by</p>") {
		t.Error("the link is still there")
	}

	// An organization, whose own log says who renamed it.
	_, err = s.CreateOrg(f.ctx, "harbour", "Harbour", "")
	must(err)
	ada.send("/orgs/harbour/settings/rename", "login", "port")
	leads("/harbour", "/port")
	ada.see("/orgs/port/settings/log", "org.rename")
}

// Throwing a review away sends nothing, and the buttons for the branch of a
// pull request do what they say or tell why not.
func TestReviewAndBranch(t *testing.T) {
	f := plant(t, nil)
	s := f.x.S
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	bo, bctx := testkit.User(t, s, "bo")
	in, err := s.SetCollaborator(f.ctx, r, bo, core.Write)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerRepoInvite(bctx, in.ID, true); err != nil {
		t.Fatal(err)
	}
	pull := func(branch, base string) *core.Pull {
		t.Helper()
		testkit.Put(t, s, bctx, r, branch, "main", "Add "+branch, branch+".txt", "one\ntwo\n")
		x, err := s.CreatePull(bctx, r, core.NewPull{NewIssue: core.NewIssue{Title: "Add " + branch}, Head: branch, Base: base})
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	x := pull("side", "main")
	ada, bob := f.enter("ada"), f.enter("bo")
	at := fmt.Sprintf("/ada/lake/pull/%d", x.Issue.Number)
	line := []string{"path", "side.txt", "side", "RIGHT", "line", "1", "do", "review", "body"}
	ada.send(at+"/line", append(line, "Never mind")...)
	// As a browser sends the form: with the choice that is ticked by default.
	ada.see(at+"/files", `name="do" value="discard"`)
	ada.send(at+"/review", "body", "", "event", "COMMENT", "do", "discard")
	if n, err := s.DB.Int(f.ctx, "SELECT COUNT(*) FROM reviews WHERE issue_id=?", x.IssueID); err != nil || n != 0 {
		t.Errorf("%d reviews are left of the one that was thrown away: %v", n, err)
	}
	if strings.Contains(bob.see(at), "Never mind") {
		t.Error("the comment was sent")
	}
	bob.see(at, "1 participant<")
	ada.send(at+"/review", "body", "", "event", "APPROVE")
	bob.see(at, "2 participants<") // who says it without words counts too
	ada.send(at+"/review", "body", "Fine", "event", "APPROVE")
	bob.see(at, "<h3>Approved</h3>")

	bob.send(at+"/merge", "method", "merge")
	other := pull("other", "side")
	bob.refuse(at+"/delete-branch", "Another open pull request goes into side")
	bob.send(fmt.Sprintf("/ada/lake/pull/%d/comment", other.Issue.Number), "do", "close")
	bob.send(at + "/delete-branch")
	bob.see(at, "was deleted", "Restore branch")
	bob.send(at + "/restore-branch")
	bob.see(at, "Delete branch")
	bob.send(at + "/delete-branch")
	bob.see(at, "Restore branch")
	bob.refuse(at+"/delete-branch", "is gone already")
	testkit.Put(t, s, bctx, r, "side", "main", "Something else", "else.txt", "x\n")
	bob.see(at, "Restore branch")

	// Advisories take IDs in the forms that they have.
	new := "/ada/lake/security/advisories/new"
	ada.refuse(new, "CVSS vector", "summary", "Leak", "cvss", "high")
	ada.refuse(new, "ID of a CVE", "summary", "Leak", "cve", "2026-1")
	ada.refuse(new, "ID of a weakness", "summary", "Leak", "cwes", "CWE-79, leaks")
	ada.see(ada.send(new, "summary", "Leak", "cvss", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "cve", "cve-2026-12345", "cwes", "cwe-79"), "CVE-2026-12345", "CWE-79")
}

// Pull requests that build on each other become a stack with a button, and the
// branches that the merge queue makes for itself stay out of the lists.
func TestStackAndQueueOnPages(t *testing.T) {
	f := plant(t, nil)
	s, ada := f.x.S, f.enter("ada")
	r := f.repo("lake", "sha1", "README.md", "# Lake\n")
	from := "main"
	for _, b := range []string{"one", "two", "three"} {
		testkit.Put(t, s, f.ctx, r, b, from, "Add "+b, b, b+"\n")
		if _, err := s.CreatePull(f.ctx, r, core.NewPull{NewIssue: core.NewIssue{Title: "Step " + b}, Head: b, Base: from}); err != nil {
			t.Fatal(err)
		}
		from = b
	}
	if strings.Contains(ada.see("/ada/lake/pull/1"), "a stack") {
		t.Error("the first one builds on nothing")
	}
	ada.see("/ada/lake/pull/3", "Create a stack of 3")
	ada.see("/ada/lake/pull/2", "Create a stack of 2")
	ada.send("/ada/lake/pull/2/stack", "do", "stack")
	ada.see("/ada/lake/pull/1", "Stack of 2", "Step two")
	ada.see("/ada/lake/pull/3", "Add to stack")
	ada.send("/ada/lake/pull/3/stack", "do", "stack")
	ada.see("/ada/lake/pull/2", "Stack of 3")
	ada.refuse("/ada/lake/pull/1/stack", "go into the branch of another", "do", "stack")
	if strings.Contains((&person{f, browser()}).see("/ada/lake/pull/2"), "Dissolve stack") {
		t.Error("strangers get the buttons")
	}

	id, err := s.Git(r).Branch("one")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Git(r).UpdateRef(f.ctx, "refs/heads/merge-queue/main/pr-1-"+id, id, "", "test"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/ada/lake", "/ada/lake/branches", "/ada/lake/compare", "/ada/lake/settings/branches"} {
		if strings.Contains(ada.see(p), "merge-queue/main") {
			t.Errorf("%s shows a branch of the queue", p)
		}
	}
	if x := ada.see("/ada/lake/activity?actor=nobody-here"); !strings.Contains(x, "Nothing here") {
		t.Error("the activity of nobody is everybody's")
	}
}
