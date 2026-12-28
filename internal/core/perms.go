package core

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/itzmetanjim/merganser/internal/db"
)

// Level is how much someone may do in a repository.
type Level int

const (
	None Level = iota
	Read
	Triage
	Write
	Maintain
	Admin
)

var levelNames = []string{"none", "read", "triage", "write", "maintain", "admin"}

func (l Level) String() string { return levelNames[l] }

// API is the name the API uses, where read is pull and write is push.
func (l Level) API() string {
	switch l {
	case Read:
		return "pull"
	case Write:
		return "push"
	}
	return l.String()
}

// ParseLevel understands both sets of names.
func ParseLevel(s string) (Level, bool) {
	switch strings.ToLower(s) {
	case "none", "":
		return None, true
	case "read", "pull":
		return Read, true
	case "triage":
		return Triage, true
	case "write", "push":
		return Write, true
	case "maintain":
		return Maintain, true
	case "admin":
		return Admin, true
	}
	return None, false
}

// Viewer is whoever is asking.
type Viewer struct {
	User    *User // nil when not signed in
	Token   *Token
	Install *Installation
	App     *App
	Session *Session
	IP      string
	SSH     bool

	mu    sync.Mutex
	roles map[int64]Level
}

type viewerKey struct{}

// With puts the viewer into a context.
func With(ctx context.Context, v *Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, v)
}

func viewerFrom(ctx context.Context) *Viewer {
	v, _ := ctx.Value(viewerKey{}).(*Viewer)
	return v
}

// From gives the viewer of a context, never nil.
func From(ctx context.Context) *Viewer {
	if v := viewerFrom(ctx); v != nil {
		return v
	}
	return &Viewer{}
}

// As runs as a user without any token limits, for work the server does on
// somebody's behalf after checking.
func As(ctx context.Context, u *User) context.Context { return With(ctx, &Viewer{User: u}) }

// ID is the viewer's user ID, or 0.
func (v *Viewer) ID() int64 {
	if v == nil || v.User == nil {
		return 0
	}
	return v.User.ID
}

// Is reports whether the viewer is this user.
func (v *Viewer) Is(id int64) bool { return id != 0 && v.ID() == id }

// Forget drops remembered roles after a change.
func (v *Viewer) Forget() {
	v.mu.Lock()
	v.roles = nil
	v.mu.Unlock()
}

// SiteAdmin reports whether the viewer runs the instance.
func (v *Viewer) SiteAdmin() bool {
	return v.User != nil && v.User.Admin && (v.Token == nil || v.HasScope("site_admin"))
}

// limited reports whether the credential has its own permission list.
func (v *Viewer) limited() bool {
	if v.Token == nil {
		return false
	}
	switch v.Token.Kind {
	case TokenFine, TokenAppUser, TokenInstall, TokenJob, TokenDeploy:
		return true
	}
	return false
}

// scopeTree says which scopes a scope includes.
var scopeTree = map[string][]string{
	"repo":                  {"repo:status", "repo_deployment", "public_repo", "repo:invite", "security_events"},
	"admin:org":             {"write:org", "read:org", "manage_runners:org"},
	"write:org":             {"read:org"},
	"admin:public_key":      {"write:public_key", "read:public_key"},
	"write:public_key":      {"read:public_key"},
	"admin:repo_hook":       {"write:repo_hook", "read:repo_hook"},
	"write:repo_hook":       {"read:repo_hook"},
	"user":                  {"read:user", "user:email", "user:follow"},
	"admin:gpg_key":         {"write:gpg_key", "read:gpg_key"},
	"write:gpg_key":         {"read:gpg_key"},
	"admin:ssh_signing_key": {"write:ssh_signing_key", "read:ssh_signing_key"},
	"write:ssh_signing_key": {"read:ssh_signing_key"},
	"project":               {"read:project"},
	"write:discussion":      {"read:discussion"},
	"write:packages":        {"read:packages"},
	"workflow":              {},
}

// Included lists all that a scope includes besides itself.
func Included(s string) []string {
	var out []string
	for _, x := range scopeTree[s] {
		for _, y := range append([]string{x}, Included(x)...) {
			if !slices.Contains(out, y) {
				out = append(out, y)
			}
		}
	}
	return out
}

