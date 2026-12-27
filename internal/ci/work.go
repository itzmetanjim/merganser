package ci

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/curve25519"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

func publicOf(priv *[32]byte) *[32]byte {
	b, _ := curve25519.X25519(priv[:], curve25519.Basepoint)
	out := new([32]byte)
	copy(out[:], b)
	return out
}

// permsFor works out what the token of a job may do.
func (c *CI) permsFor(ctx context.Context, r *core.Repo, run *core.Run, s *spec) map[string]string {
	// By default a job can read the code and packages, or write everything
	// if the repository or its owner says so.
	out := map[string]string{"contents": "read", "packages": "read"}
	owner := c.S.Owner(ctx, r)
	if r.Settings.V.WorkflowWrite || owner.Prefs.V.WorkflowWrite {
		for _, p := range flow.AllPerms {
			if p != "id-token" {
				out[p] = "write"
			}
		}
	}
	p := s.Perms
	if s.Job.Permissions != nil {
		p = s.Job.Permissions
	}
	if p != nil {
		out = map[string]string{}
		for k, v := range p {
			if v != "none" {
				out[k] = v
			}
		}
	}
	if !run.Trusted {
		for k := range out {
			out[k] = "read"
		}
		delete(out, "id-token")
	}
	out["metadata"] = "read"
	return out
}

// secretsFor gives a job its secrets. Changes from outside get none, and a
// called workflow gets what its caller passes on.
func (c *CI) secretsFor(ctx context.Context, r *core.Repo, run *core.Run, j *core.Job) (map[string]string, error) {
	if !run.Trusted {
		return map[string]string{}, nil
	}
	all := c.values(ctx, r, "actions", j.Environment)
	var chain []*core.Job
	for p := parentOf(j); p != 0; {
		x, err := db.ByID[core.Job](ctx, c.S.DB, p)
		if err != nil {
			return nil, err
		}
		chain = append(chain, x)
		p = parentOf(x)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		pass := object(chain[i].Data.V["call"])["secrets"]
		if pass == "inherit" {
			continue
		}
		next := map[string]string{}
		e := c.env(ctx, r, run, chain[i], M{"secrets": anyMap(all), "needs": object(chain[i].Data.V["needs"]), "matrix": object(any(chain[i].Matrix.V))})
		for k, v := range object(pass) {
			t, err := flow.Fill(flow.Text(v), e)
			if err != nil {
				return nil, fmt.Errorf("the secret %s: %w", k, err)
			}
			next[k] = t
		}
		if i == 0 && j.Environment != "" {
			if e, err := c.S.Environment(ctx, r.ID, j.Environment); err == nil {
				l, _ := c.All(ctx, "actions", Place{Env: e.ID, Repo: r.ID})
				for _, s := range l {
					next[s.Name], _ = c.S.Unseal(s.Value)
				}
			}
		}
		all = next
	}
	return all, nil
}

