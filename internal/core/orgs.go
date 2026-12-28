package core

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/itzmetanjim/merganser/internal/db"
)

// CreateOrg makes an organisation owned by the viewer.
func (a *Service) CreateOrg(ctx context.Context, login, name, email string) (*User, error) {
	if !a.Cfg.Components.Orgs {
		return nil, ErrNotFound
	}
	u, err := NeedScope(ctx, "admin:org", "organization_administration", true)
	if err != nil {
		return nil, err
	}
	if !a.Cfg.Accounts.CreateOrgs && !u.Admin {
		return nil, Forbid("Only administrators make organizations here.")
	}
	if err := a.CheckLogin(ctx, login); err != nil {
		return nil, err
	}
	if err := fits("Organization", fit{"name", name, 255}); err != nil {
		return nil, err
	}
	o := &User{Login: login, Lower: lower(login), Kind: KindOrg, Name: name, Email: email, Status: "active", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a.DB, o); err != nil {
			return err
		}
		for _, t := range [][3]string{{"Task", "A specific piece of work", "yellow"}, {"Bug", "An unexpected problem or behavior", "red"}, {"Feature", "A request, idea, or new functionality", "blue"}} {
			db.Insert(ctx, a.DB, &IssueType{OwnerID: o.ID, Name: t[0], Desc: t[1], Color: t[2], Enabled: true, CreatedAt: db.Now(), UpdatedAt: db.Now()})
		}
		a.Audit(ctx, o.ID, 0, "org.create", nil)
		return db.Insert(ctx, a.DB, &OrgMember{OrgID: o.ID, UserID: u.ID, Role: "admin", State: "active", CreatedAt: db.Now()})
	})
	return o, err
}

// Org finds an organisation by name.
func (a *Service) Org(ctx context.Context, login string) (*User, error) {
	if !a.Cfg.Components.Orgs {
		return nil, ErrNotFound
	}
	o, err := a.UserByLogin(ctx, login)
	if err != nil {
		return nil, err
	}
	if !o.IsOrg() {
		return nil, ErrNotFound
	}
	return o, nil
}

// Membership gives how a person belongs to an organisation.
func (a *Service) Membership(ctx context.Context, orgID, userID int64) (*OrgMember, error) {
	return db.One[OrgMember](ctx, a.DB, "WHERE t.org_id=? AND t.user_id=?", orgID, userID)
}

// Members lists active members. Without the right to see private ones, only
// those who chose to be public are listed.
func (a *Service) Members(ctx context.Context, org *User, role string, all bool) ([]*User, error) {
	q, args := "JOIN org_members m ON m.user_id=t.id WHERE m.org_id=? AND m.state='active'", []any{org.ID}
	if role == "admin" || role == "member" {
		q += " AND m.role=?"
		args = append(args, role)
	}
	if !all {
		q += " AND m.public=1"
	}
	return db.Many[User](ctx, a.DB, q+" ORDER BY t.lower_login", args...)
}

// Orgs lists the organisations of a person. Private memberships show only to
// people who are allowed to know.
func (a *Service) Orgs(ctx context.Context, userID int64) ([]*User, error) {
	q := "JOIN org_members m ON m.org_id=t.id WHERE m.user_id=? AND m.state='active'"
	args := []any{userID}
	if v := From(ctx); !v.Is(userID) && !v.SiteAdmin() {
		q += " AND (m.public=1 OR m.org_id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active'))"
		args = append(args, v.ID())
	}
	return db.Many[User](ctx, a.DB, q+" ORDER BY t.lower_login", args...)
}

