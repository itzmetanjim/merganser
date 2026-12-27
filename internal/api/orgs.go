package api

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

// org registers an operation on an organisation. role is member, admin or
// empty for anyone.
func (a *API) org(method, pattern, role string, h func(c *Ctx, o *core.User) error) {
	a.handle(method, "/orgs/{org}"+pattern, func(c *Ctx) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		if role != "" {
			if err := c.S.NeedOrg(c.Ctx, o, role, method != "GET"); err != nil {
				return err
			}
		}
		return h(c, o)
	})
}

func (c *Ctx) fullOrg(o *core.User) M {
	x := c.r()
	m := x.Org(o).(M)
	p := o.Prefs.V
	n := func(q string) int64 { v, _ := c.S.DB.Int(c.Ctx, q, o.ID); return v }
	yes := func(b *bool) bool { return b == nil || *b }
	for k, v := range (M{"name": null(o.Name), "company": null(o.Company), "blog": null(o.Website), "location": null(o.Location), "email": null(o.Email), "twitter_username": nil, "is_verified": false, "has_organization_projects": c.S.Cfg.Components.Projects, "has_repository_projects": c.S.Cfg.Components.Projects,
		"public_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility='public'"), "public_gists": 0, "followers": n("SELECT COUNT(*) FROM follows WHERE target_id=?"), "following": 0, "html_url": x.Web("/%s", o.Login), "created_at": core.ISO(o.CreatedAt), "updated_at": core.ISO(o.UpdatedAt), "archived_at": nil, "type": "Organization"}) {
		m[k] = v
	}
	if c.S.NeedOrg(c.Ctx, o, "member", false) == nil {
		for k, v := range (M{"total_private_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility<>'public'"), "owned_private_repos": n("SELECT COUNT(*) FROM repos WHERE owner_id=? AND visibility<>'public'"), "private_gists": 0, "disk_usage": n("SELECT COALESCE(SUM(size),0)/1024 FROM repos WHERE owner_id=?"), "collaborators": 0, "billing_email": null(o.Email),
			"default_repository_permission": pick(p.DefaultPermission, "read"), "members_can_create_repositories": yes(p.MembersCreate), "two_factor_requirement_enabled": p.RequireTwoFactor, "members_allowed_repository_creation_type": map[bool]string{true: "all", false: "none"}[yes(p.MembersCreate)],
			"members_can_create_public_repositories": yes(p.MembersCreate) && yes(p.MembersPublic), "members_can_create_private_repositories": yes(p.MembersCreate), "members_can_create_internal_repositories": yes(p.MembersCreate), "members_can_create_pages": true, "members_can_create_public_pages": true, "members_can_create_private_pages": true,
			"members_can_fork_private_repositories": p.MembersFork, "web_commit_signoff_required": p.SignoffRequired, "plan": M{"name": "self-hosted", "space": 976562499, "private_repos": 999999, "filled_seats": n("SELECT COUNT(*) FROM org_members WHERE org_id=? AND state='active'"), "seats": 0}}) {
			m[k] = v
		}
	}
	return m
}

