package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// What the API of the other server says.

type userJSON struct {
	Login, Type string
	HTMLURL     string `json:"html_url"`
}

type repoJSON struct {
	FullName      string `json:"full_name"`
	Description   string
	Homepage      string
	Private       bool
	Visibility    string
	DefaultBranch string `json:"default_branch"`
	Archived      bool
	IsTemplate    bool `json:"is_template"`
	Topics        []string
	HasIssues     *bool  `json:"has_issues"`
	HasProjects   *bool  `json:"has_projects"`
	HasWiki       bool   `json:"has_wiki"`
	Discussions   bool   `json:"has_discussions"`
	Merge         *bool  `json:"allow_merge_commit"`
	Squash        *bool  `json:"allow_squash_merge"`
	Rebase        *bool  `json:"allow_rebase_merge"`
	AutoMerge     bool   `json:"allow_auto_merge"`
	DeleteBranch  bool   `json:"delete_branch_on_merge"`
	UpdateBranch  bool   `json:"allow_update_branch"`
	Signoff       bool   `json:"web_commit_signoff_required"`
	SquashTitle   string `json:"squash_merge_commit_title"`
	SquashMessage string `json:"squash_merge_commit_message"`
	MergeTitle    string `json:"merge_commit_title"`
	MergeMessage  string `json:"merge_commit_message"`
}

func (r *repoJSON) settings(s *core.RepoSettings) {
	no := func(b *bool) bool { return b != nil && !*b }
	s.NoIssues, s.NoProjects, s.NoWiki, s.Discussions = no(r.HasIssues), no(r.HasProjects), !r.HasWiki, r.Discussions
	s.NoMergeCommit, s.NoSquash, s.NoRebase = no(r.Merge), no(r.Squash), no(r.Rebase)
	s.AutoMerge, s.DeleteBranch, s.UpdateBranch, s.Signoff = r.AutoMerge, r.DeleteBranch, r.UpdateBranch, r.Signoff
	s.SquashTitle, s.SquashMessage, s.MergeTitle, s.MergeMessage = r.SquashTitle, r.SquashMessage, r.MergeTitle, r.MergeMessage
}

type labelJSON struct{ Name, Color, Description string }

type milestoneJSON struct {
	Number                    int64
	Title, Description, State string
	Creator                   *userJSON
	CreatedAt                 stamp `json:"created_at"`
	UpdatedAt                 stamp `json:"updated_at"`
	ClosedAt                  stamp `json:"closed_at"`
	DueOn                     stamp `json:"due_on"`
}

type reactionsJSON struct {
	Total int `json:"total_count"`
	URL   string
}

type issueJSON struct {
	Number      int64
	Title, Body string
	User        *userJSON
	State       string
	Reason      string `json:"state_reason"`
	Locked      bool
	LockReason  string `json:"active_lock_reason"`
	Labels      []labelJSON
	Assignees   []*userJSON
	Milestone   *struct{ Number int64 }
	Comments    int
	CreatedAt   stamp     `json:"created_at"`
	UpdatedAt   stamp     `json:"updated_at"`
	ClosedAt    stamp     `json:"closed_at"`
	ClosedBy    *userJSON `json:"closed_by"`
	HTMLURL     string    `json:"html_url"`
	Pull        *struct{} `json:"pull_request"`
	Reactions   reactionsJSON
}

type sideJSON struct {
	Ref, SHA string
	User     *userJSON
	Repo     *struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	}
}

type pullJSON struct {
	Number     int64
	Draft      bool
	Head, Base sideJSON
	MergedAt   stamp       `json:"merged_at"`
	UpdatedAt  stamp       `json:"updated_at"`
	MergeID    string      `json:"merge_commit_sha"`
	MaintEdit  bool        `json:"maintainer_can_modify"`
	Reviewers  []*userJSON `json:"requested_reviewers"`
}

type commentJSON struct {
	ID            int64
	Body          string
	User          *userJSON
	HTMLURL       string `json:"html_url"`
	IssueURL      string `json:"issue_url"`
	PullURL       string `json:"pull_request_url"`
	CreatedAt     stamp  `json:"created_at"`
	UpdatedAt     stamp  `json:"updated_at"`
	Review        int64  `json:"pull_request_review_id"`
	ReplyTo       int64  `json:"in_reply_to_id"`
	Path          string
	Hunk          string `json:"diff_hunk"`
	CommitID      string `json:"commit_id"`
	OrigCommit    string `json:"original_commit_id"`
	Line          int64
	OrigLine      int64 `json:"original_line"`
	StartLine     int64 `json:"start_line"`
	OrigStartLine int64 `json:"original_start_line"`
	Side          string
	StartSide     string `json:"start_side"`
	SubjectType   string `json:"subject_type"`
	Reactions     reactionsJSON
}

type reviewJSON struct {
	ID          int64
	User        *userJSON
	Body, State string
	HTMLURL     string `json:"html_url"`
	CommitID    string `json:"commit_id"`
	SubmittedAt stamp  `json:"submitted_at"`
}

type eventJSON struct {
	ID         int64
	Actor      *userJSON
	Event      string
	CommitID   string `json:"commit_id"`
	CommitURL  string `json:"commit_url"`
	CreatedAt  stamp  `json:"created_at"`
	Issue      *struct{ Number int64 }
	Label      *labelJSON
	Assignee   *userJSON
	Milestone  *struct{ Title string }
	Rename     *struct{ From, To string }
	LockReason string    `json:"lock_reason"`
	Reason     string    `json:"state_reason"`
	Reviewer   *userJSON `json:"requested_reviewer"`
	Dismissed  *struct {
		State   string
		Review  int64  `json:"review_id"`
		Message string `json:"dismissal_message"`
	} `json:"dismissed_review"`
}

type releaseJSON struct {
	Tag         string `json:"tag_name"`
	Target      string `json:"target_commitish"`
	Name, Body  string
	Draft       bool
	Prerelease  bool
	Author      *userJSON
	CreatedAt   stamp `json:"created_at"`
	PublishedAt stamp `json:"published_at"`
	Assets      []struct {
		URL, Name, Label string
		ContentType      string `json:"content_type"`
		Size             int64
		Downloads        int64 `json:"download_count"`
		Uploader         *userJSON
		CreatedAt        stamp `json:"created_at"`
	}
}

// stamp is a time as the API writes it, or 0.
type stamp int64

func (s *stamp) UnmarshalJSON(b []byte) error {
	var t *time.Time
	if err := json.Unmarshal(b, &t); err != nil || t == nil {
		return nil
	}
	*s = stamp(t.Unix())
	return nil
}

