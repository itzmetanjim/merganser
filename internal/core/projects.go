package core

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// ProjectRole says what the viewer may do with a project.
func (a *Service) ProjectRole(ctx context.Context, p *Project) Level {
	v := From(ctx)
	owner := a.UserByID(ctx, p.OwnerID)
	best := None
	if p.Public && !(a.Cfg.Instance.Private && v.User == nil) {
		best = Read
	}
	if v.User == nil {
		return best
	}
	if v.User.ID == p.OwnerID || v.User.Admin {
		best = Admin
	} else if owner.IsOrg() {
		if m, err := a.Membership(ctx, owner.ID, v.User.ID); err == nil && m.State == "active" {
			if best = Write; m.Role == "admin" || p.CreatorID == v.User.ID {
				best = Admin
			}
		}
	}
	if v.Token != nil && best > Read {
		if _, err := NeedScope(ctx, "project", "organization_projects", true); err != nil {
			best = Read
			if _, err := NeedScope(ctx, "read:project", "organization_projects", false); err != nil && !p.Public {
				best = None
			}
		}
	}
	return best
}

// NeedProject checks access to a project. Without read access it doesn't
// exist.
func (a *Service) NeedProject(ctx context.Context, p *Project, need Level) error {
	if !a.Cfg.Components.Projects {
		return ErrNotFound
	}
	have := a.ProjectRole(ctx, p)
	if have < Read {
		return ErrNotFound
	}
	if have < need {
		return Forbid("You don't have permission to change this project.")
	}
	if p.Closed && need == Write {
		return Bad(422, "This project is closed.")
	}
	if need == Write {
		return a.NeedAddress(ctx)
	}
	return nil
}

var standardFields = []struct{ name, kind string }{{"Title", "TITLE"}, {"Assignees", "ASSIGNEES"}, {"Status", "SINGLE_SELECT"}, {"Labels", "LABELS"}, {"Linked pull requests", "LINKED_PULL_REQUESTS"}, {"Milestone", "MILESTONE"}, {"Repository", "REPOSITORY"}, {"Reviewers", "REVIEWERS"}, {"Parent issue", "PARENT_ISSUE"}, {"Sub-issues progress", "SUB_ISSUES_PROGRESS"}}

func newOption(name, color, desc string) Option {
	return Option{ID: RandHex(4), Name: name, Color: color, Desc: desc}
}

