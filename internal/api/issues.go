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

// issue registers an operation on an issue or pull request.
func (a *API) issue(method, pattern string, h func(c *Ctx, r *core.Repo, i *core.Issue) error) {
	a.repo(method, "/issues/{issue_number}"+pattern, core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		i, err := c.S.IssueByNumber(c.Ctx, r, c.Int("issue_number"))
		if err != nil {
			if i, to, e := c.S.MovedIssue(c.Ctx, r, c.Int("issue_number")); e == nil {
				return c.moved(strings.Replace(c.self(), c.r().API("/repos/%s/issues/%d", r.Full(), c.Int("issue_number")), c.r().API("/repos/%s/issues/%d", to.Full(), i.Number), 1))
			}
			return err
		}
		perm := "issues"
		if i.IsPull {
			perm = "pull_requests"
			if c.S.Need(c.Ctx, r, core.Read, "issues") == nil {
				perm = "issues"
			}
		} else if !c.S.IssuesOn(r) {
			return core.Bad(410, "Issues are disabled for this repo")
		}
		if err := c.S.Need(c.Ctx, r, core.Read, perm); err != nil {
			return err
		}
		return h(c, r, i)
	})
}

// names reads labels or people from a body that is a list, an object with a
// list, or a list of objects.
func names(v any, key string) []string {
	if m, ok := v.(M); ok {
		v = m[key]
	}
	out := []string{}
	switch l := v.(type) {
	case string:
		out = append(out, l)
	case []any:
		for _, x := range l {
			switch y := x.(type) {
			case string:
				out = append(out, y)
			case M:
				if s, ok := y["name"].(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func (c *Ctx) anyBody() (any, error) {
	var v any
	err := c.Decode(&v)
	return v, err
}

func (c *Ctx) comments(r *core.Repo, number func(*core.Comment) int64, l []*core.Comment) error {
	ids := []int64{}
	page, per := c.Page()
	for _, x := range l[min(len(l), (page-1)*per):min(len(l), page*per)] {
		ids = append(ids, x.ID)
	}
	rc, _ := c.S.ReactionCounts(c.Ctx, "comment", ids...)
	return List(c, l, func(x *core.Comment) any { return c.r().Comment(r, number(x), x, rc[x.ID]) })
}

func (a *API) issues() {
	// Lists across repositories.
	across := func(c *Ctx, scope func(f *core.IssueFilter)) error {
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return err
		}
		page, per := c.Page()
		f := core.IssueFilter{State: pick(c.Q("state"), "open"), Sort: c.Q("sort"), Asc: c.Q("direction") == "asc", Page: page, Per: per, Since: core.ParseTime(c.Q("since"))}
		if l := c.Q("labels"); l != "" {
			f.Labels = strings.Split(l, ",")
		}
		switch pick(c.Q("filter"), "assigned") {
		case "assigned":
			f.Assignee = u.ID
		case "created":
			f.Author = u.ID
		case "mentioned":
			f.Mentioned = u.ID
		case "subscribed":
			f.Where, f.Args = "t.id IN (SELECT subject_id FROM subscriptions WHERE kind='issue' AND user_id=? AND ignored=0)", []any{u.ID}
		}
		scope(&f)
		l, n, err := c.S.Issues(c.Ctx, f)
		if err != nil {
			return err
		}
		c.link(page, per, n)
		return c.OK(c.r().Issues(l, nil, true))
	}
	a.handle("GET", "/issues", func(c *Ctx) error { return across(c, func(*core.IssueFilter) {}) })
	a.handle("GET", "/user/issues", func(c *Ctx) error { return across(c, func(*core.IssueFilter) {}) })
	a.handle("GET", "/orgs/{org}/issues", func(c *Ctx) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		return across(c, func(f *core.IssueFilter) {
			w := "t.repo_id IN (SELECT id FROM repos WHERE owner_id=" + strconv.FormatInt(o.ID, 10) + ")"
			if f.Where != "" {
				w = f.Where + " AND " + w
			}
			f.Where = w
		})
	})

	a.repo("GET", "/issues", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		if !c.S.IssuesOn(r) && !c.S.PullsOn(r) {
			return core.Bad(410, "Issues are disabled for this repo")
		}
		page, per := c.Page()
		f := core.IssueFilter{Repo: r.ID, State: pick(c.Q("state"), "open"), Sort: c.Q("sort"), Asc: c.Q("direction") == "asc", Page: page, Per: per, Since: core.ParseTime(c.Q("since")), Milestone: c.Q("milestone"), Type: c.Q("type")}
		if !slices.Contains([]string{"open", "closed", "all"}, f.State) {
			return core.Invalid("Issue", "state", "invalid", "state must be open, closed or all")
		}
		if l := c.Q("labels"); l != "" {
			f.Labels = strings.Split(l, ",")
		}
		for k, to := range map[string]*int64{"creator": &f.Author, "assignee": &f.Assignee, "mentioned": &f.Mentioned} {
			switch s := c.Q(k); {
			case s == "":
			case k == "assignee" && s == "none":
				*to = -1
			case k == "assignee" && s == "*":
				*to = -2
			default:
				u, err := c.S.UserByLogin(c.Ctx, s)
				if err != nil {
					return core.Invalid("Issue", k, "invalid", "There is no user %s.", s)
				}
				*to = u.ID
			}
		}
		l, n, err := c.S.Issues(c.Ctx, f)
		if err != nil {
			return err
		}
		c.link(page, per, n)
		return c.OK(c.r().Issues(l, r, false))
	})
	a.repo("POST", "/issues", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		n := core.NewIssue{Labels: names(m["labels"], ""), Assignees: names(m["assignees"], "")}
		switch t := m["title"].(type) {
		case string:
			n.Title = t
		case float64:
			n.Title = strconv.FormatFloat(t, 'f', -1, 64)
		case nil:
			return core.Bad(422, "Invalid request.\n\n\"title\" wasn't supplied.")
		}
		n.Body, _ = m["body"].(string)
		if s, ok := m["assignee"].(string); ok && s != "" {
			n.Assignees = append(n.Assignees, s)
		}
		switch t := m["milestone"].(type) {
		case float64:
			n.Milestone = int64(t)
		case string:
			n.Milestone, _ = strconv.ParseInt(t, 10, 64)
		}
		n.Type, _ = m["type"].(string)
		if p, ok := m["parent_issue_id"].(float64); ok {
			if n.Parent, _, err = c.S.IssueByID(c.Ctx, int64(p)); err != nil {
				return err
			}
		}
		i, err := c.S.CreateIssue(c.Ctx, r, n)
		if err != nil {
			return err
		}
		if l, ok := m["issue_field_values"].([]any); ok {
			if err := c.setFields(r, i, l); err != nil {
				return err
			}
		}
		x := c.r().Issue(r, i)
		c.W.Header().Set("Location", x["url"].(string))
		return c.JSON(201, x)
	})
	a.issue("GET", "", func(c *Ctx, r *core.Repo, i *core.Issue) error { return c.OK(c.r().Issue(r, i)) })
	a.issue("PATCH", "", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		str := func(k string) *string {
			v, ok := m[k]
			if !ok {
				return nil
			}
			s, _ := v.(string)
			return &s
		}
		if t, b := str("title"), str("body"); t != nil || b != nil {
			if err := c.S.EditIssue(c.Ctx, r, i, t, b); err != nil {
				return err
			}
		}
		if _, ok := m["labels"]; ok {
			if err := c.S.ChangeLabels(c.Ctx, r, i, names(m["labels"], ""), "set"); err != nil {
				return err
			}
		}
		if _, ok := m["assignees"]; ok {
			if err := c.S.ChangeAssignees(c.Ctx, r, i, names(m["assignees"], ""), "set"); err != nil {
				return err
			}
		} else if s := str("assignee"); s != nil {
			l := []string{}
			if *s != "" {
				l = append(l, *s)
			}
			if err := c.S.ChangeAssignees(c.Ctx, r, i, l, "set"); err != nil {
				return err
			}
		}
		if v, ok := m["milestone"]; ok {
			n := int64(0)
			switch t := v.(type) {
			case float64:
				n = int64(t)
			case string:
				n, _ = strconv.ParseInt(t, 10, 64)
			}
			if err := c.S.SetMilestone(c.Ctx, r, i, n); err != nil {
				return err
			}
		}
		if s := str("type"); s != nil {
			if err := c.S.SetType(c.Ctx, r, i, *s); err != nil {
				return err
			}
		}
		if l, ok := m["issue_field_values"].([]any); ok {
			if err := c.setFields(r, i, l); err != nil {
				return err
			}
		}
		if s := str("state"); s != nil && *s != "" {
			if err := c.S.SetState(c.Ctx, r, i, *s, val(str("state_reason"))); err != nil {
				return err
			}
		}
		return c.OK(c.r().Issue(r, i))
	})
	a.issue("PUT", "/lock", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		var b struct {
			Reason string `json:"lock_reason"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.LockIssue(c.Ctx, r, i, true, b.Reason); err != nil {
			return err
		}
		return c.None()
	})
	a.issue("DELETE", "/lock", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		if err := c.S.LockIssue(c.Ctx, r, i, false, ""); err != nil {
			return err
		}
		return c.None()
	})

	// Comments.
	a.issue("GET", "/comments", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		l, err := c.S.IssueComments(c.Ctx, i, core.ParseTime(c.Q("since")))
		if err != nil {
			return err
		}
		return c.comments(r, func(*core.Comment) int64 { return i.Number }, l)
	})
	a.issue("POST", "/comments", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		x, err := c.S.AddComment(c.Ctx, r, i, b.Body)
		if err != nil {
			return err
		}
		m := c.r().Comment(r, i.Number, x, nil)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	a.repo("GET", "/issues/comments", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		by, dir := "t.created_at", "ASC"
		if c.Q("sort") == "updated" {
			by = "t.updated_at"
		}
		if c.Q("direction") == "desc" {
			dir = "DESC"
		}
		l, err := db.Many[core.Comment](c.Ctx, c.S.DB, "WHERE t.kind='issue' AND t.repo_id=? AND t.updated_at>=? ORDER BY "+by+" "+dir+", t.id "+dir, r.ID, core.ParseTime(c.Q("since")))
		if err != nil {
			return err
		}
		nums, _ := c.S.DB.Pairs(c.Ctx, "SELECT id, number FROM issues WHERE repo_id=?", r.ID)
		return c.comments(r, func(x *core.Comment) int64 { return nums[x.SubjectID] }, l)
	})
	comment := func(method, path string, h func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error) {
		a.repo(method, "/issues/comments/{comment_id}"+path, core.Read, "issues", func(c *Ctx, r *core.Repo) error {
			x, xr, err := c.S.CommentByID(c.Ctx, c.Int("comment_id"), core.OnIssue)
			if err != nil || xr.ID != r.ID {
				return core.ErrNotFound
			}
			i, err := db.ByID[core.Issue](c.Ctx, c.S.DB, x.SubjectID)
			if err != nil {
				return core.ErrNotFound
			}
			return h(c, r, i.Number, x)
		})
	}
	show := func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		rc, _ := c.S.ReactionCounts(c.Ctx, "comment", x.ID)
		return c.OK(c.r().Comment(r, n, x, rc[x.ID]))
	}
	comment("GET", "", show)
	comment("PATCH", "", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.EditComment(c.Ctx, r, x, b.Body); err != nil {
			return err
		}
		return show(c, r, n, x)
	})
	comment("DELETE", "", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		if err := c.S.DeleteComment(c.Ctx, r, x); err != nil {
			return err
		}
		return c.None()
	})
	comment("PUT", "/pin", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		if err := c.S.PinComment(c.Ctx, r, x, true); err != nil {
			return err
		}
		return show(c, r, n, x)
	})
	comment("DELETE", "/pin", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		if err := c.S.PinComment(c.Ctx, r, x, false); err != nil {
			return err
		}
		return c.None()
	})

	// Labels.
	a.repo("GET", "/labels", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.RepoLabels(c.Ctx, r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Label) any { return c.r().Label(r, x) })
	})
	a.repo("POST", "/labels", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		var b struct{ Name, Color, Description string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		l := &core.Label{RepoID: r.ID, Name: b.Name, Color: pick(b.Color, "ededed"), Desc: b.Description}
		if err := c.S.SaveLabel(c.Ctx, r, l); err != nil {
			return err
		}
		m := c.r().Label(r, l).(M)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	a.repo("GET", "/labels/{name}", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Label(c.Ctx, r.ID, c.P["name"])
		if err != nil {
			return err
		}
		return c.OK(c.r().Label(r, l))
	})
	a.repo("PATCH", "/labels/{name}", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Label(c.Ctx, r.ID, c.P["name"])
		if err != nil {
			return err
		}
		var b struct {
			New                      string `json:"new_name"`
			Name, Color, Description *string
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		l.Name = pick(b.New, pick(val(b.Name), l.Name))
		if b.Color != nil {
			l.Color = *b.Color
		}
		if b.Description != nil {
			l.Desc = *b.Description
		}
		if err := c.S.SaveLabel(c.Ctx, r, l); err != nil {
			return err
		}
		return c.OK(c.r().Label(r, l))
	})
	a.repo("DELETE", "/labels/{name}", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Label(c.Ctx, r.ID, c.P["name"])
		if err != nil {
			return err
		}
		if err := c.S.DeleteLabel(c.Ctx, r, l); err != nil {
			return err
		}
		return c.None()
	})
	labels := func(c *Ctx, r *core.Repo, i *core.Issue) error {
		m, err := c.S.IssueLabels(c.Ctx, i.ID)
		if err != nil {
			return err
		}
		return c.OK(list(m[i.ID], func(l *core.Label) any { return c.r().Label(r, l) }))
	}
	a.issue("GET", "/labels", labels)
	for m, how := range map[string]string{"POST": "add", "PUT": "set", "DELETE": "set"} {
		a.issue(m, "/labels", func(c *Ctx, r *core.Repo, i *core.Issue) error {
			var l []string
			if m != "DELETE" {
				b, err := c.anyBody()
				if err != nil {
					return err
				}
				l = names(b, "labels")
			}
			if err := c.S.ChangeLabels(c.Ctx, r, i, l, how); err != nil {
				return err
			}
			if m == "DELETE" {
				return c.None()
			}
			return labels(c, r, i)
		})
	}
	a.issue("DELETE", "/labels/{name}", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		m, _ := c.S.IssueLabels(c.Ctx, i.ID)
		if !slices.ContainsFunc(m[i.ID], func(l *core.Label) bool { return strings.EqualFold(l.Name, c.P["name"]) }) {
			return core.Bad(404, "Label does not exist")
		}
		if err := c.S.ChangeLabels(c.Ctx, r, i, []string{c.P["name"]}, "remove"); err != nil {
			return err
		}
		return labels(c, r, i)
	})

	// Assignees.
	a.repo("GET", "/assignees", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Collaborators(c.Ctx, r, "all")
		if err != nil {
			return err
		}
		if !r.Owner.IsOrg() && !slices.ContainsFunc(l, func(u *core.User) bool { return u.ID == r.OwnerID }) {
			l = append([]*core.User{r.Owner}, l...)
		}
		return List(c, l, c.r().User)
	})
	check := func(c *Ctx, r *core.Repo) error {
		u, err := c.S.UserByLogin(c.Ctx, c.P["assignee"])
		if err != nil || !c.S.CanBeAssigned(c.Ctx, r, u) {
			return core.ErrNotFound
		}
		return c.None()
	}
	a.repo("GET", "/assignees/{assignee}", core.Read, "issues", check)
	a.issue("GET", "/assignees/{assignee}", func(c *Ctx, r *core.Repo, i *core.Issue) error { return check(c, r) })
	for m, how := range map[string]string{"POST": "add", "DELETE": "remove"} {
		a.issue(m, "/assignees", func(c *Ctx, r *core.Repo, i *core.Issue) error {
			b, err := c.anyBody()
			if err != nil {
				return err
			}
			if err := c.S.ChangeAssignees(c.Ctx, r, i, names(b, "assignees"), how); err != nil {
				return err
			}
			return c.JSON(map[string]int{"POST": 201, "DELETE": 200}[m], c.r().Issue(r, i))
		})
	}

	// Milestones.
	a.repo("GET", "/milestones", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Milestones(c.Ctx, r.ID, pick(c.Q("state"), "open"))
		if err != nil {
			return err
		}
		if c.Q("sort") == "completeness" {
			slices.SortFunc(l, func(x, y *core.Milestone) int { return int(x.Percent() - y.Percent()) })
		}
		if c.Q("direction") == "desc" {
			slices.Reverse(l)
		}
		return List(c, l, func(m *core.Milestone) any { return c.r().Milestone(r, m) })
	})
	mile := func(c *Ctx, r *core.Repo, m *core.Milestone) error {
		b, err := c.Map()
		if err != nil {
			return err
		}
		if s, ok := b["title"].(string); ok {
			m.Title = s
		}
		if s, ok := b["state"].(string); ok {
			m.State = s
		}
		if v, ok := b["description"]; ok {
			m.Desc, _ = v.(string)
		}
		if v, ok := b["due_on"]; ok {
			s, _ := v.(string)
			m.DueOn = core.ParseTime(s)
		}
		return c.S.SaveMilestone(c.Ctx, r, m)
	}
	a.repo("POST", "/milestones", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		m := &core.Milestone{RepoID: r.ID, State: "open"}
		if err := mile(c, r, m); err != nil {
			return err
		}
		x := c.r().Milestone(r, m).(M)
		c.W.Header().Set("Location", x["url"].(string))
		return c.JSON(201, x)
	})
	a.repo("GET", "/milestones/{milestone_number}", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		m, err := c.S.Milestone(c.Ctx, r.ID, c.Int("milestone_number"))
		if err != nil {
			return err
		}
		return c.OK(c.r().Milestone(r, m))
	})
	a.repo("PATCH", "/milestones/{milestone_number}", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		m, err := c.S.Milestone(c.Ctx, r.ID, c.Int("milestone_number"))
		if err != nil {
			return err
		}
		if err := mile(c, r, m); err != nil {
			return err
		}
		return c.OK(c.r().Milestone(r, m))
	})
	a.repo("DELETE", "/milestones/{milestone_number}", core.Write, "issues", func(c *Ctx, r *core.Repo) error {
		m, err := c.S.Milestone(c.Ctx, r.ID, c.Int("milestone_number"))
		if err != nil {
			return err
		}
		if err := c.S.DeleteMilestone(c.Ctx, r, m); err != nil {
			return err
		}
		return c.None()
	})
	a.repo("GET", "/milestones/{milestone_number}/labels", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		m, err := c.S.Milestone(c.Ctx, r.ID, c.Int("milestone_number"))
		if err != nil {
			return err
		}
		l, err := db.Many[core.Label](c.Ctx, c.S.DB, "WHERE t.id IN (SELECT il.label_id FROM issue_labels il JOIN issues i ON i.id=il.issue_id WHERE i.milestone_id=?) ORDER BY t.lower_name", m.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Label) any { return c.r().Label(r, x) })
	})

	// History.
	a.repo("GET", "/issues/events", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.IssueEvent](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.event NOT IN ('cross-referenced','reviewed','added_to_project_v2','removed_from_project_v2') ORDER BY t.id DESC LIMIT 1000", r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(e *core.IssueEvent) any {
			i, err := db.ByID[core.Issue](c.Ctx, c.S.DB, e.IssueID)
			if err != nil {
				return nil
			}
			m := c.r().Event(r, i, e)
			m["issue"] = c.r().Issue(r, i)
			return m
		})
	})
	a.repo("GET", "/issues/events/{event_id}", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		e, err := db.ByID[core.IssueEvent](c.Ctx, c.S.DB, c.Int("event_id"))
		if err != nil || e.RepoID != r.ID {
			return core.ErrNotFound
		}
		i, err := db.ByID[core.Issue](c.Ctx, c.S.DB, e.IssueID)
		if err != nil {
			return core.ErrNotFound
		}
		m := c.r().Event(r, i, e)
		m["issue"] = c.r().Issue(r, i)
		return c.OK(m)
	})
	a.issue("GET", "/events", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		l, err := db.Many[core.IssueEvent](c.Ctx, c.S.DB, "WHERE t.issue_id=? AND t.event NOT IN ('cross-referenced','reviewed') ORDER BY t.id", i.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(e *core.IssueEvent) any { return c.r().Event(r, i, e) })
	})
	a.issue("GET", "/timeline", func(c *Ctx, r *core.Repo, i *core.Issue) error { return c.timeline(r, i) })

	// Sub-issues.
	arg := func(c *Ctx, key string) (*core.Issue, error) {
		m, err := c.Map()
		if err != nil {
			return nil, err
		}
		id, ok := m[key].(float64)
		if !ok {
			return nil, core.Bad(422, "Invalid request.\n\n\"%s\" wasn't supplied.", key)
		}
		i, _, err := c.S.IssueByID(c.Ctx, int64(id))
		return i, err
	}
	a.issue("GET", "/sub_issues", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		l, err := c.S.SubIssues(c.Ctx, i.ID)
		if err != nil {
			return err
		}
		return c.issueList(l)
	})
	a.issue("POST", "/sub_issues", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		sub, err := arg(c, "sub_issue_id")
		if err != nil {
			return err
		}
		m, _ := c.Map()
		re, _ := m["replace_parent"].(bool)
		if err := c.S.AddSubIssue(c.Ctx, i, sub, re); err != nil {
			return err
		}
		return c.JSON(201, c.r().Issue(r, i))
	})
	a.issue("DELETE", "/sub_issue", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		sub, err := arg(c, "sub_issue_id")
		if err != nil {
			return err
		}
		if err := c.S.RemoveSubIssue(c.Ctx, i, sub); err != nil {
			return err
		}
		return c.OK(c.r().Issue(r, i))
	})
	a.issue("PATCH", "/sub_issues/priority", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		sub, err := arg(c, "sub_issue_id")
		if err != nil {
			return err
		}
		m, _ := c.Map()
		af, _ := m["after_id"].(float64)
		be, _ := m["before_id"].(float64)
		if err := c.S.MoveSubIssue(c.Ctx, i, sub, int64(af), int64(be)); err != nil {
			return err
		}
		return c.OK(c.r().Issue(r, i))
	})
	a.issue("GET", "/parent", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		if i.ParentID == 0 {
			return core.ErrNotFound
		}
		p, pr, err := c.S.IssueByID(c.Ctx, i.ParentID)
		if err != nil {
			return err
		}
		return c.OK(c.r().Issue(pr, p))
	})

	// Links between issues.
	links := func(path, kind, side string) {
		a.issue("GET", path, func(c *Ctx, r *core.Repo, i *core.Issue) error {
			l, err := c.S.Linked(c.Ctx, kind, side, i.ID)
			if err != nil {
				return err
			}
			return c.issueList(l)
		})
		if side == "to" {
			return // it is changed from the other end
		}
		a.issue("POST", path, func(c *Ctx, r *core.Repo, i *core.Issue) error {
			o, err := arg(c, "issue_id")
			if err != nil {
				return err
			}
			if err := c.S.Link(c.Ctx, kind, o, i, true); err != nil {
				return err
			}
			return c.JSON(201, c.r().Issue(r, i))
		})
		a.issue("DELETE", path+"/{issue_id}", func(c *Ctx, r *core.Repo, i *core.Issue) error {
			o, _, err := c.S.IssueByID(c.Ctx, c.Int("issue_id"))
			if err != nil {
				return err
			}
			if err := c.S.Link(c.Ctx, kind, o, i, false); err != nil {
				return err
			}
			return c.OK(c.r().Issue(r, i))
		})
	}
	links("/dependencies/blocked_by", "blocks", "from")
	links("/dependencies/blocking", "blocks", "to")
	links("/relates_to", "relates_to", "both")

	// Types and fields.
	a.repo("GET", "/issue-types", core.Read, "issues", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.IssueTypes(c.Ctx, r.OwnerID)
		if err != nil {
			return err
		}
		return c.OK(list(l, c.r().IssueType))
	})
	values := func(c *Ctx, r *core.Repo, i *core.Issue) error {
		fs, err := db.Many[core.IssueField](c.Ctx, c.S.DB, "WHERE t.owner_id=? ORDER BY t.id", r.OwnerID)
		if err != nil {
			return err
		}
		out := []any{}
		for _, f := range fs {
			v, _ := db.Vals[string](c.Ctx, c.S.DB, "SELECT value FROM issue_field_values WHERE issue_id=? AND field_id=?", i.ID, f.ID)
			if len(v) == 0 {
				continue
			}
			m := M{"issue_field_id": f.ID, "issue_field_name": f.Name, "node_id": node.ID("IFV", i.ID<<20|f.ID), "data_type": f.DataType, "value": v[0]}
			switch f.DataType {
			case "number":
				m["value"], _ = strconv.ParseFloat(v[0], 64)
			case "single_select":
				for n, o := range f.Options.V {
					if strings.EqualFold(o.Name, v[0]) {
						m["single_select_option"] = M{"id": n + 1, "name": o.Name, "color": strings.ToLower(o.Color)}
					}
				}
			}
			out = append(out, m)
		}
		return c.OK(out)
	}
	a.issue("GET", "/issue-field-values", values)
	for _, m := range []string{"POST", "PUT"} {
		a.issue(m, "/issue-field-values", func(c *Ctx, r *core.Repo, i *core.Issue) error {
			b, err := c.anyBody()
			if err != nil {
				return err
			}
			if x, ok := b.(M); ok {
				b = x["issue_field_values"]
			}
			l, _ := b.([]any)
			if m == "PUT" {
				if err := c.S.Need(c.Ctx, r, core.Triage, "issues"); err != nil {
					return err
				}
				c.S.DB.Exec(c.Ctx, "DELETE FROM issue_field_values WHERE issue_id=?", i.ID)
			}
			if err := c.setFields(r, i, l); err != nil {
				return err
			}
			return values(c, r, i)
		})
	}
	a.issue("DELETE", "/issue-field-values/{issue_field_id}", func(c *Ctx, r *core.Repo, i *core.Issue) error {
		f, err := db.ByID[core.IssueField](c.Ctx, c.S.DB, c.Int("issue_field_id"))
		if err != nil || f.OwnerID != r.OwnerID {
			return core.ErrNotFound
		}
		if err := c.S.SetField(c.Ctx, r, i, f, nil); err != nil {
			return err
		}
		return c.None()
	})
	a.reactions()
}

func (c *Ctx) setFields(r *core.Repo, i *core.Issue, l []any) error {
	for _, x := range l {
		m, _ := x.(M)
		id, _ := m["field_id"].(float64)
		if id == 0 {
			id, _ = m["issue_field_id"].(float64)
		}
		f, err := db.ByID[core.IssueField](c.Ctx, c.S.DB, int64(id))
		if err != nil || f.OwnerID != r.OwnerID {
			return core.Invalid("IssueFieldValue", "field_id", "invalid", "There is no field %v.", m["field_id"])
		}
		if err := c.S.SetField(c.Ctx, r, i, f, m["value"]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Ctx) issueList(l []*core.Issue) error {
	page, per := c.Page()
	c.link(page, per, len(l))
	lo := min(len(l), (page-1)*per)
	return c.OK(c.r().Issues(l[lo:min(len(l), lo+per)], nil, true))
}

// timeline mixes comments, reviews, commits and events in order.
func (c *Ctx) timeline(r *core.Repo, i *core.Issue) error {
	type item struct {
		at, id int64
		v      func() any
	}
	x := c.r()
	var l []item
	cs, err := c.S.IssueComments(c.Ctx, i, 0)
	if err != nil {
		return err
	}
	for _, k := range cs {
		l = append(l, item{k.CreatedAt, k.ID, func() any {
			rc, _ := c.S.ReactionCounts(c.Ctx, "comment", k.ID)
			m := x.Comment(r, i.Number, k, rc[k.ID])
			m["event"], m["actor"] = "commented", m["user"]
			return m
		}})
	}
	es, err := db.Many[core.IssueEvent](c.Ctx, c.S.DB, "WHERE t.issue_id=? ORDER BY t.id", i.ID)
	if err != nil {
		return err
	}
	for _, e := range es {
		l = append(l, item{e.CreatedAt, e.ID, func() any {
			switch e.Event {
			case "cross-referenced":
				src, sr, err := c.S.IssueByID(c.Ctx, e.Num("source"))
				if err != nil {
					return nil
				}
				s := x.Issue(sr, src)
				s["repository"] = x.Repo(sr)
				return M{"event": "cross-referenced", "actor": x.UserID(e.ActorID), "created_at": core.ISO(e.CreatedAt), "updated_at": core.ISO(e.CreatedAt), "source": M{"type": "issue", "issue": s}}
			case "reviewed":
				v, err := db.ByID[core.Review](c.Ctx, c.S.DB, e.Num("review"))
				if err != nil {
					return nil
				}
				m := x.Review(r, i.Number, v)
				m["event"], m["state"] = "reviewed", strings.ToLower(v.State)
				return m
			}
			return x.Event(r, i, e)
		}})
	}
	if i.IsPull {
		if p, err := c.S.PullOf(c.Ctx, i); err == nil {
			ms, _ := c.S.PullCommits(c.Ctx, r, p, 250)
			for n, k := range ms {
				l = append(l, item{min(k.Committer.When.Unix(), i.CreatedAt), -int64(len(ms) - n), func() any {
					m := x.GitCommit(r, k)
					m["event"] = "committed"
					return m
				}})
			}
		}
	}
	slices.SortStableFunc(l, func(a, b item) int {
		if a.at != b.at {
			return int(a.at - b.at)
		}
		return 0
	})
	page, per := c.Page()
	c.link(page, per, len(l))
	out := []any{}
	for _, y := range l[min(len(l), (page-1)*per):min(len(l), page*per)] {
		if v := y.v(); v != nil {
			out = append(out, v)
		}
	}
	return c.OK(out)
}

// reactions serves the emoji on issues, comments and releases.
func (a *API) reactions() {
	show := func(c *Ctx, x *core.Reaction) any {
		return M{"id": x.ID, "node_id": node.ID("REA", x.ID), "user": c.r().UserID(x.UserID), "content": x.Content, "created_at": core.ISO(x.CreatedAt)}
	}
	on := func(path, kind, perm string, find func(c *Ctx, r *core.Repo) (int64, error)) {
		a.repo("GET", path+"/reactions", core.Read, perm, func(c *Ctx, r *core.Repo) error {
			id, err := find(c, r)
			if err != nil {
				return err
			}
			q, args := "WHERE t.kind=? AND t.subject_id=?", []any{kind, id}
			if s := c.Q("content"); s != "" {
				q += " AND t.content=?"
				args = append(args, s)
			}
			l, err := db.Many[core.Reaction](c.Ctx, c.S.DB, q+" ORDER BY t.id", args...)
			if err != nil {
				return err
			}
			return List(c, l, func(x *core.Reaction) any { return show(c, x) })
		})
		a.repo("POST", path+"/reactions", core.Read, perm, func(c *Ctx, r *core.Repo) error {
			id, err := find(c, r)
			if err != nil {
				return err
			}
			var b struct{ Content string }
			if err := c.Decode(&b); err != nil {
				return err
			}
			x, fresh, err := c.S.React(c.Ctx, r, kind, id, b.Content, true)
			if err != nil {
				return err
			}
			return c.JSON(map[bool]int{true: 201, false: 200}[fresh], show(c, x))
		})
		a.repo("DELETE", path+"/reactions/{reaction_id}", core.Read, perm, func(c *Ctx, r *core.Repo) error {
			id, err := find(c, r)
			if err != nil {
				return err
			}
			x, err := db.ByID[core.Reaction](c.Ctx, c.S.DB, c.Int("reaction_id"))
			if err != nil || x.Kind != kind || x.SubjectID != id || !c.Viewer().Is(x.UserID) {
				return core.ErrNotFound
			}
			if _, _, err := c.S.React(c.Ctx, r, kind, id, x.Content, false); err != nil {
				return err
			}
			return c.None()
		})
	}
	on("/issues/{issue_number}", "issue", "issues", func(c *Ctx, r *core.Repo) (int64, error) {
		i, err := c.S.IssueByNumber(c.Ctx, r, c.Int("issue_number"))
		if err != nil {
			return 0, err
		}
		return i.ID, nil
	})
	comment := func(kind string) func(c *Ctx, r *core.Repo) (int64, error) {
		return func(c *Ctx, r *core.Repo) (int64, error) {
			x, xr, err := c.S.CommentByID(c.Ctx, c.Int("comment_id"), kind)
			if err != nil || xr.ID != r.ID {
				return 0, core.ErrNotFound
			}
			return x.ID, nil
		}
	}
	on("/issues/comments/{comment_id}", "comment", "issues", comment(core.OnIssue))
	on("/pulls/comments/{comment_id}", "comment", "pull_requests", comment(core.OnReview))
	on("/comments/{comment_id}", "comment", "contents", comment(core.OnCommit))
	on("/releases/{release_id}", "release", "contents", func(c *Ctx, r *core.Repo) (int64, error) {
		x, err := c.S.Release(c.Ctx, r, c.Int("release_id"))
		if err != nil {
			return 0, err
		}
		return x.ID, nil
	})
}

var _ = fmt.Sprint