// run is one go at an import.
type run struct {
	x    *Importer
	i    *Import
	r    *core.Repo
	c    *client
	info repoJSON
	who  map[string]int64
	me   string // the login over there of who asked
	n    map[string]int
	step time.Time

	labels     map[string]int64
	milestones map[int64]int64
	fork       bool
}

// say shows where it is.
func (u *run) say(ctx context.Context, format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	if s == u.i.Step {
		return
	}
	u.i.Step, u.i.UpdatedAt = s, db.Now()
	db.Save(ctx, u.x.S.DB, u.i, "step", "status", "updated_at", "report")
}

// tick is say for counts, not more often than every second.
func (u *run) tick(ctx context.Context, format string, args ...any) {
	if time.Since(u.step) > time.Second {
		u.step = time.Now()
		u.say(ctx, format, args...)
	}
}

func (u *run) report(what string, n int, note string) {
	if n > 0 || note != "" {
		u.i.Report.V = append(u.i.Report.V, Line{What: what, N: n, Note: note})
	}
}

func (u *run) trouble(what string, err error) {
	u.i.Report.V = append(u.i.Report.V, Line{What: what, Note: err.Error(), Bad: true})
}

func (u *run) wants(part string) bool {
	return len(u.i.Options.V.Parts) == 0 || slices.Contains(u.i.Options.V.Parts, part)
}

func (u *run) all(ctx context.Context) error {
	token, err := u.x.S.Unseal(u.i.Secret)
	if err != nil {
		return err
	}
	p, err := locate(u.i.URL)
	if err != nil {
		return err
	}
	u.c = u.x.client(p, token, func(s string) { u.say(ctx, "%s", s) })
	if p.API != "" {
		err := u.c.get(ctx, "/repos/"+p.full(), &u.info)
		if err != nil && (p.Web == "https://github.com" || !errors.Is(err, errGone) && core.StatusOf(err) != 502) {
			return err
		}
		if err != nil || u.info.FullName == "" {
			u.c.API = ""
		}
	}
	u.say(ctx, "Fetching the commits")
	if err := u.code(ctx, token); err != nil {
		return fmt.Errorf("fetching the commits: %w", err)
	}
	// Whatever fails from here on is left out and named in the report.
	try := func(what string, f func(context.Context) error) error {
		err := f(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, errGone) {
			u.trouble(what, err)
		}
		return nil
	}
	steps := []struct {
		name string
		on   bool
		f    func(context.Context) error
	}{
		{"Large files", true, u.lfs},
		{"Wiki", u.wants("wiki") && (u.c.API == "" || u.info.HasWiki), func(ctx context.Context) error { return u.wiki(ctx, token) }},
	}
	if u.c.API != "" {
		var me userJSON
		if token != "" && u.c.get(ctx, "/user", &me) == nil {
			u.me = strings.ToLower(me.Login)
		}
		talk := u.wants("issues") || u.wants("pulls")
		steps = append(steps, []struct {
			name string
			on   bool
			f    func(context.Context) error
		}{
			{"Labels", u.wants("labels") || talk, u.bringLabels},
			{"Milestones", u.wants("milestones") || talk, u.bringMilestones},
			{"Issues", talk, u.issues},
			{"Comments", talk, u.comments},
			{"Reviews", u.wants("pulls"), u.reviews},
			{"History of issues", talk, u.events},
			{"Links between issues", talk, u.links},
			{"Releases", u.wants("releases"), u.releases},
			{"Discussions", u.wants("discussions") && u.info.Discussions, u.discussions},
			{"Settings", u.wants("settings"), u.settings},
		}...)
	}
	for _, s := range steps {
		if s.on {
			u.say(ctx, "%s", s.name)
			if err := try(s.name, s.f); err != nil {
				return err
			}
		}
	}
	if err := u.x.S.Settled(ctx, u.r); err != nil {
		return err
	}
	if u.info.Archived && !u.r.Archived {
		return u.x.S.SetArchived(ctx, u.r, true)
	}
	return nil
}

// code brings the commits.
func (u *run) code(ctx context.Context, token string) error {
	s := u.x.S
	from, err := s.Reach(ctx, u.c.Clone, "", token, false)
	if err != nil {
		return err
	}
	want := u.i.Options.V.Format
	if want != "" && string(u.r.Format) == want {
		return nil // brought and converted before
	}
	specs := []string{"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"}
	if u.wants("pulls") && u.c.API != "" {
		specs = append(specs, "+refs/pull/*/head:refs/pull/*/head")
	}
	g := s.Git(u.r)
	args := append([]string{"fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", "--update-head-ok", "--", from.URL}, specs...)
	if _, err := g.RunIn(ctx, nil, from.Env, args...); err != nil {
		return err
	}
	refs, err := g.RefMap(ctx, "refs/heads/", "refs/tags/")
	if err != nil {
		return err
	}
	b, t := 0, 0
	for n := range refs {
		if strings.HasPrefix(n, "refs/heads/") {
			b++
		} else {
			t++
		}
	}
	if refs["refs/heads/"+u.r.Branch] == "" && b > 0 {
		pick := ""
		for _, n := range []string{"main", "master", "trunk", "develop"} {
			if refs["refs/heads/"+n] != "" && pick == "" {
				pick = n
			}
		}
		if pick == "" {
			bs, _ := g.Branches(ctx)
			pick = bs[0].Short()
		}
		if err := s.SetDefaultBranch(ctx, u.r, pick); err != nil {
			return err
		}
	}
	u.report("Branches", b, "")
	u.report("Tags", t, "")
	if want != "" {
		u.say(ctx, "Writing the history again with %s", want)
		f, err := oid.ParseFormat(want, "")
		if err != nil {
			return err
		}
		if err := s.ConvertFormat(ctx, u.r, f); err != nil {
			return err
		}
		u.report("Format", 0, "The history was written again with "+want+". The old commit IDs still lead to the right place.")
	}
	return s.Later(ctx, "repo-info", fmt.Sprint(u.r.ID), u.r.ID, 0)
}

// id gives what a commit is called here.
func (u *run) id(ctx context.Context, sha string) string {
	if sha == "" || u.i.Options.V.Format == "" {
		return sha
	}
	return or(u.x.S.MapID(ctx, u.r, sha), sha)
}

var rePointer = regexp.MustCompile(`^version https://git-lfs\.github\.com/spec/v1\n(?:.*\n)*oid sha256:([0-9a-f]{64})\nsize (\d+)\n`)

