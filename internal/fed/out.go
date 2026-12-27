package fed

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// told is a task: an activity for people elsewhere who are found when it runs.
type told struct {
	Repo, Issue, Comment int64
	What                 string
	By                   int64
}

// event passes on what happens here to those elsewhere whom it concerns.
func (x *Fed) event(ctx context.Context, e *core.Event) {
	if e.Name == "follow" && e.User != nil && e.User.Remote() {
		if err := x.FollowUser(ctx, e.Sender, e.User, e.Action != "deleted"); err != nil {
			x.S.Log.Warn("federation", "follow", e.User.Login, "error", err)
		}
		return
	}
	r := e.Repo
	if r == nil || r.Visibility != "public" {
		return
	}
	by := int64(0)
	if e.Sender != nil {
		by = e.Sender.ID
	}
	later := func(t told) {
		t.Repo, t.By = r.ID, by
		if err := x.S.Later(ctx, "fed-tell", "", t, 0); err != nil {
			x.S.Log.Error("federation", "error", err)
		}
	}
	switch e.Name {
	case "issue_comment":
		if e.Issue == nil || e.Comment == nil || e.Quiet {
			return
		}
		if e.Action == "deleted" {
			x.gone(ctx, r, e.Issue, e.Comment)
		} else if e.Action == "created" || e.Action == "edited" {
			later(told{Issue: e.Issue.ID, Comment: e.Comment.ID, What: e.Action})
		}
	case "issues", "pull_request":
		if e.Issue == nil || e.Quiet {
			return
		}
		switch e.Action {
		case "opened":
			if strings.Contains(e.Issue.Body, "@") {
				later(told{Issue: e.Issue.ID, What: "opened"})
			}
		case "closed", "reopened":
			what := e.Action
			if e.Pull != nil && e.Pull.Merged() {
				what = "merged"
			}
			later(told{Issue: e.Issue.ID, What: what})
		}
	case "release":
		if e.Action == "published" && !e.Quiet {
			x.release(ctx, r, e.Release)
		}
	case "push":
		if e.Push != nil {
			x.push(ctx, r, strings.TrimPrefix(e.Push.Ref, "refs/heads/"))
		}
	}
}

// partners are the accounts elsewhere that take part in an issue.
func (x *Fed) partners(ctx context.Context, i *core.Issue, but int64) []*core.User {
	l, err := db.Many[core.User](ctx, x.S.DB, "WHERE t.host<>'' AND t.status='active' AND t.id<>? AND t.id IN (SELECT user_id FROM subscriptions WHERE kind='issue' AND subject_id=? AND ignored=0)", but, i.ID)
	if err != nil {
		x.S.Log.Error("federation", "error", err)
	}
	return l
}

// called are the accounts elsewhere whose full names a text holds.
func (x *Fed) called(ctx context.Context, s string) []*core.User {
	var l []*core.User
	for n, m := range core.FindFar(s) {
		if n == 10 {
			break
		}
		u, err := x.S.UserByLogin(ctx, m)
		if err != nil {
			_, h, _ := strings.Cut(m, "@")
			if !x.Allowed(h) {
				continue
			}
			at, err := x.Find(ctx, m)
			if err != nil {
				continue
			}
			if u, _, err = x.Actor(ctx, at, false); err != nil || u == nil {
				continue
			}
		}
		if u.Remote() {
			l = append(l, u)
		}
	}
	return l
}

// goodbyeTask tells those elsewhere who know an account that it is deleted.
func (x *Fed) goodbyeTask(ctx context.Context, t *core.Task) error {
	var g core.Goodbye
	if json.Unmarshal([]byte(t.Payload), &g) != nil {
		return nil
	}
	id := x.userID(g.User)
	return x.Send(ctx, id, M{"type": "Delete", "object": id, "to": []any{all}}, g.Inboxes...)
}

