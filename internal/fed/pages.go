package fed

import (
	"html/template"
	"net/url"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
	"github.com/itzmetanjim/merganser/internal/web"
)

func (x *Fed) pages() {
	w := x.Web
	w.FarNews = func(p *web.Page) int64 {
		n, _ := x.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM fed_news WHERE user_id=? AND unread=1", p.User.ID)
		return n
	}
	w.FarRepo = func(p *web.Page) (string, string) {
		if o := x.From(p.Ctx, p.Repo); o != nil {
			return o.Name, "/remote/view?uri=" + url.QueryEscape(o.ActorURL)
		}
		return "", ""
	}
	w.Handle("GET", "/remote", web.Signed(x.home))
	w.Handle("POST", "/remote", web.Signed(x.read))
	w.Handle("GET", "/remote/view", web.Signed(x.view))
	w.Handle("POST", "/remote/do", web.Signed(x.do))
	w.Handle("GET", "/remote/news/{id}", web.Signed(x.open))
	w.Handle("GET", "/remote/home", x.where)
	w.Handle("POST", "/remote/home", x.away)
	w.Handle("GET", "/authorize_interaction", func(p *web.Page) error {
		return p.Go("/remote/view?uri=" + url.QueryEscape(p.Q("uri")))
	})
	w.InRepo("GET", "/offer", core.Write, x.offerForm)
	w.InRepo("POST", "/offer", core.Write, x.offerSend)
	w.AddSettings("admin", web.Link{Group: "Machine room", Name: "Other servers", Path: "/admin/servers", Icon: "network"})
	w.Handle("GET", "/admin/servers", web.Admin(x.servers))
	w.Handle("POST", "/admin/servers", web.Admin(x.block))
}

func at(uri string) string { return "/remote/view?uri=" + url.QueryEscape(uri) }

func (x *Fed) home(p *web.Page) error {
	const per = 30
	n, _ := x.S.DB.Int(p.Ctx, "SELECT COUNT(*) FROM fed_news WHERE user_id=?", p.User.ID)
	l, err := db.Many[News](p.Ctx, x.S.DB, "WHERE t.user_id=? ORDER BY t.id DESC LIMIT ? OFFSET ?", p.User.ID, per, (p.Num()-1)*per)
	if err != nil {
		return err
	}
	fs, err := db.Many[Follower](p.Ctx, x.S.DB, "WHERE t.kind IN ('out','star') AND t.local_id=? ORDER BY t.name", p.User.ID)
	if err != nil {
		return err
	}
	var follow, stars []*Follower
	for _, f := range fs {
		if f.Kind == "star" {
			stars = append(stars, f)
		} else {
			follow = append(follow, f)
		}
	}
	ns, err := db.Many[Note](p.Ctx, x.S.DB, "WHERE t.user_id=? AND t.title<>'' ORDER BY t.id DESC LIMIT 20", p.User.ID)
	if err != nil {
		return err
	}
	return p.Render("remote/home", web.M{"Title": "Other servers", "News": l, "Follow": follow, "Stars": stars, "Mine": ns, "Host": x.S.Cfg.Host(), "Pager": p.Pager(per, int(n)), "At": at, "Hostof": host, "Icon": sign})
}

func sign(kind string) string {
	switch kind {
	case "accepted", "closed":
		return "circle-check"
	case "rejected":
		return "circle-x"
	case "merged":
		return "merge"
	case "reopened":
		return "circle-dot"
	case "post":
		return "megaphone"
	}
	return "message"
}

func (x *Fed) read(p *web.Page) error {
	if _, err := x.S.DB.Exec(p.Ctx, "UPDATE fed_news SET unread=0 WHERE user_id=?", p.User.ID); err != nil {
		return err
	}
	return p.Go("/remote")
}

func (x *Fed) open(p *web.Page) error {
	n, err := db.ByID[News](p.Ctx, x.S.DB, p.N("id"))
	if err != nil || n.UserID != p.User.ID {
		return core.ErrNotFound
	}
	x.S.DB.Exec(p.Ctx, "UPDATE fed_news SET unread=0 WHERE id=?", n.ID)
	to := n.Context
	if to == "" {
		to = n.ActorURL
	}
	return p.Go(at(to))
}

// said is one entry of a conversation elsewhere.
type said struct {
	By, ByURL, URL string
	When, Edited   int64
	Body           template.HTML
	UID, Source    string // for own words
}

