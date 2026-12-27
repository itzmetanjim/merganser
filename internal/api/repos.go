package api

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// repoBody is what clients send to make or change a repository.
type repoBody struct {
	Name, Description, Homepage, Visibility *string
	Private                                 *bool
	HasIssues                               *bool   `json:"has_issues"`
	HasProjects                             *bool   `json:"has_projects"`
	HasWiki                                 *bool   `json:"has_wiki"`
	HasDiscussions                          *bool   `json:"has_discussions"`
	HasDownloads                            *bool   `json:"has_downloads"`
	HasPulls                                *bool   `json:"has_pull_requests"`
	PullPolicy                              *string `json:"pull_request_creation_policy"`
	IsTemplate                              *bool   `json:"is_template"`
	AutoInit                                bool    `json:"auto_init"`
	Gitignore                               string  `json:"gitignore_template"`
	License                                 string  `json:"license_template"`
	Hash                                    string  `json:"hash_algorithm"`
	DefaultBranch                           *string `json:"default_branch"`
	Squash                                  *bool   `json:"allow_squash_merge"`
	MergeCommit                             *bool   `json:"allow_merge_commit"`
	Rebase                                  *bool   `json:"allow_rebase_merge"`
	AutoMerge                               *bool   `json:"allow_auto_merge"`
	DeleteBranch                            *bool   `json:"delete_branch_on_merge"`
	UpdateBranch                            *bool   `json:"allow_update_branch"`
	SquashPR                                *bool   `json:"use_squash_pr_title_as_default"`
	SquashTitle                             *string `json:"squash_merge_commit_title"`
	SquashMessage                           *string `json:"squash_merge_commit_message"`
	MergeTitle                              *string `json:"merge_commit_title"`
	MergeMessage                            *string `json:"merge_commit_message"`
	Archived                                *bool
	Forking                                 *bool `json:"allow_forking"`
	Signoff                                 *bool `json:"web_commit_signoff_required"`
	Security                                *struct {
		Scanning   *struct{ Status string } `json:"secret_scanning"`
		Protection *struct{ Status string } `json:"secret_scanning_push_protection"`
	} `json:"security_and_analysis"`
	Properties map[string]any `json:"custom_properties"`
}

func (b *repoBody) settings(s *core.RepoSettings) {
	off := func(to *bool, v *bool) {
		if v != nil {
			*to = !*v
		}
	}
	on := func(to *bool, v *bool) {
		if v != nil {
			*to = *v
		}
	}
	str := func(to *string, v *string) {
		if v != nil {
			*to = *v
		}
	}
	off(&s.NoIssues, b.HasIssues)
	off(&s.NoProjects, b.HasProjects)
	off(&s.NoWiki, b.HasWiki)
	off(&s.NoReleases, b.HasDownloads)
	off(&s.NoPulls, b.HasPulls)
	on(&s.Discussions, b.HasDiscussions)
	off(&s.NoSquash, b.Squash)
	off(&s.NoMergeCommit, b.MergeCommit)
	off(&s.NoRebase, b.Rebase)
	on(&s.AutoMerge, b.AutoMerge)
	on(&s.DeleteBranch, b.DeleteBranch)
	on(&s.UpdateBranch, b.UpdateBranch)
	off(&s.NoFork, b.Forking)
	on(&s.Signoff, b.Signoff)
	if b.SquashPR != nil {
		s.SquashTitle = map[bool]string{true: "PR_TITLE", false: "COMMIT_OR_PR_TITLE"}[*b.SquashPR]
	}
	str(&s.SquashTitle, b.SquashTitle)
	str(&s.SquashMessage, b.SquashMessage)
	str(&s.MergeTitle, b.MergeTitle)
	str(&s.MergeMessage, b.MergeMessage)
	if b.PullPolicy != nil {
		s.PullsByWrite = *b.PullPolicy == "collaborators_only"
	}
	if x := b.Security; x != nil {
		set := func(to **bool, v *struct{ Status string }) {
			if v != nil {
				e := v.Status == "enabled"
				*to = &e
			}
		}
		set(&s.SecretScanning, x.Scanning)
		set(&s.PushProtection, x.Protection)
	}
}

