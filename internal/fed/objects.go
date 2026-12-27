package fed

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
)

var words = []any{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1", "https://forgefed.org/ns"}

func (x *Fed) url(format string, args ...any) string {
	return x.S.Cfg.Instance.URL + fmt.Sprintf(format, args...)
}

func (x *Fed) self() string             { return x.url("/_fed/instance") }
func (x *Fed) user(u *core.User) string { return x.userID(u.ID) }
func (x *Fed) userID(id int64) string   { return x.url("/_fed/users/%d", id) }
func (x *Fed) repo(r *core.Repo) string { return x.url("/_fed/repos/%d", r.ID) }
func (x *Fed) inbox() string            { return x.url("/_fed/inbox") }
func (x *Fed) ticket(i *core.Issue) string {
	return x.url("/_fed/repos/%d/tickets/%d", i.RepoID, i.Number)
}
func (x *Fed) comment(c *core.Comment) string { return x.url("/_fed/comments/%d", c.ID) }

// who is the address of an account, here or elsewhere.
func (x *Fed) who(ctx context.Context, id int64) string {
	u := x.S.UserByID(ctx, id)
	if u.Remote() {
		return u.ActorURL
	}
	return x.userID(u.ID) // of the ghost, when it was deleted
}

func when(t int64) string { return time.Unix(t, 0).UTC().Format(time.RFC3339) }

var reHere = regexp.MustCompile(`\b(href|src)="/`)

func esc(s string) string { return html.EscapeString(s) }

var reTag = regexp.MustCompile(`<[^>]*>`)

func plain(s string) string {
	return strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(strings.NewReplacer("<br>", "\n", "<br/>", "\n", "</p>", "\n").Replace(s), "")))
}

func (x *Fed) keyDoc(actor string) M {
	return M{"id": actor + "#key", "owner": actor, "publicKeyPem": x.pub}
}

func (x *Fed) instanceDoc() M {
	id := x.self()
	return M{"@context": words, "id": id, "type": "Application", "preferredUsername": "instance", "name": x.S.Cfg.Instance.Name, "url": x.S.Cfg.Instance.URL, "inbox": x.inbox(), "outbox": id + "/outbox", "publicKey": x.keyDoc(id), "manuallyApprovesFollowers": true}
}

func (x *Fed) userDoc(u *core.User) M {
	id := x.user(u)
	t := "Person"
	if u.IsOrg() {
		t = "Organization"
	} else if u.Kind == core.KindBot {
		t = "Service"
	}
	return M{"@context": words, "id": id, "type": t, "preferredUsername": u.Login, "name": u.Display(), "summary": esc(u.Bio), "url": x.url("/%s", u.Login), "published": when(u.CreatedAt), "inbox": id + "/inbox", "outbox": id + "/outbox", "followers": id + "/followers", "following": id + "/following",
		"endpoints": M{"sharedInbox": x.inbox()}, "publicKey": x.keyDoc(id), "icon": M{"type": "Image", "url": x.url("/avatars/u/%d", u.ID)}, "manuallyApprovesFollowers": false, "discoverable": true}
}

func (x *Fed) repoDoc(ctx context.Context, r *core.Repo) M {
	id := x.repo(r)
	m := M{"@context": words, "id": id, "type": []any{"Repository", "TicketTracker", "PatchTracker"}, "preferredUsername": r.Owner.Login + "." + r.Name, "name": r.Name, "fullName": r.Full(), "summary": esc(r.Desc), "url": x.url("/%s", r.Full()), "attributedTo": x.user(r.Owner), "published": when(r.CreatedAt), "updated": when(r.UpdatedAt),
		"inbox": id + "/inbox", "outbox": id + "/outbox", "followers": id + "/followers", "endpoints": M{"sharedInbox": x.inbox()}, "publicKey": x.keyDoc(id), "cloneUri": []any{x.S.Cfg.CloneHTTP(r.Full())}, "objectFormat": string(r.Format), "mainBranch": r.Branch,
		"likes": M{"type": "Collection", "id": id + "/likes", "totalItems": r.Stars}, "language": r.Language}
	if x.S.IssuesOn(r) {
		m["ticketsTrackedBy"], m["tickets"] = id, id+"/tickets"
	}
	if x.S.PullsOn(r) {
		m["sendPatchesTo"] = id
	}
	return m
}

