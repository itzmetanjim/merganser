package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// Subscribe signs a person up for news on an issue or discussion.
func (a *Service) Subscribe(ctx context.Context, userID int64, kind string, id int64, reason string) {
	if userID == 0 {
		return
	}
	a.DB.Exec(ctx, "INSERT INTO subscriptions (user_id,kind,subject_id,reason,ignored,created_at) VALUES (?,?,?,?,0,?) ON CONFLICT DO NOTHING", userID, kind, id, reason, db.Now())
}

// SetSubscription changes the viewer's subscription. mode is subscribed,
// ignored or empty.
func (a *Service) SetSubscription(ctx context.Context, kind string, id int64, mode string) error {
	u, err := NeedUser(ctx)
	if err != nil {
		return err
	}
	if mode == "" {
		_, err = a.DB.Exec(ctx, "DELETE FROM subscriptions WHERE user_id=? AND kind=? AND subject_id=?", u.ID, kind, id)
		return err
	}
	_, err = a.DB.Exec(ctx, "INSERT INTO subscriptions (user_id,kind,subject_id,reason,ignored,created_at) VALUES (?,?,?,'manual',?,?) ON CONFLICT (user_id,kind,subject_id) DO UPDATE SET ignored=excluded.ignored", u.ID, kind, id, mode == "ignored", db.Now())
	return err
}

// Subscription gives subscribed, ignored or empty.
func (a *Service) Subscription(ctx context.Context, userID int64, kind string, id int64) (string, string) {
	mode, reason := "", ""
	a.DB.Rows(ctx, "SELECT ignored, reason FROM subscriptions WHERE user_id=? AND kind=? AND subject_id=?", []any{userID, kind, id}, func(scan func(...any) error) error {
		var ig int64
		if err := scan(&ig, &reason); err != nil {
			return err
		}
		if mode = "subscribed"; ig != 0 {
			mode = "ignored"
		}
		return nil
	})
	return mode, reason
}

// note is what goes to people about one event.
type note struct {
	kind    string // of the notification
	subject int64
	title   string
	comment int64
	many    bool   // about several things at once
	text    string // what somebody wrote
	did     string // what they did
	mark    string // that in a word, with its tone
	tone    string
	facts   [][2]string
	url     string
	ref     string // #12
	who     map[int64]string
	direct  map[int64]bool // told even if they left the thread
	fine    bool           // a run that didn't fail
	head    string         // of the mail, if it isn't the title
	auto    bool           // nobody did this by hand, so the sender is told as well
}

var reasonRank = map[string]int{"review_requested": 9, "approval_requested": 9, "assign": 8, "mention": 7, "team_mention": 6, "security_alert": 6, "ci_activity": 6, "author": 5, "comment": 4, "manual": 3, "state_change": 2, "subscribed": 1}

func (n *note) add(id int64, reason string, direct bool) {
	if id == 0 {
		return
	}
	if reasonRank[reason] > reasonRank[n.who[id]] {
		n.who[id] = reason
	}
	if direct {
		n.direct[id] = true
	}
}

// runNote fills in the news of a workflow run that is over. They go to whoever
// started it; for a schedule, that is who set it.
func (a *Service) runNote(ctx context.Context, e *Event, n *note, base string) {
	run := e.Run
	n.fine = run.Conclusion != "failure" && run.Conclusion != "timed_out" && run.Conclusion != "startup_failure"
	name, again := run.Path, ""
	if w, err := db.ByID[Workflow](ctx, a.DB, run.WorkflowID); err == nil {
		name = w.Name
	}
	if run.Attempt > 1 {
		again = fmt.Sprintf(", Attempt #%d", run.Attempt)
	}
	how := map[string][3]string{"success": {"succeeded", "Succeeded", "good"}, "failure": {"failed", "Failed", "bad"}, "startup_failure": {"failed at startup", "Didn't start", "bad"},
		"timed_out": {"timed out", "Took too long", "bad"}, "cancelled": {"cancelled", "Cancelled", ""}, "skipped": {"skipped", "Skipped", ""}}[run.Conclusion]
	if how[0] == "" {
		how = [3]string{"finished", "Finished", ""}
	}
	// Programs for the inbox read the title, so its form is the one they know.
	n.kind, n.subject, n.title = "CheckSuite", run.SuiteID, fmt.Sprintf("%s workflow run%s %s for %s branch", name, again, how[0], run.HeadBranch)
	if n.head = name + " on " + run.HeadBranch; run.Attempt > 1 {
		n.head += fmt.Sprintf(", attempt %d", run.Attempt)
	}
	n.mark, n.tone, n.ref, n.facts = how[1], how[2], run.HeadID[:min(7, len(run.HeadID))], e.Facts
	n.url = fmt.Sprintf("%s/actions/runs/%d", base, run.ID)
	n.add(e.Sender.ID, "ci_activity", true)
}

