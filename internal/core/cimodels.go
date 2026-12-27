package core

import "github.com/itzmetanjim/merganser/internal/db"

// Workflow is a CI definition in a repository.
type Workflow struct {
	ID        int64   `db:"id"`
	RepoID    int64   `db:"repo_id"`
	Path      string  `db:"path"`
	Name      string  `db:"name"`
	State     string  `db:"state"` // active, disabled_manually, disabled_inactivity, deleted
	NextRun   int64   `db:"next_run"`
	Crons     Strings `db:"crons"`
	CronBy    int64   `db:"cron_by"` // who set the schedule, or switched it on last
	Error     string  `db:"error"`
	CreatedAt int64   `db:"created_at"`
	UpdatedAt int64   `db:"updated_at"`
}

func (Workflow) Table() string { return "workflows" }

// Run is one execution of a workflow.
type Run struct {
	ID            int64  `db:"id"`
	RepoID        int64  `db:"repo_id"`
	WorkflowID    int64  `db:"workflow_id"`
	Number        int64  `db:"number"`
	Attempt       int64  `db:"attempt"`
	Title         string `db:"title"`
	Event         string `db:"event"`
	Ref           string `db:"ref"`
	HeadBranch    string `db:"head_branch"`
	HeadID        string `db:"head_id"`
	HeadRepoID    int64  `db:"head_repo_id"`
	Path          string `db:"path"`
	Source        string `db:"source"`
	Status        string `db:"status"` // queued, in_progress, completed, waiting, pending, action_required
	Conclusion    string `db:"conclusion"`
	ActorID       int64  `db:"actor_id"`
	TriggerID     int64  `db:"trigger_id"`
	Payload       string `db:"payload"`
	Inputs        Data   `db:"inputs"`
	IssueID       int64  `db:"issue_id"`
	SuiteID       int64  `db:"suite_id"`
	Concurrency   string `db:"concurrency"`
	CancelRunning bool   `db:"cancel_running"`
	Trusted       bool   `db:"trusted"`
	Permissions   Perms  `db:"permissions"`
	Error         string `db:"error"`
	CreatedAt     int64  `db:"created_at"`
	StartedAt     int64  `db:"started_at"`
	UpdatedAt     int64  `db:"updated_at"`
}

func (Run) Table() string { return "runs" }

// Step is a step of a job.
type Step struct {
	Number      int    `json:"number"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion,omitempty"`
	StartedAt   int64  `json:"started_at,omitempty"`
	CompletedAt int64  `json:"completed_at,omitempty"`
	Line        int64  `json:"line,omitempty"` // where it starts in the log
}

// Job is a part of a run that goes to one machine.
type Job struct {
	ID           int64        `db:"id"`
	RunID        int64        `db:"run_id"`
	RepoID       int64        `db:"repo_id"`
	Attempt      int64        `db:"attempt"`
	Key          string       `db:"key"`
	Name         string       `db:"name"`
	Needs        Strings      `db:"needs"`
	Spec         string       `db:"spec"`
	Matrix       Data         `db:"matrix"`
	Status       string       `db:"status"` // blocked, waiting, queued, in_progress, completed
	Conclusion   string       `db:"conclusion"`
	Labels       Strings      `db:"labels"`
	RunnerID     int64        `db:"runner_id"`
	RunnerName   string       `db:"runner_name"`
	Steps        db.J[[]Step] `db:"steps"`
	Outputs      Data         `db:"outputs"`
	Environment  string       `db:"environment"`
	DeploymentID int64        `db:"deployment_id"`
	Concurrency  string       `db:"concurrency"`
	TokenHash    string       `db:"token_hash"`
	LaunchedAt   int64        `db:"launched_at"`
	Handle       string       `db:"handle"` // of the sandbox it runs in
	Permissions  Perms        `db:"permissions"`
	Data         Data         `db:"data"`
	CreatedAt    int64        `db:"created_at"`
	StartedAt    int64        `db:"started_at"`
	CompletedAt  int64        `db:"completed_at"`
	BeatAt       int64        `db:"beat_at"`
}

func (Job) Table() string { return "jobs" }

// Artifact is a file that a run leaves behind.
type Artifact struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	RunID     int64  `db:"run_id"`
	Name      string `db:"name"`
	Size      int64  `db:"size"`
	Blob      string `db:"blob"`
	Digest    string `db:"digest"`
	Expired   bool   `db:"expired"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
	ExpiresAt int64  `db:"expires_at"`
}

func (Artifact) Table() string { return "artifacts" }

// Cache is something that runs keep between them.
type Cache struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	Ref       string `db:"ref"`
	Key       string `db:"key"`
	Version   string `db:"version"`
	Size      int64  `db:"size"`
	Blob      string `db:"blob"`
	CreatedAt int64  `db:"created_at"`
	UsedAt    int64  `db:"used_at"`
}

func (Cache) Table() string { return "caches" }

// Runner is a machine that takes jobs.
type Runner struct {
	ID        int64   `db:"id"`
	OwnerID   int64   `db:"owner_id"`
	RepoID    int64   `db:"repo_id"`
	Name      string  `db:"name"`
	OS        string  `db:"os"`
	Arch      string  `db:"arch"`
	Version   string  `db:"version"`
	Labels    Strings `db:"labels"`
	TokenHash string  `db:"token_hash"`
	Ephemeral bool    `db:"ephemeral"`
	Busy      bool    `db:"busy"`
	SeenAt    int64   `db:"seen_at"`
	CreatedAt int64   `db:"created_at"`
}

func (Runner) Table() string { return "runners" }

// Online reports whether the runner called in lately.
func (r *Runner) Online() bool { return r.SeenAt > db.Now()-90 }

// Play is how a job of the sample content went.
type Play struct {
	Failed  bool
	Summary string
	Notes   []Annotation
	Steps   []PlayStep
}

// PlayStep is a step of it.
type PlayStep struct {
	Name, Log string
	Seconds   int
	Failed    bool
}
