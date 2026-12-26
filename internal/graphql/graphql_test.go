package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/node"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) {
	maxTokens = 5000000
	testkit.Main(m)
}

type answer struct {
	Data   map[string]any
	Errors []Error
}

type tester struct {
	t   *testing.T
	a   *api.API
	ctx context.Context
}

func (x *tester) try(q string, vars map[string]any) answer {
	x.t.Helper()
	b, err := json.Marshal(Run(x.ctx, x.a, Request{Query: q, Variables: vars}))
	if err != nil {
		x.t.Fatal(err)
	}
	var out answer
	if err := json.Unmarshal(b, &out); err != nil {
		x.t.Fatalf("%v: %s", err, b)
	}
	return out
}

func (x *tester) ask(q string, vars map[string]any) map[string]any {
	x.t.Helper()
	r := x.try(q, vars)
	for _, e := range r.Errors {
		x.t.Errorf("%s at %v\n%s", e.Message, e.Path, q)
	}
	return r.Data
}

func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func start(t *testing.T) (*tester, *demo.Demo) {
	s := testkit.Service(t)
	d, err := demo.Fill(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(s)
	return &tester{t, a, core.As(context.Background(), d.People["mira"])}, d
}

// arguments are values for arguments that a field can't go without.
var arguments = map[string]string{"number": "2", "name": `"x"`, "path": `"tide.go"`, "login": `"mira"`, "slug": `"data"`, "refPrefix": `"refs/heads/"`, "tagName": `"v0.2.0"`, "headRef": `"nodal"`, "qualifiedName": `"main"`, "capabilities": "[CAN_BE_ASSIGNED]", "key": `"mit"`, "databaseId": "1", "propertyName": `"x"`}

// all writes a selection of every field of a type, some levels deep.
func all(t *ast.Definition, depth int) string {
	s := schema()
	var b strings.Builder
	b.WriteString("{ __typename ")
	if t.IsAbstractType() {
		for i, p := range s.PossibleTypes[t.Name] {
			// Fields of different types may clash, so each gets a name of its own.
			fmt.Fprintf(&b, "... on %s %s ", p.Name, rename(all(p, min(depth, 1)), fmt.Sprintf("t%d_", i)))
		}
		return b.String() + "}"
	}
	conn := strings.HasSuffix(t.Name, "Connection")
	for _, f := range t.Fields {
		ft := s.Types[f.Type.Name()]
		if strings.HasPrefix(f.Name, "__") {
			continue
		}
		var args []string
		ok := true
		for _, a := range f.Arguments {
			if a.Name == "first" {
				args = append(args, "first: 3")
			} else if a.Type.NonNull && a.DefaultValue == nil {
				v := arguments[a.Name]
				ok = ok && v != ""
				args = append(args, a.Name+": "+v)
			}
		}
		sub := ""
		switch {
		case !ok:
			continue
		case ft.IsLeafType():
		case conn && f.Name == "edges":
			sub = "{ cursor "
			for _, x := range ft.Fields {
				if s.Types[x.Type.Name()].IsLeafType() && x.Name != "cursor" {
					sub += x.Name + " "
				}
			}
			sub += "node { __typename } }"
		case strings.HasSuffix(ft.Name, "Connection") && depth > 0:
			sub = all(ft, depth)
		case ft.Name == "PageInfo":
			sub = all(ft, 0)
		case depth > 0:
			sub = all(ft, depth-1)
		default:
			sub = "{ __typename }"
			if strings.HasSuffix(ft.Name, "Connection") {
				sub = "{ totalCount pageInfo { hasNextPage hasPreviousPage endCursor } }"
				if ft.Fields.ForName("totalCount") == nil {
					sub = "{ __typename }"
				}
			}
		}
		b.WriteString(f.Name)
		if len(args) > 0 {
			b.WriteString("(" + strings.Join(args, ", ") + ")")
		}
		b.WriteString(sub + " ")
	}
	b.WriteString("}")
	return b.String()
}

// rename gives the outer fields of a selection aliases.
func rename(s, pre string) string {
	var b strings.Builder
	depth, paren, start := 0, 0, true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '{':
			depth++
			start = true
		case '}':
			depth--
			start = true
		case '(':
			paren++
		case ')':
			paren--
		case ' ':
			start = true
		default:
			if start && depth == 1 && paren == 0 && c != '.' && c != '_' && !strings.HasPrefix(s[max(0, i-7):i], "... on ") && s[max(0, i-3):i] != "..." && !strings.HasPrefix(s[i:], "on ") {
				j := i
				for j < len(s) && (s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= '0' && s[j] <= '9' || s[j] == '_') {
					j++
				}
				b.WriteString(pre + s[i:j] + ": ")
			}
			start = false
		}
		b.WriteByte(c)
	}
	return b.String()
}

