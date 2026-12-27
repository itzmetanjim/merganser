package web

import (
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
)

var alertKinds = map[string]string{"dependencies": "dependency", "dependabot": "dependency", "code-scanning": "code", "secret-scanning": "secret"}

func (w *Web) securityData(p *Page, part, title string) M {
	r := p.Repo
	d := M{"Tab": "security", "Part": part, "Title": title}
	n, _ := w.S.Config(r, r.Branch, "SECURITY.md")
	d["Policy"] = n
	if w.S.Cfg.Components.Advisories {
		l, _ := w.S.Advisories(p.Ctx, r, "")
		d["AdvisoryN"] = len(l)
	}
	if p.Can("write") {
		c := M{}
		for k, name := range map[string]string{"dependencies": "dependency", "code-scanning": "code", "secret-scanning": "secret"} {
			if w.S.AlertsOn(r, name) {
				c[k], _ = w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM alerts WHERE repo_id=? AND kind=? AND state='open'", r.ID, name)
			}
		}
		d["Counts"] = c
	}
	return d
}

func (w *Web) security(p *Page) error {
	d := w.securityData(p, "", "Security")
	d["Reports"] = p.Repo.Settings.V.PrivateReports
	if p.Can("write") {
		d["Features"] = p.guards()
	}
	return p.Render("security/overview", d)
}

// guard is one of the things that keep a repository safe.
type guard struct {
	Key, Name, Text string // of the setting; what it does
	Part, Icon      string // where the findings are
	On, Off         bool   // Off: the server doesn't have it
	Help, Ask       string // said beside the setting; asked before turning it on
}

// guards lists them, for the overview and for the settings.
func (p *Page) guards() []guard {
	s, r, c := p.S, p.Repo, p.S.Cfg.Components
	l := []guard{
		{Key: "dependency_alerts", Name: "Vulnerable dependencies", Text: "Alerts for packages with known vulnerabilities.", Part: "dependencies", Icon: "package", On: s.AlertsOn(r, "dependency"), Off: !c.Dependencies, Help: p.lookupHelp(), Ask: p.lookupHelp() + " Turn it on?"},
		{Name: "Code scanning", Text: "Results that analysis tools send in.", Part: "code-scanning", Icon: "code", On: s.AlertsOn(r, "code"), Off: !c.CodeScanning},
		{Key: "secret_scanning", Name: "Secret scanning", Text: "Alerts for passwords, tokens and keys that got into commits.", Part: "secret-scanning", Icon: "key", On: s.ScanningOn(r), Off: !c.SecretScanning, Help: "Every push is searched for passwords, tokens and keys."},
		{Key: "push_protection", Name: "Push protection", Text: "Refuses pushes with passwords, tokens or keys in them.", Icon: "shield-check", On: s.ProtectionOn(r), Off: !c.SecretScanning, Help: "The push is refused, with the line that has the secret. Whoever pushes can say that it is fine. Needs secret scanning."},
		{Key: "private_reports", Name: "Private vulnerability reporting", Text: "Lets anybody report a vulnerability without everybody reading it.", Icon: "megaphone", On: c.Advisories && r.Settings.V.PrivateReports, Off: !c.Advisories, Help: "Anybody can report a vulnerability to you without everybody reading it."},
	}
	return l
}

func (w *Web) securityPolicy(p *Page) error {
	n, b := w.S.Config(p.Repo, p.Repo.Branch, "SECURITY.md")
	d := w.securityData(p, "policy", "Security policy")
	if n != "" {
		d["HTML"], d["File"] = p.MDDoc(string(b)), n
	}
	return p.Render("security/policy", d)
}

func (w *Web) alerts(p *Page) error {
	part := p.V("part")
	kind := alertKinds[part]
	if kind == "" {
		return core.ErrNotFound
	}
	if part == "dependabot" {
		return p.Go(p.Path("/security/dependencies"))
	}
	if !w.S.AlertsOn(p.Repo, kind) && p.Can("write") {
		return p.Go(p.Path("/security")) // which says how to turn it on
	}
	state := p.Q("state")
	if state == "" {
		state = "open"
	}
	q := state
	if state == "closed" {
		q = "resolved,dismissed,fixed"
	}
	l, err := w.S.Alerts(p.Ctx, p.Repo, kind, q)
	if err != nil {
		return err
	}
	if s := strings.ToLower(p.Q("q")); s != "" {
		l = slices.DeleteFunc(l, func(x *core.Alert) bool {
			return !strings.Contains(strings.ToLower(x.Title+" "+x.Path+" "+x.Severity), s)
		})
	}
	name := map[string]string{"dependency": "Vulnerable dependencies", "code": "Code scanning", "secret": "Secret scanning"}[kind]
	d := w.securityData(p, part, name)
	d["Kind"], d["State"] = kind, state
	per := 25
	from := min((p.Num()-1)*per, len(l))
	d["Pager"], d["L"] = p.pager(per, len(l)), l[from:min(from+per, len(l))]
	return p.Render("security/alerts", d)
}

