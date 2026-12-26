package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/web"
)

// Import is a repository that is brought over.
type Import struct {
	ID        int64         `db:"id"`
	UserID    int64         `db:"user_id"`
	RepoID    int64         `db:"repo_id"`
	URL       string        `db:"url"`
	Options   db.J[Options] `db:"options"`
	Secret    string        `db:"secret"` // the sealed token, while it is needed
	Status    string        `db:"status"` // queued, importing, complete, error
	Step      string        `db:"step"`
	Message   string        `db:"message"`
	Report    db.J[[]Line]  `db:"report"`
	Since     int64         `db:"since"`
	LastEvent int64         `db:"last_event"`
	CreatedAt int64         `db:"created_at"`
	UpdatedAt int64         `db:"updated_at"`
	DoneAt    int64         `db:"done_at"`
}

// Table names the table.
func (Import) Table() string { return "imports" }

// Live reports whether it still runs.
func (i *Import) Live() bool { return i.Status == "queued" || i.Status == "importing" }

// Options is what somebody asked for.
type Options struct {
	Parts  []string          `json:"parts,omitempty"` // empty for all
	People map[string]string `json:"people,omitempty"`
	Format string            `json:"format,omitempty"`
	Keep   bool              `json:"keep,omitempty"` // keep the token to bring newer things later
}

// Line is one line of the report.
type Line struct {
	What string `json:"what"`
	N    int    `json:"n,omitempty"`
	Note string `json:"note,omitempty"`
	Bad  bool   `json:"bad,omitempty"`
}

// Parts are what can be left out. The code always comes.
var Parts = [][2]string{{"issues", "Issues and comments"}, {"pulls", "Pull requests and reviews"}, {"labels", "Labels"}, {"milestones", "Milestones"}, {"releases", "Releases and their files"}, {"wiki", "Wiki"}, {"discussions", "Discussions"}, {"settings", "Rules, topics and variables"}, {"files", "Pictures and files in comments"}}

// Importer is the component.
type Importer struct {
	S   *core.Service
	A   *api.API
	Web *web.Web

	// Vars stores a variable for workflows, when they are on.
	Vars func(ctx context.Context, r *core.Repo, name, value string) error
}

// New connects the component to an instance.
func New(s *core.Service, a *api.API, w *web.Web) *Importer {
	x := &Importer{S: s, A: a, Web: w}
	s.Handle("import", x.task)
	x.rest()
	x.pages()
	return x
}

func (x *Importer) client(p place, token string, say func(string)) *client {
	if say == nil {
		say = func(string) {}
	}
	return &client{place: p, token: token, http: core.Client(x.S.Cfg.Limits.WebhookPrivate, 10*time.Minute), say: say}
}

// Ask is a request for an import.
type Ask struct {
	URL, Token, Name, Visibility string
	Owner                        *core.User
	Options
}