func (x *Fed) tellTask(ctx context.Context, t *core.Task) error {
	var p told
	if json.Unmarshal([]byte(t.Payload), &p) != nil {
		return nil
	}
	r, err := x.public(ctx, p.Repo)
	if err != nil {
		return nil
	}
	i, err := db.ByID[core.Issue](ctx, x.S.DB, p.Issue)
	if err != nil {
		return nil
	}
	by := x.S.UserByID(ctx, p.By)
	to := x.partners(ctx, i, p.By)
	var act M
	from := x.repo(r)
	switch {
	case p.Comment != 0:
		c, err := db.ByID[core.Comment](ctx, x.S.DB, p.Comment)
		if err != nil {
			return nil
		}
		if p.What == "created" {
			for _, u := range x.called(ctx, c.Body) {
				if !slices.ContainsFunc(to, func(o *core.User) bool { return o.ID == u.ID }) && u.ID != p.By {
					x.S.Subscribe(ctx, u.ID, "issue", i.ID, "mention")
					to = append(to, u)
				}
			}
		}
		o := x.commentDoc(ctx, r, i, c)
		act = M{"type": map[bool]string{true: "Create", false: "Update"}[p.What == "created"], "object": o, "to": []any{all}}
		if !by.Remote() && by.ID != 0 && c.AuthorID == by.ID {
			from = x.user(by)
		}
		var tags, cc []any
		for _, u := range to {
			tags = append(tags, M{"type": "Mention", "href": u.ActorURL, "name": "@" + u.Login})
			cc = append(cc, u.ActorURL)
		}
		o["tag"], o["cc"], act["cc"] = tags, cc, cc
	case p.What == "opened":
		to = nil
		for _, u := range x.called(ctx, i.Body) {
			x.S.Subscribe(ctx, u.ID, "issue", i.ID, "mention")
			to = append(to, u)
		}
		// Servers without tickets show this as a post by who wrote it.
		o := x.ticketDoc(ctx, r, i)
		o["type"], o["content"] = "Note", "<p><strong>"+str(o, "summary")+"</strong></p>"+str(o, "content")
		var tags, cc []any
		for _, u := range to {
			tags = append(tags, M{"type": "Mention", "href": u.ActorURL, "name": "@" + u.Login})
			cc = append(cc, u.ActorURL)
		}
		delete(o, "summary")
		delete(o, "context")
		o["tag"], o["cc"] = tags, cc
		act = M{"type": "Create", "object": o, "to": []any{all}, "cc": cc}
		from = x.who(ctx, i.AuthorID)
	default:
		act = M{"type": "Update", "object": x.ticketDoc(ctx, r, i), "summary": p.What, "attributedTo": x.who(ctx, p.By), "to": []any{all}}
	}
	if len(to) == 0 || !strings.HasPrefix(from, x.S.Cfg.Instance.URL) {
		return nil
	}
	var in []string
	for _, u := range to {
		_, doc, err := x.Actor(ctx, u.ActorURL, false)
		if err != nil {
			if core.StatusOf(err) == 404 {
				continue
			}
			return err // the queue tries again
		}
		in = append(in, shared(doc))
	}
	return x.Send(ctx, from, act, in...)
}

func (x *Fed) gone(ctx context.Context, r *core.Repo, i *core.Issue, c *core.Comment) {
	from := x.who(ctx, c.AuthorID)
	if c.RemoteURL != "" || !strings.HasPrefix(from, x.S.Cfg.Instance.URL) {
		return
	}
	var in []string
	for _, u := range x.partners(ctx, i, 0) {
		if _, doc, err := x.Actor(ctx, u.ActorURL, false); err == nil {
			in = append(in, shared(doc))
		}
	}
	x.Send(ctx, from, M{"type": "Delete", "object": M{"type": "Tombstone", "id": x.comment(c)}, "to": []any{all}}, in...)
}

func (x *Fed) followers(ctx context.Context, kind string, id int64) []string {
	l, _ := x.S.DB.Strs(ctx, "SELECT DISTINCT inbox FROM fed_follows WHERE kind=? AND local_id=?", kind, id)
	return l
}

