// Package core holds the rules of the host: who may do what, what happens to
// the database and the repositories, and which events follow. The web pages,
// both APIs, git transport and federation all go through it.
package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/blob"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Service is a running instance without its listeners.
type Service struct {
	Cfg   *config.Config
	DB    *db.DB
	Blobs blob.Store
	Log   *slog.Logger

	secret []byte // seals stored secrets and signs links
	signer ssh.Signer
	// Reviewer gives the account of the agent that may be asked for a review
	// in a repository, or 0.
	Reviewer func(ctx context.Context, r *Repo) int64

	handlers  []func(context.Context, *Event)
	afterInfo []func(ctx context.Context, r *Repo, head string)
	tasks     map[string]func(context.Context, *Task) error
	wake      chan struct{}
	users     sync.Map // id to cachedUser
	locks     sync.Map // name to *sync.Mutex
	stop      context.CancelFunc
	wg        sync.WaitGroup
	jobs      sync.WaitGroup
	running   sync.Map // tasks by ID
	passSem   chan struct{}
	started   time.Time

	// Mailer sends a message. Tests replace it.
	Mailer func(ctx context.Context, m *Mail) error
	// Dress gives a mail its HTML from its letter.
	Dress func(ctx context.Context, m *Mail) error
}

// New opens the database and prepares the data directory.
func New(cfg *config.Config, log *slog.Logger) (*Service, error) {
	for _, d := range []string{"", "repos", "tmp", "git"} {
		if err := os.MkdirAll(filepath.Join(cfg.Instance.Data, d), 0o750); err != nil {
			return nil, err
		}
	}
	a := &Service{Cfg: cfg, Log: log, tasks: map[string]func(context.Context, *Task) error{}, wake: make(chan struct{}, 1), passSem: make(chan struct{}, 2), started: time.Now()}
	var err error
	if a.secret, err = keyFile(filepath.Join(cfg.Instance.Data, "secret.key")); err != nil {
		return nil, err
	}
	if a.Blobs, err = blob.Open(cfg); err != nil {
		return nil, err
	}
	if a.DB, err = db.Open(cfg.Database.URL); err != nil {
		return nil, fmt.Errorf("can't open the database: %w", err)
	}
	if err := a.DB.Migrate(context.Background(), schema); err != nil {
		return nil, err
	}
	hooks, err := a.writeHooks()
	if err != nil {
		return nil, err
	}
	if err := git.Setup(filepath.Join(cfg.Instance.Data, "git"), hooks); err != nil {
		return nil, err
	}
	if a.signer, err = loadSigner(filepath.Join(cfg.Instance.Data, "signing.key")); err != nil {
		return nil, err
	}
	a.Mailer = a.sendSMTP
	a.On(a.recordFeed)
	a.On(a.notify)
	a.On(a.trackStatus)
	a.registerTasks()
	return a, a.seed(context.Background())
}