func (w *Web) alert(p *Page) error {
	part := p.V("part")
	kind := alertKinds[part]
	if kind == "" {
		return core.ErrNotFound
	}
	x, err := w.S.Alert(p.Ctx, p.Repo, kind, p.N("n"))
	if err != nil {
		return err
	}
	d := w.securityData(p, map[string]string{"dependabot": "dependencies"}[part], x.Title)
	if part != "dependabot" {
		d["Part"] = part
	}
	d["X"], d["Kind"], d["By"] = x, kind, p.U(x.ResolvedBy)
	if kind == "secret" && p.Q("show") != "" && p.Can("admin") {
		s, _ := x.Data.V["secret"].(string)
		d["Secret"], _ = w.S.Unseal(s)
		w.S.Audit(p.Ctx, 0, p.Repo.ID, "secret_alert.reveal", map[string]any{"number": x.Number})
	}
	if u := whole(x.Data.V["bypassed_by"]); u != 0 && x.Data.V["bypassed"] == true {
		d["Bypassed"] = p.U(u)
	}
	if s, ok := x.Data.V["description"].(string); ok {
		d["Desc"] = p.MD(s)
	}
	if x.Path != "" && x.Line > 0 {
		rev := x.CommitID
		if rev == "" {
			rev = p.Repo.Branch
		}
		if o, err := w.S.Git(p.Repo).Blob(rev, x.Path); err == nil && isText(o.Data) {
			lines := strings.Split(string(o.Data), "\n")
			a, b := max(0, int(x.Line)-4), min(len(lines), int(x.Line)+3)
			var out []M
			for i, h := range markup.Highlight(x.Path, "", strings.Join(lines[a:b], "\n")) {
				out = append(out, M{"N": a + i + 1, "HTML": h, "On": a+i+1 == int(x.Line)})
			}
			d["Lines"], d["Rev"] = out, rev
		}
	}
	return p.Render("security/alert", d)
}

func (w *Web) alertAct(p *Page) error {
	x, err := w.S.Alert(p.Ctx, p.Repo, alertKinds[p.V("part")], p.N("n"))
	if err != nil {
		return err
	}
	if err := w.S.ResolveAlert(p.Ctx, p.Repo, x, p.F("state"), p.F("reason"), p.F("comment")); err != nil {
		return err
	}
	return p.Back()
}

func (w *Web) advisories(p *Page) error {
	if !w.S.Cfg.Components.Advisories {
		return core.ErrNotFound
	}
	l, err := w.S.Advisories(p.Ctx, p.Repo, p.Q("state"))
	if err != nil {
		return err
	}
	d := w.securityData(p, "advisories", "Advisories")
	d["L"], d["State"] = l, p.Q("state")
	d["MayReport"] = p.User != nil && (p.Can("admin") || p.Repo.Settings.V.PrivateReports)
	return p.Render("security/advisories", d)
}

func (w *Web) advisory(p *Page) error {
	x, err := w.S.Advisory(p.Ctx, p.Repo, p.V("uid"))
	if err != nil {
		return err
	}
	d := w.securityData(p, "advisories", x.Summary)
	d["X"], d["By"], d["HTML"] = x, p.U(x.AuthorID), p.MD(x.Desc)
	d["Said"], err = w.advisoryTalk(p, x)
	if err != nil {
		return err
	}
	return p.Render("security/advisory", d)
}

func (w *Web) advisoryTalk(p *Page, x *core.Advisory) ([]*Said, error) {
	if x.State == "published" && !p.Can("admin") {
		return nil, nil
	}
	l, err := db.Many[core.Comment](p.Ctx, w.S.DB, "WHERE t.kind='advisory' AND t.subject_id=? ORDER BY t.id", x.ID)
	if err != nil {
		return nil, err
	}
	return p.comments("comment", l)
}

func (w *Web) advisoryForm(p *Page) error {
	d := w.securityData(p, "advisories", "New advisory")
	x := &core.Advisory{}
	if id := p.V("uid"); id != "" {
		y, err := w.S.Advisory(p.Ctx, p.Repo, id)
		if err != nil {
			return err
		}
		x = y
		d["Title"] = "Edit " + x.UID
	} else if !p.Can("admin") {
		if !p.Repo.Settings.V.PrivateReports {
			return core.ErrNotFound
		}
		d["Title"], d["Report"] = "Report a vulnerability", true
	}
	if len(x.Packages.V) == 0 {
		x.Packages.V = []core.AdvPkg{{}}
	}
	d["X"] = x
	return p.Render("security/advisory-form", d)
}

func (w *Web) advisorySave(p *Page) error {
	x := &core.Advisory{}
	if id := p.V("uid"); id != "" {
		y, err := w.S.Advisory(p.Ctx, p.Repo, id)
		if err != nil {
			return err
		}
		x = y
	}
	switch do := p.F("do"); do {
	case "publish", "close", "accept":
		x.State = map[string]string{"publish": "published", "close": "closed", "accept": "draft"}[do]
	case "comment":
		if strings.TrimSpace(p.Text("body")) == "" {
			return core.Invalid("Comment", "body", "missing_field", "Write something first.")
		}
		c := &core.Comment{Kind: core.OnAdvisory, RepoID: p.Repo.ID, SubjectID: x.ID, AuthorID: p.User.ID, Body: p.Text("body"), CreatedAt: db.Now(), UpdatedAt: db.Now()}
		if err := db.Insert(p.Ctx, w.S.DB, c); err != nil {
			return err
		}
		return p.Back()
	default:
		x.Summary, x.Desc, x.Severity, x.CVSS, x.CVE = p.F("summary"), p.Text("body"), p.F("severity"), p.F("cvss"), p.F("cve")
		x.CWEs.V = strings.FieldsFunc(p.F("cwes"), func(r rune) bool { return r == ',' || r == ' ' })
		x.Packages.V = nil
		f := p.R.Form
		for i, n := range f["pname"] {
			if n = strings.TrimSpace(n); n != "" && i < len(f["psystem"]) && i < len(f["pbad"]) && i < len(f["pgood"]) {
				x.Packages.V = append(x.Packages.V, core.AdvPkg{Ecosystem: f["psystem"][i], Name: n, Vulnerable: f["pbad"][i], Patched: f["pgood"][i]})
			}
		}
	}
	if err := w.S.SaveAdvisory(p.Ctx, p.Repo, x); err != nil {
		return err
	}
	return p.Go(p.Path("/security/advisories/%s", x.UID))
}
