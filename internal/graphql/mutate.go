package graphql

import (
	"encoding/base64"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/node"
)

// repoArg finds the repository that an input names, for writing.
func repoArg(e *E, in A, k string) (*core.Repo, error) {
	r, err := want[*core.Repo](e, in.str(k))
	if err == nil && r.Archived {
		return nil, core.Forbid("Repository was archived so is read-only.")
	}
	return r, err
}

func issueArg(e *E, in A, k string) (*core.Repo, *core.Issue, error) {
	i, err := want[*core.Issue](e, in.str(k))
	if err != nil {
		return nil, nil, err
	}
	r := e.repo(i.RepoID)
	if r.Archived {
		return nil, nil, core.Forbid("Repository was archived so is read-only.")
	}
	return r, i, nil
}

func pullArg(e *E, in A, k string) (*core.Repo, *core.Pull, error) {
	p, err := want[*core.Pull](e, in.str(k))
	if err != nil {
		return nil, nil, err
	}
	r := e.repo(p.RepoID)
	if r.Archived {
		return nil, nil, core.Forbid("Repository was archived so is read-only.")
	}
	return r, p, nil
}

func commentArg(e *E, in A, k, kind string) (*comment, error) {
	c, err := want[*comment](e, in.str(k))
	if err == nil && kind != "" && c.c.Kind != kind {
		return nil, missing(in.str(k))
	}
	return c, err
}

// either finds an issue or a pull request, as lockable, labelable and so on.
func either(e *E, id string) (*core.Repo, *core.Issue, any, error) {
	v := e.node(id)
	switch x := v.(type) {
	case *core.Issue:
		return e.repo(x.RepoID), x, x, nil
	case *core.Pull:
		return e.repo(x.RepoID), x.Issue, x, nil
	}
	return nil, nil, nil, missing(id)
}

func logins(e *E, ids []string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		u, err := want[*core.User](e, id)
		if err != nil {
			return nil, err
		}
		out = append(out, u.Login)
	}
	return out, nil
}

func labelNames(e *E, ids []string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		l, err := want[*label](e, id)
		if err != nil {
			return nil, err
		}
		out = append(out, l.l.Name)
	}
	return out, nil
}

func milestoneNumber(e *E, id string) (int64, error) {
	if id == "" {
		return 0, nil
	}
	m, err := want[*milestone](e, id)
	if err != nil {
		return 0, err
	}
	return m.m.Number, nil
}

func typeName(e *E, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	t, err := want[*core.IssueType](e, id)
	if err != nil {
		return "", err
	}
	return t.Name, nil
}

// edgeOf wraps a new record as the edge that some answers have.
func edgeOf(v any) *edge { return &edge{node: v} }