func val(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (c *Ctx) createRepo(owner *core.User) error {
	var b repoBody
	if err := c.Decode(&b); err != nil {
		return err
	}
	n := core.NewRepo{Name: val(b.Name), Desc: val(b.Description), Homepage: val(b.Homepage), Visibility: val(b.Visibility), Format: b.Hash, Init: b.AutoInit, Gitignore: b.Gitignore, License: b.License, Branch: val(b.DefaultBranch)}
	if n.Visibility == "" && b.Private != nil {
		n.Visibility = map[bool]string{true: "private", false: "public"}[*b.Private]
	}
	if b.IsTemplate != nil {
		n.Template = *b.IsTemplate
	}
	b.settings(&n.Settings)
	r, err := c.S.CreateRepo(c.Ctx, owner, n)
	if err != nil {
		return err
	}
	c.Viewer().Forget()
	m := c.r().FullRepo(r)
	c.W.Header().Set("Location", m["url"].(string))
	return c.JSON(201, m)
}

// repoList answers a list of repositories with the usual parameters.
func (c *Ctx) repoList(f core.RepoFilter) error {
	page, per := c.Page()
	f.Page, f.Per = page, per
	if s := c.Q("sort"); s != "" {
		f.Sort = s
	}
	f.Asc = c.Q("direction") == "asc" || c.Q("direction") == "" && f.Sort == "full_name"
	l, n, err := c.S.Repos(c.Ctx, f)
	if err != nil {
		return err
	}
	return Paged(c, l, n, func(r *core.Repo) any { return c.r().Repo(r) })
}

func (a *API) repos() {
	a.handle("GET", "/user/repos", func(c *Ctx) error {
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		f := core.RepoFilter{Member: u.ID, Affil: c.Q("affiliation"), Visibility: c.Q("visibility")}
		if f.Visibility == "all" {
			f.Visibility = ""
		}
		switch c.Q("type") {
		case "owner":
			f.Affil = "owner"
		case "member":
			f.Affil = "collaborator,organization_member"
		case "public", "private":
			f.Visibility = c.Q("type")
		}
		if f.Sort = "full_name"; c.Q("since") != "" {
			f.Where, f.Args = "t.updated_at>=?", []any{core.ParseTime(c.Q("since"))}
		}
		return c.repoList(f)
	})
	a.handle("POST", "/user/repos", func(c *Ctx) error {
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		return c.createRepo(u)
	})
	a.handle("GET", "/users/{username}/repos", func(c *Ctx) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return err
		}
		f := core.RepoFilter{Owner: u.ID, Sort: "full_name"}
		if c.Q("type") == "member" || c.Q("type") == "all" {
			f = core.RepoFilter{Member: u.ID, Sort: "full_name"}
		}
		return c.repoList(f)
	})
	a.handle("GET", "/orgs/{org}/repos", func(c *Ctx) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		f := core.RepoFilter{Owner: o.ID, Sort: "created"}
		switch t := c.Q("type"); t {
		case "public", "private", "internal":
			f.Visibility = t
		case "forks", "sources":
			f.Kind = t
		}
		return c.repoList(f)
	})
	a.handle("POST", "/orgs/{org}/repos", func(c *Ctx) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		return c.createRepo(o)
	})
	a.handle("GET", "/repositories", func(c *Ctx) error {
		vis, args := c.S.VisibleRepos(c.Ctx)
		l, err := db.Many[core.Repo](c.Ctx, c.S.DB, "WHERE "+vis+" AND t.visibility='public' AND t.id>? ORDER BY t.id LIMIT 100", append(args, c.qint("since"))...)
		if err != nil {
			return err
		}
		if len(l) == 100 {
			c.W.Header().Set("Link", `<`+c.self()+`?since=`+strconv.FormatInt(l[99].ID, 10)+`>; rel="next"`)
		}
		return c.OK(list(l, func(r *core.Repo) any { return c.r().MiniRepo(r) }))
	})
	// Addresses by ID, which stay the same after a rename.
	byID := func(c *Ctx) error {
		r, err := c.S.RepoByID(c.Ctx, c.Int("id"))
		if err != nil {
			return err
		}
		if err := c.S.Need(c.Ctx, r, core.Read, "metadata"); err != nil {
			return err
		}
		if c.P["rest"] == "" {
			return c.OK(c.r().FullRepo(r))
		}
		u := *c.R.URL
		u.Path = "/repos/" + r.Full() + "/" + c.P["rest"]
		u.RawPath = ""
		q := c.R.Clone(c.R.Context())
		q.URL = &u
		c.API.ServeHTTP(c.W, q)
		return nil
	}
	a.handle("GET", "/repositories/{id}", byID)
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		a.handle(m, "/repositories/{id}/{rest*}", byID)
	}

	a.repo("GET", "", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return c.OK(c.r().FullRepo(r)) })
	a.repo("PATCH", "", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b repoBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Archived != nil && *b.Archived != r.Archived {
			if err := c.S.SetArchived(c.Ctx, r, *b.Archived); err != nil {
				return err
			}
		}
		if r.Archived {
			return c.OK(c.r().FullRepo(r))
		}
		if b.Name != nil && *b.Name != r.Name && *b.Name != "" {
			if err := c.S.RenameRepo(c.Ctx, r, *b.Name); err != nil {
				return err
			}
		}
		vis := val(b.Visibility)
		if vis == "" && b.Private != nil && *b.Private != (r.Visibility != "public") {
			vis = map[bool]string{true: "private", false: "public"}[*b.Private]
		}
		if vis != "" && vis != r.Visibility {
			if err := c.S.SetVisibility(c.Ctx, r, vis); err != nil {
				return err
			}
		}
		if b.DefaultBranch != nil && *b.DefaultBranch != r.Branch {
			if err := c.S.SetDefaultBranch(c.Ctx, r, *b.DefaultBranch); err != nil {
				return err
			}
		}
		if b.Description != nil {
			r.Desc = *b.Description
		}
		if b.Homepage != nil {
			r.Homepage = *b.Homepage
		}
		if b.IsTemplate != nil {
			r.Template = *b.IsTemplate
		}
		s := r.Settings.V
		if b.settings(&s); s.NoSquash && s.NoRebase && s.NoMergeCommit {
			return core.Invalid("Repository", "merge_commit_allowed", "no_merge_method", "Sorry, you need to allow at least one merge strategy. Merge commits, squash merging, and rebase merging cannot all be disabled.")
		}
		r.Settings.V = s
		r.UpdatedAt = db.Now()
		if err := c.S.SaveRepo(c.Ctx, r, "description", "homepage", "template", "settings", "updated_at"); err != nil {
			return err
		}
		c.S.Emit(c.Ctx, &core.Event{Name: "repository", Action: "edited", Repo: r, Sender: c.Viewer().User})
		return c.OK(c.r().FullRepo(r))
	})
	a.repo("DELETE", "", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		if err := c.S.RemoveRepo(c.Ctx, r); err != nil {
			return err
		}
		return c.None()
	})
	a.repo("GET", "/hash-algorithm", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return c.OK(M{"hash_algorithm": string(r.Format)}) })
	a.repo("PUT", "/hash-algorithm", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Hash string `json:"hash_algorithm"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		f, err := oid.ParseFormat(b.Hash, r.Format)
		if err != nil {
			return core.Invalid("Repository", "hash_algorithm", "invalid", "hash_algorithm must be sha1 or sha256")
		}
		if err := c.S.ConvertFormat(c.Ctx, r, f); err != nil {
			return err
		}
		return c.OK(M{"hash_algorithm": string(r.Format)})
	})
	a.repo("POST", "/transfer", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct {
			To   string `json:"new_owner"`
			Name string `json:"new_name"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		to, err := c.S.UserByLogin(c.Ctx, b.To)
		if err != nil {
			return core.Invalid("Repository", "new_owner", "invalid", "There is no account called %s.", b.To)
		}
		if _, err := c.S.GiveRepo(c.Ctx, r, to, b.Name); err != nil {
			return err
		}
		return c.JSON(202, c.r().MiniRepo(r))
	})
	a.repo("GET", "/forks", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		f := core.RepoFilter{ForksOf: r.ID, Sort: "created"}
		page, per := c.Page()
		f.Page, f.Per = page, per
		if c.Q("sort") == "oldest" {
			f.Asc = true
		} else if c.Q("sort") == "stargazers" {
			f.Sort = "stars"
		}
		l, n, err := c.S.Repos(c.Ctx, f)
		if err != nil {
			return err
		}
		return Paged(c, l, n, func(r *core.Repo) any { return c.r().Repo(r) })
	})
	a.repo("POST", "/forks", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Org  string `json:"organization"`
			Name string
			Only bool `json:"default_branch_only"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		to, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		if b.Org != "" {
			if to, err = c.S.UserByLogin(c.Ctx, b.Org); err != nil {
				return core.Invalid("Fork", "organization", "invalid", "There is no organization called %s.", b.Org)
			}
		}
		f, err := c.S.Fork(c.Ctx, r, to, core.ForkOptions{Name: b.Name, OnlyBranch: b.Only})
		if err != nil {
			return err
		}
		return c.JSON(202, c.r().FullRepo(f))
	})
	a.handle("POST", "/repos/{owner}/{repo}/generate", func(c *Ctx) error {
		src, err := c.S.Repo(c.Ctx, c.P["owner"], c.P["repo"], core.Read, "contents")
		if err != nil {
			return err
		}
		var b struct {
			Owner, Name, Description string
			All                      bool `json:"include_all_branches"`
			Private                  bool
			Visibility               string
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		to, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		if b.Owner != "" {
			if to, err = c.S.UserByLogin(c.Ctx, b.Owner); err != nil {
				return err
			}
		}
		if b.Visibility == "" {
			b.Visibility = map[bool]string{true: "private", false: "public"}[b.Private]
		}
		r, err := c.S.Generate(c.Ctx, src, to, core.NewRepo{Name: b.Name, Desc: b.Description, Visibility: b.Visibility}, b.All)
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().FullRepo(r))
	})
	a.repo("POST", "/merge-upstream", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct{ Branch string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		how, from, err := c.S.SyncFork(c.Ctx, r, b.Branch, false)
		if err != nil {
			return err
		}
		return c.OK(M{"message": map[string]string{"none": "This branch is not behind the upstream " + from + ".", "fast-forward": "Successfully fetched and fast-forwarded from upstream " + from + ".", "merge": "Successfully fetched and merged from upstream " + from + "."}[how], "merge_type": how, "base_branch": from})
	})
	a.repo("GET", "/topics", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return c.OK(M{"names": strs(r.Topics.V)}) })
	a.repo("PUT", "/topics", core.Maintain, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct{ Names []string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		l, err := core.CleanTopics(b.Names)
		if err != nil {
			return err
		}
		r.Topics.V = l
		if err := c.S.SaveRepo(c.Ctx, r, "topics"); err != nil {
			return err
		}
		return c.OK(M{"names": strs(l)})
	})
	a.repo("GET", "/languages", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		m := r.Languages.V
		if m == nil {
			m = map[string]int64{}
		}
		return c.OK(m)
	})
	a.repo("GET", "/teams", core.Read, "administration", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.Team](c.Ctx, c.S.DB, "WHERE t.id IN (SELECT team_id FROM team_repos WHERE repo_id=?) ORDER BY t.name", r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(t *core.Team) any {
			m := c.r().Team(r.Owner, t)
			p, _ := db.Vals[string](c.Ctx, c.S.DB, "SELECT permission FROM team_repos WHERE repo_id=? AND team_id=?", r.ID, t.ID)
			if len(p) > 0 {
				lv, _ := core.ParseLevel(p[0])
				m["permission"], m["permissions"] = lv.API(), Permissions(lv)
			}
			return m
		})
	})

	// People.
	person := func(c *Ctx, r *core.Repo, u *core.User) M {
		l := c.S.UserRole(c.Ctx, u, r)
		m := c.r().User(u).(M)
		m["permissions"], m["role_name"] = Permissions(l), l.String()
		return m
	}
	a.repo("GET", "/collaborators", core.Write, "metadata", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Collaborators(c.Ctx, r, pick(c.Q("affiliation"), "all"))
		if err != nil {
			return err
		}
		if want, ok := core.ParseLevel(c.Q("permission")); ok && c.Q("permission") != "" {
			l = slices.DeleteFunc(l, func(u *core.User) bool { return c.S.UserRole(c.Ctx, u, r) < want })
		}
		return List(c, l, func(u *core.User) any { return person(c, r, u) })
	})
	a.repo("GET", "/collaborators/{username}", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil || c.S.UserRole(c.Ctx, u, r) < core.Read {
			return core.ErrNotFound
		}
		return c.None()
	})
	a.repo("GET", "/collaborators/{username}/permission", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return err
		}
		l := c.S.Role(c.Ctx, &core.Viewer{User: u}, r)
		p := map[core.Level]string{core.None: "none", core.Read: "read", core.Triage: "read", core.Write: "write", core.Maintain: "write", core.Admin: "admin"}[l]
		return c.OK(M{"permission": p, "role_name": l.String(), "user": person(c, r, u)})
	})
	a.repo("PUT", "/collaborators/{username}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct{ Permission string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return err
		}
		l, ok := core.ParseLevel(pick(b.Permission, "push"))
		if !ok {
			return core.Invalid("Repository", "permission", "invalid", "permission must be pull, triage, push, maintain or admin")
		}
		in, err := c.S.SetCollaborator(c.Ctx, r, u, l)
		if err != nil {
			return err
		}
		if in == nil {
			return c.None()
		}
		return c.JSON(201, c.repoInvite(r, in))
	})
	a.repo("DELETE", "/collaborators/{username}", core.Read, "administration", func(c *Ctx, r *core.Repo) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return err
		}
		if err := c.S.RemoveCollaborator(c.Ctx, r, u); err != nil {
			return err
		}
		return c.None()
	})
	a.repo("GET", "/invitations", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.RepoInvite](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.permission NOT LIKE 'owner%' ORDER BY t.id", r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(i *core.RepoInvite) any { return c.repoInvite(r, i) })
	})
	invite := func(h func(c *Ctx, r *core.Repo, i *core.RepoInvite) error) func(c *Ctx, r *core.Repo) error {
		return func(c *Ctx, r *core.Repo) error {
			i, err := db.ByID[core.RepoInvite](c.Ctx, c.S.DB, c.Int("invitation_id"))
			if err != nil || i.RepoID != r.ID {
				return core.ErrNotFound
			}
			return h(c, r, i)
		}
	}
	a.repo("PATCH", "/invitations/{invitation_id}", core.Admin, "administration", invite(func(c *Ctx, r *core.Repo, i *core.RepoInvite) error {
		var b struct{ Permissions string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		l, ok := core.ParseLevel(b.Permissions)
		if !ok || l < core.Read {
			return core.Invalid("RepositoryInvitation", "permissions", "invalid", "permissions must be read, triage, write, maintain or admin")
		}
		i.Permission = l.String()
		if err := db.Save(c.Ctx, c.S.DB, i, "permission"); err != nil {
			return err
		}
		return c.OK(c.repoInvite(r, i))
	}))
	a.repo("DELETE", "/invitations/{invitation_id}", core.Admin, "administration", invite(func(c *Ctx, r *core.Repo, i *core.RepoInvite) error {
		c.S.DB.Exec(c.Ctx, "DELETE FROM repo_invites WHERE id=?", i.ID)
		return c.None()
	}))
	a.handle("GET", "/user/repository_invitations", func(c *Ctx) error {
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		l, err := db.Many[core.RepoInvite](c.Ctx, c.S.DB, "WHERE t.user_id=? AND t.permission NOT LIKE 'owner%' ORDER BY t.id", u.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(i *core.RepoInvite) any {
			r, err := c.S.RepoByID(c.Ctx, i.RepoID)
			if err != nil {
				return nil
			}
			return c.repoInvite(r, i)
		})
	})
	for m, yes := range map[string]bool{"PATCH": true, "DELETE": false} {
		a.handle(m, "/user/repository_invitations/{invitation_id}", func(c *Ctx) error {
			if err := c.S.AnswerRepoInvite(c.Ctx, c.Int("invitation_id"), yes); err != nil {
				return err
			}
			return c.None()
		})
	}

	// Deploy keys.
	a.repo("GET", "/keys", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.SSHKey](c.Ctx, c.S.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(k *core.SSHKey) any { return c.deployKey(r, k) })
	})
	a.repo("POST", "/keys", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Title, Key string
			ReadOnly   bool `json:"read_only"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		k := &core.SSHKey{RepoID: r.ID, Use: "deploy", Title: b.Title, PublicKey: b.Key, ReadOnly: b.ReadOnly}
		if err := c.S.AddSSHKey(c.Ctx, k); err != nil {
			return err
		}
		return c.JSON(201, c.deployKey(r, k))
	})
	a.repo("GET", "/keys/{key_id}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		k, err := db.ByID[core.SSHKey](c.Ctx, c.S.DB, c.Int("key_id"))
		if err != nil || k.RepoID != r.ID {
			return core.ErrNotFound
		}
		return c.OK(c.deployKey(r, k))
	})
	a.repo("DELETE", "/keys/{key_id}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		k, err := db.ByID[core.SSHKey](c.Ctx, c.S.DB, c.Int("key_id"))
		if err != nil || k.RepoID != r.ID {
			return core.ErrNotFound
		}
		if err := c.S.DeleteSSHKey(c.Ctx, k); err != nil {
			return err
		}
		return c.None()
	})

	// Autolinks.
	auto := func(c *Ctx, l *core.Autolink) any {
		return M{"id": l.ID, "key_prefix": l.Prefix, "url_template": l.Template, "is_alphanumeric": l.Alphanumeric, "updated_at": core.ISO(l.UpdatedAt)}
	}
	a.repo("GET", "/autolinks", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.Autolink](c.Ctx, c.S.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
		if err != nil {
			return err
		}
		return c.OK(list(l, func(l *core.Autolink) any { return auto(c, l) }))
	})
	a.repo("POST", "/autolinks", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		b := struct {
			Prefix   string `json:"key_prefix"`
			Template string `json:"url_template"`
			Alnum    *bool  `json:"is_alphanumeric"`
		}{}
		if err := c.Decode(&b); err != nil {
			return err
		}
		l := &core.Autolink{RepoID: r.ID, Prefix: b.Prefix, Template: b.Template, Alphanumeric: b.Alnum == nil || *b.Alnum}
		if err := c.S.AddAutolink(c.Ctx, r, l); err != nil {
			return err
		}
		c.W.Header().Set("Location", c.self()+"/"+strconv.FormatInt(l.ID, 10))
		return c.JSON(201, auto(c, l))
	})
	a.repo("GET", "/autolinks/{autolink_id}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		l, err := db.ByID[core.Autolink](c.Ctx, c.S.DB, c.Int("autolink_id"))
		if err != nil || l.RepoID != r.ID {
			return core.ErrNotFound
		}
		return c.OK(auto(c, l))
	})
	a.repo("DELETE", "/autolinks/{autolink_id}", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		n, err := c.S.DB.Exec(c.Ctx, "DELETE FROM autolinks WHERE id=? AND repo_id=?", c.Int("autolink_id"), r.ID)
		if err != nil || n == 0 {
			return core.ErrNotFound
		}
		return c.None()
	})

	// Switches with three operations each.
	toggle := func(path string, get func(r *core.Repo) bool, set func(s *core.RepoSettings, on bool), show func(on bool) any) {
		a.repo("GET", path, core.Read, "administration", func(c *Ctx, r *core.Repo) error {
			if show == nil {
				if !get(r) {
					return core.ErrNotFound
				}
				return c.None()
			}
			return c.OK(show(get(r)))
		})
		for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
			a.repo(m, path, core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
				set(&r.Settings.V, on)
				if err := c.S.SaveRepo(c.Ctx, r, "settings"); err != nil {
					return err
				}
				return c.None()
			})
		}
	}
	toggle("/vulnerability-alerts", func(r *core.Repo) bool { return a.S.AlertsOn(r, "dependency") }, func(s *core.RepoSettings, on bool) { s.DepAlerts = &on }, nil)
	toggle("/private-vulnerability-reporting", func(r *core.Repo) bool { return r.Settings.V.PrivateReports }, func(s *core.RepoSettings, on bool) { s.PrivateReports = on }, func(on bool) any { return M{"enabled": on} })
	toggle("/immutable-releases", func(r *core.Repo) bool { return r.Settings.V.ImmutableTags }, func(s *core.RepoSettings, on bool) { s.ImmutableTags = on }, func(on bool) any { return M{"enabled": on, "enforced_by_owner": false} })

	// Rulesets.
	a.repo("GET", "/rulesets", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Rulesets(c.Ctx, r, c.Q("includes_parents") != "false")
		if err != nil {
			return err
		}
		l = slices.DeleteFunc(l, func(s *core.Ruleset) bool {
			return s.Classic || c.Q("targets") != "" && !slices.Contains(strings.Split(c.Q("targets"), ","), s.Target)
		})
		return List(c, l, func(s *core.Ruleset) any { return c.ruleset(r, s, false) })
	})
	a.repo("POST", "/rulesets", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		s := &core.Ruleset{RepoID: r.ID}
		if err := c.readRuleset(s); err != nil {
			return err
		}
		if err := c.S.SaveRuleset(c.Ctx, s); err != nil {
			return err
		}
		return c.JSON(201, c.ruleset(r, s, true))
	})
	ruleset := func(h func(c *Ctx, r *core.Repo, s *core.Ruleset) error) func(c *Ctx, r *core.Repo) error {
		return func(c *Ctx, r *core.Repo) error {
			s, err := db.ByID[core.Ruleset](c.Ctx, c.S.DB, c.Int("ruleset_id"))
			if err != nil || s.Classic || s.RepoID != r.ID && !(s.RepoID == 0 && s.OwnerID == r.OwnerID && c.R.Method == "GET") {
				return core.ErrNotFound
			}
			return h(c, r, s)
		}
	}
	a.repo("GET", "/rulesets/{ruleset_id}", core.Read, "metadata", ruleset(func(c *Ctx, r *core.Repo, s *core.Ruleset) error { return c.OK(c.ruleset(r, s, true)) }))
	a.repo("PUT", "/rulesets/{ruleset_id}", core.Admin, "administration", ruleset(func(c *Ctx, r *core.Repo, s *core.Ruleset) error {
		if err := c.readRuleset(s); err != nil {
			return err
		}
		if err := c.S.SaveRuleset(c.Ctx, s); err != nil {
			return err
		}
		return c.OK(c.ruleset(r, s, true))
	}))
	a.repo("DELETE", "/rulesets/{ruleset_id}", core.Admin, "administration", ruleset(func(c *Ctx, r *core.Repo, s *core.Ruleset) error {
		c.S.DB.Exec(c.Ctx, "DELETE FROM rulesets WHERE id=?", s.ID)
		c.S.Audit(c.Ctx, 0, r.ID, "repository_ruleset.destroy", M{"name": s.Name})
		return c.None()
	}))
	a.repo("GET", "/rules/branches/{branch*}", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.RulesFor(c.Ctx, r, "refs/heads/"+c.P["branch"])
		if err != nil {
			return err
		}
		l = slices.DeleteFunc(l, func(x core.ActiveRule) bool { return x.Set.Classic })
		return List(c, l, func(x core.ActiveRule) any {
			m := M{"type": x.Type, "ruleset_id": x.Set.ID, "ruleset_source_type": "Repository", "ruleset_source": r.Full()}
			if x.Set.RepoID == 0 {
				m["ruleset_source_type"], m["ruleset_source"] = "Organization", r.Owner.Login
			}
			if len(x.Params) > 0 {
				m["parameters"] = x.Params
			}
			return m
		})
	})
	a.repo("GET", "/codeowners/errors", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		o := c.S.CodeOwners(r, pick(c.Q("ref"), r.Branch))
		if o == nil {
			return core.ErrNotFound
		}
		out := []any{}
		for _, e := range o.Errors {
			out = append(out, M{"line": e.Line, "column": 1, "kind": e.Kind, "source": e.Source, "suggestion": null(e.Suggestion), "message": e.Kind + " on line " + strconv.Itoa(e.Line) + ": " + e.Source, "path": o.Path})
		}
		return c.OK(M{"errors": out})
	})
	a.repo("GET", "/activity", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		if s := c.Q("ref"); s != "" {
			if !strings.HasPrefix(s, "refs/") {
				s = "refs/heads/" + s
			}
			q += " AND t.ref=?"
			args = append(args, s)
		}
		if s := c.Q("activity_type"); s != "" {
			q += " AND t.kind=?"
			args = append(args, s)
		}
		if s := c.Q("actor"); s != "" {
			u, err := c.S.UserByLogin(c.Ctx, s)
			if err != nil {
				return err
			}
			q += " AND t.actor_id=?"
			args = append(args, u.ID)
		}
		dir := "DESC"
		if c.Q("direction") == "asc" {
			dir = "ASC"
		}
		l, err := db.Many[core.Activity](c.Ctx, c.S.DB, q+" ORDER BY t.id "+dir+" LIMIT 1000", args...)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Activity) any {
			return M{"id": x.ID, "node_id": node.ID("ACT", x.ID), "before": x.Before, "after": x.After, "ref": x.Ref, "timestamp": core.ISO(x.CreatedAt), "activity_type": x.Kind, "actor": c.r().UserID(x.ActorID)}
		})
	})
	a.repo("GET", "/properties/values", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		out := []any{}
		for k, v := range r.Properties.V {
			out = append(out, M{"property_name": k, "value": v})
		}
		return c.OK(out)
	})
	a.repo("PATCH", "/properties/values", core.Admin, "administration", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Properties []struct {
				Name  string `json:"property_name"`
				Value any    `json:"value"`
			}
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		m := map[string]any{}
		for _, p := range b.Properties {
			m[p.Name] = p.Value
		}
		if err := c.S.SetProperties(c.Ctx, r, m); err != nil {
			return err
		}
		return c.None()
	})
}

