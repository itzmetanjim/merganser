// Package demo fills an empty instance with made-up people and projects, to
// try things out and for tests.
package demo

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

//go:embed tidepool.txt
var tidepool string

//go:embed kelp.txt
var kelp string

// Password is what every made-up account uses.
const Password = "low water at dawn"

// Demo is what was made.
type Demo struct {
	ci          Runner
	sites       Sites
	S           *core.Service
	People      map[string]*core.User
	Org         *core.User
	Tidepool    *core.Repo
	Kelp        *core.Repo
	Fork        *core.Repo
	Issues      []*core.Issue
	Pulls       []*core.Pull
	Discussions []*core.Discussion
	Project     *core.Project
	Snippet     *core.Snippet
	err         error
}

func (d *Demo) as(login string) context.Context {
	return core.As(context.Background(), d.People[login])
}

func (d *Demo) check(err error) {
	if err != nil && d.err == nil {
		d.err = err
	}
}

func got[T any](d *Demo) func(v T, err error) T {
	return func(v T, err error) T { d.check(err); return v }
}

// ago moves the clock of the records back.
func ago(days float64) { db.Shift(time.Duration(days * 24 * float64(time.Hour))) }

type step struct {
	who, branch, message string
	days                 float64
	files                []git.Change
}

// parse reads a file of commits, each a header, a message and files.
func parse(s string) []step {
	var out []step
	for _, c := range strings.Split("\n"+s, "\n=== ")[1:] {
		head, rest, _ := strings.Cut(c, "\n")
		p := strings.Split(head, "|")
		x := step{who: strings.TrimSpace(p[0]), branch: strings.TrimSpace(p[2])}
		x.days, _ = strconv.ParseFloat(strings.TrimSpace(p[1]), 64)
		parts := strings.Split(rest, "\n-- ")
		x.message = strings.TrimSpace(parts[0])
		for _, f := range parts[1:] {
			name, body, _ := strings.Cut(f, " --\n")
			x.files = append(x.files, git.Change{Path: name, Data: []byte(strings.TrimRight(body, "\n") + "\n")})
		}
		out = append(out, x)
	}
	return out
}

func (d *Demo) play(r *core.Repo, s string) {
	for _, x := range parse(s) {
		ago(x.days)
		_, err := d.S.CommitFiles(d.as(x.who), r, core.FileCommit{Branch: x.branch, Message: x.message, Changes: x.files})
		if err != nil {
			d.check(fmt.Errorf("%s: %w", x.message, err))
		}
	}
	d.S.Drain(context.Background())
	d.tests() // before the clock moves on, since nothing waits forever
}

func (d *Demo) commit(who string, r *core.Repo, branch, from, msg string, files ...string) string {
	var ch []git.Change
	for i := 0; i < len(files); i += 2 {
		ch = append(ch, git.Change{Path: files[i], Data: []byte(files[i+1])})
	}
	return got[string](d)(d.S.CommitFiles(d.as(who), r, core.FileCommit{Branch: branch, From: from, Message: msg, Changes: ch}))
}

// Runner is the component for workflows. It makes up how they went.
type Runner interface {
	Hold(on bool)
	Pretend(ctx context.Context, r *core.Repo, play func(job, branch string) core.Play) error
}

// Sites is the component for sites.
type Sites interface {
	On() bool
	Begin(ctx context.Context, r *core.Repo, dir string) error
	SiteURL(ctx context.Context, r *core.Repo) string
}

