package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// AlertsOn reports whether a repository gathers a kind of alert.
func (a *Service) AlertsOn(r *Repo, kind string) bool {
	switch kind {
	case "secret":
		return a.ScanningOn(r)
	case "code":
		return a.Cfg.Components.CodeScanning
	case "dependency":
		// To look for them, the names of packages go to a public database. So
		// for what isn't public, somebody has to turn it on.
		s := r.Settings.V.DepAlerts
		if s == nil {
			return a.Cfg.Components.Dependencies && r.Visibility == "public"
		}
		return a.Cfg.Components.Dependencies && *s
	}
	return false
}

// Alerts lists findings of one kind. Only people who can write see them.
func (a *Service) Alerts(ctx context.Context, r *Repo, kind, state string) ([]*Alert, error) {
	if err := a.Need(ctx, r, Write, alertPerm[kind]); err != nil {
		return nil, err
	}
	if !a.AlertsOn(r, kind) {
		return nil, Bad(404, "This is turned off for this repository.")
	}
	q, args := "WHERE t.kind=? AND t.repo_id=?", []any{kind, r.ID}
	if state != "" {
		q += " AND t.state IN (?)"
		args = append(args, strings.Split(state, ","))
	}
	return db.Many[Alert](ctx, a.DB, q+" ORDER BY t.id DESC", args...)
}

var alertPerm = map[string]string{"secret": "secret_scanning_alerts", "code": "security_events", "dependency": "vulnerability_alerts"}

// Alert finds one finding.
func (a *Service) Alert(ctx context.Context, r *Repo, kind string, number int64) (*Alert, error) {
	if err := a.Need(ctx, r, Write, alertPerm[kind]); err != nil {
		return nil, err
	}
	x, err := db.One[Alert](ctx, a.DB, "WHERE t.kind=? AND t.repo_id=? AND t.number=?", kind, r.ID, number)
	return x, notFound(err)
}

// AlertParts are the last parts of the addresses that lists of findings have.
var AlertParts = map[string]string{"dependency": "dependencies", "code": "code-scanning", "secret": "secret-scanning"}

// addAlert records a finding, or opens it again when it came back. It tells
// programs about new ones, and leaves telling people to the caller.
func (a *Service) addAlert(ctx context.Context, r *Repo, x *Alert) (got *Alert, fresh bool, err error) {
	old, err := db.One[Alert](ctx, a.DB, "WHERE t.kind=? AND t.repo_id=? AND t.key=?", x.Kind, r.ID, x.Key)
	if err == nil {
		old.Path, old.Line, old.CommitID, old.UpdatedAt, old.Data = x.Path, x.Line, x.CommitID, db.Now(), x.Data
		if old.State == "fixed" {
			old.State, old.FixedAt = "open", 0
		}
		return old, false, db.Save(ctx, a.DB, old)
	}
	return x, true, a.DB.Tx(ctx, func(ctx context.Context) error {
		n, err := a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM alerts WHERE kind=? AND repo_id=?", x.Kind, r.ID)
		if err != nil {
			return err
		}
		x.RepoID, x.Number, x.CreatedAt, x.UpdatedAt = r.ID, n, db.Now(), db.Now()
		if x.State == "" {
			x.State = "open"
		}
		if err := db.Insert(ctx, a.DB, x); err != nil {
			return err
		}
		name := map[string]string{"secret": "secret_scanning_alert", "code": "code_scanning_alert", "dependency": "dependabot_alert"}[x.Kind]
		a.Emit(ctx, &Event{Name: name, Action: "created", Repo: r, Alert: x, Sender: a.actor(ctx), Quiet: true})
		return nil
	})
}

// FoundAlert records what a component found.
func (a *Service) FoundAlert(ctx context.Context, r *Repo, x *Alert) (*Alert, error) {
	y, _, err := a.addAlert(ctx, r, x)
	if err == nil && y == x {
		a.tellAlerts(ctx, r, []*Alert{x})
	}
	return y, err
}