func stamp(o M, k string) int64 {
	t, err := time.Parse(time.RFC3339, str(o, k))
	if err != nil {
		return 0
	}
	return t.Unix()
}

// shown is what an object says, made safe.
func (x *Fed) shown(o M) template.HTML {
	return markup.Clean(str(o, "content"))
}

func (x *Fed) label(p *web.Page, address string) string {
	if u, _, _ := x.local(p.Ctx, address); u != nil {
		return u.Login
	}
	if s, _ := x.S.DB.Str(p.Ctx, "SELECT login FROM users WHERE actor_url=?", address); s != "" {
		return s
	}
	if _, d, err := x.Actor(p.Ctx, address, false); err == nil {
		return name(d)
	}
	return host(address)
}

func (x *Fed) saying(p *web.Page, o M) said {
	by := ref(o["attributedTo"])
	s := said{By: x.label(p, by), ByURL: by, URL: page(o), When: stamp(o, "published"), Body: x.shown(o)}
	if u := stamp(o, "updated"); u > s.When+5 {
		s.Edited = u
	}
	if uid, ok := strings.CutPrefix(str(o, "id"), x.url("/_fed/notes/")); ok {
		if n, err := db.One[Note](p.Ctx, x.S.DB, "WHERE t.uid=?", uid); err == nil && n.UserID == p.User.ID && n.Title == "" {
			s.UID, s.Source = n.UID, n.Body
		}
	}
	return s
}

func (x *Fed) view(p *web.Page) error {
	uri, err := x.Find(p.Ctx, p.Q("uri"))
	if err != nil {
		return err
	}
	if host(uri) == x.S.Cfg.Host() {
		return p.Go(strings.TrimPrefix(uri, x.S.Cfg.Instance.URL))
	}
	o, err := x.Get(p.Ctx, uri, p.Q("fresh") != "")
	if err != nil {
		return err
	}
	d := web.M{"O": o, "URI": str(o, "id"), "Host": host(str(o, "id")), "Page": page(o), "At": at}
	switch {
	case is(o, "Repository"):
		d["Title"], d["Name"], d["About"] = name(o), str(o, "name"), plain(str(o, "summary"))
		d["Full"] = str(o, "fullName")
		d["Language"], d["Format"], d["Branch"] = str(o, "language"), str(o, "objectFormat"), str(o, "mainBranch")
		if l, ok := o["likes"].(M); ok {
			if n, ok := l["totalItems"].(float64); ok {
				d["Likes"] = int64(n)
			}
		}
		d["Clone"], _ = x.clone(p.Ctx, o)
		d["Follow"], d["Star"] = x.link(p.Ctx, "out", p.User, o), x.link(p.Ctx, "star", p.User, o)
		d["Issues"], d["Pulls"] = len(refs(o["ticketsTrackedBy"])) > 0, len(refs(o["sendPatchesTo"])) > 0
		ids, _ := db.Vals[int64](p.Ctx, x.S.DB, "SELECT repo_id FROM fed_forks WHERE actor_url=?", str(o, "id"))
		var mine []*core.Repo
		for _, id := range ids {
			if r, err := x.S.RepoByID(p.Ctx, id); err == nil && x.S.Role(p.Ctx, core.From(p.Ctx), r) >= core.Write {
				x.S.Owner(p.Ctx, r)
				mine = append(mine, r)
			}
		}
		d["Copies"] = mine
		if t := ref(o["tickets"]); t != "" && host(t) == d["Host"] {
			if c, _, err := x.raw(p.Ctx, t, accept); err == nil {
				d["Tickets"] = tickets(c)
			}
		}
		return p.Render("remote/repo", d)
	case is(o, "Ticket"):
		home, err := x.Get(p.Ctx, ref(o["context"]), false)
		if err != nil {
			return err
		}
		if host(str(home, "id")) != host(str(o, "id")) {
			return core.Bad(422, "The ticket and its repository are on different servers.")
		}
		d["Title"], d["Head"], d["Open"], d["Pull"], d["First"] = title(o), title(o), o["isResolved"] != true, o["isPull"] == true, x.saying(p, o)
		if n, ok := o["number"].(float64); ok {
			d["Number"] = int64(n)
		}
		d["Home"], d["HomeURI"] = name(home), str(home, "id")
		var l []said
		ids := map[string]bool{}
		if t := ref(o["replies"]); t != "" && host(t) == d["Host"] {
			if c, _, err := x.raw(p.Ctx, t, accept); err == nil {
				for _, e := range append(list(c["orderedItems"]), list(c["items"])...) {
					if e, ok := e.(M); ok && is(e, "Note") {
						ids[str(e, "id")] = true
						s := x.saying(p, e)
						if n := str(e, "name"); n != "" && host(s.ByURL) == d["Host"] {
							s.By = n + "@" + host(s.ByURL)
						}
						l = append(l, s)
					}
				}
			}
		}
		d["Talk"] = l
		// Own words that haven't arrived there.
		ns, _ := db.Many[Note](p.Ctx, x.S.DB, "WHERE t.context=? AND t.user_id=? AND t.title='' ORDER BY t.id", str(o, "id"), p.User.ID)
		var wait []said
		for _, n := range ns {
			if !ids[x.url("/_fed/notes/%s", n.UID)] {
				wait = append(wait, x.saying(p, x.noteDoc(p.Ctx, n)))
			}
		}
		d["Wait"] = wait
		x.S.DB.Exec(p.Ctx, "UPDATE fed_news SET unread=0 WHERE user_id=? AND context=?", p.User.ID, str(o, "id"))
		return p.Render("remote/ticket", d)
	case is(o, people...):
		u, _, err := x.Actor(p.Ctx, str(o, "id"), false)
		if err != nil {
			return err
		}
		d["Title"], d["Who"], d["U"], d["About"] = name(o), str(o, "name"), u, x.shownSummary(o)
		d["Name"] = name(o)
		d["Follow"] = x.link(p.Ctx, "out", p.User, o)
		return p.Render("remote/person", d)
	case is(o, "Note"):
		if t := ref(o["context"]); t != "" && host(t) == host(uri) {
			if c, err := x.Get(p.Ctx, t, false); err == nil && is(c, "Ticket") {
				return p.Go(at(t))
			}
		}
		d["Title"], d["First"] = "Post on "+host(uri), x.saying(p, o)
		return p.Render("remote/post", d)
	}
	return core.Bad(422, "This server can't show what is at %s.", uri)
}