func keyFile(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	if err == nil {
		return nil, fmt.Errorf("%s is damaged", p)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	b = make([]byte, 32)
	rand.Read(b)
	return b, os.WriteFile(p, b, 0o600)
}

// writeHooks makes the git hooks that call back into this program.
func (a *Service) writeHooks() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(a.Cfg.Instance.Data, "git", "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, h := range []string{"pre-receive"} {
		s := "#!/bin/sh\nexec " + shellQuote(self) + " hook " + h + "\n"
		if err := os.WriteFile(filepath.Join(dir, h), []byte(s), 0o755); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// GitPath gives the place of a repository on disk.
func (a *Service) GitPath(dir string) string {
	return filepath.Join(a.Cfg.Instance.Data, "repos", dir)
}

// newDir picks a directory for a repository. It never contains a name, so a
// rename touches only the database.
func newDir() string {
	h := RandHex(16)
	return h[:2] + "/" + h[2:4] + "/" + h + ".git"
}

// Start runs the background work until Close.
func (a *Service) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel
	a.wg.Add(1)
	go func() { defer a.wg.Done(); a.runQueue(ctx) }()
}

// Close stops the background work and closes the database.
func (a *Service) Close() {
	if a.stop != nil {
		a.stop()
	}
	a.wg.Wait()
	a.jobs.Wait()
	git.Shutdown()
	a.DB.Close()
}

// Uptime is how long the instance has been running.
func (a *Service) Uptime() time.Duration { return time.Since(a.started).Round(time.Second) }

// Lock gives a mutex for a name, for work that must not overlap.
func (a *Service) Lock(name string) func() {
	m, _ := a.locks.LoadOrStore(name, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// Err is an error with a message for the person and a status for the API.
type Err struct {
	Status  int
	Message string
	Fields  []FieldErr
	Doc     string
}

// FieldErr says what is wrong with one input.
type FieldErr struct {
	Resource string `json:"resource,omitempty"`
	Field    string `json:"field,omitempty"`
	Code     string `json:"code"`
	Message  string `json:"message,omitempty"`
}

func (e *Err) Error() string {
	if len(e.Fields) > 0 && e.Fields[0].Message != "" {
		return e.Fields[0].Message
	}
	return e.Message
}

// Common errors.
var (
	ErrNotFound  = &Err{Status: 404, Message: "Not Found"}
	ErrForbidden = &Err{Status: 403, Message: "You don't have permission to do that."}
	ErrLogin     = &Err{Status: 401, Message: "Requires authentication"}
)

// Forbid refuses with a reason.
func Forbid(format string, args ...any) error {
	return &Err{Status: 403, Message: fmt.Sprintf(format, args...)}
}

// Invalid reports input that can't be used.
func Invalid(resource, field, code, format string, args ...any) error {
	return &Err{Status: 422, Message: "Validation Failed", Fields: []FieldErr{{resource, field, code, fmt.Sprintf(format, args...)}}}
}

// Bad reports a request that makes no sense.
func Bad(status int, format string, args ...any) error {
	return &Err{Status: status, Message: fmt.Sprintf(format, args...)}
}

// StatusOf gives the HTTP status of an error.
func StatusOf(err error) int {
	var e *Err
	switch {
	case errors.As(err, &e):
		return e.Status
	case errors.Is(err, db.ErrNotFound), errors.Is(err, git.ErrNotFound), errors.Is(err, blob.ErrNotFound):
		return 404
	}
	return 500
}

// notFound turns a missing row into a 404.
func notFound(err error) error {
	if errors.Is(err, db.ErrNotFound) || errors.Is(err, git.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// RandHex gives n random bytes as hex.
func RandHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// RandToken gives n random letters and digits.
func RandToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		// The slight bias of the modulo doesn't matter at these lengths.
		b[i] = base62[int(b[i])%62]
	}
	return string(b)
}

// HashToken is how credentials are stored.
func HashToken(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Seal encrypts a value for the database.
func (a *Service) Seal(s string) string {
	if s == "" {
		return ""
	}
	g := a.gcm()
	n := make([]byte, g.NonceSize())
	rand.Read(n)
	return base64.StdEncoding.EncodeToString(g.Seal(n, n, []byte(s), nil))
}

// Unseal decrypts what Seal made.
func (a *Service) Unseal(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	g := a.gcm()
	if err != nil || len(b) < g.NonceSize() {
		return "", errors.New("stored secret is damaged")
	}
	out, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	if err != nil {
		return "", errors.New("stored secret can't be read with this instance's key")
	}
	return string(out), nil
}

func (a *Service) gcm() cipher.AEAD {
	c, _ := aes.NewCipher(a.derive("seal"))
	g, _ := cipher.NewGCM(c)
	return g
}

func (a *Service) derive(purpose string) []byte {
	h := hmac.New(sha256.New, a.secret)
	h.Write([]byte(purpose))
	return h.Sum(nil)
}

// Sign makes a short code that proves a string came from here, until a time.
func (a *Service) Sign(purpose, s string, ttl time.Duration) string {
	exp := fmt.Sprintf("%x", time.Now().Add(ttl).Unix())
	return exp + "." + a.mac(purpose, s+"|"+exp)
}

func (a *Service) mac(purpose, s string) string {
	h := hmac.New(sha256.New, a.derive(purpose))
	h.Write([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// CheckSign verifies what Sign made.
func (a *Service) CheckSign(purpose, s, code string) bool {
	exp, m, ok := strings.Cut(code, ".")
	var t int64
	if _, err := fmt.Sscanf(exp, "%x", &t); !ok || err != nil || time.Now().Unix() > t {
		return false
	}
	return hmac.Equal([]byte(m), []byte(a.mac(purpose, s+"|"+exp)))
}

// Event is something that happened. Handlers turn it into webhooks,
// notifications, workflow runs and messages to other instances.
type Event struct {
	Name   string // as in webhooks: push, issues, pull_request, ...
	Action string
	Repo   *Repo
	Org    *User
	Sender *User

	Issue          *Issue
	Pull           *Pull
	Comment        *Comment
	Review         *Review
	Thread         *Thread
	Release        *Release
	Discussion     *Discussion
	Label          *Label
	Milestone      *Milestone
	User           *User // the assignee, reviewer, member, ...
	Team           *Team
	Status         *Status
	CheckRun       *CheckRun
	CheckSuite     *CheckSuite
	Push           *Push
	Fork           *Repo
	Alert          *Alert
	Deployment     *Deployment
	DeployStatus   *DeploymentStatus
	Package        *Package
	PackageVersion *PackageVersion
	Extra          map[string]any // goes into the payload as is
	Quiet          bool           // record it, but bother nobody
	NoCI           bool           // made by a CI job, so it must not start another
}

// On adds a handler for events.
func (a *Service) On(f func(context.Context, *Event)) { a.handlers = append(a.handlers, f) }

// Emit tells the handlers, once the surrounding transaction has committed.
func (a *Service) Emit(ctx context.Context, e *Event) {
	if t := viewerFrom(ctx); t != nil && t.Token != nil && t.Token.Kind == TokenJob {
		e.NoCI = true
	}
	db.After(ctx, func() {
		dctx := db.Detach(ctx)
		for _, h := range a.handlers {
			a.safely("event "+e.Name, func() { h(dctx, e) })
		}
	})
}

func (a *Service) safely(what string, f func()) {
	defer func() {
		if p := recover(); p != nil {
			a.Log.Error("panic", "in", what, "error", p, "stack", string(debug.Stack()))
		}
	}()
	f()
}

// Task handling.

// Handle registers the function for a kind of background task.
func (a *Service) Handle(kind string, f func(context.Context, *Task) error) { a.tasks[kind] = f }

// Later puts a task in the queue. A key that is already waiting is kept once.
func (a *Service) Later(ctx context.Context, kind, key string, payload any, delay time.Duration) error {
	if key != "" && a.DB.Has(ctx, "SELECT 1 FROM queue WHERE kind=? AND key=? AND tries=0", kind, key) {
		return nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	t := &Task{Kind: kind, Key: key, Payload: string(b), RunAt: time.Now().Add(delay).Unix(), CreatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, t); err != nil {
		return err
	}
	db.After(ctx, a.Kick)
	return nil
}

// Kick makes the queue look for work now.
func (a *Service) Kick() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Service) runQueue(ctx context.Context) {
	sem := make(chan struct{}, 8)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-tick.C:
		}
		for ctx.Err() == nil {
			due, err := db.Many[Task](ctx, a.DB, "WHERE t.run_at<=? ORDER BY t.run_at, t.id LIMIT 32", db.Now())
			if err != nil {
				if ctx.Err() == nil {
					a.Log.Error("queue", "error", err)
				}
				break
			}
			started := 0
			for _, t := range due {
				if !a.claim(ctx, t) {
					continue
				}
				started++
				sem <- struct{}{}
				a.jobs.Add(1)
				go func() {
					defer func() { a.running.Delete(t.ID); <-sem; a.jobs.Done(); a.Kick() }()
					a.runTask(ctx, t)
				}()
			}
			if started == 0 {
				break
			}
		}
	}
}

// claim takes a task, unless it runs already or was done since it was listed.
func (a *Service) claim(ctx context.Context, t *Task) bool {
	if _, dup := a.running.LoadOrStore(t.ID, true); dup {
		return false
	}
	if !a.DB.Has(ctx, "SELECT 1 FROM queue WHERE id=? AND tries=?", t.ID, t.Tries) {
		a.running.Delete(t.ID)
		return false
	}
	return true
}

func (a *Service) runTask(ctx context.Context, t *Task) {
	f := a.tasks[t.Kind]
	err := fmt.Errorf("no handler for %s", t.Kind)
	if f != nil {
		err = errors.New("stopped unexpectedly")
		a.safely("task "+t.Kind, func() { err = f(ctx, t) })
	}
	bg := context.WithoutCancel(ctx)
	if err == nil {
		a.DB.Exec(bg, "DELETE FROM queue WHERE id=?", t.ID)
		return
	}
	if ctx.Err() != nil {
		return // shutting down, it runs again after the next start
	}
	t.Tries++
	if t.Tries >= 8 || f == nil || StatusOf(err) == 404 {
		a.Log.Warn("task given up", "kind", t.Kind, "error", err)
		a.DB.Exec(bg, "DELETE FROM queue WHERE id=?", t.ID)
		return
	}
	wait := int64(10) << (2 * (t.Tries - 1)) // 10 s, 40 s, ... up to about 11 hours
	a.DB.Exec(bg, "UPDATE queue SET tries=?, error=?, run_at=? WHERE id=?", t.Tries, err.Error(), db.Now()+wait, t.ID)
}

// Drain runs every due task and waits. Tests and commands use it.
func (a *Service) Drain(ctx context.Context) {
	for {
		due, err := db.Many[Task](ctx, a.DB, "WHERE t.run_at<=? AND t.tries=0 ORDER BY t.id LIMIT 50", time.Now().Unix())
		if err != nil || len(due) == 0 {
			return
		}
		done := 0
		for _, t := range due {
			if a.claim(ctx, t) {
				a.runTask(ctx, t)
				a.running.Delete(t.ID)
				done++
			}
		}
		if done == 0 {
			time.Sleep(5 * time.Millisecond) // the queue has them
		}
	}
}

// Quiet is like Drain and also waits for what runs in the background.
func (a *Service) Quiet(ctx context.Context) {
	for {
		a.jobs.Wait()
		a.Drain(ctx)
		a.jobs.Wait()
		if !a.DB.Has(ctx, "SELECT 1 FROM queue WHERE run_at<=? AND tries=0", time.Now().Unix()) {
			return
		}
	}
}

// Set and Get keep small values, with an optional life span.
func (a *Service) Set(ctx context.Context, k, v string, ttl time.Duration) error {
	exp := int64(0)
	if ttl > 0 {
		exp = time.Now().Add(ttl).Unix()
	}
	_, err := a.DB.Exec(ctx, "INSERT INTO kv (k,v,expires_at) VALUES (?,?,?) ON CONFLICT (k) DO UPDATE SET v=excluded.v, expires_at=excluded.expires_at", k, v, exp)
	return err
}

// Get reads a value kept by Set. It is empty when missing or expired.
func (a *Service) Get(ctx context.Context, k string) string {
	l, _ := db.Vals[string](ctx, a.DB, "SELECT v FROM kv WHERE k=? AND (expires_at=0 OR expires_at>?)", k, db.Now())
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// Take reads a value and removes it, so that it works once.
func (a *Service) Take(ctx context.Context, k string) string {
	v := a.Get(ctx, k)
	if n, _ := a.DB.Exec(ctx, "DELETE FROM kv WHERE k=?", k); n == 0 {
		return ""
	}
	return v
}

// Audit writes a line in the audit log.
func (a *Service) Audit(ctx context.Context, orgID, repoID int64, action string, data map[string]any) {
	v := viewerFrom(ctx)
	e := &Audit{OrgID: orgID, RepoID: repoID, Action: action, Data: Data{V: data}, CreatedAt: db.Now()}
	if v != nil {
		e.ActorID, e.IP = v.ID(), v.IP
	}
	if err := db.Insert(ctx, a.DB, e); err != nil {
		a.Log.Error("audit", "error", err)
	}
}

// PutBlob stores a stream under a new key, with a size limit in bytes.
func (a *Service) PutBlob(ctx context.Context, prefix string, r io.Reader, limit int64) (key string, size int64, sum string, err error) {
	h := sha256.New()
	if limit > 0 {
		r = io.LimitReader(r, limit+1)
	}
	key = blob.NewKey(prefix)
	size, err = a.Blobs.Put(ctx, key, io.TeeReader(r, h))
	if err == nil && limit > 0 && size > limit {
		a.Blobs.Delete(ctx, key)
		return "", 0, "", Bad(http.StatusRequestEntityTooLarge, "The file is bigger than %d MB.", limit>>20)
	}
	return key, size, hex.EncodeToString(h.Sum(nil)), err
}

// Go runs work after a request has been answered. Close waits for it.
func (a *Service) Go(f func()) {
	a.jobs.Add(1)
	go func() {
		defer a.jobs.Done()
		a.safely("background work", f)
	}()
}
