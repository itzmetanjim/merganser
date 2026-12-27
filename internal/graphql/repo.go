package graphql

import (
	"encoding/base64"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

func oneOf(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (e *E) can(r *core.Repo, l core.Level, perm string) bool {
	return r != nil && !(r.Archived && l > core.Read) && e.S.Can(e.ctx, r, l, perm)
}

// numbered finds an issue or a pull request by number.
func (e *E) numbered(r *core.Repo, n int64) any {
	i, err := e.S.IssueByNumber(e.ctx, r, n)
	if err != nil {
		return nil
	}
	if !e.need(r, "issues") && !(i.IsPull && e.need(r, "pull_requests")) {
		return nil
	}
	return e.asIssue(i)
}

func (e *E) refs(r *core.Repo, prefix string) []*ref {
	var out []*ref
	if !visibleRef(prefix) {
		return out
	}
	m, _ := e.S.Git(r).RefMap(e.ctx, prefix)
	for n, id := range m {
		out = append(out, &ref{r, n, id})
	}
	return out
}

func visibleRef(n string) bool {
	return strings.HasPrefix(n, "refs/heads/") || strings.HasPrefix(n, "refs/tags/") || strings.HasPrefix(n, "refs/pull/")
}

func (e *E) branch(r *core.Repo, name string) any {
	if r == nil {
		return nil
	}
	id, err := e.S.Git(r).RefID("refs/heads/" + name)
	if err != nil {
		return nil
	}
	return &ref{r, "refs/heads/" + name, id}
}

func (e *E) languages(r *core.Repo) []*langSize {
	var l []*langSize
	for n, s := range r.Languages.V {
		l = append(l, &langSize{n, s})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].size > l[j].size || l[i].size == l[j].size && l[i].name < l[j].name })
	return l
}

type langSize struct {
	name string
	size int64
}

func (e *E) actors(l []*core.User, a A) *Conn {
	if q := strings.ToLower(a.str("query")); q != "" {
		l = slices.DeleteFunc(l, func(u *core.User) bool {
			return !strings.Contains(u.Lower, q) && !strings.Contains(strings.ToLower(u.Name), q)
		})
	}
	if s := a.str("loginNames"); s != "" {
		names := strings.Split(strings.ToLower(s), ",")
		l = slices.DeleteFunc(l, func(u *core.User) bool { return !slices.Contains(names, u.Lower) })
	}
	return mem(l)
}

func (e *E) assignable(r *core.Repo, a A) any {
	l, err := e.S.Collaborators(e.ctx, r, "")
	if err != nil {
		return err
	}
	return e.actors(l, a)
}

func setting(f func(s *core.RepoSettings) any) func(r *core.Repo) any {
	return func(r *core.Repo) any { return f(&r.Settings.V) }
}

