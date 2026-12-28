package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// repoMenu is the list of settings of a repository.
func (w *Web) repoMenu(p *Page) []Link {
	c := w.S.Cfg.Components
	l := []Link{{Name: "General", Path: "", Icon: "gear"}, {Name: "Collaborators and teams", Path: "/access", Icon: "users"},
		{Group: "Code", Name: "Branches", Path: "/branches", Icon: "branch"}, {Group: "Code", Name: "Rules", Path: "/rules", Icon: "law"}}
	if c.Mirrors {
		l = append(l, Link{Group: "Code", Name: "Mirror", Path: "/mirror", Icon: "refresh"})
	}
	l = append(l, Link{Group: "Code", Name: "Environments", Path: "/environments", Icon: "rocket"})
	if c.Webhooks {
		l = append(l, Link{Group: "Integrations", Name: "Webhooks", Path: "/hooks", Icon: "plug"})
	}
	l = append(l, Link{Group: "Integrations", Name: "Deploy keys", Path: "/keys", Icon: "key"}, Link{Group: "Integrations", Name: "Autolinks", Path: "/autolinks", Icon: "link"},
		Link{Group: "Security", Name: "Security", Path: "/security", Icon: "shield"}, Link{Group: "Security", Name: "Interaction limits", Path: "/limits", Icon: "ban"})
	if p.Repo.Owner.IsOrg() {
		l = append(l, Link{Group: "Security", Name: "Custom properties", Path: "/properties", Icon: "tag"})
	}
	l = append(l, Link{Group: "Security", Name: "Audit log", Path: "/log", Icon: "history"})
	l = p.add(l, w.hooks.repoSettings, "")
	for i := range l {
		l[i].Path = p.Path("/settings%s", l[i].Path)
	}
	return l
}

// feature is a part of a repository that can be switched.
type feature struct {
	Key, Name, Help string
	On, Off         bool // Off: the instance doesn't have it
}

func (w *Web) features(p *Page) []feature {
	s, c := &p.Repo.Settings.V, w.S.Cfg.Components
	return []feature{{"issues", "Issues", "Reports, ideas and tasks.", !s.NoIssues, !c.Issues}, {"pulls", "Pull requests", "Suggested changes with review.", !s.NoPulls, !c.Pulls}, {"discussions", "Discussions", "Questions and conversations that aren't tasks.", s.Discussions, !c.Discussions},
		{"projects", "Projects", "Boards and tables of issues.", !s.NoProjects, !c.Projects}, {"wiki", "Wiki", "Pages kept in a repository of their own.", !s.NoWiki, !c.Wiki}, {"releases", "Releases", "Published versions with files.", !s.NoReleases, !c.Releases}, {"packages", "Packages", "Packages published from here.", !s.NoPackages, !c.Packages}, {"ci", "Workflows", "Jobs that run when something happens.", !s.NoCI, !c.CI}}
}