// lfs brings the large files that the history points to.
func (u *run) lfs(ctx context.Context) error {
	s := u.x.S
	if !s.Cfg.Components.LFS {
		return nil
	}
	g := s.Git(u.r)
	out, err := g.Run(ctx, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype) %(objectsize) %(objectname)", "--unordered")
	if err != nil {
		return err
	}
	size := map[string]int64{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || f[0] != "blob" || len(f[1]) != 3 || f[1] < "120" || f[1] > "300" {
			continue
		}
		o, err := g.Read(f[2])
		if err != nil {
			continue
		}
		if m := rePointer.FindSubmatch(o.Data); m != nil {
			size[string(m[1])], _ = strconv.ParseInt(string(m[2]), 10, 64)
		}
	}
	for id := range size {
		if s.DB.Has(ctx, "SELECT 1 FROM lfs_objects WHERE repo_id=? AND oid=?", u.r.ID, id) {
			delete(size, id)
		}
	}
	if len(size) == 0 {
		return nil
	}
	type obj struct {
		OID     string `json:"oid"`
		Size    int64  `json:"size"`
		Actions map[string]struct {
			Href   string            `json:"href"`
			Header map[string]string `json:"header"`
		} `json:"actions,omitempty"`
		Error *struct{ Message string } `json:"error,omitempty"`
	}
	var todo []obj
	for id, n := range size {
		todo = append(todo, obj{OID: id, Size: n})
	}
	n, missing := 0, 0
	for part := range slices.Chunk(todo, 100) {
		b, _ := json.Marshal(M{"operation": "download", "transfers": []string{"basic"}, "objects": part})
		q, err := http.NewRequestWithContext(ctx, "POST", u.c.Clone+"/info/lfs/objects/batch", bytes.NewReader(b))
		if err != nil {
			return err
		}
		q.Header.Set("Accept", "application/vnd.git-lfs+json")
		q.Header.Set("Content-Type", "application/vnd.git-lfs+json")
		if u.c.token != "" {
			q.SetBasicAuth("x-access-token", u.c.token)
		}
		r, err := u.c.http.Do(q)
		if err != nil {
			return core.Bad(502, "%s doesn't answer.", u.c.host())
		}
		var a struct{ Objects []obj }
		err = json.NewDecoder(r.Body).Decode(&a)
		r.Body.Close()
		if err != nil || r.StatusCode != 200 {
			return core.Bad(502, "%s answered %d when asked for large files.", u.c.host(), r.StatusCode)
		}
		for _, o := range a.Objects {
			d, ok := o.Actions["download"]
			if !ok || size[o.OID] != o.Size {
				missing++
				continue
			}
			if err := u.large(ctx, o.OID, o.Size, d.Href, d.Header); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				missing++
				continue
			}
			n++
			u.tick(ctx, "Large files: %d of %d", n, len(todo))
		}
	}
	u.report("Large files", n, "")
	if missing > 0 {
		return core.Bad(502, "%d large files can't be fetched from %s.", missing, u.c.host())
	}
	return nil
}

func (u *run) large(ctx context.Context, id string, size int64, href string, head map[string]string) error {
	q, err := http.NewRequestWithContext(ctx, "GET", href, nil)
	if err != nil {
		return err
	}
	for k, v := range head {
		q.Header.Set(k, v)
	}
	r, err := u.c.http.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return core.Bad(502, "%s answered %d", q.URL.Host, r.StatusCode)
	}
	return u.x.S.StoreLFS(ctx, u.r, id, size, r.Body)
}

func (u *run) wiki(ctx context.Context, token string) error {
	s := u.x.S
	if !s.Cfg.Components.Wiki {
		return nil
	}
	from, err := s.Reach(ctx, strings.TrimSuffix(u.c.Clone, ".git")+".wiki.git", "", token, false)
	if err != nil {
		if u.info.HasWiki || u.c.API == "" {
			return nil // turned on, but nobody wrote anything
		}
		return err
	}
	f, err := git.RemoteFormat(ctx, from.URL, from.Env)
	if err != nil {
		return nil
	}
	g, err := s.Wiki(ctx, u.r, true)
	if err != nil {
		return err
	}
	into := g
	if f != string(u.r.Format) {
		if !g.IsEmpty(ctx) {
			return nil
		}
		dir, err := os.MkdirTemp(s.Cfg.Instance.Data, "wiki-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if into, err = git.Init(ctx, dir+"/there.git", oid.Format(f), "main"); err != nil {
			return err
		}
	}
	if _, err := into.RunIn(ctx, nil, from.Env, "fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", "--update-head-ok", "--", from.URL, "+refs/heads/*:refs/heads/*"); err != nil {
		return err
	}
	if into != g {
		if _, err := git.Convert(ctx, into, g); err != nil {
			return err
		}
	}
	bs, err := g.Branches(ctx)
	if err != nil || len(bs) == 0 {
		return err
	}
	if _, err := g.Branch(g.Head(ctx)); err != nil {
		if err := g.SetHead(ctx, bs[0].Short()); err != nil {
			return err
		}
	}
	u.report("Wiki pages", len(s.WikiPages(ctx, u.r)), "")
	return nil
}

// person finds who somebody over there is here.
func (u *run) person(ctx context.Context, j *userJSON) int64 {
	if j == nil || j.Login == "" || j.Login == "ghost" {
		return 0
	}
	k := strings.ToLower(j.Login)
	if id, ok := u.who[k]; ok {
		return id
	}
	id := int64(0)
	name := u.i.Options.V.People[k]
	switch {
	case name != "":
		if v, err := u.x.S.UserByLogin(ctx, name); err == nil {
			id = v.ID
		}
	case k == u.me:
		id = u.i.UserID
	}
	if id == 0 {
		// The other server can only speak for addresses of its own.
		at := j.HTMLURL
		if w, err := url.Parse(at); err != nil || w.Host != u.c.host() {
			at = u.c.Web + "/" + url.PathEscape(j.Login)
		}
		v, err := u.x.S.Person(ctx, j.Login, u.c.host(), at)
		if err != nil {
			u.x.S.Log.Warn("import", "person", j.Login, "error", err)
		} else {
			id = v.ID
		}
	}
	u.who[k] = id
	return id
}

