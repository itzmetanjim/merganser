package web

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (w *Web) repoProjects(p *Page) error {
	if !w.S.Cfg.Components.Projects || p.Repo.Settings.V.NoProjects {
		return core.ErrNotFound
	}
	l, err := w.S.RepoProjects(p.Ctx, p.Repo.ID)
	if err != nil {
		return err
	}
	d := M{"Tab": "projects", "Title": "Projects", "Projects": l}
	if p.Can("write") {
		all, _ := w.S.Projects(p.Ctx, p.Repo.OwnerID, nil)
		var free []*core.Project
		for _, x := range all {
			if !slices.ContainsFunc(l, func(y *core.Project) bool { return x.ID == y.ID }) {
				free = append(free, x)
			}
		}
		d["Free"] = free
	}
	return p.Render("projects/repo", d)
}

func (w *Web) repoProjectLink(p *Page) error {
	x, err := w.S.ProjectByID(p.Ctx, p.FN("project"))
	if err != nil {
		return err
	}
	if err := w.S.LinkProject(p.Ctx, x, p.Repo, p.F("on") != "0"); err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) projectNew(p *Page) error {
	o, err := w.S.UserByLogin(p.Ctx, p.Login("owner"))
	if err != nil {
		return err
	}
	x, err := w.S.CreateProject(p.Ctx, o, p.F("title"))
	if err != nil {
		return err
	}
	if id := p.FN("repo"); id != 0 {
		r, err := w.S.RepoByID(p.Ctx, id)
		if err != nil {
			return err
		}
		if err := w.S.LinkProject(p.Ctx, x, r, true); err != nil {
			return err
		}
	}
	return p.Go(p.ProjectPath(x))
}

// inProject registers a page of a project under both kinds of owner.
func (w *Web) inProject(method, pattern string, h func(p *Page, x *core.Project) error) {
	f := func(p *Page) error {
		if !w.S.Cfg.Components.Projects {
			return core.ErrNotFound
		}
		login := p.V("org") + p.V("login")
		o, err := w.S.UserByLogin(p.Ctx, login)
		if err != nil {
			return err
		}
		x, err := w.S.Project(p.Ctx, o.ID, p.N("n"))
		if err != nil {
			if p.User == nil {
				return core.ErrLogin
			}
			return err
		}
		p.Org = o
		if method == "POST" && p.User == nil {
			return core.ErrLogin
		}
		return h(p, x)
	}
	w.Handle(method, "/orgs/{org}/projects/{n}"+pattern, f)
	w.Handle(method, "/users/{login}/projects/{n}"+pattern, f)
}

// itemRow is a row of a project as it is drawn.
type itemRow struct {
	*core.ProjectItem
	I    *IssueRow
	Name string
	vals map[int64]string
}

// Val is the text in a column.
func (x *itemRow) Val(f *core.ProjectField) string { return x.vals[f.ID] }

