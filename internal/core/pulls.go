package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/glob"
)

// PullOf loads the code half of a pull request.
func (a *Service) PullOf(ctx context.Context, i *Issue) (*Pull, error) {
	p, err := db.One[Pull](ctx, a.DB, "WHERE t.issue_id=?", i.ID)
	if err != nil {
		return nil, notFound(err)
	}
	p.Issue = i
	return p, nil
}

// PullsOf loads the code halves of many pull requests, by issue ID.
func (a *Service) PullsOf(ctx context.Context, is []*Issue) (map[int64]*Pull, error) {
	ids := []int64{}
	byID := map[int64]*Issue{}
	for _, i := range is {
		if i.IsPull {
			ids = append(ids, i.ID)
			byID[i.ID] = i
		}
	}
	out := map[int64]*Pull{}
	l, err := db.Many[Pull](ctx, a.DB, "WHERE t.issue_id IN (?)", ids)
	for _, p := range l {
		p.Issue = byID[p.IssueID]
		out[p.IssueID] = p
	}
	return out, err
}

// Pull finds a pull request by number.
func (a *Service) Pull(ctx context.Context, r *Repo, n int64) (*Pull, error) {
	i, err := a.IssueByNumber(ctx, r, n)
	if err != nil {
		return nil, err
	}
	if !i.IsPull {
		return nil, ErrNotFound
	}
	return a.PullOf(ctx, i)
}

// HeadRepo gives the repository a pull request comes from, or nil when it is
// gone or lives elsewhere.
func (a *Service) HeadRepo(ctx context.Context, p *Pull) *Repo {
	if p.HeadRepoID == 0 {
		return nil
	}
	r, err := a.RepoByID(ctx, p.HeadRepoID)
	if err != nil {
		return nil
	}
	return r
}

// NewPull is a request for a pull request.
type NewPull struct {
	NewIssue
	Head      string // branch, owner:branch or owner:repo:branch
	HeadRepo  string // name, when an owner has several forks
	Base      string
	Draft     bool
	MaintEdit bool
	Reviewers []string

	// For a branch on another instance.
	HeadURL string
	HeadID  string
}

// FindHead resolves "owner:branch" against the forks of a repository.
func (a *Service) FindHead(ctx context.Context, r *Repo, head, name string) (*Repo, string, error) {
	bad := Invalid("PullRequest", "head", "invalid", "There is no branch %q to take changes from.", head)
	owner, branch, ok := strings.Cut(head, ":")
	if !ok {
		return r, head, nil
	}
	if n, b, two := strings.Cut(branch, ":"); two {
		name, branch = n, b
	}
	if strings.EqualFold(owner, a.Owner(ctx, r).Login) && (name == "" || strings.EqualFold(name, r.Name)) {
		return r, branch, nil
	}
	u, err := a.UserByLogin(ctx, owner)
	if err != nil {
		return nil, "", bad
	}
	src := r.SourceID
	if src == 0 {
		src = r.ID
	}
	q, args := "WHERE t.owner_id=? AND (t.id=? OR t.source_id=?)", []any{u.ID, src, src}
	if name != "" {
		q += " AND t.lower_name=?"
		_, n, has := strings.Cut(name, "/")
		if !has {
			n = name
		}
		args = append(args, lower(n))
	}
	l, err := db.Many[Repo](ctx, a.DB, q+" ORDER BY t.id", args...)
	if err != nil || len(l) == 0 {
		return nil, "", bad
	}
	for _, h := range l {
		a.Owner(ctx, h)
		if _, err := a.Git(h).Branch(branch); err == nil && a.Need(ctx, h, Read, "contents") == nil {
			return h, branch, nil
		}
	}
	return nil, "", bad
}

// MayPull tells why the viewer can't open pull requests here, if so.
func (a *Service) MayPull(ctx context.Context, r *Repo) error {
	if err := a.mayTalk(ctx, r, &Issue{IsPull: true}); err != nil {
		return err
	}
	if r.Settings.V.PullsByWrite && a.Role(ctx, From(ctx), r) < Write {
		return Forbid("Only collaborators can open pull requests here.")
	}
	return nil
}

// CreatePull opens a pull request.
func (a *Service) CreatePull(ctx context.Context, r *Repo, n NewPull) (*Pull, error) {
	if !a.PullsOn(r) {
		return nil, Bad(404, "Pull requests are disabled for this repository")
	}
	i := &Issue{RepoID: r.ID, IsPull: true, State: "open", Body: n.Body, RemoteURL: n.RemoteURL}
	if err := a.MayPull(ctx, r); err != nil {
		return nil, err
	}
	if i.Title = strings.TrimSpace(n.Title); i.Title == "" {
		return nil, Invalid("PullRequest", "title", "missing_field", "A pull request needs a title.")
	}
	g := a.Git(r)
	base, err := g.Branch(n.Base)
	if err != nil {
		return nil, Invalid("PullRequest", "base", "invalid", "There is no branch %q to merge into.", n.Base)
	}
	p := &Pull{RepoID: r.ID, BaseRef: n.Base, BaseID: base, Draft: n.Draft, MaintEdit: n.MaintEdit, Mergeable: "unknown", HeadURL: n.HeadURL}
	if n.HeadURL != "" {
		p.HeadRef, p.HeadID = strings.TrimPrefix(n.Head, "refs/heads/"), n.HeadID
		p.HeadOwnerID = n.Author.ID
	} else {
		h, branch, err := a.FindHead(ctx, r, n.Head, n.HeadRepo)
		if err != nil {
			return nil, err
		}
		if p.HeadID, err = a.Git(h).Branch(branch); err != nil {
			return nil, Invalid("PullRequest", "head", "invalid", "There is no branch %q to take changes from.", n.Head)
		}
		if h.Format != r.Format {
			return nil, Bad(422, "%s uses %s and %s uses %s, so git can't move commits between them.", h.Full(), h.Format, r.Full(), r.Format)
		}
		p.HeadRepoID, p.HeadRef, p.HeadOwnerID = h.ID, branch, h.OwnerID
		if h.ID == r.ID && branch == n.Base {
			return nil, Bad(422, "The base and head are the same branch.")
		}
		if h.ID != r.ID {
			if err := g.Fetch(ctx, a.Git(h).Path, nil, "+refs/heads/"+branch+":refs/internal/head/"+p.HeadID); err != nil {
				return nil, err
			}
			defer g.DeleteRef(ctx, "refs/internal/head/"+p.HeadID, "")
		}
		if a.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE p.repo_id=? AND p.head_repo_id=? AND p.head_ref=? AND p.base_ref=? AND i.state='open'", r.ID, h.ID, branch, n.Base) {
			return nil, Invalid("PullRequest", "", "custom", "A pull request already exists for %s:%s.", h.Owner.Login, branch)
		}
	}
	if err := a.measure(ctx, g, p); err != nil {
		return nil, err
	}
	if p.Commits == 0 {
		return nil, Invalid("PullRequest", "", "custom", "No commits between %s and %s", n.Base, p.HeadRef)
	}
	who := n.Author
	if who == nil {
		who = a.actor(ctx)
	}
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := a.insertIssue(ctx, r, i, n.NewIssue, p); err != nil {
			return err
		}
		if err := g.UpdateRef(ctx, fmt.Sprintf("refs/pull/%d/head", i.Number), p.HeadID, "", "pull request"); err != nil {
			return err
		}
		if err := db.Insert(ctx, a.DB, &PullVersion{PullID: p.ID, Number: 1, HeadID: p.HeadID, BaseID: p.MergeBase, PusherID: who.ID, CreatedAt: db.Now()}); err != nil {
			return err
		}
		a.tryMerge(ctx, g, p)
		if err := db.Save(ctx, a.DB, p); err != nil {
			return err
		}
		a.Emit(ctx, &Event{Name: "pull_request", Action: "opened", Repo: r, Issue: i, Pull: p, Sender: who, Quiet: n.Quiet})
		if !p.Draft && !n.Quiet {
			a.requestOwners(ctx, r, p, who)
		}
		if len(n.Reviewers) > 0 {
			return a.requestReviews(ctx, r, p, n.Reviewers, nil, who)
		}
		return nil
	})
	return p, err
}

// measure computes the merge base and the size of a pull request.
func (a *Service) measure(ctx context.Context, g *git.Repo, p *Pull) error {
	mb, err := g.MergeBase(ctx, p.BaseID, p.HeadID)
	if err != nil {
		return err
	}
	p.MergeBase = mb
	n, err := g.Count(ctx, git.LogOptions{Rev: p.HeadID, Not: []string{p.BaseID}})
	if err != nil {
		return err
	}
	p.Commits = int64(n)
	fs, err := g.Diff(ctx, mb, p.HeadID, git.DiffOptions{StatOnly: true})
	if err != nil {
		return err
	}
	add, del := git.Stat(fs)
	p.Additions, p.Deletions, p.Files = int64(add), int64(del), int64(len(fs))
	return nil
}

// tryMerge finds out whether a pull request merges cleanly and keeps the
// result as refs/pull/N/merge.
func (a *Service) tryMerge(ctx context.Context, g *git.Repo, p *Pull) {
	m, err := g.MergeTree(ctx, "", p.BaseID, p.HeadID)
	if err != nil {
		a.Log.Error("test merge", "error", err)
		return
	}
	ref := fmt.Sprintf("refs/pull/%d/merge", p.Issue.Number)
	if len(m.Conflicts) > 0 {
		p.Mergeable, p.Conflicts.V, p.TestID = "conflict", m.Conflicts, ""
		g.DeleteRef(ctx, ref, "")
		return
	}
	who := a.WebCommitter()
	id, err := g.CommitTree(ctx, m.Tree, []string{p.BaseID, p.HeadID}, who, who, fmt.Sprintf("Merge %s into %s", p.HeadID, p.BaseID), nil)
	if err != nil {
		a.Log.Error("test merge", "error", err)
		return
	}
	g.UpdateRef(ctx, ref, id, "", "test merge")
	p.Mergeable, p.Conflicts.V, p.TestID = "clean", nil, id
}