// change applies the parts of an update that issues and pull requests share.
func change(e *E, r *core.Repo, i *core.Issue, in A) error {
	if err := e.S.EditIssue(e.ctx, r, i, in.ptr("title"), in.ptr("body")); err != nil {
		return err
	}
	if in.has("assigneeIds") {
		l, err := logins(e, in.strs("assigneeIds"))
		if err == nil {
			err = e.S.ChangeAssignees(e.ctx, r, i, l, "set")
		}
		if err != nil {
			return err
		}
	}
	if in.has("labelIds") {
		l, err := labelNames(e, in.strs("labelIds"))
		if err == nil {
			err = e.S.ChangeLabels(e.ctx, r, i, l, "set")
		}
		if err != nil {
			return err
		}
	}
	if _, ok := in.m["milestoneId"]; ok {
		n, err := milestoneNumber(e, in.str("milestoneId"))
		if err == nil {
			err = e.S.SetMilestone(e.ctx, r, i, n)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func toProjects(e *E, i *core.Issue, ids []string) error {
	for _, id := range ids {
		p, err := want[*core.Project](e, id)
		if err != nil {
			return err
		}
		if _, err := e.S.AddItem(e.ctx, p, i, "", ""); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	issueMutations()
	pullMutations()
	repoMutations()
	projectMutations()
	discussionMutations()
}

func issueMutations() {
	mut("createIssue", "repositoryId title body assigneeIds milestoneId labelIds projectV2Ids issueTypeId parentIssueId issueTemplate", "issue", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		n := core.NewIssue{Title: in.str("title"), Body: in.str("body")}
		if n.Assignees, err = logins(e, in.strs("assigneeIds")); err != nil {
			return nil, err
		}
		if n.Labels, err = labelNames(e, in.strs("labelIds")); err != nil {
			return nil, err
		}
		if n.Milestone, err = milestoneNumber(e, in.str("milestoneId")); err != nil {
			return nil, err
		}
		if n.Type, err = typeName(e, in.str("issueTypeId")); err != nil {
			return nil, err
		}
		if in.has("parentIssueId") {
			if n.Parent, err = want[*core.Issue](e, in.str("parentIssueId")); err != nil {
				return nil, err
			}
		}
		if t := in.str("issueTemplate"); t != "" && n.Body == "" {
			l, _, _ := e.S.IssueTemplates(e.ctx, r)
			for _, x := range l {
				if x.File == t || x.Name == t {
					n.Body = x.Body
				}
			}
		}
		i, err := e.S.CreateIssue(e.ctx, r, n)
		if err != nil {
			return nil, err
		}
		return F{"issue": i}, toProjects(e, i, in.strs("projectV2Ids"))
	})
	mut("updateIssue", "id title body assigneeIds milestoneId labelIds state issueTypeId", "issue actor", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "id")
		if err != nil {
			return nil, err
		}
		if err := change(e, r, i, in); err != nil {
			return nil, err
		}
		if _, ok := in.m["issueTypeId"]; ok {
			n, err := typeName(e, in.str("issueTypeId"))
			if err == nil {
				err = e.S.SetType(e.ctx, r, i, n)
			}
			if err != nil {
				return nil, err
			}
		}
		if s := strings.ToLower(in.str("state")); s != "" && s != i.State {
			err = e.S.SetState(e.ctx, r, i, s, "")
		}
		return F{"issue": i, "actor": e.viewer()}, err
	})
	mut("closeIssue", "issueId stateReason duplicateIssueId", "issue", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		if err := e.S.SetState(e.ctx, r, i, "closed", strings.ToLower(in.str("stateReason"))); err != nil {
			return nil, err
		}
		if in.has("duplicateIssueId") {
			_, d, err := issueArg(e, in, "duplicateIssueId")
			if err != nil {
				return nil, err
			}
			if err := e.S.Link(e.ctx, "duplicate_of", i, d, true); err != nil {
				return nil, err
			}
		}
		return F{"issue": i}, nil
	})
	mut("reopenIssue", "issueId", "issue", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		return F{"issue": i}, e.S.SetState(e.ctx, r, i, "open", "")
	})
	mut("deleteIssue", "issueId", "repository", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		return F{"repository": r}, e.S.DeleteIssue(e.ctx, r, i)
	})
	mut("transferIssue", "issueId repositoryId createLabelsIfMissing", "issue", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		to, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		if err := e.S.TransferIssue(e.ctx, r, i, to); err != nil {
			return nil, err
		}
		x, err := db.ByID[core.Issue](e.ctx, e.S.DB, i.ID)
		return F{"issue": x}, err
	})
	pin := func(name, out string, on bool) {
		mut(name, "issueId", out, func(e *E, in A) (F, error) {
			r, i, err := issueArg(e, in, "issueId")
			if err != nil {
				return nil, err
			}
			return F{"issue": i, "id": in.str("issueId")}, e.S.PinIssue(e.ctx, r, i, on)
		})
	}
	pin("pinIssue", "issue", true)
	pin("unpinIssue", "issue id", false)
	lock := func(name, inputs, key string, on bool) {
		mut(name, inputs, key+" actor", func(e *E, in A) (F, error) {
			id := in.str("lockableId")
			if d, ok := e.node(id).(*discussion); ok {
				return F{key: d, "actor": e.viewer()}, e.S.SetDiscussion(e.ctx, d.r, d.d, map[bool]string{true: "lock", false: "unlock"}[on], lockReason(in.str("lockReason")))
			}
			r, i, v, err := either(e, id)
			if err != nil {
				return nil, err
			}
			return F{key: v, "actor": e.viewer()}, e.S.LockIssue(e.ctx, r, i, on, lockReason(in.str("lockReason")))
		})
	}
	lock("lockLockable", "lockableId lockReason", "lockedRecord", true)
	lock("unlockLockable", "lockableId", "unlockedRecord", false)
	mut("addComment", "subjectId body", "commentEdge subject", func(e *E, in A) (F, error) {
		r, i, v, err := either(e, in.str("subjectId"))
		if err != nil {
			return nil, err
		}
		c, err := e.S.AddComment(e.ctx, r, i, in.str("body"))
		if err != nil {
			return nil, err
		}
		return F{"commentEdge": edgeOf(&comment{r, c}), "subject": v}, nil
	})
	edit := func(name, idKey, key, kind string) {
		mut(name, idKey+" body", key, func(e *E, in A) (F, error) {
			c, err := commentArg(e, in, idKey, kind)
			if err != nil {
				return nil, err
			}
			return F{key: c}, e.S.EditComment(e.ctx, c.r, c.c, in.str("body"))
		})
	}
	edit("updateIssueComment", "id", "issueComment", core.OnIssue)
	edit("updatePullRequestReviewComment", "pullRequestReviewCommentId", "pullRequestReviewComment", core.OnReview)
	edit("updateDiscussionComment", "commentId", "comment", core.OnDiscussion)
	remove := func(name, outs, kind string, fill func(e *E, c *comment) F) {
		mut(name, "id", outs, func(e *E, in A) (F, error) {
			c, err := commentArg(e, in, "id", kind)
			if err != nil {
				return nil, err
			}
			f := F{}
			if fill != nil {
				f = fill(e, c)
			}
			return f, e.S.DeleteComment(e.ctx, c.r, c.c)
		})
	}
	remove("deleteIssueComment", "", core.OnIssue, nil)
	remove("deletePullRequestReviewComment", "pullRequestReviewComment", core.OnReview, func(e *E, c *comment) F { return F{"pullRequestReviewComment": c} })
	remove("deleteDiscussionComment", "comment", core.OnDiscussion, func(e *E, c *comment) F { return F{"comment": c} })
	hide := func(name, inputs, key string, on bool) {
		mut(name, inputs, key, func(e *E, in A) (F, error) {
			c, err := commentArg(e, in, "subjectId", "")
			if err != nil {
				return nil, err
			}
			why := ""
			if on {
				why = strings.ReplaceAll(strings.ToLower(in.str("classifier")), "_", "-")
			}
			return F{key: c}, e.S.HideComment(e.ctx, c.r, c.c, why)
		})
	}
	hide("minimizeComment", "subjectId classifier", "minimizedComment", true)
	hide("unminimizeComment", "subjectId", "unminimizedComment", false)
	for name, on := range map[string]bool{"pinIssueComment": true, "unpinIssueComment": false} {
		mut(name, "issueCommentId", "issueComment", func(e *E, in A) (F, error) {
			c, err := commentArg(e, in, "issueCommentId", core.OnIssue)
			if err != nil {
				return nil, err
			}
			return F{"issueComment": c}, e.S.PinComment(e.ctx, c.r, c.c, on)
		})
	}
	react := func(name string, on bool) {
		mut(name, "subjectId content", "reaction subject reactionGroups", func(e *E, in A) (F, error) {
			v := e.node(in.str("subjectId"))
			if v == nil {
				return nil, missing(in.str("subjectId"))
			}
			p := e.post(v)
			if p.react == "" {
				return nil, missing(in.str("subjectId"))
			}
			x, _, err := e.S.React(e.ctx, p.r, p.react, p.id, reactionName(in.str("content")), on)
			if err != nil {
				return nil, err
			}
			t, _ := e.typeOf(v)
			return F{"reaction": x, "subject": v, "reactionGroups": func() any { return lookup(t, "reactionGroups")(e, v, A{e: e}) }}, nil
		})
	}
	react("addReaction", true)
	react("removeReaction", false)
	labels := func(name, inputs, how string) {
		mut(name, inputs, "labelable", func(e *E, in A) (F, error) {
			l, err := labelNames(e, in.strs("labelIds"))
			if err != nil {
				return nil, err
			}
			if d, ok := e.node(in.str("labelableId")).(*discussion); ok {
				have := map[string]bool{}
				for _, x := range e.S.DiscussionLabels(e.ctx, d.d.ID) {
					have[x.Name] = how != "set"
				}
				for _, n := range l {
					have[n] = how != "remove"
				}
				var all []string
				for n, on := range have {
					if on {
						all = append(all, n)
					}
				}
				return F{"labelable": d}, e.S.LabelDiscussion(e.ctx, d.r, d.d, all)
			}
			r, i, v, err := either(e, in.str("labelableId"))
			if err != nil {
				return nil, err
			}
			return F{"labelable": v}, e.S.ChangeLabels(e.ctx, r, i, l, how)
		})
	}
	labels("addLabelsToLabelable", "labelableId labelIds", "add")
	labels("removeLabelsFromLabelable", "labelableId labelIds", "remove")
	labels("clearLabelsFromLabelable", "labelableId", "set")
	assign := func(name, inputs, how string) {
		mut(name, inputs, "assignable", func(e *E, in A) (F, error) {
			r, i, v, err := either(e, in.str("assignableId"))
			if err != nil {
				return nil, err
			}
			l, err := logins(e, append(in.strs("assigneeIds"), in.strs("actorIds")...))
			if err != nil {
				return nil, err
			}
			return F{"assignable": v}, e.S.ChangeAssignees(e.ctx, r, i, append(l, in.strs("actorLogins")...), how)
		})
	}
	assign("addAssigneesToAssignable", "assignableId assigneeIds", "add")
	assign("removeAssigneesFromAssignable", "assignableId assigneeIds", "remove")
	assign("replaceActorsForAssignable", "assignableId actorIds actorLogins", "set")
	saveLabel := func(e *E, r *core.Repo, l *core.Label, in A) (F, error) {
		if s := in.ptr("name"); s != nil {
			l.Name = *s
		}
		if s := in.ptr("color"); s != nil {
			l.Color = *s
		}
		if s := in.ptr("description"); s != nil {
			l.Desc = *s
		}
		return F{"label": &label{r, l}}, e.S.SaveLabel(e.ctx, r, l)
	}
	mut("createLabel", "repositoryId name color description", "label", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		return saveLabel(e, r, &core.Label{RepoID: r.ID}, in)
	})
	mut("updateLabel", "id name color description", "label", func(e *E, in A) (F, error) {
		l, err := want[*label](e, in.str("id"))
		if err != nil {
			return nil, err
		}
		return saveLabel(e, l.r, l.l, in)
	})
	mut("deleteLabel", "id", "", func(e *E, in A) (F, error) {
		l, err := want[*label](e, in.str("id"))
		if err != nil {
			return nil, err
		}
		return nil, e.S.DeleteLabel(e.ctx, l.r, l.l)
	})
	mut("addSubIssue", "issueId subIssueId subIssueUrl replaceParent", "issue subIssue", func(e *E, in A) (F, error) {
		_, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		var c *core.Issue
		if in.has("subIssueUrl") {
			c, _ = e.resource(in.str("subIssueUrl")).(*core.Issue)
			if c == nil {
				return nil, fail("NOT_FOUND", "Could not resolve to an Issue with the URL '%s'.", in.str("subIssueUrl"))
			}
		} else if _, c, err = issueArg(e, in, "subIssueId"); err != nil {
			return nil, err
		}
		return F{"issue": i, "subIssue": c}, e.S.AddSubIssue(e.ctx, i, c, in.bool("replaceParent"))
	})
	mut("removeSubIssue", "issueId subIssueId", "issue subIssue", func(e *E, in A) (F, error) {
		_, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		_, c, err := issueArg(e, in, "subIssueId")
		if err != nil {
			return nil, err
		}
		return F{"issue": i, "subIssue": c}, e.S.RemoveSubIssue(e.ctx, i, c)
	})
	mut("reprioritizeSubIssue", "issueId subIssueId afterId beforeId", "issue", func(e *E, in A) (F, error) {
		_, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		_, c, err := issueArg(e, in, "subIssueId")
		if err != nil {
			return nil, err
		}
		after, _ := node.Int(in.str("afterId"), "I")
		before, _ := node.Int(in.str("beforeId"), "I")
		return F{"issue": i}, e.S.MoveSubIssue(e.ctx, i, c, after, before)
	})
	block := func(name string, on bool) {
		mut(name, "issueId blockingIssueId", "issue blockingIssue", func(e *E, in A) (F, error) {
			_, i, err := issueArg(e, in, "issueId")
			if err != nil {
				return nil, err
			}
			_, b, err := issueArg(e, in, "blockingIssueId")
			if err != nil {
				return nil, err
			}
			return F{"issue": i, "blockingIssue": b}, e.S.Link(e.ctx, "blocks", b, i, on)
		})
	}
	block("addBlockedBy", true)
	block("removeBlockedBy", false)
	mut("updateIssueIssueType", "issueId issueTypeId", "issue", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		n, err := typeName(e, in.str("issueTypeId"))
		if err != nil {
			return nil, err
		}
		return F{"issue": i}, e.S.SetType(e.ctx, r, i, n)
	})
	mut("createLinkedBranch", "issueId oid name repositoryId", "linkedBranch issue", func(e *E, in A) (F, error) {
		r, i, err := issueArg(e, in, "issueId")
		if err != nil {
			return nil, err
		}
		if in.has("repositoryId") {
			if r, err = repoArg(e, in, "repositoryId"); err != nil {
				return nil, err
			}
		}
		n := in.str("name")
		if n == "" {
			n = itoa(i.Number) + "-" + core.Slug(i.Title)
			n = strings.Trim(n[:min(len(n), 60)], "-")
		}
		b := strings.TrimPrefix(n, "refs/heads/")
		if err := e.S.LinkBranch(e.ctx, i, r, b, in.str("oid")); err != nil {
			return nil, err
		}
		return F{"linkedBranch": &branchLink{r, i, b}, "issue": i}, nil
	})
	mut("updateSubscription", "subscribableId state", "subscribable", func(e *E, in A) (F, error) {
		v := e.node(in.str("subscribableId"))
		mode := map[string]string{"SUBSCRIBED": "subscribed", "IGNORED": "ignored"}[in.str("state")]
		switch x := v.(type) {
		case *core.Repo:
			return F{"subscribable": x}, e.S.Watch(e.ctx, x, map[string]string{"SUBSCRIBED": "all", "IGNORED": "ignore"}[in.str("state")])
		case *core.Issue:
			return F{"subscribable": x}, e.S.SetSubscription(e.ctx, "issue", x.ID, mode)
		case *core.Pull:
			return F{"subscribable": x}, e.S.SetSubscription(e.ctx, "issue", x.Issue.ID, mode)
		case *discussion:
			return F{"subscribable": x}, e.S.SetSubscription(e.ctx, "discussion", x.d.ID, mode)
		}
		return nil, missing(in.str("subscribableId"))
	})
}

