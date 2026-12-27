package core

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/blob"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Package is something that was published to a registry.
type Package struct {
	ID         int64             `db:"id"`
	OwnerID    int64             `db:"owner_id"`
	RepoID     int64             `db:"repo_id"` // 0 when it stands alone
	Kind       string            `db:"kind"`
	Name       string            `db:"name"`
	Lower      string            `db:"lower_name"`
	Visibility string            `db:"visibility"`
	Meta       db.J[PackageMeta] `db:"meta"`
	DeletedAt  int64             `db:"deleted_at"`
	CreatedAt  int64             `db:"created_at"`
	UpdatedAt  int64             `db:"updated_at"`

	Owner *User `db:"-"`
	Repo  *Repo `db:"-"`
}

// Table names the table.
func (Package) Table() string { return "packages" }

// Address is the page of the package. The owner has to be filled in.
func (p *Package) Address() string {
	at := "/users/"
	if p.Owner.IsOrg() {
		at = "/orgs/"
	}
	return at + p.Owner.Login + "/packages/" + p.Kind + "/package/" + p.Name
}

// TagsOf lists the names that a version goes by.
func (p *Package) TagsOf(version string) []string {
	l := []string{}
	for t, v := range p.Meta.V.Tags {
		if v == version {
			l = append(l, t)
		}
	}
	slices.Sort(l)
	return l
}

// PackageMeta is what a package says about itself.
type PackageMeta struct {
	CreatorID int64             `json:"creator,omitempty"`
	Desc      string            `json:"desc,omitempty"`
	Home      string            `json:"home,omitempty"`
	License   string            `json:"license,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"` // names for versions, such as latest
}

// PackageVersion is one version. What the format wants to remember is in Meta.
type PackageVersion struct {
	ID        int64             `db:"id"`
	PackageID int64             `db:"package_id"`
	Version   string            `db:"version"`
	Meta      db.J[VersionMeta] `db:"meta"`
	Tags      db.J[[]string]    `db:"tags"`
	CreatorID int64             `db:"creator_id"`
	Downloads int64             `db:"downloads"`
	DeletedAt int64             `db:"deleted_at"`
	CreatedAt int64             `db:"created_at"`
	UpdatedAt int64             `db:"updated_at"`
}

// Table names the table.
func (PackageVersion) Table() string { return "package_versions" }

// VersionMeta is what a format keeps about a version.
type VersionMeta struct {
	Desc     string          `json:"desc,omitempty"`
	License  string          `json:"license,omitempty"`
	Readme   string          `json:"readme,omitempty"`
	CommitID string          `json:"commit,omitempty"`
	Yanked   bool            `json:"yanked,omitempty"`
	Note     string          `json:"note,omitempty"` // why it shouldn't be used
	Refs     []string        `json:"refs,omitempty"` // digests that it needs
	Data     json.RawMessage `json:"data,omitempty"`
}

// PackageFile is a file of a version, or of the package while the version is 0.
type PackageFile struct {
	ID        int64  `db:"id"`
	PackageID int64  `db:"package_id"`
	VersionID int64  `db:"version_id"`
	Name      string `db:"name"`
	Size      int64  `db:"size"`
	SHA1      string `db:"sha1"`
	SHA256    string `db:"sha256"`
	SHA512    string `db:"sha512"`
	MD5       string `db:"md5"`
	Type      string `db:"media_type"`
	Blob      string `db:"blob"`
	CreatedAt int64  `db:"created_at"`
}

// Table names the table.
func (PackageFile) Table() string { return "package_files" }

// PackageKeep is how long something deleted can be brought back.
const PackageKeep = 30 * 24 * time.Hour

func (a *Service) fillPackage(ctx context.Context, p *Package) *Package {
	if p.Owner == nil {
		p.Owner = a.UserByID(ctx, p.OwnerID)
	}
	if p.Repo == nil && p.RepoID != 0 {
		if r, err := a.RepoByID(ctx, p.RepoID); err == nil {
			p.Repo = r
		} else {
			p.RepoID = 0
		}
	}
	return p
}

