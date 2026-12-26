package ci

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	modal "github.com/modal-labs/modal-client/go"
)

// provider starts a machine for one job. The machine then runs this program
// as "merganser runner --once", which fetches the job. What start gives back
// is kept to stop the machine again.
type provider interface {
	start(ctx context.Context, c *CI, j *core.Job, token string) (string, error)
	stop(ctx context.Context, c *CI, handle string) error
}

func (c *CI) provider() provider {
	switch c.S.Cfg.CI.Runner {
	case "e2b":
		return e2b{}
	case "vercel":
		return vercel{}
	case "modal":
		return modalProvider{}
	case "daytona":
		return daytona{}
	case "command":
		return program{}
	}
	return nil
}

// builtin reports whether the server itself finds a place for a job.
func (c *CI) builtin(j *core.Job) bool {
	x := c.S.Cfg.CI
	if x.Runner == "" || x.Runner == "none" {
		return false
	}
	have := slices.Clone(x.Labels)
	for _, l := range j.Labels.V {
		// ubuntu-24.04 and its like are what ubuntu-latest stands for.
		if strings.HasPrefix(l, "ubuntu-") && slices.Contains(have, "ubuntu-latest") {
			have = append(have, l)
		}
	}
	return fits(j.Labels.V, have)
}

// taken reports whether a registered runner that is there could do a job.
func (c *CI) taken(ctx context.Context, j *core.Job, owner int64) bool {
	l, err := db.Many[core.Runner](ctx, c.S.DB, "WHERE t.seen_at>?", db.Now()-90)
	return err == nil && slices.ContainsFunc(l, func(x *core.Runner) bool { return serves(x, j.RepoID, owner) && fits(j.Labels.V, x.Labels.V) })
}

// dispatch finds places for the queued jobs of a run.
func (c *CI) dispatch(ctx context.Context, r *core.Repo, run *core.Run) {
	c.signal()
	if x := c.S.Cfg.CI.Runner; x != "" && x != "none" {
		c.S.Go(func() { c.fill(context.WithoutCancel(ctx)) })
	}
}

// fill starts queued jobs on the built-in runner while it has room.
func (c *CI) fill(ctx context.Context) {
	if c.ctx.Err() != nil || c.held.Load() {
		return
	}
	defer c.S.Lock("ci-fill")()
	l, err := db.Many[core.Job](ctx, c.S.DB, "WHERE t.status='queued' AND t.launched_at=0 ORDER BY t.id LIMIT 200")
	if err != nil {
		return
	}
	room := max(1, c.S.Cfg.CI.Capacity)
	p := c.provider()
	for _, j := range l {
		if p != nil {
			n, _ := c.S.DB.Int(ctx, "SELECT COUNT(*) FROM jobs WHERE launched_at>0 AND status IN ('queued','in_progress')")
			if int(n) >= room {
				return
			}
		} else {
			c.mu.Lock()
			full := c.busy >= room
			c.mu.Unlock()
			if full {
				return
			}
		}
		r, err := c.S.RepoByID(ctx, j.RepoID)
		if err != nil || !c.builtin(j) || c.taken(ctx, j, r.OwnerID) {
			continue
		}
		if p != nil {
			n, err := c.S.DB.Exec(ctx, "UPDATE jobs SET launched_at=? WHERE id=? AND status='queued' AND launched_at=0", db.Now(), j.ID)
			if err == nil && n == 1 {
				c.S.Later(ctx, "ci-launch", "", j.ID, 0)
			}
			continue
		}
		if c.claim(ctx, j, 0, "built-in", "builtin") {
			c.here(j)
		}
	}
}

// here runs a job on the machine of the server.
func (c *CI) here(j *core.Job) {
	ctx, stop := context.WithCancel(c.ctx)
	c.mu.Lock()
	slot := 1
	used := map[int]bool{}
	for id := range c.running {
		used[int(id)] = true
	}
	for used[slot] {
		slot++
	}
	c.running[int64(slot)] = stop
	c.busy++
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() {
			stop()
			c.mu.Lock()
			delete(c.running, int64(slot))
			c.busy--
			c.mu.Unlock()
			if c.ctx.Err() == nil {
				c.fill(context.Background())
			}
		}()
		bg := context.Background()
		t, err := c.task(bg, j)
		if err != nil {
			c.fail(bg, j, err)
			return
		}
		if c.S.Cfg.CI.Runner == "docker" {
			t.Image, t.Strict = c.S.Cfg.CI.Image, true
		}
		dir, err := filepath.Abs(filepath.Join(c.S.Cfg.Instance.Data, "ci", "work", strconv.Itoa(slot)))
		if err == nil {
			err = os.MkdirAll(dir, 0o755)
		}
		if err != nil {
			c.fail(bg, j, err)
			return
		}
		runner.Do(ctx, &jobHost{c, j.ID}, t, runner.Options{Work: dir, Name: "built-in " + strconv.Itoa(slot)})
	}()
}