// TestEverything asks for every field of every kind of record.
func TestEverything(t *testing.T) {
	x, d := start(t)
	ctx := x.ctx
	s := d.S
	r := d.Tidepool
	id := func(kind string, n int64) string { return node.ID(kind, n) }
	ids := map[string]string{"User": id("U", d.People["mira"].ID), "Organization": id("O", d.Org.ID), "Repository": id("R", r.ID), "Gist": node.Of("G", d.Snippet.UID), "ProjectV2": id("PVT", d.Project.ID)}
	for _, i := range d.Issues {
		ids["Issue "+itoa(i.Number)] = id("I", i.ID)
	}
	for _, p := range d.Pulls {
		ids["PullRequest "+itoa(p.Issue.Number)] = id("PR", p.IssueID)
	}
	for _, q := range d.Discussions {
		ids["Discussion "+itoa(q.Number)] = id("D", q.ID)
	}
	table := func(typ, kind, from string) {
		n, err := s.DB.Int(ctx, "SELECT MAX(id) FROM "+from)
		if err != nil || n == 0 {
			t.Fatalf("no %s: %v", typ, err)
		}
		ids[typ] = id(kind, n)
	}
	table("IssueComment", "IC", "comments WHERE kind='issue'")
	table("PullRequestReviewComment", "PRRC", "comments WHERE kind='review'")
	table("DiscussionComment", "DC", "comments WHERE kind='discussion'")
	table("PullRequestReview", "PRR", "reviews")
	table("PullRequestReviewThread", "PRRT", "threads")
	table("Label", "LA", "labels")
	table("Milestone", "MI", "milestones")
	table("Team", "T", "teams")
	table("Release", "RE", "releases")
	table("ReleaseAsset", "RA", "assets")
	table("StatusContext", "SC", "statuses")
	table("CheckRun", "CR", "check_runs WHERE annotations LIKE '%path%'")
	table("CheckSuite", "CS", "check_suites")
	table("DiscussionCategory", "DIC", "categories")
	table("ProjectV2Item", "PVTI", "project_items WHERE issue_id>0")
	table("DraftIssue", "DI", "project_items WHERE issue_id=0")
	table("ProjectV2SingleSelectField", "PVTF", "project_fields WHERE data_type='SINGLE_SELECT'")
	table("ProjectV2View", "PVTV", "project_views")
	table("Deployment", "DE", "deployments")
	table("BranchProtectionRule", "BPR", "rulesets")
	table("Reaction", "REA", "reactions")
	head, _ := s.Git(r).Branch("main")
	ids["Commit"] = node.Of("C", itoa(r.ID), head)
	ids["Ref"] = node.Of("REF", itoa(r.ID), "refs/heads/main")
	tag, _ := s.Git(r).RefID("refs/tags/v0.2.0")
	ids["Tag"] = node.Of("TA", itoa(r.ID), tag)
	c, _ := s.Git(r).Commit(head)
	ids["Tree"] = node.Of("TREE", itoa(r.ID), c.Tree)
	e, _ := s.Git(r).Entry(ctx, "main", "tide.go")
	ids["Blob"] = node.Of("B", itoa(r.ID), e.ID)
	ids["License"] = node.Of("LI", "mit")

	var names []string
	for n := range ids {
		names = append(names, n)
	}
	slices.Sort(names)
	missing := map[string]bool{}
	for t := range Fields() {
		missing[t] = true
	}
	var mark func(v any)
	mark = func(v any) {
		switch y := v.(type) {
		case map[string]any:
			if n, ok := y["__typename"].(string); ok {
				delete(missing, n)
			}
			for _, z := range y {
				mark(z)
			}
		case []any:
			for _, z := range y {
				mark(z)
			}
		}
	}
	allowed := func(m string) bool { return strings.HasPrefix(m, "Could not resolve to") || m == "Not Found" }
	for _, n := range names {
		typ, _, _ := strings.Cut(n, " ")
		q := fmt.Sprintf("{ node(id: %q) { __typename ... on %s %s } }", ids[n], typ, all(schema().Types[typ], 1))
		begin := time.Now()
		a := x.try(q, nil)
		if d := time.Since(begin); d > time.Second {
			t.Logf("%s took %v for %d bytes of query", n, d, len(q))
		}
		seen := map[string]bool{}
		for _, e := range a.Errors {
			if k := fmt.Sprint(e.Message, e.Path[max(0, len(e.Path)-2):]); !allowed(e.Message) && !seen[k] && len(seen) < 8 {
				seen[k] = true
				t.Errorf("%s: %s at %v", n, e.Message, e.Path)
			}
		}
		if got := dig(a.Data, "node", "__typename"); got != typ {
			if !(typ == "Tag" && got == "Commit") {
				t.Errorf("%s: got %v", n, got)
			}
		}
		mark(a.Data)
	}
	for n := range missing {
		if strings.HasPrefix(n, "__") || strings.HasSuffix(n, "Payload") || n == "Query" || n == "Mutation" {
			delete(missing, n)
		}
	}
	names = nil
	for n := range missing {
		names = append(names, n)
	}
	slices.Sort(names)
	t.Log("not seen:", names)
}