func (c *Ctx) repoInvite(r *core.Repo, i *core.RepoInvite) any {
	x := c.r()
	return M{"id": i.ID, "node_id": node.ID("RI", i.ID), "repository": x.MiniRepo(r), "invitee": x.UserID(i.UserID), "inviter": x.UserID(i.InviterID), "permissions": i.Permission, "created_at": core.ISO(i.CreatedAt), "url": x.API("/user/repository_invitations/%d", i.ID), "html_url": x.Web("/%s/invitations", r.Full()), "expired": false}
}

func (c *Ctx) deployKey(r *core.Repo, k *core.SSHKey) any {
	var by any
	if k.AddedBy != 0 {
		by = c.S.UserByID(c.Ctx, k.AddedBy).Login
	}
	return M{"id": k.ID, "key": k.PublicKey, "url": c.r().API("/repos/%s/keys/%d", r.Full(), k.ID), "title": k.Title, "verified": true, "created_at": core.ISO(k.CreatedAt), "read_only": k.ReadOnly, "added_by": by, "last_used": core.ISO(k.UsedAt), "enabled": true}
}

func (c *Ctx) readRuleset(s *core.Ruleset) error {
	m, err := c.Map()
	if err != nil {
		return err
	}
	var b struct {
		Name, Target, Enforcement string
		Bypass                    []core.Bypass `json:"bypass_actors"`
		Conditions                core.Cond
		Rules                     []core.Rule
	}
	if err := c.Decode(&b); err != nil {
		return err
	}
	set := func(k string, f func()) {
		if _, ok := m[k]; ok {
			f()
		}
	}
	set("name", func() { s.Name = b.Name })
	set("target", func() { s.Target = b.Target })
	set("enforcement", func() { s.Enforcement = b.Enforcement })
	set("bypass_actors", func() { s.Bypass.V = b.Bypass })
	set("conditions", func() { s.Conditions.V = b.Conditions })
	set("rules", func() { s.Rules.V = b.Rules })
	s.Target, s.Enforcement = pick(s.Target, "branch"), pick(s.Enforcement, "active")
	return core.ValidateRuleset(s)
}

