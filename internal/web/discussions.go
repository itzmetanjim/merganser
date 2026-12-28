package web

import (
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

type discussionRow struct {
	*core.Discussion
	By     *core.User
	Cat    *core.Category
	Labels []*core.Label
	Voted  bool
}

func (w *Web) discussionRows(p *Page, l []*core.Discussion, cats []*core.Category) []*discussionRow {
	ids := make([]int64, len(l))
	for i, x := range l {
		ids[i] = x.ID
	}
	_, mine := w.S.Votes(p.Ctx, "discussion", ids...)
	var out []*discussionRow
	for _, x := range l {
		r := &discussionRow{Discussion: x, By: p.U(x.AuthorID), Labels: w.S.DiscussionLabels(p.Ctx, x.ID), Voted: mine[x.ID]}
		if i := slices.IndexFunc(cats, func(c *core.Category) bool { return c.ID == x.CategoryID }); i >= 0 {
			r.Cat = cats[i]
		}
		out = append(out, r)
	}
	return out
}

func (w *Web) cats(p *Page) ([]*core.Category, error) {
	if !w.S.DiscussionsOn(p.Repo) {
		return nil, core.ErrNotFound
	}
	return w.S.Categories(p.Ctx, p.Repo)
}

func (w *Web) discussions(p *Page) error {
	cats, err := w.cats(p)
	if err != nil {
		return err
	}
	f := core.DiscussionFilter{State: p.Q("state"), Text: p.Q("q"), Sort: p.Q("sort"), Label: p.Q("label"), Page: p.Num(), Per: 25}
	if f.State == "" {
		f.State = "open"
	}
	d := M{"Tab": "discussions", "Title": "Discussions", "Cats": cats, "State": f.State}
	if s := p.V("category"); s != "" {
		i := slices.IndexFunc(cats, func(c *core.Category) bool { return c.Slug == s })
		if i < 0 {
			return core.ErrNotFound
		}
		f.Category = cats[i].ID
		d["Cat"], d["Title"] = cats[i], cats[i].Name
	}
	switch p.Q("answered") {
	case "yes", "no":
		b := p.Q("answered") == "yes"
		f.Answered = &b
	}
	l, n, err := w.S.Discussions(p.Ctx, p.Repo, f)
	if err != nil {
		return err
	}
	rows := w.discussionRows(p, l, cats)
	var pins, rest []*discussionRow
	for _, x := range rows {
		if x.Pinned && f.Text == "" && f.Category == 0 {
			pins = append(pins, x)
		} else {
			rest = append(rest, x)
		}
	}
	d["Pins"], d["Rows"], d["Pager"] = pins, rest, p.pager(25, n)
	d["Helpers"], _ = db.Many[core.User](p.Ctx, w.S.DB, "WHERE t.id IN (SELECT c.author_id FROM comments c JOIN discussions d ON d.answer_id=c.id WHERE d.repo_id=?) LIMIT 8", p.Repo.ID)
	return p.Render("talk/list", d)
}

func (w *Web) discussionNew(p *Page) error {
	if err := w.S.MayTalk(p.Ctx, p.Repo, nil); err != nil && p.User != nil {
		return err // before anything is written
	}
	cats, err := w.cats(p)
	if err != nil {
		return err
	}
	d := M{"Tab": "discussions", "Title": "New discussion", "Cats": cats, "Name": p.Q("title"), "Text": p.Q("body")}
	if s := p.Q("category"); s != "" {
		if i := slices.IndexFunc(cats, func(c *core.Category) bool { return c.Slug == s }); i >= 0 {
			d["Cat"] = cats[i]
			if d["Text"] == "" {
				if n, b := w.S.Config(p.Repo, "", "DISCUSSION_TEMPLATE/"+s+".md"); n != "" {
					d["Text"] = string(b)
				}
			}
		}
	}
	if p.Can("triage") {
		d["Labels"], _ = w.S.RepoLabels(p.Ctx, p.Repo.ID)
	}
	return p.Render("talk/new", d)
}

func (w *Web) discussionCreate(p *Page) error {
	n := core.NewDiscussion{Title: p.F("title"), Body: p.Text("body"), Category: p.FN("category"), Labels: p.Fs("labels")}
	if o := p.Fs("option"); len(o) > 0 {
		n.Poll = &core.Poll{Question: p.F("question")}
		for _, s := range o {
			if s = strings.TrimSpace(s); s != "" {
				n.Poll.Options = append(n.Poll.Options, s)
			}
		}
	}
	x, err := w.S.CreateDiscussion(p.Ctx, p.Repo, n)
	if err != nil {
		return err
	}
	return p.Go(p.Path("/discussions/%d", x.Number))
}

// talkNode is an answer with what was said below it.
type talkNode struct {
	S     *Said
	Kids  []*Said
	Votes int64
	Voted bool
}

func (w *Web) discussion(p *Page) error {
	cats, err := w.cats(p)
	if err != nil {
		return err
	}
	x, err := w.S.Discussion(p.Ctx, p.Repo, p.N("n"))
	if err != nil {
		if i, e := w.S.IssueByNumber(p.Ctx, p.Repo, p.N("n")); e == nil {
			return p.Go(issuePath(p.Repo, i))
		}
		return err
	}
	w.S.Seen(p.Ctx, "Discussion", x.ID)
	row := w.discussionRows(p, []*core.Discussion{x}, cats)[0]
	re, err := w.S.ReactionCounts(p.Ctx, "discussion", x.ID)
	if err != nil {
		return err
	}
	head := p.say(&Said{Kind: "discussion", ID: x.ID, Anchor: "discussion-" + itoa(x.ID), By: p.U(x.AuthorID), Body: x.Body, At: x.CreatedAt, Edited: x.EditedAt, Reacts: re[x.ID], Verb: "started this", Save: p.Path("/discussions/%d/edit", x.Number), Open: p.Q("edit") == "body"})
	l, err := w.S.DiscussionComments(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	said, err := p.comments("discussioncomment", l)
	if err != nil {
		return err
	}
	ids := make([]int64, len(l))
	for i, c := range l {
		ids[i] = c.ID
	}
	votes, mine := w.S.Votes(p.Ctx, "comment", ids...)
	byID := map[int64]*talkNode{}
	var nodes []*talkNode
	var answer *talkNode
	for _, s := range said {
		if s.C.ReplyTo != 0 && byID[s.C.ReplyTo] != nil {
			byID[s.C.ReplyTo].Kids = append(byID[s.C.ReplyTo].Kids, s)
			continue
		}
		n := &talkNode{S: s, Votes: votes[s.ID], Voted: mine[s.ID]}
		byID[s.ID] = n
		nodes = append(nodes, n)
		if s.ID == x.AnswerID {
			answer = n
		}
	}
	if answer == nil && x.AnswerID != 0 {
		for _, s := range said {
			if s.ID == x.AnswerID {
				answer = &talkNode{S: s}
			}
		}
	}
	switch p.Q("sort") {
	case "new":
		slices.Reverse(nodes)
	case "top":
		slices.SortStableFunc(nodes, func(a, b *talkNode) int { return int(b.Votes - a.Votes) })
	}
	d := M{"Tab": "discussions", "Title": x.Title, "X": row, "Head": head, "Nodes": nodes, "Answer": answer, "Cats": cats, "N": len(l)}
	d["CanEdit"] = p.User != nil && (p.User.ID == x.AuthorID || p.Can("triage"))
	d["MayAnswer"] = row.Cat != nil && row.Cat.Format == "answer" && d["CanEdit"] == true
	p.mute(d, w.S.MayTalk(p.Ctx, p.Repo, nil))
	if x.Locked && !p.Can("triage") {
		d["MayTalk"] = false
	}
	d["Taking"] = w.talkers(p, x, l)
	if p.User != nil {
		s, _ := w.S.Subscription(p.Ctx, p.User.ID, "discussion", x.ID)
		d["Sub"] = s
		d["Replies"] = p.replies()
	}
	if p.Can("triage") {
		d["AllLabels"], _ = w.S.RepoLabels(p.Ctx, p.Repo.ID)
	}
	if q := x.Poll.V; q != nil {
		n, my := w.S.PollResult(p.Ctx, x)
		var all int64
		for _, v := range n {
			all += v
		}
		var o []M
		for i, s := range q.Options {
			o = append(o, M{"I": i, "Text": s, "N": n[int64(i)], "Mine": my == int64(i)})
		}
		d["Poll"] = M{"Question": q.Question, "Options": o, "All": all, "Voted": my >= 0}
	}
	return p.Render("talk/view", d)
}

func (w *Web) talkers(p *Page, x *core.Discussion, l []*core.Comment) []*core.User {
	seen := map[int64]bool{x.AuthorID: true}
	out := []*core.User{}
	if u := p.U(x.AuthorID); u != nil {
		out = append(out, u)
	}
	for _, c := range l {
		if !seen[c.AuthorID] && len(out) < 24 {
			seen[c.AuthorID] = true
			if u := p.U(c.AuthorID); u != nil {
				out = append(out, u)
			}
		}
	}
	return out
}

func (w *Web) discussionAct(p *Page) error {
	if _, err := w.cats(p); err != nil {
		return err
	}
	s, r := w.S, p.Repo
	x, err := s.Discussion(p.Ctx, r, p.N("n"))
	if err != nil {
		return err
	}
	at := p.Path("/discussions/%d", x.Number)
	switch act := p.V("act"); act {
	case "comment":
		body := p.Text("body")
		if strings.TrimSpace(body) != "" || p.F("do") == "" {
			c, err := s.AddDiscussionComment(p.Ctx, r, x, body, p.FN("reply_to"))
			if err != nil {
				return err
			}
			at += "#discussioncomment-" + itoa(c.ID)
		}
		if do := p.F("do"); do == "close" || do == "reopen" {
			if err := s.SetDiscussion(p.Ctx, r, x, do, p.F("reason")); err != nil {
				return err
			}
		}
		return p.Go(at)
	case "edit":
		var title, body *string
		if p.R.Form.Has("title") {
			v := p.F("title")
			title = &v
		}
		if p.R.Form.Has("body") {
			v := p.Text("body")
			body = &v
		}
		err = s.EditDiscussion(p.Ctx, r, x, title, body, p.FN("category"))
	case "answer":
		c, _, e := s.CommentByID(p.Ctx, p.FN("comment"), core.OnDiscussion)
		if e != nil || c.SubjectID != x.ID {
			return core.ErrNotFound
		}
		err = s.SetAnswer(p.Ctx, r, x, c, p.On("on"))
	case "vote":
		kind, id := "discussion", x.ID
		if c := p.FN("comment"); c != 0 {
			kind, id = "comment", c
		}
		err = s.Vote(p.Ctx, r, kind, id, 0, p.On("on"))
	case "poll":
		err = s.Vote(p.Ctx, r, "poll", x.ID, p.FN("option"), true)
	case "labels":
		err = s.LabelDiscussion(p.Ctx, r, x, p.Fs("labels"))
	case "subscribe":
		err = s.SetSubscription(p.Ctx, "discussion", x.ID, map[bool]string{true: "subscribed", false: "ignored"}[p.On("on")])
	case "delete":
		if err := s.DeleteDiscussion(p.Ctx, r, x); err != nil {
			return err
		}
		return p.Go(p.Path("/discussions"), "Deleted the discussion.")
	case "close", "reopen", "lock", "unlock", "pin", "unpin":
		err = s.SetDiscussion(p.Ctx, r, x, act, p.F("reason"))
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(at)
}

func (w *Web) categoryForm(p *Page) error {
	cats, err := w.cats(p)
	if err != nil {
		return err
	}
	return p.Render("talk/categories", M{"Tab": "discussions", "Title": "Categories", "Cats": cats})
}

func (w *Web) categorySave(p *Page) error {
	cats, err := w.cats(p)
	if err != nil {
		return err
	}
	x := &core.Category{RepoID: p.Repo.ID, CreatedAt: db.Now()}
	if id := p.FN("id"); id != 0 {
		i := slices.IndexFunc(cats, func(c *core.Category) bool { return c.ID == id })
		if i < 0 {
			return core.ErrNotFound
		}
		x = cats[i]
		if p.F("do") == "delete" {
			to := p.FN("to")
			if to == id || !slices.ContainsFunc(cats, func(c *core.Category) bool { return c.ID == to }) {
				return core.Bad(422, "Choose another category for the discussions in this one.")
			}
			w.S.DB.Exec(p.Ctx, "UPDATE discussions SET category_id=? WHERE category_id=?", to, id)
			if _, err := w.S.DB.Exec(p.Ctx, "DELETE FROM categories WHERE id=?", id); err != nil {
				return err
			}
			return p.Back("Deleted " + x.Name + ".")
		}
	}
	x.Name, x.Emoji, x.Desc, x.UpdatedAt = p.F("name"), p.F("emoji"), p.F("description"), db.Now()
	if x.Name == "" {
		return core.Invalid("Category", "name", "missing_field", "A category needs a name.")
	}
	if f := p.F("format"); slices.Contains([]string{"open", "answer", "announcement", "poll"}, f) {
		x.Format = f
	}
	if x.Emoji == "" {
		x.Emoji = "💬"
	}
	if x.ID == 0 {
		first := core.Slug(x.Name)
		if first == "" {
			first = "category"
		}
		x.Slug = first
		for n := 2; w.S.DB.Has(p.Ctx, "SELECT 1 FROM categories WHERE repo_id=? AND slug=?", p.Repo.ID, x.Slug); n++ {
			x.Slug = first + "-" + itoa(int64(n))
		}
		err = db.Insert(p.Ctx, w.S.DB, x)
	} else {
		err = db.Save(p.Ctx, w.S.DB, x)
	}
	if err != nil {
		return err
	}
	return p.Back("Saved.")
}
