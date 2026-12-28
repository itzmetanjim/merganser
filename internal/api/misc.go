package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

func (a *API) misc() {
	a.search()
	if a.S.Cfg.Components.Snippets {
		a.snippets()
	}
	if a.S.Cfg.Components.Webhooks {
		a.hooks()
	}
	if a.S.Cfg.Components.Releases {
		a.releases()
	}
	if a.S.Cfg.Components.Apps {
		a.apps()
	}
	if a.S.Cfg.Components.Projects {
		a.projects()
	}
	if a.S.Cfg.Components.Insights {
		a.stats()
	}
	a.security()
	a.deployments()
	a.repo("POST", "/dispatches", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Type    string `json:"event_type"`
			Payload M      `json:"client_payload"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Type == "" {
			return core.Bad(422, "Invalid request.\n\n\"event_type\" wasn't supplied.")
		}
		if b.Payload == nil {
			b.Payload = M{}
		}
		if err := c.S.NeedAddress(c.Ctx); err != nil {
			return err
		}
		c.S.Emit(c.Ctx, &core.Event{Name: "repository_dispatch", Action: b.Type, Repo: r, Sender: c.Viewer().User, Extra: M{"branch": r.Branch, "client_payload": b.Payload}})
		return c.None()
	})
	a.repo("GET", "/community/profile", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		h := c.S.Health(c.Ctx, r)
		x := c.r()
		file := func(k string) any {
			if h[k] == "" {
				return nil
			}
			return M{"url": x.API("/repos/%s/contents/%s", r.Full(), esc(h[k])), "html_url": x.Web("/%s/blob/%s/%s", r.Full(), esc(r.Branch), esc(h[k]))}
		}
		n := 0
		for _, k := range []string{"readme", "license", "code_of_conduct", "contributing", "issue_template", "pull_request_template"} {
			if h[k] != "" {
				n++
			}
		}
		if r.Desc != "" {
			n++
		}
		fs := M{"code_of_conduct": nil, "code_of_conduct_file": file("code_of_conduct"), "contributing": file("contributing"), "issue_template": file("issue_template"), "pull_request_template": file("pull_request_template"), "license": x.License(r.License), "readme": file("readme")}
		return c.OK(M{"health_percentage": n * 100 / 7, "description": null(r.Desc), "documentation": null(r.Homepage), "files": fs, "updated_at": core.ISO(r.UpdatedAt), "content_reports_enabled": false})
	})
}

// found answers a search.
func found[T any](c *Ctx, l []T, n int, more bool, f func(T) any) error {
	page, per := c.Page()
	c.link(page, per, min(n, 1000))
	return c.OK(M{"total_count": n, "incomplete_results": more, "items": list(l, func(x T) any {
		v := f(x)
		if m, ok := v.(M); ok {
			m["score"] = 1.0
		}
		return v
	})})
}

func (a *API) search() {
	q := func(c *Ctx) (string, error) {
		if s := c.Q("q"); s != "" {
			return s, nil
		}
		return "", core.Invalid("Search", "q", "missing", "Validation Failed")
	}
	a.handle("GET", "/search/issues", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		f, err := c.S.IssueSearch(c.Ctx, s, 0)
		if err != nil {
			return err
		}
		f.Page, f.Per = c.Page()
		if k := c.Q("sort"); k != "" {
			f.Sort, f.Asc = k, c.Q("order") == "asc"
		}
		l, n, err := c.S.Issues(c.Ctx, f)
		if err != nil {
			return err
		}
		c.link(f.Page, f.Per, min(n, 1000))
		items := c.r().Issues(l, nil, false)
		for _, v := range items {
			v.(M)["score"] = 1.0
		}
		return c.OK(M{"total_count": n, "incomplete_results": false, "items": items, "search_type": "lexical"})
	})
	a.handle("GET", "/search/repositories", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		page, per := c.Page()
		l, n, err := c.S.SearchRepos(c.Ctx, s, c.Q("sort"), c.Q("order") == "asc", page, per)
		if err != nil {
			return err
		}
		return found(c, l, n, false, func(r *core.Repo) any { return c.r().Repo(r) })
	})
	a.handle("GET", "/search/users", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		page, per := c.Page()
		l, n, err := c.S.SearchUsers(c.Ctx, s, c.Q("sort"), c.Q("order") == "asc", page, per)
		if err != nil {
			return err
		}
		return found(c, l, n, false, c.r().User)
	})
	a.handle("GET", "/search/code", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		if _, err := core.NeedUser(c.Ctx); err != nil && c.Viewer().Install == nil {
			return err
		}
		l, more, err := c.S.SearchCode(c.Ctx, s, 1000)
		if err != nil {
			return err
		}
		page, per := c.Page()
		text := c.Accepts("text-match")
		x := c.r()
		return found(c, l[min(len(l), (page-1)*per):min(len(l), page*per)], len(l), more, func(h *core.CodeHit) any {
			u := x.API("/repos/%s/contents/%s?ref=%s", h.Repo.Full(), esc(h.Path), h.Commit)
			m := M{"name": h.Path[strings.LastIndex(h.Path, "/")+1:], "path": h.Path, "sha": h.ID, "url": u, "git_url": x.API("/repos/%s/git/blobs/%s", h.Repo.Full(), h.ID), "html_url": x.Web("/%s/blob/%s/%s", h.Repo.Full(), h.Commit, esc(h.Path)), "repository": x.MiniRepo(h.Repo)}
			if text {
				want := strings.ToLower(core.ParseQuery(s).Text())
				ms := []any{}
				for _, t := range h.Matches {
					in := []any{}
					if i := strings.Index(strings.ToLower(t.Text), want); want != "" && i >= 0 {
						in = append(in, M{"text": t.Text[i : i+len(want)], "indices": []int{i, i + len(want)}})
					}
					ms = append(ms, M{"object_url": u, "object_type": "FileContent", "property": "content", "fragment": t.Text, "matches": in})
				}
				m["text_matches"] = ms
			}
			return m
		})
	})
	a.handle("GET", "/search/commits", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		l, err := c.S.SearchCommits(c.Ctx, s, 1000)
		if err != nil {
			return err
		}
		page, per := c.Page()
		return found(c, l[min(len(l), (page-1)*per):min(len(l), page*per)], len(l), false, func(h core.CommitHit) any {
			m := c.r().Commit(h.Repo, h.Commit)
			m["repository"] = c.r().MiniRepo(h.Repo)
			return m
		})
	})
	a.handle("GET", "/search/labels", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		r, err := c.S.RepoByID(c.Ctx, c.qint("repository_id"))
		if err != nil || c.S.Need(c.Ctx, r, core.Read, "issues") != nil {
			return core.ErrNotFound
		}
		l, err := c.S.RepoLabels(c.Ctx, r.ID)
		if err != nil {
			return err
		}
		s = strings.ToLower(s)
		l = slices.DeleteFunc(l, func(x *core.Label) bool {
			return !strings.Contains(x.Lower, s) && !strings.Contains(strings.ToLower(x.Desc), s)
		})
		page, per := c.Page()
		return found(c, l[min(len(l), (page-1)*per):min(len(l), page*per)], len(l), false, func(x *core.Label) any { return c.r().Label(r, x) })
	})
	a.handle("GET", "/search/topics", func(c *Ctx) error {
		s, err := q(c)
		if err != nil {
			return err
		}
		names := c.S.Topics(c.Ctx, strings.ToLower(core.ParseQuery(s).Text()))
		page, per := c.Page()
		return found(c, names[min(len(names), (page-1)*per):min(len(names), page*per)], len(names), false, func(n string) any {
			return M{"name": n, "display_name": n, "short_description": nil, "description": nil, "created_by": nil, "released": nil, "created_at": "2020-01-01T00:00:00Z", "updated_at": "2020-01-01T00:00:00Z", "featured": false, "curated": false}
		})
	})
}

func (a *API) snippets() {
	lists := func(pattern string, f func(c *Ctx) (core.SnippetFilter, error)) {
		a.handle("GET", pattern, func(c *Ctx) error {
			q, err := f(c)
			if err != nil {
				return err
			}
			q.Page, q.Per = c.Page()
			q.Since = core.ParseTime(c.Q("since"))
			l, n, err := c.S.Snippets(c.Ctx, q)
			if err != nil {
				return err
			}
			return Paged(c, l, n, func(s *core.Snippet) any { return c.r().Snippet(s, false) })
		})
	}
	lists("/gists", func(c *Ctx) (core.SnippetFilter, error) {
		return core.SnippetFilter{Owner: c.Viewer().ID()}, nil
	})
	lists("/gists/public", func(c *Ctx) (core.SnippetFilter, error) { return core.SnippetFilter{Public: true}, nil })
	lists("/gists/starred", func(c *Ctx) (core.SnippetFilter, error) {
		u, err := core.NeedUser(c.Ctx)
		if err != nil {
			return core.SnippetFilter{}, err
		}
		return core.SnippetFilter{Starred: u.ID}, nil
	})
	lists("/users/{username}/gists", func(c *Ctx) (core.SnippetFilter, error) {
		u, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		if err != nil {
			return core.SnippetFilter{}, err
		}
		return core.SnippetFilter{Owner: u.ID}, nil
	})
	type fileBody struct {
		Content  *string
		Filename *string
	}
	files := func(in map[string]*fileBody) []core.SnippetFile {
		out := []core.SnippetFile{}
		for n, f := range in {
			x := core.SnippetFile{Name: n}
			if f != nil {
				x.Text, x.Rename = f.Content, val(f.Filename)
			}
			out = append(out, x)
		}
		slices.SortFunc(out, func(x, y core.SnippetFile) int { return strings.Compare(x.Name, y.Name) })
		return out
	}
	a.handle("POST", "/gists", func(c *Ctx) error {
		var b struct {
			Description string
			Files       map[string]*fileBody
			Public      any
			Hash        string `json:"hash_algorithm"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		s, err := c.S.CreateSnippet(c.Ctx, b.Description, b.Public == true || b.Public == "true", files(b.Files), b.Hash)
		if err != nil {
			return err
		}
		m := c.r().Snippet(s, true)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, c.gist(s, m))
	})
	gist := func(method, path string, h func(c *Ctx, s *core.Snippet) error) {
		a.handle(method, "/gists/{gist_id}"+path, func(c *Ctx) error {
			s, err := c.S.Snippet(c.Ctx, c.P["gist_id"])
			if err != nil {
				return err
			}
			return h(c, s)
		})
	}
	gist("GET", "", func(c *Ctx, s *core.Snippet) error { return c.OK(c.gist(s, c.r().Snippet(s, true))) })
	gist("PATCH", "", func(c *Ctx, s *core.Snippet) error {
		var b struct {
			Description *string
			Files       map[string]*fileBody
			Public      *bool
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.EditSnippet(c.Ctx, s, b.Description, b.Public, files(b.Files)); err != nil {
			return err
		}
		return c.OK(c.gist(s, c.r().Snippet(s, true)))
	})
	gist("DELETE", "", func(c *Ctx, s *core.Snippet) error {
		if err := c.S.DeleteSnippet(c.Ctx, s); err != nil {
			return err
		}
		return c.None()
	})
	gist("GET", "/commits", func(c *Ctx, s *core.Snippet) error { return List(c, c.gistHistory(s), func(v any) any { return v }) })
	gist("GET", "/forks", func(c *Ctx, s *core.Snippet) error {
		l, err := db.Many[core.Snippet](c.Ctx, c.S.DB, "WHERE t.fork_of=? AND (t.public=1 OR t.owner_id=?) ORDER BY t.id", s.ID, c.Viewer().ID())
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Snippet) any { return c.r().Snippet(x, false) })
	})
	gist("POST", "/forks", func(c *Ctx, s *core.Snippet) error {
		n, err := c.S.ForkSnippet(c.Ctx, s)
		if err != nil {
			return err
		}
		m := c.r().Snippet(n, false)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	gist("GET", "/star", func(c *Ctx, s *core.Snippet) error {
		if !c.S.DB.Has(c.Ctx, "SELECT 1 FROM snippet_stars WHERE user_id=? AND snippet_id=?", c.Viewer().ID(), s.ID) {
			return core.ErrNotFound
		}
		return c.None()
	})
	for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
		gist(m, "/star", func(c *Ctx, s *core.Snippet) error {
			if err := c.S.StarSnippet(c.Ctx, s, on); err != nil {
				return err
			}
			return c.None()
		})
	}
	show := func(c *Ctx, s *core.Snippet, x *core.Comment) M {
		return M{"id": x.ID, "node_id": node.ID("GC", x.ID), "url": c.r().API("/gists/%s/comments/%d", s.UID, x.ID), "body": x.Body, "user": c.r().UserID(x.AuthorID), "created_at": core.ISO(x.CreatedAt), "updated_at": core.ISO(x.UpdatedAt), "author_association": map[bool]string{true: "OWNER", false: "NONE"}[x.AuthorID == s.OwnerID]}
	}
	gist("GET", "/comments", func(c *Ctx, s *core.Snippet) error {
		l, err := db.Many[core.Comment](c.Ctx, c.S.DB, "WHERE t.kind='snippet' AND t.subject_id=? ORDER BY t.id", s.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Comment) any { return show(c, s, x) })
	})
	gist("POST", "/comments", func(c *Ctx, s *core.Snippet) error {
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		x, err := c.S.AddSnippetComment(c.Ctx, s, b.Body)
		if err != nil {
			return err
		}
		return c.JSON(201, show(c, s, x))
	})
	for _, m := range []string{"GET", "PATCH", "DELETE"} {
		gist(m, "/comments/{comment_id}", func(c *Ctx, s *core.Snippet) error {
			x, err := db.ByID[core.Comment](c.Ctx, c.S.DB, c.Int("comment_id"))
			if err != nil || x.Kind != core.OnSnippet || x.SubjectID != s.ID {
				return core.ErrNotFound
			}
			if m != "GET" && !c.Viewer().Is(x.AuthorID) && !(m == "DELETE" && c.Viewer().Is(s.OwnerID)) {
				return core.ErrForbidden
			}
			switch m {
			case "PATCH":
				var b struct{ Body string }
				if err := c.Decode(&b); err != nil {
					return err
				}
				if strings.TrimSpace(b.Body) == "" {
					return core.Invalid("GistComment", "body", "missing_field", "A comment needs a text.")
				}
				x.Body, x.UpdatedAt, x.EditedAt = b.Body, db.Now(), db.Now()
				if err := db.Save(c.Ctx, c.S.DB, x, "body", "updated_at", "edited_at"); err != nil {
					return err
				}
			case "DELETE":
				c.S.DB.Exec(c.Ctx, "DELETE FROM comments WHERE id=?", x.ID)
				c.S.DB.Exec(c.Ctx, "UPDATE snippets SET comments=comments-1 WHERE id=?", s.ID)
				return c.None()
			}
			return c.OK(show(c, s, x))
		})
	}
	gist("GET", "/{sha}", func(c *Ctx, s *core.Snippet) error {
		fs, err := c.S.SnippetFiles(c.Ctx, s, c.P["sha"])
		if err != nil {
			return core.ErrNotFound
		}
		m := c.r().Snippet(s, true)
		out := M{}
		for _, f := range fs {
			lang, typ := core.FileType(f.Name)
			out[f.Name] = M{"filename": f.Name, "type": typ, "language": null(lang), "raw_url": c.r().Web("/gist/%s/raw/%s/%s", s.UID, f.ID, esc(f.Name)), "size": f.Size, "truncated": f.Text == nil, "content": val(f.Text), "encoding": "utf-8"}
		}
		m["files"] = out
		return c.OK(c.gist(s, m))
	})
}