func init() {
	repoPath := func(e *E, r *core.Repo) string { return "/" + e.S.Owner(e.ctx, r).Login + "/" + r.Name }
	def[*core.Repo]("Repository", links(map[string]any{
		"id": func(r *core.Repo) any { return node.ID("R", r.ID) }, "databaseId": "ID", "fullDatabaseId": "ID", "name": "Name", "createdAt": "CreatedAt", "updatedAt": "UpdatedAt", "pushedAt": "PushedAt",
		"nameWithOwner":        func(e *E, r *core.Repo) any { return repoPath(e, r)[1:] },
		"owner":                func(e *E, r *core.Repo) any { return e.S.Owner(e.ctx, r) },
		"description":          "Desc",
		"descriptionHTML":      func(e *E, r *core.Repo) any { return e.html(r, r.Desc, "line") },
		"shortDescriptionHTML": func(e *E, r *core.Repo) any { return e.html(r, r.Desc, "line") },
		"homepageUrl":          "Homepage",
		"objectFormat":         func(r *core.Repo) any { return string(r.Format) },
		"isPrivate":            func(r *core.Repo) any { return r.Private() },
		"visibility":           "Visibility",
		"isArchived":           "Archived",
		"archivedAt": func(r *core.Repo) any {
			if r.Archived {
				return r.UpdatedAt
			}
			return nil
		},
		"isDisabled": "Disabled", "isTemplate": "Template",
		"isFork":           func(r *core.Repo) any { return r.ForkOf != 0 },
		"isEmpty":          func(r *core.Repo) any { return r.PushedAt == 0 },
		"isMirror":         func(r *core.Repo) any { return r.Mirror.V != nil && !r.Mirror.V.Push },
		"isLocked":         false,
		"isInOrganization": func(e *E, r *core.Repo) any { return e.S.Owner(e.ctx, r).IsOrg() },
		"isBlankIssuesEnabled": func(e *E, r *core.Repo) any {
			_, _, ok := e.S.IssueTemplates(e.ctx, r)
			return ok
		},
		"isUserConfigurationRepository": func(e *E, r *core.Repo) any { return strings.EqualFold(r.Name, e.S.Owner(e.ctx, r).Login) },
		"isSecurityPolicyEnabled":       func(e *E, r *core.Repo) any { return e.S.Health(e.ctx, r)["security"] != "" },
		"mirrorUrl": func(r *core.Repo) any {
			if r.Mirror.V != nil && !r.Mirror.V.Push {
				return r.Mirror.V.URL
			}
			return nil
		},
		"sshUrl":    func(e *E, r *core.Repo) any { return e.S.Cfg.CloneSSH(repoPath(e, r)[1:]) },
		"diskUsage": func(r *core.Repo) any { return r.Size / 1024 },
		"forkCount": "Forks", "stargazerCount": "Stars",
		"hasIssuesEnabled":              func(e *E, r *core.Repo) any { return e.S.IssuesOn(r) },
		"hasPullRequestsEnabled":        func(e *E, r *core.Repo) any { return e.S.PullsOn(r) },
		"hasWikiEnabled":                func(e *E, r *core.Repo) any { return e.S.WikiOn(r) },
		"hasDiscussionsEnabled":         func(e *E, r *core.Repo) any { return e.S.DiscussionsOn(r) },
		"hasProjectsEnabled":            func(e *E, r *core.Repo) any { return e.S.Cfg.Components.Projects && !r.Settings.V.NoProjects },
		"hasSponsorshipsEnabled":        false,
		"hasVulnerabilityAlertsEnabled": func(e *E, r *core.Repo) any { return e.S.AlertsOn(r, "dependency") },
		"forkingAllowed":                setting(func(s *core.RepoSettings) any { return !s.NoFork }),
		"mergeCommitAllowed":            setting(func(s *core.RepoSettings) any { return !s.NoMergeCommit }),
		"squashMergeAllowed":            setting(func(s *core.RepoSettings) any { return !s.NoSquash }),
		"rebaseMergeAllowed":            setting(func(s *core.RepoSettings) any { return !s.NoRebase }),
		"autoMergeAllowed":              setting(func(s *core.RepoSettings) any { return s.AutoMerge }),
		"deleteBranchOnMerge":           setting(func(s *core.RepoSettings) any { return s.DeleteBranch }),
		"allowUpdateBranch":             setting(func(s *core.RepoSettings) any { return s.UpdateBranch }),
		"webCommitSignoffRequired":      setting(func(s *core.RepoSettings) any { return s.Signoff }),
		"squashMergeCommitTitle":        setting(func(s *core.RepoSettings) any { return oneOf(s.SquashTitle, "COMMIT_OR_PR_TITLE") }),
		"squashMergeCommitMessage":      setting(func(s *core.RepoSettings) any { return oneOf(s.SquashMessage, "COMMIT_MESSAGES") }),
		"mergeCommitTitle":              setting(func(s *core.RepoSettings) any { return oneOf(s.MergeTitle, "MERGE_MESSAGE") }),
		"mergeCommitMessage":            setting(func(s *core.RepoSettings) any { return oneOf(s.MergeMessage, "PR_TITLE") }),
		"pullRequestCreationPolicy": setting(func(s *core.RepoSettings) any {
			return map[bool]string{false: "ALL", true: "COLLABORATORS_ONLY"}[s.PullsByWrite]
		}),
		"viewerDefaultMergeMethod": setting(func(s *core.RepoSettings) any {
			switch {
			case !s.NoMergeCommit:
				return "MERGE"
			case !s.NoSquash:
				return "SQUASH"
			}
			return "REBASE"
		}),
		"viewerPermission": func(e *E, r *core.Repo) any {
			l := e.S.Role(e.ctx, core.From(e.ctx), r)
			if l == core.None {
				return nil
			}
			return l.String()
		},
		"viewerCanAdminister":   func(e *E, r *core.Repo) any { return e.S.Can(e.ctx, r, core.Admin, "administration") },
		"viewerCanCreateIssues": func(e *E, r *core.Repo) any { return e.me() != 0 && !r.Archived && e.S.IssuesOn(r) },
		"viewerCanSubscribe":    func(e *E) any { return e.me() != 0 },
		"viewerCanUpdateTopics": func(e *E, r *core.Repo) any { return e.can(r, core.Admin, "administration") },
		"viewerHasStarred":      func(e *E, r *core.Repo) any { return e.S.Starred(e.ctx, e.me(), r.ID) },
		"viewerSubscription": func(e *E, r *core.Repo) any {
			switch e.S.WatchMode(e.ctx, e.me(), r.ID) {
			case "ignore":
				return "IGNORED"
			case "all":
				return "SUBSCRIBED"
			}
			return "UNSUBSCRIBED"
		},
		"viewerDefaultCommitEmail": func(e *E) any {
			if u := e.viewer(); u != nil {
				return e.S.CommitPerson(e.ctx, u).Email
			}
			return nil
		},
		"viewerPossibleCommitEmails": func(e *E) any {
			u := e.viewer()
			if u == nil {
				return nil
			}
			out := []string{}
			if l, err := e.S.Emails(e.ctx, u.ID); err == nil {
				for _, m := range l {
					if m.Verified {
						out = append(out, m.Email)
					}
				}
			}
			return append(out, e.S.Noreply(u))
		},
		"projectsUrl":              func(e *E, r *core.Repo) any { return e.web("%s/projects", repoPath(e, r)) },
		"projectsResourcePath":     func(e *E, r *core.Repo) any { return repoPath(e, r) + "/projects" },
		"securityPolicyUrl":        func(e *E, r *core.Repo) any { return e.web("%s/security/policy", repoPath(e, r)) },
		"openGraphImageUrl":        func(e *E, r *core.Repo) any { return e.R.AvatarURL(e.S.Owner(e.ctx, r)) },
		"usesCustomOpenGraphImage": false,
		"parent": func(e *E, r *core.Repo) any {
			if r.ForkOf == 0 {
				return nil
			}
			return e.seen(r.ForkOf)
		},
		"templateRepository": func(e *E, r *core.Repo) any {
			if r.TemplateID == 0 {
				return nil
			}
			return e.seen(r.TemplateID)
		},
		"licenseInfo": func(r *core.Repo) any { return licenseOf(r.License) },
		"primaryLanguage": func(r *core.Repo) any {
			if r.Language == "" {
				return nil
			}
			return language(r.Language)
		},
		"languages": func(e *E, r *core.Repo, a A) any {
			l := e.languages(r)
			if a.in("orderBy").str("direction") == "ASC" {
				slices.Reverse(l)
			}
			c := mem(wrap(l, func(x *langSize) language { return language(x.name) }))
			total := int64(0)
			for _, x := range l {
				total += x.size
			}
			c.edge = func(i int, _ any) F { return F{"size": l[i].size} }
			return c.with(F{"totalSize": total})
		},
		"repositoryTopics": func(r *core.Repo) any {
			return mem(wrap(r.Topics.V, func(s string) F { return F{"topic": topic(s), "id": node.Of("RT", itoa(r.ID), s), "name": s} }))
		},
		"repositoryCustomPropertyValues": func(r *core.Repo) any {
			var l []F
			for k, v := range r.Properties.V {
				l = append(l, F{"propertyName": k, "value": v})
			}
			slices.SortFunc(l, func(x, y F) int { return strings.Compare(x["propertyName"].(string), y["propertyName"].(string)) })
			return mem(l)
		},

		"defaultBranchRef": func(e *E, r *core.Repo) any {
			if !e.need(r, "contents") {
				return nil
			}
			return e.branch(r, r.Branch)
		},
		"ref": func(e *E, r *core.Repo, a A) any {
			if !e.need(r, "contents") {
				return nil
			}
			q, g := a.str("qualifiedName"), e.S.Git(r)
			for _, n := range []string{q, "refs/heads/" + q, "refs/tags/" + q, "refs/" + q} {
				if visibleRef(n) {
					if id, err := g.RefID(n); err == nil {
						return &ref{r, n, id}
					}
				}
			}
			return nil
		},
		"refs": func(e *E, r *core.Repo, a A) any {
			if !e.need(r, "contents") {
				return nil
			}
			p := strings.TrimSuffix(a.str("refPrefix"), "/") + "/"
			l := e.refs(r, p)
			if q := strings.ToLower(a.str("query")); q != "" {
				l = slices.DeleteFunc(l, func(x *ref) bool { return !strings.Contains(strings.ToLower(strings.TrimPrefix(x.name, p)), q) })
			}
			o := a.in("orderBy")
			when := map[string]int64{}
			byDate := o.str("field") == "TAG_COMMIT_DATE"
			if byDate {
				s, _ := e.S.Git(r).Refs(e.ctx, "", 0, p)
				for _, x := range s {
					when[x.Name] = x.When.Unix()
				}
			}
			slices.SortFunc(l, func(x, y *ref) int {
				if byDate && when[x.name] != when[y.name] {
					return int(when[x.name] - when[y.name])
				}
				return strings.Compare(x.name, y.name)
			})
			if o.str("direction") == "DESC" || a.str("direction") == "DESC" {
				slices.Reverse(l)
			}
			return mem(l)
		},
		"object": func(e *E, r *core.Repo, a A) any {
			if !e.need(r, "contents") {
				return nil
			}
			s := a.str("oid")
			if s == "" {
				s = a.str("expression")
			}
			if s == "" {
				return nil
			}
			if o, err := e.S.Git(r).Stat(s); err == nil {
				return e.gitObject(r, o.ID)
			}
			if id := e.S.MapID(e.ctx, r, s); id != "" {
				return e.gitObject(r, id)
			}
			return nil
		},

		"issue": func(e *E, r *core.Repo, a A) any {
			if i, ok := e.numbered(r, a.int("number")).(*core.Issue); ok {
				return i
			}
			return fail("NOT_FOUND", "Could not resolve to an Issue with the number of %d.", a.int("number"))
		},
		"pullRequest": func(e *E, r *core.Repo, a A) any {
			if i, ok := e.numbered(r, a.int("number")).(*core.Pull); ok {
				return i
			}
			return fail("NOT_FOUND", "Could not resolve to a PullRequest with the number of %d.", a.int("number"))
		},
		"issueOrPullRequest": func(e *E, r *core.Repo, a A) any {
			if i := e.numbered(r, a.int("number")); i != nil {
				return i
			}
			return fail("NOT_FOUND", "Could not resolve to an issue or pull request with the number of %d.", a.int("number"))
		},
		"issues": func(e *E, r *core.Repo, a A) any {
			if err := e.S.Need(e.ctx, r, core.Read, "issues"); err != nil {
				return err
			}
			if !e.S.IssuesOn(r) {
				return mem([]any{})
			}
			return e.issueList(core.IssueFilter{Repo: r.ID, All: true}, a, false)
		},
		"pullRequests": func(e *E, r *core.Repo, a A) any {
			if err := e.S.Need(e.ctx, r, core.Read, "pull_requests"); err != nil {
				return err
			}
			return e.issueList(core.IssueFilter{Repo: r.ID, All: true}, a, true)
		},
		"pinnedIssues": func(e *E, r *core.Repo) any {
			return rows(e, "WHERE t.repo_id=? AND t.pinned=1", "t.id", []any{r.ID}, func(i *core.Issue) F {
				return F{"id": node.ID("PI", i.ID), "databaseId": i.ID, "issue": i, "repository": r, "pinnedBy": e.user(i.AuthorID)}
			})
		},
		"label": func(e *E, r *core.Repo, a A) any {
			l, err := e.S.Label(e.ctx, r.ID, a.str("name"))
			if err != nil {
				return nil
			}
			return &label{r, l}
		},
		"labels": func(e *E, r *core.Repo, a A) any {
			l, err := e.S.RepoLabels(e.ctx, r.ID)
			if err != nil {
				return err
			}
			if q := strings.ToLower(a.str("query")); q != "" {
				l = slices.DeleteFunc(l, func(x *core.Label) bool {
					return !strings.Contains(x.Lower, q) && !strings.Contains(strings.ToLower(x.Desc), q)
				})
			}
			if o := a.in("orderBy"); o.str("field") == "CREATED_AT" || !a.has("orderBy") {
				slices.SortFunc(l, func(x, y *core.Label) int { return int(x.ID - y.ID) })
			}
			if a.in("orderBy").str("direction") == "DESC" {
				slices.Reverse(l)
			}
			return mem(wrap(l, func(x *core.Label) *label { return &label{r, x} }))
		},
		"milestone": func(e *E, r *core.Repo, a A) any {
			m, err := e.S.Milestone(e.ctx, r.ID, a.int("number"))
			if err != nil {
				return nil
			}
			return &milestone{r, m}
		},
		"milestones": func(e *E, r *core.Repo, a A) any {
			st := "all"
			if s := a.strs("states"); len(s) == 1 {
				st = strings.ToLower(s[0])
			}
			l, err := e.S.Milestones(e.ctx, r.ID, st)
			if err != nil {
				return err
			}
			if q := strings.ToLower(a.str("query")); q != "" {
				l = slices.DeleteFunc(l, func(m *core.Milestone) bool { return !strings.Contains(strings.ToLower(m.Title), q) })
			}
			o := a.in("orderBy")
			slices.SortStableFunc(l, func(x, y *core.Milestone) int {
				n := x.Number - y.Number
				switch o.str("field") {
				case "DUE_DATE":
					n = x.DueOn - y.DueOn
				case "UPDATED_AT":
					n = x.UpdatedAt - y.UpdatedAt
				}
				if o.str("direction") == "DESC" {
					n = -n
				}
				return int(n)
			})
			return mem(wrap(l, func(m *core.Milestone) *milestone { return &milestone{r, m} }))
		},
		"assignableUsers":  func(e *E, r *core.Repo, a A) any { return e.assignable(r, a) },
		"mentionableUsers": func(e *E, r *core.Repo, a A) any { return e.assignable(r, a) },
		"suggestedActors":  func(e *E, r *core.Repo, a A) any { return e.assignable(r, a) },
		"collaborators": func(e *E, r *core.Repo, a A) any {
			if !e.S.Can(e.ctx, r, core.Write, "metadata") {
				return nil
			}
			l, err := e.S.Collaborators(e.ctx, r, strings.ToLower(a.str("affiliation")))
			if err != nil {
				return err
			}
			if a.has("login") {
				l = slices.DeleteFunc(l, func(u *core.User) bool { return !strings.EqualFold(u.Login, a.str("login")) })
			}
			c := e.actors(l, a)
			c.edge = func(_ int, x any) F { return F{"permission": e.S.UserRole(e.ctx, x.(*core.User), r).String()} }
			return c
		},
		"stargazers": func(e *E, r *core.Repo, a A) any {
			dir := map[bool]string{true: "DESC", false: "ASC"}[a.in("orderBy").str("direction") == "DESC"]
			c := e.people("WHERE t.id IN (SELECT user_id FROM stars WHERE repo_id=?)", "(SELECT created_at FROM stars s WHERE s.repo_id="+itoa(r.ID)+" AND s.user_id=t.id) "+dir, r.ID)
			c.edge = func(_ int, x any) F {
				n, _ := e.S.DB.Int(e.ctx, "SELECT created_at FROM stars WHERE repo_id=? AND user_id=?", r.ID, x.(*core.User).ID)
				return F{"starredAt": n}
			}
			return c
		},
		"watchers": func(e *E, r *core.Repo) any {
			return e.people("WHERE t.id IN (SELECT user_id FROM watches WHERE repo_id=? AND mode<>'ignore')", "t.id", r.ID)
		},
		"forks": func(e *E, r *core.Repo, a A) any { return e.repoList(core.RepoFilter{ForksOf: r.ID}, a) },

		"release": func(e *E, r *core.Repo, a A) any {
			x, err := e.S.ReleaseByTag(e.ctx, r, a.str("tagName"))
			if err != nil {
				return nil
			}
			return &release{r, x}
		},
		"latestRelease": func(e *E, r *core.Repo) any {
			x, err := e.S.LatestRelease(e.ctx, r.ID)
			if err != nil || x == nil || !e.need(r, "contents") {
				return nil
			}
			return &release{r, x}
		},
		"releases": func(e *E, r *core.Repo, a A) any {
			l, err := e.S.Releases(e.ctx, r)
			if err != nil {
				return err
			}
			o := a.in("orderBy")
			slices.SortStableFunc(l, func(x, y *core.Release) int {
				n := int(x.CreatedAt - y.CreatedAt)
				if o.str("field") == "NAME" {
					n = strings.Compare(x.Name, y.Name)
				}
				if o.str("direction") != "ASC" {
					return -n
				}
				return n
			})
			return mem(wrap(l, func(x *core.Release) *release { return &release{r, x} }))
		},
		"commitComments": func(e *E, r *core.Repo) any {
			return rows(e, "WHERE t.kind='commit' AND t.repo_id=?", "t.id", []any{r.ID}, func(c *core.Comment) *comment { return &comment{r, c} })
		},
		"issueTemplates": func(e *E, r *core.Repo) any {
			l, _, _ := e.S.IssueTemplates(e.ctx, r)
			out := []any{}
			for _, t := range l {
				if t.Name == "" || t.Form() {
					continue
				}
				us, _ := e.S.UsersByLogin(e.ctx, t.Assignees)
				var ls []*label
				for _, n := range t.Labels {
					if x, err := e.S.Label(e.ctx, r.ID, n); err == nil {
						ls = append(ls, &label{r, x})
					}
				}
				var ty any
				if ts, err := e.S.IssueTypes(e.ctx, r.OwnerID); err == nil {
					for _, x := range ts {
						if strings.EqualFold(x.Name, t.Type) {
							ty = x
						}
					}
				}
				out = append(out, F{"name": t.Name, "about": t.About, "body": t.Body, "title": t.Title, "filename": t.File, "assignees": mem(us), "labels": mem(ls), "type": ty})
			}
			return out
		},
		"pullRequestTemplates": func(e *E, r *core.Repo) any {
			names, text := e.S.PullTemplates(e.ctx, r)
			return wrap(names, func(n string) F { return F{"filename": n, "body": text[n], "repository": r} })
		},
		"contactLinks": func(e *E, r *core.Repo) any {
			_, l, _ := e.S.IssueTemplates(e.ctx, r)
			return wrap(l, func(x core.ContactLink) F { return F{"name": x.Name, "about": x.About, "url": x.URL} })
		},
		"fundingLinks": func(e *E, r *core.Repo) any { return []any{} },
		"codeowners": func(e *E, r *core.Repo, a A) any {
			rev := oneOf(a.str("refName"), r.Branch)
			o := e.S.CodeOwners(r, rev)
			if o == nil || o.Path == "" {
				return nil
			}
			return F{"errors": wrap(o.Errors, func(x core.OwnerError) F {
				return F{"line": x.Line, "column": 1, "kind": x.Kind, "message": x.Kind + " on line " + strconv.Itoa(x.Line) + ": " + x.Source, "source": x.Source, "path": o.Path, "suggestion": x.Suggestion}
			})}
		},
		"deployKeys": func(e *E, r *core.Repo) any {
			if !e.S.Can(e.ctx, r, core.Admin, "administration") {
				return mem([]any{})
			}
			return rows(e, "WHERE t.repo_id=? AND t.use='deploy'", "t.id", []any{r.ID}, func(k *core.SSHKey) F {
				return F{"id": node.ID("DK", k.ID), "key": k.PublicKey, "title": k.Title, "readOnly": k.ReadOnly, "createdAt": k.CreatedAt, "verified": true, "enabled": true}
			})
		},
		"branchProtectionRules": func(e *E, r *core.Repo) any {
			l, err := e.S.Rulesets(e.ctx, r, false)
			if err != nil {
				return err
			}
			var out []*rule
			for _, s := range l {
				if s.Classic {
					out = append(out, &rule{r, s})
				}
			}
			return mem(out)
		},
		"rulesets": func(e *E, r *core.Repo, a A) any {
			l, err := e.S.Rulesets(e.ctx, r, !a.has("includeParents") || a.bool("includeParents"))
			if err != nil {
				return err
			}
			var out []*rule
			for _, s := range l {
				if !s.Classic && (!a.has("targets") || slices.Contains(a.strs("targets"), strings.ToUpper(s.Target))) {
					out = append(out, &rule{r, s})
				}
			}
			return mem(out)
		},
		"mergeQueue": func(e *E, r *core.Repo, a A) any { return e.queue(r, oneOf(a.str("branch"), r.Branch)) },
		"deployments": func(e *E, r *core.Repo, a A) any {
			q, args := "WHERE t.repo_id=?", []any{r.ID}
			if l := a.strs("environments"); len(l) > 0 {
				q, args = q+" AND t.environment IN (?)", append(args, l)
			}
			dir := map[bool]string{true: "DESC", false: "ASC"}[a.in("orderBy").str("direction") == "DESC"]
			return rows(e, q, "t.id "+dir, args, func(d *core.Deployment) *deployment { return &deployment{r, d} })
		},
		"environments": func(e *E, r *core.Repo) any {
			l, err := e.S.Environments(e.ctx, r.ID)
			return memOr(wrap(l, func(x *core.Environment) F { return F{"id": node.ID("EN", x.ID), "databaseId": x.ID, "name": x.Name} }), err)
		},
		"environment": func(e *E, r *core.Repo, a A) any {
			x, err := e.S.Environment(e.ctx, r.ID, a.str("name"))
			if err != nil {
				return nil
			}
			return F{"id": node.ID("EN", x.ID), "databaseId": x.ID, "name": x.Name}
		},
		"issueType": func(e *E, r *core.Repo, a A) any {
			l, _ := e.S.IssueTypes(e.ctx, r.OwnerID)
			for _, t := range l {
				if strings.EqualFold(t.Name, a.str("name")) {
					return t
				}
			}
			return nil
		},
		"issueTypes": func(e *E, r *core.Repo) any {
			if !e.S.Owner(e.ctx, r).IsOrg() {
				return nil
			}
			l, err := e.S.IssueTypes(e.ctx, r.OwnerID)
			return memOr(l, err)
		},

		"discussion": func(e *E, r *core.Repo, a A) any {
			d, err := e.S.Discussion(e.ctx, r, a.int("number"))
			if err != nil {
				return fail("NOT_FOUND", "Could not resolve to a Discussion with the number of %d.", a.int("number"))
			}
			return &discussion{r, d}
		},
		"discussions": func(e *E, r *core.Repo, a A) any {
			if !e.S.DiscussionsOn(r) {
				return mem([]any{})
			}
			f := core.DiscussionFilter{Answered: a.flag("answered"), Sort: "updated"}
			if a.has("categoryId") {
				if c, ok := e.node(a.str("categoryId")).(*category); ok {
					f.Category = c.c.ID
				}
			}
			if s := a.strs("states"); len(s) == 1 {
				f.State = strings.ToLower(s[0])
			}
			o := a.in("orderBy")
			if o.str("field") == "CREATED_AT" {
				f.Sort = "created"
			}
			return paged(func(page, per int) ([]*discussion, int, error) {
				f.Page, f.Per = page, per
				return mapped(func(d *core.Discussion) *discussion { return &discussion{r, d} })(e.S.Discussions(e.ctx, r, f))
			})
		},
		"discussionCategories": func(e *E, r *core.Repo) any {
			if !e.S.DiscussionsOn(r) {
				return mem([]any{})
			}
			l, err := e.S.Categories(e.ctx, r)
			return memOr(wrap(l, func(c *core.Category) *category { return &category{r, c} }), err)
		},
		"discussionCategory": func(e *E, r *core.Repo, a A) any {
			l, _ := e.S.Categories(e.ctx, r)
			for _, c := range l {
				if c.Slug == a.str("slug") {
					return &category{r, c}
				}
			}
			return nil
		},
		"pinnedDiscussions": func(e *E, r *core.Repo) any {
			return rows(e, "WHERE t.repo_id=? AND t.pinned=1", "t.id", []any{r.ID}, func(d *core.Discussion) F {
				return F{"id": node.ID("PD", d.ID), "databaseId": d.ID, "discussion": &discussion{r, d}, "repository": r, "pinnedBy": e.user(d.AuthorID), "createdAt": d.CreatedAt, "updatedAt": d.UpdatedAt}
			})
		},
		"projectV2": func(e *E, r *core.Repo, a A) any {
			l, _ := e.S.RepoProjects(e.ctx, r.ID)
			for _, p := range l {
				if p.Number == a.int("number") {
					return p
				}
			}
			return nil
		},
		"projectsV2": func(e *E, r *core.Repo, a A) any {
			l, err := e.S.RepoProjects(e.ctx, r.ID)
			return e.projectList(l, err, a)
		},
	}, repoPath))
	made("RepositoryCustomPropertyValue", "propertyName value")
	made("RepositoryContactLink", "name about url")
	made("PullRequestTemplate", "filename body repository")
	made("FundingLink", "platform url")
	made("RepositoryCodeowners", "errors")
	made("RepositoryCodeownersError", "line column kind message source path suggestion")
	made("DeployKey", "id key title readOnly createdAt verified enabled")
	made("Environment", "id databaseId name")
	made("PinnedIssue", "id databaseId issue repository pinnedBy")
	made("PinnedDiscussion", "id databaseId discussion repository pinnedBy createdAt updatedAt")
	def[F]("IssueTemplate", map[string]any{})
	for _, f := range strings.Fields("name about body title filename assignees labels type") {
		def[F]("IssueTemplate", map[string]any{f: func(e *E, o F, a A) any { return o[f] }})
	}
	made("RepositoryTopic", "id topic")
	def[F]("RepositoryTopic", links(map[string]any{}, func(e *E, o F) string { return "/topics/" + o["name"].(string) }))
	def[topic]("Topic", map[string]any{
		"id": func(t topic) any { return node.Of("TO", string(t)) }, "name": func(t topic) any { return string(t) }, "relatedTopics": func(t topic) any { return []any{} },
		"stargazerCount": 0, "viewerHasStarred": false,
		"repositories": func(e *E, t topic, a A) any { return e.repoList(core.RepoFilter{Topic: string(t)}, a) },
	})
	def[language]("Language", map[string]any{
		"id": func(l language) any { return node.Of("LG", string(l)) }, "name": func(l language) any { return string(l) }, "color": func(l language) any { return core.LanguageColor(string(l)) },
	})
	gitObjects()
	releases()
}

