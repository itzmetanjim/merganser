package api

import (
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
)

func (x Render) packageURL(p *core.Package) string {
	at := "/users/"
	if p.Owner.IsOrg() {
		at = "/orgs/"
	}
	return x.API("%s%s/packages/%s/%s", at, p.Owner.Login, p.Kind, strings.ReplaceAll(p.Name, "/", "%2F"))
}

// Package is something in a registry.
func (x Render) Package(p *core.Package) M {
	n, _ := x.S.DB.Int(x.Ctx, "SELECT COUNT(*) FROM package_versions WHERE package_id=? AND deleted_at=0", p.ID)
	m := M{"id": p.ID, "name": p.Name, "package_type": p.Kind, "owner": x.User(p.Owner), "version_count": n, "visibility": p.Visibility, "url": x.packageURL(p), "created_at": core.ISO(p.CreatedAt), "updated_at": core.ISO(p.UpdatedAt), "html_url": x.Web("%s", p.Address())}
	if p.Repo != nil && x.S.Can(x.Ctx, p.Repo, core.Read, "metadata") {
		m["repository"] = x.MiniRepo(p.Repo)
	}
	return m
}

// PackageVersion is one version of a package.
func (x Render) PackageVersion(p *core.Package, v *core.PackageVersion) M {
	meta := M{"package_type": p.Kind}
	if p.Kind == "container" {
		meta["container"] = M{"tags": p.TagsOf(v.Version)}
	}
	m := M{"id": v.ID, "name": v.Version, "url": x.packageURL(p) + "/versions/" + strconv.FormatInt(v.ID, 10), "package_html_url": x.Web("%s", p.Address()), "html_url": x.Web("%s?version=%d", p.Address(), v.ID), "license": v.Meta.V.License, "description": v.Meta.V.Desc, "created_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "metadata": meta}
	if v.Meta.V.License == "" {
		m["license"] = nil
	}
	if v.DeletedAt != 0 {
		m["deleted_at"] = core.ISO(v.DeletedAt)
	}
	return m
}

func (x Render) packageEvent(p *core.Package, v *core.PackageVersion) M {
	who := x.UserID(v.CreatorID)
	ver := M{"id": v.ID, "version": v.Version, "name": v.Version, "summary": v.Meta.V.Desc, "description": v.Meta.V.Desc, "body": v.Meta.V.Readme, "manifest": "", "html_url": x.Web("%s?version=%d", p.Address(), v.ID), "tag_name": "", "target_commitish": "", "target_oid": v.Meta.V.CommitID, "draft": false, "prerelease": false, "created_at": core.ISO(v.CreatedAt), "updated_at": core.ISO(v.UpdatedAt), "metadata": []any{}, "installation_command": "", "author": who}
	files, _ := x.S.PackageFiles(x.Ctx, v.ID)
	l := []any{}
	for _, f := range files {
		l = append(l, M{"id": f.ID, "name": f.Name, "sha256": f.SHA256, "sha1": f.SHA1, "md5": f.MD5, "content_type": f.Type, "state": "uploaded", "size": f.Size, "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.CreatedAt)})
	}
	ver["package_files"] = l
	if p.Kind == "container" {
		tag := ""
		if t := p.TagsOf(v.Version); len(t) > 0 {
			tag = t[0]
		}
		ver["container_metadata"] = M{"tag": M{"name": tag, "digest": v.Version}, "labels": M{}, "manifest": M{}}
	}
	return M{"id": p.ID, "name": p.Name, "namespace": p.Owner.Login, "description": p.Meta.V.Desc, "ecosystem": p.Kind, "package_type": strings.ToUpper(p.Kind), "html_url": x.Web("%s", p.Address()), "created_at": core.ISO(p.CreatedAt), "updated_at": core.ISO(p.UpdatedAt), "owner": x.User(p.Owner), "package_version": ver, "registry": M{"about_url": x.Web("/"), "name": x.S.Cfg.Instance.Name + " packages", "type": p.Kind, "url": x.Web(""), "vendor": x.S.Cfg.Instance.Name}}
}
