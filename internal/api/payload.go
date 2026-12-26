package api

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// Renderer gives the JSON forms of records to other packages.
func Renderer(ctx context.Context, s *core.Service) Render { return Render{s, ctx} }

// Discussion is a discussion.
func (x Render) Discussion(r *core.Repo, d *core.Discussion) M {
	u := x.API("/repos/%s/discussions/%d", r.Full(), d.Number)
	web := x.Web("/%s/discussions/%d", r.Full(), d.Number)
	m := M{"id": d.ID, "node_id": node.ID("D", d.ID), "number": d.Number, "title": d.Title, "body": d.Body, "user": x.UserID(d.AuthorID), "state": d.State, "state_reason": null(d.Reason), "locked": d.Locked, "active_lock_reason": null(d.LockReason), "comments": d.Comments, "author_association": x.S.Association(x.Ctx, r, d.AuthorID),
		"created_at": core.ISO(d.CreatedAt), "updated_at": core.ISO(d.UpdatedAt), "html_url": web, "repository_url": x.API("/repos/%s", r.Full()), "url": u, "answer_html_url": nil, "answer_chosen_at": nil, "answer_chosen_by": nil, "timeline_url": u + "/timeline"}
	if d.AnswerID != 0 {
		m["answer_html_url"], m["answer_chosen_at"], m["answer_chosen_by"] = web+"#discussioncomment-"+strconv.FormatInt(d.AnswerID, 10), core.ISO(d.AnsweredAt), x.UserID(d.AnsweredBy)
	}
	if c, err := db.ByID[core.Category](x.Ctx, x.S.DB, d.CategoryID); err == nil {
		m["category"] = M{"id": c.ID, "node_id": node.ID("DIC", c.ID), "repository_id": r.ID, "emoji": c.Emoji, "name": c.Name, "description": c.Desc, "created_at": core.ISO(c.CreatedAt), "updated_at": core.ISO(c.UpdatedAt), "slug": c.Slug, "is_answerable": c.Format == "answer"}
	}
	rc, _ := x.S.ReactionCounts(x.Ctx, "discussion", d.ID)
	m["reactions"] = x.Reactions(rc[d.ID], u+"/reactions")
	m["labels"] = list(x.S.DiscussionLabels(x.Ctx, d.ID), func(l *core.Label) any { return x.Label(r, l) })
	return m
}

