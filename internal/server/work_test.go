package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

// post keeps the mails of an instance.
type post struct {
	mu   sync.Mutex
	l    []*core.Mail
	fail bool
}

func (p *post) send(_ context.Context, m *core.Mail) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return errors.New("the mail server is asleep")
	}
	p.l = append(p.l, m)
	return nil
}

func (p *post) take() []*core.Mail {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.l
	p.l = nil
	return l
}

func withMail(t *testing.T, change ...func(*config.Config)) (*forge, *post) {
	f := plant(t, func(c *config.Config) {
		c.Mail.Host = "mail.test"
		for _, x := range change {
			x(c)
		}
	})
	p := &post{}
	f.x.S.Mailer = p.send
	return f, p
}

// An administrator sees the work that waits, and can run or drop it.
func TestWaitingWork(t *testing.T) {
	f, box := withMail(t)
	s := f.x.S
	quiet(f)
	ada := f.enter("ada")
	figure := func(n int) {
		t.Helper()
		b := ada.see("/admin")
		_, b, _ = strings.Cut(b, `href="/admin/work"><b>`)
		if got, _, _ := strings.Cut(b, "<"); got != fmt.Sprint(n) {
			t.Errorf("the overview says %q, not %d", got, n)
		}
	}
	figure(0)
	ada.see("/admin/work", "Everything is done.", "Regular work", "Clean up", "Start scheduled workflows")
	box.mu.Lock()
	box.fail = true
	box.mu.Unlock()
	for _, to := range []string{"one@example.com", "two@example.com"} {
		if err := s.SendMail(f.ctx, &core.Mail{To: to, Subject: "Hello", Text: "Hello"}); err != nil {
			t.Fatal(err)
		}
	}
	quiet(f)
	figure(2)
	ada.see("/admin", "2 pieces of work")
	page := ada.see("/admin/work", "the mail server is asleep", "tried 1 time")
	if strings.Contains(page, "Everything is done.") {
		t.Error("the page says that everything is done")
	}
	l, regular, err := s.WaitingWork(f.ctx)
	if err != nil || len(l) != 2 || len(regular) == 0 {
		t.Fatal(err, len(l), len(regular))
	}
	box.mu.Lock()
	box.fail = false
	box.mu.Unlock()
	ada.send("/admin/work", "id", fmt.Sprint(l[0].ID))
	var got []*core.Mail
	for end := time.Now().Add(10 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		got = box.take()
	}
	if len(got) != 1 {
		t.Fatal("the mail didn't go out")
	}
	ada.send("/admin/work", "id", fmt.Sprint(l[1].ID), "do", "drop")
	quiet(f)
	figure(0)
	if n := len(box.take()); n != 0 {
		t.Error("a dropped mail went out")
	}
	ada.see("/admin/work", "Everything is done.")
	if r, err := ada.c.PostForm(f.url+"/admin/work", map[string][]string{"id": {fmt.Sprint(regular[0].ID)}, "do": {"drop"}}); err != nil || r.StatusCode != 422 {
		t.Error("regular work could be dropped", err)
	}
	testkit.User(t, s, "eve")
	if r, err := f.enter("eve").c.Get(f.url + "/admin/work"); err != nil || r.StatusCode != 404 {
		t.Error("eve saw the waiting work", err)
	}
}

// Whoever starts a run hears when it fails, in the inbox and by mail.
func TestRunNews(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) { runNews(t, format) })
	}
}