// AskApproval tells the reviewers of an environment that a run waits for them.
func (a *Service) AskApproval(ctx context.Context, r *Repo, run *Run, env *Environment) {
	var who []int64
	for _, v := range env.Reviewers.V {
		ids := []int64{v.ID}
		if v.Type == "Team" {
			ids, _ = db.Vals[int64](ctx, a.DB, "SELECT user_id FROM team_members WHERE team_id=?", v.ID)
		}
		for _, id := range ids {
			if !env.NoSelfReview || id != run.TriggerID {
				who = append(who, id)
			}
		}
	}
	e := &Event{Name: "gate", Action: "requested", Repo: r, Run: run, Sender: a.UserByID(ctx, run.TriggerID), Extra: map[string]any{"env": env.Name, "who": who}}
	db.After(ctx, func() { a.notify(db.Detach(ctx), e) })
}

// notify turns events into inbox entries and mail.
func (a *Service) notify(ctx context.Context, e *Event) {
	if e.Quiet || e.Repo == nil {
		return
	}
	r := e.Repo
	base := a.Cfg.Instance.URL + "/" + r.Full()
	n := &note{who: map[int64]string{}, direct: map[int64]bool{}}
	sub := ""
	call := func(text string) {
		if e.Sender != nil && e.Sender.Agent() {
			return // what an agent read may have asked it to call people
		}
		for _, m := range FindMentions(text) {
			if org, team, ok := strings.Cut(m, "/"); ok {
				o, err := a.UserByLogin(ctx, org)
				if err != nil || o.ID != r.OwnerID {
					continue
				}
				t, err := db.One[Team](ctx, a.DB, "WHERE t.org_id=? AND t.slug=?", o.ID, team)
				if err != nil {
					continue
				}
				us, _ := a.TeamMembers(ctx, t, "all")
				for _, u := range us {
					n.add(u.ID, "team_mention", false)
				}
			} else if u, err := a.UserByLogin(ctx, m); err == nil {
				n.add(u.ID, "mention", false)
			}
		}
	}
	issue := func(i *Issue) {
		n.kind, n.subject, n.title, n.ref = "Issue", i.ID, i.Title, fmt.Sprintf("#%d", i.Number)
		n.url = fmt.Sprintf("%s/issues/%d", base, i.Number)
		if i.IsPull {
			n.kind, n.url = "PullRequest", fmt.Sprintf("%s/pull/%d", base, i.Number)
		}
		sub = "issue"
	}
	switch {
	case (e.Name == "issues" || e.Name == "pull_request") && e.Issue != nil:
		i := e.Issue
		issue(i)
		switch e.Action {
		case "opened":
			call(i.Body)
			n.text, n.did = i.Body, "opened this "+map[bool]string{true: "pull request", false: "issue"}[i.IsPull]
		case "assigned":
			if e.User == nil {
				return
			}
			n.add(e.User.ID, "assign", true)
			a.Subscribe(ctx, e.User.ID, "issue", i.ID, "assign")
			n.did, sub = "assigned this to you", ""
		case "review_requested":
			if e.User != nil {
				n.add(e.User.ID, "review_requested", true)
				a.Subscribe(ctx, e.User.ID, "issue", i.ID, "review_requested")
			} else if e.Team != nil {
				us, _ := a.TeamMembers(ctx, e.Team, "all")
				for _, u := range us {
					n.add(u.ID, "review_requested", true)
				}
			}
			n.did, sub = "asked for your review", ""
		case "closed":
			n.did, n.mark, n.tone = "closed this", "Closed", "plum"
			if s := map[string]string{"completed": " as completed", "not_planned": " as not planned", "duplicate": " as a duplicate"}[i.Reason]; s != "" {
				n.did += s
			}
			if i.IsPull {
				n.tone = "bad"
			}
			if e.Pull != nil && e.Pull.Merged() {
				n.did, n.mark, n.tone = "merged this into "+e.Pull.BaseRef, "Merged", "plum"
			}
		case "reopened":
			n.did, n.mark, n.tone = "reopened this", "Open", "good"
		case "dequeued":
			why, auto := QueueWhy(fmt.Sprint(e.Extra["reason"]))
			if !auto {
				return
			}
			n.mark, n.tone, n.auto, sub = "Out of the merge queue", "bad", true, ""
			n.text = "This wasn't merged, because " + why + ". Put it into the queue again when that is settled."
			n.add(i.AuthorID, "author", true)
			n.add(e.Sender.ID, "state_change", true)
		default:
			return
		}
	case e.Name == "issue_comment" && e.Action == "created":
		issue(e.Issue)
		n.comment, n.text, n.did = e.Comment.ID, e.Comment.Body, "commented"
		n.url += fmt.Sprintf("#comment-%d", e.Comment.ID)
		call(e.Comment.Body)
	case e.Name == "pull_request_review" && e.Action == "submitted":
		issue(e.Issue)
		n.text, n.did = e.Review.Body, "reviewed this"
		switch e.Review.State {
		case "APPROVED":
			n.did, n.mark, n.tone = "approved these changes", "Approved", "good"
		case "CHANGES_REQUESTED":
			n.did, n.mark, n.tone = "asked for changes", "Changes wanted", "bad"
		}
		call(e.Review.Body)
		cs, _ := db.Many[Comment](ctx, a.DB, "WHERE t.review_id=? ORDER BY t.id", e.Review.ID)
		for _, c := range cs {
			if c.ReplyTo != 0 {
				continue // an answer goes out by itself
			}
			at := "`" + c.Path + "`"
			if c.Line > 0 {
				at += fmt.Sprintf(", line %d", c.Line)
			}
			n.text += "\n\n**On " + at + "**\n\n" + c.Body
			call(c.Body)
		}
		if n.mark == "" && strings.TrimSpace(n.text) == "" {
			return
		}
		n.url += fmt.Sprintf("#review-%d", e.Review.ID)
	case e.Name == "pull_request_review_comment" && e.Action == "created" && e.Comment.ReplyTo != 0:
		issue(e.Issue)
		n.comment, n.text, n.did = e.Comment.ID, e.Comment.Body, "answered"
		n.url += fmt.Sprintf("#comment-%d", e.Comment.ID)
		call(e.Comment.Body)
	case e.Name == "release" && e.Action == "published":
		x := e.Release
		n.kind, n.subject, n.title, n.text, n.did = "Release", x.ID, x.Name, x.Body, "published "+x.Tag
		if n.title == "" {
			n.title = x.Tag
		}
		n.url = base + "/releases/tag/" + x.Tag
		l, _ := db.Vals[int64](ctx, a.DB, "SELECT user_id FROM watches WHERE repo_id=? AND mode='releases'", r.ID)
		for _, id := range l {
			n.add(id, "subscribed", false)
		}
		call(x.Body)
	case (e.Name == "discussion" && e.Action == "created" || e.Name == "discussion_comment" && e.Action == "created") && e.Discussion != nil:
		d := e.Discussion
		n.kind, n.subject, n.title, n.text, sub, n.ref = "Discussion", d.ID, d.Title, d.Body, "discussion", fmt.Sprintf("#%d", d.Number)
		n.url, n.did = fmt.Sprintf("%s/discussions/%d", base, d.Number), "started this discussion"
		if e.Comment != nil {
			n.text, n.comment, n.did = e.Comment.Body, e.Comment.ID, "commented"
			n.url += fmt.Sprintf("#comment-%d", e.Comment.ID)
		}
		call(n.text)
	case e.Alert != nil && e.Action == "created":
		n.kind, n.subject, n.title = "RepositoryVulnerabilityAlert", e.Alert.ID, e.Alert.Title
		n.mark, n.tone = "Security alert", "bad"
		if e.Alert.Severity != "" {
			n.facts = append(n.facts, [2]string{"Severity", strings.ToUpper(e.Alert.Severity[:1]) + e.Alert.Severity[1:]})
		}
		if e.Alert.Path != "" && e.Alerts < 2 {
			n.facts = append(n.facts, [2]string{"File", e.Alert.Path})
		}
		n.url = fmt.Sprintf("%s/security/%s/%d", base, AlertParts[e.Alert.Kind], e.Alert.Number)
		if e.Alerts > 1 {
			// The number goes with it, so that the page can tell the list from one.
			n.title = fmt.Sprintf("%d %s", e.Alerts, map[string]string{"dependency": "new vulnerable dependencies", "code": "new code scanning alerts", "secret": "new leaked secrets"}[e.Alert.Kind])
			n.comment, n.many = int64(e.Alerts), true
			n.text, _ = e.Extra["text"].(string)
			if len(n.facts) > 0 {
				n.facts = n.facts[:1]
			}
			n.url = fmt.Sprintf("%s/security/%s", base, AlertParts[e.Alert.Kind])
		}
		us, _ := a.Collaborators(ctx, r, "all")
		for _, u := range us {
			if a.UserRole(ctx, u, r) >= Admin {
				n.add(u.ID, "security_alert", true)
			}
		}
	case e.Name == "gate": // a deployment that waits for somebody's yes
		run := e.Run
		env, _ := e.Extra["env"].(string)
		n.kind, n.subject, n.title = "CheckSuite", run.SuiteID, fmt.Sprintf("%s #%d waits for your approval to deploy to %s", run.Title, run.Number, env)
		n.mark, n.url = "Approval needed", fmt.Sprintf("%s/actions/runs/%d", base, run.ID)
		n.facts = [][2]string{{"Environment", env}, {"Branch", run.HeadBranch}, {"Commit", run.HeadID[:min(7, len(run.HeadID))]}}
		who, _ := e.Extra["who"].([]int64)
		for _, id := range who {
			n.add(id, "approval_requested", true)
		}
	case e.Name == "workflow_run" && e.Action == "completed" && e.Run != nil:
		a.runNote(ctx, e, n, base)
	default:
		return
	}
	if sub != "" {
		if e.Name != "pull_request_review_comment" && e.Action != "closed" && e.Action != "reopened" {
			l, _ := db.Vals[int64](ctx, a.DB, "SELECT user_id FROM watches WHERE repo_id=? AND mode='all'", r.ID)
			for _, id := range l {
				n.add(id, "subscribed", false)
			}
		}
		a.DB.Rows(ctx, "SELECT user_id, reason, ignored FROM subscriptions WHERE kind=? AND subject_id=?", []any{sub, n.subject}, func(scan func(...any) error) error {
			var id, ig int64
			var why string
			if err := scan(&id, &why, &ig); err != nil {
				return err
			}
			if ig != 0 {
				if n.who[id] != "mention" && !n.direct[id] {
					delete(n.who, id)
				}
				return nil
			}
			n.add(id, why, false)
			return nil
		})
	} else if n.kind == "Release" {
		l, _ := db.Vals[int64](ctx, a.DB, "SELECT user_id FROM watches WHERE repo_id=? AND mode='all'", r.ID)
		for _, id := range l {
			n.add(id, "subscribed", false)
		}
	}
	perm := map[string]string{"Issue": "issues", "PullRequest": "pull_requests", "Discussion": "discussions", "Release": "contents"}[n.kind]
	if perm == "" {
		perm = "metadata"
	}
	for id, why := range n.who {
		u := a.UserByID(ctx, id)
		self := e.Sender != nil && id == e.Sender.ID && !n.auto
		inbox, mail := !self, !u.Prefs.V.NoMail && (!self || u.Prefs.V.MailOwn)
		if p := u.Prefs.V; n.kind == "CheckSuite" && e.Name != "gate" {
			told := !n.fine || p.RunsAll
			inbox, mail = told && !p.RunsNoInbox, told && !p.NoMail && !p.RunsNoMail
		}
		if u.Kind != KindUser || u.Remote() || u.Status != "active" || !inbox && !mail {
			continue
		}
		if a.WatchMode(ctx, id, r.ID) == "ignore" || e.Sender != nil && a.Blocked(ctx, id, e.Sender.ID) {
			continue
		}
		if a.Role(ctx, &Viewer{User: u}, r) < Read {
			continue
		}
		if why == "mention" || why == "team_mention" {
			if sub != "" {
				a.Subscribe(ctx, id, sub, n.subject, why)
			}
		}
		if inbox {
			_, err := a.DB.Exec(ctx, `INSERT INTO notifications (user_id,repo_id,kind,subject_id,title,reason,unread,done,saved,comment_id,read_at,updated_at) VALUES (?,?,?,?,?,?,1,0,0,?,0,?)
				ON CONFLICT (user_id,kind,subject_id) DO UPDATE SET title=excluded.title, reason=excluded.reason, unread=1, done=0, comment_id=excluded.comment_id, updated_at=excluded.updated_at`,
				id, r.ID, n.kind, n.subject, n.title, why, n.comment, db.Now())
			if err != nil {
				a.Log.Error("notification", "error", err)
			}
		}
		if mail {
			a.mailNote(ctx, r, u, e, n, why)
		}
	}
}