func lockReason(s string) string { return strings.ReplaceAll(strings.ToLower(s), "_", "-") }

func pullMutations() {
	mut("createPullRequest", "repositoryId baseRefName headRefName headRepositoryId title body maintainerCanModify draft", "pullRequest", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		n := core.NewPull{NewIssue: core.NewIssue{Title: in.str("title"), Body: in.str("body")}, Head: in.str("headRefName"), Base: strings.TrimPrefix(in.str("baseRefName"), "refs/heads/"), Draft: in.bool("draft"), MaintEdit: !in.has("maintainerCanModify") || in.bool("maintainerCanModify")}
		n.Head = strings.TrimPrefix(n.Head, "refs/heads/")
		if in.has("headRepositoryId") {
			h, err := want[*core.Repo](e, in.str("headRepositoryId"))
			if err != nil {
				return nil, err
			}
			n.Head, n.HeadRepo = h.Owner.Login+":"+n.Head[strings.LastIndex(n.Head, ":")+1:], h.Name
		}
		p, err := e.S.CreatePull(e.ctx, r, n)
		if err != nil {
			return nil, err
		}
		return F{"pullRequest": p}, nil
	})
	mut("updatePullRequest", "pullRequestId title body state baseRefName assigneeIds labelIds milestoneId maintainerCanModify", "pullRequest actor", func(e *E, in A) (F, error) {
		r, p, err := pullArg(e, in, "pullRequestId")
		if err != nil {
			return nil, err
		}
		if err := change(e, r, p.Issue, in); err != nil {
			return nil, err
		}
		if b := in.str("baseRefName"); b != "" && b != p.BaseRef {
			if err := e.S.SetBase(e.ctx, r, p, b); err != nil {
				return nil, err
			}
		}
		if v := in.flag("maintainerCanModify"); v != nil && *v != p.MaintEdit {
			if !e.mayWrite(e.post(p)) {
				return nil, core.ErrForbidden
			}
			p.MaintEdit = *v
			if err := db.Save(e.ctx, e.S.DB, p, "maintainer_edit"); err != nil {
				return nil, err
			}
		}
		if s := strings.ToLower(in.str("state")); s != "" && s != p.Issue.State {
			err = e.S.SetState(e.ctx, r, p.Issue, s, "")
		}
		return F{"pullRequest": p, "actor": e.viewer()}, err
	})
	act := func(name, inputs, outs string, f func(e *E, r *core.Repo, p *core.Pull, in A) error) {
		mut(name, "pullRequestId "+inputs, "pullRequest "+outs, func(e *E, in A) (F, error) {
			r, p, err := pullArg(e, in, "pullRequestId")
			if err != nil {
				return nil, err
			}
			if err := f(e, r, p, in); err != nil {
				return nil, err
			}
			delete(e.pulls, p.IssueID)
			i, err := db.ByID[core.Issue](e.ctx, e.S.DB, p.IssueID)
			if err != nil {
				return nil, err
			}
			return F{"pullRequest": e.pull(i), "actor": e.viewer()}, nil
		})
	}
	act("closePullRequest", "", "", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		return e.S.SetState(e.ctx, r, p.Issue, "closed", "")
	})
	act("reopenPullRequest", "", "", func(e *E, r *core.Repo, p *core.Pull, in A) error { return e.S.SetState(e.ctx, r, p.Issue, "open", "") })
	act("mergePullRequest", "commitHeadline commitBody expectedHeadOid mergeMethod", "actor", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		_, err := e.S.Merge(e.ctx, r, p, core.MergeOptions{Method: strings.ToLower(oneOf(in.str("mergeMethod"), "merge")), Title: in.str("commitHeadline"), Message: in.str("commitBody"), HeadID: in.str("expectedHeadOid"), Bypass: true})
		return err
	})
	act("convertPullRequestToDraft", "", "", func(e *E, r *core.Repo, p *core.Pull, in A) error { return e.S.SetDraft(e.ctx, r, p, true) })
	act("markPullRequestReadyForReview", "", "", func(e *E, r *core.Repo, p *core.Pull, in A) error { return e.S.SetDraft(e.ctx, r, p, false) })
	act("enablePullRequestAutoMerge", "commitHeadline commitBody expectedHeadOid mergeMethod", "actor", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		if h := in.str("expectedHeadOid"); h != "" && h != p.HeadID {
			return core.Bad(422, "The head of the pull request has changed.")
		}
		return e.S.SetAutoMerge(e.ctx, r, p, &core.AutoMerge{Method: strings.ToLower(oneOf(in.str("mergeMethod"), "merge")), Title: in.str("commitHeadline"), Message: in.str("commitBody")})
	})
	act("disablePullRequestAutoMerge", "", "actor", func(e *E, r *core.Repo, p *core.Pull, in A) error { return e.S.SetAutoMerge(e.ctx, r, p, nil) })
	act("updatePullRequestBranch", "expectedHeadOid updateMethod", "", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		return e.S.UpdateBranch(e.ctx, r, p, strings.ToLower(in.str("updateMethod")), in.str("expectedHeadOid"))
	})
	ask := func(e *E, r *core.Repo, p *core.Pull, us, ts []string, union bool) error {
		if !union {
			hu, ht, err := e.S.ReviewRequests(e.ctx, p.IssueID)
			if err != nil {
				return err
			}
			var du, dt []string
			for _, u := range hu {
				if !slices.ContainsFunc(us, func(s string) bool { return strings.EqualFold(s, u.Login) }) {
					du = append(du, u.Login)
				}
			}
			for _, t := range ht {
				if !slices.Contains(ts, t.Slug) {
					dt = append(dt, t.Slug)
				}
			}
			if len(du)+len(dt) > 0 {
				if err := e.S.CancelReviews(e.ctx, r, p, du, dt); err != nil {
					return err
				}
			}
		}
		if len(us)+len(ts) == 0 {
			return nil
		}
		return e.S.RequestReviews(e.ctx, r, p, us, ts)
	}
	act("requestReviews", "userIds teamIds botIds union", "actor", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		us, err := logins(e, append(in.strs("userIds"), in.strs("botIds")...))
		if err != nil {
			return err
		}
		var ts []string
		for _, id := range in.strs("teamIds") {
			t, err := want[*core.Team](e, id)
			if err != nil {
				return err
			}
			ts = append(ts, t.Slug)
		}
		return ask(e, r, p, us, ts, in.bool("union"))
	})
	act("requestReviewsByLogin", "userLogins teamSlugs botLogins union", "actor", func(e *E, r *core.Repo, p *core.Pull, in A) error {
		var ts []string
		for _, s := range in.strs("teamSlugs") {
			ts = append(ts, s[strings.LastIndex(s, "/")+1:])
		}
		return ask(e, r, p, append(in.strs("userLogins"), in.strs("botLogins")...), ts, in.bool("union"))
	})
	view := func(name string, on bool) {
		act(name, "path", "", func(e *E, r *core.Repo, p *core.Pull, in A) error {
			return e.S.MarkViewed(e.ctx, r, p, in.str("path"), on)
		})
	}
	view("markFileAsViewed", true)
	view("unmarkFileAsViewed", false)
	mut("revertPullRequest", "pullRequestId title body draft", "pullRequest revertPullRequest", func(e *E, in A) (F, error) {
		r, p, err := pullArg(e, in, "pullRequestId")
		if err != nil {
			return nil, err
		}
		q, err := e.S.Revert(e.ctx, r, p, in.str("title"), in.str("body"), in.bool("draft"))
		if err != nil {
			return nil, err
		}
		return F{"pullRequest": p, "revertPullRequest": q}, nil
	})
	mut("enqueuePullRequest", "pullRequestId expectedHeadOid", "mergeQueueEntry", func(e *E, in A) (F, error) {
		r, p, err := pullArg(e, in, "pullRequestId")
		if err != nil {
			return nil, err
		}
		if e.queue(r, p.BaseRef) == nil {
			return nil, core.Bad(422, "The base branch has no merge queue.")
		}
		if _, err := e.S.Merge(e.ctx, r, p, core.MergeOptions{HeadID: in.str("expectedHeadOid")}); err != nil {
			return nil, err
		}
		q, err := db.One[core.QueueEntry](e.ctx, e.S.DB, "WHERE t.issue_id=?", p.IssueID)
		if err != nil {
			return F{}, nil
		}
		return F{"mergeQueueEntry": &entry{r, p, q}}, nil
	})
	mut("dequeuePullRequest", "id", "mergeQueueEntry", func(e *E, in A) (F, error) {
		r, p, err := pullArg(e, in, "id")
		if err != nil {
			return nil, err
		}
		q, err := db.One[core.QueueEntry](e.ctx, e.S.DB, "WHERE t.issue_id=?", p.IssueID)
		if err != nil {
			return nil, core.Bad(422, "The pull request isn't in the merge queue.")
		}
		return F{"mergeQueueEntry": &entry{r, p, q}}, e.S.Dequeue(e.ctx, r, p, "dequeued")
	})

	// Reviews.
	event := func(s string) (string, error) {
		if s == "DISMISS" {
			return "", core.Bad(422, "Use dismissPullRequestReview to dismiss a review.")
		}
		return s, nil
	}
	mut("addPullRequestReview", "pullRequestId commitOID body event comments threads", "pullRequestReview reviewEdge", func(e *E, in A) (F, error) {
		r, p, err := pullArg(e, in, "pullRequestId")
		if err != nil {
			return nil, err
		}
		n := core.NewReview{Body: in.str("body"), CommitID: in.str("commitOID")}
		if n.Event, err = event(in.str("event")); err != nil {
			return nil, err
		}
		for _, c := range in.ins("comments") {
			n.Comments = append(n.Comments, core.LineComment{Path: c.str("path"), Position: c.int("position"), Body: c.str("body")})
		}
		for _, c := range in.ins("threads") {
			x := core.LineComment{Path: c.str("path"), Line: c.int("line"), Side: oneOf(c.str("side"), "RIGHT"), StartLine: c.int("startLine"), Body: c.str("body"), File: !c.has("line")}
			if x.StartLine != 0 {
				x.StartSide = oneOf(c.str("startSide"), "RIGHT")
			}
			n.Comments = append(n.Comments, x)
		}
		v, err := e.S.CreateReview(e.ctx, r, p, n)
		if err != nil {
			return nil, err
		}
		return F{"pullRequestReview": &review{r, v}, "reviewEdge": edgeOf(&review{r, v})}, nil
	})
	reviewArg := func(e *E, in A) (*review, *core.Pull, error) {
		if in.has("pullRequestReviewId") {
			v, err := want[*review](e, in.str("pullRequestReviewId"))
			if err != nil {
				return nil, nil, err
			}
			return v, e.pull(e.issueRow(v.v.IssueID)), nil
		}
		r, p, err := pullArg(e, in, "pullRequestId")
		if err != nil {
			return nil, nil, err
		}
		if v := e.S.PendingReview(e.ctx, p.IssueID); v != nil {
			return &review{r, v}, p, nil
		}
		return nil, p, nil
	}
	mut("submitPullRequestReview", "pullRequestReviewId pullRequestId event body", "pullRequestReview", func(e *E, in A) (F, error) {
		v, p, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, core.Bad(422, "Could not find a pending review.")
		}
		ev, err := event(in.str("event"))
		if err != nil {
			return nil, err
		}
		return F{"pullRequestReview": v}, e.S.SubmitReview(e.ctx, v.r, p, v.v, ev, in.str("body"))
	})
	mut("updatePullRequestReview", "pullRequestReviewId body", "pullRequestReview", func(e *E, in A) (F, error) {
		v, p, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		return F{"pullRequestReview": v}, e.S.EditReview(e.ctx, v.r, p, v.v, in.str("body"))
	})
	mut("deletePullRequestReview", "pullRequestReviewId", "pullRequestReview", func(e *E, in A) (F, error) {
		v, _, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		return F{"pullRequestReview": v}, e.S.DiscardReview(e.ctx, v.v)
	})
	mut("dismissPullRequestReview", "pullRequestReviewId message", "pullRequestReview", func(e *E, in A) (F, error) {
		v, p, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		return F{"pullRequestReview": v}, e.S.DismissReview(e.ctx, v.r, p, v.v, in.str("message"))
	})
	mut("addPullRequestReviewThread", "pullRequestReviewId pullRequestId path body line side startLine startSide subjectType", "thread", func(e *E, in A) (F, error) {
		_, p, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		r := e.repo(p.RepoID)
		c := core.LineComment{Path: in.str("path"), Line: in.int("line"), Side: oneOf(in.str("side"), "RIGHT"), StartLine: in.int("startLine"), Body: in.str("body"), File: in.str("subjectType") == "FILE"}
		if c.StartLine != 0 {
			c.StartSide = oneOf(in.str("startSide"), "RIGHT")
		}
		x, err := e.S.PendComment(e.ctx, r, p, c)
		if err != nil {
			return nil, err
		}
		return F{"thread": e.node(node.ID("PRRT", x.ThreadID))}, nil
	})
	mut("addPullRequestReviewThreadReply", "pullRequestReviewId pullRequestReviewThreadId body", "comment", func(e *E, in A) (F, error) {
		t, err := want[*thread](e, in.str("pullRequestReviewThreadId"))
		if err != nil {
			return nil, err
		}
		if len(t.cs) == 0 {
			return nil, missing(in.str("pullRequestReviewThreadId"))
		}
		p := e.pull(e.issueRow(t.t.IssueID))
		c := core.LineComment{ReplyTo: t.cs[0].ID, Body: in.str("body")}
		var x *core.Comment
		if in.has("pullRequestReviewId") || e.S.PendingReview(e.ctx, p.IssueID) != nil {
			x, err = e.S.PendComment(e.ctx, t.r, p, c)
		} else {
			x, err = e.S.AddLineComment(e.ctx, t.r, p, c)
		}
		if err != nil {
			return nil, err
		}
		return F{"comment": &comment{t.r, x}}, nil
	})
	mut("addPullRequestReviewComment", "pullRequestId pullRequestReviewId commitOID body path position inReplyTo", "comment commentEdge", func(e *E, in A) (F, error) {
		_, p, err := reviewArg(e, in)
		if err != nil {
			return nil, err
		}
		r := e.repo(p.RepoID)
		c := core.LineComment{Path: in.str("path"), Position: in.int("position"), Body: in.str("body"), CommitID: in.str("commitOID")}
		if in.has("inReplyTo") {
			o, err := commentArg(e, in, "inReplyTo", core.OnReview)
			if err != nil {
				return nil, err
			}
			c.ReplyTo = o.c.ID
		}
		x, err := e.S.PendComment(e.ctx, r, p, c)
		if err != nil {
			return nil, err
		}
		return F{"comment": &comment{r, x}, "commentEdge": edgeOf(&comment{r, x})}, nil
	})
	resolve := func(name string, on bool) {
		mut(name, "threadId", "thread", func(e *E, in A) (F, error) {
			t, err := want[*thread](e, in.str("threadId"))
			if err != nil {
				return nil, err
			}
			return F{"thread": t}, e.S.ResolveThread(e.ctx, t.r, e.pull(e.issueRow(t.t.IssueID)), t.t, on)
		})
	}
	resolve("resolveReviewThread", true)
	resolve("unresolveReviewThread", false)
}

