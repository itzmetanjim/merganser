package supply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// M is an object.
type M = map[string]any

// Supply is the component.
type Supply struct {
	S      *core.Service
	A      *api.API
	Web    *web.Web
	client *http.Client
}

// Manifest is what one file of the default branch asks for, or what a tool sent
// in its place.
type Manifest struct {
	ID        int64       `db:"id"`
	RepoID    int64       `db:"repo_id"`
	Path      string      `db:"path"`
	Eco       string      `db:"ecosystem"`
	BlobID    string      `db:"blob_id"` // empty for what a tool sent
	Deps      db.J[[]Dep] `db:"deps"`
	UpdatedAt int64       `db:"updated_at"`
}

// Table names the table.
func (Manifest) Table() string { return "manifests" }

// New connects the component to an instance.
func New(s *core.Service, a *api.API, w *web.Web) *Supply {
	x := &Supply{S: s, A: a, Web: w, client: core.Client(true, 30*time.Second)}
	if s.Cfg.Components.Dependencies {
		s.On(x.event)
		s.Handle("dependencies", x.task)
		x.depsREST()
		x.pages()
	}
	if s.Cfg.Components.CodeScanning {
		x.scanREST()
	}
	return x
}

func (x *Supply) event(ctx context.Context, e *core.Event) {
	switch {
	case e.Name == "push" && e.Repo != nil && e.Push != nil && e.Push.Ref == "refs/heads/"+e.Repo.Branch:
		x.Look(ctx, e.Repo)
	case e.Name == "repository" && e.Action == "edited" && e.Repo != nil:
		x.Look(ctx, e.Repo) // the main branch may be another one
	}
}

// Look reads the files of a repository again.
func (x *Supply) Look(ctx context.Context, r *core.Repo) {
	x.S.Later(ctx, "dependencies", fmt.Sprint(r.ID), r.ID, 0)
}

func (x *Supply) task(ctx context.Context, t *core.Task) error {
	var id int64
	if json.Unmarshal([]byte(t.Payload), &id) != nil {
		return nil
	}
	r, err := x.S.RepoByID(ctx, id)
	if err != nil {
		return nil
	}
	defer x.S.Lock(fmt.Sprint("dependencies/", id))()
	if err := x.read(ctx, r); err != nil {
		return err
	}
	found, err := x.check(ctx, r)
	if found {
		// The database learns of new weaknesses every day.
		day := time.Now().Add(24 * time.Hour)
		x.S.Later(ctx, "dependencies", fmt.Sprint(id, "/", day.Format("2006-01-02")), id, 24*time.Hour)
	}
	return err
}