func (w *Web) repoSettings(p *Page) error {
	r, s := p.Repo, w.S
	d := M{"R": r, "Set": r.Settings.V}
	switch p.V("part") {
	case "":
		d["Features"] = w.features(p)
		d["Homes"] = p.homes()
		if in, err := db.One[core.RepoInvite](p.Ctx, s.DB, "WHERE t.repo_id=? AND t.permission LIKE 'owner%'", r.ID); err == nil {
			d["Offer"], d["To"] = in, s.UserByID(p.Ctx, in.UserID)
		}
		d["Branches"] = branchNames(p)
		return p.Settings("repo", "settings/repo", "Settings", d)
	case "access":
		us, err := s.Collaborators(p.Ctx, r, "direct")
		if err != nil {
			return err
		}
		var out []M
		for _, u := range us {
			if u.ID == r.OwnerID {
				continue
			}
			lv, _ := s.DB.Str(p.Ctx, "SELECT permission FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, u.ID)
			if lv == "" {
				continue
			}
			out = append(out, M{"U": u, "Level": lv})
		}
		d["People"] = out
		inv, _ := db.Many[core.RepoInvite](p.Ctx, s.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
		var wait []M
		for _, i := range inv {
			lv := i.Permission
			if i.Offer() {
				lv = "new owner"
			}
			wait = append(wait, M{"I": i, "U": p.U(i.UserID), "Level": lv})
		}
		d["Waiting"] = wait
		if r.Owner.IsOrg() {
			teams, _ := s.Teams(p.Ctx, r.Owner)
			var have, rest []M
			for _, t := range teams {
				lv, _ := s.DB.Str(p.Ctx, "SELECT permission FROM team_repos WHERE team_id=? AND repo_id=?", t.ID, r.ID)
				m := M{"T": t, "Level": lv}
				if lv != "" {
					have = append(have, m)
				} else {
					rest = append(rest, m)
				}
			}
			d["Teams"], d["OtherTeams"] = have, rest
			d["Default"] = r.Owner.Prefs.V.DefaultPermission
		}
		return p.Settings("repo", "settings/access", "Collaborators and teams", d)
	case "branches":
		l := branchNames(p)
		var out []M
		for _, b := range l {
			if s.Protected(p.Ctx, r, b) {
				out = append(out, M{"Name": b})
			}
		}
		d["Branches"], d["Protected"] = l, out
		return p.Settings("repo", "settings/branches", "Branches", d)
	case "rules":
		l, err := s.Rulesets(p.Ctx, r, true)
		if err != nil {
			return err
		}
		d["L"], d["Base"] = l, p.Path("/settings/rules")
		return p.Settings("repo", "settings/rules", "Rules", d)
	case "mirror":
		if m := r.Mirror.V; m != nil {
			if t, err := s.Unseal(m.Secret); err == nil {
				d["Who"], _, _ = strings.Cut(t, ":")
			}
		}
		return p.Settings("repo", "settings/mirror", "Mirror", d)
	case "environments":
		d["L"], _ = s.Environments(p.Ctx, r.ID)
		return p.Settings("repo", "settings/environments", "Environments", d)
	case "hooks":
		return w.hookList(p, "repo", "WHERE t.repo_id=? ORDER BY t.id", r.ID)
	case "keys":
		d["L"], _ = db.Many[core.SSHKey](p.Ctx, s.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
		return p.Settings("repo", "settings/deploy-keys", "Deploy keys", d)
	case "autolinks":
		d["L"] = s.Autolinks(p.Ctx, r.ID)
		return p.Settings("repo", "settings/autolinks", "Autolinks", d)
	case "security":
		d["Features"] = p.guards()
		return p.Settings("repo", "settings/repo-security", "Security", d)
	case "limits":
		if u := r.Settings.V.InteractionUntil; u > 0 && u < db.Now() {
			r.Settings.V.Interaction = ""
		}
		d["Blocked"], _ = db.Many[core.User](p.Ctx, s.DB, "WHERE t.id IN (SELECT target_id FROM blocks WHERE user_id=?) ORDER BY t.lower_login", r.OwnerID)
		return p.Settings("repo", "settings/limits", "Interaction limits", d)
	case "properties":
		if !r.Owner.IsOrg() {
			return core.ErrNotFound
		}
		d["L"], _ = s.Properties(p.Ctx, r.OwnerID)
		d["Owns"] = s.NeedOrg(p.Ctx, r.Owner, "admin", true) == nil
		return p.Settings("repo", "settings/properties", "Custom properties", d)
	case "log":
		return w.auditPage(p, "repo", "t.repo_id=?", r.ID)
	}
	return core.ErrNotFound
}

func branchNames(p *Page) []string {
	l, _ := p.branches("", 0)
	var out []string
	for _, x := range l {
		out = append(out, strings.TrimPrefix(x.Name, "refs/heads/"))
	}
	return out
}

func (w *Web) repoSettingsSave(p *Page) error {
	r, s := p.Repo, w.S
	if err := s.Need(p.Ctx, r, core.Admin, "administration"); err != nil {
		return err
	}
	v := &r.Settings.V
	id := p.FN("id")
	saved := func(cols ...string) error {
		if err := s.SaveRepo(p.Ctx, r, cols...); err != nil {
			return err
		}
		return p.Back("Saved.")
	}
	switch p.V("part") {
	case "general":
		r.Desc, r.Homepage, r.Template = p.F("description"), p.F("homepage"), p.On("template")
		var err error
		if r.Topics.V, err = core.CleanTopics(strings.FieldsFunc(p.F("topics"), func(c rune) bool { return c == ',' || c == ' ' })); err != nil {
			return err
		}
		return saved("description", "homepage", "template", "topics")
	case "features":
		on := func(k string) bool { return p.On(k) }
		v.NoIssues, v.NoPulls, v.Discussions, v.NoProjects, v.NoWiki, v.NoReleases, v.NoPackages, v.NoCI = !on("issues"), !on("pulls"), on("discussions"), !on("projects"), !on("wiki"), !on("releases"), !on("packages"), !on("ci")
		v.WikiWriters, v.NoFork, v.PullsByWrite, v.ImmutableTags = p.On("wiki_writers"), !p.On("forks"), p.On("pulls_by_write"), p.On("immutable")
		return saved("settings")
	case "merging":
		v.NoMergeCommit, v.NoSquash, v.NoRebase = !p.On("merge"), !p.On("squash"), !p.On("rebase")
		if v.NoMergeCommit && v.NoSquash && v.NoRebase {
			return core.Bad(422, "Leave at least one way to merge.")
		}
		v.AutoMerge, v.DeleteBranch, v.UpdateBranch, v.Signoff = p.On("auto"), p.On("delete_branch"), p.On("update_branch"), p.On("signoff")
		v.MergeTitle, v.MergeMessage, _ = strings.Cut(p.F("merge_text"), "+")
		v.SquashTitle, v.SquashMessage, _ = strings.Cut(p.F("squash_text"), "+")
		return saved("settings")
	case "rename":
		if err := s.RenameRepo(p.Ctx, r, p.F("name")); err != nil {
			return err
		}
		return p.Go(p.Path("/settings"), "It is called "+r.Name+" now. The old address leads here.")
	case "visibility":
		if err := s.SetVisibility(p.Ctx, r, p.F("visibility")); err != nil {
			return err
		}
		return p.Back("Saved.")
	case "archive":
		if err := s.SetArchived(p.Ctx, r, p.On("on")); err != nil {
			return err
		}
		if r.Archived {
			return p.Go(p.Path("/settings"), "The repository is archived. Nobody can change it until you unarchive it.")
		}
		return p.Go(p.Path("/settings"), "The repository is unarchived.")
	case "format":
		if p.F("confirm") != r.Name {
			return core.Bad(422, "Type %s to confirm.", r.Name)
		}
		if err := s.ConvertFormat(p.Ctx, r, oid.Format(p.F("format"))); err != nil {
			return err
		}
		return p.Go(p.Path("/settings"), "Done. Everybody has to clone it again; old commit addresses still lead to the right place.")
	case "transfer":
		to, err := s.UserByLogin(p.Ctx, p.Login("owner"))
		if err != nil {
			return core.Bad(404, "There is no user %s.", p.F("owner"))
		}
		if p.F("confirm") != r.Full() {
			return core.Bad(422, "Type %s to confirm.", r.Full())
		}
		waits, err := s.GiveRepo(p.Ctx, r, to, "")
		if err != nil {
			return err
		}
		if waits {
			return p.Go(p.Path("/settings"), to.Login+" has to accept the transfer. Until then the repository stays with you.")
		}
		return p.Go("/"+to.Login+"/"+r.Name, "It belongs to "+to.Login+" now.")
	case "delete":
		if p.F("confirm") != r.Full() {
			return core.Bad(422, "Type %s to confirm.", r.Full())
		}
		name, owner := r.Full(), r.Owner.Login
		if err := s.DeleteRepo(p.Ctx, r); err != nil {
			return err
		}
		return p.Go("/"+owner, "Deleted "+name+".")
	case "access":
		lv, _ := core.ParseLevel(p.F("level"))
		if t := p.F("team"); t != "" {
			team, err := s.Team(p.Ctx, r.Owner, t)
			if err != nil {
				return err
			}
			if p.F("do") == "remove" {
				lv = core.None
			}
			if err := s.SetTeamRepo(p.Ctx, r.Owner, team, r, lv); err != nil {
				return err
			}
			return p.Back()
		}
		u, err := s.UserByLogin(p.Ctx, p.Login("login"))
		if err != nil {
			if u = s.UserByEmail(p.Ctx, p.F("login")); u == nil {
				return core.Bad(404, "There is no user %s.", p.F("login"))
			}
		}
		if p.F("do") == "remove" {
			if _, err := s.DB.Exec(p.Ctx, "DELETE FROM repo_invites WHERE repo_id=? AND user_id=?", r.ID, u.ID); err != nil {
				return err
			}
			if err := s.RemoveCollaborator(p.Ctx, r, u); err != nil && core.StatusOf(err) != 404 {
				return err
			}
			return p.Back()
		}
		in, err := s.SetCollaborator(p.Ctx, r, u, lv)
		if err != nil {
			return err
		}
		if in != nil {
			return p.Back(u.Login + " is invited.")
		}
	case "branches":
		if err := s.SetDefaultBranch(p.Ctx, r, p.F("branch")); err != nil {
			return err
		}
		return p.Back("Saved.")
	case "mirror":
		switch p.F("do") {
		case "stop":
			if err := s.SetMirror(p.Ctx, r, nil, "", ""); err != nil {
				return err
			}
			return p.Back("It is no mirror any more.")
		case "now":
			if r.Mirror.V != nil {
				if err := s.Later(p.Ctx, "mirror", fmt.Sprint(r.ID), r.ID, 0); err != nil {
					return err
				}
			}
			return p.Back("It syncs in a moment.")
		}
		m := &core.Mirror{URL: p.F("url"), Push: p.F("way") == "push", Minutes: int(p.FN("hours") * 60)}
		if o := r.Mirror.V; o != nil {
			m.Secret, m.LastAt = o.Secret, o.LastAt
		}
		if err := s.SetMirror(p.Ctx, r, m, p.F("user"), p.R.FormValue("password")); err != nil {
			return err
		}
		return p.Back("Saved. The first run starts now.")
	case "environments":
		e := &core.Environment{RepoID: r.ID, Name: p.F("name")}
		if id != 0 {
			x, err := db.ByID[core.Environment](p.Ctx, s.DB, id)
			if err != nil || x.RepoID != r.ID {
				return core.ErrNotFound
			}
			e = x
		}
		if p.F("do") == "delete" {
			if err := s.DeleteEnvironment(p.Ctx, r, e); err != nil {
				return err
			}
			return p.Back()
		}
		e.WaitMinutes, e.NoSelfReview = p.FN("wait"), p.On("no_self")
		e.Reviewers.V = nil
		for _, n := range names(p.F("reviewers")) {
			if t, ok := strings.CutPrefix(n, r.Owner.Login+"/"); ok {
				x, err := s.Team(p.Ctx, r.Owner, t)
				if err != nil {
					return core.Bad(422, "There is no team %s.", n)
				}
				e.Reviewers.V = append(e.Reviewers.V, core.EnvReviewer{Type: "Team", ID: x.ID})
				continue
			}
			u, err := s.UserByLogin(p.Ctx, n)
			if err != nil {
				return core.Bad(422, "There is no user %s.", n)
			}
			e.Reviewers.V = append(e.Reviewers.V, core.EnvReviewer{Type: "User", ID: u.ID})
		}
		switch p.F("refs") {
		case "protected":
			e.Policy.V = &core.DeployPolicy{Protected: true}
		case "some":
			q := &core.DeployPolicy{}
			for i, x := range strings.Fields(p.R.FormValue("patterns")) {
				t := "branch"
				if y, ok := strings.CutPrefix(x, "tag:"); ok {
					t, x = "tag", y
				}
				q.Rules = append(q.Rules, core.DeployRef{ID: int64(i + 1), Name: x, Type: t})
			}
			e.Policy.V = q
		default:
			e.Policy.V = nil
		}
		if err := s.SaveEnvironment(p.Ctx, r, e); err != nil {
			return err
		}
		return p.Back("Saved.")
	case "keys":
		if p.F("do") == "remove" {
			k, err := db.ByID[core.SSHKey](p.Ctx, s.DB, id)
			if err != nil || k.RepoID != r.ID {
				return core.ErrNotFound
			}
			if err := s.DeleteSSHKey(p.Ctx, k); err != nil {
				return err
			}
			return p.Back()
		}
		if err := s.AddSSHKey(p.Ctx, &core.SSHKey{RepoID: r.ID, Use: "deploy", Title: p.F("title"), PublicKey: p.F("key"), ReadOnly: !p.On("write")}); err != nil {
			return sshKeyError(p, err)
		}
	case "autolinks":
		if p.F("do") == "remove" {
			if _, err := s.DB.Exec(p.Ctx, "DELETE FROM autolinks WHERE id=? AND repo_id=?", id, r.ID); err != nil {
				return err
			}
			return p.Back()
		}
		if err := s.AddAutolink(p.Ctx, r, &core.Autolink{RepoID: r.ID, Prefix: p.F("prefix"), Template: p.F("template"), Alphanumeric: p.On("letters")}); err != nil {
			return err
		}
	case "security":
		// One at a time from the overview, or all of them from the settings.
		// What the server doesn't have stays as it was set.
		one := p.F("on")
		said := ""
		for _, g := range p.guards() {
			if g.Key == "" || g.Off || one != "" && one != g.Key {
				continue
			}
			x := one != "" || p.On(g.Key)
			switch g.Key {
			case "secret_scanning":
				v.SecretScanning = &x
			case "push_protection":
				if v.PushProtection = &x; one != "" {
					v.SecretScanning = &x // it needs that
				}
			case "dependency_alerts":
				v.DepAlerts = &x
			case "private_reports":
				v.PrivateReports = x
			}
			said = g.Name
		}
		if one != "" {
			if said == "" {
				return core.ErrNotFound
			}
			if err := s.SaveRepo(p.Ctx, r, "settings"); err != nil {
				return err
			}
			return p.Go(p.Path("/security"), said+" is on.")
		}
		return saved("settings")
	case "limits":
		v.Interaction, v.InteractionUntil = p.F("limit"), 0
		if v.Interaction != "" {
			if !slices.Contains([]string{"existing_users", "contributors_only", "collaborators_only"}, v.Interaction) {
				return core.ErrNotFound
			}
			v.InteractionUntil = db.Now() + max(1, p.FN("days"))*86400
		}
		return saved("settings")
	case "properties":
		defs, err := s.Properties(p.Ctx, r.OwnerID)
		if err != nil {
			return err
		}
		vals, owns := map[string]any{}, s.NeedOrg(p.Ctx, s.Owner(p.Ctx, r), "admin", true) == nil
		for _, x := range defs {
			if !owns && x.EditedBy != "org_and_repo_actors" {
				continue // shown, but not theirs to set
			}
			l := p.Fs("p." + x.Name)
			if x.ValueType == "multi_select" && len(l) > 0 {
				vals[x.Name] = l
			} else if len(l) > 0 && l[0] != "" {
				vals[x.Name] = l[0]
			} else {
				vals[x.Name] = nil
			}
		}
		if err := s.SetProperties(p.Ctx, r, vals); err != nil {
			return err
		}
		return p.Back("Saved.")
	default:
		return core.ErrNotFound
	}
	return p.Back()
}

// names splits a list of names that somebody typed.
func names(s string) []string {
	var out []string
	for _, x := range strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == ' ' || c == '\n' }) {
		if x = strings.TrimPrefix(x, "@"); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Rulesets, for repositories and organisations.

type ruleInfo struct {
	Key, Name, Help string
	For             string // branch, tag, push, or empty for branches and tags
}

var ruleInfos = []ruleInfo{
	{"pull_request", "Require a pull request before merging", "Nobody can push to the branch directly.", "branch"},
	{"required_status_checks", "Require status checks to pass", "Before changes are merged or pushed.", ""},
	{"merge_queue", "Require merge queue", "Pull requests are tested together, in order, before they are merged.", "branch"},
	{"non_fast_forward", "Block force pushes", "Existing history can't be rewritten.", ""},
	{"deletion", "Restrict deletions", "", ""},
	{"creation", "Restrict creations", "Except by those on the bypass list.", ""},
	{"update", "Restrict updates", "Except by those on the bypass list.", ""},
	{"required_linear_history", "Require linear history", "No merge commits.", "branch"},
	{"required_signatures", "Require signed commits", "Every commit has a signature that checks out.", ""},
	{"required_deployments", "Require deployments to succeed", "To the environments you name.", "branch"},
	{"branch_name_pattern", "Restrict names", "", "branch"},
	{"tag_name_pattern", "Restrict names", "", "tag"},
	{"commit_message_pattern", "Restrict commit messages", "", ""},
	{"commit_author_email_pattern", "Restrict author email addresses", "", ""},
	{"committer_email_pattern", "Restrict committer email addresses", "", ""},
	{"file_path_restriction", "Restrict file paths", "", "push"},
	{"file_extension_restriction", "Restrict file extensions", "", "push"},
	{"max_file_path_length", "Restrict file path length", "", "push"},
	{"max_file_size", "Restrict file size", "", "push"},
}

func (w *Web) ruleBase(p *Page) (string, string) {
	if p.Repo != nil {
		return "repo", p.Path("/settings/rules")
	}
	return "org", "/orgs/" + p.Org.Login + "/settings/rules"
}

func (w *Web) theRuleset(p *Page) (*core.Ruleset, error) {
	if p.V("id") == "new" {
		t := p.Q("target")
		if t != "tag" && t != "push" {
			t = "branch"
		}
		x := &core.Ruleset{Target: t, Enforcement: "active"}
		if p.Repo != nil {
			x.RepoID, x.OwnerID = p.Repo.ID, p.Repo.OwnerID
			if t == "branch" {
				x.Conditions.V.RefName = &core.CondNames{Include: []string{"~DEFAULT_BRANCH"}}
			}
		} else {
			x.OwnerID = p.Org.ID
			x.Conditions.V.RepoName = &core.CondNames{Include: []string{"~ALL"}}
			x.Conditions.V.RefName = &core.CondNames{Include: []string{"~DEFAULT_BRANCH"}}
		}
		if t == "branch" {
			x.Rules.V = []core.Rule{{Type: "deletion"}, {Type: "non_fast_forward"}}
		}
		return x, nil
	}
	x, err := db.ByID[core.Ruleset](p.Ctx, w.S.DB, p.N("id"))
	if err != nil {
		return nil, core.ErrNotFound
	}
	if p.Repo != nil && x.RepoID != p.Repo.ID || p.Repo == nil && (x.RepoID != 0 || x.OwnerID != p.Org.ID) {
		return nil, core.ErrNotFound
	}
	return x, nil
}

func plainRefs(l []string) string {
	var out []string
	for _, s := range l {
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(s, "refs/heads/"), "refs/tags/"))
	}
	return strings.Join(out, "\n")
}

func (w *Web) ruleForm(p *Page) error {
	x, err := w.theRuleset(p)
	if err != nil {
		return err
	}
	where, base := w.ruleBase(p)
	var infos []ruleInfo
	for _, i := range ruleInfos {
		if x.Target == "push" && i.For == "push" || x.Target != "push" && (i.For == "" || i.For == x.Target) {
			infos = append(infos, i)
		}
	}
	has := map[string]core.Rule{}
	for _, r := range x.Rules.V {
		has[r.Type] = r
	}
	d := M{"X": x, "Base": base, "Infos": infos, "Has": has}
	if c := x.Conditions.V.RefName; c != nil {
		d["Default"], d["All"] = slices.Contains(c.Include, "~DEFAULT_BRANCH"), slices.Contains(c.Include, "~ALL")
		d["Include"] = plainRefs(slices.DeleteFunc(slices.Clone(c.Include), func(s string) bool { return strings.HasPrefix(s, "~") }))
		d["Exclude"] = plainRefs(c.Exclude)
	}
	if c := x.Conditions.V.RepoName; c != nil {
		d["Repos"], d["NotRepos"] = strings.Join(slices.DeleteFunc(slices.Clone(c.Include), func(s string) bool { return s == "~ALL" }), "\n"), strings.Join(c.Exclude, "\n")
	}
	if r, ok := has["required_status_checks"]; ok {
		d["Checks"] = strings.Join(core.RequiredChecks(r), "\n")
	}
	d["Bypass"] = w.bypassNames(p, x)
	return p.Settings(where, "settings/rule", or(x.Name, "New ruleset"), d)
}

func or(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// bypassNames writes the list of those who may go around a ruleset as text.
func (w *Web) bypassNames(p *Page, x *core.Ruleset) string {
	var out []string
	for _, b := range x.Bypass.V {
		s := ""
		switch b.ActorType {
		case "RepositoryRole":
			s = "role:" + map[int64]string{2: "maintain", 4: "write", 5: "admin"}[b.ActorID]
		case "OrganizationAdmin":
			s = "owners"
		case "DeployKey":
			s = "deploy-keys"
		case "User":
			s = p.U(b.ActorID).Login
		case "Team":
			if t, err := db.ByID[core.Team](p.Ctx, w.S.DB, b.ActorID); err == nil {
				s = "team:" + t.Slug
			}
		case "Integration":
			if a, err := db.ByID[core.App](p.Ctx, w.S.DB, b.ActorID); err == nil {
				s = "app:" + a.Slug
			}
		}
		if s == "" {
			continue
		}
		if b.Mode == "pull_request" {
			s += " (pull requests only)"
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func (w *Web) parseBypass(p *Page, text string) ([]core.Bypass, error) {
	out := []core.Bypass{}
	org := p.Org
	for _, l := range strings.Split(text, "\n") {
		l, only := strings.CutSuffix(strings.TrimSpace(l), "(pull requests only)")
		l = strings.TrimPrefix(strings.TrimSpace(l), "@")
		if l == "" {
			continue
		}
		b := core.Bypass{Mode: "always"}
		if only {
			b.Mode = "pull_request"
		}
		switch kind, name, _ := strings.Cut(l, ":"); {
		case l == "owners":
			b.ActorType, b.ActorID = "OrganizationAdmin", 1
		case l == "deploy-keys":
			b.ActorType = "DeployKey"
		case kind == "role":
			b.ActorType, b.ActorID = "RepositoryRole", map[string]int64{"maintain": 2, "write": 4, "admin": 5}[name]
			if b.ActorID == 0 {
				return nil, core.Bad(422, "A role is maintain, write or admin.")
			}
		case kind == "team" && name != "":
			t, err := w.S.Team(p.Ctx, org, name)
			if err != nil {
				return nil, core.Bad(422, "There is no team %s.", name)
			}
			b.ActorType, b.ActorID = "Team", t.ID
		case kind == "app" && name != "":
			a, err := w.S.AppBySlug(p.Ctx, name)
			if err != nil {
				return nil, core.Bad(422, "There is no app %s.", name)
			}
			b.ActorType, b.ActorID = "Integration", a.ID
		default:
			u, err := w.S.UserByLogin(p.Ctx, l)
			if err != nil {
				return nil, core.Bad(422, "There is no user %s.", l)
			}
			b.ActorType, b.ActorID = "User", u.ID
		}
		out = append(out, b)
	}
	return out, nil
}

func (w *Web) ruleSave(p *Page) error {
	x, err := w.theRuleset(p)
	if err != nil {
		return err
	}
	_, base := w.ruleBase(p)
	s := w.S
	if p.Repo != nil {
		if err := s.Need(p.Ctx, p.Repo, core.Admin, "administration"); err != nil {
			return err
		}
	}
	if p.F("do") == "delete" {
		if _, err := s.DB.Exec(p.Ctx, "DELETE FROM rulesets WHERE id=?", x.ID); err != nil {
			return err
		}
		s.Audit(p.Ctx, x.OwnerID, x.RepoID, "repository_ruleset.destroyed", map[string]any{"name": x.Name})
		return p.Go(base, "Deleted.")
	}
	x.Name, x.Enforcement = p.F("name"), p.F("enforcement")
	if p.V("id") == "new" {
		x.Target = p.F("target")
	}
	if x.Bypass.V, err = w.parseBypass(p, p.R.FormValue("bypass")); err != nil {
		return err
	}
	if x.Target == "push" {
		x.Conditions.V.RefName = nil
	} else {
		pre := map[string]string{"branch": "refs/heads/", "tag": "refs/tags/"}[x.Target]
		refs := func(k string) []string {
			out := []string{}
			for _, s := range strings.Fields(p.R.FormValue(k)) {
				out = append(out, pre+strings.TrimPrefix(s, pre))
			}
			return out
		}
		c := &core.CondNames{Include: refs("include"), Exclude: refs("exclude")}
		if p.On("default") && x.Target == "branch" {
			c.Include = append([]string{"~DEFAULT_BRANCH"}, c.Include...)
		}
		if p.On("all") {
			c.Include = append([]string{"~ALL"}, c.Include...)
		}
		if len(c.Include) == 0 {
			return core.Bad(422, "Say which branches or tags the rules are for.")
		}
		x.Conditions.V.RefName = c
	}
	if p.Repo == nil {
		c := &core.CondNames{Include: strings.Fields(p.R.FormValue("repos")), Exclude: strings.Fields(p.R.FormValue("not_repos"))}
		if len(c.Include) == 0 {
			c.Include = []string{"~ALL"}
		}
		x.Conditions.V.RepoName = c
	}
	old := map[string]core.Rule{}
	for _, r := range x.Rules.V {
		old[r.Type] = r
	}
	var rules []core.Rule
	for _, i := range ruleInfos {
		if !p.On("rule." + i.Key) {
			continue
		}
		r := core.Rule{Type: i.Key, Params: map[string]any{}}
		for k, v := range old[i.Key].Params {
			r.Params[k] = v // keep what the form doesn't show
		}
		n := func(k string) int64 { return p.FN(i.Key + "." + k) }
		b := func(k string) bool { return p.On(i.Key + "." + k) }
		t := func(k string) string { return p.F(i.Key + "." + k) }
		words := func(k string) []any {
			out := []any{}
			for _, x := range strings.Split(p.Text(i.Key+"."+k), "\n") {
				if x = strings.TrimSpace(x); x != "" {
					out = append(out, x)
				}
			}
			return out
		}
		switch i.Key {
		case "pull_request":
			r.Params["required_approving_review_count"] = n("count")
			for _, k := range []string{"dismiss_stale_reviews_on_push", "require_code_owner_review", "require_last_push_approval", "required_review_thread_resolution"} {
				r.Params[k] = b(k)
			}
			ways := []any{}
			for _, m := range p.Fs("pull_request.methods") {
				ways = append(ways, m)
			}
			if len(ways) == 0 {
				ways = []any{"merge", "squash", "rebase"}
			}
			r.Params["allowed_merge_methods"] = ways
		case "required_status_checks":
			l := []any{}
			for _, x := range words("checks") {
				l = append(l, map[string]any{"context": x})
			}
			if len(l) == 0 {
				return core.Bad(422, "Name the required checks, one on each line.")
			}
			r.Params["required_status_checks"], r.Params["strict_required_status_checks_policy"], r.Params["do_not_enforce_on_create"] = l, b("strict"), true
		case "merge_queue":
			r.Params["merge_method"], r.Params["grouping_strategy"] = or(t("method"), "MERGE"), "ALLGREEN"
			r.Params["max_entries_to_build"], r.Params["min_entries_to_merge"], r.Params["max_entries_to_merge"] = max(1, n("build")), int64(1), max(1, n("merge"))
			r.Params["min_entries_to_merge_wait_minutes"], r.Params["check_response_timeout_minutes"] = int64(5), max(1, n("timeout"))
		case "required_deployments":
			r.Params["required_deployment_environments"] = words("environments")
		case "file_path_restriction":
			r.Params["restricted_file_paths"] = words("list")
		case "file_extension_restriction":
			r.Params["restricted_file_extensions"] = words("list")
		case "max_file_path_length", "max_file_size":
			r.Params[i.Key] = n("n")
		default:
			if strings.HasSuffix(i.Key, "_pattern") {
				r.Params["operator"], r.Params["pattern"], r.Params["negate"] = t("operator"), t("pattern"), b("negate")
			}
		}
		if len(r.Params) == 0 {
			r.Params = nil
		}
		// The same shape as after a trip through the API.
		raw, _ := json.Marshal(r)
		r = core.Rule{}
		json.Unmarshal(raw, &r)
		rules = append(rules, r)
	}
	for _, r := range x.Rules.V {
		if !slices.ContainsFunc(ruleInfos, func(i ruleInfo) bool { return i.Key == r.Type }) {
			rules = append(rules, r)
		}
	}
	x.Rules.V = rules
	if err := s.SaveRuleset(p.Ctx, x); err != nil {
		return err
	}
	return p.Go(base, "Saved.")
}

// Webhooks, for repositories, organisations and the whole instance.

func (w *Web) hookBase(p *Page) (where, base string, h core.Hook) {
	switch {
	case p.Repo != nil:
		return "repo", p.Path("/settings/hooks"), core.Hook{RepoID: p.Repo.ID}
	case p.Org != nil:
		return "org", "/orgs/" + p.Org.Login + "/settings/hooks", core.Hook{OrgID: p.Org.ID}
	}
	return "admin", "/admin/hooks", core.Hook{}
}

func (w *Web) hookList(p *Page, where, q string, args ...any) error {
	l, err := db.Many[core.Hook](p.Ctx, w.S.DB, q, args...)
	if err != nil {
		return err
	}
	_, base, _ := w.hookBase(p)
	return p.Settings(where, "settings/hooks", "Webhooks", M{"L": l, "Base": base})
}

func (w *Web) theHook(p *Page) (*core.Hook, error) {
	_, _, h := w.hookBase(p)
	if p.V("id") == "new" {
		h.Active, h.ContentType, h.Events.V = true, "json", []string{"push"}
		return &h, nil
	}
	x, err := db.ByID[core.Hook](p.Ctx, w.S.DB, p.N("id"))
	if err != nil || x.RepoID != h.RepoID || x.OrgID != h.OrgID || x.AppID != 0 {
		return nil, core.ErrNotFound
	}
	return x, nil
}

func (w *Web) hookForm(p *Page) error {
	h, err := w.theHook(p)
	if err != nil {
		return err
	}
	where, base, _ := w.hookBase(p)
	d := M{"H": h, "Base": base, "Events": core.HookEvents}
	if h.ID != 0 {
		d["Sent"], _ = db.Many[core.Delivery](p.Ctx, w.S.DB, "WHERE t.hook_id=? ORDER BY t.id DESC LIMIT 30", h.ID)
	}
	return p.Settings(where, "settings/hook", "Webhook", d)
}

func (w *Web) hookSent(p *Page) error {
	h, err := w.theHook(p)
	if err != nil {
		return err
	}
	x, err := db.ByID[core.Delivery](p.Ctx, w.S.DB, p.N("sent"))
	if err != nil || x.HookID != h.ID {
		return core.ErrNotFound
	}
	where, base, _ := w.hookBase(p)
	body := x.Payload
	var v any
	if json.Unmarshal([]byte(body), &v) == nil {
		b, _ := json.MarshalIndent(v, "", "  ")
		body = string(b)
	}
	return p.Settings(where, "settings/hook-sent", "Delivery", M{"H": h, "D": x, "Base": base, "Body": body, "Asked": pairs(x.RequestHeaders.V), "Got": pairs(x.ResponseHeaders.V)})
}

func pairs(m map[string]any) [][2]string {
	var out [][2]string
	for k, v := range m {
		out = append(out, [2]string{k, fmt.Sprint(v)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

func (w *Web) hookSave(p *Page) error {
	h, err := w.theHook(p)
	if err != nil {
		return err
	}
	_, base, _ := w.hookBase(p)
	switch p.F("do") {
	case "delete":
		if err := w.S.DeleteHook(p.Ctx, h); err != nil {
			return err
		}
		return p.Go(base, "Deleted.")
	case "ping":
		if err := w.S.NeedHooks(p.Ctx, h, true); err != nil {
			return err
		}
		if w.API.Ping != nil {
			if err := w.API.Ping(p.Ctx, h); err != nil {
				return err
			}
		}
		return p.Back("Sent.")
	case "again":
		if err := w.S.NeedHooks(p.Ctx, h, true); err != nil {
			return err
		}
		x, err := db.ByID[core.Delivery](p.Ctx, w.S.DB, p.FN("sent"))
		if err != nil || x.HookID != h.ID {
			return core.ErrNotFound
		}
		if w.API.Redeliver != nil {
			if err := w.API.Redeliver(p.Ctx, x); err != nil {
				return err
			}
		}
		return p.Go(base+"/"+strconv.FormatInt(h.ID, 10), "Redelivered.")
	}
	fresh := h.ID == 0
	h.URL, h.ContentType, h.Active, h.Insecure = p.F("url"), p.F("type"), p.On("active"), p.On("insecure")
	if s := p.F("secret"); s != "" {
		h.Secret = w.S.Seal(s)
	} else if p.On("no_secret") {
		h.Secret = ""
	}
	switch p.F("which") {
	case "all":
		h.Events.V = []string{"*"}
	case "some":
		h.Events.V = p.Fs("events")
	default:
		h.Events.V = []string{"push"}
	}
	if err := w.S.SaveHook(p.Ctx, h); err != nil {
		return err
	}
	if fresh && w.API.Ping != nil {
		w.API.Ping(p.Ctx, h)
	}
	return p.Go(base+"/"+strconv.FormatInt(h.ID, 10), "Saved.")
}

// auditPage lists what happened.
func (w *Web) auditPage(p *Page, where, cond string, args ...any) error {
	if q := p.Q("q"); q != "" {
		if u, err := w.S.UserByLogin(p.Ctx, q); err == nil {
			cond, args = cond+" AND t.actor_id=?", append(args, u.ID)
		} else {
			cond, args = cond+" AND (t.action LIKE ? OR LOWER(t.actor)=?)", append(args, "%"+strings.ToLower(strings.NewReplacer("%", "", "_", "").Replace(q))+"%", strings.ToLower(q))
		}
	}
	n, err := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM audit t WHERE "+cond, args...)
	if err != nil {
		return err
	}
	l, err := db.Many[core.Audit](p.Ctx, w.S.DB, fmt.Sprintf("WHERE %s ORDER BY t.id DESC LIMIT 50 OFFSET %d", cond, (p.Num()-1)*50), args...)
	if err != nil {
		return err
	}
	var out []M
	for _, x := range l {
		m := M{"X": x, "By": p.U(x.ActorID), "Data": pairs(x.Data.V)}
		if where != "repo" && x.RepoID != 0 {
			if r, err := w.S.RepoByID(p.Ctx, x.RepoID); err == nil {
				m["Repo"] = r
			}
		}
		out = append(out, m)
	}
	return p.Settings(where, "settings/log", "Audit log", M{"L": out, "Pager": p.pager(50, int(n)), "Q": p.Q("q")})
}

// generate starts a repository from this template.
func (w *Web) generate(p *Page) error {
	return p.Go("/new?template=" + p.Repo.Full())
}

// EnvNames lists who has to agree before something is deployed.
func (p *Page) EnvNames(e *core.Environment) string {
	var out []string
	for _, x := range e.Reviewers.V {
		if x.Type == "Team" {
			if t, err := db.ByID[core.Team](p.Ctx, p.S.DB, x.ID); err == nil {
				out = append(out, p.Repo.Owner.Login+"/"+t.Slug)
			}
			continue
		}
		out = append(out, p.U(x.ID).Login)
	}
	return strings.Join(out, ", ")
}

// lookupHelp says where the names of packages go.
func (p *Page) lookupHelp() string {
	u, err := url.Parse(p.S.Cfg.Dependencies.Database)
	if err != nil || u.Host == "" {
		return "Lock files and manifests are compared with known vulnerabilities. This server has no database for that at the moment."
	}
	return "Lock files and manifests are compared with known vulnerabilities. The names and versions of the packages go to " + u.Host + " for that, and nothing else does."
}