// Fill makes everything. It refuses an instance that is in use. The parts are
// components that have something to show as well.
func Fill(ctx context.Context, s *core.Service, parts ...any) (*Demo, error) {
	if s.DB.Has(ctx, "SELECT 1 FROM users WHERE kind='user' AND login<>'admin'") {
		return nil, errors.New("this instance already has people on it, so no sample content was added")
	}
	defer db.Shift(0)
	d := &Demo{S: s, People: map[string]*core.User{}}
	for _, p := range parts {
		switch p := p.(type) {
		case Runner:
			d.ci = p
			p.Hold(true)
			defer p.Hold(false)
		case Sites:
			d.sites = p
		}
	}
	d.people(ctx)
	if d.err != nil {
		return d, d.err
	}
	d.repos()
	if d.err != nil {
		return d, d.err
	}
	for _, f := range []func(){d.issues, d.pulls, d.rest, d.packages, d.weak} {
		if f(); d.err != nil {
			return d, d.err
		}
	}
	s.Drain(ctx)
	d.tests()
	if d.err == nil && d.sites != nil && d.sites.On() {
		d.check(d.sites.Begin(d.as("mira"), d.Tidepool, "/docs"))
	}
	return d, d.err
}

// tests finishes the workflows of tidepool that wait.
func (d *Demo) tests() {
	if d.ci == nil || d.err != nil {
		return
	}
	d.check(d.ci.Pretend(d.as("mira"), d.Tidepool, func(job, branch string) core.Play {
		v := strings.TrimSuffix(strings.TrimPrefix(job, "test ("), ")")
		p := core.Play{Steps: []core.PlayStep{
			{Name: "Set up job", Seconds: 1, Log: "Runner: built-in 1 on lighthouse (linux/amd64)\n##[group]Permissions of the token\ncontents: read\nmetadata: read\n##[endgroup]"},
			{Name: "Run actions/checkout@v5", Seconds: 1, Log: "##[group]Run actions/checkout@v5\n##[endgroup]\n##[command]git init -q --object-format=sha1 .\n##[command]git fetch -q --depth=1 --no-tags origin\nHEAD is now at " + branch},
			{Name: "Vet", Seconds: 9, Log: "##[group]Run go vet ./...\n\x1b[36;1mgo vet ./...\x1b[0m\nshell: bash -e {0}\n##[endgroup]"},
			{Name: "Test", Seconds: 21, Log: "##[group]Run go test ./...\n\x1b[36;1mgo test ./...\x1b[0m\nshell: bash -e {0}\n##[endgroup]\nok  \tharbor.example/tidepool\t0.214s\n?   \tharbor.example/tidepool/cmd/tides\t[no test files]"},
			{Name: "Complete job", Log: "Clean up"},
		}, Summary: "All tests passed with Go " + v + "."}
		if branch == "last-high-water" && v == "1.26" {
			p.Failed, p.Summary = true, ""
			p.Steps[3].Failed = true
			p.Steps[3].Log = "##[group]Run go test ./...\n\x1b[36;1mgo test ./...\x1b[0m\nshell: bash -e {0}\n##[endgroup]\n\x1b[31m--- FAIL: TestLastHighWater (0.00s)\x1b[0m\n    extremes_test.go:27: got 3 extremes, want 4\nFAIL\nFAIL\tharbor.example/tidepool\t0.231s\n?   \tharbor.example/tidepool/cmd/tides\t[no test files]\n##[error]Process completed with exit code 1"
			p.Notes = []core.Annotation{{Path: "extremes_test.go", StartLine: 27, EndLine: 27, Level: "failure", Title: "TestLastHighWater", Message: "got 3 extremes, want 4"}}
		}
		return p
	}))
}

