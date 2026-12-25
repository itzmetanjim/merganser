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

// Project is a project board.
func (x Render) Project(p *core.Project) M {
	st := "open"
	if p.Closed {
		st = "closed"
	}
	return M{"id": p.ID, "node_id": node.ID("PVT", p.ID), "owner": x.UserID(p.OwnerID), "creator": x.UserID(p.CreatorID), "title": p.Title, "description": null(p.Readme), "short_description": null(p.Desc), "public": p.Public, "number": p.Number, "state": st, "is_template": p.Template,
		"closed_at": core.ISO(p.ClosedAt), "created_at": core.ISO(p.CreatedAt), "updated_at": core.ISO(p.UpdatedAt), "deleted_at": nil, "deleted_by": nil}
}

func (x Render) projectURL(p *core.Project) string {
	o := x.S.UserByID(x.Ctx, p.OwnerID)
	if o.IsOrg() {
		return x.API("/orgs/%s/projectsV2/%d", o.Login, p.Number)
	}
	return x.API("/users/%s/projectsV2/%d", o.Login, p.Number)
}

// ProjectField is a column of a project.
func (x Render) ProjectField(p *core.Project, f *core.ProjectField) M {
	m := M{"id": f.ID, "node_id": node.ID("PVTF", f.ID), "project_url": x.projectURL(p), "name": f.Name, "data_type": strings.ToLower(f.DataType), "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.UpdatedAt)}
	text := func(s string) M { return M{"raw": s, "html": s} }
	switch f.DataType {
	case "SINGLE_SELECT":
		m["options"] = list(f.Options.V, func(o core.Option) any {
			return M{"id": o.ID, "name": text(o.Name), "color": o.Color, "description": text(o.Desc)}
		})
	case "ITERATION":
		d := 14
		if len(f.Options.V) > 0 && f.Options.V[0].Duration > 0 {
			d = f.Options.V[0].Duration
		}
		m["configuration"] = M{"start_day": 1, "duration": d, "iterations": list(f.Options.V, func(o core.Option) any {
			return M{"id": o.ID, "title": text(o.Name), "start_date": o.StartDate, "duration": o.Duration, "completed": false}
		})}
	}
	return m
}

// ProjectItem is a row of a project.
func (x Render) ProjectItem(p *core.Project, i *core.ProjectItem, fields []*core.ProjectField) M {
	u := x.projectURL(p)
	m := M{"id": i.ID, "node_id": node.ID("PVTI", i.ID), "project_url": u, "content_type": map[string]string{"ISSUE": "Issue", "PULL_REQUEST": "PullRequest", "DRAFT_ISSUE": "DraftIssue"}[i.Kind], "content": nil, "creator": x.UserID(i.CreatorID), "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt), "archived_at": nil, "item_url": fmt.Sprintf("%s/items/%d", u, i.ID)}
	if i.Archived {
		m["archived_at"] = core.ISO(i.UpdatedAt)
	}
	title := i.Title
	if i.IssueID == 0 {
		m["content"] = M{"id": i.ID, "node_id": node.ID("DI", i.ID), "title": i.Title, "body": null(i.Body), "user": x.UserID(i.CreatorID), "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt)}
	} else if s, r, err := x.S.IssueByID(x.Ctx, i.IssueID); err == nil {
		title = s.Title
		if s.IsPull {
			if q, err := x.S.PullOf(x.Ctx, s); err == nil {
				m["content"] = x.Pull(r, q)
			}
		} else {
			m["content"] = x.Issue(r, s)
		}
	}
	if fields != nil {
		out := []any{}
		for _, f := range fields {
			v := any(nil)
			switch {
			case f.DataType == "TITLE":
				v = M{"raw": title, "html": title}
			case f.CustomField():
				raw, ok := i.Data.V[strconv.FormatInt(f.ID, 10)]
				if !ok {
					break
				}
				v = raw
				if f.DataType == "SINGLE_SELECT" || f.DataType == "ITERATION" {
					for _, o := range f.Options.V {
						if o.ID == raw {
							v = M{"id": o.ID, "name": M{"raw": o.Name, "html": o.Name}, "color": o.Color, "description": M{"raw": o.Desc, "html": o.Desc}}
							if f.DataType == "ITERATION" {
								v = M{"id": o.ID, "title": M{"raw": o.Name, "html": o.Name}, "start_date": o.StartDate, "duration": o.Duration}
							}
						}
					}
				} else if f.DataType == "TEXT" {
					v = M{"raw": raw, "html": raw}
				}
			}
			out = append(out, M{"id": f.ID, "name": f.Name, "data_type": strings.ToLower(f.DataType), "value": v})
		}
		m["fields"] = out
	}
	return m
}

func (a *API) projects() {
	reg := func(base string, own func(c *Ctx) (*core.User, error)) {
		a.handle("GET", base+"/projectsV2", func(c *Ctx) error {
			o, err := own(c)
			if err != nil {
				return err
			}
			l, err := c.S.Projects(c.Ctx, o.ID, nil)
			if err != nil {
				return err
			}
			if q := strings.ToLower(c.Q("q")); q != "" {
				l = slices.DeleteFunc(l, func(p *core.Project) bool { return !strings.Contains(strings.ToLower(p.Title), q) })
			}
			return List(c, l, func(p *core.Project) any { return c.r().Project(p) })
		})
		proj := func(method, path string, h func(c *Ctx, p *core.Project) error) {
			a.handle(method, base+"/projectsV2/{project_number}"+path, func(c *Ctx) error {
				o, err := own(c)
				if err != nil {
					return err
				}
				p, err := c.S.Project(c.Ctx, o.ID, c.Int("project_number"))
				if err != nil {
					return err
				}
				return h(c, p)
			})
		}
		proj("GET", "", func(c *Ctx, p *core.Project) error { return c.OK(c.r().Project(p)) })
		proj("GET", "/fields", func(c *Ctx, p *core.Project) error {
			l, err := c.S.ProjectFields(c.Ctx, p.ID)
			if err != nil {
				return err
			}
			return List(c, l, func(f *core.ProjectField) any { return c.r().ProjectField(p, f) })
		})
		proj("POST", "/fields", func(c *Ctx, p *core.Project) error {
			var b struct {
				Name    string
				Type    string `json:"data_type"`
				Options []struct {
					Name        any
					Color       string
					Description any
				} `json:"single_select_options"`
				Iteration struct {
					Start      string `json:"start_date"`
					Duration   int
					Iterations []struct {
						Title, Start string
						Duration     int
					}
				} `json:"iteration_configuration"`
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			f := &core.ProjectField{Name: b.Name, DataType: strings.ToUpper(b.Type)}
			text := func(v any) string {
				if m, ok := v.(M); ok {
					v = m["raw"]
				}
				s, _ := v.(string)
				return s
			}
			for _, o := range b.Options {
				f.Options.V = append(f.Options.V, core.Option{Name: text(o.Name), Color: o.Color, Desc: text(o.Description)})
			}
			for _, o := range b.Iteration.Iterations {
				f.Options.V = append(f.Options.V, core.Option{Name: o.Title, StartDate: pick(o.Start, b.Iteration.Start), Duration: max(o.Duration, b.Iteration.Duration)})
			}
			if err := c.S.SaveProjectField(c.Ctx, p, f); err != nil {
				return err
			}
			return c.JSON(201, c.r().ProjectField(p, f))
		})
		proj("GET", "/fields/{field_id}", func(c *Ctx, p *core.Project) error {
			f, err := db.ByID[core.ProjectField](c.Ctx, c.S.DB, c.Int("field_id"))
			if err != nil || f.ProjectID != p.ID {
				return core.ErrNotFound
			}
			return c.OK(c.r().ProjectField(p, f))
		})
		// Which fields come with the rows: the title, or those asked for.
		chosen := func(c *Ctx, p *core.Project) ([]*core.ProjectField, error) {
			l, err := c.S.ProjectFields(c.Ctx, p.ID)
			if err != nil {
				return nil, err
			}
			want := c.R.URL.Query()["fields[]"]
			if s := c.Q("fields"); s != "" {
				want = append(want, strings.Split(s, ",")...)
			}
			return slices.DeleteFunc(l, func(f *core.ProjectField) bool {
				if len(want) == 0 {
					return f.DataType != "TITLE"
				}
				return !slices.Contains(want, strconv.FormatInt(f.ID, 10))
			}), nil
		}
		items := func(c *Ctx, p *core.Project) error {
			fs, err := chosen(c, p)
			if err != nil {
				return err
			}
			l, err := c.S.ProjectItems(c.Ctx, p.ID, false)
			if err != nil {
				return err
			}
			return List(c, l, func(i *core.ProjectItem) any { return c.r().ProjectItem(p, i, fs) })
		}
		proj("GET", "/items", items)
		proj("GET", "/views/{view_number}/items", items)
		proj("POST", "/items", func(c *Ctx, p *core.Project) error {
			var b struct {
				Type        string
				ID          int64
				Owner, Repo string
				Number      int64
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			var i *core.Issue
			var err error
			if b.ID != 0 {
				if b.Type == "PullRequest" {
					q, e := db.ByID[core.Pull](c.Ctx, c.S.DB, b.ID)
					if e != nil {
						return core.ErrNotFound
					}
					b.ID = q.IssueID
				}
				i, _, err = c.S.IssueByID(c.Ctx, b.ID)
			} else {
				var r *core.Repo
				if r, err = c.S.Repo(c.Ctx, b.Owner, b.Repo, core.Read, "issues"); err == nil {
					i, err = c.S.IssueByNumber(c.Ctx, r, b.Number)
				}
			}
			if err != nil {
				return err
			}
			x, err := c.S.AddItem(c.Ctx, p, i, "", "")
			if err != nil {
				return err
			}
			return c.JSON(201, c.r().ProjectItem(p, x, nil))
		})
		proj("POST", "/drafts", func(c *Ctx, p *core.Project) error {
			var b struct{ Title, Body string }
			if err := c.Decode(&b); err != nil {
				return err
			}
			x, err := c.S.AddItem(c.Ctx, p, nil, b.Title, b.Body)
			if err != nil {
				return err
			}
			return c.JSON(201, c.r().ProjectItem(p, x, nil))
		})
		proj("POST", "/views", func(c *Ctx, p *core.Project) error {
			var b struct {
				Name, Layout, Filter string
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			v := &core.ProjectView{Name: b.Name, Layout: pick(b.Layout, "table"), Filter: b.Filter}
			if err := c.S.SaveProjectView(c.Ctx, p, v); err != nil {
				return err
			}
			x := c.r()
			return c.JSON(201, M{"id": v.ID, "node_id": node.ID("PVTV", v.ID), "number": v.Number, "name": v.Name, "layout": v.Layout, "filter": null(v.Filter), "project_url": x.projectURL(p), "html_url": x.ProjectWeb(p) + "/views/" + strconv.FormatInt(v.Number, 10), "creator": x.UserID(c.Viewer().ID()), "created_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "visible_fields": []any{}, "sort_by": []any{}, "group_by": []any{}, "vertical_group_by": []any{}})
		})
		item := func(method string, h func(c *Ctx, p *core.Project, i *core.ProjectItem) error) {
			proj(method, "/items/{item_id}", func(c *Ctx, p *core.Project) error {
				i, q, err := c.S.ItemByID(c.Ctx, c.Int("item_id"))
				if err != nil || q.ID != p.ID {
					return core.ErrNotFound
				}
				return h(c, p, i)
			})
		}
		show := func(c *Ctx, p *core.Project, i *core.ProjectItem) error {
			fs, err := chosen(c, p)
			if err != nil {
				return err
			}
			return c.OK(c.r().ProjectItem(p, i, fs))
		}
		item("GET", show)
		item("PATCH", func(c *Ctx, p *core.Project, i *core.ProjectItem) error {
			var b struct {
				Archived *bool
				Fields   []struct {
					ID    int64
					Value any
				}
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			for _, v := range b.Fields {
				f, err := db.ByID[core.ProjectField](c.Ctx, c.S.DB, v.ID)
				if err != nil {
					return core.ErrNotFound
				}
				if err := c.S.SetItem(c.Ctx, p, i, f, v.Value); err != nil {
					return err
				}
			}
			if b.Archived != nil {
				if err := c.S.ArchiveItem(c.Ctx, p, i, *b.Archived); err != nil {
					return err
				}
			}
			return show(c, p, i)
		})
		item("DELETE", func(c *Ctx, p *core.Project, i *core.ProjectItem) error {
			if err := c.S.DeleteItem(c.Ctx, p, i); err != nil {
				return err
			}
			return c.None()
		})
	}
	reg("/users/{username}", func(c *Ctx) (*core.User, error) { return c.S.UserByLogin(c.Ctx, c.P["username"]) })
	reg("/user/{user_id}", func(c *Ctx) (*core.User, error) {
		return db.ByID[core.User](c.Ctx, c.S.DB, c.Int("user_id"))
	})
	if a.S.Cfg.Components.Orgs {
		reg("/orgs/{org}", func(c *Ctx) (*core.User, error) { return c.S.Org(c.Ctx, c.P["org"]) })
	}
}

// ProjectWeb is the page of a project.
func (x Render) ProjectWeb(p *core.Project) string {
	o := x.S.UserByID(x.Ctx, p.OwnerID)
	return x.Web("/%s/%s/projects/%d", map[bool]string{true: "orgs", false: "users"}[o.IsOrg()], o.Login, p.Number)
}