// SetMember adds a person or changes their role. New people get an invitation
// unless direct is set.
func (a *Service) SetMember(ctx context.Context, org, u *User, role string, direct bool) (*OrgMember, error) {
	if u.Remote() {
		return nil, errFar
	}
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return nil, err
	}
	switch role {
	case "", "member", "direct_member":
		role = "member"
	case "admin", "owner":
		role = "admin"
	default:
		return nil, Invalid("OrganizationMember", "role", "invalid", "role must be admin or member")
	}
	if u.Kind != KindUser {
		return nil, Invalid("OrganizationMember", "user", "invalid", "Only people can be members.")
	}
	m, err := a.Membership(ctx, org.ID, u.ID)
	if err == db.ErrNotFound {
		m = &OrgMember{OrgID: org.ID, UserID: u.ID, Role: role, State: "pending", InvitedBy: From(ctx).ID(), CreatedAt: db.Now()}
		if direct || u.ID == From(ctx).ID() {
			m.State = "active"
		}
		if err := db.Insert(ctx, a.DB, m); err != nil {
			return nil, err
		}
		a.Audit(ctx, org.ID, 0, "org.invite_member", map[string]any{"user": u.Login, "role": role})
		if m.State == "pending" {
			as := map[string]string{"admin": "an owner", "member": "a member"}[role]
			a.SendLetter(ctx, a.address(ctx, u), "You're invited to "+org.Login, &Letter{Title: "Join " + org.Login, Hello: u.Display(),
				Text:   []string{a.actor(ctx).Login + " invited you to be " + as + " of the organization " + org.Login + "."},
				Button: "Accept or decline", URL: a.Cfg.Instance.URL + "/orgs/" + org.Login + "/invitation"})
		} else {
			a.Emit(ctx, &Event{Name: "organization", Action: "member_added", Org: org, User: u, Sender: From(ctx).User})
		}
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if m.Role == "admin" && role != "admin" {
		if err := a.otherOwner(ctx, org, u.ID); err != nil {
			return nil, err
		}
	}
	m.Role = role
	a.Audit(ctx, org.ID, 0, "org.update_member", map[string]any{"user": u.Login, "role": role})
	return m, db.Save(ctx, a.DB, m, "role")
}

func (a *Service) otherOwner(ctx context.Context, org *User, userID int64) error {
	if !a.DB.Has(ctx, "SELECT 1 FROM org_members WHERE org_id=? AND user_id<>? AND role='admin' AND state='active'", org.ID, userID) {
		return Forbid("%s needs at least one owner.", org.Login)
	}
	return nil
}

// AnswerInvite accepts or declines an invitation of the viewer.
func (a *Service) AnswerInvite(ctx context.Context, org *User, accept bool) (*OrgMember, error) {
	u, err := NeedUser(ctx)
	if err != nil {
		return nil, err
	}
	m, err := a.Membership(ctx, org.ID, u.ID)
	if err != nil || m.State != "pending" {
		return m, notFound(db.ErrNotFound)
	}
	if !accept {
		_, err := a.DB.Exec(ctx, "DELETE FROM org_members WHERE id=?", m.ID)
		return m, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	m.State = "active"
	if err := db.Save(ctx, a.DB, m, "state"); err != nil {
		return nil, err
	}
	a.Audit(ctx, org.ID, 0, "org.add_member", map[string]any{"user": u.Login})
	a.Emit(ctx, &Event{Name: "organization", Action: "member_added", Org: org, User: u, Sender: u})
	return m, nil
}

// RemoveMember takes a person out of an organisation and its teams.
func (a *Service) RemoveMember(ctx context.Context, org, u *User) error {
	if !From(ctx).Is(u.ID) {
		if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
			return err
		}
	}
	m, err := a.Membership(ctx, org.ID, u.ID)
	if err != nil {
		return notFound(err)
	}
	if m.Role == "admin" {
		if err := a.otherOwner(ctx, org, u.ID); err != nil {
			return err
		}
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM team_members WHERE user_id=? AND team_id IN (SELECT id FROM teams WHERE org_id=?)", u.ID, org.ID)
		a.DB.Exec(ctx, "DELETE FROM org_members WHERE id=?", m.ID)
		a.Audit(ctx, org.ID, 0, "org.remove_member", map[string]any{"user": u.Login})
		a.Emit(ctx, &Event{Name: "organization", Action: "member_removed", Org: org, User: u, Sender: From(ctx).User})
		return nil
	})
}

