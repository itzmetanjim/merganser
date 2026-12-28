package web

import (
	"net/http"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// pullTalk adds reviews, pushes and commits to a conversation.
func (p *Page) pullTalk(i *core.Issue, pull *core.Pull, out []*Entry) ([]*Entry, error) {
	s := p.S
	rs, err := s.Reviews(p.Ctx, i.ID)
	if err != nil {
		return nil, err
	}
	threads, err := p.threads(pull)
	if err != nil {
		return nil, err
	}
	re := map[int64][]core.ReactionCount{}
	if len(rs) > 0 {
		ids := make([]int64, len(rs))
		for i, r := range rs {
			ids[i] = r.ID
		}
		if re, err = s.ReactionCounts(p.Ctx, "review", ids...); err != nil {
			return nil, err
		}
	}
	by := map[int64][]*ThreadView{}
	for _, t := range threads {
		by[t.First().ReviewID] = append(by[t.First().ReviewID], t)
	}
	for _, r := range rs {
		if r.State == "PENDING" {
			continue
		}
		e := &Entry{At: r.SubmittedAt, ID: r.ID, Kind: "review", By: p.U(r.AuthorID), Review: r, Threads: by[r.ID]}
		e.Icon, e.Tone = "eye", ""
		switch r.State {
		case "APPROVED":
			e.Icon, e.Tone = "circle-check", "good"
		case "CHANGES_REQUESTED":
			e.Icon, e.Tone = "file-diff", "bad"
		}
		if r.Body != "" {
			e.S = p.say(&Said{Kind: "review", ID: r.ID, Anchor: "review-" + itoa(r.ID), By: e.By, Body: r.Body, At: r.SubmittedAt, Reacts: re[r.ID], Save: issuePath(p.Repo, i) + "/reviews/" + itoa(r.ID) + "/edit", Verb: "said"})
		} else if len(e.Threads) == 0 && r.State == "COMMENTED" {
			continue // only answers in other threads
		}
		out = append(out, e)
	}
	// Commits, put where they were pushed.
	cs, err := s.PullCommits(p.Ctx, p.Repo, pull, 250)
	if err != nil {
		return out, nil
	}
	vs, _ := s.Versions(p.Ctx, pull)
	at := map[string]int64{}
	for _, v := range vs {
		at[v.HeadID] = v.CreatedAt
	}
	var g *Entry
	when := int64(0)
	for k := len(cs) - 1; k >= 0; k-- { // newest first, to know the push of each
		if t, ok := at[cs[k].ID]; ok {
			when = t
		}
		if when == 0 {
			when = pull.Issue.CreatedAt
		}
		if g == nil || g.At != when {
			g = &Entry{At: when, Kind: "commits", Icon: "commit"}
			out = append([]*Entry{g}, out...)
		}
		g.Commits = append([]*CommitView{p.commitView(cs[k])}, g.Commits...)
	}
	return out, nil
}

// threads loads the conversations on lines.
func (p *Page) threads(pull *core.Pull) ([]*ThreadView, error) {
	ts, by, err := p.S.Threads(p.Ctx, pull.IssueID)
	if err != nil {
		return nil, err
	}
	var all []*core.Comment
	for _, t := range ts {
		all = append(all, by[t.ID]...)
	}
	said, err := p.comments("comment", all)
	if err != nil {
		return nil, err
	}
	at := map[int64]*Said{}
	for _, x := range said {
		at[x.ID] = x
	}
	var out []*ThreadView
	for _, t := range ts {
		v := &ThreadView{Thread: t, CanResolve: p.User != nil && (p.Role >= core.Write || pull.Issue.AuthorID == p.User.ID)}
		for _, c := range by[t.ID] {
			v.L = append(v.L, at[c.ID])
			v.Pending = v.Pending || c.Pending
			if _, ok := core.Suggestion(c.Body); ok && !t.Outdated && c.Line > 0 && pull.Issue.Open() && p.User != nil {
				if h := p.S.HeadRepo(p.Ctx, pull); h != nil && p.S.NeedPush(p.Ctx, h, pull.HeadRef) == nil {
					v.CanApply = true
				}
			}
		}
		if len(v.L) == 0 {
			continue
		}
		v.Rows = hunkRows(v.First())
		out = append(out, v)
	}
	return out, nil
}

// hunkRows draws the last lines of the hunk that a comment was made on.
func hunkRows(c *core.Comment) []DiffRow {
	l := strings.Split(strings.TrimSuffix(c.Hunk, "\n"), "\n")
	var out []DiffRow
	o, n := 0, 0
	for _, s := range l {
		if strings.HasPrefix(s, "@@") {
			o, n = hunkStart(s)
			continue
		}
		if s == "" {
			continue
		}
		r := DiffRow{HTML: escHTML(s[1:])}
		switch s[0] {
		case '+':
			r.Kind, r.New = "add", n
			n++
		case '-':
			r.Kind, r.Old = "del", o
			o++
		case ' ':
			r.Kind, r.Old, r.New = "ctx", o, n
			o++
			n++
		default:
			continue
		}
		out = append(out, r)
	}
	keep := 4
	if c.OrigStartLine > 0 {
		keep = max(keep, int(c.OrigLine-c.OrigStartLine)+2)
	}
	return out[max(0, len(out)-keep):]
}

func hunkStart(s string) (o, n int) {
	f := strings.Fields(s)
	if len(f) > 2 {
		a, _, _ := strings.Cut(strings.TrimPrefix(f[1], "-"), ",")
		b, _, _ := strings.Cut(strings.TrimPrefix(f[2], "+"), ",")
		o, n = int(whole(a)), int(whole(b))
	}
	return
}

func (w *Web) thePull(p *Page) (*core.Pull, error) {
	x, err := w.S.Pull(p.Ctx, p.Repo, p.N("n"))
	if err != nil {
		return nil, core.ErrNotFound
	}
	return x, nil
}

// pullData is what all tabs of a pull request show.
func (w *Web) pullData(p *Page, x *core.Pull, tab string) (M, error) {
	d, err := p.issueData(x.Issue, x)
	if err != nil {
		return nil, err
	}
	d["Pull"], d["PTab"] = x, tab
	h := w.S.HeadRepo(p.Ctx, x)
	d["HeadRepo"] = h
	d["HeadOwner"] = p.U(x.HeadOwnerID)
	name := x.HeadRef
	if h == nil || h.ID != p.Repo.ID {
		name = p.U(x.HeadOwnerID).Login + ":" + x.HeadRef
	}
	d["HeadName"] = name
	if x.Merged() {
		d["MergedBy"] = p.U(x.MergedBy)
	}
	q, err := w.S.Requirements(p.Ctx, p.Repo, x)
	if err != nil {
		return nil, err
	}
	d["Need"] = q
	n, bad, wait := 0, 0, 0
	for _, c := range q.Checks {
		if c.State != "expected" {
			n++
		}
		if c.Failed() {
			bad++
		}
		if c.Pending() {
			wait++
		}
	}
	d["CheckCount"], d["CheckBad"], d["CheckWait"] = n, bad, wait
	lines, _ := w.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM comments WHERE kind='review' AND subject_id=? AND pending=0", x.IssueID)
	d["SaidCount"] = x.Issue.Comments + lines
	if x.StackID != 0 {
		l, err := w.S.StackPulls(p.Ctx, x.StackID)
		if err != nil {
			return nil, err
		}
		d["Stack"] = l
	} else if p.Can("write") {
		if l, s := w.S.Underneath(p.Ctx, p.Repo, x); len(l) > 0 {
			d["CanStack"], d["Joins"] = l, s != nil
		}
	}
	if p.User != nil {
		d["Pending"] = w.S.PendingReview(p.Ctx, x.IssueID)
	}
	d["CanPushHead"] = h != nil && p.User != nil && w.S.NeedPush(p.Ctx, h, x.HeadRef) == nil
	return d, nil
}

func (w *Web) pullView(p *Page) error {
	i, err := w.S.IssueByNumber(p.Ctx, p.Repo, p.N("n"))
	if err != nil {
		return core.ErrNotFound
	}
	if !i.IsPull {
		return p.Go(issuePath(p.Repo, i))
	}
	x, err := w.S.Pull(p.Ctx, p.Repo, i.Number)
	if err != nil {
		return err
	}
	w.S.Seen(p.Ctx, "PullRequest", i.ID)
	d, err := w.pullData(p, x, "talk")
	if err != nil {
		return err
	}
	if d["Talk"], err = p.talk(x.Issue, x); err != nil {
		return err
	}
	if err := w.reviewers(p, x, d); err != nil {
		return err
	}
	d["Closes"], err = p.issueRows(w.S.ClosingIssues(p.Ctx, p.Repo, x.Issue))
	if err != nil {
		return err
	}
	w.mergeBox(p, x, d)
	return p.Render("pulls/view", d)
}

// pullLive answers with the box about merging as it is now, for a page that is
// open while checks run.
func (w *Web) pullLive(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	d, err := w.pullData(p, x, "talk")
	if err != nil {
		return err
	}
	w.mergeBox(p, x, d)
	d["Done"] = !x.Issue.Open()
	return p.Partial("pulls/view", "merge-live", d)
}

func (w *Web) mergeBox(p *Page, x *core.Pull, d M) {
	if x.Issue.Open() && p.Can("write") {
		w.mergeForm(p, x, d)
	}
	if x.QueuedAt != 0 {
		l, _ := w.S.Queue(p.Ctx, p.Repo.ID, x.BaseRef)
		for n, e := range l {
			if e.IssueID == x.IssueID {
				d["QueueAt"] = n + 1
			}
		}
	}
	// Checks take a moment to turn up after a push.
	d["Live"] = x.Issue.Open() && (d["CheckWait"].(int) > 0 || x.QueuedAt != 0 || x.AutoMerge.V != nil || db.Now()-x.Issue.UpdatedAt < 120)
}

// mergeForm prepares the box that merges.
func (w *Web) mergeForm(p *Page, x *core.Pull, d M) {
	q := d["Need"].(*core.Requirements)
	var ms []M
	for _, m := range q.Methods {
		t, b := w.S.MergeMessage(p.Ctx, p.Repo, x, m)
		ms = append(ms, M{"Key": m, "Title": t, "Body": b,
			"Name": map[string]string{"merge": "Merge commit", "squash": "Squash and merge", "rebase": "Rebase and merge"}[m],
			"Help": map[string]string{"merge": "Keep every commit and add one that joins them.", "squash": "Put all changes into a single commit.", "rebase": "Put each commit on top of " + x.BaseRef + ", with no joining commit."}[m]})
	}
	d["Methods"] = ms
}

// reviewers sums up who was asked and what they said.
func (w *Web) reviewers(p *Page, x *core.Pull, d M) error {
	rs, err := w.S.Reviews(p.Ctx, x.IssueID)
	if err != nil {
		return err
	}
	users, teams, err := w.S.ReviewRequests(p.Ctx, x.IssueID)
	if err != nil {
		return err
	}
	type row struct {
		U     *core.User
		T     *core.Team
		State string
		Again bool // may be asked once more
	}
	helper := int64(0)
	if w.S.Reviewer != nil {
		helper = w.S.Reviewer(p.Ctx, p.Repo)
	}
	last := map[int64]string{}
	var order []int64
	for _, r := range rs {
		if r.State == "PENDING" || r.AuthorID == x.Issue.AuthorID {
			continue
		}
		if _, ok := last[r.AuthorID]; !ok {
			order = append(order, r.AuthorID)
		}
		if r.State != "COMMENTED" || last[r.AuthorID] == "" {
			last[r.AuthorID] = r.State
		}
	}
	var out []row
	asked := map[int64]bool{}
	for _, u := range users {
		asked[u.ID] = true
		out = append(out, row{U: u, State: "asked"})
	}
	for _, t := range teams {
		out = append(out, row{T: t, State: "asked"})
	}
	for _, id := range order {
		if !asked[id] {
			u := p.U(id)
			out = append(out, row{U: u, State: strings.ToLower(last[id]), Again: !u.Agent() || u.ID == helper && p.Can("write")})
		}
	}
	d["Reviewers"] = out
	d["Asked"] = asked
	if p.Can("triage") && p.Repo.Owner.IsOrg() {
		d["AllTeams"], _ = w.S.Teams(p.Ctx, p.Repo.Owner)
	}
	return nil
}

func (w *Web) pullCommits(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	d, err := w.pullData(p, x, "commits")
	if err != nil {
		return err
	}
	l, err := w.S.PullCommits(p.Ctx, p.Repo, x, 250)
	if err != nil {
		return err
	}
	slices.Reverse(l)
	days := byDay(p.commitViews(l))
	slices.Reverse(days)
	for _, y := range days {
		slices.Reverse(y.L)
	}
	d["Days"] = days
	if d["Versions"], err = w.S.Versions(p.Ctx, x); err != nil {
		return err
	}
	return p.Render("pulls/commits", d)
}

func (w *Web) pullChecks(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	d, err := w.pullData(p, x, "checks")
	if err != nil {
		return err
	}
	q := d["Need"].(*core.Requirements)
	var pick *core.Check
	for _, c := range q.Checks {
		if c.Run != nil && (p.Q("run") == itoa(c.Run.ID) || p.Q("run") == "" && (pick == nil || c.Failed() && !pick.Failed())) {
			pick = c
		}
	}
	d["Pick"] = pick
	return p.Render("pulls/checks", d)
}

func (w *Web) pullFiles(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	d, err := w.pullData(p, x, "files")
	if err != nil {
		return err
	}
	g := w.S.Git(p.Repo)
	base, head := x.MergeBase, x.HeadID
	cs, err := w.S.PullCommits(p.Ctx, p.Repo, x, 250)
	if err != nil {
		return err
	}
	d["CommitList"] = cs
	if vs, err := w.S.Versions(p.Ctx, x); err == nil {
		d["Versions"] = vs
	}
	whole := true
	if s := p.V("range"); s != "" {
		whole = false
		a, b, ok := strings.Cut(s, "..")
		if !ok {
			b = a
			c, err := g.Commit(a)
			if err != nil {
				return core.ErrNotFound
			}
			a = c.Parent()
			d["One"] = c
		}
		base, head = a, b
		if _, err := g.Commit(head); err != nil {
			return core.ErrNotFound
		}
	} else if s := p.Q("versions"); s != "" {
		// What changed between two pushes, without what came from the base.
		whole = false
		a, b, _ := strings.Cut(s, "..")
		t, err := w.S.VersionDiff(p.Ctx, p.Repo, x, a, b)
		if err != nil {
			return err
		}
		d["RangeDiff"], d["VA"], d["VB"] = t, a, b
		return p.Render("pulls/versions", d)
	}
	v, err := p.diff(g, base, head)
	if err != nil {
		return err
	}
	v.Pull = true
	v.CanTalk = whole && d["MayTalk"] == true
	v.Review, _ = d["Pending"].(*core.Review)
	if whole {
		ts, err := p.threads(x)
		if err != nil {
			return err
		}
		var notes []core.Annotation
		runs, _ := w.S.LatestCheckRuns(p.Ctx, p.Repo.ID, x.HeadID)
		for _, r := range runs {
			notes = append(notes, r.Annotations.V...)
		}
		v.finish(ts, notes)
	} else {
		v.finish(nil, nil)
	}
	if p.User != nil {
		seen := w.S.ViewedFiles(p.Ctx, x)
		n := 0
		for _, f := range v.Files {
			id := f.NewID
			if f.Status == "removed" {
				id = ""
			}
			if was, ok := seen[f.Path()]; ok && was == id {
				f.Viewed = "yes"
			} else if ok {
				f.Viewed = "changed"
			}
			if f.Viewed == "yes" {
				n++
				if f.Shut == "" {
					f.Shut = "You have looked at this file."
				}
			}
		}
		d["Seen"] = n
	}
	if o := w.S.CodeOwners(p.Repo, x.BaseRef); o != nil {
		for _, f := range v.Files {
			f.Owners = o.For(f.Path())
		}
	}
	d["Diff"], d["Whole"] = v, whole
	return p.Render("pulls/files", d)
}

// pullText serves .diff and .patch.
func (w *Web) pullText(p *Page) error {
	n, ext, _ := strings.Cut(p.V("n"), ".")
	x, err := w.S.Pull(p.Ctx, p.Repo, whole(n))
	if err != nil || ext != "diff" && ext != "patch" {
		return core.ErrNotFound
	}
	g := w.S.Git(p.Repo)
	var b []byte
	if ext == "diff" {
		b, err = g.DiffText(p.Ctx, x.MergeBase, x.HeadID)
	} else {
		b, err = g.Patches(p.Ctx, x.MergeBase, x.HeadID)
	}
	if err != nil {
		return err
	}
	p.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err = p.W.Write(b)
	return err
}

func (w *Web) pullAct(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	s, r := w.S, p.Repo
	path := issuePath(r, x.Issue)
	switch p.V("act") {
	case "merge":
		m := p.F("method")
		o := core.MergeOptions{Method: m, Title: p.F("title." + m), Message: p.Text("message." + m), HeadID: p.F("head"), Bypass: p.On("bypass")}
		if p.F("do") == "auto" {
			err = s.SetAutoMerge(p.Ctx, r, x, &core.AutoMerge{Method: m, Title: o.Title, Message: o.Message})
			break
		}
		_, err = s.Merge(p.Ctx, r, x, o)
	case "auto-off":
		err = s.SetAutoMerge(p.Ctx, r, x, nil)
	case "dequeue":
		err = s.Dequeue(p.Ctx, r, x, "MANUAL")
	case "update":
		err = s.UpdateBranch(p.Ctx, r, x, p.F("method"), p.F("head"))
	case "ready":
		err = s.SetDraft(p.Ctx, r, x, !p.On("on"))
	case "base":
		err = s.SetBase(p.Ctx, r, x, p.F("base"))
	case "delete-branch":
		err = s.DeleteHead(p.Ctx, r, x)
	case "restore-branch":
		err = s.RestoreHead(p.Ctx, r, x)
	case "reviewers":
		err = w.setReviewers(p, x)
	case "revert":
		n, err := s.Revert(p.Ctx, r, x, "", "", false)
		if err != nil {
			return err
		}
		return p.Go(issuePath(r, n.Issue))
	case "review":
		return w.saveReview(p, x)
	case "line":
		return w.lineComment(p, x)
	case "viewed":
		if err := s.MarkViewed(p.Ctx, r, x, p.F("path"), p.On("on")); err != nil {
			return err
		}
		if p.wantsJSON() {
			return p.JSON(200, M{})
		}
		return p.Go(path + "/files")
	case "apply":
		var ids []int64
		for _, i := range p.Fs("comment") {
			ids = append(ids, whole(i))
		}
		_, err = s.ApplySuggestions(p.Ctx, r, x, ids, p.F("message"))
	case "maintainers":
		x.MaintEdit = p.On("on")
		if x.Issue.AuthorID != p.User.ID {
			return core.ErrForbidden
		}
		err = db.Save(p.Ctx, s.DB, x, "maintainer_edit")
	case "stack":
		if p.F("do") == "stack" {
			if err := s.StackUp(p.Ctx, r, x); err != nil {
				return err
			}
			break
		}
		if x.StackID == 0 {
			return core.ErrNotFound
		}
		st, err := db.ByID[core.Stack](p.Ctx, s.DB, x.StackID)
		if err != nil {
			return err
		}
		if p.F("do") == "rebase" {
			err = s.RebaseStack(p.Ctx, r, st)
		} else {
			err = s.Unstack(p.Ctx, r, st)
		}
		if err != nil {
			return err
		}
	default:
		return w.issueAct(p)
	}
	if err != nil {
		return err
	}
	return p.Go(path)
}

func (w *Web) setReviewers(p *Page, x *core.Pull) error {
	want, wantT := p.Fs("reviewers"), p.Fs("teams")
	users, teams, err := w.S.ReviewRequests(p.Ctx, x.IssueID)
	if err != nil {
		return err
	}
	var add, drop, addT, dropT []string
	have := map[string]bool{}
	for _, u := range users {
		have[u.Login] = true
		if !slices.Contains(want, u.Login) && p.F("again") == "" {
			drop = append(drop, u.Login)
		}
	}
	for _, l := range want {
		if !have[l] {
			add = append(add, l)
		}
	}
	for _, t := range teams {
		have["/"+t.Slug] = true
		if !slices.Contains(wantT, t.Slug) && p.F("again") == "" {
			dropT = append(dropT, t.Slug)
		}
	}
	for _, l := range wantT {
		if !have["/"+l] {
			addT = append(addT, l)
		}
	}
	if len(add)+len(addT) > 0 {
		if err := w.S.RequestReviews(p.Ctx, p.Repo, x, add, addT); err != nil {
			return err
		}
	}
	if len(drop)+len(dropT) > 0 {
		return w.S.CancelReviews(p.Ctx, p.Repo, x, drop, dropT)
	}
	return nil
}

func (w *Web) saveReview(p *Page, x *core.Pull) error {
	ev := p.F("event")
	path := issuePath(p.Repo, x.Issue)
	v := w.S.PendingReview(p.Ctx, x.IssueID)
	if p.F("do") == "discard" {
		if v != nil {
			if err := w.S.DiscardReview(p.Ctx, v); err != nil {
				return err
			}
		}
		return p.Go(path+"/files", "Your review was discarded.")
	}
	body := strings.TrimSpace(p.Text("body"))
	if v != nil {
		if err := w.S.SubmitReview(p.Ctx, p.Repo, x, v, ev, body); err != nil {
			return err
		}
		return p.Go(path + "#review-" + itoa(v.ID))
	}
	n, err := w.S.CreateReview(p.Ctx, p.Repo, x, core.NewReview{Event: ev, Body: body, CommitID: p.F("head")})
	if err != nil {
		return err
	}
	return p.Go(path + "#review-" + itoa(n.ID))
}

// lineComment adds a comment to a line, at once or to a review in progress.
func (w *Web) lineComment(p *Page, x *core.Pull) error {
	c := core.LineComment{Body: p.Text("body"), Path: p.F("path"), Side: p.F("side"), Line: p.FN("line"), StartLine: p.FN("start"), ReplyTo: p.FN("reply_to"), File: p.On("file")}
	if c.StartLine > 0 {
		c.StartSide = c.Side
	}
	back := issuePath(p.Repo, x.Issue)
	if p.F("from") != "talk" {
		back += "/files"
	}
	if t := p.FN("resolve"); t != 0 {
		th, err := db.ByID[core.Thread](p.Ctx, w.S.DB, t)
		if err != nil || th.IssueID != x.IssueID {
			return core.ErrNotFound
		}
		if strings.TrimSpace(c.Body) != "" {
			if _, err := w.S.AddLineComment(p.Ctx, p.Repo, x, c); err != nil {
				return err
			}
		}
		if err := w.S.ResolveThread(p.Ctx, p.Repo, x, th, p.F("do") != "unresolve"); err != nil {
			return err
		}
		return p.Go(back)
	}
	v := w.S.PendingReview(p.Ctx, x.IssueID)
	if c.ReplyTo == 0 && (v != nil || p.F("do") == "review") {
		n, err := w.S.PendComment(p.Ctx, p.Repo, x, c)
		if err != nil {
			return err
		}
		return p.Go(back + "#comment-" + itoa(n.ID))
	}
	n, err := w.S.AddLineComment(p.Ctx, p.Repo, x, c)
	if err != nil {
		return err
	}
	return p.Go(back + "#comment-" + itoa(n.ID))
}

func (w *Web) reviewAct(p *Page) error {
	x, err := w.thePull(p)
	if err != nil {
		return err
	}
	v, err := w.S.Review(p.Ctx, x, p.N("id"))
	if err != nil {
		return core.ErrNotFound
	}
	switch p.V("act") {
	case "edit":
		err = w.S.EditReview(p.Ctx, p.Repo, x, v, p.Text("body"))
	case "dismiss":
		err = w.S.DismissReview(p.Ctx, p.Repo, x, v, p.F("message"))
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(issuePath(p.Repo, x.Issue) + "#review-" + itoa(v.ID))
}

// compare shows a difference and offers a pull request for it.
func (w *Web) compare(p *Page) error {
	spec := p.V("rest")
	g := w.S.Git(p.Repo)
	d := M{"Tab": "code", "Title": "Compare", "Branches": p.refs(nil)["Branches"], "BaseRepo": p.Repo}
	if w.S.PullsOn(p.Repo) {
		d["Tab"] = "pulls"
	}
	if strings.HasSuffix(spec, ".diff") || strings.HasSuffix(spec, ".patch") {
		plain := strings.HasSuffix(spec, ".diff")
		c, err := w.S.Compare(p.Ctx, p.Repo, strings.TrimSuffix(strings.TrimSuffix(spec, ".diff"), ".patch"))
		if err != nil {
			return core.ErrNotFound
		}
		defer c.Close()
		f := c.Git.Patches
		if plain {
			f = c.Git.DiffText
		}
		b, err := f(p.Ctx, c.From(), c.HeadID)
		if err != nil {
			return err
		}
		p.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err = p.W.Write(b)
		return err
	}
	if b, h := p.Q("base"), p.Q("head"); h != "" {
		if b == "" {
			b = p.Repo.Branch
		}
		http.Redirect(p.W, p.R, p.Path("/compare/%s...%s", escPath(b), escPath(h)), http.StatusFound)
		return nil
	}
	if spec == "" {
		// Offer the branches that have something new.
		type row struct {
			*git.Ref
			Ahead int
		}
		var fresh []row
		l, _ := p.branches("-committerdate", 30)
		for _, b := range l {
			if b.Short() == p.Repo.Branch {
				continue
			}
			if a, _, err := g.AheadBehind(p.Ctx, "refs/heads/"+p.Repo.Branch, b.Commit); err == nil && a > 0 && w.S.PullForBranch(p.Ctx, p.Repo.ID, b.Short()) == nil {
				fresh = append(fresh, row{b, a})
			}
		}
		d["Fresh"] = fresh
		d["Base"], d["Head"] = p.Repo.Branch, p.Repo.Branch
		if src := p.ForkSource(); src != nil {
			d["Source"] = src
		}
		return p.Render("pulls/compare", d)
	}
	c, err := w.S.Compare(p.Ctx, p.Repo, spec)
	if err != nil {
		return core.Bad(404, "These two can't be compared. One of them may be gone.")
	}
	defer c.Close()
	d["C"], d["Base"], d["Head"] = c, c.BaseRef, c.HeadRef
	if c.Head.ID != p.Repo.ID {
		d["Head"] = c.Head.Owner.Login + ":" + c.Head.Name + ":" + c.HeadRef
	}
	cs, err := c.Git.Log(p.Ctx, git.LogOptions{Rev: c.HeadID, Not: []string{c.BaseID}, Limit: 250})
	if err != nil {
		return err
	}
	slices.Reverse(cs)
	was := p.Repo
	p.Repo = c.Head
	d["Commits"] = p.commitViews(cs)
	p.Repo = was
	v, err := p.diffWith(p.Ctx, c.Git, c.From(), c.HeadID, c.Base, c.Head)
	if err != nil {
		return err
	}
	v.finish(nil, nil)
	d["Diff"] = v
	_, e1 := g.Branch(c.BaseRef)
	_, e2 := w.S.Git(c.Head).Branch(c.HeadRef)
	if e1 == nil && e2 == nil && w.S.PullsOn(p.Repo) && !p.Repo.Archived {
		d["Can"] = c.Ahead > 0
		if c.Head.ID == p.Repo.ID {
			d["Exists"] = w.S.PullForBranch(p.Ctx, p.Repo.ID, c.HeadRef)
		}
		m, err := c.Git.MergeTree(p.Ctx, "", c.BaseID, c.HeadID)
		if err == nil {
			d["Clean"], d["Conflicts"] = len(m.Conflicts) == 0, m.Conflicts
		}
		title := p.Q("title")
		body := p.Q("body")
		if title == "" {
			if len(cs) == 1 {
				title = cs[0].Title()
				if body == "" {
					body = cs[0].Body()
				}
			} else {
				title = capital(strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(c.HeadRef[strings.LastIndex(c.HeadRef, "/")+1:])))
			}
		}
		names, texts := w.S.PullTemplates(p.Ctx, p.Repo)
		t := p.Q("template")
		if t == "" && len(names) > 0 {
			t = names[0]
		}
		if x := texts[t]; x != "" {
			body = strings.TrimSpace(body + "\n\n" + x)
		}
		d["TitleText"], d["Body"], d["PullTemplates"] = title, body, names
		if p.User != nil {
			p.mute(d, w.S.MayPull(p.Ctx, p.Repo))
			if err := p.sidebarChoices(d); err != nil {
				return err
			}
		}
	}
	return p.Render("pulls/compare", d)
}

func (w *Web) pullCreate(p *Page) error {
	n := core.NewPull{NewIssue: core.NewIssue{Title: p.F("title"), Body: p.Text("body"), Labels: p.Fs("labels"), Assignees: p.Fs("assignees"), Milestone: p.FN("milestone")},
		Head: p.F("head"), Base: p.F("base"), Draft: p.F("do") == "draft", MaintEdit: p.On("maintainers"), Reviewers: p.Fs("reviewers")}
	x, err := w.S.CreatePull(p.Ctx, p.Repo, n)
	if err != nil {
		return err
	}
	return p.Go(issuePath(p.Repo, x.Issue))
}

func (w *Web) queue(p *Page) error {
	b := p.V("rest")
	if b == "" {
		b = p.Repo.Branch
	}
	l, err := w.S.Queue(p.Ctx, p.Repo.ID, b)
	if err != nil {
		return err
	}
	var out []M
	for _, e := range l {
		i, _, err := w.S.IssueByID(p.Ctx, e.IssueID)
		if err != nil {
			continue
		}
		rows, err := p.issueRows([]*core.Issue{i})
		if err != nil {
			return err
		}
		out = append(out, M{"E": e, "I": rows[0], "By": p.U(e.UserID)})
	}
	return p.Render("pulls/queue", M{"Tab": "pulls", "Rows": out, "Branch": b, "Title": "Merge queue"})
}

func (w *Web) checkRun(p *Page) error {
	c, err := db.ByID[core.CheckRun](p.Ctx, w.S.DB, p.N("id"))
	if err != nil || c.RepoID != p.Repo.ID {
		return core.ErrNotFound
	}
	if c.DetailsURL != "" && c.Summary == "" && c.Text == "" && local(c.DetailsURL) {
		return p.Go(c.DetailsURL)
	}
	cm, _ := w.S.Git(p.Repo).Commit(c.HeadID)
	return p.Render("pulls/check", M{"Tab": "code", "Pick": &core.Check{Name: c.Name, State: map[bool]string{true: c.Conclusion, false: c.Status}[c.Status == "completed"], Run: c, App: c.App}, "Commit": cm, "Title": c.Name})
}