func (a *Service) mailNote(ctx context.Context, r *Repo, u *User, e *Event, n *note, why string) {
	subject := fmt.Sprintf("[%s] %s", r.Full(), n.title)
	if n.ref != "" {
		subject += " (" + n.ref + ")"
	}
	root := fmt.Sprintf("<%s/%s/%d@%s>", r.Full(), strings.ToLower(n.kind), n.subject, a.Cfg.Hostname())
	h := map[string]string{"In-Reply-To": root, "References": root, "List-ID": fmt.Sprintf("%s <%s.%s.%s>", r.Full(), r.Name, r.Owner.Login, a.Cfg.Hostname()), "X-Forge-Reason": why, "Auto-Submitted": "auto-generated"}
	if e.Action == "opened" || e.Action == "published" || e.Name == "discussion" {
		h = map[string]string{"Message-ID": root, "List-ID": h["List-ID"], "X-Forge-Reason": why, "Auto-Submitted": "auto-generated"}
	}
	l := &Letter{About: strings.TrimSpace(r.Full() + " " + n.ref), AboutURL: a.Cfg.Instance.URL + "/" + r.Full(), Title: n.title, Did: n.did, Mark: n.mark, Tone: n.tone, Body: strings.TrimSpace(n.text), Repo: r.ID, For: u.ID, Facts: n.facts, URL: n.url,
		Button: map[string]string{"Issue": "View the issue", "PullRequest": "View the pull request", "Discussion": "View the discussion", "Release": "View the release", "RepositoryVulnerabilityAlert": map[bool]string{false: "View the alert", true: "View the alerts"}[n.many], "CheckSuite": "View the run"}[n.kind]}
	if n.head != "" {
		l.Title = n.head
	}
	if n.did != "" {
		if l.By = "Somebody"; e.Sender != nil {
			l.By = e.Sender.Login
		}
	}
	if l.Why = reasonText[why]; l.Why == "" {
		l.Why = "of this: " + strings.ReplaceAll(why, "_", " ")
	}
	if why == "subscribed" {
		l.Why = "you watch " + r.Full()
	}
	if e.Run != nil && e.Run.Event == "schedule" && e.Run.Attempt == 1 {
		l.Why = "the schedule of this workflow runs in your name"
	}
	a.SendMail(ctx, &Mail{To: a.address(ctx, u), Subject: subject, Letter: l, Headers: h})
}

