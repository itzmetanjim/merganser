package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// ReviewRequests lists who was asked for a review.
func (a *Service) ReviewRequests(ctx context.Context, issueID int64) ([]*User, []*Team, error) {
	l, err := db.Many[ReviewRequest](ctx, a.DB, "WHERE t.issue_id=? ORDER BY t.created_at", issueID)
	if err != nil {
		return nil, nil, err
	}
	var us []*User
	var ts []*Team
	for _, q := range l {
		if q.UserID != 0 {
			us = append(us, a.UserByID(ctx, q.UserID))
		} else if t, err := db.ByID[Team](ctx, a.DB, q.TeamID); err == nil {
			ts = append(ts, t)
		}
	}
	return us, ts, nil
}

// RequestReviews asks people and teams for a review.
func (a *Service) RequestReviews(ctx context.Context, r *Repo, p *Pull, logins, teams []string) error {
	if err := a.needIssue(ctx, r, p.Issue, Triage, false); err != nil {
		if a.UserRole(ctx, From(ctx).User, r) < Read || !From(ctx).Is(p.Issue.AuthorID) {
			return err
		}
	}
	return a.requestReviews(ctx, r, p, logins, teams, a.actor(ctx))
}

func (a *Service) requestReviews(ctx context.Context, r *Repo, p *Pull, logins, teams []string, who *User) error {
	var us []*User
	var ts []*Team
	org := a.Owner(ctx, r)
	for _, n := range logins {
		n = strings.TrimPrefix(n, "@")
		if _, t, ok := strings.Cut(n, "/"); ok {
			teams = append(teams, t)
			continue
		}
		u, err := a.UserByLogin(ctx, n)
		if err == nil && u.Agent() && a.Reviewer != nil && a.Reviewer(ctx, r) == u.ID {
			// Asking an agent sends the code away and may cost money.
			if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
				return err
			}
			us = append(us, u)
			continue
		}
		if err != nil || a.UserRole(ctx, u, r) < Read {
			return Bad(422, "Reviews may only be requested from collaborators. One or more of the users or teams you specified is not a collaborator of the %s repository.", r.Full())
		}
		if u.ID == p.Issue.AuthorID {
			return Bad(422, "Review cannot be requested from pull request author.")
		}
		us = append(us, u)
	}
	for _, n := range teams {
		if !org.IsOrg() {
			return Bad(422, "Only organizations have teams.")
		}
		t, err := a.Team(ctx, org, n)
		if err != nil {
			return Bad(422, "There is no team %q.", n)
		}
		ts = append(ts, t)
	}
	for _, u := range us {
		a.askReview(ctx, r, p, u, nil, false, who)
	}
	for _, t := range ts {
		a.askReview(ctx, r, p, nil, t, false, who)
	}
	return nil
}

func (a *Service) askReview(ctx context.Context, r *Repo, p *Pull, u *User, t *Team, owner bool, who *User) {
	q := &ReviewRequest{IssueID: p.IssueID, Owner: owner, CreatedAt: db.Now()}
	data := map[string]any{}
	if u != nil {
		q.UserID, data["reviewer"] = u.ID, u.ID
	} else {
		q.TeamID, data["team"] = t.ID, t.ID
	}
	n, err := a.DB.Exec(ctx, "INSERT INTO review_requests (issue_id, user_id, team_id, owner, created_at) VALUES (?,?,?,?,?) ON CONFLICT DO NOTHING", q.IssueID, q.UserID, q.TeamID, q.Owner, q.CreatedAt)
	if err != nil || n == 0 {
		return
	}
	a.addEvent(ctx, p.Issue, who, "review_requested", "", data)
	a.Emit(ctx, &Event{Name: "pull_request", Action: "review_requested", Repo: r, Issue: p.Issue, Pull: p, Sender: who, User: u, Team: t})
}

