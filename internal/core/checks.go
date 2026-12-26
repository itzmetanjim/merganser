package core

import (
	"context"
	"slices"

	"github.com/itzmetanjim/merganser/internal/db"
)

// AddStatus records a commit status from outside.
func (a *Service) AddStatus(ctx context.Context, r *Repo, s *Status) error {
	if err := a.Need(ctx, r, Write, "statuses"); err != nil {
		return err
	}
	if !slices.Contains([]string{"error", "failure", "pending", "success"}, s.State) {
		return Invalid("Status", "state", "inclusion", "state is not included in the list")
	}
	id, err := a.Resolve(ctx, r, s.CommitID)
	if err != nil {
		return Bad(422, "No commit found for SHA: %s", s.CommitID)
	}
	if s.Context == "" {
		s.Context = "default"
	}
	if len(s.Desc) > 140 {
		return Invalid("Status", "description", "too_long", "description is too long (maximum is 140 characters)")
	}
	n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM statuses WHERE repo_id=? AND commit_id=? AND context=?", r.ID, id, s.Context)
	if n >= 1000 {
		return Bad(422, "This SHA and context has reached the maximum number of statuses.")
	}
	who := a.actor(ctx)
	s.RepoID, s.CommitID, s.CreatorID, s.CreatedAt, s.UpdatedAt = r.ID, id, who.ID, db.Now(), db.Now()
	if err := db.Insert(ctx, a.DB, s); err != nil {
		return err
	}
	a.Emit(ctx, &Event{Name: "status", Repo: r, Status: s, Sender: who})
	if s.State != "pending" {
		db.After(ctx, func() { a.Advance(db.Detach(ctx), r, id) })
	}
	return nil
}

// Statuses lists all statuses of a commit, newest first.
func (a *Service) Statuses(ctx context.Context, repoID int64, commit string) ([]*Status, error) {
	return db.Many[Status](ctx, a.DB, "WHERE t.repo_id=? AND t.commit_id=? ORDER BY t.id DESC", repoID, commit)
}

// LatestStatuses gives the newest status of each context.
func (a *Service) LatestStatuses(ctx context.Context, repoID int64, commit string) ([]*Status, error) {
	return db.Many[Status](ctx, a.DB, "WHERE t.id IN (SELECT MAX(id) FROM statuses WHERE repo_id=? AND commit_id=? GROUP BY context) ORDER BY t.context", repoID, commit)
}

// CombinedState sums up statuses the way the status API does.
func CombinedState(l []*Status) string {
	s := "success"
	if len(l) == 0 {
		return "pending"
	}
	for _, x := range l {
		if x.State == "error" || x.State == "failure" {
			return "failure"
		}
		if x.State == "pending" {
			s = "pending"
		}
	}
	return s
}

// LatestCheckRuns gives the newest check run of each name and app.
func (a *Service) LatestCheckRuns(ctx context.Context, repoID int64, commit string) ([]*CheckRun, error) {
	return db.Many[CheckRun](ctx, a.DB, "WHERE t.id IN (SELECT MAX(id) FROM check_runs WHERE repo_id=? AND head_id=? GROUP BY app, app_id, name) ORDER BY t.id", repoID, commit)
}

var conclusions = []string{"action_required", "cancelled", "failure", "neutral", "success", "skipped", "stale", "timed_out", "startup_failure"}

