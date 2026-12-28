package core

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/glob"
)

// RuleTypes are the rules a ruleset can hold.
var RuleTypes = []string{"creation", "update", "deletion", "required_linear_history", "merge_queue", "required_deployments", "required_signatures", "pull_request", "required_status_checks", "non_fast_forward",
	"commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern", "branch_name_pattern", "tag_name_pattern",
	"file_path_restriction", "max_file_path_length", "file_extension_restriction", "max_file_size"}

// ActiveRule is a rule that applies, with where it came from.
type ActiveRule struct {
	Rule
	Set *Ruleset
}

// Str, Num, Bool and List read a rule's settings.
func (r Rule) Str(k string) string { s, _ := r.Params[k].(string); return s }
func (r Rule) Num(k string) int64  { return num(r.Params[k]) }
func (r Rule) Bool(k string) bool  { b, _ := r.Params[k].(bool); return b }
func (r Rule) List(k string) []string {
	var out []string
	l, _ := r.Params[k].([]any)
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ValidateRuleset checks a ruleset before it is saved.
func ValidateRuleset(s *Ruleset) error {
	if s.Name == "" {
		return Invalid("Ruleset", "name", "missing_field", "A ruleset needs a name.")
	}
	if s.Target == "" {
		s.Target = "branch"
	}
	if !slices.Contains([]string{"branch", "tag", "push"}, s.Target) {
		return Invalid("Ruleset", "target", "invalid", "target must be branch, tag or push")
	}
	if !slices.Contains([]string{"active", "evaluate", "disabled"}, s.Enforcement) {
		return Invalid("Ruleset", "enforcement", "invalid", "enforcement must be active, evaluate or disabled")
	}
	for _, r := range s.Rules.V {
		if !slices.Contains(RuleTypes, r.Type) && !s.Classic {
			return Invalid("Ruleset", "rules", "invalid", "This instance has no rule of type %q.", r.Type)
		}
		if strings.HasSuffix(r.Type, "_pattern") {
			if r.Str("operator") == "regex" {
				if _, err := regexp.Compile(r.Str("pattern")); err != nil {
					return Invalid("Ruleset", "rules", "invalid", "The pattern isn't a valid expression: %v", err)
				}
			}
		}
	}
	return nil
}

// Rulesets lists the rulesets of a repository, with those of its owner when
// parents is set.
func (a *Service) Rulesets(ctx context.Context, r *Repo, parents bool) ([]*Ruleset, error) {
	if !parents {
		return db.Many[Ruleset](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
	}
	return db.Many[Ruleset](ctx, a.DB, "WHERE t.repo_id=? OR (t.repo_id=0 AND t.owner_id=?) ORDER BY t.repo_id, t.id", r.ID, r.OwnerID)
}

func (s *Ruleset) covers(r *Repo, ref string) bool {
	if s.Enforcement != "active" {
		return false
	}
	switch s.Target {
	case "branch":
		if !strings.HasPrefix(ref, "refs/heads/") {
			return false
		}
	case "tag":
		if !strings.HasPrefix(ref, "refs/tags/") {
			return false
		}
	}
	c := s.Conditions.V
	if s.RepoID == 0 {
		if c.RepoID != nil && !slices.Contains(c.RepoID.IDs, r.ID) {
			return false
		}
		if c.RepoName != nil && !c.RepoName.match(func(p string) bool { return p == "~ALL" || glob.Match(lower(p), r.Lower) }) {
			return false
		}
	}
	if s.Target == "push" || c.RefName == nil {
		return s.Target == "push" || s.RepoID == 0
	}
	return c.RefName.match(func(p string) bool {
		switch p {
		case "~ALL":
			return true
		case "~DEFAULT_BRANCH":
			return ref == "refs/heads/"+r.Branch
		}
		return glob.Match(p, ref)
	})
}

// rename changes a name that is written out, and says whether it was there.
func (c *CondNames) rename(from, to string) bool {
	found := false
	if c != nil {
		for _, l := range [][]string{c.Include, c.Exclude} {
			for i := range l {
				if l[i] == from {
					l[i], found = to, true
				}
			}
		}
	}
	return found
}

func (c *CondNames) match(f func(string) bool) bool {
	return slices.ContainsFunc(c.Include, f) && !slices.ContainsFunc(c.Exclude, f)
}

// RulesFor gives the rules in force for a ref.
func (a *Service) RulesFor(ctx context.Context, r *Repo, ref string) ([]ActiveRule, error) {
	sets, err := a.Rulesets(ctx, r, true)
	if err != nil {
		return nil, err
	}
	var out []ActiveRule
	for _, s := range sets {
		if s.covers(r, ref) {
			for _, x := range s.Rules.V {
				out = append(out, ActiveRule{x, s})
			}
		}
	}
	return out, nil
}

// Protected reports whether a branch has any rule.
func (a *Service) Protected(ctx context.Context, r *Repo, branch string) bool {
	l, _ := a.RulesFor(ctx, r, "refs/heads/"+branch)
	return len(l) > 0
}

// roleIDs are the numbers that the API uses for built-in roles.
var roleIDs = map[int64]Level{1: Read, 2: Maintain, 3: Triage, 4: Write, 5: Admin}

// Bypasses reports whether the viewer may pass a ruleset.
func (a *Service) Bypasses(ctx context.Context, r *Repo, s *Ruleset, viaPull bool) bool {
	v := From(ctx)
	for _, b := range s.Bypass.V {
		if b.Mode == "pull_request" && !viaPull {
			continue
		}
		switch b.ActorType {
		case "RepositoryRole":
			if v.User != nil && a.UserRole(ctx, v.User, r) >= roleIDs[b.ActorID] && roleIDs[b.ActorID] > 0 {
				return true
			}
		case "OrganizationAdmin":
			if m, err := a.Membership(ctx, r.OwnerID, v.ID()); err == nil && m.Role == "admin" && m.State == "active" || v.Is(r.OwnerID) {
				return true
			}
		case "Team":
			if a.InTeam(ctx, b.ActorID, v.ID()) {
				return true
			}
		case "Integration":
			if v.App != nil && v.App.ID == b.ActorID {
				return true
			}
		case "User":
			if v.Is(b.ActorID) {
				return true
			}
		case "DeployKey":
			if v.User == nil && v.SSH {
				return true
			}
		}
	}
	return false
}

func matchPattern(p Rule, s string) bool {
	pat, ok := p.Str("pattern"), false
	switch p.Str("operator") {
	case "starts_with":
		ok = strings.HasPrefix(s, pat)
	case "ends_with":
		ok = strings.HasSuffix(s, pat)
	case "contains":
		ok = strings.Contains(s, pat)
	case "regex":
		re, err := regexp.Compile(pat)
		ok = err == nil && re.MatchString(s)
	}
	return ok != p.Bool("negate")
}

// CheckUpdate decides whether the viewer may move a ref this way. g may see
// objects that aren't in the repository yet.
func (a *Service) CheckUpdate(ctx context.Context, r *Repo, g *git.Repo, u RefUpdate, via string) error {
	rules, err := a.RulesFor(ctx, r, u.Ref)
	if err != nil {
		return err
	}
	name := git.ShortRef(u.Ref)
	if u.Ref == "refs/heads/"+r.Branch && u.Deleted() {
		return Forbid("%s is the default branch, so it can't be deleted.", name)
	}
	if r.Settings.V.ImmutableTags && strings.HasPrefix(u.Ref, "refs/tags/") && !u.Created() {
		if a.DB.Has(ctx, "SELECT 1 FROM releases WHERE repo_id=? AND tag=? AND draft=0 AND immutable=1", r.ID, name) {
			return Forbid("%s belongs to an immutable release.", name)
		}
	}
	if len(rules) == 0 {
		return nil
	}
	var commits []*git.Commit
	loaded := false
	fresh := func() []*git.Commit {
		if !loaded && !u.Deleted() {
			loaded = true
			ids, err := g.Run(ctx, "rev-list", "--max-count=1000", u.New, "--not", "--all")
			if err == nil {
				commits, _ = g.Commits(strings.Fields(string(ids)))
			}
		}
		return commits
	}
	skip := map[int64]bool{}
	for _, x := range rules {
		if _, seen := skip[x.Set.ID]; !seen {
			skip[x.Set.ID] = a.Bypasses(ctx, r, x.Set, false)
		}
		if skip[x.Set.ID] {
			continue
		}
		deny := func(format string, args ...any) error {
			return Forbid("%s is protected by %q: %s", name, x.Set.Name, fmt.Sprintf(format, args...))
		}
		switch x.Type {
		case "creation":
			if u.Created() {
				return deny("it can't be created.")
			}
		case "deletion":
			if u.Deleted() {
				return deny("it can't be deleted.")
			}
		case "update":
			if !u.Created() && !u.Deleted() {
				return deny("it can't be changed.")
			}
		case "non_fast_forward":
			if !u.Created() && !u.Deleted() && !g.IsAncestor(ctx, u.Old, u.New) {
				return deny("force pushes aren't allowed.")
			}
		case "pull_request", "merge_queue":
			if !u.Created() && !u.Deleted() {
				return deny("changes have to be made through a pull request.")
			}
		case "required_linear_history":
			for _, c := range fresh() {
				if len(c.Parents) > 1 {
					return deny("merge commits aren't allowed, and %s is one.", c.ID[:10])
				}
			}
		case "required_signatures":
			for _, c := range fresh() {
				if !a.VerifyCommit(ctx, c).Verified {
					return deny("commits must have verified signatures, and %s doesn't.", c.ID[:10])
				}
			}
		case "required_status_checks":
			if u.Deleted() || u.Created() && x.Bool("do_not_enforce_on_create") {
				continue
			}
			if miss := a.missingChecks(ctx, r, x.Rule, u.New); len(miss) > 0 && !u.Created() {
				return deny("required checks haven't passed: %s.", strings.Join(miss, ", "))
			}
		case "restrict_pushes":
			if !u.Deleted() && !a.inActorList(ctx, x.Rule) {
				return deny("you aren't on the list of people who can push to it.")
			}
		case "commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern":
			for _, c := range fresh() {
				s := map[string]string{"commit_message_pattern": c.Message, "commit_author_email_pattern": c.Author.Email, "committer_email_pattern": c.Committer.Email}[x.Type]
				if !matchPattern(x.Rule, s) {
					return deny("%s of %s doesn't match the required pattern.", map[string]string{"commit_message_pattern": "the message", "commit_author_email_pattern": "the author address", "committer_email_pattern": "the committer address"}[x.Type], c.ID[:10])
				}
			}
		case "branch_name_pattern", "tag_name_pattern":
			if u.Created() && !matchPattern(x.Rule, name) {
				return deny("the name doesn't match the required pattern.")
			}
		case "file_path_restriction", "max_file_path_length", "file_extension_restriction", "max_file_size":
			for _, c := range fresh() {
				if len(c.Parents) > 1 {
					continue
				}
				files, err := g.Diff(ctx, c.Parent(), c.ID, git.DiffOptions{StatOnly: true})
				if err != nil {
					return err
				}
				for _, f := range files {
					if f.Status == "removed" {
						continue
					}
					bad := ""
					switch x.Type {
					case "file_path_restriction":
						if slices.ContainsFunc(x.List("restricted_file_paths"), func(p string) bool { return glob.Path(p, f.New) }) {
							bad = "is in a restricted path"
						}
					case "max_file_path_length":
						if n := x.Num("max_file_path_length"); n > 0 && int64(len(f.New)) > n {
							bad = "has a path that is too long"
						}
					case "file_extension_restriction":
						if slices.ContainsFunc(x.List("restricted_file_extensions"), func(e string) bool {
							return strings.TrimPrefix(e, "*") == path.Ext(f.New) || "."+e == path.Ext(f.New)
						}) {
							bad = "has a restricted extension"
						}
					case "max_file_size":
						if o, err := g.Stat(f.NewID); err == nil && o.Size > x.Num("max_file_size")<<20 {
							bad = "is too big"
						}
					}
					if bad != "" {
						return deny("%s %s.", f.New, bad)
					}
				}
			}
		}
	}
	return nil
}

func (a *Service) inActorList(ctx context.Context, x Rule) bool {
	v := From(ctx)
	if v.User != nil && slices.ContainsFunc(x.List("users"), func(s string) bool { return strings.EqualFold(s, v.User.Login) }) {
		return true
	}
	if v.App != nil && slices.Contains(x.List("apps"), v.App.Slug) {
		return true
	}
	ids, _ := x.Params["team_ids"].([]any)
	for _, id := range ids {
		if a.InTeam(ctx, num(id), v.ID()) {
			return true
		}
	}
	return false
}

// Check is the newest result of one name on a commit, from a status or a
// check run.
type Check struct {
	Name     string
	State    string // pending, success, failure, error, neutral, skipped, cancelled, ...
	Desc     string
	URL      string
	App      string
	AppID    int64
	Required bool
	Run      *CheckRun
	Status   *Status
}

// Passed, Pending and Failed sort the state.
func (c *Check) Passed() bool {
	return c.State == "success" || c.State == "neutral" || c.State == "skipped"
}
func (c *Check) Pending() bool {
	return c.State == "pending" || c.State == "queued" || c.State == "in_progress" || c.State == "waiting" || c.State == "requested" || c.State == "expected"
}
func (c *Check) Failed() bool { return !c.Passed() && !c.Pending() }

// Checks gives the newest result for each name on a commit.
func (a *Service) Checks(ctx context.Context, repoID int64, commit string) ([]*Check, error) {
	st, err := a.LatestStatuses(ctx, repoID, commit)
	if err != nil {
		return nil, err
	}
	runs, err := a.LatestCheckRuns(ctx, repoID, commit)
	if err != nil {
		return nil, err
	}
	var out []*Check
	for _, r := range runs {
		s := r.Conclusion
		if r.Status != "completed" {
			s = r.Status
		}
		out = append(out, &Check{Name: r.Name, State: s, Desc: r.Title, URL: r.DetailsURL, App: r.App, AppID: r.AppID, Run: r})
	}
	for _, s := range st {
		out = append(out, &Check{Name: s.Context, State: s.State, Desc: s.Desc, URL: s.TargetURL, Status: s})
	}
	slices.SortStableFunc(out, func(x, y *Check) int { return strings.Compare(lower(x.Name), lower(y.Name)) })
	return out, nil
}

// Rollup sums up checks: failure, pending, success, or empty without any.
func Rollup(l []*Check) string {
	s := ""
	for _, c := range l {
		switch {
		case c.Failed():
			return "failure"
		case c.Pending():
			s = "pending"
		case s == "":
			s = "success"
		}
	}
	return s
}

// RequiredChecks reads the names in a required_status_checks rule.
func RequiredChecks(x Rule) []string {
	var out []string
	l, _ := x.Params["required_status_checks"].([]any)
	for _, c := range l {
		if m, ok := c.(map[string]any); ok {
			if s, _ := m["context"].(string); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (a *Service) missingChecks(ctx context.Context, r *Repo, x Rule, commit string) []string {
	have, _ := a.Checks(ctx, r.ID, commit)
	var miss []string
	for _, n := range RequiredChecks(x) {
		if !slices.ContainsFunc(have, func(c *Check) bool { return c.Name == n && c.Passed() }) {
			miss = append(miss, n)
		}
	}
	return miss
}

// Classic branch protection. It is stored as a ruleset with one more rule of
// type "classic" that keeps the settings as they were sent.

// ClassicSettings mirrors the branch protection API.
type ClassicSettings struct {
	Checks *struct {
		Strict   bool     `json:"strict"`
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
			AppID   *int64 `json:"app_id"`
		} `json:"checks"`
	} `json:"required_status_checks"`
	EnforceAdmins bool            `json:"enforce_admins"`
	Reviews       *ClassicReviews `json:"required_pull_request_reviews"`
	Restrictions  *ActorList      `json:"restrictions"`
	Linear        bool            `json:"required_linear_history"`
	ForcePushes   bool            `json:"allow_force_pushes"`
	Deletions     bool            `json:"allow_deletions"`
	BlockCreate   bool            `json:"block_creations"`
	Conversation  bool            `json:"required_conversation_resolution"`
	Lock          bool            `json:"lock_branch"`
	ForkSync      bool            `json:"allow_fork_syncing"`
	Signatures    bool            `json:"required_signatures"`
}

// ClassicReviews is the review part of branch protection.
type ClassicReviews struct {
	DismissStale  bool       `json:"dismiss_stale_reviews"`
	CodeOwners    bool       `json:"require_code_owner_reviews"`
	Count         int64      `json:"required_approving_review_count"`
	LastPush      bool       `json:"require_last_push_approval"`
	Dismissal     *ActorList `json:"dismissal_restrictions,omitempty"`
	BypassAllowed *ActorList `json:"bypass_pull_request_allowances,omitempty"`
}

// ActorList names people, teams and apps.
type ActorList struct {
	Users []string `json:"users"`
	Teams []string `json:"teams"`
	Apps  []string `json:"apps"`
}

// ClassicFor finds the classic protection of exactly this branch name or
// pattern.
func (a *Service) ClassicFor(ctx context.Context, r *Repo, branch string) (*Ruleset, *ClassicSettings, error) {
	l, err := db.Many[Ruleset](ctx, a.DB, "WHERE t.repo_id=? AND t.classic=1 ORDER BY t.id", r.ID)
	if err != nil {
		return nil, nil, err
	}
	var hit *Ruleset
	for _, s := range l {
		if s.Name == branch {
			hit = s
			break
		}
		if hit == nil && s.covers(r, "refs/heads/"+branch) {
			hit = s
		}
	}
	if hit == nil {
		return nil, nil, &Err{Status: 404, Message: "Branch not protected"}
	}
	return hit, hit.ClassicSettings(), nil
}

// ClassicSettings reads the stored form back.
func (s *Ruleset) ClassicSettings() *ClassicSettings {
	c := &ClassicSettings{}
	for _, x := range s.Rules.V {
		if x.Type == "classic" {
			b, _ := json.Marshal(x.Params)
			json.Unmarshal(b, c)
		}
	}
	return c
}

// SetClassic protects a branch or a pattern.
func (a *Service) SetClassic(ctx context.Context, r *Repo, branch string, c *ClassicSettings) (*Ruleset, error) {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return nil, err
	}
	s, err := db.One[Ruleset](ctx, a.DB, "WHERE t.repo_id=? AND t.classic=1 AND t.name=?", r.ID, branch)
	if c == nil {
		if err != nil {
			if s, _, err = a.ClassicFor(ctx, r, branch); err != nil {
				return nil, err
			}
		}
		a.Audit(ctx, 0, r.ID, "protected_branch.destroy", map[string]any{"name": s.Name})
		_, err = a.DB.Exec(ctx, "DELETE FROM rulesets WHERE id=?", s.ID)
		return nil, err
	}
	if err != nil {
		s = &Ruleset{RepoID: r.ID, Name: branch, Target: "branch", Enforcement: "active", Classic: true, CreatedAt: db.Now()}
	}
	s.Conditions.V = Cond{RefName: &CondNames{Include: []string{"refs/heads/" + branch}, Exclude: []string{}}}
	var rules []Rule
	add := func(t string, p map[string]any) { rules = append(rules, Rule{t, p}) }
	if c.Checks != nil {
		l := []any{}
		seen := map[string]bool{}
		for _, x := range c.Checks.Checks {
			l, seen[x.Context] = append(l, map[string]any{"context": x.Context}), true
		}
		for _, x := range c.Checks.Contexts {
			if !seen[x] {
				l = append(l, map[string]any{"context": x})
			}
		}
		add("required_status_checks", map[string]any{"strict_required_status_checks_policy": c.Checks.Strict, "required_status_checks": l})
	}
	if c.Reviews != nil || c.Conversation {
		p := map[string]any{"required_review_thread_resolution": c.Conversation}
		if c.Reviews != nil {
			p["required_approving_review_count"], p["dismiss_stale_reviews_on_push"] = c.Reviews.Count, c.Reviews.DismissStale
			p["require_code_owner_review"], p["require_last_push_approval"] = c.Reviews.CodeOwners, c.Reviews.LastPush
		}
		if c.Reviews != nil {
			add("pull_request", p)
		} else {
			add("thread_resolution", p)
		}
	}
	if c.Restrictions != nil {
		ids := []any{}
		for _, t := range c.Restrictions.Teams {
			if x, err := db.One[Team](ctx, a.DB, "WHERE t.org_id=? AND t.slug=?", r.OwnerID, lower(t)); err == nil {
				ids = append(ids, x.ID)
			}
		}
		add("restrict_pushes", map[string]any{"users": anys(c.Restrictions.Users), "apps": anys(c.Restrictions.Apps), "team_ids": ids})
	}
	for _, x := range []struct {
		on bool
		t  string
	}{{c.Linear, "required_linear_history"}, {!c.ForcePushes, "non_fast_forward"}, {!c.Deletions, "deletion"}, {c.Lock, "update"}, {c.Signatures, "required_signatures"}, {c.BlockCreate, "creation"}} {
		if x.on {
			add(x.t, nil)
		}
	}
	add("classic", ToMap(c))
	s.Rules.V = rules
	s.Bypass.V = nil
	if !c.EnforceAdmins {
		s.Bypass.V = []Bypass{{5, "RepositoryRole", "always"}}
	}
	s.UpdatedAt = db.Now()
	a.Audit(ctx, 0, r.ID, "protected_branch.update", map[string]any{"name": branch})
	if s.ID == 0 {
		return s, db.Insert(ctx, a.DB, s)
	}
	return s, db.Save(ctx, a.DB, s)
}

func anys(l []string) []any {
	out := []any{}
	for _, s := range l {
		out = append(out, s)
	}
	return out
}

// SaveRuleset creates or changes a ruleset of a repository or organisation.
func (a *Service) SaveRuleset(ctx context.Context, s *Ruleset) error {
	if err := ValidateRuleset(s); err != nil {
		return err
	}
	s.UpdatedAt = db.Now()
	act := "edited"
	var err error
	if s.ID == 0 {
		act, s.CreatedAt = "created", s.UpdatedAt
		err = db.Insert(ctx, a.DB, s)
	} else {
		err = db.Save(ctx, a.DB, s)
	}
	a.Audit(ctx, s.OwnerID, s.RepoID, "repository_ruleset."+act, map[string]any{"name": s.Name})
	return err
}

// Owners is a parsed CODEOWNERS file.
type Owners struct {
	Path   string
	Lines  []OwnerLine
	Errors []OwnerError
}

// OwnerLine gives owners to a pattern.
type OwnerLine struct {
	Line    int
	Pattern string
	Owners  []string // @user, @org/team or an email address
}

// OwnerError is a line that can't be used.
type OwnerError struct {
	Line       int
	Source     string
	Kind       string
	Suggestion string
}

// ConfigDirs are the places where a repository keeps files for the host. The
// first one that has a file wins.
var ConfigDirs = []string{".forge/", ".github/", "", "docs/"}

// CodeOwners reads the owners file of a branch.
func (a *Service) CodeOwners(r *Repo, rev string) *Owners {
	g := a.Git(r)
	for _, d := range ConfigDirs {
		o, err := g.Blob(rev, d+"CODEOWNERS")
		if err != nil || o.Size > 3<<20 {
			continue
		}
		out := &Owners{Path: d + "CODEOWNERS"}
		for i, l := range strings.Split(string(o.Data), "\n") {
			l, _, _ = strings.Cut(l, " #")
			f := strings.Fields(l)
			if len(f) == 0 || strings.HasPrefix(f[0], "#") {
				continue
			}
			for _, w := range f[1:] {
				if !strings.Contains(w, "@") {
					out.Errors = append(out.Errors, OwnerError{i + 1, l, "Invalid owner", "Owners are @people, @organization/teams or email addresses."})
				}
			}
			out.Lines = append(out.Lines, OwnerLine{i + 1, strings.ReplaceAll(f[0], `\ `, " "), f[1:]})
		}
		return out
	}
	return nil
}

// For gives the owners of a path. The last matching line decides.
func (o *Owners) For(p string) []string {
	if o == nil {
		return nil
	}
	for i := len(o.Lines) - 1; i >= 0; i-- {
		if glob.Path(o.Lines[i].Pattern, p) {
			return o.Lines[i].Owners
		}
	}
	return nil
}

// resolveOwner turns an owner entry into a person or a team.
func (a *Service) resolveOwner(ctx context.Context, r *Repo, s string) (*User, *Team) {
	if n, ok := strings.CutPrefix(s, "@"); ok {
		if _, slug, isTeam := strings.Cut(n, "/"); isTeam {
			t, err := db.One[Team](ctx, a.DB, "WHERE t.org_id=? AND t.slug=?", r.OwnerID, lower(slug))
			if err != nil {
				return nil, nil
			}
			return nil, t
		}
		u, err := db.One[User](ctx, a.DB, "WHERE t.lower_login=?", lower(n))
		if err != nil {
			return nil, nil
		}
		return u, nil
	}
	return a.UserByEmail(ctx, s), nil
}
