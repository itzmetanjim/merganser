package importer

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// find loads an import for who asked for it or runs the repository.
func (x *Importer) find(ctx context.Context, id int64) (*Import, error) {
	i, err := db.ByID[Import](ctx, x.S.DB, id)
	if err != nil {
		return nil, core.ErrNotFound
	}
	r, err := x.S.RepoByID(ctx, i.RepoID)
	if err != nil {
		return nil, core.ErrNotFound
	}
	if err := x.S.Need(ctx, r, core.Admin, "administration"); err != nil {
		return nil, core.ErrNotFound
	}
	return i, nil
}

func (x *Importer) pages() {
	w := x.Web
	w.Handle("GET", "/new/import", web.Signed(x.form))
	w.Handle("POST", "/new/import", web.Signed(x.send))
	w.Handle("GET", "/imports/{id}", web.Signed(x.page))
	w.Handle("GET", "/imports/{id}/live", web.Signed(x.live))
	w.Handle("POST", "/imports/{id}", web.Signed(x.again))
	w.AddSettings("admin", web.Link{Group: "Content", Name: "Imported users", Path: "/admin/imported", Icon: "users"})
	w.Handle("GET", "/admin/imported", web.Admin(x.people))
	w.Handle("POST", "/admin/imported", web.Admin(x.hand))
}

func (x *Importer) form(p *web.Page) error {
	l, err := db.Many[Import](p.Ctx, x.S.DB, "WHERE t.user_id=? AND EXISTS (SELECT 1 FROM repos r WHERE r.id=t.repo_id) ORDER BY t.id DESC LIMIT 10", p.User.ID)
	if err != nil {
		return err
	}
	return p.Render("imports/new", web.M{"Title": "Import a repository", "Homes": p.Homes(), "Parts": Parts, "URL": p.Q("url"), "Owner": p.Q("owner"), "Old": l})
}

func people(s string) (map[string]string, error) {
	m := map[string]string{}
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		a, b, ok := strings.Cut(l, "=")
		if !ok {
			return nil, core.Bad(422, "%q doesn't say who that is here. Write it as there = here.", l)
		}
		m[strings.ToLower(strings.Trim(a, " @"))] = strings.Trim(b, " @")
	}
	return m, nil
}

func (x *Importer) send(p *web.Page) error {
	who, err := people(p.Text("people"))
	if err != nil {
		return err
	}
	q := Ask{URL: p.F("url"), Token: p.F("token"), Name: p.F("name"), Visibility: p.F("visibility"), Options: Options{People: who, Format: p.F("format"), Keep: p.On("keep")}}
	for _, k := range Parts {
		if slices.Contains(p.Fs("parts"), k[0]) {
			q.Parts = append(q.Parts, k[0])
		}
	}
	if len(q.Parts) == len(Parts) {
		q.Parts = nil
	} else if len(q.Parts) == 0 {
		q.Parts = []string{"files"} // nothing but the code
	}
	if o := p.F("owner"); o != "" && o != p.User.Login {
		if q.Owner, err = x.S.UserByLogin(p.Ctx, o); err != nil {
			return err
		}
	}
	i, _, err := x.Start(p.Ctx, q)
	if err != nil {
		return err
	}
	return p.Go("/imports/" + strconv.FormatInt(i.ID, 10))
}

func (x *Importer) data(p *web.Page) (web.M, error) {
	i, err := x.find(p.Ctx, p.N("id"))
	if err != nil {
		return nil, err
	}
	r, err := x.S.RepoByID(p.Ctx, i.RepoID)
	if err != nil {
		return nil, err
	}
	x.S.Owner(p.Ctx, r)
	return web.M{"Title": "Import of " + r.Full(), "I": i, "R": r}, nil
}

func (x *Importer) page(p *web.Page) error {
	d, err := x.data(p)
	if err != nil {
		return err
	}
	return p.Render("imports/view", d)
}

func (x *Importer) live(p *web.Page) error {
	d, err := x.data(p)
	if err != nil {
		return err
	}
	return p.Partial("imports/view", "import-live", d)
}

func (x *Importer) again(p *web.Page) error {
	i, err := x.find(p.Ctx, p.N("id"))
	if err != nil {
		return err
	}
	if err := x.Again(p.Ctx, i, p.F("token")); err != nil {
		return err
	}
	return p.Go("/imports/" + strconv.FormatInt(i.ID, 10))
}

type stranger struct {
	U *core.User
	N int64
}

func (x *Importer) people(p *web.Page) error {
	const per = 50
	where := `WHERE t.host<>'' AND EXISTS (SELECT 1 FROM imports) AND t.lower_login LIKE ? AND (COALESCE(t.actor_key,'')='' OR EXISTS (SELECT 1 FROM issues WHERE author_id=t.id)
		OR EXISTS (SELECT 1 FROM comments WHERE author_id=t.id) OR EXISTS (SELECT 1 FROM reviews WHERE author_id=t.id))`
	like := "%" + strings.ToLower(p.Q("q")) + "%"
	n, _ := x.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM users t "+where, like)
	l, err := db.Many[core.User](p.Ctx, x.S.DB, where+" ORDER BY t.lower_login LIMIT ? OFFSET ?", like, per, (p.Num()-1)*per)
	if err != nil {
		return err
	}
	var out []stranger
	for _, u := range l {
		n, _ := x.S.DB.Int(p.Ctx, "SELECT (SELECT COUNT(*) FROM issues WHERE author_id=?)+(SELECT COUNT(*) FROM comments WHERE author_id=?)+(SELECT COUNT(*) FROM reviews WHERE author_id=?)", u.ID, u.ID, u.ID)
		out = append(out, stranger{u, n})
	}
	return p.Settings("admin", "settings/imported", "Imported users", web.M{"L": out, "Q": p.Q("q"), "Pager": p.Pager(per, int(n))})
}

func (x *Importer) hand(p *web.Page) error {
	from, err := db.ByID[core.User](p.Ctx, x.S.DB, p.FN("from"))
	if err != nil {
		return core.ErrNotFound
	}
	to, err := x.S.UserByLogin(p.Ctx, strings.TrimPrefix(p.F("to"), "@"))
	if err != nil {
		return core.Bad(422, "There is no user %q.", p.F("to"))
	}
	if err := x.S.HandOver(p.Ctx, from, to); err != nil {
		return err
	}
	return p.Go("/admin/imported?q="+url.QueryEscape(p.F("q")), "What "+from.Login+" did belongs to "+to.Login+" now.")
}