func (c *Ctx) gistHistory(s *core.Snippet) []any {
	g := c.S.SnippetGit(s)
	l, _ := g.Log(c.Ctx, git.LogOptions{Rev: "main", Limit: 100})
	out := []any{}
	for _, k := range l {
		add, del := 0, 0
		from := ""
		if len(k.Parents) > 0 {
			from = k.Parents[0]
		}
		if fs, err := g.Diff(c.Ctx, from, k.ID, git.DiffOptions{MaxFiles: 300}); err == nil {
			for _, f := range fs {
				add += f.Additions
				del += f.Deletions
			}
		}
		out = append(out, M{"user": c.r().UserID(s.OwnerID), "version": k.ID, "committed_at": k.Committer.When.UTC().Format(time.RFC3339), "change_status": M{"total": add + del, "additions": add, "deletions": del}, "url": c.r().API("/gists/%s/%s", s.UID, k.ID)})
	}
	return out
}

// gist adds what only the full form of a snippet has.
func (c *Ctx) gist(s *core.Snippet, m M) M {
	m["history"] = c.gistHistory(s)
	fs := []any{}
	l, _ := db.Many[core.Snippet](c.Ctx, c.S.DB, "WHERE t.fork_of=? AND t.public=1 ORDER BY t.id LIMIT 100", s.ID)
	for _, f := range l {
		fs = append(fs, M{"user": c.r().FullUser(c.S.UserByID(c.Ctx, f.OwnerID), false), "url": c.r().API("/gists/%s", f.UID), "id": f.UID, "created_at": core.ISO(f.CreatedAt), "updated_at": core.ISO(f.UpdatedAt)})
	}
	m["forks"] = fs
	if s.ForkOf != 0 {
		if o, err := db.ByID[core.Snippet](c.Ctx, c.S.DB, s.ForkOf); err == nil && (o.Public || c.Viewer().Is(o.OwnerID)) {
			m["fork_of"] = c.r().Snippet(o, false)
		}
	}
	return m
}

