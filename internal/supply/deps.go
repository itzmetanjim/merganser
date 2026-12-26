// Package supply knows what a repository is made of: the packages that its
// lock files name, the weaknesses known of them, and what other tools report
// about its code.
package supply

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"golang.org/x/mod/modfile"
	"gopkg.in/yaml.v3"
)

// Dep is a package that a file asks for.
type Dep struct {
	Eco     string `json:"e"` // as clients of the API call it: npm, pip, go, ...
	Name    string `json:"n"`
	Version string `json:"v,omitempty"` // exact, or nothing
	Range   string `json:"r,omitempty"`
	Dev     bool   `json:"d,omitempty"`
	Direct  bool   `json:"i,omitempty"`
	URL     string `json:"u,omitempty"` // a package address, when a tool gave one
}

// names are what others call the same kinds of packages.
var names = map[string]struct{ osv, purl string }{
	"npm": {"npm", "npm"}, "pip": {"PyPI", "pypi"}, "go": {"Go", "golang"}, "rust": {"crates.io", "cargo"}, "rubygems": {"RubyGems", "gem"}, "composer": {"Packagist", "composer"},
	"maven": {"Maven", "maven"}, "nuget": {"NuGet", "nuget"}, "actions": {"GitHub Actions", "githubactions"}, "erlang": {"Hex", "hex"}, "pub": {"Pub", "pub"},
}

// Purl is the address that names a package everywhere.
func (d *Dep) Purl() string {
	if d.URL != "" {
		return d.URL
	}
	n := d.Name
	switch d.Eco {
	case "npm":
		n = strings.Replace(n, "@", "%40", 1)
	case "pip":
		n = strings.ToLower(strings.ReplaceAll(n, "_", "-"))
	case "maven":
		n = strings.Replace(n, ":", "/", 1)
	}
	s := "pkg:" + names[d.Eco].purl + "/" + n
	if d.Version != "" {
		s += "@" + strings.ReplaceAll(d.Version, "+", "%2B")
	}
	return s
}

// skip are folders with copies of what others wrote.
var skip = regexp.MustCompile(`(^|/)(node_modules|vendor|third_party|testdata|\.venv|venv)/`)

type parser func(name string, b []byte) (string, []Dep)

var files = map[string]parser{
	"package-lock.json": npmLock, "npm-shrinkwrap.json": npmLock, "yarn.lock": yarnLock, "pnpm-lock.yaml": pnpmLock, "bun.lock": bunLock, "package.json": packageJSON,
	"go.mod": goMod, "poetry.lock": pyLock, "uv.lock": pyLock, "pdm.lock": pyLock, "pylock.toml": pyLock, "Pipfile.lock": pipLock, "pyproject.toml": pyProject,
	"Cargo.lock": cargoLock, "Gemfile.lock": gemLock, "gems.locked": gemLock, "composer.lock": composerLock, "pom.xml": pom, "gradle.lockfile": gradleLock,
	"packages.lock.json": nugetLock, "mix.lock": mixLock, "pubspec.lock": pubLock,
}

var reReq = regexp.MustCompile(`^(.*[-_.])?requirements([-_.].*)?\.(txt|in)$`)

func parserFor(p string) parser {
	if skip.MatchString(p) {
		return nil
	}
	b := path.Base(p)
	if f := files[b]; f != nil {
		return f
	}
	d := path.Dir(p)
	switch {
	case reReq.MatchString(b):
		return requirements
	case strings.HasSuffix(b, "proj") && strings.Contains(b, "."): // csproj, fsproj, vbproj
		return csproj
	case (d == ".forge/workflows" || d == ".github/workflows") && (strings.HasSuffix(b, ".yml") || strings.HasSuffix(b, ".yaml")), b == "action.yml", b == "action.yaml":
		return workflow
	}
	return nil
}

// Known reports whether a file can say what a project needs.
func Known(p string) bool { return parserFor(p) != nil }

// locks are files that say more than another one beside them.
var locks = map[string][]string{"package.json": {"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock"}, "pyproject.toml": {"poetry.lock", "uv.lock", "pdm.lock", "pylock.toml"}}