// DeleteOrg removes an organisation with everything in it.
func (a *Service) DeleteOrg(ctx context.Context, org *User) error {
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return err
	}
	repos, err := db.Many[Repo](ctx, a.DB, "WHERE t.owner_id=?", org.ID)
	if err != nil {
		return err
	}
	for _, r := range repos {
		if err := a.DeleteRepo(ctx, r); err != nil {
			return err
		}
	}
	if err := a.dropOwned(ctx, org.ID); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []string{
			"DELETE FROM team_members WHERE team_id IN (SELECT id FROM teams WHERE org_id=?)",
			"DELETE FROM team_repos WHERE team_id IN (SELECT id FROM teams WHERE org_id=?)",
			"DELETE FROM teams WHERE org_id=?", "DELETE FROM org_members WHERE org_id=?", "DELETE FROM hooks WHERE org_id=?",
			"DELETE FROM properties WHERE org_id=?", "DELETE FROM invites WHERE org_id=? AND used_by=0", "DELETE FROM redirects WHERE kind='user' AND target_id=?",
			"DELETE FROM follows WHERE target_id=?", "DELETE FROM blocks WHERE user_id=?", "DELETE FROM users WHERE id=?"} {
			if _, err := a.DB.Exec(ctx, q, org.ID); err != nil {
				return err
			}
		}
		a.Audit(ctx, org.ID, 0, "org.delete", map[string]any{"login": org.Login})
		a.users.Delete(org.ID)
		return nil
	})
}

var reSlug = regexp.MustCompile(`[^\pL\pN_]+`)

// Slug makes a name fit for an address. Marks on Latin letters go; letters of
// other scripts stay, since nothing would be left of some names.
func Slug(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) && r < 0x370 {
			return -1
		}
		return r
	}, norm.NFD.String(lower(s)))
	return strings.Trim(reSlug.ReplaceAllString(norm.NFC.String(s), "-"), "-")
}

// placeTeam checks who may see a team against the teams above and below it:
// what is secret stands alone.
func (a *Service) placeTeam(ctx context.Context, org *User, t *Team) error {
	if t.Privacy == "" {
		t.Privacy = "secret"
		if t.ParentID != 0 {
			t.Privacy = "closed"
		}
	}
	if t.Privacy != "secret" && t.Privacy != "closed" {
		return Invalid("Team", "privacy", "invalid", "A team is secret or closed, which is visible to every member.")
	}
	if t.ParentID != 0 {
		over, err := db.ByID[Team](ctx, a.DB, t.ParentID)
		if err != nil || over.OrgID != org.ID || !a.seesTeam(ctx, org, over) {
			return Invalid("Team", "parent_team_id", "invalid", "There is no such parent team.")
		}
		if t.Privacy == "secret" {
			return Invalid("Team", "privacy", "invalid", "A secret team can't have a parent team. Make it visible, or pick no parent team.")
		}
		if over.Privacy == "secret" {
			return Invalid("Team", "parent_team_id", "invalid", "%s is secret, so it can't have teams below it. Make it visible first.", over.Name)
		}
	}
	if t.Privacy == "secret" && t.ID != 0 && a.DB.Has(ctx, "SELECT 1 FROM teams WHERE parent_id=?", t.ID) {
		return Invalid("Team", "privacy", "invalid", "A team with teams below it can't be secret.")
	}
	return nil
}

