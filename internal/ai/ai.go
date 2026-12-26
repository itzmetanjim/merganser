// Package ai lets repositories ask an outside coding agent for a review of a
// pull request, for help with sorting an issue, or for the reason why a job
// failed.
//
// There is no agent in here. The package prepares a folder, starts the command
// line of an existing agent on it in a container, and reads the answer. What
// an agent reads was written by strangers, so it is given nothing worth
// stealing apart from the key of its own model, it can't change anything, and
// what it says is only ever posted as a comment.
package ai

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/ci"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/web"
)

// AI is the component.
type AI struct {
	S   *core.Service
	A   *api.API
	Web *web.Web
	CI  *ci.CI // for the logs of jobs, or nil

	agents []*Agent
	slots  chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	stops  map[int64]context.CancelFunc
}

// Agent is an agent of the configuration with the account that it writes with.
type Agent struct {
	config.Agent
	Bot int64
}

// Kinds of work.
const (
	Review = "review"
	Issue  = "issue"
	Job    = "job"
)

const offKey = "ai-off"

// New connects the component to an instance. It is only called when the
// configuration has AI switched on.
func New(s *core.Service, a *api.API, w *web.Web, c *ci.CI) (*AI, error) {
	x := &AI{S: s, A: a, Web: w, CI: c, slots: make(chan struct{}, max(1, s.Cfg.AI.AtOnce)), stops: map[int64]context.CancelFunc{}}
	x.ctx, x.cancel = context.WithCancel(context.Background())
	for _, g := range s.Cfg.AI.Agents {
		u, err := s.BotAccount(x.ctx, "ai-"+g.ID, g.Name)
		if err != nil {
			return nil, err
		}
		x.agents = append(x.agents, &Agent{g, u.ID})
	}
	s.Reviewer = func(ctx context.Context, r *core.Repo) int64 {
		if g, u := x.Use(ctx, r); g != nil && u.Reviews != "" {
			return g.Bot
		}
		return 0
	}
	s.On(x.event)
	x.pages()
	x.rest()
	x.sweep()
	// What was running when the server stopped is lost. What was waiting goes on.
	s.DB.Exec(x.ctx, "UPDATE agent_runs SET status='failed', message=?, done_at=? WHERE status='running'", "The server was restarted meanwhile.", db.Now())
	l, _ := db.Many[core.AgentRun](x.ctx, s.DB, "WHERE t.status='waiting' ORDER BY t.id")
	for _, n := range l {
		x.launch(n.ID)
	}
	return x, nil
}

// Close stops what is running.
func (x *AI) Close() {
	x.cancel()
	x.wg.Wait()
}

// Wait returns once nothing is left to do.
func (x *AI) Wait() { x.wg.Wait() }

// Off reports whether an administrator turned everything off.
func (x *AI) Off(ctx context.Context) bool { return x.S.Get(ctx, offKey) != "" }

// Switch turns everything off or on again.
func (x *AI) Switch(ctx context.Context, off bool) error {
	if !off {
		x.S.Take(ctx, offKey)
		return nil
	}
	if err := x.S.Set(ctx, offKey, "1", 0); err != nil {
		return err
	}
	l, err := db.Many[core.AgentRun](ctx, x.S.DB, "WHERE t.status IN ('waiting','running')")
	for _, n := range l {
		x.stop(ctx, n)
	}
	return err
}

func (x *AI) agent(id string) *Agent {
	for _, g := range x.agents {
		if g.ID == id {
			return g
		}
	}
	return nil
}

// Use says which agent a repository uses and for what. Both are nil when it
// uses none.
func (x *AI) Use(ctx context.Context, r *core.Repo) (*Agent, *core.AgentUse) {
	u := r.Settings.V.Agent
	if u == nil || r.Archived || x.Off(ctx) {
		return nil, nil
	}
	g := x.agent(u.ID)
	if g == nil {
		return nil, nil
	}
	return g, u
}