// Wanted leaves out what a lock file beside it says better.
func Wanted(paths []string) []string {
	have := map[string]bool{}
	for _, p := range paths {
		have[p] = true
	}
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		if !Known(p) {
			return true
		}
		return slices.ContainsFunc(locks[path.Base(p)], func(l string) bool { return have[path.Join(path.Dir(p), l)] })
	})
}

// Parse reads a file. The packages come sorted, each version once.
func Parse(p string, b []byte) (eco string, deps []Dep) {
	f := parserFor(p)
	if f == nil {
		return "", nil
	}
	defer func() {
		if recover() != nil { // a file of an unexpected shape says nothing
			deps = nil
		}
	}()
	eco, l := f(path.Base(p), b)
	at := map[[2]string]int{}
	for _, d := range l {
		if d.Eco = eco; d.Name == "" {
			continue
		}
		k := [2]string{d.Name, d.Version}
		if i, ok := at[k]; ok {
			deps[i].Dev, deps[i].Direct = deps[i].Dev && d.Dev, deps[i].Direct || d.Direct
			continue
		}
		at[k] = len(deps)
		deps = append(deps, d)
	}
	slices.SortStableFunc(deps, func(a, b Dep) int { return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version) })
	return eco, deps
}

func npmLock(_ string, b []byte) (string, []Dep) {
	type old struct {
		Version  string
		Dev      bool
		Requires any
		Deps     map[string]json.RawMessage `json:"dependencies"`
	}
	var m struct {
		Packages map[string]struct {
			Name, Version string
			Dev, Link     bool
			Deps          map[string]string `json:"dependencies"`
			DevDeps       map[string]string `json:"devDependencies"`
			Optional      map[string]string `json:"optionalDependencies"`
		}
		Deps map[string]json.RawMessage `json:"dependencies"`
	}
	if json.Unmarshal(b, &m) != nil {
		return "npm", nil
	}
	var out []Dep
	if m.Packages != nil {
		root := m.Packages[""]
		for k, p := range m.Packages {
			i := strings.LastIndex(k, "node_modules/")
			if i < 0 || p.Link || p.Version == "" {
				continue
			}
			n := k[i+13:]
			_, a := root.Deps[n]
			_, d := root.DevDeps[n]
			_, o := root.Optional[n]
			if p.Name != "" {
				n = p.Name
			}
			out = append(out, Dep{Name: n, Version: p.Version, Dev: p.Dev, Direct: i == 0 && (a || d || o)})
		}
		return "npm", out
	}
	var walk func(l map[string]json.RawMessage, top bool)
	walk = func(l map[string]json.RawMessage, top bool) {
		for n, js := range l {
			var o old
			if json.Unmarshal(js, &o) == nil {
				out = append(out, Dep{Name: n, Version: o.Version, Dev: o.Dev, Direct: top})
				walk(o.Deps, false)
			}
		}
	}
	walk(m.Deps, true)
	return "npm", out
}

func packageJSON(_ string, b []byte) (string, []Dep) {
	var m struct {
		Deps    map[string]string `json:"dependencies"`
		DevDeps map[string]string `json:"devDependencies"`
	}
	json.Unmarshal(b, &m)
	var out []Dep
	for n, r := range m.Deps {
		out = append(out, Dep{Name: n, Range: r, Direct: true})
	}
	for n, r := range m.DevDeps {
		out = append(out, Dep{Name: n, Range: r, Dev: true, Direct: true})
	}
	return "npm", out
}

var reYarn = regexp.MustCompile(`(?m)^"?((?:@[^/@\s"]+/)?[^@\s"]+)@[^\n]*:\n(?:[ \t]+[^\n]*\n)*?[ \t]+version:? "?([^"\s]+)"?`)

func yarnLock(_ string, b []byte) (string, []Dep) {
	var out []Dep
	for _, m := range reYarn.FindAllSubmatch(bytes.ReplaceAll(b, []byte("\r"), nil), -1) {
		if v := string(m[2]); v != "0.0.0-use.local" {
			out = append(out, Dep{Name: string(m[1]), Version: v})
		}
	}
	return "npm", out
}