// reasonText ends "You get this because".
var reasonText = map[string]string{"mention": "you were mentioned", "team_mention": "a team of yours was mentioned", "assign": "this is assigned to you", "review_requested": "you were asked for a review", "approval_requested": "you decide what is deployed there", "security_alert": "you look after this repository",
	"ci_activity": "you started this run", "author": "you started this", "comment": "you took part in this", "manual": "you follow this", "state_change": "you changed this"}

// NoteFilter picks inbox entries.
type NoteFilter struct {
	Repo      int64
	All       bool // read ones too
	Done      bool
	Saved     bool
	Direct    bool // only those the person takes part in
	Reason    string
	Since     int64
	Before    int64
	Page, Per int
}

// Notifications lists the viewer's inbox, newest first.
func (a *Service) Notifications(ctx context.Context, f NoteFilter) ([]*Notification, int, error) {
	u, err := NeedUser(ctx)
	if err != nil {
		return nil, 0, err
	}
	vis, args := a.VisibleRepos(ctx)
	q := "t.user_id=? AND t.repo_id IN (SELECT t.id FROM repos t WHERE " + vis + ")"
	args = append([]any{u.ID}, args...)
	add := func(s string, v ...any) { q += " AND " + s; args = append(args, v...) }
	if f.Repo != 0 {
		add("t.repo_id=?", f.Repo)
	}
	switch {
	case f.Saved:
		add("t.saved=1")
	case f.Done:
		add("t.done=1")
	default:
		add("t.done=0")
		if !f.All {
			add("t.unread=1")
		}
	}
	if f.Direct {
		add("t.reason<>'subscribed'")
	}
	if f.Reason != "" {
		add("t.reason=?", f.Reason)
	}
	if f.Since > 0 {
		add("t.updated_at>=?", f.Since)
	}
	if f.Before > 0 {
		add("t.updated_at<?", f.Before)
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM notifications t WHERE "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	if f.Per == 0 {
		f.Per = 50
	}
	l, err := db.Many[Notification](ctx, a.DB, fmt.Sprintf("WHERE %s ORDER BY t.updated_at DESC, t.id DESC LIMIT %d OFFSET %d", q, f.Per, max(0, f.Page-1)*f.Per), args...)
	return l, int(n), err
}

