package web

import (
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/emoji"
)

// Hint is something that fits what is being typed.
type Hint struct {
	Text  string `json:"t"`
	Sub   string `json:"s,omitempty"`
	Image string `json:"i,omitempty"`
	Emoji string `json:"e,omitempty"`
	Value string `json:"v,omitempty"`
}

// complete finds people for @, issues for # and pictures for :.
func (w *Web) complete(p *Page) error {
	q := strings.ToLower(p.Q("q"))
	out := []Hint{}
	var repo *core.Repo
	if a, b, ok := strings.Cut(p.Q("repo"), "/"); ok {
		repo, _ = w.S.Repo(p.Ctx, a, b, core.Read, "")
	}
	like := strings.NewReplacer("%", "", "_", `\_`, `\`, "").Replace(q)
	switch p.Q("kind") {
	case "@":
		add := func(l []*core.User) {
			for _, u := range l {
				if len(out) < 7 {
					out = append(out, Hint{Text: u.Login, Sub: u.Name, Image: avatarURL(u)})
				}
			}
		}
		seen := "0"
		if repo != nil {
			// Those who took part come first.
			l, err := db.Many[core.User](p.Ctx, w.S.DB, `WHERE t.status='active' AND (t.lower_login LIKE ? ESCAPE '\' OR LOWER(t.name) LIKE ? ESCAPE '\') AND t.id IN (SELECT author_id FROM issues WHERE repo_id=? UNION SELECT author_id FROM comments WHERE repo_id=? UNION SELECT user_id FROM collaborators WHERE repo_id=?) ORDER BY t.seen_at DESC LIMIT 7`, like+"%", "%"+like+"%", repo.ID, repo.ID, repo.ID)
			if err != nil {
				return err
			}
			add(l)
			for _, u := range l {
				seen += "," + strconv.FormatInt(u.ID, 10)
			}
			if o := w.S.Owner(p.Ctx, repo); o.IsOrg() && w.S.IsMember(p.Ctx, o.ID, p.User.ID) {
				ts, _ := db.Many[core.Team](p.Ctx, w.S.DB, `WHERE t.org_id=? AND t.slug LIKE ? ESCAPE '\' ORDER BY t.slug LIMIT 3`, o.ID, like+"%")
				for _, t := range ts {
					out = append(out, Hint{Text: o.Login + "/" + t.Slug, Sub: t.Name})
				}
			}
		}
		if q != "" {
			l, err := db.Many[core.User](p.Ctx, w.S.DB, `WHERE t.status='active' AND (t.lower_login LIKE ? ESCAPE '\' OR LOWER(t.name) LIKE ? ESCAPE '\') AND t.id NOT IN (`+seen+`) ORDER BY LENGTH(t.login), t.login LIMIT 7`, like+"%", like+"%")
			if err != nil {
				return err
			}
			add(l)
		}
	case "#":
		if repo == nil {
			break
		}
		f := core.IssueFilter{Repo: repo.ID, Sort: "updated", Per: 7, Page: 1, Text: q}
		if n, err := strconv.ParseInt(q, 10, 64); err == nil {
			f.Text, f.Where, f.Args = "", "CAST(t.number AS TEXT) LIKE ?", []any{strconv.FormatInt(n, 10) + "%"}
		}
		l, _, err := w.S.Issues(p.Ctx, f)
		if err != nil {
			return err
		}
		for _, i := range l {
			out = append(out, Hint{Text: itoa(i.Number), Sub: i.Title})
		}
	case ":":
		for pass := 0; pass < 2; pass++ {
			for _, n := range emoji.Names() {
				if len(out) < 7 && strings.HasPrefix(n, q) == (pass == 0) && strings.Contains(n, q) {
					if e := emoji.Get(n); e != "" {
						out = append(out, Hint{Text: n, Emoji: e, Value: e})
					}
				}
			}
		}
	}
	return p.JSON(200, out)
}
