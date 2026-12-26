package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Remote is a server that is reached over HTTP.
type Remote struct {
	URL   string // of the server
	Token string // of the runner, or of the job
	Job   int64
	Work  string
	Name  string
	Image string // container for jobs that name none
	Log   *slog.Logger
}

func (r *Remote) call(ctx context.Context, method, path string, size int64, body io.Reader, out any) error {
	q, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(r.URL, "/")+"/_ci/"+path, body)
	if err != nil {
		return err
	}
	if size > 0 {
		q.ContentLength = size
	}
	q.Header.Set("Authorization", "Bearer "+r.Token)
	a, err := client.Do(q)
	if err != nil {
		return err
	}
	defer a.Body.Close()
	if a.StatusCode >= 300 {
		var m struct{ Message string }
		b, _ := io.ReadAll(io.LimitReader(a.Body, 64<<10))
		json.Unmarshal(b, &m)
		return &StatusError{a.StatusCode, or(m.Message, a.Status)}
	}
	if out == nil || a.StatusCode == 204 {
		return nil
	}
	return json.NewDecoder(a.Body).Decode(out)
}

// StatusError is a refusal by the server.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string { return e.Message }

func (r *Remote) send(ctx context.Context, method, path string, in, out any) error {
	var b bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&b).Encode(in); err != nil {
			return err
		}
	}
	return r.call(ctx, method, path, int64(b.Len()), &b, out)
}

// Info is what a runner says about itself.
type Info struct {
	Name      string   `json:"name"`
	OS        string   `json:"os"`
	Arch      string   `json:"arch"`
	Version   string   `json:"version"`
	Labels    []string `json:"labels"`
	Ephemeral bool     `json:"ephemeral,omitempty"`
}

// Me describes this machine.
func Me(name string, labels []string) Info {
	return Info{Name: name, OS: osName(), Arch: archName(), Labels: labels}
}

// Register turns a registration token into one for the runner.
func Register(ctx context.Context, server, token string, i Info) (string, error) {
	r := &Remote{URL: server, Token: token}
	var out struct{ Token string }
	err := r.send(ctx, "POST", "register", i, &out)
	return out.Token, err
}

// Next waits up to a minute for a job.
func (r *Remote) Next(ctx context.Context) (*Task, error) {
	var t Task
	if err := r.send(ctx, "POST", "next", nil, &t); err != nil || t.JobID == 0 {
		return nil, err
	}
	return &t, nil
}

// Claim fetches the job that a sandbox was started for.
func (r *Remote) Claim(ctx context.Context) (*Task, error) {
	var t Task
	err := r.send(ctx, "POST", "claim", nil, &t)
	return &t, err
}

// Do does a job and reports to the server.
func (r *Remote) Do(ctx context.Context, t *Task) string {
	h := &Remote{URL: r.URL, Token: t.Runtime, Job: t.JobID}
	t.Image = or(t.Image, r.Image)
	return Do(ctx, h, t, Options{Work: r.Work, Name: r.Name})
}

// Leave takes the runner off the list of the server.
func (r *Remote) Leave(ctx context.Context) error { return r.send(ctx, "POST", "leave", nil, nil) }

// Loop does jobs until the context ends. A job that is running then is
// finished first.
func (r *Remote) Loop(ctx context.Context, once bool) error {
	wait := time.Second
	for ctx.Err() == nil {
		t, err := r.Next(ctx)
		var s *StatusError
		switch {
		case errors.As(err, &s) && s.Code == 401:
			return errors.New("the server doesn't know this runner any more")
		case err != nil:
			if ctx.Err() == nil {
				r.Log.Warn("no answer from the server", "error", err)
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
				wait = min(wait*2, time.Minute)
			}
			continue
		}
		wait = time.Second
		if t == nil {
			continue
		}
		r.Log.Info("job", "name", t.Name, "id", t.JobID)
		end := r.Do(context.WithoutCancel(ctx), t)
		r.Log.Info("done", "name", t.Name, "id", t.JobID, "conclusion", end)
		if once {
			return nil
		}
	}
	return nil
}

func (r *Remote) at(s string) string { return "jobs/" + strconv.FormatInt(r.Job, 10) + s }

