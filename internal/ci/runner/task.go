// Package runner does the jobs of workflows. It runs on any machine that can
// reach the server, inside a sandbox, or next to the server itself, and also
// without a server, for a try on one's own computer.
package runner

import (
	"context"
	"io"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
)

// Task is everything that a runner needs to know to do a job.
type Task struct {
	JobID   int64             `json:"job_id"`
	RunID   int64             `json:"run_id"`
	Name    string            `json:"name"`
	Job     *flow.Job         `json:"job"`
	Env     any               `json:"env,omitempty"` // of the workflow
	Default flow.Defaults     `json:"defaults"`      // of the workflow
	Context map[string]any    `json:"context"`       // github, needs, matrix, strategy, vars, inputs
	Secrets map[string]string `json:"secrets,omitempty"`
	Token   string            `json:"token"`   // for the API and for git
	Runtime string            `json:"runtime"` // for talking about this job
	URL     string            `json:"url"`     // of the server, as jobs reach it
	Actions string            `json:"actions"` // where actions come from that the server doesn't have
	Minutes float64           `json:"minutes"`
	Cache   string            `json:"cache"` // read, write, write-only or none
	IDToken bool              `json:"id_token,omitempty"`
	Debug   bool              `json:"debug,omitempty"`
	Image   string            `json:"image,omitempty"`  // container for jobs that name none
	Strict  bool              `json:"strict,omitempty"` // the machine isn't only for this job
}

// Step is how far a step got.
type Step struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"` // queued, in_progress, completed
	Conclusion string `json:"conclusion,omitempty"`
	Started    int64  `json:"started,omitempty"`
	Completed  int64  `json:"completed,omitempty"`
}

// Note is a remark about a line of code.
type Note struct {
	Level   string `json:"level"` // notice, warning, failure
	Message string `json:"message"`
	Title   string `json:"title,omitempty"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	End     int    `json:"end,omitempty"`
	Col     int    `json:"col,omitempty"`
	EndCol  int    `json:"end_col,omitempty"`
	Step    int    `json:"step,omitempty"`
}

// Chunk is a piece of the log of a step.
type Chunk struct {
	Step   int    `json:"step"`
	Offset int64  `json:"offset"`
	Data   string `json:"data"`
}

// Update tells the server how a job gets on.
type Update struct {
	Steps      []*Step           `json:"steps,omitempty"`
	Logs       []Chunk           `json:"logs,omitempty"`
	Notes      []Note            `json:"notes,omitempty"` // all so far
	Done       bool              `json:"done,omitempty"`
	Conclusion string            `json:"conclusion,omitempty"`
	Outputs    map[string]string `json:"outputs,omitempty"`
	Summary    string            `json:"summary,omitempty"`
	EnvURL     string            `json:"env_url,omitempty"`
}

// Reply is what the server says to an update.
type Reply struct {
	Cancel bool `json:"cancel,omitempty"`
	Kill   bool `json:"kill,omitempty"`
}

// Artifact is a file that a run keeps.
type Artifact struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
	Sum  string `json:"digest"`
}

// Host is the server, or what stands in for it.
type Host interface {
	Sync(ctx context.Context, u *Update) (Reply, error)
	SaveArtifact(ctx context.Context, name string, days int, replace bool, size int64, body io.Reader) (*Artifact, error)
	Artifacts(ctx context.Context, repo, run, token string) ([]Artifact, error)
	OpenArtifact(ctx context.Context, repo, token string, id int64) (io.ReadCloser, error)
	FindCache(ctx context.Context, keys []string, version string) (key string, body io.ReadCloser, err error)
	SaveCache(ctx context.Context, key, version string, size int64, body io.Reader) error
	PublishPages(ctx context.Context, artifact string) (url string, err error)
}
