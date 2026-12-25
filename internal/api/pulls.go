package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// pull registers an operation on a pull request.
func (a *API) pull(method, pattern string, h func(c *Ctx, r *core.Repo, p *core.Pull) error) {
	a.repo(method, "/pulls/{pull_number}"+pattern, core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
		p, err := c.S.Pull(c.Ctx, r, c.Int("pull_number"))
		if err != nil {
			return err
		}
		return h(c, r, p)
	})
}

func (a *API) pulls() {
	a.repo("GET", "/pulls", core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
		page, per := c.Page()
		yes := true
		f := core.IssueFilter{Repo: r.ID, Pull: &yes, State: pick(c.Q("state"), "open"), Base: c.Q("base"), Sort: c.Q("sort"), Asc: c.Q("direction") == "asc", Page: page, Per: per}
		if h := c.Q("head"); h != "" {
			o, b, ok := strings.Cut(h, ":")
			if !ok {
				b = h
			} else if u, err := c.S.UserByLogin(c.Ctx, o); err == nil {
				f.Where, f.Args = "t.id IN (SELECT issue_id FROM pulls WHERE head_owner_id=?)", []any{u.ID}
			} else {
				return c.OK([]any{})
			}
			f.Head = b
		}
		if f.Sort == "popularity" {
			f.Sort = "comments"
		}
		l, n, err := c.S.Issues(c.Ctx, f)
		if err != nil {
			return err
		}
		ps, err := c.S.PullsOf(c.Ctx, l)
		if err != nil {
			return err
		}
		c.link(page, per, n)
		return c.OK(list(l, func(i *core.Issue) any { return c.r().Pull(r, ps[i.ID]) }))
	})
	a.repo("POST", "/pulls", core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Title, Body, Head, Base string
			HeadRepo                string `json:"head_repo"`
			Draft                   bool
			Issue                   int64
			Maint                   *bool `json:"maintainer_can_modify"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Issue != 0 && b.Title == "" {
			i, err := c.S.IssueByNumber(c.Ctx, r, b.Issue)
			if err != nil {
				return err
			}
			b.Title, b.Body = i.Title, fmt.Sprintf("Closes #%d\n\n%s", i.Number, i.Body)
		}
		if b.Head == "" || b.Base == "" {
			return core.Bad(422, "Invalid request.\n\n\"base\" and \"head\" weren't supplied.")
		}
		p, err := c.S.CreatePull(c.Ctx, r, core.NewPull{NewIssue: core.NewIssue{Title: b.Title, Body: b.Body}, Head: b.Head, HeadRepo: b.HeadRepo, Base: b.Base, Draft: b.Draft, MaintEdit: b.Maint == nil || *b.Maint})
		if err != nil {
			return err
		}
		m := c.r().FullPull(r, p)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	a.pull("GET", "", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		g := c.S.Git(r)
		switch {
		case c.Accepts("diff"):
			b, err := g.DiffText(c.Ctx, p.MergeBase, p.HeadID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.diff; charset=utf-8", b)
		case c.Accepts("patch"):
			b, err := g.Patches(c.Ctx, p.MergeBase, p.HeadID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.patch; charset=utf-8", b)
		}
		return c.OK(c.r().FullPull(r, p))
	})
	a.pull("PATCH", "", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		str := func(k string) *string {
			v, ok := m[k]
			if !ok {
				return nil
			}
			s, _ := v.(string)
			return &s
		}
		if t, b := str("title"), str("body"); t != nil || b != nil {
			if err := c.S.EditIssue(c.Ctx, r, p.Issue, t, b); err != nil {
				return err
			}
		}
		if b := str("base"); b != nil && *b != "" {
			if err := c.S.SetBase(c.Ctx, r, p, *b); err != nil {
				return err
			}
		}
		if v, ok := m["maintainer_can_modify"].(bool); ok {
			if !c.Viewer().Is(p.Issue.AuthorID) {
				return core.ErrForbidden
			}
			p.MaintEdit = v
			if err := db.Save(c.Ctx, c.S.DB, p, "maintainer_edit"); err != nil {
				return err
			}
		}
		if v, ok := m["draft"].(bool); ok {
			if err := c.S.SetDraft(c.Ctx, r, p, v); err != nil {
				return err
			}
		}
		if s := str("state"); s != nil && *s != "" {
			if err := c.S.SetState(c.Ctx, r, p.Issue, *s, ""); err != nil {
				return err
			}
			if p, err = c.S.PullOf(c.Ctx, p.Issue); err != nil {
				return err
			}
		}
		return c.OK(c.r().FullPull(r, p))
	})
	a.pull("GET", "/commits", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		l, err := c.S.PullCommits(c.Ctx, r, p, 250)
		if err != nil {
			return err
		}
		return List(c, l, func(x *git.Commit) any { return c.r().Commit(r, x) })
	})
	a.pull("GET", "/files", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		fs, err := c.S.Git(r).Diff(c.Ctx, p.MergeBase, p.HeadID, git.DiffOptions{MaxFiles: 3000, MaxLines: c.S.Cfg.Limits.DiffLines})
		if err != nil {
			return err
		}
		return List(c, fs, func(f *git.FileDiff) any { return c.r().File(r, f, p.HeadID) })
	})

	// Merging.
	a.pull("GET", "/merge", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		if !p.Merged() {
			return core.ErrNotFound
		}
		return c.None()
	})
	type mergeBody struct {
		Title   string  `json:"commit_title"`
		Message *string `json:"commit_message"`
		Sha     string
		Method  string `json:"merge_method"`
		Bypass  *bool  `json:"bypass_rules"`
	}
	options := func(b mergeBody) core.MergeOptions {
		o := core.MergeOptions{Method: b.Method, Title: b.Title, HeadID: b.Sha, Bypass: b.Bypass == nil || *b.Bypass}
		if b.Message != nil {
			o.Message = *b.Message
		}
		return o
	}
	a.pull("PUT", "/merge", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b mergeBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		id, err := c.S.Merge(c.Ctx, r, p, options(b))
		if err != nil {
			return err
		}
		if id == "" {
			return c.OK(M{"sha": nil, "merged": false, "message": "Pull Request added to the merge queue"})
		}
		return c.OK(M{"sha": id, "merged": true, "message": "Pull Request successfully merged"})
	})
	a.pull("PUT", "/merge-async", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b mergeBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.Need(c.Ctx, r, core.Write, "contents"); err != nil {
			return err
		}
		if p.Merged() {
			return c.OK(M{"status": "merged", "details": M{"message": "Pull Request is already merged", "sha": p.MergeID}})
		}
		key := fmt.Sprintf("merge:%d", p.ID)
		if c.S.Get(c.Ctx, key) != "" {
			return core.Bad(409, "A merge of this pull request is already in progress.")
		}
		id := core.RandHex(16)
		id = id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
		o := options(b)
		put := func(ctx context.Context, m M) {
			m["pull"] = p.ID
			t, _ := json.Marshal(m)
			c.S.Set(ctx, "merge-result:"+id, string(t), time.Hour)
		}
		res := func() M {
			return M{"status": "pending", "details": M{"message": "The merge is under way.", "uuid": id, "merge_method": pick(o.Method, "default"), "merge_action": "default", "expected_head_sha": pick(o.HeadID, p.HeadID), "bypass_rules": o.Bypass}}
		}
		c.S.Set(c.Ctx, key, id, 5*time.Minute)
		put(c.Ctx, res())
		ctx := c.Background()
		c.S.Go(func() {
			sha, err := c.S.Merge(ctx, r, p, o)
			switch {
			case err != nil:
				put(ctx, M{"status": "failed", "details": M{"message": err.Error()}})
			case sha == "":
				put(ctx, M{"status": "enqueued", "details": M{"message": "Pull Request added to the merge queue"}})
			default:
				put(ctx, M{"status": "merged", "details": M{"message": "Pull Request successfully merged", "sha": sha}})
			}
			c.S.Take(ctx, key)
		})
		return c.JSON(202, res())
	})
	a.pull("GET", "/merge-async/{uuid}", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		m := M{}
		if json.Unmarshal([]byte(c.S.Get(c.Ctx, "merge-result:"+c.P["uuid"])), &m) != nil || m["pull"] != float64(p.ID) {
			return core.ErrNotFound
		}
		delete(m, "pull")
		return c.OK(m)
	})
	a.pull("PUT", "/update-branch", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b struct {
			Expect string `json:"expected_head_sha"`
			Method string `json:"update_method"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.UpdateBranch(c.Ctx, r, p, strings.ToLower(b.Method), b.Expect); err != nil {
			return err
		}
		return c.JSON(202, M{"message": "Updating pull request branch.", "url": c.r().Web("/%s/pull/%d", r.Full(), p.Issue.Number)})
	})
	// Not part of the usual API: what changed between two pushes.
	a.pull("GET", "/versions", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		l, err := c.S.Versions(c.Ctx, p)
		if err != nil {
			return err
		}
		return List(c, l, func(v *core.PullVersion) any {
			return M{"number": v.Number, "head_sha": v.HeadID, "base_sha": v.BaseID, "forced": v.Forced, "pusher": c.r().UserID(v.PusherID), "created_at": core.ISO(v.CreatedAt)}
		})
	})
	a.pull("GET", "/versions/{basehead}", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		x, y, _ := strings.Cut(c.P["basehead"], "...")
		s, err := c.S.VersionDiff(c.Ctx, r, p, x, y)
		if err != nil {
			return err
		}
		return c.OK(M{"range_diff": s})
	})

	// Asking for reviews.
	asked := func(c *Ctx, r *core.Repo, p *core.Pull) error {
		us, ts, err := c.S.ReviewRequests(c.Ctx, p.IssueID)
		if err != nil {
			return err
		}
		return c.OK(M{"users": list(us, c.r().User), "teams": list(ts, func(t *core.Team) any { return c.r().Team(r.Owner, t) })})
	}
	a.pull("GET", "/requested_reviewers", asked)
	type who struct {
		Reviewers []string
		Teams     []string `json:"team_reviewers"`
	}
	a.pull("POST", "/requested_reviewers", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b who
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.RequestReviews(c.Ctx, r, p, b.Reviewers, b.Teams); err != nil {
			return err
		}
		return c.JSON(201, c.r().Pull(r, p))
	})
	a.pull("DELETE", "/requested_reviewers", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b who
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.CancelReviews(c.Ctx, r, p, b.Reviewers, b.Teams); err != nil {
			return err
		}
		return c.OK(c.r().Pull(r, p))
	})

	// Reviews.
	a.pull("GET", "/reviews", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		l, err := c.S.Reviews(c.Ctx, p.IssueID)
		if err != nil {
			return err
		}
		return List(c, l, func(v *core.Review) any { return c.r().Review(r, p.Issue.Number, v) })
	})
	a.pull("POST", "/reviews", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b struct {
			Body, Event string
			Commit      string `json:"commit_id"`
			Comments    []lineBody
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		n := core.NewReview{Event: b.Event, Body: b.Body, CommitID: b.Commit}
		for _, x := range b.Comments {
			n.Comments = append(n.Comments, x.comment())
		}
		v, err := c.S.CreateReview(c.Ctx, r, p, n)
		if err != nil {
			return err
		}
		return c.OK(c.r().Review(r, p.Issue.Number, v))
	})
	review := func(method, path string, h func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error) {
		a.pull(method, "/reviews/{review_id}"+path, func(c *Ctx, r *core.Repo, p *core.Pull) error {
			v, err := c.S.Review(c.Ctx, p, c.Int("review_id"))
			if err != nil {
				return err
			}
			return h(c, r, p, v)
		})
	}
	show := func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		return c.OK(c.r().Review(r, p.Issue.Number, v))
	}
	review("GET", "", show)
	review("PUT", "", func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.EditReview(c.Ctx, r, p, v, b.Body); err != nil {
			return err
		}
		return show(c, r, p, v)
	})
	review("DELETE", "", func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		if err := c.S.DiscardReview(c.Ctx, v); err != nil {
			return err
		}
		return show(c, r, p, v)
	})
	review("GET", "/comments", func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		l, err := c.S.ReviewComments(c.Ctx, p.IssueID)
		if err != nil {
			return err
		}
		return c.lineComments(r, slices.DeleteFunc(l, func(x *core.Comment) bool { return x.ReviewID != v.ID }), true)
	})
	review("PUT", "/dismissals", func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		var b struct{ Message string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.DismissReview(c.Ctx, r, p, v, b.Message); err != nil {
			return err
		}
		return show(c, r, p, v)
	})
	review("POST", "/events", func(c *Ctx, r *core.Repo, p *core.Pull, v *core.Review) error {
		var b struct{ Body, Event string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.SubmitReview(c.Ctx, r, p, v, b.Event, b.Body); err != nil {
			return err
		}
		return show(c, r, p, v)
	})

	// Comments on lines.
	a.pull("GET", "/comments", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		l, err := c.S.ReviewComments(c.Ctx, p.IssueID)
		if err != nil {
			return err
		}
		return c.lineComments(r, slices.DeleteFunc(l, func(x *core.Comment) bool { return x.Pending || x.UpdatedAt < core.ParseTime(c.Q("since")) }), false)
	})
	a.repo("GET", "/pulls/comments", core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.Comment](c.Ctx, c.S.DB, "WHERE t.kind='review' AND t.repo_id=? AND t.pending=0 AND t.updated_at>=? ORDER BY t.id", r.ID, core.ParseTime(c.Q("since")))
		if err != nil {
			return err
		}
		return c.lineComments(r, l, false)
	})
	a.pull("POST", "/comments", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b lineBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		x, err := c.S.AddLineComment(c.Ctx, r, p, b.comment())
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().ReviewComment(r, p.Issue.Number, x, nil, c.position(r, x)))
	})
	a.pull("POST", "/comments/{comment_id}/replies", func(c *Ctx, r *core.Repo, p *core.Pull) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		x, err := c.S.AddLineComment(c.Ctx, r, p, core.LineComment{Body: b.Body, ReplyTo: c.Int("comment_id")})
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().ReviewComment(r, p.Issue.Number, x, nil, c.position(r, x)))
	})
	comment := func(method string, h func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error) {
		a.repo(method, "/pulls/comments/{comment_id}", core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
			x, xr, err := c.S.CommentByID(c.Ctx, c.Int("comment_id"), core.OnReview)
			if err != nil || xr.ID != r.ID {
				return core.ErrNotFound
			}
			i, err := db.ByID[core.Issue](c.Ctx, c.S.DB, x.SubjectID)
			if err != nil {
				return core.ErrNotFound
			}
			return h(c, r, i.Number, x)
		})
	}
	one := func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		rc, _ := c.S.ReactionCounts(c.Ctx, "comment", x.ID)
		return c.OK(c.r().ReviewComment(r, n, x, rc[x.ID], c.position(r, x)))
	}
	comment("GET", one)
	comment("PATCH", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.EditComment(c.Ctx, r, x, b.Body); err != nil {
			return err
		}
		return one(c, r, n, x)
	})
	comment("DELETE", func(c *Ctx, r *core.Repo, n int64, x *core.Comment) error {
		if err := c.S.DeleteComment(c.Ctx, r, x); err != nil {
			return err
		}
		return c.None()
	})

	a.checks()
	a.stacks()
}

