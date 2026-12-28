package graphql

import (
	"slices"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// post is what everything that somebody wrote has in common.
type post struct {
	r          *core.Repo
	id         int64
	kind       string // of the global ID
	react      string // kind in the reactions table
	perm       string
	author     int64
	body       string
	created    int64
	updated    int64
	edited     int64
	published  int64
	path       string
	hidden     string
	locked     bool
	app        int64
	issue      *core.Issue
	discussion *core.Discussion
	comment    *core.Comment
}

func (e *E) post(o any) *post {
	switch x := o.(type) {
	case *core.Pull:
		p := e.post(x.Issue)
		p.kind, p.perm, p.path = "PR", "pull_requests", "/"+p.r.Full()+"/pull/"+itoa(x.Issue.Number)
		return p
	case *core.Issue:
		r := e.repo(x.RepoID)
		return &post{r: r, id: x.ID, kind: "I", react: "issue", perm: "issues", author: x.AuthorID, body: x.Body, created: x.CreatedAt, updated: x.UpdatedAt, edited: x.EditedAt, published: x.CreatedAt, path: "/" + r.Full() + "/issues/" + itoa(x.Number), locked: x.Locked, app: x.AppID, issue: x}
	case *review:
		i := e.issueRow(x.v.IssueID)
		return &post{r: x.r, id: x.v.ID, kind: "PRR", react: "review", perm: "pull_requests", author: x.v.AuthorID, body: x.v.Body, created: x.v.CreatedAt, updated: x.v.UpdatedAt, published: x.v.SubmittedAt, path: "/" + x.r.Full() + "/pull/" + itoa(i.Number) + "#review-" + itoa(x.v.ID), locked: i.Locked, issue: i}
	case *discussion:
		d := x.d
		return &post{r: x.r, id: d.ID, kind: "D", react: "discussion", perm: "discussions", author: d.AuthorID, body: d.Body, created: d.CreatedAt, updated: d.UpdatedAt, edited: d.EditedAt, published: d.CreatedAt, path: "/" + x.r.Full() + "/discussions/" + itoa(d.Number), locked: d.Locked, discussion: d}
	case *comment:
		c := x.c
		p := &post{r: x.r, id: c.ID, react: "comment", perm: "issues", author: c.AuthorID, body: c.Body, created: c.CreatedAt, updated: c.UpdatedAt, edited: c.EditedAt, published: c.CreatedAt, hidden: c.Hidden, app: c.AppID, comment: c}
		switch c.Kind {
		case core.OnReview:
			p.issue = e.issueRow(c.SubjectID)
			p.kind, p.perm, p.path, p.locked = "PRRC", "pull_requests", "/"+x.r.Full()+"/pull/"+itoa(p.issue.Number)+"#comment-"+itoa(c.ID), p.issue.Locked
		case core.OnCommit:
			p.kind, p.perm, p.path = "CC", "contents", "/"+x.r.Full()+"/commit/"+c.CommitID+"#comment-"+itoa(c.ID)
		case core.OnDiscussion:
			d, _ := db.ByID[core.Discussion](e.ctx, e.S.DB, c.SubjectID)
			p.kind, p.perm, p.discussion, p.path = "DC", "discussions", d, "/"+x.r.Full()+"/discussions/"+itoa(d.Number)+"#discussioncomment-"+itoa(c.ID)
		case core.OnSnippet:
			p.kind, p.path = "GC", ""
			if s, err := db.ByID[core.Snippet](e.ctx, e.S.DB, c.SubjectID); err == nil {
				p.path = "/gist/" + s.UID + "#comment-" + itoa(c.ID)
			}
		default:
			p.issue = e.issueRow(c.SubjectID)
			k := "/issues/"
			if p.issue.IsPull {
				k, p.perm = "/pull/", "pull_requests"
			}
			p.kind, p.path, p.locked = "IC", "/"+x.r.Full()+k+itoa(p.issue.Number)+"#comment-"+itoa(c.ID), p.issue.Locked
		}
		return p
	case *release:
		return &post{r: x.r, id: x.x.ID, kind: "RE", react: "release", perm: "contents", author: x.x.AuthorID}
	}
	return &post{}
}

// issueRow loads an issue that something already visible hangs on.
func (e *E) issueRow(id int64) *core.Issue {
	if i, ok := e.issues[id]; ok {
		return i
	}
	i, err := db.ByID[core.Issue](e.ctx, e.S.DB, id)
	if err != nil {
		i = &core.Issue{}
	}
	e.issues[id] = i
	return i
}

func conv(o any) *core.Issue {
	if p, ok := o.(*core.Pull); ok {
		return p.Issue
	}
	return o.(*core.Issue)
}

// mayWrite says whether the viewer can change something: their own words, or
// with write access.
func (e *E) mayWrite(p *post) bool {
	if e.me() == 0 || p.r != nil && p.r.Archived {
		return false
	}
	return e.me() == p.author || p.r != nil && e.S.Can(e.ctx, p.r, core.Write, p.perm)
}

var plain = bluemonday.StrictPolicy()

func (e *E) text(r *core.Repo, md string) string {
	s := plain.Sanitize(e.html(r, md, ""))
	return strings.TrimSpace(strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'").Replace(s))
}

var reactionEnum = map[string]string{"+1": "THUMBS_UP", "-1": "THUMBS_DOWN", "laugh": "LAUGH", "hooray": "HOORAY", "confused": "CONFUSED", "heart": "HEART", "rocket": "ROCKET", "eyes": "EYES"}

func reactionName(s string) string {
	for k, v := range reactionEnum {
		if v == s {
			return k
		}
	}
	return s
}

func (e *E) reactionConn(p *post, a A) any {
	q, args := "WHERE t.kind=? AND t.subject_id=?", []any{p.react, p.id}
	if a.has("content") {
		q, args = q+" AND t.content=?", append(args, reactionName(a.str("content")))
	}
	return rows(e, q, "t.id", args, same[*core.Reaction]).with(F{"viewerHasReacted": func() any {
		return e.S.DB.Has(e.ctx, "SELECT 1 FROM reactions t "+q+" AND t.user_id=?", append(slices.Clone(args), e.me())...)
	}})
}

// eventTypes names the timeline entries that the schema knows.
var eventTypes = map[string]string{
	"closed": "ClosedEvent", "reopened": "ReopenedEvent", "labeled": "LabeledEvent", "unlabeled": "UnlabeledEvent", "assigned": "AssignedEvent", "unassigned": "UnassignedEvent", "milestoned": "MilestonedEvent", "demilestoned": "DemilestonedEvent", "renamed": "RenamedTitleEvent",
	"locked": "LockedEvent", "unlocked": "UnlockedEvent", "pinned": "PinnedEvent", "unpinned": "UnpinnedEvent", "merged": "MergedEvent", "referenced": "ReferencedEvent", "cross-referenced": "CrossReferencedEvent", "head_ref_deleted": "HeadRefDeletedEvent", "head_ref_restored": "HeadRefRestoredEvent",
	"head_ref_force_pushed": "HeadRefForcePushedEvent", "base_ref_changed": "BaseRefChangedEvent", "review_requested": "ReviewRequestedEvent", "review_request_removed": "ReviewRequestRemovedEvent", "review_dismissed": "ReviewDismissedEvent", "ready_for_review": "ReadyForReviewEvent", "convert_to_draft": "ConvertToDraftEvent",
	"transferred": "TransferredEvent", "issue_type_added": "IssueTypeAddedEvent", "issue_type_removed": "IssueTypeRemovedEvent", "sub_issue_added": "SubIssueAddedEvent", "sub_issue_removed": "SubIssueRemovedEvent", "parent_issue_added": "ParentIssueAddedEvent", "parent_issue_removed": "ParentIssueRemovedEvent",
	"blocked_by_added": "BlockedByAddedEvent", "blocked_by_removed": "BlockedByRemovedEvent", "blocking_added": "BlockingAddedEvent", "blocking_removed": "BlockingRemovedEvent", "added_to_project_v2": "AddedToProjectV2Event", "removed_from_project_v2": "RemovedFromProjectV2Event",
	"auto_merge_enabled": "AutoMergeEnabledEvent", "auto_merge_disabled": "AutoMergeDisabledEvent", "added_to_merge_queue": "AddedToMergeQueueEvent", "removed_from_merge_queue": "RemovedFromMergeQueueEvent",
}

// timeline puts comments, reviews, commits and events in order.
func (e *E) timeline(o any, a A) any {
	i := conv(o)
	r := e.repo(i.RepoID)
	kinds := a.strs("itemTypes")
	want := func(k string) bool {
		if len(kinds) == 0 {
			return true
		}
		return slices.Contains(kinds, k)
	}
	type entry struct {
		at, id int64
		v      any
	}
	var l []entry
	if want("ISSUE_COMMENT") {
		cs, err := e.S.IssueComments(e.ctx, i, 0)
		if err != nil {
			return err
		}
		for _, c := range cs {
			l = append(l, entry{c.CreatedAt, c.ID, &comment{r, c}})
		}
	}
	es, err := db.Many[core.IssueEvent](e.ctx, e.S.DB, "WHERE t.issue_id=? ORDER BY t.id", i.ID)
	if err != nil {
		return err
	}
	for _, x := range es {
		if x.Event == "reviewed" {
			if v, err := db.ByID[core.Review](e.ctx, e.S.DB, x.Num("review")); err == nil && want("PULL_REQUEST_REVIEW") {
				l = append(l, entry{x.CreatedAt, x.ID, &review{r, v}})
			}
			continue
		}
		t := eventTypes[x.Event]
		if t == "" || !want(strings.ToUpper(snake(t))) {
			continue
		}
		if x.Event == "cross-referenced" && e.issue(x.Num("source")) == nil {
			continue // from a repository that the viewer can't see
		}
		l = append(l, entry{x.CreatedAt, x.ID, &event{r, i, x}})
	}
	if p, ok := o.(*core.Pull); ok && want("PULL_REQUEST_COMMIT") {
		ms, _ := e.S.PullCommits(e.ctx, r, p, 250)
		for n, c := range ms {
			l = append(l, entry{min(c.Committer.When.Unix(), i.CreatedAt), -int64(len(ms) - n), &prCommit{r, p, c}})
		}
	}
	slices.SortStableFunc(l, func(x, y entry) int { return int(x.at - y.at) })
	if s := a.str("since"); s != "" {
		t := core.ParseTime(s)
		l = slices.DeleteFunc(l, func(x entry) bool { return x.at < t })
	}
	if n := int(a.int("skip")); n > 0 {
		l = l[min(n, len(l)):]
	}
	return mem(wrap(l, func(x entry) any { return x.v })).with(F{"filteredCount": len(l), "pageCount": len(l), "updatedAt": i.UpdatedAt})
}

// snake writes PullRequestReview as Pull_Request_Review.
func snake(s string) string {
	var b strings.Builder
	for i, c := range s {
		if i > 0 && c >= 'A' && c <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(c)
	}
	return strings.ReplaceAll(b.String(), "V2_", "_V2_")
}

func (e *E) labelsOf(r *core.Repo, id int64, a A) any {
	m, err := e.S.IssueLabels(e.ctx, id)
	if err != nil {
		return err
	}
	l := m[id]
	if a.in("orderBy").str("direction") == "DESC" {
		slices.Reverse(l)
	}
	return mem(wrap(l, func(x *core.Label) *label { return &label{r, x} }))
}

func (e *E) requirements(p *core.Pull) *core.Requirements {
	k := "req:" + itoa(p.ID)
	if q, ok := e.memo[k].(*core.Requirements); ok {
		return q
	}
	r := e.repo(p.RepoID)
	e.S.Settle(e.ctx, r, p)
	q, err := e.S.Requirements(e.ctx, r, p)
	if err != nil {
		q = &core.Requirements{State: "UNKNOWN"}
	}
	e.memo[k] = q
	return q
}

func (e *E) blobPath(r *core.Repo, rev, p string) string {
	return "/" + r.Full() + "/blob/" + rev + "/" + esc(p)
}

func init() {
	// Everything that was written by somebody.
	all := "Issue PullRequest IssueComment PullRequestReview PullRequestReviewComment CommitComment Discussion DiscussionComment GistComment"
	def[any](all, map[string]any{
		"id":     func(e *E, o any) any { p := e.post(o); return node.ID(p.kind, p.id) },
		"author": func(e *E, o any) any { return e.user(e.post(o).author) },
		"authorAssociation": func(e *E, o any) any {
			p := e.post(o)
			if p.r == nil {
				return "NONE"
			}
			return e.S.Association(e.ctx, p.r, p.author)
		},
		"body":      func(e *E, o any) any { return kept(e.post(o).body) },
		"bodyHTML":  func(e *E, o any) any { p := e.post(o); return kept(e.html(p.r, p.body, "")) },
		"bodyText":  func(e *E, o any) any { p := e.post(o); return kept(e.text(p.r, p.body)) },
		"createdAt": func(e *E, o any) any { return e.post(o).created }, "updatedAt": func(e *E, o any) any { return e.post(o).updated }, "publishedAt": func(e *E, o any) any { return e.post(o).published },
		"createdViaEmail": false,
		"lastEditedAt":    func(e *E, o any) any { return e.post(o).edited }, "includesCreatedEdit": func(e *E, o any) any { return e.post(o).edited > 0 },
		"editor": func(e *E, o any) any {
			p := e.post(o)
			x, err := db.One[core.Edit](e.ctx, e.S.DB, "WHERE t.kind=? AND t.subject_id=? ORDER BY t.id DESC LIMIT 1", p.react, p.id)
			if err != nil {
				return nil
			}
			return e.user(x.EditorID)
		},
		"userContentEdits": func(e *E, o any) any {
			p := e.post(o)
			return rows(e, "WHERE t.kind=? AND t.subject_id=?", "t.id DESC", []any{p.react, p.id}, func(x *core.Edit) F {
				return F{"id": node.ID("UCE", x.ID), "createdAt": x.CreatedAt, "editedAt": x.CreatedAt, "updatedAt": x.CreatedAt, "editor": e.user(x.EditorID), "diff": x.Before}
			})
		},
		"viewerDidAuthor": func(e *E, o any) any { return e.me() != 0 && e.post(o).author == e.me() },
		"viewerCanUpdate": func(e *E, o any) any { return e.mayWrite(e.post(o)) },
	})
	def[any](strings.Replace(all, " Discussion ", " ", 1), map[string]any{
		"viewerCannotUpdateReasons": func(e *E, o any) any {
			p := e.post(o)
			switch {
			case e.mayWrite(p):
				return []string{}
			case e.me() == 0:
				return []string{"LOGIN_REQUIRED"}
			case p.r != nil && p.r.Archived:
				return []string{"ARCHIVED"}
			}
			return []string{"INSUFFICIENT_ACCESS"}
		},
	})
	def[any](strings.Replace(all, " PullRequest ", " ", 1), map[string]any{
		"viewerCanDelete": func(e *E, o any) any {
			p := e.post(o)
			if p.issue != nil && p.kind == "I" {
				return e.can(p.r, core.Admin, "issues")
			}
			return e.mayWrite(p)
		},
	})
	made("UserContentEdit", "id createdAt editedAt updatedAt editor diff")
	linked := "Issue PullRequest IssueComment PullRequestReview PullRequestReviewComment CommitComment Discussion DiscussionComment"
	def[any](linked, map[string]any{
		"url": func(e *E, o any) any { return e.web("%s", e.post(o).path) }, "resourcePath": func(e *E, o any) any { return e.post(o).path },
		"databaseId": func(e *E, o any) any { return e.post(o).id },
	})
	def[any](strings.Replace(linked, " DiscussionComment", "", 1), map[string]any{"repository": func(e *E, o any) any { return e.post(o).r }})
	def[any]("Issue PullRequest IssueComment PullRequestReview PullRequestReviewComment", map[string]any{"fullDatabaseId": func(e *E, o any) any { return e.post(o).id }})
	def[any](linked+" Release", map[string]any{
		"viewerCanReact": func(e *E, o any) any { p := e.post(o); return e.me() != 0 && !p.r.Archived && !p.locked },
		"reactions":      func(e *E, o any, a A) any { return e.reactionConn(e.post(o), a) },
		"reactionGroups": func(e *E, o any) any {
			p := e.post(o)
			m, err := e.S.ReactionCounts(e.ctx, p.react, p.id)
			if err != nil {
				return err
			}
			var out []*reactions
			for _, n := range core.ReactionNames {
				g := &reactions{r: p.r, kind: p.react, id: p.id, on: o, c: core.ReactionCount{Content: n}}
				for _, c := range m[p.id] {
					if c.Content == n {
						g.c = c
					}
				}
				out = append(out, g)
			}
			return out
		},
	})
	def[any]("IssueComment PullRequestReview PullRequestReviewComment CommitComment DiscussionComment GistComment", map[string]any{
		"isMinimized": func(e *E, o any) any { return e.post(o).hidden != "" }, "minimizedReason": func(e *E, o any) any { return e.post(o).hidden },
		"viewerCanMinimize": func(e *E, o any) any {
			p := e.post(o)
			return p.hidden == "" && p.r != nil && e.can(p.r, core.Write, p.perm)
		},
		"viewerCanUnminimize": func(e *E, o any) any {
			p := e.post(o)
			return p.hidden != "" && p.r != nil && e.can(p.r, core.Write, p.perm)
		},
	})
	who := func(g *reactions) func(e *E) *Conn {
		return func(e *E) *Conn {
			c := e.people("WHERE t.id IN (SELECT user_id FROM reactions WHERE kind=? AND subject_id=? AND content=?)", "t.id", g.kind, g.id, g.c.Content)
			c.edge = func(_ int, x any) F {
				n, _ := e.S.DB.Int(e.ctx, "SELECT created_at FROM reactions WHERE kind=? AND subject_id=? AND content=? AND user_id=?", g.kind, g.id, g.c.Content, x.(*core.User).ID)
				return F{"reactedAt": n}
			}
			return c
		}
	}
	def[*reactions]("ReactionGroup", map[string]any{
		"content": func(g *reactions) any { return reactionEnum[g.c.Content] }, "viewerHasReacted": func(g *reactions) any { return g.c.Mine }, "subject": func(g *reactions) any { return g.on },
		"createdAt": func(e *E, g *reactions) any {
			n, _ := e.S.DB.Int(e.ctx, "SELECT COALESCE(MIN(created_at),0) FROM reactions WHERE kind=? AND subject_id=? AND content=?", g.kind, g.id, g.c.Content)
			return n
		},
		"reactors": func(e *E, g *reactions) any { return who(g)(e) },
		"users":    func(e *E, g *reactions) any { return who(g)(e) },
	})
	def[*core.Reaction]("Reaction", map[string]any{
		"id": func(x *core.Reaction) any { return node.ID("REA", x.ID) }, "databaseId": "ID", "content": func(x *core.Reaction) any { return reactionEnum[x.Content] }, "createdAt": "CreatedAt", "user": func(e *E, x *core.Reaction) any { return e.human(x.UserID) },
	})

	// Issues and pull requests.
	both := "Issue PullRequest"
	def[any](both, map[string]any{
		"number": func(o any) any { return conv(o).Number }, "title": func(o any) any { return conv(o).Title }, "titleHTML": func(e *E, o any) any { return e.html(e.repo(conv(o).RepoID), conv(o).Title, "line") },
		"closed": func(o any) any { return !conv(o).Open() }, "closedAt": func(o any) any { return conv(o).ClosedAt },
		"locked": func(o any) any { return conv(o).Locked }, "activeLockReason": func(o any) any { return conv(o).LockReason },
		"comments": func(e *E, o any, a A) any {
			i := conv(o)
			r := e.repo(i.RepoID)
			ord := "t.created_at, t.id"
			if a.in("orderBy").str("direction") == "DESC" {
				ord = "t.updated_at DESC, t.id DESC"
			}
			return rows(e, "WHERE t.kind='issue' AND t.subject_id=?", ord, []any{i.ID}, func(c *core.Comment) *comment { return &comment{r, c} })
		},
		"labels":    func(e *E, o any, a A) any { return e.labelsOf(e.repo(conv(o).RepoID), conv(o).ID, a) },
		"assignees": func(e *E, o any) any { m, err := e.S.Assignees(e.ctx, conv(o).ID); return memOr(m[conv(o).ID], err) },
		"assignedActors": func(e *E, o any) any {
			m, err := e.S.Assignees(e.ctx, conv(o).ID)
			return memOr(m[conv(o).ID], err)
		},
		"suggestedActors": func(e *E, o any, a A) any { return e.assignable(e.repo(conv(o).RepoID), a) },
		"milestone": func(e *E, o any) any {
			i := conv(o)
			if i.MilestoneID == 0 {
				return nil
			}
			m, err := db.ByID[core.Milestone](e.ctx, e.S.DB, i.MilestoneID)
			if err != nil {
				return nil
			}
			return &milestone{e.repo(i.RepoID), m}
		},
		"participants": func(e *E, o any) any {
			id := conv(o).ID
			return e.people("WHERE t.kind='user' AND (t.id=? OR t.id IN (SELECT author_id FROM comments WHERE subject_id=? AND kind IN ('issue','review') AND pending=0) OR t.id IN (SELECT author_id FROM reviews WHERE issue_id=? AND state<>'PENDING') OR t.id IN (SELECT user_id FROM issue_assignees WHERE issue_id=?))", "t.id", conv(o).AuthorID, id, id, id)
		},
		"timelineItems": func(e *E, o any, a A) any { return e.timeline(o, a) },
		"projectItems": func(e *E, o any, a A) any {
			l, ps := e.S.IssueProjects(e.ctx, conv(o).ID)
			return mem(wrap(l, func(x *core.ProjectItem) *item { return &item{ps[x.ProjectID], x} }))
		},
		"projectsV2": func(e *E, o any, a A) any {
			l, ps := e.S.IssueProjects(e.ctx, conv(o).ID)
			return e.projectList(wrap(l, func(x *core.ProjectItem) *core.Project { return ps[x.ProjectID] }), nil, a)
		},
		"isReadByViewer": func(e *E, o any) any {
			return !e.S.DB.Has(e.ctx, "SELECT 1 FROM notifications WHERE user_id=? AND kind IN ('Issue','PullRequest') AND subject_id=? AND unread=1", e.me(), conv(o).ID)
		},
		"viewerCanSubscribe": func(e *E) any { return e.me() != 0 },
		"viewerSubscription": func(e *E, o any) any {
			_, m := e.S.Subscription(e.ctx, e.me(), "issue", conv(o).ID)
			switch m {
			case "ignore", "ignored":
				return "IGNORED"
			case "", "none":
				return "UNSUBSCRIBED"
			}
			return "SUBSCRIBED"
		},
		"viewerCanClose": func(e *E, o any) any {
			p := e.post(o)
			return e.me() != 0 && (e.me() == p.author || e.can(p.r, core.Triage, p.perm))
		},
		"viewerCanReopen": func(e *E, o any) any {
			p := e.post(o)
			return e.me() != 0 && (e.me() == p.author || e.can(p.r, core.Triage, p.perm))
		},
		"viewerCanLabel":  func(e *E, o any) any { p := e.post(o); return e.can(p.r, core.Triage, p.perm) },
		"viewerCanAssign": func(e *E, o any) any { p := e.post(o); return e.can(p.r, core.Triage, p.perm) },
	})
	def[*core.Issue]("Issue", map[string]any{
		"state": "State", "isPinned": "Pinned", "stateReason": func(i *core.Issue) any { return i.Reason },
		"bodyUrl":               func(e *E, i *core.Issue) any { return e.web("%s#issue-%d", e.post(i).path, i.ID) },
		"bodyResourcePath":      func(e *E, i *core.Issue) any { return e.post(i).path + "#issue-" + itoa(i.ID) },
		"viewerCanSetMilestone": func(e *E, i *core.Issue) any { return e.can(e.repo(i.RepoID), core.Triage, "issues") }, "viewerCanSetFields": func(e *E, i *core.Issue) any { return e.can(e.repo(i.RepoID), core.Triage, "issues") },
		"viewerCanType": func(e *E, i *core.Issue) any { return e.can(e.repo(i.RepoID), core.Triage, "issues") }, "viewerCanUpdateMetadata": func(e *E, i *core.Issue) any { return e.can(e.repo(i.RepoID), core.Triage, "issues") },
		"issueType": func(e *E, i *core.Issue) any {
			if i.TypeID == 0 {
				return nil
			}
			return first(db.ByID[core.IssueType](e.ctx, e.S.DB, i.TypeID))
		},
		"parent": func(e *E, i *core.Issue) any {
			if i.ParentID == 0 {
				return nil
			}
			return e.issue(i.ParentID)
		},
		"subIssues": func(e *E, i *core.Issue) any {
			l, err := e.S.SubIssues(e.ctx, i.ID)
			return memOr(l, err)
		},
		"subIssuesSummary": func(e *E, i *core.Issue) any {
			t, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM issues WHERE parent_id=?", i.ID)
			d, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM issues WHERE parent_id=? AND state='closed'", i.ID)
			return F{"total": t, "completed": d, "percentCompleted": d * 100 / max(1, t)}
		},
		"issueDependenciesSummary": func(e *E, i *core.Issue) any {
			n := func(q string) int64 { v, _ := e.S.DB.Int(e.ctx, q, i.ID); return v }
			return F{"blockedBy": n("SELECT COUNT(*) FROM issue_links l JOIN issues i ON i.id=l.from_id WHERE l.kind='blocks' AND l.to_id=? AND i.state='open'"), "blocking": n("SELECT COUNT(*) FROM issue_links l JOIN issues i ON i.id=l.to_id WHERE l.kind='blocks' AND l.from_id=? AND i.state='open'"),
				"totalBlockedBy": n("SELECT COUNT(*) FROM issue_links WHERE kind='blocks' AND to_id=?"), "totalBlocking": n("SELECT COUNT(*) FROM issue_links WHERE kind='blocks' AND from_id=?")}
		},
		"blockedBy": func(e *E, i *core.Issue) any {
			l, err := e.S.Linked(e.ctx, "blocks", "from", i.ID)
			return memOr(l, err)
		},
		"blocking": func(e *E, i *core.Issue) any {
			l, err := e.S.Linked(e.ctx, "blocks", "to", i.ID)
			return memOr(l, err)
		},
		"relatesTo": func(e *E, i *core.Issue) any {
			l, err := e.S.Linked(e.ctx, "relates_to", "both", i.ID)
			return memOr(l, err)
		},
		"closedByPullRequestsReferences": func(e *E, i *core.Issue, a A) any {
			es, err := db.Many[core.IssueEvent](e.ctx, e.S.DB, "WHERE t.issue_id=? AND t.event='cross-referenced' ORDER BY t.id", i.ID)
			var out []*core.Pull
			seen := map[int64]bool{}
			for _, x := range es {
				p, ok := e.issue(x.Num("source")).(*core.Pull)
				if c, _ := x.Data.V["closes"].(bool); !ok || !c || seen[p.ID] || !p.Issue.Open() && !p.Merged() && !a.bool("includeClosedPrs") {
					continue
				}
				seen[p.ID] = true
				out = append(out, p)
			}
			return memOr(out, err)
		},
		"linkedBranches": func(e *E, i *core.Issue) any {
			es, err := db.Many[core.IssueEvent](e.ctx, e.S.DB, "WHERE t.issue_id=? AND t.event='connected' ORDER BY t.id", i.ID)
			var out []*branchLink
			for _, x := range es {
				if b := x.Str("branch"); b != "" {
					if r := e.seen(x.Num("repo")); r != nil && e.branch(r, b) != nil {
						out = append(out, &branchLink{r, i, b})
					}
				}
			}
			return memOr(out, err)
		},
	})
	made("SubIssuesSummary", "total completed percentCompleted")
	made("IssueDependenciesSummary", "blockedBy blocking totalBlockedBy totalBlocking")
	def[*branchLink]("LinkedBranch", map[string]any{"id": func(b *branchLink) any { return node.Of("LB", itoa(b.i.ID), b.b) }, "ref": func(e *E, b *branchLink) any { return e.branch(b.r, b.b) }})
	def[*core.IssueType]("IssueType", map[string]any{
		"id": func(t *core.IssueType) any { return node.ID("IT", t.ID) }, "name": "Name", "description": "Desc", "color": func(t *core.IssueType) any { return oneOf(t.Color, "GRAY") }, "isEnabled": "Enabled",
	})

	def[*core.Pull]("PullRequest", map[string]any{
		"state": func(p *core.Pull) any {
			if p.Merged() {
				return "MERGED"
			}
			return p.Issue.State
		},
		"permalink": func(e *E, p *core.Pull) any { return e.web("%s", e.post(p).path) },
		"isDraft":   "Draft", "merged": func(p *core.Pull) any { return p.Merged() }, "mergedAt": "MergedAt", "mergedBy": func(e *E, p *core.Pull) any { return e.user(p.MergedBy) },
		"additions": "Additions", "deletions": "Deletions", "changedFiles": "Files",
		"baseRefName": "BaseRef", "headRefName": "HeadRef", "baseRefOid": "BaseID", "headRefOid": "HeadID",
		"baseRepository": func(e *E, p *core.Pull) any { return e.repo(p.RepoID) }, "headRepository": func(e *E, p *core.Pull) any { return e.seen(p.HeadRepoID) },
		"headRepositoryOwner": func(e *E, p *core.Pull) any { return e.user(p.HeadOwnerID) },
		"baseRef":             func(e *E, p *core.Pull) any { return e.branch(e.repo(p.RepoID), p.BaseRef) }, "headRef": func(e *E, p *core.Pull) any { return e.branch(e.seen(p.HeadRepoID), p.HeadRef) },
		"isCrossRepository":   func(p *core.Pull) any { return p.HeadRepoID != p.RepoID },
		"maintainerCanModify": func(p *core.Pull) any { return p.MaintEdit && p.HeadRepoID != p.RepoID },
		"mergeCommit":         func(e *E, p *core.Pull) any { return e.commit(e.repo(p.RepoID), p.MergeID) },
		"potentialMergeCommit": func(e *E, p *core.Pull) any {
			if p.Merged() {
				return nil
			}
			return e.commit(e.repo(p.RepoID), p.TestID)
		},
		"mergeable": func(e *E, p *core.Pull) any {
			e.S.Settle(e.ctx, e.repo(p.RepoID), p)
			return map[string]string{"clean": "MERGEABLE", "conflict": "CONFLICTING"}[p.Mergeable] + map[bool]string{true: "UNKNOWN"}[p.Mergeable != "clean" && p.Mergeable != "conflict"]
		},
		"canBeRebased": func(e *E, p *core.Pull) any { return p.Mergeable == "clean" },
		"mergeStateStatus": func(e *E, p *core.Pull) any {
			if !p.Issue.Open() {
				return "UNKNOWN"
			}
			return oneOf(e.requirements(p).State, "UNKNOWN")
		},
		"reviewDecision": func(e *E, p *core.Pull) any { return e.requirements(p).Decision },
		"autoMergeRequest": func(e *E, p *core.Pull) any {
			m := p.AutoMerge.V
			if m == nil {
				return nil
			}
			return F{"enabledAt": m.At, "enabledBy": e.user(m.By), "mergeMethod": m.Method, "commitHeadline": m.Title, "commitBody": m.Message, "authorEmail": nil, "pullRequest": p}
		},
		"isInMergeQueue":      func(p *core.Pull) any { return p.QueuedAt > 0 && p.Issue.Open() },
		"isMergeQueueEnabled": func(e *E, p *core.Pull) any { return e.queue(e.repo(p.RepoID), p.BaseRef) != nil },
		"mergeQueue":          func(e *E, p *core.Pull) any { return e.queue(e.repo(p.RepoID), p.BaseRef) },
		"mergeQueueEntry": func(e *E, p *core.Pull) any {
			q, err := db.One[core.QueueEntry](e.ctx, e.S.DB, "WHERE t.issue_id=?", p.IssueID)
			if err != nil {
				return nil
			}
			return &entry{e.repo(p.RepoID), p, q}
		},
		"checksUrl": func(e *E, p *core.Pull) any { return e.web("%s/checks", e.post(p).path) }, "checksResourcePath": func(e *E, p *core.Pull) any { return e.post(p).path + "/checks" },
		"revertUrl": func(e *E, p *core.Pull) any { return e.web("%s/revert", e.post(p).path) }, "revertResourcePath": func(e *E, p *core.Pull) any { return e.post(p).path + "/revert" },
		"statusCheckRollup": func(e *E, p *core.Pull) any { return e.rollup(e.repo(p.RepoID), p.HeadID) },
		"totalCommentsCount": func(e *E, p *core.Pull) any {
			n, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM comments WHERE kind='review' AND subject_id=? AND pending=0", p.IssueID)
			return n + p.Issue.Comments
		},
		"commits": func(e *E, p *core.Pull) any {
			r := e.repo(p.RepoID)
			return &Conn{total: func() (int, error) { return int(p.Commits), nil }, fetch: func(off, n int) ([]any, error) {
				k := "prc:" + itoa(p.ID)
				l, ok := e.memo[k].([]*git.Commit)
				if !ok {
					var err error
					if l, err = e.S.PullCommits(e.ctx, r, p, 1000); err != nil {
						return nil, err
					}
					e.memo[k] = l
				}
				off = min(off, len(l))
				return wrap(l[off:min(len(l), off+n)], func(c *git.Commit) any { return &prCommit{r, p, c} }), nil
			}}
		},
		"files": func(e *E, p *core.Pull) any {
			l, err := e.S.Git(e.repo(p.RepoID)).Diff(e.ctx, oneOf(p.MergeBase, p.BaseID), p.HeadID, git.DiffOptions{})
			if err != nil {
				return err
			}
			seen := e.S.ViewedFiles(e.ctx, p)
			return mem(wrap(l, func(f *git.FileDiff) F {
				st := "UNVIEWED"
				if b, ok := seen[f.Path()]; ok {
					st = map[bool]string{true: "VIEWED", false: "DISMISSED"}[b == f.NewID]
				}
				return F{"path": f.Path(), "additions": f.Additions, "deletions": f.Deletions, "changeType": map[string]string{"added": "ADDED", "removed": "DELETED", "renamed": "RENAMED", "copied": "COPIED", "changed": "CHANGED"}[f.Status] + map[bool]string{true: "MODIFIED"}[f.Status == "modified"], "viewerViewedState": st}
			}))
		},
		"closingIssuesReferences": func(e *E, p *core.Pull) any { return mem(e.S.ClosingIssues(e.ctx, e.repo(p.RepoID), p.Issue)) },
		"reviews": func(e *E, p *core.Pull, a A) any {
			r := e.repo(p.RepoID)
			q, args := "WHERE t.issue_id=? AND (t.state<>'PENDING' OR t.author_id=?)", []any{p.IssueID, e.me()}
			if a.has("author") {
				u, err := e.S.UserByLogin(e.ctx, a.str("author"))
				if err != nil {
					return mem([]any{})
				}
				q, args = q+" AND t.author_id=?", append(args, u.ID)
			}
			if l := a.strs("states"); len(l) > 0 {
				q, args = q+" AND t.state IN (?)", append(args, l)
			}
			return rows(e, q, "t.id", args, func(v *core.Review) *review { return &review{r, v} })
		},
		"latestReviews":            func(e *E, p *core.Pull) any { return e.latestReviews(p, false, false) },
		"latestOpinionatedReviews": func(e *E, p *core.Pull, a A) any { return e.latestReviews(p, true, a.bool("writersOnly")) },
		"viewerLatestReview": func(e *E, p *core.Pull) any {
			v, err := db.One[core.Review](e.ctx, e.S.DB, "WHERE t.issue_id=? AND t.author_id=? ORDER BY t.id DESC LIMIT 1", p.IssueID, e.me())
			if err != nil {
				return nil
			}
			return &review{e.repo(p.RepoID), v}
		},
		"viewerLatestReviewRequest": func(e *E, p *core.Pull) any {
			if u := e.viewer(); u != nil && e.S.DB.Has(e.ctx, "SELECT 1 FROM review_requests WHERE issue_id=? AND user_id=?", p.IssueID, u.ID) {
				return &request{p, u, nil}
			}
			return nil
		},
		"reviewRequests": func(e *E, p *core.Pull) any {
			us, ts, err := e.S.ReviewRequests(e.ctx, p.IssueID)
			if err != nil {
				return err
			}
			var l []*request
			for _, u := range us {
				l = append(l, &request{p, u, nil})
			}
			for _, t := range ts {
				l = append(l, &request{p, nil, t})
			}
			return mem(l)
		},
		"reviewThreads": func(e *E, p *core.Pull) any {
			l, cs, err := e.S.Threads(e.ctx, p.IssueID)
			if err != nil {
				return err
			}
			r := e.repo(p.RepoID)
			return mem(wrap(l, func(t *core.Thread) *thread { return &thread{r, t, cs[t.ID]} }))
		},
		"suggestedReviewers": func(e *E, p *core.Pull) any {
			r := e.repo(p.RepoID)
			out := []any{}
			if o := e.S.CodeOwners(r, p.BaseRef); o != nil {
				_ = o
			}
			l, _ := e.S.Collaborators(e.ctx, r, "")
			for _, u := range l {
				if u.ID == p.Issue.AuthorID || u.Kind != core.KindUser || len(out) >= 5 {
					continue
				}
				if e.S.DB.Has(e.ctx, "SELECT 1 FROM comments WHERE subject_id=? AND author_id=? AND kind IN ('issue','review')", p.IssueID, u.ID) {
					out = append(out, F{"isAuthor": false, "isCommenter": true, "reviewer": u})
				}
			}
			return out
		},
		"suggestedReviewerActors": func(e *E, p *core.Pull, a A) any {
			l, err := e.S.Collaborators(e.ctx, e.repo(p.RepoID), "")
			if err != nil {
				return err
			}
			l = slices.DeleteFunc(l, func(u *core.User) bool { return u.ID == p.Issue.AuthorID })
			c := e.actors(l, a)
			return mem(wrap(c.all, func(x any) F { return F{"isAuthor": false, "isCommenter": false, "reviewer": x} }))
		},
		"stack": func(e *E, p *core.Pull) any { return e.stack(p) },
		"stackEntry": func(e *E, p *core.Pull) any {
			s := e.stack(p)
			if s == nil {
				return nil
			}
			return F{"id": node.ID("STKE", p.ID), "position": p.StackPos, "pullRequest": p, "stack": s}
		},
		"viewerMergeHeadlineText": func(e *E, p *core.Pull, a A) any {
			t, _ := e.S.MergeMessage(e.ctx, e.repo(p.RepoID), p, strings.ToLower(oneOf(a.str("mergeType"), "merge")))
			return kept(t)
		},
		"viewerMergeBodyText": func(e *E, p *core.Pull, a A) any {
			_, m := e.S.MergeMessage(e.ctx, e.repo(p.RepoID), p, strings.ToLower(oneOf(a.str("mergeType"), "merge")))
			return kept(m)
		},
		"viewerCanUpdateBranch": func(e *E, p *core.Pull) any {
			return p.Issue.Open() && e.can(e.seen(p.HeadRepoID), core.Write, "contents")
		},
		"viewerCanDeleteHeadRef": func(e *E, p *core.Pull) any {
			return !p.Issue.Open() && e.can(e.seen(p.HeadRepoID), core.Write, "contents")
		},
		"viewerCanEditFiles": func(e *E, p *core.Pull) any {
			return p.Issue.Open() && e.can(e.seen(p.HeadRepoID), core.Write, "contents")
		},
		"viewerCanApplySuggestion": func(e *E, p *core.Pull) any {
			return p.Issue.Open() && e.can(e.seen(p.HeadRepoID), core.Write, "contents")
		},
		"viewerCanEnableAutoMerge": func(e *E, p *core.Pull) any {
			r := e.repo(p.RepoID)
			return p.Issue.Open() && r.Settings.V.AutoMerge && p.AutoMerge.V == nil && e.can(r, core.Write, "pull_requests")
		},
		"viewerCanDisableAutoMerge": func(e *E, p *core.Pull) any {
			return p.AutoMerge.V != nil && e.can(e.repo(p.RepoID), core.Write, "pull_requests")
		},
		"viewerCanMergeAsAdmin": func(e *E, p *core.Pull) any {
			return p.Issue.Open() && e.can(e.repo(p.RepoID), core.Write, "contents") && e.requirements(p).CanBypass
		},
	})
	made("AutoMergeRequest", "enabledAt enabledBy mergeMethod commitHeadline commitBody authorEmail pullRequest")
	made("PullRequestChangedFile", "path additions deletions changeType viewerViewedState")
	made("SuggestedReviewer", "isAuthor isCommenter reviewer")
	made("SuggestedReviewerActor", "isAuthor isCommenter reviewer")
	made("PullRequestStack", "id number size baseRefName entries")
	made("PullRequestStackEntry", "id position pullRequest stack")
	def[*prCommit]("PullRequestCommit", links(map[string]any{
		"id": func(x *prCommit) any { return node.Of("PC", itoa(x.r.ID), x.c.ID) }, "commit": func(x *prCommit) any { return &commit{x.r, x.c} }, "pullRequest": func(x *prCommit) any { return x.p },
	}, func(e *E, x *prCommit) string { return e.post(x.p).path + "/commits/" + x.c.ID }))
	def[*request]("ReviewRequest", map[string]any{
		"id": func(x *request) any {
			if x.team != nil {
				return node.Of("RR", itoa(x.p.IssueID), "t"+itoa(x.team.ID))
			}
			return node.Of("RR", itoa(x.p.IssueID), "u"+itoa(x.who.ID))
		},
		"pullRequest": func(x *request) any { return x.p },
		"requestedReviewer": func(x *request) any {
			if x.team != nil {
				return x.team
			}
			return x.who
		},
		"asCodeOwner": func(e *E, x *request) any {
			u, t := int64(0), int64(0)
			if x.team != nil {
				t = x.team.ID
			} else {
				u = x.who.ID
			}
			return e.S.DB.Has(e.ctx, "SELECT 1 FROM review_requests WHERE issue_id=? AND user_id=? AND team_id=? AND owner=1", x.p.IssueID, u, t)
		},
	})

	// Comments.
	def[*comment]("IssueComment", map[string]any{
		"issue": func(e *E, c *comment) any { return e.issueRow(c.c.SubjectID) },
		"pullRequest": func(e *E, c *comment) any {
			if i := e.issueRow(c.c.SubjectID); i.IsPull {
				return e.pull(i)
			}
			return nil
		},
		"isPinned":     func(c *comment) any { return c.c.Pinned },
		"viewerCanPin": func(e *E, c *comment) any { return !c.c.Pinned && e.can(c.r, core.Triage, "issues") }, "viewerCanUnpin": func(e *E, c *comment) any { return c.c.Pinned && e.can(c.r, core.Triage, "issues") },
	})
	def[*comment]("CommitComment", map[string]any{"commit": func(e *E, c *comment) any { return e.commit(c.r, c.c.CommitID) }, "path": func(c *comment) any { return c.c.Path }, "position": func(c *comment) any {
		if c.c.Line == 0 {
			return nil
		}
		return c.c.Line
	}})
	def[*comment]("GistComment", map[string]any{"databaseId": func(c *comment) any { return c.c.ID }, "gist": func(e *E, c *comment) any { return first(db.ByID[core.Snippet](e.ctx, e.S.DB, c.c.SubjectID)) }})
	zero := func(n int64) any {
		if n == 0 {
			return nil
		}
		return n
	}
	def[*comment]("PullRequestReviewComment", map[string]any{
		"path": func(c *comment) any { return c.c.Path }, "line": func(c *comment) any { return zero(c.c.Line) }, "startLine": func(c *comment) any { return zero(c.c.StartLine) }, "originalLine": func(c *comment) any { return zero(c.c.OrigLine) }, "originalStartLine": func(c *comment) any { return zero(c.c.OrigStartLine) },
		"diffHunk": func(c *comment) any { return kept(c.c.Hunk) }, "draftedAt": func(c *comment) any { return c.c.CreatedAt }, "outdated": func(c *comment) any { return c.c.Line == 0 && c.c.SubjectType != "file" }, "subjectType": func(c *comment) any { return oneOf(c.c.SubjectType, "line") },
		"state":  func(c *comment) any { return map[bool]string{true: "PENDING", false: "SUBMITTED"}[c.c.Pending] },
		"commit": func(e *E, c *comment) any { return e.commit(c.r, c.c.CommitID) }, "originalCommit": func(e *E, c *comment) any { return e.commit(c.r, c.c.OrigCommitID) },
		"pullRequest": func(e *E, c *comment) any { return e.pull(e.issueRow(c.c.SubjectID)) },
		"pullRequestReview": func(e *E, c *comment) any {
			v, err := db.ByID[core.Review](e.ctx, e.S.DB, c.c.ReviewID)
			if err != nil {
				return nil
			}
			return &review{c.r, v}
		},
		"replyTo": func(e *E, c *comment) any {
			if c.c.ReplyTo == 0 {
				return nil
			}
			x, err := db.ByID[core.Comment](e.ctx, e.S.DB, c.c.ReplyTo)
			if err != nil {
				return nil
			}
			return &comment{c.r, x}
		},
	})
	def[*review]("PullRequestReview", map[string]any{
		"state": func(v *review) any { return v.v.State }, "submittedAt": func(v *review) any { return v.v.SubmittedAt }, "commit": func(e *E, v *review) any { return e.commit(v.r, v.v.CommitID) },
		"pullRequest": func(e *E, v *review) any { return e.pull(e.issueRow(v.v.IssueID)) }, "authorCanPushToRepository": func(e *E, v *review) any { return e.S.UserRole(e.ctx, e.user(v.v.AuthorID), v.r) >= core.Write },
		"onBehalfOf": func(v *review) any { return mem([]any{}) },
		"comments": func(e *E, v *review) any {
			return rows(e, "WHERE t.review_id=? AND (t.pending=0 OR t.author_id=?)", "t.id", []any{v.v.ID, e.me()}, func(c *core.Comment) *comment { return &comment{v.r, c} })
		},
	})
	line := func(f func(c *core.Comment) any) func(t *thread) any {
		return func(t *thread) any {
			if len(t.cs) == 0 {
				return nil
			}
			return f(t.cs[0])
		}
	}
	canResolve := func(e *E, t *thread) bool {
		return e.me() != 0 && (e.can(t.r, core.Write, "pull_requests") || e.issueRow(t.t.IssueID).AuthorID == e.me() || len(t.cs) > 0 && t.cs[0].AuthorID == e.me())
	}
	def[*thread]("PullRequestReviewThread", map[string]any{
		"id": func(t *thread) any { return node.ID("PRRT", t.t.ID) }, "path": func(t *thread) any { return t.t.Path }, "isResolved": func(t *thread) any { return t.t.ResolvedBy != 0 }, "isCollapsed": func(t *thread) any { return t.t.ResolvedBy != 0 }, "isOutdated": func(t *thread) any { return t.t.Outdated },
		"resolvedBy": func(e *E, t *thread) any { return e.human(t.t.ResolvedBy) }, "pullRequest": func(e *E, t *thread) any { return e.pull(e.issueRow(t.t.IssueID)) }, "repository": func(t *thread) any { return t.r },
		"line": line(func(c *core.Comment) any { return zero(c.Line) }), "startLine": line(func(c *core.Comment) any { return zero(c.StartLine) }), "originalLine": line(func(c *core.Comment) any { return zero(c.OrigLine) }), "originalStartLine": line(func(c *core.Comment) any { return zero(c.OrigStartLine) }),
		"diffSide": func(t *thread) any {
			if len(t.cs) == 0 || t.cs[0].Side == "" {
				return "RIGHT"
			}
			return t.cs[0].Side
		},
		"startDiffSide": line(func(c *core.Comment) any { return c.StartSide }),
		"subjectType": func(t *thread) any {
			if len(t.cs) == 0 {
				return "LINE"
			}
			return oneOf(t.cs[0].SubjectType, "line")
		},
		"comments": func(t *thread) any {
			return mem(wrap(t.cs, func(c *core.Comment) *comment { return &comment{t.r, c} }))
		},
		"viewerCanReply": func(e *E, t *thread) any { return e.me() != 0 && !e.issueRow(t.t.IssueID).Locked }, "viewerCanResolve": func(e *E, t *thread) any { return t.t.ResolvedBy == 0 && canResolve(e, t) }, "viewerCanUnresolve": func(e *E, t *thread) any { return t.t.ResolvedBy != 0 && canResolve(e, t) },
	})

	// Labels and milestones.
	def[*label]("Label", links(map[string]any{
		"id": func(l *label) any { return node.ID("LA", l.l.ID) }, "name": func(l *label) any { return l.l.Name }, "color": func(l *label) any { return l.l.Color }, "description": func(l *label) any { return l.l.Desc }, "isDefault": func(l *label) any { return l.l.Standard }, "repository": func(l *label) any { return l.r },
		"issues": func(e *E, l *label, a A) any {
			return e.issueList(core.IssueFilter{Repo: l.r.ID, All: true, Where: "t.id IN (SELECT issue_id FROM issue_labels WHERE label_id=?)", Args: []any{l.l.ID}}, a, false)
		},
		"pullRequests": func(e *E, l *label, a A) any {
			return e.issueList(core.IssueFilter{Repo: l.r.ID, All: true, Where: "t.id IN (SELECT issue_id FROM issue_labels WHERE label_id=?)", Args: []any{l.l.ID}}, a, true)
		},
	}, func(e *E, l *label) string { return "/" + l.r.Full() + "/labels/" + esc(l.l.Name) }))
	def[*milestone]("Milestone", links(map[string]any{
		"id": func(m *milestone) any { return node.ID("MI", m.m.ID) }, "number": func(m *milestone) any { return m.m.Number }, "title": func(m *milestone) any { return m.m.Title }, "description": func(m *milestone) any { return m.m.Desc }, "descriptionHTML": func(e *E, m *milestone) any { return e.html(m.r, m.m.Desc, "") },
		"state": func(m *milestone) any { return m.m.State }, "closed": func(m *milestone) any { return m.m.State == "closed" }, "closedAt": func(m *milestone) any { return m.m.ClosedAt }, "createdAt": func(m *milestone) any { return m.m.CreatedAt }, "updatedAt": func(m *milestone) any { return m.m.UpdatedAt }, "dueOn": func(m *milestone) any { return m.m.DueOn },
		"creator": func(e *E, m *milestone) any { return e.user(m.m.CreatorID) }, "openIssueCount": func(m *milestone) any { return m.m.OpenIssues }, "closedIssueCount": func(m *milestone) any { return m.m.ClosedIssues }, "progressPercentage": func(m *milestone) any { return float64(m.m.Percent()) }, "repository": func(m *milestone) any { return m.r },
		"issues": func(e *E, m *milestone, a A) any {
			return e.issueList(core.IssueFilter{Repo: m.r.ID, All: true, Where: "t.milestone_id=?", Args: []any{m.m.ID}}, a, false)
		},
		"pullRequests": func(e *E, m *milestone, a A) any {
			return e.issueList(core.IssueFilter{Repo: m.r.ID, All: true, Where: "t.milestone_id=?", Args: []any{m.m.ID}}, a, true)
		},
		"viewerCanClose": func(e *E, m *milestone) any { return e.can(m.r, core.Write, "issues") }, "viewerCanReopen": func(e *E, m *milestone) any { return e.can(m.r, core.Write, "issues") },
	}, func(e *E, m *milestone) string { return "/" + m.r.Full() + "/milestone/" + itoa(m.m.Number) }))

	// Timeline entries.
	var names []string
	for _, t := range eventTypes {
		names = append(names, t)
	}
	def[*event](strings.Join(names, " "), map[string]any{
		"id": func(x *event) any { return node.ID("EV", x.e.ID) }, "actor": func(e *E, x *event) any { return e.user(x.e.ActorID) }, "createdAt": func(x *event) any { return x.e.CreatedAt },
	})
	subject := func(e *E, x *event) any { return e.asIssue(x.i) }
	pr := func(e *E, x *event) any { return e.pull(x.i) }
	def[*event]("LabeledEvent UnlabeledEvent", map[string]any{"labelable": subject, "label": func(e *E, x *event) any {
		m, _ := x.e.Data.V["label"].(map[string]any)
		n, _ := m["name"].(string)
		if l, err := e.S.Label(e.ctx, x.r.ID, n); err == nil {
			return &label{x.r, l}
		}
		c, _ := m["color"].(string)
		return &label{x.r, &core.Label{Name: n, Color: c, RepoID: x.r.ID}}
	}})
	def[*event]("AssignedEvent UnassignedEvent", map[string]any{"assignable": subject, "assignee": func(e *E, x *event) any { return e.user(x.e.Num("assignee")) }, "user": func(e *E, x *event) any { return e.human(x.e.Num("assignee")) }})
	def[*event]("MilestonedEvent DemilestonedEvent", map[string]any{"milestoneTitle": func(x *event) any { return kept(x.e.Str("milestone")) }, "subject": subject})
	def[*event]("RenamedTitleEvent", map[string]any{"previousTitle": func(x *event) any { return kept(x.e.Str("from")) }, "currentTitle": func(x *event) any { return kept(x.e.Str("to")) }, "subject": subject})
	path := func(e *E, x *event) string { return e.post(e.asIssue(x.i)).path + "#event-" + itoa(x.e.ID) }
	def[*event]("ClosedEvent MergedEvent CrossReferencedEvent ReviewDismissedEvent ReadyForReviewEvent ConvertToDraftEvent", links(map[string]any{}, path))
	def[*event]("ClosedEvent", map[string]any{"closable": subject, "stateReason": func(x *event) any { return x.e.Str("state_reason") }, "closer": func(e *E, x *event) any {
		if x.e.CommitID == "" {
			return nil
		}
		if l, _ := e.S.PullsWith(e.ctx, x.r, x.e.CommitID); len(l) > 0 && !x.i.IsPull {
			return l[0]
		}
		return e.commit(x.r, x.e.CommitID)
	}})
	def[*event]("ReopenedEvent", map[string]any{"closable": subject, "stateReason": func(x *event) any { return x.e.Str("state_reason") }})
	def[*event]("LockedEvent", map[string]any{"lockable": subject, "lockReason": func(x *event) any { return x.e.Str("lock_reason") }})
	def[*event]("UnlockedEvent", map[string]any{"lockable": subject})
	def[*event]("PinnedEvent UnpinnedEvent TransferredEvent", map[string]any{"issue": func(x *event) any { return x.i }})
	def[*event]("TransferredEvent", map[string]any{"fromRepository": func(e *E, x *event) any {
		o, n, _ := strings.Cut(x.e.Str("from"), "/")
		return first(e.S.Repo(e.ctx, o, n, core.Read, "metadata"))
	}})
	def[*event]("MergedEvent HeadRefDeletedEvent HeadRefRestoredEvent HeadRefForcePushedEvent BaseRefChangedEvent ReviewRequestedEvent ReviewRequestRemovedEvent ReviewDismissedEvent ReadyForReviewEvent ConvertToDraftEvent AutoMergeEnabledEvent AutoMergeDisabledEvent AddedToMergeQueueEvent RemovedFromMergeQueueEvent", map[string]any{"pullRequest": pr})
	def[*event]("MergedEvent", map[string]any{"commit": func(e *E, x *event) any { return e.commit(x.r, x.e.CommitID) }, "mergeRefName": func(x *event) any { return kept(x.e.Str("base")) }, "mergeRef": func(e *E, x *event) any { return e.branch(x.r, x.e.Str("base")) }})
	def[*event]("ReferencedEvent", map[string]any{"subject": subject, "commit": func(e *E, x *event) any { return e.commit(e.seen(x.e.Num("repo")), x.e.CommitID) }, "commitRepository": func(e *E, x *event) any { return e.seen(x.e.Num("repo")) }, "isCrossRepository": func(x *event) any { return x.e.Num("repo") != x.r.ID }, "isDirectReference": true})
	def[*event]("CrossReferencedEvent", map[string]any{
		"referencedAt": func(x *event) any { return x.e.CreatedAt }, "target": subject, "source": func(e *E, x *event) any { return e.issue(x.e.Num("source")) }, "willCloseTarget": func(x *event) any { b, _ := x.e.Data.V["closes"].(bool); return b },
		"isCrossRepository": func(e *E, x *event) any { return e.issueRow(x.e.Num("source")).RepoID != x.r.ID },
	})
	def[*event]("HeadRefDeletedEvent", map[string]any{"headRefName": func(x *event) any { return kept(x.e.Str("ref")) }, "headRef": func(e *E, x *event) any { return e.branch(x.r, x.e.Str("ref")) }})
	def[*event]("HeadRefForcePushedEvent", map[string]any{"beforeCommit": func(e *E, x *event) any { return e.commit(x.r, x.e.Str("before")) }, "afterCommit": func(e *E, x *event) any { return e.commit(x.r, x.e.Str("after")) }, "ref": func(e *E, x *event) any {
		if p := e.pull(x.i); p != nil {
			return e.branch(e.seen(p.HeadRepoID), p.HeadRef)
		}
		return nil
	}})
	def[*event]("BaseRefChangedEvent", map[string]any{"databaseId": func(x *event) any { return x.e.ID }, "previousRefName": func(x *event) any { return kept(x.e.Str("from")) }, "currentRefName": func(x *event) any { return kept(x.e.Str("to")) }})
	def[*event]("ReviewRequestedEvent ReviewRequestRemovedEvent", map[string]any{"requestedReviewer": func(e *E, x *event) any {
		if id := x.e.Num("reviewer"); id != 0 {
			return e.user(id)
		}
		return first(db.ByID[core.Team](e.ctx, e.S.DB, x.e.Num("team")))
	}})
	def[*event]("ReviewDismissedEvent", map[string]any{"databaseId": func(x *event) any { return x.e.ID }, "dismissalMessage": func(x *event) any { return x.e.Str("message") }, "previousReviewState": func(x *event) any { return oneOf(x.e.Str("state"), "APPROVED") }, "review": func(e *E, x *event) any {
		v, err := db.ByID[core.Review](e.ctx, e.S.DB, x.e.Num("review"))
		if err != nil {
			return nil
		}
		return &review{x.r, v}
	}})
	def[*event]("IssueTypeAddedEvent IssueTypeRemovedEvent", map[string]any{"issueType": func(e *E, x *event) any {
		l, _ := e.S.IssueTypes(e.ctx, x.r.OwnerID)
		for _, t := range l {
			if t.Name == x.e.Str("name") {
				return t
			}
		}
		return nil
	}})
	for t, f := range map[string]string{"SubIssueAddedEvent SubIssueRemovedEvent": "subIssue", "ParentIssueAddedEvent ParentIssueRemovedEvent": "parent", "BlockedByAddedEvent BlockedByRemovedEvent": "blockingIssue", "BlockingAddedEvent BlockingRemovedEvent": "blockedIssue"} {
		def[*event](t, map[string]any{f: func(e *E, x *event) any {
			i, _ := e.issue(x.e.Num("issue")).(*core.Issue)
			return i
		}})
	}
	def[*event]("AddedToProjectV2Event RemovedFromProjectV2Event", map[string]any{"wasAutomated": false, "project": func(e *E, x *event) any { return first(e.S.ProjectByID(e.ctx, x.e.Num("project"))) }})
	def[*event]("AutoMergeEnabledEvent", map[string]any{"enabler": func(e *E, x *event) any { return e.human(x.e.ActorID) }})
	def[*event]("AutoMergeDisabledEvent", map[string]any{"disabler": func(e *E, x *event) any { return e.human(x.e.ActorID) }})
	def[*event]("AddedToMergeQueueEvent RemovedFromMergeQueueEvent", map[string]any{"enqueuer": func(e *E, x *event) any { return e.human(x.e.ActorID) }, "mergeQueue": func(e *E, x *event) any {
		if p := e.pull(x.i); p != nil {
			return e.queue(x.r, p.BaseRef)
		}
		return nil
	}})
	def[*event]("RemovedFromMergeQueueEvent", map[string]any{"reason": func(x *event) any { return x.e.Str("reason") }})
	_ = time.Now
}

func (e *E) latestReviews(p *core.Pull, opinion, writers bool) any {
	l, err := e.S.Reviews(e.ctx, p.IssueID)
	if err != nil {
		return err
	}
	r := e.repo(p.RepoID)
	last := map[int64]*core.Review{}
	var order []int64
	for _, v := range l {
		if v.State == "PENDING" || v.State == "DISMISSED" && !opinion {
			continue
		}
		if opinion && v.State != "APPROVED" && v.State != "CHANGES_REQUESTED" {
			if v.State == "DISMISSED" {
				delete(last, v.AuthorID)
			}
			continue
		}
		if last[v.AuthorID] == nil {
			order = append(order, v.AuthorID)
		}
		last[v.AuthorID] = v
	}
	out := []*review{}
	for _, id := range order {
		v := last[id]
		if v == nil || writers && e.S.UserRole(e.ctx, e.user(id), r) < core.Write {
			continue
		}
		last[id] = nil
		if !opinion && e.S.DB.Has(e.ctx, "SELECT 1 FROM review_requests WHERE issue_id=? AND user_id=?", p.IssueID, id) {
			continue
		}
		out = append(out, &review{r, v})
	}
	return mem(out)
}

func (e *E) stack(p *core.Pull) any {
	if p.StackID == 0 {
		return nil
	}
	s, err := db.ByID[core.Stack](e.ctx, e.S.DB, p.StackID)
	if err != nil {
		return nil
	}
	l, _ := e.S.StackPulls(e.ctx, s.ID)
	base := p.BaseRef
	if len(l) > 0 {
		base = l[0].BaseRef
	}
	f := F{"id": node.ID("STK", s.ID), "number": s.Number, "size": len(l), "baseRefName": base}
	f["entries"] = mem(wrap(l, func(x *core.Pull) F {
		if x.Issue == nil {
			x.Issue = e.issueRow(x.IssueID)
		}
		return F{"id": node.ID("STKE", x.ID), "position": x.StackPos, "pullRequest": x, "stack": f}
	}))
	return f
}
