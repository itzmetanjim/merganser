package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"github.com/itzmetanjim/merganser/internal/db"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Week is what happened in seven days, which start on a Sunday.
type Week struct {
	Start     int64 `json:"w"`
	Additions int64 `json:"a"`
	Deletions int64 `json:"d"`
	Commits   int64 `json:"c"`
}

// Contributor is a person with their commits, week by week.
type Contributor struct {
	Name  string
	Email string
	User  *User `json:"-"`
	Total int64
	Weeks map[int64]*Week
}

// Stats sums up the history of the default branch.
type Stats struct {
	Head   string
	People []*Contributor
	Weeks  []*Week         // whole project, oldest first, without gaps
	Days   map[int64]int64 // commits by day
	Punch  [7][24]int64    // commits by weekday and hour
}

// WeekOf gives the start of the week that a time is in.
func WeekOf(t int64) int64 {
	d := time.Unix(t, 0).UTC()
	d = time.Date(d.Year(), d.Month(), d.Day()-int(d.Weekday()), 0, 0, 0, 0, time.UTC)
	return d.Unix()
}

// Stats reads the history once per head commit and keeps the result.
func (a *Service) Stats(ctx context.Context, r *Repo) (*Stats, error) {
	g := a.Git(r)
	head, err := g.RefID("refs/heads/" + r.Branch)
	if err != nil {
		return &Stats{}, nil
	}
	key := "stats:" + strconv.FormatInt(r.ID, 10)
	s := &Stats{}
	if json.Unmarshal([]byte(a.Get(ctx, key)), s) != nil || s.Head != head {
		defer a.Lock(key)()
		*s = Stats{Head: head, Days: map[int64]int64{}}
		out, err := g.Run(ctx, "log", "--no-merges", "--numstat", "--format=%x00%at%x01%aN%x01%aE%x01%ad", "--date=format:%w %H", head, "--")
		if err != nil {
			return nil, err
		}
		people := map[string]*Contributor{}
		weeks := map[int64]*Week{}
		for _, c := range bytes.Split(out, []byte{0}) {
			sc := bufio.NewScanner(bytes.NewReader(c))
			sc.Buffer(nil, 1<<20)
			if !sc.Scan() {
				continue
			}
			f := strings.Split(sc.Text(), "\x01")
			if len(f) < 4 {
				continue
			}
			at, _ := strconv.ParseInt(f[0], 10, 64)
			p := people[lower(f[2])]
			if p == nil {
				p = &Contributor{Name: f[1], Email: f[2], Weeks: map[int64]*Week{}}
				people[lower(f[2])] = p
				s.People = append(s.People, p)
			}
			w := WeekOf(at)
			mine, all := p.Weeks[w], weeks[w]
			if mine == nil {
				mine = &Week{Start: w}
				p.Weeks[w] = mine
			}
			if all == nil {
				all = &Week{Start: w}
				weeks[w] = all
			}
			p.Total++
			mine.Commits++
			all.Commits++
			s.Days[at-at%86400]++
			if d, h, ok := strings.Cut(f[3], " "); ok {
				di, _ := strconv.Atoi(d)
				hi, _ := strconv.Atoi(h)
				s.Punch[di%7][hi%24]++
			}
			for sc.Scan() {
				x := strings.SplitN(sc.Text(), "\t", 3)
				if len(x) < 3 {
					continue
				}
				add, _ := strconv.ParseInt(x[0], 10, 64)
				del, _ := strconv.ParseInt(x[1], 10, 64)
				mine.Additions += add
				mine.Deletions += del
				all.Additions += add
				all.Deletions += del
			}
		}
		var first int64
		for w := range weeks {
			if first == 0 || w < first {
				first = w
			}
		}
		for w := first; first != 0 && w <= WeekOf(time.Now().Unix()); w += 7 * 86400 {
			if weeks[w] == nil {
				weeks[w] = &Week{Start: w}
			}
			s.Weeks = append(s.Weeks, weeks[w])
		}
		slices.SortStableFunc(s.People, func(x, y *Contributor) int { return int(y.Total - x.Total) })
		if len(s.People) > 500 {
			s.People = s.People[:500]
		}
		if b, err := json.Marshal(s); err == nil && len(b) < 8<<20 {
			a.Set(ctx, key, string(b), 30*24*time.Hour)
		}
	}
	// Addresses of one account count as one person.
	byID := map[int64]*Contributor{}
	var out []*Contributor
	for _, p := range s.People {
		if p.User = a.UserByEmail(ctx, p.Email); p.User == nil {
			out = append(out, p)
			continue
		}
		if q := byID[p.User.ID]; q != nil {
			q.Total += p.Total
			for k, w := range p.Weeks {
				if v := q.Weeks[k]; v != nil {
					v.Additions += w.Additions
					v.Deletions += w.Deletions
					v.Commits += w.Commits
				} else {
					q.Weeks[k] = w
				}
			}
			continue
		}
		byID[p.User.ID] = p
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(x, y *Contributor) int { return int(y.Total - x.Total) })
	s.People = out
	return s, nil
}