func (e *E) queue(r *core.Repo, base string) any {
	l, err := e.S.RulesFor(e.ctx, r, "refs/heads/"+base)
	if err != nil {
		return nil
	}
	for _, x := range l {
		if x.Type == "merge_queue" {
			return &queue{r, base}
		}
	}
	return nil
}

func gitObjects() {
	obj := func(r *core.Repo, id string) map[string]any {
		return map[string]any{"oid": id, "abbreviatedOid": id[:min(7, len(id))], "repository": r}
	}
	common := func(kind string, get func(o any) (*core.Repo, string)) map[string]any {
		m := map[string]any{"id": func(e *E, o any) any { r, id := get(o); return node.Of(kind, itoa(r.ID), id) }}
		for _, k := range []string{"oid", "abbreviatedOid", "repository"} {
			m[k] = func(e *E, o any) any { r, id := get(o); return obj(r, id)[k] }
		}
		m["commitResourcePath"] = func(e *E, o any) any { r, id := get(o); return "/" + r.Full() + "/commit/" + id }
		m["commitUrl"] = func(e *E, o any) any { r, id := get(o); return e.web("/%s/commit/%s", r.Full(), id) }
		return m
	}
	def[any]("Commit", common("C", func(o any) (*core.Repo, string) { c := o.(*commit); return c.r, c.c.ID }))
	def[any]("Tree", common("TREE", func(o any) (*core.Repo, string) { c := o.(*tree); return c.r, c.id }))
	def[any]("Blob", common("B", func(o any) (*core.Repo, string) { c := o.(*blob); return c.r, c.id }))
	def[any]("Tag", common("TA", func(o any) (*core.Repo, string) { c := o.(*tag); return c.r, c.t.ID }))

	stat := func(e *E, c *commit) [3]int {
		k := "stat:" + c.c.ID
		if v, ok := e.memo[k].([3]int); ok {
			return v
		}
		v := [3]int{}
		if l, err := e.S.Git(c.r).Diff(e.ctx, c.c.Parent(), c.c.ID, git.DiffOptions{}); err == nil {
			v[0], v[1] = git.Stat(l)
			v[2] = len(l)
		}
		e.memo[k] = v
		return v
	}
	def[*commit]("Commit", links(map[string]any{
		"message": func(c *commit) any { return c.c.Message }, "messageHeadline": func(c *commit) any { return kept(c.c.Title()) }, "messageBody": func(c *commit) any { return kept(c.c.Body()) },
		"messageHeadlineHTML": func(e *E, c *commit) any { return kept(e.html(c.r, c.c.Title(), "line")) },
		"messageBodyHTML":     func(e *E, c *commit) any { return kept(e.html(c.r, c.c.Body(), "commit")) },
		"author":              func(c *commit) any { return &person{c.c.Author} }, "committer": func(c *commit) any { return &person{c.c.Committer} },
		"authors": func(c *commit) any {
			l := []*person{{c.c.Author}}
			for _, p := range c.c.CoAuthors() {
				p.When = c.c.Author.When
				l = append(l, &person{p})
			}
			return mem(l)
		},
		"authoredDate": func(c *commit) any { return c.c.Author.When }, "committedDate": func(c *commit) any { return c.c.Committer.When },
		"authoredByCommitter": func(c *commit) any {
			return c.c.Author.Email == c.c.Committer.Email && c.c.Author.Name == c.c.Committer.Name
		},
		"committedViaWeb":         func(e *E, c *commit) any { return c.c.Committer.Email == e.S.WebCommitter().Email },
		"additions":               func(e *E, c *commit) any { return stat(e, c)[0] },
		"deletions":               func(e *E, c *commit) any { return stat(e, c)[1] },
		"changedFilesIfAvailable": func(e *E, c *commit) any { return stat(e, c)[2] },
		"parents": func(e *E, c *commit) any {
			l, err := e.S.Git(c.r).Commits(c.c.Parents)
			return memOr(commits(c.r, l), err)
		},
		"tree":             func(c *commit) any { return &tree{c.r, c.c.Tree} },
		"treeUrl":          func(e *E, c *commit) any { return e.web("/%s/tree/%s", c.r.Full(), c.c.ID) },
		"treeResourcePath": func(c *commit) any { return "/" + c.r.Full() + "/tree/" + c.c.ID },
		"zipballUrl":       func(e *E, c *commit) any { return e.R.API("/repos/%s/zipball/%s", c.r.Full(), c.c.ID) },
		"tarballUrl":       func(e *E, c *commit) any { return e.R.API("/repos/%s/tarball/%s", c.r.Full(), c.c.ID) },
		"file": func(e *E, c *commit, a A) any {
			x, err := e.S.Git(c.r).Entry(e.ctx, c.c.ID, a.str("path"))
			if err != nil || x == nil {
				return nil
			}
			return &treeEntry{c.r, x, c.c.ID}
		},
		"history": func(e *E, c *commit, a A) any {
			o := git.LogOptions{Rev: c.c.ID, Path: a.str("path")}
			if w := a.in("author"); len(w.m) > 0 {
				l := w.strs("emails")
				if u, ok := e.node(w.str("id")).(*core.User); ok {
					ms, _ := e.S.Emails(e.ctx, u.ID)
					for _, m := range ms {
						l = append(l, m.Email)
					}
					l = append(l, e.S.Noreply(u))
				}
				if len(l) == 0 {
					return mem([]any{})
				}
				o.Author = strings.Join(l, `\|`)
			}
			if a.has("since") {
				o.Since = time.Unix(core.ParseTime(a.str("since")), 0)
			}
			if a.has("until") {
				o.Until = time.Unix(core.ParseTime(a.str("until")), 0)
			}
			g := e.S.Git(c.r)
			return &Conn{total: func() (int, error) { return g.Count(e.ctx, o) }, fetch: func(off, n int) ([]any, error) {
				if n == 0 {
					return nil, nil
				}
				p := o
				p.Skip, p.Limit = off, n
				l, err := g.Log(e.ctx, p)
				return wrap(l, func(x *git.Commit) any { return &commit{c.r, x} }), err
			}}
		},
		"blame": func(e *E, c *commit, a A) any {
			l, err := e.S.Git(c.r).Blame(e.ctx, c.c.ID, a.str("path"))
			if err != nil {
				return core.ErrNotFound
			}
			var out []F
			for i, x := range l {
				if i > 0 && l[i-1].Commit.ID == x.Commit.ID {
					out[len(out)-1]["endingLine"] = x.Line
					continue
				}
				age := min(10, 1+int(time.Since(x.Commit.Author.When).Hours()/24/90))
				out = append(out, F{"startingLine": x.Line, "endingLine": x.Line, "age": age, "commit": &commit{c.r, x.Commit}})
			}
			return F{"ranges": out}
		},
		"comments": func(e *E, c *commit) any {
			return rows(e, "WHERE t.kind='commit' AND t.repo_id=? AND t.commit_id=?", "t.id", []any{c.r.ID, c.c.ID}, func(x *core.Comment) *comment { return &comment{c.r, x} })
		},
		"associatedPullRequests": func(e *E, c *commit) any {
			l, err := e.S.PullsWith(e.ctx, c.r, c.c.ID)
			return memOr(l, err)
		},
		"signature": func(e *E, c *commit) any {
			if c.c.Signature == "" {
				return nil
			}
			return &verification{e.S.VerifyCommit(e.ctx, c.c), c.c.Signature, string(c.c.Signed), c.c.Committer.Email}
		},
		"status": func(e *E, c *commit) any {
			l, _ := e.S.LatestStatuses(e.ctx, c.r.ID, c.c.ID)
			if len(l) == 0 {
				return nil
			}
			return &statuses{c.r, c.c.ID, l}
		},
		"statusCheckRollup": func(e *E, c *commit) any { return e.rollup(c.r, c.c.ID) },
		"checkSuites": func(e *E, c *commit) any {
			return rows(e, "WHERE t.repo_id=? AND t.head_id=?", "t.id", []any{c.r.ID, c.c.ID}, func(s *core.CheckSuite) *suite { return &suite{c.r, s} })
		},
		"deployments": func(e *E, c *commit) any {
			return rows(e, "WHERE t.repo_id=? AND t.commit_id=?", "t.id", []any{c.r.ID, c.c.ID}, func(d *core.Deployment) *deployment { return &deployment{c.r, d} })
		},
		"onBehalfOf": nil, "viewerCanSubscribe": false, "viewerSubscription": nil,
	}, func(e *E, c *commit) string { return "/" + c.r.Full() + "/commit/" + c.c.ID }))
	made("Blame", "ranges")
	made("BlameRange", "startingLine endingLine age commit")
	def[*person]("GitActor", map[string]any{
		"name": func(p *person) any { return p.p.Name }, "email": func(p *person) any { return p.p.Email }, "date": func(p *person) any { return p.p.When },
		"user": func(e *E, p *person) any {
			if u := e.S.UserByEmail(e.ctx, p.p.Email); u != nil && u.Kind == core.KindUser {
				return u
			}
			return nil
		},
		"avatarUrl": func(e *E, p *person) any {
			if u := e.S.UserByEmail(e.ctx, p.p.Email); u != nil {
				return e.R.AvatarURL(u)
			}
			return e.web("/avatars/e/%s", base64.RawURLEncoding.EncodeToString([]byte(p.p.Name)))
		},
	})
	def[*verification]("SshSignature GpgSignature UnknownSignature", map[string]any{
		"email": func(v *verification) any { return kept(v.email) }, "isValid": func(v *verification) any { return v.v.Verified }, "payload": func(v *verification) any { return v.payload }, "signature": func(v *verification) any { return v.sig },
		"signer": func(v *verification) any {
			if v.v.Signer != nil && v.v.Signer.Kind == core.KindUser {
				return v.v.Signer
			}
			return nil
		},
		"state": func(v *verification) any {
			switch v.v.Reason {
			case "valid", "unknown_key", "unverified_email", "bad_email", "invalid", "expired_key", "malformed_signature", "unsigned", "unknown_signature_type":
				return map[string]string{"malformed_signature": "MALFORMED_SIG", "unknown_signature_type": "UNKNOWN_SIG_TYPE"}[v.v.Reason] + map[bool]string{true: v.v.Reason}[v.v.Reason != "malformed_signature" && v.v.Reason != "unknown_signature_type"]
			}
			return "INVALID"
		},
		"verifiedAt": func(v *verification) any { return v.v.At }, "wasSignedByGitHub": func(v *verification) any { return v.v.ByServer },
	})
	def[*verification]("SshSignature", map[string]any{"keyFingerprint": func(v *verification) any { return v.v.Fingerprint }})
	def[*verification]("GpgSignature", map[string]any{"keyId": func(v *verification) any { return v.v.Fingerprint }})

	def[*tree]("Tree", map[string]any{"entries": func(e *E, t *tree) any {
		l, err := e.S.Git(t.r).Tree(e.ctx, t.id, "", false)
		if err != nil {
			return err
		}
		return wrap(l, func(x *git.Entry) *treeEntry { return &treeEntry{t.r, x, t.id} })
	}})
	body := func(e *E, b *blob) *git.Object {
		if b.data == nil {
			if o, err := e.S.Git(b.r).Stat(b.id); err == nil && o.Size <= 1<<20 {
				b.data, _ = e.S.Git(b.r).Read(b.id)
			} else {
				b.data = o
			}
			if b.data == nil {
				b.data = &git.Object{}
			}
		}
		return b.data
	}
	binary := func(o *git.Object) bool {
		return slices.Contains(o.Data[:min(len(o.Data), 8000)], 0) || !utf8.Valid(o.Data)
	}
	def[*blob]("Blob", map[string]any{
		"byteSize": func(e *E, b *blob) any { return body(e, b).Size }, "isBinary": func(e *E, b *blob) any { return binary(body(e, b)) }, "isTruncated": func(e *E, b *blob) any { return body(e, b).Size > 1<<20 },
		"text": func(e *E, b *blob) any {
			if o := body(e, b); !binary(o) && o.Size <= 1<<20 {
				return kept(o.Data)
			}
			return nil
		},
	})
	def[*tag]("Tag", map[string]any{
		"name": func(t *tag) any { return t.t.Name }, "message": func(t *tag) any { return t.t.Message }, "tagger": func(t *tag) any { return &person{t.t.Tagger} }, "target": func(e *E, t *tag) any { return e.gitObject(t.r, t.t.Object) },
	})
	def[*treeEntry]("TreeEntry", map[string]any{
		"name": func(x *treeEntry) any { return x.x.Name() }, "path": func(x *treeEntry) any { return x.x.Path }, "type": func(x *treeEntry) any { return x.x.Type }, "oid": func(x *treeEntry) any { return x.x.ID }, "size": func(x *treeEntry) any { return max(0, x.x.Size) },
		"nameRaw": func(x *treeEntry) any { return base64Text(x.x.Name()) }, "pathRaw": func(x *treeEntry) any { return base64Text(x.x.Path) },
		"mode": func(x *treeEntry) any { n, _ := strconv.ParseInt(x.x.Mode, 8, 64); return n }, "extension": func(x *treeEntry) any { return kept(path.Ext(x.x.Name())) }, "repository": func(x *treeEntry) any { return x.r },
		"object": func(e *E, x *treeEntry) any {
			if x.x.Type == "commit" {
				return nil
			}
			return e.gitObject(x.r, x.x.ID)
		},
		"language": func(x *treeEntry) any {
			if l, _ := core.FileType(x.x.Name()); l != "" && x.x.Type == "blob" {
				return language(l)
			}
			return nil
		},
		"isGenerated": false,
	})

	def[*ref]("Ref", map[string]any{
		"id":     func(x *ref) any { return node.Of("REF", itoa(x.r.ID), x.name) },
		"name":   func(x *ref) any { return strings.TrimPrefix(x.name, refPrefix(x.name)) },
		"prefix": func(x *ref) any { return refPrefix(x.name) }, "repository": func(x *ref) any { return x.r }, "target": func(e *E, x *ref) any { return e.gitObject(x.r, x.id) },
		"associatedPullRequests": func(e *E, x *ref, a A) any {
			w := core.IssueFilter{Where: "t.id IN (SELECT issue_id FROM pulls WHERE head_repo_id=? AND head_ref=?)", Args: []any{x.r.ID, strings.TrimPrefix(x.name, "refs/heads/")}}
			return e.issueList(w, a, true)
		},
		"branchProtectionRule": func(e *E, x *ref) any {
			b, ok := strings.CutPrefix(x.name, "refs/heads/")
			if !ok || !e.S.Can(e.ctx, x.r, core.Write, "metadata") {
				return nil
			}
			s, _, err := e.S.ClassicFor(e.ctx, x.r, b)
			if err != nil || s == nil {
				return nil
			}
			return &rule{x.r, s}
		},
		"compare": func(e *E, x *ref, a A) any {
			return e.compare(x.r, strings.TrimPrefix(strings.TrimPrefix(x.name, "refs/heads/"), "refs/tags/")+"..."+a.str("headRef"))
		},
	})
	made("Comparison", "id aheadBy behindBy status baseTarget headTarget commits")
}