// CreateTeam makes a team.
func (a *Service) CreateTeam(ctx context.Context, org *User, t *Team) error {
	if err := a.NeedOrg(ctx, org, "member", true); err != nil {
		return err
	}
	t.OrgID, t.Slug, t.CreatedAt, t.UpdatedAt = org.ID, Slug(t.Name), db.Now(), db.Now()
	if t.Slug == "" {
		return Invalid("Team", "name", "missing_field", "A team needs a name.")
	}
	if err := fits("Team", fit{"name", t.Name, 255}, fit{"description", t.Description, 1000}); err != nil {
		return err
	}
	if err := a.placeTeam(ctx, org, t); err != nil {
		return err
	}
	if l, ok := ParseLevel(t.Permission); !ok || l == None {
		t.Permission = "read"
	} else {
		t.Permission = l.String()
	}
	if a.DB.Has(ctx, "SELECT 1 FROM teams WHERE org_id=? AND slug=?", org.ID, t.Slug) {
		return Invalid("Team", "name", "already_exists", "Name must be unique for this org")
	}
	if err := db.Insert(ctx, a.DB, t); err != nil {
		return err
	}
	if v := From(ctx); v.User != nil {
		a.DB.Exec(ctx, "INSERT INTO team_members (team_id,user_id,role) VALUES (?,?,'maintainer')", t.ID, v.User.ID)
	}
	a.Audit(ctx, org.ID, 0, "team.create", map[string]any{"team": t.Slug})
	a.Emit(ctx, &Event{Name: "team", Action: "created", Org: org, Team: t, Sender: From(ctx).User})
	return nil
}

// Team finds a team by its address name. Secret teams exist only for members
// and owners.
func (a *Service) Team(ctx context.Context, org *User, slug string) (*Team, error) {
	t, err := db.One[Team](ctx, a.DB, "WHERE t.org_id=? AND t.slug=?", org.ID, lower(slug))
	if err != nil {
		return nil, notFound(err)
	}
	if !a.seesTeam(ctx, org, t) {
		return nil, ErrNotFound
	}
	return t, nil
}

func (a *Service) seesTeam(ctx context.Context, org *User, t *Team) bool {
	v := From(ctx)
	if v.Install != nil && v.Install.OwnerID == org.ID || v.SiteAdmin() {
		return true
	}
	m, err := a.Membership(ctx, org.ID, v.ID())
	if err != nil || m.State != "active" {
		return false
	}
	return m.Role == "admin" || t.Privacy == "closed" || a.InTeam(ctx, t.ID, v.ID())
}

// Teams lists the teams that the viewer can see.
func (a *Service) Teams(ctx context.Context, org *User) ([]*Team, error) {
	l, err := db.Many[Team](ctx, a.DB, "WHERE t.org_id=? ORDER BY t.slug", org.ID)
	return slices.DeleteFunc(l, func(t *Team) bool { return !a.seesTeam(ctx, org, t) }), err
}

// InTeam reports membership of a team or one of its child teams.
func (a *Service) InTeam(ctx context.Context, teamID, userID int64) bool {
	for _, id := range a.teamTree(ctx, teamID) {
		if a.DB.Has(ctx, "SELECT 1 FROM team_members WHERE team_id=? AND user_id=?", id, userID) {
			return true
		}
	}
	return false
}

// teamTree is a team with all teams below it.
func (a *Service) teamTree(ctx context.Context, id int64) []int64 {
	out := []int64{id}
	for i := 0; i < len(out) && len(out) < 1000; i++ {
		kids, _ := db.Vals[int64](ctx, a.DB, "SELECT id FROM teams WHERE parent_id=?", out[i])
		out = append(out, kids...)
	}
	return out
}

// userTeamIDs lists the teams of a person, with every team above them, since
// what a parent may do, its children may too.
func (a *Service) userTeamIDs(ctx context.Context, orgID, userID int64) []int64 {
	ids, _ := db.Vals[int64](ctx, a.DB, "SELECT tm.team_id FROM team_members tm JOIN teams t ON t.id=tm.team_id WHERE tm.user_id=? AND t.org_id=?", userID, orgID)
	if len(ids) == 0 {
		return nil
	}
	parents, _ := a.DB.Pairs(ctx, "SELECT id, parent_id FROM teams WHERE org_id=?", orgID)
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		for id != 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
			id = parents[id]
		}
	}
	return out
}

