package api

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type client struct {
	t     testing.TB
	h     http.Handler
	token string
	o     *openapi
	last  http.Header
	seen  map[string]bool
	bad   []string
}

var reParam = regexp.MustCompile(`\{[^}]*\}`)

func shape(p string) string { return reParam.ReplaceAllString(p, "{}") }

func (c *client) do(method, path string, body any, headers ...string) (int, any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		if s, ok := body.(string); ok {
			b = []byte(s)
		}
		r = strings.NewReader(string(b))
	}
	q := httptest.NewRequest(method, path, r)
	if c.token != "" {
		q.Header.Set("Authorization", "Bearer "+c.token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		q.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, q)
	c.last = w.Header()
	var v any
	if strings.Contains(w.Header().Get("Content-Type"), "json") {
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			c.t.Errorf("%s %s: bad JSON: %v", method, path, err)
		}
	} else {
		v = w.Body.String()
	}
	return w.Code, v
}

// must sends a request, checks the status, and holds the answer against the
// published description when there is one.
func (c *client) must(code int, method, path string, body any) any {
	c.t.Helper()
	got, v := c.do(method, path, body)
	if got != code {
		c.t.Fatalf("%s %s: got %d, want %d: %v", method, path, got, code, v)
	}
	c.hold(method, path, got, v)
	return v
}

func (c *client) hold(method, path string, code int, v any) {
	if c.o == nil {
		return
	}
	path, _, _ = strings.Cut(path, "?")
	op, at := c.find(method, path)
	if op == nil {
		return
	}
	c.seen[method+" "+at] = true
	s, ok := c.o.response(op, code)
	if !ok {
		c.bad = append(c.bad, fmt.Sprintf("%s %s: status %d isn't described", method, at, code))
		return
	}
	for _, e := range c.o.check(s, v, "", 0) {
		c.bad = append(c.bad, fmt.Sprintf("%s %s %d %s", method, at, code, e))
	}
}

// find looks an address up in the description, preferring literal parts.
func (c *client) find(method, path string) (M, string) {
	have := strings.Split(path, "/")
	best, score := "", -1
	for p, ops := range c.o.paths {
		if ops[strings.ToLower(method)] == nil {
			continue
		}
		want := strings.Split(p, "/")
		if len(want) > len(have) || len(want) < len(have) && !strings.HasPrefix(want[len(want)-1], "{") {
			continue
		}
		n, ok := 0, true
		for i, w := range want {
			if strings.HasPrefix(w, "{") {
				continue
			}
			if w != have[i] {
				ok = false
				break
			}
			n++
		}
		if ok && (n > score || n == score && len(want) > strings.Count(best, "/")+1) {
			best, score = p, n
		}
	}
	if best == "" {
		return nil, ""
	}
	return c.o.paths[best][strings.ToLower(method)].(M), best
}

func sshKey(t testing.TB) string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(k))
}

