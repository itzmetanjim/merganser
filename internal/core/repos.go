package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

var reRepoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// CheckRepoName says whether an owner can have a repository of this name.
func (a *Service) CheckRepoName(ctx context.Context, ownerID int64, name string) error {
	l := lower(name)
	if !reRepoName.MatchString(name) || name == "." || name == ".." || strings.HasSuffix(l, ".git") || strings.HasSuffix(l, ".wiki") {
		return Invalid("Repository", "name", "custom", "A repository name has letters, digits, hyphens, underscores and dots, and at most 100 of them.")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM repos WHERE owner_id=? AND lower_name=?", ownerID, l) {
		return Invalid("Repository", "name", "custom", "name already exists on this account")
	}
	return nil
}

// NewRepo is a request for a repository.
type NewRepo struct {
	Name, Desc, Homepage string
	Visibility           string
	Format               string // object format, empty for the instance default
	Branch               string
	Init                 bool // start with a README
	Gitignore, License   string
	Template             bool
	Settings             RepoSettings
	Mirror               *Mirror
	Topics               []string
}

// mayCreate checks that the viewer can put a repository into an account.
func (a *Service) mayCreate(ctx context.Context, owner *User, visibility string) error {
	scope := "public_repo"
	if visibility != "public" {
		scope = "repo"
	}
	v := From(ctx)
	if v.Token != nil && !v.limited() && !v.HasScope(scope) {
		return Forbid("This token doesn't have the %s scope.", scope)
	}
	if v.Token != nil && v.limited() && permLevel(v.Token.Permissions.V["administration"]) < 2 {
		return Forbid("Resource not accessible by token. It needs administration: write.")
	}
	if v.Install != nil && v.Install.OwnerID == owner.ID && v.Install.AllRepos {
		return nil
	}
	if v.User == nil {
		return ErrLogin
	}
	if v.User.Remote() {
		return Forbid("Accounts of other instances can't own repositories here.")
	}
	if err := a.NeedAddress(ctx); err != nil {
		return err
	}
	if owner.ID == v.User.ID || v.User.Admin {
		if n := a.Cfg.Limits.ReposPerUser; n > 0 && !v.User.Admin && !owner.IsOrg() {
			if have, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM repos WHERE owner_id=?", owner.ID); have >= int64(n) {
				return Forbid("You have reached the limit of %d repositories.", n)
			}
		}
		return nil
	}
	if !owner.IsOrg() {
		return ErrForbidden
	}
	m, err := a.Membership(ctx, owner.ID, v.User.ID)
	if err != nil || m.State != "active" {
		return ErrNotFound
	}
	p := owner.Prefs.V
	if m.Role != "admin" && (p.MembersCreate != nil && !*p.MembersCreate || visibility == "public" && p.MembersPublic != nil && !*p.MembersPublic) {
		return Forbid("Members of %s can't create %s repositories.", owner.Login, visibility)
	}
	return nil
}

// CreateRepo makes a repository.
func (a *Service) CreateRepo(ctx context.Context, owner *User, n NewRepo) (*Repo, error) {
	if n.Visibility == "" {
		n.Visibility = "public"
		if a.Cfg.Accounts.DefaultPrivate {
			n.Visibility = "private"
		}
	}
	if !slices.Contains([]string{"public", "internal", "private"}, n.Visibility) {
		return nil, Invalid("Repository", "visibility", "invalid", "visibility must be public, internal or private")
	}
	if err := a.mayCreate(ctx, owner, n.Visibility); err != nil {
		return nil, err
	}
	if err := a.CheckRepoName(ctx, owner.ID, n.Name); err != nil {
		return nil, err
	}
	f, err := oid.ParseFormat(n.Format, oid.Format(a.Cfg.Instance.ObjectFormat))
	if err != nil {
		return nil, Invalid("Repository", "hash_algorithm", "invalid", "hash_algorithm must be sha1 or sha256")
	}
	if n.Branch == "" {
		n.Branch = a.Cfg.Instance.Branch
	}
	if !git.ValidBranch(n.Branch) {
		return nil, Invalid("Repository", "default_branch", "invalid", "%q can't be a branch name.", n.Branch)
	}
	r := &Repo{OwnerID: owner.ID, Name: n.Name, Lower: lower(n.Name), Desc: n.Desc, Homepage: n.Homepage, Visibility: n.Visibility, Format: f, Branch: n.Branch, Dir: newDir(), Template: n.Template, Owner: owner,
		CreatedAt: db.Now(), UpdatedAt: db.Now(), PushedAt: db.Now(), NextNumber: 1}
	r.Settings.V = n.Settings
	r.Settings.V.WikiWriters = true
	r.Mirror.V = n.Mirror
	if r.Topics.V, err = CleanTopics(n.Topics); err != nil {
		return nil, err
	}
	if err := aboutFits(r); err != nil {
		return nil, err
	}
	g, err := git.Init(ctx, a.GitPath(r.Dir), f, n.Branch)
	if err != nil {
		return nil, err
	}
	if err := a.insertRepo(ctx, r); err != nil {
		os.RemoveAll(g.Path)
		return nil, err
	}
	if n.Init || n.Gitignore != "" || n.License != "" {
		var ch []git.Change
		if n.Init {
			s := "# " + r.Name + "\n"
			if r.Desc != "" {
				s += "\n" + r.Desc + "\n"
			}
			ch = append(ch, git.Change{Path: "README.md", Data: []byte(s)})
		}
		if t := GitignoreTemplate(n.Gitignore); t != "" {
			ch = append(ch, git.Change{Path: ".gitignore", Data: []byte(t)})
		}
		if l := LicenseByKey(n.License); l != nil {
			ch = append(ch, git.Change{Path: "LICENSE", Data: []byte(l.Fill(owner.Display()))})
		}
		if len(ch) > 0 {
			if _, err := a.CommitFiles(ctx, r, FileCommit{Branch: r.Branch, Message: "Initial commit", Changes: ch}); err != nil {
				return nil, err
			}
			return a.RepoByID(ctx, r.ID)
		}
	}
	return r, nil
}

