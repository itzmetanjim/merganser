package registry

import (
	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (x *Registry) rest() {
	owner := func(c *api.Ctx, by string) (*core.User, error) {
		switch by {
		case "user":
			return core.NeedUser(c.Ctx)
		case "org":
			u, err := x.S.UserByLogin(c.Ctx, c.P["org"])
			if err == nil && !u.IsOrg() {
				err = core.ErrNotFound
			}
			return u, err
		}
		return x.S.UserByLogin(c.Ctx, c.P["username"])
	}
	kinds := func(k string) string {
		if k == "docker" {
			return "container"
		}
		return k
	}
	for by, base := range map[string]string{"user": "/user", "org": "/orgs/{org}", "username": "/users/{username}"} {
		one := func(need core.Level, h func(c *api.Ctx, p *core.Package) error) func(c *api.Ctx) error {
			return func(c *api.Ctx) error {
				u, err := owner(c, by)
				if err != nil {
					return err
				}
				p, err := x.S.FindPackage(c.Ctx, u, kinds(c.P["package_type"]), c.P["package_name"], need)
				if err != nil {
					return err
				}
				return h(c, p)
			}
		}
		x.A.Handle("GET", base+"/packages", func(c *api.Ctx) error {
			u, err := owner(c, by)
			if err != nil {
				return err
			}
			kind := kinds(c.Q("package_type"))
			if kind == "" {
				return core.Bad(400, "Package type must be specified.")
			}
			if x.formats[kind] == nil {
				return core.Bad(400, "Invalid argument.")
			}
			l, err := x.S.Packages(c.Ctx, u.ID, 0, kind)
			if err != nil {
				return err
			}
			if s := c.Q("visibility"); s != "" {
				k := l[:0]
				for _, p := range l {
					if p.Visibility == s {
						k = append(k, p)
					}
				}
				l = k
			}
			return api.List(c, l, func(p *core.Package) any { return c.Render().Package(p) })
		})
		at := base + "/packages/{package_type}/{package_name}"
		x.A.Handle("GET", at, one(core.Read, func(c *api.Ctx, p *core.Package) error { return c.OK(c.Render().Package(p)) }))
		x.A.Handle("DELETE", at, one(core.Admin, func(c *api.Ctx, p *core.Package) error {
			if err := x.S.DeletePackage(c.Ctx, p); err != nil {
				return err
			}
			return c.None()
		}))
		x.A.Handle("POST", at+"/restore", func(c *api.Ctx) error {
			u, err := owner(c, by)
			if err != nil {
				return err
			}
			if _, err := x.S.RestorePackage(c.Ctx, u, kinds(c.P["package_type"]), c.P["package_name"]); err != nil {
				return err
			}
			return c.None()
		})
		x.A.Handle("GET", at+"/versions", one(core.Read, func(c *api.Ctx, p *core.Package) error {
			gone := c.Q("state") == "deleted"
			if gone {
				if err := x.S.PackageNeed(c.Ctx, p, core.Admin); err != nil {
					return err
				}
			}
			l, err := x.S.PackageVersions(c.Ctx, p, gone)
			if err != nil {
				return err
			}
			return api.List(c, l, func(v *core.PackageVersion) any { return c.Render().PackageVersion(p, v) })
		}))
		version := func(c *api.Ctx, p *core.Package) (*core.PackageVersion, error) {
			v, err := db.ByID[core.PackageVersion](c.Ctx, x.S.DB, c.Int("package_version_id"))
			if err != nil || v.PackageID != p.ID || v.DeletedAt != 0 {
				return nil, core.ErrNotFound
			}
			return v, nil
		}
		x.A.Handle("GET", at+"/versions/{package_version_id}", one(core.Read, func(c *api.Ctx, p *core.Package) error {
			v, err := version(c, p)
			if err != nil {
				return err
			}
			return c.OK(c.Render().PackageVersion(p, v))
		}))
		x.A.Handle("DELETE", at+"/versions/{package_version_id}", one(core.Admin, func(c *api.Ctx, p *core.Package) error {
			v, err := version(c, p)
			if err != nil {
				return err
			}
			if err := x.S.DeleteVersion(c.Ctx, p, v); err != nil {
				return err
			}
			return c.None()
		}))
		x.A.Handle("POST", at+"/versions/{package_version_id}/restore", one(core.Admin, func(c *api.Ctx, p *core.Package) error {
			if _, err := x.S.RestoreVersion(c.Ctx, p, c.Int("package_version_id")); err != nil {
				return err
			}
			return c.None()
		}))
	}
}
