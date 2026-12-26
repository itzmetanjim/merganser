package registry

import (
	"encoding/hex"
	"encoding/xml"
	"io"
	"slices"
	"strings"
	"time"

	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Coordinates say what a Maven artifact is called.
type Coordinates struct {
	Group    string `json:"group"`
	Artifact string `json:"artifact"`
}

var sums = []string{".sha1", ".md5", ".sha256", ".sha512"}

func digest(b []byte, ext string) string {
	switch ext {
	case ".sha1":
		s := sha1.Sum(b)
		return hex.EncodeToString(s[:])
	case ".md5":
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	case ".sha512":
		s := sha512.Sum512(b)
		return hex.EncodeToString(s[:])
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (c *call) maven() error {
	l := c.parts()
	if len(l) < 5 {
		return core.Bad(404, "The address is OWNER/REPO/GROUP/ARTIFACT/VERSION/FILE.")
	}
	owner, repo, l := l[0], l[1], l[2:]
	file := l[len(l)-1]
	base, ext := file, ""
	for _, e := range sums {
		if s, ok := strings.CutSuffix(file, e); ok {
			base, ext = s, e
		}
	}
	version := ""
	if base != "maven-metadata.xml" || strings.HasSuffix(l[len(l)-2], "-SNAPSHOT") {
		version, l = l[len(l)-2], l[:len(l)-1]
	}
	l = l[:len(l)-1]
	if len(l) < 2 {
		return core.ErrNotFound
	}
	at := Coordinates{strings.Join(l[:len(l)-1], "."), l[len(l)-1]}
	name := at.Group + "." + at.Artifact
	if c.is("GET") {
		p, err := c.find(owner, name)
		if err != nil {
			return err
		}
		if version == "" {
			b, err := c.mavenIndex(p, at)
			if err != nil {
				return err
			}
			if ext != "" {
				return c.Text(200, "text/plain", digest(b, ext))
			}
			return c.Text(200, "application/xml", string(b))
		}
		v, files, err := c.version(p, version)
		if err != nil {
			return err
		}
		f := pick(files, base)
		if f == nil {
			return core.ErrNotFound
		}
		if ext != "" {
			return c.Text(200, "text/plain", map[string]string{".sha1": f.SHA1, ".md5": f.MD5, ".sha256": f.SHA256, ".sha512": f.SHA512}[ext])
		}
		if c.R.Method == "GET" && (strings.HasSuffix(base, ".jar") || strings.HasSuffix(base, ".aar") || strings.HasSuffix(base, ".war")) {
			c.S.CountDownload(c.Ctx, v)
		}
		kind := ""
		if strings.HasSuffix(base, ".pom") || strings.HasSuffix(base, ".xml") {
			kind = "application/xml"
		}
		return c.send(f, kind)
	}
	if !c.is("PUT") {
		return errMethod
	}
	u, err := c.owner(owner)
	if err != nil {
		return err
	}
	r, err := c.S.Repo(c.Ctx, owner, repo, core.Read, "metadata")
	if err != nil {
		return core.Bad(404, "There is no repository %s/%s for this package.", owner, repo)
	}
	if !reName.MatchString(at.Artifact) {
		return core.Bad(400, "%q can't be the name of an artifact.", at.Artifact)
	}
	p, err := c.S.PublishTo(c.Ctx, u, "maven", name, r)
	if err != nil {
		return err
	}
	if version == "" { // the list of versions is made here
		io.Copy(io.Discard, io.LimitReader(c.R.Body, 1<<20))
		c.W.WriteHeader(201)
		return nil
	}
	if !reVer.MatchString(version) {
		return core.Bad(400, "%q can't be a version.", version)
	}
	unlock := c.S.Lock("maven/" + name + "/" + version)
	defer unlock()
	v, files, err := c.version(p, version)
	if err != nil && core.StatusOf(err) != 404 {
		return err
	}
	old := pick(files, base)
	if ext != "" {
		b, err := c.body(1)
		if err != nil {
			return err
		}
		if f := strings.Fields(string(b)); old != nil && len(f) > 0 && f[0] != (map[string]string{".sha1": old.SHA1, ".md5": old.MD5, ".sha256": old.SHA256, ".sha512": old.SHA512}[ext]) {
			return core.Bad(400, "%s was damaged on the way.", base)
		}
		c.W.WriteHeader(201)
		return nil
	}
	if old != nil && !strings.HasSuffix(version, "-SNAPSHOT") {
		return core.Bad(409, "%s of version %s exists already.", base, version)
	}
	f, err := c.S.StoreFile(c.Ctx, base, c.R.Body, false)
	if err != nil {
		return err
	}
	if v == nil {
		v = &core.PackageVersion{Version: version}
		v.Meta.V.Data = raw(at)
		if err := c.S.AddVersion(c.Ctx, p, v, f); err != nil {
			return err
		}
	} else {
		if old != nil {
			c.S.DB.Exec(c.Ctx, "DELETE FROM package_files WHERE id=?", old.ID)
			c.S.DropBlobs(c.Ctx, old.Blob)
		}
		f.PackageID, f.VersionID, f.CreatedAt = p.ID, v.ID, db.Now()
		if err := db.Insert(c.Ctx, c.S.DB, f); err != nil {
			return err
		}
	}
	if strings.HasSuffix(base, ".pom") {
		c.readPom(p, v, f)
	}
	c.W.WriteHeader(201)
	return nil
}

func (c *call) readPom(p *core.Package, v *core.PackageVersion, f *core.PackageFile) {
	r, _, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return
	}
	defer r.Close()
	var m struct {
		Desc     string   `xml:"description"`
		URL      string   `xml:"url"`
		Licenses []string `xml:"licenses>license>name"`
	}
	if xml.NewDecoder(io.LimitReader(r, 4<<20)).Decode(&m) != nil {
		return
	}
	v.Meta.V.Desc, v.Meta.V.License = strings.TrimSpace(m.Desc), strings.Join(m.Licenses, ", ")
	db.Save(c.Ctx, c.S.DB, v, "meta")
	c.S.EditPackage(c.Ctx, p, func(pm *core.PackageMeta) {
		pm.Desc, pm.License, pm.Home = or(v.Meta.V.Desc, pm.Desc), or(v.Meta.V.License, pm.License), or(strings.TrimSpace(m.URL), pm.Home)
	})
}

type mavenMeta struct {
	XMLName  xml.Name `xml:"metadata"`
	Group    string   `xml:"groupId"`
	Artifact string   `xml:"artifactId"`
	Latest   string   `xml:"versioning>latest,omitempty"`
	Release  string   `xml:"versioning>release,omitempty"`
	Versions []string `xml:"versioning>versions>version"`
	Updated  string   `xml:"versioning>lastUpdated"`
}

func (c *call) mavenIndex(p *core.Package, at Coordinates) ([]byte, error) {
	l, err := c.S.PackageVersions(c.Ctx, p, false)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, core.ErrNotFound
	}
	slices.Reverse(l)
	m := mavenMeta{Group: at.Group, Artifact: at.Artifact, Updated: time.Unix(p.UpdatedAt, 0).UTC().Format("20060102150405")}
	for _, v := range l {
		m.Versions = append(m.Versions, v.Version)
		m.Latest = v.Version
		if !strings.HasSuffix(v.Version, "-SNAPSHOT") {
			m.Release = v.Version
		}
	}
	b, err := xml.MarshalIndent(m, "", "  ")
	return append([]byte(xml.Header), b...), err
}
