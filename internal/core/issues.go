package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
)

func issuePerm(i *Issue) string {
	if i != nil && i.IsPull {
		return "pull_requests"
	}
	return "issues"
}

// IssuesOn reports whether a repository takes issues.
func (a *Service) IssuesOn(r *Repo) bool { return a.Cfg.Components.Issues && !r.Settings.V.NoIssues }

// PullsOn reports whether a repository takes pull requests.
func (a *Service) PullsOn(r *Repo) bool { return a.Cfg.Components.Pulls && !r.Settings.V.NoPulls }

// IssueByNumber finds an issue or pull request.
func (a *Service) IssueByNumber(ctx context.Context, r *Repo, n int64) (*Issue, error) {
	i, err := db.One[Issue](ctx, a.DB, "WHERE t.repo_id=? AND t.number=?", r.ID, n)
	return i, notFound(err)
}

// MovedIssue finds an issue by the number that it had before it went to another
// repository.
func (a *Service) MovedIssue(ctx context.Context, r *Repo, n int64) (*Issue, *Repo, error) {
	id, err := a.DB.Int(ctx, "SELECT COALESCE(MAX(target_id),0) FROM redirects WHERE kind='issue' AND name=?", fmt.Sprintf("%d#%d", r.ID, n))
	if err != nil {
		return nil, nil, err
	}
	return a.IssueByID(ctx, id)
}

// IssueByID loads an issue with its repository, checking that the viewer may
// see it.
func (a *Service) IssueByID(ctx context.Context, id int64) (*Issue, *Repo, error) {
	i, err := db.ByID[Issue](ctx, a.DB, id)
	if err != nil {
		return nil, nil, notFound(err)
	}
	r, err := a.RepoByID(ctx, i.RepoID)
	if err != nil {
		return nil, nil, err
	}
	return i, r, a.Need(ctx, r, Read, issuePerm(i))
}

func (a *Service) nextNumber(ctx context.Context, repoID int64) (int64, error) {
	return a.DB.Int(ctx, "UPDATE repos SET next_number=next_number+1 WHERE id=? RETURNING next_number-1", repoID)
}

// MayTalk tells why the viewer can't open issues or comment here, if so.
func (a *Service) MayTalk(ctx context.Context, r *Repo, i *Issue) error { return a.mayTalk(ctx, r, i) }

// mayTalk checks that the viewer can open issues and comment here.
func (a *Service) mayTalk(ctx context.Context, r *Repo, i *Issue) error {
	v := From(ctx)
	if v.User == nil && v.Token == nil {
		return ErrLogin
	}
	if r.Archived {
		return Forbid("Repository was archived so is read-only.")
	}
	if err := a.Need(ctx, r, Read, issuePerm(i)); err != nil {
		return err
	}
	if v.Token != nil {
		if err := v.tokenAllows(r, issuePerm(i), true); err != nil {
			return err
		}
	}
	if err := a.NeedAddress(ctx); err != nil {
		return err
	}
	role := a.Role(ctx, v, r)
	if role >= Triage {
		return nil
	}
	if a.Blocked(ctx, r.OwnerID, v.ID()) {
		return Forbid("You can't interact with this repository.")
	}
	if i != nil && i.Locked {
		return Forbid("This conversation is locked and limited to collaborators.")
	}
	s := r.Settings.V
	if s.Interaction != "" && (s.InteractionUntil == 0 || s.InteractionUntil > db.Now()) {
		ok := false
		switch s.Interaction {
		case "existing_users":
			ok = v.User != nil && db.Now()-v.User.CreatedAt > 86400
		case "contributors_only":
			ok = a.DB.Has(ctx, "SELECT 1 FROM issues i JOIN pulls p ON p.issue_id=i.id WHERE i.repo_id=? AND i.author_id=? AND p.merged_at>0", r.ID, v.ID())
		}
		if !ok {
			return Forbid("The maintainers have limited who can interact with this repository for now.")
		}
	}
	return nil
}

// actor is who an action is recorded for.
func (a *Service) actor(ctx context.Context) *User {
	v := From(ctx)
	if v.User != nil {
		return v.User
	}
	if v.Token != nil && v.Token.Kind == TokenJob {
		return a.CIBot(ctx)
	}
	if v.App != nil {
		return a.UserByID(ctx, v.App.BotID)
	}
	return Ghost
}

// NewIssue is a request for an issue.
type NewIssue struct {
	Title, Body string
	Labels      []string
	Assignees   []string
	Milestone   int64 // number
	Type        string
	Parent      *Issue

	// For imports and other instances.
	Author    *User
	CreatedAt int64
	RemoteURL string
	Quiet     bool
	Number    int64
}

// CreateIssue opens an issue. Labels, assignees and milestones from people
// who may not set them are dropped, as clients expect.
func (a *Service) CreateIssue(ctx context.Context, r *Repo, n NewIssue) (*Issue, error) {
	if !a.IssuesOn(r) {
		return nil, Bad(410, "Issues are disabled for this repo")
	}
	if err := a.mayTalk(ctx, r, nil); err != nil {
		return nil, err
	}
	n.Title = strings.TrimSpace(n.Title)
	if n.Title == "" {
		return nil, Invalid("Issue", "title", "missing_field", "An issue needs a title.")
	}
	if err := fits("Issue", fit{"title", n.Title, 1024}, fit{"body", n.Body, maxBody}); err != nil {
		return nil, err
	}
	i := &Issue{RepoID: r.ID, Title: n.Title, Body: n.Body, State: "open", RemoteURL: n.RemoteURL}
	return i, a.insertIssue(ctx, r, i, n, nil)
}

func (a *Service) insertIssue(ctx context.Context, r *Repo, i *Issue, n NewIssue, p *Pull) error {
	who := n.Author
	if who == nil {
		who = a.actor(ctx)
	}
	i.AuthorID, i.CreatedAt, i.UpdatedAt = who.ID, n.CreatedAt, n.CreatedAt
	if i.CreatedAt == 0 {
		i.CreatedAt, i.UpdatedAt = db.Now(), db.Now()
	}
	if app := From(ctx).App; app != nil && app.Kind == AppInstallable {
		i.AppID = app.ID
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		var err error
		if n.Number > 0 {
			i.Number = n.Number
			_, err = a.DB.Exec(ctx, "UPDATE repos SET next_number=? WHERE id=? AND next_number<=?", n.Number+1, r.ID, n.Number)
		} else {
			i.Number, err = a.nextNumber(ctx, r.ID)
		}
		if err != nil {
			return err
		}
		if err := db.Insert(ctx, a.DB, i); err != nil {
			return err
		}
		if p != nil {
			p.IssueID, p.RepoID, p.Issue = i.ID, r.ID, i
			if err := db.Insert(ctx, a.DB, p); err != nil {
				return err
			}
		}
		a.recount(ctx, r, map[bool]string{true: "open_pulls", false: "open_issues"}[i.IsPull])
		quiet := With(ctx, From(ctx))
		if a.Role(ctx, From(ctx), r) >= Triage || n.Quiet {
			if len(n.Labels) > 0 {
				if err := a.changeLabels(quiet, r, i, n.Labels, "add", who); err != nil {
					return err
				}
			}
			if len(n.Assignees) > 0 {
				if err := a.changeAssignees(quiet, r, i, n.Assignees, "add", who); err != nil {
					return err
				}
			}
			if n.Milestone > 0 {
				if err := a.changeMilestone(quiet, r, i, n.Milestone, who); err != nil {
					return err
				}
			}
			if n.Type != "" {
				if err := a.changeType(quiet, r, i, n.Type, who); err != nil {
					return err
				}
			}
		} else if slices.Contains(n.Assignees, who.Login) && a.Role(ctx, From(ctx), r) >= Write {
			a.changeAssignees(quiet, r, i, []string{who.Login}, "add", who)
		}
		a.Subscribe(ctx, who.ID, "issue", i.ID, "author")
		if !n.Quiet {
			a.crossRefs(ctx, r, i, i.Body, who, 0)
		}
		if n.Parent != nil {
			if err := a.AddSubIssue(ctx, n.Parent, i, false); err != nil {
				return err
			}
		}
		if p == nil {
			a.Emit(ctx, &Event{Name: "issues", Action: "opened", Repo: r, Issue: i, Sender: who, Quiet: n.Quiet})
		}
		return nil
	})
}