// CancelReviews takes back requests for a review.
func (a *Service) CancelReviews(ctx context.Context, r *Repo, p *Pull, logins, teams []string) error {
	if err := a.needIssue(ctx, r, p.Issue, Triage, true); err != nil {
		return err
	}
	who := a.actor(ctx)
	us, ts, err := a.ReviewRequests(ctx, p.IssueID)
	if err != nil {
		return err
	}
	for _, u := range us {
		if slices.ContainsFunc(logins, func(s string) bool { return strings.EqualFold(s, u.Login) }) {
			a.DB.Exec(ctx, "DELETE FROM review_requests WHERE issue_id=? AND user_id=? AND team_id=0", p.IssueID, u.ID)
			a.addEvent(ctx, p.Issue, who, "review_request_removed", "", map[string]any{"reviewer": u.ID})
			a.Emit(ctx, &Event{Name: "pull_request", Action: "review_request_removed", Repo: r, Issue: p.Issue, Pull: p, Sender: who, User: u})
		}
	}
	for _, t := range ts {
		if slices.ContainsFunc(teams, func(s string) bool { return strings.EqualFold(s, t.Slug) }) {
			a.DB.Exec(ctx, "DELETE FROM review_requests WHERE issue_id=? AND team_id=?", p.IssueID, t.ID)
			a.addEvent(ctx, p.Issue, who, "review_request_removed", "", map[string]any{"team": t.ID})
			a.Emit(ctx, &Event{Name: "pull_request", Action: "review_request_removed", Repo: r, Issue: p.Issue, Pull: p, Sender: who, Team: t})
		}
	}
	return nil
}

// LineComment is a comment on a line of a diff.
type LineComment struct {
	Body      string
	Path      string
	Line      int64
	Side      string
	StartLine int64
	StartSide string
	Position  int64 // counted from the first hunk header, as old clients do
	File      bool  // on the whole file
	ReplyTo   int64
	CommitID  string
}

// NewReview is a request for a review.
type NewReview struct {
	Event    string // APPROVE, REQUEST_CHANGES, COMMENT, or empty to keep it pending
	Body     string
	CommitID string
	Comments []LineComment
}

// PendingReview gives the review that the viewer has not submitted yet.
func (a *Service) PendingReview(ctx context.Context, issueID int64) *Review {
	v, err := db.One[Review](ctx, a.DB, "WHERE t.issue_id=? AND t.author_id=? AND t.state='PENDING'", issueID, From(ctx).ID())
	if err != nil {
		return nil
	}
	return v
}

// Reviews lists the submitted reviews, and the viewer's own pending one.
func (a *Service) Reviews(ctx context.Context, issueID int64) ([]*Review, error) {
	return db.Many[Review](ctx, a.DB, "WHERE t.issue_id=? AND (t.state<>'PENDING' OR t.author_id=?) ORDER BY t.created_at, t.id", issueID, From(ctx).ID())
}

// Review finds one review of a pull request.
func (a *Service) Review(ctx context.Context, p *Pull, id int64) (*Review, error) {
	v, err := db.ByID[Review](ctx, a.DB, id)
	if err != nil || v.IssueID != p.IssueID || v.State == "PENDING" && !From(ctx).Is(v.AuthorID) {
		return nil, ErrNotFound
	}
	return v, nil
}

// CreateReview reviews a pull request.
func (a *Service) CreateReview(ctx context.Context, r *Repo, p *Pull, n NewReview) (*Review, error) {
	if err := a.mayTalk(ctx, r, p.Issue); err != nil {
		return nil, err
	}
	who := a.actor(ctx)
	if a.PendingReview(ctx, p.IssueID) != nil {
		return nil, Bad(422, "User can only have one pending review per pull request")
	}
	if n.CommitID == "" {
		n.CommitID = p.HeadID
	}
	v := &Review{RepoID: r.ID, IssueID: p.IssueID, AuthorID: who.ID, State: "PENDING", Body: n.Body, CommitID: n.CommitID, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return v, a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a.DB, v); err != nil {
			return err
		}
		for _, c := range n.Comments {
			if c.CommitID == "" {
				c.CommitID = n.CommitID
			}
			if _, err := a.lineComment(ctx, r, p, v, c); err != nil {
				return err
			}
		}
		if n.Event == "" {
			return nil
		}
		return a.submit(ctx, r, p, v, n.Event, n.Body)
	})
}