func anyMap(m map[string]string) map[string]any {
	out := M{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// cacheMode says what a job may do with caches. What outsiders can start may
// only read, unless the file says otherwise, so that nobody can plant files
// that other jobs trust.
func cacheMode(s *spec, run *core.Run, r *core.Repo) string {
	if s.Cache != "" && run.Trusted {
		return s.Cache
	}
	if s.Cache == "none" {
		return "none"
	}
	if run.Trusted && run.Ref == "refs/heads/"+r.Branch && !slices.Contains([]string{"push", "schedule", "workflow_dispatch", "repository_dispatch", "merge_group", "delete", "registry_package", "page_build", "release", "create"}, run.Event) {
		return "read"
	}
	return "write"
}

// task makes a job ready for a runner that has claimed it. The secrets in the
// answer exist nowhere else in plain text.
func (c *CI) task(ctx context.Context, j *core.Job) (*runner.Task, error) {
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		return nil, err
	}
	r, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		return nil, err
	}
	s := specOf(j)
	perms := c.permsFor(ctx, r, run, s)
	minutes := float64(num(j.Data.V, "minutes"))
	if m, ok := j.Data.V["minutes"].(float64); ok {
		minutes = m
	}
	if most := float64(c.S.Cfg.CI.JobMinutes); minutes == 0 || most > 0 && minutes > most {
		minutes = most
	}
	if minutes == 0 {
		minutes = 360
	}
	forToken := map[string]string{} // the API writes pull_requests, the file pull-requests
	for k, v := range perms {
		forToken[strings.ReplaceAll(k, "-", "_")] = v
	}
	token, err := c.S.IssueToken(ctx, &core.Token{Kind: core.TokenJob, UserID: c.S.CIBot(ctx).ID, Name: "job", OwnerID: r.OwnerID, Repos: core.Ints{V: []int64{r.ID}}, Permissions: core.Perms{V: forToken}, JobID: j.ID, ExpiresAt: db.Now() + int64(minutes*60) + 600})
	if err != nil {
		return nil, err
	}
	secrets, err := c.secretsFor(ctx, r, run, j)
	if err != nil {
		return nil, err
	}
	runtime := "mgr_" + core.RandToken(40)
	j.TokenHash, j.BeatAt, j.Permissions.V = core.HashToken(runtime), db.Now(), perms
	if j.StartedAt == 0 {
		j.StartedAt = db.Now()
	}
	if err := db.Save(ctx, c.S.DB, j, "token_hash", "beat_at", "started_at", "permissions"); err != nil {
		return nil, err
	}
	g := c.github(ctx, r, run)
	g["job"] = j.Key
	if p := parentOf(j); p != 0 {
		g["workflow_ref"] = r.Full() + "/" + run.Path + "@" + run.Ref
		if s.Src != "" {
			g["job_workflow_ref"] = s.Src + "/" + s.File + "@" + s.Ref
		} else {
			g["job_workflow_ref"] = r.Full() + "/" + s.File + "@" + run.Ref
		}
	}
	vars := M{}
	for k, v := range c.values(ctx, r, "variable", j.Environment) {
		vars[k] = v
	}
	job := *s.Job
	job.Permissions = maps.Clone(perms)
	t := &runner.Task{JobID: j.ID, RunID: run.ID, Name: j.Name, Job: &job, Env: s.Env, Default: s.Defaults, Secrets: secrets, Token: token, Runtime: runtime, URL: c.url(), Actions: c.S.Cfg.CI.ActionsURL, Minutes: minutes,
		Cache: cacheMode(s, run, r), IDToken: perms["id-token"] == "write", Debug: run.Inputs.V["debug"] == true || secrets["ACTIONS_STEP_DEBUG"] == "true" || flow.Text(vars["ACTIONS_STEP_DEBUG"]) == "true",
		Context: M{"github": g, "vars": vars, "needs": object(j.Data.V["needs"]), "matrix": object(any(j.Matrix.V)), "strategy": (&wave{}).strategy(j), "inputs": c.inputsOf(ctx, run, j), "check_run_id": float64(j.ID)}}
	c.check(ctx, r, run, j, nil)
	c.deployed(ctx, r, j, "in_progress", "", fmt.Sprintf("%s/%s/actions/runs/%d/job/%d", c.S.Cfg.Instance.URL, r.Full(), run.ID, j.ID))
	c.S.Later(ctx, "ci-advance", fmt.Sprint(run.ID), run.ID, 0)
	return t, nil
}

// claim gives a waiting job to one runner only.
func (c *CI) claim(ctx context.Context, j *core.Job, id int64, name, handle string) bool {
	n, err := c.S.DB.Exec(ctx, "UPDATE jobs SET status='in_progress', runner_id=?, runner_name=?, handle=?, started_at=?, beat_at=? WHERE id=? AND status='queued'", id, name, handle, db.Now(), db.Now(), j.ID)
	if err != nil || n != 1 {
		return false
	}
	j.Status, j.RunnerID, j.RunnerName, j.Handle, j.StartedAt, j.BeatAt = "in_progress", id, name, handle, db.Now(), db.Now()
	return true
}