// addEvent writes a timeline entry.
func (a *Service) addEvent(ctx context.Context, i *Issue, who *User, event, commit string, data map[string]any) *IssueEvent {
	e := &IssueEvent{RepoID: i.RepoID, IssueID: i.ID, ActorID: who.ID, Event: event, CommitID: commit, Data: Data{V: data}, CreatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, e); err != nil {
		a.Log.Error("timeline", "error", err)
	}
	return e
}

func (a *Service) touch(ctx context.Context, i *Issue) {
	i.UpdatedAt = db.Now()
	a.DB.Exec(ctx, "UPDATE issues SET updated_at=? WHERE id=?", i.UpdatedAt, i.ID)
}

// needIssue checks that the viewer may manage an issue: the author for their
// own words and state, collaborators from triage up for the rest.
func (a *Service) needIssue(ctx context.Context, r *Repo, i *Issue, need Level, authorToo bool) error {
	if authorToo && From(ctx).Is(i.AuthorID) {
		return a.mayTalk(ctx, r, i)
	}
	return a.Need(ctx, r, need, issuePerm(i))
}

// EditIssue changes title or text. nil leaves a part alone.
func (a *Service) EditIssue(ctx context.Context, r *Repo, i *Issue, title, body *string) error {
	if title == nil && body == nil {
		return nil
	}
	if err := a.needIssue(ctx, r, i, Write, true); err != nil {
		if a.needIssue(ctx, r, i, Triage, true) != nil || body != nil {
			return err
		}
	}
	who := a.actor(ctx)
	changes := map[string]any{}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if title != nil {
			t := strings.TrimSpace(*title)
			if t == "" {
				return Invalid("Issue", "title", "missing_field", "An issue needs a title.")
			}
			if err := fits("Issue", fit{"title", t, 1024}); err != nil {
				return err
			}
			if t != i.Title {
				changes["title"] = map[string]any{"from": i.Title}
				a.addEvent(ctx, i, who, "renamed", "", map[string]any{"from": i.Title, "to": t})
				i.Title = t
			}
		}
		if body != nil && *body != i.Body {
			if err := fits("Issue", fit{"body", *body, maxBody}); err != nil {
				return err
			}
			changes["body"] = map[string]any{"from": i.Body}
			db.Insert(ctx, a.DB, &Edit{Kind: "issue", SubjectID: i.ID, EditorID: who.ID, Before: i.Body, CreatedAt: db.Now()})
			i.Body, i.EditedAt = *body, db.Now()
			a.crossRefs(ctx, r, i, i.Body, who, 0)
		}
		if len(changes) == 0 {
			return nil
		}
		i.UpdatedAt = db.Now()
		if err := db.Save(ctx, a.DB, i, "title", "body", "edited_at", "updated_at"); err != nil {
			return err
		}
		a.emitIssue(ctx, r, i, "edited", who, func(e *Event) { e.Extra = map[string]any{"changes": changes} })
		return nil
	})
}

// emitIssue sends the event for an issue or a pull request, whichever it is.
func (a *Service) emitIssue(ctx context.Context, r *Repo, i *Issue, action string, who *User, with func(*Event)) {
	e := &Event{Name: "issues", Action: action, Repo: r, Issue: i, Sender: who}
	if i.IsPull {
		p, err := a.PullOf(ctx, i)
		if err != nil {
			return
		}
		e.Name, e.Pull = "pull_request", p
	}
	if with != nil {
		with(e)
	}
	a.Emit(ctx, e)
}

// SetState opens or closes an issue or pull request.
func (a *Service) SetState(ctx context.Context, r *Repo, i *Issue, state, reason string) error {
	if state != "open" && state != "closed" {
		return Invalid("Issue", "state", "invalid", "state must be open or closed")
	}
	if err := a.needIssue(ctx, r, i, Triage, true); err != nil {
		return err
	}
	if i.State == state {
		if state == "closed" && reason != "" && reason != i.Reason {
			i.Reason = reason
			return db.Save(ctx, a.DB, i, "reason")
		}
		return nil
	}
	if i.IsPull {
		p, err := a.PullOf(ctx, i)
		if err != nil {
			return err
		}
		if state == "open" {
			if p.Merged() {
				return Invalid("PullRequest", "state", "invalid", "state cannot be changed. The pull request was merged.")
			}
			if err := a.mayReopen(ctx, r, p); err != nil {
				return err
			}
		}
	}
	return a.setState(ctx, r, i, state, reason, "")
}

func (a *Service) setState(ctx context.Context, r *Repo, i *Issue, state, reason, commit string) error {
	who := a.actor(ctx)
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		i.State, i.UpdatedAt = state, db.Now()
		act, ev := "closed", "closed"
		if state == "closed" {
			i.ClosedAt, i.ClosedBy = db.Now(), who.ID
			if i.Reason = reason; reason == "" && !i.IsPull {
				i.Reason = "completed"
			}
		} else {
			act, ev = "reopened", "reopened"
			i.ClosedAt, i.ClosedBy = 0, 0
			if i.Reason = "reopened"; i.IsPull {
				i.Reason = ""
			}
		}
		if err := db.Save(ctx, a.DB, i, "state", "reason", "closed_at", "closed_by", "updated_at"); err != nil {
			return err
		}
		var data map[string]any
		if !i.IsPull && state == "closed" {
			data = map[string]any{"state_reason": i.Reason}
		}
		a.addEvent(ctx, i, who, ev, commit, data)
		a.recount(ctx, r, map[bool]string{true: "open_pulls", false: "open_issues"}[i.IsPull])
		a.countMilestone(ctx, i.MilestoneID)
		if i.IsPull {
			if p, err := a.PullOf(ctx, i); err == nil && state == "open" {
				a.syncPull(ctx, r, p, nil, who)
			} else if err == nil {
				a.Dequeue(ctx, r, p, "CLOSED")
			}
		}
		a.emitIssue(ctx, r, i, act, who, nil)
		return nil
	})
}

// Lock keeps outsiders from commenting, or lets them again.
func (a *Service) LockIssue(ctx context.Context, r *Repo, i *Issue, on bool, reason string) error {
	if err := a.Need(ctx, r, Triage, issuePerm(i)); err != nil {
		return err
	}
	if on && !slices.Contains([]string{"", "off-topic", "too heated", "resolved", "spam"}, reason) {
		return Invalid("Issue", "lock_reason", "invalid", "lock_reason must be off-topic, too heated, resolved or spam")
	}
	i.Locked, i.LockReason = on, reason
	who := a.actor(ctx)
	a.addEvent(ctx, i, who, map[bool]string{true: "locked", false: "unlocked"}[on], "", map[string]any{"lock_reason": reason})
	a.emitIssue(ctx, r, i, map[bool]string{true: "locked", false: "unlocked"}[on], who, nil)
	return db.Save(ctx, a.DB, i, "locked", "lock_reason")
}

// PinIssue shows an issue above the list. Three fit.
func (a *Service) PinIssue(ctx context.Context, r *Repo, i *Issue, on bool) error {
	if err := a.Need(ctx, r, Write, issuePerm(i)); err != nil {
		return err
	}
	if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM issues WHERE repo_id=? AND pinned=1", r.ID); on && n >= 3 {
		return Bad(422, "Only three issues can be pinned.")
	}
	i.Pinned = on
	act := map[bool]string{true: "pinned", false: "unpinned"}[on]
	a.addEvent(ctx, i, a.actor(ctx), act, "", nil)
	a.emitIssue(ctx, r, i, act, a.actor(ctx), nil)
	return db.Save(ctx, a.DB, i, "pinned")
}

// Labels.