func (u *run) bringLabels(ctx context.Context) error {
	s := u.x.S
	old, err := db.Many[core.Label](ctx, s.DB, "WHERE t.repo_id=?", u.r.ID)
	if err != nil {
		return err
	}
	u.labels = map[string]int64{}
	have := map[string]*core.Label{}
	for _, l := range old {
		have[l.Lower] = l
		u.labels[l.Lower] = l.ID
	}
	if u.i.Since == 0 && u.wants("labels") {
		// The labels that every new repository starts with make room.
		for k, l := range have {
			if !s.DB.Has(ctx, "SELECT 1 FROM issue_labels WHERE label_id=?", l.ID) {
				s.DB.Exec(ctx, "DELETE FROM labels WHERE id=?", l.ID)
				delete(have, k)
				delete(u.labels, k)
			}
		}
	}
	n := 0
	err = each(ctx, u.c, "/repos/"+u.c.full()+"/labels", func(j *labelJSON) (bool, error) {
		n++
		return true, u.label(ctx, *j, have[strings.ToLower(j.Name)])
	})
	u.report("Labels", n, "")
	return err
}

func (u *run) label(ctx context.Context, j labelJSON, l *core.Label) error {
	k := strings.ToLower(j.Name)
	if l == nil {
		l = &core.Label{RepoID: u.r.ID}
	}
	l.Name, l.Lower, l.Color, l.Desc = j.Name, k, or(strings.ToLower(j.Color), "ededed"), j.Description
	var err error
	if l.ID != 0 {
		err = db.Save(ctx, u.x.S.DB, l)
	} else {
		err = db.Insert(ctx, u.x.S.DB, l)
	}
	u.labels[k] = l.ID
	return err
}

func (u *run) bringMilestones(ctx context.Context) error {
	u.milestones = map[int64]int64{}
	n := 0
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/milestones?state=all&direction=asc", func(j *milestoneJSON) (bool, error) {
		m, err := db.One[core.Milestone](ctx, u.x.S.DB, "WHERE t.repo_id=? AND t.number=?", u.r.ID, j.Number)
		if err != nil {
			m = &core.Milestone{RepoID: u.r.ID, Number: j.Number, CreatorID: u.person(ctx, j.Creator)}
		}
		m.Title, m.Desc, m.State, m.DueOn, m.CreatedAt, m.UpdatedAt, m.ClosedAt = j.Title, j.Description, j.State, int64(j.DueOn), int64(j.CreatedAt), int64(j.UpdatedAt), int64(j.ClosedAt)
		if m.ID != 0 {
			err = db.Save(ctx, u.x.S.DB, m)
		} else {
			err = db.Insert(ctx, u.x.S.DB, m)
		}
		u.milestones[j.Number] = m.ID
		n++
		return true, err
	})
	u.report("Milestones", n, "")
	return err
}

func since(at int64) string {
	if at == 0 {
		return ""
	}
	return "&since=" + url.QueryEscape(time.Unix(at-60, 0).UTC().Format(time.RFC3339))
}