func (d *Demo) people(ctx context.Context) {
	ago(230)
	for _, p := range [][5]string{
		{"mira", "Mira Halvorsen", "Harbour pilot who writes software on slack tides.", "Greywater", "Harbor Lab"},
		{"jonas", "Jonas Adeyemi", "Numerics, sailing, sourdough.", "Lantern Point", "Harbor Lab"},
		{"tess", "Tess Marchetti", "I like small tools that do one thing.", "Port Ellery", ""},
		{"oyelaran", "Oyelaran Pike", "Tide gauges and the people who fix them.", "Greywater", "Harbor Lab"},
	} {
		u, err := d.S.CreateUser(ctx, core.NewUser{Login: p[0], Name: p[1], Email: p[0] + "@harbor.example", Password: Password})
		if d.check(err); err != nil {
			return
		}
		u.Bio, u.Location, u.Company, u.EmailPublic = p[2], p[3], p[4], p[0] == "mira"
		d.check(d.S.SaveUser(core.As(ctx, u), u, "bio", "location", "company", "email_public"))
		d.People[p[0]] = u
	}
	d.S.DB.Exec(ctx, "UPDATE users SET status='active' WHERE status='pending'")
	d.S.DB.Exec(ctx, "UPDATE emails SET verified=1")
	d.Org = got[*core.User](d)(d.S.CreateOrg(d.as("mira"), "harbor", "Harbor Lab", "hello@harbor.example"))
	if d.err != nil {
		return
	}
	d.Org.Bio, d.Org.Location, d.Org.Website = "Open tools for people who live by the tide.", "Greywater", "https://harbor.example"
	d.check(d.S.SaveUser(d.as("mira"), d.Org, "bio", "location", "website"))
	for _, n := range []string{"jonas", "oyelaran"} {
		got[*core.OrgMember](d)(d.S.SetMember(d.as("mira"), d.Org, d.People[n], "member", true))
	}
	t := &core.Team{Name: "Data", Description: "Stations, gauges and constituents", Privacy: "closed", Permission: "write"}
	d.check(d.S.CreateTeam(d.as("mira"), d.Org, t))
	d.check(d.S.SetTeamMember(d.as("mira"), d.Org, t, d.People["oyelaran"], "maintainer"))
	d.check(d.S.SetTeamMember(d.as("mira"), d.Org, t, d.People["jonas"], "member"))
	d.check(d.S.Follow(d.as("jonas"), d.People["mira"], true))
	d.check(d.S.Follow(d.as("tess"), d.People["mira"], true))
	d.check(d.S.Follow(d.as("mira"), d.People["tess"], true))
}

func (d *Demo) repos() {
	ago(215)
	m := d.as("mira")
	d.Tidepool = got[*core.Repo](d)(d.S.CreateRepo(m, d.Org, core.NewRepo{Name: "tidepool", Desc: "Tide predictions from harmonic constituents, as a small Go library and a command", Homepage: "https://harbor.example/tidepool", Visibility: "public", Topics: []string{"tides", "go", "oceanography"},
		Settings: core.RepoSettings{Discussions: true, AutoMerge: true, DeleteBranch: true}}))
	if d.err != nil {
		return
	}
	got[*core.RepoInvite](d)(d.S.SetCollaborator(m, d.Tidepool, d.People["tess"], core.Write))
	d.S.DB.Exec(m, "INSERT INTO collaborators (repo_id,user_id,permission) VALUES (?,?,'write') ON CONFLICT DO NOTHING", d.Tidepool.ID, d.People["tess"].ID)
	d.S.DB.Exec(m, "DELETE FROM repo_invites WHERE repo_id=?", d.Tidepool.ID)
	if t, err := d.S.Team(m, d.Org, "data"); err == nil {
		d.check(d.S.SetTeamRepo(m, d.Org, t, d.Tidepool, core.Write))
	}
	d.play(d.Tidepool, tidepool)
	ago(50)
	d.Kelp = got[*core.Repo](d)(d.S.CreateRepo(m, d.Org, core.NewRepo{Name: "kelp", Desc: "Turns gauge readings into harmonic constituents", Visibility: "public", Format: "sha256", Topics: []string{"tides", "python"}}))
	if d.err != nil {
		return
	}
	if t, err := d.S.Team(m, d.Org, "data"); err == nil {
		d.check(d.S.SetTeamRepo(m, d.Org, t, d.Kelp, core.Maintain))
	}
	d.play(d.Kelp, kelp)
	for i, n := range []string{"jonas", "tess", "oyelaran", "mira"} {
		ago(float64(40 - i*9))
		d.check(d.S.Star(d.as(n), d.Tidepool, true))
	}
	d.check(d.S.Star(d.as("mira"), d.Kelp, true))
	r, err := d.S.RepoByID(m, d.Tidepool.ID)
	if d.check(err); err == nil {
		d.Tidepool = r
	}
}