// SaveCheckRun makes or updates a check run and its suite.
func (a *Service) SaveCheckRun(ctx context.Context, r *Repo, c *CheckRun) error {
	if c.Name == "" {
		return Invalid("CheckRun", "name", "missing_field", "A check run needs a name.")
	}
	if c.Conclusion != "" && c.Status != "completed" {
		c.Status = "completed"
	}
	if c.Status == "" {
		c.Status = "queued"
	}
	if c.Status == "completed" {
		if !slices.Contains(conclusions, c.Conclusion) {
			return Invalid("CheckRun", "conclusion", "invalid", "A completed check run needs a conclusion.")
		}
		if c.CompletedAt == 0 {
			c.CompletedAt = db.Now()
		}
	} else {
		c.Conclusion, c.CompletedAt = "", 0
	}
	if c.StartedAt == 0 && c.Status != "queued" {
		c.StartedAt = db.Now()
	}
	action := "created"
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if c.SuiteID == 0 {
			s, err := db.One[CheckSuite](ctx, a.DB, "WHERE t.repo_id=? AND t.head_id=? AND t.app=? AND t.app_id=? AND t.run_id=0 ORDER BY t.id DESC", r.ID, c.HeadID, c.App, c.AppID)
			if err != nil {
				s = &CheckSuite{RepoID: r.ID, HeadID: c.HeadID, App: c.App, AppID: c.AppID, Status: "queued", CreatedAt: db.Now(), UpdatedAt: db.Now()}
				if bs, _ := a.Git(r).Contains(ctx, c.HeadID, 1); len(bs) > 0 {
					s.HeadBranch = bs[0]
				}
				if err := db.Insert(ctx, a.DB, s); err != nil {
					return err
				}
			}
			c.SuiteID = s.ID
		}
		if c.CreatedAt == 0 {
			c.RepoID, c.CreatedAt = r.ID, db.Now()
			if err := db.Insert(ctx, a.DB, c); err != nil {
				return err
			}
		} else {
			action = ""
			if c.Status == "completed" {
				action = "completed"
			}
			if err := db.Save(ctx, a.DB, c); err != nil {
				return err
			}
		}
		if action != "" {
			a.Emit(ctx, &Event{Name: "check_run", Action: action, Repo: r, CheckRun: c, Sender: a.actor(ctx)})
		}
		return a.refreshSuite(ctx, r, c.SuiteID)
	})
}

// AddJob keeps a new job. It gets the ID that its check run will have, since
// clients take one for the other.
func (a *Service) AddJob(ctx context.Context, j *Job) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		c := &CheckRun{RepoID: j.RepoID, Name: "job", Status: "queued", App: "ci"}
		if err := db.Insert(ctx, a.DB, c); err != nil {
			return err
		}
		if _, err := a.DB.Exec(ctx, "DELETE FROM check_runs WHERE id=?", c.ID); err != nil {
			return err
		}
		j.ID = c.ID
		return db.Insert(ctx, a.DB, j)
	})
}

// refreshSuite derives the state of a suite from its runs.
func (a *Service) refreshSuite(ctx context.Context, r *Repo, id int64) error {
	s, err := db.ByID[CheckSuite](ctx, a.DB, id)
	if err != nil {
		return err
	}
	runs, err := db.Many[CheckRun](ctx, a.DB, "WHERE t.id IN (SELECT MAX(id) FROM check_runs WHERE suite_id=? GROUP BY name)", id)
	if err != nil {
		return err
	}
	was := s.Status
	s.Status, s.Conclusion = SumRuns(runs)
	if s.RunID != 0 && s.Status == "completed" {
		// More jobs of the workflow may follow. The run closes its suite.
		s.Status, s.Conclusion = "in_progress", ""
	}
	s.UpdatedAt = db.Now()
	if err := db.Save(ctx, a.DB, s, "status", "conclusion", "updated_at"); err != nil {
		return err
	}
	if s.Status == "completed" && was != "completed" {
		a.Emit(ctx, &Event{Name: "check_suite", Action: "completed", Repo: r, CheckSuite: s, Sender: a.actor(ctx)})
	}
	if s.Status == "completed" {
		db.After(ctx, func() { a.Advance(db.Detach(ctx), r, s.HeadID) })
	}
	return nil
}

// SumRuns derives status and conclusion of a suite.
func SumRuns(l []*CheckRun) (string, string) {
	if len(l) == 0 {
		return "queued", ""
	}
	rank := map[string]int{"skipped": 1, "neutral": 2, "success": 3, "stale": 4, "cancelled": 5, "timed_out": 6, "action_required": 7, "startup_failure": 8, "failure": 9}
	best, queued := "", 0
	for _, c := range l {
		if c.Status != "completed" {
			if c.Status == "queued" {
				queued++
				continue
			}
			return "in_progress", ""
		}
		if rank[c.Conclusion] > rank[best] {
			best = c.Conclusion
		}
	}
	if queued == len(l) {
		return "queued", ""
	}
	if queued > 0 {
		return "in_progress", ""
	}
	return "completed", best
}