func (x *Fed) release(ctx context.Context, r *core.Repo, v *core.Release) {
	in := x.followers(ctx, "repo", r.ID)
	if len(in) == 0 {
		return
	}
	name := v.Name
	if name == "" {
		name = v.Tag
	}
	at := x.url("/%s/releases/tag/%s", r.Full(), v.Tag)
	o := x.text(ctx, r, M{"id": x.url("/_fed/releases/%d", v.ID), "type": "Note", "name": r.Full() + ": " + name, "url": at, "attributedTo": x.repo(r), "published": when(v.PublishedAt), "to": []any{all}, "cc": []any{x.repo(r) + "/followers"}}, v.Body)
	o["content"] = fmt.Sprintf(`<p><a href="%s">%s</a></p>`, esc(at), esc(r.Full()+": "+name)) + str(o, "content")
	x.Send(ctx, x.repo(r), M{"type": "Create", "object": o, "to": []any{all}, "cc": []any{x.repo(r) + "/followers"}}, in...)
}

// push tells the targets of pull requests that go elsewhere about new commits.
func (x *Fed) push(ctx context.Context, r *core.Repo, b string) {
	l, _ := db.Many[Offer](ctx, x.S.DB, "WHERE t.repo_id=? AND t.branch=?", r.ID, b)
	for _, o := range l {
		x.Send(ctx, x.repo(r), M{"type": "Push", "context": x.repo(r), "target": x.branch(r, b), "to": []any{o.Target}}, o.Inbox)
	}
}

func (x *Fed) branch(r *core.Repo, b string) M {
	return M{"type": "Branch", "context": x.repo(r), "ref": "refs/heads/" + b, "name": b}
}

// What people here do elsewhere.

func (x *Fed) need(ctx context.Context) (*core.User, error) {
	v := core.From(ctx)
	if v.User == nil {
		return nil, core.ErrLogin
	}
	return v.User, nil
}

func (x *Fed) link(ctx context.Context, kind string, u *core.User, doc M) *Follower {
	f, err := db.One[Follower](ctx, x.S.DB, "WHERE t.kind=? AND t.local_id=? AND t.actor_url=?", kind, u.ID, str(doc, "id"))
	if err != nil {
		return nil
	}
	return f
}

// Follow follows a repository elsewhere, or stops.
func (x *Fed) Follow(ctx context.Context, doc M, on bool) error {
	u, err := x.need(ctx)
	if err != nil {
		return err
	}
	return x.follows(ctx, u, doc, on)
}

// FollowUser is Follow for a person that an account here stands for.
func (x *Fed) FollowUser(ctx context.Context, u, target *core.User, on bool) error {
	_, doc, err := x.Actor(ctx, target.ActorURL, false)
	if err != nil {
		return err
	}
	return x.follows(ctx, u, doc, on)
}

func (x *Fed) follows(ctx context.Context, u *core.User, doc M, on bool) error {
	return x.tie(ctx, u, doc, "out", "Follow", "waiting", on)
}

// Star gives a repository elsewhere a star, or takes it back.
func (x *Fed) Star(ctx context.Context, doc M, on bool) error {
	u, err := x.need(ctx)
	if err != nil {
		return err
	}
	if on {
		if err := x.S.NeedAddress(ctx); err != nil {
			return err
		}
	}
	return x.tie(ctx, u, doc, "star", "Like", "", on)
}

func (x *Fed) tie(ctx context.Context, u *core.User, doc M, kind, t, state string, on bool) error {
	have := x.link(ctx, kind, u, doc)
	id := str(doc, "id")
	if on == (have != nil) {
		return nil
	}
	if on {
		a := x.url("/_fed/activities/%s", core.RandHex(16))
		if err := db.Insert(ctx, x.S.DB, &Follower{Kind: kind, LocalID: u.ID, ActorURL: id, Inbox: str(doc, "inbox"), Name: name(doc), State: state, Activity: a, CreatedAt: db.Now()}); err != nil {
			return err
		}
		return x.Send(ctx, x.user(u), M{"id": a, "type": t, "object": id, "to": []any{id}}, str(doc, "inbox"))
	}
	if _, err := x.S.DB.Exec(ctx, "DELETE FROM fed_follows WHERE id=?", have.ID); err != nil {
		return err
	}
	return x.Send(ctx, x.user(u), M{"type": "Undo", "object": M{"id": have.Activity, "type": t, "actor": x.user(u), "object": id}, "to": []any{id}}, str(doc, "inbox"))
}

