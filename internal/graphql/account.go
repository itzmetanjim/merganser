package graphql

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

// rows pages through records straight from the database.
func rows[T db.Tabler, U any](e *E, where, order string, args []any, f func(*T) U) *Conn {
	var zero T
	return paged(func(page, per int) ([]U, int, error) {
		n, err := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM "+zero.Table()+" t "+where, args...)
		if err != nil {
			return nil, 0, err
		}
		l, err := db.Many[T](e.ctx, e.S.DB, where+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(slices.Clone(args), per, (page-1)*per)...)
		return wrap(l, f), int(n), err
	})
}

func same[T any](x T) T { return x }

func (e *E) people(where, order string, args ...any) *Conn {
	return rows(e, where, order, args, same[*core.User])
}

func (e *E) viewer() *core.User { return core.From(e.ctx).User }

func (e *E) me() int64 { return core.From(e.ctx).ID() }

// repoList answers the many fields that list repositories.
func (e *E) repoList(f core.RepoFilter, a A) *Conn {
	switch {
	case a.has("visibility"):
		f.Visibility = strings.ToLower(a.str("visibility"))
	case a.str("privacy") == "PUBLIC":
		f.Visibility = "public"
	case a.str("privacy") == "PRIVATE":
		f.Where = and(f.Where, "t.visibility<>'public'")
	}
	if v := a.flag("isFork"); v != nil {
		f.Kind = map[bool]string{true: "forks", false: "sources"}[*v]
	}
	if v := a.flag("isArchived"); v != nil {
		f.Where, f.Args = and(f.Where, "t.archived=?"), append(f.Args, *v)
	}
	if v := a.flag("hasIssuesEnabled"); v != nil {
		f.Where = and(f.Where, map[bool]string{true: "t.settings NOT LIKE '%\"no_issues\":true%'", false: "t.settings LIKE '%\"no_issues\":true%'"}[*v])
	}
	if a.has("orderBy") {
		o := a.in("orderBy")
		f.Sort = map[string]string{"CREATED_AT": "created", "UPDATED_AT": "updated", "PUSHED_AT": "pushed", "NAME": "name", "STARGAZERS": "stars"}[o.str("field")]
		f.Asc = o.str("direction") == "ASC"
	} else if f.Sort == "" {
		f.Sort, f.Asc = "name", true
	}
	return paged(func(page, per int) ([]*core.Repo, int, error) {
		f.Page, f.Per = page, per
		return e.S.Repos(e.ctx, f)
	}).with(F{"totalDiskUsage": func() any {
		n := int64(0)
		f.Page, f.Per = 1, 100
		l, _, _ := e.S.Repos(e.ctx, f)
		for _, r := range l {
			n += r.Size / 1024
		}
		return n
	}})
}

func and(a, b string) string {
	if a == "" {
		return b
	}
	return a + " AND " + b
}

// issueList answers the fields that list issues or pull requests.
func (e *E) issueList(f core.IssueFilter, a A, pull bool) *Conn {
	f.Pull = &pull
	f.State = "all"
	if st := a.strs("states"); len(st) > 0 && len(st) < map[bool]int{true: 3, false: 2}[pull] {
		if len(st) == 1 {
			f.State = strings.ToLower(st[0])
			if pull && f.State == "closed" {
				f.State, f.Where = "all", and(f.Where, "t.state='closed' AND t.id NOT IN (SELECT issue_id FROM pulls WHERE merged_at>0)")
			}
		} else {
			var or []string
			for _, s := range st {
				or = append(or, map[string]string{"OPEN": "t.state='open'", "CLOSED": "t.state='closed' AND t.id NOT IN (SELECT issue_id FROM pulls WHERE merged_at>0)", "MERGED": "t.id IN (SELECT issue_id FROM pulls WHERE merged_at>0)"}[s])
			}
			f.Where = and(f.Where, "("+strings.Join(or, " OR ")+")")
		}
	}
	by := a.in("filterBy")
	if s := by.strs("states"); len(s) == 1 && !a.has("states") {
		f.State = strings.ToLower(s[0])
	}
	login := func(k string) (int64, bool) {
		s := by.str(k)
		if s == "" {
			return 0, true
		}
		u, err := e.S.UserByLogin(e.ctx, s)
		if err != nil {
			return 0, false
		}
		return u.ID, true
	}
	none := false
	if v, ok := by.m["assignee"]; ok && v == nil {
		f.Assignee = -1
	} else if by.str("assignee") == "*" {
		f.Assignee = -2
	} else if n, ok := login("assignee"); ok {
		f.Assignee = n
	} else {
		none = true
	}
	if n, ok := login("createdBy"); ok && n != 0 {
		f.Author = n
	} else if !ok {
		none = true
	}
	if n, ok := login("mentioned"); ok {
		f.Mentioned = n
	} else {
		none = true
	}
	if by.has("since") {
		f.Since = core.ParseTime(by.str("since"))
	}
	if m := by.str("milestoneNumber"); m != "" {
		f.Milestone = m
	} else if m := by.str("milestone"); m != "" {
		f.Milestone = m
		if x, ok := e.node(m).(*milestone); ok {
			f.Milestone = itoa(x.m.Number)
		}
	}
	if by.has("type") {
		f.Type = by.str("type")
	}
	// A list of labels means any of them.
	if l := append(a.strs("labels"), by.strs("labels")...); len(l) > 0 {
		for i := range l {
			l[i] = strings.ToLower(l[i])
		}
		f.Where = and(f.Where, "t.id IN (SELECT il.issue_id FROM issue_labels il JOIN labels lb ON lb.id=il.label_id WHERE lb.lower_name IN (?))")
		f.Args = append(f.Args, l)
	}
	f.Head, f.Base = a.str("headRefName"), a.str("baseRefName")
	o := a.in("orderBy")
	f.Sort, f.Asc = map[string]string{"UPDATED_AT": "updated", "COMMENTS": "comments"}[o.str("field")], o.str("direction") == "ASC"
	if f.Sort == "" {
		f.Sort = "created"
		if !a.has("orderBy") {
			f.Asc = true
		}
	}
	return paged(func(page, per int) ([]any, int, error) {
		if none {
			return nil, 0, nil
		}
		f.Page, f.Per = page, per
		l, n, err := e.S.Issues(e.ctx, f)
		if pull {
			e.fill(l)
		}
		return wrap(l, e.asIssue), n, err
	})
}