// IssueLabels gives the labels of issues, by issue ID.
func (a *Service) IssueLabels(ctx context.Context, ids ...int64) (map[int64][]*Label, error) {
	out := map[int64][]*Label{}
	byID := map[int64]*Label{}
	ls, err := db.Many[Label](ctx, a.DB, "WHERE t.id IN (SELECT label_id FROM issue_labels WHERE issue_id IN (?)) ORDER BY t.lower_name", ids)
	if err != nil {
		return nil, err
	}
	for _, l := range ls {
		byID[l.ID] = l
	}
	err = a.DB.Rows(ctx, "SELECT il.issue_id, il.label_id FROM issue_labels il JOIN labels l ON l.id=il.label_id WHERE il.issue_id IN (?) ORDER BY l.lower_name", []any{ids}, func(scan func(...any) error) error {
		var i, l int64
		if err := scan(&i, &l); err != nil {
			return err
		}
		if byID[l] != nil {
			out[i] = append(out[i], byID[l])
		}
		return nil
	})
	return out, err
}

// RepoLabels lists the labels of a repository.
func (a *Service) RepoLabels(ctx context.Context, repoID int64) ([]*Label, error) {
	return db.Many[Label](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.lower_name", repoID)
}

// Label finds a label by name.
func (a *Service) Label(ctx context.Context, repoID int64, name string) (*Label, error) {
	l, err := db.One[Label](ctx, a.DB, "WHERE t.repo_id=? AND t.lower_name=?", repoID, lower(name))
	return l, notFound(err)
}

func cleanColor(c string) (string, bool) {
	c = lower(strings.TrimPrefix(strings.TrimSpace(c), "#"))
	if len(c) == 3 {
		c = string([]byte{c[0], c[0], c[1], c[1], c[2], c[2]})
	}
	return c, len(c) == 6 && strings.Trim(c, "0123456789abcdef") == ""
}

// SaveLabel creates or changes a label.
func (a *Service) SaveLabel(ctx context.Context, r *Repo, l *Label) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	if l.Name = strings.TrimSpace(l.Name); l.Name == "" {
		return Invalid("Label", "name", "missing_field", "A label needs a name.")
	}
	if l.Color == "" {
		l.Color = "ededed"
	}
	var ok bool
	if l.Color, ok = cleanColor(l.Color); !ok {
		return Invalid("Label", "color", "invalid", "The color has to be six hex digits.")
	}
	if err := fits("Label", fit{"name", l.Name, 100}, fit{"description", l.Desc, 100}); err != nil {
		return err
	}
	l.Lower, l.RepoID = lower(l.Name), r.ID
	if a.DB.Has(ctx, "SELECT 1 FROM labels WHERE repo_id=? AND lower_name=? AND id<>?", r.ID, l.Lower, l.ID) {
		return Invalid("Label", "name", "already_exists", "There is already a label with that name.")
	}
	who := a.actor(ctx)
	if l.ID != 0 {
		a.Emit(ctx, &Event{Name: "label", Action: "edited", Repo: r, Label: l, Sender: who})
		return db.Save(ctx, a.DB, l)
	}
	if err := db.Insert(ctx, a.DB, l); err != nil {
		return err
	}
	a.Emit(ctx, &Event{Name: "label", Action: "created", Repo: r, Label: l, Sender: who})
	return nil
}

// DeleteLabel removes a label from the repository and everything that has it.
func (a *Service) DeleteLabel(ctx context.Context, r *Repo, l *Label) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	a.DB.Exec(ctx, "DELETE FROM issue_labels WHERE label_id=?", l.ID)
	a.DB.Exec(ctx, "DELETE FROM discussion_labels WHERE label_id=?", l.ID)
	a.Emit(ctx, &Event{Name: "label", Action: "deleted", Repo: r, Label: l, Sender: a.actor(ctx)})
	_, err := a.DB.Exec(ctx, "DELETE FROM labels WHERE id=?", l.ID)
	return err
}

// ChangeLabels adds, removes or replaces labels. Unknown names are made.
func (a *Service) ChangeLabels(ctx context.Context, r *Repo, i *Issue, names []string, how string) error {
	if err := a.Need(ctx, r, Triage, issuePerm(i)); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := a.changeLabels(ctx, r, i, names, how, a.actor(ctx)); err != nil {
			return err
		}
		a.touch(ctx, i)
		return nil
	})
}

func (a *Service) changeLabels(ctx context.Context, r *Repo, i *Issue, names []string, how string, who *User) error {
	cur, err := a.IssueLabels(ctx, i.ID)
	if err != nil {
		return err
	}
	has := map[int64]*Label{}
	for _, l := range cur[i.ID] {
		has[l.ID] = l
	}
	want := map[int64]*Label{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		l, err := a.Label(ctx, r.ID, n)
		if err != nil {
			if how == "remove" {
				return &Err{Status: 404, Message: "Label does not exist"}
			}
			l = &Label{RepoID: r.ID, Name: n, Lower: lower(n), Color: "ededed"}
			if err := db.Insert(ctx, a.DB, l); err != nil {
				return err
			}
		}
		want[l.ID] = l
	}
	note := func(l *Label, on bool) {
		ev := map[bool]string{true: "labeled", false: "unlabeled"}[on]
		a.addEvent(ctx, i, who, ev, "", map[string]any{"label": map[string]any{"name": l.Name, "color": l.Color}})
		a.emitIssue(ctx, r, i, ev, who, func(e *Event) { e.Label = l })
	}
	for id, l := range want {
		if how == "remove" {
			if has[id] == nil {
				return &Err{Status: 404, Message: "Label does not exist"}
			}
			a.DB.Exec(ctx, "DELETE FROM issue_labels WHERE issue_id=? AND label_id=?", i.ID, id)
			note(l, false)
		} else if has[id] == nil {
			if _, err := a.DB.Exec(ctx, "INSERT INTO issue_labels (issue_id,label_id) VALUES (?,?)", i.ID, id); err != nil {
				return err
			}
			note(l, true)
		}
	}
	if how == "set" {
		for id, l := range has {
			if want[id] == nil {
				a.DB.Exec(ctx, "DELETE FROM issue_labels WHERE issue_id=? AND label_id=?", i.ID, id)
				note(l, false)
			}
		}
	}
	return nil
}

// Assignees gives the people working on issues, by issue ID.
func (a *Service) Assignees(ctx context.Context, ids ...int64) (map[int64][]*User, error) {
	out := map[int64][]*User{}
	type pair struct{ i, u int64 }
	var ps []pair
	err := a.DB.Rows(ctx, "SELECT issue_id, user_id FROM issue_assignees WHERE issue_id IN (?) ORDER BY user_id", []any{ids}, func(scan func(...any) error) error {
		var p pair
		err := scan(&p.i, &p.u)
		ps = append(ps, p)
		return err
	})
	for _, p := range ps {
		out[p.i] = append(out[p.i], a.UserByID(ctx, p.u))
	}
	return out, err
}

// ChangeAssignees adds, removes or replaces assignees.
func (a *Service) ChangeAssignees(ctx context.Context, r *Repo, i *Issue, logins []string, how string) error {
	if err := a.Need(ctx, r, Triage, issuePerm(i)); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := a.changeAssignees(ctx, r, i, logins, how, a.actor(ctx)); err != nil {
			return err
		}
		a.touch(ctx, i)
		return nil
	})
}

func (a *Service) changeAssignees(ctx context.Context, r *Repo, i *Issue, logins []string, how string, who *User) error {
	for k, l := range logins {
		if l == "@me" {
			logins[k] = who.Login
		}
	}
	us, err := a.UsersByLogin(ctx, logins)
	if err != nil {
		return err
	}
	cur, _ := a.Assignees(ctx, i.ID)
	has := func(id int64) bool {
		return slices.ContainsFunc(cur[i.ID], func(u *User) bool { return u.ID == id })
	}
	note := func(u *User, on bool) {
		ev := map[bool]string{true: "assigned", false: "unassigned"}[on]
		a.addEvent(ctx, i, who, ev, "", map[string]any{"assignee": u.ID})
		a.emitIssue(ctx, r, i, ev, who, func(e *Event) { e.User = u })
	}
	for _, u := range us {
		switch {
		case how == "remove" && has(u.ID):
			a.DB.Exec(ctx, "DELETE FROM issue_assignees WHERE issue_id=? AND user_id=?", i.ID, u.ID)
			note(u, false)
		case how != "remove" && !has(u.ID):
			if !a.CanBeAssigned(ctx, r, u) {
				if how == "set" {
					return Invalid("Issue", "assignees", "invalid", "%s can't be assigned here.", u.Login)
				}
				continue
			}
			a.DB.Exec(ctx, "INSERT INTO issue_assignees (issue_id,user_id) VALUES (?,?)", i.ID, u.ID)
			a.Subscribe(ctx, u.ID, "issue", i.ID, "assign")
			note(u, true)
		}
	}
	if how == "set" {
		for _, u := range cur[i.ID] {
			if !slices.ContainsFunc(us, func(x *User) bool { return x.ID == u.ID }) {
				a.DB.Exec(ctx, "DELETE FROM issue_assignees WHERE issue_id=? AND user_id=?", i.ID, u.ID)
				note(u, false)
			}
		}
	}
	return nil
}