// Contributions counts what a person did per day, for the grid on a profile.
// Days are given as Unix time of their start in UTC.
func (a *Service) Contributions(ctx context.Context, u *User, from, to int64) map[int64]int64 {
	out := map[int64]int64{}
	vis, args := a.VisibleRepos(ctx)
	in := " AND repo_id IN (SELECT t.id FROM repos t WHERE " + vis + ")"
	add := func(q string, v ...any) {
		a.DB.Rows(ctx, q, append(v, args...), func(scan func(...any) error) error {
			var at int64
			if err := scan(&at); err != nil {
				return err
			}
			out[at-at%86400]++
			return nil
		})
	}
	add("SELECT created_at FROM issues WHERE author_id=? AND created_at BETWEEN ? AND ?"+in, u.ID, from, to)
	add("SELECT submitted_at FROM reviews WHERE author_id=? AND submitted_at BETWEEN ? AND ?"+in, u.ID, from, to)
	a.DB.Rows(ctx, "SELECT payload, created_at FROM events WHERE kind='PushEvent' AND actor_id=? AND created_at BETWEEN ? AND ?"+in, append([]any{u.ID, from, to}, args...), func(scan func(...any) error) error {
		var d Data
		var at int64
		if err := scan(&d, &at); err != nil {
			return err
		}
		out[at-at%86400] += max(1, num(d.V["size"]))
		return nil
	})
	return out
}

// Health lists what a repository offers to people who want to take part.
func (a *Service) Health(ctx context.Context, r *Repo) map[string]string {
	out := map[string]string{}
	for k, n := range map[string][]string{"code_of_conduct": {"CODE_OF_CONDUCT.md"}, "contributing": {"CONTRIBUTING.md"}, "issue_template": {"ISSUE_TEMPLATE.md"}, "pull_request_template": {"PULL_REQUEST_TEMPLATE.md", "pull_request_template.md"}, "security": {"SECURITY.md"}, "support": {"SUPPORT.md"}, "funding": {"FUNDING.yml"}} {
		for _, f := range n {
			if p, _ := a.Config(r, r.Branch, f); p != "" {
				out[k] = p
				break
			}
		}
	}
	if out["issue_template"] == "" {
		if l := a.ConfigList(ctx, r, r.Branch, "ISSUE_TEMPLATE"); len(l) > 0 {
			out["issue_template"] = l[0].Path
		}
	}
	if e := a.Readme(ctx, r, r.Branch, ""); e != nil {
		out["readme"] = e.Path
	}
	if e := a.LicenseFile(ctx, r, r.Branch); e != nil {
		out["license"] = e.Path
	}
	return out
}

// LastYear lists the starts of the last 52 weeks, oldest first.
func LastYear() []int64 {
	w := WeekOf(time.Now().Unix())
	out := make([]int64, 52)
	for i := range out {
		out[i] = w - int64(51-i)*7*86400
	}
	return out
}

// TrafficDay is the use of a repository on a day.
type TrafficDay struct{ Day, Count, Uniques int64 }

// TrafficTop is a page or a referring site with its use.
type TrafficTop struct {
	Name           string
	Count, Uniques int64
}

// TrafficBy counts views or clones over the last fourteen days.
func (a *Service) TrafficBy(ctx context.Context, repoID int64, kind string, weekly bool) (l []TrafficDay, count, uniques int64, err error) {
	since := time.Now().Unix()/86400*86400 - 14*86400
	err = a.DB.Rows(ctx, "SELECT day, SUM(n), COUNT(DISTINCT who) FROM traffic WHERE repo_id=? AND kind=? AND day>? GROUP BY day ORDER BY day", []any{repoID, kind, since}, func(scan func(...any) error) error {
		var d TrafficDay
		if err := scan(&d.Day, &d.Count, &d.Uniques); err != nil {
			return err
		}
		if w := WeekOf(d.Day); weekly {
			d.Day = w
			if n := len(l); n > 0 && l[n-1].Day == w {
				l[n-1].Count += d.Count
				l[n-1].Uniques += d.Uniques
				return nil
			}
		}
		l = append(l, d)
		return nil
	})
	if err != nil {
		return
	}
	count, _ = a.DB.Int(ctx, "SELECT COALESCE(SUM(n),0) FROM traffic WHERE repo_id=? AND kind=? AND day>?", repoID, kind, since)
	uniques, _ = a.DB.Int(ctx, "SELECT COUNT(DISTINCT who) FROM traffic WHERE repo_id=? AND kind=? AND day>?", repoID, kind, since)
	return
}

// TrafficTop lists the ten most used pages or referrers.
func (a *Service) TrafficTop(ctx context.Context, repoID int64, column string) (l []TrafficTop, err error) {
	if column != "referrer" {
		column = "page"
	}
	since := time.Now().Unix()/86400*86400 - 14*86400
	err = a.DB.Rows(ctx, "SELECT "+column+", SUM(n), COUNT(DISTINCT who) FROM traffic WHERE repo_id=? AND kind='view' AND day>? AND "+column+"<>'' GROUP BY "+column+" ORDER BY 2 DESC LIMIT 10", []any{repoID, since}, func(scan func(...any) error) error {
		var d TrafficTop
		if err := scan(&d.Name, &d.Count, &d.Uniques); err != nil {
			return err
		}
		l = append(l, d)
		return nil
	})
	return
}

// Topics lists topics of visible repositories that contain a text.
func (a *Service) Topics(ctx context.Context, text string) []string {
	vis, args := a.VisibleRepos(ctx)
	l, _ := db.Vals[Strings](ctx, a.DB, "SELECT t.topics FROM repos t WHERE "+vis+" AND t.topics LIKE ? LIMIT 5000", append(args, "%"+text+"%")...)
	n := map[string]int{}
	for _, s := range l {
		for _, t := range s.V {
			if strings.Contains(t, text) {
				n[t]++
			}
		}
	}
	out := make([]string, 0, len(n))
	for t := range n {
		out = append(out, t)
	}
	slices.SortFunc(out, func(x, y string) int {
		if n[x] != n[y] {
			return n[y] - n[x]
		}
		return strings.Compare(x, y)
	})
	return out
}