// Start checks the other side, makes the repository and starts bringing things.
func (x *Importer) Start(ctx context.Context, q Ask) (*Import, *core.Repo, error) {
	u := core.From(ctx).User
	if u == nil {
		return nil, nil, core.ErrLogin
	}
	for _, p := range q.Parts {
		if !slices.ContainsFunc(Parts, func(k [2]string) bool { return k[0] == p }) {
			return nil, nil, core.Bad(422, "There is no part called %q.", p)
		}
	}
	p, err := locate(q.URL)
	if err != nil {
		return nil, nil, err
	}
	if p.host() == x.S.Cfg.Host() {
		return nil, nil, core.Bad(422, "That repository is here already. Fork it instead.")
	}
	at, err := url.Parse(p.Clone)
	if err != nil {
		return nil, nil, err
	}
	if err := x.S.CheckAddress(ctx, at); err != nil {
		return nil, nil, err
	}
	n := core.NewRepo{Name: p.Name, Visibility: "private"}
	c := x.client(p, q.Token, nil)
	if p.API != "" {
		quick, stop := context.WithTimeout(ctx, 20*time.Second)
		var r repoJSON
		err := c.get(quick, "/repos/"+p.full(), &r)
		stop()
		switch {
		case err == nil && r.FullName != "":
			if o, name, ok := strings.Cut(r.FullName, "/"); ok {
				p.Owner, p.Name = o, name // it may have moved
				n.Name = name
			}
			n.Desc, n.Homepage, n.Branch, n.Visibility, n.Template = r.Description, r.Homepage, r.DefaultBranch, or(r.Visibility, map[bool]string{true: "private", false: "public"}[r.Private]), r.IsTemplate
			r.settings(&n.Settings)
			if n.Visibility == "internal" && !x.S.Cfg.Components.Map()["internal"] {
				n.Visibility = "private"
			}
		case p.Web == "https://github.com" || errors.Is(err, errToken):
			if errors.Is(err, errGone) {
				err = core.Bad(422, "There is no repository %s on GitHub that this token can read. A private one needs a token.", p.full())
			}
			return nil, nil, err
		default:
			p.API = "" // git alone will do
		}
	}
	if q.Name != "" {
		n.Name = q.Name
	}
	if q.Visibility != "" {
		n.Visibility = q.Visibility
	}
	if len(n.Desc) > 350 {
		n.Desc = strings.ToValidUTF8(n.Desc[:350], "")
	}
	if q.Owner == nil {
		q.Owner = u
	}
	from, err := x.S.Reach(ctx, p.Clone, "", q.Token, false)
	if err != nil {
		return nil, nil, err
	}
	n.Format, err = git.RemoteFormat(ctx, from.URL, from.Env)
	if err != nil {
		return nil, nil, err
	}
	if q.Format != "" && q.Format != "sha1" && q.Format != "sha256" {
		return nil, nil, core.Bad(422, "The format has to be sha1 or sha256.")
	}
	if q.Format == n.Format {
		q.Format = ""
	}
	n.Settings.NoCI = true // until somebody turns it on, as the secrets don't come along
	r, err := x.S.CreateRepo(ctx, q.Owner, n)
	if err != nil {
		return nil, nil, err
	}
	i := &Import{UserID: u.ID, RepoID: r.ID, URL: p.Clone, Options: db.J[Options]{V: q.Options}, Status: "queued", Step: "Waiting to start", CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if q.Token != "" {
		i.Secret = x.S.Seal(q.Token)
	}
	if err := db.Insert(ctx, x.S.DB, i); err != nil {
		return nil, nil, err
	}
	x.S.Audit(ctx, 0, r.ID, "repo.import", map[string]any{"from": p.Clone})
	return i, r, x.S.Later(ctx, "import", fmt.Sprint(i.ID), i.ID, 0)
}

// Again brings what is new since the last time.
func (x *Importer) Again(ctx context.Context, i *Import, token string) error {
	if i.Live() {
		return core.Bad(409, "It is still running.")
	}
	if i.Options.V.Format != "" && i.Since != 0 {
		return core.Bad(422, "This repository changed its format on the way, so git can't add to it from there any more.")
	}
	if token != "" {
		i.Secret = x.S.Seal(token)
	}
	i.Status, i.Step, i.Message, i.DoneAt, i.UpdatedAt = "queued", "Waiting to start", "", 0, db.Now()
	if err := db.Save(ctx, x.S.DB, i); err != nil {
		return err
	}
	return x.S.Later(ctx, "import", fmt.Sprint(i.ID), i.ID, 0)
}

func (x *Importer) task(ctx context.Context, t *core.Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	i, err := db.ByID[Import](ctx, x.S.DB, id)
	if err != nil {
		return nil
	}
	r, err := x.S.RepoByID(ctx, i.RepoID)
	if err != nil {
		return nil
	}
	x.S.Owner(ctx, r)
	begin := db.Now()
	i.Status, i.Report.V = "importing", nil
	run := &run{x: x, i: i, r: r, who: map[string]int64{}, n: map[string]int{}}
	err = run.all(core.As(ctx, x.S.UserByID(ctx, i.UserID)))
	if ctx.Err() != nil {
		return ctx.Err() // goes on after the next start
	}
	i.Status, i.Step, i.DoneAt, i.UpdatedAt = "complete", "Done", db.Now(), db.Now()
	if err != nil {
		i.Status, i.Step, i.Message = "error", "Stopped", err.Error()
		if core.StatusOf(err) >= 500 && core.StatusOf(err) != 502 {
			x.S.Log.Error("import", "from", i.URL, "error", err)
		}
	} else {
		i.Since = begin
	}
	if !i.Options.V.Keep {
		i.Secret = ""
	}
	return db.Save(ctx, x.S.DB, i)
}

func or(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}