// AllScopes lists the scopes a personal token can have, in display order.
var AllScopes = []string{"repo", "repo:status", "repo_deployment", "public_repo", "repo:invite", "security_events", "workflow",
	"write:packages", "read:packages", "delete:packages", "admin:org", "write:org", "read:org", "manage_runners:org",
	"admin:public_key", "write:public_key", "read:public_key", "admin:repo_hook", "write:repo_hook", "read:repo_hook", "admin:org_hook",
	"gist", "notifications", "user", "read:user", "user:email", "user:follow", "delete_repo", "write:discussion", "read:discussion",
	"admin:gpg_key", "write:gpg_key", "read:gpg_key", "admin:ssh_signing_key", "write:ssh_signing_key", "read:ssh_signing_key", "project", "read:project", "site_admin"}

// HasScope reports whether the credential covers a scope. Browser sessions and
// SSH cover everything. For credentials with a permission list the question
// makes no sense, and the answer is no.
func (v *Viewer) HasScope(s string) bool {
	if v.Token == nil {
		return true
	}
	if v.limited() {
		return false
	}
	return scopesCover(v.Token.Scopes.V, s)
}

func scopesCover(have []string, s string) bool {
	if s == "notifications" && slices.Contains(have, "repo") {
		return true // as at GitHub, although neither scope lists the other
	}
	for _, h := range have {
		if h == s || slices.Contains(scopeTree[h], s) || (h != "repo" && scopesCover(scopeTree[h], s)) {
			return true
		}
	}
	return false
}

// permLevel orders the levels of a permission list.
func permLevel(s string) int {
	switch s {
	case "read":
		return 1
	case "write":
		return 2
	case "admin":
		return 3
	}
	return 0
}

// scopeFor names the classic scope that a permission needs on a private
// repository, where it isn't simply repo.
var scopeFor = map[string]string{
	"workflows":        "workflow",
	"packages":         "packages",
	"repository_hooks": "repo_hook",
	"statuses":         "repo:status",
	"deployments":      "repo_deployment",
	"security_events":  "security_events",
}

// tokenAllows checks the credential, on top of the person's role.
func (v *Viewer) tokenAllows(r *Repo, perm string, write bool) error {
	t := v.Token
	if t == nil {
		return nil
	}
	if v.limited() {
		if perm == "metadata" && !write {
			return nil
		}
		need := 1
		if write {
			need = 2
		}
		if permLevel(t.Permissions.V[perm]) < need {
			what := "token"
			if t.Kind == TokenInstall || t.Kind == TokenJob {
				what = "integration"
			}
			return Forbid("Resource not accessible by %s. It needs %s: %s.", what, perm, map[bool]string{false: "read", true: "write"}[write])
		}
		return nil
	}
	if !write && !r.Private() {
		return nil
	}
	ok := false
	switch s := scopeFor[perm]; s {
	case "workflow":
		ok = v.HasScope("workflow")
	case "packages":
		ok = v.HasScope(map[bool]string{false: "read:packages", true: "write:packages"}[write])
	case "repo_hook":
		ok = v.HasScope("repo") || v.HasScope(map[bool]string{false: "read:repo_hook", true: "write:repo_hook"}[write])
	case "":
		ok = v.HasScope("repo") || (!r.Private() && v.HasScope("public_repo"))
	default:
		ok = v.HasScope("repo") || v.HasScope(s)
	}
	if !ok {
		if r.Private() {
			// Don't reveal that it exists.
			return ErrNotFound
		}
		return Forbid("This token doesn't have the scope for that. It needs repo or public_repo.")
	}
	return nil
}

// covers reports whether the credential reaches the repository at all.
func (v *Viewer) covers(r *Repo) bool {
	t := v.Token
	if t == nil || !v.limited() {
		return true
	}
	if t.OwnerID != 0 && t.OwnerID != r.OwnerID {
		return false
	}
	return t.Repos.V == nil || slices.Contains(t.Repos.V, r.ID)
}

// Role works out what the viewer may do in a repository, before the
// credential's own limits.
func (a *Service) Role(ctx context.Context, v *Viewer, r *Repo) Level {
	if v == nil {
		v = &Viewer{}
	}
	v.mu.Lock()
	if l, ok := v.roles[r.ID]; ok {
		v.mu.Unlock()
		return l
	}
	v.mu.Unlock()
	l := a.role(ctx, v, r)
	v.mu.Lock()
	if v.roles == nil {
		v.roles = map[int64]Level{}
	}
	v.roles[r.ID] = l
	v.mu.Unlock()
	return l
}