// TeamMembers lists the people in a team and the teams below it.
func (a *Service) TeamMembers(ctx context.Context, t *Team, role string) ([]*User, error) {
	q, args := "WHERE t.id IN (SELECT user_id FROM team_members WHERE team_id IN (?)", []any{a.teamTree(ctx, t.ID)}
	if role == "maintainer" || role == "member" {
		q += " AND role=?"
		args = append(args, role)
	}
	return db.Many[User](ctx, a.DB, q+") ORDER BY t.lower_login", args...)
}

func (a *Service) needTeam(ctx context.Context, org *User, t *Team) error {
	if a.DB.Has(ctx, "SELECT 1 FROM team_members WHERE team_id=? AND user_id=? AND role='maintainer'", t.ID, From(ctx).ID()) {
		return a.NeedOrg(ctx, org, "member", true)
	}
	return a.NeedOrg(ctx, org, "admin", true)
}

// SetTeamMember adds a person to a team or changes their role in it.
func (a *Service) SetTeamMember(ctx context.Context, org *User, t *Team, u *User, role string) error {
	if u.Remote() {
		return errFar
	}
	if err := a.needTeam(ctx, org, t); err != nil {
		return err
	}
	if role != "maintainer" {
		role = "member"
	}
	if !a.IsMember(ctx, org.ID, u.ID) {
		if _, err := a.SetMember(ctx, org, u, "member", false); err != nil {
			return err
		}
	}
	_, err := a.DB.Exec(ctx, "INSERT INTO team_members (team_id,user_id,role) VALUES (?,?,?) ON CONFLICT (team_id,user_id) DO UPDATE SET role=excluded.role", t.ID, u.ID, role)
	a.Audit(ctx, org.ID, 0, "team.add_member", map[string]any{"team": t.Slug, "user": u.Login})
	a.Emit(ctx, &Event{Name: "membership", Action: "added", Org: org, Team: t, User: u, Sender: From(ctx).User})
	return err
}

// RemoveTeamMember takes a person out of a team.
func (a *Service) RemoveTeamMember(ctx context.Context, org *User, t *Team, u *User) error {
	if !From(ctx).Is(u.ID) {
		if err := a.needTeam(ctx, org, t); err != nil {
			return err
		}
	}
	n, err := a.DB.Exec(ctx, "DELETE FROM team_members WHERE team_id=? AND user_id=?", t.ID, u.ID)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	a.Audit(ctx, org.ID, 0, "team.remove_member", map[string]any{"team": t.Slug, "user": u.Login})
	a.Emit(ctx, &Event{Name: "membership", Action: "removed", Org: org, Team: t, User: u, Sender: From(ctx).User})
	return err
}

// SetTeamRepo gives a team access to a repository. None takes it away.
func (a *Service) SetTeamRepo(ctx context.Context, org *User, t *Team, r *Repo, l Level) error {
	if r.OwnerID != org.ID {
		return Invalid("Team", "repository", "invalid", "The repository belongs to another account.")
	}
	if a.Need(ctx, r, Admin, "administration") != nil {
		if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
			return err
		}
	}
	defer From(ctx).Forget()
	if l == None {
		_, err := a.DB.Exec(ctx, "DELETE FROM team_repos WHERE team_id=? AND repo_id=?", t.ID, r.ID)
		a.Audit(ctx, org.ID, r.ID, "team.remove_repository", map[string]any{"team": t.Slug})
		return err
	}
	_, err := a.DB.Exec(ctx, "INSERT INTO team_repos (team_id,repo_id,permission) VALUES (?,?,?) ON CONFLICT (team_id,repo_id) DO UPDATE SET permission=excluded.permission", t.ID, r.ID, l.String())
	a.Audit(ctx, org.ID, r.ID, "team.add_repository", map[string]any{"team": t.Slug, "permission": l.String()})
	return err
}