type verification struct {
	v                   core.Verification
	sig, payload, email string
}

func refPrefix(n string) string {
	for _, p := range []string{"refs/heads/", "refs/tags/", "refs/pull/"} {
		if strings.HasPrefix(n, p) {
			return p
		}
	}
	return n[:strings.LastIndex(n, "/")+1]
}

func (e *E) compare(r *core.Repo, spec string) any {
	c, err := e.S.Compare(e.ctx, r, spec)
	if err != nil {
		return nil
	}
	defer c.Close()
	st := "IDENTICAL"
	switch {
	case c.Ahead > 0 && c.Behind > 0:
		st = "DIVERGED"
	case c.Ahead > 0:
		st = "AHEAD"
	case c.Behind > 0:
		st = "BEHIND"
	}
	l, _ := c.Git.Log(e.ctx, git.LogOptions{Rev: c.HeadID, Not: []string{c.BaseID}, Limit: 250, Reverse: true})
	last := &commit{r, &git.Commit{ID: c.HeadID}}
	if len(l) > 0 {
		last.c = l[len(l)-1]
	}
	list := mem(commits(c.Head, l)).with(F{"authorCount": 0})
	return F{"id": node.Of("CMP", itoa(r.ID), spec), "aheadBy": c.Ahead, "behindBy": c.Behind, "status": st, "baseTarget": e.commit(c.Base, c.BaseID), "headTarget": e.commit(c.Head, c.HeadID), "commits": func() any {
		return list
	}}
}

