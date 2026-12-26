package ci

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Hold keeps the built-in runner from taking jobs.
func (c *CI) Hold(on bool) {
	c.held.Store(on)
	if !on {
		c.S.Go(func() { c.fill(context.Background()) })
	}
}

// Pretend finishes the waiting jobs of the sample content as if they had run,
// each at the time when its run began.
func (c *CI) Pretend(ctx context.Context, r *core.Repo, play func(job, branch string) core.Play) error {
	was := db.Shifted()
	defer db.Shift(was)
	for {
		db.Shift(was)
		c.S.Drain(ctx)
		l, err := db.Many[core.Job](ctx, c.S.DB, "WHERE t.repo_id=? AND t.status='queued' ORDER BY t.id", r.ID)
		if err != nil || len(l) == 0 {
			return err
		}
		for _, j := range l {
			run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
			if err != nil {
				return err
			}
			at := run.CreatedAt + 4
			set := func() { db.Shift(time.Since(time.Unix(at, 0))) }
			set()
			if !c.claim(ctx, j, 0, "built-in", "builtin") {
				continue
			}
			p := play(j.Name, run.HeadBranch)
			u := &runner.Update{Done: true, Conclusion: "success", Summary: p.Summary}
			for _, n := range p.Notes {
				u.Notes = append(u.Notes, runner.Note{Level: n.Level, Title: n.Title, Message: n.Message, File: n.Path, Line: int(n.StartLine), End: int(n.EndLine)})
			}
			bad := false
			for i, s := range p.Steps {
				x := &runner.Step{Number: i + 1, Name: s.Name, Status: "completed", Conclusion: "success", Started: at}
				if bad && i < len(p.Steps)-1 {
					x.Conclusion = "skipped"
				} else {
					var b strings.Builder
					for _, t := range strings.Split(strings.TrimSpace(s.Log), "\n") {
						fmt.Fprintf(&b, "%s %s\n", time.Unix(at, 412086300).UTC().Format("2006-01-02T15:04:05.0000000Z"), t)
					}
					u.Logs = append(u.Logs, runner.Chunk{Step: i + 1, Data: b.String()})
					at += int64(s.Seconds)
				}
				x.Completed = at
				if s.Failed {
					x.Conclusion, u.Conclusion, bad = "failure", "failure", true
				}
				u.Steps = append(u.Steps, x)
			}
			set()
			if _, err := c.update(ctx, j.ID, u); err != nil {
				return err
			}
			c.S.Drain(ctx)
		}
	}
}