type lineBody struct {
	Body, Path, Side string
	Commit           string `json:"commit_id"`
	Line, Position   int64
	StartLine        int64  `json:"start_line"`
	StartSide        string `json:"start_side"`
	ReplyTo          int64  `json:"in_reply_to"`
	Subject          string `json:"subject_type"`
}

func (b lineBody) comment() core.LineComment {
	return core.LineComment{Body: b.Body, Path: b.Path, Side: b.Side, CommitID: b.Commit, Line: b.Line, Position: b.Position, StartLine: b.StartLine, StartSide: b.StartSide, ReplyTo: b.ReplyTo, File: b.Subject == "file"}
}

// position counts a comment's line from the first hunk header, for old
// clients.
func (c *Ctx) position(r *core.Repo, x *core.Comment) any {
	if x.SubjectType == "file" || x.Line == 0 {
		return nil
	}
	n := strings.Count(x.Hunk, "\n")
	if n == 0 {
		n = 1
	}
	return n
}

func (c *Ctx) lineComments(r *core.Repo, l []*core.Comment, short bool) error {
	ids := []int64{}
	for _, x := range l {
		ids = append(ids, x.ID)
	}
	rc, _ := c.S.ReactionCounts(c.Ctx, "comment", ids...)
	nums, _ := c.S.DB.Pairs(c.Ctx, "SELECT id, number FROM issues WHERE repo_id=? AND pull=1", r.ID)
	if c.Q("direction") == "desc" {
		slices.Reverse(l)
	}
	return List(c, l, func(x *core.Comment) any {
		return c.r().ReviewComment(r, nums[x.SubjectID], x, rc[x.ID], c.position(r, x))
	})
}

