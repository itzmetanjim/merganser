package fed

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Follower is a link between something here and something elsewhere.
type Follower struct {
	ID        int64  `db:"id"`
	Kind      string `db:"kind"` // repo and user: somebody elsewhere follows it. out and star: an account here follows or starred something elsewhere.
	LocalID   int64  `db:"local_id"`
	ActorURL  string `db:"actor_url"`
	Inbox     string `db:"inbox"`
	Name      string `db:"name"`
	State     string `db:"state"` // waiting or empty
	Activity  string `db:"activity"`
	CreatedAt int64  `db:"created_at"`
}

// Table names the table.
func (Follower) Table() string { return "fed_follows" }

// News is something that happened elsewhere.
type News struct {
	ID        int64  `db:"id"`
	UserID    int64  `db:"user_id"`
	Kind      string `db:"kind"`
	Actor     string `db:"actor"`
	ActorURL  string `db:"actor_url"`
	URL       string `db:"url"`
	Context   string `db:"context"`
	Title     string `db:"title"`
	Body      string `db:"body"`
	Unread    bool   `db:"unread"`
	CreatedAt int64  `db:"created_at"`
}

// Table names the table.
func (News) Table() string { return "fed_news" }

// Offer is a pull request from a repository here into one elsewhere.
type Offer struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	Branch    string `db:"branch"`
	UserID    int64  `db:"user_id"`
	Target    string `db:"target"`
	Inbox     string `db:"inbox"`
	UID       string `db:"uid"`
	Ticket    string `db:"ticket"`
	Title     string `db:"title"`
	CreatedAt int64  `db:"created_at"`
}

// Table names the table.
func (Offer) Table() string { return "fed_pulls" }

type letter struct {
	act  M
	from *core.User // nil when a repository or a server sends it
	doc  M          // who sends it
	id   string     // their address
}

func (l *letter) inbox() string { return str(l.doc, "inbox") }