func aboutFits(r *Repo) error {
	return fits("Repository", fit{"description", r.Desc, 1000}, fit{"homepage", r.Homepage, 1000})
}

func (a *Service) insertRepo(ctx context.Context, r *Repo) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.mustHave(ctx, r)
		if err := db.Insert(ctx, a.DB, r); err != nil {
			return err
		}
		a.DB.Exec(ctx, "DELETE FROM redirects WHERE kind='repo' AND name=?", fmt.Sprintf("%d/%s", r.OwnerID, r.Lower))
		for _, l := range defaultLabels {
			db.Insert(ctx, a.DB, &Label{RepoID: r.ID, Name: l[0], Lower: l[0], Color: l[1], Desc: l[2], Standard: true})
		}
		v := From(ctx)
		if v.User != nil {
			a.DB.Exec(ctx, "INSERT INTO watches (user_id,repo_id,mode,created_at) VALUES (?,?,'all',?) ON CONFLICT DO NOTHING", v.User.ID, r.ID, db.Now())
			a.DB.Exec(ctx, "UPDATE repos SET watchers=1 WHERE id=?", r.ID)
			r.Watchers = 1
			if r.Owner.IsOrg() {
				a.DB.Exec(ctx, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,'admin') ON CONFLICT DO NOTHING", r.ID, v.User.ID)
			}
		}
		var org int64
		if r.Owner.IsOrg() {
			org = r.OwnerID
		}
		a.Audit(ctx, org, r.ID, "repo.create", map[string]any{"name": r.Full(), "visibility": r.Visibility})
		a.Emit(ctx, &Event{Name: "repository", Action: "created", Repo: r, Sender: v.User})
		return nil
	})
}

var defaultLabels = [][3]string{
	{"bug", "d73a4a", "Something isn't working"},
	{"documentation", "0075ca", "Improvements or additions to documentation"},
	{"duplicate", "cfd3d7", "This issue or pull request already exists"},
	{"enhancement", "a2eeef", "New feature or request"},
	{"good first issue", "7057ff", "Good for newcomers"},
	{"help wanted", "008672", "Extra attention is needed"},
	{"invalid", "e4e669", "This doesn't seem right"},
	{"question", "d876e3", "Further information is requested"},
	{"wontfix", "ffffff", "This will not be worked on"},
}

// Owner gives the account a repository belongs to.
func (a *Service) Owner(ctx context.Context, r *Repo) *User {
	if r.Owner == nil {
		r.Owner = a.UserByID(ctx, r.OwnerID)
	}
	return r.Owner
}

func (a *Service) attachOwners(ctx context.Context, l []*Repo) {
	for _, r := range l {
		a.Owner(ctx, r)
	}
}

// RepoByID loads a repository without checking access.
func (a *Service) RepoByID(ctx context.Context, id int64) (*Repo, error) {
	r, err := db.ByID[Repo](ctx, a.DB, id)
	if err != nil {
		return nil, notFound(err)
	}
	a.Owner(ctx, r)
	return r, nil
}

// FindRepo looks a repository up by name, following renames, without checking
// access.
func (a *Service) FindRepo(ctx context.Context, owner, name string) (*Repo, error) {
	name = strings.TrimSuffix(name, ".git")
	u, err := a.UserByLogin(ctx, owner)
	if err != nil {
		return nil, err
	}
	r, err := db.One[Repo](ctx, a.DB, "WHERE t.owner_id=? AND t.lower_name=?", u.ID, lower(name))
	if err == db.ErrNotFound {
		ids, _ := db.Vals[int64](ctx, a.DB, "SELECT target_id FROM redirects WHERE kind='repo' AND name=?", fmt.Sprintf("%d/%s", u.ID, lower(name)))
		if len(ids) == 0 {
			return nil, ErrNotFound
		}
		return a.RepoByID(ctx, ids[0])
	}
	if err != nil {
		return nil, err
	}
	r.Owner = u
	return r, nil
}