// CreateProject makes a project with the usual fields and one view.
func (a *Service) CreateProject(ctx context.Context, owner *User, title string) (*Project, error) {
	u, err := NeedScope(ctx, "project", "organization_projects", true)
	if err != nil {
		return nil, err
	}
	if !a.Cfg.Components.Projects {
		return nil, ErrNotFound
	}
	if owner.ID != u.ID && !a.IsMember(ctx, owner.ID, u.ID) && !u.Admin {
		return nil, ErrForbidden
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if title = strings.TrimSpace(title); title == "" {
		return nil, Invalid("ProjectV2", "title", "missing_field", "A project needs a title.")
	}
	if err := fits("ProjectV2", fit{"title", title, 255}); err != nil {
		return nil, err
	}
	p := &Project{OwnerID: owner.ID, Title: title, CreatorID: u.ID, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return p, a.DB.Tx(ctx, func(ctx context.Context) error {
		if p.Number, err = a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM projects WHERE owner_id=?", owner.ID); err != nil {
			return err
		}
		if err := db.Insert(ctx, a.DB, p); err != nil {
			return err
		}
		for i, f := range standardFields {
			x := &ProjectField{ProjectID: p.ID, Name: f.name, DataType: f.kind, Position: int64(i + 1), CreatedAt: db.Now(), UpdatedAt: db.Now()}
			if f.name == "Status" {
				x.Options.V = []Option{newOption("Todo", "GREEN", "This hasn't been started"), newOption("In Progress", "YELLOW", "This is being worked on"), newOption("Done", "PURPLE", "This is finished")}
			}
			if err := db.Insert(ctx, a.DB, x); err != nil {
				return err
			}
		}
		return db.Insert(ctx, a.DB, &ProjectView{ProjectID: p.ID, Number: 1, Name: "Board", Layout: "board", CreatedAt: db.Now(), UpdatedAt: db.Now()})
	})
}

// Projects lists the projects of an owner that the viewer may see.
func (a *Service) Projects(ctx context.Context, ownerID int64, closed *bool) ([]*Project, error) {
	q, args := "WHERE t.owner_id=?", []any{ownerID}
	if closed != nil {
		q += " AND t.closed=?"
		args = append(args, *closed)
	}
	l, err := db.Many[Project](ctx, a.DB, q+" ORDER BY t.number DESC", args...)
	return slices.DeleteFunc(l, func(p *Project) bool { return a.ProjectRole(ctx, p) < Read }), err
}

// RepoProjects lists projects tied to a repository.
func (a *Service) RepoProjects(ctx context.Context, repoID int64) ([]*Project, error) {
	l, err := db.Many[Project](ctx, a.DB, "WHERE t.id IN (SELECT project_id FROM project_repos WHERE repo_id=?) ORDER BY t.number DESC", repoID)
	return slices.DeleteFunc(l, func(p *Project) bool { return a.ProjectRole(ctx, p) < Read }), err
}

// Project finds a project by number.
func (a *Service) Project(ctx context.Context, ownerID, number int64) (*Project, error) {
	p, err := db.One[Project](ctx, a.DB, "WHERE t.owner_id=? AND t.number=?", ownerID, number)
	if err != nil {
		return nil, notFound(err)
	}
	return p, a.NeedProject(ctx, p, Read)
}

// ProjectByID finds a project.
func (a *Service) ProjectByID(ctx context.Context, id int64) (*Project, error) {
	p, err := db.ByID[Project](ctx, a.DB, id)
	if err != nil {
		return nil, notFound(err)
	}
	return p, a.NeedProject(ctx, p, Read)
}

// SaveProject stores changes to a project.
func (a *Service) SaveProject(ctx context.Context, p *Project) error {
	if err := a.NeedProject(ctx, p, Admin); err != nil {
		return err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return err
	}
	if p.Title = strings.TrimSpace(p.Title); p.Title == "" {
		return Invalid("ProjectV2", "title", "missing_field", "A project needs a title.")
	}
	if err := fits("ProjectV2", fit{"title", p.Title, 255}, fit{"description", p.Desc, 1000}, fit{"readme", p.Readme, maxBody}); err != nil {
		return err
	}
	if p.UpdatedAt = db.Now(); p.Closed && p.ClosedAt == 0 {
		p.ClosedAt = db.Now()
	} else if !p.Closed {
		p.ClosedAt = 0
	}
	return db.Save(ctx, a.DB, p)
}

// DeleteProject removes a project. Issues stay.
func (a *Service) DeleteProject(ctx context.Context, p *Project) error {
	if err := a.NeedProject(ctx, p, Admin); err != nil {
		return err
	}
	return a.dropProject(ctx, p)
}

func (a *Service) dropProject(ctx context.Context, p *Project) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, t := range []string{"project_items", "project_fields", "project_views", "project_repos"} {
			if _, err := a.DB.Exec(ctx, "DELETE FROM "+t+" WHERE project_id=?", p.ID); err != nil {
				return err
			}
		}
		_, err := a.DB.Exec(ctx, "DELETE FROM projects WHERE id=?", p.ID)
		return err
	})
}

