package supply

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Analysis is one set of results that a tool sent.
type Analysis struct {
	ID          int64  `db:"id"`
	RepoID      int64  `db:"repo_id"`
	Tool        string `db:"tool"`
	ToolVersion string `db:"tool_version"`
	Ref         string `db:"ref"`
	CommitID    string `db:"commit_id"`
	Category    string `db:"category"`
	Results     int64  `db:"results"`
	Rules       int64  `db:"rules"`
	SarifID     string `db:"sarif_id"`
	Blob        string `db:"blob"`
	Error       string `db:"error"`
	CreatedAt   int64  `db:"created_at"`
}

// Table names the table.
func (Analysis) Table() string { return "analyses" }

type sarifText struct{ Text, Markdown string }

type sarifRule struct {
	ID    string
	Name  string
	Short sarifText `json:"shortDescription"`
	Full  sarifText `json:"fullDescription"`
	Help  sarifText
	Conf  struct{ Level string } `json:"defaultConfiguration"`
	Props struct {
		Severity any `json:"security-severity"`
		Tags     []string
	} `json:"properties"`
}

type sarifRun struct {
	Tool struct {
		Driver struct {
			Name     string
			Version  string
			Semantic string `json:"semanticVersion"`
			Rules    []sarifRule
		}
		Extensions []struct{ Rules []sarifRule }
	}
	Automation struct{ ID string } `json:"automationDetails"`
	Results    []struct {
		RuleID    string
		RuleIndex *int
		Rule      struct {
			ID    string
			Index *int
			Comp  struct{ Index *int } `json:"toolComponent"`
		}
		Level     string
		Kind      string
		Message   sarifText
		Locations []struct {
			Physical struct {
				Artifact struct{ URI string } `json:"artifactLocation"`
				Region   struct{ StartLine, EndLine, StartColumn, EndColumn int64 }
			} `json:"physicalLocation"`
		}
		Prints       map[string]string `json:"partialFingerprints"`
		Suppressions []any
	}
}

const sarifMost = 64 << 20

// unpackSarif takes the packing off that clients put around a report.
func unpackSarif(s string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, core.Bad(400, "sarif has to be compressed with gzip and written in base64.")
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, core.Bad(400, "sarif has to be compressed with gzip and written in base64.")
	}
	if b, err = io.ReadAll(io.LimitReader(z, sarifMost+1)); err != nil {
		return nil, core.Bad(400, "The report broke off.")
	}
	if len(b) > sarifMost {
		return nil, core.Bad(413, "The report is bigger than %d MB.", sarifMost>>20)
	}
	return b, nil
}