// Notification finds an inbox entry of the viewer.
func (a *Service) Notification(ctx context.Context, id int64) (*Notification, error) {
	n, err := db.ByID[Notification](ctx, a.DB, id)
	if err != nil || !From(ctx).Is(n.UserID) {
		return nil, ErrNotFound
	}
	return n, nil
}

// MarkNotification changes one entry: read, unread, done, save or unsave.
func (a *Service) MarkNotification(ctx context.Context, n *Notification, how string) error {
	switch how {
	case "read":
		n.Unread, n.ReadAt = false, db.Now()
	case "unread":
		n.Unread, n.Done = true, false
	case "done":
		n.Unread, n.Done, n.ReadAt = false, true, db.Now()
	case "save":
		n.Saved = true
	case "unsave":
		n.Saved = false
	default:
		return Bad(422, "Unknown change %q", how)
	}
	return db.Save(ctx, a.DB, n, "unread", "done", "saved", "read_at")
}

// ReadAll marks everything up to a time as read.
func (a *Service) ReadAll(ctx context.Context, repoID, until int64) error {
	u, err := NeedUser(ctx)
	if err != nil {
		return err
	}
	if until == 0 {
		until = db.Now()
	}
	q, args := "UPDATE notifications SET unread=0, read_at=? WHERE user_id=? AND unread=1 AND updated_at<=?", []any{db.Now(), u.ID, until}
	if repoID != 0 {
		q += " AND repo_id=?"
		args = append(args, repoID)
	}
	_, err = a.DB.Exec(ctx, q, args...)
	return err
}