func (a *Service) role(ctx context.Context, v *Viewer, r *Repo) Level {
	base := None
	switch r.Visibility {
	case "public":
		if v.User != nil || !a.Cfg.Instance.Private {
			base = Read
		}
	case "internal":
		if v.User != nil && !v.User.Remote() {
			base = Read
		}
	}
	if t := v.Token; t != nil && (t.Kind == TokenInstall || t.Kind == TokenJob || t.Kind == TokenDeploy) {
		// An app or a job acts as itself. Its permission list is the limit.
		if v.covers(r) {
			return Admin
		}
		return base
	}
	if v.User == nil || v.User.Status != "active" {
		return base
	}
	return max(base, a.UserRole(ctx, v.User, r))
}

// UserRole is the role a person was given, by ownership, membership, a team or
// an invitation. It ignores visibility.
func (a *Service) UserRole(ctx context.Context, u *User, r *Repo) Level {
	if u == nil {
		return None
	}
	if u.Admin || u.ID == r.OwnerID {
		return Admin
	}
	best := None
	up := func(s string) {
		if l, ok := ParseLevel(s); ok && l > best {
			best = l
		}
	}
	if l, err := db.Vals[string](ctx, a.DB, "SELECT permission FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, u.ID); err == nil && len(l) > 0 {
		up(l[0])
	}
	owner := a.Owner(ctx, r)
	if !owner.IsOrg() {
		return best
	}
	m, err := a.Membership(ctx, owner.ID, u.ID)
	if err != nil || m.State != "active" || owner.Prefs.V.RequireTwoFactor && !a.SecondStep(ctx, u) {
		return best
	}
	if m.Role == "admin" {
		return Admin
	}
	def := owner.Prefs.V.DefaultPermission
	if def == "" {
		def = "read"
	}
	up(def)
	for _, t := range a.userTeamIDs(ctx, owner.ID, u.ID) {
		l, _ := db.Vals[string](ctx, a.DB, "SELECT permission FROM team_repos WHERE repo_id=? AND team_id=?", r.ID, t)
		for _, p := range l {
			up(p)
		}
	}
	return best
}

// SecondStep reports whether a person signs in with more than a password.
func (a *Service) SecondStep(ctx context.Context, u *User) bool {
	return u.TOTP != "" || a.DB.Has(ctx, "SELECT 1 FROM passkeys WHERE user_id=?", u.ID)
}

// Can reports whether the viewer has a role and the credential covers it.
func (a *Service) Can(ctx context.Context, r *Repo, need Level, perm string) bool {
	return a.Need(ctx, r, need, perm) == nil
}

// Need checks access to a repository. Someone who can't see it gets "not
// found", someone who can see it gets a refusal.
func (a *Service) Need(ctx context.Context, r *Repo, need Level, perm string) error {
	v := From(ctx)
	have := a.Role(ctx, v, r)
	if have < Read {
		return ErrNotFound
	}
	if !v.covers(r) && (r.Private() || need > Read) {
		if r.Private() {
			return ErrNotFound
		}
		return Forbid("This token doesn't cover %s.", r.Full())
	}
	if have < need {
		if v.User == nil {
			return ErrLogin
		}
		return Forbid("You need %s access to %s for that.", need, r.Full())
	}
	write := need > Read
	if err := v.tokenAllows(r, perm, write); err != nil {
		return err
	}
	if write && r.Archived && perm != "administration" && perm != "metadata" {
		return Forbid("Repository was archived so is read-only.")
	}
	return nil
}

// NeedUser gives the signed-in user, or an error.
func NeedUser(ctx context.Context) (*User, error) {
	v := From(ctx)
	if v.User == nil {
		return nil, ErrLogin
	}
	return v.User, nil
}

// NeedScope checks an account-level permission: a classic scope, or for tokens
// with a list the permission of the given name.
func NeedScope(ctx context.Context, scope, perm string, write bool) (*User, error) {
	v := From(ctx)
	if v.User == nil {
		return nil, ErrLogin
	}
	if v.Token == nil {
		return v.User, nil
	}
	if v.limited() {
		need := 1
		if write {
			need = 2
		}
		if permLevel(v.Token.Permissions.V[perm]) < need {
			return nil, Forbid("Resource not accessible by token. It needs %s: %s.", perm, map[bool]string{false: "read", true: "write"}[write])
		}
		return v.User, nil
	}
	if scope != "" && !v.HasScope(scope) {
		return nil, Forbid("This token doesn't have the %s scope.", scope)
	}
	return v.User, nil
}