// event starts reviews that were asked for, or that the settings ask for.
func (x *AI) event(ctx context.Context, e *core.Event) {
	if e.Name != "pull_request" || e.Quiet || e.Pull == nil || e.Repo == nil {
		return
	}
	g, u := x.Use(ctx, e.Repo)
	if e.Action == "review_request_removed" || e.Action == "closed" {
		if e.User != nil && !e.User.Agent() {
			return
		}
		l, _ := db.Many[core.AgentRun](ctx, x.S.DB, "WHERE t.issue_id=? AND t.kind='review' AND t.status IN ('waiting','running')", e.Pull.IssueID)
		for _, n := range l {
			x.stop(ctx, n)
		}
		return
	}
	if g == nil || u.Reviews == "" {
		return
	}
	n := &core.AgentRun{RepoID: e.Repo.ID, Kind: Review, Agent: g.ID, IssueID: e.Pull.IssueID, HeadID: e.Pull.HeadID}
	switch e.Action {
	case "review_requested":
		if e.User == nil || e.User.ID != g.Bot {
			return
		}
		if e.Sender != nil {
			n.UserID = e.Sender.ID
		}
	case "opened", "reopened", "ready_for_review", "synchronize":
		if u.Reviews == "asked" || e.Action == "synchronize" && u.Reviews != "pushed" || e.Pull.Draft || e.Pull.Merged() {
			return
		}
		if by := x.S.UserByID(ctx, e.Pull.Issue.AuthorID); !u.Strangers && x.S.UserRole(ctx, by, e.Repo) < core.Write {
			return
		}
		if x.S.DB.Has(ctx, "SELECT 1 FROM agent_runs WHERE issue_id=? AND kind='review' AND head_id=? AND status<>'failed'", n.IssueID, n.HeadID) {
			return
		}
		x.S.DB.Exec(ctx, "INSERT INTO review_requests (issue_id, user_id, team_id, owner, created_at) VALUES (?,?,0,0,?) ON CONFLICT DO NOTHING", n.IssueID, g.Bot, db.Now())
	default:
		return
	}
	// A newer version makes a review of the older one pointless.
	l, _ := db.Many[core.AgentRun](ctx, x.S.DB, "WHERE t.issue_id=? AND t.kind='review' AND t.status IN ('waiting','running')", n.IssueID)
	for _, o := range l {
		x.stop(ctx, o)
	}
	if err := x.start(ctx, n); err != nil {
		x.S.Log.Error("agent", "error", err)
	}
}

// Ask lets a person ask about an issue or a job.
func (x *AI) Ask(ctx context.Context, r *core.Repo, kind string, id int64) (*core.AgentRun, error) {
	if err := x.S.Need(ctx, r, core.Write, ""); err != nil {
		return nil, err
	}
	g, u := x.Use(ctx, r)
	if g == nil || kind == Issue && !u.Issues || kind == Job && (!u.Jobs || x.CI == nil) {
		return nil, core.Bad(422, "This repository doesn't use an agent for that.")
	}
	n := &core.AgentRun{RepoID: r.ID, Kind: kind, Agent: g.ID, UserID: core.From(ctx).ID()}
	col := "issue_id"
	if kind == Issue {
		n.IssueID = id
	} else {
		n.JobID, col = id, "job_id"
	}
	if o, err := db.One[core.AgentRun](ctx, x.S.DB, "WHERE t."+col+"=? AND t.kind=? AND t.status IN ('waiting','running')", id, kind); err == nil {
		return o, nil
	}
	return n, x.start(ctx, n)
}

