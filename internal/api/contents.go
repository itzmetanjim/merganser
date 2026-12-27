package api

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
	"github.com/itzmetanjim/merganser/internal/oid"
)

func (c *Ctx) commit(r *core.Repo, rev string) (*git.Commit, error) {
	id, err := c.S.Resolve(c.Ctx, r, rev)
	if err != nil {
		if oid.IsHex(rev) && len(rev) == r.Format.HexLen() {
			return nil, core.Bad(422, "No commit found for SHA: %s", rev)
		}
		return nil, core.Bad(422, "No commit found for the ref %s", rev)
	}
	return c.S.Git(r).Commit(id)
}

func empty(c *Ctx, r *core.Repo) error {
	if c.S.Git(r).IsEmpty(c.Ctx) {
		return core.Bad(409, "Git Repository is empty.")
	}
	return nil
}

type personBody struct{ Name, Email, Date string }

func (p *personBody) person() *git.Person {
	if p == nil || p.Name == "" && p.Email == "" {
		return nil
	}
	g := &git.Person{Name: p.Name, Email: p.Email, When: time.Now()}
	if t, err := time.Parse(time.RFC3339, p.Date); err == nil {
		g.When = t
	}
	return g
}

func (a *API) contents() {
	// Branches.
	branch := func(c *Ctx, r *core.Repo, b *git.Ref) M {
		return M{"name": b.Short(), "commit": M{"sha": b.ID, "url": c.r().API("/repos/%s/commits/%s", r.Full(), b.ID)}, "protected": c.S.Protected(c.Ctx, r, b.Short()),
			"protection": M{"enabled": c.S.Protected(c.Ctx, r, b.Short()), "required_status_checks": M{"enforcement_level": "off", "contexts": []any{}, "checks": []any{}}}, "protection_url": c.r().API("/repos/%s/branches/%s/protection", r.Full(), esc(b.Short()))}
	}
	a.repo("GET", "/branches", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Git(r).Branches(c.Ctx)
		if err != nil {
			return err
		}
		slices.SortFunc(l, func(x, y *git.Ref) int { return strings.Compare(x.Name, y.Name) })
		if p := c.Q("protected"); p != "" {
			l = slices.DeleteFunc(l, func(b *git.Ref) bool { return c.S.Protected(c.Ctx, r, b.Short()) != (p == "true") })
		}
		return List(c, l, func(b *git.Ref) any { return branch(c, r, b) })
	})
	a.repo("GET", "/branches/{branch*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		id, err := c.S.Git(r).Branch(c.P["branch"])
		if err != nil {
			return core.Bad(404, "Branch not found")
		}
		m := branch(c, r, &git.Ref{Name: "refs/heads/" + c.P["branch"], ID: id})
		cm, err := c.S.Git(r).Commit(id)
		if err != nil {
			return err
		}
		m["commit"] = c.r().Commit(r, cm)
		m["_links"] = M{"self": c.self(), "html": c.r().Web("/%s/tree/%s", r.Full(), esc(c.P["branch"]))}
		return c.OK(m)
	})
	a.repo("POST", "/branches/{branch*}/rename", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Name string `json:"new_name"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.RenameBranch(c.Ctx, r, c.P["branch"], b.Name); err != nil {
			return err
		}
		id, err := c.S.Git(r).Branch(b.Name)
		if err != nil {
			return err
		}
		return c.JSON(201, branch(c, r, &git.Ref{Name: "refs/heads/" + b.Name, ID: id}))
	})
	a.protection()
	a.repo("GET", "/tags", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		l, err := c.S.Git(r).Tags(c.Ctx)
		if err != nil {
			return err
		}
		return List(c, l, func(t *git.Ref) any {
			x := c.r()
			id := pick(t.Commit, t.ID)
			return M{"name": t.Short(), "zipball_url": x.API("/repos/%s/zipball/refs/tags/%s", r.Full(), esc(t.Short())), "tarball_url": x.API("/repos/%s/tarball/refs/tags/%s", r.Full(), esc(t.Short())), "commit": M{"sha": id, "url": x.API("/repos/%s/commits/%s", r.Full(), id)}, "node_id": node.Of("REF", strconv.FormatInt(r.ID, 10), t.Name)}
		})
	})

	// History.
	a.repo("GET", "/commits", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		if err := empty(c, r); err != nil {
			return err
		}
		page, per := c.Page()
		id, err := c.S.Resolve(c.Ctx, r, pick(c.Q("sha"), r.Branch))
		if err != nil {
			return core.ErrNotFound
		}
		o := git.LogOptions{Rev: id, Path: c.Q("path"), Skip: (page - 1) * per, Limit: per + 1}
		if s := c.Q("author"); s != "" {
			o.Author = c.address(s)
		}
		if s := c.Q("committer"); s != "" {
			o.Committer = c.address(s)
		}
		if t := core.ParseTime(c.Q("since")); t > 0 {
			o.Since = time.Unix(t, 0)
		}
		if t := core.ParseTime(c.Q("until")); t > 0 {
			o.Until = time.Unix(t, 0)
		}
		l, err := c.S.Git(r).Log(c.Ctx, o)
		if err != nil {
			return err
		}
		more, last := len(l) > per, 0
		if more {
			l = l[:per]
			o.Skip, o.Limit = 0, 0
			if n, err := c.S.Git(r).Count(c.Ctx, o); err == nil {
				last = (n + per - 1) / per
			}
		}
		c.links(page, more, last)
		return c.OK(list(l, func(x *git.Commit) any { return c.r().Commit(r, x) }))
	})
	a.repo("GET", "/commits/{ref*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		if err := empty(c, r); err != nil {
			return err
		}
		cm, err := c.commit(r, c.P["ref"])
		if err != nil {
			return err
		}
		g := c.S.Git(r)
		switch {
		case c.Accepts("sha"):
			return c.send(200, "application/vnd.github.sha; charset=utf-8", []byte(cm.ID))
		case c.Accepts("diff"):
			b, err := g.DiffText(c.Ctx, cm.Parent(), cm.ID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.diff; charset=utf-8", b)
		case c.Accepts("patch"):
			b, err := g.Patches(c.Ctx, cm.Parent(), cm.ID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.patch; charset=utf-8", b)
		}
		fs, err := g.Diff(c.Ctx, cm.Parent(), cm.ID, git.DiffOptions{MaxFiles: 3000, MaxLines: c.S.Cfg.Limits.DiffLines})
		if err != nil {
			return err
		}
		add, del := git.Stat(fs)
		m := c.r().Commit(r, cm)
		m["stats"] = M{"total": add + del, "additions": add, "deletions": del}
		page, per := c.Page()
		if c.Q("per_page") == "" {
			per = 300
		}
		lo := min(len(fs), (page-1)*per)
		if hi := min(len(fs), lo+per); hi < len(fs) || page > 1 {
			c.link(page, per, len(fs))
			fs = fs[lo:hi]
		}
		m["files"] = list(fs, func(f *git.FileDiff) any { return c.r().File(r, f, cm.ID) })
		return c.OK(m)
	})
	a.repo("GET", "/commits/{commit_sha}/branches-where-head", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["commit_sha"])
		if err != nil {
			return err
		}
		l, err := c.S.Git(r).Branches(c.Ctx)
		if err != nil {
			return err
		}
		out := []any{}
		for _, b := range l {
			if b.ID == cm.ID {
				m := branch(c, r, b)
				delete(m, "protection")
				delete(m, "protection_url")
				out = append(out, m)
			}
		}
		return c.OK(out)
	})
	a.repo("GET", "/commits/{commit_sha}/pulls", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["commit_sha"])
		if err != nil {
			return err
		}
		l, err := c.S.PullsWith(c.Ctx, r, cm.ID)
		if err != nil {
			return err
		}
		return List(c, l, func(p *core.Pull) any { return c.r().Pull(r, p) })
	})
	cc := func(c *Ctx, r *core.Repo, l []*core.Comment) error {
		ids := []int64{}
		for _, x := range l {
			ids = append(ids, x.ID)
		}
		rc, _ := c.S.ReactionCounts(c.Ctx, "comment", ids...)
		return List(c, l, func(x *core.Comment) any { return c.r().CommitComment(r, x, rc[x.ID]) })
	}
	a.repo("GET", "/comments", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		l, err := db.Many[core.Comment](c.Ctx, c.S.DB, "WHERE t.kind='commit' AND t.repo_id=? ORDER BY t.id", r.ID)
		if err != nil {
			return err
		}
		return cc(c, r, l)
	})
	a.repo("GET", "/commits/{commit_sha}/comments", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		cm, err := c.commit(r, c.P["commit_sha"])
		if err != nil {
			return err
		}
		l, err := db.Many[core.Comment](c.Ctx, c.S.DB, "WHERE t.kind='commit' AND t.repo_id=? AND t.commit_id=? ORDER BY t.id", r.ID, cm.ID)
		if err != nil {
			return err
		}
		return cc(c, r, l)
	})
	a.repo("POST", "/commits/{commit_sha}/comments", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Body, Path string
			Line       int64
			Position   int64
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		x, err := c.S.AddCommitComment(c.Ctx, r, c.P["commit_sha"], b.Body, b.Path, max(b.Line, b.Position))
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().CommitComment(r, x, nil))
	})
	one := func(c *Ctx, r *core.Repo) (*core.Comment, error) {
		x, xr, err := c.S.CommentByID(c.Ctx, c.Int("comment_id"), core.OnCommit)
		if err != nil || xr.ID != r.ID {
			return nil, core.ErrNotFound
		}
		return x, nil
	}
	a.repo("GET", "/comments/{comment_id}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		x, err := one(c, r)
		if err != nil {
			return err
		}
		rc, _ := c.S.ReactionCounts(c.Ctx, "comment", x.ID)
		return c.OK(c.r().CommitComment(r, x, rc[x.ID]))
	})
	a.repo("PATCH", "/comments/{comment_id}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		x, err := one(c, r)
		if err != nil {
			return err
		}
		var b struct{ Body string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		if err := c.S.EditComment(c.Ctx, r, x, b.Body); err != nil {
			return err
		}
		return c.OK(c.r().CommitComment(r, x, nil))
	})
	a.repo("DELETE", "/comments/{comment_id}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		x, err := one(c, r)
		if err != nil {
			return err
		}
		if err := c.S.DeleteComment(c.Ctx, r, x); err != nil {
			return err
		}
		return c.None()
	})

	a.repo("GET", "/compare/{basehead*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		x, err := c.S.Compare(c.Ctx, r, c.P["basehead"])
		if err != nil {
			return err
		}
		defer x.Close()
		switch {
		case c.Accepts("diff"):
			b, err := x.Git.DiffText(c.Ctx, x.From(), x.HeadID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.diff; charset=utf-8", b)
		case c.Accepts("patch"):
			b, err := x.Git.Patches(c.Ctx, x.From(), x.HeadID)
			if err != nil {
				return err
			}
			return c.send(200, "application/vnd.github.patch; charset=utf-8", b)
		}
		if x.MergeBase == "" {
			return core.Bad(404, "No common ancestor between %s and %s.", x.BaseRef, x.HeadRef)
		}
		page, per := c.Page()
		if c.Q("per_page") == "" {
			per = 250
		}
		cs, err := x.Git.Log(c.Ctx, git.LogOptions{Rev: x.HeadID, Not: []string{x.BaseID}, Skip: max(0, x.Ahead-page*per), Limit: min(per, max(0, x.Ahead-(page-1)*per)), Reverse: true, Topo: true})
		if x.Ahead <= (page-1)*per {
			cs, err = nil, nil
		}
		if err != nil {
			return err
		}
		if c.Q("page") != "" || c.Q("per_page") != "" {
			c.link(page, per, x.Ahead)
		}
		fs, err := x.Git.Diff(c.Ctx, x.From(), x.HeadID, git.DiffOptions{MaxFiles: 300, MaxLines: c.S.Cfg.Limits.DiffLines})
		if err != nil {
			return err
		}
		get := func(id string) any {
			cm, err := x.Git.Commit(id)
			if err != nil {
				return nil
			}
			return c.r().Commit(r, cm)
		}
		st := "identical"
		switch {
		case x.Ahead > 0 && x.Behind > 0:
			st = "diverged"
		case x.Ahead > 0:
			st = "ahead"
		case x.Behind > 0:
			st = "behind"
		}
		y := c.r()
		web := y.Web("/%s/compare/%s...%s", r.Full(), esc(x.BaseRef), esc(x.HeadRef))
		return c.OK(M{"url": c.self(), "html_url": web, "permalink_url": y.Web("/%s/compare/%s:%s...%s:%s", r.Full(), x.Base.Owner.Login, x.BaseID[:12], x.Head.Owner.Login, x.HeadID[:12]), "diff_url": web + ".diff", "patch_url": web + ".patch", "base_commit": get(x.BaseID), "merge_base_commit": get(x.MergeBase),
			"status": st, "ahead_by": x.Ahead, "behind_by": x.Behind, "total_commits": x.Ahead, "commits": list(cs, func(cm *git.Commit) any { return y.Commit(x.Head, cm) }), "files": list(fs, func(f *git.FileDiff) any { return y.File(x.Head, f, x.HeadID) })})
	})
	a.repo("POST", "/merges", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Base, Head string
			Message    string `json:"commit_message"`
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		id, err := c.S.MergeBranch(c.Ctx, r, b.Base, b.Head, b.Message)
		if err != nil {
			return err
		}
		if id == "" {
			return c.None()
		}
		cm, err := c.S.Git(r).Commit(id)
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().Commit(r, cm))
	})

	// Files.
	a.repo("GET", "/contents", core.Read, "contents", (*Ctx).getContents)
	a.repo("GET", "/contents/", core.Read, "contents", (*Ctx).getContents)
	a.repo("GET", "/contents/{path*}", core.Read, "contents", (*Ctx).getContents)
	put := func(c *Ctx, r *core.Repo) error {
		var b struct {
			Message, Content, Sha, Branch string
			Committer, Author             *personBody
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		p, err := git.CleanPath(c.P["path"])
		if err != nil || p == "" {
			return core.Bad(422, "path contains a malformed path component")
		}
		if b.Message == "" {
			return core.Bad(422, "Invalid request.\n\n\"message\" wasn't supplied.")
		}
		g := c.S.Git(r)
		br := pick(b.Branch, r.Branch)
		rev, _ := g.Branch(br)
		was, _ := g.Entry(c.Ctx, rev, p)
		if rev == "" {
			was = nil
		}
		ch := git.Change{Path: p}
		code := 200
		if c.R.Method == "DELETE" {
			if was == nil {
				return core.ErrNotFound
			}
			if b.Sha == "" {
				return core.Bad(422, "Invalid request.\n\n\"sha\" wasn't supplied.")
			}
			ch.Delete = true
		} else {
			data, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(b.Content))
			if err != nil {
				return core.Bad(422, "content is not valid Base64")
			}
			if ch.Data = data; data == nil {
				ch.Data = []byte{}
			}
			if was == nil {
				code = 201
			} else if b.Sha == "" {
				return core.Bad(422, "Invalid request.\n\n\"sha\" wasn't supplied.")
			}
		}
		if was != nil && was.ID != b.Sha {
			return core.Bad(409, "%s does not match %s", p, b.Sha)
		}
		au, co := b.Author.person(), b.Committer.person()
		if au == nil {
			au = co
		}
		id, err := c.S.CommitFiles(c.Ctx, r, core.FileCommit{Branch: br, Message: b.Message, Changes: []git.Change{ch}, Author: au, Committer: co})
		if err != nil {
			return err
		}
		cm, err := g.Commit(id)
		if err != nil {
			return err
		}
		out := M{"content": nil, "commit": c.r().GitCommit(r, cm)}
		if !ch.Delete {
			e, err := g.Entry(c.Ctx, id, p)
			if err != nil {
				return err
			}
			out["content"] = c.entry(r, e, br)
		}
		return c.JSON(code, out)
	}
	a.repo("PUT", "/contents/{path*}", core.Read, "contents", put)
	a.repo("DELETE", "/contents/{path*}", core.Read, "contents", put)
	readme := func(c *Ctx, r *core.Repo) error {
		id, err := c.S.Resolve(c.Ctx, r, pick(c.Q("ref"), r.Branch))
		if err != nil {
			return core.ErrNotFound
		}
		e := c.S.Readme(c.Ctx, r, id, strings.Trim(c.P["dir"], "/"))
		if e == nil {
			return core.ErrNotFound
		}
		return c.file(r, e, pick(c.Q("ref"), r.Branch))
	}
	a.repo("GET", "/readme", core.Read, "contents", readme)
	a.repo("GET", "/readme/{dir*}", core.Read, "contents", readme)
	a.repo("GET", "/license", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		ref := pick(c.Q("ref"), r.Branch)
		id, err := c.S.Resolve(c.Ctx, r, ref)
		if err != nil {
			return core.ErrNotFound
		}
		e := c.S.LicenseFile(c.Ctx, r, id)
		if e == nil {
			return core.ErrNotFound
		}
		o, err := c.S.Git(r).Read(e.ID)
		if err != nil {
			return err
		}
		if c.Accepts("raw") {
			return c.send(200, "application/vnd.github.raw; charset=utf-8", o.Data)
		}
		m := c.entry(r, e, ref)
		m["content"], m["encoding"], m["license"] = wrap64(o.Data), "base64", c.r().License(pick(core.DetectLicense(string(o.Data)), "other"))
		return c.OK(m)
	})
	for _, f := range []string{"tarball", "zipball"} {
		h := func(c *Ctx, r *core.Repo) error {
			ext := map[string]string{"tarball": "tar.gz", "zipball": "zip"}[f]
			c.W.Header().Set("Location", c.r().Web("/%s/archive/%s.%s", r.Full(), esc(pick(c.P["ref"], r.Branch)), ext)+c.archiveCode(r))
			c.W.WriteHeader(302)
			return nil
		}
		a.repo("GET", "/"+f, core.Read, "contents", h)
		a.repo("GET", "/"+f+"/{ref*}", core.Read, "contents", h)
	}

	// The object database.
	a.repo("GET", "/git/blobs/{file_sha}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		o, err := c.S.Git(r).Read(c.P["file_sha"])
		if err != nil || o.Type != "blob" || !oid.IsHex(c.P["file_sha"]) {
			return core.ErrNotFound
		}
		if c.Accepts("raw") {
			return c.send(200, "application/vnd.github.raw; charset=utf-8", o.Data)
		}
		return c.OK(M{"sha": o.ID, "node_id": node.Of("B", strconv.FormatInt(r.ID, 10), o.ID), "size": o.Size, "url": c.self(), "content": wrap64(o.Data), "encoding": "base64"})
	})
	a.repo("POST", "/git/blobs", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct{ Content, Encoding string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		data := []byte(b.Content)
		if b.Encoding == "base64" {
			var err error
			if data, err = base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "").Replace(b.Content)); err != nil {
				return core.Bad(422, "content is not valid Base64")
			}
		}
		id, err := c.S.Git(r).WriteBlob(c.Ctx, data)
		if err != nil {
			return err
		}
		return c.JSON(201, M{"sha": id, "url": c.self() + "/" + id})
	})
	a.repo("GET", "/git/trees/{tree_sha*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		if err := empty(c, r); err != nil {
			return err
		}
		g := c.S.Git(r)
		rev := c.P["tree_sha"]
		id, err := c.S.Resolve(c.Ctx, r, rev)
		if err != nil {
			id = rev
		}
		o, err := g.Stat(id + "^{tree}")
		if err != nil || strings.HasPrefix(id, "-") {
			return core.ErrNotFound
		}
		rec := c.Q("recursive")
		es, err := g.Tree(c.Ctx, o.ID, "", rec != "" && rec != "0" && rec != "false")
		if err != nil {
			return err
		}
		cut := len(es) > 100000
		es = es[:min(len(es), 100000)]
		return c.OK(M{"sha": o.ID, "url": c.r().API("/repos/%s/git/trees/%s", r.Full(), o.ID), "tree": list(es, func(e *git.Entry) any { return c.treeEntry(r, e) }), "truncated": cut})
	})
	a.repo("POST", "/git/trees", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		m, err := c.Map()
		if err != nil {
			return err
		}
		base, _ := m["base_tree"].(string)
		in, _ := m["tree"].([]any)
		if len(in) == 0 {
			return core.Bad(422, "Invalid tree info")
		}
		var ch []git.Change
		for _, x := range in {
			e, _ := x.(M)
			p, _ := e["path"].(string)
			mode, _ := e["mode"].(string)
			if p, err = git.CleanPath(p); err != nil || p == "" {
				return core.Bad(422, "tree.path contains a malformed path component")
			}
			n := git.Change{Path: p, Mode: mode}
			if s, ok := e["content"].(string); ok {
				n.Data = []byte(s)
			} else if v, ok := e["sha"]; ok && v == nil {
				n.Delete = true
			} else if n.ID, _ = v.(string); !r.Format.Valid(n.ID) {
				return core.Bad(422, "tree.sha %v is not a valid object ID here", v)
			} else if mode != "160000" {
				if _, err := c.S.Git(r).Stat(n.ID); err != nil {
					return core.Bad(422, "tree.sha %s is not a valid blob or tree", n.ID)
				}
			}
			ch = append(ch, n)
		}
		g := c.S.Git(r)
		if base != "" {
			if o, err := g.Stat(base + "^{tree}"); err != nil || !oid.IsHex(base) {
				return core.Bad(404, "base_tree is not a tree here")
			} else {
				base = o.ID
			}
		}
		id, err := g.WriteTree(c.Ctx, base, ch)
		if err != nil {
			return core.Bad(422, "Invalid tree info: %v", err)
		}
		es, err := g.Tree(c.Ctx, id, "", false)
		if err != nil {
			return err
		}
		return c.JSON(201, M{"sha": id, "url": c.self() + "/" + id, "tree": list(es, func(e *git.Entry) any { return c.treeEntry(r, e) }), "truncated": false})
	})
	a.repo("GET", "/git/commits/{commit_sha}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		id := c.S.MapOr(c.Ctx, r, c.P["commit_sha"])
		cm, err := c.S.Git(r).Commit(id)
		if err != nil || !oid.IsHex(id) {
			return core.ErrNotFound
		}
		return c.OK(c.r().GitCommit(r, cm))
	})
	a.repo("POST", "/git/commits", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Message, Tree, Signature string
			Parents                  []string
			Author, Committer        *personBody
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		id, err := c.S.WriteCommit(c.Ctx, r, b.Tree, b.Parents, b.Author.person(), b.Committer.person(), b.Message, b.Signature)
		if err != nil {
			return err
		}
		cm, err := c.S.Git(r).Commit(id)
		if err != nil {
			return err
		}
		return c.JSON(201, c.r().GitCommit(r, cm))
	})
	ref := func(c *Ctx, r *core.Repo, name, id string) M {
		typ := "commit"
		if o, err := c.S.Git(r).Stat(id); err == nil {
			typ = o.Type
		}
		x := c.r()
		return M{"ref": name, "node_id": node.Of("REF", strconv.FormatInt(r.ID, 10), name), "url": x.API("/repos/%s/git/%s", r.Full(), esc(name)), "object": M{"sha": id, "type": typ, "url": x.API("/repos/%s/git/%ss/%s", r.Full(), typ, id)}}
	}
	visible := func(n string) bool {
		return strings.HasPrefix(n, "refs/heads/") || strings.HasPrefix(n, "refs/tags/") || strings.HasPrefix(n, "refs/pull/")
	}
	a.repo("GET", "/git/ref/{ref*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		n := "refs/" + c.P["ref"]
		id, err := c.S.Git(r).RefID(n)
		if err != nil || !visible(n) {
			return core.ErrNotFound
		}
		return c.OK(ref(c, r, n, id))
	})
	match := func(c *Ctx, r *core.Repo) error {
		if err := empty(c, r); err != nil {
			return err
		}
		m, err := c.S.Git(r).RefMap(c.Ctx, "refs/")
		if err != nil {
			return err
		}
		var names []string
		for n := range m {
			if visible(n) && strings.HasPrefix(n, "refs/"+c.P["ref"]) {
				names = append(names, n)
			}
		}
		slices.Sort(names)
		return List(c, names, func(n string) any { return ref(c, r, n, m[n]) })
	}
	a.repo("GET", "/git/matching-refs/{ref*}", core.Read, "contents", match)
	a.repo("GET", "/git/refs", core.Read, "contents", match)
	a.repo("GET", "/git/refs/{ref*}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		if id, err := c.S.Git(r).RefID("refs/" + c.P["ref"]); err == nil && visible("refs/"+c.P["ref"]) {
			return c.OK(ref(c, r, "refs/"+c.P["ref"], id))
		}
		return match(c, r)
	})
	a.repo("POST", "/git/refs", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct{ Ref, Sha string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		g := c.S.Git(r)
		if !strings.HasPrefix(b.Ref, "refs/") || strings.Count(b.Ref, "/") < 2 || !git.ValidRef(b.Ref) || strings.HasPrefix(b.Ref, "refs/pull/") || strings.HasPrefix(b.Ref, "refs/internal/") {
			return core.Bad(422, "Reference name is not valid: it has to start with refs/heads/ or refs/tags/.")
		}
		if _, err := g.RefID(b.Ref); err == nil {
			return core.Bad(422, "Reference already exists")
		}
		o, err := g.Stat(b.Sha)
		if err != nil || !r.Format.Valid(b.Sha) {
			return core.Bad(422, "Object does not exist")
		}
		if strings.HasPrefix(b.Ref, "refs/heads/") && o.Type != "commit" {
			return core.Bad(422, "Reference update failed: a branch has to point at a commit.")
		}
		if err := c.S.MoveRef(c.Ctx, r, b.Ref, g.Zero(), b.Sha, "push"); err != nil {
			return err
		}
		m := ref(c, r, b.Ref, b.Sha)
		c.W.Header().Set("Location", m["url"].(string))
		return c.JSON(201, m)
	})
	a.repo("PATCH", "/git/refs/{ref*}", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Sha   string
			Force bool
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		g, n := c.S.Git(r), "refs/"+c.P["ref"]
		old, err := g.RefID(n)
		if err != nil || !visible(n) || strings.HasPrefix(n, "refs/pull/") {
			return core.Bad(422, "Reference does not exist")
		}
		if _, err := g.Stat(b.Sha); err != nil || !r.Format.Valid(b.Sha) {
			return core.Bad(422, "Object does not exist")
		}
		if !b.Force && !g.IsAncestor(c.Ctx, old, b.Sha) {
			return core.Bad(422, "Update is not a fast forward")
		}
		if err := c.S.MoveRef(c.Ctx, r, n, old, b.Sha, "push"); err != nil {
			return err
		}
		return c.OK(ref(c, r, n, b.Sha))
	})
	a.repo("DELETE", "/git/refs/{ref*}", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		g, n := c.S.Git(r), "refs/"+c.P["ref"]
		old, err := g.RefID(n)
		if err != nil || !visible(n) || strings.HasPrefix(n, "refs/pull/") {
			return core.Bad(422, "Reference does not exist")
		}
		if err := c.S.MoveRef(c.Ctx, r, n, old, g.Zero(), "push"); err != nil {
			return err
		}
		return c.None()
	})
	tag := func(c *Ctx, r *core.Repo, t *git.Tag) M {
		x := c.r()
		return M{"node_id": node.Of("TA", strconv.FormatInt(r.ID, 10), t.ID), "tag": t.Name, "sha": t.ID, "url": x.API("/repos/%s/git/tags/%s", r.Full(), t.ID), "message": t.Message, "tagger": gitUser(t.Tagger), "object": M{"sha": t.Object, "type": t.Type, "url": x.API("/repos/%s/git/%ss/%s", r.Full(), t.Type, t.Object)},
			"verification": x.Verification(c.S.Verify(c.Ctx, t.Signature, t.Signed, t.Tagger.Email), t.Signature, t.Signed)}
	}
	a.repo("GET", "/git/tags/{tag_sha}", core.Read, "contents", func(c *Ctx, r *core.Repo) error {
		t, err := c.S.Git(r).Tag(c.P["tag_sha"])
		if err != nil || !oid.IsHex(c.P["tag_sha"]) {
			return core.ErrNotFound
		}
		return c.OK(tag(c, r, t))
	})
	a.repo("POST", "/git/tags", core.Write, "contents", func(c *Ctx, r *core.Repo) error {
		var b struct {
			Tag, Message, Object, Type string
			Tagger                     *personBody
		}
		if err := c.Decode(&b); err != nil {
			return err
		}
		g := c.S.Git(r)
		o, err := g.Stat(b.Object)
		if err != nil || !r.Format.Valid(b.Object) || o.Type != b.Type || !git.ValidRef("refs/tags/"+b.Tag) {
			return core.Bad(422, "The tag name, the object or its type is not valid.")
		}
		p := b.Tagger.person()
		if p == nil {
			w := c.S.CommitPerson(c.Ctx, c.Viewer().User)
			p = &w
		}
		id, err := g.WriteObject(c.Ctx, "tag", []byte(fmt.Sprintf("object %s\ntype %s\ntag %s\ntagger %s\n\n%s\n", o.ID, o.Type, b.Tag, p.String(), strings.TrimRight(b.Message, "\n"))))
		if err != nil {
			return err
		}
		t, err := g.Tag(id)
		if err != nil {
			return err
		}
		return c.JSON(201, tag(c, r, t))
	})
}

// address turns a login into what git should look for.
func (c *Ctx) address(s string) string {
	if !strings.Contains(s, "@") {
		if u, err := c.S.UserByLogin(c.Ctx, s); err == nil {
			return "<" + c.S.CommitPerson(c.Ctx, u).Email + ">"
		}
	}
	return s
}

// archiveCode lets a program follow the redirect to an archive of a private
// repository without its token.
func (c *Ctx) archiveCode(r *core.Repo) string {
	if !r.Private() {
		return ""
	}
	return "?token=" + url.QueryEscape(c.S.Sign("archive", strconv.FormatInt(r.ID, 10), 5*time.Minute))
}

func (c *Ctx) treeEntry(r *core.Repo, e *git.Entry) any {
	m := M{"path": e.Path, "mode": e.Mode, "type": e.Type, "sha": e.ID}
	if e.Type == "blob" {
		m["size"] = e.Size
	}
	if e.Type != "commit" {
		m["url"] = c.r().API("/repos/%s/git/%ss/%s", r.Full(), e.Type, e.ID)
	}
	return m
}

// wrap64 breaks lines after 60 characters, as clients are used to.
func wrap64(b []byte) string {
	s := base64.StdEncoding.EncodeToString(b)
	var out strings.Builder
	for len(s) > 60 {
		out.WriteString(s[:60] + "\n")
		s = s[60:]
	}
	if s != "" {
		out.WriteString(s + "\n")
	}
	return out.String()
}

func (c *Ctx) entry(r *core.Repo, e *git.Entry, ref string) M {
	x := c.r()
	full := r.Full()
	typ := map[string]string{"tree": "dir", "commit": "submodule"}[e.Type]
	if typ == "" {
		if typ = "file"; e.IsLink() {
			typ = "symlink"
		}
	}
	self := x.API("/repos/%s/contents/%s?ref=%s", full, esc(e.Path), url.QueryEscape(ref))
	kind := map[bool]string{true: "tree", false: "blob"}[e.IsDir()]
	web, gu := x.Web("/%s/%s/%s/%s", full, kind, esc(ref), esc(e.Path)), x.API("/repos/%s/git/%ss/%s", full, kind, e.ID)
	m := M{"type": typ, "size": max(e.Size, 0), "name": path.Base(e.Path), "path": e.Path, "sha": e.ID, "url": self, "git_url": gu, "html_url": web, "download_url": nil, "_links": M{"self": self, "git": gu, "html": web}}
	if typ == "file" || typ == "symlink" {
		d := x.Web("/%s/raw/%s/%s", full, esc(ref), esc(e.Path))
		if r.Private() {
			d += "?token=" + url.QueryEscape(c.S.Sign("raw", fmt.Sprintf("%d:%s", r.ID, e.Path), time.Hour))
		}
		m["download_url"] = d
	}
	if typ == "submodule" {
		m["git_url"], m["html_url"] = nil, nil
		m["_links"] = M{"self": self, "git": nil, "html": nil}
	}
	return m
}

func (c *Ctx) getContents(r *core.Repo) error {
	if c.S.Git(r).IsEmpty(c.Ctx) {
		return core.Bad(404, "This repository is empty.")
	}
	ref := pick(c.Q("ref"), r.Branch)
	id, err := c.S.Resolve(c.Ctx, r, ref)
	if err != nil {
		return core.Bad(404, "No commit found for the ref %s", ref)
	}
	p, err := git.CleanPath(c.P["path"])
	if err != nil {
		return core.ErrNotFound
	}
	g := c.S.Git(r)
	if p != "" {
		e, err := g.Entry(c.Ctx, id, p)
		if err != nil {
			return core.ErrNotFound
		}
		if !e.IsDir() {
			return c.file(r, e, ref)
		}
	}
	es, err := g.Tree(c.Ctx, id, p, false)
	if err != nil {
		return err
	}
	slices.SortStableFunc(es, func(x, y *git.Entry) int { return strings.Compare(x.Path, y.Path) })
	out := list(es, func(e *git.Entry) any {
		m := c.entry(r, e, ref)
		if m["type"] == "submodule" {
			m["type"] = "file" // lists have called them files forever
		}
		return m
	})
	if c.Accepts("object") {
		return c.OK(M{"type": "dir", "size": 0, "name": path.Base("/" + p), "path": p, "sha": id, "url": c.self(), "git_url": nil, "html_url": nil, "download_url": nil, "_links": M{"self": c.self(), "git": nil, "html": nil}, "entries": out})
	}
	return c.OK(out)
}

// file answers with one file in the variant that was asked for.
func (c *Ctx) file(r *core.Repo, e *git.Entry, ref string) error {
	m := c.entry(r, e, ref)
	if e.IsSubmodule() {
		m["submodule_git_url"] = ""
		return c.OK(m)
	}
	o, err := c.S.Git(r).Read(e.ID)
	if err != nil {
		return err
	}
	if c.Accepts("raw") {
		return c.send(200, "application/vnd.github.raw+json; charset=utf-8", o.Data)
	}
	if c.Accepts("html") && c.Markdown != nil {
		return c.send(200, "application/vnd.github.html; charset=utf-8", []byte(c.Markdown(c.Ctx, r, string(o.Data), "file:"+e.Path)))
	}
	if e.IsLink() {
		m["target"] = string(o.Data)
	}
	m["encoding"], m["content"] = "base64", wrap64(o.Data)
	if o.Size > 1<<20 {
		m["encoding"], m["content"] = "none", ""
	}
	return c.OK(m)
}

var _ = http.StatusOK
var _ = bytes.NewReader