// Settle makes sure that a pull request's mergeability is known.
func (a *Service) Settle(ctx context.Context, r *Repo, p *Pull) {
	if p.Mergeable != "unknown" || p.Merged() || !p.Issue.Open() {
		return
	}
	a.tryMerge(ctx, a.Git(r), p)
	db.Save(ctx, a.DB, p, "mergeable", "conflicts", "test_id")
}

// refreshPulls updates the pull requests that come from or go into a branch.
func (a *Service) refreshPulls(ctx context.Context, r *Repo, branch string, push *Push, who *User) {
	// A merged one only cares whether its branch is there, as it was.
	which, args := " AND (p.merged_at=0 OR p.head_deleted=1 AND p.head_id=?)", []any{r.ID, branch, push.New}
	if push.Deleted() {
		which, args = " AND p.head_deleted=0", args[:2]
	}
	from, err := db.Many[Issue](ctx, a.DB, "JOIN pulls p ON p.issue_id=t.id WHERE p.head_repo_id=? AND p.head_ref=?"+which, args...)
	if err != nil {
		a.Log.Error("pull requests", "error", err)
		return
	}
	for _, i := range from {
		p, err := a.PullOf(ctx, i)
		if err != nil {
			continue
		}
		base, err := a.RepoByID(ctx, p.RepoID)
		if err != nil {
			continue
		}
		if push.Deleted() {
			p.HeadDeleted = true
			db.Save(ctx, a.DB, p, "head_deleted")
			a.addEvent(ctx, i, who, "head_ref_deleted", "", map[string]any{"ref": branch})
			if i.Open() {
				a.setState(As(ctx, who), base, i, "closed", "", "")
			}
			continue
		}
		if p.HeadDeleted {
			p.HeadDeleted = false
			db.Save(ctx, a.DB, p, "head_deleted")
			a.addEvent(ctx, i, who, "head_ref_restored", "", map[string]any{"ref": branch})
		}
		if i.Open() {
			a.syncPull(ctx, base, p, push, who)
		}
	}
	into, _ := db.Many[Issue](ctx, a.DB, "JOIN pulls p ON p.issue_id=t.id WHERE p.repo_id=? AND p.base_ref=? AND t.state='open'", r.ID, branch)
	for _, i := range into {
		p, err := a.PullOf(ctx, i)
		if err != nil {
			continue
		}
		if push.Deleted() {
			a.setState(As(ctx, who), r, i, "closed", "", "")
			continue
		}
		g := a.Git(r)
		p.BaseID, p.Mergeable = push.New, "unknown"
		if a.landed(ctx, r, p, push, who) {
			continue
		}
		a.measure(ctx, g, p)
		db.Save(ctx, a.DB, p, "base_id", "mergeable", "merge_base", "commits", "additions", "deletions", "files")
	}
}

// landed notices when the commits of a pull request reached its base some
// other way, such as a local merge that was pushed.
func (a *Service) landed(ctx context.Context, r *Repo, p *Pull, push *Push, who *User) bool {
	if push.Via != "push" || !a.Git(r).IsAncestor(ctx, p.HeadID, push.New) {
		return false
	}
	merge := push.New
	for _, c := range push.Commits {
		if slices.Contains(c.Parents, p.HeadID) {
			merge = c.ID
			break
		}
	}
	a.markMerged(ctx, r, p, merge, "merge", who)
	return true
}

// syncPull takes new commits into a pull request.
func (a *Service) syncPull(ctx context.Context, r *Repo, p *Pull, push *Push, who *User) {
	h := a.HeadRepo(ctx, p)
	g := a.Git(r)
	id := p.HeadID
	if h != nil {
		var err error
		if id, err = a.Git(h).Branch(p.HeadRef); err != nil {
			return
		}
		if h.ID != r.ID && id != p.HeadID {
			if err := g.Fetch(ctx, a.Git(h).Path, nil, "+refs/heads/"+p.HeadRef+":refs/internal/head/"+id); err != nil {
				a.Log.Error("fetching a pull request", "error", err)
				return
			}
			defer g.DeleteRef(ctx, "refs/internal/head/"+id, "")
		}
	}
	a.setHead(ctx, r, p, id, who)
}

// setHead moves a pull request to another head commit that the repository
// already has.
func (a *Service) setHead(ctx context.Context, r *Repo, p *Pull, id string, who *User) {
	g := a.Git(r)
	old := p.HeadID
	if b, err := g.Branch(p.BaseRef); err == nil {
		p.BaseID = b
	}
	if id == old {
		p.Mergeable = "unknown"
		a.measure(ctx, g, p)
		db.Save(ctx, a.DB, p)
		return
	}
	forced := !g.IsAncestor(ctx, old, id)
	oldBase := p.MergeBase
	g.UpdateRef(ctx, fmt.Sprintf("refs/pull/%d/head", p.Issue.Number), id, "", "push")
	p.HeadID, p.Mergeable = id, "unknown"
	if err := a.measure(ctx, g, p); err != nil {
		a.Log.Error("measuring a pull request", "error", err)
	}
	a.tryMerge(ctx, g, p)
	err := a.DB.Tx(ctx, func(ctx context.Context) error {
		if err := db.Save(ctx, a.DB, p); err != nil {
			return err
		}
		n, _ := a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM pull_versions WHERE pull_id=?", p.ID)
		// Keep every version, so that they can be compared later.
		g.UpdateRef(ctx, fmt.Sprintf("refs/internal/pull/%d/%d", p.Issue.Number, n-1), old, "", "version")
		db.Insert(ctx, a.DB, &PullVersion{PullID: p.ID, Number: n, HeadID: id, BaseID: p.MergeBase, Forced: forced, PusherID: who.ID, CreatedAt: db.Now()})
		if forced {
			a.addEvent(ctx, p.Issue, who, "head_ref_force_pushed", id, map[string]any{"before": old, "after": id, "version": n})
		}
		a.moveComments(ctx, g, p, old, oldBase)
		if p.AutoMerge.V != nil && a.UserRole(ctx, who, r) < Write {
			p.AutoMerge.V = nil // somebody else's code must not slip in
			a.addEvent(ctx, p.Issue, who, "auto_merge_disabled", "", nil)
			db.Save(ctx, a.DB, p, "auto_merge")
		}
		a.Dequeue(As(ctx, who), r, p, "NEW_COMMITS")
		a.dismissStale(ctx, r, p, old, oldBase)
		a.touch(ctx, p.Issue)
		if !p.Draft {
			a.requestOwners(ctx, r, p, who)
		}
		a.Emit(ctx, &Event{Name: "pull_request", Action: "synchronize", Repo: r, Issue: p.Issue, Pull: p, Sender: who, Extra: map[string]any{"before": old, "after": id}})
		return nil
	})
	if err != nil {
		a.Log.Error("updating a pull request", "error", err)
	}
}

// dismissStale drops approvals when the rules ask for it and the changes are
// really different. A plain rebase keeps them.
func (a *Service) dismissStale(ctx context.Context, r *Repo, p *Pull, oldHead, oldBase string) {
	rules, _ := a.RulesFor(ctx, r, "refs/heads/"+a.trunk(ctx, p))
	if !slices.ContainsFunc(rules, func(x ActiveRule) bool {
		return x.Type == "pull_request" && x.Bool("dismiss_stale_reviews_on_push")
	}) {
		return
	}
	g := a.Git(r)
	before, e1 := g.DiffText(ctx, oldBase, oldHead)
	after, e2 := g.DiffText(ctx, p.MergeBase, p.HeadID)
	if e1 == nil && e2 == nil && string(before) == string(after) {
		return
	}
	l, _ := db.Many[Review](ctx, a.DB, "WHERE t.issue_id=? AND t.state='APPROVED'", p.IssueID)
	for _, rv := range l {
		rv.State, rv.DismissMsg = "DISMISSED", "New commits were pushed."
		db.Save(ctx, a.DB, rv, "state", "dismiss_message")
		a.addEvent(ctx, p.Issue, a.UserByID(ctx, rv.AuthorID), "review_dismissed", "", map[string]any{"review": rv.ID, "message": rv.DismissMsg})
	}
}

// moveComments keeps review comments at their lines after a push. A line that
// changed makes its comment outdated.
func (a *Service) moveComments(ctx context.Context, g *git.Repo, p *Pull, oldHead, oldBase string) {
	cs, _ := db.Many[Comment](ctx, a.DB, "WHERE t.kind='review' AND t.subject_id=? AND t.line>0", p.IssueID)
	diffs := map[string][]*git.FileDiff{}
	load := func(from, to string) []*git.FileDiff {
		k := from + to
		if _, ok := diffs[k]; !ok {
			diffs[k], _ = g.Diff(ctx, from, to, git.DiffOptions{Context: 1})
		}
		return diffs[k]
	}
	for _, c := range cs {
		from, to := oldHead, p.HeadID
		if c.Side == "LEFT" {
			from, to = oldBase, p.MergeBase
		}
		if from == to {
			continue
		}
		for _, f := range load(from, to) {
			if f.Old != c.Path {
				continue
			}
			if f.Status == "removed" {
				c.Line, c.StartLine = 0, 0
				break
			}
			c.Path = f.New
			c.Line = MapLine(f, c.Line)
			if c.StartLine > 0 && c.Line > 0 {
				if c.StartLine = MapLine(f, c.StartLine); c.StartLine == 0 {
					c.Line = 0
				}
			}
			break
		}
		if c.Line == 0 {
			a.DB.Exec(ctx, "UPDATE threads SET outdated=1 WHERE id=?", c.ThreadID)
		} else {
			c.CommitID = p.HeadID
		}
		db.Save(ctx, a.DB, c, "path", "line", "start_line", "commit_id")
	}
}

// MapLine follows a line of the old file into the new one. 0 means it was
// changed or removed.
func MapLine(f *git.FileDiff, line int64) int64 {
	shift := 0
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			switch l.Kind {
			case '-':
				if int64(l.Old) == line {
					return 0
				}
			case ' ':
				if int64(l.Old) == line {
					return int64(l.New)
				}
			}
		}
		if int64(h.OldStart+h.OldLines) <= line {
			shift = h.NewStart + h.NewLines - h.OldStart - h.OldLines
		}
	}
	return line + int64(shift)
}

