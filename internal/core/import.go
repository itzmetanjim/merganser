package core

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// PutPull writes a pull request with its issue as it was on another server,
// without telling anybody. The commits have to be here.
func (a *Service) PutPull(ctx context.Context, r *Repo, i *Issue, p *Pull) error {
	g := a.Git(r)
	if p.BaseID == "" || !g.Has(p.BaseID) {
		b, err := g.Branch(p.BaseRef)
		if err != nil {
			if b, err = g.Branch(r.Branch); err != nil {
				return err
			}
		}
		// After a merge the head is part of the base, so go back to where they met.
		if p.BaseID = b; p.MergedAt != 0 && g.IsAncestor(ctx, p.HeadID, b) {
			if c, err := g.Commit(p.HeadID); err == nil && len(c.Parents) > 0 {
				p.BaseID = c.Parents[0]
			}
		}
	}
	if err := a.measure(ctx, g, p); err != nil {
		return err
	}
	p.Mergeable = "unknown"
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		p.RepoID, p.IssueID, p.Issue = r.ID, i.ID, i
		if p.ID != 0 {
			return db.Save(ctx, a.DB, p)
		}
		if err := db.Insert(ctx, a.DB, p); err != nil {
			return err
		}
		if err := g.UpdateRef(ctx, fmt.Sprintf("refs/pull/%d/head", i.Number), p.HeadID, "", "import"); err != nil {
			return err
		}
		return db.Insert(ctx, a.DB, &PullVersion{PullID: p.ID, Number: 1, HeadID: p.HeadID, BaseID: p.MergeBase, PusherID: i.AuthorID, CreatedAt: i.CreatedAt})
	})
}

// Links notes which issues an imported one speaks of.
func (a *Service) Links(ctx context.Context, r *Repo, i *Issue, text string, who, at int64) {
	a.crossRefs(ctx, r, i, text, a.UserByID(ctx, who), at)
}

// Settled brings the counts of a repository up to date after an import.
func (a *Service) Settled(ctx context.Context, r *Repo) error {
	for _, q := range []string{
		"UPDATE issues SET comments=(SELECT COUNT(*) FROM comments c WHERE c.kind='issue' AND c.subject_id=issues.id) WHERE repo_id=?",
		"UPDATE discussions SET comments=(SELECT COUNT(*) FROM comments c WHERE c.kind='discussion' AND c.subject_id=discussions.id) WHERE repo_id=?",
		"UPDATE milestones SET open_issues=(SELECT COUNT(*) FROM issues i WHERE i.milestone_id=milestones.id AND i.state='open'), closed_issues=(SELECT COUNT(*) FROM issues i WHERE i.milestone_id=milestones.id AND i.state='closed') WHERE repo_id=?",
	} {
		if _, err := a.DB.Exec(ctx, q, r.ID); err != nil {
			return err
		}
	}
	top := int64(0)
	for _, t := range []string{"issues", "discussions"} {
		n, err := a.DB.Int(ctx, "SELECT COALESCE(MAX(number),0) FROM "+t+" WHERE repo_id=?", r.ID)
		if err != nil {
			return err
		}
		top = max(top, n)
	}
	if _, err := a.DB.Exec(ctx, "UPDATE repos SET next_number=? WHERE id=? AND next_number<=?", top+1, r.ID, top); err != nil {
		return err
	}
	a.recount(ctx, r, "open_issues")
	a.recount(ctx, r, "open_pulls")
	return a.Later(ctx, "repo-info", fmt.Sprint(r.ID), r.ID, 0)
}

// Person finds who an account on another server is here: somebody it was
// handed to, or a stand-in with its name.
func (a *Service) Person(ctx context.Context, login, host, address string) (*User, error) {
	if s := a.Get(ctx, "person:"+lower(address)); s != "" {
		var id int64
		fmt.Sscan(s, &id)
		if u := a.UserByID(ctx, id); u.ID == id && id != 0 {
			return u, nil
		}
	}
	// Somebody that server knows from a third one is called NAME-THIRD there.
	name := strings.NewReplacer("[bot]", ".bot", " ", "-", "@", "-", ":", "-").Replace(login)
	name = name[:min(len(name), 64)]
	return a.SaveRemote(ctx, &User{Login: strings.TrimRight(name, "-.") + "@" + host, Host: host, ActorURL: address})
}

// peopleColumns say who did something.
var peopleColumns = strings.Fields(`issues.author_id issues.closed_by pulls.head_owner_id pulls.merged_by comments.author_id reviews.author_id reviews.dismissed_by issue_events.actor_id
	releases.author_id assets.uploader_id discussions.author_id discussions.answered_by milestones.creator_id pull_versions.pusher_id edits.editor_id threads.resolved_by uploads.user_id`)

// HandOver gives everything that a stand-in for somebody on another server did
// to an account here, now and in later imports.
func (a *Service) HandOver(ctx context.Context, from, to *User) error {
	if v := From(ctx); v.User == nil || !v.User.Admin {
		return ErrForbidden
	}
	if !from.Remote() || to.Remote() || to.Kind != KindUser {
		return Bad(422, "Only what somebody from another server did can be given to a person here.")
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, tc := range peopleColumns {
			t, c, _ := strings.Cut(tc, ".")
			if _, err := a.DB.Exec(ctx, "UPDATE "+t+" SET "+c+"=? WHERE "+c+"=?", to.ID, from.ID); err != nil {
				return err
			}
		}
		for _, tc := range []string{"issue_assignees.issue_id", "review_requests.issue_id", "reactions.kind,subject_id,content", "subscriptions.kind,subject_id"} {
			t, cs, _ := strings.Cut(tc, ".")
			same := ""
			for _, c := range strings.Split(cs, ",") {
				same += " AND x." + c + "=" + t + "." + c
			}
			if _, err := a.DB.Exec(ctx, "UPDATE "+t+" SET user_id=? WHERE user_id=? AND NOT EXISTS (SELECT 1 FROM "+t+" x WHERE x.user_id=?"+same+")", to.ID, from.ID, to.ID); err != nil {
				return err
			}
			if _, err := a.DB.Exec(ctx, "DELETE FROM "+t+" WHERE user_id=?", from.ID); err != nil {
				return err
			}
		}
		for _, at := range []string{from.ActorURL, from.Website} { // an import knows people by their page
			if w, err := url.Parse(at); err == nil && at != "" && strings.EqualFold(w.Host, from.Host) {
				if err := a.Set(ctx, "person:"+lower(at), fmt.Sprint(to.ID), 0); err != nil {
					return err
				}
			}
		}
		a.Audit(ctx, 0, 0, "user.hand_over", map[string]any{"from": from.Login, "to": to.Login})
		if from.ActorKey != "" { // still somebody over there, who may write again
			return nil
		}
		_, err := a.DB.Exec(ctx, "DELETE FROM users WHERE id=?", from.ID)
		db.After(ctx, func() { a.users.Delete(from.ID) })
		return err
	})
}
