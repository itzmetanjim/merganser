package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// DiscussionsOn reports whether a repository has a forum.
func (a *Service) DiscussionsOn(r *Repo) bool {
	return a.Cfg.Components.Discussions && r.Settings.V.Discussions
}

// Categories lists the categories, making the first ones when there are none.
func (a *Service) Categories(ctx context.Context, r *Repo) ([]*Category, error) {
	l, err := db.Many[Category](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
	if err != nil || len(l) > 0 || !a.DiscussionsOn(r) {
		return l, err
	}
	defer a.Lock(fmt.Sprintf("categories:%d", r.ID))()
	if l, _ = db.Many[Category](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID); len(l) > 0 {
		return l, nil
	}
	for _, c := range []Category{
		{Name: "Announcements", Emoji: "📣", Desc: "News from the maintainers", Format: "announcement"},
		{Name: "General", Emoji: "💬", Desc: "Anything about the project", Format: "open"},
		{Name: "Ideas", Emoji: "💡", Desc: "Suggestions for new features", Format: "open"},
		{Name: "Polls", Emoji: "📊", Desc: "Votes by the community", Format: "poll"},
		{Name: "Q&A", Emoji: "🙏", Desc: "Questions with answers", Format: "answer"},
		{Name: "Show and tell", Emoji: "🙌", Desc: "Things you've made", Format: "open"},
	} {
		c.RepoID, c.Slug, c.CreatedAt, c.UpdatedAt = r.ID, Slug(strings.ReplaceAll(c.Name, "&", "-")), db.Now(), db.Now()
		if err := db.Insert(ctx, a.DB, &c); err != nil {
			return nil, err
		}
		l = append(l, &c)
	}
	return l, nil
}

// NewDiscussion is a request for a discussion.
type NewDiscussion struct {
	Title, Body string
	Category    int64
	Labels      []string
	Poll        *Poll
}

// CreateDiscussion starts a discussion.
func (a *Service) CreateDiscussion(ctx context.Context, r *Repo, n NewDiscussion) (*Discussion, error) {
	if !a.DiscussionsOn(r) {
		return nil, Bad(410, "Discussions are disabled for this repo")
	}
	if err := a.mayTalk(ctx, r, nil); err != nil {
		return nil, err
	}
	c, err := db.ByID[Category](ctx, a.DB, n.Category)
	if err != nil || c.RepoID != r.ID {
		return nil, Invalid("Discussion", "category", "invalid", "Choose a category.")
	}
	if c.Format == "announcement" && a.Role(ctx, From(ctx), r) < Maintain {
		return nil, Forbid("Only maintainers can post in %s.", c.Name)
	}
	if n.Title = strings.TrimSpace(n.Title); n.Title == "" {
		return nil, Invalid("Discussion", "title", "missing_field", "A discussion needs a title.")
	}
	if err := fits("Discussion", fit{"title", n.Title, 1024}, fit{"body", n.Body, maxBody}); err != nil {
		return nil, err
	}
	if c.Format != "poll" {
		n.Poll = nil
	} else if n.Poll == nil || len(n.Poll.Options) < 2 || len(n.Poll.Options) > 8 {
		return nil, Invalid("Discussion", "poll", "invalid", "A poll needs two to eight options.")
	}
	who := a.actor(ctx)
	d := &Discussion{RepoID: r.ID, CategoryID: c.ID, Title: n.Title, Body: n.Body, AuthorID: who.ID, State: "open", Poll: db.J[*Poll]{V: n.Poll}, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return d, a.DB.Tx(ctx, func(ctx context.Context) error {
		if d.Number, err = a.nextNumber(ctx, r.ID); err != nil {
			return err
		}
		if err := db.Insert(ctx, a.DB, d); err != nil {
			return err
		}
		a.Subscribe(ctx, who.ID, "discussion", d.ID, "author")
		if a.Role(ctx, From(ctx), r) >= Triage && len(n.Labels) > 0 {
			if err := a.LabelDiscussion(ctx, r, d, n.Labels); err != nil {
				return err
			}
		}
		a.Emit(ctx, &Event{Name: "discussion", Action: "created", Repo: r, Discussion: d, Sender: who})
		return nil
	})
}

// Discussion finds a discussion by number.
func (a *Service) Discussion(ctx context.Context, r *Repo, n int64) (*Discussion, error) {
	d, err := db.One[Discussion](ctx, a.DB, "WHERE t.repo_id=? AND t.number=?", r.ID, n)
	return d, notFound(err)
}

// DiscussionFilter picks discussions.
type DiscussionFilter struct {
	Category  int64
	State     string
	Answered  *bool
	Author    int64
	Label     string
	Text      string
	Sort      string // updated, created, votes, comments
	Page, Per int
}

// Discussions lists the discussions of a repository.
func (a *Service) Discussions(ctx context.Context, r *Repo, f DiscussionFilter) ([]*Discussion, int, error) {
	q, args := "WHERE t.repo_id=?", []any{r.ID}
	add := func(s string, v ...any) { q += " AND " + s; args = append(args, v...) }
	if f.Category != 0 {
		add("t.category_id=?", f.Category)
	}
	if f.State != "" && f.State != "all" {
		add("t.state=?", f.State)
	}
	if f.Answered != nil {
		add("t.category_id IN (SELECT id FROM categories WHERE format='answer')")
		add(map[bool]string{true: "t.answer_id>0", false: "t.answer_id=0"}[*f.Answered])
	}
	if f.Author != 0 {
		add("t.author_id=?", f.Author)
	}
	if f.Label != "" {
		add("t.id IN (SELECT discussion_id FROM discussion_labels dl JOIN labels l ON l.id=dl.label_id WHERE l.lower_name=?)", lower(f.Label))
	}
	for _, w := range strings.Fields(f.Text) {
		w = "%" + lower(likeEscape(w)) + "%"
		add("(LOWER(t.title) LIKE ? OR LOWER(t.body) LIKE ?)", w, w)
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM discussions t "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	if f.Per == 0 {
		f.Per = 25
	}
	by := map[string]string{"created": "t.id", "votes": "t.votes", "comments": "t.comments"}[f.Sort]
	if by == "" {
		by = "t.updated_at"
	}
	l, err := db.Many[Discussion](ctx, a.DB, fmt.Sprintf("%s ORDER BY t.pinned DESC, %s DESC, t.id DESC LIMIT %d OFFSET %d", q, by, f.Per, max(0, f.Page-1)*f.Per), args...)
	return l, int(n), err
}

func (a *Service) needDiscussion(ctx context.Context, r *Repo, d *Discussion, authorToo bool) error {
	if authorToo && From(ctx).Is(d.AuthorID) {
		return a.mayTalk(ctx, r, nil)
	}
	return a.Need(ctx, r, Triage, "discussions")
}

// EditDiscussion changes text or category.
func (a *Service) EditDiscussion(ctx context.Context, r *Repo, d *Discussion, title, body *string, category int64) error {
	if err := a.needDiscussion(ctx, r, d, true); err != nil {
		return err
	}
	if title != nil && strings.TrimSpace(*title) != "" {
		d.Title = strings.TrimSpace(*title)
		if err := fits("Discussion", fit{"title", d.Title, 1024}); err != nil {
			return err
		}
	}
	if body != nil && *body != d.Body {
		if err := fits("Discussion", fit{"body", *body, maxBody}); err != nil {
			return err
		}
		db.Insert(ctx, a.DB, &Edit{Kind: "discussion", SubjectID: d.ID, EditorID: a.actor(ctx).ID, Before: d.Body, CreatedAt: db.Now()})
		d.Body, d.EditedAt = *body, db.Now()
	}
	if category != 0 && category != d.CategoryID {
		c, err := db.ByID[Category](ctx, a.DB, category)
		if err != nil || c.RepoID != r.ID {
			return Invalid("Discussion", "category", "invalid", "Choose a category.")
		}
		if err := a.needDiscussion(ctx, r, d, false); err != nil {
			return err
		}
		d.CategoryID = category
	}
	d.UpdatedAt = db.Now()
	a.Emit(ctx, &Event{Name: "discussion", Action: "edited", Repo: r, Discussion: d, Sender: a.actor(ctx)})
	return db.Save(ctx, a.DB, d)
}

// SetDiscussion closes, opens, locks or pins a discussion.
func (a *Service) SetDiscussion(ctx context.Context, r *Repo, d *Discussion, what, reason string) error {
	if err := a.needDiscussion(ctx, r, d, what == "close" || what == "reopen"); err != nil {
		return err
	}
	act := map[string]string{"close": "closed", "reopen": "reopened", "lock": "locked", "unlock": "unlocked", "pin": "pinned", "unpin": "unpinned"}[what]
	switch what {
	case "close":
		if reason == "" {
			reason = "resolved"
		}
		d.State, d.Reason, d.ClosedAt = "closed", reason, db.Now()
	case "reopen":
		d.State, d.Reason, d.ClosedAt = "open", "reopened", 0
	case "lock":
		d.Locked, d.LockReason = true, reason
	case "unlock":
		d.Locked, d.LockReason = false, ""
	case "pin":
		if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM discussions WHERE repo_id=? AND pinned=1", r.ID); n >= 4 {
			return Bad(422, "At most four discussions can be pinned.")
		}
		d.Pinned = true
	case "unpin":
		d.Pinned = false
	default:
		return Bad(422, "Unknown change %q", what)
	}
	a.Emit(ctx, &Event{Name: "discussion", Action: act, Repo: r, Discussion: d, Sender: a.actor(ctx)})
	return db.Save(ctx, a.DB, d)
}

// DeleteDiscussion removes a discussion with its comments.
func (a *Service) DeleteDiscussion(ctx context.Context, r *Repo, d *Discussion) error {
	if err := a.Need(ctx, r, Maintain, "discussions"); err != nil && !From(ctx).Is(d.AuthorID) {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []string{
			"DELETE FROM reactions WHERE kind='comment' AND subject_id IN (SELECT id FROM comments WHERE kind='discussion' AND subject_id=?)",
			"DELETE FROM comments WHERE kind='discussion' AND subject_id=?",
			"DELETE FROM reactions WHERE kind='discussion' AND subject_id=?",
			"DELETE FROM votes WHERE kind IN ('discussion','poll') AND subject_id=?",
			"DELETE FROM discussion_labels WHERE discussion_id=?",
			"DELETE FROM subscriptions WHERE kind='discussion' AND subject_id=?",
			"DELETE FROM notifications WHERE kind='Discussion' AND subject_id=?",
			"DELETE FROM discussions WHERE id=?",
		} {
			if _, err := a.DB.Exec(ctx, q, d.ID); err != nil {
				return err
			}
		}
		a.Emit(ctx, &Event{Name: "discussion", Action: "deleted", Repo: r, Discussion: d, Sender: a.actor(ctx)})
		return nil
	})
}