// launchTask starts a sandbox for a job.
func (c *CI) launchTask(ctx context.Context, t *core.Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	j, err := db.ByID[core.Job](ctx, c.S.DB, id)
	p := c.provider()
	if err != nil || j.Status != "queued" || p == nil {
		return nil
	}
	token := "mgr_" + core.RandToken(40)
	if err := c.S.Set(ctx, "ci-launch:"+core.HashToken(token), strconv.FormatInt(id, 10), 15*time.Minute); err != nil {
		return err
	}
	tries := num(j.Data.V, "launches") + 1
	h, err := p.start(ctx, c, j, token)
	unlock := c.S.Lock(fmt.Sprintf("run:%d", j.RunID))
	x, xerr := db.ByID[core.Job](ctx, c.S.DB, id)
	if xerr == nil {
		x.Data.V["launches"] = float64(tries)
		if err == nil {
			x.Data.V["sandbox"] = h
		}
		db.Save(ctx, c.S.DB, x, "data")
	}
	unlock()
	if err != nil {
		c.log().Warn("sandbox", "job", id, "error", err)
		if tries >= 3 {
			j.Data.V["error"] = "The sandbox for the job couldn't be started: " + err.Error()
			return c.end(ctx, j, "failure")
		}
		c.S.DB.Exec(ctx, "UPDATE jobs SET launched_at=0 WHERE id=? AND status='queued'", id)
		c.S.Go(func() { time.Sleep(time.Duration(tries) * 5 * time.Second); c.fill(context.Background()) })
		return nil
	}
	c.S.Go(func() { c.watch(id, h) })
	return nil
}

// watch stops the sandbox of a job once the job is over, or when nothing was
// heard from it.
func (c *CI) watch(id int64, h string) {
	ctx := context.Background()
	begun := time.Now()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		j, err := db.ByID[core.Job](ctx, c.S.DB, id)
		if err == nil && j.Status == "queued" && time.Since(begun) < 5*time.Minute || err == nil && j.Status == "in_progress" {
			continue
		}
		if p := c.provider(); p != nil {
			if err := p.stop(ctx, c, h); err != nil {
				c.log().Warn("sandbox", "job", id, "error", err)
			}
		}
		if err == nil && j.Status == "queued" {
			c.S.DB.Exec(ctx, "UPDATE jobs SET launched_at=0 WHERE id=? AND status='queued'", id)
		}
		c.fill(ctx)
		return
	}
}

// launched finds the job that a sandbox was started for. The token works once.
func (c *CI) launched(ctx context.Context, hash string) (*core.Job, error) {
	id, _ := strconv.ParseInt(c.S.Take(ctx, "ci-launch:"+hash), 10, 64)
	j, err := db.ByID[core.Job](ctx, c.S.DB, id)
	if id == 0 || err != nil {
		return nil, errToken
	}
	if !c.claim(ctx, j, 0, c.S.Cfg.CI.Runner, "sandbox") {
		return nil, core.Bad(410, "The job isn't waiting any more.")
	}
	return j, nil
}

// boot is the script that turns an empty Linux machine into a runner.
const boot = `set -e; f=/tmp/merganser-runner; u="$RUNNER_URL/_ci/runner?arch=$(uname -m)"; if command -v curl >/dev/null; then curl -fsSL "$u" -o $f; else wget -qO $f "$u"; fi; chmod +x $f; exec $f runner --once`

func (c *CI) bootEnv(token string) map[string]string {
	return map[string]string{"RUNNER_URL": c.url(), "RUNNER_TOKEN": token, "RUNNER_WORK": "/tmp/work"}
}

func (c *CI) minutesOf(j *core.Job) int64 {
	m := num(j.Data.V, "minutes")
	if most := int64(c.S.Cfg.CI.JobMinutes); m == 0 || most > 0 && m > most {
		m = most
	}
	if m == 0 {
		m = 360
	}
	return m
}

var outside = &http.Client{Timeout: 90 * time.Second}

