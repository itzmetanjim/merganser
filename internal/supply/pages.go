package supply

import (
	"bytes"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

func (x *Supply) pages() {
	x.Web.AddSettings("insights", web.Link{Name: "Dependencies", Path: "/network/dependencies", Icon: "package"})
	x.Web.InRepo("GET", "/network/dependencies", core.Read, x.page)
	x.Web.InRepo("GET", "/dependency-graph/sbom", core.Read, func(p *web.Page) error {
		m, err := x.SBOM(p.Ctx, p.Repo)
		if err != nil {
			return err
		}
		b := spdx(m)
		return p.Send(p.Repo.Owner.Login+"_"+p.Repo.Name+".spdx.json", "application/spdx+json", int64(len(b)), bytes.NewReader(b), true)
	})
}

type row struct {
	Dep
	Path string
	Weak []*core.Alert
	Deep bool // needed by another package only
}

func (x *Supply) page(p *web.Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	ms, err := x.Manifests(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	weak := map[string][]*core.Alert{}
	if p.Can("write") && x.S.AlertsOn(p.Repo, "dependency") {
		l, _ := db.Many[core.Alert](p.Ctx, x.S.DB, "WHERE t.repo_id=? AND t.kind='dependency' AND t.state='open'", p.Repo.ID)
		for _, a := range l {
			n, _ := a.Data.V["package"].(string)
			weak[a.Path+"\x00"+n] = append(weak[a.Path+"\x00"+n], a)
		}
	}
	q, only := strings.ToLower(p.Q("q")), p.Q("file")
	var rows []row
	n := 0
	for _, m := range ms {
		// Some files don't say which packages the project itself asks for.
		says := slices.ContainsFunc(m.Deps.V, func(d Dep) bool { return d.Direct })
		for _, d := range m.Deps.V {
			n++
			if only != "" && m.Path != only || !strings.Contains(strings.ToLower(d.Name+" "+d.Eco), q) {
				continue
			}
			rows = append(rows, row{d, m.Path, weak[m.Path+"\x00"+d.Name], says && !d.Direct})
		}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		score := func(r row) int {
			s := 0
			if len(r.Weak) == 0 {
				s = 2
			}
			if !r.Direct {
				s++
			}
			return s
		}
		return score(a) - score(b)
	})
	const per = 100
	from := min((p.Num()-1)*per, len(rows))
	d := x.Web.Insights(p, "network/dependencies", "Dependencies", web.M{"N": n, "Files": ms, "File": only, "L": rows[from:min(from+per, len(rows))], "Pager": p.Pager(per, len(rows))})
	return p.Render("insights/dependencies", d)
}