// Repo finds a repository and checks access.
func (a *Service) Repo(ctx context.Context, owner, name string, need Level, perm string) (*Repo, error) {
	r, err := a.FindRepo(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	return r, a.Need(ctx, r, need, perm)
}

// RepoFilter picks repositories for a list.
type RepoFilter struct {
	Owner      int64
	Member     int64 // repositories the person was given access to
	Affil      string
	Starred    int64
	Watched    int64
	ForksOf    int64
	Visibility string
	Kind       string // sources, forks, archived, mirrors, templates
	Language   string
	Topic      string
	Text       string
	Sort       string // created, updated, pushed, full_name, stars, forks, name
	Asc        bool
	Page, Per  int
	Where      string
	Args       []any
}

// Repos lists repositories that the viewer may see, with the total.
func (a *Service) Repos(ctx context.Context, f RepoFilter) ([]*Repo, int, error) {
	vis, args := a.VisibleRepos(ctx)
	q := "WHERE " + vis
	add := func(s string, x ...any) { q += " AND " + s; args = append(args, x...) }
	if f.Owner != 0 {
		add("t.owner_id=?", f.Owner)
	}
	if f.Member != 0 {
		var or []string
		var oa []any
		af := f.Affil
		if af == "" {
			af = "owner,collaborator,organization_member"
		}
		if strings.Contains(af, "owner") {
			or, oa = append(or, "t.owner_id=?"), append(oa, f.Member)
		}
		if strings.Contains(af, "collaborator") {
			or, oa = append(or, "t.id IN (SELECT repo_id FROM collaborators WHERE user_id=?)"), append(oa, f.Member)
		}
		if strings.Contains(af, "organization_member") {
			or, oa = append(or, "t.owner_id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active')"), append(oa, f.Member)
		}
		if len(or) > 0 {
			add("("+strings.Join(or, " OR ")+")", oa...)
		}
	}
	if f.Starred != 0 {
		add("t.id IN (SELECT repo_id FROM stars WHERE user_id=?)", f.Starred)
	}
	if f.Watched != 0 {
		add("t.id IN (SELECT repo_id FROM watches WHERE user_id=? AND mode<>'ignore')", f.Watched)
	}
	if f.ForksOf != 0 {
		add("t.fork_of=?", f.ForksOf)
	}
	switch f.Visibility {
	case "public", "private", "internal":
		add("t.visibility=?", f.Visibility)
	}
	switch f.Kind {
	case "sources", "source":
		add("t.fork_of=0")
	case "forks", "fork":
		add("t.fork_of<>0")
	case "archived":
		add("t.archived=1")
	case "templates", "template":
		add("t.template=1")
	case "mirrors", "mirror":
		add("t.mirror LIKE '{%'")
	}
	if f.Language != "" {
		add("LOWER(t.language)=?", lower(f.Language))
	}
	if f.Topic != "" {
		add("t.topics LIKE ?", `%"`+lower(f.Topic)+`"%`)
	}
	if f.Text != "" {
		p := "%" + likeEscape(lower(f.Text)) + "%"
		add("(t.lower_name LIKE ? OR LOWER(t.description) LIKE ?)", p, p)
	}
	if f.Where != "" {
		add(f.Where, f.Args...)
	}
	total, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM repos t "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	col := map[string]string{"created": "t.created_at", "updated": "t.updated_at", "pushed": "t.pushed_at", "full_name": "t.lower_name", "name": "t.lower_name", "stars": "t.stars", "forks": "t.forks"}[f.Sort]
	if col == "" {
		col = "t.pushed_at"
	}
	dir := " DESC"
	if f.Asc {
		dir = ""
	}
	if f.Sort == "full_name" {
		q = "JOIN users ow ON ow.id=t.owner_id " + q
		col = "ow.lower_login" + dir + ", t.lower_name"
	}
	if f.Per <= 0 {
		f.Per = 30
	}
	l, err := db.Many[Repo](ctx, a.DB, q+" ORDER BY "+col+dir+", t.id"+dir+" LIMIT ? OFFSET ?", append(args, f.Per, max(f.Page-1, 0)*f.Per)...)
	a.attachOwners(ctx, l)
	return l, int(total), err
}

func likeEscape(s string) string { return strings.NewReplacer("%", "", "_", "_").Replace(s) }

// CleanTopics checks topic names.
func CleanTopics(l []string) ([]string, error) {
	out := []string{}
	for _, t := range l {
		t = lower(strings.TrimSpace(t))
		if t == "" || slices.Contains(out, t) {
			continue
		}
		if len(t) > 50 || strings.Trim(t, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || t[0] == '-' {
			return nil, Invalid("Repository", "topics", "invalid", "The topic %q isn't valid. Topics have lower-case letters, digits and hyphens, and at most 50 of them.", t)
		}
		out = append(out, t)
	}
	if len(out) > 20 {
		return nil, Invalid("Repository", "topics", "invalid", "A repository can have at most 20 topics.")
	}
	return out, nil
}

// SaveRepo writes changes of a repository.
func (a *Service) SaveRepo(ctx context.Context, r *Repo, cols ...string) error {
	if slices.Contains(cols, "description") {
		if err := aboutFits(r); err != nil {
			return err
		}
	}
	r.UpdatedAt = db.Now()
	if a.tasks["dependencies"] != nil && r.Settings.V.DepAlerts != nil && slices.Contains(cols, "settings") {
		a.Later(ctx, "dependencies", fmt.Sprint(r.ID), r.ID, 0) // warnings may have been turned on
	}
	return db.Save(ctx, a.DB, r, append(cols, "updated_at")...)
}

// RenameRepo changes the name and keeps the old one working.
func (a *Service) RenameRepo(ctx context.Context, r *Repo, name string) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	old := r.Name
	if lower(name) != r.Lower {
		if err := a.CheckRepoName(ctx, r.OwnerID, name); err != nil {
			return err
		}
	} else if !reRepoName.MatchString(name) {
		return a.CheckRepoName(ctx, r.OwnerID, name)
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM redirects WHERE kind='repo' AND name=?", fmt.Sprintf("%d/%s", r.OwnerID, lower(name)))
		if lower(name) != r.Lower {
			a.redirectRepo(ctx, r)
		}
		r.Name, r.Lower = name, lower(name)
		a.Audit(ctx, 0, r.ID, "repo.rename", map[string]any{"from": old, "to": name})
		a.Emit(ctx, &Event{Name: "repository", Action: "renamed", Repo: r, Sender: From(ctx).User, Extra: map[string]any{"changes": map[string]any{"repository": map[string]any{"name": map[string]any{"from": old}}}}})
		return a.SaveRepo(ctx, r, "name", "lower_name")
	})
}

func (a *Service) redirectRepo(ctx context.Context, r *Repo) {
	a.DB.Exec(ctx, "INSERT INTO redirects (kind,name,target_id) VALUES ('repo',?,?) ON CONFLICT (kind,name) DO UPDATE SET target_id=excluded.target_id", fmt.Sprintf("%d/%s", r.OwnerID, r.Lower), r.ID)
}

// SetVisibility makes a repository public, internal or private.
func (a *Service) SetVisibility(ctx context.Context, r *Repo, v string) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if !slices.Contains([]string{"public", "internal", "private"}, v) {
		return Invalid("Repository", "visibility", "invalid", "visibility must be public, internal or private")
	}
	if v == r.Visibility {
		return nil
	}
	if r.ForkOf != 0 && v == "public" {
		if p, err := a.RepoByID(ctx, r.ForkOf); err == nil && p.Private() {
			return Bad(422, "This is a fork of a private repository, so it can't be public.")
		}
	}
	r.Visibility = v
	act := "privatized"
	if v == "public" {
		act = "publicized"
	}
	a.Audit(ctx, 0, r.ID, "repo.access", map[string]any{"visibility": v})
	a.Emit(ctx, &Event{Name: "repository", Action: act, Repo: r, Sender: From(ctx).User})
	if v == "public" {
		a.Emit(ctx, &Event{Name: "public", Repo: r, Sender: From(ctx).User})
	}
	return a.SaveRepo(ctx, r, "visibility")
}