// ask makes a request to the API of a provider.
func ask(ctx context.Context, method, url string, head map[string]string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	q.Header.Set("Content-Type", "application/json")
	for k, v := range head {
		q.Header.Set(k, v)
	}
	r, err := outside.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if r.StatusCode >= 300 {
		return fmt.Errorf("%s answered %s: %s", q.URL.Host, r.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// e2b runs jobs in sandboxes of e2b.dev, or of a server with the same API.
type e2b struct{}

func (e2b) start(ctx context.Context, c *CI, j *core.Job, token string) (string, error) {
	x := c.S.Cfg.CI
	if x.E2BKey == "" {
		return "", errors.New("ci.e2b_api_key isn't set")
	}
	var s struct {
		SandboxID, EnvdAccessToken, Domain string
	}
	base := strings.TrimSuffix(x.E2BURL, "/")
	head := map[string]string{"X-API-Key": x.E2BKey}
	if err := ask(ctx, "POST", base+"/v2/sandboxes", head, M{"templateID": or(x.E2BTemplate, "base"), "timeout": c.minutesOf(j)*60 + 120, "metadata": M{"job": fmt.Sprint(j.ID)}}, &s); err != nil {
		return "", err
	}
	// The process that listens inside answers at a shared address, and the
	// headers say which sandbox is meant.
	host := "https://sandbox." + or(s.Domain, "e2b.app")
	if u, err := url.Parse(base); err == nil && s.Domain == "" && !strings.HasSuffix(u.Hostname(), "e2b.app") && !strings.HasSuffix(u.Hostname(), "e2b.dev") {
		host = base // a server for tests or of one's own without a domain
	}
	msg, _ := json.Marshal(M{"process": M{"cmd": "/bin/sh", "args": []string{"-c", boot}, "envs": c.bootEnv(token), "cwd": "/tmp"}, "stdin": false})
	frame := append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg))), msg...)
	q, err := http.NewRequestWithContext(ctx, "POST", host+"/process.Process/Start", bytes.NewReader(frame))
	if err != nil {
		return s.SandboxID, err
	}
	for k, v := range map[string]string{"Content-Type": "application/connect+json", "Connect-Protocol-Version": "1", "E2b-Sandbox-Id": s.SandboxID, "E2b-Sandbox-Port": "49983", "X-Access-Token": s.EnvdAccessToken, "Authorization": "Basic dXNlcjo="} {
		if v != "" {
			q.Header.Set(k, v)
		}
	}
	fail := func(err error) (string, error) {
		e2b{}.stop(context.WithoutCancel(ctx), c, s.SandboxID)
		return "", err
	}
	r, err := outside.Do(q)
	if err != nil {
		return fail(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		return fail(fmt.Errorf("the sandbox answered %s: %s", r.Status, b))
	}
	// The first message says that the program runs. It goes on when we leave.
	var h [5]byte
	if _, err := io.ReadFull(r.Body, h[:]); err != nil {
		return fail(err)
	}
	b := make([]byte, min(binary.BigEndian.Uint32(h[1:]), 1<<20))
	if _, err := io.ReadFull(r.Body, b); err != nil {
		return fail(err)
	}
	if h[0]&2 != 0 && bytes.Contains(b, []byte(`"error"`)) {
		return fail(fmt.Errorf("the sandbox answered %s", b))
	}
	return s.SandboxID, nil
}

func (e2b) stop(ctx context.Context, c *CI, id string) error {
	x := c.S.Cfg.CI
	err := ask(ctx, "DELETE", strings.TrimSuffix(x.E2BURL, "/")+"/sandboxes/"+url.PathEscape(id), map[string]string{"X-API-Key": x.E2BKey}, nil, nil)
	if err != nil && strings.Contains(err.Error(), "404") {
		return nil
	}
	return err
}

// vercel runs jobs in sandboxes at Vercel.
type vercel struct{}

func (vercel) ask(ctx context.Context, c *CI, method, path string, in, out any) error {
	x := c.S.Cfg.CI
	u := strings.TrimSuffix(x.VercelURL, "/") + path
	if x.VercelTeam != "" {
		u += "?teamId=" + url.QueryEscape(x.VercelTeam)
	}
	return ask(ctx, method, u, map[string]string{"Authorization": "Bearer " + x.VercelToken}, in, out)
}