// AddDiscussionComment answers a discussion, or a comment on it.
func (a *Service) AddDiscussionComment(ctx context.Context, r *Repo, d *Discussion, body string, replyTo int64) (*Comment, error) {
	if err := a.mayTalk(ctx, r, nil); err != nil {
		return nil, err
	}
	if d.Locked && a.Role(ctx, From(ctx), r) < Triage {
		return nil, Forbid("This discussion is locked.")
	}
	if strings.TrimSpace(body) == "" {
		return nil, Invalid("DiscussionComment", "body", "missing_field", "Body can't be blank")
	}
	if replyTo != 0 {
		to, err := db.ByID[Comment](ctx, a.DB, replyTo)
		if err != nil || to.Kind != OnDiscussion || to.SubjectID != d.ID {
			return nil, ErrNotFound
		}
		if to.ReplyTo != 0 {
			replyTo = to.ReplyTo
		}
	}
	who := a.actor(ctx)
	c := &Comment{Kind: OnDiscussion, RepoID: r.ID, SubjectID: d.ID, AuthorID: who.ID, Body: body, ReplyTo: replyTo, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return c, a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a.DB, c); err != nil {
			return err
		}
		a.DB.Exec(ctx, "UPDATE discussions SET comments=comments+1, updated_at=? WHERE id=?", c.CreatedAt, d.ID)
		d.Comments++
		a.Subscribe(ctx, who.ID, "discussion", d.ID, "comment")
		a.Emit(ctx, &Event{Name: "discussion_comment", Action: "created", Repo: r, Discussion: d, Comment: c, Sender: who})
		return nil
	})
}