// SetArchived makes a repository read-only, or usable again.
func (a *Service) SetArchived(ctx context.Context, r *Repo, on bool) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if r.Archived == on {
		return nil
	}
	r.Archived = on
	act := map[bool]string{true: "archived", false: "unarchived"}[on]
	a.Audit(ctx, 0, r.ID, "repo."+act, nil)
	a.Emit(ctx, &Event{Name: "repository", Action: act, Repo: r, Sender: From(ctx).User})
	return a.SaveRepo(ctx, r, "archived")
}

// SetDefaultBranch picks the branch that is shown first.
func (a *Service) SetDefaultBranch(ctx context.Context, r *Repo, b string) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if b == r.Branch {
		return nil
	}
	g := a.Git(r)
	if _, err := g.Branch(b); err != nil {
		return Invalid("Repository", "default_branch", "invalid", "The branch %s was not found. Please push that ref first or create it via the Git Data API.", b)
	}
	if err := g.SetHead(ctx, b); err != nil {
		return err
	}
	r.Branch = b
	a.Later(ctx, "repo-info", fmt.Sprint(r.ID), r.ID, 0)
	return a.SaveRepo(ctx, r, "branch")
}

// TransferRepo moves a repository to another account.
func (a *Service) TransferRepo(ctx context.Context, r *Repo, to *User, name string) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if name == "" {
		name = r.Name
	}
	if err := a.mayCreate(ctx, to, r.Visibility); err != nil {
		return Forbid("You can't create repositories in %s.", to.Login)
	}
	return a.moveRepo(ctx, r, to, name)
}

// offered is what an invitation to own a repository says instead of a level.
// The name to give it may follow after a slash.
const offered = "owner"

// Offer reports whether an invitation is one to own the repository.
func (i *RepoInvite) Offer() bool { return strings.HasPrefix(i.Permission, offered) }

// GiveRepo hands a repository over: at once where the viewer may create
// repositories, and otherwise when the person says yes to it. It reports
// whether that is still to come.
func (a *Service) GiveRepo(ctx context.Context, r *Repo, to *User, name string) (waits bool, err error) {
	if to.ID == r.OwnerID {
		return false, Invalid("Repository", "new_owner", "invalid", "%s belongs to %s already.", r.Full(), to.Login)
	}
	if to.Kind != KindUser || to.ID == From(ctx).ID() || From(ctx).User != nil && From(ctx).User.Admin {
		return false, a.TransferRepo(ctx, r, to, name)
	}
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return false, err
	}
	if to.Remote() {
		return false, errFar
	}
	if to.Status != "active" || a.Blocked(ctx, to.ID, From(ctx).ID()) {
		return false, Forbid("%s can't be given a repository.", to.Login)
	}
	if name == "" {
		name = r.Name
	}
	if err := a.CheckRepoName(ctx, to.ID, name); err != nil {
		return false, Invalid("Repository", "name", "already_exists", "%s has a repository called %s already.", to.Login, name)
	}
	in := &RepoInvite{RepoID: r.ID, UserID: to.ID, InviterID: From(ctx).ID(), Permission: offered + "/" + name, CreatedAt: db.Now()}
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		// One offer at a time, and no other invitation of the same person.
		if _, err := a.DB.Exec(ctx, "DELETE FROM repo_invites WHERE repo_id=? AND (user_id=? OR permission LIKE 'owner%')", r.ID, to.ID); err != nil {
			return err
		}
		a.Audit(ctx, 0, r.ID, "repo.offer", map[string]any{"to": to.Login})
		return db.Insert(ctx, a.DB, in)
	})
	if err != nil {
		return false, err
	}
	by := a.actor(ctx).Login
	a.SendLetter(ctx, a.address(ctx, to), by+" wants to transfer "+r.Full()+" to you", &Letter{Title: "Accept ownership of " + r.Full() + "?", Hello: to.Display(),
		Text:   []string{by + " wants to transfer the repository " + r.Full() + " to you. It becomes yours with everything in it once you accept."},
		Button: "Accept or decline", URL: a.Cfg.Instance.URL + "/" + r.Full() + "/invitations"})
	return true, nil
}

// moveRepo changes the owner. The caller has checked that both sides agree.
func (a *Service) moveRepo(ctx context.Context, r *Repo, to *User, name string) error {
	if err := a.CheckRepoName(ctx, to.ID, name); err != nil {
		return err
	}
	from := a.Owner(ctx, r)
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.redirectRepo(ctx, r)
		a.DB.Exec(ctx, "DELETE FROM repo_invites WHERE repo_id=? AND (user_id=? OR permission LIKE 'owner%')", r.ID, to.ID)
		a.DB.Exec(ctx, "DELETE FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, to.ID)
		// Whoever gave it away can go on working on it.
		if from.Kind == KindUser {
			lv := "write"
			if to.IsOrg() {
				lv = "admin"
			}
			a.DB.Exec(ctx, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,?) ON CONFLICT DO NOTHING", r.ID, from.ID, lv)
		}
		a.DB.Exec(ctx, "DELETE FROM redirects WHERE kind='repo' AND name=?", fmt.Sprintf("%d/%s", to.ID, lower(name)))
		a.DB.Exec(ctx, "DELETE FROM team_repos WHERE repo_id=?", r.ID)
		r.OwnerID, r.Owner, r.Name, r.Lower = to.ID, to, name, lower(name)
		a.Audit(ctx, 0, r.ID, "repo.transfer", map[string]any{"from": from.Login, "to": to.Login})
		a.Emit(ctx, &Event{Name: "repository", Action: "transferred", Repo: r, Sender: From(ctx).User, Extra: map[string]any{"changes": map[string]any{"owner": map[string]any{"from": map[string]any{"user": map[string]any{"login": from.Login, "id": from.ID}}}}}})
		r.Settings.V.Agent = nil // the new owner decides who gets the code
		r.Properties.V = nil     // those were the old owner's words
		a.mustHave(ctx, r)
		return a.SaveRepo(ctx, r, "owner_id", "name", "lower_name", "settings", "properties")
	})
}

