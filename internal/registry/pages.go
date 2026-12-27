package registry

import (
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// Step is something to type or to put into a file.
type Step struct {
	Say, Code string
}

// Way is how one format is used with an account.
type Way struct {
	Key, Name string
	Get, Put  []Step
}

func (x *Registry) pages() {
	w := x.Web
	w.AddProfileTab("packages", x.tab)
	for _, base := range []string{"/users/{owner}", "/orgs/{owner}"} {
		w.Handle("GET", base+"/packages", func(p *web.Page) error { return p.Go("/" + p.V("owner") + "?tab=packages") })
		w.Handle("GET", base+"/packages/{kind}/package/{name*}", x.page)
		w.Handle("POST", base+"/packages/{kind}/package/{name*}", web.Signed(x.change))
	}
	w.InRepo("GET", "/pkgs/{kind}/{name*}", core.Read, func(p *web.Page) error {
		k, err := x.S.FindPackage(p.Ctx, p.Repo.Owner, p.V("kind"), p.V("name"), core.Read)
		if err != nil {
			return err
		}
		return p.Go(k.Address())
	})
	w.InRepo("GET", "/packages", core.Read, func(p *web.Page) error {
		return p.Go("/" + p.Repo.Owner.Login + "?tab=packages&q=" + url.QueryEscape(p.Repo.Name))
	})
}

func (x *Registry) tab(p *web.Page, u *core.User) (template.HTML, error) {
	kind, q := p.Q("kind"), strings.ToLower(p.Q("q"))
	all, err := x.S.Packages(p.Ctx, u.ID, 0, "")
	if err != nil {
		return "", err
	}
	kinds := map[string]int{}
	l := []*core.Package{}
	for _, k := range all {
		kinds[k.Kind]++
		name := k.Lower + " " + strings.ToLower(k.Meta.V.Desc)
		if k.Repo != nil {
			name += " " + strings.ToLower(k.Repo.Name)
		}
		if (kind == "" || k.Kind == kind) && strings.Contains(name, q) {
			l = append(l, k)
		}
	}
	sums, _ := x.S.DB.Pairs(p.Ctx, "SELECT package_id, SUM(downloads) FROM package_versions WHERE deleted_at=0 GROUP BY package_id")
	const per = 30
	from := min((p.Num()-1)*per, len(l))
	d := web.M{"U": u, "Any": len(all) > 0, "Kinds": kinds, "Kind": kind, "L": l[from:min(from+per, len(l))], "Got": sums, "Pager": p.Pager(per, len(l))}
	if x.S.CanPublish(p.Ctx, u, nil) == nil {
		d["Ways"] = x.ways(u, nil, nil)
	}
	if p.User != nil {
		if d["Gone"], err = x.S.GonePackages(p.Ctx, u); err != nil {
			return "", err
		}
	}
	return p.HTML("packages/list", "main", d)
}

var order = []string{"container", "npm", "pypi", "cargo", "maven", "nuget", "rubygems", "go", "generic"}

// ways says how to get and to publish packages. Without one it uses a made-up
// name.
func (x *Registry) ways(u *core.User, k *core.Package, v *core.PackageVersion) []Way {
	host, base, owner := x.S.Cfg.Host(), x.S.Cfg.Instance.URL+"/_registry", u.Login
	me := "YOU"
	if !u.IsOrg() {
		me = u.Login
	}
	var out []Way
	for _, key := range order {
		f := x.formats[key]
		if !f.on || k != nil && k.Kind != key || k == nil && key == "go" && u.ID == 0 {
			continue
		}
		name, ver := "hello", "1.0.0"
		if k != nil {
			name = k.Name
		}
		if v != nil {
			ver = v.Version
		}
		w := Way{Key: key, Name: f.name}
		switch key {
		case "container":
			image := host + "/" + strings.ToLower(owner) + "/" + strings.ToLower(name)
			at := image + ":latest"
			if v != nil {
				at = image + "@" + v.Version
				if t := k.TagsOf(v.Version); len(t) > 0 {
					at = image + ":" + t[len(t)-1]
					if k.Meta.V.Tags["latest"] == v.Version {
						at = image + ":latest"
					}
				}
			}
			w.Get = []Step{{"", "docker pull " + at}}
			w.Put = []Step{{"Sign in with your name and an access token.", "docker login " + host + " -u " + me}, {"Build and push.", "docker build -t " + image + ":latest .\ndocker push " + image + ":latest"}}
		case "npm":
			set := "@" + owner + ":registry=" + base + "/npm/\n//" + strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://") + "/npm/:_authToken=${TOKEN}"
			w.Get = []Step{{"", "npm install @" + owner + "/" + name + "@" + ver}, {"In .npmrc, with an access token in TOKEN:", set}}
			w.Put = []Step{{"In .npmrc, with an access token in TOKEN:", set}, {"Call the package @" + owner + "/NAME in package.json, then:", "npm publish"}}
		case "pypi":
			at := base + "/pypi/" + owner + "/"
			w.Get = []Step{{"", "pip install --extra-index-url " + at + "simple/ " + name + "==" + ver}}
			w.Put = []Step{{"The user name is __token__, and the password an access token.", "twine upload --repository-url " + at + " dist/*"}}
		case "cargo":
			at := "sparse+" + base + "/cargo/" + owner + "/"
			if k != nil && k.Visibility == "public" {
				at += "public/"
			}
			set := "[registries." + strings.ToLower(owner) + "]\nindex = \"" + at + "\""
			w.Get = []Step{{"", "cargo add " + name + "@" + ver + " --registry " + strings.ToLower(owner)}, {"In .cargo/config.toml:", set}}
			w.Put = []Step{{"In .cargo/config.toml:", set}, {"", "cargo login --registry " + strings.ToLower(owner) + "\ncargo publish --registry " + strings.ToLower(owner)}}
		case "maven":
			at := Coordinates{"com.example", "hello"}
			repo := "REPO"
			if v != nil {
				at = data[Coordinates](v)
			}
			if k != nil && k.Repo != nil {
				repo = k.Repo.Name
			}
			src := "<repository>\n  <id>" + x.S.Cfg.Hostname() + "</id>\n  <url>" + base + "/maven/" + owner + "/" + repo + "</url>\n</repository>"
			w.Get = []Step{{"In pom.xml:", "<dependency>\n  <groupId>" + at.Group + "</groupId>\n  <artifactId>" + at.Artifact + "</artifactId>\n  <version>" + ver + "</version>\n</dependency>"}, {"Among the repositories, with your name and an access token as its server in settings.xml:", src}}
			w.Put = []Step{{"In distributionManagement, with your name and an access token as its server in settings.xml:", src}, {"", "mvn deploy"}}
		case "nuget":
			at := base + "/nuget/" + owner + "/index.json"
			w.Get = []Step{{"", "dotnet add package " + name + " --version " + ver + " --source " + at}}
			w.Put = []Step{{"", "dotnet nuget push hello.1.0.0.nupkg --api-key $TOKEN --source " + at}}
		case "rubygems":
			at := base + "/rubygems/" + owner
			w.Get = []Step{{"", "gem install " + name + " --version " + ver + " --source " + at}, {"In a Gemfile:", "source \"" + at + "\" do\n  gem \"" + name + "\", \"" + ver + "\"\nend"}}
			w.Put = []Step{{"With an access token in TOKEN:", "GEM_HOST_API_KEY=$TOKEN gem push hello-1.0.0.gem --host " + at}}
		case "go":
			if k != nil {
				continue
			}
			w.Get = []Step{{"Modules need no publishing. This proxy makes them from the tags of repositories:", "GOPROXY=" + base + "/go,direct go get " + x.S.Cfg.Hostname() + "/" + owner + "/REPO@latest"}}
		case "generic":
			at := base + "/generic/" + owner + "/" + name + "/" + ver
			file := "hello.tar.gz"
			if v != nil {
				file = ""
			}
			w.Get = []Step{{"", "curl -LO " + at + "/" + or(file, "FILE")}}
			w.Put = []Step{{"With an access token in TOKEN:", "curl -u " + me + ":$TOKEN -T hello.tar.gz " + at + "/"}}
			if k != nil {
				w.Get = nil
			}
		}
		out = append(out, w)
	}
	return out
}

type fileRow struct {
	*core.PackageFile
	URL string
}

func (x *Registry) get(p *web.Page, need core.Level) (*core.Package, string, error) {
	u, err := x.S.UserByLogin(p.Ctx, p.V("owner"))
	if err != nil {
		return nil, "", err
	}
	name, part := p.V("name"), ""
	k, err := x.S.FindPackage(p.Ctx, u, p.V("kind"), name, need)
	if err != nil {
		for _, s := range []string{"versions", "settings"} {
			if n, ok := strings.CutSuffix(name, "/"+s); ok {
				if k, err = x.S.FindPackage(p.Ctx, u, p.V("kind"), n, need); err == nil {
					part = s
				}
			}
		}
	}
	if err != nil {
		return nil, "", err
	}
	x.S.PackageRole(p.Ctx, k)
	return k, part, nil
}

func (x *Registry) page(p *web.Page) error {
	k, part, err := x.get(p, core.Read)
	if err != nil {
		return err
	}
	role := x.S.PackageRole(p.Ctx, k)
	all, err := x.S.PackageVersions(p.Ctx, k, false)
	if err != nil {
		return err
	}
	d := web.M{"K": k, "Part": part, "Title": k.Name, "Admin": role >= core.Admin && p.User != nil, "Write": role >= core.Write && p.User != nil, "N": len(all)}
	total := int64(0)
	for _, v := range all {
		total += v.Downloads
	}
	d["Total"] = total
	switch part {
	case "versions":
		const per = 50
		from := min((p.Num()-1)*per, len(all))
		d["L"], d["Pager"] = all[from:min(from+per, len(all))], p.Pager(per, len(all))
		if role >= core.Admin && p.User != nil {
			d["Gone"], _ = x.S.PackageVersions(p.Ctx, k, true)
		}
		return p.Render("packages/page", d)
	case "settings":
		if role < core.Admin || p.User == nil {
			return core.ErrNotFound
		}
		return p.Render("packages/page", d)
	}
	if len(all) == 0 {
		if role >= core.Admin && p.User != nil {
			return p.Go(k.Address() + "/versions")
		}
		return core.ErrNotFound
	}
	v := all[0]
	if t := k.Meta.V.Tags["latest"]; t != "" && k.Kind != "container" {
		for _, o := range all {
			if o.Version == t {
				v = o
			}
		}
	} else if k.Kind == "container" {
		// What was tagged last says more than a part of it.
		for _, o := range all {
			if len(k.TagsOf(o.Version)) > 0 {
				v = o
				break
			}
		}
	}
	if k.Kind == "maven" {
		for _, o := range all {
			if !strings.HasSuffix(o.Version, "-SNAPSHOT") {
				v = o
				break
			}
		}
	}
	if n, _ := strconv.ParseInt(p.Q("version"), 10, 64); n != 0 {
		v = nil
		for _, o := range all {
			if o.ID == n {
				v = o
			}
		}
		if v == nil {
			return core.ErrNotFound
		}
		d["Picked"] = true
	}
	d["V"], d["Tags"], d["Ways"] = v, k.TagsOf(v.Version), x.ways(k.Owner, k, v)
	files, err := x.S.PackageFiles(p.Ctx, v.ID)
	if err != nil {
		return err
	}
	rows, size := []fileRow{}, int64(0)
	for _, f := range files {
		size += f.Size
		r := fileRow{PackageFile: f}
		at := x.S.Cfg.Instance.URL + "/_registry/" + k.Kind + "/"
		switch k.Kind {
		case "generic":
			r.URL = at + k.Owner.Login + "/" + k.Name + "/" + v.Version + "/" + url.PathEscape(f.Name)
		case "npm":
			r.URL = at + "@" + k.Owner.Login + "/" + k.Name + "/-/" + url.PathEscape(f.Name)
		case "pypi":
			r.URL = at + k.Owner.Login + "/files/" + pyName(k.Name) + "/" + v.Version + "/" + url.PathEscape(f.Name)
		case "nuget":
			r.URL = at + k.Owner.Login + "/download/" + k.Lower + "/" + strings.ToLower(v.Version) + "/" + url.PathEscape(f.Name)
		case "rubygems":
			r.URL = at + k.Owner.Login + "/gems/" + url.PathEscape(f.Name)
		}
		rows = append(rows, r)
	}
	if k.Kind == "container" {
		im := data[Image](v)
		size = im.Size
		d["Image"] = im
	}
	d["Files"], d["Size"], d["L"] = rows, size, all[:min(len(all), 8)]
	if v.Meta.V.CommitID != "" && k.Repo != nil && x.S.Can(p.Ctx, k.Repo, core.Read, "contents") {
		if _, err := x.S.Git(k.Repo).Commit(v.Meta.V.CommitID); err == nil {
			d["Commit"] = v.Meta.V.CommitID
		}
	}
	return p.Render("packages/page", d)
}

func (x *Registry) change(p *web.Page) error {
	if p.F("do") == "restore" {
		u, err := x.S.UserByLogin(p.Ctx, p.V("owner"))
		if err != nil {
			return err
		}
		k, err := x.S.RestorePackage(p.Ctx, u, p.V("kind"), p.V("name"))
		if err != nil {
			return err
		}
		return p.Go(k.Address(), "The package is back.")
	}
	k, _, err := x.get(p, core.Admin)
	if err != nil {
		return err
	}
	at := k.Address()
	id := p.FN("id")
	switch p.F("do") {
	case "delete-version":
		v, err := db.ByID[core.PackageVersion](p.Ctx, x.S.DB, id)
		if err != nil || v.PackageID != k.ID || v.DeletedAt != 0 {
			return core.ErrNotFound
		}
		if err := x.S.DeleteVersion(p.Ctx, k, v); err != nil {
			return err
		}
		return p.Go(at+"/versions", "The version is deleted. For 30 days you can bring it back below.")
	case "restore-version":
		if _, err := x.S.RestoreVersion(p.Ctx, k, id); err != nil {
			return err
		}
		return p.Go(at+"/versions", "The version is back.")
	case "delete":
		if p.F("confirm") != k.Name {
			return core.Bad(422, "Type the name of the package to delete it.")
		}
		if err := x.S.DeletePackage(p.Ctx, k); err != nil {
			return err
		}
		return p.Go("/"+k.Owner.Login+"?tab=packages", "The package is deleted. For 30 days you can bring it back below.")
	case "visibility":
		v := p.F("visibility")
		if v != "public" && v != "private" && v != "internal" {
			return core.Bad(422, "A package is public, internal or private.")
		}
		k.Visibility = v
		x.S.Audit(p.Ctx, 0, k.RepoID, "package.visibility", M{"package": k.Name, "visibility": v})
		if err := db.Save(p.Ctx, x.S.DB, k, "visibility"); err != nil {
			return err
		}
		return p.Go(at+"/settings", "Saved.")
	case "repo":
		k.RepoID = 0
		if s := p.F("repo"); s != "" {
			r, err := x.S.Repo(p.Ctx, k.Owner.Login, strings.TrimPrefix(s, k.Owner.Login+"/"), core.Write, "metadata")
			if err != nil || r.OwnerID != k.OwnerID {
				return core.Bad(422, "There is no repository %s of %s that you can write to.", s, k.Owner.Login)
			}
			k.RepoID = r.ID
		}
		if err := db.Save(p.Ctx, x.S.DB, k, "repo_id"); err != nil {
			return err
		}
		return p.Go(at+"/settings", "Saved.")
	}
	return core.Bad(http.StatusUnprocessableEntity, "That isn't something to do with a package.")
}