func (x *Fed) receive(ctx context.Context, r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	if err != nil {
		return core.Bad(400, "The request broke off.")
	}
	if len(body) > most {
		return core.Bad(413, "That is too big.")
	}
	var act M
	if json.Unmarshal(body, &act) != nil {
		return core.Bad(400, "That isn't JSON.")
	}
	from := ref(act["actor"])
	if !x.Allowed(host(from)) {
		return core.Bad(403, "This server doesn't take anything from %s.", host(from))
	}
	if is(act, "Delete") && ref(act["object"]) == from {
		// An account is gone, so its key is too. Its own server knows.
		if !x.known(ctx, from) {
			return nil
		}
		return x.S.Later(ctx, "fed-gone", from, from, 0)
	}
	u, doc, err := x.verify(ctx, r, body)
	if err != nil {
		return err
	}
	if str(doc, "id") != from {
		return core.Bad(401, "The activity isn't signed by who it says it is from.")
	}
	if id := str(act, "id"); id != "" {
		if host(id) != host(from) {
			return core.Bad(401, "The activity isn't from %s.", host(from))
		}
		n, err := x.S.DB.Exec(ctx, "INSERT INTO fed_seen (url,created_at) VALUES (?,?) ON CONFLICT DO NOTHING", id, db.Now())
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
	if u != nil && u.Status != "active" {
		return core.Bad(403, "This account can't do that here.")
	}
	x.host(ctx, host(from), "")
	if is(act, "Offer", "Push") {
		return x.S.Later(ctx, "fed-take", "", parcel{From: from, Body: body}, 0) // git may take a while
	}
	if err := x.take(core.As(ctx, u), &letter{act, u, doc, from}); err != nil {
		if core.StatusOf(err) >= 500 {
			x.S.DB.Exec(ctx, "DELETE FROM fed_seen WHERE url=?", str(act, "id"))
			return err
		}
		x.S.Log.Info("federation", "from", from, "type", act["type"], "refused", err)
		return err
	}
	return nil
}

// known reports whether anything here comes from an address.
func (x *Fed) known(ctx context.Context, address string) bool {
	return x.S.DB.Has(ctx, "SELECT 1 FROM users WHERE actor_url=? AND host<>''", address) || x.S.DB.Has(ctx, "SELECT 1 FROM fed_follows WHERE actor_url=?", address)
}

// goneTask asks the server of an account whether it is deleted, and then
// deletes what stands for it here. Anything but a clear yes changes nothing,
// as anybody can say that somebody is gone.
func (x *Fed) goneTask(ctx context.Context, t *core.Task) error {
	var address string
	if json.Unmarshal([]byte(t.Payload), &address) != nil || !x.known(ctx, address) {
		return nil
	}
	_, _, err := x.raw(ctx, address, accept)
	var yes deleted
	if !errors.As(err, &yes) {
		if core.StatusOf(err) >= 500 {
			return err
		}
		return nil
	}
	x.S.DB.Exec(ctx, "DELETE FROM fed_follows WHERE actor_url=?", address)
	u, err := db.One[core.User](ctx, x.S.DB, "WHERE t.actor_url=? AND t.host<>''", address)
	if err != nil {
		return nil
	}
	return x.S.DeleteUser(ctx, u)
}

func (x *Fed) takeTask(ctx context.Context, t *core.Task) error {
	var p parcel
	var act M
	if json.Unmarshal([]byte(t.Payload), &p) != nil || json.Unmarshal(p.Body, &act) != nil {
		return nil
	}
	u, doc, err := x.Actor(ctx, p.From, false)
	if err != nil {
		return err
	}
	if err = x.take(core.As(ctx, u), &letter{act, u, doc, p.From}); err != nil && core.StatusOf(err) < 500 {
		x.S.Log.Info("federation", "from", p.From, "type", act["type"], "refused", err)
		return nil
	}
	return err
}

// local finds the repository or account behind an address of this instance.
func (x *Fed) local(ctx context.Context, address string) (*core.User, *core.Repo, *core.Issue) {
	p, ok := strings.CutPrefix(address, x.S.Cfg.Instance.URL+"/_fed/")
	if !ok {
		return nil, nil, nil
	}
	l := strings.Split(p, "/")
	if len(l) < 2 {
		return nil, nil, nil
	}
	switch l[0] {
	case "users":
		if u := x.S.UserByID(ctx, num(l[1])); u.ID == num(l[1]) && !u.Remote() && u.Status == "active" {
			return u, nil, nil
		}
	case "comments":
		c, err := db.ByID[core.Comment](ctx, x.S.DB, num(l[1]))
		if err != nil || c.Kind != core.OnIssue {
			return nil, nil, nil
		}
		if r, err := x.public(ctx, c.RepoID); err == nil {
			if i, err := db.ByID[core.Issue](ctx, x.S.DB, c.SubjectID); err == nil {
				return nil, r, i
			}
		}
	case "repos":
		r, err := x.public(ctx, num(l[1]))
		if err != nil {
			return nil, nil, nil
		}
		if len(l) >= 4 && l[2] == "tickets" {
			i, err := db.One[core.Issue](ctx, x.S.DB, "WHERE t.repo_id=? AND t.number=?", r.ID, num(l[3]))
			if err != nil {
				return nil, nil, nil
			}
			return nil, r, i
		}
		return nil, r, nil
	}
	return nil, nil, nil
}

// about finds the ticket here that an object belongs to.
func (x *Fed) about(ctx context.Context, o M) (*core.Repo, *core.Issue) {
	for _, k := range []string{"context", "inReplyTo"} {
		a := ref(o[k])
		if _, r, i := x.local(ctx, a); i != nil {
			return r, i
		}
		if a == "" || strings.HasPrefix(a, x.S.Cfg.Instance.URL) {
			continue
		}
		// An answer to what somebody on a third server wrote here.
		if c, err := db.One[core.Comment](ctx, x.S.DB, "WHERE t.remote_url=? AND t.kind=?", a, core.OnIssue); err == nil {
			if r, err := x.public(ctx, c.RepoID); err == nil {
				if i, err := db.ByID[core.Issue](ctx, x.S.DB, c.SubjectID); err == nil {
					return r, i
				}
			}
		}
	}
	return nil, nil
}

// text is what an object says, as Markdown.
func text(o M) string {
	if s, ok := o["source"].(M); ok && strings.Contains(str(s, "mediaType"), "markdown") {
		return str(s, "content")
	}
	return plain(str(o, "content"))
}

func title(o M) string {
	if s := str(o, "name"); s != "" {
		return s
	}
	return plain(str(o, "summary"))
}

// whole gives an object that was sent, or reads it where it lives when only
// its address was sent or somebody else than its server sent it.
func (x *Fed) whole(ctx context.Context, l *letter, v any) (M, error) {
	id := ref(v)
	if o, ok := v.(M); ok && (id == "" || host(id) == host(l.id)) {
		return o, nil
	}
	if id == "" {
		return nil, core.Bad(422, "There is no object.")
	}
	if uid, ok := strings.CutPrefix(id, x.url("/_fed/notes/")); ok {
		n, err := db.One[Note](ctx, x.S.DB, "WHERE t.uid=?", uid) // our own words come back
		if err != nil {
			return nil, core.ErrNotFound
		}
		return x.noteDoc(ctx, n), nil
	}
	return x.Get(ctx, id, true)
}

func (x *Fed) take(ctx context.Context, l *letter) error {
	switch t := ref(l.act["type"]); t {
	case "Follow":
		return x.follow(ctx, l)
	case "Like":
		if _, r, i := x.local(ctx, ref(l.act["object"])); r != nil && i == nil && l.from != nil {
			return x.S.Star(ctx, r, true)
		}
	case "Undo":
		o, _ := l.act["object"].(M)
		if a := ref(o["actor"]); a != "" && a != l.id {
			return core.Bad(403, "Only who did it can take it back.")
		}
		u, r, i := x.local(ctx, ref(o["object"]))
		if i != nil {
			return nil
		}
		switch ref(o["type"]) {
		case "Like":
			if r != nil && l.from != nil {
				return x.S.Star(ctx, r, false)
			}
		case "Follow":
			k, id := "user", int64(0)
			if u != nil {
				id = u.ID
				if l.from != nil {
					x.S.Follow(ctx, u, false)
				}
			} else if r != nil {
				k, id = "repo", r.ID
			}
			_, err := x.S.DB.Exec(ctx, "DELETE FROM fed_follows WHERE kind=? AND local_id=? AND actor_url=?", k, id, l.id)
			return err
		}
	case "Offer":
		return x.offer(ctx, l)
	case "Accept", "Reject":
		return x.answer(ctx, l, t == "Accept")
	case "Create":
		return x.create(ctx, l)
	case "Update":
		return x.update(ctx, l)
	case "Delete":
		id := ref(l.act["object"])
		c, err := db.One[core.Comment](ctx, x.S.DB, "WHERE t.remote_url=?", id)
		if err != nil || l.from == nil || c.AuthorID != l.from.ID {
			return nil
		}
		r, err := x.public(ctx, c.RepoID)
		if err != nil {
			return err
		}
		return x.S.DeleteComment(ctx, r, c)
	case "Push":
		return x.pushed(ctx, l)
	}
	return nil // the rest is for servers of another kind
}

func (x *Fed) reply(ctx context.Context, l *letter, from, t string, more M) error {
	m := M{"type": t, "object": l.act, "to": []any{l.id}}
	for k, v := range more {
		m[k] = v
	}
	delete(l.act, "@context")
	return x.Send(ctx, from, m, l.inbox())
}

func (x *Fed) follow(ctx context.Context, l *letter) error {
	u, r, i := x.local(ctx, ref(l.act["object"]))
	f := &Follower{ActorURL: l.id, Inbox: shared(l.doc), CreatedAt: db.Now()}
	from := ""
	switch {
	case i != nil || u == nil && r == nil:
		return core.ErrNotFound
	case u != nil:
		if l.from != nil && !u.IsOrg() {
			if err := x.S.Follow(ctx, u, true); err != nil {
				return err
			}
		}
		f.Kind, f.LocalID, f.Name, from = "user", u.ID, u.Login, x.user(u)
	default:
		if l.from != nil && x.S.Blocked(ctx, r.OwnerID, l.from.ID) {
			return core.ErrForbidden
		}
		f.Kind, f.LocalID, f.Name, from = "repo", r.ID, r.Full(), x.repo(r)
	}
	x.S.DB.Exec(ctx, "DELETE FROM fed_follows WHERE kind=? AND local_id=? AND actor_url=?", f.Kind, f.LocalID, f.ActorURL)
	if err := db.Insert(ctx, x.S.DB, f); err != nil {
		return err
	}
	return x.reply(ctx, l, from, "Accept", nil)
}

func shared(doc M) string {
	if e, ok := doc["endpoints"].(M); ok && host(str(e, "sharedInbox")) == host(str(doc, "id")) && str(e, "sharedInbox") != "" {
		return str(e, "sharedInbox")
	}
	return str(doc, "inbox")
}

// offer takes a new issue or pull request.
func (x *Fed) offer(ctx context.Context, l *letter) error {
	target := ref(l.act["target"])
	_, r, i := x.local(ctx, target)
	if r == nil || i != nil {
		return core.ErrNotFound
	}
	if l.from == nil {
		return core.Bad(403, "Only a person can open an issue.")
	}
	o, err := x.whole(ctx, l, l.act["object"])
	if err != nil {
		return err
	}
	if !is(o, "Ticket") {
		return core.Bad(422, "This server only takes tickets.")
	}
	if a := ref(o["attributedTo"]); a != l.id {
		return core.Bad(403, "The ticket is somebody else's.")
	}
	id := str(o, "id")
	if id != "" {
		if i, err := db.One[core.Issue](ctx, x.S.DB, "WHERE t.repo_id=? AND t.remote_url=?", r.ID, id); err == nil {
			return x.reply(ctx, l, x.repo(r), "Accept", M{"result": x.ticket(i)})
		}
	}
	n := core.NewIssue{Title: clip(title(o), 250), Body: text(o), RemoteURL: id}
	change := M(nil)
	for _, a := range list(o["attachment"]) {
		if a, ok := a.(M); ok && is(a, "Offer", "MergeRequest") {
			change = a
		}
	}
	if change == nil {
		i, err = x.S.CreateIssue(ctx, r, n)
	} else {
		i, err = x.offerPull(ctx, l, r, n, change)
	}
	if err != nil {
		if core.StatusOf(err) >= 500 {
			return err
		}
		return x.reply(ctx, l, x.repo(r), "Reject", M{"summary": err.Error()})
	}
	return x.reply(ctx, l, x.repo(r), "Accept", M{"result": x.ticket(i)})
}

func branch(v any) (repo, name string) {
	b, ok := v.(M)
	if !ok {
		return "", ""
	}
	return ref(b["context"]), strings.TrimPrefix(str(b, "ref"), "refs/heads/")
}

func (x *Fed) offerPull(ctx context.Context, l *letter, r *core.Repo, n core.NewIssue, change M) (*core.Issue, error) {
	from, head := branch(change["origin"])
	_, base := branch(change["target"])
	if base == "" {
		base = r.Branch
	}
	if from == "" || !git.ValidBranch(head) {
		return nil, core.Bad(422, "The offer doesn't say which branch it is about.")
	}
	if x.S.DB.Has(ctx, "SELECT 1 FROM pulls p JOIN issues i ON i.id=p.issue_id WHERE p.repo_id=? AND p.head_url=? AND p.head_ref=? AND p.base_ref=? AND i.state='open'", r.ID, from, head, base) {
		return nil, core.Bad(422, "There is an open pull request for %s already.", head)
	}
	id, done, err := x.bring(ctx, r, from, head)
	if err != nil {
		return nil, err
	}
	defer done()
	p, err := x.S.CreatePull(ctx, r, core.NewPull{NewIssue: core.NewIssue{Title: n.Title, Body: n.Body, RemoteURL: n.RemoteURL, Author: l.from}, Head: head, Base: base, HeadURL: from, HeadID: id})
	if err != nil {
		return nil, err
	}
	return p.Issue, nil
}

// bring copies a branch of a repository elsewhere into one here. The commits
// are kept until done is called.
func (x *Fed) bring(ctx context.Context, r *core.Repo, from, branch string) (id string, done func(), err error) {
	doc, err := x.Get(ctx, from, true)
	if err != nil {
		return "", nil, err
	}
	if !is(doc, "Repository") {
		return "", nil, core.Bad(422, "%s isn't a repository.", from)
	}
	if f := str(doc, "objectFormat"); f != "" && f != string(r.Format) {
		return "", nil, core.Bad(422, "That repository uses %s and %s uses %s, so git can't move commits between them.", f, r.Full(), r.Format)
	}
	address, err := x.clone(ctx, doc)
	if err != nil {
		return "", nil, err
	}
	to, err := x.S.Reach(ctx, address, "", "", x.S.Cfg.Federation.AllowPrivateHosts)
	if err != nil {
		return "", nil, err
	}
	if _, err := x.check(ctx, to.URL); err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	g := x.S.Git(r)
	at := "refs/internal/remote/" + core.RandHex(8)
	if err := g.Fetch(ctx, to.URL, to.Env, "+refs/heads/"+branch+":"+at); err != nil {
		return "", nil, core.Bad(422, "The branch %s can't be fetched from %s.", branch, address)
	}
	id, err = g.Resolve(at)
	return id, func() { g.DeleteRef(db.Detach(ctx), at, "") }, err
}

// clone is where git finds a repository elsewhere.
func (x *Fed) clone(ctx context.Context, doc M) (string, error) {
	for _, a := range refs(doc["cloneUri"]) {
		if strings.HasPrefix(a, "http") && host(a) == host(str(doc, "id")) {
			_, err := x.check(ctx, a)
			return a, err
		}
	}
	return "", core.Bad(422, "That repository doesn't say where git finds it.")
}

// answer learns what became of something that was sent from here.
func (x *Fed) answer(ctx context.Context, l *letter, yes bool) error {
	o, ok := l.act["object"].(M)
	if !ok {
		o = M{"id": l.act["object"]}
	}
	// A follow.
	if f, err := db.One[Follower](ctx, x.S.DB, "WHERE t.kind='out' AND t.activity=? AND t.actor_url=?", str(o, "id"), l.id); err == nil {
		if yes {
			_, err = x.S.DB.Exec(ctx, "UPDATE fed_follows SET state='' WHERE id=?", f.ID)
		} else {
			_, err = x.S.DB.Exec(ctx, "DELETE FROM fed_follows WHERE id=?", f.ID)
		}
		return err
	}
	uid, ok := strings.CutPrefix(ref(o["object"]), x.url("/_fed/notes/"))
	if !ok {
		return nil
	}
	n, err := db.One[Note](ctx, x.S.DB, "WHERE t.uid=?", uid)
	if err != nil || n.Context != l.id || n.Title == "" {
		return nil // only the repository that it went to can answer
	}
	p, _ := db.One[Offer](ctx, x.S.DB, "WHERE t.uid=?", uid)
	e := &News{UserID: n.UserID, Actor: name(l.doc), ActorURL: l.id, Title: n.Title}
	if !yes {
		e.Kind, e.Body, e.URL = "rejected", clip(plain(str(l.act, "summary")), 500), str(l.doc, "url")
		if p != nil {
			x.S.DB.Exec(ctx, "DELETE FROM fed_pulls WHERE id=?", p.ID)
		}
		return x.news(ctx, e)
	}
	t := ref(l.act["result"])
	if host(t) != host(l.id) {
		return core.Bad(422, "The ticket is somewhere else.")
	}
	x.S.DB.Exec(ctx, "UPDATE fed_notes SET context=? WHERE id=?", t, n.ID)
	if p != nil {
		x.S.DB.Exec(ctx, "UPDATE fed_pulls SET ticket=? WHERE id=?", t, p.ID)
	}
	e.Kind, e.Context, e.URL = "accepted", t, t
	if d, err := x.Get(ctx, t, true); err == nil {
		e.URL = page(d)
	}
	return x.news(ctx, e)
}

// page is where a person can look at an object.
func page(o M) string {
	if u := ref(o["url"]); u != "" && host(u) == host(str(o, "id")) && strings.HasPrefix(u, "http") {
		return u
	}
	return str(o, "id")
}

func name(doc M) string {
	if s := str(doc, "fullName"); s != "" && is(doc, "Repository") {
		return s + "@" + host(str(doc, "id"))
	}
	return str(doc, "preferredUsername") + "@" + host(str(doc, "id"))
}

func (x *Fed) news(ctx context.Context, e *News) error {
	e.Unread, e.CreatedAt = true, db.Now()
	e.Title = clip(e.Title, 200)
	return db.Insert(ctx, x.S.DB, e)
}

// create takes a comment, or tells people here about one elsewhere.
func (x *Fed) create(ctx context.Context, l *letter) error {
	o, err := x.whole(ctx, l, l.act["object"])
	if err != nil {
		return err
	}
	if !is(o, "Note", "Article", "Page", "Question") {
		return nil
	}
	author := ref(o["attributedTo"])
	id := str(o, "id")
	if host(author) != host(id) {
		return nil // nobody speaks for people elsewhere
	}
	if r, i := x.about(ctx, o); i != nil {
		if l.from == nil || author != l.id || id == "" {
			return nil
		}
		if x.S.DB.Has(ctx, "SELECT 1 FROM comments WHERE remote_url=?", id) {
			return nil
		}
		s := text(o)
		if o["source"] == nil {
			// Other software puts the names of everybody who is written to first.
			s = reNames.ReplaceAllString(s, "")
		}
		_, err = x.S.AddRemoteComment(ctx, r, i, s, id)
		return err
	}
	// Something elsewhere that people here take part in or follow.
	t := ref(o["context"])
	who := map[int64]bool{}
	kind, head := "comment", ""
	if t != "" && host(t) == host(l.id) {
		for _, u := range x.involved(ctx, t) {
			who[u] = true
		}
		if len(who) > 0 {
			if d, err := x.Get(ctx, t, false); err == nil {
				head = title(d)
			}
		}
	}
	if len(who) == 0 && l.from != nil && author != l.id {
		return nil
	}
	if len(who) == 0 && t == "" && ref(o["inReplyTo"]) == "" {
		kind, head = "post", title(o)
		if head == "" {
			head = clip(strings.ReplaceAll(text(o), "\n", " "), 100)
		}
		fs, _ := db.Many[Follower](ctx, x.S.DB, "WHERE t.kind='out' AND t.actor_url=? AND t.state=''", l.id)
		for _, f := range fs {
			who[f.LocalID] = true
		}
	}
	if len(who) == 0 {
		return nil
	}
	by, _, err := x.Actor(ctx, author, false)
	if err != nil && host(author) != x.S.Cfg.Host() {
		by = nil
	}
	label := name(l.doc)
	if by != nil {
		label = by.Login
	}
	mine, _, _ := x.local(ctx, author)
	if mine != nil {
		label = mine.Login
	}
	for u := range who {
		if mine != nil && mine.ID == u {
			continue
		}
		if err := x.news(ctx, &News{UserID: u, Kind: kind, Actor: label, ActorURL: author, URL: page(o), Context: t, Title: head, Body: clip(text(o), 2000)}); err != nil {
			return err
		}
	}
	return nil
}

var reNames = regexp.MustCompile(`^(?:@\S+\s+)+`)

// involved lists the accounts here that take part in a ticket elsewhere.
func (x *Fed) involved(ctx context.Context, ticket string) []int64 {
	l, _ := db.Vals[int64](ctx, x.S.DB, "SELECT DISTINCT user_id FROM fed_notes WHERE context=?", ticket)
	return l
}

func (x *Fed) update(ctx context.Context, l *letter) error {
	o, err := x.whole(ctx, l, l.act["object"])
	if err != nil {
		return err
	}
	id := str(o, "id")
	switch {
	case id == l.id:
		_, _, err := x.Actor(ctx, id, true)
		return err
	case is(o, "Note"):
		c, err := db.One[core.Comment](ctx, x.S.DB, "WHERE t.remote_url=?", id)
		if err != nil || l.from == nil || c.AuthorID != l.from.ID {
			return nil
		}
		r, err := x.public(ctx, c.RepoID)
		if err != nil {
			return err
		}
		return x.S.EditComment(ctx, r, c, text(o))
	case is(o, "Ticket") && host(id) == host(l.id):
		what := map[bool]string{true: "closed", false: "reopened"}[o["isResolved"] == true]
		if str(l.act, "summary") == "merged" {
			what = "merged"
		}
		x.mu.Lock()
		delete(x.recent, id)
		x.mu.Unlock()
		me, _, _ := x.local(ctx, ref(l.act["attributedTo"]))
		for _, u := range x.involved(ctx, id) {
			if me != nil && me.ID == u {
				continue
			}
			if err := x.news(ctx, &News{UserID: u, Kind: what, Actor: name(l.doc), ActorURL: l.id, URL: page(o), Context: id, Title: title(o)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// pushed takes new commits into the pull requests that come from a branch
// elsewhere.
func (x *Fed) pushed(ctx context.Context, l *letter) error {
	from, head := branch(l.act["target"])
	if from == "" {
		from = ref(l.act["context"])
	}
	if from == "" || host(from) != host(l.id) || !git.ValidBranch(head) {
		return nil
	}
	ps, err := db.Many[core.Pull](ctx, x.S.DB, "WHERE t.head_url=? AND t.head_ref=? AND t.merged_at=0", from, head)
	if err != nil {
		return err
	}
	for _, p := range ps {
		r, err := x.public(ctx, p.RepoID)
		if err != nil {
			continue
		}
		if p.Issue, err = db.ByID[core.Issue](ctx, x.S.DB, p.IssueID); err != nil || !p.Issue.Open() {
			continue
		}
		who := l.from
		if who == nil {
			who = x.S.UserByID(ctx, p.HeadOwnerID)
		}
		id, done, err := x.bring(ctx, r, from, head)
		if err != nil {
			return err
		}
		x.S.MovePull(core.As(ctx, who), r, p, id, who)
		done()
	}
	return nil
}

// Blocked hosts can also be set while the server runs.
func (x *Fed) blocked() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	if time.Since(x.blockedAt) > time.Minute {
		x.blocks, _ = x.S.DB.Strs(context.Background(), "SELECT host FROM fed_hosts WHERE state='blocked'")
		x.blockedAt = time.Now()
	}
	return slices.Clone(x.blocks)
}
