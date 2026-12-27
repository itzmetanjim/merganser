package core

import (
	"context"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/glob"
)

// Environment is a place that things are deployed to, with its safeguards.
type Environment struct {
	ID           int64               `db:"id"`
	RepoID       int64               `db:"repo_id"`
	Name         string              `db:"name"`
	WaitMinutes  int64               `db:"wait_minutes"`
	Reviewers    db.J[[]EnvReviewer] `db:"reviewers"`
	NoSelfReview bool                `db:"no_self_review"`
	Policy       db.J[*DeployPolicy] `db:"branch_policy"`
	CreatedAt    int64               `db:"created_at"`
	UpdatedAt    int64               `db:"updated_at"`
}

// Table names the table.
func (Environment) Table() string { return "environments" }

// EnvReviewer has to approve a deployment: a User or a Team.
type EnvReviewer struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
}

// DeployPolicy says which refs may deploy to an environment.
type DeployPolicy struct {
	Protected bool        `json:"protected"` // only protected branches
	Rules     []DeployRef `json:"rules"`
}

// DeployRef is a pattern for branches or tags.
type DeployRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // branch or tag
}

// Deployment is a request to put a commit into an environment.
type Deployment struct {
	ID          int64  `db:"id"`
	RepoID      int64  `db:"repo_id"`
	Ref         string `db:"ref"`
	CommitID    string `db:"commit_id"`
	Task        string `db:"task"`
	Environment string `db:"environment"`
	Desc        string `db:"description"`
	Payload     string `db:"payload"`
	Transient   bool   `db:"transient"`
	Production  bool   `db:"production"`
	CreatorID   int64  `db:"creator_id"`
	JobID       int64  `db:"job_id"`
	CreatedAt   int64  `db:"created_at"`
	UpdatedAt   int64  `db:"updated_at"`
}

// Table names the table.
func (Deployment) Table() string { return "deployments" }

// DeploymentStatus is how far a deployment got.
type DeploymentStatus struct {
	ID           int64  `db:"id"`
	DeploymentID int64  `db:"deployment_id"`
	State        string `db:"state"`
	Desc         string `db:"description"`
	TargetURL    string `db:"target_url"`
	LogURL       string `db:"log_url"`
	EnvURL       string `db:"environment_url"`
	Environment  string `db:"environment"`
	CreatorID    int64  `db:"creator_id"`
	CreatedAt    int64  `db:"created_at"`
	UpdatedAt    int64  `db:"updated_at"`
}

// Table names the table.
func (DeploymentStatus) Table() string { return "deployment_statuses" }