// Milestones.

// Milestone finds a milestone by number.
func (a *Service) Milestone(ctx context.Context, repoID, number int64) (*Milestone, error) {
	m, err := db.One[Milestone](ctx, a.DB, "WHERE t.repo_id=? AND t.number=?", repoID, number)
	return m, notFound(err)
}

// Milestones lists milestones. state may be open, closed or all.
func (a *Service) Milestones(ctx context.Context, repoID int64, state string) ([]*Milestone, error) {
	if state == "all" {
		return db.Many[Milestone](ctx, a.DB, "WHERE t.repo_id=? ORDER BY CASE WHEN t.due_on=0 THEN 1 ELSE 0 END, t.due_on, t.number", repoID)
	}
	return db.Many[Milestone](ctx, a.DB, "WHERE t.repo_id=? AND t.state=? ORDER BY CASE WHEN t.due_on=0 THEN 1 ELSE 0 END, t.due_on, t.number", repoID, state)
}

// SaveMilestone creates or changes a milestone.
func (a *Service) SaveMilestone(ctx context.Context, r *Repo, m *Milestone) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	if m.Title = strings.TrimSpace(m.Title); m.Title == "" {
		return Invalid("Milestone", "title", "missing_field", "A milestone needs a title.")
	}
	if err := fits("Milestone", fit{"title", m.Title, 255}, fit{"description", m.Desc, maxBody}); err != nil {
		return err
	}
	if a.DB.Has(ctx, "SELECT 1 FROM milestones WHERE repo_id=? AND LOWER(title)=? AND id<>?", r.ID, lower(m.Title), m.ID) {
		return Invalid("Milestone", "title", "already_exists", "There is already a milestone with that title.")
	}
	if m.State == "" {
		m.State = "open"
	}
	if m.State != "open" && m.State != "closed" {
		return Invalid("Milestone", "state", "invalid", "state must be open or closed")
	}
	m.UpdatedAt = db.Now()
	act := "edited"
	if m.State == "closed" && m.ClosedAt == 0 {
		m.ClosedAt, act = db.Now(), "closed"
	} else if m.State == "open" && m.ClosedAt != 0 {
		m.ClosedAt, act = 0, "opened"
	}
	if m.ID != 0 {
		a.Emit(ctx, &Event{Name: "milestone", Action: act, Repo: r, Milestone: m, Sender: a.actor(ctx)})
		return db.Save(ctx, a.DB, m)
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		n, err := a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM milestones WHERE repo_id=?", r.ID)
		if err != nil {
			return err
		}
		m.RepoID, m.Number, m.CreatorID, m.CreatedAt = r.ID, n, a.actor(ctx).ID, db.Now()
		a.Emit(ctx, &Event{Name: "milestone", Action: "created", Repo: r, Milestone: m, Sender: a.actor(ctx)})
		return db.Insert(ctx, a.DB, m)
	})
}

// DeleteMilestone removes a milestone. Its issues stay.
func (a *Service) DeleteMilestone(ctx context.Context, r *Repo, m *Milestone) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	a.DB.Exec(ctx, "UPDATE issues SET milestone_id=0 WHERE milestone_id=?", m.ID)
	a.Emit(ctx, &Event{Name: "milestone", Action: "deleted", Repo: r, Milestone: m, Sender: a.actor(ctx)})
	_, err := a.DB.Exec(ctx, "DELETE FROM milestones WHERE id=?", m.ID)
	return err
}

func (a *Service) countMilestone(ctx context.Context, id int64) {
	if id != 0 {
		a.DB.Exec(ctx, "UPDATE milestones SET open_issues=(SELECT COUNT(*) FROM issues WHERE milestone_id=milestones.id AND state='open'), closed_issues=(SELECT COUNT(*) FROM issues WHERE milestone_id=milestones.id AND state='closed') WHERE id=?", id)
	}
}

// SetMilestone puts an issue into a milestone. 0 takes it out.
func (a *Service) SetMilestone(ctx context.Context, r *Repo, i *Issue, number int64) error {
	if err := a.Need(ctx, r, Triage, issuePerm(i)); err != nil {
		return err
	}
	return a.changeMilestone(ctx, r, i, number, a.actor(ctx))
}

func (a *Service) changeMilestone(ctx context.Context, r *Repo, i *Issue, number int64, who *User) error {
	var m *Milestone
	if number > 0 {
		var err error
		if m, err = a.Milestone(ctx, r.ID, number); err != nil {
			return Invalid("Issue", "milestone", "invalid", "There is no milestone %d.", number)
		}
		if m.ID == i.MilestoneID {
			return nil
		}
	}
	old := i.MilestoneID
	if old == 0 && m == nil {
		return nil
	}
	i.MilestoneID = 0
	if old != 0 {
		if o, err := db.ByID[Milestone](ctx, a.DB, old); err == nil {
			a.addEvent(ctx, i, who, "demilestoned", "", map[string]any{"milestone": o.Title})
			a.emitIssue(ctx, r, i, "demilestoned", who, func(e *Event) { e.Milestone = o })
		}
	}
	if m != nil {
		i.MilestoneID = m.ID
		a.addEvent(ctx, i, who, "milestoned", "", map[string]any{"milestone": m.Title})
		a.emitIssue(ctx, r, i, "milestoned", who, func(e *Event) { e.Milestone = m })
	}
	i.UpdatedAt = db.Now()
	err := db.Save(ctx, a.DB, i, "milestone_id", "updated_at")
	a.countMilestone(ctx, old)
	a.countMilestone(ctx, i.MilestoneID)
	return err
}

// Issue types and fields belong to the owner of the repositories.

// IssueTypes lists the types an owner defined.
func (a *Service) IssueTypes(ctx context.Context, ownerID int64) ([]*IssueType, error) {
	return db.Many[IssueType](ctx, a.DB, "WHERE t.owner_id=? ORDER BY t.id", ownerID)
}

// SetType gives an issue a type by name. Empty takes it away.
func (a *Service) SetType(ctx context.Context, r *Repo, i *Issue, name string) error {
	if err := a.Need(ctx, r, Triage, issuePerm(i)); err != nil {
		return err
	}
	return a.changeType(ctx, r, i, name, a.actor(ctx))
}

func (a *Service) changeType(ctx context.Context, r *Repo, i *Issue, name string, who *User) error {
	var id int64
	if name != "" {
		t, err := db.One[IssueType](ctx, a.DB, "WHERE t.owner_id=? AND LOWER(t.name)=? AND t.enabled=1", r.OwnerID, lower(name))
		if err != nil {
			return Invalid("Issue", "type", "invalid", "There is no issue type %q.", name)
		}
		id = t.ID
	}
	if id == i.TypeID {
		return nil
	}
	i.TypeID = id
	ev := map[bool]string{true: "typed", false: "untyped"}[id != 0]
	a.addEvent(ctx, i, who, map[bool]string{true: "issue_type_added", false: "issue_type_removed"}[id != 0], "", map[string]any{"name": name})
	a.emitIssue(ctx, r, i, ev, who, nil)
	return db.Save(ctx, a.DB, i, "type_id")
}

// Sub-issues and links between issues.

// needBoth checks that the viewer manages one issue and can see the other.
func (a *Service) needBoth(ctx context.Context, manage, see *Issue) error {
	r, err := a.RepoByID(ctx, manage.RepoID)
	if err != nil {
		return err
	}
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	if see.RepoID == manage.RepoID {
		return nil
	}
	if r, err = a.RepoByID(ctx, see.RepoID); err != nil {
		return err
	}
	return a.Need(ctx, r, Read, "issues")
}

