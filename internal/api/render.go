package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// Render turns records into the JSON that clients expect. Webhooks use it
// too.
type Render struct {
	S   *core.Service
	Ctx context.Context
}

func (c *Ctx) r() Render { return Render{c.S, c.Ctx} }

// API and Web make addresses.
func (x Render) API(format string, args ...any) string {
	return x.S.Cfg.Instance.URL + "/api/v3" + fmt.Sprintf(format, args...)
}

func (x Render) Web(format string, args ...any) string {
	return x.S.Cfg.Instance.URL + fmt.Sprintf(format, args...)
}

func esc(p string) string { return (&url.URL{Path: p}).EscapedPath() }

func or(s, alt string) any {
	if s != "" {
		return s
	}
	if alt != "" {
		return alt
	}
	return nil
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func list[T any](l []T, f func(T) any) []any {
	out := []any{}
	for _, v := range l {
		out = append(out, f(v))
	}
	return out
}

// strs never gives null.
func strs(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// AvatarURL is the picture of an account.
func (x Render) AvatarURL(u *core.User) string {
	v := ""
	if len(u.Avatar) > 8 {
		v = "?v=" + u.Avatar[len(u.Avatar)-8:]
	}
	return x.Web("/avatars/u/%d%s", u.ID, v)
}

func kindName(u *core.User) string {
	switch u.Kind {
	case core.KindOrg:
		return "Organization"
	case core.KindBot:
		return "Bot"
	}
	return "User"
}

func userNode(u *core.User) string {
	return node.ID(map[string]string{core.KindOrg: "O", core.KindBot: "BOT"}[u.Kind]+map[bool]string{true: "U"}[u.Kind == core.KindUser], u.ID)
}

// User is an account in its short form.
func (x Render) User(u *core.User) any {
	if u == nil || u.ID == 0 && u.Login == "" {
		return nil
	}
	b := x.API("/users/%s", esc(u.Login))
	return M{
		"login": u.Login, "id": u.ID, "node_id": userNode(u), "avatar_url": x.AvatarURL(u), "gravatar_id": "", "url": b, "html_url": x.Web("/%s", esc(u.Login)),
		"followers_url": b + "/followers", "following_url": b + "/following{/other_user}", "gists_url": b + "/gists{/gist_id}", "starred_url": b + "/starred{/owner}{/repo}",
		"subscriptions_url": b + "/subscriptions", "organizations_url": b + "/orgs", "repos_url": b + "/repos", "events_url": b + "/events{/privacy}", "received_events_url": b + "/received_events",
		"type": kindName(u), "user_view_type": "public", "site_admin": u.Admin,
	}
}

// UserID loads and renders an account.
func (x Render) UserID(id int64) any {
	if id == 0 {
		return nil
	}
	return x.User(x.S.UserByID(x.Ctx, id))
}

// Org is an organisation in its short form.
func (x Render) Org(u *core.User) any {
	b := x.API("/orgs/%s", u.Login)
	return M{"login": u.Login, "id": u.ID, "node_id": userNode(u), "url": b, "repos_url": b + "/repos", "events_url": b + "/events", "hooks_url": b + "/hooks", "issues_url": b + "/issues",
		"members_url": b + "/members{/member}", "public_members_url": b + "/public_members{/member}", "avatar_url": x.AvatarURL(u), "description": or(u.Bio, "")}
}

// FullUser is an account with its profile.
func (x Render) FullUser(u *core.User, private bool) M {
	m := x.User(u).(M)
	d, ctx := x.S.DB, x.Ctx
	n := func(q string) int64 { v, _ := d.Int(ctx, q, u.ID); return v }
	var tw any
	for _, s := range u.Prefs.V.Social {
		if strings.Contains(s, "twitter.com/") || strings.Contains(s, "://x.com/") {
			tw = s[strings.LastIndex(s, "/")+1:]
		}
	}
	mail := any(nil)
	if u.EmailPublic || private {
		mail = null(u.Email)
	}
	for k, v := range (M{
		"name": null(u.Name), "company": null(u.Company), "blog": u.Website, "location": null(u.Location), "email": mail, "hireable": nil, "bio": null(u.Bio), "twitter_username": tw,
		"public_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility='public'"), "public_gists": n("SELECT COUNT(*) FROM snippets WHERE owner_id=? AND public=1"),
		"followers": n("SELECT COUNT(*) FROM follows WHERE target_id=?"), "following": n("SELECT COUNT(*) FROM follows WHERE user_id=?"), "created_at": core.ISO(u.CreatedAt), "updated_at": core.ISO(u.UpdatedAt),
	}) {
		m[k] = v
	}
	if private {
		for k, v := range (M{"private_gists": n("SELECT COUNT(*) FROM snippets WHERE owner_id=? AND public=0"), "total_private_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility<>'public'"),
			"owned_private_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility<>'public'"), "disk_usage": n("SELECT COALESCE(SUM(size),0)/1024 FROM repos WHERE owner_id=?"),
			"collaborators": 0, "two_factor_authentication": u.TOTP != "", "notification_email": null(u.Email), "plan": M{"name": "self-hosted", "space": 976562499, "collaborators": 0, "private_repos": 9999}}) {
			m[k] = v
		}
		m["user_view_type"] = "private"
	}
	return m
}

// Team is a team.
func (x Render) Team(org *core.User, t *core.Team) M {
	b := x.API("/organizations/%d/team/%d", org.ID, t.ID)
	perm := t.Permission
	if l, ok := core.ParseLevel(perm); ok {
		perm = l.API()
	}
	m := M{"id": t.ID, "node_id": node.ID("T", t.ID), "name": t.Name, "slug": t.Slug, "description": null(t.Description), "privacy": t.Privacy, "notification_setting": map[bool]string{true: "notifications_enabled", false: "notifications_disabled"}[t.Notify],
		"permission": perm, "url": b, "html_url": x.Web("/orgs/%s/teams/%s", org.Login, t.Slug), "members_url": b + "/members{/member}", "repositories_url": b + "/repos", "parent": nil, "type": "organization", "organization_id": org.ID}
	if t.ParentID != 0 {
		if p, err := db.ByID[core.Team](x.Ctx, x.S.DB, t.ParentID); err == nil {
			y := x.Team(org, p)
			delete(y, "parent")
			m["parent"] = y
		}
	}
	return m
}

func repoNode(id int64) string { return node.ID("R", id) }