// SubmitReview publishes a pending review.
func (a *Service) SubmitReview(ctx context.Context, r *Repo, p *Pull, v *Review, event, body string) error {
	if v.State != "PENDING" || !From(ctx).Is(v.AuthorID) {
		return Bad(422, "Can not submit a review that isn't pending")
	}
	if err := a.mayTalk(ctx, r, p.Issue); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error { return a.submit(ctx, r, p, v, event, body) })
}

func (a *Service) submit(ctx context.Context, r *Repo, p *Pull, v *Review, event, body string) error {
	who := a.UserByID(ctx, v.AuthorID)
	state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[strings.ToUpper(event)]
	if state == "" {
		return Invalid("PullRequestReview", "event", "invalid", "event must be APPROVE, REQUEST_CHANGES or COMMENT")
	}
	if body != "" {
		v.Body = body
	}
	if state != "COMMENTED" {
		if v.AuthorID == p.Issue.AuthorID {
			return Bad(422, "Can not %s your own pull request", map[string]string{"APPROVED": "approve", "CHANGES_REQUESTED": "request changes on"}[state])
		}
		if t := From(ctx).Token; t != nil && t.Kind == TokenJob && !r.Settings.V.WorkflowReview {
			return Bad(422, "Workflows are not permitted to approve pull requests.")
		}
	}
	n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM comments WHERE review_id=?", v.ID)
	if state != "APPROVED" && strings.TrimSpace(v.Body) == "" && n == 0 {
		return Invalid("PullRequestReview", "body", "missing_field", "A review needs a text or comments.")
	}
	v.State, v.SubmittedAt, v.UpdatedAt = state, db.Now(), db.Now()
	if err := db.Save(ctx, a.DB, v); err != nil {
		return err
	}
	if _, err := a.DB.Exec(ctx, "UPDATE comments SET pending=0, created_at=?, updated_at=? WHERE review_id=? AND pending=1", v.SubmittedAt, v.SubmittedAt, v.ID); err != nil {
		return err
	}
	a.DB.Exec(ctx, "DELETE FROM review_requests WHERE issue_id=? AND user_id=?", p.IssueID, v.AuthorID)
	if state != "COMMENTED" {
		a.DB.Exec(ctx, "DELETE FROM review_requests WHERE issue_id=? AND team_id IN (SELECT team_id FROM team_members WHERE user_id=?)", p.IssueID, v.AuthorID)
	}
	a.addEvent(ctx, p.Issue, who, "reviewed", v.CommitID, map[string]any{"review": v.ID})
	a.touch(ctx, p.Issue)
	a.Subscribe(ctx, who.ID, "issue", p.IssueID, "comment")
	if !who.Agent() {
		a.crossRefs(ctx, r, p.Issue, v.Body, who, 0)
	}
	a.Emit(ctx, &Event{Name: "pull_request_review", Action: "submitted", Repo: r, Issue: p.Issue, Pull: p, Review: v, Sender: who})
	cs, _ := db.Many[Comment](ctx, a.DB, "WHERE t.review_id=? ORDER BY t.id", v.ID)
	for _, c := range cs {
		a.Emit(ctx, &Event{Name: "pull_request_review_comment", Action: "created", Repo: r, Issue: p.Issue, Pull: p, Comment: c, Review: v, Sender: who})
	}
	if state == "APPROVED" {
		db.After(ctx, func() { a.Advance(db.Detach(ctx), r, p.HeadID) })
	}
	return nil
}