func (d *Demo) issues() {
	r := d.Tidepool
	m := d.as("mira")
	ago(95)
	for _, l := range [][3]string{{"maths", "7b61c9", "The predictions themselves"}, {"command", "2f7f86", "The tide command"}, {"stations", "a8641f", "Station data"}} {
		d.check(d.S.SaveLabel(m, r, &core.Label{RepoID: r.ID, Name: l[0], Color: l[1], Desc: l[2]}))
	}
	d.check(d.S.SaveMilestone(m, r, &core.Milestone{RepoID: r.ID, Title: "v0.3", Desc: "Predictions that stay right for years", DueOn: time.Now().AddDate(0, 1, 3).Unix()}))
	add := func(days float64, who, title, body string, labels, to []string, mile int64) *core.Issue {
		ago(days)
		i := got[*core.Issue](d)(d.S.CreateIssue(d.as("mira"), r, core.NewIssue{Title: title, Body: body, Labels: labels, Assignees: to, Milestone: mile, Author: d.People[who]}))
		d.Issues = append(d.Issues, i)
		return i
	}
	say := func(days float64, who string, i *core.Issue, body string) *core.Comment {
		ago(days)
		return got[*core.Comment](d)(d.S.AddComment(d.as(who), r, i, body))
	}
	a := add(90, "tess", "The table shows times in UTC only", "On a boat I want local time, not UTC.\n\nThe `tide` command could just use the time zone of the machine.", []string{"command", "enhancement"}, []string{"tess"}, 0)
	b := add(82, "oyelaran", "Lantern Point runs early in spring", "Predictions for Lantern Point come out about **12 minutes early** from March to May. I compared three weeks of gauge data:\n\n| Week | Mean lead |\n| ---- | --------- |\n| 1    | 11 min    |\n| 2    | 12 min    |\n| 3    | 14 min    |\n\nThe other station is fine.", []string{"bug", "maths"}, []string{"jonas"}, 1)
	c := add(80, "jonas", "Correct for the nodal cycle", "The Moon's nodes go round once in 18.6 years, and M2 swings by about 3.7 % with them.\n\nWe need the factors *f* and *u* for each constituent. For M2:\n\n$$f = 1 - 0.037 \\cos N$$\n\n- [x] Work out N for a date\n- [ ] Factors for M2, N2, K1 and O1\n- [ ] Compare with a gauge that has 20 years of data", []string{"enhancement", "maths"}, []string{"jonas"}, 1)
	e := add(64, "tess", "Read stations from a file", "Not everybody lives at Greywater Bay. Let me point the command at a file:\n\n```sh\ntide -stations mine.json \"My Cove\"\n```", []string{"command", "stations", "good first issue"}, nil, 1)
	f := add(40, "mira", "Document what the datum is", "People ask whether heights are above the sea bed. They aren't: they are above *chart datum*, about the lowest tide you will ever see.", []string{"documentation"}, []string{"mira"}, 0)
	g := add(26, "oyelaran", "Tide table skips a high water at the very end", "With `-days 1` the last high water is missing when it falls within ten minutes of midnight.\n\n### Steps\n\n1. `tide -days 1 \"Greywater Bay\"` on a day with a late high water\n2. Compare with `-days 2`", []string{"bug", "command"}, nil, 0)
	h := add(12, "tess", "Print a small chart of the day", "Something like this under the table would be lovely:\n\n```\n 5 |      __\n 3 |  __ /  \\      __\n 1 |_/  ~    \\____/  \\_\n   +--------------------\n```", []string{"command", "enhancement"}, nil, 0)
	if d.err != nil {
		return
	}
	say(89, "jonas", a, "Agreed. `t.Local()` is all it takes.")
	ago(88)
	d.check(d.S.SetState(d.as("tess"), r, a, "closed", "completed"))
	x := say(81, "jonas", b, "That smells like the nodal correction. K1 and O1 are off by the most this year, and Lantern Point is mostly those two.")
	got[*core.Reaction](d)(first(d.S.React(d.as("oyelaran"), r, "comment", x.ID, "+1", true)))
	say(80.5, "oyelaran", b, "I can share twenty years of readings from the harbour gauge if that helps, @jonas.")
	got[*core.Reaction](d)(first(d.S.React(d.as("jonas"), r, "issue", b.ID, "eyes", true)))
	got[*core.Reaction](d)(first(d.S.React(d.as("mira"), r, "issue", h.ID, "heart", true)))
	got[*core.Reaction](d)(first(d.S.React(d.as("jonas"), r, "issue", h.ID, "heart", true)))
	d.check(d.S.AddSubIssue(d.as("mira"), b, c, false))
	d.check(d.S.Link(d.as("mira"), "blocks", c, b, true))
	say(20, "tess", g, "Found it: the loop stops one step early. Pull request on the way.")
	d.check(d.S.PinIssue(m, r, b, true))
	_, _ = e, f
}

