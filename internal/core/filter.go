package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// SearchDiscussions finds discussions in every repository that the viewer may
// see.
func (a *Service) SearchDiscussions(ctx context.Context, s string, page, per int) ([]*Discussion, int, error) {
	if !a.Cfg.Components.Discussions {
		return nil, 0, nil
	}
	vis, args := a.VisibleRepos(ctx)
	q := "WHERE t.repo_id IN (SELECT t.id FROM repos t WHERE " + vis + ")"
	add := func(not bool, c string, v ...any) {
		if not {
			c = "NOT (" + c + ")"
		}
		q += " AND (" + c + ")"
		args = append(args, v...)
	}
	pq := ParseQuery(s)
	order := "t.updated_at DESC"
	for _, w := range pq.Words {
		w = "%" + lower(likeEscape(w)) + "%"
		add(false, "LOWER(t.title) LIKE ? OR LOWER(t.body) LIKE ?", w, w)
	}
	for _, p := range pq.Parts {
		v := lower(p.Value)
		switch p.Key {
		case "repo":
			o, n, _ := strings.Cut(v, "/")
			add(p.Not, "t.repo_id IN (SELECT r.id FROM repos r JOIN users u ON u.id=r.owner_id WHERE u.lower_login=? AND r.lower_name=?)", o, n)
		case "org", "user":
			add(p.Not, "t.repo_id IN (SELECT r.id FROM repos r JOIN users u ON u.id=r.owner_id WHERE u.lower_login=?)", v)
		case "author", "commenter":
			v = strings.TrimPrefix(v, "@")
			id := int64(-1)
			if v == "me" {
				id = From(ctx).ID()
			} else if u, err := a.UserByLogin(ctx, v); err == nil {
				id = u.ID
			}
			if p.Key == "author" {
				add(p.Not, "t.author_id=?", id)
			} else {
				add(p.Not, "t.id IN (SELECT subject_id FROM comments WHERE kind='discussion' AND author_id=?)", id)
			}
		case "is", "state":
			switch v {
			case "open", "closed":
				add(p.Not, "t.state=?", v)
			case "answered":
				add(p.Not, "t.answer_id>0")
			case "unanswered":
				add(p.Not, "t.answer_id=0 AND t.category_id IN (SELECT id FROM categories WHERE format='answer')")
			case "locked":
				add(p.Not, "t.locked=1")
			case "pinned":
				add(p.Not, "t.pinned=1")
			}
		case "category":
			add(p.Not, "t.category_id IN (SELECT id FROM categories WHERE LOWER(name)=? OR slug=?)", v, v)
		case "label":
			add(p.Not, "t.id IN (SELECT discussion_id FROM discussion_labels dl JOIN labels l ON l.id=dl.label_id WHERE l.lower_name=?)", v)
		case "sort":
			if o := map[string]string{"created": "t.id DESC", "created-desc": "t.id DESC", "created-asc": "t.id", "updated-asc": "t.updated_at", "comments": "t.comments DESC", "comments-desc": "t.comments DESC", "interactions-desc": "t.votes DESC"}[v]; o != "" {
				order = o
			}
		}
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM discussions t "+q, args...)
	if err != nil {
		return nil, 0, err
	}
	l, err := db.Many[Discussion](ctx, a.DB, fmt.Sprintf("%s ORDER BY %s, t.id DESC LIMIT %d OFFSET %d", q, order, per, max(0, page-1)*per), args...)
	return l, int(n), err
}

// FilterItems keeps the rows of a project that match a filter like
// status:"In progress" -label:bug assignee:@me.
func (a *Service) FilterItems(ctx context.Context, p *Project, l []*ProjectItem, s string) ([]*ProjectItem, error) {
	q := ParseQuery(s)
	fs, err := a.ProjectFields(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, x := range l {
		if x.IssueID != 0 {
			ids = append(ids, x.IssueID)
		}
	}
	issues := map[int64]*Issue{}
	if len(ids) > 0 {
		is, err := db.Many[Issue](ctx, a.DB, "WHERE t.id IN (?)", ids)
		if err != nil {
			return nil, err
		}
		for _, i := range is {
			issues[i.ID] = i
		}
	}
	labels, _ := a.IssueLabels(ctx, ids...)
	people, _ := a.Assignees(ctx, ids...)
	merged := map[int64]bool{}
	drafts := map[int64]bool{}
	var is []*Issue
	for _, i := range issues {
		is = append(is, i)
	}
	if ps, err := a.PullsOf(ctx, is); err == nil {
		for id, p := range ps {
			merged[id], drafts[id] = p.Merged(), p.Draft
		}
	}
	slug := func(s string) string { return strings.ReplaceAll(lower(s), " ", "-") }
	value := func(x *ProjectItem, k string) []string {
		i := issues[x.IssueID]
		switch k {
		case "is", "type", "state":
			if i == nil {
				return []string{"draft", "open"}
			}
			out := []string{"issue", i.State}
			if i.IsPull {
				out = []string{"pr", i.State}
				if merged[i.ID] {
					out = []string{"pr", "merged", "closed"}
				}
				if drafts[i.ID] {
					out = append(out, "draft")
				}
			}
			return out
		case "assignee", "assignees":
			var out []string
			if i != nil {
				for _, u := range people[i.ID] {
					out = append(out, u.Lower)
				}
			}
			return out
		case "label", "labels":
			var out []string
			if i != nil {
				for _, l := range labels[i.ID] {
					out = append(out, l.Lower)
				}
			}
			return out
		case "repo", "repository":
			if i != nil {
				if r, err := a.RepoByID(ctx, i.RepoID); err == nil {
					return []string{lower(r.Full()), r.Lower}
				}
			}
			return nil
		case "milestone":
			if i != nil && i.MilestoneID != 0 {
				if m, err := db.ByID[Milestone](ctx, a.DB, i.MilestoneID); err == nil {
					return []string{lower(m.Title)}
				}
			}
			return nil
		case "reason":
			if i != nil {
				return []string{strings.ReplaceAll(i.Reason, "_", " ")}
			}
			return nil
		case "title":
			if i != nil {
				return []string{lower(i.Title)}
			}
			return []string{lower(x.Title)}
		}
		for _, f := range fs {
			if slug(f.Name) == slug(k) {
				if v := x.Value(f); v != "" {
					return []string{lower(v)}
				}
			}
		}
		return nil
	}
	match := func(have []string, want string) bool {
		if want == "" || want == "*" {
			return len(have) > 0
		}
		for _, w := range strings.Split(want, ",") {
			w = strings.Trim(lower(strings.TrimSpace(w)), `"`)
			if w == "@me" || w == "me" {
				if u := From(ctx).User; u != nil {
					w = u.Lower
				}
			}
			for _, h := range have {
				if h == w || strings.Contains(w, "*") && wild(w, h) {
					return true
				}
				if x, err := strconv.ParseFloat(h, 64); err == nil {
					for _, op := range []string{">=", "<=", ">", "<"} {
						if n, ok := strings.CutPrefix(w, op); ok {
							if y, err := strconv.ParseFloat(n, 64); err == nil {
								if op == ">=" && x >= y || op == "<=" && x <= y || op == ">" && x > y || op == "<" && x < y {
									return true
								}
							}
							break
						}
					}
				} else if len(h) == 10 && h[4] == '-' {
					for _, op := range []string{">=", "<=", ">", "<"} {
						if n, ok := strings.CutPrefix(w, op); ok {
							if op == ">=" && h >= n || op == "<=" && h <= n || op == ">" && h > n || op == "<" && h < n {
								return true
							}
							break
						}
					}
				}
			}
		}
		return false
	}
	return slices.DeleteFunc(slices.Clone(l), func(x *ProjectItem) bool {
		for _, w := range q.Words {
			if !strings.Contains(value(x, "title")[0], lower(w)) {
				return true
			}
		}
		for _, c := range q.Parts {
			k, v, not := lower(c.Key), c.Value, c.Not
			if k == "no" {
				k, v, not = lower(v), "", !not
			} else if k == "has" {
				k, v = lower(v), ""
			}
			if match(value(x, k), v) == not {
				return true
			}
		}
		return false
	}), nil
}

// wild matches text with stars.
func wild(p, s string) bool {
	parts := strings.Split(p, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i, x := range parts[1:] {
		if i == len(parts)-2 {
			return strings.HasSuffix(s, x)
		}
		j := strings.Index(s, x)
		if j < 0 {
			return false
		}
		s = s[j+len(x):]
	}
	return true
}

// LinkBranch makes a branch for work on an issue and remembers which one.
func (a *Service) LinkBranch(ctx context.Context, i *Issue, r *Repo, branch, from string) error {
	if _, err := a.CreateBranch(ctx, r, branch, from); err != nil {
		return err
	}
	a.addEvent(ctx, i, a.actor(ctx), "connected", "", map[string]any{"branch": branch, "repo": r.ID})
	return nil
}

// MarkViewed notes that the viewer has looked at a file of a pull request. The
// mark lapses when the file changes.
func (a *Service) MarkViewed(ctx context.Context, r *Repo, p *Pull, path string, on bool) error {
	u, err := NeedUser(ctx)
	if err != nil {
		return err
	}
	if !on {
		_, err = a.DB.Exec(ctx, "DELETE FROM viewed_files WHERE issue_id=? AND user_id=? AND path=?", p.IssueID, u.ID, path)
		return err
	}
	id := ""
	if e, err := a.Git(r).Entry(ctx, p.HeadID, path); err == nil && e != nil {
		id = e.ID
	}
	_, err = a.DB.Exec(ctx, "INSERT INTO viewed_files (issue_id,user_id,path,blob_id) VALUES (?,?,?,?) ON CONFLICT (issue_id,user_id,path) DO UPDATE SET blob_id=excluded.blob_id", p.IssueID, u.ID, path, id)
	return err
}

// ViewedFiles gives the files the viewer has marked, with their content then.
func (a *Service) ViewedFiles(ctx context.Context, p *Pull) map[string]string {
	out := map[string]string{}
	a.DB.Rows(ctx, "SELECT path, blob_id FROM viewed_files WHERE issue_id=? AND user_id=?", []any{p.IssueID, From(ctx).ID()}, func(scan func(...any) error) error {
		var k, v string
		err := scan(&k, &v)
		out[k] = v
		return err
	})
	return out
}

// SetChecks fills in the required checks from loose values.
func (c *ClassicSettings) SetChecks(m map[string]any) {
	b, _ := json.Marshal(map[string]any{"required_status_checks": m})
	c.Checks = nil
	json.Unmarshal(b, c)
}