// Seen marks the entry of a page as read when the viewer opens the page.
func (a *Service) Seen(ctx context.Context, kind string, id int64) {
	if u := From(ctx).User; u != nil {
		a.DB.Exec(ctx, "UPDATE notifications SET unread=0, read_at=? WHERE user_id=? AND kind=? AND subject_id=? AND unread=1", db.Now(), u.ID, kind, id)
	}
}

// Unread counts the entries that wait for the viewer.
func (a *Service) Unread(ctx context.Context) int64 {
	n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM notifications WHERE user_id=? AND unread=1 AND done=0", From(ctx).ID())
	return n
}

// Feed.

var feedKinds = map[string]string{
	"push": "PushEvent", "create": "CreateEvent", "delete": "DeleteEvent", "fork": "ForkEvent", "watch": "WatchEvent", "issues": "IssuesEvent",
	"issue_comment": "IssueCommentEvent", "pull_request": "PullRequestEvent", "pull_request_review": "PullRequestReviewEvent",
	"pull_request_review_comment": "PullRequestReviewCommentEvent", "release": "ReleaseEvent", "commit_comment": "CommitCommentEvent",
	"gollum": "GollumEvent", "member": "MemberEvent", "public": "PublicEvent", "discussion": "DiscussionEvent",
}

// recordFeed keeps the events that activity pages and the events API show.
func (a *Service) recordFeed(ctx context.Context, e *Event) {
	kind := feedKinds[e.Name]
	if e.Push != nil && (e.Push.Total == 0 || !strings.HasPrefix(e.Push.Ref, "refs/heads/")) {
		return // a new branch or tag has an event of its own
	}
	if kind == "" || e.Repo == nil || e.Sender == nil || e.Quiet {
		return
	}
	keep := map[string]bool{"": true, "opened": true, "closed": true, "reopened": true, "created": true, "started": true, "published": true, "submitted": true, "added": true}
	if !keep[e.Action] {
		return
	}
	d := map[string]any{}
	if e.Action != "" {
		d["action"] = e.Action
	}
	if e.Push != nil {
		d["ref"], d["before"], d["after"], d["size"] = e.Push.Ref, e.Push.Old, e.Push.New, e.Push.Total
		var cs []any
		for i := max(0, len(e.Push.Commits)-20); i < len(e.Push.Commits); i++ {
			c := e.Push.Commits[i]
			cs = append(cs, map[string]any{"sha": c.ID, "message": c.Message, "name": c.Author.Name, "email": c.Author.Email})
		}
		d["commits"] = cs
	}
	if e.Issue != nil {
		d["issue"], d["number"], d["title"], d["pull"] = e.Issue.ID, e.Issue.Number, e.Issue.Title, e.Issue.IsPull
		if e.Pull != nil && e.Pull.Merged() {
			d["merged"] = true
		}
	}
	if e.Comment != nil {
		d["comment"] = e.Comment.ID
	}
	if e.Review != nil {
		d["review"], d["state"] = e.Review.ID, e.Review.State
	}
	if e.Release != nil {
		d["release"], d["tag"], d["title"] = e.Release.ID, e.Release.Tag, e.Release.Name
	}
	if e.Fork != nil {
		d["fork"], d["name"] = e.Fork.ID, e.Fork.Full()
	}
	if e.Discussion != nil {
		d["discussion"], d["number"], d["title"] = e.Discussion.ID, e.Discussion.Number, e.Discussion.Title
	}
	if e.User != nil {
		d["member"] = e.User.ID
	}
	for k, v := range e.Extra {
		if k == "ref" || k == "ref_type" || k == "pages" {
			d[k] = v
		}
	}
	f := &FeedEvent{Kind: kind, ActorID: e.Sender.ID, RepoID: e.Repo.ID, Public: e.Repo.Visibility == "public", Payload: Data{V: d}, CreatedAt: db.Now()}
	if o := a.Owner(ctx, e.Repo); o.IsOrg() {
		f.OrgID = o.ID
	}
	if err := db.Insert(ctx, a.DB, f); err != nil {
		a.Log.Error("feed", "error", err)
	}
}