func jwt(t testing.TB, key string, id int64) string {
	b, _ := pem.Decode([]byte(key))
	k, err := x509.ParsePKCS1PrivateKey(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	e := base64.RawURLEncoding.EncodeToString
	s := e([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + e([]byte(fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":"%d"}`, time.Now().Unix()-10, time.Now().Unix()+300, id)))
	sum := sha256.Sum256([]byte(s))
	sig, err := rsa.SignPKCS1v15(nil, k, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return s + "." + e(sig)
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func num(v any, k string) string { return fmt.Sprintf("%.0f", v.(M)[k].(float64)) }

func TestConformance(t *testing.T) {
	for _, f := range []string{"sha1", "sha256"} {
		t.Run(f, func(t *testing.T) { conformance(t, f) })
	}
}

func conformance(t *testing.T, format string) {
	o := loadOpenAPI(t)
	s := testkit.Service(t)
	a := New(s)
	ada, _ := testkit.User(t, s, "ada")
	bob, _ := testkit.User(t, s, "bob")
	carl, _ := testkit.User(t, s, "carl")
	testkit.User(t, s, "dora")
	c := &client{t: t, h: a, token: testkit.Token(t, s, ada), o: o, seen: map[string]bool{}}
	b := &client{t: t, h: a, token: testkit.Token(t, s, bob), o: o, seen: c.seen}

	c.must(201, "POST", "/admin/organizations", M{"login": "acme", "profile_name": "Acme", "admin": "ada"})
	c.must(200, "PATCH", "/orgs/acme", M{"description": "We make things", "default_repository_permission": "read"})
	c.must(200, "PUT", "/orgs/acme/memberships/bob", M{"role": "member"})
	c.must(200, "GET", "/orgs/acme/invitations", nil)
	b.must(200, "PATCH", "/user/memberships/orgs/acme", M{"state": "active"})
	team := c.must(201, "POST", "/orgs/acme/teams", M{"name": "Core Team", "privacy": "closed", "description": "The core"})
	c.must(200, "PUT", "/orgs/acme/teams/core-team/memberships/bob", M{"role": "maintainer"})

	c.must(201, "POST", "/user/repos", M{"name": "duck", "description": "A duck", "auto_init": true, "hash_algorithm": format, "license_template": "mit", "gitignore_template": "Go"})
	c.must(201, "POST", "/orgs/acme/repos", M{"name": "boat", "private": true, "auto_init": true, "hash_algorithm": format})
	c.must(204, "PUT", "/orgs/acme/teams/core-team/repos/acme/boat", M{"permission": "push"})
	R := "/repos/ada/duck"
	c.must(200, "PATCH", R, M{"homepage": "https://example.com", "allow_auto_merge": true, "has_discussions": true})
	c.must(200, "PUT", R+"/topics", M{"names": []string{"birds", "go"}})
	put := c.must(201, "PUT", R+"/contents/main.go", M{"message": "Add main", "content": base64.StdEncoding.EncodeToString([]byte("package main\n\nfunc main() {\n}\n"))}).(M)
	sha := put["commit"].(M)["sha"].(string)
	c.must(200, "PUT", R+"/contents/main.go", M{"message": "Change main", "content": base64.StdEncoding.EncodeToString([]byte("package main\n\nfunc main() {\n\tprintln(1)\n}\n")), "sha": put["content"].(M)["sha"]})
	c.must(201, "POST", R+"/git/refs", M{"ref": "refs/heads/feature", "sha": sha})
	c.must(201, "PUT", R+"/contents/docs/a.md", M{"message": "Add docs", "content": "aGVsbG8K", "branch": "feature"})
	c.must(201, "PUT", R+"/contents/.github/CODEOWNERS", M{"message": "Owners", "content": base64.StdEncoding.EncodeToString([]byte("* @bob\n* @nobody\n"))})
	c.must(201, "POST", R+"/git/blobs", M{"content": "hi", "encoding": "utf-8"})
	tree := c.must(201, "POST", R+"/git/trees", M{"tree": []M{{"path": "x.txt", "mode": "100644", "type": "blob", "content": "x"}}}).(M)
	gc := c.must(201, "POST", R+"/git/commits", M{"message": "Loose", "tree": tree["sha"], "parents": []string{sha}}).(M)
	c.must(201, "POST", R+"/git/refs", M{"ref": "refs/heads/loose", "sha": gc["sha"]})
	c.must(200, "PATCH", R+"/git/refs/heads/loose", M{"sha": sha, "force": true})
	c.must(204, "DELETE", R+"/git/refs/heads/loose", nil)
	tag := c.must(201, "POST", R+"/git/tags", M{"tag": "v0", "message": "zero", "object": sha, "type": "commit"}).(M)
	c.must(201, "POST", R+"/git/refs", M{"ref": "refs/tags/v0", "sha": tag["sha"]})

	c.must(201, "POST", R+"/labels", M{"name": "shiny", "color": "ff00aa", "description": "Shines"})
	c.must(200, "PATCH", R+"/labels/shiny", M{"new_name": "glossy"})
	c.must(201, "POST", R+"/milestones", M{"title": "First", "due_on": "2027-01-01T00:00:00Z"})
	c.must(200, "PATCH", R+"/milestones/1", M{"description": "The first"})
	c.must(201, "PUT", R+"/collaborators/bob", M{"permission": "push"})
	inv := b.must(200, "GET", "/user/repository_invitations", nil).([]any)
	b.must(204, "PATCH", "/user/repository_invitations/"+num(inv[0], "id"), nil)
	is := c.must(201, "POST", R+"/issues", M{"title": "It quacks", "body": "Loud @bob", "labels": []string{"glossy"}, "assignees": []string{"bob"}, "milestone": 1}).(M)
	is2 := b.must(201, "POST", R+"/issues", M{"title": "It swims", "body": "See #1"}).(M)
	c.must(200, "PATCH", R+"/issues/1", M{"title": "It quacks loudly", "state": "closed", "state_reason": "completed"})
	c.must(200, "PATCH", R+"/issues/1", M{"state": "open"})
	cm := b.must(201, "POST", R+"/issues/1/comments", M{"body": "Indeed"}).(M)
	b.must(200, "PATCH", R+"/issues/comments/"+num(cm, "id"), M{"body": "Indeed!"})
	c.must(201, "POST", R+"/issues/comments/"+num(cm, "id")+"/reactions", M{"content": "heart"})
	c.must(201, "POST", R+"/issues/1/reactions", M{"content": "+1"})
	c.must(200, "POST", R+"/issues/1/labels", M{"labels": []string{"bug"}})
	c.must(200, "PUT", R+"/issues/1/labels", M{"labels": []string{"bug", "glossy"}})
	c.must(200, "DELETE", R+"/issues/1/labels/bug", nil)
	c.must(201, "POST", R+"/issues/1/assignees", M{"assignees": []string{"ada"}})
	c.must(200, "DELETE", R+"/issues/1/assignees", M{"assignees": []string{"ada"}})
	c.must(204, "PUT", R+"/issues/2/lock", M{"lock_reason": "too heated"})
	c.must(204, "DELETE", R+"/issues/2/lock", nil)
	c.must(201, "POST", R+"/issues/1/sub_issues", M{"sub_issue_id": is2["id"]})
	is3 := c.must(201, "POST", R+"/issues", M{"title": "Third"}).(M)
	c.must(201, "POST", R+"/issues/1/dependencies/blocked_by", M{"issue_id": is3["id"]})
	c.must(200, "DELETE", R+"/issues/1/dependencies/blocked_by/"+num(is3, "id"), nil)
	c.must(201, "POST", R+"/issues/1/dependencies/blocked_by", M{"issue_id": is3["id"]})
	_ = is

	pr := c.must(201, "POST", R+"/pulls", M{"title": "Docs", "body": "Closes #3", "head": "feature", "base": "main"}).(M)
	c.must(200, "PATCH", R+"/pulls/4", M{"title": "Docs please"})
	c.must(201, "POST", R+"/pulls/4/requested_reviewers", M{"reviewers": []string{"bob"}})
	head := pr["head"].(M)["sha"].(string)
	lc := b.must(201, "POST", R+"/pulls/4/comments", M{"body": "Nice", "commit_id": head, "path": "docs/a.md", "line": 1, "side": "RIGHT"}).(M)
	c.must(201, "POST", R+"/pulls/4/comments/"+num(lc, "id")+"/replies", M{"body": "Thanks"})
	c.must(200, "PATCH", R+"/pulls/comments/"+num(c.must(201, "POST", R+"/pulls/4/comments", M{"body": "x", "in_reply_to": lc["id"]}), "id"), M{"body": "y"})
	rv := b.must(200, "POST", R+"/pulls/4/reviews", M{"body": "Looks good", "event": "APPROVE"}).(M)
	b.must(200, "PUT", R+"/pulls/4/reviews/"+num(rv, "id"), M{"body": "Looks very good"})
	c.must(201, "POST", R+"/statuses/"+head, M{"state": "success", "context": "lint", "description": "ok", "target_url": "https://example.com"})
	cr := c.must(201, "POST", R+"/check-runs", M{"name": "test", "head_sha": head, "status": "completed", "conclusion": "success", "output": M{"title": "ok", "summary": "fine", "annotations": []M{{"path": "docs/a.md", "start_line": 1, "end_line": 1, "annotation_level": "notice", "message": "hm"}}}}).(M)
	c.must(200, "PATCH", R+"/check-runs/"+num(cr, "id"), M{"output": M{"title": "ok", "summary": "finer"}})
	c.must(200, "PUT", R+"/branches/main/protection", M{"required_status_checks": M{"strict": false, "contexts": []string{"lint"}}, "enforce_admins": true, "required_pull_request_reviews": M{"required_approving_review_count": 1}, "restrictions": nil})
	rs := c.must(201, "POST", R+"/rulesets", M{"name": "tags", "target": "tag", "enforcement": "active", "conditions": M{"ref_name": M{"include": []string{"refs/tags/v*"}, "exclude": []string{}}}, "rules": []M{{"type": "deletion"}}}).(M)
	c.must(200, "PUT", R+"/rulesets/"+num(rs, "id"), M{"name": "Tags"})
	c.must(200, "PUT", R+"/pulls/4/merge", M{"merge_method": "squash"})

	rel := c.must(201, "POST", R+"/releases", M{"tag_name": "v1", "name": "One", "body": "First", "generate_release_notes": true}).(M)
	c.must(200, "POST", R+"/releases/generate-notes", M{"tag_name": "v2"})
	c.must(200, "PATCH", R+"/releases/"+num(rel, "id"), M{"body": "Changed"})
	as := c.must(201, "POST", R+"/releases/"+num(rel, "id")+"/assets?name=a.txt", "hello").(M)
	c.must(200, "PATCH", R+"/releases/assets/"+num(as, "id"), M{"label": "A"})
	h := c.must(201, "POST", R+"/hooks", M{"config": M{"url": "http://127.0.0.1:9/x", "content_type": "json", "secret": "s"}, "events": []string{"push"}}).(M)
	c.must(200, "PATCH", R+"/hooks/"+num(h, "id"), M{"add_events": []string{"issues"}})
	oh := c.must(201, "POST", "/orgs/acme/hooks", M{"name": "web", "config": M{"url": "http://127.0.0.1:9/x"}}).(M)
	k := c.must(201, "POST", R+"/keys", M{"title": "deploy", "key": sshKey(t), "read_only": true}).(M)
	uk := c.must(201, "POST", "/user/keys", M{"title": "laptop", "key": sshKey(t)}).(M)
	c.must(201, "POST", R+"/autolinks", M{"key_prefix": "TICKET-", "url_template": "https://example.com/<num>"})
	c.must(200, "PUT", R+"/environments/production", M{"wait_timer": 5, "reviewers": []M{{"type": "User", "id": bob.ID}}, "deployment_branch_policy": M{"protected_branches": false, "custom_branch_policies": true}})
	c.must(200, "POST", R+"/environments/production/deployment-branch-policies", M{"name": "release/*"})
	dp := c.must(201, "POST", R+"/deployments", M{"ref": "main", "required_contexts": []string{}, "auto_merge": false}).(M)
	c.must(201, "POST", R+"/deployments/"+num(dp, "id")+"/statuses", M{"state": "success", "environment_url": "https://example.com"})
	g := c.must(201, "POST", "/gists", M{"description": "A snippet", "public": true, "files": M{"a.py": M{"content": "print(1)"}}}).(M)
	spam := b.must(201, "POST", "/gists/"+g["id"].(string)+"/comments", M{"body": "spam"}).(M)
	c.must(204, "DELETE", "/gists/"+g["id"].(string)+"/comments/"+num(spam, "id"), nil)
	gc2 := b.must(201, "POST", "/gists/"+g["id"].(string)+"/comments", M{"body": "ok"}).(M)
	b.must(201, "POST", "/gists/"+g["id"].(string)+"/forks", nil)
	c.must(200, "PATCH", "/gists/"+g["id"].(string), M{"files": M{"b.txt": M{"content": "more"}}})
	c.must(204, "PUT", "/gists/"+g["id"].(string)+"/star", nil)
	b.must(202, "POST", R+"/forks", M{})
	b.must(204, "PUT", "/user/starred/ada/duck", nil)
	c.must(204, "PUT", "/user/following/bob", nil)
	c.must(200, "PUT", R+"/subscription", M{"subscribed": true})
	c.must(201, "POST", R+"/commits/"+sha+"/comments", M{"body": "Here", "path": "main.go", "position": 1})
	adv := c.must(201, "POST", R+"/security-advisories", M{"summary": "Bad duck", "description": "It bites", "severity": "high", "vulnerabilities": []M{{"package": M{"ecosystem": "go", "name": "duck"}, "vulnerable_version_range": "< 1"}}}).(M)
	c.must(200, "PATCH", "/orgs/acme/properties/schema", M{"properties": []M{{"property_name": "tier", "value_type": "single_select", "allowed_values": []string{"a", "b"}}}})
	c.must(204, "PATCH", "/orgs/acme/properties/values", M{"repository_names": []string{"boat"}, "properties": []M{{"property_name": "tier", "value": "a"}}})
	ors := c.must(201, "POST", "/orgs/acme/rulesets", M{"name": "all", "target": "branch", "enforcement": "disabled", "conditions": M{"ref_name": M{"include": []string{"~ALL"}, "exclude": []string{}}, "repository_name": M{"include": []string{"~ALL"}, "exclude": []string{}}}, "rules": []M{{"type": "deletion"}}}).(M)
	fld := c.must(200, "POST", "/orgs/acme/issue-fields", M{"name": "Priority", "data_type": "single_select", "options": []M{{"name": "High", "color": "red", "priority": 1}}}).(M)
	ty := c.must(200, "POST", "/orgs/acme/issue-types", M{"name": "Epic", "is_enabled": true}).(M)
	c.must(201, "POST", "/repos/acme/boat/issues", M{"title": "Leak", "type": "Epic"})
	c.must(200, "POST", "/repos/acme/boat/issues/1/issue-field-values", M{"issue_field_values": []M{{"field_id": fld["id"], "value": "High"}}})
	ctx := core.As(t.Context(), ada)
	p, err := s.CreateProject(ctx, ada, "Plan")
	if err != nil {
		t.Fatal(err)
	}
	c.must(201, "POST", "/users/ada/projectsV2/1/items", M{"type": "Issue", "id": is["id"]})
	it := c.must(201, "POST", fmt.Sprintf("/user/%d/projectsV2/1/drafts", ada.ID), M{"title": "Draft"}).(M)
	pf, _ := s.ProjectFields(ctx, p.ID)
	op, err := s.CreateProject(ctx, must(s.Org(ctx, "acme"))(t), "Org plan")
	if err != nil {
		t.Fatal(err)
	}
	opf, _ := s.ProjectFields(ctx, op.ID)
	oit := c.must(201, "POST", "/orgs/acme/projectsV2/1/drafts", M{"title": "Draft"}).(M)
	size := c.must(201, "POST", "/orgs/acme/projectsV2/1/fields", M{"name": "Size", "data_type": "number"}).(M)
	c.must(201, "POST", "/orgs/acme/projectsV2/1/views", M{"name": "Board", "layout": "board"})
	c.must(200, "PATCH", "/orgs/acme/projectsV2/1/items/"+num(oit, "id"), M{"fields": []M{{"id": size["id"], "value": 3}}})
	c.must(201, "POST", "/orgs/acme/invitations", M{"invitee_id": carl.ID, "role": "direct_member"})
	oinv := c.must(200, "GET", "/orgs/acme/invitations", nil).([]any)[0]
	c.must(204, "PUT", "/orgs/acme/public_members/ada", nil)
	c.must(200, "GET", "/gitignore/templates/Go", nil)
	c.must(200, "GET", R+"/git/ref/heads/main", nil)
	c.must(200, "GET", R+"/issues/2/parent", nil)
	c.must(204, "GET", "/user/following/bob", nil)
	c.must(204, "PUT", "/orgs/acme/blocks/dora", nil)
	c.must(204, "GET", "/orgs/acme/blocks/dora", nil)
	c.must(204, "PUT", "/user/blocks/dora", nil)
	c.must(204, "PUT", "/user/starred/ada/duck", nil)
	sk := c.must(201, "POST", "/user/ssh_signing_keys", M{"title": "sign", "key": sshKey(t)}).(M)
	top := c.must(200, "GET", R+"/git/ref/heads/main", nil).(M)["object"].(M)["sha"]
	for _, x := range [][2]string{{"one", "main"}, {"two", "one"}, {"three", "two"}} {
		if x[1] != "main" {
			top = c.must(200, "GET", R+"/git/ref/heads/"+x[1], nil).(M)["object"].(M)["sha"]
		}
		c.must(201, "POST", R+"/git/refs", M{"ref": "refs/heads/" + x[0], "sha": top})
		c.must(201, "PUT", R+"/contents/"+x[0]+".md", M{"message": "Add " + x[0], "content": "aGVsbG8K", "branch": x[0]})
		c.must(201, "POST", R+"/pulls", M{"title": "Add " + x[0], "head": x[0], "base": x[1]})
	}
	c.must(201, "POST", R+"/stacks", M{"pull_requests": []int{5, 6}})
	c.must(200, "POST", R+"/stacks/1/add", M{"pull_requests": []int{7}})
	c.must(204, "DELETE", R+"/branches/main/protection", nil)
	ma := c.must(202, "PUT", R+"/pulls/5/merge-async", M{}).(M)
	c.must(200, "PUT", R+"/branches/main/protection", M{"required_status_checks": M{"strict": false, "contexts": []string{"lint"}}, "enforce_admins": true, "required_pull_request_reviews": M{"required_approving_review_count": 1, "dismissal_restrictions": M{"users": []string{"bob"}}}, "restrictions": M{"users": []string{"bob"}, "teams": []string{}, "apps": []string{}}})
	app := &core.App{Kind: core.AppInstallable, Name: "Robo", Website: "https://example.com", Public: true, Permissions: core.Perms{V: map[string]string{"contents": "write", "metadata": "read", "issues": "write"}}, Events: core.Strings{V: []string{"push"}}}
	if err := s.CreateApp(ctx, ada, app); err != nil {
		t.Fatal(err)
	}
	key := must(s.NewAppKey(ctx, app))(t)
	inst := must(s.Install(ctx, app, ada, nil))(t)
	if err := s.SaveHook(ctx, &core.Hook{AppID: app.ID, URL: "http://127.0.0.1:9/app"}); err != nil {
		t.Fatal(err)
	}
	j := &client{t: t, h: a, token: jwt(t, key, app.ID), o: o, seen: c.seen}
	it2 := j.must(201, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), M{"repositories": []string{"duck"}, "permissions": M{"contents": "read"}}).(M)
	j.must(201, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), M{})
	c.must(200, "GET", R+"/pulls/5/merge-async/"+ma["details"].(M)["uuid"].(string), nil)
	in := &client{t: t, h: a, token: it2["token"].(string), o: o, seen: c.seen}
	in.must(200, "GET", "/installation/repositories", nil)
	in.must(200, "GET", R+"/contents/main.go", nil)
	in.must(403, "POST", R+"/issues", M{"title": "no"})
	c.bad = append(c.bad, in.bad...)
	s.Drain(t.Context())

	thread := c.must(200, "GET", "/notifications?all=true", nil).([]any)[0].(M)["id"].(string)

	// Every GET that is described and served.
	fill := map[string]string{"owner": "ada", "repo": "duck", "org": "acme", "username": "ada", "issue_number": "1", "pull_number": "4", "comment_id": num(cm, "id"), "team_slug": "core-team", "team_id": num(team, "id"), "ref": "main", "branch": "main", "basehead": "main...feature", "commit_sha": sha, "sha": head,
		"file_sha": put["content"].(M)["sha"].(string), "tree_sha": tree["sha"].(string), "tag_sha": tag["sha"].(string), "path": "main.go", "dir": "", "name": "glossy", "milestone_number": "1", "assignee": "bob", "event_id": "1", "key_id": num(uk, "id"), "hook_id": num(h, "id"), "release_id": num(rel, "id"), "asset_id": num(as, "id"), "tag": "v1", "gist_id": g["id"].(string),
		"account_id": fmt.Sprint(ada.ID), "review_id": num(rv, "id"), "ruleset_id": num(rs, "id"), "check_run_id": num(cr, "id"), "check_suite_id": num(cr["check_suite"], "id"), "deployment_id": num(dp, "id"), "status_id": "1", "environment_name": "production", "branch_policy_id": "1", "ghsa_id": adv["ghsa_id"].(string), "autolink_id": "1", "license": "mit", "key": "citizen_code_of_conduct", "target_user": "bob", "thread_id": thread, "uuid": ma["details"].(M)["uuid"].(string), "stack_number": "1", "installation_id": fmt.Sprint(inst.ID), "app_slug": "robo", "ssh_signing_key_id": num(sk, "id"), "invitation_id": num(oinv, "id"), "custom_property_name": "tier", "project_number": "1", "field_id": fmt.Sprint(pf[0].ID), "item_id": num(it, "id"), "view_number": "1", "user_id": fmt.Sprint(ada.ID), "protection": ""}
	special := map[string]string{
		"/repos/{owner}/{repo}/pulls/comments/{comment_id}": num(lc, "id"), "/repos/{owner}/{repo}/pulls/comments/{comment_id}/reactions": num(lc, "id"), "/gists/{gist_id}/comments/{comment_id}": num(gc2, "id"), "/repos/{owner}/{repo}/comments/{comment_id}": "0", "/repos/{owner}/{repo}/comments/{comment_id}/reactions": "0", "/repos/{owner}/{repo}/keys/{key_id}": num(k, "id"),
		"/orgs/{org}/rulesets/{ruleset_id}": num(ors, "id"), "/orgs/{org}/hooks/{hook_id}": num(oh, "id"), "/orgs/{org}/hooks/{hook_id}/config": num(oh, "id"), "/orgs/{org}/hooks/{hook_id}/deliveries": num(oh, "id")}
	_ = ty
	if l := c.must(200, "GET", R+"/commits/"+sha+"/comments", nil).([]any); len(l) == 1 {
		for _, x := range []string{"/repos/{owner}/{repo}/comments/{comment_id}", "/repos/{owner}/{repo}/comments/{comment_id}/reactions"} {
			special[x] = num(l[0], "id")
		}
	}
	for k, v := range map[string]string{"{field_id}": fmt.Sprint(opf[0].ID), "{item_id}": num(oit, "id")} {
		special["/orgs/{org}/projectsV2/{project_number}/"+map[string]string{"{field_id}": "fields/", "{item_id}": "items/"}[k]+k] = v
	}
	if o == nil {
		t.Log("set FORGE_OPENAPI to a description of the API to hold the answers against it")
		return
	}
	described := map[string]bool{}
	for p, ops := range o.paths {
		for m := range ops {
			described[strings.ToUpper(m)+" "+shape(p)] = true
		}
	}
	routes := a.Routes()
	slices.Sort(routes)
	n, extra := 0, []string{}
	var odd []string
	for _, r := range routes {
		m, p, _ := strings.Cut(r, " ")
		p = strings.ReplaceAll(p, "*}", "}")
		if !described[m+" "+shape(p)] {
			extra = append(extra, r)
			continue
		}
		n++
		if m != "GET" {
			continue
		}
		u := reParam.ReplaceAllStringFunc(p, func(k string) string {
			if v, ok := special[p]; ok && !slices.Contains([]string{"{owner}", "{repo}", "{org}", "{gist_id}", "{project_number}"}, k) {
				return v
			}
			return fill[strings.Trim(k, "{}")]
		})
		if strings.HasPrefix(p, "/search/") {
			u += "?q=duck&repository_id=1"
		}
		k := c
		if strings.HasPrefix(p, "/app/") || p == "/app" || strings.HasSuffix(p, "/installation") {
			k = j
		}
		code, v := k.do("GET", u, nil)
		if code >= 400 {
			if c.seen[r] || strings.Contains(u, "//") || strings.HasSuffix(u, "/") {
				continue
			}
			odd = append(odd, fmt.Sprintf("%d GET %s %v", code, u, v.(M)["message"]))
			continue
		}
		c.hold("GET", u, code, v)
	}
	c.bad = append(append(c.bad, b.bad...), j.bad...)
	slices.Sort(c.bad)
	c.bad = slices.Compact(c.bad)
	t.Logf("%d described operations are served, %d were called, %d are extra: %s", n, len(c.seen), len(extra), strings.Join(extra, "; "))
	for _, x := range odd {
		t.Log("not found: " + x)
	}
	for i, x := range c.bad {
		if i < 250 {
			t.Error(x)
		}
	}
}