func (c *Ctx) ruleset(r *core.Repo, s *core.Ruleset, full bool) M {
	x := c.r()
	api, web := "", ""
	m := M{"id": s.ID, "node_id": node.ID("RRS", s.ID), "name": s.Name, "target": s.Target, "enforcement": s.Enforcement, "created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt)}
	if s.RepoID != 0 && r != nil {
		m["source_type"], m["source"] = "Repository", r.Full()
		api, web = x.API("/repos/%s/rulesets/%d", r.Full(), s.ID), x.Web("/%s/rules/%d", r.Full(), s.ID)
	} else {
		o := c.S.UserByID(c.Ctx, s.OwnerID).Login
		m["source_type"], m["source"] = "Organization", o
		api, web = x.API("/orgs/%s/rulesets/%d", o, s.ID), x.Web("/organizations/%s/settings/rules/%d", o, s.ID)
	}
	m["_links"] = M{"self": M{"href": api}, "html": M{"href": web}}
	if !full {
		return m
	}
	if m["bypass_actors"] = s.Bypass.V; s.Bypass.V == nil {
		m["bypass_actors"] = []any{}
	}
	var cond M
	b, _ := json.Marshal(s.Conditions.V)
	json.Unmarshal(b, &cond)
	m["conditions"] = cond
	if m["rules"] = s.Rules.V; s.Rules.V == nil {
		m["rules"] = []any{}
	}
	m["current_user_can_bypass"] = "never"
	if r != nil && c.S.Bypasses(c.Ctx, r, s, false) {
		m["current_user_can_bypass"] = "always"
	}
	return m
}