// AddSubIssue puts an issue below another.
func (a *Service) AddSubIssue(ctx context.Context, parent, child *Issue, replace bool) error {
	if parent.ID == child.ID {
		return Bad(422, "An issue can't be its own sub-issue.")
	}
	if err := a.needBoth(ctx, parent, child); err != nil {
		return err
	}
	if child.ParentID == parent.ID {
		return Bad(422, "Issue may not contain duplicate sub-issues")
	}
	if child.ParentID != 0 && !replace {
		return Bad(422, "Sub issue may only have one parent")
	}
	depth := 0
	for p := parent; p.ParentID != 0; depth++ {
		if p.ParentID == child.ID || depth > 8 {
			return Bad(422, "That would make a circle, or go deeper than eight levels.")
		}
		q, err := db.ByID[Issue](ctx, a.DB, p.ParentID)
		if err != nil {
			break
		}
		p = q
	}
	if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM issues WHERE parent_id=?", parent.ID); n >= 100 {
		return Bad(422, "An issue can have 100 sub-issues.")
	}
	pos, _ := a.DB.Int(ctx, "SELECT COALESCE(MAX(position),0)+1 FROM issues WHERE parent_id=?", parent.ID)
	child.ParentID, child.Position = parent.ID, pos
	who := a.actor(ctx)
	a.addEvent(ctx, parent, who, "sub_issue_added", "", map[string]any{"issue": child.ID})
	a.addEvent(ctx, child, who, "parent_issue_added", "", map[string]any{"issue": parent.ID})
	return db.Save(ctx, a.DB, child, "parent_id", "position")
}

// RemoveSubIssue takes an issue out from below its parent.
func (a *Service) RemoveSubIssue(ctx context.Context, parent, child *Issue) error {
	if child.ParentID != parent.ID {
		return ErrNotFound
	}
	if err := a.needBoth(ctx, parent, child); err != nil {
		return err
	}
	child.ParentID, child.Position = 0, 0
	who := a.actor(ctx)
	a.addEvent(ctx, parent, who, "sub_issue_removed", "", map[string]any{"issue": child.ID})
	a.addEvent(ctx, child, who, "parent_issue_removed", "", map[string]any{"issue": parent.ID})
	return db.Save(ctx, a.DB, child, "parent_id", "position")
}

// SubIssues lists the issues below one.
func (a *Service) SubIssues(ctx context.Context, id int64) ([]*Issue, error) {
	return db.Many[Issue](ctx, a.DB, "WHERE t.parent_id=? ORDER BY t.position, t.id", id)
}

// MoveSubIssue changes the order below a parent. after and before are issue
// IDs, and one of them is 0.
func (a *Service) MoveSubIssue(ctx context.Context, parent, child *Issue, after, before int64) error {
	l, err := a.SubIssues(ctx, parent.ID)
	if err != nil {
		return err
	}
	l = slices.DeleteFunc(l, func(i *Issue) bool { return i.ID == child.ID })
	if err := a.needBoth(ctx, parent, child); err != nil {
		return err
	}
	at := slices.IndexFunc(l, func(i *Issue) bool { return i.ID == after || i.ID == before })
	if at < 0 || child.ParentID != parent.ID {
		return ErrNotFound
	}
	if after != 0 {
		at++
	}
	for n, i := range slices.Insert(l, at, child) {
		if _, err := a.DB.Exec(ctx, "UPDATE issues SET position=? WHERE id=?", n+1, i.ID); err != nil {
			return err
		}
	}
	return nil
}

// Link connects two issues. The kind blocks means that from blocks to, and
// relates_to has no direction.
func (a *Service) Link(ctx context.Context, kind string, from, to *Issue, on bool) error {
	if from.ID == to.ID {
		return Bad(422, "An issue can't be linked to itself.")
	}
	if err := a.needBoth(ctx, to, from); err != nil {
		return err
	}
	who := a.actor(ctx)
	if !on {
		n, err := a.DB.Exec(ctx, "DELETE FROM issue_links WHERE kind=? AND from_id=? AND to_id=?", kind, from.ID, to.ID)
		if err == nil && n == 0 && kind != "blocks" {
			n, err = a.DB.Exec(ctx, "DELETE FROM issue_links WHERE kind=? AND from_id=? AND to_id=?", kind, to.ID, from.ID)
		}
		if err == nil && n == 0 {
			return ErrNotFound
		}
		if kind == "blocks" {
			a.addEvent(ctx, to, who, "blocked_by_removed", "", map[string]any{"issue": from.ID})
			a.addEvent(ctx, from, who, "blocking_removed", "", map[string]any{"issue": to.ID})
		}
		return err
	}
	if a.DB.Has(ctx, "SELECT 1 FROM issue_links WHERE kind=? AND from_id=? AND to_id=?", kind, to.ID, from.ID) {
		if kind == "blocks" {
			return Bad(422, "These two issues would block each other.")
		}
		return Bad(422, "These issues are already linked.")
	}
	n, err := a.DB.Exec(ctx, "INSERT INTO issue_links (kind,from_id,to_id,created_at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING", kind, from.ID, to.ID, db.Now())
	if err == nil && n == 0 {
		return Bad(422, "These issues are already linked.")
	}
	if kind == "blocks" {
		a.addEvent(ctx, to, who, "blocked_by_added", "", map[string]any{"issue": from.ID})
		a.addEvent(ctx, from, who, "blocking_added", "", map[string]any{"issue": to.ID})
	}
	return err
}

// Linked lists issues linked to one. For blocks, side "from" gives the
// blockers and "to" the blocked ones. Issues the viewer can't see are left
// out.
func (a *Service) Linked(ctx context.Context, kind, side string, id int64) ([]*Issue, error) {
	q := "WHERE t.id IN (SELECT from_id FROM issue_links WHERE kind=? AND to_id=?)"
	if side == "to" {
		q = "WHERE t.id IN (SELECT to_id FROM issue_links WHERE kind=? AND from_id=?)"
	}
	args := []any{kind, id}
	if side == "both" {
		q = "WHERE t.id IN (SELECT from_id FROM issue_links WHERE kind=? AND to_id=? UNION SELECT to_id FROM issue_links WHERE kind=? AND from_id=?)"
		args = append(args, kind, id)
	}
	l, err := db.Many[Issue](ctx, a.DB, q+" ORDER BY t.id", args...)
	return slices.DeleteFunc(l, func(i *Issue) bool {
		r, err := a.RepoByID(ctx, i.RepoID)
		return err != nil || a.Need(ctx, r, Read, "issues") != nil
	}), err
}

// crossRefs notes on other issues that this one mentions them, and subscribes
// people who are called.
func (a *Service) crossRefs(ctx context.Context, r *Repo, i *Issue, text string, who *User, at int64) {
	for _, ref := range FindRefs(text) {
		t := r
		if ref.Owner != "" {
			x, err := a.FindRepo(ctx, ref.Owner, ref.Repo)
			if err != nil || a.Role(ctx, From(ctx), x) < Read {
				continue
			}
			t = x
		}
		o, err := a.IssueByNumber(ctx, t, ref.Number)
		if err != nil || o.ID == i.ID {
			continue
		}
		if a.DB.Has(ctx, "SELECT 1 FROM issue_events WHERE issue_id=? AND event='cross-referenced' AND data LIKE ?", o.ID, fmt.Sprintf(`%%"source":%d}%%`, i.ID)) {
			continue
		}
		e := a.addEvent(ctx, o, who, "cross-referenced", "", map[string]any{"closes": ref.Closes && i.IsPull, "source": i.ID})
		if at != 0 {
			a.DB.Exec(ctx, "UPDATE issue_events SET created_at=? WHERE id=?", at, e.ID)
		}
	}
}

// ClosingIssues lists the issues that a pull request will close.
func (a *Service) ClosingIssues(ctx context.Context, r *Repo, i *Issue, more ...string) []*Issue {
	var out []*Issue
	for _, ref := range FindRefs(strings.Join(append([]string{i.Title, i.Body}, more...), "\n")) {
		if !ref.Closes {
			continue
		}
		t := r
		if ref.Owner != "" {
			x, err := a.FindRepo(ctx, ref.Owner, ref.Repo)
			if err != nil || a.Role(ctx, From(ctx), x) < Read {
				continue
			}
			t = x
		}
		if o, err := a.IssueByNumber(ctx, t, ref.Number); err == nil && !o.IsPull {
			out = append(out, o)
		}
	}
	return out
}