func (a *Service) mayReopen(ctx context.Context, r *Repo, p *Pull) error {
	h := a.HeadRepo(ctx, p)
	if h == nil && p.HeadURL == "" {
		return Invalid("PullRequest", "state", "invalid", "state cannot be changed. The repository that submitted this pull request has been deleted.")
	}
	if h != nil {
		if _, err := a.Git(h).Branch(p.HeadRef); err != nil {
			return Invalid("PullRequest", "state", "invalid", "state cannot be changed. The %s branch has been deleted.", p.HeadRef)
		}
	}
	if _, err := a.Git(r).Branch(p.BaseRef); err != nil {
		return Invalid("PullRequest", "state", "invalid", "state cannot be changed. The %s branch has been deleted.", p.BaseRef)
	}
	return nil
}

// SetDraft turns a pull request into a draft, or marks it ready.
func (a *Service) SetDraft(ctx context.Context, r *Repo, p *Pull, on bool) error {
	if err := a.needIssue(ctx, r, p.Issue, Write, true); err != nil {
		return err
	}
	if p.Draft == on {
		return nil
	}
	p.Draft = on
	who := a.actor(ctx)
	if on {
		a.Dequeue(ctx, r, p, "DRAFT")
	}
	act := map[bool]string{true: "converted_to_draft", false: "ready_for_review"}[on]
	a.addEvent(ctx, p.Issue, who, map[bool]string{true: "convert_to_draft", false: "ready_for_review"}[on], "", nil)
	a.Emit(ctx, &Event{Name: "pull_request", Action: act, Repo: r, Issue: p.Issue, Pull: p, Sender: who})
	if !on {
		a.requestOwners(ctx, r, p, who)
	}
	return db.Save(ctx, a.DB, p, "draft")
}

// SetBase changes the branch a pull request goes into.
func (a *Service) SetBase(ctx context.Context, r *Repo, p *Pull, base string) error {
	if err := a.needIssue(ctx, r, p.Issue, Write, true); err != nil {
		return err
	}
	if base == p.BaseRef {
		return nil
	}
	if p.Merged() || !p.Issue.Open() {
		return Bad(422, "Only open pull requests can change their base.")
	}
	return a.setBase(ctx, r, p, base, a.actor(ctx))
}

func (a *Service) setBase(ctx context.Context, r *Repo, p *Pull, base string, who *User) error {
	g := a.Git(r)
	id, err := g.Branch(base)
	if err != nil {
		return Invalid("PullRequest", "base", "invalid", "There is no branch %q to merge into.", base)
	}
	if p.HeadRepoID == r.ID && p.HeadRef == base {
		return Bad(422, "The base and head are the same branch.")
	}
	old := p.BaseRef
	a.Dequeue(As(ctx, who), r, p, "BASE_CHANGED")
	p.BaseRef, p.BaseID = base, id
	if err := a.measure(ctx, g, p); err != nil {
		return err
	}
	a.tryMerge(ctx, g, p)
	a.addEvent(ctx, p.Issue, who, "base_ref_changed", "", map[string]any{"from": old, "to": base})
	a.Emit(ctx, &Event{Name: "pull_request", Action: "edited", Repo: r, Issue: p.Issue, Pull: p, Sender: who, Extra: map[string]any{"changes": map[string]any{"base": map[string]any{"ref": map[string]any{"from": old}}}}})
	return db.Save(ctx, a.DB, p)
}

// Requirements says what stands between a pull request and its base.
type Requirements struct {
	Approvals     int
	NeedApprovals int
	Approvers     []*User
	Objectors     []*User
	Decision      string // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or empty
	Owners        []string
	Checks        []*Check
	Rollup        string
	Unresolved    int
	NeedResolved  bool
	Behind        int
	NeedCurrent   bool
	NeedLinear    bool
	NeedQueue     bool
	QueueMethod   string // how the queue merges, where its rule says so
	Methods       []string
	Problems      []string
	State         string // CLEAN, BLOCKED, BEHIND, DIRTY, DRAFT, UNSTABLE, UNKNOWN
	CanBypass     bool
	Below         []*Pull // open pull requests that a stack merges first
}

// OK reports whether the merge can go ahead without bypassing anything.
func (q *Requirements) OK() bool { return len(q.Problems) == 0 }

// trunk is the branch that a pull request finally lands in.
func (a *Service) trunk(ctx context.Context, p *Pull) string {
	if p.StackID != 0 {
		if l, _ := a.StackPulls(ctx, p.StackID); len(l) > 0 {
			return l[0].BaseRef
		}
	}
	return p.BaseRef
}

// Requirements works out everything that a merge needs.
func (a *Service) Requirements(ctx context.Context, r *Repo, p *Pull) (*Requirements, error) {
	q := &Requirements{}
	a.Settle(ctx, r, p)
	trunk := a.trunk(ctx, p)
	rules, err := a.RulesFor(ctx, r, "refs/heads/"+trunk)
	if err != nil {
		return nil, err
	}
	s := r.Settings.V
	for _, m := range []struct {
		n   string
		off bool
	}{{"merge", s.NoMergeCommit}, {"squash", s.NoSquash}, {"rebase", s.NoRebase}} {
		if !m.off {
			q.Methods = append(q.Methods, m.n)
		}
	}
	if q.Checks, err = a.Checks(ctx, r.ID, p.HeadID); err != nil {
		return nil, err
	}
	latest, err := a.latestReviews(ctx, p.IssueID)
	if err != nil {
		return nil, err
	}
	lastPusher := int64(0)
	if v, err := db.One[PullVersion](ctx, a.DB, "WHERE t.pull_id=? ORDER BY t.number DESC", p.ID); err == nil {
		lastPusher = v.PusherID
	}
	otherApproval := false
	for _, rv := range latest {
		u := a.UserByID(ctx, rv.AuthorID)
		if a.UserRole(ctx, u, r) < Write {
			continue
		}
		switch rv.State {
		case "APPROVED":
			q.Approvals++
			q.Approvers = append(q.Approvers, u)
			otherApproval = otherApproval || u.ID != lastPusher
		case "CHANGES_REQUESTED":
			q.Objectors = append(q.Objectors, u)
		}
	}
	n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM threads t WHERE t.issue_id=? AND t.resolved_by=0 AND EXISTS (SELECT 1 FROM comments c WHERE c.thread_id=t.id AND c.pending=0)", p.IssueID)
	q.Unresolved = int(n)
	_, q.Behind, _ = a.Git(r).AheadBehind(ctx, p.BaseID, p.HeadID)
	needReview, needOwners, needLast := false, false, false
	bypass := map[int64]bool{}
	q.CanBypass = true
	for _, x := range rules {
		if _, ok := bypass[x.Set.ID]; !ok {
			bypass[x.Set.ID] = a.Bypasses(ctx, r, x.Set, true)
			q.CanBypass = q.CanBypass && bypass[x.Set.ID]
		}
		switch x.Type {
		case "pull_request":
			needReview = true
			q.NeedApprovals = max(q.NeedApprovals, int(x.Num("required_approving_review_count")))
			needOwners = needOwners || x.Bool("require_code_owner_review")
			needLast = needLast || x.Bool("require_last_push_approval")
			q.NeedResolved = q.NeedResolved || x.Bool("required_review_thread_resolution")
			if ms := x.List("allowed_merge_methods"); len(ms) > 0 {
				q.Methods = slices.DeleteFunc(q.Methods, func(m string) bool { return !slices.Contains(ms, m) })
			}
		case "thread_resolution":
			q.NeedResolved = true
		case "required_status_checks":
			q.NeedCurrent = q.NeedCurrent || x.Bool("strict_required_status_checks_policy")
			for _, n := range RequiredChecks(x.Rule) {
				i := slices.IndexFunc(q.Checks, func(c *Check) bool { return c.Name == n })
				if i < 0 {
					q.Checks = append(q.Checks, &Check{Name: n, State: "expected", Desc: "Waiting for this to be reported", Required: true})
				} else {
					q.Checks[i].Required = true
				}
			}
		case "required_linear_history":
			q.NeedLinear = true
			q.Methods = slices.DeleteFunc(q.Methods, func(m string) bool { return m == "merge" })
		case "merge_queue":
			q.NeedQueue, q.QueueMethod = a.Cfg.Components.MergeQueue, strings.ToLower(x.Str("merge_method"))
		case "required_deployments":
			for _, e := range x.List("required_deployment_environments") {
				if !a.DB.Has(ctx, "SELECT 1 FROM deployments d JOIN deployment_statuses s ON s.deployment_id=d.id WHERE d.repo_id=? AND d.commit_id=? AND d.environment=? AND s.state='success'", r.ID, p.HeadID, e) {
					q.Problems = append(q.Problems, "It has to be deployed to "+e+" first.")
				}
			}
		case "update":
			q.Problems = append(q.Problems, trunk+" is locked.")
		case "restrict_pushes":
			if !a.inActorList(ctx, x.Rule) && !bypass[x.Set.ID] {
				q.Problems = append(q.Problems, "You aren't on the list of people who can push to "+trunk+".")
			}
		}
	}
	q.CanBypass = q.CanBypass && len(rules) > 0
	q.Rollup = Rollup(q.Checks)
	if needOwners {
		q.Owners = a.missingOwners(ctx, r, p, q.Approvers)
	}
	switch {
	case len(q.Objectors) > 0:
		q.Decision = "CHANGES_REQUESTED"
	case needReview && (q.Approvals < q.NeedApprovals || len(q.Owners) > 0 || needLast && !otherApproval):
		q.Decision = "REVIEW_REQUIRED"
	case q.Approvals > 0 && (needReview && q.NeedApprovals > 0 || !needReview):
		q.Decision = "APPROVED"
	}
	if p.StackID != 0 {
		l, _ := a.StackPulls(ctx, p.StackID)
		for _, o := range l {
			if o.StackPos < p.StackPos && o.Issue.Open() {
				q.Below = append(q.Below, o)
			}
		}
	}
	add := func(format string, args ...any) { q.Problems = append(q.Problems, fmt.Sprintf(format, args...)) }
	if needReview {
		if len(q.Objectors) > 0 {
			add("%s requested changes.", q.Objectors[0].Login)
		}
		if d := q.NeedApprovals - q.Approvals; d > 0 {
			add("%d more approving review%s needed.", d, map[bool]string{true: " is", false: "s are"}[d == 1])
		}
		if len(q.Owners) > 0 {
			add("Waiting for a review from the code owners: %s.", strings.Join(q.Owners, ", "))
		}
		if needLast && !otherApproval {
			add("Someone other than the last pusher has to approve.")
		}
	}
	if q.NeedResolved && q.Unresolved > 0 {
		add("%d conversation%s must be resolved.", q.Unresolved, map[bool]string{true: "", false: "s"}[q.Unresolved == 1])
	}
	for _, c := range q.Checks {
		if c.Required && !c.Passed() {
			how := map[string]string{"expected": "hasn't reported yet", "queued": "hasn't started yet", "pending": "is still running", "in_progress": "is still running", "failure": "failed", "error": "failed", "timed_out": "took too long", "cancelled": "was stopped"}[c.State]
			if how == "" {
				how = "says: " + strings.ReplaceAll(c.State, "_", " ")
			}
			add("The check %s is required and %s.", c.Name, how)
		}
	}
	behind := q.NeedCurrent && q.Behind > 0
	if behind && !q.NeedQueue {
		add("The branch is out of date with %s.", p.BaseRef)
	}
	if len(q.Methods) == 0 {
		add("The settings allow no way of merging.")
	}
	switch {
	case p.Merged() || !p.Issue.Open():
		q.State = "UNKNOWN"
	case p.Mergeable == "conflict":
		q.State = "DIRTY"
		add("There are conflicts with %s.", p.BaseRef)
	case p.Draft:
		q.State = "DRAFT"
		add("It is still a draft.")
	case p.Mergeable == "unknown":
		q.State = "UNKNOWN"
	case behind && len(q.Problems) == 1:
		q.State = "BEHIND"
	case len(q.Problems) > 0:
		q.State = "BLOCKED"
	case q.Rollup == "failure" || q.Rollup == "pending":
		q.State = "UNSTABLE"
	default:
		q.State = "CLEAN"
	}
	if p.Mergeable == "conflict" || p.Draft {
		q.CanBypass = false
	}
	return q, nil
}