// CopyProject makes a project with the same fields and views.
func (a *Service) CopyProject(ctx context.Context, src *Project, owner *User, title string, drafts bool) (*Project, error) {
	p, err := a.CreateProject(ctx, owner, title)
	if err != nil {
		return nil, err
	}
	return p, a.DB.Tx(ctx, func(ctx context.Context) error {
		fs, err := a.ProjectFields(ctx, src.ID)
		if err != nil {
			return err
		}
		a.DB.Exec(ctx, "DELETE FROM project_fields WHERE project_id=?", p.ID)
		a.DB.Exec(ctx, "DELETE FROM project_views WHERE project_id=?", p.ID)
		ids := map[string]string{}
		for _, f := range fs {
			old := f.ID
			f.ID, f.ProjectID = 0, p.ID
			if err := db.Insert(ctx, a.DB, f); err != nil {
				return err
			}
			ids[strconv.FormatInt(old, 10)] = strconv.FormatInt(f.ID, 10)
		}
		vs, _ := a.ProjectViews(ctx, src.ID)
		for _, v := range vs {
			v.ID, v.ProjectID = 0, p.ID
			for k, x := range v.Data.V {
				if s, ok := x.(string); ok && ids[s] != "" {
					v.Data.V[k] = ids[s]
				}
			}
			db.Insert(ctx, a.DB, v)
		}
		if drafts {
			is, _ := a.ProjectItems(ctx, src.ID, true)
			for _, i := range is {
				if i.Kind != "DRAFT_ISSUE" {
					continue
				}
				i.ID, i.ProjectID = 0, p.ID
				d := map[string]any{}
				for k, x := range i.Data.V {
					if ids[k] != "" {
						d[ids[k]] = x
					}
				}
				i.Data.V = d
				db.Insert(ctx, a.DB, i)
			}
		}
		p.Desc, p.Readme = src.Desc, src.Readme
		return db.Save(ctx, a.DB, p, "description", "readme")
	})
}

// LinkProject ties a project to a repository, or unties it.
func (a *Service) LinkProject(ctx context.Context, p *Project, r *Repo, on bool) error {
	if err := a.NeedProject(ctx, p, Admin); err != nil {
		return err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return err
	}
	if err := a.Need(ctx, r, Write, "metadata"); err != nil {
		return err
	}
	var err error
	if on {
		_, err = a.DB.Exec(ctx, "INSERT INTO project_repos (project_id,repo_id) VALUES (?,?) ON CONFLICT DO NOTHING", p.ID, r.ID)
	} else {
		_, err = a.DB.Exec(ctx, "DELETE FROM project_repos WHERE project_id=? AND repo_id=?", p.ID, r.ID)
	}
	return err
}

// ProjectFields lists the fields of a project.
func (a *Service) ProjectFields(ctx context.Context, id int64) ([]*ProjectField, error) {
	return db.Many[ProjectField](ctx, a.DB, "WHERE t.project_id=? ORDER BY t.position, t.id", id)
}

// CustomField reports whether values of a field are kept by the project
// itself.
func (f *ProjectField) CustomField() bool {
	switch f.DataType {
	case "TEXT", "NUMBER", "DATE", "SINGLE_SELECT", "ITERATION":
		return true
	}
	return false
}

// SaveProjectField makes or changes a field.
func (a *Service) SaveProjectField(ctx context.Context, p *Project, f *ProjectField) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if f.Name = strings.TrimSpace(f.Name); f.Name == "" {
		return Invalid("ProjectV2Field", "name", "missing_field", "A field needs a name.")
	}
	if err := fits("ProjectV2Field", fit{"name", f.Name, 100}); err != nil {
		return err
	}
	for _, o := range f.Options.V {
		if err := fits("ProjectV2Field", fit{"option", o.Name, 255}); err != nil {
			return err
		}
	}
	if !f.CustomField() {
		return Invalid("ProjectV2Field", "data_type", "invalid", "data_type must be TEXT, NUMBER, DATE, SINGLE_SELECT or ITERATION")
	}
	for i := range f.Options.V {
		if f.Options.V[i].ID == "" {
			f.Options.V[i].ID = RandHex(4)
		}
		if f.Options.V[i].Color == "" {
			f.Options.V[i].Color = "GRAY"
		}
	}
	if a.DB.Has(ctx, "SELECT 1 FROM project_fields WHERE project_id=? AND LOWER(name)=? AND id<>?", p.ID, lower(f.Name), f.ID) {
		return Invalid("ProjectV2Field", "name", "already_exists", "There is already a field called %s.", f.Name)
	}
	f.UpdatedAt = db.Now()
	if f.ID != 0 {
		return db.Save(ctx, a.DB, f)
	}
	f.ProjectID, f.CreatedAt = p.ID, db.Now()
	f.Position, _ = a.DB.Int(ctx, "SELECT COALESCE(MAX(position),0)+1 FROM project_fields WHERE project_id=?", p.ID)
	return db.Insert(ctx, a.DB, f)
}