// Environments lists the environments of a repository.
func (a *Service) Environments(ctx context.Context, repoID int64) ([]*Environment, error) {
	return db.Many[Environment](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.name", repoID)
}

// Environment finds an environment by name.
func (a *Service) Environment(ctx context.Context, repoID int64, name string) (*Environment, error) {
	e, err := db.One[Environment](ctx, a.DB, "WHERE t.repo_id=? AND LOWER(t.name)=LOWER(?)", repoID, name)
	return e, notFound(err)
}

// EnsureEnvironment finds an environment or makes one without safeguards.
func (a *Service) EnsureEnvironment(ctx context.Context, repoID int64, name string) (*Environment, error) {
	if e, err := a.Environment(ctx, repoID, name); err == nil {
		return e, nil
	}
	e := &Environment{RepoID: repoID, Name: name, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return e, db.Insert(ctx, a.DB, e)
}

// SaveEnvironment stores the safeguards of an environment.
func (a *Service) SaveEnvironment(ctx context.Context, r *Repo, e *Environment) error {
	if err := a.Need(ctx, r, Admin, "environments"); err != nil {
		return err
	}
	if e.Name = strings.TrimSpace(e.Name); e.Name == "" || len(e.Name) > 255 {
		return Invalid("Environment", "name", "invalid", "An environment needs a name.")
	}
	if e.WaitMinutes < 0 || e.WaitMinutes > 43200 {
		return Invalid("Environment", "wait_timer", "invalid", "The wait is between 0 and 43200 minutes, which is 30 days.")
	}
	if len(e.Reviewers.V) > 6 {
		return Invalid("Environment", "reviewers", "invalid", "An environment can have six reviewers.")
	}
	for _, v := range e.Reviewers.V {
		ok := v.Type == "User" && a.DB.Has(ctx, "SELECT 1 FROM users WHERE id=? AND kind='user'", v.ID) || v.Type == "Team" && a.DB.Has(ctx, "SELECT 1 FROM teams WHERE id=? AND org_id=?", v.ID, r.OwnerID)
		if !ok {
			return Invalid("Environment", "reviewers", "invalid", "There is no such reviewer.")
		}
	}
	a.Audit(ctx, 0, r.ID, "environment.update", map[string]any{"name": e.Name})
	e.RepoID, e.UpdatedAt = r.ID, db.Now()
	if e.ID == 0 {
		e.CreatedAt = db.Now()
		return db.Insert(ctx, a.DB, e)
	}
	return db.Save(ctx, a.DB, e)
}

// DeleteEnvironment removes an environment with its secrets.
func (a *Service) DeleteEnvironment(ctx context.Context, r *Repo, e *Environment) error {
	if err := a.Need(ctx, r, Admin, "environments"); err != nil {
		return err
	}
	a.DB.Exec(ctx, "DELETE FROM secrets WHERE environment_id=?", e.ID)
	a.Audit(ctx, 0, r.ID, "environment.delete", map[string]any{"name": e.Name})
	_, err := a.DB.Exec(ctx, "DELETE FROM environments WHERE id=?", e.ID)
	return err
}

// MayDeploy reports whether an environment takes deployments from a ref.
func (a *Service) MayDeploy(ctx context.Context, r *Repo, e *Environment, ref string) bool {
	p := e.Policy.V
	if p == nil {
		return true
	}
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	tag, isTag := strings.CutPrefix(ref, "refs/tags/")
	if p.Protected {
		return isBranch && a.Protected(ctx, r, branch)
	}
	return slices.ContainsFunc(p.Rules, func(d DeployRef) bool {
		return isBranch && d.Type != "tag" && glob.Match(d.Name, branch) || isTag && d.Type == "tag" && glob.Match(d.Name, tag)
	})
}

// CreateDeployment records that a commit is to be deployed.
func (a *Service) CreateDeployment(ctx context.Context, r *Repo, d *Deployment) error {
	if err := a.Need(ctx, r, Write, "deployments"); err != nil {
		return err
	}
	id, err := a.Resolve(ctx, r, d.Ref)
	if err != nil {
		return Bad(422, "No ref found for: %s", d.Ref)
	}
	if d.Environment == "" {
		d.Environment = "production"
	}
	if d.Task == "" {
		d.Task = "deploy"
	}
	if d.Payload == "" {
		d.Payload = "{}"
	}
	d.RepoID, d.CommitID, d.CreatorID, d.CreatedAt, d.UpdatedAt = r.ID, id, a.actor(ctx).ID, db.Now(), db.Now()
	if _, err := a.EnsureEnvironment(ctx, r.ID, d.Environment); err != nil {
		return err
	}
	if err := db.Insert(ctx, a.DB, d); err != nil {
		return err
	}
	a.Emit(ctx, &Event{Name: "deployment", Action: "created", Repo: r, Deployment: d, Sender: a.actor(ctx)})
	return nil
}

// DeployStates lists the states of a deployment.
var DeployStates = []string{"error", "failure", "inactive", "in_progress", "queued", "pending", "success", "waiting"}

// AddDeploymentStatus says how a deployment is going. A success retires older
// deployments of the same environment.
func (a *Service) AddDeploymentStatus(ctx context.Context, r *Repo, d *Deployment, s *DeploymentStatus, inactive bool) error {
	if err := a.Need(ctx, r, Write, "deployments"); err != nil {
		return err
	}
	if !slices.Contains(DeployStates, s.State) {
		return Invalid("DeploymentStatus", "state", "invalid", "state must be one of %s", strings.Join(DeployStates, ", "))
	}
	if s.Environment == "" {
		s.Environment = d.Environment
	}
	who := a.actor(ctx)
	s.DeploymentID, s.CreatorID, s.CreatedAt, s.UpdatedAt = d.ID, who.ID, db.Now(), db.Now()
	if err := db.Insert(ctx, a.DB, s); err != nil {
		return err
	}
	d.UpdatedAt = db.Now()
	db.Save(ctx, a.DB, d, "updated_at")
	if s.State == "success" && inactive && !d.Transient {
		old, _ := db.Many[Deployment](ctx, a.DB, "WHERE t.repo_id=? AND t.environment=? AND t.id<? AND t.transient=0 ORDER BY t.id DESC LIMIT 20", r.ID, d.Environment, d.ID)
		for _, o := range old {
			if l, err := a.LastDeploymentStatus(ctx, o.ID); err == nil && l.State == "success" {
				db.Insert(ctx, a.DB, &DeploymentStatus{DeploymentID: o.ID, State: "inactive", Environment: o.Environment, CreatorID: who.ID, CreatedAt: db.Now(), UpdatedAt: db.Now()})
			}
		}
	}
	a.Emit(ctx, &Event{Name: "deployment_status", Action: "created", Repo: r, Deployment: d, DeployStatus: s, Sender: who})
	return nil
}

// DeploymentStatuses lists what was said about a deployment, newest first.
func (a *Service) DeploymentStatuses(ctx context.Context, id int64) ([]*DeploymentStatus, error) {
	return db.Many[DeploymentStatus](ctx, a.DB, "WHERE t.deployment_id=? ORDER BY t.id DESC", id)
}

// LastDeploymentStatus gives the state that a deployment is in.
func (a *Service) LastDeploymentStatus(ctx context.Context, id int64) (*DeploymentStatus, error) {
	return db.One[DeploymentStatus](ctx, a.DB, "WHERE t.deployment_id=? ORDER BY t.id DESC", id)
}