// TransferIssue moves an issue to another repository of the same owner.
func (a *Service) TransferIssue(ctx context.Context, r *Repo, i *Issue, to *Repo) error {
	if err := a.Need(ctx, r, Write, "issues"); err != nil {
		return err
	}
	if err := a.Need(ctx, to, Write, "issues"); err != nil {
		return err
	}
	if i.IsPull || r.OwnerID != to.OwnerID || r.ID == to.ID {
		return Bad(422, "Issues move only between repositories of the same owner, and pull requests don't move.")
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		old := i.Number
		n, err := a.nextNumber(ctx, to.ID)
		if err != nil {
			return err
		}
		var names []string
		if l, err := a.IssueLabels(ctx, i.ID); err == nil {
			for _, x := range l[i.ID] {
				if _, err := a.Label(ctx, to.ID, x.Name); err == nil {
					names = append(names, x.Name)
				}
			}
		}
		a.DB.Exec(ctx, "DELETE FROM issue_labels WHERE issue_id=?", i.ID)
		ms := i.MilestoneID
		i.RepoID, i.Number, i.MilestoneID = to.ID, n, 0
		if err := db.Save(ctx, a.DB, i, "repo_id", "number", "milestone_id"); err != nil {
			return err
		}
		a.countMilestone(ctx, ms)
		a.DB.Exec(ctx, "UPDATE comments SET repo_id=? WHERE kind='issue' AND subject_id=?", to.ID, i.ID)
		a.DB.Exec(ctx, "UPDATE issue_events SET repo_id=? WHERE issue_id=?", to.ID, i.ID)
		a.DB.Exec(ctx, "INSERT INTO redirects (kind,name,target_id) VALUES ('issue',?,?) ON CONFLICT (kind,name) DO UPDATE SET target_id=excluded.target_id", fmt.Sprintf("%d#%d", r.ID, old), i.ID)
		for _, x := range names {
			if l, err := a.Label(ctx, to.ID, x); err == nil {
				a.DB.Exec(ctx, "INSERT INTO issue_labels (issue_id,label_id) VALUES (?,?)", i.ID, l.ID)
			}
		}
		a.addEvent(ctx, i, a.actor(ctx), "transferred", "", map[string]any{"from": r.Full()})
		a.recount(ctx, r, "open_issues")
		a.recount(ctx, to, "open_issues")
		a.Emit(ctx, &Event{Name: "issues", Action: "transferred", Repo: r, Issue: i, Sender: a.actor(ctx)})
		return nil
	})
}

// DeleteIssue removes an issue for good.
func (a *Service) DeleteIssue(ctx context.Context, r *Repo, i *Issue) error {
	if err := a.Need(ctx, r, Admin, "issues"); err != nil {
		return err
	}
	if i.IsPull {
		return Bad(422, "Pull requests can't be deleted.")
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := a.dropIssue(ctx, i); err != nil {
			return err
		}
		a.recount(ctx, r, "open_issues")
		a.countMilestone(ctx, i.MilestoneID)
		a.Emit(ctx, &Event{Name: "issues", Action: "deleted", Repo: r, Issue: i, Sender: a.actor(ctx)})
		return nil
	})
}

// dropIssue removes the rows of an issue.
func (a *Service) dropIssue(ctx context.Context, i *Issue) error {
	for _, q := range []string{"DELETE FROM comments WHERE kind='issue' AND subject_id=?", "DELETE FROM issue_events WHERE issue_id=?", "DELETE FROM issue_labels WHERE issue_id=?", "DELETE FROM issue_assignees WHERE issue_id=?",
		"DELETE FROM project_items WHERE issue_id=?", "DELETE FROM issue_field_values WHERE issue_id=?", "DELETE FROM notifications WHERE kind='Issue' AND subject_id=?", "UPDATE issues SET parent_id=0 WHERE parent_id=?", "DELETE FROM issues WHERE id=?"} {
		if _, err := a.DB.Exec(ctx, q, i.ID); err != nil {
			return err
		}
	}
	return nil
}

// Comments.

// AddComment comments on an issue or pull request.
func (a *Service) AddComment(ctx context.Context, r *Repo, i *Issue, body string) (*Comment, error) {
	return a.addComment(ctx, r, i, &Comment{Body: body}, false)
}

func (a *Service) addComment(ctx context.Context, r *Repo, i *Issue, c *Comment, quiet bool) (*Comment, error) {
	if !quiet {
		if err := a.mayTalk(ctx, r, i); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(c.Body) == "" {
		return nil, Invalid("IssueComment", "body", "missing_field", "Body can't be blank")
	}
	if len(c.Body) > 262144 {
		return nil, Invalid("IssueComment", "body", "too_long", "The comment is too long.")
	}
	who := a.actor(ctx)
	c.Kind, c.RepoID, c.SubjectID = OnIssue, r.ID, i.ID
	if c.AuthorID == 0 {
		c.AuthorID = who.ID
	} else {
		who = a.UserByID(ctx, c.AuthorID)
	}
	if c.CreatedAt == 0 {
		c.CreatedAt = db.Now()
	}
	c.UpdatedAt = c.CreatedAt
	if app := From(ctx).App; app != nil && app.Kind == AppInstallable {
		c.AppID = app.ID
	}
	return c, a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a.DB, c); err != nil {
			return err
		}
		a.DB.Exec(ctx, "UPDATE issues SET comments=comments+1, updated_at=? WHERE id=?", c.CreatedAt, i.ID)
		i.Comments++
		i.UpdatedAt = c.CreatedAt
		if quiet {
			return nil
		}
		a.Subscribe(ctx, who.ID, "issue", i.ID, "comment")
		a.crossRefs(ctx, r, i, c.Body, who, 0)
		a.Emit(ctx, &Event{Name: "issue_comment", Action: "created", Repo: r, Issue: i, Comment: c, Sender: who})
		return nil
	})
}

// CommentByID loads a comment of any kind, with a check that the viewer may
// see it.
func (a *Service) CommentByID(ctx context.Context, id int64, kind string) (*Comment, *Repo, error) {
	c, err := db.ByID[Comment](ctx, a.DB, id)
	if err != nil || (kind != "" && c.Kind != kind) || c.Pending && !From(ctx).Is(c.AuthorID) {
		return nil, nil, ErrNotFound
	}
	if c.RepoID == 0 {
		return c, nil, nil
	}
	r, err := a.RepoByID(ctx, c.RepoID)
	if err != nil {
		return nil, nil, err
	}
	return c, r, a.Need(ctx, r, Read, "metadata")
}

func (a *Service) commentEvent(ctx context.Context, r *Repo, c *Comment, action string, extra map[string]any) {
	e := &Event{Action: action, Repo: r, Comment: c, Sender: a.actor(ctx), Extra: extra}
	switch c.Kind {
	case OnIssue:
		e.Name = "issue_comment"
	case OnReview:
		e.Name = "pull_request_review_comment"
	case OnCommit:
		return
	case OnDiscussion:
		e.Name = "discussion_comment"
		e.Discussion, _ = db.ByID[Discussion](ctx, a.DB, c.SubjectID)
	default:
		return
	}
	if c.Kind == OnIssue || c.Kind == OnReview {
		i, err := db.ByID[Issue](ctx, a.DB, c.SubjectID)
		if err != nil {
			return
		}
		e.Issue = i
		if i.IsPull {
			e.Pull, _ = a.PullOf(ctx, i)
		}
	}
	a.Emit(ctx, e)
}

func (a *Service) needComment(ctx context.Context, r *Repo, c *Comment) error {
	v := From(ctx)
	if v.Is(c.AuthorID) || v.App != nil && c.AppID == v.App.ID {
		if r != nil {
			return a.Need(ctx, r, Read, "metadata")
		}
		return nil
	}
	if r == nil {
		if v.User == nil {
			return ErrLogin
		}
		return ErrForbidden
	}
	return a.Need(ctx, r, Write, map[string]string{OnIssue: "issues", OnReview: "pull_requests", OnCommit: "contents", OnDiscussion: "discussions"}[c.Kind])
}