func first[T, U any](v T, _ U, err error) (T, error) { return v, err }

func (d *Demo) pulls() {
	r := d.Tidepool
	open := func(days float64, who, head, title, body string, draft bool, ask ...string) *core.Pull {
		ago(days)
		n := core.NewPull{NewIssue: core.NewIssue{Title: title, Body: body}, Head: head, Base: "main", Draft: draft, Reviewers: ask}
		p := got[*core.Pull](d)(d.S.CreatePull(d.as(who), r, n))
		d.Pulls = append(d.Pulls, p)
		return p
	}
	test := func(p *core.Pull, ok bool) {
		d.tests()
		for _, v := range []string{"1.25", "1.26"} {
			if d.ci != nil {
				break
			}
			c := &core.CheckRun{HeadID: p.HeadID, Name: "test (" + v + ")", Status: "completed", Conclusion: "success", App: "ci", StartedAt: db.Now() - 48, CompletedAt: db.Now() - 9, Title: "go test ./..."}
			if !ok && v == "1.26" {
				c.Conclusion, c.Summary = "failure", "`TestLastHighWater` failed."
				c.Annotations.V = []core.Annotation{{Path: "extremes_test.go", StartLine: 27, EndLine: 27, Level: "failure", Title: "TestLastHighWater", Message: "got 3 extremes, want 4"}}
			}
			d.check(d.S.SaveCheckRun(d.as("mira"), r, c))
		}
		d.check(d.S.AddStatus(d.as("mira"), r, &core.Status{CommitID: p.HeadID, State: "success", Context: "gauge/compare", Desc: "Mean error 0.06 m, unchanged", TargetURL: "https://harbor.example/compare"}))
	}

	// Merged.
	ago(38)
	d.commit("tess", r, "docs-datum", "main", "Say what the datum is", "docs/datum.md", "# Heights\n\nEvery height is in metres above *chart datum*, which is about the lowest tide\nyou will ever see. It is **not** the depth of the water.\n")
	p := open(37.8, "tess", "docs-datum", "Say what the datum is", "Closes #5.", false, "mira")
	if d.err != nil {
		return
	}
	test(p, true)
	ago(37)
	got[*core.Review](d)(d.S.CreateReview(d.as("mira"), r, p, core.NewReview{Event: "APPROVE", Body: "Exactly what people keep asking. Thank you!"}))
	got[string](d)(d.S.Merge(d.as("mira"), r, p, core.MergeOptions{Method: "squash"}))

	// Under review, with a conversation on the code.
	ago(18)
	d.commit("tess", r, "last-high-water", "main", "Look one step past the end", "extremes.go", strings.NewReplacer("for t := from; t.Before(to); t = t.Add(step) {", "for t := from; t.Before(to.Add(step)); t = t.Add(step) {").Replace(d.file("extremes.go")))
	ago(17.6)
	d.commit("tess", r, "last-high-water", "", "Test the end of the table", "extremes_test.go", d.file("extremes_test.go")+"\nfunc TestLastHighWater(t *testing.T) {\n\ts := &Station{Constituents: []Constituent{{\"M2\", 1, 0, 28.9841042}}}\n\tfrom := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)\n\tif l := s.Extremes(from, from.Add(25*time.Hour)); len(l) != 4 {\n\t\tt.Errorf(\"got %d extremes, want 4\", len(l))\n\t}\n}\n")
	q := open(17.5, "tess", "last-high-water", "Keep the last high water of the day", "The loop stopped one step before the end, so a turning point in the last ten minutes got lost.\n\nFixes #6.\n\n- [x] Test for the edge\n- [ ] Compare a month with the gauge", false, "jonas", "mira")
	if d.err != nil {
		return
	}
	test(q, false)
	ago(16)
	v := got[*core.Review](d)(d.S.CreateReview(d.as("jonas"), r, q, core.NewReview{Event: "REQUEST_CHANGES", Body: "Good catch. One thing, though: this can now return a turning point *after* `to`.", Comments: []core.LineComment{
		{Path: "extremes.go", Line: 17, Side: "RIGHT", Body: "Could we clip it instead? Then callers never see a time they didn't ask for.\n\n```suggestion\n\tfor t := from; t.Before(to); t = t.Add(step) {\n\t\tnext := min(t.Add(step), to)\n```"},
		{Path: "extremes_test.go", Line: 27, Side: "RIGHT", Body: "Why 25 hours and not 24?"}}}))
	if d.err != nil {
		return
	}
	cs := got[[]*core.Comment](d)(d.S.ReviewComments(d.as("tess"), q.IssueID))
	if len(cs) > 1 {
		ago(15.5)
		got[*core.Comment](d)(d.S.AddLineComment(d.as("tess"), r, q, core.LineComment{ReplyTo: cs[1].ID, Body: "Two high waters are about 12 h 25 min apart, so a day can end right between them. I'll put that in a comment."}))
	}
	ago(15)
	got[*core.Comment](d)(d.S.AddComment(d.as("mira"), r, q.Issue, "The failing test on 1.26 looks real, not a hiccup of the machine."))
	_ = v

	// A draft from a fork.
	ago(9)
	d.Fork = got[*core.Repo](d)(d.S.Fork(d.as("oyelaran"), r, d.People["oyelaran"], core.ForkOptions{}))
	d.S.Drain(context.Background())
	if d.err != nil {
		return
	}
	d.commit("oyelaran", d.Fork, "stations-from-file", "main", "Read stations from a JSON file", "stations/file.go", "package stations\n\nimport (\n\t\"encoding/json\"\n\t\"os\"\n\n\t\"harbor.example/tidepool\"\n)\n\n// Load adds the stations in a JSON file.\nfunc Load(name string) error {\n\tb, err := os.ReadFile(name)\n\tif err != nil {\n\t\treturn err\n\t}\n\tvar l []tidepool.Station\n\tif err := json.Unmarshal(b, &l); err != nil {\n\t\treturn err\n\t}\n\tall = append(all, l...)\n\treturn nil\n}\n")
	w := open(8.8, "oyelaran", "oyelaran:stations-from-file", "Read stations from a file", "First half of #4. The flag for the command comes next.", true)
	if d.err != nil {
		return
	}
	d.check(d.S.ChangeLabels(d.as("mira"), r, w.Issue, []string{"stations"}, "add"))

	// Approved and green.
	ago(4)
	d.commit("jonas", r, "nodal", "main", "Work out the longitude of the lunar node", "node.go", "package tidepool\n\nimport \"time\"\n\n// lunarNode gives the longitude of the Moon's ascending node in degrees. It\n// goes round backwards once in 18.6 years.\nfunc lunarNode(t time.Time) float64 {\n\tdays := t.Sub(epoch).Hours() / 24\n\tn := 125.0445 - 0.0529538083*days\n\tfor n < 0 {\n\t\tn += 360\n\t}\n\treturn n\n}\n")
	ago(3.8)
	d.commit("jonas", r, "nodal", "", "Scale M2 with the nodal cycle", "tide.go", strings.NewReplacer("h += c.Amplitude * math.Cos(", "h += nodal(c.Name, t) * c.Amplitude * math.Cos(").Replace(d.file("tide.go"))+"\n// nodal gives how much a constituent grows or shrinks over the 18.6 years.\nfunc nodal(name string, t time.Time) float64 {\n\tn := lunarNode(t) * math.Pi / 180\n\tswitch name {\n\tcase \"M2\", \"N2\":\n\t\treturn 1 - 0.037*math.Cos(n)\n\tcase \"K1\":\n\t\treturn 1.006 + 0.115*math.Cos(n)\n\tcase \"O1\":\n\t\treturn 1.009 + 0.187*math.Cos(n)\n\t}\n\treturn 1\n}\n")
	y := open(3.7, "jonas", "nodal", "Correct for the nodal cycle", "Scales the lunar constituents over the 18.6-year cycle. With this, Lantern Point is within three minutes for the whole of spring.\n\nPart of #3.\n\n| Station | Before | After |\n| --- | ---: | ---: |\n| Greywater Bay | 0.06 m | 0.04 m |\n| Lantern Point | 0.09 m | 0.05 m |", false, "mira", "oyelaran")
	if d.err != nil {
		return
	}
	test(y, true)
	d.check(d.S.ChangeLabels(d.as("mira"), r, y.Issue, []string{"maths", "enhancement"}, "add"))
	d.check(d.S.SetMilestone(d.as("mira"), r, y.Issue, 1))
	ago(3)
	got[*core.Review](d)(d.S.CreateReview(d.as("oyelaran"), r, y, core.NewReview{Event: "APPROVE", Body: "Checked against the harbour gauge: the lead at Lantern Point is gone."}))
}