func (a *API) orgs() {
	if !a.S.Cfg.Components.Orgs {
		return
	}
	orgsOf := func(c *Ctx, u *core.User) error {
		l, err := c.S.Orgs(c.Ctx, u.ID)
		if err != nil {
			return err
		}
		return List(c, l, c.r().Org)
	}
	a.me("GET", "/user/orgs", "user", "", orgsOf)
	a.person("/orgs", orgsOf)
	a.org("GET", "", "", func(c *Ctx, o *core.User) error { return c.OK(c.fullOrg(o)) })
	// GitHub Enterprise Server makes organisations at this path.
	a.handle("POST", "/admin/organizations", func(c *Ctx) error {
		var b struct {
			Login, Admin string
			Name         string `json:"profile_name"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		o, err := c.S.CreateOrg(c.Ctx, b.Login, b.Name, "")
		if err != nil {
			return err
		}
		if b.Admin != "" && !strings.EqualFold(b.Admin, c.Viewer().User.Login) {
			u, err := c.S.UserByLogin(c.Ctx, b.Admin)
			if err != nil {
				return err
			}
			if _, err := c.S.SetMember(c.Ctx, o, u, "admin", c.Viewer().SiteAdmin()); err != nil {
				return err
			}
		}
		return c.JSON(201, c.r().Org(o))
	})
	// And it deletes accounts at this one.
	a.handle("DELETE", "/admin/users/{username}", func(c *Ctx) error {
		if c.Viewer().User == nil {
			return core.ErrLogin
		}
		if !c.Viewer().SiteAdmin() {
			return core.ErrNotFound
		}
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil || u.IsOrg() || !strings.EqualFold(u.Login, c.P["username"]) { // an old name isn't enough here
			return core.ErrNotFound
		}
		if c.Viewer().Is(u.ID) {
			return core.Forbid("You can't delete your own account here. Another administrator can, or you do it in your settings.")
		}
		if err := c.S.DeleteUser(c.Ctx, u); err != nil {
			return err
		}
		return c.None()
	})
	a.org("PATCH", "", "admin", func(c *Ctx, o *core.User) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		for k, to := range map[string]*string{"name": &o.Name, "company": &o.Company, "email": &o.Email, "location": &o.Location, "description": &o.Bio, "blog": &o.Website, "default_repository_permission": &o.Prefs.V.DefaultPermission} {
			if v, ok := m[k]; ok {
				*to, _ = v.(string)
			}
		}
		if s := o.Prefs.V.DefaultPermission; s != "" && s != "none" {
			l, ok := core.ParseLevel(s)
			if !ok {
				return core.Invalid("Organization", "default_repository_permission", "invalid", "default_repository_permission must be read, write, admin or none")
			}
			o.Prefs.V.DefaultPermission = l.String()
		}
		for k, to := range map[string]**bool{"members_can_create_repositories": &o.Prefs.V.MembersCreate, "members_can_create_public_repositories": &o.Prefs.V.MembersPublic} {
			if v, ok := m[k].(bool); ok {
				*to = &v
			}
		}
		if v, ok := m["members_can_fork_private_repositories"].(bool); ok {
			o.Prefs.V.MembersFork = v
		}
		if v, ok := m["web_commit_signoff_required"].(bool); ok {
			o.Prefs.V.SignoffRequired = v
		}
		if err := c.S.SaveUser(c.Ctx, o, "name", "company", "email", "location", "bio", "website", "prefs"); err != nil {
			return err
		}
		c.S.Audit(c.Ctx, o.ID, 0, "org.update", nil)
		return c.OK(c.fullOrg(o))
	})
	a.org("DELETE", "", "admin", func(c *Ctx, o *core.User) error {
		if err := c.S.DeleteOrg(c.Ctx, o); err != nil {
			return err
		}
		return c.JSON(202, M{})
	})

	// Members.
	members := func(c *Ctx, o *core.User, all bool, role string) error {
		l, err := c.S.Members(c.Ctx, o, role, all)
		if err != nil {
			return err
		}
		if c.Q("filter") == "2fa_disabled" {
			if err := c.S.NeedOrg(c.Ctx, o, "admin", false); err != nil {
				return err
			}
			l = slices.DeleteFunc(l, func(u *core.User) bool { return u.TOTP != "" })
		}
		return List(c, l, c.r().User)
	}
	a.org("GET", "/members", "", func(c *Ctx, o *core.User) error {
		return members(c, o, c.S.NeedOrg(c.Ctx, o, "member", false) == nil, c.Q("role"))
	})
	a.org("GET", "/public_members", "", func(c *Ctx, o *core.User) error { return members(c, o, false, "") })
	user := func(h func(c *Ctx, o, u *core.User) error) func(c *Ctx, o *core.User) error {
		return func(c *Ctx, o *core.User) error {
			u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
			if err != nil {
				return err
			}
			return h(c, o, u)
		}
	}
	a.org("GET", "/members/{username}", "", user(func(c *Ctx, o, u *core.User) error {
		if c.S.NeedOrg(c.Ctx, o, "member", false) != nil {
			c.W.Header().Set("Location", c.r().API("/orgs/%s/public_members/%s", o.Login, u.Login))
			c.W.WriteHeader(302)
			return nil
		}
		if !c.S.IsMember(c.Ctx, o.ID, u.ID) {
			return core.ErrNotFound
		}
		return c.None()
	}))
	a.org("GET", "/public_members/{username}", "", user(func(c *Ctx, o, u *core.User) error {
		if m, err := c.S.Membership(c.Ctx, o.ID, u.ID); err != nil || m.State != "active" || !m.Public {
			return core.ErrNotFound
		}
		return c.None()
	}))
	for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
		a.org(m, "/public_members/{username}", "member", user(func(c *Ctx, o, u *core.User) error {
			if !c.Viewer().Is(u.ID) {
				return core.Forbid("Only %s can change this.", u.Login)
			}
			x, err := c.S.Membership(c.Ctx, o.ID, u.ID)
			if err != nil {
				return core.ErrNotFound
			}
			x.Public = on
			if err := db.Save(c.Ctx, c.S.DB, x, "public"); err != nil {
				return err
			}
			return c.None()
		}))
	}
	remove := user(func(c *Ctx, o, u *core.User) error {
		if err := c.S.RemoveMember(c.Ctx, o, u); err != nil {
			return err
		}
		return c.None()
	})
	a.org("DELETE", "/members/{username}", "", remove)
	a.org("DELETE", "/memberships/{username}", "", remove)
	ship := func(c *Ctx, o, u *core.User, m *core.OrgMember) M {
		x := c.r()
		return M{"url": x.API("/orgs/%s/memberships/%s", o.Login, u.Login), "state": m.State, "role": m.Role, "organization_url": x.API("/orgs/%s", o.Login), "organization": x.Org(o), "user": x.User(u), "permissions": M{"can_create_repository": m.State == "active"}, "direct_membership": true, "enterprise_teams_providing_indirect_membership": []any{}}
	}
	a.org("GET", "/memberships/{username}", "member", user(func(c *Ctx, o, u *core.User) error {
		m, err := c.S.Membership(c.Ctx, o.ID, u.ID)
		if err != nil {
			return core.ErrNotFound
		}
		return c.OK(ship(c, o, u, m))
	}))
	a.org("PUT", "/memberships/{username}", "admin", user(func(c *Ctx, o, u *core.User) error {
		var b struct{ Role string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		m, err := c.S.SetMember(c.Ctx, o, u, b.Role, false)
		if err != nil {
			return err
		}
		return c.OK(ship(c, o, u, m))
	}))
	a.me("GET", "/user/memberships/orgs", "read:org", "members", func(c *Ctx, u *core.User) error {
		q, args := "WHERE t.user_id=?", []any{u.ID}
		if s := c.Q("state"); s != "" {
			q += " AND t.state=?"
			args = append(args, s)
		}
		l, err := db.Many[core.OrgMember](c.Ctx, c.S.DB, q+" ORDER BY t.id", args...)
		if err != nil {
			return err
		}
		return List(c, l, func(m *core.OrgMember) any { return ship(c, c.S.UserByID(c.Ctx, m.OrgID), u, m) })
	})
	a.me("GET", "/user/memberships/orgs/{org}", "read:org", "members", func(c *Ctx, u *core.User) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		m, err := c.S.Membership(c.Ctx, o.ID, u.ID)
		if err != nil {
			return core.ErrNotFound
		}
		return c.OK(ship(c, o, u, m))
	})
	a.me("PATCH", "/user/memberships/orgs/{org}", "write:org", "members", func(c *Ctx, u *core.User) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		m, err := c.S.AnswerInvite(c.Ctx, o, true)
		if err != nil {
			return err
		}
		return c.OK(ship(c, o, u, m))
	})

	// Invitations.
	invite := func(c *Ctx, o *core.User, m *core.OrgMember) any {
		u := c.S.UserByID(c.Ctx, m.UserID)
		x := c.r()
		n, _ := c.S.DB.Int(c.Ctx, "SELECT COUNT(*) FROM team_members WHERE user_id=? AND team_id IN (SELECT id FROM teams WHERE org_id=?)", u.ID, o.ID)
		return M{"id": m.ID, "node_id": node.ID("OI", m.ID), "login": u.Login, "email": nil, "role": map[string]string{"admin": "admin", "member": "direct_member"}[m.Role], "created_at": core.ISO(m.CreatedAt), "failed_at": nil, "failed_reason": nil, "inviter": x.UserID(m.InvitedBy), "team_count": n, "invitation_teams_url": x.API("/organizations/%d/invitations/%d/teams", o.ID, m.ID), "invitation_source": "member"}
	}
	a.org("GET", "/invitations", "admin", func(c *Ctx, o *core.User) error {
		l, err := db.Many[core.OrgMember](c.Ctx, c.S.DB, "WHERE t.org_id=? AND t.state='pending' ORDER BY t.id", o.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(m *core.OrgMember) any { return invite(c, o, m) })
	})
	a.org("GET", "/failed_invitations", "admin", func(c *Ctx, o *core.User) error { return c.OK([]any{}) })
	a.org("POST", "/invitations", "admin", func(c *Ctx, o *core.User) error {
		var b struct {
			ID    int64 `json:"invitee_id"`
			Email string
			Role  string
			Teams []int64 `json:"team_ids"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		var u *core.User
		if b.Email != "" {
			if u = c.S.UserByEmail(c.Ctx, b.Email); u == nil {
				return core.Invalid("OrganizationInvitation", "email", "invalid", "Nobody here has the address %s. Invite them to the instance first.", b.Email)
			}
		} else {
			var err error
			if u, err = db.ByID[core.User](c.Ctx, c.S.DB, b.ID); err != nil {
				return core.Invalid("OrganizationInvitation", "invitee_id", "invalid", "There is no such account.")
			}
		}
		if c.S.IsMember(c.Ctx, o.ID, u.ID) {
			return core.Bad(422, "Invitee is already a part of this organization")
		}
		m, err := c.S.SetMember(c.Ctx, o, u, b.Role, false)
		if err != nil {
			return err
		}
		for _, id := range b.Teams {
			t, err := db.ByID[core.Team](c.Ctx, c.S.DB, id)
			if err != nil || t.OrgID != o.ID {
				return core.Invalid("OrganizationInvitation", "team_ids", "invalid", "There is no team %d.", id)
			}
			if err := c.S.SetTeamMember(c.Ctx, o, t, u, "member"); err != nil {
				return err
			}
		}
		return c.JSON(201, invite(c, o, m))
	})
	pending := func(h func(c *Ctx, o *core.User, m *core.OrgMember) error) func(c *Ctx, o *core.User) error {
		return func(c *Ctx, o *core.User) error {
			m, err := db.ByID[core.OrgMember](c.Ctx, c.S.DB, c.Int("invitation_id"))
			if err != nil || m.OrgID != o.ID || m.State != "pending" {
				return core.ErrNotFound
			}
			return h(c, o, m)
		}
	}
	a.org("DELETE", "/invitations/{invitation_id}", "admin", pending(func(c *Ctx, o *core.User, m *core.OrgMember) error {
		if err := c.S.RemoveMember(c.Ctx, o, c.S.UserByID(c.Ctx, m.UserID)); err != nil {
			return err
		}
		return c.None()
	}))
	a.org("GET", "/invitations/{invitation_id}/teams", "admin", pending(func(c *Ctx, o *core.User, m *core.OrgMember) error {
		l, err := db.Many[core.Team](c.Ctx, c.S.DB, "WHERE t.org_id=? AND t.id IN (SELECT team_id FROM team_members WHERE user_id=?)", o.ID, m.UserID)
		if err != nil {
			return err
		}
		return List(c, l, func(t *core.Team) any { return c.r().Team(o, t) })
	}))

	// People who work on a repository without being members.
	a.org("GET", "/outside_collaborators", "admin", func(c *Ctx, o *core.User) error {
		return c.people("WHERE t.id IN (SELECT user_id FROM collaborators WHERE repo_id IN (SELECT id FROM repos WHERE owner_id=?)) AND t.id NOT IN (SELECT user_id FROM org_members WHERE org_id=? AND state='active')", o.ID, o.ID)
	})
	a.org("DELETE", "/outside_collaborators/{username}", "admin", user(func(c *Ctx, o, u *core.User) error {
		if c.S.IsMember(c.Ctx, o.ID, u.ID) {
			return core.Bad(422, "You cannot specify an organization member to remove as an outside collaborator.")
		}
		l, err := db.Many[core.Repo](c.Ctx, c.S.DB, "WHERE t.owner_id=? AND t.id IN (SELECT repo_id FROM collaborators WHERE user_id=?)", o.ID, u.ID)
		if err != nil {
			return err
		}
		for _, r := range l {
			r.Owner = o
			if err := c.S.RemoveCollaborator(c.Ctx, r, u); err != nil {
				return err
			}
		}
		return c.None()
	}))
	a.org("PUT", "/outside_collaborators/{username}", "admin", user(func(c *Ctx, o, u *core.User) error {
		// What the teams of the person could reach stays reachable.
		l, _, err := c.S.Repos(c.Ctx, core.RepoFilter{Owner: o.ID, Per: 1000})
		if err != nil {
			return err
		}
		keep := map[*core.Repo]core.Level{}
		for _, r := range l {
			if lv := c.S.UserRole(c.Ctx, u, r); lv > core.None && (r.Private() || lv > core.Read) {
				keep[r] = lv
			}
		}
		if err := c.S.RemoveMember(c.Ctx, o, u); err != nil {
			return err
		}
		for r, lv := range keep {
			if _, err := c.S.DB.Exec(c.Ctx, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,?) ON CONFLICT (repo_id,user_id) DO NOTHING", r.ID, u.ID, lv.String()); err != nil {
				return err
			}
		}
		return c.JSON(202, M{})
	}))

	// Issue types and fields.
	a.ownerTypes("/orgs/{org}", func(c *Ctx, w bool) (*core.User, error) {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return nil, err
		}
		return o, c.S.NeedOrg(c.Ctx, o, map[bool]string{true: "admin", false: "member"}[w], w)
	})

	// Custom properties.
	prop := func(p *core.Property) any {
		m := M{"property_name": p.Name, "value_type": p.ValueType, "required": p.Required, "default_value": null(p.Default), "description": null(p.Desc), "allowed_values": nil, "values_editable_by": pick(p.EditedBy, "org_actors"), "source_type": "organization"}
		if p.Allowed.V != nil {
			m["allowed_values"] = p.Allowed.V
		}
		if p.ValueType == "multi_select" && p.Default != "" {
			m["default_value"] = strings.Split(p.Default, ",")
		}
		return m
	}
	type propBody struct {
		Name     string   `json:"property_name"`
		Type     string   `json:"value_type"`
		Required bool     `json:"required"`
		Default  any      `json:"default_value"`
		Desc     string   `json:"description"`
		Allowed  []string `json:"allowed_values"`
		Editable string   `json:"values_editable_by"`
	}
	saveProp := func(c *Ctx, o *core.User, b propBody) (*core.Property, error) {
		p, err := db.One[core.Property](c.Ctx, c.S.DB, "WHERE t.org_id=? AND t.name=?", o.ID, b.Name)
		if err != nil {
			p = &core.Property{OrgID: o.ID, Name: b.Name}
		}
		p.ValueType, p.Required, p.Desc, p.EditedBy = b.Type, b.Required, b.Desc, b.Editable
		p.Allowed.V = b.Allowed
		switch d := b.Default.(type) {
		case string:
			p.Default = d
		case []any:
			p.Default = strings.Join(names(d, ""), ",")
		case nil:
			p.Default = ""
		}
		return p, c.S.SaveProperty(c.Ctx, o, p)
	}
	a.org("GET", "/properties/schema", "member", func(c *Ctx, o *core.User) error {
		l, err := c.S.Properties(c.Ctx, o.ID)
		if err != nil {
			return err
		}
		return c.OK(list(l, prop))
	})
	a.org("PATCH", "/properties/schema", "admin", func(c *Ctx, o *core.User) error {
		var b struct{ Properties []propBody }
		if err := c.Decode(&b); err != nil {
			return err
		}
		out := []any{}
		for _, x := range b.Properties {
			p, err := saveProp(c, o, x)
			if err != nil {
				return err
			}
			out = append(out, prop(p))
		}
		return c.OK(out)
	})
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		a.org(m, "/properties/schema/{custom_property_name}", map[bool]string{true: "member", false: "admin"}[m == "GET"], func(c *Ctx, o *core.User) error {
			name := c.P["custom_property_name"]
			if m == "PUT" {
				var b propBody
				if err := c.Decode(&b); err != nil {
					return err
				}
				b.Name = name
				p, err := saveProp(c, o, b)
				if err != nil {
					return err
				}
				return c.OK(prop(p))
			}
			p, err := db.One[core.Property](c.Ctx, c.S.DB, "WHERE t.org_id=? AND t.name=?", o.ID, name)
			if err != nil {
				return core.ErrNotFound
			}
			if m == "GET" {
				return c.OK(prop(p))
			}
			if err := c.S.DeleteProperty(c.Ctx, o, p); err != nil {
				return err
			}
			return c.None()
		})
	}
	a.org("GET", "/properties/values", "member", func(c *Ctx, o *core.User) error {
		page, per := c.Page()
		l, n, err := c.S.Repos(c.Ctx, core.RepoFilter{Owner: o.ID, Page: page, Per: per, Text: c.Q("repository_query")})
		if err != nil {
			return err
		}
		return Paged(c, l, n, func(r *core.Repo) any {
			v := []any{}
			for k, x := range r.Properties.V {
				v = append(v, M{"property_name": k, "value": x})
			}
			return M{"repository_id": r.ID, "repository_name": r.Name, "repository_full_name": r.Full(), "properties": v}
		})
	})
	a.org("PATCH", "/properties/values", "admin", func(c *Ctx, o *core.User) error {
		var b struct {
			Repos      []string `json:"repository_names"`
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
		for _, n := range b.Repos {
			r, err := c.S.FindRepo(c.Ctx, o.Login, n)
			if err != nil {
				return err
			}
			if err := c.S.SetProperties(c.Ctx, r, m); err != nil {
				return err
			}
		}
		return c.None()
	})

	// Rulesets for all repositories.
	a.org("GET", "/rulesets", "admin", func(c *Ctx, o *core.User) error {
		l, err := db.Many[core.Ruleset](c.Ctx, c.S.DB, "WHERE t.owner_id=? AND t.repo_id=0 ORDER BY t.id", o.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(s *core.Ruleset) any { return c.ruleset(nil, s, false) })
	})
	a.org("POST", "/rulesets", "admin", func(c *Ctx, o *core.User) error {
		s := &core.Ruleset{OwnerID: o.ID}
		if err := c.readRuleset(s); err != nil {
			return err
		}
		if err := c.S.SaveRuleset(c.Ctx, s); err != nil {
			return err
		}
		return c.JSON(201, c.ruleset(nil, s, true))
	})
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		a.org(m, "/rulesets/{ruleset_id}", "admin", func(c *Ctx, o *core.User) error {
			s, err := db.ByID[core.Ruleset](c.Ctx, c.S.DB, c.Int("ruleset_id"))
			if err != nil || s.OwnerID != o.ID || s.RepoID != 0 {
				return core.ErrNotFound
			}
			switch m {
			case "DELETE":
				c.S.DB.Exec(c.Ctx, "DELETE FROM rulesets WHERE id=?", s.ID)
				c.S.Audit(c.Ctx, o.ID, 0, "org_ruleset.destroy", M{"name": s.Name})
				return c.None()
			case "PUT":
				if err := c.readRuleset(s); err != nil {
					return err
				}
				if err := c.S.SaveRuleset(c.Ctx, s); err != nil {
					return err
				}
			}
			return c.OK(c.ruleset(nil, s, true))
		})
	}

	// The audit log, with its phrase filter reduced to action, actor and repo.
	a.org("GET", "/audit-log", "admin", func(c *Ctx, o *core.User) error {
		q, args := "WHERE (t.org_id=? OR t.repo_id IN (SELECT id FROM repos WHERE owner_id=?))", []any{o.ID, o.ID}
		for _, w := range strings.Fields(c.Q("phrase")) {
			k, v, _ := strings.Cut(w, ":")
			switch k {
			case "action":
				q += " AND t.action LIKE ?"
				args = append(args, strings.TrimSuffix(v, "*")+"%")
			case "actor":
				u, err := c.S.UserByLogin(c.Ctx, v)
				if err != nil {
					return c.OK([]any{})
				}
				q += " AND t.actor_id=?"
				args = append(args, u.ID)
			case "repo":
				_, n, _ := strings.Cut(v, "/")
				r, err := c.S.FindRepo(c.Ctx, o.Login, n)
				if err != nil {
					return c.OK([]any{})
				}
				q += " AND t.repo_id=?"
				args = append(args, r.ID)
			}
		}
		dir := map[bool]string{true: "ASC", false: "DESC"}[c.Q("order") == "asc"]
		l, err := db.Many[core.Audit](c.Ctx, c.S.DB, q+" ORDER BY t.id "+dir+" LIMIT 5000", args...)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Audit) any {
			m := M{"@timestamp": x.CreatedAt * 1000, "_document_id": node.ID("AUD", x.ID), "action": x.Action, "created_at": x.CreatedAt * 1000, "org": o.Login, "org_id": o.ID, "actor_ip": null(x.IP)}
			if u := c.S.UserByID(c.Ctx, x.ActorID); x.ActorID != 0 && u != nil {
				m["actor"], m["actor_id"] = u.Login, u.ID
				if x.Actor != "" {
					m["actor"] = x.Actor
				}
			}
			if r, err := c.S.RepoByID(c.Ctx, x.RepoID); x.RepoID != 0 && err == nil {
				m["repo"], m["repo_id"] = r.Full(), r.ID
			}
			if len(x.Data.V) > 0 {
				m["data"] = x.Data.V
				for k, v := range x.Data.V {
					if _, ok := m[k]; !ok {
						m[k] = v
					}
				}
			}
			return m
		})
	})
	a.teams()
}