func runNews(t *testing.T, format string) {
	f, box := withMail(t, host)
	s := f.x.S
	bob, asBob := testkit.User(t, s, "bob")
	const flow = `name: Tides
on: {push: {branches: [main]}, workflow_dispatch: {}}
jobs:
  build: {runs-on: ubuntu-latest, steps: [{uses: actions/checkout@v4}, {name: Read the gauge, run: test -f gauge}]}
  after: {needs: build, runs-on: ubuntu-latest, steps: [{run: "true"}]}
`
	r := f.repo("tide", format, "README.md", "x")
	inv, err := s.SetCollaborator(f.ctx, r, bob, core.Write)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerRepoInvite(asBob, inv.ID, true); err != nil {
		t.Fatal(err)
	}
	quiet(f)
	box.take()
	testkit.Put(t, s, f.ctx, r, "main", "", "Look at the gauge", ".forge/workflows/a.yml", flow)

	inbox := func(ctx context.Context) []*core.Notification {
		t.Helper()
		l, _, err := s.Notifications(ctx, core.NoteFilter{Reason: "ci_activity"})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	// mail waits for one with this subject, and there may be no other.
	mail := func(to, subject string, has ...string) *core.Mail {
		t.Helper()
		var l []*core.Mail
		for end := time.Now().Add(15 * time.Second); len(l) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			l = box.take()
		}
		quiet(f)
		l = append(l, box.take()...)
		if len(l) != 1 || l[0].To != to || !strings.HasPrefix(l[0].Subject, subject) {
			for _, m := range l {
				t.Log(m.To, m.Subject)
			}
			t.Fatalf("%d mails, not one to %s with %q", len(l), to, subject)
		}
		for _, s := range has {
			if !strings.Contains(l[0].Text, s) {
				t.Errorf("%q isn't in the mail:\n%s", s, l[0].Text)
			}
		}
		if !strings.Contains(l[0].HTML, "View the run") {
			t.Error("the mail isn't laid out")
		}
		return l[0]
	}
	// silence makes sure that a run brings no news.
	silence := func(what string) {
		t.Helper()
		time.Sleep(100 * time.Millisecond)
		quiet(f)
		if l := box.take(); len(l) != 0 {
			t.Errorf("%s: a mail to %s: %s", what, l[0].To, l[0].Subject)
		}
	}

	// The push of the workflow was ada's, and so are the news.
	run := f.run(r, 1, "failure")
	for end := time.Now().Add(10 * time.Second); len(inbox(f.ctx)) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	const title = "Tides workflow run failed for main branch"
	l := inbox(f.ctx)
	if len(l) != 1 || l[0].Title != title || l[0].Kind != "CheckSuite" || !l[0].Unread {
		t.Fatalf("the inbox has %+v", l)
	}
	if n := len(inbox(asBob)); n != 0 {
		t.Errorf("bob got %d", n)
	}
	path := fmt.Sprintf("/ada/tide/actions/runs/%d", run.ID)
	ada := f.enter("ada")
	ada.see("/notifications", title, `href="`+path+`"`)
	var api []struct {
		Reason  string
		Unread  bool
		Subject struct {
			Title, Type string
			URL         *string
		}
	}
	a := f.call(f.key(f.u, "notifications"), "GET", "/api/v3/notifications", nil)
	if json.Unmarshal([]byte(a.body), &api); len(api) != 1 || api[0].Reason != "ci_activity" || api[0].Subject.Title != title || api[0].Subject.Type != "CheckSuite" || api[0].Subject.URL != nil {
		t.Errorf("the API gave %s", a.body)
	}
	ada.see(path)
	if n := len(inbox(f.ctx)); n != 0 {
		t.Error("the entry is still unread after a look at the run")
	}
	mail("ada@example.com", "[ada/tide] "+title+" ("+run.HeadID[:7]+")", "Failed: Tides on main\n", "Failed job: build, at Read the gauge", "Commit: "+run.HeadID[:10]+" Look at the gauge", "Trigger: push", f.url+path, "you started this run")

	// Whoever runs it again gets the next news.
	if err := f.x.CI.Rerun(asBob, r, run, ci.Failed, false); err != nil {
		t.Fatal(err)
	}
	mail("bob@example.com", "[ada/tide] Tides workflow run, Attempt #2 failed for main branch", "Failed: Tides on main, attempt 2\n")
	if l := inbox(asBob); len(l) != 1 {
		t.Errorf("bob's inbox has %d", len(l))
	}

	// It can be left to the inbox, to the mail, or go out for all runs.
	bobs := f.enter("bob")
	bobs.see("/settings/notifications", "Workflow runs that you start")
	bobs.send("/settings/notifications", "mail", "1", "runs", "1", "runs-failed", "1")
	bobs.send("/notifications", "all", "1")
	if err := f.x.CI.Rerun(asBob, r, run, nil, false); err != nil {
		t.Fatal(err)
	}
	f.attempt(run, 3)
	silence("mail is off")
	if l := inbox(asBob); len(l) != 1 || l[0].Title != "Tides workflow run, Attempt #3 failed for main branch" {
		t.Errorf("bob's inbox has %+v", l)
	}
	bobs.send("/notifications", "all", "1")
	bobs.send("/settings/notifications", "mail", "1", "runs-mail", "1")
	testkit.Put(t, s, asBob, r, "main", "", "Put up a gauge", "gauge", "1")
	mail("bob@example.com", "[ada/tide] Tides workflow run succeeded for main branch", "Succeeded: Tides on main\n", "Put up a gauge")
	if l := inbox(asBob); len(l) != 0 {
		t.Errorf("bob's inbox has %d", len(l))
	}
	bobs.send("/settings/notifications", "mail", "1", "runs", "1", "runs-mail", "1", "runs-failed", "1")
	testkit.Put(t, s, asBob, r, "main", "", "Change the gauge", "gauge", "2")
	f.run(r, 3, "success")
	silence("it went well")

	// A file that can't be read is a failure too.
	testkit.Put(t, s, asBob, r, "main", "", "Break it", ".forge/workflows/a.yml", "on: push\njobs: {a: {runs-on: ubuntu-latest, needs: b, steps: [{run: x}]}}\n")
	mail("bob@example.com", "[ada/tide] Tides workflow run failed at startup for main branch", "Didn't start: Tides on main", "Why: line 2")

	// News of a schedule go to whoever set it, not to whoever pushed last.
	testkit.Put(t, s, asBob, r, "main", "", "Every night", ".forge/workflows/a.yml", "name: Nightly\non: {schedule: [{cron: '17 3 * * *'}]}\njobs: {a: {runs-on: ubuntu-latest, steps: [{run: test -f nothing}]}}\n")
	testkit.Put(t, s, f.ctx, r, "main", "", "Say more", "README.md", "more")
	quiet(f)
	box.take()
	night := func() {
		t.Helper()
		if _, err := s.DB.Exec(f.ctx, "UPDATE workflows SET next_run=? WHERE repo_id=?", db.Now()-60, r.ID); err != nil {
			t.Fatal(err)
		}
		_, l, err := s.WaitingWork(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range l {
			if x.Kind == "ci-clock" {
				if err := s.RunNow(f.ctx, x.ID); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatal("nothing looks at the schedules any more")
	}
	night()
	mail("bob@example.com", "[ada/tide] Nightly workflow run failed for main branch", "Trigger: schedule", "the schedule of this workflow runs in your name")
	w, err := db.One[core.Workflow](f.ctx, s.DB, "WHERE t.repo_id=? AND t.name='Nightly'", r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"disabled_manually", "active"} {
		if err := f.x.CI.SetState(f.ctx, r, w, state); err != nil {
			t.Fatal(err)
		}
	}
	night()
	mail("ada@example.com", "[ada/tide] Nightly workflow run failed for main branch")

	// Who ignores a repository hears nothing of it.
	if err := s.Watch(f.ctx, r, "ignore"); err != nil {
		t.Fatal(err)
	}
	night()
	f.run(r, 7, "failure")
	silence("ada ignores the repository")
}

// attempt waits until a run was tried this many times.
func (f *forge) attempt(run *core.Run, n int64) {
	f.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if x, err := db.ByID[core.Run](f.ctx, f.x.S.DB, run.ID); err == nil && x.Attempt == n && x.Status == "completed" {
			return
		}
	}
	f.Fatalf("attempt %d of run %d didn't end", n, run.Number)
}