// Delivery shows one sent webhook.
func (x Render) Delivery(d *core.Delivery, full bool) M {
	m := M{"id": d.ID, "guid": d.GUID, "delivered_at": core.ISO(d.CreatedAt), "redelivery": d.Redelivery, "duration": float64(d.Duration) / 1000, "status": d.Status, "status_code": d.Code, "event": d.Event, "action": null(d.Action), "installation_id": nil, "repository_id": nil, "throttled_at": nil}
	if d.RepoID != 0 {
		m["repository_id"] = d.RepoID
	}
	if full {
		var p any
		json.Unmarshal([]byte(d.Payload), &p)
		m["url"] = d.URL
		m["request"] = M{"headers": d.RequestHeaders.V, "payload": p}
		m["response"] = M{"headers": d.ResponseHeaders.V, "payload": null(d.Response)}
	}
	return m
}

type hookBody struct {
	Name   *string
	Active *bool
	Events []string
	Add    []string `json:"add_events"`
	Remove []string `json:"remove_events"`
	Config *struct {
		URL      *string
		Type     *string `json:"content_type"`
		Secret   *string
		Insecure any `json:"insecure_ssl"`
	}
}

func (c *Ctx) hookConfig(h *core.Hook, raw any) error {
	m, _ := raw.(M)
	if s, ok := m["url"].(string); ok {
		h.URL = s
	}
	if s, ok := m["content_type"].(string); ok {
		h.ContentType = s
	}
	if s, ok := m["secret"].(string); ok && s != "********" {
		h.Secret = ""
		if s != "" {
			h.Secret = c.S.Seal(s)
		}
	}
	if v, ok := m["insecure_ssl"]; ok {
		h.Insecure = fmt.Sprint(v) == "1"
	}
	return nil
}