// EditReview changes the text of a review.
func (a *Service) EditReview(ctx context.Context, r *Repo, p *Pull, v *Review, body string) error {
	if !From(ctx).Is(v.AuthorID) {
		if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
			return err
		}
	}
	was := v.Body
	v.Body, v.UpdatedAt = body, db.Now()
	if v.State != "PENDING" {
		db.Insert(ctx, a.DB, &Edit{Kind: "review", SubjectID: v.ID, EditorID: a.actor(ctx).ID, Before: was, CreatedAt: db.Now()})
		a.Emit(ctx, &Event{Name: "pull_request_review", Action: "edited", Repo: r, Issue: p.Issue, Pull: p, Review: v, Sender: a.actor(ctx), Extra: map[string]any{"changes": map[string]any{"body": map[string]any{"from": was}}}})
	}
	return db.Save(ctx, a.DB, v, "body", "updated_at")
}

// DiscardReview deletes a pending review with its comments.
func (a *Service) DiscardReview(ctx context.Context, v *Review) error {
	if v.State != "PENDING" {
		return Bad(422, "Can not delete a non-pending pull request review")
	}
	if !From(ctx).Is(v.AuthorID) {
		return ErrNotFound
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM comments WHERE review_id=?", v.ID)
		a.DB.Exec(ctx, "DELETE FROM threads WHERE issue_id=? AND NOT EXISTS (SELECT 1 FROM comments WHERE thread_id=threads.id)", v.IssueID)
		_, err := a.DB.Exec(ctx, "DELETE FROM reviews WHERE id=?", v.ID)
		return err
	})
}

// DismissReview takes the weight off a review.
func (a *Service) DismissReview(ctx context.Context, r *Repo, p *Pull, v *Review, msg string) error {
	if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
		return err
	}
	if v.State != "APPROVED" && v.State != "CHANGES_REQUESTED" {
		return Bad(422, "Can not dismiss a review that neither approves nor requests changes")
	}
	if strings.TrimSpace(msg) == "" {
		return Invalid("PullRequestReview", "message", "missing_field", "Say why the review is dismissed.")
	}
	who := a.actor(ctx)
	was := v.State
	v.State, v.DismissedBy, v.DismissMsg, v.UpdatedAt = "DISMISSED", who.ID, msg, db.Now()
	a.addEvent(ctx, p.Issue, who, "review_dismissed", "", map[string]any{"review": v.ID, "message": msg, "state": was})
	a.Emit(ctx, &Event{Name: "pull_request_review", Action: "dismissed", Repo: r, Issue: p.Issue, Pull: p, Review: v, Sender: who})
	return db.Save(ctx, a.DB, v)
}

// AddLineComment comments on a diff outside of a review. It is kept as a
// review of its own with one comment.
func (a *Service) AddLineComment(ctx context.Context, r *Repo, p *Pull, c LineComment) (*Comment, error) {
	if err := a.mayTalk(ctx, r, p.Issue); err != nil {
		return nil, err
	}
	who := a.actor(ctx)
	if c.CommitID == "" {
		c.CommitID = p.HeadID
	}
	var out *Comment
	err := a.DB.Tx(ctx, func(ctx context.Context) error {
		v := &Review{RepoID: r.ID, IssueID: p.IssueID, AuthorID: who.ID, State: "COMMENTED", CommitID: c.CommitID, CreatedAt: db.Now(), SubmittedAt: db.Now(), UpdatedAt: db.Now()}
		if err := db.Insert(ctx, a.DB, v); err != nil {
			return err
		}
		var err error
		if out, err = a.lineComment(ctx, r, p, v, c); err != nil {
			return err
		}
		if c.ReplyTo == 0 {
			a.addEvent(ctx, p.Issue, who, "reviewed", c.CommitID, map[string]any{"review": v.ID})
		}
		a.touch(ctx, p.Issue)
		a.Subscribe(ctx, who.ID, "issue", p.IssueID, "comment")
		a.crossRefs(ctx, r, p.Issue, c.Body, who, 0)
		a.Emit(ctx, &Event{Name: "pull_request_review_comment", Action: "created", Repo: r, Issue: p.Issue, Pull: p, Comment: out, Review: v, Sender: who})
		return nil
	})
	return out, err
}