func (a *Service) latestReviews(ctx context.Context, issueID int64) (map[int64]*Review, error) {
	l, err := db.Many[Review](ctx, a.DB, "WHERE t.issue_id=? AND t.state IN ('APPROVED','CHANGES_REQUESTED','DISMISSED') ORDER BY t.submitted_at, t.id", issueID)
	out := map[int64]*Review{}
	for _, r := range l {
		out[r.AuthorID] = r
	}
	return out, err
}

// owners lists who owns the changed files, as entries of the owners file.
func (a *Service) ownersOf(ctx context.Context, r *Repo, p *Pull) map[string][]string {
	o := a.CodeOwners(r, a.trunk(ctx, p))
	if o == nil {
		return nil
	}
	fs, err := a.Git(r).Diff(ctx, p.MergeBase, p.HeadID, git.DiffOptions{StatOnly: true, MaxFiles: 3000})
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, f := range fs {
		for _, n := range []string{f.Old, f.New} {
			if l := o.For(n); len(l) > 0 {
				out[strings.Join(l, " ")] = l
			}
		}
	}
	return out
}

func (a *Service) missingOwners(ctx context.Context, r *Repo, p *Pull, approvers []*User) []string {
	var miss []string
	for k, l := range a.ownersOf(ctx, r, p) {
		ok := false
		for _, e := range l {
			u, t := a.resolveOwner(ctx, r, e)
			for _, w := range approvers {
				ok = ok || u != nil && u.ID == w.ID || t != nil && a.InTeam(ctx, t.ID, w.ID)
			}
			ok = ok || u != nil && u.ID == p.Issue.AuthorID && len(l) == 1
		}
		if !ok {
			miss = append(miss, k)
		}
	}
	slices.Sort(miss)
	return miss
}

func (a *Service) requestOwners(ctx context.Context, r *Repo, p *Pull, who *User) {
	for _, l := range a.ownersOf(ctx, r, p) {
		for _, e := range l {
			u, t := a.resolveOwner(ctx, r, e)
			switch {
			case u != nil && u.ID != p.Issue.AuthorID && a.UserRole(ctx, u, r) >= Write && !a.DB.Has(ctx, "SELECT 1 FROM reviews WHERE issue_id=? AND author_id=?", p.IssueID, u.ID):
				a.askReview(ctx, r, p, u, nil, true, who)
			case t != nil && !a.DB.Has(ctx, "SELECT 1 FROM reviews WHERE issue_id=? AND author_id IN (SELECT user_id FROM team_members WHERE team_id=?)", p.IssueID, t.ID):
				a.askReview(ctx, r, p, nil, t, true, who)
			}
		}
	}
}

// MergeOptions says how to merge.
type MergeOptions struct {
	Method         string // merge, squash or rebase
	Title, Message string
	HeadID         string // refuse when the head has moved on
	Bypass         bool   // go past rules that the viewer may pass
	Async          bool
}

// MergeMessage gives the usual title and text of a merge.
func (a *Service) MergeMessage(ctx context.Context, r *Repo, p *Pull, method string) (string, string) {
	i, s := p.Issue, r.Settings.V
	from := p.HeadRef
	if u := a.UserByID(ctx, p.HeadOwnerID); u.ID != 0 {
		from = u.Login + "/" + p.HeadRef
	}
	if method != "squash" {
		title := fmt.Sprintf("Merge pull request #%d from %s", i.Number, from)
		body := i.Title
		if s.MergeTitle == "PR_TITLE" {
			title = fmt.Sprintf("%s (#%d)", i.Title, i.Number)
		}
		switch s.MergeMessage {
		case "PR_BODY":
			body = i.Body
		case "BLANK":
			body = ""
		}
		return title, body
	}
	g := a.Git(r)
	cs, _ := g.Log(ctx, git.LogOptions{Rev: p.HeadID, Not: []string{p.BaseID}, Reverse: true, Limit: 250})
	title := i.Title
	if s.SquashTitle != "PR_TITLE" && len(cs) == 1 {
		title = cs[0].Title()
	}
	var body string
	switch s.SquashMessage {
	case "PR_BODY":
		body = i.Body
	case "BLANK":
	default:
		if len(cs) == 1 {
			body = cs[0].Body()
		} else {
			var b strings.Builder
			for _, c := range cs {
				if len(c.Parents) > 1 {
					continue
				}
				b.WriteString("* " + c.Title() + "\n\n")
				if x := c.Body(); x != "" {
					b.WriteString(x + "\n\n")
				}
			}
			body = strings.TrimSpace(b.String())
		}
	}
	// Everyone who wrote part of it keeps the credit.
	seen := map[string]bool{lower(a.CommitPerson(ctx, a.UserByID(ctx, i.AuthorID)).Email): true}
	var co []string
	for _, c := range cs {
		for _, w := range append([]git.Person{c.Author}, c.CoAuthors()...) {
			if e := lower(w.Email); e != "" && !seen[e] {
				seen[e] = true
				if u := a.UserByEmail(ctx, e); u != nil && u.ID == i.AuthorID {
					continue
				}
				if !strings.Contains(lower(body), "co-authored-by: "+lower(w.Name)+" <"+e) {
					co = append(co, fmt.Sprintf("Co-authored-by: %s <%s>", w.Name, w.Email))
				}
			}
		}
	}
	if len(co) > 0 {
		body = strings.TrimSpace(body + "\n\n" + strings.Join(co, "\n"))
	}
	return fmt.Sprintf("%s (#%d)", title, i.Number), body
}

// Merge merges a pull request, with everything below it in its stack.
func (a *Service) Merge(ctx context.Context, r *Repo, p *Pull, o MergeOptions) (string, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return "", err
	}
	defer a.Lock(fmt.Sprintf("merge:%d", r.ID))()
	q, err := a.checkMerge(ctx, r, p, &o)
	if err != nil {
		return "", err
	}
	if q.NeedQueue && !o.Bypass {
		return "", a.enqueue(ctx, r, p, cmp.Or(q.QueueMethod, o.Method))
	}
	if o.Bypass && !q.OK() {
		a.Audit(ctx, 0, r.ID, "pull_request.merge_bypass", map[string]any{"number": p.Issue.Number, "problems": q.Problems})
	}
	return a.land(ctx, r, append(slices.Clone(q.Below), p), o, a.trunk(ctx, p), "pr_merge")
}

func (a *Service) checkMerge(ctx context.Context, r *Repo, p *Pull, o *MergeOptions) (*Requirements, error) {
	if p.Merged() {
		return nil, Bad(405, "Pull Request is already merged")
	}
	if !p.Issue.Open() {
		return nil, Bad(405, "Pull Request is closed")
	}
	if o.HeadID != "" && o.HeadID != p.HeadID {
		return nil, Bad(409, "Head branch was modified. Review and try the merge again.")
	}
	q, err := a.Requirements(ctx, r, p)
	if err != nil {
		return nil, err
	}
	if o.Method == "" {
		o.Method = "merge"
		if len(q.Methods) > 0 && !slices.Contains(q.Methods, "merge") {
			o.Method = q.Methods[0]
		}
	}
	if !slices.Contains([]string{"merge", "squash", "rebase"}, o.Method) {
		return nil, Invalid("PullRequest", "merge_method", "invalid", "merge_method must be merge, squash or rebase")
	}
	if !slices.Contains(q.Methods, o.Method) {
		return nil, Bad(405, "%s merges are not allowed on this repository.", map[string]string{"merge": "Merge commit", "squash": "Squash", "rebase": "Rebase"}[o.Method])
	}
	if p.Mergeable == "conflict" {
		return nil, Bad(405, "Pull Request is not mergeable. There are conflicts in %s.", strings.Join(p.Conflicts.V, ", "))
	}
	if p.Draft {
		return nil, Bad(405, "Pull Request is still a draft")
	}
	if !q.OK() && !(o.Bypass && q.CanBypass) {
		return nil, Bad(405, "%s", strings.Join(q.Problems, " "))
	}
	for _, b := range q.Below {
		bq, err := a.Requirements(ctx, r, b)
		if err != nil {
			return nil, err
		}
		if !bq.OK() && !(o.Bypass && bq.CanBypass) {
			return nil, Bad(405, "#%d below it in the stack isn't ready: %s", b.Issue.Number, strings.Join(bq.Problems, " "))
		}
	}
	return q, nil
}