// repoTables are the tables that hold rows of a repository.
var repoTables = strings.Fields(`agent_runs collaborators repo_invites stars watches team_repos labels milestones issues comments issue_events pulls stacks reviews threads
	rulesets merge_queue statuses check_suites check_runs releases assets uploads hooks activity events notifications categories discussions project_repos workflows runs jobs artifacts caches
	secrets runners environments deployments sites site_builds lfs_objects lfs_locks alerts analyses manifests advisories traffic autolinks installation_repos oid_map imports fed_pulls fed_forks`)

// DeleteRepo removes a repository. The caller has checked access or is the
// server itself; everyone else goes through RemoveRepo.
func (a *Service) DeleteRepo(ctx context.Context, r *Repo) error {
	a.Owner(ctx, r)
	blobs := []string{}
	for _, tc := range []string{"assets.blob", "uploads.blob", "artifacts.blob", "caches.blob", "sites.dir"} {
		t, c, _ := strings.Cut(tc, ".")
		l, _ := db.Vals[string](ctx, a.DB, "SELECT "+c+" FROM "+t+" WHERE repo_id=? AND "+c+"<>''", r.ID)
		blobs = append(blobs, l...)
	}
	err := a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []string{
			"DELETE FROM issue_labels WHERE issue_id IN (SELECT id FROM issues WHERE repo_id=?)",
			"DELETE FROM issue_assignees WHERE issue_id IN (SELECT id FROM issues WHERE repo_id=?)",
			"DELETE FROM review_requests WHERE issue_id IN (SELECT id FROM issues WHERE repo_id=?)",
			"DELETE FROM project_items WHERE issue_id IN (SELECT id FROM issues WHERE repo_id=?)",
			"DELETE FROM pull_versions WHERE pull_id IN (SELECT id FROM pulls WHERE repo_id=?)",
			"UPDATE pulls SET head_repo_id=0 WHERE head_repo_id=?",
			"UPDATE repos SET fork_of=0 WHERE fork_of=?",
			"UPDATE packages SET repo_id=0 WHERE repo_id=?",
			"DELETE FROM redirects WHERE kind='repo' AND target_id=?",
			"DELETE FROM fed_follows WHERE kind='repo' AND local_id=?"} {
			if _, err := a.DB.Exec(ctx, q, r.ID); err != nil {
				return err
			}
		}
		if r.ForkOf != 0 {
			a.DB.Exec(ctx, "UPDATE repos SET forks=forks-1 WHERE id=? AND forks>0", r.ForkOf)
		}
		a.DB.Exec(ctx, "DELETE FROM ssh_keys WHERE repo_id=?", r.ID)
		a.DB.Exec(ctx, "DELETE FROM kv WHERE k LIKE ?", movedKey(r, "%"))
		for _, t := range repoTables {
			if _, err := a.DB.Exec(ctx, "DELETE FROM "+t+" WHERE repo_id=?", r.ID); err != nil {
				return err
			}
		}
		_, err := a.DB.Exec(ctx, "DELETE FROM repos WHERE id=?", r.ID)
		return err
	})
	if err != nil {
		return err
	}
	for _, b := range blobs {
		a.Blobs.Delete(ctx, b)
	}
	a.removePath(a.GitPath(r.Dir))
	a.removePath(a.wikiPath(r))
	return nil
}

// removePath deletes a repository on disk, and nothing outside the place where
// repositories are kept.
func (a *Service) removePath(p string) {
	git.Forget(p)
	if strings.HasPrefix(p, filepath.Join(a.Cfg.Instance.Data, "repos")+string(filepath.Separator)) && strings.HasSuffix(p, ".git") {
		os.RemoveAll(p)
	}
}

// RemoveRepo deletes a repository for the viewer.
func (a *Service) RemoveRepo(ctx context.Context, r *Repo) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	v := From(ctx)
	if v.Token != nil && !v.limited() && !v.HasScope("delete_repo") {
		return Forbid("Must have admin rights to Repository. This token doesn't have the delete_repo scope.")
	}
	a.Emit(ctx, &Event{Name: "repository", Action: "deleted", Repo: r, Sender: v.User})
	a.Audit(ctx, 0, r.ID, "repo.destroy", map[string]any{"name": r.Full()})
	return a.DeleteRepo(ctx, r)
}

// ForkOptions says how to copy a repository.
type ForkOptions struct {
	Name       string
	OnlyBranch bool // copy the default branch only
}