func TestQueries(t *testing.T) {
	x, d := start(t)
	r := x.ask(`query($o: String!, $n: String!) { repository(owner: $o, name: $n) {
		issues(first: 2, states: OPEN, orderBy: {field: CREATED_AT, direction: DESC}) { totalCount nodes { number title } pageInfo { hasNextPage endCursor } }
		pullRequests(states: [MERGED], last: 5) { edges { cursor node { number state mergeCommit { oid } } } }
		refs(refPrefix: "refs/heads/", first: 10) { nodes { name target { ... on Commit { history(first: 1) { totalCount nodes { messageHeadline } } } } } }
		object(expression: "main:README.md") { ... on Blob { text isBinary } }
	} viewer { login } }`, map[string]any{"o": "harbor", "n": "TidePool"})
	if n := dig(r, "repository", "issues", "totalCount"); n != 5.0 {
		t.Errorf("open issues: %v", n)
	}
	cur := dig(r, "repository", "issues", "pageInfo", "endCursor")
	a, b := dig(r, "repository", "issues", "nodes", 1, "number"), x.ask(`query($c: String) { repository(owner: "harbor", name: "tidepool") { issues(first: 10, after: $c, states: OPEN, orderBy: {field: CREATED_AT, direction: DESC}) { nodes { number } pageInfo { hasNextPage hasPreviousPage } } } }`, map[string]any{"c": cur})
	if l, _ := dig(b, "repository", "issues", "nodes").([]any); len(l) != 3 || dig(l, 0, "number").(float64) >= a.(float64) {
		t.Errorf("second page: %v after %v", b, a)
	}
	if dig(b, "repository", "issues", "pageInfo", "hasPreviousPage") != true || dig(b, "repository", "issues", "pageInfo", "hasNextPage") != false {
		t.Errorf("page info: %v", b)
	}
	if dig(r, "repository", "pullRequests", "edges", 0, "node", "state") != "MERGED" {
		t.Errorf("merged: %v", dig(r, "repository", "pullRequests"))
	}
	if s, _ := dig(r, "repository", "object", "text").(string); !strings.Contains(s, "# tidepool") {
		t.Errorf("readme: %v", s)
	}

	// Errors in the usual form.
	e := x.try(`{ repository(owner: "harbor", name: "nothing") { id } }`, nil)
	if len(e.Errors) != 1 || e.Errors[0].Type != "NOT_FOUND" || e.Errors[0].Message != "Could not resolve to a Repository with the name 'harbor/nothing'." || dig(e.Data, "repository") != nil {
		t.Errorf("missing repository: %+v", e)
	}
	e = x.try(`{ repository(owner: "harbor", name: "tidepool") { nonsense } }`, nil)
	if len(e.Errors) != 1 || e.Errors[0].Message != "Field 'nonsense' doesn't exist on type 'Repository'" {
		t.Errorf("unknown field: %+v", e)
	}
	e = x.try(`{ repository(owner: "harbor", name: "tidepool") { issues { nodes { id } } } }`, nil)
	if len(e.Errors) != 1 || e.Errors[0].Type != "MISSING_PAGINATION_BOUNDARIES" {
		t.Errorf("no page size: %+v", e)
	}

	// Null for something that isn't here is fine, a value isn't.
	repo := dig(x.ask(`{ repository(owner: "harbor", name: "tidepool") { id } }`, nil), "repository", "id")
	const make = `mutation($i: CreateIssueInput!) { createIssue(input: $i) { issue { number } } }`
	if e := x.try(make, map[string]any{"i": map[string]any{"repositoryId": repo, "title": "From gh", "projectIds": nil, "assigneeIds": nil}}); len(e.Errors) > 0 {
		t.Errorf("null inputs: %+v", e.Errors[0])
	}
	if e := x.try(make, map[string]any{"i": map[string]any{"repositoryId": repo, "title": "From gh", "projectIds": []any{"x"}}}); len(e.Errors) != 1 || !strings.Contains(e.Errors[0].Message, "projectIds") {
		t.Errorf("a value for an unknown input: %+v", e)
	}

	// Introspection as clients do it.
	i := x.ask(`{ Issue: __type(name: "Issue") { fields(includeDeprecated: true) { name } } SearchType: __type(name: "SearchType") { enumValues(includeDeprecated: true) { name } } }`, nil)
	if !strings.Contains(fmt.Sprint(i), "blockedBy") || !strings.Contains(fmt.Sprint(i), "ISSUE_ADVANCED") {
		t.Errorf("introspection: %v", i)
	}
	if v := x.ask(introspection, nil); len(dig(v, "__schema", "types").([]any)) < 500 {
		t.Error("the schema is short")
	}

	// Search.
	s := x.ask(`{ search(type: ISSUE, query: "repo:harbor/tidepool is:pr is:open", first: 10) { issueCount nodes { ... on PullRequest { number isDraft reviewDecision mergeStateStatus statusCheckRollup { state contexts(first: 5) { checkRunCount nodes { ... on CheckRun { name conclusion } } } } } } } }`, nil)
	if n := dig(s, "search", "issueCount"); n != 3.0 {
		t.Errorf("search: %v", s)
	}

	// Without access there is nothing to see.
	p, err := d.S.CreateRepo(x.ctx, d.Org, core.NewRepo{Name: "secret", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	out := &tester{t, x.a, core.As(context.Background(), d.People["tess"])}
	if e := out.try(fmt.Sprintf(`{ node(id: %q) { id } repository(owner: "harbor", name: "secret") { id } }`, node.ID("R", p.ID)), nil); len(e.Errors) != 2 || dig(e.Data, "node") != nil {
		t.Errorf("a stranger sees a private repository: %+v", e)
	}
}

func TestMutations(t *testing.T) {
	x, d := start(t)
	repo := node.ID("R", d.Tidepool.ID)
	do := func(q string, vars map[string]any) map[string]any { t.Helper(); return x.ask(q, vars) }
	r := do(`mutation($i: CreateIssueInput!) { createIssue(input: $i) { clientMutationId issue { id number title labels(first: 5) { nodes { id name } } } } }`, map[string]any{"i": map[string]any{"clientMutationId": "abc", "repositoryId": repo, "title": "From GraphQL", "body": "Hi", "labelIds": []string{node.ID("LA", labelID(t, d, "bug"))}}})
	id, _ := dig(r, "createIssue", "issue", "id").(string)
	if id == "" || dig(r, "createIssue", "clientMutationId") != "abc" || dig(r, "createIssue", "issue", "labels", "nodes", 0, "name") != "bug" {
		t.Fatalf("created: %v", r)
	}
	r = do(`mutation($id: ID!) { a: addComment(input: {subjectId: $id, body: "One"}) { commentEdge { node { id url body } } } b: addReaction(input: {subjectId: $id, content: HEART}) { reaction { content } subject { id } } c: closeIssue(input: {issueId: $id, stateReason: NOT_PLANNED}) { issue { state stateReason closed } } }`, map[string]any{"id": id})
	if dig(r, "a", "commentEdge", "node", "body") != "One" || dig(r, "b", "reaction", "content") != "HEART" || dig(r, "c", "issue", "stateReason") != "NOT_PLANNED" {
		t.Errorf("changes: %v", r)
	}
	// A whole pull request: branch, commit, open, review, merge.
	h := do(`{ repository(owner: "harbor", name: "tidepool") { defaultBranchRef { target { oid } } } }`, nil)
	oid := dig(h, "repository", "defaultBranchRef", "target", "oid")
	do(`mutation($r: ID!, $o: GitObjectID!) { createRef(input: {repositoryId: $r, name: "refs/heads/gql", oid: $o}) { ref { name prefix } } }`, map[string]any{"r": repo, "o": oid})
	r = do(`mutation($o: GitObjectID!) { createCommitOnBranch(input: {branch: {repositoryNameWithOwner: "harbor/tidepool", branchName: "gql"}, expectedHeadOid: $o, message: {headline: "Add a file"}, fileChanges: {additions: [{path: "gql.txt", contents: "aGVsbG8K"}]}}) { commit { oid messageHeadline additions signature { isValid } } } }`, map[string]any{"o": oid})
	if dig(r, "createCommitOnBranch", "commit", "additions") != 1.0 {
		t.Errorf("commit: %v", r)
	}
	r = do(`mutation($r: ID!) { createPullRequest(input: {repositoryId: $r, baseRefName: "main", headRefName: "gql", title: "By query"}) { pullRequest { id number mergeable reviewDecision } } }`, map[string]any{"r": repo})
	pr := dig(r, "createPullRequest", "pullRequest", "id")
	if dig(r, "createPullRequest", "pullRequest", "mergeable") != "MERGEABLE" {
		t.Errorf("mergeable: %v", r)
	}
	o := &tester{t, x.a, core.As(context.Background(), d.People["jonas"])}
	r = o.ask(`mutation($p: ID!) { addPullRequestReview(input: {pullRequestId: $p, event: APPROVE, threads: [{path: "gql.txt", line: 1, body: "Fine"}]}) { pullRequestReview { state comments(first: 3) { nodes { path line body } } } } }`, map[string]any{"p": pr})
	if dig(r, "addPullRequestReview", "pullRequestReview", "comments", "nodes", 0, "line") != 1.0 {
		t.Errorf("review: %v", r)
	}
	r = do(`mutation($p: ID!) { mergePullRequest(input: {pullRequestId: $p, mergeMethod: SQUASH}) { pullRequest { merged state mergeCommit { oid } mergedBy { login } } } }`, map[string]any{"p": pr})
	if dig(r, "mergePullRequest", "pullRequest", "state") != "MERGED" || dig(r, "mergePullRequest", "pullRequest", "mergedBy", "login") != "mira" {
		t.Errorf("merge: %v", r)
	}
	// Somebody without access can't.
	s := &tester{t, x.a, core.As(context.Background(), d.People["oyelaran"])}
	if e := s.try(`mutation($r: ID!) { archiveRepository(input: {repositoryId: $r}) { repository { id } } }`, map[string]any{"r": repo}); len(e.Errors) != 1 || e.Errors[0].Type != "FORBIDDEN" {
		t.Errorf("archive: %+v", e)
	}
}

func labelID(t *testing.T, d *demo.Demo, name string) int64 {
	l, err := d.S.Label(context.Background(), d.Tidepool.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return l.ID
}

func TestHTTP(t *testing.T) {
	x, d := start(t)
	h := Handler(x.a)
	tok := testkit.Token(t, d.S, d.People["mira"])
	for _, c := range []struct {
		auth, body string
		code       int
		want       string
	}{{"", `{"query":"{ viewer { login } }"}`, 401, "authenticated"}, {"token " + tok, `{"query":"{ viewer { login } }"}`, 200, `{"data":{"viewer":{"login":"mira"}}}`}} {
		q := httptest.NewRequest("POST", "/api/graphql", strings.NewReader(c.body))
		if c.auth != "" {
			q.Header.Set("Authorization", c.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%q: %d %s", c.auth, w.Code, w.Body)
		}
	}
}