// issues brings issues and pull requests, which share their numbers.
func (u *run) issues(ctx context.Context) error {
	s := u.x.S
	pulls := map[int64]*pullJSON{}
	if u.wants("pulls") {
		u.say(ctx, "Looking at the pull requests")
		err := each(ctx, u.c, "/repos/"+u.c.full()+"/pulls?state=all&sort=updated&direction=desc", func(j *pullJSON) (bool, error) {
			pulls[j.Number] = j
			u.tick(ctx, "Looking at the pull requests: %d", len(pulls))
			return u.i.Since == 0 || int64(j.UpdatedAt) > u.i.Since-60, nil
		})
		if err != nil {
			return err
		}
	}
	var clash, bare []string
	ni, np := 0, 0
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/issues?state=all&sort=created&direction=asc"+since(u.i.Since), func(j *issueJSON) (bool, error) {
		if j.Pull != nil && !u.wants("pulls") || j.Pull == nil && !u.wants("issues") {
			return true, nil
		}
		i, err := db.One[core.Issue](ctx, s.DB, "WHERE t.repo_id=? AND t.number=?", u.r.ID, j.Number)
		if err != nil {
			i = &core.Issue{RepoID: u.r.ID, Number: j.Number, RemoteURL: j.HTMLURL}
		} else if i.RemoteURL != j.HTMLURL {
			clash = append(clash, fmt.Sprintf("#%d", j.Number))
			return true, nil
		}
		i.Title, i.Body, i.State, i.Reason, i.Locked, i.LockReason = j.Title, u.words(ctx, j.Body), j.State, j.Reason, j.Locked, j.LockReason
		i.AuthorID, i.ClosedBy = u.person(ctx, j.User), u.person(ctx, j.ClosedBy)
		i.CreatedAt, i.UpdatedAt, i.ClosedAt = int64(j.CreatedAt), int64(j.UpdatedAt), int64(j.ClosedAt)
		i.MilestoneID = 0
		if j.Milestone != nil {
			i.MilestoneID = u.milestones[j.Milestone.Number]
		}
		var p *core.Pull
		if pj := pulls[j.Number]; j.Pull != nil && pj != nil {
			if p, err = u.pull(ctx, i, pj); err != nil {
				return false, err
			}
		}
		if i.IsPull = j.Pull != nil && (p != nil || i.IsPull); j.Pull != nil && !i.IsPull {
			bare = append(bare, fmt.Sprintf("#%d", j.Number))
		}
		err = s.DB.Tx(ctx, func(ctx context.Context) error {
			if i.ID != 0 {
				err = db.Save(ctx, s.DB, i)
			} else {
				err = db.Insert(ctx, s.DB, i)
			}
			if err != nil {
				return err
			}
			s.DB.Exec(ctx, "DELETE FROM issue_labels WHERE issue_id=?", i.ID)
			for _, l := range j.Labels {
				if u.labels[strings.ToLower(l.Name)] == 0 {
					if err := u.label(ctx, l, nil); err != nil {
						return err
					}
				}
				s.DB.Exec(ctx, "INSERT INTO issue_labels (issue_id,label_id) VALUES (?,?) ON CONFLICT DO NOTHING", i.ID, u.labels[strings.ToLower(l.Name)])
			}
			s.DB.Exec(ctx, "DELETE FROM issue_assignees WHERE issue_id=?", i.ID)
			for _, a := range j.Assignees {
				if id := u.person(ctx, a); id != 0 {
					s.DB.Exec(ctx, "INSERT INTO issue_assignees (issue_id,user_id) VALUES (?,?) ON CONFLICT DO NOTHING", i.ID, id)
				}
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if p != nil {
			if err := s.PutPull(ctx, u.r, i, p); err != nil {
				return false, fmt.Errorf("pull request %d: %w", j.Number, err)
			}
			for _, a := range pulls[j.Number].Reviewers {
				if id := u.person(ctx, a); id != 0 && i.Open() {
					s.DB.Exec(ctx, "INSERT INTO review_requests (issue_id,user_id,created_at) VALUES (?,?,?) ON CONFLICT DO NOTHING", i.ID, id, i.UpdatedAt)
				}
			}
		}
		u.follow(ctx, i.AuthorID, i.ID, "author")
		if err := u.reactions(ctx, j.Reactions, fmt.Sprintf("/repos/%s/issues/%d/reactions", u.c.full(), j.Number), "issue", i.ID); err != nil {
			return false, err
		}
		if j.Pull != nil {
			np++
		} else {
			ni++
		}
		u.tick(ctx, "Issues and pull requests: %d", ni+np)
		return true, nil
	})
	u.report("Issues", ni, "")
	u.report("Pull requests", np, "")
	if len(bare) > 0 {
		u.trouble("Pull requests", core.Bad(422, "The commits of %s are gone over there, so they are issues here.", strings.Join(bare, ", ")))
	}
	if len(clash) > 0 {
		u.trouble("Issues", core.Bad(422, "%s were left out, because something else has these numbers here.", strings.Join(clash, ", ")))
	}
	return err
}

// follow lets people who have an account here hear of answers.
func (u *run) follow(ctx context.Context, who, issue int64, why string) {
	if v := u.x.S.UserByID(ctx, who); v.ID != 0 && !v.Remote() {
		u.x.S.Subscribe(ctx, who, "issue", issue, why)
	}
}

func (u *run) pull(ctx context.Context, i *core.Issue, j *pullJSON) (*core.Pull, error) {
	s := u.x.S
	g := s.Git(u.r)
	p := &core.Pull{}
	if i.ID != 0 {
		if old, err := db.One[core.Pull](ctx, s.DB, "WHERE t.issue_id=?", i.ID); err == nil {
			p = old
		}
	}
	head := u.id(ctx, j.Head.SHA)
	if !g.Has(head) {
		return nil, nil
	}
	p.HeadID, p.HeadRef, p.BaseRef, p.Draft, p.MaintEdit = head, j.Head.Ref, j.Base.Ref, j.Draft, j.MaintEdit
	p.BaseID = u.id(ctx, j.Base.SHA)
	p.HeadOwnerID = u.person(ctx, j.Head.User)
	switch {
	case j.Head.Repo != nil && strings.EqualFold(j.Head.Repo.FullName, u.info.FullName):
		p.HeadRepoID, p.HeadOwnerID = u.r.ID, u.r.OwnerID
		if _, err := g.Branch(p.HeadRef); err != nil {
			p.HeadDeleted = true
		}
	case j.Head.Repo != nil:
		p.HeadURL = or(j.Head.Repo.HTMLURL, u.c.Web+"/"+j.Head.Repo.FullName)
	default:
		p.HeadDeleted = true
	}
	if j.MergedAt != 0 {
		p.MergedAt, p.MergeID, p.MergeMethod = int64(j.MergedAt), u.id(ctx, j.MergeID), "merge"
		if c, err := g.Commit(p.MergeID); err == nil && len(c.Parents) < 2 {
			p.MergeMethod = "squash"
		}
	}
	return p, nil
}

func (u *run) reactions(ctx context.Context, r reactionsJSON, at, kind string, id int64) error {
	if r.Total == 0 {
		return nil
	}
	return each(ctx, u.c, at, func(j *struct {
		User      *userJSON
		Content   string
		CreatedAt stamp `json:"created_at"`
	}) (bool, error) {
		who := u.person(ctx, j.User)
		if who == 0 {
			return true, nil
		}
		_, err := u.x.S.DB.Exec(ctx, "INSERT INTO reactions (kind,subject_id,user_id,content,created_at) VALUES (?,?,?,?,?) ON CONFLICT DO NOTHING", kind, id, who, j.Content, int64(j.CreatedAt))
		return true, err
	})
}

func number(address string) int64 {
	n, _ := strconv.ParseInt(path.Base(address), 10, 64)
	return n
}

func (u *run) issueID(ctx context.Context, n int64) int64 {
	id, _ := u.x.S.DB.Int(ctx, "SELECT id FROM issues WHERE repo_id=? AND number=? AND remote_url<>''", u.r.ID, n)
	return id
}

func (u *run) comments(ctx context.Context) error {
	s := u.x.S
	n := 0
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/issues/comments?sort=created&direction=asc"+since(u.i.Since), func(j *commentJSON) (bool, error) {
		id := u.issueID(ctx, number(j.IssueURL))
		if id == 0 {
			return true, nil
		}
		c, err := db.One[core.Comment](ctx, s.DB, "WHERE t.repo_id=? AND t.remote_url=?", u.r.ID, j.HTMLURL)
		if err != nil {
			c = &core.Comment{Kind: core.OnIssue, RepoID: u.r.ID, SubjectID: id, RemoteURL: j.HTMLURL, AuthorID: u.person(ctx, j.User), CreatedAt: int64(j.CreatedAt)}
		}
		c.Body, c.UpdatedAt = u.words(ctx, j.Body), int64(j.UpdatedAt)
		if c.UpdatedAt > c.CreatedAt {
			c.EditedAt = c.UpdatedAt
		}
		if c.ID != 0 {
			err = db.Save(ctx, s.DB, c, "body", "updated_at", "edited_at")
		} else {
			err = db.Insert(ctx, s.DB, c)
		}
		if err != nil {
			return false, err
		}
		u.follow(ctx, c.AuthorID, id, "comment")
		n++
		u.tick(ctx, "Comments: %d", n)
		return true, u.reactions(ctx, j.Reactions, fmt.Sprintf("/repos/%s/issues/comments/%d/reactions", u.c.full(), j.ID), "comment", c.ID)
	})
	u.report("Comments", n, "")
	return err
}