// land puts pull requests onto a branch, lowest first, as one change of the
// branch.
func (a *Service) land(ctx context.Context, r *Repo, ps []*Pull, o MergeOptions, trunk, via string) (string, error) {
	g := a.Git(r)
	start, err := g.Branch(trunk)
	if err != nil {
		return "", ErrNotFound
	}
	who := a.actor(ctx)
	onto := start
	below := start
	ids := make([]string, len(ps))
	for n, p := range ps {
		if onto, err = a.build(ctx, r, g, p, onto, below, o, n == len(ps)-1); err != nil {
			var ce *git.ErrConflict
			if errors.As(err, &ce) {
				return "", Bad(405, "Pull Request #%d is not mergeable. There are conflicts in %s.", p.Issue.Number, strings.Join(ce.Files, ", "))
			}
			return "", err
		}
		ids[n], below = onto, p.HeadID
	}
	if err := a.MoveRef(ctx, r, "refs/heads/"+trunk, start, onto, via); err != nil {
		return "", err
	}
	for n, p := range ps {
		a.markMerged(ctx, r, p, ids[n], o.Method, who)
	}
	a.afterLanding(ctx, r, ps, trunk, who)
	return onto, nil
}

// build makes the commits of one merge without moving any branch.
func (a *Service) build(ctx context.Context, r *Repo, g *git.Repo, p *Pull, onto, below string, o MergeOptions, last bool) (string, error) {
	title, body := a.MergeMessage(ctx, r, p, o.Method)
	if last && o.Title != "" {
		title = o.Title
		if o.Message == "" {
			body = ""
		}
	}
	if last && o.Message != "" {
		body = o.Message
	}
	msg := title
	if body != "" {
		msg += "\n\n" + body
	}
	mb, err := g.MergeBase(ctx, below, p.HeadID)
	if err != nil {
		return "", err
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	switch o.Method {
	case "rebase":
		ids, err := g.LogIDs(ctx, git.LogOptions{Rev: p.HeadID, Not: []string{mb}, Reverse: true, Topo: true})
		if err != nil {
			return "", err
		}
		return g.Replay(ctx, onto, ids, committer, sign, nil)
	case "squash":
		m, err := g.MergeTree(ctx, mb, onto, p.HeadID)
		if err != nil {
			return "", err
		}
		if len(m.Conflicts) > 0 {
			return "", &git.ErrConflict{Files: m.Conflicts}
		}
		if u := a.UserByID(ctx, p.Issue.AuthorID); u.ID != 0 {
			author = a.CommitPerson(ctx, u)
		}
		return g.CommitTree(ctx, m.Tree, []string{onto}, author, committer, msg, sign)
	}
	m, err := g.MergeTree(ctx, "", onto, p.HeadID)
	if err != nil {
		return "", err
	}
	if len(m.Conflicts) > 0 {
		return "", &git.ErrConflict{Files: m.Conflicts}
	}
	return g.CommitTree(ctx, m.Tree, []string{onto, p.HeadID}, author, committer, msg, sign)
}

func (a *Service) markMerged(ctx context.Context, r *Repo, p *Pull, id, method string, who *User) {
	i := p.Issue
	err := a.DB.Tx(ctx, func(ctx context.Context) error {
		p.MergedAt, p.MergedBy, p.MergeID, p.MergeMethod, p.AutoMerge.V, p.QueuedAt = db.Now(), who.ID, id, method, nil, 0
		i.State, i.ClosedAt, i.ClosedBy, i.UpdatedAt = "closed", db.Now(), who.ID, db.Now()
		if err := db.Save(ctx, a.DB, p); err != nil {
			return err
		}
		if err := db.Save(ctx, a.DB, i, "state", "closed_at", "closed_by", "updated_at"); err != nil {
			return err
		}
		a.DB.Exec(ctx, "DELETE FROM merge_queue WHERE issue_id=?", i.ID)
		a.addEvent(ctx, i, who, "merged", id, map[string]any{"base": p.BaseRef})
		a.addEvent(ctx, i, who, "closed", id, nil)
		a.recount(ctx, r, "open_pulls")
		a.countMilestone(ctx, i.MilestoneID)
		a.Emit(ctx, &Event{Name: "pull_request", Action: "closed", Repo: r, Issue: i, Pull: p, Sender: who})
		if a.trunk(ctx, p) == r.Branch {
			for _, c := range a.ClosingIssues(ctx, r, i) {
				cr := r
				if c.RepoID != r.ID {
					x, err := a.RepoByID(ctx, c.RepoID)
					if err != nil || a.UserRole(ctx, who, x) < Write {
						continue
					}
					cr = x
				}
				if c.Open() {
					a.setState(As(ctx, who), cr, c, "closed", "completed", id)
				}
			}
		}
		return nil
	})
	if err != nil {
		a.Log.Error("recording a merge", "error", err)
	}
}

// afterLanding deletes merged branches, moves pull requests that were built on
// them, and rebases the rest of a stack.
func (a *Service) afterLanding(ctx context.Context, r *Repo, ps []*Pull, trunk string, who *User) {
	for _, p := range ps {
		kids, _ := db.Many[Issue](ctx, a.DB, "JOIN pulls p ON p.issue_id=t.id WHERE p.repo_id=? AND p.base_ref=? AND t.state='open'", r.ID, p.HeadRef)
		if p.HeadRepoID == r.ID {
			for _, k := range kids {
				if kp, err := a.PullOf(ctx, k); err == nil {
					if kp.HeadRepoID == r.ID && p.MergeMethod != "merge" {
						// The commits below were rewritten, so carry only its own along.
						if a.rebaseBranch(ctx, r, kp, p.HeadID, trunk, who) == nil {
							kp, _ = a.PullOf(ctx, k)
						}
					}
					a.setBase(ctx, r, kp, trunk, who)
				}
			}
		}
		if r.Settings.V.DeleteBranch {
			a.DeleteHead(ctx, r, p)
		}
	}
}

// rebaseBranch moves the own commits of a pull request onto another branch.
func (a *Service) rebaseBranch(ctx context.Context, r *Repo, p *Pull, below, onto string, who *User) error {
	g := a.Git(r)
	to, err := g.Branch(onto)
	if err != nil {
		return err
	}
	if g.IsAncestor(ctx, to, p.HeadID) {
		return nil
	}
	ids, err := g.LogIDs(ctx, git.LogOptions{Rev: p.HeadID, Not: []string{below}, Reverse: true, Topo: true})
	if err != nil {
		return err
	}
	_, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.Replay(ctx, to, ids, committer, sign, nil)
	if err != nil {
		return err
	}
	return a.MoveRef(ctx, r, "refs/heads/"+p.HeadRef, p.HeadID, id, "pr_merge")
}

// DeleteHead removes the branch of a finished pull request.
func (a *Service) DeleteHead(ctx context.Context, r *Repo, p *Pull) error {
	h := a.HeadRepo(ctx, p)
	if h == nil {
		return Bad(404, "The repository that this came from is gone.")
	}
	if p.HeadRef == h.Branch {
		return Bad(422, "%s is the default branch of %s, so it stays.", p.HeadRef, h.Full())
	}
	if err := a.Need(ctx, h, Write, "contents"); err != nil {
		return err
	}
	if a.Protected(ctx, h, p.HeadRef) {
		return Bad(422, "Rules apply to %s. Delete it on the page of branches if you want to.", p.HeadRef)
	}
	if a.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE p.repo_id=? AND p.base_ref=? AND i.state='open'", h.ID, p.HeadRef) {
		return Bad(422, "Another open pull request goes into %s, so it stays.", p.HeadRef)
	}
	id, err := a.Git(h).Branch(p.HeadRef)
	if err != nil {
		return Bad(404, "The branch %s is gone already.", p.HeadRef)
	}
	return a.MoveRef(ctx, h, "refs/heads/"+p.HeadRef, id, h.Format.Zero(), "push")
}

// RestoreHead brings a deleted branch back.
func (a *Service) RestoreHead(ctx context.Context, r *Repo, p *Pull) error {
	h := a.HeadRepo(ctx, p)
	if h == nil {
		return ErrNotFound
	}
	if err := a.Need(ctx, h, Write, "contents"); err != nil {
		return err
	}
	g := a.Git(h)
	if h.ID != r.ID {
		if err := g.Fetch(ctx, a.Git(r).Path, nil, p.HeadID); err != nil {
			return err
		}
	}
	return a.MoveRef(ctx, h, "refs/heads/"+p.HeadRef, g.Zero(), p.HeadID, "push")
}

// NeedPush checks that the viewer may push to a branch: with write access, or
// as a maintainer of the project that the branch has an open pull request to,
// if its author allows that. An empty branch asks for any such branch.
func (a *Service) NeedPush(ctx context.Context, r *Repo, branch string) error {
	err := a.Need(ctx, r, Write, "contents")
	if err == nil || r.Archived || From(ctx).User == nil || a.Need(ctx, r, Read, "contents") != nil {
		return err
	}
	q, args := "JOIN issues i ON i.id=t.issue_id WHERE t.head_repo_id=? AND t.repo_id<>? AND t.maintainer_edit=1 AND i.state='open'", []any{r.ID, r.ID}
	if branch != "" {
		q += " AND t.head_ref=?"
		args = append(args, branch)
	}
	ps, _ := db.Many[Pull](ctx, a.DB, q, args...)
	for _, p := range ps {
		if b, e := a.RepoByID(ctx, p.RepoID); e == nil && a.Need(ctx, b, Write, "contents") == nil {
			return nil
		}
	}
	return err
}