// Raw is the value as a form needs it.
func (x *itemRow) Raw(f *core.ProjectField) string {
	v, ok := x.Data.V[itoa(f.ID)]
	if !ok {
		return ""
	}
	if n, ok := v.(float64); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

type itemGroup struct {
	Key, Name, Color string
	L                []*itemRow
	Sum              string
}

func (w *Web) itemRows(p *Page, x *core.Project, l []*core.ProjectItem, fields []*core.ProjectField) ([]*itemRow, error) {
	var ids []int64
	for _, i := range l {
		if i.IssueID != 0 {
			ids = append(ids, i.IssueID)
		}
	}
	byID := map[int64]*IssueRow{}
	if len(ids) > 0 {
		is, err := db.Many[core.Issue](p.Ctx, w.S.DB, "WHERE t.id IN (?)", ids)
		if err != nil {
			return nil, err
		}
		rows, err := p.issueRows(is)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			byID[r.ID] = r
		}
	}
	var out []*itemRow
	for _, i := range l {
		r := &itemRow{ProjectItem: i, Name: i.Title, vals: map[int64]string{}}
		if i.IssueID != 0 {
			if r.I = byID[i.IssueID]; r.I == nil {
				continue
			}
			r.Name = r.I.Title
		}
		for _, f := range fields {
			switch {
			case f.CustomField():
				r.vals[f.ID] = i.Value(f)
			case r.I == nil:
			case f.DataType == "MILESTONE" && r.I.Milestone != nil:
				r.vals[f.ID] = r.I.Milestone.Title
			case f.DataType == "REPOSITORY":
				r.vals[f.ID] = r.I.R.Full()
			case f.DataType == "ASSIGNEES":
				var n []string
				for _, u := range r.I.Assignees {
					n = append(n, u.Login)
				}
				r.vals[f.ID] = strings.Join(n, ", ")
			case f.DataType == "LABELS":
				var n []string
				for _, u := range r.I.Labels {
					n = append(n, u.Name)
				}
				r.vals[f.ID] = strings.Join(n, ", ")
			case f.DataType == "PARENT_ISSUE" && r.I.ParentID != 0:
				if y, _, err := w.S.IssueByID(p.Ctx, r.I.ParentID); err == nil {
					r.vals[f.ID] = y.Title
				}
			case f.DataType == "SUB_ISSUES_PROGRESS" && r.I.Subs[1] > 0:
				r.vals[f.ID] = fmt.Sprintf("%d of %d", r.I.Subs[0], r.I.Subs[1])
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func fieldOf(l []*core.ProjectField, id int64) *core.ProjectField {
	for _, f := range l {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// view settings live in the view's data.
func viewNum(v *core.ProjectView, k string) int64 { return whole(v.Data.V[k]) }

var optionColors = map[string]string{"GRAY": "#7d8a83", "BLUE": "#3b78b5", "GREEN": "#2f8f57", "YELLOW": "#c79a1b", "ORANGE": "#d0732c", "RED": "#c4452f", "PINK": "#c25a92", "PURPLE": "#7a5cab"}

func (w *Web) project(p *Page, x *core.Project) error {
	s := w.S
	fields, err := s.ProjectFields(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	views, err := s.ProjectViews(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	if len(views) == 0 {
		return core.ErrNotFound
	}
	v := views[0]
	if n := p.N("view"); n != 0 {
		i := slices.IndexFunc(views, func(y *core.ProjectView) bool { return y.Number == n })
		if i < 0 {
			return core.ErrNotFound
		}
		v = views[i]
	}
	l, err := s.ProjectItems(p.Ctx, x.ID, false)
	if err != nil {
		return err
	}
	q := v.Filter
	if p.R.URL.Query().Has("q") {
		q = p.Q("q")
	}
	d := M{"Title": x.Title, "X": x, "Fields": fields, "Views": views, "V": v, "Q": q, "Base": p.ProjectPath(x), "MayWrite": s.ProjectRole(p.Ctx, x) >= core.Write && !x.Closed, "Admin": s.ProjectRole(p.Ctx, x) >= core.Admin, "Colors": optionColors}
	if q != "" {
		f, err := s.FilterItems(p.Ctx, x, l, q)
		if err != nil {
			if core.StatusOf(err) >= 500 {
				return err
			}
			d["Bad"] = err.Error()
		} else {
			l = f
		}
	}
	rows, err := w.itemRows(p, x, l, fields)
	if err != nil {
		return err
	}
	if f := fieldOf(fields, viewNum(v, "sort")); f != nil {
		desc := v.Data.V["desc"] == true
		slices.SortStableFunc(rows, func(a, b *itemRow) int {
			c := compareVal(f, a, b)
			if desc {
				c = -c
			}
			return c
		})
		d["SortBy"] = f.ID
		d["Desc"] = desc
	}
	var picks []*core.ProjectField // fields to group or build lanes by
	for _, f := range fields {
		if f.DataType == "SINGLE_SELECT" || f.DataType == "ITERATION" {
			picks = append(picks, f)
		}
	}
	d["Picks"], d["N"] = picks, len(rows)
	group := fieldOf(fields, viewNum(v, "group"))
	switch v.Layout {
	case "board":
		c := fieldOf(fields, viewNum(v, "column"))
		if c == nil && len(picks) > 0 {
			c = picks[0]
		}
		d["Column"] = c
		if c != nil {
			d["Lanes"] = groupItems(rows, c, true)
		}
	case "roadmap":
		w.roadmap(p, d, rows, fields, v)
	default:
		show := fields
		if ids, ok := v.Data.V["fields"].([]any); ok && len(ids) > 0 {
			show = nil
			for _, id := range ids {
				if f := fieldOf(fields, whole(id)); f != nil {
					show = append(show, f)
				}
			}
		} else {
			show = nil
			for _, f := range fields {
				if f.CustomField() || f.DataType == "ASSIGNEES" || f.DataType == "LABELS" || f.DataType == "MILESTONE" {
					show = append(show, f)
				}
			}
		}
		show = slices.DeleteFunc(slices.Clone(show), func(f *core.ProjectField) bool { return f.DataType == "TITLE" })
		d["Show"] = show
		if group != nil {
			d["Groups"], d["GroupBy"] = groupItems(rows, group, false), group.ID
		} else {
			d["Groups"] = []*itemGroup{{L: rows}}
		}
	}
	if id := whole(p.Q("item")); id != 0 {
		if i := slices.IndexFunc(rows, func(r *itemRow) bool { return r.ID == id }); i >= 0 {
			d["Item"] = rows[i]
			if repos, err := s.Projects(p.Ctx, x.OwnerID, nil); err == nil && repos != nil {
				d["Repos"], _, _ = s.Repos(p.Ctx, core.RepoFilter{Owner: x.OwnerID, Sort: "pushed", Per: 50, Page: 1})
			}
		}
	}
	return p.Render("projects/view", d)
}

func compareVal(f *core.ProjectField, a, b *itemRow) int {
	x, y := a.Val(f), b.Val(f)
	if (x == "") != (y == "") { // empty ones last
		if x == "" {
			return 1
		}
		return -1
	}
	switch f.DataType {
	case "NUMBER":
		m, _ := strconv.ParseFloat(x, 64)
		n, _ := strconv.ParseFloat(y, 64)
		return cmp.Compare(m, n)
	case "SINGLE_SELECT", "ITERATION":
		at := func(s string) int {
			return slices.IndexFunc(f.Options.V, func(o core.Option) bool { return o.Name == s })
		}
		return cmp.Compare(at(x), at(y))
	}
	return strings.Compare(strings.ToLower(x), strings.ToLower(y))
}

func groupItems(rows []*itemRow, f *core.ProjectField, empty bool) []*itemGroup {
	var out []*itemGroup
	at := map[string]*itemGroup{}
	none := &itemGroup{Name: "No " + strings.ToLower(f.Name), Color: "GRAY"}
	at[""] = none
	for _, o := range f.Options.V {
		g := &itemGroup{Key: o.ID, Name: o.Name, Color: o.Color}
		at[o.Name] = g
		out = append(out, g)
	}
	for _, r := range rows {
		v := r.Val(f)
		g := at[v]
		if g == nil {
			g = &itemGroup{Key: v, Name: v, Color: "GRAY"}
			at[v] = g
			out = append(out, g)
		}
		g.L = append(g.L, r)
	}
	if len(none.L) > 0 || len(f.Options.V) == 0 {
		out = append([]*itemGroup{none}, out...)
	}
	if !empty {
		out = slices.DeleteFunc(out, func(g *itemGroup) bool { return len(g.L) == 0 })
	}
	return out
}

type roadBar struct {
	*itemRow
	Left, Width float64
	From, To    string
}

func (w *Web) roadmap(p *Page, d M, rows []*itemRow, fields []*core.ProjectField, v *core.ProjectView) {
	day := func(s string) time.Time { t, _ := time.Parse(time.DateOnly, s); return t }
	start, end := fieldOf(fields, viewNum(v, "start")), fieldOf(fields, viewNum(v, "end"))
	var dates, spans []*core.ProjectField
	for _, f := range fields {
		if f.DataType == "DATE" {
			dates = append(dates, f)
		}
		if f.DataType == "ITERATION" {
			spans = append(spans, f)
		}
	}
	if start == nil && end == nil {
		if len(dates) > 0 {
			start, end = dates[0], dates[len(dates)-1]
		} else if len(spans) > 0 {
			start, end = spans[0], spans[0]
		}
	}
	d["Dates"] = append(dates, spans...)
	if start != nil {
		d["Start"] = start.ID
	}
	if end != nil {
		d["End"] = end.ID
	}
	at := func(r *itemRow, f *core.ProjectField, last bool) time.Time {
		if f == nil {
			return time.Time{}
		}
		if f.DataType == "ITERATION" {
			for _, o := range f.Options.V {
				if o.Name == r.Val(f) {
					t := day(o.StartDate)
					if last {
						t = t.AddDate(0, 0, max(0, o.Duration-1))
					}
					return t
				}
			}
			return time.Time{}
		}
		return day(r.Val(f))
	}
	type span struct {
		r    *itemRow
		a, b time.Time
	}
	now := time.Now().UTC().Truncate(24 * time.Hour)
	lo, hi := now.AddDate(0, -1, 0), now.AddDate(0, 2, 0)
	var l []span
	var none []*itemRow
	for _, r := range rows {
		a, b := at(r, start, false), at(r, end, true)
		if a.IsZero() && b.IsZero() && r.I != nil && r.I.Milestone != nil && r.I.Milestone.DueOn > 0 {
			b = time.Unix(r.I.Milestone.DueOn, 0).UTC().Truncate(24 * time.Hour)
		}
		if a.IsZero() && b.IsZero() {
			none = append(none, r)
			continue
		}
		if a.IsZero() {
			a = b.AddDate(0, 0, -6)
		}
		if b.IsZero() || b.Before(a) {
			b = a.AddDate(0, 0, 6)
		}
		if a.Before(lo) {
			lo = a
		}
		if b.After(hi) {
			hi = b
		}
		l = append(l, span{r, a, b})
	}
	lo = time.Date(lo.Year(), lo.Month(), 1, 0, 0, 0, 0, time.UTC)
	hi = time.Date(hi.Year(), hi.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	all := hi.Sub(lo).Hours()
	pc := func(t time.Time) float64 { return t.Sub(lo).Hours() / all * 100 }
	var months []M
	for t := lo; t.Before(hi); t = t.AddDate(0, 1, 0) {
		n := t.Format("Jan")
		if t.Month() == 1 || t.Equal(lo) {
			n = t.Format("Jan 2006")
		}
		months = append(months, M{"Name": n, "Left": pc(t), "Width": pc(t.AddDate(0, 1, 0)) - pc(t)})
	}
	var bars []roadBar
	for _, x := range l {
		bars = append(bars, roadBar{x.r, pc(x.a), pc(x.b.AddDate(0, 0, 1)) - pc(x.a), x.a.Format("2 Jan"), x.b.Format("2 Jan")})
	}
	slices.SortStableFunc(bars, func(a, b roadBar) int { return cmp.Compare(a.Left, b.Left) })
	d["Months"], d["Bars"], d["Undated"], d["Today"] = months, bars, none, pc(now)
}

func (w *Web) projectSettings(p *Page, x *core.Project) error {
	if err := w.S.NeedProject(p.Ctx, x, core.Admin); err != nil {
		return err
	}
	fields, err := w.S.ProjectFields(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	links, _ := db.Many[core.Repo](p.Ctx, w.S.DB, "WHERE t.id IN (SELECT repo_id FROM project_repos WHERE project_id=?) ORDER BY t.lower_name", x.ID)
	for _, r := range links {
		w.S.Owner(p.Ctx, r)
	}
	old, err := w.S.ProjectItems(p.Ctx, x.ID, true)
	if err != nil {
		return err
	}
	rows, err := w.itemRows(p, x, slices.DeleteFunc(old, func(i *core.ProjectItem) bool { return !i.Archived }), nil)
	if err != nil {
		return err
	}
	return p.Render("projects/settings", M{"Title": "Settings of " + x.Title, "X": x, "Fields": fields, "Base": p.ProjectPath(x), "Links": links, "Archived": rows, "Colors": optionColors})
}

// reIssue is what names an issue rather than being the title of a draft.
var reIssue = regexp.MustCompile(`^(?:[\w.-]+/[\w.-]+)?#\d+$`)

func (w *Web) projectAct(p *Page, x *core.Project) error {
	s, base := w.S, p.ProjectPath(x)
	if err := s.NeedProject(p.Ctx, x, core.Read); err != nil {
		return err
	}
	item := func() (*core.ProjectItem, error) {
		i, y, err := s.ItemByID(p.Ctx, p.FN("item"))
		if err != nil || y.ID != x.ID {
			return nil, core.ErrNotFound
		}
		return i, nil
	}
	fields, err := s.ProjectFields(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	// Whoever works in one view stays there, and an open draft closes.
	stay := func(msg ...string) error {
		to := base
		if u, err := url.Parse(p.referer()); err == nil && strings.HasPrefix(u.Path, base) && !strings.HasSuffix(u.Path, "/settings") {
			q := u.Query()
			q.Del("item")
			if to = u.Path; len(q) > 0 {
				to += "?" + q.Encode()
			}
		}
		return p.Go(to, msg...)
	}
	switch p.V("act") {
	case "add":
		t := p.F("what")
		var i *core.Issue
		if reIssue.MatchString(t) || strings.HasPrefix(t, s.Cfg.Instance.URL+"/") {
			if t[0] == '#' {
				// The number alone is enough when there is one repository.
				l, _ := db.Vals[int64](p.Ctx, s.DB, "SELECT repo_id FROM project_repos WHERE project_id=?", x.ID)
				var r *core.Repo
				if len(l) == 1 {
					r, _ = s.RepoByID(p.Ctx, l[0])
				}
				if r == nil {
					return core.Bad(422, "Say which repository as well, as in owner/name%s.", t)
				}
				t = r.Full() + t
			}
			if i, err = p.findIssue(t); err != nil {
				return err
			}
		}
		if t == "" {
			return core.Bad(422, "Write a title, or something like owner/name#12.")
		}
		it, err := s.AddItem(p.Ctx, x, i, t, "")
		if err != nil {
			return err
		}
		if f := fieldOf(fields, p.FN("field")); f != nil && p.F("value") != "" {
			if err := s.SetItem(p.Ctx, x, it, f, p.F("value")); err != nil {
				return err
			}
		}
		return p.Back()
	case "set":
		it, err := item()
		if err != nil {
			return err
		}
		f := fieldOf(fields, p.FN("field"))
		if f == nil {
			return core.ErrNotFound
		}
		var v any = p.F("value")
		if v == "" {
			v = nil
		}
		if err := s.SetItem(p.Ctx, x, it, f, v); err != nil {
			return err
		}
	case "move":
		it, err := item()
		if err != nil {
			return err
		}
		if f := fieldOf(fields, p.FN("field")); f != nil {
			var v any = p.F("lane")
			if v == "" {
				v = nil
			}
			if err := s.SetItem(p.Ctx, x, it, f, v); err != nil {
				return err
			}
		}
		if err := s.MoveItem(p.Ctx, x, it, p.FN("after")); err != nil {
			return err
		}
	case "card":
		// The menu of a card does what dragging does, for a phone and the keyboard.
		it, err := item()
		if err != nil {
			return err
		}
		do := p.F("do")
		lane, ok := strings.CutPrefix(do, "to:")
		switch {
		case ok:
			f := fieldOf(fields, p.FN("field"))
			if f == nil {
				return core.ErrNotFound
			}
			var v any = lane
			if lane == "" {
				v = nil
			}
			err = s.SetItem(p.Ctx, x, it, f, v)
		case do == "archive":
			if err = s.ArchiveItem(p.Ctx, x, it, true); err == nil {
				return stay("Archived. You find it in the settings of the project.")
			}
		case do == "remove":
			err = s.DeleteItem(p.Ctx, x, it)
		default:
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		return stay()
	case "draft":
		it, err := item()
		if err != nil {
			return err
		}
		if it.Kind != "DRAFT_ISSUE" {
			return core.ErrNotFound
		}
		if err := s.NeedProject(p.Ctx, x, core.Write); err != nil {
			return err
		}
		if t := p.F("title"); t != "" {
			it.Title = t
		}
		if len(it.Title) > 1024 {
			return core.Bad(422, "The title is too long.")
		}
		it.Body, it.UpdatedAt = p.Text("body"), db.Now()
		if err := db.Save(p.Ctx, s.DB, it, "title", "body", "updated_at"); err != nil {
			return err
		}
		return stay()
	case "issue":
		it, err := item()
		if err != nil {
			return err
		}
		r, err := s.RepoByID(p.Ctx, p.FN("repo"))
		if err != nil {
			return err
		}
		i, err := s.ConvertDraft(p.Ctx, x, it, r)
		if err != nil {
			return err
		}
		return p.Go(issuePath(r, i))
	case "archive", "restore", "remove":
		it, err := item()
		if err != nil {
			return err
		}
		if p.V("act") == "remove" {
			err = s.DeleteItem(p.Ctx, x, it)
		} else {
			err = s.ArchiveItem(p.Ctx, x, it, p.V("act") == "archive")
		}
		if err != nil {
			return err
		}
		switch p.V("act") {
		case "archive":
			return stay("Archived. You find it in the settings of the project.")
		case "remove":
			return stay()
		}
	case "view":
		v := &core.ProjectView{Layout: p.F("layout"), Name: p.F("name")}
		if id := p.FN("view"); id != 0 {
			vs, err := s.ProjectViews(p.Ctx, x.ID)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(vs, func(y *core.ProjectView) bool { return y.ID == id })
			if i < 0 {
				return core.ErrNotFound
			}
			v = vs[i]
			if p.F("do") == "delete" {
				if err := s.DeleteProjectView(p.Ctx, x, v); err != nil {
					return err
				}
				return p.Go(base)
			}
		}
		if v.Data.V == nil {
			v.Data.V = map[string]any{}
		}
		for _, k := range []string{"name", "layout", "filter"} {
			if p.R.Form.Has(k) {
				switch k {
				case "name":
					v.Name = p.F(k)
				case "layout":
					v.Layout = p.F(k)
				case "filter":
					v.Filter = p.F(k)
				}
			}
		}
		for _, k := range []string{"column", "group", "sort", "start", "end"} {
			if p.R.Form.Has(k) {
				v.Data.V[k] = float64(p.FN(k))
			}
		}
		if p.R.Form.Has("sort") {
			v.Data.V["desc"] = p.On("desc")
		}
		if p.On("choose") {
			var ids []any
			for _, id := range p.Fs("show") {
				ids = append(ids, float64(whole(id)))
			}
			v.Data.V["fields"] = ids
		}
		if err := s.SaveProjectView(p.Ctx, x, v); err != nil {
			return err
		}
		return p.Go(base + "/views/" + itoa(v.Number))
	case "field":
		f := &core.ProjectField{DataType: p.F("type")}
		if id := p.FN("field"); id != 0 {
			if f = fieldOf(fields, id); f == nil {
				return core.ErrNotFound
			}
			if p.F("do") == "delete" {
				if err := s.DeleteProjectField(p.Ctx, x, f); err != nil {
					return err
				}
				return p.Back("Deleted the field.")
			}
		}
		f.Name = p.F("name")
		if f.DataType == "SINGLE_SELECT" || f.DataType == "ITERATION" {
			was := f.Options.V
			f.Options.V = nil
			ids, names, colors, starts, days := p.R.Form["oid"], p.R.Form["oname"], p.R.Form["ocolor"], p.R.Form["ostart"], p.R.Form["odays"]
			for i, n := range names {
				if n = strings.TrimSpace(n); n == "" {
					continue
				}
				o := core.Option{Name: n}
				if i < len(ids) {
					for _, y := range was {
						if y.ID == ids[i] {
							o = y
							o.Name = n
						}
					}
				}
				if i < len(colors) {
					o.Color = colors[i]
				}
				if i < len(starts) {
					o.StartDate = starts[i]
				}
				if i < len(days) {
					o.Duration = int(whole(days[i]))
				}
				f.Options.V = append(f.Options.V, o)
			}
		}
		if err := s.SaveProjectField(p.Ctx, x, f); err != nil {
			return err
		}
		msg := "Saved " + f.Name + "."
		if (f.DataType == "SINGLE_SELECT" || f.DataType == "ITERATION") && len(f.Options.V) == 0 {
			msg = f.Name + " is there. Now add what can be picked."
		}
		return p.Go(base+"/settings?field="+itoa(f.ID)+"#field-"+itoa(f.ID), msg)
	case "settings":
		x.Title, x.Desc, x.Readme, x.Public = p.F("title"), p.F("description"), p.Text("readme"), p.F("public") == "1"
		if err := s.SaveProject(p.Ctx, x); err != nil {
			return err
		}
		return p.Back("Saved.")
	case "close", "open":
		x.Closed = p.V("act") == "close"
		if err := s.SaveProject(p.Ctx, x); err != nil {
			return err
		}
		return p.Go(base)
	case "link", "unlink":
		r, err := s.Repo(p.Ctx, before(p.F("repo"), "/"), after(p.F("repo"), "/"), core.Read, "")
		if err != nil {
			return core.Bad(404, "There is no repository %s.", p.F("repo"))
		}
		if err := s.LinkProject(p.Ctx, x, r, p.V("act") == "link"); err != nil {
			return err
		}
	case "copy":
		o, err := s.UserByLogin(p.Ctx, p.Login("owner"))
		if err != nil {
			return err
		}
		y, err := s.CopyProject(p.Ctx, x, o, p.F("title"), p.On("drafts"))
		if err != nil {
			return err
		}
		return p.Go(p.ProjectPath(y))
	case "delete":
		if err := s.DeleteProject(p.Ctx, x); err != nil {
			return err
		}
		return p.Go("/"+p.Org.Login+"?tab=projects", "Deleted the project "+x.Title+".")
	default:
		return core.ErrNotFound
	}
	return p.Back()
}

func before(s, sep string) string { a, _, _ := strings.Cut(s, sep); return a }
func after(s, sep string) string  { _, b, _ := strings.Cut(s, sep); return b }