// Upload takes in a report about a commit.
func (x *Supply) Upload(ctx context.Context, r *core.Repo, commit, ref, category, tool string, b []byte) (string, error) {
	var f struct {
		Version string
		Runs    []sarifRun
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Runs == nil {
		return "", core.Bad(400, "This isn't a report in the SARIF format.")
	}
	g := x.S.Git(r)
	c, err := g.Commit(commit)
	if err != nil {
		return "", core.Bad(422, "There is no commit %s here.", commit)
	}
	if !strings.HasPrefix(ref, "refs/") {
		return "", core.Bad(422, "ref has to be a full name, such as refs/heads/%s.", r.Branch)
	}
	id := make([]byte, 16)
	rand.Read(id)
	uid := hex.EncodeToString(id)
	uid = uid[:8] + "-" + uid[8:12] + "-" + uid[12:16] + "-" + uid[16:20] + "-" + uid[20:]
	key, _, _, err := x.S.PutBlob(ctx, "sarif", bytes.NewReader(b), 0)
	if err != nil {
		return "", err
	}
	if len(f.Runs) == 0 {
		return uid, db.Insert(ctx, x.S.DB, &Analysis{RepoID: r.ID, Tool: tool, Ref: ref, CommitID: c.ID, Category: category, SarifID: uid, Blob: key, CreatedAt: db.Now()})
	}
	// A report can hold the runs of several tools. What they found on the main
	// branch is told once, when all of them are read.
	all := &sarifFound{there: map[string]map[string]bool{}}
	for i := range f.Runs {
		if err = x.run(ctx, r, &f.Runs[i], c.ID, ref, category, uid, key, all); err != nil {
			break
		}
	}
	if err := errors.Join(err, x.S.FoundAlerts(ctx, r, all.alerts)); err != nil {
		return "", err
	}
	for from, there := range all.there {
		if err := x.S.FixAlerts(ctx, r, "code", there, func(a *core.Alert) bool { return strings.HasPrefix(a.Key, from) }); err != nil {
			return "", err
		}
	}
	return uid, nil
}

// sarifFound is what the runs of a report found on the main branch, with the
// keys that are there by the tool and category that they start with.
type sarifFound struct {
	alerts []*core.Alert
	there  map[string]map[string]bool
}

func (x *Supply) run(ctx context.Context, r *core.Repo, n *sarifRun, commit, ref, category, uid, key string, all *sarifFound) error {
	d := n.Tool.Driver
	if s := strings.TrimSuffix(n.Automation.ID, "/"); s != "" {
		category = s
	}
	rules := map[string]*sarifRule{}
	count := len(d.Rules)
	for i := range d.Rules {
		rules[d.Rules[i].ID] = &d.Rules[i]
	}
	for _, e := range n.Tool.Extensions {
		count += len(e.Rules)
		for i := range e.Rules {
			rules[e.Rules[i].ID] = &e.Rules[i]
		}
	}
	g := x.S.Git(r)
	lines := map[string][]string{}
	var found []*core.Alert
	there := map[string]bool{}
	for _, f := range n.Results {
		if len(f.Suppressions) > 0 || f.Kind != "" && f.Kind != "fail" {
			continue
		}
		id := f.RuleID
		if id == "" {
			id = f.Rule.ID
		}
		at := f.RuleIndex
		if at == nil {
			at = f.Rule.Index
		}
		if id == "" && at != nil && *at >= 0 && *at < len(d.Rules) {
			id = d.Rules[*at].ID
		}
		rule := rules[id]
		if rule == nil {
			rule = &sarifRule{ID: id}
		}
		a := &core.Alert{Kind: "code", CommitID: commit, Ref: ref}
		end := int64(0)
		if len(f.Locations) > 0 {
			l := f.Locations[0].Physical
			a.Path = strings.TrimPrefix(strings.TrimPrefix(l.Artifact.URI, "file://"), "./")
			a.Path = strings.TrimPrefix(path.Clean("/"+a.Path), "/")
			a.Line, end = max(l.Region.StartLine, 1), max(l.Region.EndLine, l.Region.StartLine, 1)
		}
		level := f.Level
		if level == "" {
			level = rule.Conf.Level
		}
		if level == "" {
			level = "warning"
		}
		sev := ""
		if s, err := strconv.ParseFloat(fmt.Sprint(rule.Props.Severity), 64); err == nil && s > 0 {
			sev = words(s)
		}
		print := f.Prints["primaryLocationLineHash"]
		if print == "" {
			// Without a mark of the tool's own, the text of the line keeps a
			// finding the same when lines above it move.
			l, ok := lines[a.Path]
			if !ok && a.Path != "" {
				if o, err := g.Blob(commit, a.Path); err == nil {
					l = strings.Split(string(o.Data), "\n")
				}
				lines[a.Path] = l
			}
			s := strconv.FormatInt(a.Line, 10)
			if int(a.Line) <= len(l) && a.Line > 0 {
				s = strings.Join(strings.Fields(l[a.Line-1]), " ")
			}
			h := sha256.Sum256([]byte(s))
			print = hex.EncodeToString(h[:8])
		}
		for i := 0; ; i++ {
			a.Key = strings.Join([]string{d.Name, category, id, a.Path, print, strconv.Itoa(i)}, "\x1f")
			if !there[a.Key] {
				break
			}
		}
		there[a.Key] = true
		msg := f.Message.Text
		a.Title, a.Severity = firstOf(rule.Short.Text, rule.Full.Text, rule.Name, msg, id), sev
		if a.Severity == "" {
			a.Severity = map[string]string{"error": "high", "warning": "medium"}[level]
		}
		if a.Severity == "" {
			a.Severity = "low"
		}
		tags := []any{}
		for _, t := range rule.Props.Tags {
			tags = append(tags, t)
		}
		a.Data.V = M{"rule": id, "level": level, "tool": d.Name, "tool_version": firstOf(d.Semantic, d.Version), "category": category, "message": msg, "help": firstOf(rule.Help.Markdown, rule.Help.Text, rule.Full.Text), "end": end, "tags": tags}
		found = append(found, a)
	}
	n2 := &Analysis{RepoID: r.ID, Tool: d.Name, ToolVersion: firstOf(d.Semantic, d.Version), Ref: ref, CommitID: commit, Category: category, Results: int64(len(found)), Rules: int64(count), SarifID: uid, Blob: key, CreatedAt: db.Now()}
	if err := db.Insert(ctx, x.S.DB, n2); err != nil {
		return err
	}
	if ref == "refs/heads/"+r.Branch {
		all.alerts = append(all.alerts, found...)
		from := d.Name + "\x1f" + category + "\x1f"
		if all.there[from] == nil {
			all.there[from] = map[string]bool{}
		}
		maps.Copy(all.there[from], there)
		return nil
	}
	if !strings.HasPrefix(ref, "refs/pull/") {
		return nil
	}
	// On a pull request, what is new shows beside the changes.
	c := &core.CheckRun{HeadID: commit, Name: d.Name, Status: "completed", Conclusion: "success", App: "code-scanning", StartedAt: db.Now(), CompletedAt: db.Now()}
	if num, err := strconv.ParseInt(strings.Split(ref, "/")[2], 10, 64); err == nil && strings.HasSuffix(ref, "/merge") {
		if p, err := x.S.Pull(ctx, r, num); err == nil {
			c.HeadID = p.HeadID // where people look, not the merge that was tried
		}
	}
	bad := 0
	for _, a := range found {
		if x.S.DB.Has(ctx, "SELECT 1 FROM alerts WHERE kind='code' AND repo_id=? AND key=? AND state<>'fixed'", r.ID, a.Key) {
			continue
		}
		o := core.Annotation{Path: a.Path, StartLine: a.Line, EndLine: a.Data.V["end"].(int64), Level: map[string]string{"error": "failure", "warning": "warning"}[a.Data.V["level"].(string)], Title: a.Title, Message: a.Data.V["message"].(string)}
		if o.Level == "" {
			o.Level = "notice"
		}
		if o.Level == "failure" || a.Severity == "critical" || a.Severity == "high" {
			bad++
		}
		if len(c.Annotations.V) < 500 {
			c.Annotations.V = append(c.Annotations.V, o)
		}
	}
	switch k := len(c.Annotations.V); {
	case k == 0:
		c.Title = "Nothing new found"
	case k == 1:
		c.Title = "1 new finding"
	default:
		c.Title = fmt.Sprintf("%d new findings", k)
	}
	if bad > 0 {
		c.Conclusion = "failure"
	}
	c.Summary = c.Title + " in code that this changes."
	return x.S.SaveCheckRun(ctx, r, c)
}

func firstOf(l ...string) string {
	for _, s := range l {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

func (x *Supply) analysisJSON(y api.Render, r *core.Repo, a *Analysis) M {
	return M{"id": a.ID, "ref": a.Ref, "commit_sha": a.CommitID, "analysis_key": a.Category, "environment": "{}", "category": a.Category, "error": a.Error, "warning": "", "created_at": core.ISO(a.CreatedAt), "results_count": a.Results, "rules_count": a.Rules, "url": y.API("/repos/%s/code-scanning/analyses/%d", r.Full(), a.ID), "sarif_id": a.SarifID, "tool": M{"name": a.Tool, "guid": nil, "version": a.ToolVersion}, "deletable": true}
}

func (x *Supply) scanREST() {
	on := func(method, path string, need core.Level, h func(c *api.Ctx, r *core.Repo) error) {
		x.A.OnRepo(method, "/code-scanning"+path, need, "security_events", h)
	}
	on("POST", "/sarifs", core.Write, func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			Commit string `json:"commit_sha"`
			Ref    string
			Sarif  string
			Tool   string `json:"tool_name"`
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		b, err := unpackSarif(in.Sarif)
		if err != nil {
			return err
		}
		id, err := x.Upload(c.Ctx, r, in.Commit, in.Ref, "", in.Tool, b)
		if err != nil {
			return err
		}
		return c.JSON(202, M{"id": id, "url": c.Render().API("/repos/%s/code-scanning/sarifs/%s", r.Full(), id)})
	})
	// The action that uploads reports has an operation of its own.
	on("PUT", "/analysis", core.Write, func(c *api.Ctx, r *core.Repo) error {
		var in struct {
			Commit string `json:"commit_oid"`
			Ref    string
			Key    string `json:"analysis_key"`
			Sarif  string
		}
		if err := c.Decode(&in); err != nil {
			return err
		}
		b, err := unpackSarif(in.Sarif)
		if err != nil {
			return err
		}
		id, err := x.Upload(c.Ctx, r, in.Commit, in.Ref, in.Key, "", b)
		if err != nil {
			return err
		}
		return c.JSON(202, M{"id": id})
	})
	on("PUT", "/analysis/status", core.Write, func(c *api.Ctx, _ *core.Repo) error { return c.OK(M{}) })
	on("GET", "/sarifs/{sarif_id}", core.Write, func(c *api.Ctx, r *core.Repo) error {
		id := c.P["sarif_id"]
		if !x.S.DB.Has(c.Ctx, "SELECT 1 FROM analyses WHERE repo_id=? AND sarif_id=?", r.ID, id) {
			return core.ErrNotFound
		}
		return c.OK(M{"processing_status": "complete", "analyses_url": c.Render().API("/repos/%s/code-scanning/analyses?sarif_id=%s", r.Full(), id), "errors": nil})
	})
	on("GET", "/analyses", core.Write, func(c *api.Ctx, r *core.Repo) error {
		q, args := "WHERE t.repo_id=?", []any{r.ID}
		for _, k := range []struct{ q, col string }{{"tool_name", "tool"}, {"ref", "ref"}, {"sarif_id", "sarif_id"}} {
			if s := c.Q(k.q); s != "" {
				if k.q == "ref" && !strings.HasPrefix(s, "refs/") {
					s = "refs/heads/" + s
				}
				q += " AND t." + k.col + "=?"
				args = append(args, s)
			}
		}
		dir := "DESC"
		if c.Q("direction") == "asc" {
			dir = "ASC"
		}
		l, err := db.Many[Analysis](c.Ctx, x.S.DB, q+" ORDER BY t.id "+dir+" LIMIT 5000", args...)
		if err != nil {
			return err
		}
		if len(l) == 0 {
			return core.Bad(404, "no analysis found")
		}
		return api.List(c, l, func(a *Analysis) any { return x.analysisJSON(c.Render(), r, a) })
	})
	one := func(c *api.Ctx, r *core.Repo) (*Analysis, error) {
		a, err := db.ByID[Analysis](c.Ctx, x.S.DB, c.Int("analysis_id"))
		if err != nil || a.RepoID != r.ID {
			return nil, core.ErrNotFound
		}
		return a, nil
	}
	on("GET", "/analyses/{analysis_id}", core.Write, func(c *api.Ctx, r *core.Repo) error {
		a, err := one(c, r)
		if err != nil {
			return err
		}
		if !strings.Contains(c.R.Header.Get("Accept"), "sarif") {
			return c.OK(x.analysisJSON(c.Render(), r, a))
		}
		f, _, err := x.S.Blobs.Get(c.Ctx, a.Blob)
		if err != nil {
			return err
		}
		defer f.Close()
		c.W.Header().Set("Content-Type", "application/sarif+json")
		_, err = io.Copy(c.W, f)
		return err
	})
	on("DELETE", "/analyses/{analysis_id}", core.Write, func(c *api.Ctx, r *core.Repo) error {
		a, err := one(c, r)
		if err != nil {
			return err
		}
		x.S.DB.Exec(c.Ctx, "DELETE FROM analyses WHERE id=?", a.ID)
		if !x.S.DB.Has(c.Ctx, "SELECT 1 FROM analyses WHERE blob=?", a.Blob) {
			x.S.Blobs.Delete(c.Ctx, a.Blob)
		}
		var next any
		if o, err := db.One[Analysis](c.Ctx, x.S.DB, "WHERE t.repo_id=? AND t.ref=? AND t.tool=? AND t.category=? AND t.id<? ORDER BY t.id DESC", r.ID, a.Ref, a.Tool, a.Category, a.ID); err == nil {
			next = c.Render().API("/repos/%s/code-scanning/analyses/%d", r.Full(), o.ID)
		}
		return c.OK(M{"next_analysis_url": next, "confirm_delete_url": next})
	})
	on("GET", "/default-setup", core.Write, func(c *api.Ctx, _ *core.Repo) error {
		return c.OK(M{"state": "not-configured", "languages": []any{}, "query_suite": "default", "threat_model": "remote", "updated_at": nil, "schedule": nil})
	})
	on("PATCH", "/default-setup", core.Admin, func(*api.Ctx, *core.Repo) error {
		return core.Bad(422, "There is no built-in analysis here. Run a tool in a workflow, and upload its report in the SARIF format.")
	})
}