// Fork copies a repository into an account.
func (a *Service) Fork(ctx context.Context, src *Repo, to *User, o ForkOptions) (*Repo, error) {
	if err := a.Need(ctx, src, Read, "contents"); err != nil {
		return nil, err
	}
	if src.Private() && src.Settings.V.NoFork {
		return nil, Forbid("This repository can't be forked.")
	}
	if err := a.mayCreate(ctx, to, src.Visibility); err != nil {
		return nil, err
	}
	if have, err := db.One[Repo](ctx, a.DB, "WHERE t.owner_id=? AND t.fork_of=?", to.ID, src.ID); err == nil {
		a.Owner(ctx, have)
		return have, nil
	}
	if to.ID == src.OwnerID && o.Name == "" {
		return nil, Forbid("You already own this repository. Give the copy another name.")
	}
	if o.Name == "" {
		o.Name = src.Name
	}
	for i := 1; ; i++ {
		err := a.CheckRepoName(ctx, to.ID, o.Name)
		if err == nil {
			break
		}
		if i > 20 || !a.DB.Has(ctx, "SELECT 1 FROM repos WHERE owner_id=? AND lower_name=?", to.ID, lower(o.Name)) {
			return nil, err
		}
		o.Name = fmt.Sprintf("%s-%d", src.Name, i)
	}
	r := &Repo{OwnerID: to.ID, Owner: to, Name: o.Name, Lower: lower(o.Name), Desc: src.Desc, Homepage: src.Homepage, Visibility: src.Visibility, ForkOf: src.ID, SourceID: src.SourceID, Format: src.Format, Branch: src.Branch, Dir: newDir(),
		Languages: src.Languages, Language: src.Language, License: src.License, Size: src.Size, PushedAt: src.PushedAt, CreatedAt: db.Now(), UpdatedAt: db.Now(), NextNumber: 1}
	if r.SourceID == 0 {
		r.SourceID = src.ID
	}
	r.Settings.V.NoIssues = true
	r.Settings.V.NoWiki = true
	r.Settings.V.NoCI = true // until somebody wants the workflows there too
	g, err := git.Init(ctx, a.GitPath(r.Dir), src.Format, src.Branch)
	if err != nil {
		return nil, err
	}
	sg := a.Git(src)
	if !sg.IsEmpty(ctx) {
		specs := []string{"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"}
		if o.OnlyBranch {
			specs = []string{"+refs/heads/" + src.Branch + ":refs/heads/" + src.Branch}
		}
		if err := g.Fetch(ctx, sg.Path, nil, specs...); err != nil {
			os.RemoveAll(g.Path)
			return nil, err
		}
	}
	if err := a.insertRepo(ctx, r); err != nil {
		os.RemoveAll(g.Path)
		return nil, err
	}
	a.DB.Exec(ctx, "UPDATE repos SET forks=forks+1 WHERE id=?", src.ID)
	src.Forks++
	a.Emit(ctx, &Event{Name: "fork", Repo: src, Fork: r, Sender: From(ctx).User})
	return r, nil
}

// Generate makes a repository from a template, without its history.
func (a *Service) Generate(ctx context.Context, src *Repo, to *User, n NewRepo, all bool) (*Repo, error) {
	if err := a.Need(ctx, src, Read, "contents"); err != nil {
		return nil, err
	}
	if !src.Template {
		return nil, Bad(422, "%s isn't a template.", src.Full())
	}
	n.Format, n.Branch = string(src.Format), src.Branch
	r, err := a.CreateRepo(ctx, to, n)
	if err != nil {
		return nil, err
	}
	r.TemplateID = src.ID
	a.SaveRepo(ctx, r, "template_id")
	sg, g := a.Git(src), a.Git(r)
	bs, err := sg.Branches(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range bs {
		if !all && b.Short() != src.Branch {
			continue
		}
		if err := g.Fetch(ctx, sg.Path, nil, b.Commit+":refs/internal/template"); err != nil {
			return nil, err
		}
		c, err := g.Commit("refs/internal/template")
		if err != nil {
			return nil, err
		}
		id, err := g.CommitTree(ctx, c.Tree, nil, a.CommitPerson(ctx, From(ctx).User), a.WebCommitter(), "Initial commit", a.SignCommit)
		if err != nil {
			return nil, err
		}
		g.DeleteRef(ctx, "refs/internal/template", "")
		if err := a.MoveRef(copying(ctx), r, "refs/heads/"+b.Short(), g.Zero(), id, "push"); err != nil {
			return nil, err
		}
	}
	return a.RepoByID(ctx, r.ID)
}

// ConvertFormat rewrites a repository in another object format. The old IDs
// keep leading to the new ones.
func (a *Service) ConvertFormat(ctx context.Context, r *Repo, f oid.Format) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if f == r.Format {
		return nil
	}
	if a.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE (p.repo_id=? OR p.head_repo_id=?) AND i.state='open'", r.ID, r.ID) {
		return Bad(409, "Close or merge the open pull requests first. Their commits belong to the old format.")
	}
	defer a.Lock(fmt.Sprintf("repo:%d", r.ID))()
	old := a.Git(r)
	dir := newDir()
	g, err := git.Init(ctx, a.GitPath(dir), f, r.Branch)
	if err != nil {
		return err
	}
	ids, err := git.Convert(ctx, old, g)
	if err != nil {
		os.RemoveAll(g.Path)
		return fmt.Errorf("converting: %w", err)
	}
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		for o, n := range ids {
			if _, err := a.DB.Exec(ctx, "INSERT INTO oid_map (repo_id,old_id,new_id) VALUES (?,?,?) ON CONFLICT (repo_id,old_id) DO UPDATE SET new_id=excluded.new_id", r.ID, o, n); err != nil {
				return err
			}
		}
		for _, tc := range idColumns {
			t, c, _ := strings.Cut(tc, ".")
			where := "repo_id=?"
			if t == "pull_versions" {
				where = "pull_id IN (SELECT id FROM pulls WHERE repo_id=?)"
			}
			if _, err := a.DB.Exec(ctx, "UPDATE "+t+" SET "+c+"=(SELECT m.new_id FROM oid_map m WHERE m.repo_id=? AND m.old_id="+t+"."+c+") WHERE "+where+" AND "+c+" IN (SELECT old_id FROM oid_map WHERE repo_id=?)", r.ID, r.ID, r.ID); err != nil {
				return err
			}
		}
		r.Format, r.Dir = f, dir
		r.ForkOf = 0 // it can't exchange objects with its old network any more
		a.Audit(ctx, 0, r.ID, "repo.convert_object_format", map[string]any{"to": string(f)})
		return a.SaveRepo(ctx, r, "format", "dir", "fork_of")
	})
	if err != nil {
		os.RemoveAll(g.Path)
		return err
	}
	git.Forget(old.Path)
	return os.RemoveAll(old.Path)
}

// idColumns are the places that hold object IDs of a repository.
var idColumns = []string{
	"pulls.head_id", "pulls.base_id", "pulls.merge_base", "pulls.merge_id", "pulls.test_id", "pull_versions.head_id", "pull_versions.base_id",
	"issue_events.commit_id", "comments.commit_id", "comments.original_commit_id", "reviews.commit_id", "statuses.commit_id",
	"check_suites.head_id", "check_suites.before", "check_runs.head_id", "runs.head_id", "deployments.commit_id", "activity.before", "activity.after",
	"releases.target", "alerts.commit_id", "sites.commit_id",
}