func repoMutations() {
	owner := func(e *E, id string) (*core.User, error) {
		if id == "" {
			return core.NeedUser(e.ctx)
		}
		return want[*core.User](e, id)
	}
	mut("createRepository", "name ownerId description visibility template homepageUrl hasWikiEnabled hasIssuesEnabled teamId", "repository", func(e *E, in A) (F, error) {
		o, err := owner(e, in.str("ownerId"))
		if err != nil {
			return nil, err
		}
		n := core.NewRepo{Name: in.str("name"), Desc: in.str("description"), Homepage: in.str("homepageUrl"), Visibility: strings.ToLower(in.str("visibility")), Template: in.bool("template")}
		n.Settings.NoWiki = in.has("hasWikiEnabled") && !in.bool("hasWikiEnabled")
		n.Settings.NoIssues = in.has("hasIssuesEnabled") && !in.bool("hasIssuesEnabled")
		r, err := e.S.CreateRepo(e.ctx, o, n)
		if err != nil {
			return nil, err
		}
		if in.has("teamId") {
			t, err := want[*core.Team](e, in.str("teamId"))
			if err == nil {
				err = e.S.SetTeamRepo(e.ctx, o, t, r, core.Write)
			}
			if err != nil {
				return nil, err
			}
		}
		return F{"repository": r}, nil
	})
	mut("cloneTemplateRepository", "repositoryId ownerId name description visibility includeAllBranches", "repository", func(e *E, in A) (F, error) {
		src, err := want[*core.Repo](e, in.str("repositoryId"))
		if err != nil {
			return nil, err
		}
		o, err := owner(e, in.str("ownerId"))
		if err != nil {
			return nil, err
		}
		r, err := e.S.Generate(e.ctx, src, o, core.NewRepo{Name: in.str("name"), Desc: in.str("description"), Visibility: strings.ToLower(in.str("visibility"))}, in.bool("includeAllBranches"))
		return F{"repository": r}, err
	})
	mut("updateRepository", "repositoryId name description homepageUrl template hasIssuesEnabled hasWikiEnabled hasProjectsEnabled hasDiscussionsEnabled hasPullRequestsEnabled pullRequestCreationPolicy", "repository", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		if err := e.S.Need(e.ctx, r, core.Admin, "administration"); err != nil {
			return nil, err
		}
		if n := in.str("name"); n != "" && n != r.Name {
			if err := e.S.RenameRepo(e.ctx, r, n); err != nil {
				return nil, err
			}
		}
		if s := in.ptr("description"); s != nil {
			r.Desc = *s
		}
		if s := in.ptr("homepageUrl"); s != nil {
			r.Homepage = *s
		}
		if v := in.flag("template"); v != nil {
			r.Template = *v
		}
		s := &r.Settings.V
		off := func(k string, to *bool) {
			if v := in.flag(k); v != nil {
				*to = !*v
			}
		}
		off("hasIssuesEnabled", &s.NoIssues)
		off("hasWikiEnabled", &s.NoWiki)
		off("hasProjectsEnabled", &s.NoProjects)
		off("hasPullRequestsEnabled", &s.NoPulls)
		if v := in.flag("hasDiscussionsEnabled"); v != nil {
			s.Discussions = *v
		}
		if in.has("pullRequestCreationPolicy") {
			s.PullsByWrite = in.str("pullRequestCreationPolicy") == "COLLABORATORS_ONLY"
		}
		return F{"repository": r}, e.S.SaveRepo(e.ctx, r, "description", "homepage", "template", "settings")
	})
	for name, on := range map[string]bool{"archiveRepository": true, "unarchiveRepository": false} {
		mut(name, "repositoryId", "repository", func(e *E, in A) (F, error) {
			r, err := want[*core.Repo](e, in.str("repositoryId"))
			if err != nil {
				return nil, err
			}
			return F{"repository": r}, e.S.SetArchived(e.ctx, r, on)
		})
	}
	mut("updateTopics", "repositoryId topicNames", "repository invalidTopicNames", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		if err := e.S.Need(e.ctx, r, core.Admin, "administration"); err != nil {
			return nil, err
		}
		l, err := core.CleanTopics(in.strs("topicNames"))
		if err != nil {
			return F{"repository": r, "invalidTopicNames": in.strs("topicNames")}, nil
		}
		r.Topics.V = l
		return F{"repository": r}, e.S.SaveRepo(e.ctx, r, "topics")
	})
	star := func(name string, on bool) {
		mut(name, "starrableId", "starrable", func(e *E, in A) (F, error) {
			switch x := e.node(in.str("starrableId")).(type) {
			case *core.Repo:
				err := e.S.Star(e.ctx, x, on)
				if r, e2 := e.S.RepoByID(e.ctx, x.ID); e2 == nil {
					x = r
				}
				return F{"starrable": x}, err
			case *core.Snippet:
				return F{"starrable": x}, e.S.StarSnippet(e.ctx, x, on)
			}
			return nil, missing(in.str("starrableId"))
		})
	}
	star("addStar", true)
	star("removeStar", false)
	for name, on := range map[string]bool{"followUser": true, "unfollowUser": false} {
		mut(name, "userId", "user", func(e *E, in A) (F, error) {
			u, err := want[*core.User](e, in.str("userId"))
			if err != nil {
				return nil, err
			}
			return F{"user": u}, e.S.Follow(e.ctx, u, on)
		})
	}
	mut("createRef", "repositoryId name oid", "ref", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		if err := e.S.Need(e.ctx, r, core.Write, "contents"); err != nil {
			return nil, err
		}
		n, g := in.str("name"), e.S.Git(r)
		if !(strings.HasPrefix(n, "refs/heads/") || strings.HasPrefix(n, "refs/tags/")) || !git.ValidRef(n) {
			return nil, core.Bad(422, "%s is not a valid name: it has to start with refs/heads/ or refs/tags/.", n)
		}
		if _, err := g.RefID(n); err == nil {
			return nil, core.Bad(422, "A ref named \"%s\" already exists in the repository.", n)
		}
		if _, err := g.Stat(in.str("oid")); err != nil {
			return nil, core.Bad(422, "No object with that ID exists here.")
		}
		return F{"ref": &ref{r, n, in.str("oid")}}, e.S.MoveRef(e.ctx, r, n, g.Zero(), in.str("oid"), "push")
	})
	mut("updateRef", "refId oid force", "ref", func(e *E, in A) (F, error) {
		x, err := want[*ref](e, in.str("refId"))
		if err != nil {
			return nil, err
		}
		if err := e.S.Need(e.ctx, x.r, core.Write, "contents"); err != nil {
			return nil, err
		}
		g, id := e.S.Git(x.r), in.str("oid")
		if _, err := g.Stat(id); err != nil || strings.HasPrefix(x.name, "refs/pull/") {
			return nil, core.Bad(422, "The ref can't point there.")
		}
		if !in.bool("force") && !g.IsAncestor(e.ctx, x.id, id) {
			return nil, core.Bad(422, "Update is not a fast forward")
		}
		return F{"ref": &ref{x.r, x.name, id}}, e.S.MoveRef(e.ctx, x.r, x.name, x.id, id, "push")
	})
	mut("deleteRef", "refId", "", func(e *E, in A) (F, error) {
		x, err := want[*ref](e, in.str("refId"))
		if err != nil {
			return nil, err
		}
		if err := e.S.Need(e.ctx, x.r, core.Write, "contents"); err != nil {
			return nil, err
		}
		if strings.HasPrefix(x.name, "refs/pull/") {
			return nil, core.Bad(422, "That ref can't be deleted.")
		}
		return nil, e.S.MoveRef(e.ctx, x.r, x.name, x.id, e.S.Git(x.r).Zero(), "push")
	})
	mut("mergeBranch", "repositoryId base head commitMessage", "mergeCommit", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		id, err := e.S.MergeBranch(e.ctx, r, strings.TrimPrefix(in.str("base"), "refs/heads/"), in.str("head"), in.str("commitMessage"))
		if err == nil && id == "" {
			err = core.Bad(422, "Failed to merge: \"Already merged\"")
		}
		return F{"mergeCommit": e.commit(r, id)}, err
	})
	mut("createCommitOnBranch", "branch message expectedHeadOid fileChanges", "commit ref", func(e *E, in A) (F, error) {
		b := in.in("branch")
		var r *core.Repo
		var name string
		if b.has("id") {
			x, err := want[*ref](e, b.str("id"))
			if err != nil {
				return nil, err
			}
			r, name = x.r, x.name
		} else {
			o, n, _ := strings.Cut(b.str("repositoryNameWithOwner"), "/")
			x, ok := e.findRepo(o, n).(*core.Repo)
			if !ok {
				return nil, fail("NOT_FOUND", "Could not resolve to a Repository with the name '%s'.", b.str("repositoryNameWithOwner"))
			}
			r, name = x, b.str("branchName")
		}
		name = strings.TrimPrefix(name, "refs/heads/")
		head, err := e.S.Git(r).Branch(name)
		if err != nil {
			return nil, fail("NOT_FOUND", "No ref found for branch %s.", name)
		}
		if head != in.str("expectedHeadOid") {
			return nil, fail("STALE_DATA", "Expected branch to point to \"%s\" but it did not. Pull and try again.", in.str("expectedHeadOid"))
		}
		m := in.in("message")
		c := core.FileCommit{Branch: name, Message: strings.TrimSpace(m.str("headline") + "\n\n" + m.str("body"))}
		for _, f := range in.in("fileChanges").ins("additions") {
			d, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.str("contents"), "\n", ""))
			if err != nil {
				return nil, core.Bad(422, "contents of %s is not base64", f.str("path"))
			}
			c.Changes = append(c.Changes, git.Change{Path: f.str("path"), Data: d})
		}
		for _, f := range in.in("fileChanges").ins("deletions") {
			c.Changes = append(c.Changes, git.Change{Path: f.str("path"), Delete: true})
		}
		id, err := e.S.CommitFiles(e.ctx, r, c)
		if err != nil {
			return nil, err
		}
		return F{"commit": e.commit(r, id), "ref": &ref{r, "refs/heads/" + name, id}}, nil
	})
	protect := func(e *E, r *core.Repo, c *core.ClassicSettings, in A) error {
		set := func(k string, to *bool) {
			if v := in.flag(k); v != nil {
				*to = *v
			}
		}
		set("allowsDeletions", &c.Deletions)
		set("allowsForcePushes", &c.ForcePushes)
		set("blocksCreations", &c.BlockCreate)
		set("isAdminEnforced", &c.EnforceAdmins)
		set("lockBranch", &c.Lock)
		set("lockAllowsFetchAndMerge", &c.ForkSync)
		set("requiresLinearHistory", &c.Linear)
		set("requiresCommitSignatures", &c.Signatures)
		set("requiresConversationResolution", &c.Conversation)
		on := func(k string, have bool) bool {
			if v := in.flag(k); v != nil {
				return *v
			}
			return have
		}
		actors := func(k string) (*core.ActorList, error) {
			l := &core.ActorList{Users: []string{}, Teams: []string{}, Apps: []string{}}
			for _, id := range in.strs(k) {
				switch x := e.node(id).(type) {
				case *core.User:
					l.Users = append(l.Users, x.Login)
				case *core.Team:
					l.Teams = append(l.Teams, x.Slug)
				case *core.App:
					l.Apps = append(l.Apps, x.Slug)
				default:
					return nil, missing(id)
				}
			}
			return l, nil
		}
		if on("requiresApprovingReviews", c.Reviews != nil || in.has("requiredApprovingReviewCount")) {
			if c.Reviews == nil {
				c.Reviews = &core.ClassicReviews{Count: 1}
			}
			if in.has("requiredApprovingReviewCount") {
				c.Reviews.Count = in.int("requiredApprovingReviewCount")
			}
			set("dismissesStaleReviews", &c.Reviews.DismissStale)
			set("requiresCodeOwnerReviews", &c.Reviews.CodeOwners)
			set("requireLastPushApproval", &c.Reviews.LastPush)
			var err error
			if on("restrictsReviewDismissals", c.Reviews.Dismissal != nil) {
				if in.has("reviewDismissalActorIds") || c.Reviews.Dismissal == nil {
					if c.Reviews.Dismissal, err = actors("reviewDismissalActorIds"); err != nil {
						return err
					}
				}
			} else {
				c.Reviews.Dismissal = nil
			}
			if in.has("bypassPullRequestActorIds") {
				if c.Reviews.BypassAllowed, err = actors("bypassPullRequestActorIds"); err != nil {
					return err
				}
			}
		} else {
			c.Reviews = nil
		}
		m := map[string]any{}
		if on("requiresStatusChecks", c.Checks != nil || in.has("requiredStatusCheckContexts") || in.has("requiredStatusChecks")) {
			strict := c.Checks != nil && c.Checks.Strict
			set("requiresStrictStatusChecks", &strict)
			cks := []map[string]any{}
			if in.has("requiredStatusChecks") {
				for _, x := range in.ins("requiredStatusChecks") {
					k := map[string]any{"context": x.str("context")}
					if a, ok := e.node(x.str("appId")).(*core.App); ok {
						k["app_id"] = a.ID
					}
					cks = append(cks, k)
				}
			} else if in.has("requiredStatusCheckContexts") {
				for _, x := range in.strs("requiredStatusCheckContexts") {
					cks = append(cks, map[string]any{"context": x})
				}
			} else if c.Checks != nil {
				for _, x := range c.Checks.Checks {
					cks = append(cks, map[string]any{"context": x.Context, "app_id": x.AppID})
				}
			}
			m = map[string]any{"strict": strict, "checks": cks}
			names := []string{}
			for _, x := range cks {
				names = append(names, x["context"].(string))
			}
			m["contexts"] = names
			c.SetChecks(m)
		} else {
			c.Checks = nil
		}
		if on("restrictsPushes", c.Restrictions != nil) {
			if in.has("pushActorIds") || c.Restrictions == nil {
				l, err := actors("pushActorIds")
				if err != nil {
					return err
				}
				c.Restrictions = l
			}
		} else {
			c.Restrictions = nil
		}
		return nil
	}
	flags := "allowsDeletions allowsForcePushes blocksCreations isAdminEnforced lockBranch lockAllowsFetchAndMerge requiresLinearHistory requiresCommitSignatures requiresConversationResolution requiresApprovingReviews requiredApprovingReviewCount dismissesStaleReviews requiresCodeOwnerReviews requireLastPushApproval restrictsReviewDismissals reviewDismissalActorIds bypassPullRequestActorIds requiresStatusChecks requiresStrictStatusChecks requiredStatusCheckContexts requiredStatusChecks restrictsPushes pushActorIds"
	mut("createBranchProtectionRule", "repositoryId pattern "+flags, "branchProtectionRule", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		if s, _, err := e.S.ClassicFor(e.ctx, r, in.str("pattern")); err == nil && s != nil && s.Name == in.str("pattern") {
			return nil, core.Bad(422, "Name already protected: %s", in.str("pattern"))
		}
		c := &core.ClassicSettings{}
		if err := protect(e, r, c, in); err != nil {
			return nil, err
		}
		s, err := e.S.SetClassic(e.ctx, r, in.str("pattern"), c)
		return F{"branchProtectionRule": &rule{r, s}}, err
	})
	mut("updateBranchProtectionRule", "branchProtectionRuleId pattern "+flags, "branchProtectionRule", func(e *E, in A) (F, error) {
		x, err := want[*rule](e, in.str("branchProtectionRuleId"))
		if err != nil {
			return nil, err
		}
		c := x.s.ClassicSettings()
		if err := protect(e, x.r, c, in); err != nil {
			return nil, err
		}
		name := x.s.Name
		if p := in.str("pattern"); p != "" && p != name {
			if _, err := e.S.SetClassic(e.ctx, x.r, name, nil); err != nil {
				return nil, err
			}
			name = p
		}
		s, err := e.S.SetClassic(e.ctx, x.r, name, c)
		return F{"branchProtectionRule": &rule{x.r, s}}, err
	})
	mut("deleteBranchProtectionRule", "branchProtectionRuleId", "", func(e *E, in A) (F, error) {
		x, err := want[*rule](e, in.str("branchProtectionRuleId"))
		if err != nil {
			return nil, err
		}
		_, err = e.S.SetClassic(e.ctx, x.r, x.s.Name, nil)
		return nil, err
	})
}