func (u *run) reviews(ctx context.Context) error {
	s := u.x.S
	is, err := db.Many[core.Issue](ctx, s.DB, "WHERE t.repo_id=? AND t.pull=1 AND t.remote_url<>'' AND t.updated_at>=? ORDER BY t.number", u.r.ID, u.i.Since-60)
	if err != nil {
		return err
	}
	ids := map[int64]int64{}
	n := 0
	for k, i := range is {
		err := each(ctx, u.c, fmt.Sprintf("/repos/%s/pulls/%d/reviews", u.c.full(), i.Number), func(j *reviewJSON) (bool, error) {
			if j.State == "PENDING" {
				return true, nil
			}
			v, err := db.One[core.Review](ctx, s.DB, "WHERE t.repo_id=? AND t.remote_url=?", u.r.ID, j.HTMLURL)
			if err != nil {
				at := int64(j.SubmittedAt)
				v = &core.Review{RepoID: u.r.ID, IssueID: i.ID, AuthorID: u.person(ctx, j.User), RemoteURL: j.HTMLURL, CommitID: u.id(ctx, j.CommitID), CreatedAt: at, SubmittedAt: at, UpdatedAt: at}
			}
			v.State, v.Body = strings.ToUpper(j.State), u.words(ctx, j.Body)
			if v.ID != 0 {
				err = db.Save(ctx, s.DB, v, "state", "body")
			} else if err = db.Insert(ctx, s.DB, v); err == nil {
				n++
				err = db.Insert(ctx, s.DB, &core.IssueEvent{RepoID: u.r.ID, IssueID: i.ID, ActorID: v.AuthorID, Event: "reviewed", CommitID: v.CommitID, Data: core.Data{V: M{"review": v.ID}}, CreatedAt: v.SubmittedAt})
			}
			ids[j.ID] = v.ID
			return true, err
		})
		if err != nil {
			return err
		}
		u.tick(ctx, "Reviews: %d of %d pull requests", k+1, len(is))
	}
	u.report("Reviews", n, "")
	// Comments on lines. Answers point to the first comment of their thread.
	first := map[int64]*core.Comment{}
	touched := map[int64]bool{}
	n = 0
	err = each(ctx, u.c, "/repos/"+u.c.full()+"/pulls/comments?sort=created&direction=asc"+since(u.i.Since), func(j *commentJSON) (bool, error) {
		num := number(j.PullURL)
		issue := u.issueID(ctx, num)
		if issue == 0 {
			return true, nil
		}
		c, err := db.One[core.Comment](ctx, s.DB, "WHERE t.repo_id=? AND t.remote_url=?", u.r.ID, j.HTMLURL)
		if err != nil {
			c = &core.Comment{Kind: core.OnReview, RepoID: u.r.ID, SubjectID: issue, RemoteURL: j.HTMLURL, AuthorID: u.person(ctx, j.User), ReviewID: ids[j.Review], CreatedAt: int64(j.CreatedAt),
				CommitID: u.id(ctx, j.CommitID), OrigCommitID: u.id(ctx, j.OrigCommit), Path: j.Path, Hunk: j.Hunk, Line: j.Line, OrigLine: j.OrigLine, StartLine: j.StartLine, OrigStartLine: j.OrigStartLine, Side: or(j.Side, "RIGHT"), StartSide: j.StartSide, SubjectType: or(j.SubjectType, "line")}
			if c.StartLine == 0 {
				c.StartSide = ""
			}
		}
		c.Body, c.UpdatedAt = u.words(ctx, j.Body), int64(j.UpdatedAt)
		if c.UpdatedAt > c.CreatedAt {
			c.EditedAt = c.UpdatedAt
		}
		if c.ID != 0 {
			first[j.ID] = c
			return true, db.Save(ctx, s.DB, c, "body", "updated_at", "edited_at")
		}
		if up := first[j.ReplyTo]; up != nil {
			c.ThreadID, c.ReplyTo = up.ThreadID, up.ID
		} else {
			t := &core.Thread{RepoID: u.r.ID, IssueID: issue, Path: j.Path, Outdated: j.Line == 0 && c.SubjectType == "line", CreatedAt: c.CreatedAt}
			if err := db.Insert(ctx, s.DB, t); err != nil {
				return false, err
			}
			c.ThreadID = t.ID
		}
		if err := db.Insert(ctx, s.DB, c); err != nil {
			return false, err
		}
		if c.ReplyTo == 0 {
			first[j.ID] = c
		}
		touched[num] = true
		n++
		u.tick(ctx, "Comments on lines: %d", n)
		return true, u.reactions(ctx, j.Reactions, fmt.Sprintf("/repos/%s/pulls/comments/%d/reactions", u.c.full(), j.ID), "comment", c.ID)
	})
	u.report("Comments on lines", n, "")
	if err != nil {
		return err
	}
	// Which threads are settled is only in the other API, which needs a token.
	if u.c.token != "" {
		for num := range touched {
			u.resolved(ctx, num, first)
		}
	}
	return nil
}

func (u *run) resolved(ctx context.Context, num int64, first map[int64]*core.Comment) {
	var d struct {
		Repository struct {
			PullRequest struct {
				ReviewThreads struct {
					Nodes []struct {
						IsResolved bool
						ResolvedBy *struct{ Login, URL string }
						Comments   struct {
							Nodes []struct{ DatabaseID int64 }
						}
					}
				}
			}
		}
	}
	err := u.c.graph(ctx, `query($o:String!,$n:String!,$p:Int!){repository(owner:$o,name:$n){pullRequest(number:$p){reviewThreads(first:100){nodes{isResolved resolvedBy{login url} comments(first:1){nodes{databaseId}}}}}}}`, M{"o": u.c.Owner, "n": u.c.Name, "p": num}, &d)
	if err != nil {
		return
	}
	for _, t := range d.Repository.PullRequest.ReviewThreads.Nodes {
		if !t.IsResolved || len(t.Comments.Nodes) == 0 {
			continue
		}
		c := first[t.Comments.Nodes[0].DatabaseID]
		if c == nil {
			continue
		}
		who := c.AuthorID
		if t.ResolvedBy != nil {
			who = u.person(ctx, &userJSON{Login: t.ResolvedBy.Login, HTMLURL: t.ResolvedBy.URL})
		}
		u.x.S.DB.Exec(ctx, "UPDATE threads SET resolved_by=? WHERE id=?", who, c.ThreadID)
	}
}

// history are the entries that mean the same here.
var history = strings.Fields("closed reopened merged labeled unlabeled assigned unassigned milestoned demilestoned renamed locked unlocked referenced head_ref_deleted head_ref_restored review_requested review_request_removed review_dismissed convert_to_draft ready_for_review pinned unpinned")