// FoundAlerts records what was found at one time, and tells of it in one
// message.
func (a *Service) FoundAlerts(ctx context.Context, r *Repo, l []*Alert) error {
	var fresh []*Alert
	var err error
	for _, x := range l {
		_, is, e := a.addAlert(ctx, r, x)
		if e != nil {
			err = errors.Join(err, e) // the others count all the same
		} else if is {
			fresh = append(fresh, x)
		}
	}
	a.tellAlerts(ctx, r, fresh)
	return err
}

// reMark is what means something in Markdown.
var reMark = regexp.MustCompile("[\\\\`*_\\[\\]<>#&|~]")

// unMark finds what sumAlerts adds, to take it out again.
var unMark = regexp.MustCompile("\\*\\*|\\\\([\\\\`*_\\[\\]<>#&|~])")

// tellAlerts tells people of what one check found: always one message, however
// much it is.
func (a *Service) tellAlerts(ctx context.Context, r *Repo, l []*Alert) {
	if len(l) == 0 {
		return
	}
	rank := map[string]int{"critical": 0, "high": 1, "medium": 2}
	at := func(x *Alert) int {
		if n, ok := rank[x.Severity]; ok {
			return n
		}
		return 3
	}
	l = slices.Clone(l)
	slices.SortStableFunc(l, func(x, y *Alert) int { return at(x) - at(y) })
	e := &Event{Name: "alerts", Action: "created", Repo: r, Alert: l[0], Alerts: len(l), Sender: a.actor(ctx)}
	if len(l) > 1 {
		title, text := sumAlerts(l)
		e.Extra = map[string]any{"title": title, "text": text}
	}
	db.After(ctx, func() { a.notify(db.Detach(ctx), e) })
}

// sumAlerts puts several findings of one kind into a heading and a list.
func sumAlerts(l []*Alert) (title, text string) {
	str := func(x *Alert, k string) string { s, _ := x.Data.V[k].(string); return s }
	plain := func(s string) string { return reMark.ReplaceAllString(s, `\$0`) }
	var lines []string
	files, packages := map[string]int{}, map[string]string{}
	for _, x := range l {
		s := plain(x.Title)
		if name := str(x, "package"); x.Kind == "dependency" && name != "" {
			packages[str(x, "ecosystem")+"/"+name] = name
			s = "**" + plain(strings.TrimSpace(name+" "+str(x, "version"))) + "**: " + s
		} else if x.Path != "" {
			s += " in " + plain(x.Path)
		}
		if x.Severity != "" {
			s += " (" + x.Severity + ")"
		}
		if files[s]++; files[s] == 1 {
			lines = append(lines, s)
		}
	}
	var b strings.Builder
	left := len(l)
	for i, s := range lines {
		if i == 10 {
			fmt.Fprintf(&b, "- and %d more\n", left)
			break
		}
		left -= files[s]
		if n := files[s]; n > 1 {
			s += fmt.Sprintf(map[bool]string{true: ", in %d files", false: ", %d times"}[l[0].Kind == "dependency"], n)
		}
		b.WriteString("- " + s + "\n")
	}
	switch l[0].Kind {
	case "dependency":
		title = fmt.Sprintf("%d new vulnerabilities in %d dependencies", len(l), len(packages))
		if len(packages) == 1 {
			for _, name := range packages {
				title = fmt.Sprintf("%d new vulnerabilities in %s", len(l), name)
			}
		}
	case "code":
		title = fmt.Sprintf("%d new code scanning alerts", len(l))
	default:
		title = fmt.Sprintf("%d new leaked secrets", len(l))
	}
	return title, b.String()
}

