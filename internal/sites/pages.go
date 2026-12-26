package sites

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

func (x *Sites) pages() {
	w := x.Web
	w.AddSettings("repo", web.Link{Group: "Code", Name: "Site", Path: "/pages", Icon: "globe"})
	w.InRepo("GET", "/settings/pages", core.Admin, web.Signed(x.settings))
	w.InRepo("POST", "/settings/pages", core.Admin, web.Signed(x.change))
	w.Handle("GET", "/_sites/enter", x.enter)
	w.Handle("GET", "/_sites/known", x.known)
}

func (x *Sites) settings(p *web.Page) error {
	d := web.M{"Ready": x.On()}
	s, err := x.Of(p.Ctx, p.Repo.ID)
	if err == nil {
		d["S"], d["URL"] = s, x.URL(p.Ctx, p.Repo, s)
		d["Builds"], _ = db.Many[Build](p.Ctx, x.S.DB, "WHERE t.repo_id=? ORDER BY t.id DESC LIMIT 5", p.Repo.ID)
	} else {
		d["URL"] = x.URL(p.Ctx, p.Repo, nil)
		d["Public"] = !p.Repo.Private()
	}
	d["Host"] = x.S.Cfg.Hostname()
	if x.S.Cfg.Pages.Domain != "" {
		d["Host"] = p.Repo.Owner.Login + "." + x.S.Cfg.Pages.Domain
	}
	return p.Settings("repo", "settings/site", "Site", d)
}

func (x *Sites) change(p *web.Page) error {
	to := p.Path("/settings/pages")
	s, err := x.Of(p.Ctx, p.Repo.ID)
	if err != nil {
		s = &Site{HTTPS: true}
	}
	switch p.F("do") {
	case "remove":
		if err := x.Drop(p.Ctx, p.Repo); err != nil {
			return err
		}
		return p.Go(to, "The site is off the web.")
	case "build":
		if _, err := x.Rebuild(p.Ctx, p.Repo, s, p.User.ID); err != nil {
			return err
		}
		return p.Go(to, "The site is being put together again.")
	}
	was := *s
	s.Source, s.Branch, s.Path, s.Domain, s.Public = p.F("source"), p.F("branch"), p.F("path"), p.F("domain"), p.On("public")
	if s.Source == "workflow" {
		s.Branch, s.Path = was.Branch, was.Path
	}
	if err := x.Save(p.Ctx, p.Repo, s); err != nil {
		return err
	}
	if s.Source == "branch" && (s.Branch != was.Branch || s.Path != was.Path || s.Domain != was.Domain || was.Source != "branch") {
		if _, err := x.Rebuild(p.Ctx, p.Repo, s, p.User.ID); err != nil {
			return err
		}
	}
	return p.Go(to, "Saved.")
}

// enter sends somebody who may see a private site back to it with a pass.
func (x *Sites) enter(p *web.Page) error {
	if p.User == nil {
		return core.ErrLogin
	}
	id, _ := strconv.ParseInt(p.Q("repo"), 10, 64)
	r, err := x.S.RepoByID(p.Ctx, id)
	if err != nil {
		return core.ErrNotFound
	}
	s, err := x.Of(p.Ctx, id)
	if err != nil || x.S.UserRole(p.Ctx, p.User, r) < core.Read {
		return core.ErrNotFound
	}
	// Only an address of that very site gets the pass.
	u, err := url.Parse(p.Q("to"))
	if err != nil {
		return core.ErrNotFound
	}
	own, _ := url.Parse(x.URL(p.Ctx, r, s))
	if u.Host != own.Host || u.Scheme != own.Scheme || len(u.Path) < len(own.Path) || u.Path[:len(own.Path)] != own.Path {
		return core.ErrNotFound
	}
	user := fmt.Sprint(p.User.ID)
	q := u.Query()
	q.Set("_forge_enter", user+"."+x.S.Sign("site-enter", fmt.Sprintf("%d@%s|%s", id, host(u.Host), user), 60e9))
	u.RawQuery = q.Encode()
	http.Redirect(p.W, p.R, u.String(), http.StatusFound)
	return nil
}

// known tells a proxy in front of the server for which names it may fetch a
// certificate.
func (x *Sites) known(p *web.Page) error {
	if x.Host(p.Q("domain")) == nil {
		return core.ErrNotFound
	}
	p.W.WriteHeader(200)
	return nil
}