func (v vercel) start(ctx context.Context, c *CI, j *core.Job, token string) (string, error) {
	x := c.S.Cfg.CI
	if x.VercelToken == "" || x.VercelProject == "" {
		return "", errors.New("ci.vercel_token and ci.vercel_project have to be set")
	}
	var s struct{ Session struct{ ID string } }
	if err := v.ask(ctx, c, "POST", "/v3/sandboxes", M{"projectId": x.VercelProject, "timeout": (c.minutesOf(j)*60 + 120) * 1000, "env": c.bootEnv(token), "persistent": false}, &s); err != nil {
		return "", err
	}
	if err := v.ask(ctx, c, "POST", "/v2/sandboxes/sessions/"+url.PathEscape(s.Session.ID)+"/cmd", M{"command": "/bin/sh", "args": []string{"-c", boot}, "cwd": "/tmp", "env": c.bootEnv(token), "sudo": true}, nil); err != nil {
		v.stop(context.WithoutCancel(ctx), c, s.Session.ID)
		return "", err
	}
	return s.Session.ID, nil
}

func (v vercel) stop(ctx context.Context, c *CI, id string) error {
	err := v.ask(ctx, c, "POST", "/v2/sandboxes/sessions/"+url.PathEscape(id)+"/stop", M{}, nil)
	if err != nil && (strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "410")) {
		return nil
	}
	return err
}

// NewModalClient constructs the Modal SDK client for a CI configuration.
// Tests replace it to inject a client backed by a mock control plane.
var NewModalClient = func(x config.CI) (*modal.Client, error) {
	return modal.NewClientWithOptions(&modal.ClientParams{
		TokenID:     x.ModalTokenID,
		TokenSecret: x.ModalTokenSecret,
		Environment: x.ModalEnvironment,
	})
}

// modalProvider runs jobs in sandboxes at Modal.
type modalProvider struct{}

func (modalProvider) start(ctx context.Context, c *CI, j *core.Job, token string) (string, error) {
	x := c.S.Cfg.CI
	if x.ModalTokenID == "" || x.ModalTokenSecret == "" {
		return "", errors.New("ci.modal_token_id and ci.modal_token_secret have to be set")
	}
	mc, err := NewModalClient(x)
	if err != nil {
		return "", err
	}
	defer mc.Close()
	app, err := mc.Apps.FromName(ctx, or(x.ModalApp, "merganser-ci"), &modal.AppFromNameParams{CreateIfMissing: true})
	if err != nil {
		return "", err
	}
	img := mc.Images.FromRegistry(or(x.ModalImage, or(x.Image, "ghcr.io/catthehacker/ubuntu:act-24.04")), nil)
	timeout := min(time.Duration(c.minutesOf(j)*60+120)*time.Second, 24*time.Hour)
	sb, err := mc.Sandboxes.Create(ctx, app, img, &modal.SandboxCreateParams{
		Command: []string{"/bin/sh", "-c", boot},
		Env:     c.bootEnv(token),
		Workdir: "/tmp",
		Timeout: timeout,
		Tags:    map[string]string{"job": fmt.Sprint(j.ID)},
	})
	if err != nil {
		return "", err
	}
	_ = sb.Detach()
	return sb.SandboxID, nil
}

func (modalProvider) stop(ctx context.Context, c *CI, id string) error {
	x := c.S.Cfg.CI
	if x.ModalTokenID == "" || x.ModalTokenSecret == "" {
		return nil
	}
	mc, err := NewModalClient(x)
	if err != nil {
		return err
	}
	defer mc.Close()
	sb, err := mc.Sandboxes.FromID(ctx, id, nil)
	if err != nil {
		var nf modal.NotFoundError
		if errors.As(err, &nf) {
			return nil
		}
		return err
	}
	_, err = sb.Terminate(ctx, nil)
	var nf modal.NotFoundError
	if errors.As(err, &nf) {
		return nil
	}
	return err
}

// daytona runs jobs in sandboxes at Daytona.
type daytona struct{}