// UpdateBranch brings the base into a pull request's branch.
func (a *Service) UpdateBranch(ctx context.Context, r *Repo, p *Pull, method, expect string) error {
	if expect != "" && expect != p.HeadID {
		return Invalid("PullRequest", "expected_head_sha", "invalid", "expected head sha didn't match current head ref.")
	}
	h := a.HeadRepo(ctx, p)
	if h == nil {
		return Bad(422, "The branch of this pull request isn't on this server.")
	}
	if err := a.NeedPush(ctx, h, p.HeadRef); err != nil {
		return err
	}
	g := a.Git(r)
	base, err := g.Branch(p.BaseRef)
	if err != nil {
		return err
	}
	if g.IsAncestor(ctx, base, p.HeadID) {
		return Bad(422, "There are no new commits on the base branch.")
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	var id string
	if method == "rebase" {
		ids, err := g.LogIDs(ctx, git.LogOptions{Rev: p.HeadID, Not: []string{base}, Reverse: true, Topo: true})
		if err != nil {
			return err
		}
		id, err = g.Replay(ctx, base, ids, committer, sign, nil)
		if err != nil {
			return Bad(422, "The branch can't be rebased: %v.", err)
		}
	} else {
		m, err := g.MergeTree(ctx, "", p.HeadID, base)
		if err != nil {
			return err
		}
		if len(m.Conflicts) > 0 {
			return Bad(422, "merge conflict between base and head, in %s", strings.Join(m.Conflicts, ", "))
		}
		if id, err = g.CommitTree(ctx, m.Tree, []string{p.HeadID, base}, author, committer, fmt.Sprintf("Merge branch '%s' into %s", p.BaseRef, p.HeadRef), sign); err != nil {
			return err
		}
	}
	if h.ID != r.ID {
		if err := g.UpdateRef(ctx, "refs/internal/update/"+id, id, "", "update"); err != nil {
			return err
		}
		defer g.DeleteRef(ctx, "refs/internal/update/"+id, "")
		if err := a.Git(h).Fetch(ctx, g.Path, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=transfer.hideRefs", "GIT_CONFIG_VALUE_0=refs/none"}, id); err != nil {
			return err
		}
	}
	return a.MoveRef(ctx, h, "refs/heads/"+p.HeadRef, p.HeadID, id, "pr_merge")
}

// SetAutoMerge merges as soon as the rules are met, or stops that.
func (a *Service) SetAutoMerge(ctx context.Context, r *Repo, p *Pull, m *AutoMerge) error {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	who := a.actor(ctx)
	if m == nil {
		if p.AutoMerge.V == nil {
			return nil
		}
		p.AutoMerge.V = nil
		a.addEvent(ctx, p.Issue, who, "auto_merge_disabled", "", nil)
		a.Emit(ctx, &Event{Name: "pull_request", Action: "auto_merge_disabled", Repo: r, Issue: p.Issue, Pull: p, Sender: who})
		return db.Save(ctx, a.DB, p, "auto_merge")
	}
	if !r.Settings.V.AutoMerge {
		return Bad(422, "Auto merge is not allowed for this repository")
	}
	q, err := a.Requirements(ctx, r, p)
	if err != nil {
		return err
	}
	if q.State == "CLEAN" && !q.NeedQueue {
		return Bad(422, "Pull request is in clean status, so it can be merged right away.")
	}
	if !slices.Contains(q.Methods, m.Method) {
		return Bad(422, "Merge method %s is not allowed on this repository", m.Method)
	}
	m.By, m.At = who.ID, db.Now()
	p.AutoMerge.V = m
	a.addEvent(ctx, p.Issue, who, "auto_merge_enabled", "", map[string]any{"method": m.Method})
	a.Emit(ctx, &Event{Name: "pull_request", Action: "auto_merge_enabled", Repo: r, Issue: p.Issue, Pull: p, Sender: who})
	return db.Save(ctx, a.DB, p, "auto_merge")
}

// Advance merges the pull requests of a commit that were waiting for checks or
// reviews.
func (a *Service) Advance(ctx context.Context, r *Repo, head string) {
	l, _ := db.Many[Issue](ctx, a.DB, "JOIN pulls p ON p.issue_id=t.id WHERE p.repo_id=? AND p.head_id=? AND t.state='open' AND p.auto_merge LIKE '{%'", r.ID, head)
	for _, i := range l {
		p, err := a.PullOf(ctx, i)
		if err != nil || p.AutoMerge.V == nil {
			continue
		}
		m := p.AutoMerge.V
		u := a.UserByID(ctx, m.By)
		if a.UserRole(ctx, u, r) < Write {
			continue
		}
		if q, err := a.Requirements(As(ctx, u), r, p); err != nil || !q.OK() || q.Rollup == "pending" {
			continue
		}
		if _, err := a.Merge(As(ctx, u), r, p, MergeOptions{Method: m.Method, Title: m.Title, Message: m.Message}); err != nil {
			a.Log.Warn("auto-merge", "repo", r.Full(), "number", i.Number, "error", err)
		}
	}
	if a.DB.Has(ctx, "SELECT 1 FROM merge_queue WHERE repo_id=?", r.ID) {
		a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, 0)
	}
}

// Revert opens a pull request that undoes a merged one.
func (a *Service) Revert(ctx context.Context, r *Repo, p *Pull, title, body string, draft bool) (*Pull, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return nil, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if !p.Merged() {
		return nil, Bad(422, "Only merged pull requests can be reverted.")
	}
	g := a.Git(r)
	onto, err := g.Branch(p.BaseRef)
	if err != nil {
		return nil, err
	}
	c, err := g.Commit(p.MergeID)
	if err != nil {
		return nil, err
	}
	// The state before the merge is its first parent. A rebase has as many
	// commits as the pull request had.
	before := c.Parent()
	if p.MergeMethod == "rebase" {
		ids, err := g.LogIDs(ctx, git.LogOptions{Rev: p.MergeID, Limit: int(p.Commits), FirstParent: true})
		if err != nil || len(ids) == 0 {
			return nil, ErrNotFound
		}
		f, err := g.Commit(ids[len(ids)-1])
		if err != nil {
			return nil, err
		}
		before = f.Parent()
	}
	m, err := g.MergeTree(ctx, p.MergeID, onto, before)
	if err != nil {
		return nil, err
	}
	if len(m.Conflicts) > 0 {
		return nil, Bad(422, "It can't be reverted automatically. There are conflicts in %s.", strings.Join(m.Conflicts, ", "))
	}
	if title == "" {
		title = fmt.Sprintf("Revert %q", p.Issue.Title)
	}
	if body == "" {
		body = fmt.Sprintf("Reverts #%d", p.Issue.Number)
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.CommitTree(ctx, m.Tree, []string{onto}, author, committer, title+"\n\nThis reverts commit "+p.MergeID+".", sign)
	if err != nil {
		return nil, err
	}
	branch := fmt.Sprintf("revert-%d-%s", p.Issue.Number, p.HeadRef)
	for n := 2; ; n++ {
		if _, err := g.Branch(branch); err != nil {
			break
		}
		branch = fmt.Sprintf("revert-%d-%s-%d", p.Issue.Number, p.HeadRef, n)
	}
	if err := a.MoveRef(ctx, r, "refs/heads/"+branch, g.Zero(), id, "push"); err != nil {
		return nil, err
	}
	return a.CreatePull(ctx, r, NewPull{NewIssue: NewIssue{Title: title, Body: body}, Head: branch, Base: p.BaseRef, Draft: draft})
}

// Versions lists the pushes to a pull request.
func (a *Service) Versions(ctx context.Context, p *Pull) ([]*PullVersion, error) {
	return db.Many[PullVersion](ctx, a.DB, "WHERE t.pull_id=? ORDER BY t.number", p.ID)
}

// Merge queue. Entries are built and tested one at a time on top of the base,
// so every commit that lands has passed its checks in that exact state.

// QueueEntry is a pull request that waits for its turn.
type QueueEntry struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	IssueID   int64  `db:"issue_id"`
	BaseRef   string `db:"base_ref"`
	UserID    int64  `db:"user_id"`
	Method    string `db:"method"`
	State     string `db:"state"` // QUEUED, AWAITING_CHECKS, UNMERGEABLE
	GroupID   string `db:"group_id"`
	Ref       string `db:"ref"`
	Data      Data   `db:"data"`
	CreatedAt int64  `db:"created_at"`
}

func (QueueEntry) Table() string { return "merge_queue" }

var queueRef = regexp.MustCompile(`^refs/heads/merge-queue/.+/pr-\d+-[0-9a-f]{40,64}$`)

// QueueRef reports whether a branch is one that the queue made for its tests.
func QueueRef(name string) bool { return queueRef.MatchString(name) }

// Queue lists the waiting pull requests of a branch.
func (a *Service) Queue(ctx context.Context, repoID int64, base string) ([]*QueueEntry, error) {
	return db.Many[QueueEntry](ctx, a.DB, "WHERE t.repo_id=? AND t.base_ref=? ORDER BY t.id", repoID, base)
}

func (a *Service) enqueue(ctx context.Context, r *Repo, p *Pull, method string) error {
	if a.DB.Has(ctx, "SELECT 1 FROM merge_queue WHERE issue_id=?", p.IssueID) {
		return Bad(405, "It is already in the merge queue.")
	}
	who := a.actor(ctx)
	if err := db.Insert(ctx, a.DB, &QueueEntry{RepoID: r.ID, IssueID: p.IssueID, BaseRef: p.BaseRef, UserID: who.ID, Method: method, State: "QUEUED", CreatedAt: db.Now()}); err != nil {
		return err
	}
	p.QueuedAt = db.Now()
	db.Save(ctx, a.DB, p, "queued_at")
	a.addEvent(ctx, p.Issue, who, "added_to_merge_queue", "", nil)
	a.Emit(ctx, &Event{Name: "pull_request", Action: "enqueued", Repo: r, Issue: p.Issue, Pull: p, Sender: who})
	return a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, 0)
}