var repoLinks = map[string]string{
	"archive_url": "/{archive_format}{/ref}", "assignees_url": "/assignees{/user}", "blobs_url": "/git/blobs{/sha}", "branches_url": "/branches{/branch}", "collaborators_url": "/collaborators{/collaborator}",
	"comments_url": "/comments{/number}", "commits_url": "/commits{/sha}", "compare_url": "/compare/{base}...{head}", "contents_url": "/contents/{+path}", "contributors_url": "/contributors", "deployments_url": "/deployments",
	"downloads_url": "/downloads", "events_url": "/events", "forks_url": "/forks", "git_commits_url": "/git/commits{/sha}", "git_refs_url": "/git/refs{/sha}", "git_tags_url": "/git/tags{/sha}", "hooks_url": "/hooks",
	"issue_comment_url": "/issues/comments{/number}", "issue_events_url": "/issues/events{/number}", "issues_url": "/issues{/number}", "keys_url": "/keys{/key_id}", "labels_url": "/labels{/name}", "languages_url": "/languages",
	"merges_url": "/merges", "milestones_url": "/milestones{/number}", "notifications_url": "/notifications{?since,all,participating}", "pulls_url": "/pulls{/number}", "releases_url": "/releases{/id}", "stargazers_url": "/stargazers",
	"statuses_url": "/statuses/{sha}", "subscribers_url": "/subscribers", "subscription_url": "/subscription", "tags_url": "/tags", "teams_url": "/teams", "trees_url": "/git/trees{/sha}",
}

// License names a licence.
func (x Render) License(k string) any {
	if k == "" {
		return nil
	}
	l := core.LicenseByKey(k)
	if l == nil {
		return M{"key": "other", "name": "Other", "spdx_id": "NOASSERTION", "url": nil, "node_id": node.Of("LI", "other")}
	}
	return M{"key": l.Key, "name": l.Name, "spdx_id": l.SPDX, "url": x.API("/licenses/%s", l.Key), "node_id": node.Of("LI", l.Key)}
}

// Permissions lists what a role includes.
func Permissions(l core.Level) M {
	return M{"admin": l >= core.Admin, "maintain": l >= core.Maintain, "push": l >= core.Write, "triage": l >= core.Triage, "pull": l >= core.Read}
}

// Repo is a repository as it appears in lists and events.
func (x Render) Repo(r *core.Repo) M {
	o := x.S.Owner(x.Ctx, r)
	full := r.Full()
	b, web := x.API("/repos/%s", full), x.Web("/%s", full)
	s := r.Settings.V
	m := M{
		"id": r.ID, "node_id": repoNode(r.ID), "name": r.Name, "full_name": full, "private": r.Visibility != "public", "owner": x.User(o), "html_url": web, "description": null(r.Desc), "fork": r.ForkOf != 0, "url": b,
		"git_url": "git:" + strings.TrimPrefix(strings.TrimPrefix(web, "https:"), "http:") + ".git", "ssh_url": x.S.Cfg.CloneSSH(full), "clone_url": x.S.Cfg.CloneHTTP(full), "svn_url": web, "mirror_url": nil,
		"homepage": null(r.Homepage), "language": null(r.Language), "forks_count": r.Forks, "forks": r.Forks, "stargazers_count": r.Stars, "watchers_count": r.Stars, "watchers": r.Stars, "size": r.Size / 1024, "default_branch": r.Branch,
		"open_issues_count": r.OpenIssues + r.OpenPulls, "open_issues": r.OpenIssues + r.OpenPulls, "is_template": r.Template, "topics": strs(r.Topics.V), "has_issues": x.S.IssuesOn(r), "has_projects": x.S.Cfg.Components.Projects && !s.NoProjects,
		"has_wiki": x.S.WikiOn(r), "has_pages": x.hasPages(r), "has_downloads": x.S.ReleasesOn(r), "has_discussions": x.S.DiscussionsOn(r), "has_pull_requests": x.S.PullsOn(r), "archived": r.Archived, "disabled": r.Disabled, "visibility": r.Visibility, "pushed_at": core.ISO(r.PushedAt),
		"created_at": core.ISO(r.CreatedAt), "updated_at": core.ISO(max(r.UpdatedAt, r.CreatedAt)), "allow_forking": !s.NoFork, "web_commit_signoff_required": s.Signoff, "license": x.License(r.License),
		"pull_request_creation_policy": map[bool]string{false: "all", true: "collaborators_only"}[s.PullsByWrite],
	}
	if r.Mirror.V != nil && !r.Mirror.V.Push {
		m["mirror_url"] = r.Mirror.V.URL
	}
	for k, v := range repoLinks {
		m[k] = b + v
	}
	if v := core.From(x.Ctx); v.User != nil || v.Token != nil {
		m["permissions"] = Permissions(x.S.Role(x.Ctx, v, r))
		m["role_name"] = x.S.Role(x.Ctx, v, r).String()
	}
	return m
}

func (x Render) hasPages(r *core.Repo) bool {
	return x.S.Cfg.Components.Pages && x.S.DB.Has(x.Ctx, "SELECT 1 FROM sites WHERE repo_id=?", r.ID)
}