func pnpmLock(_ string, b []byte) (string, []Dep) {
	type spec struct {
		Deps    map[string]any `yaml:"dependencies"`
		DevDeps map[string]any `yaml:"devDependencies"`
	}
	var m struct {
		spec      `yaml:",inline"`
		Importers map[string]spec
		Packages  map[string]struct{ Dev bool }
	}
	if yaml.Unmarshal(b, &m) != nil {
		return "npm", nil
	}
	direct := map[string]bool{}
	for _, s := range append([]spec{m.spec}, slices.Collect(func(yield func(spec) bool) {
		for _, s := range m.Importers {
			if !yield(s) {
				return
			}
		}
	})...) {
		for n := range s.Deps {
			direct[n] = true
		}
		for n := range s.DevDeps {
			direct[n] = true
		}
	}
	var out []Dep
	for k, p := range m.Packages {
		k, _, _ = strings.Cut(strings.TrimPrefix(k, "/"), "(")
		i := strings.LastIndex(k, "@")
		if i <= 0 {
			if i = strings.LastIndex(k, "/"); i <= 0 {
				continue
			}
		}
		v, _, _ := strings.Cut(k[i+1:], "_")
		out = append(out, Dep{Name: k[:i], Version: v, Dev: p.Dev, Direct: direct[k[:i]]})
	}
	return "npm", out
}

var reComma = regexp.MustCompile(`,(\s*[}\]])`)

func bunLock(_ string, b []byte) (string, []Dep) {
	var m struct {
		Workspaces map[string]struct {
			Deps    map[string]string `json:"dependencies"`
			DevDeps map[string]string `json:"devDependencies"`
		}
		Packages map[string][]any
	}
	if json.Unmarshal(reComma.ReplaceAll(b, []byte("$1")), &m) != nil {
		return "npm", nil
	}
	var out []Dep
	for _, p := range m.Packages {
		if len(p) == 0 {
			continue
		}
		s, _ := p[0].(string)
		if i := strings.LastIndex(s, "@"); i > 0 && !strings.Contains(s[i:], ":") {
			d := Dep{Name: s[:i], Version: s[i+1:]}
			for _, w := range m.Workspaces {
				_, a := w.Deps[d.Name]
				_, v := w.DevDeps[d.Name]
				d.Direct = d.Direct || a || v
			}
			out = append(out, d)
		}
	}
	return "npm", out
}

func goMod(_ string, b []byte) (string, []Dep) {
	f, err := modfile.ParseLax("go.mod", b, nil)
	if err != nil {
		return "go", nil
	}
	var out []Dep
	for _, r := range f.Require {
		out = append(out, Dep{Name: r.Mod.Path, Version: strings.TrimPrefix(r.Mod.Version, "v"), Direct: !r.Indirect})
	}
	return "go", out
}

func pyLock(_ string, b []byte) (string, []Dep) {
	type pkg struct {
		Name, Version, Category string
		Source                  map[string]any
		Dependencies            any
		Dev                     map[string]any `toml:"dev-dependencies"`
	}
	var m struct{ Package, Packages []pkg }
	toml.Unmarshal(b, &m)
	direct := map[string]bool{}
	names := func(v any) {
		l, _ := v.([]any)
		if t, ok := v.([]map[string]any); ok {
			for _, d := range t {
				l = append(l, d)
			}
		}
		for _, d := range l {
			if d, ok := d.(map[string]any); ok {
				n, _ := d["name"].(string)
				direct[n] = true
			}
		}
	}
	var out []Dep
	for _, p := range append(m.Package, m.Packages...) {
		if p.Source["virtual"] != nil || p.Source["editable"] != nil {
			names(p.Dependencies)
			for _, d := range p.Dev {
				names(d)
			}
			continue
		}
		out = append(out, Dep{Name: p.Name, Version: p.Version, Dev: p.Category == "dev"})
	}
	for i := range out {
		out[i].Direct = direct[out[i].Name]
	}
	return "pip", out
}

func pipLock(_ string, b []byte) (string, []Dep) {
	var m map[string]map[string]struct{ Version string }
	var raw map[string]json.RawMessage
	json.Unmarshal(b, &raw)
	delete(raw, "_meta")
	b, _ = json.Marshal(raw)
	json.Unmarshal(b, &m)
	var out []Dep
	for part, l := range m {
		for n, p := range l {
			out = append(out, Dep{Name: n, Version: strings.TrimPrefix(p.Version, "=="), Dev: part == "develop"})
		}
	}
	return "pip", out
}