// TeamRepos lists the repositories of a team with the permission on each.
func (a *Service) TeamRepos(ctx context.Context, t *Team) ([]*Repo, map[int64]Level, error) {
	perms := map[int64]Level{}
	for id := t.ID; id != 0; {
		a.DB.Rows(ctx, "SELECT repo_id, permission FROM team_repos WHERE team_id=?", []any{id}, func(scan func(...any) error) error {
			var rid int64
			var p string
			if err := scan(&rid, &p); err != nil {
				return err
			}
			l, _ := ParseLevel(p)
			perms[rid] = max(perms[rid], l)
			return nil
		})
		id, _ = a.DB.Int(ctx, "SELECT parent_id FROM teams WHERE id=?", id)
	}
	ids := make([]int64, 0, len(perms))
	for id := range perms {
		ids = append(ids, id)
	}
	vis, args := a.VisibleRepos(ctx)
	repos, err := db.Many[Repo](ctx, a.DB, "WHERE t.id IN (?) AND "+vis+" ORDER BY t.lower_name", append([]any{ids}, args...)...)
	a.attachOwners(ctx, repos)
	return repos, perms, err
}

// DeleteTeam removes a team. Its child teams move up.
func (a *Service) DeleteTeam(ctx context.Context, org *User, t *Team) error {
	if err := a.needTeam(ctx, org, t); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "UPDATE teams SET parent_id=? WHERE parent_id=?", t.ParentID, t.ID)
		a.DB.Exec(ctx, "DELETE FROM team_members WHERE team_id=?", t.ID)
		a.DB.Exec(ctx, "DELETE FROM team_repos WHERE team_id=?", t.ID)
		a.DB.Exec(ctx, "DELETE FROM review_requests WHERE team_id=?", t.ID)
		_, err := a.DB.Exec(ctx, "DELETE FROM teams WHERE id=?", t.ID)
		a.Audit(ctx, org.ID, 0, "team.delete", map[string]any{"team": t.Slug})
		a.Emit(ctx, &Event{Name: "team", Action: "deleted", Org: org, Team: t, Sender: From(ctx).User})
		return err
	})
}

// SaveTeam writes changes of a team.
func (a *Service) SaveTeam(ctx context.Context, org *User, t *Team) error {
	if err := a.needTeam(ctx, org, t); err != nil {
		return err
	}
	slug := Slug(t.Name)
	if was, err := db.ByID[Team](ctx, a.DB, t.ID); err == nil && was.Name == t.Name {
		slug = was.Slug
	}
	if slug == "" {
		return Invalid("Team", "name", "missing_field", "A team needs a name.")
	}
	if err := fits("Team", fit{"name", t.Name, 255}, fit{"description", t.Description, 1000}); err != nil {
		return err
	}
	if slug != t.Slug && a.DB.Has(ctx, "SELECT 1 FROM teams WHERE org_id=? AND slug=? AND id<>?", org.ID, slug, t.ID) {
		return Invalid("Team", "name", "already_exists", "Name must be unique for this org")
	}
	if err := a.placeTeam(ctx, org, t); err != nil {
		return err
	}
	if t.ParentID != 0 && slices.Contains(a.teamTree(ctx, t.ID), t.ParentID) {
		return Invalid("Team", "parent_team_id", "invalid", "A team can't be below itself.")
	}
	t.Slug, t.UpdatedAt = slug, db.Now()
	a.Audit(ctx, org.ID, 0, "team.edit", map[string]any{"team": t.Slug})
	a.Emit(ctx, &Event{Name: "team", Action: "edited", Org: org, Team: t, Sender: From(ctx).User})
	return db.Save(ctx, a.DB, t)
}
