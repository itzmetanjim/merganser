package web

import (
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Insights fills in the menu for a page that a component adds.
func (w *Web) Insights(p *Page, part, title string, d M) M { return w.insights(p, part, title, d) }

func (w *Web) insights(p *Page, part, title string, d M) M {
	d["Tab"], d["Part"], d["Title"] = "insights", part, title
	l := []Link{{Name: "Pulse", Path: p.Path("/pulse"), Icon: "pulse"}, {Name: "Contributors", Path: p.Path("/graphs/contributors"), Icon: "users"}, {Name: "Community", Path: p.Path("/community"), Icon: "heart"}, {Name: "Commits", Path: p.Path("/graphs/commit-activity"), Icon: "commit"}, {Name: "Lines of code", Path: p.Path("/graphs/code-frequency"), Icon: "chart-line"}, {Name: "Forks", Path: p.Path("/forks"), Icon: "fork"}}
	if p.Can("write") {
		l = append(l, Link{Name: "Traffic", Path: p.Path("/graphs/traffic"), Icon: "chart"})
	}
	for _, x := range w.hooks.insights {
		if x.On == nil || x.On(p) {
			x.Path = p.Path("%s", x.Path)
			l = append(l, x)
		}
	}
	d["Links"] = l
	return d
}

func (w *Web) pulse(p *Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	days := map[string]int64{"day": 1, "week": 7, "month": 30}[p.Q("period")]
	if days == 0 {
		days = 7
	}
	since := db.Now() - days*86400
	r, s := p.Repo, w.S
	d := M{"Days": days, "Since": since}
	n := func(q string, a ...any) int64 { v, _ := s.DB.Int(p.Ctx, q, a...); return v }
	d["Merged"] = n("SELECT COUNT(*) FROM pulls WHERE repo_id=? AND merged_at>?", r.ID, since)
	d["Proposed"] = n("SELECT COUNT(*) FROM issues WHERE repo_id=? AND pull=? AND created_at>?", r.ID, true, since)
	d["Closed"] = n("SELECT COUNT(*) FROM issues WHERE repo_id=? AND pull=? AND state='closed' AND closed_at>?", r.ID, false, since)
	d["Opened"] = n("SELECT COUNT(*) FROM issues WHERE repo_id=? AND pull=? AND created_at>?", r.ID, false, since)
	list := func(q string, a ...any) []*IssueRow {
		l, err := db.Many[core.Issue](p.Ctx, s.DB, q+" LIMIT 50", a...)
		if err != nil {
			return nil
		}
		rows, _ := p.issueRows(l)
		return rows
	}
	d["MergedL"] = list("WHERE t.id IN (SELECT issue_id FROM pulls WHERE repo_id=? AND merged_at>?) ORDER BY t.closed_at DESC", r.ID, since)
	d["ProposedL"] = list("WHERE t.repo_id=? AND t.pull=? AND t.created_at>? AND t.state='open' ORDER BY t.id DESC", r.ID, true, since)
	d["ClosedL"] = list("WHERE t.repo_id=? AND t.pull=? AND t.state='closed' AND t.closed_at>? ORDER BY t.closed_at DESC", r.ID, false, since)
	d["OpenedL"] = list("WHERE t.repo_id=? AND t.pull=? AND t.created_at>? ORDER BY t.id DESC", r.ID, false, since)
	d["Releases"], _ = db.Many[core.Release](p.Ctx, s.DB, "WHERE t.repo_id=? AND t.draft=? AND t.published_at>? ORDER BY t.id DESC", r.ID, false, since)
	st, err := s.Stats(p.Ctx, r)
	if err != nil {
		return err
	}
	type who struct {
		P *core.Contributor
		N int64
	}
	var people []who
	var all, add, del int64
	from := core.WeekOf(since)
	for _, c := range st.People {
		var k int64
		for wk, x := range c.Weeks {
			if wk >= from {
				k += x.Commits
				add += x.Additions
				del += x.Deletions
			}
		}
		if k > 0 {
			people = append(people, who{c, k})
			all += k
		}
	}
	slices.SortStableFunc(people, func(a, b who) int { return int(b.N - a.N) })
	d["Who"], d["Commits"], d["Add"], d["Del"], d["Files"] = people[:min(12, len(people))], all, add, del, ""
	return p.Render("insights/pulse", w.insights(p, "pulse", "Pulse", d))
}

// bars draws numbers side by side. Each has a title that the pointer shows.
func bars(width, height int, vals []int64, titles []string, class string) template.HTML {
	if len(vals) == 0 {
		return ""
	}
	top := slices.Max(vals)
	if top == 0 {
		top = 1
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %d %d" role="img" preserveAspectRatio="none">`, width, height)
	step := float64(width) / float64(len(vals))
	wide := min(step*.8, float64(width)/16)
	for i, v := range vals {
		h := float64(v) / float64(top) * float64(height-4)
		if v > 0 {
			h = max(h, 2)
		}
		fmt.Fprintf(&b, `<rect class="%s" x="%.2f" y="%.2f" width="%.2f" height="%.2f" rx="1.5"><title>%s</title></rect>`, class, float64(i)*step+(step-wide)/2, float64(height)-h, wide, h, template.HTMLEscapeString(titles[i]))
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

// axes draws bars with a scale and names below.
func axes(vals []int64, titles []string, names map[int]string) template.HTML {
	if len(vals) == 0 {
		return ""
	}
	const W, H, L, B = 900, 260, 44, 24
	top := nice(slices.Max(vals))
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %d %d" role="img">`, W, H)
	for i := int64(0); i <= 4; i++ {
		y := float64(H-B) - float64(H-B-12)*float64(i)/4
		fmt.Fprintf(&b, `<line class="axis" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/><text x="%d" y="%.1f" text-anchor="end">%s</text>`, L, W, y, y, L-8, y+3, Num(top*i/4))
	}
	step := float64(W-L) / float64(len(vals))
	wide := min(step*.76, 48)
	for i, v := range vals {
		h := float64(v) / float64(top) * float64(H-B-12)
		if v > 0 {
			h = max(h, 2)
		}
		x := float64(L) + float64(i)*step + (step-wide)/2
		fmt.Fprintf(&b, `<rect class="b1" x="%.2f" y="%.2f" width="%.2f" height="%.2f" rx="2"><title>%s</title></rect>`, x, float64(H-B)-h, wide, h, template.HTMLEscapeString(titles[i]))
		if n := names[i]; n != "" {
			fmt.Fprintf(&b, `<text x="%.2f" y="%d">%s</text>`, x, H-8, template.HTMLEscapeString(n))
		}
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

// nice rounds up to a number that divides into four well.
func nice(n int64) int64 {
	for m := int64(4); ; m *= 10 {
		for _, k := range []int64{1, 2, 3, 5} {
			if m*k >= n {
				return m * k
			}
		}
	}
}

func (w *Web) graphContributors(p *Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	st, err := w.S.Stats(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	weeks := st.Weeks
	if len(weeks) > 156 {
		weeks = weeks[len(weeks)-156:]
	}
	vals, titles := make([]int64, len(weeks)), make([]string, len(weeks))
	for i, x := range weeks {
		vals[i], titles[i] = x.Commits, Plural(x.Commits, "commit", "commits")+" in the week of "+time.Unix(x.Start, 0).UTC().Format("2 Jan 2006")
	}
	type card struct {
		P        *core.Contributor
		Add, Del int64
		Chart    template.HTML
		Rank     int
	}
	var cards []card
	for i, c := range st.People[:min(60, len(st.People))] {
		x := card{P: c, Rank: i + 1}
		v, t := make([]int64, len(weeks)), make([]string, len(weeks))
		for j, k := range weeks {
			if y := c.Weeks[k.Start]; y != nil {
				v[j] = y.Commits
			}
			t[j] = Plural(v[j], "commit", "commits") + " in the week of " + time.Unix(k.Start, 0).UTC().Format("2 Jan 2006")
		}
		for _, y := range c.Weeks {
			x.Add += y.Additions
			x.Del += y.Deletions
		}
		x.Chart = bars(400, 70, v, t, "b2")
		cards = append(cards, x)
	}
	return p.Render("insights/contributors", w.insights(p, "contributors", "Contributors", M{"Chart": axes(vals, titles, monthNames(weeks)), "Cards": cards, "N": len(st.People)}))
}

func monthNames(weeks []*core.Week) map[int]string {
	out := map[int]string{}
	last, at := -1, -99
	gap := max(4, len(weeks)/12)
	for i, x := range weeks {
		t := time.Unix(x.Start, 0).UTC()
		if int(t.Month()) != last && i-at >= gap {
			last, at = int(t.Month()), i
			out[i] = t.Format("Jan")
			if t.Month() == 1 || i == 0 {
				out[i] = t.Format("Jan 2006")
			}
		}
	}
	return out
}

func (w *Web) graphCommits(p *Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	st, err := w.S.Stats(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	weeks := st.Weeks
	if len(weeks) > 52 {
		weeks = weeks[len(weeks)-52:]
	}
	vals, titles := make([]int64, len(weeks)), make([]string, len(weeks))
	for i, x := range weeks {
		vals[i], titles[i] = x.Commits, Plural(x.Commits, "commit", "commits")+" in the week of "+time.Unix(x.Start, 0).UTC().Format("2 Jan 2006")
	}
	now := time.Now().UTC()
	from := now.AddDate(-1, 0, 0)
	from = from.AddDate(0, 0, -int(from.Weekday()))
	var top int64
	for _, d := range st.Punch {
		top = max(top, slices.Max(d[:]))
	}
	var punch strings.Builder
	if top > 0 {
		punch.WriteString(`<svg class="chart" viewBox="0 0 900 250" role="img" aria-label="Commits by weekday and hour">`)
		for d, n := range []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"} {
			fmt.Fprintf(&punch, `<text x="0" y="%d">%s</text>`, 24+d*32, n)
			for h, v := range st.Punch[d] {
				if v > 0 {
					r := 3 + 11*float64(v)/float64(top)
					fmt.Fprintf(&punch, `<circle class="b1" cx="%d" cy="%d" r="%.1f"><title>%s at %d:00 on %s</title></circle>`, 60+h*35, 20+d*32, r, Plural(v, "commit", "commits"), h, n)
				}
			}
		}
		for h := 0; h < 24; h += 3 {
			fmt.Fprintf(&punch, `<text x="%d" y="244" text-anchor="middle">%d:00</text>`, 60+h*35, h)
		}
		punch.WriteString("</svg>")
	}
	return p.Render("insights/commits", w.insights(p, "commits", "Commits", M{"Chart": axes(vals, titles, monthNames(weeks)), "Year": yearGrid(st.Days, from, now), "Punch": template.HTML(punch.String())}))
}

func (w *Web) graphLines(p *Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	st, err := w.S.Stats(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	var add, del int64
	const W, H = 900, 300
	var b strings.Builder
	if n := len(st.Weeks); n > 0 {
		var up, down int64 = 1, 1
		for _, x := range st.Weeks {
			up, down = max(up, x.Additions), max(down, x.Deletions)
			add += x.Additions
			del += x.Deletions
		}
		zero := float64(H-20) * float64(up) / float64(up+down)
		fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %d %d" role="img"><line class="axis" x1="0" x2="%d" y1="%.1f" y2="%.1f"/>`, W, H, W, zero, zero)
		step := float64(W) / float64(n)
		wide := min(step*.85, 48)
		names := monthNames(st.Weeks)
		for i, x := range st.Weeks {
			t := "the week of " + time.Unix(x.Start, 0).UTC().Format("2 Jan 2006")
			h, k := float64(x.Additions)/float64(up)*zero, float64(x.Deletions)/float64(down)*(float64(H-20)-zero)
			at := float64(i)*step + (step-wide)/2
			fmt.Fprintf(&b, `<rect class="up" x="%.2f" y="%.2f" width="%.2f" height="%.2f"><title>%d lines added in %s</title></rect><rect class="down" x="%.2f" y="%.2f" width="%.2f" height="%.2f"><title>%d lines removed in %s</title></rect>`, at, zero-h, wide, h, x.Additions, t, at, zero, wide, k, x.Deletions, t)
			if s := names[i]; s != "" {
				fmt.Fprintf(&b, `<text x="%.1f" y="%d">%s</text>`, at, H-4, s)
			}
		}
		b.WriteString("</svg>")
	}
	return p.Render("insights/lines", w.insights(p, "lines", "Lines of code", M{"Chart": template.HTML(b.String()), "Add": add, "Del": del}))
}

func (w *Web) graphTraffic(p *Page) error {
	if p.Off("insights") {
		return core.ErrNotFound
	}
	id := p.Repo.ID
	d := M{}
	for _, k := range []string{"view", "clone"} {
		l, n, u, err := w.S.TrafficBy(p.Ctx, id, k, false)
		if err != nil {
			return err
		}
		by := map[int64]core.TrafficDay{}
		for _, x := range l {
			by[x.Day] = x
		}
		var vals []int64
		var titles []string
		names := map[int]string{}
		today := time.Now().UTC().Truncate(24 * time.Hour)
		for i := 0; i < 14; i++ {
			t := today.AddDate(0, 0, i-13)
			x := by[t.Unix()]
			vals = append(vals, x.Count)
			titles = append(titles, fmt.Sprintf("%d by %s on %s", x.Count, Plural(x.Uniques, "visitor", "visitors"), t.Format("2 January")))
			if i%2 == 0 {
				names[i] = t.Format("2 Jan")
			}
		}
		d[k] = M{"Chart": axes(vals, titles, names), "N": n, "Uniques": u}
	}
	var err error
	if d["Pages"], err = w.S.TrafficTop(p.Ctx, id, "page"); err != nil {
		return err
	}
	if d["From"], err = w.S.TrafficTop(p.Ctx, id, "referrer"); err != nil {
		return err
	}
	return p.Render("insights/traffic", w.insights(p, "traffic", "Traffic", d))
}

func (w *Web) community(p *Page) error {
	h := w.S.Health(p.Ctx, p.Repo)
	var l []M
	n := 0
	for _, x := range [][3]string{{"readme", "README", "README.md"}, {"license", "License", "LICENSE"}, {"contributing", "Contributing", "CONTRIBUTING.md"}, {"code_of_conduct", "Code of conduct", "CODE_OF_CONDUCT.md"}, {"security", "Security policy", "SECURITY.md"}, {"issue_template", "Issue templates", ".forge/ISSUE_TEMPLATE/bug.md"}, {"pull_request_template", "Pull request template", ".forge/PULL_REQUEST_TEMPLATE.md"}} {
		if h[x[0]] != "" {
			n++
		}
		l = append(l, M{"Name": x[1], "File": h[x[0]], "New": x[2]})
	}
	if p.Repo.Desc != "" {
		n++
	}
	return p.Render("insights/community", w.insights(p, "community", "Community", M{"L": l, "Done": n, "All": len(l) + 1}))
}