func pick(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// FullRepo adds what only the page of one repository shows.
func (x Render) FullRepo(r *core.Repo) M {
	m := x.Repo(r)
	s := r.Settings.V
	nw := r.Forks
	if r.SourceID != 0 {
		nw, _ = x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM repos WHERE source_id=?", r.SourceID)
	}
	for k, v := range (M{"network_count": nw, "subscribers_count": r.Watchers, "temp_clone_token": nil, "hash_algorithm": string(r.Format)}) {
		m[k] = v
	}
	if o := r.Owner; o.IsOrg() {
		m["organization"] = x.User(o)
	}
	if len(r.Properties.V) > 0 {
		m["custom_properties"] = r.Properties.V
	}
	if core.From(x.Ctx).User != nil || core.From(x.Ctx).Token != nil {
		for k, v := range (M{"allow_squash_merge": !s.NoSquash, "allow_merge_commit": !s.NoMergeCommit, "allow_rebase_merge": !s.NoRebase, "allow_auto_merge": s.AutoMerge, "delete_branch_on_merge": s.DeleteBranch, "allow_update_branch": s.UpdateBranch,
			"use_squash_pr_title_as_default": s.SquashTitle == "PR_TITLE", "squash_merge_commit_title": pick(s.SquashTitle, "COMMIT_OR_PR_TITLE"), "squash_merge_commit_message": pick(s.SquashMessage, "COMMIT_MESSAGES"),
			"merge_commit_title": pick(s.MergeTitle, "MERGE_MESSAGE"), "merge_commit_message": pick(s.MergeMessage, "PR_TITLE")}) {
			m[k] = v
		}
	}
	if x.S.Can(x.Ctx, r, core.Admin, "administration") {
		st := func(on bool) M { return M{"status": map[bool]string{true: "enabled", false: "disabled"}[on]} }
		m["security_and_analysis"] = M{"secret_scanning": st(x.S.ScanningOn(r)), "secret_scanning_push_protection": st(x.S.ProtectionOn(r)), "dependabot_security_updates": st(false)}
	}
	for k, id := range map[string]int64{"parent": r.ForkOf, "source": r.SourceID, "template_repository": r.TemplateID} {
		if id == 0 || k == "source" && r.ForkOf == 0 {
			continue
		}
		if p, err := x.S.RepoByID(x.Ctx, id); err == nil && x.S.Need(x.Ctx, p, core.Read, "metadata") == nil {
			m[k] = x.Repo(p)
		}
	}
	return m
}

// MiniRepo is the least that some lists show.
func (x Render) MiniRepo(r *core.Repo) M {
	full := x.Repo(r)
	m := M{}
	for _, k := range []string{"id", "node_id", "name", "full_name", "owner", "private", "html_url", "description", "fork", "url"} {
		m[k] = full[k]
	}
	for k := range repoLinks {
		m[k] = full[k]
	}
	return m
}

// Person is a name with an address, as git keeps it.
func gitUser(p git.Person) M {
	return M{"name": p.Name, "email": p.Email, "date": p.When.UTC().Format("2006-01-02T15:04:05Z")}
}

// Verification says whether a signature holds.
func (x Render) Verification(v core.Verification, sig string, signed []byte) M {
	m := M{"verified": v.Verified, "reason": pick(v.Reason, "unsigned"), "signature": null(sig), "payload": nil, "verified_at": nil}
	if sig != "" {
		m["payload"] = string(signed)
	}
	if v.Verified && !v.At.IsZero() {
		m["verified_at"] = v.At.UTC().Format("2006-01-02T15:04:05Z")
	}
	return m
}

// Commit is a commit in lists.
func (x Render) Commit(r *core.Repo, c *git.Commit) M {
	full := r.Full()
	b := x.API("/repos/%s", full)
	n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM comments WHERE kind='commit' AND repo_id=? AND commit_id=?", r.ID, c.ID)
	parents := []any{}
	for _, p := range c.Parents {
		parents = append(parents, M{"sha": p, "url": b + "/commits/" + p, "html_url": x.Web("/%s/commit/%s", full, p)})
	}
	who := func(p git.Person) any {
		if u := x.S.UserByEmail(x.Ctx, p.Email); u != nil {
			return x.User(u)
		}
		return nil
	}
	return M{"sha": c.ID, "node_id": node.Of("C", strconv.FormatInt(r.ID, 10), c.ID), "url": b + "/commits/" + c.ID, "html_url": x.Web("/%s/commit/%s", full, c.ID), "comments_url": b + "/commits/" + c.ID + "/comments",
		"commit": M{"author": gitUser(c.Author), "committer": gitUser(c.Committer), "message": c.Message, "tree": M{"sha": c.Tree, "url": b + "/git/trees/" + c.Tree}, "url": b + "/git/commits/" + c.ID, "comment_count": n,
			"verification": x.Verification(x.S.VerifyCommit(x.Ctx, c), c.Signature, c.Signed)},
		"author": who(c.Author), "committer": who(c.Committer), "parents": parents}
}

// File is a changed file.
func (x Render) File(r *core.Repo, f *git.FileDiff, head string) M {
	full := r.Full()
	p := f.Path()
	id := f.NewID
	if f.Status == "removed" {
		id = f.OldID
	}
	m := M{"sha": null(id), "filename": p, "status": f.Status, "additions": f.Additions, "deletions": f.Deletions, "changes": f.Changes(), "blob_url": x.Web("/%s/blob/%s/%s", full, head, esc(p)), "raw_url": x.Web("/%s/raw/%s/%s", full, head, esc(p)),
		"contents_url": x.API("/repos/%s/contents/%s?ref=%s", full, esc(p), head)}
	if f.Patch != "" && !f.TooBig && !f.Binary {
		m["patch"] = strings.TrimSuffix(f.Patch, "\n")
	}
	if f.Status == "renamed" || f.Status == "copied" {
		m["previous_filename"] = f.Old
	}
	return m
}

// Label is a label.
func (x Render) Label(r *core.Repo, l *core.Label) any {
	return M{"id": l.ID, "node_id": node.ID("LA", l.ID), "url": x.API("/repos/%s/labels/%s", r.Full(), url.PathEscape(l.Name)), "name": l.Name, "color": l.Color, "default": l.Standard, "description": null(l.Desc), "archived_at": nil, "archived_by": nil}
}

// Milestone is a milestone.
func (x Render) Milestone(r *core.Repo, m *core.Milestone) any {
	b := x.API("/repos/%s/milestones/%d", r.Full(), m.Number)
	return M{"url": b, "html_url": x.Web("/%s/milestone/%d", r.Full(), m.Number), "labels_url": b + "/labels", "id": m.ID, "node_id": node.ID("MI", m.ID), "number": m.Number, "title": m.Title, "description": null(m.Desc), "creator": x.UserID(m.CreatorID),
		"open_issues": m.OpenIssues, "closed_issues": m.ClosedIssues, "state": m.State, "created_at": core.ISO(m.CreatedAt), "updated_at": core.ISO(m.UpdatedAt), "due_on": core.ISO(m.DueOn), "closed_at": core.ISO(m.ClosedAt)}
}

// Reactions sums up the emoji on something.
func (x Render) Reactions(l []core.ReactionCount, url string) M {
	m := M{"url": url, "total_count": 0}
	total := int64(0)
	for _, n := range core.ReactionNames {
		m[n] = 0
	}
	for _, c := range l {
		m[c.Content] = c.Count
		total += c.Count
	}
	m["total_count"] = total
	return m
}

// issueSet holds what a list of issues needs, loaded at once.
type issueSet struct {
	labels    map[int64][]*core.Label
	assignees map[int64][]*core.User
	reactions map[int64][]core.ReactionCount
	pulls     map[int64]*core.Pull
	miles     map[int64]*core.Milestone
	types     map[int64]*core.IssueType
}

func (x Render) load(l []*core.Issue) *issueSet {
	ids, ms, ts := []int64{}, []int64{}, []int64{}
	for _, i := range l {
		ids = append(ids, i.ID)
		if i.MilestoneID != 0 {
			ms = append(ms, i.MilestoneID)
		}
		if i.TypeID != 0 {
			ts = append(ts, i.TypeID)
		}
	}
	s := &issueSet{miles: map[int64]*core.Milestone{}, types: map[int64]*core.IssueType{}}
	s.labels, _ = x.S.IssueLabels(x.Ctx, ids...)
	s.assignees, _ = x.S.Assignees(x.Ctx, ids...)
	s.reactions, _ = x.S.ReactionCounts(x.Ctx, "issue", ids...)
	s.pulls, _ = x.S.PullsOf(x.Ctx, l)
	if len(ms) > 0 {
		q, _ := db.Many[core.Milestone](x.Ctx, x.S.DB, "WHERE t.id IN (?)", ms)
		for _, m := range q {
			s.miles[m.ID] = m
		}
	}
	if len(ts) > 0 {
		q, _ := db.Many[core.IssueType](x.Ctx, x.S.DB, "WHERE t.id IN (?)", ts)
		for _, m := range q {
			s.types[m.ID] = m
		}
	}
	return s
}

// IssueType is a kind of issue.
func (x Render) IssueType(t *core.IssueType) any {
	if t == nil {
		return nil
	}
	return M{"id": t.ID, "node_id": node.ID("IT", t.ID), "name": t.Name, "description": null(t.Desc), "color": null(t.Color), "created_at": core.ISO(t.CreatedAt), "updated_at": core.ISO(t.UpdatedAt), "is_enabled": t.Enabled}
}

// Issues renders issues, also from several repositories.
func (x Render) Issues(l []*core.Issue, repo *core.Repo, withRepo bool) []any {
	s := x.load(l)
	repos := map[int64]*core.Repo{}
	if repo != nil {
		repos[repo.ID] = repo
	}
	out := []any{}
	for _, i := range l {
		r := repos[i.RepoID]
		if r == nil {
			var err error
			if r, err = x.S.RepoByID(x.Ctx, i.RepoID); err != nil {
				continue
			}
			repos[i.RepoID] = r
		}
		m := x.issue(r, i, s)
		if withRepo {
			m["repository"] = x.Repo(r)
		}
		out = append(out, m)
	}
	return out
}

// Issue renders one issue.
func (x Render) Issue(r *core.Repo, i *core.Issue) M {
	m := x.issue(r, i, x.load([]*core.Issue{i}))
	m["closed_by"] = nil
	if i.State == "closed" {
		m["closed_by"] = x.UserID(i.ClosedBy)
	}
	return m
}

func (x Render) issue(r *core.Repo, i *core.Issue, s *issueSet) M {
	full := r.Full()
	b := x.API("/repos/%s/issues/%d", full, i.Number)
	kind, web := "I", x.Web("/%s/issues/%d", full, i.Number)
	if i.IsPull {
		kind, web = "PR", x.Web("/%s/pull/%d", full, i.Number)
	}
	as := list(s.assignees[i.ID], x.User)
	var first any
	if len(as) > 0 {
		first = as[0]
	}
	m := M{"id": i.ID, "node_id": node.ID(kind, i.ID), "url": b, "repository_url": x.API("/repos/%s", full), "labels_url": b + "/labels{/name}", "comments_url": b + "/comments", "events_url": b + "/events", "timeline_url": b + "/timeline", "html_url": web,
		"number": i.Number, "state": i.State, "state_reason": null(i.Reason), "title": i.Title, "body": null(i.Body), "user": x.UserID(i.AuthorID), "labels": list(s.labels[i.ID], func(l *core.Label) any { return x.Label(r, l) }),
		"assignee": first, "assignees": as, "milestone": nil, "locked": i.Locked, "active_lock_reason": null(i.LockReason), "comments": i.Comments, "closed_at": core.ISO(i.ClosedAt), "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt),
		"author_association": x.S.Association(x.Ctx, r, i.AuthorID), "reactions": x.Reactions(s.reactions[i.ID], b+"/reactions"), "performed_via_github_app": nil, "type": x.IssueType(s.types[i.TypeID])}
	if g := s.miles[i.MilestoneID]; g != nil {
		m["milestone"] = x.Milestone(r, g)
	}
	if i.AppID != 0 {
		if a, err := db.ByID[core.App](x.Ctx, x.S.DB, i.AppID); err == nil {
			m["performed_via_github_app"] = x.App(a)
		}
	}
	if i.IsPull {
		p := s.pulls[i.ID]
		pr := M{"url": x.API("/repos/%s/pulls/%d", full, i.Number), "html_url": web, "diff_url": web + ".diff", "patch_url": web + ".patch"}
		if p != nil {
			if p.Merged() {
				pr["merged_at"] = core.ISO(p.MergedAt)
			}
			m["draft"] = p.Draft
		}
		m["pull_request"] = pr
		m["state_reason"] = nil
		delete(m, "type")
	} else {
		sub, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM issues WHERE parent_id=?", i.ID)
		done, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM issues WHERE parent_id=? AND state='closed'", i.ID)
		pc := int64(0)
		if sub > 0 {
			pc = done * 100 / sub
		}
		m["sub_issues_summary"] = M{"total": sub, "completed": done, "percent_completed": pc}
		by, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM issue_links WHERE kind='blocks' AND to_id=?", i.ID)
		of, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM issue_links WHERE kind='blocks' AND from_id=?", i.ID)
		m["issue_dependencies_summary"] = M{"blocked_by": by, "blocking": of, "total_blocked_by": by, "total_blocking": of}
		if i.ParentID != 0 {
			if p, r2, err := x.S.IssueByID(x.Ctx, i.ParentID); err == nil {
				m["parent_issue_url"] = x.API("/repos/%s/issues/%d", r2.Full(), p.Number)
			}
		}
	}
	return m
}

// Comment is a comment on an issue.
func (x Render) Comment(r *core.Repo, number int64, c *core.Comment, rc []core.ReactionCount) M {
	full := r.Full()
	u := x.API("/repos/%s/issues/comments/%d", full, c.ID)
	m := M{"id": c.ID, "node_id": node.ID("IC", c.ID), "url": u, "html_url": x.Web("/%s/issues/%d#comment-%d", full, number, c.ID), "issue_url": x.API("/repos/%s/issues/%d", full, number), "body": c.Body, "user": x.UserID(c.AuthorID),
		"created_at": core.ISO(c.CreatedAt), "updated_at": core.ISO(c.UpdatedAt), "author_association": x.S.Association(x.Ctx, r, c.AuthorID), "reactions": x.Reactions(rc, u+"/reactions"), "performed_via_github_app": nil}
	if c.AppID != 0 {
		if a, err := db.ByID[core.App](x.Ctx, x.S.DB, c.AppID); err == nil {
			m["performed_via_github_app"] = x.App(a)
		}
	}
	return m
}

// Pull is a pull request in lists.
func (x Render) Pull(r *core.Repo, p *core.Pull) M {
	i := p.Issue
	full := r.Full()
	b, ib, web := x.API("/repos/%s/pulls/%d", full, i.Number), x.API("/repos/%s/issues/%d", full, i.Number), x.Web("/%s/pull/%d", full, i.Number)
	s := x.load([]*core.Issue{i})
	as := list(s.assignees[i.ID], x.User)
	var first any
	if len(as) > 0 {
		first = as[0]
	}
	us, ts, _ := x.S.ReviewRequests(x.Ctx, i.ID)
	side := func(repo *core.Repo, owner *core.User, ref, id string) M {
		m := M{"label": owner.Login + ":" + ref, "ref": ref, "sha": id, "user": x.User(owner), "repo": nil}
		if repo != nil {
			m["repo"] = x.Repo(repo)
		}
		return m
	}
	href := func(u string) M { return M{"href": u} }
	m := M{"id": p.ID, "node_id": node.ID("PR", i.ID), "url": b, "html_url": web, "diff_url": web + ".diff", "patch_url": web + ".patch", "issue_url": ib, "commits_url": b + "/commits", "review_comments_url": b + "/comments", "review_comment_url": x.API("/repos/%s/pulls/comments{/number}", full),
		"comments_url": ib + "/comments", "statuses_url": x.API("/repos/%s/statuses/%s", full, p.HeadID), "number": i.Number, "state": i.State, "locked": i.Locked, "title": i.Title, "user": x.UserID(i.AuthorID), "body": null(i.Body),
		"labels": list(s.labels[i.ID], func(l *core.Label) any { return x.Label(r, l) }), "milestone": nil, "active_lock_reason": null(i.LockReason), "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt), "closed_at": core.ISO(i.ClosedAt), "merged_at": core.ISO(p.MergedAt),
		"merge_commit_sha": null(p.MergeID), "assignee": first, "assignees": as, "requested_reviewers": list(us, x.User), "requested_teams": list(ts, func(t *core.Team) any { return x.Team(r.Owner, t) }),
		"head": side(x.S.HeadRepo(x.Ctx, p), x.S.UserByID(x.Ctx, p.HeadOwnerID), p.HeadRef, p.HeadID), "base": side(r, x.S.Owner(x.Ctx, r), p.BaseRef, p.BaseID),
		"_links":             M{"self": href(b), "html": href(web), "issue": href(ib), "comments": href(ib + "/comments"), "review_comments": href(b + "/comments"), "review_comment": href(x.API("/repos/%s/pulls/comments{/number}", full)), "commits": href(b + "/commits"), "statuses": href(x.API("/repos/%s/statuses/%s", full, p.HeadID))},
		"author_association": x.S.Association(x.Ctx, r, i.AuthorID), "auto_merge": nil, "draft": p.Draft}
	if p.MergeID == "" && p.TestID != "" {
		m["merge_commit_sha"] = p.TestID
	}
	if g := s.miles[i.MilestoneID]; g != nil {
		m["milestone"] = x.Milestone(r, g)
	}
	if a := p.AutoMerge.V; a != nil {
		m["auto_merge"] = M{"enabled_by": x.UserID(a.By), "merge_method": a.Method, "commit_title": a.Title, "commit_message": a.Message}
	}
	if p.StackID != 0 {
		if st, err := db.ByID[core.Stack](x.Ctx, x.S.DB, p.StackID); err == nil {
			n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM pulls WHERE stack_id=?", st.ID)
			m["stack"] = M{"id": st.ID, "number": st.Number, "position": p.StackPos, "size": n, "url": x.API("/repos/%s/stacks/%d", full, st.Number), "base": x.stackBase(st)}
		}
	}
	return m
}

// FullPull adds what the page of one pull request shows.
func (x Render) FullPull(r *core.Repo, p *core.Pull) M {
	x.S.Settle(x.Ctx, r, p)
	m := x.Pull(r, p)
	n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM comments WHERE kind='review' AND subject_id=? AND pending=0", p.IssueID)
	var can any
	state := "unknown"
	if p.Issue.Open() {
		if q, err := x.S.Requirements(x.Ctx, r, p); err == nil {
			state = strings.ToLower(q.State)
		}
		if p.Mergeable != "unknown" {
			can = p.Mergeable == "clean"
		}
	}
	for k, v := range (M{"merged": p.Merged(), "mergeable": can, "rebaseable": can, "mergeable_state": state, "merged_by": x.UserID(p.MergedBy), "comments": p.Issue.Comments, "review_comments": n, "maintainer_can_modify": p.MaintEdit && p.HeadRepoID != p.RepoID,
		"commits": p.Commits, "additions": p.Additions, "deletions": p.Deletions, "changed_files": p.Files}) {
		m[k] = v
	}
	return m
}

// Review is a review of a pull request.
func (x Render) Review(r *core.Repo, number int64, v *core.Review) M {
	full := r.Full()
	web, api := x.Web("/%s/pull/%d#review-%d", full, number, v.ID), x.API("/repos/%s/pulls/%d", full, number)
	m := M{"id": v.ID, "node_id": node.ID("PRR", v.ID), "user": x.UserID(v.AuthorID), "body": v.Body, "state": v.State, "html_url": web, "pull_request_url": api, "author_association": x.S.Association(x.Ctx, r, v.AuthorID),
		"_links": M{"html": M{"href": web}, "pull_request": M{"href": api}}, "commit_id": null(v.CommitID)}
	if v.SubmittedAt > 0 {
		m["submitted_at"] = core.ISO(v.SubmittedAt)
	}
	return m
}

// ReviewComment is a comment on a line of a diff.
func (x Render) ReviewComment(r *core.Repo, number int64, c *core.Comment, rc []core.ReactionCount, pos any) M {
	full := r.Full()
	u, web, api := x.API("/repos/%s/pulls/comments/%d", full, c.ID), x.Web("/%s/pull/%d#comment-%d", full, number, c.ID), x.API("/repos/%s/pulls/%d", full, number)
	n := func(v int64) any {
		if v == 0 {
			return nil
		}
		return v
	}
	m := M{"id": c.ID, "node_id": node.ID("PRRC", c.ID), "url": u, "pull_request_review_id": n(c.ReviewID), "diff_hunk": c.Hunk, "path": c.Path, "position": pos, "original_position": pos, "commit_id": c.CommitID, "original_commit_id": c.OrigCommitID, "user": x.UserID(c.AuthorID), "body": c.Body,
		"created_at": core.ISO(c.CreatedAt), "updated_at": core.ISO(c.UpdatedAt), "html_url": web, "pull_request_url": api, "author_association": x.S.Association(x.Ctx, r, c.AuthorID),
		"_links": M{"self": M{"href": u}, "html": M{"href": web}, "pull_request": M{"href": api}}, "reactions": x.Reactions(rc, u+"/reactions"), "subject_type": pick(c.SubjectType, "line")}
	if c.SubjectType != "file" {
		for k, v := range (M{"start_line": n(c.StartLine), "original_start_line": n(c.OrigStartLine), "start_side": null(c.StartSide), "line": n(c.Line), "original_line": n(c.OrigLine), "side": pick(c.Side, "RIGHT")}) {
			m[k] = v
		}
	}
	if c.ReplyTo != 0 {
		m["in_reply_to_id"] = c.ReplyTo
	}
	return m
}

// CommitComment is a comment on a commit.
func (x Render) CommitComment(r *core.Repo, c *core.Comment, rc []core.ReactionCount) M {
	full := r.Full()
	u := x.API("/repos/%s/comments/%d", full, c.ID)
	m := M{"id": c.ID, "node_id": node.ID("CC", c.ID), "url": u, "html_url": x.Web("/%s/commit/%s#comment-%d", full, c.CommitID, c.ID), "body": c.Body, "path": null(c.Path), "position": nil, "line": nil, "commit_id": c.CommitID, "user": x.UserID(c.AuthorID), "created_at": core.ISO(c.CreatedAt), "updated_at": core.ISO(c.UpdatedAt),
		"author_association": x.S.Association(x.Ctx, r, c.AuthorID), "reactions": x.Reactions(rc, u+"/reactions")}
	if c.Line > 0 {
		m["line"], m["position"] = c.Line, c.Line
	}
	return m
}

// Release is a release with its files.
func (x Render) Release(r *core.Repo, v *core.Release) M {
	full := r.Full()
	u := x.API("/repos/%s/releases/%d", full, v.ID)
	as, _ := x.S.Assets(x.Ctx, v.ID)
	m := M{"url": u, "html_url": x.Web("/%s/releases/tag/%s", full, esc(v.Tag)), "assets_url": u + "/assets", "upload_url": x.S.Cfg.Instance.URL + "/api/uploads/repos/" + full + "/releases/" + strconv.FormatInt(v.ID, 10) + "/assets{?name,label}",
		"tarball_url": x.API("/repos/%s/tarball/%s", full, esc(v.Tag)), "zipball_url": x.API("/repos/%s/zipball/%s", full, esc(v.Tag)), "id": v.ID, "node_id": node.ID("RE", v.ID), "tag_name": v.Tag, "target_commitish": pick(v.Target, r.Branch), "name": null(v.Name), "body": null(v.Body),
		"draft": v.Draft, "prerelease": v.Prerelease, "immutable": v.Immutable, "created_at": core.ISO(v.CreatedAt), "published_at": core.ISO(v.PublishedAt), "updated_at": core.ISO(v.UpdatedAt), "author": x.UserID(v.AuthorID), "assets": list(as, func(f *core.Asset) any { return x.Asset(r, v.Tag, f) })}
	rc, _ := x.S.ReactionCounts(x.Ctx, "release", v.ID)
	if len(rc[v.ID]) > 0 {
		m["reactions"] = x.Reactions(rc[v.ID], u+"/reactions")
	}
	return m
}

// Asset is a file of a release.
func (x Render) Asset(r *core.Repo, tag string, f *core.Asset) any {
	return M{"url": x.API("/repos/%s/releases/assets/%d", r.Full(), f.ID), "browser_download_url": x.Web("/%s/releases/download/%s/%s", r.Full(), esc(tag), esc(f.Name)), "id": f.ID, "node_id": node.ID("RA", f.ID), "name": f.Name, "label": null(f.Label), "state": "uploaded",
		"content_type": f.ContentType, "size": f.Size, "digest": null(f.Digest), "download_count": f.Downloads, "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.UpdatedAt), "uploader": x.UserID(f.UploaderID)}
}

// Status is a commit status.
func (x Render) Status(r *core.Repo, s *core.Status) M {
	return M{"url": x.API("/repos/%s/statuses/%s", r.Full(), s.CommitID), "avatar_url": x.AvatarURL(x.S.UserByID(x.Ctx, s.CreatorID)), "id": s.ID, "node_id": node.ID("SC", s.ID), "state": s.State, "description": null(s.Desc), "target_url": null(s.TargetURL), "context": s.Context,
		"created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt), "creator": x.UserID(s.CreatorID)}
}

// CheckApp stands for the program that made a check.
func (x Render) CheckApp(name string, id int64) any {
	if id != 0 {
		if a, err := db.ByID[core.App](x.Ctx, x.S.DB, id); err == nil {
			return x.App(a)
		}
	}
	if name == "" {
		name = "ci"
	}
	return M{"id": 0, "slug": name, "node_id": node.Of("A", name), "client_id": "", "owner": x.User(x.S.CIBot(x.Ctx)), "name": map[bool]string{true: "Workflows", false: name}[name == "ci"], "description": "", "external_url": x.S.Cfg.Instance.URL, "html_url": x.Web("/apps/%s", esc(name)),
		"created_at": "2020-01-01T00:00:00Z", "updated_at": "2020-01-01T00:00:00Z", "permissions": M{}, "events": []string{}}
}

// CheckRun is a check run.
func (x Render) CheckRun(r *core.Repo, c *core.CheckRun) M {
	u := x.API("/repos/%s/check-runs/%d", r.Full(), c.ID)
	web := x.Web("/%s/runs/%d", r.Full(), c.ID)
	ps := []any{}
	l, _ := db.Many[core.Pull](x.Ctx, x.S.DB, "JOIN issues i ON i.id=t.issue_id WHERE t.head_repo_id=? AND t.head_id=? AND i.state='open'", r.ID, c.HeadID)
	for _, p := range l {
		ps = append(ps, x.miniPull(p))
	}
	return M{"id": c.ID, "node_id": node.ID("CR", c.ID), "head_sha": c.HeadID, "external_id": c.ExternalID, "url": u, "html_url": web, "details_url": pick(c.DetailsURL, web), "status": c.Status, "conclusion": null(c.Conclusion), "started_at": core.ISO(c.StartedAt), "completed_at": core.ISO(c.CompletedAt),
		"output": M{"title": null(c.Title), "summary": null(c.Summary), "text": null(c.Text), "annotations_count": len(c.Annotations.V), "annotations_url": u + "/annotations"}, "name": c.Name, "check_suite": M{"id": c.SuiteID}, "app": x.CheckApp(c.App, c.AppID), "pull_requests": ps}
}

func (x Render) miniPull(p *core.Pull) any {
	i, err := db.ByID[core.Issue](x.Ctx, x.S.DB, p.IssueID)
	if err != nil {
		return nil
	}
	repo := func(id int64) M {
		m := M{"id": id, "url": "", "name": ""}
		if r, err := x.S.RepoByID(x.Ctx, id); err == nil {
			m["url"], m["name"] = x.API("/repos/%s", r.Full()), r.Name
		}
		return m
	}
	base := repo(p.RepoID)
	return M{"id": p.ID, "number": i.Number, "url": base["url"].(string) + "/pulls/" + strconv.FormatInt(i.Number, 10), "head": M{"ref": p.HeadRef, "sha": p.HeadID, "repo": repo(p.HeadRepoID)}, "base": M{"ref": p.BaseRef, "sha": p.BaseID, "repo": base}}
}

// CheckSuite is a check suite.
func (x Render) CheckSuite(r *core.Repo, s *core.CheckSuite) M {
	u := x.API("/repos/%s/check-suites/%d", r.Full(), s.ID)
	n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM check_runs WHERE suite_id=?", s.ID)
	var head any = M{"id": s.HeadID, "tree_id": "", "message": "", "timestamp": core.ISO(s.CreatedAt), "author": nil, "committer": nil}
	if c, err := x.S.Git(r).Commit(s.HeadID); err == nil {
		head = x.HeadCommit(c)
	}
	return M{"id": s.ID, "node_id": node.ID("CS", s.ID), "head_branch": null(s.HeadBranch), "head_sha": s.HeadID, "status": s.Status, "conclusion": null(s.Conclusion), "url": u, "before": null(s.Before), "after": s.HeadID, "pull_requests": []any{}, "app": x.CheckApp(s.App, s.AppID), "repository": x.MiniRepo(r),
		"created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt), "head_commit": head, "latest_check_runs_count": n, "check_runs_url": u + "/check-runs"}
}

// HeadCommit is a commit as events carry it.
func (x Render) HeadCommit(c *git.Commit) M {
	return M{"id": c.ID, "tree_id": c.Tree, "message": c.Message, "timestamp": c.Committer.When.Format("2006-01-02T15:04:05Z07:00"), "author": M{"name": c.Author.Name, "email": c.Author.Email}, "committer": M{"name": c.Committer.Name, "email": c.Committer.Email}}
}

// App is a program that uses the API.
func (x Render) App(a *core.App) M {
	n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM installations WHERE app_id=?", a.ID)
	p := a.Permissions.V
	if p == nil {
		p = map[string]string{}
	}
	return M{"id": a.ID, "slug": a.Slug, "node_id": node.ID("A", a.ID), "client_id": a.ClientID, "owner": x.UserID(a.OwnerID), "name": a.Name, "description": null(a.Desc), "external_url": pick(a.Website, x.S.Cfg.Instance.URL), "html_url": x.Web("/apps/%s", a.Slug), "created_at": core.ISO(a.CreatedAt), "updated_at": core.ISO(a.UpdatedAt),
		"permissions": p, "events": strs(a.Events.V), "installations_count": n}
}

// Installation is an app on an account.
func (x Render) Installation(a *core.App, i *core.Installation) M {
	o := x.S.UserByID(x.Ctx, i.OwnerID)
	p := i.Permissions.V
	if p == nil {
		p = map[string]string{}
	}
	web := x.Web("/settings/installations/%d", i.ID)
	if o.IsOrg() {
		web = x.Web("/organizations/%s/settings/installations/%d", o.Login, i.ID)
	}
	var by any
	if i.SuspendedBy != 0 {
		by = x.UserID(i.SuspendedBy)
	}
	return M{"id": i.ID, "account": x.User(o), "repository_selection": map[bool]string{true: "all", false: "selected"}[i.AllRepos], "access_tokens_url": x.API("/app/installations/%d/access_tokens", i.ID), "repositories_url": x.API("/installation/repositories"), "html_url": web,
		"app_id": a.ID, "app_slug": a.Slug, "client_id": a.ClientID, "target_id": o.ID, "target_type": kindName(o), "permissions": p, "events": strs(i.Events.V), "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt), "single_file_name": nil, "has_multiple_single_files": false, "single_file_paths": []string{},
		"suspended_by": by, "suspended_at": core.ISO(i.SuspendedAt), "contact_email": nil}
}

// Key is an SSH key of a person.
func (x Render) Key(k *core.SSHKey) M {
	p := "/user/keys/%d"
	if k.Use == "signing" {
		p = "/user/ssh_signing_keys/%d"
	}
	return M{"id": k.ID, "key": k.PublicKey, "url": x.API(p, k.ID), "title": k.Title, "created_at": core.ISO(k.CreatedAt), "verified": true, "read_only": k.ReadOnly, "last_used": core.ISO(k.UsedAt)}
}

// Event is an entry of an issue's history.
func (x Render) Event(r *core.Repo, i *core.Issue, e *core.IssueEvent) M {
	full := r.Full()
	m := M{"id": e.ID, "node_id": node.ID("EV", e.ID), "url": x.API("/repos/%s/issues/events/%d", full, e.ID), "actor": x.UserID(e.ActorID), "event": e.Event, "commit_id": null(e.CommitID), "commit_url": nil, "created_at": core.ISO(e.CreatedAt), "performed_via_github_app": nil}
	if e.CommitID != "" {
		m["commit_url"] = x.API("/repos/%s/commits/%s", full, e.CommitID)
	}
	d := e.Data.V
	switch e.Event {
	case "labeled", "unlabeled":
		m["label"] = M{"name": d["name"], "color": d["color"]}
	case "assigned", "unassigned":
		m["assignee"], m["assigner"] = x.UserID(e.Num("assignee")), x.UserID(e.ActorID)
	case "milestoned", "demilestoned":
		m["milestone"] = M{"title": d["title"]}
	case "renamed":
		m["rename"] = M{"from": d["from"], "to": d["to"]}
	case "closed":
		m["state_reason"] = d["state_reason"]
	case "locked":
		m["lock_reason"] = d["reason"]
	case "review_requested", "review_request_removed":
		m["review_requester"] = x.UserID(e.ActorID)
		if id := e.Num("reviewer"); id != 0 {
			m["requested_reviewer"] = x.UserID(id)
		} else if t, err := db.ByID[core.Team](x.Ctx, x.S.DB, e.Num("team")); err == nil {
			m["requested_team"] = x.Team(r.Owner, t)
		}
	case "review_dismissed":
		m["dismissed_review"] = M{"state": strings.ToLower(pick(e.Str("state"), "approved")), "review_id": e.Num("review"), "dismissal_message": d["message"]}
	}
	return m
}

// Hook is a webhook.
func (x Render) Hook(h *core.Hook) M {
	b := ""
	kind := "Repository"
	if h.RepoID != 0 {
		if r, err := x.S.RepoByID(x.Ctx, h.RepoID); err == nil {
			b = x.API("/repos/%s/hooks/%d", r.Full(), h.ID)
		}
	} else {
		kind = "Organization"
		b = x.API("/orgs/%s/hooks/%d", x.S.UserByID(x.Ctx, h.OrgID).Login, h.ID)
	}
	m := M{"type": kind, "id": h.ID, "name": "web", "active": h.Active, "events": strs(h.Events.V), "config": x.HookConfig(h), "updated_at": core.ISO(h.UpdatedAt), "created_at": core.ISO(h.CreatedAt), "url": b, "ping_url": b + "/pings", "deliveries_url": b + "/deliveries"}
	if h.RepoID != 0 {
		m["test_url"] = b + "/test"
		var code any
		if h.LastCode != 0 {
			code = h.LastCode
		}
		st := "unused"
		if h.LastMessage != "" {
			st = map[bool]string{true: "active", false: "failed"}[h.LastCode >= 200 && h.LastCode < 300]
		}
		m["last_response"] = M{"code": code, "status": st, "message": null(h.LastMessage)}
	}
	return m
}

// HookConfig is where a webhook goes.
func (x Render) HookConfig(h *core.Hook) M {
	m := M{"url": h.URL, "content_type": h.ContentType, "insecure_ssl": map[bool]string{true: "1", false: "0"}[h.Insecure]}
	if h.Secret != "" {
		m["secret"] = "********"
	}
	return m
}

// Snippet is a snippet. Files are given with their text when full is set.
func (x Render) Snippet(s *core.Snippet, full bool) M {
	b, web := x.API("/gists/%s", s.UID), x.Web("/gist/%s", s.UID)
	fs, _ := x.S.SnippetFiles(x.Ctx, s, "")
	files := M{}
	for _, f := range fs {
		lang, typ := core.FileType(f.Name)
		m := M{"filename": f.Name, "type": typ, "language": null(lang), "raw_url": web + "/raw/" + f.ID + "/" + esc(f.Name), "size": f.Size}
		if full {
			m["truncated"], m["encoding"] = f.Text == nil, "utf-8"
			m["content"] = ""
			if f.Text != nil {
				m["content"] = *f.Text
			}
		}
		files[f.Name] = m
	}
	o := x.UserID(s.OwnerID)
	return M{"url": b, "forks_url": b + "/forks", "commits_url": b + "/commits", "id": s.UID, "node_id": node.Of("G", s.UID), "git_pull_url": web + ".git", "git_push_url": web + ".git", "html_url": web, "files": files, "public": s.Public, "created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt),
		"description": null(s.Desc), "comments": s.Comments, "comments_enabled": true, "user": nil, "comments_url": b + "/comments", "owner": o, "truncated": false}
}

// Notification is an inbox entry.
func (x Render) Notification(n *core.Notification) any {
	r, err := x.S.RepoByID(x.Ctx, n.RepoID)
	if err != nil {
		return nil
	}
	b := x.API("/repos/%s", r.Full())
	sub := M{"title": n.Title, "url": nil, "latest_comment_url": nil, "type": n.Kind}
	switch n.Kind {
	case "Issue", "PullRequest":
		if i, err := db.ByID[core.Issue](x.Ctx, x.S.DB, n.SubjectID); err == nil {
			sub["url"] = fmt.Sprintf("%s/%s/%d", b, map[string]string{"Issue": "issues", "PullRequest": "pulls"}[n.Kind], i.Number)
			sub["latest_comment_url"] = sub["url"]
			if n.CommentID != 0 {
				sub["latest_comment_url"] = fmt.Sprintf("%s/issues/comments/%d", b, n.CommentID)
			}
		}
	case "Release":
		sub["url"] = fmt.Sprintf("%s/releases/%d", b, n.SubjectID)
		sub["latest_comment_url"] = sub["url"]
	}
	id := strconv.FormatInt(n.ID, 10)
	return M{"id": id, "repository": x.MiniRepo(r), "subject": sub, "reason": n.Reason, "unread": n.Unread, "updated_at": core.ISO(n.UpdatedAt), "last_read_at": core.ISO(n.ReadAt), "url": x.API("/notifications/threads/%s", id), "subscription_url": x.API("/notifications/threads/%s/subscription", id)}
}

// GitCommit is a commit object of the database API.
func (x Render) GitCommit(r *core.Repo, c *git.Commit) M {
	b := x.API("/repos/%s/git", r.Full())
	ps := []any{}
	for _, p := range c.Parents {
		ps = append(ps, M{"sha": p, "url": b + "/commits/" + p, "html_url": x.Web("/%s/commit/%s", r.Full(), p)})
	}
	return M{"sha": c.ID, "node_id": node.Of("C", strconv.FormatInt(r.ID, 10), c.ID), "url": b + "/commits/" + c.ID, "html_url": x.Web("/%s/commit/%s", r.Full(), c.ID), "author": gitUser(c.Author), "committer": gitUser(c.Committer), "message": c.Message, "tree": M{"sha": c.Tree, "url": b + "/trees/" + c.Tree}, "parents": ps,
		"verification": x.Verification(x.S.VerifyCommit(x.Ctx, c), c.Signature, c.Signed)}
}

var _ = slices.Contains[[]string]

// stackBase is the branch that the lowest pull request of a stack goes to.
func (x Render) stackBase(st *core.Stack) M {
	if l, err := x.S.StackPulls(x.Ctx, st.ID); err == nil && len(l) > 0 {
		return M{"ref": l[0].BaseRef, "sha": l[0].BaseID}
	}
	return M{"ref": "", "sha": ""}
}