// Payload is the body of the webhook that tells about an event. Workflows see
// the same thing as their event.
func (x Render) Payload(e *core.Event) M {
	m := M{}
	if e.Action != "" {
		m["action"] = e.Action
	}
	for k, v := range e.Extra {
		if k != "app" {
			m[k] = v
		}
	}
	if e.Package != nil {
		m[e.Name] = x.packageEvent(e.Package, e.PackageVersion)
	}
	r := e.Repo
	if r != nil {
		if r.Owner == nil {
			r.Owner = x.S.UserByID(x.Ctx, r.OwnerID)
		}
		m["repository"] = x.Repo(r)
		if r.Owner.IsOrg() {
			m["organization"] = x.shortOrg(r.Owner)
		}
	}
	if e.Org != nil {
		m["organization"] = x.shortOrg(e.Org)
	}
	if e.Sender != nil {
		m["sender"] = x.User(e.Sender)
	}
	number := int64(0)
	if e.Issue != nil {
		number = e.Issue.Number
	}
	switch {
	case e.Pull != nil && (e.Name == "pull_request" || strings.HasPrefix(e.Name, "pull_request_review")):
		if e.Name == "pull_request" {
			m["number"] = number
			m["pull_request"] = x.FullPull(r, e.Pull)
		} else {
			m["pull_request"] = x.Pull(r, e.Pull)
		}
	case e.Issue != nil && r != nil:
		m["issue"] = x.Issue(r, e.Issue)
	}
	if e.Label != nil {
		m["label"] = x.Label(r, e.Label)
	}
	if e.Milestone != nil {
		m["milestone"] = x.Milestone(r, e.Milestone)
	}
	if e.Comment != nil && r != nil {
		switch e.Name {
		case "pull_request_review_comment":
			c := &Ctx{API: &API{S: x.S}, Ctx: x.Ctx}
			m["comment"] = x.ReviewComment(r, number, e.Comment, nil, c.position(r, e.Comment))
		case "commit_comment":
			m["comment"] = x.CommitComment(r, e.Comment, nil)
		case "discussion_comment":
			c := e.Comment
			m["comment"] = M{"id": c.ID, "node_id": node.ID("DC", c.ID), "html_url": x.Web("/%s/discussions/%d#discussioncomment-%d", r.Full(), e.Discussion.Number, c.ID), "parent_id": or0(c.ReplyTo), "child_comment_count": 0, "repository_url": x.API("/repos/%s", r.Full()), "discussion_id": e.Discussion.ID, "author_association": x.S.Association(x.Ctx, r, c.AuthorID), "user": x.UserID(c.AuthorID), "created_at": core.ISO(c.CreatedAt), "updated_at": core.ISO(c.UpdatedAt), "body": c.Body}
		default:
			m["comment"] = x.Comment(r, number, e.Comment, nil)
		}
	}
	if e.Review != nil && e.Name == "pull_request_review" {
		v := x.Review(r, number, e.Review)
		v["state"] = strings.ToLower(e.Review.State)
		m["review"] = v
	}
	if e.Thread != nil {
		cs, _ := db.Many[core.Comment](x.Ctx, x.S.DB, "WHERE t.thread_id=? ORDER BY t.id", e.Thread.ID)
		m["thread"] = M{"node_id": node.ID("PRRT", e.Thread.ID), "comments": list(cs, func(c *core.Comment) any { return x.ReviewComment(r, number, c, nil, 1) })}
	}
	if e.Release != nil {
		m["release"] = x.Release(r, e.Release)
	}
	if e.Discussion != nil {
		m["discussion"] = x.Discussion(r, e.Discussion)
	}
	if e.CheckRun != nil {
		m["check_run"] = x.CheckRun(r, e.CheckRun)
	}
	if e.CheckSuite != nil && e.Name == "check_suite" {
		m["check_suite"] = x.CheckSuite(r, e.CheckSuite)
	}
	if e.Alert != nil {
		m["alert"] = x.Alert(r, e.Alert)
	}
	if e.Deployment != nil {
		m["deployment"] = x.Deployment(r, e.Deployment)
		if e.DeployStatus != nil {
			m["deployment_status"] = x.DeploymentStatus(r, e.Deployment, e.DeployStatus)
		}
	}
	if e.Team != nil && e.Org != nil {
		m["team"] = x.Team(e.Org, e.Team)
	}
	switch e.Name {
	case "issues", "pull_request":
		if e.User != nil {
			switch {
			case strings.HasPrefix(e.Action, "review_request"):
				m["requested_reviewer"] = x.User(e.User)
			default:
				m["assignee"] = x.User(e.User)
			}
		}
		if e.Team != nil {
			delete(m, "team")
			m["requested_team"] = x.Team(r.Owner, e.Team)
		}
	case "member", "membership":
		if e.User != nil {
			m["member"] = x.User(e.User)
		}
		if e.Name == "membership" {
			m["scope"] = "team"
		}
	case "organization":
		if e.User != nil {
			m["membership"] = M{"url": x.API("/orgs/%s/memberships/%s", e.Org.Login, e.User.Login), "state": "active", "role": "member", "organization_url": x.API("/orgs/%s", e.Org.Login), "user": x.User(e.User)}
		}
	case "fork":
		m["forkee"] = x.FullRepo(e.Fork)
	case "create":
		m["master_branch"], m["description"] = r.Branch, null(r.Desc)
	case "repository_dispatch":
	case "status":
		s := e.Status
		m["id"], m["sha"], m["name"], m["target_url"], m["context"], m["description"], m["state"], m["avatar_url"], m["created_at"], m["updated_at"] = s.ID, s.CommitID, r.Full(), null(s.TargetURL), s.Context, null(s.Desc), s.State, x.AvatarURL(x.S.UserByID(x.Ctx, s.CreatorID)), core.ISO(s.CreatedAt), core.ISO(s.UpdatedAt)
		if c, err := x.S.Git(r).Commit(s.CommitID); err == nil {
			m["commit"] = x.Commit(r, c)
		}
		bs := []any{}
		names, _ := x.S.Git(r).Contains(x.Ctx, s.CommitID, 10)
		for _, b := range names {
			bs = append(bs, M{"name": b, "commit": M{"sha": s.CommitID, "url": x.API("/repos/%s/commits/%s", r.Full(), s.CommitID)}, "protected": x.S.Protected(x.Ctx, r, b)})
		}
		m["branches"] = bs
	case "push":
		maps.Copy(m, x.push(e))
	case "merge_group":
		c := e.Push.Head
		b, _ := e.Extra["base_ref"].(string)
		delete(m, "base_ref")
		m["merge_group"] = M{"head_sha": e.Push.New, "head_ref": e.Push.Ref, "base_sha": e.Push.Old, "base_ref": b, "head_commit": x.HeadCommit(c)}
	}
	return m
}