func (u *run) events(ctx context.Context) error {
	s := u.x.S
	newest, n := u.i.LastEvent, 0
	var all []*core.IssueEvent
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/issues/events", func(j *eventJSON) (bool, error) {
		if j.ID <= u.i.LastEvent {
			return false, nil // newest first, so the rest is here
		}
		newest = max(newest, j.ID)
		if j.Issue == nil || !slices.Contains(history, j.Event) {
			return true, nil
		}
		id := u.issueID(ctx, j.Issue.Number)
		if id == 0 {
			return true, nil
		}
		e := &core.IssueEvent{RepoID: u.r.ID, IssueID: id, ActorID: u.person(ctx, j.Actor), Event: j.Event, CommitID: u.id(ctx, j.CommitID), CreatedAt: int64(j.CreatedAt)}
		d := M{}
		switch j.Event {
		case "labeled", "unlabeled":
			if j.Label == nil {
				return true, nil
			}
			d["label"] = M{"name": j.Label.Name, "color": j.Label.Color}
		case "assigned", "unassigned":
			d["assignee"] = u.person(ctx, j.Assignee)
		case "milestoned", "demilestoned":
			if j.Milestone != nil {
				d["milestone"] = j.Milestone.Title
			}
		case "renamed":
			if j.Rename != nil {
				d["from"], d["to"] = j.Rename.From, j.Rename.To
			}
		case "closed":
			if j.Reason != "" {
				d["state_reason"] = j.Reason
			}
		case "locked":
			d["lock_reason"] = j.LockReason
		case "review_requested", "review_request_removed":
			if j.Reviewer == nil {
				return true, nil
			}
			d["reviewer"] = u.person(ctx, j.Reviewer)
		case "referenced":
			if !strings.Contains(strings.ToLower(j.CommitURL), strings.ToLower("/"+u.info.FullName+"/")) {
				return true, nil // a commit in another repository
			}
			d["repo"] = u.r.ID
		case "merged":
			s.DB.Exec(ctx, "UPDATE pulls SET merged_by=? WHERE issue_id=? AND merged_at>0", e.ActorID, id)
			if b, _ := s.DB.Str(ctx, "SELECT base_ref FROM pulls WHERE issue_id=?", id); b != "" {
				d["base"] = b
			}
		case "head_ref_deleted", "head_ref_restored":
			if b, _ := s.DB.Str(ctx, "SELECT head_ref FROM pulls WHERE issue_id=?", id); b != "" {
				d["ref"] = b
			}
		case "review_dismissed":
			if j.Dismissed != nil {
				d["state"], d["message"] = strings.ToUpper(j.Dismissed.State), j.Dismissed.Message
			}
		}
		e.Data.V = d
		n++
		u.tick(ctx, "History of issues: %d", n)
		all = append(all, e)
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, e := range slices.Backward(all) { // oldest first, as it happened
		if err := db.Insert(ctx, s.DB, e); err != nil {
			return err
		}
	}
	u.i.LastEvent = newest
	u.report("Entries in their history", n, "")
	return nil
}

func (u *run) links(ctx context.Context) error {
	s := u.x.S
	is, err := db.Many[core.Issue](ctx, s.DB, "WHERE t.repo_id=? AND t.remote_url<>'' AND t.updated_at>=? ORDER BY t.id", u.r.ID, u.i.Since-60)
	if err != nil {
		return err
	}
	for _, i := range is {
		s.Links(ctx, u.r, i, i.Body, i.AuthorID, i.CreatedAt)
		cs, err := db.Many[core.Comment](ctx, s.DB, "WHERE t.subject_id=? AND t.kind IN ('issue','review') ORDER BY t.id", i.ID)
		if err != nil {
			return err
		}
		for _, c := range cs {
			s.Links(ctx, u.r, i, c.Body, c.AuthorID, c.CreatedAt)
		}
	}
	return nil
}

func (u *run) releases(ctx context.Context) error {
	s := u.x.S
	n, files := 0, 0
	var lost []string
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/releases", func(j *releaseJSON) (bool, error) {
		x, err := db.One[core.Release](ctx, s.DB, "WHERE t.repo_id=? AND t.tag=?", u.r.ID, j.Tag)
		if err != nil {
			x = &core.Release{RepoID: u.r.ID, Tag: j.Tag, AuthorID: u.person(ctx, j.Author), CreatedAt: int64(j.CreatedAt), Latest: "legacy"}
		}
		x.Target, x.Name, x.Body, x.Draft, x.Prerelease, x.PublishedAt, x.UpdatedAt = u.id(ctx, j.Target), j.Name, u.words(ctx, j.Body), j.Draft, j.Prerelease, int64(j.PublishedAt), max(int64(j.PublishedAt), int64(j.CreatedAt))
		if x.ID != 0 {
			err = db.Save(ctx, s.DB, x)
		} else {
			err = db.Insert(ctx, s.DB, x)
		}
		if err != nil {
			return false, err
		}
		for _, a := range j.Assets {
			if s.DB.Has(ctx, "SELECT 1 FROM assets WHERE release_id=? AND name=?", x.ID, a.Name) {
				continue
			}
			u.say(ctx, "Release %s: %s", j.Tag, a.Name)
			b, _, err := u.c.file(ctx, a.URL, "application/octet-stream")
			if err == nil {
				var key, sum string
				var size int64
				key, size, sum, err = s.PutBlob(ctx, "assets", b, 0)
				b.Close()
				if err == nil {
					err = db.Insert(ctx, s.DB, &core.Asset{RepoID: u.r.ID, ReleaseID: x.ID, Name: a.Name, Label: a.Label, ContentType: a.ContentType, Size: size, Digest: "sha256:" + strings.TrimPrefix(sum, "sha256:"), Blob: key, Downloads: a.Downloads, UploaderID: u.person(ctx, a.Uploader), CreatedAt: int64(a.CreatedAt), UpdatedAt: int64(a.CreatedAt)})
				}
			}
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if err != nil {
				lost = append(lost, j.Tag+"/"+a.Name)
				continue
			}
			files++
		}
		n++
		return true, nil
	})
	u.report("Releases", n, "")
	u.report("Files of releases", files, "")
	if len(lost) > 0 {
		u.trouble("Files of releases", core.Bad(502, "These can't be fetched: %s", strings.Join(lost, ", ")))
	}
	return err
}

var reFile = regexp.MustCompile(`https://(?:github\.com/(?:user-attachments/(?:assets|files)/[\w./%-]+|[\w.-]+/[\w.-]+/(?:assets|files)/\d+/[\w.%-]+)|(?:private-)?user-images\.githubusercontent\.com/[\w./%?=&;-]+)`)