func (d *Demo) file(name string) string {
	o, err := d.S.Git(d.Tidepool).Blob("main", name)
	if err != nil {
		d.check(err)
		return ""
	}
	return string(o.Data)
}

func (d *Demo) rest() {
	r := d.Tidepool
	m := d.as("mira")
	// Releases.
	ago(100)
	x := &core.Release{Tag: "v0.1.0", Name: "First water", Target: d.commitOf(2), Body: "The library, two stations and a command."}
	d.check(d.S.SaveRelease(m, r, x))
	ago(33)
	y := &core.Release{Tag: "v0.2.0", Name: "Local time", Target: "main", Body: "## What's new\n\n- The table shows local time (#1)\n- A page about heights and the datum (#8)\n\nThanks to @tess for both."}
	d.check(d.S.SaveRelease(m, r, y))
	if d.err != nil {
		return
	}
	for _, a := range []string{"tide-linux-amd64", "tide-darwin-arm64", "SHA256SUMS"} {
		got[*core.Asset](d)(d.S.AddAsset(m, r, y, a, "", "application/octet-stream", strings.NewReader("made-up contents of "+a+"\n")))
	}
	// Discussions.
	cats := got[[]*core.Category](d)(d.S.Categories(m, r))
	cat := map[string]int64{}
	for _, c := range cats {
		cat[c.Format] = c.ID
	}
	ago(30)
	q := got[*core.Discussion](d)(d.S.CreateDiscussion(d.as("tess"), r, core.NewDiscussion{Title: "Why not just use a table from the harbour office?", Body: "Honest question from my sailing club. We have paper tables that work.", Category: cat["answer"]}))
	if d.err != nil {
		return
	}
	d.Discussions = append(d.Discussions, q)
	ago(29)
	c := got[*core.Comment](d)(d.S.AddDiscussionComment(d.as("jonas"), r, q, "Paper is great until you want the height at 14:20, or a place that has no table. That's what this is for.", 0))
	got[*core.Comment](d)(d.S.AddDiscussionComment(d.as("tess"), r, q, "Fair. I'll pass that on.", c.ID))
	d.check(d.S.SetAnswer(d.as("tess"), r, q, c, true))
	d.check(d.S.Vote(d.as("mira"), r, "discussion", q.ID, 0, true))
	if cat["poll"] != 0 {
		ago(11)
		p := got[*core.Discussion](d)(d.S.CreateDiscussion(m, r, core.NewDiscussion{Title: "Which units should the command print?", Body: "Metres stay the default either way.", Category: cat["poll"], Poll: &core.Poll{Question: "What should the switch offer?", Options: []string{"Feet", "Fathoms", "Both"}}}))
		d.Discussions = append(d.Discussions, p)
		if d.err == nil {
			d.check(d.S.Vote(d.as("tess"), r, "poll", p.ID, 1, true))
			d.check(d.S.Vote(d.as("jonas"), r, "poll", p.ID, 3, true))
		}
	}
	// Wiki.
	ago(28)
	d.check(d.S.SaveWikiPage(m, r, "", "Home", "Notes that don't belong in the code.\n\n- [[Where the constituents come from]]\n", "Start the wiki"))
	d.check(d.S.SaveWikiPage(d.as("oyelaran"), r, "", "Where the constituents come from", "We fit them ourselves with [kelp](../../kelp), from a year of gauge readings.\n", "Explain the data"))
	// Project.
	ago(24)
	p := got[*core.Project](d)(d.S.CreateProject(m, d.Org, "Road to v0.3"))
	if d.err != nil {
		return
	}
	p.Desc, p.Public = "What has to happen before the next release", true
	d.check(d.S.SaveProject(m, p))
	d.check(d.S.LinkProject(m, p, r, true))
	d.check(d.S.SaveProjectField(m, p, &core.ProjectField{Name: "Effort", DataType: "NUMBER"}))
	d.check(d.S.SaveProjectView(m, p, &core.ProjectView{Name: "Table", Layout: "table"}))
	fs := got[[]*core.ProjectField](d)(d.S.ProjectFields(m, p.ID))
	var status, effort *core.ProjectField
	for _, f := range fs {
		if f.Name == "Status" {
			status = f
		}
		if f.Name == "Effort" {
			effort = f
		}
	}
	put := func(i *core.Issue, title, st string, n float64) {
		it := got[*core.ProjectItem](d)(d.S.AddItem(m, p, i, title, ""))
		if d.err == nil {
			d.check(d.S.SetItem(m, p, it, status, st))
			d.check(d.S.SetItem(m, p, it, effort, n))
		}
	}
	put(d.Issues[1], "", "In Progress", 5)
	put(d.Issues[2], "", "In Progress", 8)
	put(d.Issues[3], "", "Todo", 3)
	put(d.Issues[5], "", "In Progress", 1)
	put(d.Issues[4], "", "Done", 1)
	put(nil, "Ask the harbour office for old readings", "Todo", 2)
	d.Project = p
	// A snippet, and a deployment.
	ago(6)
	t1, t2 := "#!/bin/sh\n# Next high water at home, for the status bar.\ntide -days 1 \"Greywater Bay\" | awk '$5 == \"high\" { print $4; exit }'\n", "Put it on your PATH and call it from the bar.\n"
	d.Snippet = got[*core.Snippet](d)(d.S.CreateSnippet(d.as("tess"), "Next high water in the status bar", true, []core.SnippetFile{{Name: "next-high.sh", Text: &t1}, {Name: "README.md", Text: &t2}}, ""))
	head := got[string](d)(d.S.Git(r).Branch("main"))
	dep := &core.Deployment{Ref: "main", CommitID: head, Environment: "website", Task: "deploy", Desc: "Docs site", Production: true}
	d.check(d.S.CreateDeployment(m, r, dep))
	at := "https://harbor.example/tidepool"
	if d.sites != nil && d.sites.On() {
		at = d.sites.SiteURL(m, r)
	}
	d.check(d.S.AddDeploymentStatus(m, r, dep, &core.DeploymentStatus{State: "success", EnvURL: at}, true))
	// Protection for main.
	d.check(func() error {
		c := &core.ClassicSettings{Reviews: &core.ClassicReviews{Count: 1}}
		_, err := d.S.SetClassic(m, r, "main", c)
		return err
	}())
}

// commitOf gives the nth commit of main, counted from the first.
func (d *Demo) commitOf(n int) string {
	l, err := d.S.Git(d.Tidepool).Log(context.Background(), git.LogOptions{Rev: "main", Reverse: true, Limit: 50})
	if err != nil || len(l) <= n {
		return "main"
	}
	return l[n].ID
}