// logDir is where the log of a job grows.
func (c *CI) logDir(id int64) string {
	return filepath.Join(c.S.Cfg.Instance.Data, "ci", "logs", strconv.FormatInt(id, 10))
}

// update takes a report from a runner.
func (c *CI) update(ctx context.Context, id int64, u *runner.Update) (runner.Reply, error) {
	defer c.S.Lock(fmt.Sprintf("job:%d", id))()
	j, err := db.ByID[core.Job](ctx, c.S.DB, id)
	if err != nil {
		return runner.Reply{}, core.ErrNotFound
	}
	if j.Status != "in_progress" {
		return runner.Reply{Cancel: true, Kill: true}, nil
	}
	dir := c.logDir(id)
	for _, l := range u.Logs {
		if l.Step < 1 || l.Step > 1000 || len(l.Data) > 16<<20 {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return runner.Reply{}, err
		}
		f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(l.Step)+".log"), os.O_CREATE|os.O_WRONLY, 0o640)
		if err != nil {
			return runner.Reply{}, err
		}
		s, err := f.Stat()
		if err == nil && l.Offset <= s.Size() && l.Offset+int64(len(l.Data)) <= 80<<20 {
			_, err = f.WriteAt([]byte(l.Data), l.Offset)
		}
		f.Close()
		if err != nil {
			return runner.Reply{}, err
		}
	}
	if len(u.Steps) > 0 && len(u.Steps) <= 1000 {
		j.Steps.V = nil
		for _, s := range u.Steps {
			j.Steps.V = append(j.Steps.V, core.Step{Number: s.Number, Name: s.Name, Status: s.Status, Conclusion: s.Conclusion, StartedAt: s.Started, CompletedAt: s.Completed})
		}
	}
	j.BeatAt = db.Now()
	cols := []string{"steps", "beat_at"}
	if u.Done {
		j.Outputs.V = anyMap(u.Outputs)
		if u.EnvURL != "" {
			j.Data.V["env_url"] = u.EnvURL
		}
		if u.Summary != "" {
			j.Data.V["summary"] = u.Summary
		}
	}
	if len(u.Notes) > 0 && (u.Done || len(u.Notes) != int(num(j.Data.V, "notes"))) {
		j.Data.V["notes"] = float64(len(u.Notes))
		cols = append(cols, "data")
		if run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID); err == nil {
			if r, err := c.S.RepoByID(ctx, j.RepoID); err == nil {
				c.check(ctx, r, run, j, func(k *core.CheckRun) {
					k.Annotations.V = nil
					for _, n := range u.Notes[:min(len(u.Notes), 200)] {
						k.Annotations.V = append(k.Annotations.V, core.Annotation{Path: or(n.File, ".forge"), StartLine: int64(max(1, n.Line)), EndLine: int64(max(n.Line, n.End, 1)), StartCol: int64(n.Col), EndCol: int64(n.EndCol), Level: n.Level, Message: n.Message, Title: n.Title})
					}
				})
			}
		}
	}
	// The data may have been changed by a cancel in the meantime.
	if now, err := db.ByID[core.Job](ctx, c.S.DB, id); err == nil && now.Data.V["cancel"] == true {
		j.Data.V["cancel"] = true
	}
	if !u.Done {
		if err := db.Save(ctx, c.S.DB, j, cols...); err != nil {
			return runner.Reply{}, err
		}
		return runner.Reply{Cancel: j.Data.V["cancel"] == true}, nil
	}
	end := u.Conclusion
	if !slices.Contains([]string{"success", "failure", "cancelled"}, end) {
		end = "failure"
	}
	return runner.Reply{}, c.end(ctx, j, end)
}