var rePy = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*([^;#]*)`)

func pyDep(s string) (Dep, bool) {
	m := rePy.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Dep{}, false
	}
	d := Dep{Name: m[1], Direct: true}
	r, _, _ := strings.Cut(strings.TrimSpace(m[2]), " --hash")
	r = strings.Trim(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(r), "\\")), "()")
	if v, ok := strings.CutPrefix(r, "=="); ok && !strings.ContainsAny(v, "*,<>!=~") {
		d.Version = strings.TrimSpace(v)
	} else {
		d.Range = r
	}
	return d, true
}

func requirements(_ string, b []byte) (string, []Dep) {
	var out []Dep
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" || l[0] == '#' || l[0] == '-' || strings.Contains(l, "://") {
			continue
		}
		if d, ok := pyDep(l); ok {
			out = append(out, d)
		}
	}
	return "pip", out
}

func pyProject(_ string, b []byte) (string, []Dep) {
	var m struct {
		Project struct {
			Deps  []string            `toml:"dependencies"`
			Extra map[string][]string `toml:"optional-dependencies"`
		}
	}
	toml.Unmarshal(b, &m)
	var out []Dep
	for _, s := range m.Project.Deps {
		if d, ok := pyDep(s); ok {
			out = append(out, d)
		}
	}
	for _, l := range m.Project.Extra {
		for _, s := range l {
			if d, ok := pyDep(s); ok {
				out = append(out, d)
			}
		}
	}
	return "pip", out
}

func cargoLock(_ string, b []byte) (string, []Dep) {
	var m struct {
		Package []struct {
			Name, Version, Source string
			Deps                  []string `toml:"dependencies"`
		}
	}
	toml.Unmarshal(b, &m)
	direct := map[string]bool{}
	for _, p := range m.Package {
		if p.Source == "" {
			for _, d := range p.Deps {
				n, _, _ := strings.Cut(d, " ")
				direct[n] = true
			}
		}
	}
	var out []Dep
	for _, p := range m.Package {
		if p.Source != "" {
			out = append(out, Dep{Name: p.Name, Version: p.Version, Direct: direct[p.Name]})
		}
	}
	return "rust", out
}

var reGem = regexp.MustCompile(`^    (\S+) \(([^)]+)\)$`)

func gemLock(_ string, b []byte) (string, []Dep) {
	part := ""
	direct := map[string]bool{}
	var out []Dep
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		if l != "" && l[0] != ' ' {
			part = l
			continue
		}
		if part == "DEPENDENCIES" {
			if f := strings.Fields(l); len(f) > 0 {
				direct[strings.TrimSuffix(f[0], "!")] = true
			}
		} else if m := reGem.FindStringSubmatch(l); m != nil && part == "GEM" {
			v, _, _ := strings.Cut(m[2], "-")
			out = append(out, Dep{Name: m[1], Version: v})
		}
	}
	for i := range out {
		out[i].Direct = direct[out[i].Name]
	}
	return "rubygems", out
}

func composerLock(_ string, b []byte) (string, []Dep) {
	type pkg struct{ Name, Version string }
	var m struct {
		Packages []pkg
		Dev      []pkg `json:"packages-dev"`
	}
	json.Unmarshal(b, &m)
	var out []Dep
	for _, p := range m.Packages {
		out = append(out, Dep{Name: p.Name, Version: strings.TrimPrefix(p.Version, "v")})
	}
	for _, p := range m.Dev {
		out = append(out, Dep{Name: p.Name, Version: strings.TrimPrefix(p.Version, "v"), Dev: true})
	}
	return "composer", out
}

var reProp = regexp.MustCompile(`\$\{([^}]+)\}`)