// MapID finds what an object ID from before a conversion is called now.
func (a *Service) MapID(ctx context.Context, r *Repo, id string) string {
	if !oid.IsAbbrev(id) || len(id) < 7 {
		return ""
	}
	l, _ := db.Vals[string](ctx, a.DB, "SELECT new_id FROM oid_map WHERE repo_id=? AND old_id>=? AND old_id<? LIMIT 2", r.ID, id, id+"g")
	if len(l) != 1 {
		return ""
	}
	return l[0]
}

// Resolve finds a commit by branch, tag or ID, also by an ID from before a
// conversion.
func (a *Service) Resolve(ctx context.Context, r *Repo, rev string) (string, error) {
	g := a.Git(r)
	id, err := g.Resolve(rev)
	if err != nil {
		if n := a.MapID(ctx, r, rev); n != "" {
			return g.Resolve(n)
		}
		return "", ErrNotFound
	}
	return id, nil
}

// Star adds or removes the viewer's star.
func (a *Service) Star(ctx context.Context, r *Repo, on bool) error {
	u, err := NeedScope(ctx, "", "starring", true)
	if err != nil {
		return err
	}
	if err := a.Need(ctx, r, Read, "metadata"); err != nil {
		return err
	}
	if on && a.Blocked(ctx, r.OwnerID, u.ID) {
		return ErrForbidden
	}
	if on {
		if err := a.NeedAddress(ctx); err != nil {
			return err
		}
	}
	var n int64
	if on {
		n, err = a.DB.Exec(ctx, "INSERT INTO stars (user_id,repo_id,created_at) VALUES (?,?,?) ON CONFLICT DO NOTHING", u.ID, r.ID, db.Now())
	} else {
		n, err = a.DB.Exec(ctx, "DELETE FROM stars WHERE user_id=? AND repo_id=?", u.ID, r.ID)
	}
	if err != nil || n == 0 {
		return err
	}
	a.recount(ctx, r, "stars")
	act := map[bool]string{true: "created", false: "deleted"}[on]
	a.Emit(ctx, &Event{Name: "star", Action: act, Repo: r, Sender: u, Extra: map[string]any{"starred_at": map[bool]any{true: ISO(db.Now()), false: nil}[on]}})
	if on {
		a.Emit(ctx, &Event{Name: "watch", Action: "started", Repo: r, Sender: u})
	}
	return nil
}

func (a *Service) recount(ctx context.Context, r *Repo, what string) {
	q := map[string]string{
		"stars":       "(SELECT COUNT(*) FROM stars WHERE repo_id=repos.id)",
		"watchers":    "(SELECT COUNT(*) FROM watches WHERE repo_id=repos.id AND mode<>'ignore')",
		"open_issues": "(SELECT COUNT(*) FROM issues WHERE repo_id=repos.id AND pull=0 AND state='open')",
		"open_pulls":  "(SELECT COUNT(*) FROM issues WHERE repo_id=repos.id AND pull=1 AND state='open')",
	}[what]
	a.DB.Exec(ctx, "UPDATE repos SET "+what+"="+q+" WHERE id=?", r.ID)
	n, _ := a.DB.Int(ctx, "SELECT "+what+" FROM repos WHERE id=?", r.ID)
	switch what {
	case "stars":
		r.Stars = n
	case "watchers":
		r.Watchers = n
	case "open_issues":
		r.OpenIssues = n
	case "open_pulls":
		r.OpenPulls = n
	}
}

// Starred reports whether a person starred a repository.
func (a *Service) Starred(ctx context.Context, userID, repoID int64) bool {
	return userID != 0 && a.DB.Has(ctx, "SELECT 1 FROM stars WHERE user_id=? AND repo_id=?", userID, repoID)
}

// Watch sets how the viewer follows a repository: all, releases, ignore, or
// empty for mentions only.
func (a *Service) Watch(ctx context.Context, r *Repo, mode string) error {
	u, err := NeedScope(ctx, "notifications", "watching", true)
	if err != nil {
		u, err = NeedScope(ctx, "repo", "watching", true)
	}
	if err != nil {
		return err
	}
	if err := a.Need(ctx, r, Read, "metadata"); err != nil {
		return err
	}
	if mode == "" {
		_, err = a.DB.Exec(ctx, "DELETE FROM watches WHERE user_id=? AND repo_id=?", u.ID, r.ID)
	} else {
		_, err = a.DB.Exec(ctx, "INSERT INTO watches (user_id,repo_id,mode,created_at) VALUES (?,?,?,?) ON CONFLICT (user_id,repo_id) DO UPDATE SET mode=excluded.mode", u.ID, r.ID, mode, db.Now())
	}
	a.recount(ctx, r, "watchers")
	return err
}

// WatchMode gives how a person follows a repository.
func (a *Service) WatchMode(ctx context.Context, userID, repoID int64) string {
	l, _ := db.Vals[string](ctx, a.DB, "SELECT mode FROM watches WHERE user_id=? AND repo_id=?", userID, repoID)
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// SetCollaborator invites a person or changes what they may do. People who
// already have access are changed at once and get no invitation.
func (a *Service) SetCollaborator(ctx context.Context, r *Repo, u *User, l Level) (*RepoInvite, error) {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return nil, err
	}
	if u.Remote() {
		return nil, errFar
	}
	if u.ID == r.OwnerID || u.Kind == KindOrg {
		return nil, Invalid("Repository", "user", "invalid", "Repository owner cannot be a collaborator")
	}
	if l < Read {
		return nil, Invalid("Repository", "permission", "invalid", "permission must be pull, triage, push, maintain or admin")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, u.ID) || a.IsMember(ctx, r.OwnerID, u.ID) {
		_, err := a.DB.Exec(ctx, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,?) ON CONFLICT (repo_id,user_id) DO UPDATE SET permission=excluded.permission", r.ID, u.ID, l.String())
		a.Audit(ctx, 0, r.ID, "repo.update_member", map[string]any{"user": u.Login, "permission": l.String()})
		return nil, err
	}
	in, err := db.One[RepoInvite](ctx, a.DB, "WHERE t.repo_id=? AND t.user_id=?", r.ID, u.ID)
	if err == nil {
		in.Permission = l.String()
		return in, db.Save(ctx, a.DB, in, "permission")
	}
	in = &RepoInvite{RepoID: r.ID, UserID: u.ID, InviterID: From(ctx).ID(), Permission: l.String(), CreatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, in); err != nil {
		return nil, err
	}
	a.Audit(ctx, 0, r.ID, "repo.add_member", map[string]any{"user": u.Login, "permission": l.String()})
	a.SendLetter(ctx, a.address(ctx, u), "You're invited to "+r.Full(), &Letter{Title: "Work on " + r.Full(), Hello: u.Display(),
		Text:   []string{a.actor(ctx).Login + " invited you to work on " + r.Full() + "."},
		Facts:  [][2]string{{"Access", strings.ToUpper(l.String()[:1]) + l.String()[1:]}},
		Button: "Accept or decline", URL: a.Cfg.Instance.URL + "/" + r.Full() + "/invitations"})
	return in, nil
}