// QueueWhy says in words why a pull request left the queue, and whether the
// queue itself took it out.
func QueueWhy(reason string) (text string, auto bool) {
	switch reason {
	case "MERGE_CONFLICT", "merge_conflict":
		return "it conflicts with the branch", true
	case "CI_FAILURE", "failed_checks":
		return "a required check failed", true
	case "CI_TIMEOUT", "checks_timed_out":
		return "the required checks took too long", true
	case "BRANCH_PROTECTIONS", "INVALID_MERGE_COMMIT", "invalid":
		return "the branch didn't take it", true
	case "NEW_COMMITS":
		return "it has new commits", false
	case "CLOSED":
		return "it was closed", false
	case "DRAFT":
		return "it is a draft now", false
	case "BASE_CHANGED":
		return "it goes into another branch now", false
	}
	return "", false
}

// Dequeue takes a pull request out of the queue.
func (a *Service) Dequeue(ctx context.Context, r *Repo, p *Pull, why string) error {
	e, err := db.One[QueueEntry](ctx, a.DB, "WHERE t.issue_id=?", p.IssueID)
	if err != nil {
		return ErrNotFound
	}
	if e.Ref != "" {
		a.Git(r).DeleteRef(ctx, e.Ref, "")
	}
	p.QueuedAt = 0
	db.Save(ctx, a.DB, p, "queued_at")
	a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, 0) // the rest moves up
	a.addEvent(ctx, p.Issue, a.actor(ctx), "removed_from_merge_queue", "", map[string]any{"reason": why})
	a.Emit(ctx, &Event{Name: "pull_request", Action: "dequeued", Repo: r, Issue: p.Issue, Pull: p, Sender: a.actor(ctx), Extra: map[string]any{"reason": why}})
	_, err = a.DB.Exec(ctx, "DELETE FROM merge_queue WHERE id=?", e.ID)
	return err
}

func (a *Service) runQueueFor(ctx context.Context, t *Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	r, err := a.RepoByID(ctx, id)
	if err != nil {
		return nil
	}
	bases, _ := db.Vals[string](ctx, a.DB, "SELECT DISTINCT base_ref FROM merge_queue WHERE repo_id=?", id)
	for _, b := range bases {
		for a.stepQueue(ctx, r, b) {
		}
	}
	return nil
}

// queueRule is what the rules of a branch say about its merge queue.
type queueRule struct {
	Method    string // empty leaves it to who merges
	Build     int64  // how many are tested at the same time
	Min, Wait int64  // so many merge together, or what is there after so many minutes
	Max       int64  // no more than so many merge at the same time
	Timeout   int64  // minutes for the checks
	OnlyLast  bool   // of those that merge together, only the last has to pass
	Checks    []string
}

func (a *Service) queueRule(ctx context.Context, r *Repo, base string) queueRule {
	q := queueRule{Build: 1, Min: 1, Max: 1, Timeout: 60}
	rules, _ := a.RulesFor(ctx, r, "refs/heads/"+base)
	for _, x := range rules {
		switch x.Type {
		case "merge_queue":
			q.Method = strings.ToLower(x.Str("merge_method"))
			q.Build, q.Max = max(1, cmp.Or(x.Num("max_entries_to_build"), 5)), max(1, cmp.Or(x.Num("max_entries_to_merge"), 5))
			q.Min, q.Wait = min(q.Max, max(1, x.Num("min_entries_to_merge"))), x.Num("min_entries_to_merge_wait_minutes")
			q.Timeout, q.OnlyLast = max(1, cmp.Or(x.Num("check_response_timeout_minutes"), 60)), x.Str("grouping_strategy") == "HEADGREEN"
		case "required_status_checks":
			q.Checks = append(q.Checks, RequiredChecks(x.Rule)...)
		}
	}
	return q
}

// stepQueue tests the first entries of a branch, each on top of those before
// it, and merges what has passed. It reports whether it should be called again.
func (a *Service) stepQueue(ctx context.Context, r *Repo, base string) bool {
	defer a.Lock(fmt.Sprintf("merge:%d", r.ID))()
	l, err := a.Queue(ctx, r.ID, base)
	if err != nil || len(l) == 0 {
		return false
	}
	g, rule := a.Git(r), a.queueRule(ctx, r, base)
	tip, err := g.Branch(base)
	if err != nil {
		return false
	}
	type item struct {
		*QueueEntry
		p   *Pull
		u   *User
		ctx context.Context
	}
	var its []*item
	on := tip
	for n, e := range l[:min(int64(len(l)), rule.Build)] {
		i, err := db.ByID[Issue](ctx, a.DB, e.IssueID)
		if err != nil {
			a.DB.Exec(ctx, "DELETE FROM merge_queue WHERE id=?", e.ID)
			return true
		}
		p, err := a.PullOf(ctx, i)
		if err != nil {
			return false
		}
		u := a.UserByID(ctx, e.UserID)
		x := &item{e, p, u, As(ctx, u)}
		if e.State == "QUEUED" || e.Data.V["base"] != on {
			if e.Ref != "" {
				g.DeleteRef(ctx, e.Ref, "")
			}
			id, err := a.build(x.ctx, r, g, p, on, on, MergeOptions{Method: e.Method}, true)
			if err != nil {
				if n == 0 {
					a.Dequeue(x.ctx, r, p, "MERGE_CONFLICT")
					return true
				}
				// It may still fit when those before it are through or gone.
				e.State, e.GroupID, e.Ref, e.Data.V = "QUEUED", "", "", nil
				db.Save(ctx, a.DB, e)
				break
			}
			e.State, e.GroupID, e.Ref = "AWAITING_CHECKS", id, fmt.Sprintf("refs/heads/merge-queue/%s/pr-%d-%s", base, i.Number, on)
			e.Data.V = map[string]any{"base": on, "at": db.Now()}
			if err := g.UpdateRef(ctx, e.Ref, id, "", "merge queue"); err != nil {
				a.Dequeue(x.ctx, r, p, "INVALID_MERGE_COMMIT")
				return true
			}
			db.Save(ctx, a.DB, e)
			c, _ := g.Commit(id)
			a.Emit(x.ctx, &Event{Name: "merge_group", Action: "checks_requested", Repo: r, Sender: u, Push: &Push{RefUpdate: RefUpdate{e.Ref, on, id}, Head: c}, Extra: map[string]any{"base_ref": "refs/heads/" + base}})
		}
		on = e.GroupID
		its = append(its, x)
	}

	// Find how many can go in now.
	ready, open := 0, false // open says that a check of those looked at is still to come
	for n, x := range its[:min(int64(len(its)), rule.Max)] {
		have, _ := a.Checks(ctx, r.ID, x.GroupID)
		failed, wait := false, false
		for _, name := range rule.Checks {
			k := slices.IndexFunc(have, func(c *Check) bool { return c.Name == name })
			wait = wait || k < 0 || have[k].Pending()
			failed = failed || k >= 0 && have[k].Failed()
		}
		late := !failed && wait && db.Now()-num(x.Data.V["at"]) > rule.Timeout*60
		if (failed || late) && !rule.OnlyLast {
			if n == 0 {
				a.Dequeue(x.ctx, r, x.p, map[bool]string{true: "CI_FAILURE", false: "CI_TIMEOUT"}[failed])
				return true
			}
			break
		}
		if !failed && !wait {
			ready = n + 1
		} else if !failed && !late {
			if open = true; !rule.OnlyLast {
				break
			}
		}
	}
	if ready == 0 {
		if !open && rule.OnlyLast && len(its) > 0 {
			a.Dequeue(its[0].ctx, r, its[0].p, "CI_FAILURE")
			return true
		}
		a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, time.Minute)
		return false
	}
	if int64(ready) < rule.Min && db.Now()-l[0].CreatedAt < rule.Wait*60 {
		a.Later(ctx, "merge-queue", fmt.Sprint(r.ID), r.ID, time.Minute)
		return false
	}
	last := its[ready-1]
	if err := a.MoveRef(last.ctx, r, "refs/heads/"+base, tip, last.GroupID, "merge_queue_merge"); err != nil {
		a.Log.Warn("the merge queue", "repo", r.Full(), "number", its[0].p.Issue.Number, "error", err)
		a.Dequeue(its[0].ctx, r, its[0].p, "BRANCH_PROTECTIONS")
		return true
	}
	for _, x := range its[:ready] {
		g.DeleteRef(ctx, x.Ref, "")
		if p, err := a.PullOf(ctx, x.p.Issue); err == nil { // the push may have changed it
			x.p = p
		}
		a.markMerged(x.ctx, r, x.p, x.GroupID, x.Method, x.u)
	}
	for _, x := range its[:ready] {
		a.afterLanding(x.ctx, r, []*Pull{x.p}, base, x.u)
	}
	return true
}

// Stacks.

// StackPulls lists the pull requests of a stack from the bottom up.
func (a *Service) StackPulls(ctx context.Context, id int64) ([]*Pull, error) {
	l, err := db.Many[Pull](ctx, a.DB, "WHERE t.stack_id=? ORDER BY t.stack_pos", id)
	for _, p := range l {
		if p.Issue, err = db.ByID[Issue](ctx, a.DB, p.IssueID); err != nil {
			return nil, err
		}
	}
	return l, err
}

// CreateStack ties pull requests together, bottom first. Each has to start
// from the branch of the one before.
func (a *Service) CreateStack(ctx context.Context, r *Repo, numbers []int64) (*Stack, error) {
	if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
		return nil, err
	}
	if len(numbers) < 2 {
		return nil, Bad(422, "A stack needs at least two pull requests.")
	}
	ps, err := a.stackable(ctx, r, nil, numbers)
	if err != nil {
		return nil, err
	}
	s := &Stack{RepoID: r.ID, CreatorID: a.actor(ctx).ID, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return s, a.DB.Tx(ctx, func(ctx context.Context) error {
		if s.Number, err = a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0)+1 FROM stacks WHERE repo_id=?", r.ID); err != nil {
			return err
		}
		if err := db.Insert(ctx, a.DB, s); err != nil {
			return err
		}
		return a.pile(ctx, r, s, ps, 0)
	})
}