func (x *Fed) shownSummary(o M) template.HTML { return markup.Clean(str(o, "summary")) }

type ticket struct {
	URI, Title, By string
	Number         int64
	Pull           bool
	When           int64
}

func tickets(c M) []ticket {
	var l []ticket
	for _, e := range list(c["orderedItems"]) {
		if e, ok := e.(M); ok && is(e, "Ticket") {
			n, _ := e["number"].(float64)
			l = append(l, ticket{URI: str(e, "id"), Title: title(e), Number: int64(n), Pull: e["isPull"] == true, When: stamp(e, "updated")})
		}
	}
	return l
}

func (x *Fed) do(p *web.Page) error {
	uri := p.F("uri")
	o, err := x.Get(p.Ctx, uri, false)
	if err != nil {
		return err
	}
	msg := ""
	switch a := p.F("do"); a {
	case "star", "unstar":
		if !is(o, "Repository") {
			return core.Bad(422, "Only a repository can have a star.")
		}
		err = x.Star(p.Ctx, o, a == "star")
	case "follow", "unfollow":
		if is(o, "Repository") {
			err = x.Follow(p.Ctx, o, a == "follow")
		} else {
			u, _, e := x.Actor(p.Ctx, uri, false)
			if e != nil || u == nil {
				return core.ErrNotFound
			}
			if err = x.S.Follow(p.Ctx, u, a == "follow"); err == nil {
				err = x.FollowUser(p.Ctx, p.User, u, a == "follow")
			}
		}
	case "issue":
		err = x.Open(p.Ctx, o, p.F("title"), p.Text("body"))
		msg = "Sent to " + host(uri) + ". You'll hear here when it is taken."
	case "say":
		err = x.Say(p.Ctx, o, p.Text("body"))
		msg = "Sent to " + host(uri) + "."
	case "edit", "delete":
		s := p.Text("body")
		if a == "delete" {
			s = ""
		} else if strings.TrimSpace(s) == "" {
			return core.Bad(422, "There is nothing to send.")
		}
		_, err = x.Change(p.Ctx, p.F("uid"), s)
		msg = "Sent to " + host(uri) + "."
	case "copy":
		to := p.User
		if n := p.F("owner"); n != "" && n != p.User.Login {
			if to, err = x.S.UserByLogin(p.Ctx, n); err != nil {
				return err
			}
		}
		r, err := x.Copy(p.Ctx, o, to, p.F("name"))
		if err != nil {
			return err
		}
		return p.Go("/"+r.Full(), "The commits are on their way here.")
	default:
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	return p.Go(at(uri), msg)
}

func (x *Fed) offerForm(p *web.Page) error {
	if p.Repo.Visibility != "public" {
		return core.Bad(422, "Another server can only read public repositories.")
	}
	d := web.M{"Title": "Offer changes to another server", "Tab": "code", "Branch": p.Q("branch"), "At": at}
	d["Branches"], _ = x.S.Git(p.Repo).Branches(p.Ctx)
	if o := x.From(p.Ctx, p.Repo); o != nil {
		d["To"], d["ToName"] = o.ActorURL, o.Name
		if doc, err := x.Get(p.Ctx, o.ActorURL, false); err == nil {
			d["To"], d["Base"] = page(doc), str(doc, "mainBranch")
		}
	}
	l, err := db.Many[Offer](p.Ctx, x.S.DB, "WHERE t.repo_id=? ORDER BY t.id DESC", p.Repo.ID)
	if err != nil {
		return err
	}
	d["Offers"] = l
	if b := p.Q("branch"); b != "" {
		if c, err := x.S.Git(p.Repo).Commit(b); err == nil {
			d["Head"] = c.Title()
		}
	}
	return p.Render("remote/offer", d)
}

func (x *Fed) offerSend(p *web.Page) error {
	to, err := x.Find(p.Ctx, p.F("to"))
	if err != nil {
		return err
	}
	o, err := x.Get(p.Ctx, to, false)
	if err != nil {
		return err
	}
	if err := x.Propose(p.Ctx, p.Repo, p.F("branch"), o, p.F("base"), p.F("title"), p.Text("body")); err != nil {
		return err
	}
	return p.Go(p.Path("/offer"), "Sent to "+host(to)+". You'll hear when it is taken.")
}

// where asks somebody without an account here where they are at home.
func (x *Fed) where(p *web.Page) error {
	return p.Render("remote/where", web.M{"Title": "Do it from your own server", "From": p.Q("from")})
}

func (x *Fed) away(p *web.Page) error {
	h := strings.ToLower(p.F("host"))
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	h = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://"), "/")
	scheme := "https"
	if x.S.Cfg.Federation.AllowPrivateHosts && !x.S.Cfg.Secure() {
		scheme = "http"
	}
	u, err := x.check(p.Ctx, scheme+"://"+h)
	if err != nil {
		return err
	}
	from := p.F("from")
	if !strings.HasPrefix(from, "/") {
		from = "/"
	}
	from, _, _ = strings.Cut(from, "?")
	return p.Go(u.String() + "/authorize_interaction?uri=" + url.QueryEscape(x.S.Cfg.Instance.URL+from))
}

type server struct {
	Host, State, Problem string
	Seen                 int64
}

func (x *Fed) servers(p *web.Page) error {
	var l []server
	err := x.S.DB.Rows(p.Ctx, "SELECT host,COALESCE(state,''),COALESCE(last_error,''),seen_at FROM fed_hosts ORDER BY host LIMIT 500", nil, func(scan func(...any) error) error {
		var s server
		if err := scan(&s.Host, &s.State, &s.Problem, &s.Seen); err != nil {
			return err
		}
		l = append(l, s)
		return nil
	})
	if err != nil {
		return err
	}
	return p.Settings("admin", "settings/servers", "Other servers", web.M{"L": l, "C": x.S.Cfg.Federation})
}

func (x *Fed) block(p *web.Page) error {
	h := strings.ToLower(p.F("host"))
	if h == "" || strings.ContainsAny(h, "/ ") {
		return core.Bad(422, "Give the name of a server, such as example.org.")
	}
	state := ""
	if p.On("block") {
		state = "blocked"
	}
	if _, err := x.S.DB.Exec(p.Ctx, "INSERT INTO fed_hosts (host,name,software,state,last_error,seen_at) VALUES (?,'','',?,'',0) ON CONFLICT (host) DO UPDATE SET state=excluded.state", h, state); err != nil {
		return err
	}
	x.mu.Lock()
	x.blockedAt = time.Time{}
	x.mu.Unlock()
	x.S.Audit(p.Ctx, 0, 0, map[bool]string{true: "server.block", false: "server.unblock"}[state != ""], map[string]any{"host": h})
	return p.Go("/admin/servers")
}