// hooks serves the webhooks of repositories, organisations and apps.
func (a *API) hooks() {
	type owner func(c *Ctx, write bool) (*core.Hook, error)
	reg := func(base string, own owner) {
		find := func(c *Ctx, w bool) (*core.Hook, error) {
			o, err := own(c, w)
			if err != nil {
				return nil, err
			}
			if o.ID != 0 { // apps have just one
				return o, nil
			}
			h, err := db.ByID[core.Hook](c.Ctx, c.S.DB, c.Int("hook_id"))
			if err != nil || h.RepoID != o.RepoID || h.OrgID != o.OrgID || h.AppID != 0 {
				return nil, core.ErrNotFound
			}
			return h, nil
		}
		one := base
		if base != "/app/hook" {
			one = base + "/{hook_id}"
			a.handle("GET", base, func(c *Ctx) error {
				o, err := own(c, false)
				if err != nil {
					return err
				}
				l, err := db.Many[core.Hook](c.Ctx, c.S.DB, "WHERE t.repo_id=? AND t.org_id=? AND t.app_id=0 ORDER BY t.id", o.RepoID, o.OrgID)
				if err != nil {
					return err
				}
				return List(c, l, func(h *core.Hook) any { return c.r().Hook(h) })
			})
			a.handle("POST", base, func(c *Ctx) error {
				h, err := own(c, true)
				if err != nil {
					return err
				}
				m, err := c.Map()
				if err != nil {
					return err
				}
				h.Active = m["active"] != false
				if l, ok := m["events"].([]any); ok {
					h.Events.V = names(l, "")
				}
				c.hookConfig(h, m["config"])
				if err := c.S.SaveHook(c.Ctx, h); err != nil {
					return err
				}
				if c.Ping != nil && h.Active {
					ctx := c.Background()
					c.S.Go(func() { c.Ping(ctx, h) })
				}
				x := c.r().Hook(h)
				c.W.Header().Set("Location", x["url"].(string))
				return c.JSON(201, x)
			})
			a.handle("GET", one, func(c *Ctx) error {
				h, err := find(c, false)
				if err != nil {
					return err
				}
				return c.OK(c.r().Hook(h))
			})
			a.handle("PATCH", one, func(c *Ctx) error {
				h, err := find(c, true)
				if err != nil {
					return err
				}
				m, err := c.Map()
				if err != nil {
					return err
				}
				if v, ok := m["active"].(bool); ok {
					h.Active = v
				}
				if l, ok := m["events"].([]any); ok {
					h.Events.V = names(l, "")
				}
				for _, e := range names(m["add_events"], "") {
					if !slices.Contains(h.Events.V, e) {
						h.Events.V = append(h.Events.V, e)
					}
				}
				for _, e := range names(m["remove_events"], "") {
					h.Events.V = slices.DeleteFunc(h.Events.V, func(s string) bool { return s == e })
				}
				c.hookConfig(h, m["config"])
				if err := c.S.SaveHook(c.Ctx, h); err != nil {
					return err
				}
				return c.OK(c.r().Hook(h))
			})
			a.handle("DELETE", one, func(c *Ctx) error {
				h, err := find(c, true)
				if err != nil {
					return err
				}
				if err := c.S.DeleteHook(c.Ctx, h); err != nil {
					return err
				}
				return c.None()
			})
			for _, p := range []string{"/pings", "/tests", "/test"} {
				a.handle("POST", one+p, func(c *Ctx) error {
					h, err := find(c, true)
					if err != nil {
						return err
					}
					if c.Ping != nil {
						if err := c.Ping(c.Ctx, h); err != nil {
							return err
						}
					}
					return c.None()
				})
			}
		}
		a.handle("GET", one+"/config", func(c *Ctx) error {
			h, err := find(c, false)
			if err != nil {
				return err
			}
			return c.OK(c.r().HookConfig(h))
		})
		a.handle("PATCH", one+"/config", func(c *Ctx) error {
			h, err := find(c, true)
			if err != nil {
				return err
			}
			m, err := c.Map()
			if err != nil {
				return err
			}
			c.hookConfig(h, m)
			if err := c.S.SaveHook(c.Ctx, h); err != nil {
				return err
			}
			return c.OK(c.r().HookConfig(h))
		})
		a.handle("GET", one+"/deliveries", func(c *Ctx) error {
			h, err := find(c, false)
			if err != nil {
				return err
			}
			_, per := c.Page()
			q, args := "WHERE t.hook_id=?", []any{h.ID}
			if cur, _ := strconv.ParseInt(c.Q("cursor"), 10, 64); cur > 0 {
				q += " AND t.id<?"
				args = append(args, cur)
			}
			l, err := db.Many[core.Delivery](c.Ctx, c.S.DB, fmt.Sprintf("%s ORDER BY t.id DESC LIMIT %d", q, per), args...)
			if err != nil {
				return err
			}
			if len(l) == per {
				v := c.R.URL.Query()
				v.Set("cursor", strconv.FormatInt(l[per-1].ID, 10))
				c.W.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, c.self(), v.Encode()))
			}
			return c.OK(list(l, func(d *core.Delivery) any { return c.r().Delivery(d, false) }))
		})
		sent := func(c *Ctx, w bool) (*core.Delivery, error) {
			h, err := find(c, w)
			if err != nil {
				return nil, err
			}
			d, err := db.ByID[core.Delivery](c.Ctx, c.S.DB, c.Int("delivery_id"))
			if err != nil || d.HookID != h.ID {
				return nil, core.ErrNotFound
			}
			return d, nil
		}
		a.handle("GET", one+"/deliveries/{delivery_id}", func(c *Ctx) error {
			d, err := sent(c, false)
			if err != nil {
				return err
			}
			return c.OK(c.r().Delivery(d, true))
		})
		a.handle("POST", one+"/deliveries/{delivery_id}/attempts", func(c *Ctx) error {
			d, err := sent(c, true)
			if err != nil {
				return err
			}
			if c.Redeliver != nil {
				if err := c.Redeliver(c.Ctx, d); err != nil {
					return err
				}
			}
			return c.JSON(202, M{})
		})
	}
	reg("/repos/{owner}/{repo}/hooks", func(c *Ctx, w bool) (*core.Hook, error) {
		r, err := c.S.FindRepo(c.Ctx, c.P["owner"], c.P["repo"])
		if err != nil {
			return nil, err
		}
		if err := c.S.Need(c.Ctx, r, core.Read, "metadata"); err != nil {
			return nil, err
		}
		return &core.Hook{RepoID: r.ID}, c.S.NeedHooks(c.Ctx, &core.Hook{RepoID: r.ID}, w)
	})
	if a.S.Cfg.Components.Orgs {
		reg("/orgs/{org}/hooks", func(c *Ctx, w bool) (*core.Hook, error) {
			o, err := c.S.Org(c.Ctx, c.P["org"])
			if err != nil {
				return nil, err
			}
			return &core.Hook{OrgID: o.ID}, c.S.NeedHooks(c.Ctx, &core.Hook{OrgID: o.ID}, w)
		})
	}
	if a.S.Cfg.Components.Apps {
		reg("/app/hook", func(c *Ctx, w bool) (*core.Hook, error) {
			v := c.Viewer()
			if v.App == nil || v.User != nil || v.Token != nil {
				return nil, core.Bad(401, "A JSON web token could not be decoded")
			}
			h, err := db.One[core.Hook](c.Ctx, c.S.DB, "WHERE t.app_id=?", v.App.ID)
			if err != nil {
				return nil, core.ErrNotFound
			}
			return h, nil
		})
	}
}