// PackageRole is what the viewer may do with a package, before the limits of
// the credential.
func (a *Service) PackageRole(ctx context.Context, p *Package) Level {
	v := From(ctx)
	a.fillPackage(ctx, p)
	base := None
	switch p.Visibility {
	case "public":
		if v.User != nil || !a.Cfg.Instance.Private {
			base = Read
		}
	case "internal":
		if v.User != nil && !v.User.Remote() {
			base = Read
		}
	}
	if t := v.Token; t != nil && (t.Kind == TokenInstall || t.Kind == TokenJob || t.Kind == TokenDeploy) {
		if p.Repo != nil && v.covers(p.Repo) || p.Repo == nil && t.Kind == TokenInstall && t.OwnerID == p.OwnerID && t.Repos.V == nil {
			return Admin
		}
		return base
	}
	u := v.User
	if u == nil || u.Status != "active" {
		return base
	}
	if u.Admin || u.ID == p.OwnerID {
		return Admin
	}
	best := base
	if p.Repo != nil {
		best = max(best, a.UserRole(ctx, u, p.Repo))
	}
	if p.Owner.IsOrg() {
		m, err := a.Membership(ctx, p.OwnerID, u.ID)
		if err != nil || m.State != "active" || p.Owner.Prefs.V.RequireTwoFactor && !a.SecondStep(ctx, u) {
			return best
		}
		if m.Role == "admin" || p.Meta.V.CreatorID == u.ID {
			return Admin
		}
		if p.Repo == nil && p.Owner.Prefs.V.DefaultPermission != "none" {
			best = max(best, Read)
		}
	}
	return best
}

// PackageNeed checks access to a package. Someone who can't see it gets "not
// found".
func (a *Service) PackageNeed(ctx context.Context, p *Package, need Level) error {
	have := a.PackageRole(ctx, p)
	if have < Read {
		return ErrNotFound
	}
	v := From(ctx)
	if have < need {
		if v.User == nil {
			return ErrLogin
		}
		return Forbid("You need %s access to the package %s for that.", need, p.Name)
	}
	if need == Read && p.Visibility == "public" {
		return nil
	}
	_, err := NeedScope(ctx, map[Level]string{Read: "read:packages", Write: "write:packages", Admin: "delete:packages"}[max(need, Read)], "packages", need > Read)
	if err != nil && need == Read && StatusOf(err) == 403 {
		return ErrNotFound
	}
	return err
}

var packageDashes = regexp.MustCompile(`[-_.]+`)

// packageKey is what two names have in common when a format takes them for the
// same.
func packageKey(kind, name string) string {
	switch name = lower(name); kind {
	case "pypi":
		return packageDashes.ReplaceAllString(name, "-")
	case "cargo":
		return strings.ReplaceAll(name, "_", "-")
	}
	return name
}

// FindPackage gives a package that the viewer may use at a level.
func (a *Service) FindPackage(ctx context.Context, owner *User, kind, name string, need Level) (*Package, error) {
	p, err := db.One[Package](ctx, a.DB, "WHERE t.owner_id=? AND t.kind=? AND t.lower_name=? AND t.deleted_at=0", owner.ID, kind, packageKey(kind, name))
	if err != nil {
		return nil, notFound(err)
	}
	p.Owner = owner
	return p, a.PackageNeed(ctx, p, need)
}