// words makes a text at home here: links to the old place lead to the new
// one, and files that were attached come along.
func (u *run) words(ctx context.Context, s string) string {
	if u.info.FullName == "" || s == "" {
		return s
	}
	old := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(u.c.Web+"/"+u.info.FullName) + `/(issues|pull|commit|blob|tree|releases|discussions|wiki|compare|milestone|labels)\b`)
	s = old.ReplaceAllString(s, strings.ReplaceAll(u.x.S.Cfg.Instance.URL+"/"+u.r.Full(), "$", "$$")+"/$1")
	at := u.c.Web + "/files/"
	if !u.wants("files") || !reFile.MatchString(s) && !strings.Contains(s, at) {
		return s
	}
	bring := func(from string) string {
		if to := u.x.S.Get(ctx, fmt.Sprintf("import:%d:%s", u.r.ID, from)); to != "" {
			return to
		}
		b, h, err := u.c.file(ctx, strings.ReplaceAll(from, "&amp;", "&"), "*/*")
		if err != nil {
			u.n["lost"]++
			return from
		}
		defer b.Close()
		p, _ := url.Parse(from)
		n := path.Base(p.Path)
		if path.Ext(n) == "" {
			n += map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp", "image/svg+xml": ".svg", "video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm"}[strings.Split(h.Get("Content-Type"), ";")[0]]
		}
		f, err := u.x.S.AddUpload(ctx, u.r.ID, n, io.LimitReader(b, int64(u.x.S.Cfg.Limits.UploadMB)<<20+1))
		if err != nil {
			u.n["lost"]++
			return from
		}
		u.n["files"]++
		to := "/files/" + f.Token + "/" + url.PathEscape(f.Name)
		u.x.S.Set(ctx, fmt.Sprintf("import:%d:%s", u.r.ID, from), to, 0)
		return to
	}
	s = reFile.ReplaceAllStringFunc(s, bring)
	if strings.Contains(s, at) {
		s = regexp.MustCompile(regexp.QuoteMeta(at)+`[\w./%-]+`).ReplaceAllStringFunc(s, bring)
	}
	return s
}

func (u *run) settings(ctx context.Context) error {
	s := u.x.S
	if len(u.info.Topics) > 0 {
		u.r.Topics.V = u.info.Topics
		if err := s.SaveRepo(ctx, u.r, "topics"); err != nil {
			return err
		}
		u.report("Topics", len(u.info.Topics), "")
	}
	n := 0
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/rulesets?includes_parents=false", func(j *struct {
		ID   int64
		Name string
	}) (bool, error) {
		var v struct {
			Name, Target, Enforcement string
			Conditions                core.Cond
			Rules                     []core.Rule
		}
		if err := u.c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", u.c.full(), j.ID), &v); err != nil {
			return true, nil
		}
		x, err := db.One[core.Ruleset](ctx, s.DB, "WHERE t.repo_id=? AND t.name=? AND t.classic=0", u.r.ID, v.Name)
		if err != nil {
			x = &core.Ruleset{RepoID: u.r.ID}
		}
		x.Name, x.Target, x.Enforcement, x.Conditions.V, x.Rules.V = v.Name, or(v.Target, "branch"), or(v.Enforcement, "active"), v.Conditions, v.Rules
		if err := s.SaveRuleset(ctx, x); err != nil {
			u.trouble("Rule "+v.Name, err)
			return true, nil
		}
		n++
		return true, nil
	})
	u.report("Rulesets", n, map[bool]string{true: "The bypass list has to be chosen again."}[n > 0])
	if err != nil && !errors.Is(err, errGone) {
		u.trouble("Rulesets", err)
	}
	if err := u.protection(ctx); err != nil && !errors.Is(err, errGone) {
		u.trouble("Protected branches", err)
	}
	// What can't come along is named, so that nobody has to find out later.
	names := func(at, list string) []string {
		var m map[string]json.RawMessage
		if u.c.get(ctx, "/repos/"+u.c.full()+at+"?per_page=100", &m) != nil {
			return nil
		}
		var l []struct{ Name, Value string }
		json.Unmarshal(m[list], &l)
		var out []string
		for _, v := range l {
			out = append(out, v.Name)
			if list == "variables" {
				u.variable(ctx, v.Name, v.Value)
			}
		}
		return out
	}
	if u.c.token != "" {
		if l := names("/actions/variables", "variables"); len(l) > 0 {
			u.report("Variables", len(l), "")
		}
		if l := names("/actions/secrets", "secrets"); len(l) > 0 {
			u.report("Secrets to enter again", 0, strings.Join(l, ", "))
		}
	}
	if es, _ := s.Git(u.r).Tree(ctx, "HEAD", ".github/workflows", false); len(es) > 0 {
		u.report("Workflows", len(es), "They stay disabled until you enable them.")
	}
	return nil
}

// protection brings the older kind of rules, one branch at a time.
func (u *run) protection(ctx context.Context) error {
	if u.c.token == "" {
		return nil // only administrators may read them
	}
	n, lists := 0, false
	err := each(ctx, u.c, "/repos/"+u.c.full()+"/branches?protected=true", func(j *struct{ Name string }) (bool, error) {
		var m map[string]json.RawMessage
		err := u.c.get(ctx, "/repos/"+u.c.full()+"/branches/"+url.PathEscape(j.Name)+"/protection", &m)
		if errors.Is(err, errGone) {
			return true, nil // protected by a ruleset
		}
		if err != nil {
			return false, err
		}
		in := M{}
		for k, v := range m {
			var sw struct{ Enabled *bool }
			if json.Unmarshal(v, &sw) == nil && sw.Enabled != nil {
				in[k] = *sw.Enabled
				continue
			}
			var o M
			if json.Unmarshal(v, &o) != nil {
				continue
			}
			switch k {
			case "required_status_checks":
				var names []any
				for _, c := range asList(o["checks"]) {
					if c, ok := c.(M); ok {
						names = append(names, c["context"])
					}
				}
				if len(names) == 0 {
					names = asList(o["contexts"])
				}
				in[k] = M{"strict": o["strict"], "contexts": names}
			case "required_pull_request_reviews":
				lists = lists || o["dismissal_restrictions"] != nil || o["bypass_pull_request_allowances"] != nil
				delete(o, "dismissal_restrictions")
				delete(o, "bypass_pull_request_allowances")
				in[k] = o
			case "restrictions":
				lists = true
				in[k] = M{"users": []string{}, "teams": []string{}, "apps": []string{}}
			}
		}
		b, _ := json.Marshal(in)
		var c core.ClassicSettings
		if err := json.Unmarshal(b, &c); err != nil {
			return false, err
		}
		if _, err := u.x.S.SetClassic(ctx, u.r, j.Name, &c); err != nil {
			return false, fmt.Errorf("%s: %w", j.Name, err)
		}
		n++
		return true, nil
	})
	u.report("Protected branches", n, map[bool]string{true: "The people in their lists have to be chosen again."}[lists])
	return err
}

func asList(v any) []any { l, _ := v.([]any); return l }

func (u *run) variable(ctx context.Context, name, value string) {
	if u.x.Vars == nil {
		return
	}
	if err := u.x.Vars(ctx, u.r, name, value); err != nil {
		u.trouble("Variable "+name, err)
	}
}