func or0(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

func (x Render) shortOrg(o *core.User) any { return x.Org(o) }

func (x Render) push(e *core.Event) M {
	r, p := e.Repo, e.Push
	g := x.S.Git(r)
	one := func(c *git.Commit) M {
		m := x.HeadCommit(c)
		m["distinct"], m["url"] = true, x.Web("/%s/commit/%s", r.Full(), c.ID)
		for k, v := range map[string]git.Person{"author": c.Author, "committer": c.Committer} {
			w := M{"name": v.Name, "email": v.Email}
			if u := x.S.UserByEmail(x.Ctx, v.Email); u != nil {
				w["username"] = u.Login
			}
			m[k] = w
		}
		add, del, mod := []string{}, []string{}, []string{}
		from := ""
		if len(c.Parents) > 0 {
			from = c.Parents[0]
		}
		if fs, err := g.Diff(x.Ctx, from, c.ID, git.DiffOptions{MaxFiles: 3000, StatOnly: true}); err == nil {
			for _, f := range fs {
				switch f.Status {
				case "added":
					add = append(add, f.Path())
				case "removed":
					del = append(del, f.Path())
				case "renamed":
					add, del = append(add, f.Path()), append(del, f.Old)
				default:
					mod = append(mod, f.Path())
				}
			}
		}
		m["added"], m["removed"], m["modified"] = add, del, mod
		return m
	}
	cs := []any{}
	for i, c := range p.Commits {
		if i < 2048 {
			cs = append(cs, one(c))
		}
	}
	var head any
	if p.Head != nil {
		head = one(p.Head)
	}
	m := M{"ref": p.Ref, "before": p.Old, "after": p.New, "created": p.Old == g.Zero(), "deleted": p.New == g.Zero(), "forced": p.Forced, "base_ref": nil, "commits": cs, "head_commit": head, "compare": x.Web("/%s/compare/%s...%s", r.Full(), short(p.Old), short(p.New))}
	if e.Sender != nil {
		m["pusher"] = M{"name": e.Sender.Login, "email": x.S.Noreply(e.Sender)}
	}
	rm := x.Repo(r)
	rm["created_at"], rm["pushed_at"], rm["master_branch"], rm["stargazers"] = r.CreatedAt, r.PushedAt, r.Branch, r.Stars
	m["repository"] = rm
	return m
}

func short(id string) string { return id[:min(12, len(id))] }