// DiscussionComments lists the comments of a discussion, oldest first.
func (a *Service) DiscussionComments(ctx context.Context, id int64) ([]*Comment, error) {
	return db.Many[Comment](ctx, a.DB, "WHERE t.kind='discussion' AND t.subject_id=? ORDER BY t.id", id)
}

// SetAnswer marks a comment as the answer, or takes the mark away.
func (a *Service) SetAnswer(ctx context.Context, r *Repo, d *Discussion, c *Comment, on bool) error {
	if err := a.needDiscussion(ctx, r, d, true); err != nil {
		return err
	}
	cat, err := db.ByID[Category](ctx, a.DB, d.CategoryID)
	if err != nil || cat.Format != "answer" {
		return Bad(422, "This category doesn't have answers.")
	}
	who := a.actor(ctx)
	a.DB.Exec(ctx, "UPDATE comments SET answer=0 WHERE kind='discussion' AND subject_id=?", d.ID)
	d.AnswerID, d.AnsweredBy, d.AnsweredAt = 0, 0, 0
	if c.Answer = on; on {
		d.AnswerID, d.AnsweredBy, d.AnsweredAt = c.ID, who.ID, db.Now()
	}
	db.Save(ctx, a.DB, c, "answer")
	a.Emit(ctx, &Event{Name: "discussion", Action: map[bool]string{true: "answered", false: "unanswered"}[on], Repo: r, Discussion: d, Comment: c, Sender: who})
	return db.Save(ctx, a.DB, d)
}