// PendComment adds a comment to the viewer's pending review, starting one if
// needed.
func (a *Service) PendComment(ctx context.Context, r *Repo, p *Pull, c LineComment) (*Comment, error) {
	v := a.PendingReview(ctx, p.IssueID)
	if v == nil {
		var err error
		if v, err = a.CreateReview(ctx, r, p, NewReview{}); err != nil {
			return nil, err
		}
	}
	if c.CommitID == "" {
		c.CommitID = p.HeadID
	}
	return a.lineComment(ctx, r, p, v, c)
}

func (a *Service) lineComment(ctx context.Context, r *Repo, p *Pull, v *Review, c LineComment) (*Comment, error) {
	const res = "PullRequestReviewComment"
	if strings.TrimSpace(c.Body) == "" {
		return nil, Invalid(res, "body", "missing_field", "Body can't be blank")
	}
	n := &Comment{Kind: OnReview, RepoID: r.ID, SubjectID: p.IssueID, AuthorID: v.AuthorID, Body: c.Body, ReviewID: v.ID, Pending: v.State == "PENDING", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if app := From(ctx).App; app != nil && app.Kind == AppInstallable {
		n.AppID = app.ID
	}
	if c.ReplyTo != 0 {
		to, err := db.ByID[Comment](ctx, a.DB, c.ReplyTo)
		if err != nil || to.Kind != OnReview || to.SubjectID != p.IssueID {
			return nil, ErrNotFound
		}
		if to.ReplyTo != 0 {
			if to, err = db.ByID[Comment](ctx, a.DB, to.ReplyTo); err != nil {
				return nil, ErrNotFound
			}
		}
		n.ReplyTo, n.ThreadID, n.Path, n.Side, n.Line, n.StartLine, n.StartSide = to.ID, to.ThreadID, to.Path, to.Side, to.Line, to.StartLine, to.StartSide
		n.OrigLine, n.OrigStartLine, n.Hunk, n.CommitID, n.OrigCommitID, n.SubjectType = to.OrigLine, to.OrigStartLine, to.Hunk, to.CommitID, to.OrigCommitID, to.SubjectType
		return n, db.Insert(ctx, a.DB, n)
	}
	g := a.Git(r)
	id, err := g.Resolve(c.CommitID)
	if err != nil {
		return nil, Invalid(res, "commit_id", "invalid", "commit_id is not part of the pull request")
	}
	base := p.MergeBase
	if id != p.HeadID {
		if base, err = g.MergeBase(ctx, p.BaseID, id); err != nil {
			return nil, err
		}
	}
	fs, err := g.Diff(ctx, base, id, git.DiffOptions{Paths: []string{c.Path}})
	if err != nil {
		return nil, err
	}
	var f *git.FileDiff
	for _, x := range fs {
		if x.New == c.Path || x.Old == c.Path {
			f = x
		}
	}
	if f == nil {
		return nil, Invalid(res, "path", "invalid", "pull_request_review_thread.path is not part of the diff")
	}
	n.Path, n.CommitID, n.OrigCommitID, n.SubjectType = c.Path, id, id, "line"
	if c.File {
		n.SubjectType = "file"
	} else {
		if c.Position > 0 && c.Line == 0 {
			c.Line, c.Side = atPosition(f, int(c.Position))
		}
		if c.Side == "" {
			c.Side = "RIGHT"
		}
		if c.StartSide == "" {
			c.StartSide = c.Side
		}
		if c.StartLine == c.Line && c.StartSide == c.Side {
			c.StartLine = 0
		}
		if c.StartLine > c.Line && c.StartSide == c.Side {
			return nil, Invalid(res, "start_line", "invalid", "start_line must come before line")
		}
		h := hunkAt(f, c.Line, c.Side)
		if h == nil {
			return nil, Invalid(res, "line", "invalid", "pull_request_review_thread.line must be part of the diff")
		}
		n.Side, n.Line, n.OrigLine, n.Hunk = c.Side, c.Line, c.Line, hunkText(h, c.Line, c.Side)
		if c.StartLine > 0 {
			n.StartLine, n.OrigStartLine, n.StartSide = c.StartLine, c.StartLine, c.StartSide
		}
	}
	t := &Thread{RepoID: r.ID, IssueID: p.IssueID, Path: c.Path, CreatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, t); err != nil {
		return nil, err
	}
	n.ThreadID = t.ID
	return n, db.Insert(ctx, a.DB, n)
}

// atPosition finds the line that an old-style position means.
func atPosition(f *git.FileDiff, pos int) (int64, string) {
	n := 0
	for i, h := range f.Hunks {
		if i > 0 {
			n++
		}
		for _, l := range h.Lines {
			if n++; n == pos {
				if l.Kind == '-' {
					return int64(l.Old), "LEFT"
				}
				return int64(l.New), "RIGHT"
			}
		}
	}
	return 0, ""
}

// Position counts a line of a diff the way old clients do. 0 means the line
// isn't in the diff.
func Position(f *git.FileDiff, line int64, side string) int64 {
	n := int64(0)
	for i, h := range f.Hunks {
		if i > 0 {
			n++
		}
		for _, l := range h.Lines {
			n++
			if side == "LEFT" && l.Kind != '+' && int64(l.Old) == line || side != "LEFT" && l.Kind != '-' && int64(l.New) == line {
				return n
			}
		}
	}
	return 0
}

func hunkAt(f *git.FileDiff, line int64, side string) *git.Hunk {
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if side == "LEFT" && l.Kind != '+' && int64(l.Old) == line || side == "RIGHT" && l.Kind != '-' && int64(l.New) == line {
				return h
			}
		}
	}
	return nil
}