func (e *E) snippetList(f core.SnippetFilter, a A) *Conn {
	return paged(func(page, per int) ([]*core.Snippet, int, error) {
		f.Page, f.Per = page, per
		return e.S.Snippets(e.ctx, f)
	})
}

func (e *E) projectList(l []*core.Project, err error, a A) any {
	if err != nil {
		return err
	}
	if s := strings.ToLower(a.str("query")); s != "" {
		var words []string
		for _, w := range strings.Fields(s) {
			switch w {
			case "is:open":
				l = slices.DeleteFunc(l, func(p *core.Project) bool { return p.Closed })
			case "is:closed":
				l = slices.DeleteFunc(l, func(p *core.Project) bool { return !p.Closed })
			default:
				words = append(words, w)
			}
		}
		l = slices.DeleteFunc(l, func(p *core.Project) bool {
			return !strings.Contains(strings.ToLower(p.Title), strings.Join(words, " "))
		})
	}
	if a.has("orderBy") {
		o := a.in("orderBy")
		desc := o.str("direction") == "DESC"
		slices.SortStableFunc(l, func(x, y *core.Project) int {
			n := 0
			switch o.str("field") {
			case "TITLE":
				n = strings.Compare(strings.ToLower(x.Title), strings.ToLower(y.Title))
			case "UPDATED_AT":
				n = int(x.UpdatedAt - y.UpdatedAt)
			case "CREATED_AT":
				n = int(x.CreatedAt - y.CreatedAt)
			default:
				n = int(x.Number - y.Number)
			}
			if desc {
				return -n
			}
			return n
		})
	}
	return mem(l)
}

func noUser(login string) error {
	return fail("NOT_FOUND", "Could not resolve to a User with the login of '%s'.", login)
}