// Vote votes for a discussion or comment, or takes the vote back. For a poll
// option is the number of the choice.
func (a *Service) Vote(ctx context.Context, r *Repo, kind string, id, option int64, on bool) error {
	u, err := NeedUser(ctx)
	if err != nil {
		return err
	}
	if err := a.Need(ctx, r, Read, "discussions"); err != nil {
		return err
	}
	if on {
		q := "INSERT INTO votes (kind,subject_id,user_id,option) VALUES (?,?,?,?) ON CONFLICT DO NOTHING"
		_, err = a.DB.Exec(ctx, q, kind, id, u.ID, option)
	} else if kind != "poll" {
		_, err = a.DB.Exec(ctx, "DELETE FROM votes WHERE kind=? AND subject_id=? AND user_id=?", kind, id, u.ID)
	}
	if kind == "discussion" {
		a.DB.Exec(ctx, "UPDATE discussions SET votes=(SELECT COUNT(*) FROM votes WHERE kind='discussion' AND subject_id=?) WHERE id=?", id, id)
	}
	return err
}

// Votes counts votes by subject.
func (a *Service) Votes(ctx context.Context, kind string, ids ...int64) (map[int64]int64, map[int64]bool) {
	n, _ := a.DB.Pairs(ctx, "SELECT subject_id, COUNT(*) FROM votes WHERE kind=? AND subject_id IN (?) GROUP BY subject_id", kind, ids)
	l, _ := db.Vals[int64](ctx, a.DB, "SELECT subject_id FROM votes WHERE kind=? AND subject_id IN (?) AND user_id=?", kind, ids, From(ctx).ID())
	mine := map[int64]bool{}
	for _, id := range l {
		mine[id] = true
	}
	return n, mine
}