// FixAlerts closes the findings of a kind that aren't there any more. mine
// says which of them the caller looked for.
func (a *Service) FixAlerts(ctx context.Context, r *Repo, kind string, there map[string]bool, mine func(*Alert) bool) error {
	l, err := db.Many[Alert](ctx, a.DB, "WHERE t.kind=? AND t.repo_id=? AND t.state IN ('open','dismissed')", kind, r.ID)
	if err != nil {
		return err
	}
	for _, x := range l {
		if there[x.Key] || !mine(x) {
			continue
		}
		x.State, x.FixedAt, x.UpdatedAt = "fixed", db.Now(), db.Now()
		if err := db.Save(ctx, a.DB, x); err != nil {
			return err
		}
		name := map[string]string{"code": "code_scanning_alert", "dependency": "dependabot_alert"}[kind]
		a.Emit(ctx, &Event{Name: name, Action: "fixed", Repo: r, Alert: x, Sender: a.actor(ctx)})
	}
	return nil
}

func (a *Service) secretAlerts(ctx context.Context, t *Task) error {
	var p struct {
		Repo  int64
		Found []foundSecret
		User  int64
	}
	if err := json.Unmarshal([]byte(t.Payload), &p); err != nil {
		return nil
	}
	r, err := a.RepoByID(ctx, p.Repo)
	if err != nil {
		return nil
	}
	ctx = As(ctx, a.UserByID(ctx, p.User))
	g := a.Git(r)
	var l, settled []*Alert
	for _, f := range p.Found {
		if _, err := g.Commit(f.Commit); err != nil {
			continue // the push was refused after all
		}
		i := slices.IndexFunc(SecretTypes, func(s SecretType) bool { return s.ID == f.Type })
		x := &Alert{Kind: "secret", Key: f.Key, Title: SecretTypes[i].Name, Severity: "critical", Path: f.Path, Line: f.Line, CommitID: f.Commit, Data: Data{V: map[string]any{"type": f.Type, "secret": f.Value, "bypassed": f.Bypass, "bypassed_by": p.User, "bypassed_for": f.Reason}}}
		if f.Reason == "used_in_tests" || f.Reason == "false_positive" {
			x.State, x.Resolution, x.ResolvedBy, x.ResolvedAt = "resolved", f.Reason, p.User, db.Now()
			settled = append(settled, x)
			continue
		}
		l = append(l, x)
	}
	for _, x := range settled { // on record, and nothing to do about it
		if _, _, err := a.addAlert(ctx, r, x); err != nil {
			return err
		}
	}
	return a.FoundAlerts(ctx, r, l)
}

// ResolveAlert closes or opens a finding.
func (a *Service) ResolveAlert(ctx context.Context, r *Repo, x *Alert, state, resolution, comment string) error {
	if err := a.Need(ctx, r, Write, alertPerm[x.Kind]); err != nil {
		return err
	}
	closed := map[string]string{"secret": "resolved", "code": "dismissed", "dependency": "dismissed"}[x.Kind]
	switch state {
	case "open":
		x.State, x.Resolution, x.ResolvedBy, x.ResolvedAt, x.Comment = "open", "", 0, 0, ""
	case closed:
		if resolution == "" {
			return Bad(422, "Say why, as the resolution.")
		}
		x.State, x.Resolution, x.ResolvedBy, x.ResolvedAt, x.Comment = closed, resolution, a.actor(ctx).ID, db.Now(), comment
	default:
		return Bad(422, "state must be open or %s", closed)
	}
	x.UpdatedAt = db.Now()
	a.Audit(ctx, 0, r.ID, x.Kind+"_alert."+x.State, map[string]any{"number": x.Number, "reason": resolution})
	return db.Save(ctx, a.DB, x)
}

// Advisories.

// Advisories lists the advisories of a repository that the viewer may see.
func (a *Service) Advisories(ctx context.Context, r *Repo, state string) ([]*Advisory, error) {
	q, args := "WHERE t.repo_id=?", []any{r.ID}
	if a.Role(ctx, From(ctx), r) < Admin {
		q += " AND (t.state='published' OR t.author_id=?)"
		args = append(args, From(ctx).ID())
	}
	if state != "" {
		q += " AND t.state=?"
		args = append(args, state)
	}
	return db.Many[Advisory](ctx, a.DB, q+" ORDER BY t.id DESC", args...)
}

