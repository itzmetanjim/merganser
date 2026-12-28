package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

type M = map[string]any

func TestDependencies(t *testing.T) {
	asked := 0
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/vulns/"); ok {
			json.NewEncoder(w).Encode(M{"id": id, "summary": "Something bad", "details": "A **long** story", "aliases": []string{map[string]string{"GHSA-aaaa-bbbb-cccc": "CVE-2026-1", "PYSEC-1": "GHSA-aaaa-bbbb-cccc"}[id]}, "database_specific": M{"severity": "MODERATE"}, "severity": []M{{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}},
				"affected": []M{{"package": M{"ecosystem": "npm", "name": "left"}, "ranges": []M{{"type": "SEMVER", "events": []M{{"introduced": "0"}, {"fixed": "1.0.5"}, {"introduced": "1.1.0"}, {"fixed": "1.2.0"}}}}}}})
			return
		}
		asked++
		var in struct {
			Queries []struct {
				Package struct{ Name, Ecosystem string }
				Version string
			}
		}
		json.NewDecoder(r.Body).Decode(&in)
		out := []M{}
		for _, q := range in.Queries {
			if q.Package.Ecosystem == "npm" && q.Package.Name == "left" && q.Version == "1.1.3" {
				out = append(out, M{"vulns": []M{{"id": "PYSEC-1"}, {"id": "GHSA-aaaa-bbbb-cccc"}}})
			} else {
				out = append(out, M{})
			}
		}
		json.NewEncoder(w).Encode(M{"results": out})
	}))
	defer osv.Close()
	f := plant(t, func(c *config.Config) { c.Dependencies.Database = osv.URL })
	tok := f.key(f.u)
	lock := func(v string) string {
		return `{"lockfileVersion":3,"packages":{"":{"dependencies":{"left":"^1"}},"node_modules/left":{"version":"` + v + `"},"node_modules/right":{"version":"2.0.0","dev":true}}}`
	}
	r := f.repo("app", "sha256", "package.json", `{"dependencies":{"left":"^1"}}`, "package-lock.json", lock("1.1.3"), "node_modules/x/package.json", `{"dependencies":{"no":"1"}}`)
	f.x.S.Quiet(f.ctx)
	auth := []string{"Authorization", "token " + tok}
	a := f.call("", "GET", "/api/v3/repos/ada/app/dependabot/alerts", nil, auth...)
	f.want("alerts", a, 200, `"summary":"Something bad"`, `"severity":"medium"`, `"vulnerable_version_range":">= 1.1.0, < 1.2.0"`, `"identifier":"1.2.0"`, `"ghsa_id":"GHSA-aaaa-bbbb-cccc"`, `"cve_id":"CVE-2026-1"`)
	if n := strings.Count(a.body, `"number":`); n != 1 {
		t.Error("one weakness became", n)
	}
	a = f.call("", "GET", "/api/v3/repos/ada/app/dependency-graph/sbom", nil, auth...)
	f.want("the bill of materials", a, 200, `"spdxVersion":"SPDX-2.3"`, "pkg:npm/left@1.1.3", "pkg:npm/right@2.0.0")
	if strings.Contains(a.body, "/no@") {
		t.Error("a copied package counts")
	}
	testkit.Put(t, f.x.S, f.ctx, r, "fix", "main", "Update", "package-lock.json", lock("1.2.0"))
	f.want("the comparison", f.call("", "GET", "/api/v3/repos/ada/app/dependency-graph/compare/fix...main", nil, auth...), 200, "[]")
	f.want("the comparison", f.call("", "GET", "/api/v3/repos/ada/app/dependency-graph/compare/main...fix", nil, auth...), 200, `"change_type":"added"`, `"version":"1.2.0"`, `"change_type":"removed"`, `"version":"1.1.3"`)
	testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Update", "package-lock.json", lock("1.2.0"))
	f.x.S.Quiet(f.ctx)
	f.want("alerts after the update", f.call("", "GET", "/api/v3/repos/ada/app/dependabot/alerts", nil, auth...), 200, `"state":"fixed"`)
	f.want("a snapshot", f.call("", "POST", "/api/v3/repos/ada/app/dependency-graph/snapshots", []byte(`{"version":0,"sha":"x","ref":"refs/heads/main","job":{"id":"1","correlator":"c"},"detector":{"name":"d","version":"1","url":"x"},"scanned":"2026-01-01T00:00:00Z","manifests":{"m":{"name":"m","file":{"source_location":"build.sbt"},"resolved":{"a":{"package_url":"pkg:maven/g/a@1.0","relationship":"direct"}}}}}`), auth...), 201, "SUCCESS")
	f.want("the page", f.call("", "GET", "/ada/app/network/dependencies", nil), 200, "g:a", "build.sbt", "right", "<span>dev</span>")
	// Names of what private projects use stay here until somebody asks.
	f.x.S.Quiet(f.ctx)
	asked = 0
	p, err := f.x.S.CreateRepo(f.ctx, f.u, core.NewRepo{Name: "quiet", Format: "sha1", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	testkit.Put(t, f.x.S, f.ctx, p, "main", "", "Begin", "package-lock.json", lock("1.1.3"))
	f.x.S.Quiet(f.ctx)
	if asked != 0 {
		t.Error("the packages of a private repository were looked up")
	}
	f.want("a private bill", f.call("", "GET", "/api/v3/repos/ada/quiet/dependency-graph/sbom", nil, auth...), 200, "pkg:npm/left@1.1.3")
	f.want("turning it on", f.call("", "PUT", "/api/v3/repos/ada/quiet/vulnerability-alerts", nil, auth...), 204)
	f.x.S.Quiet(f.ctx)
	f.want("private alerts", f.call("", "GET", "/api/v3/repos/ada/quiet/dependabot/alerts", nil, auth...), 200, `"summary":"Something bad"`)
}

// The database holds entries of all kinds. None of them may hide the others or
// break a page.
func TestOddWeaknesses(t *testing.T) {
	t.Parallel()
	full := strings.Repeat("long ", 30000)
	odd := map[string]M{
		"GHSA-0000-0000-0001": {"summary": "Usual", "details": "# Impact\nBad <script>alert(1)</script>", "aliases": []string{"CVE-2026-1", "CVE-2026-2", "PYSEC-9"}, "severity": []M{{"type": "CVSS_V4", "score": "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"}}, "database_specific": M{"severity": "HIGH", "cwe_ids": []string{"CWE-79"}}},
		"PYSEC-2":             {"details": "", "database_specific": nil, "severity": nil, "affected": nil, "references": nil},
		"PYSEC-3":             {"details": strings.Repeat("無", 200), "aliases": nil},
		"PYSEC-4":             {"details": strings.Repeat("https://example.com/", 40)},
		"PYSEC-5":             {"summary": full, "details": full + full},
		"PYSEC-6":             {"details": "Nul \x00 byte", "database_specific": M{"severity": []any{1, 2}, "cwe_ids": "none"}},
		"PYSEC-7":             {"summary": "Withdrawn", "withdrawn": "2026-01-01T00:00:00Z"},
		"MAL-8":               {"summary": "Malicious code", "database_specific": M{"malicious-packages-origins": []M{{"source": "x"}}}, "severity": []M{{"type": "CVSS_V3", "score": "CVSS:3.1/nonsense"}, {"type": "Ubuntu", "score": "medium"}}},
		"RUSTSEC-9":           {"summary": "No fix", "database_specific": "a word", "affected": []M{{"package": M{"ecosystem": "npm", "name": "left"}, "ranges": []M{{"type": "SEMVER", "events": []M{{"introduced": "0.0.0-0"}}}, {"type": "GIT", "repo": "x", "events": []M{{"introduced": "0"}}}, {"type": "ECOSYSTEM"}}, "versions": []string{"1.1.3"}}}},
		"GO-10":               {"summary": "Odd numbers", "affected": []M{{"package": M{"ecosystem": "npm", "name": "left"}, "ranges": []M{{"type": "SEMVER", "events": []M{{"introduced": "99999999999999999999999.x"}, {"last_affected": "banana"}, {"limit": "*"}}}}}}},
	}
	broken := true // two can't be read at first
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/vulns/"); ok {
			switch v := odd[id]; {
			case id == "BAD-1" && broken:
				w.Write([]byte(`{"id":7,"summary":["not","text"]}`))
			case id == "BAD-2" && broken:
				http.Error(w, "gone", 404)
			case v != nil:
				v["id"] = id
				json.NewEncoder(w).Encode(v)
			default:
				json.NewEncoder(w).Encode(M{"id": id, "summary": "Weakness " + id, "details": "Something"})
			}
			return
		}
		var in struct {
			Queries []struct{ Version string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		out := []M{}
		for _, q := range in.Queries {
			l := []M{}
			if q.Version == "1.1.3" {
				for id := range odd {
					l = append(l, M{"id": id})
				}
				for i := range 40 {
					l = append(l, M{"id": fmt.Sprint("PYSEC-1", i)})
				}
				l = append(l, M{"id": "BAD-1"}, M{"id": "BAD-2"})
			}
			out = append(out, M{"vulns": l})
		}
		json.NewEncoder(w).Encode(M{"results": out})
	}))
	defer osv.Close()
	f, box := withMail(t, func(c *config.Config) { c.Dependencies.Database = osv.URL })
	auth := []string{"Authorization", "token " + f.key(f.u)}
	lock := `{"lockfileVersion":3,"packages":{"":{"dependencies":{"left":"^1"}},"node_modules/left":{"version":"1.1.3"}}}`
	r := f.repo("app", "sha1", "package-lock.json", lock, "site/package-lock.json", lock, "requirements.txt", "left==1.1.3\n")
	look := func() int64 {
		t.Helper()
		f.x.Supply.Look(f.ctx, r)
		f.x.S.Quiet(f.ctx)
		n, err := f.x.S.DB.Int(f.ctx, "SELECT COUNT(*) FROM alerts WHERE repo_id=?", r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := look(); n != 3*(9+40) {
		t.Fatal(n, "alerts")
	}
	p := f.enter("ada")
	// Many at once are one message, and it leads to the list.
	l := box.take()
	if len(l) != 1 || !strings.Contains(l[0].Subject, "147 new vulnerable dependencies") || l[0].Letter == nil || !strings.HasSuffix(l[0].Letter.URL, "/ada/app/security/dependencies") {
		t.Errorf("%d mails: %+v", len(l), l)
	}
	p.see("/notifications", "147 new vulnerable dependencies", `href="/ada/app/security/dependencies"`)
	// All of the pages, each finding, and the same through the API.
	seen := 0
	for i := 1; ; i++ {
		b := p.see(f.path("/ada/app/security/dependencies?page=%d", i))
		seen += strings.Count(b, `<h3><a href="/ada/app/security/dependencies/`)
		if !strings.Contains(b, `rel="next"`) {
			break
		}
	}
	if seen != 3*49 {
		t.Error(seen, "alerts on the pages")
	}
	for i := 1; i <= 3*49; i++ {
		b := p.see(f.path("/ada/app/security/dependencies/%d", i))
		if strings.Contains(b, "<script>alert") {
			t.Error("an advisory runs a script")
		}
	}
	p.see("/ada/app/security", "147 open")
	p.see("/ada/app/security/dependencies?q=malicious", "Malicious code")
	f.want("the list", f.call("", "GET", "/api/v3/repos/ada/app/dependabot/alerts?per_page=100", nil, auth...), 200, `"severity":"high"`, "Malicious code")
	f.want("one", f.call("", "GET", "/api/v3/repos/ada/app/dependabot/alerts/7", nil, auth...), 200, `"number":7`)
	p.send("/ada/app/security/dependencies/7", "state", "dismissed", "reason", "tolerable_risk", "comment", "Later")
	p.see("/ada/app/security/dependencies/7", "Later", "tolerable risk")
	p.see("/ada/app/security/dependencies?state=closed", "/ada/app/security/dependencies/7\"")
	p.send("/ada/app/security/dependencies/7", "state", "open")
	p.see("/ada/app/security", "147 open")
	// What couldn't be read comes later, and nothing is lost meanwhile.
	broken = false
	if n := look(); n != 3*(9+42) {
		t.Error(n, "alerts in the end")
	}
	// A few are told one by one, and lead to the alert.
	box.take()
	if _, err := f.x.S.FoundAlert(context.Background(), r, &core.Alert{Kind: "secret", Key: "k", Title: "A key", Severity: "critical", Path: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	f.x.S.Quiet(f.ctx)
	if l := box.take(); len(l) != 1 || !strings.HasSuffix(l[0].Letter.URL, "/ada/app/security/secret-scanning/1") {
		t.Errorf("%d mails: %+v", len(l), l)
	} else {
		p.see(strings.TrimPrefix(l[0].Letter.URL, f.url), "A key")
	}
	p.see("/notifications", `href="/ada/app/security/secret-scanning/1"`)
	p.see("/ada/app/security", "153 open")
}

func TestCodeScanning(t *testing.T) {
	f := plant(t, nil)
	tok := f.key(f.u)
	auth := []string{"Authorization", "token " + tok}
	r := f.repo("app", "sha1", "a.c", "one\ngets(x);\nthree\n")
	head, _ := f.x.S.Git(r).Branch("main")
	send := func(ref, commit string, results ...string) answer {
		doc := `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"Lint","version":"1","rules":[{"id":"R1","shortDescription":{"text":"No gets"},"help":{"markdown":"Use **fgets**."},"properties":{"security-severity":"8.1","tags":["security"]}},{"id":"R2","defaultConfiguration":{"level":"note"}}]}},"automationDetails":{"id":"lint/"},"results":[` + strings.Join(results, ",") + `]}]}`
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write([]byte(doc))
		z.Close()
		js, _ := json.Marshal(M{"commit_sha": commit, "ref": ref, "sarif": base64.StdEncoding.EncodeToString(b.Bytes())})
		return f.call("", "POST", "/api/v3/repos/ada/app/code-scanning/sarifs", js, auth...)
	}
	at := func(rule string, line string) string {
		return `{"ruleId":"` + rule + `","message":{"text":"found ` + rule + `"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.c"},"region":{"startLine":` + line + `}}}]}`
	}
	f.want("before", f.call("", "GET", "/api/v3/repos/ada/app/code-scanning/analyses", nil, auth...), 404)
	a := send("refs/heads/main", head, at("R1", "2"), at("R2", "3"))
	f.want("a report", a, 202)
	var id struct{ ID string }
	json.Unmarshal([]byte(a.body), &id)
	f.want("its state", f.call("", "GET", "/api/v3/repos/ada/app/code-scanning/sarifs/"+id.ID, nil, auth...), 200, "complete")
	f.want("the findings", f.call("", "GET", "/api/v3/repos/ada/app/code-scanning/alerts?state=open", nil, auth...), 200, `"security_severity_level":"high"`, `"description":"No gets"`, `"start_line":2`, `"number":2`)
	// The line moves, and one finding goes.
	head = testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Move", "a.c", "zero\none\ngets(x);\nthree\n")
	f.want("a second report", send("refs/heads/main", head, at("R1", "3")), 202)
	l, _ := db.Many[core.Alert](f.ctx, f.x.S.DB, "WHERE t.kind='code' ORDER BY t.number")
	if len(l) != 2 || l[0].State != "open" || l[0].Line != 3 || l[1].State != "fixed" {
		t.Error("after the second report", l[0], l[1], len(l))
	}
	// A pull request shows only what is new.
	head = testkit.Put(t, f.x.S, f.ctx, r, "more", "main", "More", "a.c", "zero\none\ngets(x);\nthree\ngets(y);\n")
	f.want("opening", f.call("", "POST", "/api/v3/repos/ada/app/pulls", []byte(`{"title":"More","head":"more","base":"main"}`), auth...), 201)
	f.want("a report on it", send("refs/pull/1/head", head, at("R1", "3"), at("R1", "5")), 202)
	f.want("its check", f.call("", "GET", "/api/v3/repos/ada/app/commits/"+head+"/check-runs", nil, auth...), 200, `"name":"Lint"`, `"conclusion":"failure"`, `"title":"1 new finding"`, `"annotations_count":1`)
	a = f.call("", "GET", "/api/v3/repos/ada/app/code-scanning/analyses?tool_name=Lint", nil, auth...)
	f.want("the reports", a, 200, `"category":"lint"`, `"results_count":2`)
	f.want("rubbish", f.call("", "POST", "/api/v3/repos/ada/app/code-scanning/sarifs", []byte(`{"commit_sha":"`+head+`","ref":"refs/heads/main","sarif":"xx"}`), auth...), 400)
}