func discussionMutations() {
	mut("createDiscussion", "repositoryId title body categoryId", "discussion", func(e *E, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		c, err := want[*category](e, in.str("categoryId"))
		if err != nil {
			return nil, err
		}
		d, err := e.S.CreateDiscussion(e.ctx, r, core.NewDiscussion{Title: in.str("title"), Body: in.str("body"), Category: c.c.ID})
		if err != nil {
			return nil, err
		}
		return F{"discussion": &discussion{r, d}}, nil
	})
	on := func(name, key, more string, f func(e *E, d *discussion, in A) error) {
		mut(name, key+" "+more, "discussion", func(e *E, in A) (F, error) {
			d, err := want[*discussion](e, in.str(key))
			if err != nil {
				return nil, err
			}
			return F{"discussion": d}, f(e, d, in)
		})
	}
	on("updateDiscussion", "discussionId", "title body categoryId", func(e *E, d *discussion, in A) error {
		cat := int64(0)
		if in.has("categoryId") {
			c, err := want[*category](e, in.str("categoryId"))
			if err != nil {
				return err
			}
			cat = c.c.ID
		}
		return e.S.EditDiscussion(e.ctx, d.r, d.d, in.ptr("title"), in.ptr("body"), cat)
	})
	on("deleteDiscussion", "id", "", func(e *E, d *discussion, in A) error { return e.S.DeleteDiscussion(e.ctx, d.r, d.d) })
	on("closeDiscussion", "discussionId", "reason", func(e *E, d *discussion, in A) error {
		return e.S.SetDiscussion(e.ctx, d.r, d.d, "close", strings.ToLower(in.str("reason")))
	})
	on("reopenDiscussion", "discussionId", "", func(e *E, d *discussion, in A) error { return e.S.SetDiscussion(e.ctx, d.r, d.d, "reopen", "") })
	mut("addDiscussionComment", "discussionId body replyToId", "comment", func(e *E, in A) (F, error) {
		d, err := want[*discussion](e, in.str("discussionId"))
		if err != nil {
			return nil, err
		}
		to := int64(0)
		if in.has("replyToId") {
			c, err := commentArg(e, in, "replyToId", core.OnDiscussion)
			if err != nil {
				return nil, err
			}
			to = c.c.ID
		}
		c, err := e.S.AddDiscussionComment(e.ctx, d.r, d.d, in.str("body"), to)
		if err != nil {
			return nil, err
		}
		return F{"comment": &comment{d.r, c}}, nil
	})
	for name, yes := range map[string]bool{"markDiscussionCommentAsAnswer": true, "unmarkDiscussionCommentAsAnswer": false} {
		mut(name, "id", "discussion", func(e *E, in A) (F, error) {
			c, err := commentArg(e, in, "id", core.OnDiscussion)
			if err != nil {
				return nil, err
			}
			d := e.post(c).discussion
			return F{"discussion": &discussion{c.r, d}}, e.S.SetAnswer(e.ctx, c.r, d, c.c, yes)
		})
	}
	for name, yes := range map[string]bool{"addUpvote": true, "removeUpvote": false} {
		mut(name, "subjectId", "subject", func(e *E, in A) (F, error) {
			switch x := e.node(in.str("subjectId")).(type) {
			case *discussion:
				return F{"subject": x}, e.S.Vote(e.ctx, x.r, "discussion", x.d.ID, 0, yes)
			case *comment:
				if x.c.Kind == core.OnDiscussion {
					return F{"subject": x}, e.S.Vote(e.ctx, x.r, "comment", x.c.ID, 0, yes)
				}
			}
			return nil, missing(in.str("subjectId"))
		})
	}
	mut("addDiscussionPollVote", "pollOptionId", "pollOption", func(e *E, in A) (F, error) {
		k, n, ok := node.Parse(in.str("pollOptionId"))
		d, o, _ := strings.Cut(n, ":")
		if !ok || k != "DPO" {
			return nil, missing(in.str("pollOptionId"))
		}
		x, ok := e.node(node.ID("D", num(d))).(*discussion)
		if !ok || x.d.Poll.V == nil || num(o) < 1 || int(num(o)) > len(x.d.Poll.V.Options) {
			return nil, missing(in.str("pollOptionId"))
		}
		if err := e.S.Vote(e.ctx, x.r, "poll", x.d.ID, num(o), true); err != nil {
			return nil, err
		}
		c, _ := lookup("DiscussionPoll", "options")(e, x, A{e: e}).(*window)
		if c == nil {
			return F{}, nil
		}
		return F{"pollOption": c.c.all[num(o)-1]}, nil
	})
}