func (x *AI) start(ctx context.Context, n *core.AgentRun) error {
	n.Status, n.CreatedAt = "waiting", db.Now()
	if per := x.S.Cfg.AI.PerDay; per > 0 {
		if had, _ := x.S.DB.Int(ctx, "SELECT COUNT(*) FROM agent_runs WHERE repo_id=? AND created_at>? AND started_at>0", n.RepoID, db.Now()-86400); had >= int64(per) {
			n.Status, n.DoneAt = "failed", db.Now()
			n.Message = fmt.Sprintf("This repository asked %d times within a day, which is the most that this server allows.", per)
			x.unask(ctx, n)
		}
	}
	if err := db.Insert(ctx, x.S.DB, n); err != nil {
		return err
	}
	if n.Status == "waiting" {
		id := n.ID
		db.After(ctx, func() { x.launch(id) })
	}
	return nil
}

// unask takes back the request for a review that won't come.
func (x *AI) unask(ctx context.Context, n *core.AgentRun) {
	if g := x.agent(n.Agent); g != nil && n.Kind == Review {
		x.S.DB.Exec(ctx, "DELETE FROM review_requests WHERE issue_id=? AND user_id=?", n.IssueID, g.Bot)
	}
}

func (x *AI) stop(ctx context.Context, n *core.AgentRun) {
	c, _ := x.S.DB.Exec(ctx, "UPDATE agent_runs SET status='stopped', done_at=? WHERE id=? AND status IN ('waiting','running')", db.Now(), n.ID)
	if c > 0 {
		n.Status = "stopped"
	}
	x.mu.Lock()
	if f := x.stops[n.ID]; f != nil {
		f()
	}
	x.mu.Unlock()
}

// Stop ends a run on somebody's word.
func (x *AI) Stop(ctx context.Context, r *core.Repo, n *core.AgentRun) error {
	if err := x.S.Need(ctx, r, core.Write, ""); err != nil {
		return err
	}
	x.stop(ctx, n)
	x.unask(ctx, n)
	return nil
}

func (x *AI) launch(id int64) {
	ctx, cancel := context.WithCancel(x.ctx)
	x.mu.Lock()
	x.stops[id] = cancel
	x.mu.Unlock()
	x.wg.Go(func() {
		defer func() {
			x.mu.Lock()
			delete(x.stops, id)
			x.mu.Unlock()
			cancel()
		}()
		select {
		case x.slots <- struct{}{}:
			defer func() { <-x.slots }()
		case <-ctx.Done():
			return
		}
		x.work(ctx, id)
	})
}

// sorry is a reason to stop that people may read.
type sorry string

func (s sorry) Error() string { return string(s) }

func (x *AI) work(ctx context.Context, id int64) {
	bg := context.WithoutCancel(ctx)
	if c, err := x.S.DB.Exec(bg, "UPDATE agent_runs SET status='running', started_at=? WHERE id=? AND status='waiting'", db.Now(), id); err != nil || c == 0 {
		return
	}
	n, err := db.ByID[core.AgentRun](bg, x.S.DB, id)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(1, x.S.Cfg.AI.Minutes))*time.Minute)
	defer cancel()
	func() {
		defer func() {
			if v := recover(); v != nil {
				err = fmt.Errorf("panic: %v", v)
			}
		}()
		err = x.do(ctx, n)
	}()
	n.Status, n.DoneAt = "done", db.Now()
	if err != nil {
		var s sorry
		var e *core.Err
		switch {
		case errors.As(err, &s):
			n.Message = string(s)
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			n.Message = fmt.Sprintf("It took longer than %d minutes.", x.S.Cfg.AI.Minutes)
		case errors.As(err, &e):
			n.Message = e.Error()
		default:
			n.Message = "Something went wrong on this server. Its log has the details."
		}
		n.Status = "failed"
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			x.S.Log.Warn("agent", slog.String("agent", n.Agent), slog.Int64("run", n.ID), slog.String("error", err.Error()))
		}
		x.unask(bg, n)
	}
	// Whoever stopped it has the last word.
	x.S.DB.Exec(bg, "UPDATE agent_runs SET status=?, message=?, result=?, review_id=?, head_id=?, done_at=? WHERE id=? AND status='running'", n.Status, n.Message, n.Result, n.ReviewID, n.HeadID, n.DoneAt, n.ID)
}