// DeleteProjectField removes a field that was added.
func (a *Service) DeleteProjectField(ctx context.Context, p *Project, f *ProjectField) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if !f.CustomField() || f.Name == "Status" {
		return Bad(422, "The field %s can't be deleted.", f.Name)
	}
	_, err := a.DB.Exec(ctx, "DELETE FROM project_fields WHERE id=?", f.ID)
	return err
}

// ProjectItems lists the rows of a project that the viewer may see.
func (a *Service) ProjectItems(ctx context.Context, id int64, archived bool) ([]*ProjectItem, error) {
	vis, args := a.VisibleRepos(ctx)
	q := "WHERE t.project_id=? AND (t.issue_id=0 OR t.issue_id IN (SELECT i.id FROM issues i JOIN repos t ON t.id=i.repo_id WHERE " + vis + "))"
	if !archived {
		q += " AND t.archived=0"
	}
	return db.Many[ProjectItem](ctx, a.DB, q+" ORDER BY t.position, t.id", append([]any{id}, args...)...)
}

// ItemByID finds a row with its project.
func (a *Service) ItemByID(ctx context.Context, id int64) (*ProjectItem, *Project, error) {
	x, err := db.ByID[ProjectItem](ctx, a.DB, id)
	if err != nil {
		return nil, nil, notFound(err)
	}
	p, err := a.ProjectByID(ctx, x.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	if x.IssueID != 0 {
		if _, _, err := a.IssueByID(ctx, x.IssueID); err != nil {
			return nil, nil, err
		}
	}
	return x, p, nil
}

// AddItem puts an issue, a pull request or a draft on a project.
func (a *Service) AddItem(ctx context.Context, p *Project, i *Issue, title, body string) (*ProjectItem, error) {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return nil, err
	}
	x := &ProjectItem{ProjectID: p.ID, Kind: "DRAFT_ISSUE", Title: strings.TrimSpace(title), Body: body, CreatorID: a.actor(ctx).ID, CreatedAt: db.Now(), UpdatedAt: db.Now(), Data: Data{V: map[string]any{}}}
	if i != nil {
		if have, err := db.One[ProjectItem](ctx, a.DB, "WHERE t.project_id=? AND t.issue_id=?", p.ID, i.ID); err == nil {
			if have.Archived {
				have.Archived = false
				db.Save(ctx, a.DB, have, "archived")
			}
			return have, nil
		}
		x.Kind, x.IssueID, x.Title, x.Body = map[bool]string{true: "PULL_REQUEST", false: "ISSUE"}[i.IsPull], i.ID, "", ""
	} else if x.Title == "" {
		return nil, Invalid("ProjectV2DraftIssue", "title", "missing_field", "A draft needs a title.")
	}
	x.Position, _ = a.DB.Int(ctx, "SELECT COALESCE(MAX(position),0)+1024 FROM project_items WHERE project_id=?", p.ID)
	if err := db.Insert(ctx, a.DB, x); err != nil {
		return nil, err
	}
	if i != nil {
		a.addEvent(ctx, i, a.actor(ctx), "added_to_project_v2", "", map[string]any{"project": p.ID})
	}
	a.touchProject(ctx, p)
	return x, nil
}

func (a *Service) touchProject(ctx context.Context, p *Project) {
	p.UpdatedAt = db.Now()
	db.Save(ctx, a.DB, p, "updated_at")
}