// AnswerRepoInvite accepts or declines an invitation of the viewer.
func (a *Service) AnswerRepoInvite(ctx context.Context, id int64, accept bool) error {
	in, err := db.ByID[RepoInvite](ctx, a.DB, id)
	if err != nil || !From(ctx).Is(in.UserID) {
		return ErrNotFound
	}
	if in.Offer() && accept {
		r, err := a.RepoByID(ctx, in.RepoID)
		if err != nil {
			return err
		}
		if a.Role(ctx, &Viewer{User: a.UserByID(ctx, in.InviterID)}, r) < Admin {
			return Forbid("%s can't give %s away any more.", a.UserByID(ctx, in.InviterID).Login, r.Full())
		}
		me := From(ctx).User
		if err := a.mayCreate(ctx, me, r.Visibility); err != nil {
			return err
		}
		_, name, _ := strings.Cut(in.Permission, "/")
		return a.moveRepo(ctx, r, me, cmp.Or(name, r.Name))
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if _, err := a.DB.Exec(ctx, "DELETE FROM repo_invites WHERE id=?", id); err != nil || !accept {
			return err
		}
		r, err := a.RepoByID(ctx, in.RepoID)
		if err != nil {
			return err
		}
		From(ctx).Forget()
		a.Emit(ctx, &Event{Name: "member", Action: "added", Repo: r, User: From(ctx).User, Sender: From(ctx).User})
		a.DB.Exec(ctx, "INSERT INTO watches (user_id,repo_id,mode,created_at) VALUES (?,?,'all',?) ON CONFLICT DO NOTHING", in.UserID, r.ID, db.Now())
		_, err = a.DB.Exec(ctx, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,?) ON CONFLICT (repo_id,user_id) DO UPDATE SET permission=excluded.permission", r.ID, in.UserID, in.Permission)
		return err
	})
}

// RemoveCollaborator takes access away again.
func (a *Service) RemoveCollaborator(ctx context.Context, r *Repo, u *User) error {
	if !From(ctx).Is(u.ID) {
		if err := a.Need(ctx, r, Admin, "administration"); err != nil {
			return err
		}
	}
	a.DB.Exec(ctx, "DELETE FROM repo_invites WHERE repo_id=? AND user_id=?", r.ID, u.ID)
	a.DB.Exec(ctx, "DELETE FROM issue_assignees WHERE user_id=? AND issue_id IN (SELECT id FROM issues WHERE repo_id=?)", u.ID, r.ID)
	_, err := a.DB.Exec(ctx, "DELETE FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, u.ID)
	a.Audit(ctx, 0, r.ID, "repo.remove_member", map[string]any{"user": u.Login})
	a.Emit(ctx, &Event{Name: "member", Action: "removed", Repo: r, User: u, Sender: From(ctx).User})
	return err
}

// Collaborators lists everyone with a role in a repository.
func (a *Service) Collaborators(ctx context.Context, r *Repo, affil string) ([]*User, error) {
	q := "WHERE t.kind<>'org' AND (t.id IN (SELECT user_id FROM collaborators WHERE repo_id=?)"
	args := []any{r.ID}
	o := a.Owner(ctx, r)
	if affil != "outside" {
		if !o.IsOrg() {
			q += " OR t.id=?"
			args = append(args, o.ID)
		} else if affil != "direct" {
			q += " OR t.id IN (SELECT user_id FROM org_members WHERE org_id=? AND state='active' AND (role='admin' OR ?=1)) OR t.id IN (SELECT tm.user_id FROM team_members tm JOIN team_repos tr ON tr.team_id=tm.team_id WHERE tr.repo_id=?)"
			args = append(args, o.ID, o.Prefs.V.DefaultPermission != "none", r.ID)
		}
	} else if o.IsOrg() {
		q += " AND t.id NOT IN (SELECT user_id FROM org_members WHERE org_id=? AND state='active')"
		args = append(args, o.ID)
	}
	return db.Many[User](ctx, a.DB, q+") ORDER BY t.lower_login", args...)
}

// CanBeAssigned reports whether a person can be assigned or asked to review.
func (a *Service) CanBeAssigned(ctx context.Context, r *Repo, u *User) bool {
	return u.Status == "active" && u.Kind != KindOrg && (a.UserRole(ctx, u, r) >= Read || a.DB.Has(ctx, "SELECT 1 FROM issues WHERE repo_id=? AND author_id=?", r.ID, u.ID) && !r.Private())
}

// ISO formats a time as the API does. 0 is null.
func ISO(t int64) any {
	if t == 0 {
		return nil
	}
	return time.Unix(t, 0).UTC().Format(time.RFC3339)
}

// ParseTime reads an API time. Bad input gives 0.
func ParseTime(s string) int64 {
	for _, l := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// ToMap turns a struct into free-form JSON.
func ToMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	m := map[string]any{}
	json.Unmarshal(b, &m)
	return m
}