func (a *Service) stackable(ctx context.Context, r *Repo, top *Pull, numbers []int64) ([]*Pull, error) {
	var ps []*Pull
	for _, n := range numbers {
		p, err := a.Pull(ctx, r, n)
		if err != nil {
			return nil, Bad(422, "There is no pull request #%d.", n)
		}
		switch {
		case !p.Issue.Open():
			return nil, Bad(422, "#%d isn't open.", n)
		case p.StackID != 0:
			return nil, Bad(422, "#%d is already part of a stack.", n)
		case p.HeadRepoID != r.ID:
			return nil, Bad(422, "#%d comes from a fork, and a stack needs all branches in one repository.", n)
		case top != nil && p.BaseRef != top.HeadRef:
			return nil, Bad(422, "#%d goes into %s, but it should go into %s, the branch of #%d.", n, p.BaseRef, top.HeadRef, top.Issue.Number)
		}
		ps = append(ps, p)
		top = p
	}
	return ps, nil
}

func (a *Service) pile(ctx context.Context, r *Repo, s *Stack, ps []*Pull, from int64) error {
	for n, p := range ps {
		p.StackID, p.StackPos = s.ID, from+int64(n)+1
		if err := db.Save(ctx, a.DB, p, "stack_id", "stack_pos"); err != nil {
			return err
		}
		a.Emit(ctx, &Event{Name: "pull_request", Action: "stacked", Repo: r, Issue: p.Issue, Pull: p, Sender: a.actor(ctx), Quiet: true})
	}
	return nil
}

// AddToStack puts more pull requests on top.
func (a *Service) AddToStack(ctx context.Context, r *Repo, s *Stack, numbers []int64) error {
	if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
		return err
	}
	l, err := a.StackPulls(ctx, s.ID)
	if err != nil || len(l) == 0 {
		return ErrNotFound
	}
	top := l[len(l)-1]
	ps, err := a.stackable(ctx, r, top, numbers)
	if err != nil {
		return err
	}
	return a.pile(ctx, r, s, ps, top.StackPos)
}

// Underneath lists the open pull requests that p builds on, bottom first and p
// last, as far as they can be one stack. The stack that they would join is s.
func (a *Service) Underneath(ctx context.Context, r *Repo, p *Pull) (l []*Pull, s *Stack) {
	if p.StackID != 0 || p.HeadRepoID != r.ID || !p.Issue.Open() {
		return nil, nil
	}
	l = []*Pull{p}
	for len(l) < 50 {
		b, err := db.One[Pull](ctx, a.DB, "JOIN issues i ON i.id=t.issue_id WHERE t.repo_id=? AND t.head_repo_id=? AND t.head_ref=? AND i.state='open' ORDER BY t.id DESC LIMIT 1", r.ID, r.ID, l[0].BaseRef)
		if err != nil || slices.ContainsFunc(l, func(o *Pull) bool { return o.ID == b.ID }) {
			break
		}
		if b.StackID != 0 {
			if a.DB.Has(ctx, "SELECT 1 FROM pulls WHERE stack_id=? AND stack_pos>?", b.StackID, b.StackPos) {
				return nil, nil // the stack goes on elsewhere from there
			}
			s, _ = db.ByID[Stack](ctx, a.DB, b.StackID)
			return l, s
		}
		if b.Issue, err = db.ByID[Issue](ctx, a.DB, b.IssueID); err != nil {
			break
		}
		l = slices.Insert(l, 0, b)
	}
	if len(l) < 2 {
		return nil, nil
	}
	return l, nil
}

// StackUp makes a stack of p and what it builds on.
func (a *Service) StackUp(ctx context.Context, r *Repo, p *Pull) error {
	l, s := a.Underneath(ctx, r, p)
	if len(l) == 0 {
		return Bad(422, "#%d doesn't go into the branch of another open pull request.", p.Issue.Number)
	}
	var n []int64
	for _, o := range l {
		n = append(n, o.Issue.Number)
	}
	if s != nil {
		return a.AddToStack(ctx, r, s, n)
	}
	_, err := a.CreateStack(ctx, r, n)
	return err
}

// Unstack takes a stack apart. The pull requests stay as they are.
func (a *Service) Unstack(ctx context.Context, r *Repo, s *Stack) error {
	if err := a.Need(ctx, r, Write, "pull_requests"); err != nil {
		return err
	}
	a.DB.Exec(ctx, "UPDATE pulls SET stack_id=0, stack_pos=0 WHERE stack_id=?", s.ID)
	_, err := a.DB.Exec(ctx, "DELETE FROM stacks WHERE id=?", s.ID)
	return err
}

// RebaseStack puts each open branch of a stack on top of the one below.
func (a *Service) RebaseStack(ctx context.Context, r *Repo, s *Stack) error {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	l, err := a.StackPulls(ctx, s.ID)
	if err != nil {
		return err
	}
	l = slices.DeleteFunc(l, func(p *Pull) bool { return !p.Issue.Open() })
	g := a.Git(r)
	type step struct{ below string }
	var steps []step
	for n, p := range l {
		b := p.BaseID
		if n > 0 {
			b = l[n-1].HeadID
		}
		mb, err := g.MergeBase(ctx, b, p.HeadID)
		if err != nil {
			return err
		}
		steps = append(steps, step{mb})
	}
	for n, p := range l {
		cur, err := a.PullOf(ctx, p.Issue)
		if err != nil {
			return err
		}
		if err := a.rebaseBranch(ctx, r, cur, steps[n].below, p.BaseRef, a.actor(ctx)); err != nil {
			return Bad(422, "#%d can't be rebased: %v.", p.Issue.Number, err)
		}
	}
	return nil
}

// PullForBranch finds the open pull request of a branch, for hints on pages.
func (a *Service) PullForBranch(ctx context.Context, repoID int64, branch string) *Issue {
	i, err := db.One[Issue](ctx, a.DB, "JOIN pulls p ON p.issue_id=t.id WHERE p.head_repo_id=? AND p.head_ref=? AND t.state='open' ORDER BY t.id DESC", repoID, branch)
	if err != nil {
		return nil
	}
	return i
}

// PullsWith lists pull requests that contain a commit.
func (a *Service) PullsWith(ctx context.Context, r *Repo, commit string) ([]*Pull, error) {
	l, err := db.Many[Pull](ctx, a.DB, "WHERE t.repo_id=? AND (t.head_id=? OR t.merge_id=?) ORDER BY t.id", r.ID, commit, commit)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		// Look for one whose head contains the commit.
		refs, _ := a.Git(r).Run(ctx, "for-each-ref", "--contains="+commit, "--count=30", "--format=%(refname)", "refs/pull/")
		for _, ref := range strings.Fields(string(refs)) {
			if !glob.Match("refs/pull/*/head", ref) {
				continue
			}
			var n int64
			fmt.Sscanf(ref, "refs/pull/%d/head", &n)
			p, err := a.Pull(ctx, r, n)
			if err == nil && !a.Git(r).IsAncestor(ctx, commit, p.MergeBase) {
				l = append(l, p)
			}
		}
	}
	for _, p := range l {
		if p.Issue == nil {
			p.Issue, _ = db.ByID[Issue](ctx, a.DB, p.IssueID)
		}
	}
	return slices.DeleteFunc(l, func(p *Pull) bool { return p.Issue == nil }), nil
}

// PullCommits lists the commits of a pull request, oldest first.
func (a *Service) PullCommits(ctx context.Context, r *Repo, p *Pull, limit int) ([]*git.Commit, error) {
	base := p.BaseID
	if p.Merged() {
		base = p.MergeBase
	}
	o := git.LogOptions{Rev: p.HeadID, Not: []string{base}, Reverse: true, Topo: true}
	if n := int(p.Commits); limit > 0 && n > limit {
		o.Skip, o.Limit = n-limit, limit
	}
	return a.Git(r).Log(ctx, o)
}

// VersionDiff compares two versions of a pull request commit by commit.
func (a *Service) VersionDiff(ctx context.Context, r *Repo, p *Pull, from, to string) (string, error) {
	l, err := a.Versions(ctx, p)
	if err != nil {
		return "", err
	}
	find := func(s string) *PullVersion {
		for _, v := range l {
			if fmt.Sprint(v.Number) == s {
				return v
			}
		}
		return nil
	}
	x, y := find(from), find(to)
	if x == nil || y == nil {
		return "", ErrNotFound
	}
	return a.Git(r).RangeDiff(ctx, x.BaseID, x.HeadID, y.BaseID, y.HeadID)
}

// Decision sums up the reviews of a pull request for a list, without looking
// at anything else that a merge needs.
func (a *Service) Decision(ctx context.Context, p *Pull) (string, error) {
	r, err := a.RepoByID(ctx, p.RepoID)
	if err != nil {
		return "", err
	}
	l, err := a.latestReviews(ctx, p.IssueID)
	if err != nil {
		return "", err
	}
	yes := 0
	for _, v := range l {
		if v.State == "DISMISSED" || a.UserRole(ctx, a.UserByID(ctx, v.AuthorID), r) < Write {
			continue
		}
		if v.State == "CHANGES_REQUESTED" {
			return "CHANGES_REQUESTED", nil
		}
		yes++
	}
	need := 0
	rules, err := a.RulesFor(ctx, r, "refs/heads/"+p.BaseRef)
	if err != nil {
		return "", err
	}
	for _, x := range rules {
		if x.Type == "pull_request" {
			need = max(need, int(x.Num("required_approving_review_count")))
		}
	}
	switch {
	case yes < need:
		return "REVIEW_REQUIRED", nil
	case yes > 0:
		return "APPROVED", nil
	}
	return "", nil
}