// SetItem changes one value of a row. A nil value clears it. For a choice it
// is the ID or the name of the option.
func (a *Service) SetItem(ctx context.Context, p *Project, x *ProjectItem, f *ProjectField, v any) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if f.ProjectID != p.ID {
		return ErrNotFound
	}
	if f.DataType == "TITLE" && x.Kind == "DRAFT_ISSUE" {
		if s, _ := v.(string); strings.TrimSpace(s) != "" {
			x.Title = strings.TrimSpace(s)
		}
		return db.Save(ctx, a.DB, x, "title")
	}
	if !f.CustomField() {
		return Bad(422, "The field %s belongs to the issue and has to be changed there.", f.Name)
	}
	if x.Data.V == nil {
		x.Data.V = map[string]any{}
	}
	k := strconv.FormatInt(f.ID, 10)
	if v == nil || v == "" {
		delete(x.Data.V, k)
	} else {
		switch f.DataType {
		case "SINGLE_SELECT", "ITERATION":
			s := fmt.Sprint(v)
			i := slices.IndexFunc(f.Options.V, func(o Option) bool { return o.ID == s || strings.EqualFold(o.Name, s) })
			if i < 0 {
				return Bad(422, "%s has no option %q.", f.Name, s)
			}
			v = f.Options.V[i].ID
		case "NUMBER":
			if s, ok := v.(string); ok {
				n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return Bad(422, "%s takes a number.", f.Name)
				}
				v = n
			}
		case "DATE":
			s := fmt.Sprint(v)
			if ParseTime(s) == 0 && ParseTime(s+"T00:00:00Z") == 0 {
				return Bad(422, "%s takes a date like 2026-01-31.", f.Name)
			}
			v = s[:min(10, len(s))]
		}
		x.Data.V[k] = v
	}
	x.UpdatedAt = db.Now()
	a.touchProject(ctx, p)
	return db.Save(ctx, a.DB, x, "data", "updated_at")
}

// Value reads a value of a row as text to show.
func (x *ProjectItem) Value(f *ProjectField) string {
	v, ok := x.Data.V[strconv.FormatInt(f.ID, 10)]
	if !ok {
		return ""
	}
	if f.DataType == "SINGLE_SELECT" || f.DataType == "ITERATION" {
		for _, o := range f.Options.V {
			if o.ID == v {
				return o.Name
			}
		}
		return ""
	}
	if n, ok := v.(float64); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// MoveItem puts a row after another one, or first.
func (a *Service) MoveItem(ctx context.Context, p *Project, x *ProjectItem, after int64) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	l, err := db.Many[ProjectItem](ctx, a.DB, "WHERE t.project_id=? AND t.id<>? ORDER BY t.position, t.id", p.ID, x.ID)
	if err != nil {
		return err
	}
	at := 0
	if after != 0 {
		if at = slices.IndexFunc(l, func(o *ProjectItem) bool { return o.ID == after }) + 1; at == 0 {
			return ErrNotFound
		}
	}
	l = slices.Insert(l, at, x)
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for i, o := range l {
			if n := int64(i+1) * 1024; o.Position != n {
				o.Position = n
				if err := db.Save(ctx, a.DB, o, "position"); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ArchiveItem hides a row, or shows it again.
func (a *Service) ArchiveItem(ctx context.Context, p *Project, x *ProjectItem, on bool) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	x.Archived, x.UpdatedAt = on, db.Now()
	return db.Save(ctx, a.DB, x, "archived", "updated_at")
}

// DeleteItem takes a row off a project.
func (a *Service) DeleteItem(ctx context.Context, p *Project, x *ProjectItem) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if x.IssueID != 0 {
		if i, err := db.ByID[Issue](ctx, a.DB, x.IssueID); err == nil {
			a.addEvent(ctx, i, a.actor(ctx), "removed_from_project_v2", "", map[string]any{"project": p.ID})
		}
	}
	_, err := a.DB.Exec(ctx, "DELETE FROM project_items WHERE id=?", x.ID)
	a.touchProject(ctx, p)
	return err
}

// ConvertDraft turns a draft into an issue.
func (a *Service) ConvertDraft(ctx context.Context, p *Project, x *ProjectItem, r *Repo) (*Issue, error) {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return nil, err
	}
	if x.Kind != "DRAFT_ISSUE" {
		return nil, Bad(422, "Only drafts can become issues.")
	}
	i, err := a.CreateIssue(ctx, r, NewIssue{Title: x.Title, Body: x.Body})
	if err != nil {
		return nil, err
	}
	x.Kind, x.IssueID, x.Title, x.Body, x.UpdatedAt = "ISSUE", i.ID, "", "", db.Now()
	return i, db.Save(ctx, a.DB, x)
}