func (a *API) releases() {
	perm := "contents"
	a.repo("GET", "/releases", core.Read, perm, func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Releases(c.Ctx, r)
		if err != nil {
			return err
		}
		return List(c, l, func(x *core.Release) any { return c.r().Release(r, x) })
	})
	type body struct {
		Tag        *string `json:"tag_name"`
		Target     *string `json:"target_commitish"`
		Name       *string
		Body       *string
		Draft      *bool
		Prerelease *bool
		Latest     any    `json:"make_latest"`
		Discuss    string `json:"discussion_category_name"`
		Generate   bool   `json:"generate_release_notes"`
	}
	fill := func(c *Ctx, r *core.Repo, x *core.Release, b *body) error {
		if b.Tag != nil {
			x.Tag = *b.Tag
		}
		if b.Target != nil && *b.Target != "" {
			x.Target = *b.Target
		}
		if b.Name != nil {
			x.Name = *b.Name
		}
		if b.Body != nil {
			x.Body = *b.Body
		}
		if b.Draft != nil {
			x.Draft = *b.Draft
		}
		if b.Prerelease != nil {
			x.Prerelease = *b.Prerelease
		}
		if b.Latest != nil {
			x.Latest = fmt.Sprint(b.Latest)
		}
		if b.Generate {
			n, t, err := c.S.Notes(c.Ctx, r, x.Tag, x.Target, "")
			if err != nil {
				return err
			}
			if x.Name == "" {
				x.Name = n
			}
			x.Body = strings.TrimSpace(x.Body + "\n\n" + t)
		}
		return nil
	}
	a.repo("POST", "/releases", core.Write, perm, func(c *Ctx, r *core.Repo) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Tag == nil {
			return core.Bad(422, "Invalid request.\n\n\"tag_name\" wasn't supplied.")
		}
		x := &core.Release{}
		if err := fill(c, r, x, &b); err != nil {
			return err
		}
		if err := c.S.SaveRelease(c.Ctx, r, x); err != nil {
			return err
		}
		if b.Discuss != "" && !x.Draft && c.S.DiscussionsOn(r) {
			cats, _ := c.S.Categories(c.Ctx, r)
			for _, k := range cats {
				if strings.EqualFold(k.Name, b.Discuss) {
					if d, err := c.S.CreateDiscussion(c.Ctx, r, core.NewDiscussion{Title: pick(x.Name, x.Tag), Body: x.Body, Category: k.ID}); err == nil {
						x.DiscussionID = d.ID
						db.Save(c.Ctx, c.S.DB, x, "discussion_id")
					}
				}
			}
		}
		m := c.r().Release(r, x)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	a.repo("POST", "/releases/generate-notes", core.Write, perm, func(c *Ctx, r *core.Repo) error {
		var b struct {
			Tag    string `json:"tag_name"`
			Target string `json:"target_commitish"`
			Prev   string `json:"previous_tag_name"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		n, t, err := c.S.Notes(c.Ctx, r, b.Tag, b.Target, b.Prev)
		if err != nil {
			return err
		}
		return c.OK(M{"name": n, "body": t})
	})
	a.repo("GET", "/releases/latest", core.Read, perm, func(c *Ctx, r *core.Repo) error {
		x, err := c.S.LatestRelease(c.Ctx, r.ID)
		if err != nil {
			return core.ErrNotFound
		}
		return c.OK(c.r().Release(r, x))
	})
	a.repo("GET", "/releases/tags/{tag*}", core.Read, perm, func(c *Ctx, r *core.Repo) error {
		x, err := c.S.ReleaseByTag(c.Ctx, r, c.P["tag"])
		if err != nil || x.Draft {
			return core.ErrNotFound
		}
		return c.OK(c.r().Release(r, x))
	})
	rel := func(method, path string, need core.Level, h func(c *Ctx, r *core.Repo, x *core.Release) error) {
		a.repo(method, "/releases/{release_id}"+path, need, perm, func(c *Ctx, r *core.Repo) error {
			x, err := c.S.Release(c.Ctx, r, c.Int("release_id"))
			if err != nil {
				return err
			}
			return h(c, r, x)
		})
	}
	rel("GET", "", core.Read, func(c *Ctx, r *core.Repo, x *core.Release) error { return c.OK(c.r().Release(r, x)) })
	rel("PATCH", "", core.Write, func(c *Ctx, r *core.Repo, x *core.Release) error {
		var b body
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := fill(c, r, x, &b); err != nil {
			return err
		}
		if err := c.S.SaveRelease(c.Ctx, r, x); err != nil {
			return err
		}
		return c.OK(c.r().Release(r, x))
	})
	rel("DELETE", "", core.Write, func(c *Ctx, r *core.Repo, x *core.Release) error {
		if err := c.S.DeleteRelease(c.Ctx, r, x); err != nil {
			return err
		}
		return c.None()
	})
	rel("GET", "/assets", core.Read, func(c *Ctx, r *core.Repo, x *core.Release) error {
		l, err := c.S.Assets(c.Ctx, x.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(f *core.Asset) any { return c.r().Asset(r, x.Tag, f) })
	})
	rel("POST", "/assets", core.Write, func(c *Ctx, r *core.Repo, x *core.Release) error {
		if c.Q("name") == "" {
			return core.Bad(400, "Bad Request: name is missing")
		}
		f, err := c.S.AddAsset(c.Ctx, r, x, c.Q("name"), c.Q("label"), c.R.Header.Get("Content-Type"), c.R.Body)
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().Asset(r, x.Tag, f))
	})
	asset := func(method string, need core.Level, h func(c *Ctx, r *core.Repo, x *core.Release, f *core.Asset) error) {
		a.repo(method, "/releases/assets/{asset_id}", need, perm, func(c *Ctx, r *core.Repo) error {
			f, err := c.S.AssetByID(c.Ctx, r, c.Int("asset_id"))
			if err != nil {
				return err
			}
			x, err := c.S.Release(c.Ctx, r, f.ReleaseID)
			if err != nil {
				return err
			}
			return h(c, r, x, f)
		})
	}
	asset("GET", core.Read, func(c *Ctx, r *core.Repo, x *core.Release, f *core.Asset) error {
		if strings.Contains(c.R.Header.Get("Accept"), "application/octet-stream") {
			return c.ServeAsset(f)
		}
		return c.OK(c.r().Asset(r, x.Tag, f))
	})
	asset("PATCH", core.Write, func(c *Ctx, r *core.Repo, x *core.Release, f *core.Asset) error {
		if x.Immutable {
			return core.Bad(422, "The files of an immutable release can't change.")
		}
		var b struct{ Name, Label *string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if b.Name != nil {
			n := core.CleanFileName(*b.Name)
			if n == "" || c.S.DB.Has(c.Ctx, "SELECT 1 FROM assets WHERE release_id=? AND name=? AND id<>?", x.ID, n, f.ID) {
				return core.Invalid("ReleaseAsset", "name", "already_exists", "Another file has this name.")
			}
			f.Name = n
		}
		if b.Label != nil {
			f.Label = *b.Label
		}
		f.UpdatedAt = db.Now()
		if err := db.Save(c.Ctx, c.S.DB, f, "name", "label", "updated_at"); err != nil {
			return err
		}
		return c.OK(c.r().Asset(r, x.Tag, f))
	})
	asset("DELETE", core.Write, func(c *Ctx, r *core.Repo, x *core.Release, f *core.Asset) error {
		if err := c.S.DeleteAsset(c.Ctx, r, f); err != nil {
			return err
		}
		return c.None()
	})
}

// ServeAsset sends the bytes of a release file.
func (c *Ctx) ServeAsset(f *core.Asset) error {
	rd, _, err := c.S.Blobs.Get(c.Ctx, f.Blob)
	if err != nil {
		return core.ErrNotFound
	}
	defer rd.Close()
	if c.R.Method == "GET" && c.R.Header.Get("Range") == "" {
		c.S.DB.Exec(c.Ctx, "UPDATE assets SET downloads=downloads+1 WHERE id=?", f.ID)
	}
	h := c.W.Header()
	h.Set("Content-Type", f.ContentType)
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(f.Name))
	http.ServeContent(c.W, c.R, "", time.Unix(f.UpdatedAt, 0), rd)
	return nil
}

func (a *API) stats() {
	stats := func(path string, f func(c *Ctx, r *core.Repo, s *core.Stats) any) {
		a.repo("GET", "/stats/"+path, core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
			s, err := c.S.Stats(c.Ctx, r)
			if err != nil {
				return err
			}
			if s.Head == "" {
				return c.None()
			}
			return c.OK(f(c, r, s))
		})
	}
	stats("contributors", func(c *Ctx, r *core.Repo, s *core.Stats) any {
		out := []any{}
		for i := min(len(s.People), 100) - 1; i >= 0; i-- {
			p := s.People[i]
			ws := []any{}
			for _, w := range s.Weeks {
				if v := p.Weeks[w.Start]; v != nil {
					ws = append(ws, v)
				} else {
					ws = append(ws, core.Week{Start: w.Start})
				}
			}
			var who any
			if p.User != nil {
				who = c.r().User(p.User)
			}
			out = append(out, M{"author": who, "total": p.Total, "weeks": ws})
		}
		return out
	})
	stats("code_frequency", func(c *Ctx, r *core.Repo, s *core.Stats) any {
		out := []any{}
		for _, w := range s.Weeks {
			out = append(out, []int64{w.Start, w.Additions, -w.Deletions})
		}
		return out
	})
	stats("commit_activity", func(c *Ctx, r *core.Repo, s *core.Stats) any {
		out := []any{}
		for _, w := range core.LastYear() {
			days, n := []int64{}, int64(0)
			for d := int64(0); d < 7; d++ {
				v := s.Days[w+d*86400]
				days = append(days, v)
				n += v
			}
			out = append(out, M{"week": w, "total": n, "days": days})
		}
		return out
	})
	stats("participation", func(c *Ctx, r *core.Repo, s *core.Stats) any {
		all, own := []int64{}, []int64{}
		for _, w := range core.LastYear() {
			var n, o int64
			for _, p := range s.People {
				if v := p.Weeks[w]; v != nil {
					n += v.Commits
					if p.User != nil && p.User.ID == r.OwnerID {
						o += v.Commits
					}
				}
			}
			all, own = append(all, n), append(own, o)
		}
		return M{"all": all, "owner": own}
	})
	stats("punch_card", func(c *Ctx, r *core.Repo, s *core.Stats) any {
		out := []any{}
		for d := range s.Punch {
			for h, n := range s.Punch[d] {
				out = append(out, []int64{int64(d), int64(h), n})
			}
		}
		return out
	})
	a.repo("GET", "/contributors", core.Read, "metadata", func(c *Ctx, r *core.Repo) error {
		s, err := c.S.Stats(c.Ctx, r)
		if err != nil {
			return err
		}
		if s.Head == "" {
			return c.None()
		}
		l := slices.Clone(s.People)
		if c.Q("anon") != "1" && c.Q("anon") != "true" {
			l = slices.DeleteFunc(l, func(p *core.Contributor) bool { return p.User == nil })
		}
		return List(c, l, func(p *core.Contributor) any {
			if p.User == nil {
				return M{"email": p.Email, "name": p.Name, "type": "Anonymous", "contributions": p.Total}
			}
			m := c.r().User(p.User).(M)
			m["contributions"] = p.Total
			return m
		})
	})

	// Traffic of the last fourteen days.
	for path, k := range map[string][2]string{"views": {"view", "views"}, "clones": {"clone", "clones"}} {
		a.repo("GET", "/traffic/"+path, core.Write, "administration", func(c *Ctx, r *core.Repo) error {
			span := "day"
			if c.Q("per") == "week" {
				span = "week"
			}
			l, n, u, err := c.S.TrafficBy(c.Ctx, r.ID, k[0], span == "week")
			if err != nil {
				return err
			}
			return c.OK(M{"count": n, "uniques": u, k[1]: list(l, func(d core.TrafficDay) any {
				return M{"timestamp": core.ISO(d.Day), "count": d.Count, "uniques": d.Uniques}
			})})
		})
	}
	for path, col := range map[string]string{"paths": "page", "referrers": "referrer"} {
		a.repo("GET", "/traffic/popular/"+path, core.Write, "administration", func(c *Ctx, r *core.Repo) error {
			l, err := c.S.TrafficTop(c.Ctx, r.ID, col)
			if err != nil {
				return err
			}
			return c.OK(list(l, func(d core.TrafficTop) any {
				if col == "referrer" {
					return M{"referrer": d.Name, "count": d.Count, "uniques": d.Uniques}
				}
				return M{"path": d.Name, "title": strings.TrimPrefix(d.Name, "/"), "count": d.Count, "uniques": d.Uniques}
			}))
		})
	}
}

func (a *API) apps() {
	app := func(method, pattern string, h func(c *Ctx, x *core.App) error) {
		a.handle(method, pattern, func(c *Ctx) error {
			v := c.Viewer()
			if v.App == nil || v.Token != nil || v.App.Kind != core.AppInstallable {
				return core.Bad(401, "A JSON web token could not be decoded")
			}
			return h(c, v.App)
		})
	}
	app("GET", "/app", func(c *Ctx, x *core.App) error { return c.OK(c.r().App(x)) })
	a.handle("GET", "/apps/{app_slug}", func(c *Ctx) error {
		x, err := c.S.AppBySlug(c.Ctx, c.P["app_slug"])
		if err != nil || x.Kind != core.AppInstallable {
			return core.ErrNotFound
		}
		return c.OK(c.r().App(x))
	})
	app("GET", "/app/installations", func(c *Ctx, x *core.App) error {
		l, err := db.Many[core.Installation](c.Ctx, c.S.DB, "WHERE t.app_id=? ORDER BY t.id", x.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(i *core.Installation) any { return c.r().Installation(x, i) })
	})
	app("GET", "/app/installation-requests", func(c *Ctx, x *core.App) error { return c.OK([]any{}) })
	inst := func(method, path string, h func(c *Ctx, x *core.App, i *core.Installation) error) {
		app(method, "/app/installations/{installation_id}"+path, func(c *Ctx, x *core.App) error {
			i, err := db.ByID[core.Installation](c.Ctx, c.S.DB, c.Int("installation_id"))
			if err != nil || i.AppID != x.ID {
				return core.ErrNotFound
			}
			return h(c, x, i)
		})
	}
	inst("GET", "", func(c *Ctx, x *core.App, i *core.Installation) error { return c.OK(c.r().Installation(x, i)) })
	inst("DELETE", "", func(c *Ctx, x *core.App, i *core.Installation) error {
		if err := c.S.Uninstall(c.Ctx, i); err != nil {
			return err
		}
		return c.None()
	})
	for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
		inst(m, "/suspended", func(c *Ctx, x *core.App, i *core.Installation) error {
			i.SuspendedAt = 0
			if on {
				i.SuspendedAt = db.Now()
			}
			if err := db.Save(c.Ctx, c.S.DB, i, "suspended_at"); err != nil {
				return err
			}
			return c.None()
		})
	}
	inst("POST", "/access_tokens", func(c *Ctx, x *core.App, i *core.Installation) error {
		var b struct {
			Repos       []string
			IDs         []int64 `json:"repository_ids"`
			Permissions map[string]string
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		o := c.S.UserByID(c.Ctx, i.OwnerID)
		ids := b.IDs
		for _, n := range b.Repos {
			r, err := c.S.FindRepo(c.Ctx, o.Login, n)
			if err != nil {
				return core.Bad(422, "There is at least one repository that does not exist or is not accessible to the parent installation.")
			}
			ids = append(ids, r.ID)
		}
		s, t, err := c.S.InstallToken(c.Ctx, i, ids, b.Permissions)
		if err != nil {
			return err
		}
		m := M{"token": s, "expires_at": core.ISO(t.ExpiresAt), "permissions": t.Permissions.V, "repository_selection": map[bool]string{true: "all", false: "selected"}[t.Repos.V == nil]}
		if t.Repos.V != nil {
			rs := []any{}
			for _, id := range t.Repos.V {
				if r, err := c.S.RepoByID(c.Ctx, id); err == nil {
					rs = append(rs, c.r().Repo(r))
				}
			}
			m["repositories"] = rs
		}
		return c.JSON(201, m)
	})
	where := func(pattern string, owner func(c *Ctx) (*core.User, *core.Repo, error)) {
		app("GET", pattern, func(c *Ctx, x *core.App) error {
			o, r, err := owner(c)
			if err != nil {
				return err
			}
			i, err := db.One[core.Installation](c.Ctx, c.S.DB, "WHERE t.app_id=? AND t.owner_id=?", x.ID, o.ID)
			if err != nil {
				return core.ErrNotFound
			}
			if r != nil {
				if l := c.S.InstallRepos(c.Ctx, i); l != nil && !slices.Contains(l, r.ID) {
					return core.ErrNotFound
				}
			}
			return c.OK(c.r().Installation(x, i))
		})
	}
	where("/repos/{owner}/{repo}/installation", func(c *Ctx) (*core.User, *core.Repo, error) {
		r, err := c.S.FindRepo(c.Ctx, c.P["owner"], c.P["repo"])
		if err != nil {
			return nil, nil, err
		}
		return r.Owner, r, nil
	})
	where("/orgs/{org}/installation", func(c *Ctx) (*core.User, *core.Repo, error) {
		o, err := c.S.Org(c.Ctx, c.P["org"])
		return o, nil, err
	})
	where("/users/{username}/installation", func(c *Ctx) (*core.User, *core.Repo, error) {
		o, err := c.S.UserByLogin(c.Ctx, c.P["username"])
		return o, nil, err
	})
	reposOf := func(c *Ctx, i *core.Installation) error {
		page, per := c.Page()
		f := core.RepoFilter{Owner: i.OwnerID, Page: page, Per: per}
		if l := c.S.InstallRepos(c.Ctx, i); l != nil {
			f.Where, f.Args = "t.id IN (?)", []any{l}
		}
		l, n, err := c.S.Repos(c.Ctx, f)
		if err != nil {
			return err
		}
		c.link(page, per, n)
		return c.OK(M{"total_count": n, "repository_selection": map[bool]string{true: "all", false: "selected"}[i.AllRepos], "repositories": list(l, func(r *core.Repo) any { return c.r().Repo(r) })})
	}
	a.handle("GET", "/installation/repositories", func(c *Ctx) error {
		if c.Viewer().Install == nil {
			return core.Forbid("You must authenticate with an installation access token in order to list repositories for an installation.")
		}
		return reposOf(c, c.Viewer().Install)
	})
	a.handle("DELETE", "/installation/token", func(c *Ctx) error {
		v := c.Viewer()
		if v.Install == nil {
			return core.Forbid("You must authenticate with an installation access token.")
		}
		c.S.DB.Exec(c.Ctx, "DELETE FROM tokens WHERE id=?", v.Token.ID)
		return c.None()
	})
	mine := func(c *Ctx, l []*core.Installation) error {
		return Counted(c, "installations", l, func(i *core.Installation) any {
			x, err := db.ByID[core.App](c.Ctx, c.S.DB, i.AppID)
			if err != nil {
				return nil
			}
			return c.r().Installation(x, i)
		})
	}
	a.me("GET", "/user/installations", "", "", func(c *Ctx, u *core.User) error {
		l, err := db.Many[core.Installation](c.Ctx, c.S.DB, "WHERE (t.owner_id=? OR t.owner_id IN (SELECT org_id FROM org_members WHERE user_id=? AND state='active')) ORDER BY t.id", u.ID, u.ID)
		if err != nil {
			return err
		}
		if x := c.Viewer().App; x != nil {
			l = slices.DeleteFunc(l, func(i *core.Installation) bool { return i.AppID != x.ID })
		}
		return mine(c, l)
	})
	if a.S.Cfg.Components.Orgs {
		a.org("GET", "/installations", "admin", func(c *Ctx, o *core.User) error {
			l, err := db.Many[core.Installation](c.Ctx, c.S.DB, "WHERE t.owner_id=? ORDER BY t.id", o.ID)
			if err != nil {
				return err
			}
			return mine(c, l)
		})
	}
	own := func(method, path string, h func(c *Ctx, i *core.Installation) error) {
		a.me(method, "/user/installations/{installation_id}/repositories"+path, map[bool]string{true: "", false: "repo"}[method == "GET"], "", func(c *Ctx, u *core.User) error {
			i, err := db.ByID[core.Installation](c.Ctx, c.S.DB, c.Int("installation_id"))
			if err != nil || i.OwnerID != u.ID && !c.S.IsMember(c.Ctx, i.OwnerID, u.ID) {
				return core.ErrNotFound
			}
			return h(c, i)
		})
	}
	own("GET", "", reposOf)
	for m, on := range map[string]bool{"PUT": true, "DELETE": false} {
		own(m, "/{repository_id}", func(c *Ctx, i *core.Installation) error {
			r, err := c.S.RepoByID(c.Ctx, c.Int("repository_id"))
			if err != nil || r.OwnerID != i.OwnerID {
				return core.ErrNotFound
			}
			if err := c.S.Need(c.Ctx, r, core.Admin, "administration"); err != nil {
				return err
			}
			if i.AllRepos {
				return core.Forbid("This installation reaches all repositories.")
			}
			if on {
				_, err = c.S.DB.Exec(c.Ctx, "INSERT INTO installation_repos (installation_id,repo_id) VALUES (?,?) ON CONFLICT DO NOTHING", i.ID, r.ID)
			} else {
				_, err = c.S.DB.Exec(c.Ctx, "DELETE FROM installation_repos WHERE installation_id=? AND repo_id=?", i.ID, r.ID)
				c.S.DB.Exec(c.Ctx, "DELETE FROM tokens WHERE installation_id=?", i.ID)
			}
			if err != nil {
				return err
			}
			return c.None()
		})
	}
	a.handle("POST", "/app-manifests/{code}/conversions", func(c *Ctx) error {
		m := M{}
		if json.Unmarshal([]byte(c.S.Take(c.Ctx, "manifest:"+c.P["code"])), &m) != nil {
			return core.ErrNotFound
		}
		id, _ := m["app"].(float64)
		x, err := db.ByID[core.App](c.Ctx, c.S.DB, int64(id))
		if err != nil {
			return core.ErrNotFound
		}
		out := c.r().App(x)
		out["client_secret"], out["webhook_secret"], out["pem"] = m["secret"], m["webhook_secret"], m["pem"]
		return c.JSON(201, out)
	})

	// Tokens of an OAuth app, asked for with its client ID and secret.
	tok := func(method, path string, h func(c *Ctx, x *core.App, t *core.Token, s string) error) {
		a.handle(method, "/applications/{client_id}"+path, func(c *Ctx) error {
			v := c.Viewer()
			if v.App == nil || v.User != nil || v.Token != nil || v.App.ClientID != c.P["client_id"] {
				return core.ErrNotFound
			}
			var b struct {
				Token string `json:"access_token"`
			}
			if err := c.Decode(&b); err != nil {
				return err
			}
			t, err := db.One[core.Token](c.Ctx, c.S.DB, "WHERE t.hash=? AND t.app_id=?", core.HashToken(b.Token), v.App.ID)
			if err != nil {
				return core.ErrNotFound
			}
			return h(c, v.App, t, b.Token)
		})
	}
	show := func(c *Ctx, x *core.App, t *core.Token, s string) error {
		return c.OK(M{"id": t.ID, "url": c.r().API("/authorizations/%d", t.ID), "scopes": strs(t.Scopes.V), "token": s, "token_last_eight": t.LastEight, "hashed_token": t.Hash, "app": M{"client_id": x.ClientID, "name": x.Name, "url": pick(x.Website, c.S.Cfg.Instance.URL)}, "note": nil, "note_url": nil, "created_at": core.ISO(t.CreatedAt), "updated_at": core.ISO(max(t.UsedAt, t.CreatedAt)), "expires_at": nil, "fingerprint": nil, "user": c.r().UserID(t.UserID)})
	}
	tok("POST", "/token", show)
	tok("PATCH", "/token", func(c *Ctx, x *core.App, t *core.Token, s string) error {
		n := &core.Token{Kind: t.Kind, UserID: t.UserID, AppID: t.AppID, Name: t.Name, Scopes: t.Scopes, Permissions: t.Permissions, Repos: t.Repos, OwnerID: t.OwnerID}
		fresh, err := c.S.IssueToken(c.Ctx, n)
		if err != nil {
			return err
		}
		c.S.DB.Exec(c.Ctx, "DELETE FROM tokens WHERE id=?", t.ID)
		return show(c, x, n, fresh)
	})
	tok("DELETE", "/token", func(c *Ctx, x *core.App, t *core.Token, s string) error {
		c.S.DB.Exec(c.Ctx, "DELETE FROM tokens WHERE id=?", t.ID)
		return c.None()
	})
	tok("DELETE", "/grant", func(c *Ctx, x *core.App, t *core.Token, s string) error {
		c.S.DB.Exec(c.Ctx, "DELETE FROM tokens WHERE app_id=? AND user_id=?", x.ID, t.UserID)
		c.S.DB.Exec(c.Ctx, "DELETE FROM grants WHERE app_id=? AND user_id=?", x.ID, t.UserID)
		return c.None()
	})
}

var _ = base64.StdEncoding