// ownerTypes serves the issue types and fields of an owner.
func (a *API) ownerTypes(base string, who func(c *Ctx, w bool) (*core.User, error)) {
	reg := func(method, path string, h func(c *Ctx, o *core.User) error) {
		a.handle(method, base+path, func(c *Ctx) error {
			o, err := who(c, method != "GET")
			if err != nil {
				return err
			}
			return h(c, o)
		})
	}
	reg("GET", "/issue-types", func(c *Ctx, o *core.User) error {
		l, err := c.S.IssueTypes(c.Ctx, o.ID)
		if err != nil {
			return err
		}
		return c.OK(list(l, c.r().IssueType))
	})
	type typeBody struct {
		Name, Description, Color *string
		Enabled                  *bool `json:"is_enabled"`
	}
	save := func(c *Ctx, o *core.User, t *core.IssueType) error {
		var b typeBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Name != nil {
			t.Name = strings.TrimSpace(*b.Name)
		}
		if b.Description != nil {
			t.Desc = *b.Description
		}
		if b.Color != nil {
			t.Color = *b.Color
		}
		if b.Enabled != nil {
			t.Enabled = *b.Enabled
		}
		if t.Name == "" {
			return core.Invalid("IssueType", "name", "missing_field", "An issue type needs a name.")
		}
		if t.Color != "" && !slices.Contains([]string{"gray", "blue", "green", "yellow", "orange", "red", "pink", "purple"}, t.Color) {
			return core.Invalid("IssueType", "color", "invalid", "color must be gray, blue, green, yellow, orange, red, pink or purple")
		}
		if c.S.DB.Has(c.Ctx, "SELECT 1 FROM issue_types WHERE owner_id=? AND LOWER(name)=LOWER(?) AND id<>?", o.ID, t.Name, t.ID) {
			return core.Invalid("IssueType", "name", "already_exists", "There is already a type called %s.", t.Name)
		}
		t.UpdatedAt = db.Now()
		if t.ID == 0 {
			t.OwnerID, t.CreatedAt = o.ID, db.Now()
			if n, _ := c.S.DB.Int(c.Ctx, "SELECT COUNT(*) FROM issue_types WHERE owner_id=?", o.ID); n >= 25 {
				return core.Bad(422, "An owner can have 25 issue types.")
			}
			if err := db.Insert(c.Ctx, c.S.DB, t); err != nil {
				return err
			}
		} else if err := db.Save(c.Ctx, c.S.DB, t); err != nil {
			return err
		}
		return c.OK(c.r().IssueType(t))
	}
	reg("POST", "/issue-types", func(c *Ctx, o *core.User) error { return save(c, o, &core.IssueType{Enabled: true}) })
	one := func(c *Ctx, o *core.User) (*core.IssueType, error) {
		t, err := db.ByID[core.IssueType](c.Ctx, c.S.DB, c.Int("issue_type_id"))
		if err != nil || t.OwnerID != o.ID {
			return nil, core.ErrNotFound
		}
		return t, nil
	}
	reg("PUT", "/issue-types/{issue_type_id}", func(c *Ctx, o *core.User) error {
		t, err := one(c, o)
		if err != nil {
			return err
		}
		return save(c, o, t)
	})
	reg("DELETE", "/issue-types/{issue_type_id}", func(c *Ctx, o *core.User) error {
		t, err := one(c, o)
		if err != nil {
			return err
		}
		c.S.DB.Exec(c.Ctx, "UPDATE issues SET type_id=0 WHERE type_id=?", t.ID)
		c.S.DB.Exec(c.Ctx, "DELETE FROM issue_types WHERE id=?", t.ID)
		return c.None()
	})

	field := func(f *core.IssueField) any {
		m := M{"id": f.ID, "node_id": node.ID("IF", f.ID), "name": f.Name, "description": null(f.Desc), "data_type": f.DataType, "visibility": pick(f.Visibility, "organization_members_only"), "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.UpdatedAt)}
		if f.DataType == "single_select" {
			opts := []any{}
			for n, o := range f.Options.V {
				opts = append(opts, M{"id": n + 1, "name": o.Name, "description": null(o.Desc), "color": strings.ToLower(pick(o.Color, "gray")), "priority": n + 1, "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.UpdatedAt)})
			}
			m["options"] = opts
		}
		return m
	}
	saveField := func(c *Ctx, o *core.User, f *core.IssueField, code int) error {
		var b struct {
			Name, Description *string
			Type              string `json:"data_type"`
			Visibility        string
			Options           []struct {
				Name, Color, Description string
			}
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Name != nil {
			f.Name = strings.TrimSpace(*b.Name)
		}
		if b.Description != nil {
			f.Desc = *b.Description
		}
		if b.Visibility != "" {
			f.Visibility = b.Visibility
		}
		if f.ID == 0 {
			f.DataType = b.Type
		}
		if b.Options != nil {
			f.Options.V = nil
			for _, x := range b.Options {
				f.Options.V = append(f.Options.V, core.Option{ID: core.RandHex(4), Name: x.Name, Color: x.Color, Desc: x.Description})
			}
		}
		switch {
		case f.Name == "":
			return core.Invalid("IssueField", "name", "missing_field", "A field needs a name.")
		case !slices.Contains([]string{"text", "date", "single_select", "number"}, f.DataType):
			return core.Invalid("IssueField", "data_type", "invalid", "data_type must be text, date, single_select or number")
		case f.DataType == "single_select" && len(f.Options.V) == 0:
			return core.Invalid("IssueField", "options", "missing_field", "A single_select field needs options.")
		}
		f.UpdatedAt = db.Now()
		if f.ID == 0 {
			f.OwnerID, f.CreatedAt = o.ID, db.Now()
			if err := db.Insert(c.Ctx, c.S.DB, f); err != nil {
				return err
			}
		} else if err := db.Save(c.Ctx, c.S.DB, f); err != nil {
			return err
		}
		return c.JSON(code, field(f))
	}
	reg("GET", "/issue-fields", func(c *Ctx, o *core.User) error {
		l, err := db.Many[core.IssueField](c.Ctx, c.S.DB, "WHERE t.owner_id=? ORDER BY t.id", o.ID)
		if err != nil {
			return err
		}
		return List(c, l, field)
	})
	reg("POST", "/issue-fields", func(c *Ctx, o *core.User) error { return saveField(c, o, &core.IssueField{}, 200) })
	for _, m := range []string{"PATCH", "DELETE"} {
		reg(m, "/issue-fields/{issue_field_id}", func(c *Ctx, o *core.User) error {
			f, err := db.ByID[core.IssueField](c.Ctx, c.S.DB, c.Int("issue_field_id"))
			if err != nil || f.OwnerID != o.ID {
				return core.ErrNotFound
			}
			if m == "PATCH" {
				return saveField(c, o, f, 200)
			}
			c.S.DB.Exec(c.Ctx, "DELETE FROM issue_field_values WHERE field_id=?", f.ID)
			c.S.DB.Exec(c.Ctx, "DELETE FROM issue_fields WHERE id=?", f.ID)
			return c.None()
		})
	}
}

// teams serves teams at both of their addresses: by name below the
// organisation, and by ID.
func (a *API) teams() {
	team := func(method, path string, h func(c *Ctx, o *core.User, t *core.Team) error) {
		a.org(method, "/teams/{team_slug}"+path, "", func(c *Ctx, o *core.User) error {
			t, err := c.S.Team(c.Ctx, o, c.P["team_slug"])
			if err != nil {
				return err
			}
			return h(c, o, t)
		})
		byID := func(c *Ctx) error {
			t, err := db.ByID[core.Team](c.Ctx, c.S.DB, c.Int("team_id"))
			if err != nil {
				return core.ErrNotFound
			}
			o := c.S.UserByID(c.Ctx, t.OrgID)
			if t, err = c.S.Team(c.Ctx, o, t.Slug); err != nil {
				return err
			}
			return h(c, o, t)
		}
		a.handle(method, "/teams/{team_id}"+path, byID)
		a.handle(method, "/organizations/{org_id}/team/{team_id}"+path, byID)
	}
	full := func(c *Ctx, o *core.User, t *core.Team) M {
		m := c.r().Team(o, t)
		us, _ := c.S.TeamMembers(c.Ctx, t, "")
		_, rs, _ := c.S.TeamRepos(c.Ctx, t)
		m["members_count"], m["repos_count"] = len(us), len(rs)
		m["organization"], m["created_at"], m["updated_at"] = c.fullOrg(o), core.ISO(t.CreatedAt), core.ISO(t.UpdatedAt)
		return m
	}
	a.org("GET", "/teams", "member", func(c *Ctx, o *core.User) error {
		l, err := c.S.Teams(c.Ctx, o)
		if err != nil {
			return err
		}
		return List(c, l, func(t *core.Team) any { return c.r().Team(o, t) })
	})
	a.me("GET", "/user/teams", "read:org", "members", func(c *Ctx, u *core.User) error {
		l, err := db.Many[core.Team](c.Ctx, c.S.DB, "WHERE t.id IN (SELECT team_id FROM team_members WHERE user_id=?) ORDER BY t.id", u.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(t *core.Team) any { return full(c, c.S.UserByID(c.Ctx, t.OrgID), t) })
	})
	type body struct {
		Name, Description, Privacy, Permission *string
		Notify                                 string `json:"notification_setting"`
		Parent                                 *int64 `json:"parent_team_id"`
		Maintainers                            []string
		Repos                                  []string `json:"repo_names"`
	}
	fill := func(c *Ctx, o *core.User, t *core.Team, b *body) error {
		if b.Name != nil {
			t.Name = *b.Name
		}
		if b.Description != nil {
			t.Description = *b.Description
		}
		if b.Privacy != nil {
			t.Privacy = *b.Privacy
		}
		if b.Permission != nil {
			t.Permission = *b.Permission
		}
		if b.Notify != "" {
			t.Notify = b.Notify == "notifications_enabled"
		}
		if m, _ := c.Map(); m != nil {
			if v, ok := m["parent_team_id"]; ok && v == nil {
				t.ParentID = 0
			}
		}
		if b.Parent != nil {
			p, err := db.ByID[core.Team](c.Ctx, c.S.DB, *b.Parent)
			if err != nil || p.OrgID != o.ID {
				return core.Invalid("Team", "parent_team_id", "invalid", "There is no such parent team.")
			}
			t.ParentID = p.ID
		}
		return nil
	}
	a.org("POST", "/teams", "member", func(c *Ctx, o *core.User) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		t := &core.Team{Privacy: "secret", Permission: "read", Notify: true}
		if err := fill(c, o, t, &b); err != nil {
			return err
		}
		if err := c.S.CreateTeam(c.Ctx, o, t); err != nil {
			return err
		}
		for _, l := range b.Maintainers {
			u, err := c.S.UserByLogin(c.Ctx, l)
			if err != nil {
				return err
			}
			if err := c.S.SetTeamMember(c.Ctx, o, t, u, "maintainer"); err != nil {
				return err
			}
		}
		lv, _ := core.ParseLevel(t.Permission)
		for _, n := range b.Repos {
			_, name, _ := strings.Cut(n, "/")
			r, err := c.S.FindRepo(c.Ctx, o.Login, name)
			if err != nil {
				return err
			}
			if err := c.S.SetTeamRepo(c.Ctx, o, t, r, lv); err != nil {
				return err
			}
		}
		return c.JSON(201, full(c, o, t))
	})
	team("GET", "", func(c *Ctx, o *core.User, t *core.Team) error { return c.OK(full(c, o, t)) })
	team("PATCH", "", func(c *Ctx, o *core.User, t *core.Team) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := fill(c, o, t, &b); err != nil {
			return err
		}
		if err := c.S.SaveTeam(c.Ctx, o, t); err != nil {
			return err
		}
		return c.OK(full(c, o, t))
	})
	team("DELETE", "", func(c *Ctx, o *core.User, t *core.Team) error {
		if err := c.S.DeleteTeam(c.Ctx, o, t); err != nil {
			return err
		}
		return c.None()
	})
	team("GET", "/teams", func(c *Ctx, o *core.User, t *core.Team) error {
		l, err := c.S.Teams(c.Ctx, o)
		if err != nil {
			return err
		}
		return List(c, slices.DeleteFunc(l, func(x *core.Team) bool { return x.ParentID != t.ID }), func(x *core.Team) any { return c.r().Team(o, x) })
	})
	team("GET", "/members", func(c *Ctx, o *core.User, t *core.Team) error {
		l, err := c.S.TeamMembers(c.Ctx, t, c.Q("role"))
		if err != nil {
			return err
		}
		return List(c, slices.DeleteFunc(l, func(u *core.User) bool { return !c.S.IsMember(c.Ctx, o.ID, u.ID) }), c.r().User)
	})
	team("GET", "/invitations", func(c *Ctx, o *core.User, t *core.Team) error {
		l, err := db.Many[core.OrgMember](c.Ctx, c.S.DB, "WHERE t.org_id=? AND t.state='pending' AND t.user_id IN (SELECT user_id FROM team_members WHERE team_id=?)", o.ID, t.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(m *core.OrgMember) any {
			return M{"id": m.ID, "node_id": node.ID("OI", m.ID), "login": c.S.UserByID(c.Ctx, m.UserID).Login, "email": nil, "role": "direct_member", "created_at": core.ISO(m.CreatedAt), "inviter": c.r().UserID(m.InvitedBy), "team_count": 1, "invitation_teams_url": c.r().API("/organizations/%d/invitations/%d/teams", o.ID, m.ID)}
		})
	})
	member := func(c *Ctx, o *core.User, t *core.Team) (*core.User, M, error) {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return nil, nil, err
		}
		role, _ := db.Vals[string](c.Ctx, c.S.DB, "SELECT role FROM team_members WHERE team_id=? AND user_id=?", t.ID, u.ID)
		if len(role) == 0 {
			if !c.S.InTeam(c.Ctx, t.ID, u.ID) {
				return u, nil, nil
			}
			role = []string{"member"}
		}
		state := "active"
		if !c.S.IsMember(c.Ctx, o.ID, u.ID) {
			state = "pending"
		}
		return u, M{"url": c.r().API("/organizations/%d/team/%d/memberships/%s", o.ID, t.ID, u.Login), "role": role[0], "state": state}, nil
	}
	team("GET", "/memberships/{username}", func(c *Ctx, o *core.User, t *core.Team) error {
		_, m, err := member(c, o, t)
		if err != nil {
			return err
		}
		if m == nil {
			return core.ErrNotFound
		}
		return c.OK(m)
	})
	team("GET", "/members/{username}", func(c *Ctx, o *core.User, t *core.Team) error {
		if _, m, err := member(c, o, t); err != nil || m == nil {
			return core.ErrNotFound
		}
		return c.None()
	})
	set := func(c *Ctx, o *core.User, t *core.Team, role string) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return err
		}
		return c.S.SetTeamMember(c.Ctx, o, t, u, role)
	}
	team("PUT", "/memberships/{username}", func(c *Ctx, o *core.User, t *core.Team) error {
		var b struct{ Role string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := set(c, o, t, b.Role); err != nil {
			return err
		}
		_, m, err := member(c, o, t)
		if err != nil {
			return err
		}
		return c.OK(m)
	})
	team("PUT", "/members/{username}", func(c *Ctx, o *core.User, t *core.Team) error {
		if err := set(c, o, t, "member"); err != nil {
			return err
		}
		return c.None()
	})
	for _, p := range []string{"/memberships/{username}", "/members/{username}"} {
		team("DELETE", p, func(c *Ctx, o *core.User, t *core.Team) error {
			u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
			if err != nil {
				return err
			}
			if err := c.S.RemoveTeamMember(c.Ctx, o, t, u); err != nil {
				return err
			}
			return c.None()
		})
	}
	withPerms := func(c *Ctx, r *core.Repo, l core.Level) M {
		m := c.r().Repo(r)
		m["permissions"], m["role_name"] = Permissions(l), l.String()
		return m
	}
	team("GET", "/repos", func(c *Ctx, o *core.User, t *core.Team) error {
		l, perms, err := c.S.TeamRepos(c.Ctx, t)
		if err != nil {
			return err
		}
		return List(c, l, func(r *core.Repo) any { return withPerms(c, r, perms[r.ID]) })
	})
	team("GET", "/repos/{owner}/{repo}", func(c *Ctx, o *core.User, t *core.Team) error {
		r, err := c.S.FindRepo(c.Ctx, c.P["owner"], c.P["repo"])
		if err != nil {
			return err
		}
		_, perms, err := c.S.TeamRepos(c.Ctx, t)
		if err != nil || perms[r.ID] == core.None {
			return core.ErrNotFound
		}
		if c.Accepts("repository") {
			return c.OK(withPerms(c, r, perms[r.ID]))
		}
		return c.None()
	})
	for _, m := range []string{"PUT", "DELETE"} {
		team(m, "/repos/{owner}/{repo}", func(c *Ctx, o *core.User, t *core.Team) error {
			r, err := c.S.FindRepo(c.Ctx, c.P["owner"], c.P["repo"])
			if err != nil {
				return err
			}
			l := core.None
			if m == "PUT" {
				var b struct{ Permission string }
				if err := c.Decode(&b); err != nil {
					return err
				}
				var ok bool
				if l, ok = core.ParseLevel(pick(b.Permission, t.Permission)); !ok || l == core.None {
					return core.Invalid("Team", "permission", "invalid", "permission must be pull, triage, push, maintain or admin")
				}
			}
			if err := c.S.SetTeamRepo(c.Ctx, o, t, r, l); err != nil {
				return err
			}
			return c.None()
		})
	}
}

var _ = fmt.Sprint
var _ = strconv.Itoa