// text gives both the source and how it looks, as servers of other kinds only
// show the latter.
func (x *Fed) text(ctx context.Context, r *core.Repo, m M, s string) M {
	m["content"] = reHere.ReplaceAllString(string(x.Mark.Markdown(ctx, s, markup.Options{Repo: r})), `$1="`+x.S.Cfg.Instance.URL+`/`)
	m["mediaType"] = "text/html"
	m["source"] = M{"mediaType": "text/markdown; variant=GFM", "content": s}
	return m
}

func (x *Fed) ticketDoc(ctx context.Context, r *core.Repo, i *core.Issue) M {
	path := "issues"
	if i.IsPull {
		path = "pull"
	}
	m := M{"@context": words, "id": x.ticket(i), "type": "Ticket", "context": x.repo(r), "attributedTo": x.who(ctx, i.AuthorID), "summary": esc(i.Title), "name": i.Title, "published": when(i.CreatedAt), "updated": when(i.UpdatedAt), "url": x.url("/%s/%s/%d", r.Full(), path, i.Number), "number": i.Number, "isResolved": !i.Open(), "replies": x.ticket(i) + "/replies", "isPull": i.IsPull, "to": []any{all}}
	if i.RemoteURL != "" {
		m["origin"] = i.RemoteURL
	}
	return x.text(ctx, r, m, i.Body)
}

func (x *Fed) commentDoc(ctx context.Context, r *core.Repo, i *core.Issue, c *core.Comment) M {
	path := "issues"
	if i.IsPull {
		path = "pull"
	}
	id := x.comment(c)
	if c.RemoteURL != "" {
		id = c.RemoteURL
	}
	return x.text(ctx, r, M{"@context": words, "id": id, "type": "Note", "attributedTo": x.who(ctx, c.AuthorID), "context": x.ticket(i), "inReplyTo": x.ticket(i), "published": when(c.CreatedAt), "updated": when(c.UpdatedAt), "url": x.url("/%s/%s/%d#comment-%d", r.Full(), path, i.Number, c.ID), "to": []any{all}, "cc": []any{x.repo(r) + "/followers"}}, c.Body)
}