func projectMutations() {
	mut("createProjectV2", "ownerId title repositoryId", "projectV2", func(e *E, in A) (F, error) {
		o, err := want[*core.User](e, in.str("ownerId"))
		if err != nil {
			return nil, err
		}
		p, err := e.S.CreateProject(e.ctx, o, in.str("title"))
		if err != nil {
			return nil, err
		}
		if in.has("repositoryId") {
			r, err := repoArg(e, in, "repositoryId")
			if err == nil {
				err = e.S.LinkProject(e.ctx, p, r, true)
			}
			if err != nil {
				return nil, err
			}
		}
		return F{"projectV2": p}, nil
	})
	on := func(name, more string, f func(e *E, p *core.Project, in A) error) {
		mut(name, "projectId "+more, "projectV2", func(e *E, in A) (F, error) {
			p, err := want[*core.Project](e, in.str("projectId"))
			if err != nil {
				return nil, err
			}
			return F{"projectV2": p}, f(e, p, in)
		})
	}
	on("updateProjectV2", "title shortDescription readme closed public", func(e *E, p *core.Project, in A) error {
		for k, to := range map[string]*string{"title": &p.Title, "shortDescription": &p.Desc, "readme": &p.Readme} {
			if s := in.ptr(k); s != nil {
				*to = *s
			}
		}
		if v := in.flag("closed"); v != nil {
			p.Closed = *v
		}
		if v := in.flag("public"); v != nil {
			p.Public = *v
		}
		return e.S.SaveProject(e.ctx, p)
	})
	on("deleteProjectV2", "", func(e *E, p *core.Project, in A) error { return e.S.DeleteProject(e.ctx, p) })
	on("markProjectV2AsTemplate", "", func(e *E, p *core.Project, in A) error { p.Template = true; return e.S.SaveProject(e.ctx, p) })
	on("unmarkProjectV2AsTemplate", "", func(e *E, p *core.Project, in A) error { p.Template = false; return e.S.SaveProject(e.ctx, p) })
	mut("copyProjectV2", "projectId ownerId title includeDraftIssues", "projectV2", func(e *E, in A) (F, error) {
		p, err := want[*core.Project](e, in.str("projectId"))
		if err != nil {
			return nil, err
		}
		o, err := want[*core.User](e, in.str("ownerId"))
		if err != nil {
			return nil, err
		}
		q, err := e.S.CopyProject(e.ctx, p, o, in.str("title"), in.bool("includeDraftIssues"))
		return F{"projectV2": q}, err
	})
	mut("addProjectV2ItemById", "projectId contentId", "item", func(e *E, in A) (F, error) {
		p, err := want[*core.Project](e, in.str("projectId"))
		if err != nil {
			return nil, err
		}
		_, i, _, err := either(e, in.str("contentId"))
		if err != nil {
			return nil, err
		}
		x, err := e.S.AddItem(e.ctx, p, i, "", "")
		return F{"item": &item{p, x}}, err
	})
	mut("addProjectV2DraftIssue", "projectId title body", "projectItem", func(e *E, in A) (F, error) {
		p, err := want[*core.Project](e, in.str("projectId"))
		if err != nil {
			return nil, err
		}
		x, err := e.S.AddItem(e.ctx, p, nil, in.str("title"), in.str("body"))
		return F{"projectItem": &item{p, x}}, err
	})
	mut("updateProjectV2DraftIssue", "draftIssueId title body", "draftIssue", func(e *E, in A) (F, error) {
		d, err := want[*draft](e, in.str("draftIssueId"))
		if err != nil {
			return nil, err
		}
		if err := e.S.NeedProject(e.ctx, d.p, core.Write); err != nil {
			return nil, err
		}
		if s := in.ptr("title"); s != nil {
			if strings.TrimSpace(*s) == "" {
				return nil, core.Bad(422, "Title can't be blank")
			}
			d.x.Title = *s
		}
		if s := in.ptr("body"); s != nil {
			d.x.Body = *s
		}
		d.x.UpdatedAt = now()
		return F{"draftIssue": d}, db.Save(e.ctx, e.S.DB, d.x, "title", "body", "updated_at")
	})
	rowed := func(name, more, outs string, f func(e *E, x *item, in A) (F, error)) {
		mut(name, "itemId "+more, outs, func(e *E, in A) (F, error) {
			x, err := want[*item](e, in.str("itemId"))
			if err != nil {
				return nil, err
			}
			if in.has("projectId") {
				if p, err := want[*core.Project](e, in.str("projectId")); err != nil {
					return nil, err
				} else if p.ID != x.p.ID {
					return nil, missing(in.str("itemId"))
				}
			}
			return f(e, x, in)
		})
	}
	rowed("convertProjectV2DraftIssueItemToIssue", "repositoryId", "item", func(e *E, x *item, in A) (F, error) {
		r, err := repoArg(e, in, "repositoryId")
		if err != nil {
			return nil, err
		}
		_, err = e.S.ConvertDraft(e.ctx, x.p, x.x, r)
		return F{"item": x}, err
	})
	rowed("deleteProjectV2Item", "projectId", "deletedItemId", func(e *E, x *item, in A) (F, error) {
		return F{"deletedItemId": in.str("itemId")}, e.S.DeleteItem(e.ctx, x.p, x.x)
	})
	rowed("archiveProjectV2Item", "projectId", "item", func(e *E, x *item, in A) (F, error) { return F{"item": x}, e.S.ArchiveItem(e.ctx, x.p, x.x, true) })
	rowed("unarchiveProjectV2Item", "projectId", "item", func(e *E, x *item, in A) (F, error) { return F{"item": x}, e.S.ArchiveItem(e.ctx, x.p, x.x, false) })
	rowed("updateProjectV2ItemPosition", "projectId afterId", "items", func(e *E, x *item, in A) (F, error) {
		after := int64(0)
		if in.has("afterId") {
			y, err := want[*item](e, in.str("afterId"))
			if err != nil {
				return nil, err
			}
			after = y.x.ID
		}
		if err := e.S.MoveItem(e.ctx, x.p, x.x, after); err != nil {
			return nil, err
		}
		l, err := e.S.ProjectItems(e.ctx, x.p.ID, false)
		return F{"items": mem(wrap(l, func(y *core.ProjectItem) *item { return &item{x.p, y} }))}, err
	})
	rowed("updateProjectV2ItemFieldValue", "projectId fieldId value", "projectV2Item", func(e *E, x *item, in A) (F, error) {
		f, err := want[*field](e, in.str("fieldId"))
		if err != nil {
			return nil, err
		}
		v := in.in("value")
		var val any
		for _, k := range []string{"text", "date", "singleSelectOptionId", "iterationId"} {
			if v.has(k) {
				val = v.str(k)
			}
		}
		if v.has("number") {
			switch n := v.m["number"].(type) {
			case int64:
				val = float64(n)
			case int:
				val = float64(n)
			default:
				val = n
			}
		}
		return F{"projectV2Item": x}, e.S.SetItem(e.ctx, x.p, x.x, f.f, val)
	})
	rowed("clearProjectV2ItemFieldValue", "projectId fieldId", "projectV2Item", func(e *E, x *item, in A) (F, error) {
		f, err := want[*field](e, in.str("fieldId"))
		if err != nil {
			return nil, err
		}
		return F{"projectV2Item": x}, e.S.SetItem(e.ctx, x.p, x.x, f.f, nil)
	})
	options := func(f *core.ProjectField, in A) {
		if in.has("singleSelectOptions") {
			old := f.Options.V
			f.Options.V = nil
			for _, o := range in.ins("singleSelectOptions") {
				n := core.Option{ID: o.str("id"), Name: o.str("name"), Color: o.str("color"), Desc: o.str("description")}
				for _, x := range old {
					if n.ID == "" && x.Name == n.Name {
						n.ID = x.ID
					}
				}
				f.Options.V = append(f.Options.V, n)
			}
		}
		if in.has("iterationConfiguration") {
			c := in.in("iterationConfiguration")
			f.Options.V = nil
			for _, o := range c.ins("iterations") {
				f.Options.V = append(f.Options.V, core.Option{Name: o.str("title"), StartDate: o.str("startDate"), Duration: int(o.int("duration"))})
			}
		}
	}
	mut("createProjectV2Field", "projectId dataType name singleSelectOptions iterationConfiguration", "projectV2Field", func(e *E, in A) (F, error) {
		p, err := want[*core.Project](e, in.str("projectId"))
		if err != nil {
			return nil, err
		}
		f := &core.ProjectField{Name: in.str("name"), DataType: in.str("dataType")}
		options(f, in)
		return F{"projectV2Field": &field{p, f}}, e.S.SaveProjectField(e.ctx, p, f)
	})
	mut("updateProjectV2Field", "fieldId name singleSelectOptions iterationConfiguration", "projectV2Field", func(e *E, in A) (F, error) {
		f, err := want[*field](e, in.str("fieldId"))
		if err != nil {
			return nil, err
		}
		if s := in.str("name"); s != "" {
			f.f.Name = s
		}
		options(f.f, in)
		return F{"projectV2Field": f}, e.S.SaveProjectField(e.ctx, f.p, f.f)
	})
	mut("deleteProjectV2Field", "fieldId", "projectV2Field", func(e *E, in A) (F, error) {
		f, err := want[*field](e, in.str("fieldId"))
		if err != nil {
			return nil, err
		}
		return F{"projectV2Field": f}, e.S.DeleteProjectField(e.ctx, f.p, f.f)
	})
	link := func(name string, on bool) {
		mut(name, "projectId repositoryId", "repository", func(e *E, in A) (F, error) {
			p, err := want[*core.Project](e, in.str("projectId"))
			if err != nil {
				return nil, err
			}
			r, err := want[*core.Repo](e, in.str("repositoryId"))
			if err != nil {
				return nil, err
			}
			return F{"repository": r}, e.S.LinkProject(e.ctx, p, r, on)
		})
	}
	link("linkProjectV2ToRepository", true)
	link("unlinkProjectV2FromRepository", false)
	mut("createProjectV2View", "projectId name layout", "projectV2View", func(e *E, in A) (F, error) {
		p, err := want[*core.Project](e, in.str("projectId"))
		if err != nil {
			return nil, err
		}
		v := &core.ProjectView{Name: in.str("name"), Layout: strings.ToLower(strings.TrimSuffix(in.str("layout"), "_LAYOUT"))}
		return F{"projectV2View": &view{p, v}}, e.S.SaveProjectView(e.ctx, p, v)
	})
}