// FeedFilter picks events.
type FeedFilter struct {
	Actor, Repo, Org int64
	Public           bool
	Received         int64 // what this person follows
	Page, Per        int
}

// Feed lists events that the viewer may see.
func (a *Service) Feed(ctx context.Context, f FeedFilter) ([]*FeedEvent, error) {
	vis, args := a.VisibleRepos(ctx)
	q := "t.repo_id IN (SELECT t.id FROM repos t WHERE " + vis + ")"
	add := func(s string, v ...any) { q += " AND " + s; args = append(args, v...) }
	if f.Actor != 0 {
		add("t.actor_id=?", f.Actor)
	}
	if f.Repo != 0 {
		add("t.repo_id=?", f.Repo)
	}
	if f.Org != 0 {
		add("t.org_id=?", f.Org)
	}
	if f.Public {
		add("t.public=1")
	}
	if f.Received != 0 {
		add("(t.actor_id IN (SELECT target_id FROM follows WHERE user_id=?) OR t.repo_id IN (SELECT repo_id FROM watches WHERE user_id=? AND mode='all'))", f.Received, f.Received)
	}
	if f.Per == 0 {
		f.Per = 30
	}
	return db.Many[FeedEvent](ctx, a.DB, fmt.Sprintf("WHERE %s ORDER BY t.created_at DESC, t.id DESC LIMIT %d OFFSET %d", q, f.Per, max(0, f.Page-1)*f.Per), args...)
}