// Packages lists what the viewer may see. A kind or a repository narrows it.
func (a *Service) Packages(ctx context.Context, ownerID, repoID int64, kind string) ([]*Package, error) {
	q, args := "WHERE t.deleted_at=0", []any{}
	for _, c := range []struct {
		on bool
		q  string
		v  any
	}{{ownerID != 0, " AND t.owner_id=?", ownerID}, {repoID != 0, " AND t.repo_id=?", repoID}, {kind != "", " AND t.kind=?", kind}} {
		if c.on {
			q += c.q
			args = append(args, c.v)
		}
	}
	q += " AND EXISTS (SELECT 1 FROM package_versions v WHERE v.package_id=t.id AND v.deleted_at=0)"
	l, err := db.Many[Package](ctx, a.DB, q+" ORDER BY t.updated_at DESC, t.id DESC LIMIT 5000", args...)
	if err != nil {
		return nil, err
	}
	out := l[:0]
	for _, p := range l {
		if a.PackageNeed(ctx, p, Read) == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// CanPublish checks that the viewer may add packages to an account, and for a
// repository when there is one.
func (a *Service) CanPublish(ctx context.Context, owner *User, r *Repo) error {
	u, err := NeedScope(ctx, "write:packages", "packages", true)
	if err != nil {
		return err
	}
	v := From(ctx)
	if t := v.Token; t != nil && (t.Kind == TokenInstall || t.Kind == TokenJob || t.Kind == TokenDeploy) {
		if t.OwnerID != 0 && t.OwnerID != owner.ID || r != nil && !v.covers(r) {
			return Forbid("This token can't publish packages of %s.", owner.Login)
		}
		if t.OwnerID == 0 {
			if len(t.Repos.V) == 0 {
				return Forbid("This token can't publish packages of %s.", owner.Login)
			}
			if x, err := a.RepoByID(ctx, t.Repos.V[0]); err != nil || x.OwnerID != owner.ID {
				return Forbid("This token can't publish packages of %s.", owner.Login)
			}
		}
		return nil
	}
	if u.Admin || u.ID == owner.ID {
		return nil
	}
	if r != nil && a.UserRole(ctx, u, r) >= Write {
		return nil
	}
	if owner.IsOrg() {
		if m, err := a.Membership(ctx, owner.ID, u.ID); err == nil && m.State == "active" {
			return nil
		}
	}
	return Forbid("You can't publish packages of %s.", owner.Login)
}

// PublishTo gives the package to publish to, and makes it when it's new. A new
// package that belongs to a repository is as visible as the repository, and
// any other is private.
func (a *Service) PublishTo(ctx context.Context, owner *User, kind, name string, r *Repo) (*Package, error) {
	v := From(ctx)
	if r == nil && v.Token != nil && v.Token.Kind == TokenJob && len(v.Token.Repos.V) > 0 {
		if x, err := a.RepoByID(ctx, v.Token.Repos.V[0]); err == nil && x.OwnerID == owner.ID {
			r = x
		}
	}
	if r != nil && (r.OwnerID != owner.ID || a.Role(ctx, v, r) < Write) {
		r = nil // only a name that something claims
	}
	p, err := db.One[Package](ctx, a.DB, "WHERE t.owner_id=? AND t.kind=? AND t.lower_name=?", owner.ID, kind, packageKey(kind, name))
	if err == nil && p.DeletedAt == 0 {
		p.Owner = owner
		if err := a.PackageNeed(ctx, p, Write); err != nil {
			if StatusOf(err) == 404 {
				err = Forbid("You can't publish to this package.")
			}
			return nil, err
		}
		return p, nil
	}
	if err := a.CanPublish(ctx, owner, r); err != nil {
		return nil, err
	}
	if err == nil {
		// The name is free again, and what had it is gone for good.
		if err := a.purgePackage(ctx, p); err != nil {
			return nil, err
		}
	} else if err != db.ErrNotFound {
		return nil, err
	}
	p = &Package{OwnerID: owner.ID, Kind: kind, Name: name, Lower: packageKey(kind, name), Visibility: "private", CreatedAt: db.Now(), UpdatedAt: db.Now(), Owner: owner}
	p.Meta.V.CreatorID = v.ID()
	if r != nil {
		p.RepoID, p.Repo, p.Visibility = r.ID, r, r.Visibility
	}
	if err := db.Insert(ctx, a.DB, p); err != nil {
		if a.DB.Has(ctx, "SELECT 1 FROM packages WHERE owner_id=? AND kind=? AND lower_name=?", owner.ID, kind, packageKey(kind, name)) {
			return a.PublishTo(ctx, owner, kind, name, r) // somebody was faster
		}
		return nil, err
	}
	a.Audit(ctx, orgOf(owner), p.RepoID, "package.create", map[string]any{"package": p.Name, "kind": kind})
	return p, nil
}

func orgOf(u *User) int64 {
	if u.IsOrg() {
		return u.ID
	}
	return 0
}

// EditPackage changes what a package says about itself, starting from what is
// stored now, as several versions can arrive at once.
func (a *Service) EditPackage(ctx context.Context, p *Package, f func(m *PackageMeta)) error {
	defer a.Lock(fmt.Sprint("package/", p.ID))()
	now, err := db.ByID[Package](ctx, a.DB, p.ID)
	if err != nil {
		return notFound(err)
	}
	if now.Meta.V.Tags == nil {
		now.Meta.V.Tags = map[string]string{}
	}
	f(&now.Meta.V)
	p.Meta, p.UpdatedAt = now.Meta, db.Now()
	return db.Save(ctx, a.DB, p, "meta", "updated_at")
}

// PackageVersions lists the versions of a package, newest first.
func (a *Service) PackageVersions(ctx context.Context, p *Package, deleted bool) ([]*PackageVersion, error) {
	q := "WHERE t.package_id=? AND t.deleted_at=0 ORDER BY t.id DESC"
	if deleted {
		q = "WHERE t.package_id=? AND t.deleted_at>0 ORDER BY t.id DESC"
	}
	return db.Many[PackageVersion](ctx, a.DB, q, p.ID)
}

// PackageVersion finds one version.
func (a *Service) PackageVersion(ctx context.Context, p *Package, version string) (*PackageVersion, error) {
	v, err := db.One[PackageVersion](ctx, a.DB, "WHERE t.package_id=? AND t.version=? AND t.deleted_at=0", p.ID, version)
	return v, notFound(err)
}

// PackageFiles lists the files of a version.
func (a *Service) PackageFiles(ctx context.Context, versionID int64) ([]*PackageFile, error) {
	return db.Many[PackageFile](ctx, a.DB, "WHERE t.version_id=? ORDER BY t.name", versionID)
}

// AddVersion publishes a version together with its files, which are stored
// already. It refuses one that exists.
func (a *Service) AddVersion(ctx context.Context, p *Package, v *PackageVersion, files ...*PackageFile) error {
	a.fillPackage(ctx, p)
	err := a.DB.Tx(ctx, func(ctx context.Context) error {
		old, err := db.One[PackageVersion](ctx, a.DB, "WHERE t.package_id=? AND t.version=?", p.ID, v.Version)
		if err == nil {
			if old.DeletedAt == 0 {
				return Bad(409, "Version %s of %s exists already.", v.Version, p.Name)
			}
			if err := a.purgeVersion(ctx, old); err != nil {
				return err
			}
		}
		v.PackageID, v.CreatorID, v.CreatedAt, v.UpdatedAt = p.ID, From(ctx).ID(), db.Now(), db.Now()
		if err := db.Insert(ctx, a.DB, v); err != nil {
			return err
		}
		for _, f := range files {
			f.PackageID, f.VersionID, f.CreatedAt = p.ID, v.ID, db.Now()
			if f.ID != 0 {
				if err := db.Save(ctx, a.DB, f, "version_id"); err != nil {
					return err
				}
			} else if err := db.Insert(ctx, a.DB, f); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = a.EditPackage(ctx, p, func(m *PackageMeta) {
			m.Desc, m.License = cmp.Or(v.Meta.V.Desc, m.Desc), cmp.Or(v.Meta.V.License, m.License)
		})
	}
	if err != nil {
		for _, f := range files {
			if f.VersionID == 0 || StatusOf(err) == 409 {
				a.DropBlobs(ctx, f.Blob)
			}
		}
		return err
	}
	a.TellPackage(ctx, "published", p, v)
	return nil
}

// TellPackage lets webhooks and workflows know.
func (a *Service) TellPackage(ctx context.Context, action string, p *Package, v *PackageVersion) {
	a.fillPackage(ctx, p)
	for _, n := range []string{"package", "registry_package"} {
		e := &Event{Name: n, Action: action, Repo: p.Repo, Sender: From(ctx).User, Package: p, PackageVersion: v}
		if p.Owner.IsOrg() {
			e.Org = p.Owner
		}
		if e.Repo == nil && e.Org == nil {
			continue
		}
		a.Emit(ctx, e)
	}
}

// Digests are the sums of a stream.
type Digests struct{ MD5, SHA1, SHA256, SHA512 string }

// StoreFile keeps a stream for a package and works out its sums. Some is for
// big files, where only SHA-256 counts.
func (a *Service) StoreFile(ctx context.Context, name string, r io.Reader, some bool) (*PackageFile, error) {
	f := &PackageFile{Name: name, Blob: blob.NewKey("packages")}
	if m := int64(a.Cfg.Limits.PackageMB) << 20; m > 0 {
		r = io.LimitReader(r, m+1)
	}
	h2 := sha256.New()
	w := io.Writer(h2)
	h1, h5, hm := sha1.New(), sha512.New(), md5.New()
	if !some {
		w = io.MultiWriter(h2, h1, h5, hm)
	}
	n, err := a.Blobs.Put(ctx, f.Blob, io.TeeReader(r, w))
	if err == nil && a.Cfg.Limits.PackageMB > 0 && n > int64(a.Cfg.Limits.PackageMB)<<20 {
		a.Blobs.Delete(ctx, f.Blob)
		err = Bad(413, "The file is bigger than %d MB.", a.Cfg.Limits.PackageMB)
	}
	if err != nil {
		return nil, err
	}
	f.Size, f.SHA256 = n, hex.EncodeToString(h2.Sum(nil))
	if !some {
		f.SHA1, f.SHA512, f.MD5 = hex.EncodeToString(h1.Sum(nil)), hex.EncodeToString(h5.Sum(nil)), hex.EncodeToString(hm.Sum(nil))
	}
	return f, nil
}

// DropBlobs removes stored contents that no file refers to any more.
func (a *Service) DropBlobs(ctx context.Context, keys ...string) {
	for _, k := range keys {
		if k != "" && !a.DB.Has(ctx, "SELECT 1 FROM package_files WHERE blob=?", k) {
			a.Blobs.Delete(context.WithoutCancel(ctx), k)
		}
	}
}

// CountDownload adds one to a version.
func (a *Service) CountDownload(ctx context.Context, v *PackageVersion) {
	a.DB.Exec(ctx, "UPDATE package_versions SET downloads=downloads+1 WHERE id=?", v.ID)
}

// Deleting.

// DeletePackage takes a whole package away. For a while it can come back.
func (a *Service) DeletePackage(ctx context.Context, p *Package) error {
	if err := a.PackageNeed(ctx, p, Admin); err != nil {
		return err
	}
	p.DeletedAt = db.Now()
	if err := db.Save(ctx, a.DB, p, "deleted_at"); err != nil {
		return err
	}
	a.Audit(ctx, orgOf(p.Owner), p.RepoID, "package.delete", map[string]any{"package": p.Name, "kind": p.Kind})
	return a.Later(ctx, "package-purge", "", map[string]int64{"package": p.ID, "at": p.DeletedAt}, PackageKeep)
}

// RestorePackage brings a deleted package back.
func (a *Service) RestorePackage(ctx context.Context, owner *User, kind, name string) (*Package, error) {
	p, err := db.One[Package](ctx, a.DB, "WHERE t.owner_id=? AND t.kind=? AND t.lower_name=? AND t.deleted_at>0", owner.ID, kind, packageKey(kind, name))
	if err != nil {
		return nil, notFound(err)
	}
	if err := a.PackageNeed(ctx, p, Admin); err != nil {
		return nil, err
	}
	p.DeletedAt = 0
	a.Audit(ctx, orgOf(p.Owner), p.RepoID, "package.restore", map[string]any{"package": p.Name, "kind": p.Kind})
	return p, db.Save(ctx, a.DB, p, "deleted_at")
}

// DeleteVersion takes a version away. For a while it can come back.
func (a *Service) DeleteVersion(ctx context.Context, p *Package, v *PackageVersion) error {
	if err := a.PackageNeed(ctx, p, Admin); err != nil {
		return err
	}
	v.DeletedAt, v.Tags.V = db.Now(), p.TagsOf(v.Version)
	if err := db.Save(ctx, a.DB, v, "deleted_at", "tags"); err != nil {
		return err
	}
	left, err := a.PackageVersions(ctx, p, false)
	if err != nil {
		return err
	}
	err = a.EditPackage(ctx, p, func(m *PackageMeta) {
		for t, x := range m.Tags {
			if x == v.Version {
				delete(m.Tags, t)
			}
		}
		// npm installs what is called latest, so something always is.
		if p.Kind == "npm" && m.Tags["latest"] == "" && len(left) > 0 {
			m.Tags["latest"] = slices.MaxFunc(left, func(x, y *PackageVersion) int { return versionCmp(x.Version, y.Version) }).Version
		}
	})
	if err != nil {
		return err
	}
	a.Audit(ctx, orgOf(p.Owner), p.RepoID, "package.delete_version", map[string]any{"package": p.Name, "kind": p.Kind, "version": v.Version})
	return a.Later(ctx, "package-purge", "", map[string]int64{"version": v.ID, "at": v.DeletedAt}, PackageKeep)
}

// RestoreVersion brings a deleted version back.
func (a *Service) RestoreVersion(ctx context.Context, p *Package, id int64) (*PackageVersion, error) {
	v, err := db.One[PackageVersion](ctx, a.DB, "WHERE t.id=? AND t.package_id=? AND t.deleted_at>0", id, p.ID)
	if err != nil {
		return nil, notFound(err)
	}
	if err := a.PackageNeed(ctx, p, Admin); err != nil {
		return nil, err
	}
	had := v.Tags.V
	v.DeletedAt, v.Tags.V = 0, nil
	if err := db.Save(ctx, a.DB, v, "deleted_at", "tags"); err != nil {
		return nil, err
	}
	err = a.EditPackage(ctx, p, func(m *PackageMeta) {
		for _, t := range had {
			// Its names come back too, unless something newer took them.
			if x := m.Tags[t]; x == "" || p.Kind == "npm" && t == "latest" && versionCmp(x, v.Version) < 0 {
				m.Tags[t] = v.Version
			}
		}
	})
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, orgOf(p.Owner), p.RepoID, "package.restore_version", map[string]any{"package": p.Name, "kind": p.Kind, "version": v.Version})
	return v, nil
}

// versionCmp compares two versions of an npm package. One with a suffix, such
// as 2.0.0-beta.1, counts as less than every one without.
func versionCmp(x, y string) int {
	cut := func(s string) (l []int, pre string) {
		s, _, _ = strings.Cut(strings.TrimPrefix(s, "v"), "+")
		s, pre, _ = strings.Cut(s, "-")
		for _, p := range strings.Split(s, ".") {
			n, _ := strconv.Atoi(p)
			l = append(l, n)
		}
		return l, pre
	}
	a, p := cut(x)
	b, q := cut(y)
	if (p == "") != (q == "") {
		if p == "" {
			return 1
		}
		return -1
	}
	return cmp.Or(slices.Compare(a, b), cmp.Compare(p, q))
}

// GonePackages lists what an owner deleted and can still bring back, packages
// with no version left included.
func (a *Service) GonePackages(ctx context.Context, owner *User) ([]*Package, error) {
	l, err := db.Many[Package](ctx, a.DB, "WHERE t.owner_id=? AND (t.deleted_at>0 OR EXISTS (SELECT 1 FROM package_versions v WHERE v.package_id=t.id AND v.deleted_at>0) AND NOT EXISTS (SELECT 1 FROM package_versions v WHERE v.package_id=t.id AND v.deleted_at=0)) ORDER BY t.updated_at DESC, t.id DESC LIMIT 200", owner.ID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(l, func(p *Package) bool { return a.PackageNeed(ctx, p, Admin) != nil }), nil
}

func (a *Service) purgeTask(ctx context.Context, t *Task) error {
	var in struct{ Package, Version, At int64 }
	if err := json.Unmarshal([]byte(t.Payload), &in); err != nil {
		return nil
	}
	if in.Package != 0 {
		if p, err := db.ByID[Package](ctx, a.DB, in.Package); err == nil && p.DeletedAt == in.At {
			return a.purgePackage(ctx, p)
		}
	}
	if in.Version != 0 {
		if v, err := db.ByID[PackageVersion](ctx, a.DB, in.Version); err == nil && v.DeletedAt == in.At {
			return a.purgeVersion(ctx, v)
		}
	}
	return nil
}

func (a *Service) purgeVersion(ctx context.Context, v *PackageVersion) error {
	a.Later(ctx, "package-sweep", fmt.Sprint(v.PackageID), v.PackageID, time.Minute)
	return a.purgeFiles(ctx, "version_id=?", v.ID, func(ctx context.Context) error {
		_, err := a.DB.Exec(ctx, "DELETE FROM package_versions WHERE id=?", v.ID)
		return err
	})
}

func (a *Service) purgePackage(ctx context.Context, p *Package) error {
	return a.purgeFiles(ctx, "package_id=?", p.ID, func(ctx context.Context) error {
		if _, err := a.DB.Exec(ctx, "DELETE FROM package_versions WHERE package_id=?", p.ID); err != nil {
			return err
		}
		_, err := a.DB.Exec(ctx, "DELETE FROM packages WHERE id=?", p.ID)
		return err
	})
}

func (a *Service) purgeFiles(ctx context.Context, where string, id int64, also func(context.Context) error) error {
	keys, err := db.Vals[string](ctx, a.DB, "SELECT DISTINCT blob FROM package_files WHERE "+where, id)
	if err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if _, err := a.DB.Exec(ctx, "DELETE FROM package_files WHERE "+where, id); err != nil {
			return err
		}
		if err := also(ctx); err != nil {
			return err
		}
		db.After(ctx, func() { a.DropBlobs(db.Detach(ctx), keys...) })
		return nil
	})
}

// PackageRepo finds the repository that an address in a package's own
// description means, when it is one on this instance.
func (a *Service) PackageRepo(ctx context.Context, s string) *Repo {
	s = strings.TrimPrefix(strings.TrimSpace(s), "git+")
	for _, p := range []string{a.Cfg.Instance.URL + "/", "git://" + a.Cfg.Hostname() + "/", "ssh://git@" + a.Cfg.Hostname() + "/", "git@" + a.Cfg.Hostname() + ":"} {
		if x, ok := strings.CutPrefix(s, p); ok {
			l := strings.Split(strings.TrimSuffix(strings.Trim(x, "/"), ".git"), "/")
			if len(l) >= 2 {
				if r, err := a.FindRepo(ctx, l[0], strings.TrimSuffix(l[1], ".git")); err == nil {
					return r
				}
			}
		}
	}
	return nil
}