// Open opens an issue elsewhere. What became of it arrives later.
func (x *Fed) Open(ctx context.Context, doc M, title, body string) error {
	u, err := x.need(ctx)
	if err != nil {
		return err
	}
	if err := x.S.NeedAddress(ctx); err != nil {
		return err
	}
	n, err := x.note(ctx, u, doc, title, body)
	if err != nil {
		return err
	}
	return x.Send(ctx, x.user(u), M{"type": "Offer", "object": x.noteDoc(ctx, n), "target": str(doc, "id"), "to": []any{str(doc, "id")}}, n.Inbox)
}

func (x *Fed) note(ctx context.Context, u *core.User, repo M, title, body string) (*Note, error) {
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	if !is(repo, "Repository", "TicketTracker") {
		return nil, core.Bad(422, "That isn't a repository.")
	}
	if title == "" {
		return nil, core.Bad(422, "It needs a title.")
	}
	n := &Note{UID: core.RandHex(16), UserID: u.ID, Context: str(repo, "id"), Inbox: str(repo, "inbox"), Title: clip(title, 250), Body: body, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return n, db.Insert(ctx, x.S.DB, n)
}

// Say comments on a ticket elsewhere.
func (x *Fed) Say(ctx context.Context, ticket M, body string) error {
	u, err := x.need(ctx)
	if err != nil {
		return err
	}
	if err := x.S.NeedAddress(ctx); err != nil {
		return err
	}
	if body = strings.TrimSpace(body); body == "" {
		return core.Bad(422, "There is nothing to send.")
	}
	home, err := x.Get(ctx, ref(ticket["context"]), false)
	if err != nil {
		return err
	}
	n := &Note{UID: core.RandHex(16), UserID: u.ID, Context: str(ticket, "id"), Inbox: str(home, "inbox"), Body: body, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if err := db.Insert(ctx, x.S.DB, n); err != nil {
		return err
	}
	return x.Send(ctx, x.user(u), M{"type": "Create", "object": x.noteDoc(ctx, n), "to": []any{all}, "cc": []any{str(home, "id")}}, n.Inbox)
}

// Change gives a comment that was sent elsewhere another text, or takes it back
// when there is none.
func (x *Fed) Change(ctx context.Context, uid, body string) (*Note, error) {
	u, err := x.need(ctx)
	if err != nil {
		return nil, err
	}
	n, err := db.One[Note](ctx, x.S.DB, "WHERE t.uid=?", uid)
	if err != nil || n.UserID != u.ID || n.Title != "" {
		return nil, core.ErrNotFound
	}
	id := x.url("/_fed/notes/%s", n.UID)
	if body = strings.TrimSpace(body); body == "" {
		if _, err := x.S.DB.Exec(ctx, "DELETE FROM fed_notes WHERE id=?", n.ID); err != nil {
			return nil, err
		}
		return n, x.Send(ctx, x.user(u), M{"type": "Delete", "object": M{"type": "Tombstone", "id": id}, "to": []any{all}}, n.Inbox)
	}
	n.Body, n.UpdatedAt = body, db.Now()
	if err := db.Save(ctx, x.S.DB, n, "body", "updated_at"); err != nil {
		return nil, err
	}
	return n, x.Send(ctx, x.user(u), M{"type": "Update", "object": x.noteDoc(ctx, n), "to": []any{all}}, n.Inbox)
}

// Origin is where a copy came from.
type Origin struct {
	RepoID   int64  `db:"repo_id"`
	ActorURL string `db:"actor_url"`
	CloneURL string `db:"clone_url"`
	Name     string `db:"name"`
}

// From gives the repository elsewhere that one here was copied from, or nil.
func (x *Fed) From(ctx context.Context, r *core.Repo) *Origin {
	o := &Origin{}
	err := x.S.DB.Rows(ctx, "SELECT repo_id,actor_url,clone_url,name FROM fed_forks WHERE repo_id=?", []any{r.ID}, func(scan func(...any) error) error {
		return scan(&o.RepoID, &o.ActorURL, &o.CloneURL, &o.Name)
	})
	if err != nil || o.RepoID == 0 {
		return nil
	}
	return o
}

// Copy makes a repository here from one elsewhere, so that changes can be
// offered from it.
func (x *Fed) Copy(ctx context.Context, doc M, owner *core.User, title string) (*core.Repo, error) {
	if !is(doc, "Repository") {
		return nil, core.Bad(422, "That isn't a repository.")
	}
	address, err := x.clone(ctx, doc)
	if err != nil {
		return nil, err
	}
	from, err := x.S.Reach(ctx, address, "", "", x.S.Cfg.Federation.AllowPrivateHosts)
	if err != nil {
		return nil, err
	}
	if _, err := x.check(ctx, from.URL); err != nil {
		return nil, err
	}
	if title == "" {
		title = str(doc, "name")
	}
	f := str(doc, "objectFormat")
	if f != "sha256" {
		f = "sha1"
	}
	n := core.NewRepo{Name: title, Desc: clip(plain(str(doc, "summary")), 350), Visibility: "public", Format: f, Branch: str(doc, "mainBranch")}
	n.Settings.NoIssues, n.Settings.NoWiki, n.Settings.NoCI = true, true, true
	r, err := x.S.CreateRepo(ctx, owner, n)
	if err != nil {
		return nil, err
	}
	if _, err := x.S.DB.Exec(ctx, "INSERT INTO fed_forks (repo_id,actor_url,clone_url,name) VALUES (?,?,?,?)", r.ID, str(doc, "id"), from.URL, name(doc)); err != nil {
		return nil, err
	}
	return r, x.S.Later(ctx, "fed-copy", "", r.ID, 0)
}

func (x *Fed) copyTask(ctx context.Context, t *core.Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	r, err := x.S.RepoByID(ctx, id)
	if err != nil {
		return nil
	}
	o := x.From(ctx, r)
	if o == nil {
		return nil
	}
	x.S.Owner(ctx, r)
	from, err := x.S.Reach(ctx, o.CloneURL, "", "", x.S.Cfg.Federation.AllowPrivateHosts)
	if err != nil {
		return err
	}
	return x.S.CopyRemote(ctx, r, from)
}

// Propose offers the changes on a branch here to a repository elsewhere.
func (x *Fed) Propose(ctx context.Context, r *core.Repo, b string, doc M, base, title, body string) error {
	u, err := x.need(ctx)
	if err != nil {
		return err
	}
	if err := x.S.NeedAddress(ctx); err != nil {
		return err
	}
	if err := x.S.Need(ctx, r, core.Write, "contents"); err != nil {
		return err
	}
	if r.Visibility != "public" {
		return core.Bad(422, "Another server can only read public repositories.")
	}
	if _, err := x.S.Git(r).Branch(b); err != nil {
		return core.Bad(422, "There is no branch %q.", b)
	}
	if f := str(doc, "objectFormat"); f != "" && f != string(r.Format) {
		return core.Bad(422, "%s uses %s and %s uses %s, so git can't move commits between them.", r.Full(), r.Format, name(doc), f)
	}
	if len(refs(doc["sendPatchesTo"])) == 0 {
		return core.Bad(422, "%s doesn't take pull requests.", name(doc))
	}
	if x.S.DB.Has(ctx, "SELECT 1 FROM fed_pulls WHERE repo_id=? AND branch=? AND target=?", r.ID, b, str(doc, "id")) {
		return core.Bad(422, "This branch was offered there already. New commits get there by themselves.")
	}
	n, err := x.note(ctx, u, doc, title, body)
	if err != nil {
		return err
	}
	if err := db.Insert(ctx, x.S.DB, &Offer{RepoID: r.ID, Branch: b, UserID: u.ID, Target: str(doc, "id"), Inbox: n.Inbox, UID: n.UID, Title: n.Title, CreatedAt: db.Now()}); err != nil {
		return err
	}
	o := x.noteDoc(ctx, n)
	if base == "" {
		base = str(doc, "mainBranch")
	}
	o["attachment"] = []any{M{"type": "Offer", "origin": x.branch(r, b), "target": M{"type": "Branch", "context": str(doc, "id"), "ref": "refs/heads/" + base, "name": base}}}
	return x.Send(ctx, x.user(u), M{"type": "Offer", "object": o, "target": str(doc, "id"), "to": []any{str(doc, "id")}}, n.Inbox)
}
