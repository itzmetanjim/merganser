package importer

import (
	"context"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

type sayingJSON struct {
	ID, Body, URL        string
	CreatedAt, UpdatedAt stamp
	Author               *struct{ Login, URL string }
	Replies              struct{ Nodes []sayingJSON }
}

func (u *run) by(ctx context.Context, a *struct{ Login, URL string }) int64 {
	if a == nil {
		return 0
	}
	return u.person(ctx, &userJSON{Login: a.Login, HTMLURL: a.URL})
}

// discussions are only in the GraphQL API.
func (u *run) discussions(ctx context.Context) error {
	s := u.x.S
	if !s.Cfg.Components.Discussions {
		return nil
	}
	if u.c.token == "" {
		return core.Bad(422, "Discussions can only be read with a token.")
	}
	kinds := map[string]int64{}
	first := true
	n, after := 0, any(nil)
	for {
		var d struct {
			Repository struct {
				Discussions struct {
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
					Nodes []struct {
						Number                                         int64
						Title, Body, StateReason                       string
						CreatedAt, UpdatedAt, ClosedAt, AnswerChosenAt stamp
						Closed, Locked                                 bool
						Author, AnswerChosenBy                         *struct{ Login, URL string }
						Answer                                         *struct{ ID string }
						Category                                       struct {
							Name, Slug, Emoji, Description string
							IsAnswerable                   bool
						}
						Comments struct{ Nodes []sayingJSON }
					}
				}
			}
		}
		const said = `id body url createdAt updatedAt author{login url}`
		err := u.c.graph(ctx, `query($o:String!,$n:String!,$c:String){repository(owner:$o,name:$n){discussions(first:25,after:$c,orderBy:{field:CREATED_AT,direction:ASC}){pageInfo{hasNextPage endCursor} nodes{
			number title body createdAt updatedAt closedAt closed locked stateReason author{login url} answer{id} answerChosenAt answerChosenBy{login url} category{name slug emoji description isAnswerable}
			comments(first:100){nodes{`+said+` replies(first:100){nodes{`+said+`}}}}}}}}`, M{"o": u.c.Owner, "n": u.c.Name, "c": after}, &d)
		if err != nil {
			return err
		}
		for _, j := range d.Repository.Discussions.Nodes {
			if first {
				first = false
				if !s.DB.Has(ctx, "SELECT 1 FROM discussions WHERE repo_id=?", u.r.ID) {
					s.DB.Exec(ctx, "DELETE FROM categories WHERE repo_id=?", u.r.ID) // theirs come instead
				}
				old, _ := db.Many[core.Category](ctx, s.DB, "WHERE t.repo_id=?", u.r.ID)
				for _, k := range old {
					kinds[k.Slug] = k.ID
				}
			}
			k := or(j.Category.Slug, core.Slug(j.Category.Name))
			if kinds[k] == 0 {
				c := &core.Category{RepoID: u.r.ID, Name: j.Category.Name, Slug: k, Emoji: j.Category.Emoji, Desc: j.Category.Description, Format: "open", CreatedAt: db.Now(), UpdatedAt: db.Now()}
				if j.Category.IsAnswerable {
					c.Format = "answer"
				} else if strings.EqualFold(c.Name, "announcements") {
					c.Format = "announcement"
				}
				if err := db.Insert(ctx, s.DB, c); err != nil {
					return err
				}
				kinds[k] = c.ID
			}
			x, err := db.One[core.Discussion](ctx, s.DB, "WHERE t.repo_id=? AND t.number=?", u.r.ID, j.Number)
			if err != nil {
				if s.DB.Has(ctx, "SELECT 1 FROM issues WHERE repo_id=? AND number=?", u.r.ID, j.Number) {
					continue
				}
				x = &core.Discussion{RepoID: u.r.ID, Number: j.Number, AuthorID: u.by(ctx, j.Author), CreatedAt: int64(j.CreatedAt)}
			} else if x.CreatedAt != int64(j.CreatedAt) {
				continue // another one that was started here
			}
			x.CategoryID, x.Title, x.Body, x.UpdatedAt, x.ClosedAt, x.Locked = kinds[k], j.Title, u.words(ctx, j.Body), int64(j.UpdatedAt), int64(j.ClosedAt), j.Locked
			if x.State = "open"; j.Closed {
				x.State, x.Reason = "closed", strings.ToLower(j.StateReason)
			}
			x.AnsweredBy, x.AnsweredAt = u.by(ctx, j.AnswerChosenBy), int64(j.AnswerChosenAt)
			if x.ID != 0 {
				err = db.Save(ctx, s.DB, x)
			} else {
				err = db.Insert(ctx, s.DB, x)
			}
			if err != nil {
				return err
			}
			say := func(m sayingJSON, up int64) (int64, error) {
				c, err := db.One[core.Comment](ctx, s.DB, "WHERE t.repo_id=? AND t.remote_url=?", u.r.ID, m.URL)
				if err != nil {
					c = &core.Comment{Kind: core.OnDiscussion, RepoID: u.r.ID, SubjectID: x.ID, RemoteURL: m.URL, AuthorID: u.by(ctx, m.Author), ReplyTo: up, CreatedAt: int64(m.CreatedAt)}
				}
				c.Body, c.UpdatedAt = u.words(ctx, m.Body), int64(m.UpdatedAt)
				if j.Answer != nil && j.Answer.ID == m.ID {
					c.Answer = true
				}
				if c.ID != 0 {
					err = db.Save(ctx, s.DB, c, "body", "updated_at", "answer")
				} else {
					err = db.Insert(ctx, s.DB, c)
				}
				if c.Answer && err == nil {
					_, err = s.DB.Exec(ctx, "UPDATE discussions SET answer_id=? WHERE id=?", c.ID, x.ID)
				}
				return c.ID, err
			}
			for _, m := range j.Comments.Nodes {
				id, err := say(m, 0)
				if err != nil {
					return err
				}
				for _, a := range m.Replies.Nodes {
					if _, err := say(a, id); err != nil {
						return err
					}
				}
			}
			n++
			u.tick(ctx, "Discussions: %d", n)
		}
		p := d.Repository.Discussions.PageInfo
		if !p.HasNextPage {
			break
		}
		after = p.EndCursor
	}
	u.report("Discussions", n, "")
	return nil
}