func (daytona) start(ctx context.Context, c *CI, j *core.Job, token string) (string, error) {
	x := c.S.Cfg.CI
	if x.DaytonaKey == "" {
		return "", errors.New("ci.daytona_api_key isn't set")
	}
	base := strings.TrimSuffix(or(x.DaytonaURL, "https://api.daytona.com"), "/")
	head := map[string]string{"Authorization": "Bearer " + x.DaytonaKey}
	env := c.bootEnv(token)
	req := M{
		"env":              env,
		"labels":           M{"job": fmt.Sprint(j.ID)},
		"lifecycle_policy": M{"timeout_seconds": min(c.minutesOf(j)*60+120, 86400), "on_timeout": "delete"},
		"wait_seconds":     60,
	}
	if x.DaytonaImage != "" {
		req["image"] = x.DaytonaImage
	}
	if x.DaytonaRegion != "" {
		req["region_id"] = x.DaytonaRegion
	}
	// Regions like us and eu need this key. When the answer gets lost, asking
	// again with the same one gives the same sandbox and not a second. Another
	// try at the job makes another key, since a sandbox that failed keeps its.
	req["idempotency_key"] = fmt.Sprintf("job-%d-%s", j.ID, core.RandToken(20))
	var s struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		Error           string `json:"error"`
		LastError       string `json:"last_error"`
		ToolboxProxyURL string `json:"toolbox_proxy_url"`
	}
	err := ask(ctx, "POST", base+"/sandboxes", head, req, &s)
	if lost := (*url.Error)(nil); errors.As(err, &lost) && ctx.Err() == nil {
		err = ask(ctx, "POST", base+"/sandboxes", head, req, &s)
	}
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		daytona{}.stop(context.WithoutCancel(ctx), c, s.ID)
		return "", err
	}
	for range 5 {
		if s.Status == "" || s.Status == "running" {
			break
		}
		switch s.Status {
		case "failed", "lost", "stopping", "stopped", "deleting", "deleted":
			// It won't run any more, whatever one waits for.
			return fail(fmt.Errorf("daytona sandbox %s is %s: %s", s.ID, s.Status, or(s.Error, or(s.LastError, "no reason was given"))))
		}
		var cur struct {
			Status          string `json:"status"`
			Error           string `json:"error"`
			LastError       string `json:"last_error"`
			ToolboxProxyURL string `json:"toolbox_proxy_url"`
		}
		if err := ask(ctx, "GET", base+"/sandboxes/"+url.PathEscape(s.ID)+"?wait=running&timeout_ms=60000", head, nil, &cur); err != nil {
			return fail(err)
		}
		s.Status, s.Error, s.LastError = cur.Status, cur.Error, cur.LastError
		if cur.ToolboxProxyURL != "" {
			s.ToolboxProxyURL = cur.ToolboxProxyURL
		}
	}
	if s.Status != "" && s.Status != "running" {
		return fail(fmt.Errorf("daytona sandbox %s didn't reach running (status %s)", s.ID, s.Status))
	}
	proxy := strings.TrimSuffix(or(s.ToolboxProxyURL, base), "/")
	procURL := proxy + "/" + url.PathEscape(s.ID) + "/processes"
	if strings.HasSuffix(proxy, "/"+s.ID) {
		procURL = proxy + "/processes"
	}
	if err := ask(ctx, "POST", procURL, head, M{"kind": "exec", "shellCommand": boot, "cwd": "/tmp", "env": env}, nil); err != nil {
		return fail(err)
	}
	return s.ID, nil
}

func (daytona) stop(ctx context.Context, c *CI, id string) error {
	x := c.S.Cfg.CI
	base := strings.TrimSuffix(or(x.DaytonaURL, "https://api.daytona.com"), "/")
	err := ask(ctx, "DELETE", base+"/sandboxes/"+url.PathEscape(id), map[string]string{"Authorization": "Bearer " + x.DaytonaKey}, nil, nil)
	if err != nil && (strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "410")) {
		return nil
	}
	return err
}

// program starts a program of the administrator, which brings up a runner
// wherever it likes.
type program struct{}

func (program) start(ctx context.Context, c *CI, j *core.Job, token string) (string, error) {
	l := c.S.Cfg.CI.Command
	if len(l) == 0 {
		return "", errors.New("ci.command isn't set")
	}
	x := exec.CommandContext(c.ctx, l[0], l[1:]...)
	x.Env = os.Environ()
	s := specOf(j)
	image := flow.Text(object(s.Job.Container)["image"])
	if t, ok := s.Job.Container.(string); ok {
		image = t
	}
	for k, v := range c.bootEnv(token) {
		x.Env = append(x.Env, k+"="+v)
	}
	x.Env = append(x.Env, "RUNNER_JOB="+fmt.Sprint(j.ID), "RUNNER_LABELS="+strings.Join(j.Labels.V, ","), "RUNNER_MINUTES="+fmt.Sprint(c.minutesOf(j)), "RUNNER_IMAGE="+image)
	var out bytes.Buffer
	x.Stdout, x.Stderr = &out, &out
	if err := x.Start(); err != nil {
		return "", err
	}
	// It may stay until the job is done or leave at once. Only a quick
	// failure counts.
	done := make(chan error, 1)
	go func() { done <- x.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
		}
	case <-time.After(3 * time.Second):
		c.S.Go(func() {
			if err := <-done; err != nil {
				c.log().Warn("ci.command", "job", j.ID, "error", err)
			}
		})
	}
	return "command", nil
}

func (program) stop(context.Context, *CI, string) error { return nil }