// EditComment changes the text of a comment.
func (a *Service) EditComment(ctx context.Context, r *Repo, c *Comment, body string) error {
	if err := a.needComment(ctx, r, c); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return Invalid("IssueComment", "body", "missing_field", "Body can't be blank")
	}
	if body == c.Body {
		return nil
	}
	was := c.Body
	db.Insert(ctx, a.DB, &Edit{Kind: "comment", SubjectID: c.ID, EditorID: a.actor(ctx).ID, Before: was, CreatedAt: db.Now()})
	c.Body, c.EditedAt, c.UpdatedAt = body, db.Now(), db.Now()
	if err := db.Save(ctx, a.DB, c, "body", "edited_at", "updated_at"); err != nil {
		return err
	}
	a.commentEvent(ctx, r, c, "edited", map[string]any{"changes": map[string]any{"body": map[string]any{"from": was}}})
	return nil
}

// DeleteComment removes a comment.
func (a *Service) DeleteComment(ctx context.Context, r *Repo, c *Comment) error {
	if err := a.needComment(ctx, r, c); err != nil {
		// Whoever has a snippet also says what stands below it.
		if c.Kind != OnSnippet || !a.DB.Has(ctx, "SELECT 1 FROM snippets WHERE id=? AND owner_id=?", c.SubjectID, From(ctx).ID()) {
			return err
		}
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.commentEvent(ctx, r, c, "deleted", nil)
		a.DB.Exec(ctx, "DELETE FROM reactions WHERE kind='comment' AND subject_id=?", c.ID)
		if _, err := a.DB.Exec(ctx, "DELETE FROM comments WHERE id=?", c.ID); err != nil {
			return err
		}
		switch c.Kind {
		case OnIssue:
			a.DB.Exec(ctx, "UPDATE issues SET comments=comments-1 WHERE id=? AND comments>0", c.SubjectID)
		case OnReview:
			a.DB.Exec(ctx, "DELETE FROM threads WHERE id=? AND NOT EXISTS (SELECT 1 FROM comments WHERE thread_id=threads.id)", c.ThreadID)
		case OnDiscussion:
			a.DB.Exec(ctx, "UPDATE discussions SET comments=comments-1 WHERE id=? AND comments>0", c.SubjectID)
			a.DB.Exec(ctx, "UPDATE discussions SET answer_id=0 WHERE answer_id=?", c.ID)
		case OnSnippet:
			a.DB.Exec(ctx, "UPDATE snippets SET comments=comments-1 WHERE id=? AND comments>0", c.SubjectID)
		}
		return nil
	})
}

// HideComment folds a comment away with a reason, or shows it again.
func (a *Service) HideComment(ctx context.Context, r *Repo, c *Comment, reason string) error {
	if err := a.needComment(ctx, r, c); err != nil {
		return err
	}
	c.Hidden = reason
	return db.Save(ctx, a.DB, c, "hidden")
}

// PinComment shows a comment below the description.
func (a *Service) PinComment(ctx context.Context, r *Repo, c *Comment, on bool) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	if on {
		a.DB.Exec(ctx, "UPDATE comments SET pinned=0 WHERE kind=? AND subject_id=?", c.Kind, c.SubjectID)
	}
	c.Pinned = on
	return db.Save(ctx, a.DB, c, "pinned")
}

// IssueComments lists the comments of an issue.
func (a *Service) IssueComments(ctx context.Context, i *Issue, since int64) ([]*Comment, error) {
	return db.Many[Comment](ctx, a.DB, "WHERE t.kind='issue' AND t.subject_id=? AND t.updated_at>=? ORDER BY t.created_at, t.id", i.ID, since)
}

// Reactions.

// React adds or removes a reaction of the viewer. kind is issue, comment,
// discussion, release or review.
func (a *Service) React(ctx context.Context, r *Repo, kind string, id int64, content string, on bool) (*Reaction, bool, error) {
	u, err := NeedUser(ctx)
	if err != nil {
		return nil, false, err
	}
	if !slices.Contains(ReactionNames, content) {
		return nil, false, Invalid("Reaction", "content", "invalid", "content must be one of %s", strings.Join(ReactionNames, ", "))
	}
	if r != nil {
		if err := a.Need(ctx, r, Read, "metadata"); err != nil {
			return nil, false, err
		}
		if r.Archived {
			return nil, false, Forbid("Repository was archived so is read-only.")
		}
	}
	x, err := db.One[Reaction](ctx, a.DB, "WHERE t.kind=? AND t.subject_id=? AND t.user_id=? AND t.content=?", kind, id, u.ID, content)
	if err == nil {
		if !on {
			_, err = a.DB.Exec(ctx, "DELETE FROM reactions WHERE id=?", x.ID)
		}
		return x, false, err
	}
	if !on {
		return nil, false, ErrNotFound
	}
	x = &Reaction{Kind: kind, SubjectID: id, UserID: u.ID, Content: content, CreatedAt: db.Now()}
	return x, true, db.Insert(ctx, a.DB, x)
}

// ReactionCount says how often a reaction was given.
type ReactionCount struct {
	Content string
	Count   int64
	Mine    bool
}

// ReactionCounts sums up reactions for many subjects at once.
func (a *Service) ReactionCounts(ctx context.Context, kind string, ids ...int64) (map[int64][]ReactionCount, error) {
	raw := map[int64]map[string]*ReactionCount{}
	me := From(ctx).ID()
	err := a.DB.Rows(ctx, "SELECT subject_id, content, COUNT(*), MAX(CASE WHEN user_id=? THEN 1 ELSE 0 END) FROM reactions WHERE kind=? AND subject_id IN (?) GROUP BY subject_id, content", []any{me, kind, ids}, func(scan func(...any) error) error {
		var id, mine int64
		var c ReactionCount
		if err := scan(&id, &c.Content, &c.Count, &mine); err != nil {
			return err
		}
		c.Mine = mine == 1
		if raw[id] == nil {
			raw[id] = map[string]*ReactionCount{}
		}
		raw[id][c.Content] = &c
		return nil
	})
	out := map[int64][]ReactionCount{}
	for id, m := range raw {
		for _, n := range ReactionNames {
			if m[n] != nil {
				out[id] = append(out[id], *m[n])
			}
		}
	}
	return out, err
}

// IssueFilter picks issues for a list.
type IssueFilter struct {
	Repo      int64
	Pull      *bool
	State     string // open, closed, merged, all
	Author    int64
	Assignee  int64 // -1 is nobody, -2 is anyone
	Mentioned int64
	Involves  int64
	ReviewBy  int64 // review requested from
	Reviewed  int64
	Labels    []string
	NoLabel   []string
	Milestone string // number, title, * or none
	Type      string
	Since     int64
	Text      string
	InTitle   bool
	Draft     *bool
	Head      string
	Base      string
	Review    string // none, approved, changes_requested, required
	No        []string
	Reason    string
	Parent    int64
	Where     string
	Args      []any
	Sort      string // created, updated, comments, reactions
	Asc       bool
	Page, Per int
	All       bool // skip the check for visible repositories, done by the caller
}