// hunkText is the part of a hunk up to the commented line.
func hunkText(h *git.Hunk, line int64, side string) string {
	var b strings.Builder
	b.WriteString(h.Header())
	for _, l := range h.Lines {
		b.WriteString("\n" + string(l.Kind) + l.Text)
		if side == "LEFT" && l.Kind != '+' && int64(l.Old) == line || side == "RIGHT" && l.Kind != '-' && int64(l.New) == line {
			break
		}
	}
	return b.String()
}

// ReviewComments lists the line comments of a pull request that the viewer
// may see.
func (a *Service) ReviewComments(ctx context.Context, issueID int64) ([]*Comment, error) {
	return db.Many[Comment](ctx, a.DB, "WHERE t.kind='review' AND t.subject_id=? AND (t.pending=0 OR t.author_id=?) ORDER BY t.id", issueID, From(ctx).ID())
}

// Threads loads the conversations of a pull request with their comments.
func (a *Service) Threads(ctx context.Context, issueID int64) ([]*Thread, map[int64][]*Comment, error) {
	ts, err := db.Many[Thread](ctx, a.DB, "WHERE t.issue_id=? ORDER BY t.id", issueID)
	if err != nil {
		return nil, nil, err
	}
	cs, err := a.ReviewComments(ctx, issueID)
	by := map[int64][]*Comment{}
	for _, c := range cs {
		by[c.ThreadID] = append(by[c.ThreadID], c)
	}
	return slices.DeleteFunc(ts, func(t *Thread) bool { return len(by[t.ID]) == 0 }), by, err
}