// at reads what a commit asks for.
func (x *Supply) at(ctx context.Context, r *core.Repo, rev string, have map[string]*Manifest) ([]*Manifest, error) {
	g := x.S.Git(r)
	l, err := g.Tree(ctx, rev, "", true)
	if err != nil {
		return nil, err
	}
	blob := map[string]string{}
	var paths []string
	for _, e := range l {
		if e.Type == "blob" && e.Mode != "120000" && e.Size < 32<<20 && Known(e.Path) {
			blob[e.Path] = e.ID
			paths = append(paths, e.Path)
		}
	}
	var out []*Manifest
	for _, p := range Wanted(paths) {
		if m := have[p]; m != nil && m.BlobID == blob[p] {
			out = append(out, m)
			continue
		}
		o, err := g.Read(blob[p])
		if err != nil {
			return nil, err
		}
		m := &Manifest{RepoID: r.ID, Path: p, BlobID: blob[p], UpdatedAt: db.Now()}
		m.Eco, m.Deps.V = Parse(p, o.Data)
		if len(m.Deps.V) > 0 || have[p] != nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func (x *Supply) read(ctx context.Context, r *core.Repo) error {
	old, err := db.Many[Manifest](ctx, x.S.DB, "WHERE t.repo_id=? AND t.blob_id<>''", r.ID)
	if err != nil {
		return err
	}
	have := map[string]*Manifest{}
	for _, m := range old {
		have[m.Path] = m
	}
	g := x.S.Git(r)
	var now []*Manifest
	if head, err := g.Branch(r.Branch); err == nil {
		if now, err = x.at(ctx, r, head, have); err != nil {
			return err
		}
	}
	return x.S.DB.Tx(ctx, func(ctx context.Context) error {
		keep := map[string]bool{}
		for _, m := range now {
			if len(m.Deps.V) == 0 {
				continue
			}
			keep[m.Path] = true
			if o := have[m.Path]; o != nil && o != m {
				m.ID = o.ID
				err = db.Save(ctx, x.S.DB, m)
			} else if o == nil {
				err = db.Insert(ctx, x.S.DB, m)
			}
			if err != nil {
				return err
			}
		}
		for p, m := range have {
			if !keep[p] {
				if _, err := x.S.DB.Exec(ctx, "DELETE FROM manifests WHERE id=?", m.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Manifests lists what a repository asks for.
func (x *Supply) Manifests(ctx context.Context, r *core.Repo) ([]*Manifest, error) {
	return db.Many[Manifest](ctx, x.S.DB, "WHERE t.repo_id=? ORDER BY t.path", r.ID)
}

// The database.

type osvVuln struct {
	ID        string    `json:"id"`
	Summary   string    `json:"summary"`
	Details   string    `json:"details"`
	Aliases   []string  `json:"aliases"`
	Withdrawn string    `json:"withdrawn"`
	err       error     // why it couldn't be read
	Severity  []osvRate `json:"severity"`
	Affected  []struct {
		Package struct{ Ecosystem, Name string } `json:"package"`
		Ranges  []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
	References []struct{ Type, URL string } `json:"references"`
	Specific   osvMore                      `json:"database_specific"`
}

type osvRate struct{ Type, Score string }

// osvMore is what one database says in its own way. Others put something else
// under the same names, which mustn't spoil the rest.
type osvMore struct {
	Severity string
	CWEs     []string
}

func (m *osvMore) UnmarshalJSON(b []byte) error {
	var l map[string]json.RawMessage
	if json.Unmarshal(b, &l) == nil {
		_ = json.Unmarshal(l["severity"], &m.Severity)
		_ = json.Unmarshal(l["cwe_ids"], &m.CWEs)
	}
	return nil
}

// clean makes a text fit to be stored, whatever was sent.
func clean(s string, most int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	if len(s) > most {
		s = strings.ToValidUTF8(s[:most], "") + "…"
	}
	return s
}

func (x *Supply) ask(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(x.S.Cfg.Dependencies.Database, "/")+path, body)
	if err != nil {
		return err
	}
	q.Header.Set("Content-Type", "application/json")
	r, err := x.client.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		return fmt.Errorf("the database of weaknesses answered %s: %s", r.Status, b)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(out)
}

// weak looks up a list of packages, and gives the weaknesses of each, and those
// that couldn't be read.
func (x *Supply) weak(ctx context.Context, deps []Dep) (found map[Dep][]*osvVuln, odd []*osvVuln, err error) {
	type query struct {
		Package struct {
			Name string `json:"name"`
			Eco  string `json:"ecosystem"`
		} `json:"package"`
		Version string `json:"version"`
		Page    string `json:"page_token,omitempty"`
	}
	var qs []query
	var of []Dep
	seen := map[Dep]bool{}
	for _, d := range deps {
		k := Dep{Eco: d.Eco, Name: d.Name, Version: d.Version}
		if d.Version == "" || seen[k] || d.Eco == "actions" && !strings.ContainsAny(d.Version, ".") {
			continue
		}
		seen[k] = true
		q := query{Version: d.Version}
		q.Package.Name, q.Package.Eco = d.Name, names[d.Eco].osv
		if d.Eco == "actions" {
			if p := strings.SplitN(d.Name, "/", 3); len(p) == 3 {
				q.Package.Name = p[0] + "/" + p[1]
			}
		}
		qs, of = append(qs, q), append(of, k)
	}
	ids := map[Dep][]string{}
	for len(qs) > 0 {
		n := min(len(qs), 500)
		var a struct {
			Results []struct {
				Vulns []struct{ ID string }
				Next  string `json:"next_page_token"`
			}
		}
		if err := x.ask(ctx, "POST", "/v1/querybatch", M{"queries": qs[:n]}, &a); err != nil {
			return nil, nil, err
		}
		var more []query
		var moreOf []Dep
		for i, r := range a.Results {
			if i >= n {
				break
			}
			for _, v := range r.Vulns {
				ids[of[i]] = append(ids[of[i]], v.ID)
			}
			if r.Next != "" {
				q := qs[i]
				q.Page = r.Next
				more, moreOf = append(more, q), append(moreOf, of[i])
			}
		}
		qs, of = append(qs[n:], more...), append(of[n:], moreOf...)
	}
	known := map[string]*osvVuln{}
	out := map[Dep][]*osvVuln{}
	for d, l := range ids {
		same := map[string]bool{}
		slices.SortFunc(l, func(a, b string) int { return rank(a) - rank(b) })
		for _, id := range l {
			v := known[id]
			if v == nil {
				v = &osvVuln{}
				known[id] = v
				if err := x.ask(ctx, "GET", "/v1/vulns/"+url.PathEscape(id), nil, v); err != nil {
					if ctx.Err() != nil {
						return nil, nil, err
					}
					// One that can't be read doesn't hide all the others.
					v.ID, v.err = id, err
				}
				if v.ID == "" {
					v.ID = id
				}
			}
			if v.err != nil {
				odd = append(odd, v)
				continue
			}
			// Several databases describe the same weakness.
			dup := v.Withdrawn != "" || same[v.ID]
			for _, a := range v.Aliases {
				dup = dup || same[a]
			}
			for _, a := range append(v.Aliases, v.ID) {
				same[a] = true
			}
			if !dup {
				out[d] = append(out[d], v)
			}
		}
	}
	return out, odd, nil
}

func rank(id string) int {
	if strings.HasPrefix(id, "GHSA-") {
		return 0
	}
	return 1
}

// rate gives the severity in words.
func (v *osvVuln) rate() string {
	switch s := strings.ToLower(v.Specific.Severity); s {
	case "critical", "high", "low":
		return s
	case "moderate", "medium":
		return "medium"
	}
	for _, s := range v.Severity {
		if f, ok := cvss(s.Score); ok {
			return words(f)
		}
	}
	return "medium"
}

func words(f float64) string {
	switch {
	case f >= 9:
		return "critical"
	case f >= 7:
		return "high"
	case f >= 4:
		return "medium"
	}
	return "low"
}

// span says which versions are affected and where it is fixed, as far as it
// concerns the one in use.
func (v *osvVuln) span(d Dep) (rang, fixed string) {
	for _, a := range v.Affected {
		if !strings.EqualFold(a.Package.Name, d.Name) && !strings.HasPrefix(strings.ToLower(d.Name), strings.ToLower(a.Package.Name)+"/") {
			continue
		}
		for _, r := range a.Ranges {
			if r.Type == "GIT" {
				continue
			}
			from := ""
			for _, e := range r.Events {
				switch {
				case e["introduced"] != "":
					from = e["introduced"]
				case e["fixed"] != "":
					if from != "" && older(from, d.Version, true) && older(d.Version, e["fixed"], false) {
						return strings.TrimPrefix(">= "+from+", < "+e["fixed"], ">= 0, "), e["fixed"]
					}
					from = ""
				case e["last_affected"] != "":
					if from != "" && older(from, d.Version, true) && older(d.Version, e["last_affected"], true) {
						return strings.TrimPrefix(">= "+from+", <= "+e["last_affected"], ">= 0, "), ""
					}
					from = ""
				}
			}
			if from != "" && older(from, d.Version, true) {
				rang = ">= " + from
			}
		}
	}
	return rang, ""
}

// older compares versions well enough to pick a range that the database already
// matched.
func older(a, b string, same bool) bool {
	x, y := parts(a), parts(b)
	for i := range max(len(x), len(y)) {
		m, n := 0, 0
		if i < len(x) {
			m = x[i]
		}
		if i < len(y) {
			n = y[i]
		}
		if m != n {
			return m < n
		}
	}
	return same || strings.Contains(a, "-") && !strings.Contains(b, "-")
}

func parts(s string) []int {
	s, _, _ = strings.Cut(strings.TrimPrefix(s, "v"), "-")
	var l []int
	n, on := 0, false
	for _, r := range s + "." {
		if r >= '0' && r <= '9' {
			n, on = n*10+int(r-'0'), true
		} else {
			if on {
				l = append(l, n)
			}
			n, on = 0, false
		}
	}
	return l
}

// check compares what a repository uses with the database. It reports whether
// there was anything to look up.
func (x *Supply) check(ctx context.Context, r *core.Repo) (bool, error) {
	if x.S.Cfg.Dependencies.Database == "" || !x.S.AlertsOn(r, "dependency") {
		return false, nil
	}
	ms, err := x.Manifests(ctx, r)
	if err != nil {
		return false, err
	}
	var all []Dep
	for _, m := range ms {
		all = append(all, m.Deps.V...)
	}
	if len(all) == 0 {
		return false, x.S.FixAlerts(ctx, r, "dependency", nil, func(*core.Alert) bool { return true })
	}
	bad, odd, err := x.weak(ctx, all)
	if err != nil {
		return false, err
	}
	var found []*core.Alert
	there := map[string]bool{}
	head, _ := x.S.Git(r).Branch(r.Branch)
	for _, m := range ms {
		for _, d := range m.Deps.V {
			l := bad[Dep{Eco: d.Eco, Name: d.Name, Version: d.Version}]
			sort.SliceStable(l, func(i, j int) bool { return l[i].ID < l[j].ID })
			for _, v := range l {
				a := &core.Alert{Kind: "dependency", Key: m.Path + "\x1f" + d.Name + "\x1f" + v.ID, Title: v.title(d), Severity: v.rate(), Path: m.Path, CommitID: head, Ref: "refs/heads/" + r.Branch}
				rang, fixed := v.span(d)
				ids := []any{v.ID}
				data := M{"ecosystem": d.Eco, "package": d.Name, "version": d.Version, "range": rang, "patched": fixed, "description": clean(v.Details, 64<<10), "scope": map[bool]string{false: "runtime", true: "development"}[d.Dev]}
				for _, id := range append([]string{v.ID}, v.Aliases...) {
					if strings.HasPrefix(id, "GHSA-") && data["ghsa"] == nil {
						data["ghsa"] = id
					}
					if strings.HasPrefix(id, "CVE-") && data["cve"] == nil {
						data["cve"] = id
					}
					if id != v.ID {
						ids = append(ids, id)
					}
				}
				refs := []any{}
				for _, f := range v.References {
					refs = append(refs, f.URL)
				}
				data["ids"], data["references"] = ids, refs
				if len(v.Severity) > 0 {
					data["cvss"] = v.Severity[0].Score
				}
				a.Data.V = data
				if there[a.Key] {
					continue
				}
				there[a.Key] = true
				found = append(found, a)
			}
		}
	}
	if err := x.S.FoundAlerts(ctx, r, found); err != nil {
		return true, err
	}
	// Those that couldn't be read stay as they were, and are asked for again.
	err = x.S.FixAlerts(ctx, r, "dependency", there, func(a *core.Alert) bool {
		return !slices.ContainsFunc(odd, func(v *osvVuln) bool { return strings.HasSuffix(a.Key, "\x1f"+v.ID) })
	})
	if err == nil && len(odd) > 0 {
		err = fmt.Errorf("%d of the known weaknesses couldn't be read, such as %s: %w", len(odd), odd[0].ID, odd[0].err)
	}
	return true, err
}

func (v *osvVuln) title(d Dep) string {
	if s := clean(strings.TrimSpace(v.Summary), 500); s != "" {
		return s
	}
	s, _, _ := strings.Cut(strings.TrimSpace(v.Details), "\n")
	s = clean(s, 160)
	if s == "" {
		s = "A known vulnerability in " + d.Name
	}
	return s
}
