package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Query is a parsed search: words plus key:value parts.
type Query struct {
	Words []string
	Parts []Part
}

// Part is a qualifier such as label:bug or -is:open.
type Part struct {
	Key, Value string
	Not        bool
}

// ParseQuery splits a search the way people type it.
func ParseQuery(s string) Query {
	var q Query
	for _, w := range splitQuery(s) {
		not := false
		body := w
		if strings.HasPrefix(body, "-") && len(body) > 1 {
			not, body = true, body[1:]
		}
		k, v, ok := strings.Cut(body, ":")
		if ok && v != "" && !strings.HasPrefix(k, `"`) && regexpKey.MatchString(k) {
			q.Parts = append(q.Parts, Part{lower(k), strings.Trim(v, `"`), not})
			continue
		}
		switch w {
		case "AND", "OR", "NOT":
			continue
		}
		q.Words = append(q.Words, strings.Trim(w, `"`))
	}
	return q
}

var regexpKey = regexp.MustCompile(`^[A-Za-z][A-Za-z-]*(\.[A-Za-z0-9_-]+)?$`)

func splitQuery(s string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for _, c := range s {
		if c == '"' {
			quoted = !quoted
		}
		if (c == ' ' || c == '\t' || c == '\n') && !quoted {
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteRune(c)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// Get gives the last value of a qualifier.
func (q Query) Get(k string) string {
	v := ""
	for _, p := range q.Parts {
		if p.Key == k && !p.Not {
			v = p.Value
		}
	}
	return v
}

// Text joins the words.
func (q Query) Text() string { return strings.Join(q.Words, " ") }

// compare turns ">=5", "1..3" or "*..2026-01-01" into conditions on a column.
func compare(col, v string, parse func(string, bool) (int64, bool)) (string, []any, bool) {
	if lo, hi, ok := strings.Cut(v, ".."); ok {
		var c []string
		var args []any
		if lo != "*" && lo != "" {
			n, ok := parse(lo, false)
			if !ok {
				return "", nil, false
			}
			c, args = append(c, col+">=?"), append(args, n)
		}
		if hi != "*" && hi != "" {
			n, ok := parse(hi, true)
			if !ok {
				return "", nil, false
			}
			c, args = append(c, col+"<=?"), append(args, n)
		}
		if len(c) == 0 {
			return "1=1", nil, true
		}
		return strings.Join(c, " AND "), args, true
	}
	for _, op := range []string{">=", "<=", ">", "<"} {
		if s, ok := strings.CutPrefix(v, op); ok {
			n, ok := parse(s, op == ">" || op == "<=")
			return col + op + "?", []any{n}, ok
		}
	}
	lo, ok := parse(v, false)
	hi, _ := parse(v, true)
	return col + ">=? AND " + col + "<=?", []any{lo, hi}, ok
}

func asNumber(s string, _ bool) (int64, bool) {
	mul := int64(1)
	if strings.HasSuffix(lower(s), "k") {
		mul, s = 1000, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n * mul, err == nil
}

// asDate reads a day or a moment. end asks for the last second of the day.
func asDate(s string, end bool) (int64, bool) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		if end {
			return t.Unix() + 86399, true
		}
		return t.Unix(), true
	}
	t := ParseTime(s)
	if t == 0 && strings.HasPrefix(s, "@today") {
		n := time.Now().UTC().Truncate(24 * time.Hour)
		if d, ok := strings.CutPrefix(s, "@today-"); ok && len(d) > 1 {
			c, _ := strconv.Atoi(d[:len(d)-1])
			n = n.AddDate(0, 0, -c*map[byte]int{'d': 1, 'w': 7, 'm': 30, 'y': 365}[d[len(d)-1]])
		}
		return n.Unix(), true
	}
	return t, t != 0
}

// plainSearch turns a search without operators into a filter. Repository
// limits it further when it isn't zero.
func (a *Service) plainSearch(ctx context.Context, s string, repo int64) (IssueFilter, error) {
	q := ParseQuery(s)
	f := IssueFilter{Repo: repo, State: "all", Text: q.Text()}
	bad := func(k, v string) error {
		return Invalid("Search", "q", "invalid", "The search uses %s:%s, which can't be found or read.", k, v)
	}
	user := func(v string) (int64, error) {
		if v = strings.TrimPrefix(v, "@"); v == "me" {
			if id := From(ctx).ID(); id != 0 {
				return id, nil
			}
			return 0, ErrLogin
		}
		v = strings.TrimPrefix(v, "app/")
		u, err := a.UserByLogin(ctx, v)
		if err != nil {
			if u, err = a.UserByLogin(ctx, v+"[bot]"); err != nil {
				return 0, bad("user", v)
			}
		}
		return u.ID, nil
	}
	where := func(c string, args ...any) {
		if f.Where != "" {
			f.Where += " AND "
		}
		f.Where += "(" + c + ")"
		f.Args = append(f.Args, args...)
	}
	var repos, owners []int64
	scoped := false
	yes, no := true, false
	for _, p := range q.Parts {
		var err error
		v := p.Value
		not := func(c string, args ...any) {
			if p.Not {
				c = "NOT (" + c + ")"
			}
			where(c, args...)
		}
		switch p.Key {
		case "is", "type", "state":
			on := !p.Not
			switch lower(v) {
			case "issue":
				f.Pull = map[bool]*bool{true: &no, false: &yes}[on]
			case "pr", "pull-request":
				f.Pull = map[bool]*bool{true: &yes, false: &no}[on]
			case "open", "closed":
				if f.State = lower(v); !on {
					f.State = map[string]string{"open": "closed", "closed": "open"}[f.State]
				}
			case "merged", "unmerged":
				if on == (lower(v) == "merged") {
					f.State = "merged"
				} else {
					where("t.id NOT IN (SELECT issue_id FROM pulls WHERE merged_at>0)")
				}
			case "draft":
				f.Draft = &on
			case "locked", "unlocked":
				where("t.locked=?", on == (lower(v) == "locked"))
			case "public", "private", "internal":
				not("t.repo_id IN (SELECT id FROM repos WHERE visibility=?)", lower(v))
			case "queued":
				not("t.id IN (SELECT issue_id FROM merge_queue)")
			case "blocked":
				not("t.id IN (SELECT l.to_id FROM issue_links l JOIN issues o ON o.id=l.from_id WHERE l.kind='blocks' AND o.state='open')")
			default:
				if p.Key == "type" {
					not("t.type_id IN (SELECT id FROM issue_types WHERE LOWER(name)=?)", lower(v))
				} else {
					return f, bad(p.Key, v)
				}
			}
		case "author", "assignee", "mentions", "involves", "commenter", "review-requested", "user-review-requested", "reviewed-by":
			if v == "*" && p.Key == "assignee" {
				f.Assignee = -2
				continue
			}
			id, e := user(v)
			if e != nil {
				return f, e
			}
			switch p.Key {
			case "author":
				not("t.author_id=?", id)
			case "assignee":
				not("t.id IN (SELECT issue_id FROM issue_assignees WHERE user_id=?)", id)
			case "commenter":
				not("t.id IN (SELECT subject_id FROM comments WHERE kind IN ('issue','review') AND pending=0 AND author_id=?)", id)
			case "mentions":
				f.Mentioned = id
			case "involves":
				f.Involves = id
			case "reviewed-by":
				f.Reviewed = id
			default:
				f.ReviewBy = id
			}
		case "label":
			for _, n := range strings.Split(v, ",") {
				if n = strings.Trim(n, `"`); p.Not {
					f.NoLabel = append(f.NoLabel, n)
				} else if strings.Contains(v, ",") {
					continue
				} else {
					f.Labels = append(f.Labels, n)
				}
			}
			if !p.Not && strings.Contains(v, ",") {
				var l []string
				for _, n := range strings.Split(v, ",") {
					l = append(l, lower(strings.Trim(n, `"`)))
				}
				where("t.id IN (SELECT il.issue_id FROM issue_labels il JOIN labels l ON l.id=il.label_id WHERE l.lower_name IN (?))", l)
			}
		case "milestone":
			not("t.milestone_id IN (SELECT id FROM milestones WHERE LOWER(title)=?)", lower(v))
		case "no":
			switch v {
			case "assignee":
				f.Assignee = -1
			case "label", "milestone", "project", "type":
				not(map[string]string{"label": "t.id NOT IN (SELECT issue_id FROM issue_labels)", "milestone": "t.milestone_id=0", "project": "t.id NOT IN (SELECT issue_id FROM project_items)", "type": "t.type_id=0"}[v])
			default:
				return f, bad(p.Key, v)
			}
		case "head":
			f.Head = v
		case "base":
			f.Base = v
		case "review":
			f.Review = strings.ReplaceAll(lower(v), "-", "_")
		case "draft":
			on := v == "true"
			f.Draft = &on
		case "reason":
			not("t.reason=?", strings.ReplaceAll(strings.ReplaceAll(lower(v), " ", "_"), "-", "_"))
		case "linked":
			not(map[string]string{"pr": "t.id IN (SELECT e.issue_id FROM issue_events e JOIN issues s ON s.pull=1 AND e.data LIKE '%\"source\":' || s.id || '}%' WHERE e.event='cross-referenced')", "issue": "t.pull=1 AND EXISTS (SELECT 1 FROM issue_events e WHERE e.event='cross-referenced' AND e.data LIKE '%\"source\":' || t.id || '}%')"}[v])
		case "parent-issue":
			_, n, _ := strings.Cut(v, "#")
			not("t.parent_id IN (SELECT id FROM issues WHERE number=?)", int64(must(asNumber(n, false))))
		case "in":
			f.InTitle = v == "title"
		case "repo":
			o, n, ok := strings.Cut(v, "/")
			if !ok {
				return f, bad(p.Key, v)
			}
			scoped = true
			r, e := a.FindRepo(ctx, o, n)
			if e != nil || a.Need(ctx, r, Read, "metadata") != nil {
				return f, Invalid("Search", "q", "invalid", "The listed users and repositories cannot be searched either because the resources do not exist or you do not have permission to view them.")
			}
			if p.Not {
				where("t.repo_id<>?", r.ID)
				scoped = len(repos) > 0
			} else {
				repos = append(repos, r.ID)
			}
		case "org", "user", "owner":
			id, e := user(v)
			if e != nil {
				return f, Invalid("Search", "q", "invalid", "The listed users and repositories cannot be searched either because the resources do not exist or you do not have permission to view them.")
			}
			if p.Not {
				where("t.repo_id NOT IN (SELECT id FROM repos WHERE owner_id=?)", id)
			} else {
				owners = append(owners, id)
			}
		case "archived":
			where("t.repo_id IN (SELECT id FROM repos WHERE archived=?)", v == "true")
		case "created", "updated", "closed":
			c, args, ok := compare("t."+p.Key+"_at", v, asDate)
			if !ok {
				return f, bad(p.Key, v)
			}
			not(c, args...)
		case "merged":
			c, args, ok := compare("merged_at", v, asDate)
			if !ok {
				return f, bad(p.Key, v)
			}
			where("t.id IN (SELECT issue_id FROM pulls WHERE merged_at>0 AND "+c+")", args...)
		case "comments", "interactions", "reactions":
			col := "t.comments"
			if p.Key == "reactions" {
				col = "(SELECT COUNT(*) FROM reactions r WHERE r.kind='issue' AND r.subject_id=t.id)"
			}
			c, args, ok := compare(col, v, asNumber)
			if !ok {
				return f, bad(p.Key, v)
			}
			not(c, args...)
		case "sha", "head-sha":
			not("t.id IN (SELECT issue_id FROM pulls WHERE head_id LIKE ? OR merge_id LIKE ?)", likeEscape(v)+"%", likeEscape(v)+"%")
		case "project":
			o, n, _ := strings.Cut(v, "/")
			id, e := user(o)
			if e != nil {
				return f, e
			}
			num, _ := strconv.ParseInt(n, 10, 64)
			not("t.id IN (SELECT i.issue_id FROM project_items i JOIN projects p ON p.id=i.project_id WHERE p.owner_id=? AND p.number=?)", id, num)
		case "sort":
			k, d, _ := strings.Cut(v, "-")
			f.Sort, f.Asc = k, d == "asc"
		case "status", "language", "team", "team-review-requested", "author-date":
			if p.Key == "status" && f.Pull != &no {
				ids := map[string][]string{"success": {"success"}, "failure": {"failure", "error"}, "pending": {"pending"}}[v]
				not("t.id IN (SELECT p.issue_id FROM pulls p JOIN statuses s ON s.repo_id=p.repo_id AND s.commit_id=p.head_id WHERE s.state IN (?)) OR t.id IN (SELECT p.issue_id FROM pulls p JOIN check_runs c ON c.repo_id=p.repo_id AND c.head_id=p.head_id WHERE c.conclusion IN (?))", ids, ids)
			}
		default:
			f.Text = strings.TrimSpace(f.Text + " " + p.Key + ":" + v)
		}
		if err != nil {
			return f, err
		}
	}
	if len(repos) > 0 || scoped && repo == 0 && len(owners) == 0 {
		where("t.repo_id IN (?)", repos)
	}
	if len(owners) > 0 {
		where("t.repo_id IN (SELECT id FROM repos WHERE owner_id IN (?))", owners)
	}
	return f, nil
}

func must(n int64, _ bool) int64 { return n }

// SearchRepos finds repositories.
func (a *Service) SearchRepos(ctx context.Context, s, sort string, asc bool, page, per int) ([]*Repo, int, error) {
	q := ParseQuery(s)
	vis, args := a.VisibleRepos(ctx)
	w := "WHERE " + vis
	add := func(not bool, c string, v ...any) {
		if not {
			c = "NOT (" + c + ")"
		}
		w += " AND (" + c + ")"
		args = append(args, v...)
	}
	in := q.Get("in")
	for _, word := range q.Words {
		p := "%" + lower(likeEscape(word)) + "%"
		if o, n, ok := strings.Cut(word, "/"); ok {
			add(false, "t.lower_name LIKE ? AND t.owner_id IN (SELECT id FROM users WHERE lower_login LIKE ?)", "%"+lower(likeEscape(n))+"%", lower(likeEscape(o))+"%")
			continue
		}
		switch in {
		case "name":
			add(false, "t.lower_name LIKE ?", p)
		case "description":
			add(false, "LOWER(t.description) LIKE ?", p)
		case "topics":
			add(false, "t.topics LIKE ?", p)
		default:
			add(false, "t.lower_name LIKE ? OR LOWER(t.description) LIKE ? OR t.topics LIKE ? OR t.owner_id IN (SELECT id FROM users WHERE lower_login LIKE ?)", p, p, p, p)
		}
	}
	for _, p := range q.Parts {
		v := p.Value
		switch p.Key {
		case "user", "org", "owner":
			if v == "@me" {
				add(p.Not, "t.owner_id=?", From(ctx).ID())
			} else {
				add(p.Not, "t.owner_id IN (SELECT id FROM users WHERE lower_login=?)", lower(v))
			}
		case "repo":
			o, n := cut(v, "/")
			add(p.Not, "t.lower_name=? AND t.owner_id IN (SELECT id FROM users WHERE lower_login=?)", lower(n), lower(o))
		case "language":
			add(p.Not, "LOWER(t.language)=?", lower(v))
		case "license":
			add(p.Not, "t.license=?", lower(v))
		case "topic":
			add(p.Not, "t.topics LIKE ?", `%"`+lower(likeEscape(v))+`"%`)
		case "archived":
			add(p.Not, "t.archived=?", v == "true")
		case "template":
			add(p.Not, "t.template=?", v == "true")
		case "is":
			switch v {
			case "public", "private", "internal":
				add(p.Not, "t.visibility=?", v)
			case "fork":
				add(p.Not, "t.fork_of>0")
			}
		case "fork":
			if v == "only" {
				add(p.Not, "t.fork_of>0")
			} else if v == "false" {
				add(p.Not, "t.fork_of=0")
			}
		case "stars", "forks", "size", "followers", "topics":
			col := map[string]string{"stars": "t.stars", "forks": "t.forks", "size": "t.size/1024", "followers": "(SELECT COUNT(*) FROM follows f WHERE f.target_id=t.owner_id)", "topics": "0"}[p.Key]
			c, x, ok := compare(col, v, asNumber)
			if !ok {
				return nil, 0, Invalid("Search", "q", "invalid", "%s:%s isn't a number or a range.", p.Key, v)
			}
			add(p.Not, c, x...)
		case "created", "pushed", "updated":
			c, x, ok := compare("t."+p.Key+"_at", v, asDate)
			if !ok {
				return nil, 0, Invalid("Search", "q", "invalid", "%s:%s isn't a date or a range.", p.Key, v)
			}
			add(p.Not, c, x...)
		case "sort":
			k, d := cut(v, "-")
			sort, asc = k, d == "asc"
		default:
			if k, ok := strings.CutPrefix(p.Key, "props."); ok {
				col, at := "LOWER(COALESCE(json_extract(NULLIF(t.properties,''),?),''))", `$."`+strings.ReplaceAll(k, `"`, "")+`"`
				if a.DB.PG {
					col, at = "LOWER(COALESCE(NULLIF(t.properties,'')::jsonb->>?,''))", k
				}
				add(p.Not, col+"=? OR "+col+" LIKE ?", at, lower(v), at, `%"`+lower(likeEscape(v))+`"%`)
			}
		}
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM repos t "+w, args...)
	if err != nil {
		return nil, 0, err
	}
	by := map[string]string{"stars": "t.stars", "forks": "t.forks", "updated": "t.pushed_at", "name": "t.lower_name"}[sort]
	dir := "DESC"
	if asc {
		dir = "ASC"
	}
	if by == "" { // what is called like that comes before what mentions it
		by = "t.stars"
		if len(q.Words) > 0 {
			_, name, ok := strings.Cut(q.Words[0], "/")
			if !ok {
				name = q.Words[0]
			}
			by, dir = "CASE WHEN t.lower_name=? THEN 2 WHEN t.lower_name LIKE ? THEN 1 ELSE 0 END DESC, t.stars", "DESC"
			args = append(args, lower(name), "%"+lower(likeEscape(name))+"%")
		}
	}
	l, err := db.Many[Repo](ctx, a.DB, fmt.Sprintf("%s ORDER BY %s %s, t.id DESC LIMIT %d OFFSET %d", w, by, dir, per, max(0, page-1)*per), args...)
	a.attachOwners(ctx, l)
	return l, int(n), err
}

// SearchUsers finds people and organisations.
func (a *Service) SearchUsers(ctx context.Context, s, sort string, asc bool, page, per int) ([]*User, int, error) {
	q := ParseQuery(s)
	w, args := "WHERE t.kind IN ('user','org') AND t.status='active' AND t.lower_login<>'ghost'", []any{}
	add := func(c string, v ...any) { w += " AND (" + c + ")"; args = append(args, v...) }
	if a.Cfg.Instance.Private && From(ctx).User == nil {
		add("1=0")
	}
	for _, word := range q.Words {
		p := "%" + lower(likeEscape(word)) + "%"
		add("t.lower_login LIKE ? OR LOWER(t.name) LIKE ?", p, p)
	}
	for _, p := range q.Parts {
		switch p.Key {
		case "type":
			add("t.kind=?", map[string]string{"org": "org"}[p.Value]+map[string]string{"user": "user"}[p.Value])
		case "user", "org":
			add("t.lower_login=?", lower(p.Value))
		case "location":
			add("LOWER(t.location) LIKE ?", "%"+lower(likeEscape(p.Value))+"%")
		case "repos", "followers":
			col := map[string]string{"repos": "(SELECT COUNT(*) FROM repos r WHERE r.owner_id=t.id AND r.visibility='public')", "followers": "(SELECT COUNT(*) FROM follows f WHERE f.target_id=t.id)"}[p.Key]
			if c, x, ok := compare(col, p.Value, asNumber); ok {
				add(c, x...)
			}
		case "created":
			if c, x, ok := compare("t.created_at", p.Value, asDate); ok {
				add(c, x...)
			}
		}
	}
	n, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM users t "+w, args...)
	if err != nil {
		return nil, 0, err
	}
	by := map[string]string{"joined": "t.created_at", "repositories": "(SELECT COUNT(*) FROM repos r WHERE r.owner_id=t.id AND r.visibility='public')"}[sort]
	dir := "DESC"
	if asc {
		dir = "ASC"
	}
	if by == "" {
		by = "(SELECT COUNT(*) FROM follows f WHERE f.target_id=t.id)"
		if len(q.Words) > 0 {
			by, dir = "CASE WHEN t.lower_login=? THEN 1 ELSE 0 END DESC, "+by, "DESC"
			args = append(args, lower(q.Words[0]))
		}
	}
	l, err := db.Many[User](ctx, a.DB, fmt.Sprintf("%s ORDER BY %s %s, t.id LIMIT %d OFFSET %d", w, by, dir, per, max(0, page-1)*per), args...)
	return l, int(n), err
}

// CodeHit is a file that a code search found.
type CodeHit struct {
	Repo    *Repo
	Path    string
	ID      string // blob
	Commit  string
	Matches []git.Match
}

// SearchCode looks through the default branches of repositories. Without a
// repository or an owner it covers those the viewer works with.
func (a *Service) SearchCode(ctx context.Context, s string, limit int) ([]*CodeHit, bool, error) {
	q := ParseQuery(s)
	var repos []*Repo
	explicit := false
	var paths []string
	pattern := q.Text()
	for _, p := range q.Parts {
		switch p.Key {
		case "repo":
			explicit = true
			o, n := cut(p.Value, "/")
			r, err := a.Repo(ctx, o, n, Read, "contents")
			if err != nil {
				return nil, false, Invalid("Search", "q", "invalid", "The listed users and repositories cannot be searched either because the resources do not exist or you do not have permission to view them.")
			}
			repos = append(repos, r)
		case "user", "org", "owner":
			explicit = true
			l, _, err := a.SearchRepos(ctx, "user:"+p.Value, "updated", false, 1, 100)
			if err != nil {
				return nil, false, err
			}
			repos = append(repos, l...)
		case "path":
			paths = append(paths, strings.TrimSuffix(p.Value, "/"))
		case "filename":
			paths = append(paths, ":(glob)**/"+p.Value)
		case "extension":
			paths = append(paths, ":(glob)**/*."+strings.TrimPrefix(p.Value, "."))
		case "language", "in", "size", "fork", "is", "sort":
		default:
			pattern = strings.TrimSpace(pattern + " " + p.Key + ":" + p.Value)
		}
	}
	if pattern == "" {
		return nil, false, Invalid("Search", "q", "missing", "A code search needs a word to look for.")
	}
	if !explicit {
		vis, args := a.VisibleRepos(ctx)
		l, err := db.Many[Repo](ctx, a.DB, "WHERE "+vis+" AND t.archived=0 ORDER BY t.pushed_at DESC LIMIT 100", args...)
		if err != nil {
			return nil, false, err
		}
		a.attachOwners(ctx, l)
		repos = l
	}
	regex := len(pattern) > 2 && pattern[0] == '/' && strings.HasSuffix(pattern, "/")
	if regex {
		pattern = pattern[1 : len(pattern)-1]
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out []*CodeHit
	seen := map[int64]bool{}
	for _, r := range repos {
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		g := a.Git(r)
		head, err := g.Branch(r.Branch)
		if err != nil {
			continue
		}
		ms, err := g.Grep(ctx, head, pattern, regex, limit*10, paths...)
		if err != nil {
			if ctx.Err() != nil {
				return out, true, nil
			}
			if regex {
				return nil, false, Invalid("Search", "q", "invalid", "That pattern can't be read.")
			}
			continue
		}
		for _, m := range ms {
			i := slices.IndexFunc(out, func(h *CodeHit) bool { return h.Repo.ID == r.ID && h.Path == m.Path })
			if i < 0 {
				if len(out) >= limit {
					return out, true, nil
				}
				e, err := g.Entry(ctx, head, m.Path)
				if err != nil {
					continue
				}
				out = append(out, &CodeHit{Repo: r, Path: m.Path, ID: e.ID, Commit: head})
				i = len(out) - 1
			}
			if len(out[i].Matches) < 5 {
				out[i].Matches = append(out[i].Matches, m)
			}
		}
	}
	return out, false, nil
}

// CommitHit is a commit that a search found.
type CommitHit struct {
	Repo   *Repo
	Commit *git.Commit
}

// SearchCommits looks through commit messages.
func (a *Service) SearchCommits(ctx context.Context, s string, limit int) ([]CommitHit, error) {
	q := ParseQuery(s)
	var repos []*Repo
	o := git.LogOptions{Grep: q.Text(), Limit: limit}
	for _, p := range q.Parts {
		switch p.Key {
		case "repo":
			x, n := cut(p.Value, "/")
			r, err := a.Repo(ctx, x, n, Read, "contents")
			if err != nil {
				return nil, Invalid("Search", "q", "invalid", "The listed users and repositories cannot be searched either because the resources do not exist or you do not have permission to view them.")
			}
			repos = append(repos, r)
		case "user", "org", "owner":
			l, _, err := a.SearchRepos(ctx, "user:"+p.Value, "updated", false, 1, 50)
			if err != nil {
				return nil, err
			}
			repos = append(repos, l...)
		case "author", "author-name", "author-email":
			if o.Authors = []string{p.Value}; p.Key == "author" {
				o.Authors = a.AuthorPatterns(ctx, p.Value)
			}
		case "author-date", "committer-date":
			at := func(s string, end bool) time.Time {
				if n, ok := asDate(strings.TrimPrefix(s, "="), end); ok {
					return time.Unix(n, 0)
				}
				return time.Time{}
			}
			lo, hi, ok := strings.Cut(p.Value, "..")
			if ok {
				o.Since, o.Until = at(lo, false), at(hi, true)
			} else if s, ok := strings.CutPrefix(p.Value, ">"); ok {
				o.Since = at(s, false)
			} else if s, ok := strings.CutPrefix(p.Value, "<"); ok {
				o.Until = at(s, true)
			}
		case "hash":
			o.Grep = ""
			q.Words = []string{p.Value}
		}
	}
	if repos == nil {
		vis, args := a.VisibleRepos(ctx)
		l, err := db.Many[Repo](ctx, a.DB, "WHERE "+vis+" ORDER BY t.pushed_at DESC LIMIT 50", args...)
		if err != nil {
			return nil, err
		}
		a.attachOwners(ctx, l)
		repos = l
	}
	hash := q.Get("hash")
	var out []CommitHit
	for _, r := range repos {
		g := a.Git(r)
		if hash != "" {
			if c, err := g.Commit(hash); err == nil {
				out = append(out, CommitHit{r, c})
			}
			continue
		}
		o.Rev = r.Branch
		cs, err := g.Log(ctx, o)
		if err != nil {
			continue
		}
		for _, c := range cs {
			out = append(out, CommitHit{r, c})
		}
		if len(out) >= limit*3 {
			break
		}
	}
	slices.SortFunc(out, func(x, y CommitHit) int { return y.Commit.Committer.When.Compare(x.Commit.Committer.When) })
	return out[:min(len(out), limit)], nil
}