// NeedOrg checks access to an organisation. role is member or admin.
func (a *Service) NeedOrg(ctx context.Context, org *User, role string, write bool) error {
	v := From(ctx)
	if t := v.Token; t != nil && t.Kind == TokenInstall {
		p := "members"
		if role == "admin" {
			p = "organization_administration"
		}
		if v.Install == nil || v.Install.OwnerID != org.ID {
			return ErrNotFound
		}
		need := 1
		if write {
			need = 2
		}
		if permLevel(t.Permissions.V[p]) < need {
			return Forbid("Resource not accessible by integration. It needs %s.", p)
		}
		return nil
	}
	if v.User == nil {
		return ErrLogin
	}
	scope := "read:org"
	if write {
		scope = "admin:org"
	}
	if v.Token != nil && !v.limited() && !v.HasScope(scope) {
		return Forbid("This token doesn't have the %s scope.", scope)
	}
	if v.User.Admin {
		return nil
	}
	m, err := a.Membership(ctx, org.ID, v.User.ID)
	if err != nil || m.State != "active" {
		if role == "admin" {
			return Forbid("You have to be an owner of %s for that.", org.Login)
		}
		return ErrNotFound
	}
	if role == "admin" && m.Role != "admin" {
		return Forbid("You have to be an owner of %s for that.", org.Login)
	}
	return nil
}

// IsMember reports active membership.
func (a *Service) IsMember(ctx context.Context, orgID, userID int64) bool {
	m, err := a.Membership(ctx, orgID, userID)
	return err == nil && m.State == "active"
}

// NeedOwner checks that the viewer controls an account: their own, or an
// organisation they own.
func (a *Service) NeedOwner(ctx context.Context, owner *User) error {
	v := From(ctx)
	if v.User == nil && v.Install == nil {
		return ErrLogin
	}
	if v.Is(owner.ID) || (v.User != nil && v.User.Admin && v.limited() == false) {
		return nil
	}
	if owner.IsOrg() {
		return a.NeedOrg(ctx, owner, "admin", true)
	}
	return ErrForbidden
}

// VisibleRepos is an SQL condition for repositories, named t, that the viewer
// may see.
func (a *Service) VisibleRepos(ctx context.Context) (string, []any) {
	v := From(ctx)
	if v.Token != nil && (v.Token.Kind == TokenInstall || v.Token.Kind == TokenJob || v.Token.Kind == TokenDeploy) {
		if v.Token.Repos.V == nil {
			return "(t.visibility='public' OR t.owner_id=?)", []any{v.Token.OwnerID}
		}
		return "(t.visibility='public' OR t.id IN (?))", []any{v.Token.Repos.V}
	}
	if v.User == nil {
		if a.Cfg.Instance.Private {
			return "1=0", nil
		}
		return "t.visibility='public'", nil
	}
	pub := "t.visibility IN ('public','internal')"
	if v.User.Remote() {
		pub = "t.visibility='public'"
	}
	if v.Token != nil && !v.limited() && !v.HasScope("repo") {
		return "t.visibility='public'", nil
	}
	lim, args := "", []any{}
	if v.limited() {
		if v.Token.OwnerID != 0 {
			lim += " AND t.owner_id=?"
			args = append(args, v.Token.OwnerID)
		}
		if v.Token.Repos.V != nil {
			lim += " AND t.id IN (?)"
			args = append(args, v.Token.Repos.V)
		}
	}
	if v.User.Admin {
		if lim == "" {
			return "1=1", nil
		}
		return "(t.visibility='public' OR (1=1" + lim + "))", args
	}
	id := v.User.ID
	return "(" + pub + ` OR ((t.owner_id=? OR t.id IN (SELECT repo_id FROM collaborators WHERE user_id=?)
		OR t.owner_id IN (SELECT m.org_id FROM org_members m JOIN users o ON o.id=m.org_id WHERE m.user_id=? AND m.state='active' AND (m.role='admin' OR o.prefs IS NULL OR o.prefs NOT LIKE '%"default_permission":"none"%'))
		OR t.id IN (SELECT tr.repo_id FROM team_repos tr JOIN team_members tm ON tm.team_id=tr.team_id WHERE tm.user_id=?))` + lim + "))",
		append([]any{id, id, id, id}, args...)
}