func init() {
	def[any]("Query", map[string]any{
		"id":    func(e *E, _ any) any { return "Q_kwAA" },
		"relay": func(e *E, _ any) any { return e },
		"viewer": func(e *E) any {
			if u := e.viewer(); u != nil {
				return u
			}
			return core.ErrLogin
		},
		"user": func(e *E, _ any, a A) any {
			u, err := e.S.UserByLogin(e.ctx, a.str("login"))
			if err != nil || u.Kind != core.KindUser {
				return noUser(a.str("login"))
			}
			return u
		},
		"organization": func(e *E, _ any, a A) any {
			u, err := e.S.Org(e.ctx, a.str("login"))
			if err != nil {
				return fail("NOT_FOUND", "Could not resolve to an Organization with the login of '%s'.", a.str("login"))
			}
			return u
		},
		"repositoryOwner": func(e *E, _ any, a A) any {
			u, err := e.S.UserByLogin(e.ctx, a.str("login"))
			if err != nil || u.Kind == core.KindBot {
				return nil
			}
			return u
		},
		"repository": func(e *E, _ any, a A) any { return e.findRepo(a.str("owner"), a.str("name")) },
		"node": func(e *E, _ any, a A) any {
			if v := e.node(a.str("id")); v != nil {
				return v
			}
			return missing(a.str("id"))
		},
		"nodes": func(e *E, _ any, a A) any {
			out := []any{}
			if len(a.list("ids")) > 100 {
				return fail("ARGUMENT_LIMIT", "You may not provide more than 100 node ids; you provided %d.", len(a.list("ids")))
			}
			for i, id := range a.strs("ids") {
				v := e.node(id)
				if v == nil {
					e.errs = append(e.errs, &Error{Type: "NOT_FOUND", Path: []any{"nodes", i}, Message: missing(id).Error()})
				}
				out = append(out, v)
			}
			return out
		},
		"rateLimit": func(e *E) any {
			limit := int64(e.S.Cfg.Limits.GraphQLPoints)
			used, reset := e.API.Used(e.ctx, "graphql")
			if limit <= 0 {
				limit = 1 << 30
			}
			return F{"cost": 1, "limit": limit, "nodeCount": 0, "remaining": max(0, limit-int64(used)), "resetAt": reset, "used": used}
		},
		"resource": func(e *E, _ any, a A) any {
			if v := e.resource(a.str("url")); v != nil {
				return v
			}
			return fail("NOT_FOUND", "Could not resolve to a resource with the URL '%s'.", a.str("url"))
		},
		"license": func(e *E, _ any, a A) any { return licenseOf(a.str("key")) },
		"licenses": func(e *E) any {
			out := []any{}
			for _, k := range core.Licenses {
				if k.Common {
					out = append(out, &license{k})
				}
			}
			return out
		},
		"topic": func(e *E, _ any, a A) any { return topic(strings.ToLower(a.str("name"))) },
	})
	made("RateLimit", "cost limit nodeCount remaining resetAt used")

	account := links(map[string]any{
		"id":        func(u *core.User) any { return api.UserNode(u) },
		"login":     "Login",
		"avatarUrl": func(e *E, u *core.User) any { return e.R.AvatarURL(u) },
	}, func(e *E, u *core.User) string { return "/" + u.Login })
	def[*core.User]("User Organization Bot", account)
	def[*core.User]("User Organization Bot", map[string]any{"databaseId": "ID", "createdAt": "CreatedAt", "updatedAt": "UpdatedAt"})
	def[*core.User]("User Organization", map[string]any{
		"name": "Name", "location": "Location", "websiteUrl": "Website",
		"email": func(e *E, u *core.User) any {
			if u.ID == e.me() {
				return kept(u.Email)
			}
			if s := e.S.PublicEmail(e.ctx, u); s != "" {
				return kept(s)
			}
			return kept("")
		},
		"repository": func(e *E, u *core.User, a A) any { return e.findRepo(u.Login, a.str("name")) },
		"repositories": func(e *E, u *core.User, a A) any {
			f := core.RepoFilter{Owner: u.ID}
			if !u.IsOrg() {
				af := append(a.strs("affiliations"), a.strs("ownerAffiliations")...)
				if len(af) > 0 && !(len(af) == 1 && af[0] == "OWNER") {
					f.Owner, f.Member, f.Affil = 0, u.ID, strings.ToLower(strings.Join(af, ","))
				}
			}
			return e.repoList(f, a)
		},
		"projectV2": func(e *E, u *core.User, a A) any {
			p, err := e.S.Project(e.ctx, u.ID, a.int("number"))
			if err != nil {
				return fail("NOT_FOUND", "Could not resolve to a ProjectV2 with the number %d.", a.int("number"))
			}
			return p
		},
		"projectsV2": func(e *E, u *core.User, a A) any {
			l, err := e.S.Projects(e.ctx, u.ID, nil)
			return e.projectList(l, err, a)
		},
		"recentProjects": func(e *E, u *core.User, a A) any {
			l, err := e.S.Projects(e.ctx, u.ID, nil)
			return e.projectList(l, err, A{m: map[string]any{"orderBy": map[string]any{"field": "UPDATED_AT", "direction": "DESC"}}})
		},
		"projectsUrl":          func(e *E, u *core.User) any { return e.web("%s", projectsPath(u)) },
		"projectsResourcePath": func(e *E, u *core.User) any { return projectsPath(u) },
		"pinnedItems": func(e *E, u *core.User) any {
			l := []*core.Repo{}
			for _, id := range u.Prefs.V.Pinned {
				if r := e.seen(id); r != nil {
					l = append(l, r)
				}
			}
			return mem(l)
		},
		"anyPinnableItems":           func(e *E, u *core.User) any { return e.S.DB.Has(e.ctx, "SELECT 1 FROM repos WHERE owner_id=?", u.ID) },
		"viewerCanChangePinnedItems": func(e *E, u *core.User) any { return e.S.NeedOwner(e.ctx, u) == nil },
		"viewerCanCreateProjects":    func(e *E, u *core.User) any { return u.ID == e.me() || u.IsOrg() && e.S.IsMember(e.ctx, u.ID, e.me()) },
	})
	def[*core.User]("User", map[string]any{
		"bio": "Bio", "company": "Company", "isSiteAdmin": "Admin", "pronouns": "Pronouns",
		"bioHTML":     func(e *E, u *core.User) any { return e.html(nil, u.Bio, "") },
		"companyHTML": func(e *E, u *core.User) any { return e.html(nil, u.Company, "") },
		"isViewer":    func(e *E, u *core.User) any { return u.ID == e.me() },
		"viewerIsFollowing": func(e *E, u *core.User) any {
			return e.S.DB.Has(e.ctx, "SELECT 1 FROM follows WHERE user_id=? AND target_id=?", e.me(), u.ID)
		},
		"viewerCanFollow": func(e *E, u *core.User) any { return e.me() != 0 && u.ID != e.me() },
		"isFollowingViewer": func(e *E, u *core.User) any {
			return e.S.DB.Has(e.ctx, "SELECT 1 FROM follows WHERE user_id=? AND target_id=?", u.ID, e.me())
		},
		"twitterUsername": func(u *core.User) any {
			for _, s := range u.Prefs.V.Social {
				if strings.Contains(s, "twitter.com/") || strings.Contains(s, "://x.com/") {
					return s[strings.LastIndex(s, "/")+1:]
				}
			}
			return nil
		},
		"followers": func(e *E, u *core.User) any {
			return e.people("WHERE t.id IN (SELECT user_id FROM follows WHERE target_id=?)", "t.id DESC", u.ID)
		},
		"following": func(e *E, u *core.User) any {
			return e.people("WHERE t.id IN (SELECT target_id FROM follows WHERE user_id=?) AND t.kind='user'", "t.id DESC", u.ID)
		},
		"organization": func(e *E, u *core.User, a A) any {
			o, err := e.S.Org(e.ctx, a.str("login"))
			if err != nil || !e.S.IsMember(e.ctx, o.ID, u.ID) {
				return nil
			}
			return o
		},
		"organizations": func(e *E, u *core.User) any {
			q, args := "WHERE t.id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active'", []any{u.ID}
			if u.ID != e.me() {
				q += " AND (public=1 OR org_id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active'))"
				args = append(args, e.me())
			}
			return e.people(q+")", "t.lower_login", args...)
		},
		"publicKeys": func(e *E, u *core.User) any {
			l, err := e.S.SSHKeys(e.ctx, u.ID, "auth")
			return memOr(l, err)
		},
		"starredRepositories": func(e *E, u *core.User, a A) any {
			return e.repoList(core.RepoFilter{Starred: u.ID, Sort: "pushed"}, a).with(F{"isOverLimit": false})
		},
		"watching": func(e *E, u *core.User, a A) any { return e.repoList(core.RepoFilter{Watched: u.ID}, a) },
		"repositoriesContributedTo": func(e *E, u *core.User, a A) any {
			w := "t.id IN (SELECT repo_id FROM events WHERE actor_id=? AND created_at>?)"
			if !a.bool("includeUserRepositories") {
				w += " AND t.owner_id<>" + itoa(u.ID)
			}
			return e.repoList(core.RepoFilter{Where: w, Args: []any{u.ID, now() - 366*86400}}, a)
		},
		"gist": func(e *E, u *core.User, a A) any {
			s, err := e.S.Snippet(e.ctx, a.str("name"))
			if err != nil || s.OwnerID != u.ID {
				return nil
			}
			return s
		},
		"gists": func(e *E, u *core.User, a A) any {
			f := core.SnippetFilter{Owner: u.ID}
			c := e.snippetList(f, a)
			if p := a.str("privacy"); p == "PUBLIC" || p == "SECRET" {
				l, _, _ := e.S.Snippets(e.ctx, core.SnippetFilter{Owner: u.ID, Page: 1, Per: 1000})
				return mem(slices.DeleteFunc(l, func(s *core.Snippet) bool { return s.Public != (p == "PUBLIC") }))
			}
			return c
		},
		"issues":       func(e *E, u *core.User, a A) any { return e.issueList(core.IssueFilter{Author: u.ID}, a, false) },
		"pullRequests": func(e *E, u *core.User, a A) any { return e.issueList(core.IssueFilter{Author: u.ID}, a, true) },
		"issueComments": func(e *E, u *core.User) any {
			vis, args := e.S.VisibleRepos(e.ctx)
			return rows(e, "WHERE t.kind='issue' AND t.author_id=? AND t.repo_id IN (SELECT t.id FROM repos t WHERE "+vis+")", "t.id", append([]any{u.ID}, args...), func(c *core.Comment) any { return &comment{e.repo(c.RepoID), c} })
		},
		"socialAccounts": func(u *core.User) any {
			return mem(wrap(u.Prefs.V.Social, func(s string) F {
				p := "GENERIC"
				host := ""
				if x, err := url.Parse(s); err == nil {
					host = x.Host
				}
				for k, v := range map[string]string{"twitter.com": "TWITTER", "x.com": "TWITTER", "bsky.app": "BLUESKY", "youtube.com": "YOUTUBE", "linkedin.com": "LINKEDIN", "reddit.com": "REDDIT", "instagram.com": "INSTAGRAM", "facebook.com": "FACEBOOK", "twitch.tv": "TWITCH", "npmjs.com": "NPM"} {
					if host == k || strings.HasSuffix(host, "."+k) {
						p = v
					}
				}
				return F{"displayName": strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://"), "provider": p, "url": s}
			}))
		},
		"contributionsCollection": func(e *E, u *core.User, a A) any {
			to := now()
			if a.has("to") {
				to = core.ParseTime(a.str("to"))
			}
			from := time.Unix(to, 0).UTC().AddDate(-1, 0, 0).Unix()
			if a.has("from") {
				from = core.ParseTime(a.str("from"))
			}
			if to-from > 367*86400 {
				return fail("", "The total time spanned by 'from' and 'to' must not exceed 1 year")
			}
			return e.contributions(u, from, to)
		},
	})
	made("SocialAccount", "displayName provider url")
	made("ContributionsCollection", "contributionCalendar startedAt endedAt totalCommitContributions totalIssueContributions totalPullRequestContributions totalPullRequestReviewContributions totalRepositoryContributions restrictedContributionsCount hasAnyContributions user")
	made("ContributionCalendar", "colors isHalloween totalContributions weeks months")
	made("ContributionCalendarWeek", "contributionDays firstDay")
	made("ContributionCalendarMonth", "firstDay name totalWeeks year")
	made("ContributionCalendarDay", "color contributionCount contributionLevel date weekday")
	def[*core.SSHKey]("PublicKey", map[string]any{
		"id": func(k *core.SSHKey) any { return node.ID("PK", k.ID) }, "key": "PublicKey", "fingerprint": "Fingerprint", "isReadOnly": "ReadOnly", "createdAt": "CreatedAt", "accessedAt": "UsedAt",
	})

	def[*core.User]("Organization", map[string]any{
		"viewerCanCreateRepositories": func(e *E, u *core.User) any {
			return u.ID == e.me() || u.IsOrg() && e.S.IsMember(e.ctx, u.ID, e.me()) && (u.Prefs.V.MembersCreate == nil || *u.Prefs.V.MembersCreate)
		},
		"description":                       "Bio",
		"descriptionHTML":                   func(e *E, u *core.User) any { return e.html(nil, u.Bio, "") },
		"isVerified":                        false,
		"membersCanForkPrivateRepositories": func(u *core.User) any { return u.Prefs.V.MembersFork },
		"requiresTwoFactorAuthentication": func(e *E, u *core.User) any {
			if e.S.NeedOrg(e.ctx, u, "admin", false) != nil {
				return nil
			}
			return u.Prefs.V.RequireTwoFactor
		},
		"webCommitSignoffRequired": func(u *core.User) any { return u.Prefs.V.SignoffRequired },
		"viewerCanAdminister":      func(e *E, u *core.User) any { return e.S.NeedOrg(e.ctx, u, "admin", false) == nil },
		"viewerIsAMember":          func(e *E, u *core.User) any { return e.S.IsMember(e.ctx, u.ID, e.me()) },
		"viewerCanCreateTeams":     func(e *E, u *core.User) any { return e.S.IsMember(e.ctx, u.ID, e.me()) },
		"teamsUrl":                 func(e *E, u *core.User) any { return e.web("/orgs/%s/teams", u.Login) },
		"teamsResourcePath":        func(u *core.User) any { return "/orgs/" + u.Login + "/teams" },
		"newTeamUrl":               func(e *E, u *core.User) any { return e.web("/orgs/%s/new-team", u.Login) },
		"newTeamResourcePath":      func(u *core.User) any { return "/orgs/" + u.Login + "/new-team" },
		"membersWithRole": func(e *E, u *core.User) any {
			l, err := e.S.Members(e.ctx, u, "", false)
			if err != nil {
				return err
			}
			c := mem(l)
			c.edge = func(_ int, x any) F {
				return F{"role": func() any {
					if m, err := e.S.Membership(e.ctx, u.ID, x.(*core.User).ID); err == nil {
						return m.Role
					}
					return nil
				}, "hasTwoFactorEnabled": func() any {
					if e.S.NeedOrg(e.ctx, u, "admin", false) != nil {
						return nil
					}
					return x.(*core.User).TOTP != ""
				}}
			}
			return c
		},
		"team": func(e *E, u *core.User, a A) any { return first(e.S.Team(e.ctx, u, a.str("slug"))) },
		"teams": func(e *E, u *core.User, a A) any {
			l, err := e.S.Teams(e.ctx, u)
			if err != nil {
				return err
			}
			q, role := strings.ToLower(a.str("query")), a.str("role")
			logins := a.strs("userLogins")
			return mem(slices.DeleteFunc(l, func(t *core.Team) bool {
				if q != "" && !strings.Contains(strings.ToLower(t.Name), q) && !strings.Contains(t.Slug, q) || a.bool("rootTeamsOnly") && t.ParentID != 0 {
					return true
				}
				if a.has("privacy") && (a.str("privacy") == "SECRET") != (t.Privacy == "secret") {
					return true
				}
				if role != "" && !e.S.InTeam(e.ctx, t.ID, e.me()) {
					return true
				}
				for _, n := range logins {
					if x, err := e.S.UserByLogin(e.ctx, n); err != nil || !e.S.InTeam(e.ctx, t.ID, x.ID) {
						return true
					}
				}
				return false
			}))
		},
		"issueTypes": func(e *E, u *core.User) any {
			l, err := e.S.IssueTypes(e.ctx, u.ID)
			return memOr(l, err)
		},
		"repositoryDiscussions": func(e *E, u *core.User) any {
			vis, args := e.S.VisibleRepos(e.ctx)
			return rows(e, "WHERE t.repo_id IN (SELECT t.id FROM repos t WHERE t.owner_id=? AND "+vis+")", "t.id DESC", append([]any{u.ID}, args...), func(d *core.Discussion) any { return &discussion{e.repo(d.RepoID), d} })
		},
	})

	teamPath := func(e *E, t *core.Team) string { return "/orgs/" + e.user(t.OrgID).Login + "/teams/" + t.Slug }
	def[*core.Team]("Team", links(map[string]any{
		"id": func(t *core.Team) any { return node.ID("T", t.ID) }, "databaseId": "ID", "name": "Name", "slug": "Slug", "description": "Description", "createdAt": "CreatedAt", "updatedAt": "UpdatedAt",
		"combinedSlug": func(e *E, t *core.Team) any { return e.user(t.OrgID).Login + "/" + t.Slug },
		"organization": func(e *E, t *core.Team) any { return e.user(t.OrgID) },
		"avatarUrl":    func(e *E, t *core.Team) any { return e.R.AvatarURL(e.user(t.OrgID)) },
		"privacy": func(t *core.Team) any {
			return map[bool]string{true: "SECRET", false: "VISIBLE"}[t.Privacy == "secret"]
		},
		"notificationSetting": func(t *core.Team) any {
			return map[bool]string{true: "NOTIFICATIONS_ENABLED", false: "NOTIFICATIONS_DISABLED"}[t.Notify]
		},
		"parentTeam": func(e *E, t *core.Team) any {
			if t.ParentID == 0 {
				return nil
			}
			return first(db.ByID[core.Team](e.ctx, e.S.DB, t.ParentID))
		},
		"childTeams": func(e *E, t *core.Team) any {
			l, err := e.S.Teams(e.ctx, e.user(t.OrgID))
			return memOr(slices.DeleteFunc(l, func(x *core.Team) bool { return x.ParentID != t.ID }), err)
		},
		"members": func(e *E, t *core.Team, a A) any {
			l, err := e.S.TeamMembers(e.ctx, t, strings.ToLower(a.str("role")))
			if err != nil {
				return err
			}
			if q := strings.ToLower(a.str("query")); q != "" {
				l = slices.DeleteFunc(l, func(u *core.User) bool {
					return !strings.Contains(u.Lower, q) && !strings.Contains(strings.ToLower(u.Name), q)
				})
			}
			c := mem(l)
			c.edge = func(_ int, x any) F {
				m := map[bool]string{true: "MAINTAINER", false: "MEMBER"}[e.S.DB.Has(e.ctx, "SELECT 1 FROM team_members WHERE team_id=? AND user_id=? AND role='maintainer'", t.ID, x.(*core.User).ID)]
				return F{"role": m, "memberAccessUrl": e.web("%s", teamPath(e, t)), "memberAccessResourcePath": teamPath(e, t)}
			}
			return c
		},
		"repositories": func(e *E, t *core.Team) any {
			l, roles, err := e.S.TeamRepos(e.ctx, t)
			if err != nil {
				return err
			}
			c := mem(l)
			c.edge = func(_ int, x any) F { return F{"permission": roles[x.(*core.Repo).ID].String()} }
			return c
		},
		"viewerCanAdminister": func(e *E, t *core.Team) any { return e.S.NeedOrg(e.ctx, e.user(t.OrgID), "admin", false) == nil },
	}, teamPath))

	def[*checkApp]("App", map[string]any{
		"id": func(x *checkApp) any {
			if x.app == nil {
				return node.Of("A", x.name)
			}
			return node.ID("A", x.app.ID)
		},
		"databaseId": func(x *checkApp) any {
			if x.app == nil {
				return 0
			}
			return x.app.ID
		},
		"slug": func(x *checkApp) any { return x.name },
		"name": func(x *checkApp) any {
			if x.app != nil {
				return x.app.Name
			}
			return map[bool]string{true: "Workflows", false: x.name}[x.name == "ci"]
		},
		"description": func(x *checkApp) any {
			if x.app != nil {
				return x.app.Desc
			}
			return nil
		},
		"logoUrl": func(e *E, x *checkApp) any {
			if x.app != nil && x.app.BotID != 0 {
				return e.R.AvatarURL(e.user(x.app.BotID))
			}
			return e.R.AvatarURL(e.S.CIBot(e.ctx))
		},
		"logoBackgroundColor": func(x *checkApp) any { return "ffffff" },
		"url":                 func(e *E, x *checkApp) any { return e.web("/apps/%s", x.name) },
		"createdAt": func(x *checkApp) any {
			if x.app != nil {
				return x.app.CreatedAt
			}
			return int64(1577836800)
		},
		"updatedAt": func(x *checkApp) any {
			if x.app != nil {
				return x.app.UpdatedAt
			}
			return int64(1577836800)
		},
	})
	rule := func(tags func(l *core.License) []string) func(l *license) any {
		return func(l *license) any {
			return wrap(tags(l.l), func(s string) F { return F{"key": s, "label": strings.ReplaceAll(s, "-", " "), "description": ""} })
		}
	}
	def[*license]("License", map[string]any{
		"id": func(l *license) any { return node.Of("LI", l.l.Key) }, "key": func(l *license) any { return l.l.Key }, "name": func(l *license) any { return l.l.Name }, "spdxId": func(l *license) any { return l.l.SPDX },
		"nickname": nil, "url": func(e *E, l *license) any { return e.web("/api/v3/licenses/%s", l.l.Key) }, "body": func(l *license) any { return l.l.Text() }, "description": func(l *license) any { return l.l.Desc },
		"featured": func(l *license) any { return l.l.Common }, "hidden": func(l *license) any { return !l.l.Common }, "pseudoLicense": func(l *license) any { return l.l.Key == "other" }, "implementation": nil,
		"permissions": rule(func(l *core.License) []string { return l.Permissions }), "conditions": rule(func(l *core.License) []string { return l.Conditions }), "limitations": rule(func(l *core.License) []string { return l.Limitations }),
	})
	made("LicenseRule", "key label description")
}

func projectsPath(u *core.User) string {
	if u.IsOrg() {
		return "/orgs/" + u.Login + "/projects"
	}
	return "/users/" + u.Login + "/projects"
}

func licenseOf(k string) any {
	if k == "" {
		return nil
	}
	if l := core.LicenseByKey(k); l != nil {
		return &license{l}
	}
	return &license{&core.License{Key: "other", Name: "Other", SPDX: "NOASSERTION"}}
}

func (e *E) findRepo(owner, name string) any {
	r, err := e.S.Repo(e.ctx, owner, name, core.Read, "metadata")
	if err != nil {
		if core.StatusOf(err) == 403 {
			return err
		}
		return fail("NOT_FOUND", "Could not resolve to a Repository with the name '%s/%s'.", owner, name)
	}
	e.repos[r.ID] = r
	return r
}

// html renders markdown the way the web pages do.
func (e *E) html(r *core.Repo, text, mode string) string {
	if e.API.Markdown == nil || text == "" {
		return ""
	}
	return e.API.Markdown(e.ctx, r, text, mode)
}

// resource finds what a web address of this instance shows.
func (e *E) resource(s string) any {
	u, err := url.Parse(s)
	if err != nil {
		return nil
	}
	if home, _ := url.Parse(e.S.Cfg.Instance.URL); u.Host != "" && u.Host != home.Host {
		return nil
	}
	p := strings.Split(strings.Trim(u.Path, "/"), "/")
	n := func(i int) int64 {
		if len(p) > i {
			v, _ := strconv.ParseInt(p[i], 10, 64)
			return v
		}
		return 0
	}
	switch {
	case len(p) == 1 && p[0] != "":
		return first(e.S.UserByLogin(e.ctx, p[0]))
	case len(p) == 4 && p[0] == "orgs" && p[2] == "teams":
		if o, err := e.S.Org(e.ctx, p[1]); err == nil {
			return first(e.S.Team(e.ctx, o, p[3]))
		}
		return nil
	case len(p) == 4 && (p[0] == "orgs" || p[0] == "users") && p[2] == "projects":
		if o, err := e.S.UserByLogin(e.ctx, p[1]); err == nil {
			return first(e.S.Project(e.ctx, o.ID, n(3)))
		}
		return nil
	case len(p) == 2 && p[0] == "gist":
		return first(e.S.Snippet(e.ctx, p[1]))
	case len(p) < 2:
		return nil
	}
	r, ok := e.findRepo(p[0], strings.TrimSuffix(p[1], ".git")).(*core.Repo)
	if !ok {
		return nil
	}
	if len(p) == 2 {
		return r
	}
	if len(p) < 4 {
		return nil
	}
	switch p[2] {
	case "issues", "pull":
		if i := e.numbered(r, n(3)); i != nil {
			return i
		}
	case "commit":
		if id, err := e.S.Resolve(e.ctx, r, p[3]); err == nil {
			return e.commit(r, id)
		}
	case "releases":
		if len(p) == 5 && p[3] == "tag" {
			if x, err := e.S.ReleaseByTag(e.ctx, r, p[4]); err == nil {
				return &release{r, x}
			}
		}
	case "milestone":
		if m, err := e.S.Milestone(e.ctx, r.ID, n(3)); err == nil {
			return &milestone{r, m}
		}
	case "discussions":
		if d, err := e.S.Discussion(e.ctx, r, n(3)); err == nil {
			return &discussion{r, d}
		}
	}
	return nil
}

func (e *E) contributions(u *core.User, from, to int64) any {
	days := e.S.Contributions(e.ctx, u, from, to)
	count := func(kinds ...string) any {
		return func() any {
			n, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM events WHERE actor_id=? AND kind IN (?) AND created_at BETWEEN ? AND ?", u.ID, kinds, from, to)
			return n
		}
	}
	total, most := int64(0), int64(1)
	for _, n := range days {
		total += n
		most = max(most, n)
	}
	level := func(n int64) (string, string) {
		switch {
		case n == 0:
			return "NONE", "#e6eaee"
		case n*4 <= most:
			return "FIRST_QUARTILE", "#b6d7e8"
		case n*2 <= most:
			return "SECOND_QUARTILE", "#7fb8d6"
		case n*4 <= most*3:
			return "THIRD_QUARTILE", "#4893bd"
		}
		return "FOURTH_QUARTILE", "#1f6a94"
	}
	var weeks, months []any
	var week []any
	start := time.Unix(from, 0).UTC()
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	firstDay, last := start, F(nil)
	for d := start; !d.After(time.Unix(to, 0)); d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Sunday && len(week) > 0 {
			weeks = append(weeks, F{"contributionDays": week, "firstDay": firstDay.Format("2006-01-02")})
			week, firstDay = nil, d
		}
		if last == nil || last["name"] != d.Format("Jan") {
			last = F{"name": d.Format("Jan"), "year": d.Year(), "firstDay": d.Format("2006-01-02"), "totalWeeks": 0}
			months = append(months, last)
		}
		if d.Weekday() == time.Sunday {
			last["totalWeeks"] = last["totalWeeks"].(int) + 1
		}
		n := days[d.Unix()/86400*86400]
		l, c := level(n)
		week = append(week, F{"color": c, "contributionCount": n, "contributionLevel": l, "date": d.Format("2006-01-02"), "weekday": int(d.Weekday())})
	}
	if len(week) > 0 {
		weeks = append(weeks, F{"contributionDays": week, "firstDay": firstDay.Format("2006-01-02")})
	}
	return F{"startedAt": from, "endedAt": to, "user": u, "restrictedContributionsCount": 0, "hasAnyContributions": total > 0,
		"contributionCalendar":     F{"totalContributions": total, "weeks": weeks, "months": months, "colors": []string{"#b6d7e8", "#7fb8d6", "#4893bd", "#1f6a94"}, "isHalloween": false},
		"totalCommitContributions": count("PushEvent"), "totalIssueContributions": count("IssuesEvent"), "totalPullRequestContributions": count("PullRequestEvent"), "totalPullRequestReviewContributions": count("PullRequestReviewEvent"), "totalRepositoryContributions": count("CreateEvent")}
}