// packLog puts the finished log of a job into the store.
func (c *CI) packLog(ctx context.Context, j *core.Job) {
	dir := c.logDir(j.ID)
	l, err := os.ReadDir(dir)
	if err != nil || len(l) == 0 {
		return
	}
	pr, pw := io.Pipe()
	go func() {
		z := zip.NewWriter(pw)
		var err error
		for _, e := range l {
			var w io.Writer
			if w, err = z.Create(e.Name()); err != nil {
				break
			}
			var f *os.File
			if f, err = os.Open(filepath.Join(dir, e.Name())); err != nil {
				break
			}
			_, err = io.Copy(w, f)
			f.Close()
			if err != nil {
				break
			}
		}
		if err == nil {
			err = z.Close()
		}
		pw.CloseWithError(err)
	}()
	key, _, _, err := c.S.PutBlob(ctx, "ci-log", pr, 0)
	if err != nil {
		c.log().Error("log", "job", j.ID, "error", err)
		return
	}
	defer c.S.Lock(fmt.Sprintf("run:%d", j.RunID))()
	x, err := db.ByID[core.Job](ctx, c.S.DB, j.ID)
	if err != nil {
		c.S.Blobs.Delete(ctx, key)
		return
	}
	x.Data.V["log"] = key
	if db.Save(ctx, c.S.DB, x, "data") == nil {
		os.RemoveAll(dir)
	}
}

// ErrNoLog says that there is no log, or none any more.
var ErrNoLog = core.Bad(404, "There is no log.")

// Log reads the log of a step from an offset.
func (c *CI) Log(ctx context.Context, j *core.Job, step int, from int64) ([]byte, error) {
	name := strconv.Itoa(step) + ".log"
	id := j.ID
	if s := num(j.Data.V, "same_as"); s != 0 {
		id = s
		if x, err := db.ByID[core.Job](ctx, c.S.DB, s); err == nil {
			j = x
		}
	}
	key := flow.Text(j.Data.V["log"])
	if key == "" {
		f, err := os.Open(filepath.Join(c.logDir(id), name))
		if err != nil {
			return nil, ErrNoLog
		}
		defer f.Close()
		f.Seek(from, io.SeekStart)
		return io.ReadAll(io.LimitReader(f, 80<<20))
	}
	z, end, err := c.zipped(ctx, key)
	if err != nil {
		return nil, err
	}
	defer end()
	f, err := z.Open(name)
	if err != nil {
		return nil, ErrNoLog
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 80<<20))
	if from > int64(len(b)) {
		from = int64(len(b))
	}
	return b[from:], err
}