// ResolveThread marks a conversation as settled, or opens it again.
func (a *Service) ResolveThread(ctx context.Context, r *Repo, p *Pull, t *Thread, on bool) error {
	if err := a.needIssue(ctx, r, p.Issue, Write, true); err != nil {
		return err
	}
	who := a.actor(ctx)
	if (t.ResolvedBy != 0) == on {
		return nil
	}
	if t.ResolvedBy = 0; on {
		t.ResolvedBy = who.ID
	}
	if err := db.Save(ctx, a.DB, t, "resolved_by"); err != nil {
		return err
	}
	a.Emit(ctx, &Event{Name: "pull_request_review_thread", Action: map[bool]string{true: "resolved", false: "unresolved"}[on], Repo: r, Issue: p.Issue, Pull: p, Thread: t, Sender: who})
	if on {
		a.Advance(ctx, r, p.HeadID)
	}
	return nil
}

// ApplySuggestions commits the suggested changes of review comments.
func (a *Service) ApplySuggestions(ctx context.Context, r *Repo, p *Pull, ids []int64, message string) (string, error) {
	h := a.HeadRepo(ctx, p)
	if h == nil {
		return "", Bad(422, "The branch of this pull request isn't on this server.")
	}
	g := a.Git(h)
	files, expect := map[string][]string{}, map[string]string{}
	type edit struct {
		path     string
		from, to int64
		text     []string
		by       *User
	}
	var es []edit
	for _, id := range ids {
		c, err := db.ByID[Comment](ctx, a.DB, id)
		if err != nil || c.SubjectID != p.IssueID || c.Pending {
			return "", ErrNotFound
		}
		text, ok := Suggestion(c.Body)
		if !ok || c.Line == 0 || c.Side != "RIGHT" {
			return "", Bad(422, "This suggestion can't be applied any more.")
		}
		from := c.StartLine
		if from == 0 {
			from = c.Line
		}
		es = append(es, edit{c.Path, from, c.Line, text, a.UserByID(ctx, c.AuthorID)})
	}
	// From the bottom up, so that line numbers stay right.
	slices.SortFunc(es, func(x, y edit) int { return int(y.from - x.from) })
	var ch []git.Change
	co := map[string]bool{}
	for i, e := range es {
		if _, ok := files[e.path]; !ok {
			o, err := g.Blob(p.HeadID, e.path)
			if err != nil {
				return "", err
			}
			files[e.path], expect[e.path] = strings.SplitAfter(string(o.Data), "\n"), o.ID
		}
		l := files[e.path]
		if e.to > int64(len(l)) || i > 0 && es[i-1].path == e.path && es[i-1].from <= e.to {
			return "", Bad(422, "These suggestions overlap.")
		}
		nl := "\n"
		if strings.HasSuffix(l[e.from-1], "\r\n") {
			nl = "\r\n"
		}
		var with []string
		for _, t := range e.text {
			with = append(with, t+nl)
		}
		files[e.path] = slices.Concat(l[:e.from-1], with, l[e.to:])
		if e.by.ID != a.actor(ctx).ID {
			w := a.CommitPerson(ctx, e.by)
			co[fmt.Sprintf("Co-authored-by: %s <%s>", w.Name, w.Email)] = true
		}
	}
	for n, l := range files {
		ch = append(ch, git.Change{Path: n, Data: []byte(strings.Join(l, ""))})
	}
	if message == "" {
		message = "Apply suggestions from code review"
	}
	var tail []string
	for c := range co {
		tail = append(tail, c)
	}
	slices.Sort(tail)
	if len(tail) > 0 {
		message += "\n\n" + strings.Join(tail, "\n")
	}
	return a.CommitFiles(ctx, h, FileCommit{Branch: p.HeadRef, Message: message, Changes: ch, Expect: expect})
}

// Suggestion reads the suggested lines out of a comment.
func Suggestion(body string) ([]string, bool) {
	var out []string
	fence := ""
	for _, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if fence == "" {
			if n := len(t) - len(strings.TrimLeft(t, "`")); n >= 3 && strings.TrimSpace(t[n:]) == "suggestion" {
				fence = t[:n]
			}
			continue
		}
		if strings.HasPrefix(t, fence) && strings.Trim(t, "`") == "" {
			return out, true
		}
		out = append(out, l)
	}
	return nil, false
}