// Note is what somebody here wrote about something elsewhere.
type Note struct {
	ID        int64  `db:"id"`
	UID       string `db:"uid"`
	UserID    int64  `db:"user_id"`
	Context   string `db:"context"` // the ticket, or the repository for a new one
	Inbox     string `db:"inbox"`
	Title     string `db:"title"` // only a new ticket has one
	Body      string `db:"body"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

// Table names the table.
func (Note) Table() string { return "fed_notes" }

func (x *Fed) noteDoc(ctx context.Context, n *Note) M {
	m := M{"@context": words, "id": x.url("/_fed/notes/%s", n.UID), "type": "Note", "attributedTo": x.userID(n.UserID), "context": n.Context, "inReplyTo": n.Context, "published": when(n.CreatedAt), "updated": when(n.UpdatedAt), "to": []any{all}}
	if n.Title != "" {
		m["type"], m["summary"], m["name"] = "Ticket", esc(n.Title), n.Title
		delete(m, "inReplyTo")
	}
	return x.text(ctx, nil, m, n.Body)
}

func collection(id string, l []any, total int64) M {
	if l == nil {
		l = []any{}
	}
	return M{"@context": words, "id": id, "type": "OrderedCollection", "totalItems": total, "orderedItems": l}
}

// Public is the repository when everybody may see it.
func (x *Fed) public(ctx context.Context, id int64) (*core.Repo, error) {
	r, err := x.S.RepoByID(ctx, id)
	if err != nil || r.Visibility != "public" || r.Disabled {
		return nil, core.ErrNotFound
	}
	x.S.Owner(ctx, r)
	return r, nil
}

// ServeHTTP answers for /_fed, /.well-known and /nodeinfo.
func (x *Fed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := core.With(r.Context(), &core.Viewer{})
	doc, code, err := x.serve(ctx, r)
	if err != nil {
		c := core.StatusOf(err)
		msg := err.Error()
		if c >= 500 {
			x.S.Log.Error("federation", "path", r.URL.Path, "error", err)
			msg = "Something went wrong on the server."
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(c)
		json.NewEncoder(w).Encode(M{"error": msg})
		return
	}
	if doc == nil {
		w.WriteHeader(code)
		return
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", kind)
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "webfinger"):
		w.Header().Set("Content-Type", "application/jrd+json")
		w.Header().Set("Access-Control-Allow-Origin", "*")
	case strings.Contains(r.URL.Path, "nodeinfo"):
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("Vary", "Accept")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(doc)
}

func num(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func (x *Fed) serve(ctx context.Context, r *http.Request) (M, int, error) {
	l := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method == "POST" {
		if l[0] == "_fed" && l[len(l)-1] == "inbox" {
			return nil, 202, x.receive(ctx, r)
		}
		return nil, 0, core.Bad(405, "Only an inbox takes something.")
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		return nil, 0, core.Bad(405, "That method doesn't work here.")
	}
	switch strings.Join(l[:min(2, len(l))], "/") {
	case ".well-known/webfinger":
		m, err := x.webfinger(ctx, r.URL.Query().Get("resource"))
		return m, 200, err
	case ".well-known/nodeinfo":
		return M{"links": []M{{"rel": "http://nodeinfo.diaspora.software/ns/schema/2.1", "href": x.url("/nodeinfo/2.1")}}}, 200, nil
	case "nodeinfo/2.1":
		users, _ := x.S.DB.Int(ctx, "SELECT COUNT(*) FROM users WHERE kind='user' AND host='' AND status='active'")
		return M{"version": "2.1", "software": M{"name": "merganser", "version": core.Version, "repository": "https://github.com/itzmetanjim/merganser"}, "protocols": []string{"activitypub"}, "services": M{"inbound": []any{}, "outbound": []any{}}, "openRegistrations": x.S.Cfg.Accounts.Registration == "open", "usage": M{"users": M{"total": users}}, "metadata": M{"nodeName": x.S.Cfg.Instance.Name, "forgefed": true}}, 200, nil
	}
	if l[0] != "_fed" || len(l) < 2 {
		return nil, 0, core.ErrNotFound
	}
	id := int64(0)
	if len(l) > 2 {
		id = num(l[2])
	}
	at := x.url("%s", r.URL.Path)
	switch l[1] {
	case "instance":
		if len(l) > 2 {
			return collection(at, nil, 0), 200, nil
		}
		return x.instanceDoc(), 200, nil
	case "users":
		u := x.S.UserByID(ctx, id)
		if u.ID != id {
			return nil, 0, core.Bad(http.StatusGone, "This account is deleted.")
		}
		if u.Remote() || u.Status != "active" {
			return nil, 0, core.ErrNotFound
		}
		if len(l) == 3 {
			return x.userDoc(u), 200, nil
		}
		n := int64(0)
		if l[3] == "followers" {
			n, _ = x.S.DB.Int(ctx, "SELECT COUNT(*) FROM follows WHERE target_id=?", id)
		} else if l[3] != "following" && l[3] != "outbox" {
			return nil, 0, core.ErrNotFound
		}
		return collection(at, nil, n), 200, nil
	case "comments":
		c, err := db.ByID[core.Comment](ctx, x.S.DB, id)
		if err != nil || c.Kind != core.OnIssue || c.Hidden != "" {
			return nil, 0, core.ErrNotFound
		}
		r, err := x.public(ctx, c.RepoID)
		if err != nil {
			return nil, 0, err
		}
		i, err := db.ByID[core.Issue](ctx, x.S.DB, c.SubjectID)
		if err != nil {
			return nil, 0, core.ErrNotFound
		}
		return x.commentDoc(ctx, r, i, c), 200, nil
	case "notes":
		if len(l) != 3 {
			return nil, 0, core.ErrNotFound
		}
		n, err := db.One[Note](ctx, x.S.DB, "WHERE t.uid=?", l[2])
		if err != nil {
			return nil, 0, core.ErrNotFound
		}
		return x.noteDoc(ctx, n), 200, nil
	case "repos":
		r, err := x.public(ctx, id)
		if err != nil {
			return nil, 0, err
		}
		if len(l) == 3 {
			return x.repoDoc(ctx, r), 200, nil
		}
		switch l[3] {
		case "followers":
			n, _ := x.S.DB.Int(ctx, "SELECT COUNT(*) FROM fed_follows WHERE kind='repo' AND local_id=?", id)
			return collection(at, nil, n), 200, nil
		case "outbox", "likes":
			return collection(at, nil, 0), 200, nil
		case "tickets":
			if len(l) == 4 {
				is, err := db.Many[core.Issue](ctx, x.S.DB, "WHERE t.repo_id=? AND t.state='open' ORDER BY t.updated_at DESC LIMIT 50", id)
				if err != nil {
					return nil, 0, err
				}
				var out []any
				for _, i := range is {
					d := x.ticketDoc(ctx, r, i)
					delete(d, "@context")
					delete(d, "content")
					delete(d, "source")
					out = append(out, d)
				}
				return collection(at, out, r.OpenIssues+r.OpenPulls), 200, nil
			}
			i, err := db.One[core.Issue](ctx, x.S.DB, "WHERE t.repo_id=? AND t.number=?", id, num(l[4]))
			if err != nil {
				return nil, 0, core.ErrNotFound
			}
			if len(l) == 5 {
				return x.ticketDoc(ctx, r, i), 200, nil
			}
			cs, err := db.Many[core.Comment](ctx, x.S.DB, "WHERE t.kind=? AND t.subject_id=? AND t.hidden='' ORDER BY t.id LIMIT 200", core.OnIssue, i.ID)
			if err != nil {
				return nil, 0, err
			}
			var out []any
			for _, c := range cs {
				d := x.commentDoc(ctx, r, i, c)
				delete(d, "@context")
				d["name"] = x.S.UserByID(ctx, c.AuthorID).Login
				out = append(out, d)
			}
			return collection(at, out, int64(len(out))), 200, nil
		}
	}
	return nil, 0, core.ErrNotFound
}

func (x *Fed) webfinger(ctx context.Context, s string) (M, error) {
	name := ""
	if a, ok := strings.CutPrefix(s, "acct:"); ok {
		n, h, _ := strings.Cut(strings.TrimPrefix(a, "@"), "@")
		if strings.EqualFold(h, x.S.Cfg.Host()) || strings.EqualFold(h, x.S.Cfg.Hostname()) {
			name = n
		}
	} else if p, ok := strings.CutPrefix(s, x.S.Cfg.Instance.URL+"/"); ok && !strings.Contains(p, "/") {
		name = p
	}
	if name == "" {
		return nil, core.ErrNotFound
	}
	id, page := "", ""
	if u, err := x.S.UserByLogin(ctx, name); err == nil && !u.Remote() && u.Status == "active" {
		id, page = x.user(u), x.url("/%s", u.Login)
	} else if o, r, ok := strings.Cut(name, "."); ok {
		p, err := x.S.FindRepo(ctx, o, r)
		if err != nil {
			return nil, core.ErrNotFound
		}
		if p, err = x.public(ctx, p.ID); err != nil {
			return nil, err
		}
		id, page = x.repo(p), x.url("/%s", p.Full())
	} else {
		return nil, core.ErrNotFound
	}
	return M{"subject": "acct:" + name + "@" + x.S.Cfg.Host(), "aliases": []string{id, page}, "links": []M{
		{"rel": "self", "type": kind, "href": id},
		{"rel": "http://webfinger.net/rel/profile-page", "type": "text/html", "href": page},
		{"rel": "http://ostatus.org/schema/1.0/subscribe", "template": x.url("/authorize_interaction") + "?uri={uri}"},
	}}, nil
}

// Page gives the object behind a page, for programs that ask for it there.
func (x *Fed) Page(r *http.Request) http.Handler {
	if r.Method != "GET" || !strings.Contains(r.Header.Get("Accept"), "activity+json") && !strings.Contains(r.Header.Get("Accept"), "activitystreams") {
		return nil
	}
	ctx := core.With(r.Context(), &core.Viewer{})
	l := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	to := ""
	switch {
	case l[0] == "":
		to = x.self()
	case len(l) == 1:
		if u, err := x.S.UserByLogin(ctx, l[0]); err == nil && !u.Remote() {
			to = x.user(u)
		}
	default:
		p, err := x.S.FindRepo(ctx, l[0], strings.TrimSuffix(l[1], ".git"))
		if err != nil {
			return nil
		}
		if p, err = x.public(ctx, p.ID); err != nil {
			return nil
		}
		if len(l) == 2 {
			to = x.repo(p)
		} else if len(l) >= 4 && (l[2] == "issues" || l[2] == "pull") {
			if i, err := db.One[core.Issue](ctx, x.S.DB, "WHERE t.repo_id=? AND t.number=?", p.ID, num(l[3])); err == nil {
				to = x.ticket(i)
			}
		}
	}
	if to == "" {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := url.Parse(to)
		r2 := r.Clone(r.Context())
		r2.URL = u
		x.ServeHTTP(w, r2)
	})
}