func pom(_ string, b []byte) (string, []Dep) {
	type dep struct {
		Group    string `xml:"groupId"`
		Artifact string `xml:"artifactId"`
		Version  string `xml:"version"`
		Scope    string `xml:"scope"`
	}
	var m struct {
		Version string `xml:"version"`
		Parent  struct {
			Version string `xml:"version"`
		} `xml:"parent"`
		Props struct {
			L []struct {
				XMLName xml.Name
				V       string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"properties"`
		Deps    []dep `xml:"dependencies>dependency"`
		Managed []dep `xml:"dependencyManagement>dependencies>dependency"`
	}
	if xml.Unmarshal(b, &m) != nil {
		return "maven", nil
	}
	props := map[string]string{"project.version": m.Version, "project.parent.version": m.Parent.Version}
	for _, p := range m.Props.L {
		props[p.XMLName.Local] = strings.TrimSpace(p.V)
	}
	fill := func(s string) string {
		for range 4 {
			s = reProp.ReplaceAllStringFunc(s, func(x string) string {
				if v, ok := props[x[2:len(x)-1]]; ok {
					return v
				}
				return x
			})
		}
		return strings.TrimSpace(s)
	}
	managed := map[string]string{}
	for _, d := range m.Managed {
		managed[fill(d.Group)+":"+fill(d.Artifact)] = fill(d.Version)
	}
	var out []Dep
	for _, d := range m.Deps {
		x := Dep{Name: fill(d.Group) + ":" + fill(d.Artifact), Version: fill(d.Version), Dev: d.Scope == "test", Direct: true}
		if x.Version == "" {
			x.Version = managed[x.Name]
		}
		if strings.ContainsAny(x.Version, "$[(,") {
			x.Version, x.Range = "", x.Version
		}
		out = append(out, x)
	}
	return "maven", out
}

func gradleLock(_ string, b []byte) (string, []Dep) {
	var out []Dep
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" || l[0] == '#' {
			continue
		}
		l, conf, _ := strings.Cut(l, "=")
		if p := strings.Split(l, ":"); len(p) == 3 {
			out = append(out, Dep{Name: p[0] + ":" + p[1], Version: p[2], Dev: strings.HasPrefix(conf, "test") && !strings.Contains(conf, "compileClasspath,") && !strings.Contains(conf, "runtimeClasspath,")})
		}
	}
	return "maven", out
}

func nugetLock(_ string, b []byte) (string, []Dep) {
	var m struct {
		Deps map[string]map[string]struct{ Type, Resolved string } `json:"dependencies"`
	}
	json.Unmarshal(b, &m)
	var out []Dep
	for _, l := range m.Deps {
		for n, p := range l {
			if p.Type != "Project" {
				out = append(out, Dep{Name: n, Version: p.Resolved, Direct: p.Type == "Direct"})
			}
		}
	}
	return "nuget", out
}

func csproj(_ string, b []byte) (string, []Dep) {
	var m struct {
		Refs []struct {
			Name    string `xml:"Include,attr"`
			Version string `xml:"Version,attr"`
			Inner   string `xml:"Version"`
		} `xml:"ItemGroup>PackageReference"`
	}
	xml.Unmarshal(b, &m)
	var out []Dep
	for _, r := range m.Refs {
		d := Dep{Name: r.Name, Version: r.Version + r.Inner, Direct: true}
		if strings.ContainsAny(d.Version, "$*[(,") {
			d.Version, d.Range = "", d.Version
		}
		out = append(out, d)
	}
	return "nuget", out
}

var reMix = regexp.MustCompile(`"([^"]+)": \{:hex, :[^,]+, "([^"]+)"`)

func mixLock(_ string, b []byte) (string, []Dep) {
	var out []Dep
	for _, m := range reMix.FindAllSubmatch(b, -1) {
		out = append(out, Dep{Name: string(m[1]), Version: string(m[2])})
	}
	return "erlang", out
}

func pubLock(_ string, b []byte) (string, []Dep) {
	var m struct {
		Packages map[string]struct{ Dependency, Source, Version string }
	}
	yaml.Unmarshal(b, &m)
	var out []Dep
	for n, p := range m.Packages {
		if p.Source == "hosted" {
			out = append(out, Dep{Name: n, Version: p.Version, Dev: strings.HasSuffix(p.Dependency, "dev"), Direct: strings.HasPrefix(p.Dependency, "direct")})
		}
	}
	return "pub", out
}

var reUses = regexp.MustCompile(`(?m)^[ \t-]*uses:\s*["']?([A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+)@([^\s"'#]+)`)

func workflow(_ string, b []byte) (string, []Dep) {
	var out []Dep
	for _, m := range reUses.FindAllSubmatch(b, -1) {
		out = append(out, Dep{Name: string(m[1]), Version: strings.TrimPrefix(string(m[2]), "v"), Direct: true})
	}
	return "actions", out
}