func (c *CI) zipped(ctx context.Context, key string) (*zip.Reader, func(), error) {
	r, _, err := c.S.Blobs.Get(ctx, key)
	if err != nil {
		return nil, nil, ErrNoLog
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, nil, err
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return z, func() {}, err
}

// WholeLog writes the logs of all steps of a job, one after the other.
func (c *CI) WholeLog(ctx context.Context, j *core.Job, w io.Writer) error {
	some := false
	for _, s := range j.Steps.V {
		b, err := c.Log(ctx, j, s.Number, 0)
		if err != nil {
			continue
		}
		some = true
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	if !some {
		return ErrNoLog
	}
	return nil
}

// artifacts

func (c *CI) addArtifact(ctx context.Context, j *core.Job, name string, days int, replace bool, body io.Reader) (*core.Artifact, error) {
	if name == "" || strings.ContainsAny(name, "\":<>|*?\r\n\\/") || len(name) > 255 {
		return nil, core.Bad(422, "An artifact can't have that name.")
	}
	old, err := db.One[core.Artifact](ctx, c.S.DB, "WHERE t.run_id=? AND t.name=? AND t.expired=0 ORDER BY t.id DESC", j.RunID, name)
	if err == nil && !replace {
		run, rerr := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
		if rerr != nil || run.Attempt < 2 || old.CreatedAt >= run.StartedAt {
			return nil, core.Bad(409, "There is an artifact with the name %s already. Set overwrite to replace it.", name)
		}
	}
	if most := c.S.Cfg.CI.ArtifactDays; days <= 0 || most > 0 && days > most {
		days = most
	}
	key, size, sum, err := c.S.PutBlob(ctx, "ci-artifact", body, int64(c.S.Cfg.Limits.UploadMB)<<20)
	if err != nil {
		return nil, err
	}
	a := &core.Artifact{RepoID: j.RepoID, RunID: j.RunID, Name: name, Size: size, Blob: key, Digest: "sha256:" + sum, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if days > 0 {
		a.ExpiresAt = db.Now() + int64(days)*86400
	}
	if err := db.Insert(ctx, c.S.DB, a); err != nil {
		return nil, err
	}
	if old != nil {
		c.dropArtifact(ctx, old)
	}
	return a, nil
}

func (c *CI) dropArtifact(ctx context.Context, a *core.Artifact) error {
	c.S.Blobs.Delete(ctx, a.Blob)
	_, err := c.S.DB.Exec(ctx, "DELETE FROM artifacts WHERE id=?", a.ID)
	return err
}

func (c *CI) artifactsOf(ctx context.Context, run int64) ([]*core.Artifact, error) {
	return db.Many[core.Artifact](ctx, c.S.DB, "WHERE t.run_id=? ORDER BY t.id", run)
}

// caches

// scopes lists the refs whose caches a run can see, the nearest first.
func (c *CI) scopes(run *core.Run, r *core.Repo) []string {
	out := []string{run.Ref}
	for _, b := range []string{flow.Text(run.Inputs.V["base"]), r.Branch} {
		if s := "refs/heads/" + b; b != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func (c *CI) findCache(ctx context.Context, j *core.Job, keys []string, version string) (*core.Cache, error) {
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		return nil, err
	}
	r, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		return nil, err
	}
	if m := cacheMode(specOf(j), run, r); m == "none" || m == "write-only" {
		return nil, nil
	}
	for _, ref := range c.scopes(run, r) {
		for i, k := range keys {
			q, arg := "t.key=?", k
			if i > 0 {
				q, arg = "t.key LIKE ? ESCAPE '!'", strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(k)+"%"
			}
			x, err := db.One[core.Cache](ctx, c.S.DB, "WHERE t.repo_id=? AND t.ref=? AND t.version=? AND "+q+" ORDER BY t.created_at DESC, t.id DESC", r.ID, ref, version, arg)
			if err == nil {
				x.UsedAt = db.Now()
				db.Save(ctx, c.S.DB, x, "used_at")
				return x, nil
			}
			if !errors.Is(err, db.ErrNotFound) {
				return nil, err
			}
		}
	}
	return nil, nil
}

func (c *CI) addCache(ctx context.Context, j *core.Job, key, version string, body io.Reader) error {
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		return err
	}
	r, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		return err
	}
	if m := cacheMode(specOf(j), run, r); m == "none" || m == "read" {
		return core.Forbid("This job may not save caches.")
	}
	if key == "" || len(key) > 512 {
		return core.Bad(422, "The key has to have 1 to 512 letters.")
	}
	if c.S.DB.Has(ctx, "SELECT 1 FROM caches WHERE repo_id=? AND ref=? AND key=? AND version=?", r.ID, run.Ref, key, version) {
		return core.Bad(409, "There is a cache with this key already.")
	}
	limit := int64(c.S.Cfg.CI.CacheMegabytes) << 20
	blob, size, _, err := c.S.PutBlob(ctx, "ci-cache", body, limit)
	if err != nil {
		return err
	}
	if err := db.Insert(ctx, c.S.DB, &core.Cache{RepoID: r.ID, Ref: run.Ref, Key: key, Version: version, Size: size, Blob: blob, CreatedAt: db.Now(), UsedAt: db.Now()}); err != nil {
		return err
	}
	if limit > 0 {
		// The one that nobody used for longest goes first.
		l, err := db.Many[core.Cache](ctx, c.S.DB, "WHERE t.repo_id=? ORDER BY t.used_at DESC, t.id DESC", r.ID)
		if err != nil {
			return err
		}
		sum := int64(0)
		for _, x := range l {
			if sum += x.Size; sum > limit {
				c.dropCache(ctx, x)
			}
		}
	}
	return nil
}

func (c *CI) dropCache(ctx context.Context, x *core.Cache) {
	c.S.Blobs.Delete(ctx, x.Blob)
	c.S.DB.Exec(ctx, "DELETE FROM caches WHERE id=?", x.ID)
}

// tidy removes what has run out.
func (c *CI) tidy(ctx context.Context, _ *core.Task) error {
	defer c.S.Later(ctx, "ci-tidy", "tidy", nil, time.Hour)
	now := db.Now()
	as, err := db.Many[core.Artifact](ctx, c.S.DB, "WHERE t.expired=0 AND t.expires_at>0 AND t.expires_at<? LIMIT 5000", now)
	if err != nil {
		return err
	}
	for _, a := range as {
		c.S.Blobs.Delete(ctx, a.Blob)
		a.Expired, a.UpdatedAt = true, now
		db.Save(ctx, c.S.DB, a, "expired", "updated_at")
	}
	cs, err := db.Many[core.Cache](ctx, c.S.DB, "WHERE t.used_at<? LIMIT 5000", now-7*86400)
	if err != nil {
		return err
	}
	for _, x := range cs {
		c.dropCache(ctx, x)
	}
	if n := c.S.Cfg.CI.LogDays; n > 0 {
		js, err := db.Many[core.Job](ctx, c.S.DB, `WHERE t.status='completed' AND t.completed_at<? AND t.data LIKE '%"log":%' LIMIT 5000`, now-int64(n)*86400)
		if err != nil {
			return err
		}
		for _, j := range js {
			c.S.Blobs.Delete(ctx, flow.Text(j.Data.V["log"]))
			delete(j.Data.V, "log")
			db.Save(ctx, c.S.DB, j, "data")
		}
	}
	c.S.DB.Exec(ctx, "DELETE FROM runners WHERE ephemeral=1 AND seen_at<?", now-86400)
	return nil
}

// deleteRun removes a run and all that it left.
func (c *CI) deleteRun(ctx context.Context, run *core.Run) error {
	if run.Status != "completed" {
		return core.Bad(403, "Could not delete the workflow run, as it is still running.")
	}
	js, err := db.Many[core.Job](ctx, c.S.DB, "WHERE t.run_id=?", run.ID)
	if err != nil {
		return err
	}
	for _, j := range js {
		c.dropLog(ctx, j)
		c.S.DB.Exec(ctx, "DELETE FROM check_runs WHERE job_id=?", j.ID)
	}
	as, _ := c.artifactsOf(ctx, run.ID)
	for _, a := range as {
		c.dropArtifact(ctx, a)
	}
	c.S.DB.Exec(ctx, "DELETE FROM jobs WHERE run_id=?", run.ID)
	c.S.DB.Exec(ctx, "DELETE FROM check_suites WHERE id=?", run.SuiteID)
	c.S.DB.Exec(ctx, "DELETE FROM notifications WHERE kind='CheckSuite' AND subject_id=?", run.SuiteID)
	_, err = c.S.DB.Exec(ctx, "DELETE FROM runs WHERE id=?", run.ID)
	return err
}

func (c *CI) dropLog(ctx context.Context, j *core.Job) {
	if k := flow.Text(j.Data.V["log"]); k != "" && num(j.Data.V, "same_as") == 0 {
		c.S.Blobs.Delete(ctx, k)
		delete(j.Data.V, "log")
		db.Save(ctx, c.S.DB, j, "data")
	}
	os.RemoveAll(c.logDir(j.ID))
}
