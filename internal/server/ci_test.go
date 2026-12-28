package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci"
	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
	"github.com/itzmetanjim/merganser/internal/testkit"
	modal "github.com/modal-labs/modal-client/go"
	pb "github.com/modal-labs/modal-client/go/proto/modal_proto"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
)

type forge struct {
	*testing.T
	x   *Server
	url string
	u   *core.User
	ctx context.Context
}

func plant(t *testing.T, change func(*config.Config)) *forge {
	t.Helper()
	c := config.Default()
	h := httptest.NewUnstartedServer(nil)
	c.Instance.URL = "http://" + h.Listener.Addr().String()
	c.Instance.Data = t.TempDir()
	c.Database.URL = dbtest.URL(t)
	c.Limits.WebhookPrivate = true
	c.Dependencies.Database, c.Accounts.LeakedPasswords = "", ""
	if change != nil {
		change(c)
	}
	if err := c.Reload(); err != nil {
		t.Fatal(err)
	}
	x, err := New(c, slog.New(slog.NewTextHandler(out{t}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatal(err)
	}
	h.Config.Handler = x
	h.Start()
	x.S.Start()
	t.Cleanup(func() { x.CI.Close(); h.CloseClientConnections(); h.Close(); x.S.Close() })
	u, ctx := testkit.User(t, x.S, "ada")
	return &forge{t, x, h.URL, u, ctx}
}

func (f *forge) repo(name, format string, files ...string) *core.Repo {
	f.Helper()
	r, err := f.x.S.CreateRepo(f.ctx, f.u, core.NewRepo{Name: name, Format: format, Visibility: "public"})
	if err != nil {
		f.Fatal(err)
	}
	if len(files) > 0 {
		testkit.Put(f, f.x.S, f.ctx, r, "main", "", "Begin", files...)
	}
	return r
}

// run waits for the newest run of a repository to get somewhere.
func (f *forge) run(r *core.Repo, n int, want ...string) *core.Run {
	f.Helper()
	var last *core.Run
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		l, err := db.Many[core.Run](f.ctx, f.x.S.DB, "WHERE t.repo_id=? ORDER BY t.id", r.ID)
		if err != nil {
			f.Fatal(err)
		}
		if len(l) < n {
			continue
		}
		last = l[n-1]
		s := last.Status
		if s == "completed" {
			s = last.Conclusion
		}
		for _, w := range want {
			if s == w {
				return last
			}
		}
		if last.Status == "completed" {
			break
		}
	}
	f.dump(last)
	f.Fatalf("run %d of %s didn't get to %v: %+v", n, r.Name, want, last)
	return nil
}

func (f *forge) jobs(run *core.Run) []*core.Job {
	l, err := db.Many[core.Job](f.ctx, f.x.S.DB, "WHERE t.run_id=? AND t.attempt=? ORDER BY t.id", run.ID, run.Attempt)
	if err != nil {
		f.Fatal(err)
	}
	return l
}

func (f *forge) job(run *core.Run, name string) *core.Job {
	f.Helper()
	for _, j := range f.jobs(run) {
		if j.Name == name && j.Data.V["call"] == nil {
			return j
		}
	}
	f.Fatalf("there is no job %s", name)
	return nil
}

func (f *forge) log(j *core.Job) string {
	var b strings.Builder
	f.x.CI.WholeLog(f.ctx, j, &b)
	return b.String()
}

func (f *forge) dump(run *core.Run) {
	if run == nil {
		return
	}
	for _, j := range f.jobs(run) {
		f.Logf("%s: %s %s %v\n%s", j.Name, j.Status, j.Conclusion, j.Data.V["error"], f.log(j))
	}
}

func host(c *config.Config) { c.CI.Runner, c.CI.Capacity = "host", 4 }

const big = `name: Big
on:
  push:
    branches: [main]
  workflow_dispatch:
    inputs: {who: {default: you}}
permissions: {contents: read}
jobs:
  list:
    runs-on: ubuntu-latest
    outputs: {l: "${{ steps.x.outputs.l }}"}
    steps:
      - id: x
        run: echo 'l=["a","b"]' >> $GITHUB_OUTPUT
  each:
    needs: list
    runs-on: ubuntu-latest
    strategy: {matrix: {v: "${{ fromJSON(needs.list.outputs.l) }}"}}
    env: {KEY: "${{ secrets.KEY }}"}
    steps:
      - uses: actions/checkout@v4
      - run: test -f README.md && test "$KEY" = s3cret-value && echo "the key is $KEY and ${{ vars.PLACE }}"
      - run: mkdir out && echo ${{ matrix.v }} > out/${{ matrix.v }}
      - uses: actions/upload-artifact@v4
        with: {name: "o-${{ matrix.v }}", path: out}
      - uses: actions/cache@v4
        id: c
        with: {path: kept, key: "k-${{ matrix.v }}"}
      - run: mkdir -p kept && echo hit=${{ steps.c.outputs.cache-hit }}
  call:
    needs: each
    uses: ./.forge/workflows/part.yml
    with: {n: 4}
    secrets: inherit
  end:
    needs: call
    runs-on: ubuntu-latest
    steps:
      - uses: actions/download-artifact@v4
        with: {path: all, merge-multiple: true}
      - run: cat all/a all/b; test "${{ needs.call.outputs.sum }}" = 8
`

const part = `on:
  workflow_call:
    inputs: {n: {type: number, required: true}}
    outputs: {sum: {value: "${{ jobs.calc.outputs.s }}"}}
jobs:
  calc:
    runs-on: ubuntu-latest
    outputs: {s: "${{ steps.s.outputs.s }}"}
    steps: [{id: s, run: "echo s=$(( ${{ inputs.n }} * 2 )) >> $GITHUB_OUTPUT; test -n '${{ secrets.KEY }}'"}]
`

func TestWorkflow(t *testing.T) {
	f := plant(t, host)
	for _, format := range []string{"sha1", "sha256"} {
		r := f.repo("w-"+format, format)
		at := ci.Place{Repo: r.ID}
		for _, v := range [][2]string{{"actions", "KEY"}, {"variable", "PLACE"}} {
			if _, err := f.x.CI.Put(f.ctx, v[0], at, v[1], "s3cret-value", "", nil); err != nil {
				t.Fatal(err)
			}
		}
		testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Begin", "README.md", "hello", ".forge/workflows/big.yml", big, ".forge/workflows/part.yml", part)
		run := f.run(r, 1, "success")
		s := f.log(f.job(run, "each (a)"))
		if !strings.Contains(s, "the key is *** and ***") || strings.Contains(s, "s3cret") {
			t.Errorf("the log shows too much or too little:\n%s", s)
		}
		if n := len(f.jobs(run)); n != 6 {
			t.Errorf("%d jobs", n)
		}
		for _, j := range f.jobs(run) {
			if j.Data.V["call"] == nil && !f.x.S.DB.Has(f.ctx, "SELECT 1 FROM check_runs WHERE id=? AND job_id=? AND conclusion='success'", j.ID, j.ID) {
				t.Errorf("%s has no check run", j.Name)
			}
		}
		// The page says which job waits for which.
		if html := f.look2(f.path("/%s/%s/actions/runs/%d", "ada", r.Name, run.ID)); !strings.Contains(html, "needs list</p>") || !strings.Contains(html, "needs each (a), each (b)</p>") || !strings.Contains(html, "needs call / calc</p>") || strings.Count(html, ">needs ") != 4 {
			t.Error("the page doesn't say what the jobs wait for")
		}
		// Once more, by hand. The caches are there now.
		w, err := db.One[core.Workflow](f.ctx, f.x.S.DB, "WHERE t.repo_id=? AND t.name='Big'", r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.x.CI.Dispatch(f.ctx, r, w, "main", map[string]any{"who": "me"}); err != nil {
			t.Fatal(err)
		}
		if s := f.log(f.job(f.run(r, 2, "success"), "each (b)")); !strings.Contains(s, "hit=true") {
			t.Errorf("no cache was found:\n%s", s)
		}
		if _, err := f.x.CI.Dispatch(f.ctx, r, w, "main", map[string]any{"what": "me"}); core.StatusOf(err) != 422 {
			t.Error("an unknown input was taken", err)
		}
	}
}

func TestRerunAndCancel(t *testing.T) {
	f := plant(t, host)
	r := f.repo("again", "", "README.md", "x", ".github/workflows/a.yml", `on: push
jobs:
  good: {runs-on: ubuntu-latest, steps: [{run: "echo n=${{ github.run_attempt }}"}]}
  flaky: {runs-on: ubuntu-latest, steps: [{run: "test ${{ github.run_attempt }} = 2"}]}
  after: {needs: flaky, runs-on: ubuntu-latest, steps: [{run: "true"}]}
`)
	run := f.run(r, 1, "failure")
	if j := f.job(run, "after"); j.Conclusion != "skipped" {
		t.Error("after", j.Conclusion)
	}
	if err := f.x.CI.Rerun(f.ctx, r, run, ci.Failed, false); err != nil {
		t.Fatal(err)
	}
	run = f.run(r, 1, "success")
	if run.Attempt != 2 || f.job(run, "after").Conclusion != "success" || !strings.Contains(f.log(f.job(run, "good")), "n=1") {
		t.Errorf("the second try: %+v", run)
	}
	testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Slow", ".github/workflows/a.yml", `on: push
concurrency: {group: "g-${{ github.ref }}", cancel-in-progress: true}
jobs:
  slow: {runs-on: ubuntu-latest, steps: [{run: sleep 30}, {run: echo bye, if: always()}]}
`)
	slow := f.run(r, 2, "in_progress")
	testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Slower", "README.md", "y")
	f.run(r, 2, "cancelled")
	if s := f.log(f.job(slow, "slow")); !strings.Contains(s, "bye") {
		t.Errorf("always() didn't run after the cancel:\n%s", s)
	}
	next := f.run(r, 3, "in_progress")
	if err := f.x.CI.Cancel(f.ctx, r, next); err != nil {
		t.Fatal(err)
	}
	f.run(r, 3, "cancelled")
}

func TestForkApproval(t *testing.T) {
	f := plant(t, host)
	r := f.repo("open", "", "README.md", "x", ".forge/workflows/a.yml", `on: pull_request
permissions: write-all
jobs:
  t:
    runs-on: ubuntu-latest
    steps:
      - run: echo "key=[${{ secrets.KEY }}]"
`)
	if _, err := f.x.CI.Put(f.ctx, "actions", ci.Place{Repo: r.ID}, "KEY", "s3cret-value", "", nil); err != nil {
		t.Fatal(err)
	}
	eve, ectx := testkit.User(t, f.x.S, "eve")
	fork, err := f.x.S.Fork(ectx, r, eve, core.ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.x.S.Drain(ectx)
	testkit.Put(t, f.x.S, ectx, fork, "change", "main", "Change", "README.md", "mine")
	n := core.NewPull{Head: "eve:change", Base: "main"}
	n.Title = "A change"
	if _, err := f.x.S.CreatePull(ectx, r, n); err != nil {
		t.Fatal(err)
	}
	run := f.run(r, 1, "action_required")
	if err := f.x.CI.Approve(ectx, r, run); err == nil {
		t.Fatal("eve could approve")
	}
	if err := f.x.CI.Approve(f.ctx, r, run); err != nil {
		t.Fatal(err)
	}
	run = f.run(r, 1, "success")
	j := f.job(run, "t")
	if s := f.log(j); !strings.Contains(s, "key=[]") {
		t.Errorf("a fork got a secret:\n%s", s)
	}
	for k, v := range j.Permissions.V {
		if v == "write" {
			t.Errorf("a fork may write %s", k)
		}
	}
}

func TestEnvironment(t *testing.T) {
	f := plant(t, host)
	r := f.repo("ship", "")
	e := &core.Environment{RepoID: r.ID, Name: "prod", Reviewers: db.J[[]core.EnvReviewer]{V: []core.EnvReviewer{{Type: "User", ID: f.u.ID}}}}
	if err := f.x.S.SaveEnvironment(f.ctx, r, e); err != nil {
		t.Fatal(err)
	}
	if _, err := f.x.CI.Put(f.ctx, "actions", ci.Place{Repo: r.ID, Env: e.ID}, "KEY", "s3cret-value", "", nil); err != nil {
		t.Fatal(err)
	}
	testkit.Put(t, f.x.S, f.ctx, r, "main", "", "Begin", ".forge/workflows/a.yml", `on: push
jobs:
  ship: {runs-on: ubuntu-latest, environment: {name: prod, url: "https://example.org/${{ github.sha }}"}, steps: [{run: "test '${{ secrets.KEY }}' = s3cret-value"}]}
`)
	run := f.run(r, 1, "waiting")
	if g := f.x.CI.Gates(f.ctx, r, run); len(g) != 1 {
		t.Fatal("gates", g)
	}
	if err := f.x.CI.Gate(f.ctx, r, run, []int64{e.ID}, true, "go"); err != nil {
		t.Fatal(err)
	}
	f.run(r, 1, "success")
	if !f.x.S.DB.Has(f.ctx, "SELECT 1 FROM deployments d JOIN deployment_statuses s ON s.deployment_id=d.id WHERE d.repo_id=? AND s.state='success' AND s.environment_url LIKE 'https://example.org/%'", r.ID) {
		l, _ := db.Many[core.DeploymentStatus](f.ctx, f.x.S.DB, "ORDER BY t.id")
		for _, x := range l {
			t.Logf("%+v", x)
		}
		t.Error("there is no finished deployment")
	}
}

const small = `on: push
jobs:
  t:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: cat README.md; echo "on $RUNNER_NAME"
      - uses: actions/upload-artifact@v4
        with: {name: it, path: README.md}
      - uses: actions/cache@v4
        with: {path: README.md, key: k}
`

func TestRemoteRunner(t *testing.T) {
	f := plant(t, nil)
	r := f.repo("far", "sha256", "README.md", "from afar", ".forge/workflows/a.yml", small)
	f.run(r, 1, "queued")
	tok, _, err := f.x.CI.Invite(f.ctx, ci.Place{Owner: f.u.ID})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(f.ctx)
	defer stop()
	me := runner.Me("box", []string{"ubuntu-latest"})
	key, err := runner.Register(ctx, f.url, tok, me)
	if err != nil {
		t.Fatal(err)
	}
	rem := &runner.Remote{URL: f.url, Token: key, Work: t.TempDir(), Name: "box", Log: slog.New(slog.NewTextHandler(out{t}, nil))}
	done := make(chan error, 1)
	go func() { done <- rem.Loop(ctx, true) }()
	run := f.run(r, 1, "success")
	if s := f.log(f.job(run, "t")); !strings.Contains(s, "from afar") || !strings.Contains(s, "on box") {
		t.Error(s)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if err := rem.Leave(ctx); err != nil {
		t.Error(err)
	}
	if _, err := rem.Next(ctx); err == nil {
		t.Error("a runner that left still gets jobs")
	}
}

// sandboxes stands in for the two services that start machines.
type sandboxes struct {
	sync.Mutex
	t       *testing.T
	stopped []string
	began   int
	fails   string   // the reason why no sandbox at Daytona comes up
	keys    []string // of creates at Daytona
}

func (s *sandboxes) boot(env map[string]string) {
	s.Lock()
	s.began++
	s.Unlock()
	if env["RUNNER_TOKEN"] == "" || env["RUNNER_URL"] == "" {
		s.t.Error("the sandbox doesn't know its server", env)
		return
	}
	dir := s.t.TempDir()
	go func() {
		m := &runner.Remote{URL: env["RUNNER_URL"], Token: env["RUNNER_TOKEN"], Work: dir, Name: "sandbox"}
		t, err := m.Claim(context.Background())
		if err != nil {
			s.t.Error(err)
			return
		}
		m.Do(context.Background(), t)
	}()
}

func (s *sandboxes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	say := func(code int, v string) { w.WriteHeader(code); io.WriteString(w, v) }
	b, _ := io.ReadAll(r.Body)
	switch p := r.Method + " " + r.URL.Path; p {
	case "POST /v2/sandboxes":
		if r.Header.Get("X-API-Key") != "e2b-key" {
			say(401, `{"message":"no"}`)
			return
		}
		say(201, `{"sandboxID":"sbx1","envdAccessToken":"tok"}`)
	case "POST /process.Process/Start":
		var m struct {
			Process struct {
				Cmd  string
				Envs map[string]string
			}
		}
		if len(b) < 5 || int(binary.BigEndian.Uint32(b[1:5])) != len(b)-5 || json.Unmarshal(b[5:], &m) != nil || r.Header.Get("E2b-Sandbox-Id") != "sbx1" || r.Header.Get("X-Access-Token") != "tok" || m.Process.Cmd != "/bin/sh" {
			s.t.Errorf("a wrong start: %s %v", b, r.Header)
		}
		s.boot(m.Process.Envs)
		msg := `{"event":{"start":{"pid":7}}}`
		w.Header().Set("Content-Type", "application/connect+json")
		w.Write(append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg))), msg...))
	case "DELETE /sandboxes/sbx1", "DELETE /sandboxes/day1", "POST /v2/sandboxes/sessions/ses1/stop":
		s.Lock()
		s.stopped = append(s.stopped, p)
		s.Unlock()
		say(200, `{}`)
	case "POST /sandboxes":
		if r.Header.Get("Authorization") != "Bearer day-key" || !strings.Contains(string(b), `"lifecycle_policy"`) {
			s.t.Errorf("a wrong daytona create: %s %v", b, r.Header)
		}
		var m struct {
			Region string `json:"region_id"`
			Key    string `json:"idempotency_key"`
		}
		if json.Unmarshal(b, &m); m.Region == "us" && m.Key == "" {
			say(400, `{"error":{"code":"IDEMPOTENCY_KEY_REQUIRED"}}`)
			return
		}
		s.Lock()
		s.keys = append(s.keys, m.Key)
		s.Unlock()
		say(202, `{"id":"day1","status":"pending","toolbox_proxy_url":"http://`+r.Host+`/toolbox"}`)
	case "GET /sandboxes/day1":
		if r.Header.Get("Authorization") != "Bearer day-key" || r.URL.Query().Get("wait") != "running" {
			s.t.Errorf("a wrong daytona wait: %s %v", r.URL.RawQuery, r.Header)
		}
		if s.fails != "" {
			say(200, `{"id":"day1","status":"failed","error":"`+s.fails+`"}`)
			return
		}
		say(200, `{"id":"day1","status":"running","toolbox_proxy_url":"http://`+r.Host+`/toolbox"}`)
	case "POST /toolbox/day1/processes":
		var m struct {
			Kind         string
			ShellCommand string
			Env          map[string]string
		}
		if r.Header.Get("Authorization") != "Bearer day-key" || json.Unmarshal(b, &m) != nil || m.Kind != "exec" || m.ShellCommand == "" {
			s.t.Errorf("a wrong daytona exec: %s %v", b, r.Header)
		}
		s.boot(m.Env)
		say(201, `{"id":"proc1"}`)
	case "POST /v3/sandboxes":
		if r.Header.Get("Authorization") != "Bearer v-token" || r.URL.Query().Get("teamId") != "team1" || !strings.Contains(string(b), `"projectId":"prj"`) {
			s.t.Errorf("a wrong request: %s", b)
		}
		say(200, `{"sandbox":{"name":"x"},"session":{"id":"ses1"}}`)
	case "POST /v2/sandboxes/sessions/ses1/cmd":
		var m struct {
			Command string
			Args    []string
			Env     map[string]string
		}
		if json.Unmarshal(b, &m) != nil || m.Command != "/bin/sh" || len(m.Args) != 2 {
			s.t.Errorf("a wrong command: %s", b)
		}
		s.boot(m.Env)
		say(200, `{}`)
	default:
		s.t.Errorf("nobody should ask %s", p)
		say(404, `{}`)
	}
}

type fakeModal struct {
	pb.ModalClientClient
	s   *sandboxes
	env map[string]string
}

func (m *fakeModal) EnvironmentGetOrCreate(ctx context.Context, in *pb.EnvironmentGetOrCreateRequest, _ ...grpc.CallOption) (*pb.EnvironmentGetOrCreateResponse, error) {
	return pb.EnvironmentGetOrCreateResponse_builder{
		EnvironmentId: "en-1",
		Metadata:      pb.EnvironmentMetadata_builder{Name: "main"}.Build(),
	}.Build(), nil
}

func (m *fakeModal) AppGetOrCreate(ctx context.Context, in *pb.AppGetOrCreateRequest, _ ...grpc.CallOption) (*pb.AppGetOrCreateResponse, error) {
	if in.GetAppName() != "merganser-ci" {
		m.s.t.Errorf("unexpected modal app %q", in.GetAppName())
	}
	return pb.AppGetOrCreateResponse_builder{AppId: "ap-1"}.Build(), nil
}

func (m *fakeModal) ImageGetOrCreate(ctx context.Context, in *pb.ImageGetOrCreateRequest, _ ...grpc.CallOption) (*pb.ImageGetOrCreateResponse, error) {
	return pb.ImageGetOrCreateResponse_builder{
		ImageId: "im-1",
		Result:  pb.GenericResult_builder{Status: pb.GenericResult_GENERIC_STATUS_SUCCESS}.Build(),
	}.Build(), nil
}

func (m *fakeModal) SecretGetOrCreate(ctx context.Context, in *pb.SecretGetOrCreateRequest, _ ...grpc.CallOption) (*pb.SecretGetOrCreateResponse, error) {
	m.s.Lock()
	m.env = in.GetEnvDict()
	m.s.Unlock()
	return pb.SecretGetOrCreateResponse_builder{SecretId: "st-1"}.Build(), nil
}

func (m *fakeModal) SandboxCreate(ctx context.Context, in *pb.SandboxCreateRequest, _ ...grpc.CallOption) (*pb.SandboxCreateResponse, error) {
	def := in.GetDefinition()
	if in.GetAppId() != "ap-1" || def.GetImageId() != "im-1" || len(def.GetEntrypointArgs()) < 3 || def.GetEntrypointArgs()[0] != "/bin/sh" {
		m.s.t.Errorf("unexpected modal sandbox create: app=%q img=%q args=%v", in.GetAppId(), def.GetImageId(), def.GetEntrypointArgs())
	}
	m.s.Lock()
	env := m.env
	m.s.Unlock()
	m.s.boot(env)
	return pb.SandboxCreateResponse_builder{SandboxId: "sb-1"}.Build(), nil
}

func (m *fakeModal) SandboxCreateV2(ctx context.Context, in *pb.SandboxCreateV2Request, _ ...grpc.CallOption) (*pb.SandboxCreateV2Response, error) {
	def := in.GetDefinition()
	if in.GetAppId() != "ap-1" || def.GetImageId() != "im-1" || len(def.GetEntrypointArgs()) < 3 || def.GetEntrypointArgs()[0] != "/bin/sh" {
		m.s.t.Errorf("unexpected modal sandbox create v2: app=%q img=%q args=%v", in.GetAppId(), def.GetImageId(), def.GetEntrypointArgs())
	}
	env := map[string]string{}
	for _, src := range in.GetSecretSources() {
		for k, v := range src.GetEnv().GetContents() {
			env[k] = v
		}
	}
	m.s.boot(env)
	return pb.SandboxCreateV2Response_builder{SandboxId: "sb-1", TaskId: "ta-1"}.Build(), nil
}

func (m *fakeModal) SandboxGetTaskId(ctx context.Context, in *pb.SandboxGetTaskIdRequest, _ ...grpc.CallOption) (*pb.SandboxGetTaskIdResponse, error) {
	id := "ta-1"
	return pb.SandboxGetTaskIdResponse_builder{TaskId: &id}.Build(), nil
}

func (m *fakeModal) SandboxGetTaskIdV2(ctx context.Context, in *pb.SandboxGetTaskIdRequest, opts ...grpc.CallOption) (*pb.SandboxGetTaskIdResponse, error) {
	return m.SandboxGetTaskId(ctx, in, opts...)
}

func (m *fakeModal) SandboxTagsSet(ctx context.Context, in *pb.SandboxTagsSetRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (m *fakeModal) SandboxTagsSetV2(ctx context.Context, in *pb.SandboxTagsSetRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	return m.SandboxTagsSet(ctx, in, opts...)
}

func (m *fakeModal) SandboxTerminate(ctx context.Context, in *pb.SandboxTerminateRequest, _ ...grpc.CallOption) (*pb.SandboxTerminateResponse, error) {
	m.s.Lock()
	m.s.stopped = append(m.s.stopped, "modal:"+in.GetSandboxId())
	m.s.Unlock()
	return &pb.SandboxTerminateResponse{}, nil
}

func (m *fakeModal) SandboxTerminateV2(ctx context.Context, in *pb.SandboxTerminateRequest, opts ...grpc.CallOption) (*pb.SandboxTerminateResponse, error) {
	return m.SandboxTerminate(ctx, in, opts...)
}

func TestSandboxes(t *testing.T) {
	for _, kind := range []string{"e2b", "vercel", "daytona", "modal"} {
		t.Run(kind, func(t *testing.T) {
			s := &sandboxes{t: t}
			h := httptest.NewServer(s)
			defer h.Close()
			if kind == "modal" {
				orig := ci.NewModalClient
				t.Cleanup(func() { ci.NewModalClient = orig })
				fm := &fakeModal{s: s}
				ci.NewModalClient = func(x config.CI) (*modal.Client, error) {
					if x.ModalTokenID != "ak-1" || x.ModalTokenSecret != "as-1" {
						t.Errorf("unexpected modal credentials %q %q", x.ModalTokenID, x.ModalTokenSecret)
					}
					return modal.NewClientWithOptions(&modal.ClientParams{
						TokenID:            x.ModalTokenID,
						TokenSecret:        x.ModalTokenSecret,
						ControlPlaneClient: fm,
					})
				}
			}
			f := plant(t, func(c *config.Config) {
				c.CI.Runner, c.CI.E2BKey, c.CI.E2BURL = kind, "e2b-key", h.URL
				c.CI.VercelToken, c.CI.VercelTeam, c.CI.VercelProject, c.CI.VercelURL = "v-token", "team1", "prj", h.URL
				c.CI.DaytonaKey, c.CI.DaytonaURL, c.CI.DaytonaRegion = "day-key", h.URL, "us"
				c.CI.ModalTokenID, c.CI.ModalTokenSecret = "ak-1", "as-1"
			})
			r := f.repo("box", "", "README.md", "in a box", ".forge/workflows/a.yml", small)
			run := f.run(r, 1, "success")
			if l := f.log(f.job(run, "t")); !strings.Contains(l, "in a box") || !strings.Contains(l, "on sandbox") {
				t.Error(l)
			}
			for range 100 {
				s.Lock()
				n := len(s.stopped)
				s.Unlock()
				if n == 1 {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Error("the sandbox was never stopped", fmt.Sprint(s.stopped))
		})
	}
}

// TestSandboxFails sees the reason of a sandbox that didn't come up on the job.
func TestSandboxFails(t *testing.T) {
	t.Parallel()
	s := &sandboxes{t: t, fails: "boot_timed_out"}
	h := httptest.NewServer(s)
	defer h.Close()
	f := plant(t, func(c *config.Config) {
		c.CI.Runner, c.CI.DaytonaKey, c.CI.DaytonaURL = "daytona", "day-key", h.URL
	})
	r := f.repo("box", "", "README.md", "in a box", ".forge/workflows/a.yml", small)
	j := f.job(f.run(r, 1, "failure"), "t")
	want := "The sandbox for the job couldn't be started: daytona sandbox day1 is failed: boot_timed_out"
	if e := fmt.Sprint(j.Data.V["error"]); e != want {
		t.Errorf("the job says %q", e)
	}
	k, err := db.ByID[core.CheckRun](f.ctx, f.x.S.DB, j.ID)
	if err != nil || k.Conclusion != "failure" || k.Summary != want {
		t.Errorf("the check says %q %q, %v", k.Conclusion, k.Summary, err)
	}
	s.Lock()
	defer s.Unlock()
	if len(s.keys) != 3 || s.keys[0] == s.keys[1] || s.keys[1] == s.keys[2] || len(s.stopped) != 3 {
		t.Errorf("three tries made the keys %q and stopped %q", s.keys, s.stopped)
	}
}