// Advisory finds an advisory by its ID.
func (a *Service) Advisory(ctx context.Context, r *Repo, uid string) (*Advisory, error) {
	x, err := db.One[Advisory](ctx, a.DB, "WHERE t.repo_id=? AND t.uid=?", r.ID, uid)
	if err != nil {
		return nil, notFound(err)
	}
	if x.State != "published" && a.Role(ctx, From(ctx), r) < Admin && !From(ctx).Is(x.AuthorID) {
		return nil, ErrNotFound
	}
	return x, nil
}

var severities = []string{"low", "medium", "high", "critical"}

var (
	reCVSS = regexp.MustCompile(`^CVSS:[34]\.\d(/[A-Z]{1,3}:[A-Za-z]+)+$`)
	reCVE  = regexp.MustCompile(`^CVE-\d{4}-\d{4,}$`)
	reCWE  = regexp.MustCompile(`^CWE-\d+$`)
)

// SaveAdvisory makes or changes an advisory. Outsiders can only report.
func (a *Service) SaveAdvisory(ctx context.Context, r *Repo, x *Advisory) error {
	if !a.Cfg.Components.Advisories {
		return ErrNotFound
	}
	if x.Summary = strings.TrimSpace(x.Summary); x.Summary == "" {
		return Invalid("RepositoryAdvisory", "summary", "missing_field", "An advisory needs a summary.")
	}
	if x.Severity != "" && !slices.Contains(severities, x.Severity) {
		return Invalid("RepositoryAdvisory", "severity", "invalid", "severity must be low, medium, high or critical")
	}
	if x.CVSS != "" && !reCVSS.MatchString(x.CVSS) {
		return Invalid("RepositoryAdvisory", "cvss_vector_string", "invalid", "%q isn't a CVSS vector. One looks like CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H.", x.CVSS)
	}
	if x.CVE = strings.ToUpper(x.CVE); x.CVE != "" && !reCVE.MatchString(x.CVE) {
		return Invalid("RepositoryAdvisory", "cve_id", "invalid", "%q isn't the ID of a CVE. One looks like CVE-2026-12345.", x.CVE)
	}
	for i, s := range x.CWEs.V {
		if x.CWEs.V[i] = strings.ToUpper(s); !reCWE.MatchString(x.CWEs.V[i]) {
			return Invalid("RepositoryAdvisory", "cwe_ids", "invalid", "%q isn't the ID of a weakness. One looks like CWE-79.", s)
		}
	}
	if err := fits("RepositoryAdvisory", fit{"summary", x.Summary, 1024}, fit{"description", x.Desc, 65535}); err != nil {
		return err
	}
	admin := a.Need(ctx, r, Admin, "repository_advisories") == nil
	who := a.actor(ctx)
	x.UpdatedAt = db.Now()
	if x.ID == 0 {
		if !admin {
			if !r.Settings.V.PrivateReports {
				return Forbid("This repository doesn't take private vulnerability reports.")
			}
			if _, err := NeedUser(ctx); err != nil {
				return err
			}
			x.Reported, x.State = true, "triage"
		}
		if x.State == "" {
			x.State = "draft"
		}
		s := strings.ToLower(strings.NewReplacer("0", "c", "1", "f", "l", "g", "o", "h", "i", "j").Replace(lower(RandToken(12))))
		x.UID = "FSA-" + s[:4] + "-" + s[4:8] + "-" + s[8:12]
		x.RepoID, x.AuthorID, x.CreatedAt = r.ID, who.ID, db.Now()
		return db.Insert(ctx, a.DB, x)
	}
	if !admin {
		return ErrForbidden
	}
	if x.State == "published" && x.PublishedAt == 0 {
		x.PublishedAt = db.Now()
		a.Emit(ctx, &Event{Name: "repository_advisory", Action: "published", Repo: r, Sender: who, Extra: map[string]any{"repository_advisory": map[string]any{"ghsa_id": x.UID, "summary": x.Summary, "severity": x.Severity}}})
	}
	if x.State == "closed" && x.ClosedAt == 0 {
		x.ClosedAt = db.Now()
	}
	return db.Save(ctx, a.DB, x)
}
