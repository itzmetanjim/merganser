package importer

import (
	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (x *Importer) json(c *api.Ctx, i *Import) M {
	r := c.Render()
	m := M{"id": i.ID, "url": r.API("/imports/%d", i.ID), "html_url": r.Web("/imports/%d", i.ID), "source": i.URL, "status": i.Status, "status_text": i.Step, "message": nil, "report": i.Report.V, "created_at": core.ISO(i.CreatedAt), "updated_at": core.ISO(i.UpdatedAt), "completed_at": core.ISO(i.DoneAt)}
	if i.Report.V == nil {
		m["report"] = []Line{}
	}
	if i.Message != "" {
		m["message"] = i.Message
	}
	if to, err := x.S.RepoByID(c.Ctx, i.RepoID); err == nil {
		x.S.Owner(c.Ctx, to)
		m["repository"] = M{"id": to.ID, "full_name": to.Full(), "url": r.API("/repos/%s", to.Full()), "html_url": r.Web("/%s", to.Full())}
		if i.Status == "complete" {
			m["html_url"] = r.Web("/%s", to.Full())
		}
	}
	return m
}

func (x *Importer) rest() {
	x.A.Handle("POST", "/imports", func(c *api.Ctx) error {
		var in struct {
			URL, Token, Owner, Name, Visibility string
			HashAlgorithm                       string `json:"hash_algorithm"`
			KeepToken                           bool   `json:"keep_token"`
			Parts                               []string
			People                              map[string]string
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		u, err := core.NeedScope(c.Ctx, "repo", "administration", true)
		if err != nil {
			return err
		}
		if in.Owner != "" && in.Owner != u.Login {
			if u, err = x.S.UserByLogin(c.Ctx, in.Owner); err != nil {
				return core.ErrNotFound
			}
		}
		i, _, err := x.Start(c.Ctx, Ask{URL: in.URL, Token: in.Token, Name: in.Name, Visibility: in.Visibility, Owner: u, Options: Options{Parts: in.Parts, People: in.People, Format: in.HashAlgorithm, Keep: in.KeepToken}})
		if err != nil {
			return err
		}
		return c.JSON(201, x.json(c, i))
	})
	one := func(h func(c *api.Ctx, i *Import) error) func(c *api.Ctx) error {
		return func(c *api.Ctx) error {
			i, err := x.find(c.Ctx, c.Int("import_id"))
			if err != nil {
				return err
			}
			return h(c, i)
		}
	}
	x.A.Handle("GET", "/imports/{import_id}", one(func(c *api.Ctx, i *Import) error { return c.OK(x.json(c, i)) }))
	x.A.Handle("POST", "/imports/{import_id}/runs", one(func(c *api.Ctx, i *Import) error {
		var in struct{ Token string }
		if err := c.Decode(&in); err != nil {
			return err
		}
		if err := x.Again(c.Ctx, i, in.Token); err != nil {
			return err
		}
		return c.JSON(201, x.json(c, i))
	}))
	x.A.Handle("GET", "/imports", func(c *api.Ctx) error {
		u, err := core.NeedScope(c.Ctx, "repo", "administration", false)
		if err != nil {
			return err
		}
		l, err := db.Many[Import](c.Ctx, x.S.DB, "WHERE t.user_id=? ORDER BY t.id DESC LIMIT 100", u.ID)
		if err != nil {
			return err
		}
		return api.List(c, l, func(i *Import) any { return x.json(c, i) })
	})
}