func (a *Service) issueQuery(ctx context.Context, f IssueFilter) (string, []any) {
	q, args := "WHERE 1=1", []any{}
	add := func(s string, x ...any) { q += " AND " + s; args = append(args, x...) }
	if f.Repo != 0 {
		add("t.repo_id=?", f.Repo)
	} else if !f.All {
		vis, va := a.VisibleRepos(ctx)
		add("t.repo_id IN (SELECT t.id FROM repos t WHERE "+vis+")", va...)
	}
	if f.Pull != nil {
		add("t.pull=?", *f.Pull)
	}
	switch f.State {
	case "open", "":
		add("t.state='open'")
	case "closed":
		add("t.state='closed'")
	case "merged":
		add("t.id IN (SELECT issue_id FROM pulls WHERE merged_at>0)")
	case "unmerged":
		add("t.id IN (SELECT issue_id FROM pulls WHERE merged_at=0)")
	}
	if f.Author != 0 {
		add("t.author_id=?", f.Author)
	}
	switch f.Assignee {
	case 0:
	case -1:
		add("NOT EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id=t.id)")
	case -2:
		add("EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id=t.id)")
	default:
		add("EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id=t.id AND x.user_id=?)", f.Assignee)
	}
	if f.Mentioned != 0 {
		add("EXISTS (SELECT 1 FROM subscriptions s WHERE s.kind='issue' AND s.subject_id=t.id AND s.user_id=? AND s.reason='mention')", f.Mentioned)
	}
	if f.Involves != 0 {
		add("(t.author_id=? OR EXISTS (SELECT 1 FROM subscriptions s WHERE s.kind='issue' AND s.subject_id=t.id AND s.user_id=?) OR EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id=t.id AND x.user_id=?))", f.Involves, f.Involves, f.Involves)
	}
	if f.ReviewBy != 0 {
		add("EXISTS (SELECT 1 FROM review_requests rr WHERE rr.issue_id=t.id AND (rr.user_id=? OR rr.team_id IN (SELECT team_id FROM team_members WHERE user_id=?)))", f.ReviewBy, f.ReviewBy)
	}
	if f.Reviewed != 0 {
		add("EXISTS (SELECT 1 FROM reviews rv WHERE rv.issue_id=t.id AND rv.author_id=? AND rv.state<>'PENDING')", f.Reviewed)
	}
	for _, l := range f.Labels {
		var any []string
		for _, x := range strings.Split(l, "\x00") { // several names mean any of them
			any = append(any, lower(x))
		}
		add("EXISTS (SELECT 1 FROM issue_labels il JOIN labels lb ON lb.id=il.label_id WHERE il.issue_id=t.id AND lb.lower_name IN (?))", any)
	}
	for _, l := range f.NoLabel {
		add("NOT EXISTS (SELECT 1 FROM issue_labels il JOIN labels lb ON lb.id=il.label_id WHERE il.issue_id=t.id AND lb.lower_name=?)", lower(l))
	}
	switch f.Milestone {
	case "":
	case "none":
		add("t.milestone_id=0")
	case "*":
		add("t.milestone_id<>0")
	default:
		add("t.milestone_id IN (SELECT id FROM milestones WHERE LOWER(title)=? OR CAST(number AS TEXT)=?)", lower(f.Milestone), f.Milestone)
	}
	if f.Type != "" {
		add("t.type_id IN (SELECT id FROM issue_types WHERE LOWER(name)=?)", lower(f.Type))
	}
	if f.Since != 0 {
		add("t.updated_at>=?", f.Since)
	}
	if f.Reason != "" {
		add("t.reason=?", strings.ReplaceAll(f.Reason, " ", "_"))
	}
	if f.Parent != 0 {
		add("t.parent_id=?", f.Parent)
	}
	for _, w := range strings.Fields(f.Text) {
		p := "%" + likeEscape(lower(w)) + "%"
		if f.InTitle {
			add("LOWER(t.title) LIKE ?", p)
		} else {
			add("(LOWER(t.title) LIKE ? OR LOWER(t.body) LIKE ? OR EXISTS (SELECT 1 FROM comments c WHERE c.kind='issue' AND c.subject_id=t.id AND LOWER(c.body) LIKE ?))", p, p, p)
		}
	}
	for _, n := range f.No {
		switch n {
		case "label":
			add("NOT EXISTS (SELECT 1 FROM issue_labels il WHERE il.issue_id=t.id)")
		case "milestone":
			add("t.milestone_id=0")
		case "assignee":
			add("NOT EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id=t.id)")
		case "type":
			add("t.type_id=0")
		}
	}
	if f.Draft != nil {
		add("t.id IN (SELECT issue_id FROM pulls WHERE draft=?)", *f.Draft)
	}
	if f.Base != "" {
		add("t.id IN (SELECT issue_id FROM pulls WHERE base_ref=?)", f.Base)
	}
	if f.Head != "" {
		if o, ref, ok := strings.Cut(f.Head, ":"); ok {
			add("t.id IN (SELECT p.issue_id FROM pulls p JOIN users u ON u.id=p.head_owner_id WHERE p.head_ref=? AND u.lower_login=?)", ref, lower(o))
		} else {
			add("t.id IN (SELECT issue_id FROM pulls WHERE head_ref=?)", f.Head)
		}
	}
	switch f.Review {
	case "none":
		add("NOT EXISTS (SELECT 1 FROM reviews rv WHERE rv.issue_id=t.id AND rv.state<>'PENDING')")
	case "approved", "changes_requested":
		add("EXISTS (SELECT 1 FROM reviews rv WHERE rv.issue_id=t.id AND rv.state=?)", strings.ToUpper(f.Review))
	case "required":
		add("EXISTS (SELECT 1 FROM review_requests rr WHERE rr.issue_id=t.id)")
	}
	if f.Where != "" {
		add(f.Where, f.Args...)
	}
	return q, args
}

// Issues lists issues and pull requests, with the total.
func (a *Service) Issues(ctx context.Context, f IssueFilter) ([]*Issue, int, error) {
	q, args := a.issueQuery(ctx, f)
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM issues t "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	col := map[string]string{"updated": "t.updated_at", "comments": "t.comments", "reactions": "(SELECT COUNT(*) FROM reactions x WHERE x.kind='issue' AND x.subject_id=t.id)"}[f.Sort]
	if col == "" {
		col = "t.created_at"
	}
	dir := " DESC"
	if f.Asc {
		dir = ""
	}
	if f.Per <= 0 {
		f.Per = 30
	}
	l, err := db.Many[Issue](ctx, a.DB, q+" ORDER BY "+col+dir+", t.id"+dir+" LIMIT ? OFFSET ?", append(args, f.Per, max(f.Page-1, 0)*f.Per)...)
	return l, int(n), err
}

// CountIssues counts what Issues would list.
func (a *Service) CountIssues(ctx context.Context, f IssueFilter) int64 {
	q, args := a.issueQuery(ctx, f)
	n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM issues t "+q, args...)
	return n
}

// Association says how a person relates to a repository, as the API names it.
func (a *Service) Association(ctx context.Context, r *Repo, userID int64) string {
	if userID == r.OwnerID {
		return "OWNER"
	}
	if userID == 0 {
		return "NONE"
	}
	if a.IsMember(ctx, r.OwnerID, userID) {
		return "MEMBER"
	}
	if a.DB.Has(ctx, "SELECT 1 FROM collaborators WHERE repo_id=? AND user_id=?", r.ID, userID) {
		return "COLLABORATOR"
	}
	if a.DB.Has(ctx, "SELECT 1 FROM issues i JOIN pulls p ON p.issue_id=i.id WHERE i.repo_id=? AND i.author_id=? AND p.merged_at>0", r.ID, userID) {
		return "CONTRIBUTOR"
	}
	return "NONE"
}

// SetField stores the value of a typed field. nil removes it.
func (a *Service) SetField(ctx context.Context, r *Repo, i *Issue, f *IssueField, v any) error {
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return err
	}
	if v == nil {
		_, err := a.DB.Exec(ctx, "DELETE FROM issue_field_values WHERE issue_id=? AND field_id=?", i.ID, f.ID)
		return err
	}
	s := fmt.Sprint(v)
	switch f.DataType {
	case "number":
		var x float64
		if _, err := fmt.Sscan(s, &x); err != nil {
			return Invalid("IssueFieldValue", "value", "invalid", "%s has to be a number.", f.Name)
		}
	case "date":
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return Invalid("IssueFieldValue", "value", "invalid", "%s has to be a date like 2027-01-31.", f.Name)
		}
	case "single_select":
		if !slices.ContainsFunc(f.Options.V, func(o Option) bool { return strings.EqualFold(o.Name, s) }) {
			return Invalid("IssueFieldValue", "value", "invalid", "%s has no option %q.", f.Name, s)
		}
	}
	_, err := a.DB.Exec(ctx, "INSERT INTO issue_field_values (issue_id,field_id,value) VALUES (?,?,?) ON CONFLICT (issue_id,field_id) DO UPDATE SET value=excluded.value", i.ID, f.ID, s)
	return err
}