func releases() {
	def[*release]("Release", links(map[string]any{
		"id": func(x *release) any { return node.ID("RE", x.x.ID) }, "databaseId": func(x *release) any { return x.x.ID }, "name": func(x *release) any { return x.x.Name }, "description": func(x *release) any { return x.x.Body }, "descriptionHTML": func(e *E, x *release) any { return e.html(x.r, x.x.Body, "") },
		"shortDescriptionHTML": func(e *E, x *release) any { return e.html(x.r, x.x.Body, "") },
		"tagName":              func(x *release) any { return x.x.Tag }, "isDraft": func(x *release) any { return x.x.Draft }, "isPrerelease": func(x *release) any { return x.x.Prerelease }, "immutable": func(x *release) any { return x.x.Immutable },
		"isLatest": func(e *E, x *release) any {
			l, err := e.S.LatestRelease(e.ctx, x.r.ID)
			return err == nil && l != nil && l.ID == x.x.ID
		},
		"createdAt": func(x *release) any { return x.x.CreatedAt }, "publishedAt": func(x *release) any { return x.x.PublishedAt }, "updatedAt": func(x *release) any { return x.x.UpdatedAt },
		"author": func(e *E, x *release) any { return e.human(x.x.AuthorID) }, "repository": func(x *release) any { return x.r },
		"tag": func(e *E, x *release) any {
			if id, err := e.S.Git(x.r).RefID("refs/tags/" + x.x.Tag); err == nil {
				return &ref{x.r, "refs/tags/" + x.x.Tag, id}
			}
			return nil
		},
		"tagCommit": func(e *E, x *release) any {
			if id, err := e.S.Git(x.r).Resolve("refs/tags/" + x.x.Tag); err == nil {
				return e.commit(x.r, id)
			}
			return nil
		},
		"releaseAssets": func(e *E, x *release, a A) any {
			l, err := e.S.Assets(e.ctx, x.x.ID)
			if n := a.str("name"); n != "" {
				l = slices.DeleteFunc(l, func(f *core.Asset) bool { return f.Name != n })
			}
			return memOr(wrap(l, func(f *core.Asset) *asset { return &asset{x, f} }), err)
		},
		"viewerCanReact": func(e *E) any { return e.me() != 0 },
	}, func(e *E, x *release) string { return "/" + x.r.Full() + "/releases/tag/" + esc(x.x.Tag) }))
	def[*asset]("ReleaseAsset", map[string]any{
		"id": func(x *asset) any { return node.ID("RA", x.f.ID) }, "name": func(x *asset) any { return x.f.Name }, "contentType": func(x *asset) any { return x.f.ContentType }, "size": func(x *asset) any { return x.f.Size }, "digest": func(x *asset) any { return x.f.Digest },
		"downloadCount": func(x *asset) any { return x.f.Downloads }, "createdAt": func(x *asset) any { return x.f.CreatedAt }, "updatedAt": func(x *asset) any { return x.f.UpdatedAt }, "release": func(x *asset) any { return x.rel },
		"uploadedBy": func(e *E, x *asset) any { return e.S.UserByID(e.ctx, x.f.UploaderID) },
		"url":        func(e *E, x *asset) any { return e.R.API("/repos/%s/releases/assets/%d", x.rel.r.Full(), x.f.ID) },
		"downloadUrl": func(e *E, x *asset) any {
			return e.web("/%s/releases/download/%s/%s", x.rel.r.Full(), esc(x.rel.x.Tag), esc(x.f.Name))
		},
	})
	_ = db.Now
}
