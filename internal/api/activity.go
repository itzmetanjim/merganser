package api

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func (a *API) activity() {
	// The inbox.
	inbox := func(c *Ctx, repo int64) error {
		page, per := c.Page()
		if c.Q("per_page") == "" {
			per = 50
		}
		f := core.NoteFilter{Repo: repo, Since: core.ParseTime(c.Q("since")), Before: core.ParseTime(c.Q("before")), Page: page, Per: min(per, 50), All: c.Q("all") == "true"}
		f.Direct = c.Q("participating") == "true"
		l, n, err := c.S.Notifications(c.Ctx, f)
		if err != nil {
			return err
		}
		c.W.Header().Set("X-Poll-Interval", "60")
		if len(l) > 0 {
			c.W.Header().Set("Last-Modified", time.Unix(l[0].UpdatedAt, 0).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"))
		}
		c.link(page, f.Per, n)
		return c.OK(list(l, c.r().Notification))
	}
	readAll := func(c *Ctx, repo int64) error {
		var b struct {
			At string `json:"last_read_at"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		until := core.ParseTime(b.At)
		if until == 0 {
			until = db.Now()
		}
		if err := c.S.ReadAll(c.Ctx, repo, until); err != nil {
			return err
		}
		return c.JSON(205, nil)
	}
	a.me("GET", "/notifications", "notifications", "", func(c *Ctx, u *core.User) error { return inbox(c, 0) })
	a.me("PUT", "/notifications", "notifications", "", func(c *Ctx, u *core.User) error { return readAll(c, 0) })
	a.repo("GET", "/notifications", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return inbox(c, r.ID) })
	a.repo("PUT", "/notifications", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return readAll(c, r.ID) })
	note := func(method, path string, h func(c *Ctx, n *core.Notification) error) {
		a.me(method, "/notifications/threads/{thread_id}"+path, "notifications", "", func(c *Ctx, u *core.User) error {
			n, err := c.S.Notification(c.Ctx, c.Int("thread_id"))
			if err != nil {
				return err
			}
			return h(c, n)
		})
	}
	note("GET", "", func(c *Ctx, n *core.Notification) error { return c.OK(c.r().Notification(n)) })
	note("PATCH", "", func(c *Ctx, n *core.Notification) error {
		if err := c.S.MarkNotification(c.Ctx, n, "read"); err != nil {
			return err
		}
		c.W.WriteHeader(205)
		return nil
	})
	note("DELETE", "", func(c *Ctx, n *core.Notification) error {
		if err := c.S.MarkNotification(c.Ctx, n, "done"); err != nil {
			return err
		}
		return c.None()
	})
	kind := func(n *core.Notification) string {
		if n.Kind == "PullRequest" {
			return "issue"
		}
		return strings.ToLower(n.Kind)
	}
	sub := func(c *Ctx, n *core.Notification) error {
		mode, reason := c.S.Subscription(c.Ctx, n.UserID, kind(n), n.SubjectID)
		if mode == "" {
			return core.ErrNotFound
		}
		x := c.r()
		return c.OK(M{"subscribed": mode == "subscribed", "ignored": mode == "ignored", "reason": null(reason), "created_at": core.ISO(n.UpdatedAt), "url": x.API("/notifications/threads/%d/subscription", n.ID), "thread_url": x.API("/notifications/threads/%d", n.ID)})
	}
	note("GET", "/subscription", sub)
	note("PUT", "/subscription", func(c *Ctx, n *core.Notification) error {
		var b struct{ Ignored bool }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.SetSubscription(c.Ctx, kind(n), n.SubjectID, map[bool]string{true: "ignored", false: "subscribed"}[b.Ignored]); err != nil {
			return err
		}
		return sub(c, n)
	})
	note("DELETE", "/subscription", func(c *Ctx, n *core.Notification) error {
		if err := c.S.SetSubscription(c.Ctx, kind(n), n.SubjectID, ""); err != nil {
			return err
		}
		return c.None()
	})

	// Watching.
	a.repo("GET", "/subscribers", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		return c.people("WHERE t.id IN (SELECT user_id FROM watches WHERE repo_id=? AND mode='all')", r.ID)
	})
	watching := func(c *Ctx, r *core.Repo) error {
		m := c.S.WatchMode(c.Ctx, c.Viewer().ID(), r.ID)
		if m != "all" && m != "ignore" {
			return core.ErrNotFound
		}
		at, _ := c.S.DB.Int(c.Ctx, "SELECT created_at FROM watches WHERE user_id=? AND repo_id=?", c.Viewer().ID(), r.ID)
		x := c.r()
		return c.OK(M{"subscribed": m == "all", "ignored": m == "ignore", "reason": nil, "created_at": core.ISO(at), "url": x.API("/repos/%s/subscription", r.Full()), "repository_url": x.API("/repos/%s", r.Full())})
	}
	a.repo("GET", "/subscription", core.Read, "metadata", watching)
	a.repo("PUT", "/subscription", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		var b struct{ Subscribed, Ignored bool }
		if err := c.Decode(&b); err != nil {
			return err
		}
		mode := map[bool]string{true: "ignore", false: "all"}[b.Ignored]
		if !b.Ignored && !b.Subscribed && len(c.Body()) > 2 {
			mode = ""
		}
		if err := c.S.Watch(c.Ctx, r, mode); err != nil {
			return err
		}
		return watching(c, r)
	})
	a.repo("DELETE", "/subscription", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		if err := c.S.Watch(c.Ctx, r, ""); err != nil {
			return err
		}
		return c.None()
	})
	watched := func(c *Ctx, u *core.User) error { return c.repoList(core.RepoFilter{Watched: u.ID}) }
	a.me("GET", "/user/subscriptions", "", "watching", watched)
	a.person("/subscriptions", watched)

	// Stars.
	if a.S.Cfg.Components.Social {
		a.repo("GET", "/stargazers", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
			if !c.Accepts("star") {
				return c.people("WHERE t.id IN (SELECT user_id FROM stars WHERE repo_id=?)", r.ID)
			}
			page, per := c.Page()
			l := []any{}
			err := c.S.DB.Rows(c.Ctx, "SELECT user_id, created_at FROM stars WHERE repo_id=? ORDER BY created_at LIMIT ? OFFSET ?", []any{r.ID, per, (page - 1) * per}, func(scan func(...any) error) error {
				var id, at int64
				if err := scan(&id, &at); err != nil {
					return err
				}
				l = append(l, [2]int64{id, at})
				return nil
			})
			if err != nil {
				return err
			}
			c.link(page, per, int(r.Stars))
			return c.OK(list(l, func(v any) any {
				p := v.([2]int64)
				return M{"starred_at": core.ISO(p[1]), "user": c.r().UserID(p[0])}
			}))
		})
		a.repo("GET", "/stargazers/count", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return c.OK(M{"count": r.Stars}) })
		a.repo("GET", "/stargazers/history", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
			days := map[int64]int64{}
			ats, err := db.Vals[int64](c.Ctx, c.S.DB, "SELECT created_at FROM stars WHERE repo_id=? ORDER BY created_at", r.ID)
			if err != nil {
				return err
			}
			for _, t := range ats {
				days[t-t%86400]++
			}
			var weeks []int64
			for w := core.WeekOf(db.Now()); w >= core.WeekOf(r.CreatedAt); w -= 7 * 86400 {
				weeks = append(weeks, w)
			}
			return List(c, weeks, func(w int64) any {
				n, sum := []int64{}, int64(0)
				for d := int64(0); d < 7; d++ {
					n = append(n, days[w+d*86400])
					sum += days[w+d*86400]
				}
				return M{"week": w, "total": sum, "days": n}
			})
		})
		starred := func(c *Ctx, u *core.User) error {
			if !c.Accepts("star") {
				return c.repoList(core.RepoFilter{Starred: u.ID, Sort: map[string]string{"": "starred", "created": "starred", "updated": "pushed"}[c.Q("sort")]})
			}
			page, per := c.Page()
			l, n, err := c.S.Repos(c.Ctx, core.RepoFilter{Starred: u.ID, Sort: "starred", Asc: c.Q("direction") == "asc", Page: page, Per: per})
			if err != nil {
				return err
			}
			at, _ := c.S.DB.Pairs(c.Ctx, "SELECT repo_id, created_at FROM stars WHERE user_id=?", u.ID)
			return Paged(c, l, n, func(r *core.Repo) any { return M{"starred_at": core.ISO(at[r.ID]), "repo": c.r().Repo(r)} })
		}
		a.me("GET", "/user/starred", "", "starring", starred)
		a.person("/starred", starred)
		for _, m := range []string{"GET", "PUT", "DELETE"} {
			a.me(m, "/user/starred/{owner}/{repo}", map[bool]string{true: "", false: "public_repo"}[m == "GET"], "starring", func(c *Ctx, u *core.User) error {
				r, err := c.S.Repo(c.Ctx, c.P["owner"], c.P["repo"], core.Read, "metadata")
				if err != nil {
					return err
				}
				if m == "GET" {
					if !c.S.Starred(c.Ctx, u.ID, r.ID) {
						return core.ErrNotFound
					}
					return c.None()
				}
				if err := c.S.Star(c.Ctx, r, m == "PUT"); err != nil {
					return err
				}
				return c.None()
			})
		}
	}

	// Events.
	feed := func(c *Ctx, f core.FeedFilter) error {
		page, per := c.Page()
		f.Page, f.Per = page, per
		l, err := c.S.Feed(c.Ctx, f)
		if err != nil {
			return err
		}
		c.links(page, len(l) == per, 0)
		c.W.Header().Set("X-Poll-Interval", "60")
		return c.OK(list(l, func(e *core.FeedEvent) any { return c.feedEvent(e) }))
	}
	a.handle("GET", "/events", func(c *Ctx) error { return feed(c, core.FeedFilter{Public: true}) })
	a.repo("GET", "/events", core.Read, "metadata", func(c *Ctx, r *core.Repo) error { return feed(c, core.FeedFilter{Repo: r.ID}) })
	a.handle("GET", "/networks/{owner}/{repo}/events", func(c *Ctx) error {
		r, err := c.S.Repo(c.Ctx, c.P["owner"], c.P["repo"], core.Read, "metadata")
		if err != nil {
			return err
		}
		return feed(c, core.FeedFilter{Repo: r.ID, Public: true})
	})
	a.handle("GET", "/orgs/{org}/events", func(c *Ctx) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		return feed(c, core.FeedFilter{Org: o.ID, Public: true})
	})
	a.person("/events", func(c *Ctx, u *core.User) error {
		return feed(c, core.FeedFilter{Actor: u.ID, Public: !c.Viewer().Is(u.ID)})
	})
	a.person("/events/public", func(c *Ctx, u *core.User) error { return feed(c, core.FeedFilter{Actor: u.ID, Public: true}) })
	a.person("/events/orgs/{org}", func(c *Ctx, u *core.User) error {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		if err != nil {
			return err
		}
		if !c.Viewer().Is(u.ID) {
			return core.ErrNotFound
		}
		return feed(c, core.FeedFilter{Org: o.ID})
	})
	a.person("/received_events", func(c *Ctx, u *core.User) error {
		return feed(c, core.FeedFilter{Received: u.ID, Public: !c.Viewer().Is(u.ID)})
	})
	a.person("/received_events/public", func(c *Ctx, u *core.User) error { return feed(c, core.FeedFilter{Received: u.ID, Public: true}) })
	a.handle("GET", "/feeds", func(c *Ctx) error {
		w := c.S.Cfg.Instance.URL
		atom := func(h string) M { return M{"href": h, "type": "application/atom+xml"} }
		m := M{"timeline_url": w + "/timeline.atom", "user_url": w + "/{user}.atom", "_links": M{"timeline": atom(w + "/timeline.atom"), "user": atom(w + "/{user}.atom")}}
		if u := c.Viewer().User; u != nil {
			m["current_user_public_url"] = w + "/" + u.Login + ".atom"
			m["_links"].(M)["current_user_public"] = atom(w + "/" + u.Login + ".atom")
		}
		return c.OK(m)
	})
}

// feedEvent shows an entry of an activity feed.
func (c *Ctx) feedEvent(e *core.FeedEvent) any {
	x := c.r()
	r, err := c.S.RepoByID(c.Ctx, e.RepoID)
	if err != nil {
		return nil
	}
	u := c.S.UserByID(c.Ctx, e.ActorID)
	d := e.Payload.V
	num := func(k string) int64 { v, _ := d[k].(float64); return int64(v) }
	p := M{}
	if s, ok := d["action"]; ok {
		p["action"] = s
	}
	if n := num("issue"); n != 0 {
		if i, err := db.ByID[core.Issue](c.Ctx, c.S.DB, n); err == nil {
			if i.IsPull && e.Kind != "IssueCommentEvent" {
				if q, err := c.S.PullOf(c.Ctx, i); err == nil {
					p["pull_request"], p["number"] = x.Pull(r, q), i.Number
				}
			} else {
				p["issue"] = x.Issue(r, i)
			}
			if k := num("comment"); k != 0 {
				if m, err := db.ByID[core.Comment](c.Ctx, c.S.DB, k); err == nil {
					if m.Kind == core.OnReview {
						p["comment"] = x.ReviewComment(r, i.Number, m, nil, c.position(r, m))
					} else {
						p["comment"] = x.Comment(r, i.Number, m, nil)
					}
				}
			}
			if k := num("review"); k != 0 {
				if v, err := db.ByID[core.Review](c.Ctx, c.S.DB, k); err == nil {
					p["review"] = x.Review(r, i.Number, v)
				}
			}
		}
	}
	if n := num("release"); n != 0 {
		if v, err := db.ByID[core.Release](c.Ctx, c.S.DB, n); err == nil {
			p["release"] = x.Release(r, v)
		}
	}
	if n := num("fork"); n != 0 {
		if v, err := c.S.RepoByID(c.Ctx, n); err == nil {
			p["forkee"] = x.Repo(v)
		}
	}
	if n := num("member"); n != 0 {
		p["member"] = x.UserID(n)
	}
	switch e.Kind {
	case "PushEvent":
		cs := []any{}
		l, _ := d["commits"].([]any)
		for _, v := range l {
			k, _ := v.(M)
			sha, _ := k["sha"].(string)
			cs = append(cs, M{"sha": sha, "message": k["message"], "author": M{"name": k["name"], "email": k["email"]}, "distinct": true, "url": x.API("/repos/%s/commits/%s", r.Full(), sha)})
		}
		p = M{"repository_id": r.ID, "push_id": e.ID, "ref": d["ref"], "head": d["after"], "before": d["before"], "size": d["size"], "distinct_size": d["size"], "commits": cs}
	case "CreateEvent", "DeleteEvent":
		p["ref"], p["ref_type"] = d["ref"], d["ref_type"]
		p["pusher_type"] = "user"
		if e.Kind == "CreateEvent" {
			p["master_branch"], p["description"] = r.Branch, null(r.Desc)
		}
	case "GollumEvent":
		p["pages"] = d["pages"]
	}
	m := M{"id": strconv.FormatInt(e.ID, 10), "type": e.Kind, "actor": M{"id": u.ID, "login": u.Login, "display_login": u.Login, "gravatar_id": "", "url": x.API("/users/%s", u.Login), "avatar_url": x.AvatarURL(u)}, "repo": M{"id": r.ID, "name": r.Full(), "url": x.API("/repos/%s", r.Full())}, "payload": p, "public": e.Public, "created_at": core.ISO(e.CreatedAt)}
	if e.OrgID != 0 {
		o := c.S.UserByID(c.Ctx, e.OrgID)
		m["org"] = M{"id": o.ID, "login": o.Login, "gravatar_id": "", "url": x.API("/orgs/%s", o.Login), "avatar_url": x.AvatarURL(o)}
	}
	return m
}

var _ = fmt.Sprint