// checks serves statuses, check runs and check suites.
func (a *API) checks() {
	a.repo("POST", "/statuses/{sha}", core.Write, "statuses", func(c *Ctx, r *core.Repo) error {
		var b struct {
			State, Description, Context string
			URL                         string `json:"target_url"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		s := &core.Status{CommitID: c.P["sha"], State: b.State, Desc: b.Description, Context: b.Context, TargetURL: b.URL}
		if err := c.S.AddStatus(c.Ctx, r, s); err != nil {
			return err
		}
		return c.JSON(201, c.r().Status(r, s))
	})
	a.repo("GET", "/commits/{ref*}/statuses", core.Read, "statuses", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["ref"])
		if err != nil {
			return err
		}
		l, err := c.S.Statuses(c.Ctx, r.ID, cm.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(s *core.Status) any { return c.r().Status(r, s) })
	})
	a.repo("GET", "/commits/{ref*}/status", core.Read, "statuses", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["ref"])
		if err != nil {
			return err
		}
		l, err := c.S.LatestStatuses(c.Ctx, r.ID, cm.ID)
		if err != nil {
			return err
		}
		x := c.r()
		return c.OK(M{"state": core.CombinedState(l), "statuses": list(l, func(s *core.Status) any {
			m := x.Status(r, s)
			delete(m, "creator")
			return m
		}), "sha": cm.ID, "total_count": len(l), "repository": x.MiniRepo(r), "commit_url": x.API("/repos/%s/commits/%s", r.Full(), cm.ID), "url": x.API("/repos/%s/commits/%s/status", r.Full(), cm.ID)})
	})

	type runBody struct {
		Name       *string
		Head       string  `json:"head_sha"`
		Details    *string `json:"details_url"`
		External   *string `json:"external_id"`
		Status     string
		Started    string `json:"started_at"`
		Conclusion string
		Completed  string `json:"completed_at"`
		Output     *struct {
			Title, Summary, Text *string
			Annotations          []core.Annotation
		}
		Actions []any
	}
	fill := func(c *Ctx, x *core.CheckRun, b *runBody) {
		set := func(to *string, v *string) {
			if v != nil {
				*to = *v
			}
		}
		set(&x.Name, b.Name)
		set(&x.DetailsURL, b.Details)
		set(&x.ExternalID, b.External)
		if b.Status != "" {
			x.Status = b.Status
		}
		if b.Conclusion != "" {
			x.Conclusion, x.Status = b.Conclusion, "completed"
		}
		if t := core.ParseTime(b.Started); t > 0 {
			x.StartedAt = t
		}
		if t := core.ParseTime(b.Completed); t > 0 {
			x.CompletedAt = t
		}
		if o := b.Output; o != nil {
			set(&x.Title, o.Title)
			set(&x.Summary, o.Summary)
			set(&x.Text, o.Text)
			x.Annotations.V = append(x.Annotations.V, o.Annotations...)
		}
		if b.Actions != nil {
			x.Actions.V = M{"actions": b.Actions}
		}
	}
	a.repo("POST", "/check-runs", core.Write, "checks", func(c *Ctx, r *core.Repo) error {
		var b runBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		id, err := c.S.Resolve(c.Ctx, r, b.Head)
		if err != nil {
			return core.Bad(422, "No commit found for SHA: %s", b.Head)
		}
		x := &core.CheckRun{HeadID: id, App: "api"}
		if v := c.Viewer(); v.App != nil {
			x.App, x.AppID = v.App.Slug, v.App.ID
		} else if v.Token != nil && v.Token.Kind == core.TokenJob {
			x.App = "ci"
		}
		fill(c, x, &b)
		if err := c.S.SaveCheckRun(c.Ctx, r, x); err != nil {
			return err
		}
		return c.JSON(201, c.r().CheckRun(r, x))
	})
	run := func(method, path string, need core.Level, h func(c *Ctx, r *core.Repo, x *core.CheckRun) error) {
		a.repo(method, "/check-runs/{check_run_id}"+path, need, "checks", func(c *Ctx, r *core.Repo) error {
			x, err := db.ByID[core.CheckRun](c.Ctx, c.S.DB, c.Int("check_run_id"))
			if err != nil || x.RepoID != r.ID {
				return core.ErrNotFound
			}
			return h(c, r, x)
		})
	}
	run("GET", "", core.Read, func(c *Ctx, r *core.Repo, x *core.CheckRun) error { return c.OK(c.r().CheckRun(r, x)) })
	run("PATCH", "", core.Write, func(c *Ctx, r *core.Repo, x *core.CheckRun) error {
		if x.JobID != 0 {
			return core.Forbid("This check belongs to a workflow run.")
		}
		var b runBody
		if err := c.Decode(&b); err != nil {
			return err
		}
		fill(c, x, &b)
		if err := c.S.SaveCheckRun(c.Ctx, r, x); err != nil {
			return err
		}
		return c.OK(c.r().CheckRun(r, x))
	})
	run("GET", "/annotations", core.Read, func(c *Ctx, r *core.Repo, x *core.CheckRun) error {
		return List(c, x.Annotations.V, func(n core.Annotation) any {
			col := func(v int64) any {
				if v == 0 {
					return nil
				}
				return v
			}
			return M{"path": n.Path, "start_line": n.StartLine, "end_line": n.EndLine, "start_column": col(n.StartCol), "end_column": col(n.EndCol), "annotation_level": n.Level, "title": null(n.Title), "message": n.Message, "raw_details": null(n.Raw), "blob_href": c.r().Web("/%s/blob/%s/%s", r.Full(), x.HeadID, esc(n.Path))}
		})
	})
	run("POST", "/rerequest", core.Write, func(c *Ctx, r *core.Repo, x *core.CheckRun) error {
		c.S.Emit(c.Ctx, &core.Event{Name: "check_run", Action: "rerequested", Repo: r, CheckRun: x, Sender: c.Viewer().User})
		return c.JSON(201, M{})
	})
	runs := func(c *Ctx, r *core.Repo, q string, args ...any) error {
		if pick(c.Q("filter"), "latest") == "latest" {
			q += " AND t.id IN (SELECT MAX(id) FROM check_runs WHERE repo_id=" + strconv.FormatInt(r.ID, 10) + " GROUP BY head_id, suite_id, name)"
		}
		if s := c.Q("check_name"); s != "" {
			q += " AND t.name=?"
			args = append(args, s)
		}
		if s := c.Q("status"); s != "" {
			q += " AND t.status=?"
			args = append(args, s)
		}
		l, err := db.Many[core.CheckRun](c.Ctx, c.S.DB, q+" ORDER BY t.id DESC", args...)
		if err != nil {
			return err
		}
		return Counted(c, "check_runs", l, func(x *core.CheckRun) any { return c.r().CheckRun(r, x) })
	}
	a.repo("GET", "/commits/{ref*}/check-runs", core.Read, "checks", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["ref"])
		if err != nil {
			return err
		}
		return runs(c, r, "WHERE t.repo_id=? AND t.head_id=?", r.ID, cm.ID)
	})
	a.repo("GET", "/commits/{ref*}/check-suites", core.Read, "checks", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["ref"])
		if err != nil {
			return err
		}
		l, err := db.Many[core.CheckSuite](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.head_id=? ORDER BY t.id", r.ID, cm.ID)
		if err != nil {
			return err
		}
		return Counted(c, "check_suites", l, func(s *core.CheckSuite) any { return c.r().CheckSuite(r, s) })
	})
	suite := func(method, path string, need core.Level, h func(c *Ctx, r *core.Repo, s *core.CheckSuite) error) {
		a.repo(method, "/check-suites/{check_suite_id}"+path, need, "checks", func(c *Ctx, r *core.Repo) error {
			s, err := db.ByID[core.CheckSuite](c.Ctx, c.S.DB, c.Int("check_suite_id"))
			if err != nil || s.RepoID != r.ID {
				return core.ErrNotFound
			}
			return h(c, r, s)
		})
	}
	suite("GET", "", core.Read, func(c *Ctx, r *core.Repo, s *core.CheckSuite) error { return c.OK(c.r().CheckSuite(r, s)) })
	suite("GET", "/check-runs", core.Read, func(c *Ctx, r *core.Repo, s *core.CheckSuite) error {
		return runs(c, r, "WHERE t.repo_id=? AND t.suite_id=?", r.ID, s.ID)
	})
	suite("POST", "/rerequest", core.Write, func(c *Ctx, r *core.Repo, s *core.CheckSuite) error {
		c.S.Emit(c.Ctx, &core.Event{Name: "check_suite", Action: "rerequested", Repo: r, CheckSuite: s, Sender: c.Viewer().User})
		return c.JSON(201, M{})
	})
	a.repo("POST", "/check-suites", core.Write, "checks", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Head string `json:"head_sha"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		id, err := c.S.Resolve(c.Ctx, r, b.Head)
		if err != nil {
			return core.Bad(422, "No commit found for SHA: %s", b.Head)
		}
		s := &core.CheckSuite{RepoID: r.ID, HeadID: id, App: "api", Status: "queued", CreatedAt: db.Now(), UpdatedAt: db.Now()}
		if v := c.Viewer(); v.App != nil {
			s.App, s.AppID = v.App.Slug, v.App.ID
		}
		if have, err := db.One[core.CheckSuite](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.head_id=? AND t.app=? AND t.app_id=?", r.ID, id, s.App, s.AppID); err == nil {
			return c.OK(c.r().CheckSuite(r, have))
		}
		if err := db.Insert(c.Ctx, c.S.DB, s); err != nil {
			return err
		}
		return c.JSON(201, c.r().CheckSuite(r, s))
	})
}

func (a *API) stacks() {
	show := func(c *Ctx, r *core.Repo, s *core.Stack) (M, error) {
		l, err := c.S.StackPulls(c.Ctx, s.ID)
		if err != nil {
			return nil, err
		}
		x := c.r()
		base := ""
		if len(l) > 0 {
			base = l[0].BaseRef
		}
		open := false
		for _, p := range l {
			open = open || p.Issue.Open()
		}
		full := x.API("/repos/%s", r.Full())
		return M{"id": s.ID, "node_id": node.ID("STK", s.ID), "number": s.Number, "url": x.API("/repos/%s/stacks/%d", r.Full(), s.Number), "open": open, "base": M{"ref": base}, "creator": x.UserID(s.CreatorID), "created_at": core.ISO(s.CreatedAt), "updated_at": core.ISO(s.UpdatedAt),
			"pull_requests": list(l, func(p *core.Pull) any {
				m := x.Pull(r, p)
				m["position"], m["merged"] = p.StackPos, p.Merged()
				m["url"] = full + "/pulls/" + strconv.FormatInt(p.Issue.Number, 10)
				return m
			})}, nil
	}
	a.repo("GET", "/stacks", core.Read, "pull_requests", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.Stack](c.Ctx, c.S.DB, "WHERE t.repo_id=? ORDER BY t.number DESC", r.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(s *core.Stack) any { m, _ := show(c, r, s); return m })
	})
	type body struct {
		Pulls []int64 `json:"pull_requests"`
	}
	a.repo("POST", "/stacks", core.Write, "pull_requests", func(c *Ctx, r *core.Repo) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		s, err := c.S.CreateStack(c.Ctx, r, b.Pulls)
		if err != nil {
			return err
		}
		m, err := show(c, r, s)
		if err != nil {
			return err
		}
		return c.JSON(201, m)
	})
	stack := func(method, path string, need core.Level, h func(c *Ctx, r *core.Repo, s *core.Stack) error) {
		a.repo(method, "/stacks/{stack_number}"+path, need, "pull_requests", func(c *Ctx, r *core.Repo) error {
			s, err := db.One[core.Stack](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.number=?", r.ID, c.Int("stack_number"))
			if err != nil {
				return core.ErrNotFound
			}
			return h(c, r, s)
		})
	}
	stack("GET", "", core.Read, func(c *Ctx, r *core.Repo, s *core.Stack) error {
		m, err := show(c, r, s)
		if err != nil {
			return err
		}
		return c.OK(m)
	})
	stack("POST", "/add", core.Write, func(c *Ctx, r *core.Repo, s *core.Stack) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.AddToStack(c.Ctx, r, s, b.Pulls); err != nil {
			return err
		}
		m, err := show(c, r, s)
		if err != nil {
			return err
		}
		return c.OK(m)
	})
	stack("POST", "/unstack", core.Write, func(c *Ctx, r *core.Repo, s *core.Stack) error {
		m, err := show(c, r, s)
		if err != nil {
			return err
		}
		if err := c.S.Unstack(c.Ctx, r, s); err != nil {
			return err
		}
		m["open"], m["pull_requests"] = false, []any{}
		return c.OK(m)
	})
	stack("POST", "/rebase", core.Write, func(c *Ctx, r *core.Repo, s *core.Stack) error {
		if err := c.S.RebaseStack(c.Ctx, r, s); err != nil {
			return err
		}
		m, err := show(c, r, s)
		if err != nil {
			return err
		}
		return c.OK(m)
	})
}