// Sync sends an update.
func (r *Remote) Sync(ctx context.Context, u *Update) (Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out Reply
	err := r.send(ctx, "POST", r.at(""), u, &out)
	var s *StatusError
	if errors.As(err, &s) && (s.Code == 401 || s.Code == 404 || s.Code == 410) {
		// Somebody else ended the job, so nothing it does counts any more.
		return Reply{Cancel: true, Kill: true}, nil
	}
	return out, err
}

func (r *Remote) SaveArtifact(ctx context.Context, name string, days int, replace bool, size int64, body io.Reader) (*Artifact, error) {
	var a Artifact
	q := url.Values{"name": {name}, "days": {strconv.Itoa(days)}, "replace": {strconv.FormatBool(replace)}}
	return &a, r.call(ctx, "PUT", r.at("/artifacts?"+q.Encode()), size, body, &a)
}

func (r *Remote) Artifacts(ctx context.Context, repo, run, token string) ([]Artifact, error) {
	if repo != "" || run != "" {
		// Those of another run come through the API, with the token given.
		var v struct {
			Artifacts []struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				Size    int64  `json:"size_in_bytes"`
				Expired bool   `json:"expired"`
			} `json:"artifacts"`
		}
		b, err := r.api(ctx, token, "/actions/runs/"+url.PathEscape(run)+"/artifacts?per_page=100", repo)
		if err != nil {
			return nil, err
		}
		defer b.Close()
		if err := json.NewDecoder(b).Decode(&v); err != nil {
			return nil, err
		}
		var out []Artifact
		for _, a := range v.Artifacts {
			if !a.Expired {
				out = append(out, Artifact{ID: a.ID, Name: a.Name, Size: a.Size})
			}
		}
		return out, nil
	}
	var l []Artifact
	err := r.send(ctx, "GET", r.at("/artifacts"), nil, &l)
	return l, err
}

func (r *Remote) api(ctx context.Context, token, path, repo string) (io.ReadCloser, error) {
	if token == "" || repo == "" {
		return nil, errors.New("for the artifacts of another run, repository, run-id and github-token are needed")
	}
	q, err := http.NewRequestWithContext(ctx, "GET", r.URL+"/api/v3/repos/"+repo+path, nil)
	if err != nil {
		return nil, err
	}
	q.Header.Set("Authorization", "Bearer "+token)
	a, err := client.Do(q)
	if err != nil {
		return nil, err
	}
	if a.StatusCode != 200 {
		a.Body.Close()
		return nil, fmt.Errorf("the server answered %s", a.Status)
	}
	return a.Body, nil
}

func (r *Remote) OpenArtifact(ctx context.Context, repo, token string, id int64) (io.ReadCloser, error) {
	if repo != "" {
		return r.api(ctx, token, fmt.Sprintf("/actions/artifacts/%d/zip", id), repo)
	}
	return r.open(ctx, r.at(fmt.Sprintf("/artifacts/%d", id)))
}

func (r *Remote) open(ctx context.Context, path string) (io.ReadCloser, error) {
	q, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(r.URL, "/")+"/_ci/"+path, nil)
	if err != nil {
		return nil, err
	}
	q.Header.Set("Authorization", "Bearer "+r.Token)
	a, err := client.Do(q)
	if err != nil {
		return nil, err
	}
	if a.StatusCode != 200 {
		a.Body.Close()
		return nil, &StatusError{a.StatusCode, a.Status}
	}
	return a.Body, nil
}

func (r *Remote) FindCache(ctx context.Context, keys []string, version string) (string, io.ReadCloser, error) {
	var v struct {
		Key string `json:"key"`
		ID  int64  `json:"id"`
	}
	q := url.Values{"key": keys, "version": {version}}
	if err := r.send(ctx, "GET", r.at("/cache?"+q.Encode()), nil, &v); err != nil || v.Key == "" {
		return "", nil, err
	}
	b, err := r.open(ctx, r.at(fmt.Sprintf("/cache/%d", v.ID)))
	return v.Key, b, err
}

func (r *Remote) SaveCache(ctx context.Context, key, version string, size int64, body io.Reader) error {
	q := url.Values{"key": {key}, "version": {version}}
	return r.call(ctx, "PUT", r.at("/cache?"+q.Encode()), size, body, nil)
}

func (r *Remote) PublishPages(ctx context.Context, artifact string) (string, error) {
	var v struct{ URL string }
	err := r.send(ctx, "POST", r.at("/pages"), map[string]string{"artifact": artifact}, &v)
	return v.URL, err
}