// ProjectViews lists the saved views.
func (a *Service) ProjectViews(ctx context.Context, id int64) ([]*ProjectView, error) {
	return db.Many[ProjectView](ctx, a.DB, "WHERE t.project_id=? ORDER BY t.number", id)
}

// SaveProjectView makes or changes a view.
func (a *Service) SaveProjectView(ctx context.Context, p *Project, v *ProjectView) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if !slices.Contains([]string{"table", "board", "roadmap"}, v.Layout) {
		return Bad(422, "layout must be table, board or roadmap")
	}
	if v.Name = strings.TrimSpace(v.Name); v.Name == "" {
		v.Name = strings.ToUpper(v.Layout[:1]) + v.Layout[1:]
	}
	if err := fits("ProjectV2View", fit{"name", v.Name, 100}); err != nil {
		return err
	}
	v.UpdatedAt = db.Now()
	if v.ID != 0 {
		return db.Save(ctx, a.DB, v)
	}
	v.ProjectID, v.CreatedAt = p.ID, db.Now()
	v.Number, _ = a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM project_views WHERE project_id=?", p.ID)
	return db.Insert(ctx, a.DB, v)
}

// DeleteProjectView removes a view, but never the last one.
func (a *Service) DeleteProjectView(ctx context.Context, p *Project, v *ProjectView) error {
	if err := a.NeedProject(ctx, p, Write); err != nil {
		return err
	}
	if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM project_views WHERE project_id=?", p.ID); n < 2 {
		return Bad(422, "A project needs at least one view.")
	}
	_, err := a.DB.Exec(ctx, "DELETE FROM project_views WHERE id=?", v.ID)
	return err
}

// IssueProjects lists where an issue is planned.
func (a *Service) IssueProjects(ctx context.Context, issueID int64) ([]*ProjectItem, map[int64]*Project) {
	l, _ := db.Many[ProjectItem](ctx, a.DB, "WHERE t.issue_id=? AND t.archived=0 ORDER BY t.id", issueID)
	ps := map[int64]*Project{}
	l = slices.DeleteFunc(l, func(x *ProjectItem) bool {
		p, err := a.ProjectByID(ctx, x.ProjectID)
		ps[x.ProjectID] = p
		return err != nil
	})
	return l, ps
}

// trackStatus moves rows to Done when their issue is closed, and back to the
// first column when it is reopened.
func (a *Service) trackStatus(ctx context.Context, e *Event) {
	if e.Issue == nil || e.Name != "issues" && e.Name != "pull_request" || e.Action != "closed" && e.Action != "reopened" {
		return
	}
	l, _ := db.Many[ProjectItem](ctx, a.DB, "WHERE t.issue_id=?", e.Issue.ID)
	for _, x := range l {
		f, err := db.One[ProjectField](ctx, a.DB, "WHERE t.project_id=? AND t.name='Status'", x.ProjectID)
		if err != nil || len(f.Options.V) == 0 {
			continue
		}
		to := f.Options.V[0].ID
		if e.Action == "closed" {
			i := slices.IndexFunc(f.Options.V, func(o Option) bool { return strings.EqualFold(o.Name, "done") })
			if i < 0 {
				continue
			}
			to = f.Options.V[i].ID
		}
		if x.Data.V == nil {
			x.Data.V = map[string]any{}
		}
		x.Data.V[strconv.FormatInt(f.ID, 10)] = to
		db.Save(ctx, a.DB, x, "data")
	}
}