// PollResult counts the votes of each option. mine is the viewer's choice,
// or -1.
func (a *Service) PollResult(ctx context.Context, d *Discussion) (map[int64]int64, int64) {
	n, _ := a.DB.Pairs(ctx, "SELECT option, COUNT(*) FROM votes WHERE kind='poll' AND subject_id=? GROUP BY option", d.ID)
	mine := int64(-1)
	if l, _ := db.Vals[int64](ctx, a.DB, "SELECT option FROM votes WHERE kind='poll' AND subject_id=? AND user_id=?", d.ID, From(ctx).ID()); len(l) > 0 {
		mine = l[0]
	}
	return n, mine
}

// LabelDiscussion sets the labels of a discussion.
func (a *Service) LabelDiscussion(ctx context.Context, r *Repo, d *Discussion, names []string) error {
	if err := a.Need(ctx, r, Triage, "discussions"); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM discussion_labels WHERE discussion_id=?", d.ID)
		for _, n := range names {
			l, err := a.Label(ctx, r.ID, n)
			if err != nil {
				return Invalid("Label", "name", "invalid", "There is no label %q.", n)
			}
			a.DB.Exec(ctx, "INSERT INTO discussion_labels (discussion_id,label_id) VALUES (?,?) ON CONFLICT DO NOTHING", d.ID, l.ID)
		}
		return nil
	})
}

// DiscussionLabels lists the labels of a discussion.
func (a *Service) DiscussionLabels(ctx context.Context, id int64) []*Label {
	l, _ := db.Many[Label](ctx, a.DB, "WHERE t.id IN (SELECT label_id FROM discussion_labels WHERE discussion_id=?) ORDER BY t.lower_name", id)
	return l
}

// IssueToDiscussion moves an issue with its comments to the discussions. It
// keeps its number, so old links still lead to it.
func (a *Service) IssueToDiscussion(ctx context.Context, r *Repo, i *Issue, category int64) (*Discussion, error) {
	if i.IsPull {
		return nil, Bad(422, "Pull requests can't become discussions.")
	}
	if !a.DiscussionsOn(r) {
		return nil, Bad(410, "Discussions are disabled for this repo")
	}
	if err := a.Need(ctx, r, Triage, "issues"); err != nil {
		return nil, err
	}
	c, err := db.ByID[Category](ctx, a.DB, category)
	if err != nil || c.RepoID != r.ID || c.Format == "poll" {
		return nil, Invalid("Discussion", "category", "invalid", "Choose a category.")
	}
	d := &Discussion{RepoID: r.ID, Number: i.Number, CategoryID: c.ID, Title: i.Title, Body: i.Body, AuthorID: i.AuthorID, State: i.State, Locked: i.Locked, LockReason: i.LockReason, Comments: i.Comments, EditedAt: i.EditedAt, CreatedAt: i.CreatedAt, UpdatedAt: db.Now(), ClosedAt: i.ClosedAt}
	if d.State == "closed" {
		d.Reason = "resolved"
	}
	who := a.actor(ctx)
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a.DB, d); err != nil {
			return err
		}
		for _, q := range []string{
			"UPDATE comments SET kind='discussion', subject_id=? WHERE kind='issue' AND subject_id=?",
			"UPDATE reactions SET kind='discussion', subject_id=? WHERE kind='issue' AND subject_id=?",
			"UPDATE edits SET kind='discussion', subject_id=? WHERE kind='issue' AND subject_id=?",
			"INSERT INTO discussion_labels (discussion_id, label_id) SELECT ?, label_id FROM issue_labels WHERE issue_id=?",
		} {
			if _, err := a.DB.Exec(ctx, q, d.ID, i.ID); err != nil {
				return err
			}
		}
		if err := a.dropIssue(ctx, i); err != nil {
			return err
		}
		a.recount(ctx, r, "open_issues")
		a.countMilestone(ctx, i.MilestoneID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.Emit(ctx, &Event{Name: "discussion", Action: "created", Repo: r, Discussion: d, Sender: who})
	return d, nil
}
