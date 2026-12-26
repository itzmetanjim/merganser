package registry

import (
	"mime"
	"path"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// generic keeps files of any kind at OWNER/PACKAGE/VERSION/FILE.
func (c *call) generic() error {
	l := c.parts()
	if len(l) < 3 || len(l) > 4 {
		return core.Bad(404, "The address is OWNER/PACKAGE/VERSION/FILE.")
	}
	if !reName.MatchString(l[1]) || !reVer.MatchString(l[2]) {
		return core.Bad(400, "Names and versions have letters, digits, dots, hyphens and underscores.")
	}
	if c.is("PUT") && len(l) == 4 {
		if !reName.MatchString(l[3]) {
			return core.Bad(400, "%q can't be the name of a file.", l[3])
		}
		u, err := c.owner(l[0])
		if err != nil {
			return err
		}
		p, err := c.S.PublishTo(c.Ctx, u, "generic", l[1], c.S.PackageRepo(c.Ctx, c.R.URL.Query().Get("repository")))
		if err != nil {
			return err
		}
		unlock := c.S.Lock("generic/" + l[1] + "/" + l[2])
		defer unlock()
		v, files, err := c.version(p, l[2])
		if err != nil && core.StatusOf(err) != 404 {
			return err
		}
		if pick(files, l[3]) != nil {
			return core.Bad(409, "%s of version %s exists already. Delete it first, or publish another version.", l[3], l[2])
		}
		f, err := c.S.StoreFile(c.Ctx, l[3], c.R.Body, false)
		if err != nil {
			return err
		}
		if v == nil {
			err = c.S.AddVersion(c.Ctx, p, &core.PackageVersion{Version: l[2]}, f)
		} else {
			f.PackageID, f.VersionID, f.CreatedAt = p.ID, v.ID, db.Now()
			err = db.Insert(c.Ctx, c.S.DB, f)
		}
		if err != nil {
			return err
		}
		return c.JSON(201, c.fileJSON(l[0], p, l[2], f))
	}
	p, err := c.find(l[0], l[1])
	if err != nil {
		return err
	}
	if l[2] == "latest" {
		if all, _ := c.S.PackageVersions(c.Ctx, p, false); len(all) > 0 && !has(all, "latest") {
			l[2] = all[0].Version
		}
	}
	v, files, err := c.version(p, l[2])
	if err != nil {
		return err
	}
	switch {
	case c.is("GET") && len(l) == 3:
		out := []M{}
		for _, f := range files {
			out = append(out, c.fileJSON(l[0], p, l[2], f))
		}
		return c.JSON(200, M{"name": p.Name, "version": v.Version, "created_at": core.ISO(v.CreatedAt), "files": out})
	case c.is("GET"):
		f := pick(files, l[3])
		if f == nil {
			return core.ErrNotFound
		}
		if c.R.Method == "GET" && c.R.Header.Get("Range") == "" {
			c.S.CountDownload(c.Ctx, v)
		}
		kind := mime.TypeByExtension(path.Ext(f.Name))
		if strings.Contains(kind, "html") || strings.Contains(kind, "xml") || strings.Contains(kind, "javascript") {
			kind = "text/plain; charset=utf-8" // never a page of this address
		}
		c.W.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
		return c.send(f, kind)
	case c.is("DELETE") && len(l) == 3:
		if err := c.S.DeleteVersion(c.Ctx, p, v); err != nil {
			return err
		}
		c.W.WriteHeader(204)
		return nil
	case c.is("DELETE"):
		f := pick(files, l[3])
		if f == nil {
			return core.ErrNotFound
		}
		if err := c.S.PackageNeed(c.Ctx, p, core.Admin); err != nil {
			return err
		}
		if _, err := c.S.DB.Exec(c.Ctx, "DELETE FROM package_files WHERE id=?", f.ID); err != nil {
			return err
		}
		c.S.DropBlobs(c.Ctx, f.Blob)
		c.W.WriteHeader(204)
		return nil
	}
	return errMethod
}

func has(l []*core.PackageVersion, version string) bool {
	for _, v := range l {
		if v.Version == version {
			return true
		}
	}
	return false
}

func (c *call) fileJSON(owner string, p *core.Package, version string, f *core.PackageFile) M {
	return M{"name": f.Name, "size": f.Size, "sha256": f.SHA256, "url": c.Base + "/" + owner + "/" + p.Name + "/" + version + "/" + f.Name}
}
