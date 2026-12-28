package core

import (
	"encoding/json"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

type (
	// Strings is a list stored as JSON.
	Strings = db.J[[]string]
	// Ints is a list of IDs stored as JSON.
	Ints = db.J[[]int64]
	// Data is free-form JSON.
	Data = db.J[map[string]any]
	// Perms maps a permission name to none, read, write or admin.
	Perms = db.J[map[string]string]
)

// Kinds of account.
const (
	KindUser = "user"
	KindOrg  = "org"
	KindBot  = "bot"
)

// User is a person, an organisation or a bot. They share one name space.
type User struct {
	ID          int64      `db:"id"`
	Login       string     `db:"login"`
	Lower       string     `db:"lower_login"`
	Kind        string     `db:"kind"`
	Name        string     `db:"name"`
	Email       string     `db:"email"`
	Bio         string     `db:"bio"`
	Company     string     `db:"company"`
	Location    string     `db:"location"`
	Website     string     `db:"website"`
	Pronouns    string     `db:"pronouns"`
	Avatar      string     `db:"avatar"`
	Password    string     `db:"password"`
	Admin       bool       `db:"admin"`
	Status      string     `db:"status"` // active, pending, suspended
	TOTP        string     `db:"totp"`
	Recovery    Strings    `db:"recovery"`
	EmailPublic bool       `db:"email_public"`
	Host        string     `db:"host"`
	ActorURL    string     `db:"actor_url"`
	ActorKey    string     `db:"actor_key"`
	PrivateKey  string     `db:"private_key"`
	Prefs       db.J[Pref] `db:"prefs"`
	CreatedAt   int64      `db:"created_at"`
	UpdatedAt   int64      `db:"updated_at"`
	SeenAt      int64      `db:"seen_at"`
}

// Pref holds settings of a person or an organisation.
type Pref struct {
	Theme            string   `json:"theme,omitempty"`
	TabSize          int      `json:"tab_size,omitempty"`
	MailOwn          bool     `json:"mail_own,omitempty"`
	NoMail           bool     `json:"no_mail,omitempty"`
	RunsNoInbox      bool     `json:"runs_no_inbox,omitempty"` // about workflow runs
	RunsNoMail       bool     `json:"runs_no_mail,omitempty"`
	RunsAll          bool     `json:"runs_all,omitempty"` // not only those that fail
	KeepEmailPrivate bool     `json:"keep_email_private,omitempty"`
	VigilantMode     bool     `json:"vigilant_mode,omitempty"`
	DiffSplit        bool     `json:"diff_split,omitempty"`
	Pinned           []int64  `json:"pinned,omitempty"`
	Social           []string `json:"social,omitempty"`

	// Organisation settings.
	DefaultPermission string `json:"default_permission,omitempty"` // none, read, write, admin
	MembersCreate     *bool  `json:"members_create,omitempty"`
	MembersPublic     *bool  `json:"members_create_public,omitempty"`
	MembersFork       bool   `json:"members_fork_private,omitempty"`
	RequireTwoFactor  bool   `json:"require_two_factor,omitempty"`
	SignoffRequired   bool   `json:"signoff_required,omitempty"`
	WorkflowWrite     bool   `json:"workflow_write,omitempty"`
}

func (User) Table() string { return "users" }

// IsOrg reports whether the account is an organisation.
func (u *User) IsOrg() bool { return u.Kind == KindOrg }

// Remote reports whether the account lives on another instance.
func (u *User) Remote() bool { return u.Host != "" }

// Agent reports whether this is the account that an outside coding agent
// writes with. Apps can't have a name that starts like that.
func (u *User) Agent() bool { return u.Kind == KindBot && strings.HasPrefix(u.Lower, "ai-") }

// Display is the full name, or the login without one.
func (u *User) Display() string {
	if u.Name != "" {
		return u.Name
	}
	return u.Login
}

// Email is an address of a user.
type Email struct {
	ID       int64  `db:"id"`
	UserID   int64  `db:"user_id"`
	Email    string `db:"email"`
	Lower    string `db:"lower_email"`
	Verified bool   `db:"verified"`
	Main     bool   `db:"main"`
	Token    string `db:"token"`   // hash of the code in the last link
	SentAt   int64  `db:"sent_at"` // when that went out
}

func (Email) Table() string { return "emails" }

// Session is a signed-in browser.
type Session struct {
	ID        int64  `db:"id"`
	Hash      string `db:"hash"`
	UserID    int64  `db:"user_id"`
	CSRF      string `db:"csrf"`
	Agent     string `db:"agent"`
	IP        string `db:"ip"`
	SudoAt    int64  `db:"sudo_at"`
	CreatedAt int64  `db:"created_at"`
	SeenAt    int64  `db:"seen_at"`
	ExpiresAt int64  `db:"expires_at"`
}

func (Session) Table() string { return "sessions" }

// Kinds of token.
const (
	TokenPersonal = "personal"     // scopes, like a classic token
	TokenFine     = "fine"         // permissions on chosen repositories
	TokenOAuth    = "oauth"        // made for an OAuth app
	TokenAppUser  = "app_user"     // an installable app acting for a person
	TokenInstall  = "installation" // an installable app acting as itself
	TokenJob      = "job"          // a CI job
	TokenRefresh  = "refresh"
	TokenDeploy   = "deploy" // a deploy key, never stored
)

// Token is an API credential. Only its hash is stored.
type Token struct {
	ID             int64   `db:"id"`
	Hash           string  `db:"hash"`
	LastEight      string  `db:"last_eight"`
	UserID         int64   `db:"user_id"`
	Kind           string  `db:"kind"`
	Name           string  `db:"name"`
	Scopes         Strings `db:"scopes"`
	Permissions    Perms   `db:"permissions"`
	Repos          Ints    `db:"repos"` // null is all that the owner has
	AppID          int64   `db:"app_id"`
	InstallationID int64   `db:"installation_id"`
	OwnerID        int64   `db:"owner_id"`
	JobID          int64   `db:"job_id"`
	RefreshHash    string  `db:"refresh_hash"`
	CreatedAt      int64   `db:"created_at"`
	UsedAt         int64   `db:"used_at"`
	ExpiresAt      int64   `db:"expires_at"`
}

func (Token) Table() string { return "tokens" }

// SSHKey is a key for signing in, signing commits, or one repository.
type SSHKey struct {
	ID          int64  `db:"id"`
	UserID      int64  `db:"user_id"`
	RepoID      int64  `db:"repo_id"`
	Use         string `db:"use"` // auth, signing, deploy
	Title       string `db:"title"`
	KeyType     string `db:"key_type"`
	PublicKey   string `db:"public_key"`
	Fingerprint string `db:"fingerprint"`
	ReadOnly    bool   `db:"read_only"`
	AddedBy     int64  `db:"added_by"`
	CreatedAt   int64  `db:"created_at"`
	UsedAt      int64  `db:"used_at"`
}

func (SSHKey) Table() string { return "ssh_keys" }

// GPGKey is an OpenPGP key for signing commits.
type GPGKey struct {
	ID        int64   `db:"id"`
	UserID    int64   `db:"user_id"`
	Name      string  `db:"name"`
	KeyID     string  `db:"key_id"`
	Subkeys   Strings `db:"subkeys"`
	Emails    Strings `db:"emails"`
	Armored   string  `db:"armored"`
	CreatedAt int64   `db:"created_at"`
	ExpiresAt int64   `db:"expires_at"`
}

func (GPGKey) Table() string { return "gpg_keys" }

// Passkey is a WebAuthn credential.
type Passkey struct {
	ID           int64  `db:"id"`
	UserID       int64  `db:"user_id"`
	Name         string `db:"name"`
	CredentialID string `db:"credential_id"`
	Credential   string `db:"credential"`
	CreatedAt    int64  `db:"created_at"`
	UsedAt       int64  `db:"used_at"`
}

func (Passkey) Table() string { return "passkeys" }

// Identity links a user to an outside login provider.
type Identity struct {
	ID        int64  `db:"id"`
	UserID    int64  `db:"user_id"`
	Provider  string `db:"provider"`
	Subject   string `db:"subject"`
	CreatedAt int64  `db:"created_at"`
}

func (Identity) Table() string { return "identities" }

// OrgMember is a person in an organisation.
type OrgMember struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	Role      string `db:"role"`  // admin or member
	State     string `db:"state"` // active or pending
	Public    bool   `db:"public"`
	InvitedBy int64  `db:"invited_by"`
	CreatedAt int64  `db:"created_at"`
}

func (OrgMember) Table() string { return "org_members" }

// Team is a group inside an organisation.
type Team struct {
	ID          int64  `db:"id"`
	OrgID       int64  `db:"org_id"`
	ParentID    int64  `db:"parent_id"`
	Name        string `db:"name"`
	Slug        string `db:"slug"`
	Description string `db:"description"`
	Privacy     string `db:"privacy"`    // closed (visible) or secret
	Permission  string `db:"permission"` // default for added repositories
	Notify      bool   `db:"notify"`
	CreatedAt   int64  `db:"created_at"`
	UpdatedAt   int64  `db:"updated_at"`
}

func (Team) Table() string { return "teams" }

// Repo is a repository.
type Repo struct {
	ID         int64                  `db:"id"`
	OwnerID    int64                  `db:"owner_id"`
	Name       string                 `db:"name"`
	Lower      string                 `db:"lower_name"`
	Desc       string                 `db:"description"`
	Homepage   string                 `db:"homepage"`
	Visibility string                 `db:"visibility"` // public, internal, private
	ForkOf     int64                  `db:"fork_of"`
	SourceID   int64                  `db:"source_id"`
	Template   bool                   `db:"template"`
	TemplateID int64                  `db:"template_id"`
	Archived   bool                   `db:"archived"`
	Disabled   bool                   `db:"disabled"`
	Branch     string                 `db:"branch"`
	Format     oid.Format             `db:"format"`
	Dir        string                 `db:"dir"`
	Settings   db.J[RepoSettings]     `db:"settings"`
	Topics     Strings                `db:"topics"`
	Languages  db.J[map[string]int64] `db:"languages"`
	Language   string                 `db:"language"`
	License    string                 `db:"license"`
	Properties Data                   `db:"properties"`
	Mirror     db.J[*Mirror]          `db:"mirror"`
	Size       int64                  `db:"size"`
	Stars      int64                  `db:"stars"`
	Forks      int64                  `db:"forks"`
	Watchers   int64                  `db:"watchers"`
	OpenIssues int64                  `db:"open_issues"`
	OpenPulls  int64                  `db:"open_pulls"`
	NextNumber int64                  `db:"next_number"`
	PushedAt   int64                  `db:"pushed_at"`
	CreatedAt  int64                  `db:"created_at"`
	UpdatedAt  int64                  `db:"updated_at"`

	Owner *User `db:"-"`
}

func (Repo) Table() string { return "repos" }

// Full is owner/name.
func (r *Repo) Full() string {
	if r.Owner == nil {
		return r.Name
	}
	return r.Owner.Login + "/" + r.Name
}

// Private reports whether outsiders can't see it.
func (r *Repo) Private() bool { return r.Visibility != "public" }

// RepoSettings are the switches of one repository.
type RepoSettings struct {
	NoIssues      bool `json:"no_issues,omitempty"`
	NoPulls       bool `json:"no_pulls,omitempty"`
	NoProjects    bool `json:"no_projects,omitempty"`
	NoWiki        bool `json:"no_wiki,omitempty"`
	Discussions   bool `json:"discussions,omitempty"`
	NoCI          bool `json:"no_ci,omitempty"`
	NoReleases    bool `json:"no_releases,omitempty"`
	NoPackages    bool `json:"no_packages,omitempty"`
	WikiWriters   bool `json:"wiki_writers,omitempty"` // only collaborators edit the wiki
	NoFork        bool `json:"no_fork,omitempty"`
	PullsByWrite  bool `json:"pulls_by_collaborators,omitempty"`
	ImmutableTags bool `json:"immutable_releases,omitempty"`

	NoMergeCommit bool   `json:"no_merge_commit,omitempty"`
	NoSquash      bool   `json:"no_squash,omitempty"`
	NoRebase      bool   `json:"no_rebase,omitempty"`
	AutoMerge     bool   `json:"auto_merge,omitempty"`
	DeleteBranch  bool   `json:"delete_branch,omitempty"`
	UpdateBranch  bool   `json:"update_branch,omitempty"`
	SquashTitle   string `json:"squash_title,omitempty"`   // PR_TITLE or COMMIT_OR_PR_TITLE
	SquashMessage string `json:"squash_message,omitempty"` // PR_BODY, COMMIT_MESSAGES, BLANK
	MergeTitle    string `json:"merge_title,omitempty"`    // PR_TITLE or MERGE_MESSAGE
	MergeMessage  string `json:"merge_message,omitempty"`  // PR_BODY, PR_TITLE, BLANK
	Signoff       bool   `json:"signoff,omitempty"`

	SecretScanning *bool `json:"secret_scanning,omitempty"`
	PushProtection *bool `json:"push_protection,omitempty"`
	DepAlerts      *bool `json:"dependency_alerts,omitempty"`
	PrivateReports bool  `json:"private_reports,omitempty"`

	Interaction      string `json:"interaction,omitempty"` // existing_users, contributors_only, collaborators_only
	InteractionUntil int64  `json:"interaction_until,omitempty"`

	WorkflowWrite  bool   `json:"workflow_write,omitempty"`  // default token permission
	WorkflowReview bool   `json:"workflow_review,omitempty"` // the token may approve pull requests
	ForkApproval   string `json:"fork_approval,omitempty"`
	AllowedActions string `json:"allowed_actions,omitempty"` // all, local_only, selected

	Agent *AgentUse `json:"agent,omitempty"` // nil unless somebody asked for it
}

// AgentUse says what a coding agent may be asked to do in a repository.
type AgentUse struct {
	ID        string `json:"id"`
	Reviews   string `json:"reviews,omitempty"`   // "" for never, asked, opened or pushed
	Strangers bool   `json:"strangers,omitempty"` // also by itself for pull requests of people who can't write
	Issues    bool   `json:"issues,omitempty"`    // may be asked to sort an issue
	Jobs      bool   `json:"jobs,omitempty"`      // may be asked why a job failed
}

// AgentRun is one time that an agent was asked something.
type AgentRun struct {
	ID        int64           `db:"id"`
	RepoID    int64           `db:"repo_id"`
	Kind      string          `db:"kind"` // review, issue or job
	Agent     string          `db:"agent"`
	IssueID   int64           `db:"issue_id"` // or the pull request
	JobID     int64           `db:"job_id"`
	HeadID    string          `db:"head_id"`
	UserID    int64           `db:"user_id"` // who asked, 0 when the settings did
	Status    string          `db:"status"`  // waiting, running, done, failed or stopped
	Message   string          `db:"message"` // why it failed
	Result    db.J[AgentFind] `db:"result"`
	ReviewID  int64           `db:"review_id"`
	CreatedAt int64           `db:"created_at"`
	StartedAt int64           `db:"started_at"`
	DoneAt    int64           `db:"done_at"`
}

// Table names the table.
func (AgentRun) Table() string { return "agent_runs" }

// AgentFind is what an agent said about an issue or a job.
type AgentFind struct {
	Text       string   `json:"text,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	Duplicates []int64  `json:"duplicates,omitempty"` // numbers
}

// Mirror says where a repository is copied from or to.
type Mirror struct {
	URL       string `json:"url"`
	Push      bool   `json:"push,omitempty"`
	Secret    string `json:"secret,omitempty"` // sealed credentials
	Minutes   int    `json:"minutes"`
	NextAt    int64  `json:"next_at"`
	LastAt    int64  `json:"last_at"`
	LastError string `json:"last_error,omitempty"`
}

// RepoInvite asks a person to collaborate.
type RepoInvite struct {
	ID         int64  `db:"id"`
	RepoID     int64  `db:"repo_id"`
	UserID     int64  `db:"user_id"`
	InviterID  int64  `db:"inviter_id"`
	Permission string `db:"permission"`
	CreatedAt  int64  `db:"created_at"`
}

func (RepoInvite) Table() string { return "repo_invites" }

// Label marks issues, pull requests and discussions.
type Label struct {
	ID       int64  `db:"id"`
	RepoID   int64  `db:"repo_id"`
	Name     string `db:"name"`
	Lower    string `db:"lower_name"`
	Color    string `db:"color"`
	Desc     string `db:"description"`
	Standard bool   `db:"standard"`
}

func (Label) Table() string { return "labels" }

// Milestone groups issues towards a date.
type Milestone struct {
	ID           int64  `db:"id"`
	RepoID       int64  `db:"repo_id"`
	Number       int64  `db:"number"`
	Title        string `db:"title"`
	Desc         string `db:"description"`
	State        string `db:"state"`
	CreatorID    int64  `db:"creator_id"`
	DueOn        int64  `db:"due_on"`
	OpenIssues   int64  `db:"open_issues"`
	ClosedIssues int64  `db:"closed_issues"`
	CreatedAt    int64  `db:"created_at"`
	UpdatedAt    int64  `db:"updated_at"`
	ClosedAt     int64  `db:"closed_at"`
}

func (Milestone) Table() string { return "milestones" }

// Percent is the finished share.
func (m *Milestone) Percent() int64 {
	if t := m.OpenIssues + m.ClosedIssues; t > 0 {
		return m.ClosedIssues * 100 / t
	}
	return 0
}

// Issue is an issue, or the conversation half of a pull request.
type Issue struct {
	ID          int64  `db:"id"`
	RepoID      int64  `db:"repo_id"`
	Number      int64  `db:"number"`
	IsPull      bool   `db:"pull"`
	Title       string `db:"title"`
	Body        string `db:"body"`
	AuthorID    int64  `db:"author_id"`
	State       string `db:"state"`  // open or closed
	Reason      string `db:"reason"` // completed, not_planned, duplicate, reopened
	Locked      bool   `db:"locked"`
	LockReason  string `db:"lock_reason"`
	MilestoneID int64  `db:"milestone_id"`
	TypeID      int64  `db:"type_id"`
	Comments    int64  `db:"comments"`
	ParentID    int64  `db:"parent_id"`
	Position    int64  `db:"position"`
	Pinned      bool   `db:"pinned"`
	AppID       int64  `db:"app_id"`
	ClosedBy    int64  `db:"closed_by"`
	RemoteURL   string `db:"remote_url"`
	EditedAt    int64  `db:"edited_at"`
	CreatedAt   int64  `db:"created_at"`
	UpdatedAt   int64  `db:"updated_at"`
	ClosedAt    int64  `db:"closed_at"`
}

func (Issue) Table() string { return "issues" }

// Open reports the state.
func (i *Issue) Open() bool { return i.State == "open" }

// IssueType is a kind of issue, set by the owner.
type IssueType struct {
	ID        int64  `db:"id"`
	OwnerID   int64  `db:"owner_id"`
	Name      string `db:"name"`
	Desc      string `db:"description"`
	Color     string `db:"color"`
	Enabled   bool   `db:"enabled"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (IssueType) Table() string { return "issue_types" }

// Option is a choice of a field.
type Option struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
	Desc  string `json:"description"`

	StartDate string `json:"start_date,omitempty"` // iterations
	Duration  int    `json:"duration,omitempty"`
}

// IssueField is a typed field that the owner adds to issues.
type IssueField struct {
	ID         int64          `db:"id"`
	OwnerID    int64          `db:"owner_id"`
	Name       string         `db:"name"`
	Desc       string         `db:"description"`
	DataType   string         `db:"data_type"` // text, number, date, single_select
	Options    db.J[[]Option] `db:"options"`
	Visibility string         `db:"visibility"`
	CreatedAt  int64          `db:"created_at"`
	UpdatedAt  int64          `db:"updated_at"`
}

func (IssueField) Table() string { return "issue_fields" }

// Kinds of comment.
const (
	OnIssue      = "issue"
	OnReview     = "review"
	OnCommit     = "commit"
	OnDiscussion = "discussion"
	OnSnippet    = "snippet"
	OnAdvisory   = "advisory"
)

// Comment is a comment anywhere.
type Comment struct {
	ID            int64  `db:"id"`
	Kind          string `db:"kind"`
	RepoID        int64  `db:"repo_id"`
	SubjectID     int64  `db:"subject_id"` // issue, discussion, snippet; 0 for commits
	AuthorID      int64  `db:"author_id"`
	Body          string `db:"body"`
	ReviewID      int64  `db:"review_id"`
	ThreadID      int64  `db:"thread_id"`
	ReplyTo       int64  `db:"reply_to"`
	CommitID      string `db:"commit_id"`
	OrigCommitID  string `db:"original_commit_id"`
	Path          string `db:"path"`
	Side          string `db:"side"` // LEFT or RIGHT
	Line          int64  `db:"line"` // 0 when outdated
	StartLine     int64  `db:"start_line"`
	StartSide     string `db:"start_side"`
	OrigLine      int64  `db:"original_line"`
	OrigStartLine int64  `db:"original_start_line"`
	Hunk          string `db:"hunk"`
	SubjectType   string `db:"subject_type"` // line or file
	Pending       bool   `db:"pending"`
	Hidden        string `db:"hidden"` // reason, or empty
	Pinned        bool   `db:"pinned"`
	Answer        bool   `db:"answer"`
	AppID         int64  `db:"app_id"`
	RemoteURL     string `db:"remote_url"`
	EditedAt      int64  `db:"edited_at"`
	CreatedAt     int64  `db:"created_at"`
	UpdatedAt     int64  `db:"updated_at"`
}

func (Comment) Table() string { return "comments" }

// Reaction is an emoji on something.
type Reaction struct {
	ID        int64  `db:"id"`
	Kind      string `db:"kind"`
	SubjectID int64  `db:"subject_id"`
	UserID    int64  `db:"user_id"`
	Content   string `db:"content"`
	CreatedAt int64  `db:"created_at"`
}

func (Reaction) Table() string { return "reactions" }

// ReactionNames are the accepted reactions, in display order.
var ReactionNames = []string{"+1", "-1", "laugh", "hooray", "confused", "heart", "rocket", "eyes"}

// IssueEvent is an entry in the timeline.
type IssueEvent struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	IssueID   int64  `db:"issue_id"`
	ActorID   int64  `db:"actor_id"`
	Event     string `db:"event"`
	CommitID  string `db:"commit_id"`
	Data      Data   `db:"data"`
	CreatedAt int64  `db:"created_at"`
}

func (IssueEvent) Table() string { return "issue_events" }

// Str reads a string from the event's data.
func (e *IssueEvent) Str(k string) string { s, _ := e.Data.V[k].(string); return s }

// Num reads a number from the event's data.
func (e *IssueEvent) Num(k string) int64 { return num(e.Data.V[k]) }

func num(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	}
	return 0
}

// Edit is an older text of something.
type Edit struct {
	ID        int64  `db:"id"`
	Kind      string `db:"kind"`
	SubjectID int64  `db:"subject_id"`
	EditorID  int64  `db:"editor_id"`
	Before    string `db:"before"`
	CreatedAt int64  `db:"created_at"`
}

func (Edit) Table() string { return "edits" }

// Pull is the code half of a pull request.
type Pull struct {
	ID          int64            `db:"id"`
	IssueID     int64            `db:"issue_id"`
	RepoID      int64            `db:"repo_id"`
	HeadRepoID  int64            `db:"head_repo_id"`
	HeadOwnerID int64            `db:"head_owner_id"`
	HeadRef     string           `db:"head_ref"`
	HeadID      string           `db:"head_id"`
	BaseRef     string           `db:"base_ref"`
	BaseID      string           `db:"base_id"`
	MergeBase   string           `db:"merge_base"`
	HeadURL     string           `db:"head_url"` // repository on another instance
	Draft       bool             `db:"draft"`
	MergedAt    int64            `db:"merged_at"`
	MergedBy    int64            `db:"merged_by"`
	MergeID     string           `db:"merge_id"`
	MergeMethod string           `db:"merge_method"`
	TestID      string           `db:"test_id"`
	Mergeable   string           `db:"mergeable"` // unknown, clean, conflict
	Conflicts   Strings          `db:"conflicts"`
	MaintEdit   bool             `db:"maintainer_edit"`
	AutoMerge   db.J[*AutoMerge] `db:"auto_merge"`
	Additions   int64            `db:"additions"`
	Deletions   int64            `db:"deletions"`
	Files       int64            `db:"files"`
	Commits     int64            `db:"commits"`
	StackID     int64            `db:"stack_id"`
	StackPos    int64            `db:"stack_pos"`
	QueuedAt    int64            `db:"queued_at"`
	HeadDeleted bool             `db:"head_deleted"`

	Issue *Issue `db:"-"`
}

func (Pull) Table() string { return "pulls" }

// Merged reports whether it was merged.
func (p *Pull) Merged() bool { return p.MergedAt > 0 }

// AutoMerge is a merge that waits for the rules to be met.
type AutoMerge struct {
	By      int64  `json:"by"`
	Method  string `json:"method"`
	Title   string `json:"title"`
	Message string `json:"message"`
	At      int64  `json:"at"`
}

// PullVersion is one push to a pull request.
type PullVersion struct {
	ID        int64  `db:"id"`
	PullID    int64  `db:"pull_id"`
	Number    int64  `db:"number"`
	HeadID    string `db:"head_id"`
	BaseID    string `db:"base_id"`
	Forced    bool   `db:"forced"`
	PusherID  int64  `db:"pusher_id"`
	CreatedAt int64  `db:"created_at"`
}

func (PullVersion) Table() string { return "pull_versions" }

// Stack is an ordered set of pull requests, each on top of the one before.
type Stack struct {
	ID        int64 `db:"id"`
	RepoID    int64 `db:"repo_id"`
	Number    int64 `db:"number"`
	CreatorID int64 `db:"creator_id"`
	CreatedAt int64 `db:"created_at"`
	UpdatedAt int64 `db:"updated_at"`
}

func (Stack) Table() string { return "stacks" }

// Review is a review of a pull request.
type Review struct {
	ID          int64  `db:"id"`
	RepoID      int64  `db:"repo_id"`
	IssueID     int64  `db:"issue_id"`
	AuthorID    int64  `db:"author_id"`
	State       string `db:"state"` // PENDING, COMMENTED, APPROVED, CHANGES_REQUESTED, DISMISSED
	Body        string `db:"body"`
	CommitID    string `db:"commit_id"`
	DismissedBy int64  `db:"dismissed_by"`
	DismissMsg  string `db:"dismiss_message"`
	RemoteURL   string `db:"remote_url"`
	CreatedAt   int64  `db:"created_at"`
	SubmittedAt int64  `db:"submitted_at"`
	UpdatedAt   int64  `db:"updated_at"`
}

func (Review) Table() string { return "reviews" }

// Thread is a conversation on a line of a diff.
type Thread struct {
	ID         int64  `db:"id"`
	RepoID     int64  `db:"repo_id"`
	IssueID    int64  `db:"issue_id"`
	Path       string `db:"path"`
	ResolvedBy int64  `db:"resolved_by"`
	Outdated   bool   `db:"outdated"`
	CreatedAt  int64  `db:"created_at"`
}

func (Thread) Table() string { return "threads" }

// ReviewRequest asks a person or a team for a review.
type ReviewRequest struct {
	IssueID   int64 `db:"issue_id"`
	UserID    int64 `db:"user_id"`
	TeamID    int64 `db:"team_id"`
	Owner     bool  `db:"owner"` // asked as a code owner
	CreatedAt int64 `db:"created_at"`
}

func (ReviewRequest) Table() string { return "review_requests" }

// Ruleset protects branches, tags or pushes.
type Ruleset struct {
	ID          int64          `db:"id"`
	OwnerID     int64          `db:"owner_id"`
	RepoID      int64          `db:"repo_id"`
	Name        string         `db:"name"`
	Target      string         `db:"target"`      // branch, tag, push
	Enforcement string         `db:"enforcement"` // active, evaluate, disabled
	Classic     bool           `db:"classic"`     // made through the branch protection API
	Bypass      db.J[[]Bypass] `db:"bypass"`
	Conditions  db.J[Cond]     `db:"conditions"`
	Rules       db.J[[]Rule]   `db:"rules"`
	CreatedAt   int64          `db:"created_at"`
	UpdatedAt   int64          `db:"updated_at"`
}

func (Ruleset) Table() string { return "rulesets" }

// Bypass lets someone past a ruleset.
type Bypass struct {
	ActorID   int64  `json:"actor_id"`
	ActorType string `json:"actor_type"`  // RepositoryRole, Team, Integration, OrganizationAdmin, DeployKey, User
	Mode      string `json:"bypass_mode"` // always, pull_request
}

// Cond picks what a ruleset covers.
type Cond struct {
	RefName  *CondNames `json:"ref_name,omitempty"`
	RepoName *CondNames `json:"repository_name,omitempty"`
	RepoID   *struct {
		IDs []int64 `json:"repository_ids"`
	} `json:"repository_id,omitempty"`
}

// CondNames is a list of patterns.
type CondNames struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
	Protect bool     `json:"protected,omitempty"`
}

// Rule is one rule with its settings.
type Rule struct {
	Type   string         `json:"type"`
	Params map[string]any `json:"parameters,omitempty"`
}

// Status is a commit status from outside.
type Status struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	CommitID  string `db:"commit_id"`
	State     string `db:"state"` // error, failure, pending, success
	Context   string `db:"context"`
	Desc      string `db:"description"`
	TargetURL string `db:"target_url"`
	CreatorID int64  `db:"creator_id"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (Status) Table() string { return "statuses" }

// CheckSuite groups the check runs of one app on one commit.
type CheckSuite struct {
	ID         int64  `db:"id"`
	RepoID     int64  `db:"repo_id"`
	HeadBranch string `db:"head_branch"`
	HeadID     string `db:"head_id"`
	Before     string `db:"before"`
	Status     string `db:"status"`
	Conclusion string `db:"conclusion"`
	App        string `db:"app"`
	AppID      int64  `db:"app_id"`
	RunID      int64  `db:"run_id"`
	CreatedAt  int64  `db:"created_at"`
	UpdatedAt  int64  `db:"updated_at"`
}

func (CheckSuite) Table() string { return "check_suites" }

// Annotation is a note on a line, made by a check.
type Annotation struct {
	Path      string `json:"path"`
	StartLine int64  `json:"start_line"`
	EndLine   int64  `json:"end_line"`
	StartCol  int64  `json:"start_column,omitempty"`
	EndCol    int64  `json:"end_column,omitempty"`
	Level     string `json:"annotation_level"` // notice, warning, failure
	Message   string `json:"message"`
	Title     string `json:"title,omitempty"`
	Raw       string `json:"raw_details,omitempty"`
}

// CheckRun is one check.
type CheckRun struct {
	ID          int64              `db:"id"`
	SuiteID     int64              `db:"suite_id"`
	RepoID      int64              `db:"repo_id"`
	HeadID      string             `db:"head_id"`
	Name        string             `db:"name"`
	Status      string             `db:"status"` // queued, in_progress, completed, waiting, pending
	Conclusion  string             `db:"conclusion"`
	ExternalID  string             `db:"external_id"`
	DetailsURL  string             `db:"details_url"`
	Title       string             `db:"title"`
	Summary     string             `db:"summary"`
	Text        string             `db:"body"`
	Annotations db.J[[]Annotation] `db:"annotations"`
	Actions     Data               `db:"actions"`
	App         string             `db:"app"`
	AppID       int64              `db:"app_id"`
	JobID       int64              `db:"job_id"`
	StartedAt   int64              `db:"started_at"`
	CompletedAt int64              `db:"completed_at"`
	CreatedAt   int64              `db:"created_at"`
}

func (CheckRun) Table() string { return "check_runs" }

// Release is a published version.
type Release struct {
	ID           int64  `db:"id"`
	RepoID       int64  `db:"repo_id"`
	Tag          string `db:"tag"`
	Target       string `db:"target"`
	Name         string `db:"name"`
	Body         string `db:"body"`
	Draft        bool   `db:"draft"`
	Prerelease   bool   `db:"prerelease"`
	Latest       string `db:"latest"` // true, false or legacy (by date)
	Immutable    bool   `db:"immutable"`
	AuthorID     int64  `db:"author_id"`
	DiscussionID int64  `db:"discussion_id"`
	CreatedAt    int64  `db:"created_at"`
	PublishedAt  int64  `db:"published_at"`
	UpdatedAt    int64  `db:"updated_at"`
}

func (Release) Table() string { return "releases" }

// Asset is a file of a release.
type Asset struct {
	ID          int64  `db:"id"`
	RepoID      int64  `db:"repo_id"`
	ReleaseID   int64  `db:"release_id"`
	Name        string `db:"name"`
	Label       string `db:"label"`
	ContentType string `db:"content_type"`
	Size        int64  `db:"size"`
	Digest      string `db:"digest"`
	Blob        string `db:"blob"`
	Downloads   int64  `db:"downloads"`
	UploaderID  int64  `db:"uploader_id"`
	CreatedAt   int64  `db:"created_at"`
	UpdatedAt   int64  `db:"updated_at"`
}

func (Asset) Table() string { return "assets" }

// Upload is a file dropped into a comment.
type Upload struct {
	ID          int64  `db:"id"`
	Token       string `db:"token"`
	UserID      int64  `db:"user_id"`
	RepoID      int64  `db:"repo_id"`
	Name        string `db:"name"`
	ContentType string `db:"content_type"`
	Size        int64  `db:"size"`
	Blob        string `db:"blob"`
	CreatedAt   int64  `db:"created_at"`
}

func (Upload) Table() string { return "uploads" }

// Hook is a webhook.
type Hook struct {
	ID          int64   `db:"id"`
	RepoID      int64   `db:"repo_id"`
	OrgID       int64   `db:"org_id"`
	AppID       int64   `db:"app_id"`
	URL         string  `db:"url"`
	ContentType string  `db:"content_type"`
	Secret      string  `db:"secret"`
	Insecure    bool    `db:"insecure"`
	Events      Strings `db:"events"`
	Active      bool    `db:"active"`
	LastCode    int64   `db:"last_code"`
	LastMessage string  `db:"last_message"`
	CreatedAt   int64   `db:"created_at"`
	UpdatedAt   int64   `db:"updated_at"`
}

func (Hook) Table() string { return "hooks" }

// Delivery is one webhook request.
type Delivery struct {
	ID              int64  `db:"id"`
	HookID          int64  `db:"hook_id"`
	GUID            string `db:"guid"`
	Event           string `db:"event"`
	Action          string `db:"action"`
	Redelivery      bool   `db:"redelivery"`
	Status          string `db:"status"`
	Code            int64  `db:"code"`
	Duration        int64  `db:"duration"` // milliseconds
	URL             string `db:"url"`
	RequestHeaders  Data   `db:"request_headers"`
	Payload         string `db:"payload"`
	ResponseHeaders Data   `db:"response_headers"`
	Response        string `db:"response"`
	RepoID          int64  `db:"repo_id"`
	CreatedAt       int64  `db:"created_at"`
}

func (Delivery) Table() string { return "deliveries" }

// FeedEvent is an entry of the public activity feed.
type FeedEvent struct {
	ID        int64  `db:"id"`
	Kind      string `db:"kind"`
	ActorID   int64  `db:"actor_id"`
	RepoID    int64  `db:"repo_id"`
	OrgID     int64  `db:"org_id"`
	Public    bool   `db:"public"`
	Payload   Data   `db:"payload"`
	CreatedAt int64  `db:"created_at"`
}

func (FeedEvent) Table() string { return "events" }

// Activity is a change of a ref.
type Activity struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	ActorID   int64  `db:"actor_id"`
	Ref       string `db:"ref"`
	Before    string `db:"before"`
	After     string `db:"after"`
	Kind      string `db:"kind"` // push, force_push, branch_creation, branch_deletion, pr_merge, merge_queue_merge
	CreatedAt int64  `db:"created_at"`
}

func (Activity) Table() string { return "activity" }

// Notification is an inbox entry.
type Notification struct {
	ID        int64  `db:"id"`
	UserID    int64  `db:"user_id"`
	RepoID    int64  `db:"repo_id"`
	Kind      string `db:"kind"` // Issue, PullRequest, Discussion, Release, Commit, CheckSuite, ...
	SubjectID int64  `db:"subject_id"`
	Title     string `db:"title"`
	Reason    string `db:"reason"`
	Unread    bool   `db:"unread"`
	Done      bool   `db:"done"`
	Saved     bool   `db:"saved"`
	CommentID int64  `db:"comment_id"`
	ReadAt    int64  `db:"read_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (Notification) Table() string { return "notifications" }

// Category groups discussions.
type Category struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	Name      string `db:"name"`
	Slug      string `db:"slug"`
	Emoji     string `db:"emoji"`
	Desc      string `db:"description"`
	Format    string `db:"format"` // open, answer, announcement, poll
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (Category) Table() string { return "categories" }

// Discussion is a forum topic.
type Discussion struct {
	ID         int64       `db:"id"`
	RepoID     int64       `db:"repo_id"`
	Number     int64       `db:"number"`
	CategoryID int64       `db:"category_id"`
	Title      string      `db:"title"`
	Body       string      `db:"body"`
	AuthorID   int64       `db:"author_id"`
	State      string      `db:"state"`
	Reason     string      `db:"reason"`
	Locked     bool        `db:"locked"`
	LockReason string      `db:"lock_reason"`
	AnswerID   int64       `db:"answer_id"`
	AnsweredBy int64       `db:"answered_by"`
	AnsweredAt int64       `db:"answered_at"`
	Comments   int64       `db:"comments"`
	Votes      int64       `db:"votes"`
	Pinned     bool        `db:"pinned"`
	Poll       db.J[*Poll] `db:"poll"`
	EditedAt   int64       `db:"edited_at"`
	CreatedAt  int64       `db:"created_at"`
	UpdatedAt  int64       `db:"updated_at"`
	ClosedAt   int64       `db:"closed_at"`
}

func (Discussion) Table() string { return "discussions" }

// Poll is a question with choices.
type Poll struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// Project is a planning board that spans repositories.
type Project struct {
	ID        int64  `db:"id"`
	OwnerID   int64  `db:"owner_id"`
	Number    int64  `db:"number"`
	Title     string `db:"title"`
	Desc      string `db:"description"`
	Readme    string `db:"readme"`
	Public    bool   `db:"public"`
	Closed    bool   `db:"closed"`
	Template  bool   `db:"template"`
	CreatorID int64  `db:"creator_id"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
	ClosedAt  int64  `db:"closed_at"`
}

func (Project) Table() string { return "projects" }

// ProjectField is a column of a project.
type ProjectField struct {
	ID        int64          `db:"id"`
	ProjectID int64          `db:"project_id"`
	Name      string         `db:"name"`
	DataType  string         `db:"data_type"` // TITLE, ASSIGNEES, LABELS, ..., TEXT, NUMBER, DATE, SINGLE_SELECT, ITERATION
	Options   db.J[[]Option] `db:"options"`
	Position  int64          `db:"position"`
	CreatedAt int64          `db:"created_at"`
	UpdatedAt int64          `db:"updated_at"`
}

func (ProjectField) Table() string { return "project_fields" }

// ProjectItem is a row of a project.
type ProjectItem struct {
	ID        int64  `db:"id"`
	ProjectID int64  `db:"project_id"`
	Kind      string `db:"kind"` // ISSUE, PULL_REQUEST, DRAFT_ISSUE
	IssueID   int64  `db:"issue_id"`
	Title     string `db:"title"`
	Body      string `db:"body"`
	CreatorID int64  `db:"creator_id"`
	Archived  bool   `db:"archived"`
	Position  int64  `db:"position"`
	Data      Data   `db:"data"` // field ID to value
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (ProjectItem) Table() string { return "project_items" }

// ProjectView is a saved way to look at a project.
type ProjectView struct {
	ID        int64  `db:"id"`
	ProjectID int64  `db:"project_id"`
	Number    int64  `db:"number"`
	Name      string `db:"name"`
	Layout    string `db:"layout"` // table, board, roadmap
	Filter    string `db:"filter"`
	Data      Data   `db:"data"`
	CreatedAt int64  `db:"created_at"`
	UpdatedAt int64  `db:"updated_at"`
}

func (ProjectView) Table() string { return "project_views" }

// Snippet is a small repository of loose files.
type Snippet struct {
	ID        int64      `db:"id"`
	UID       string     `db:"uid"`
	OwnerID   int64      `db:"owner_id"`
	Desc      string     `db:"description"`
	Files     string     `db:"files"` // names, one on each line, for searching
	Public    bool       `db:"public"`
	Dir       string     `db:"dir"`
	Format    oid.Format `db:"format"`
	ForkOf    int64      `db:"fork_of"`
	Comments  int64      `db:"comments"`
	CreatedAt int64      `db:"created_at"`
	UpdatedAt int64      `db:"updated_at"`
}

func (Snippet) Table() string { return "snippets" }

// Kinds of app.
const (
	AppOAuth       = "oauth"
	AppInstallable = "installable"
)

// App is a program that acts through the API.
type App struct {
	ID          int64                   `db:"id"`
	Kind        string                  `db:"kind"`
	OwnerID     int64                   `db:"owner_id"`
	Name        string                  `db:"name"`
	Slug        string                  `db:"slug"`
	Desc        string                  `db:"description"`
	Website     string                  `db:"website"`
	Callbacks   Strings                 `db:"callbacks"`
	ClientID    string                  `db:"client_id"`
	SecretHash  string                  `db:"secret_hash"`
	SecretTail  string                  `db:"secret_tail"`
	PublicOnly  bool                    `db:"public_client"`
	DeviceFlow  bool                    `db:"device_flow"`
	Permissions Perms                   `db:"permissions"`
	Events      Strings                 `db:"events"`
	Public      bool                    `db:"public"`
	Keys        db.J[map[string]AppKey] `db:"keys"`
	BotID       int64                   `db:"bot_id"`
	HookID      int64                   `db:"hook_id"`
	Builtin     bool                    `db:"builtin"`
	CreatedAt   int64                   `db:"created_at"`
	UpdatedAt   int64                   `db:"updated_at"`
}

// AppKey is a public key that checks an app's signed requests.
type AppKey struct {
	PEM string `json:"pem"`
	At  int64  `json:"at"`
}

func (App) Table() string { return "apps" }

// Grant records that a person let an OAuth app in.
type Grant struct {
	ID        int64   `db:"id"`
	AppID     int64   `db:"app_id"`
	UserID    int64   `db:"user_id"`
	Scopes    Strings `db:"scopes"`
	CreatedAt int64   `db:"created_at"`
	UpdatedAt int64   `db:"updated_at"`
}

func (Grant) Table() string { return "grants" }

// Installation is an installable app on an account.
type Installation struct {
	ID          int64   `db:"id"`
	AppID       int64   `db:"app_id"`
	OwnerID     int64   `db:"owner_id"`
	AllRepos    bool    `db:"all_repos"`
	Permissions Perms   `db:"permissions"`
	Events      Strings `db:"events"`
	SuspendedAt int64   `db:"suspended_at"`
	SuspendedBy int64   `db:"suspended_by"`
	CreatedAt   int64   `db:"created_at"`
	UpdatedAt   int64   `db:"updated_at"`
}

func (Installation) Table() string { return "installations" }

// Alert is a security finding.
type Alert struct {
	ID         int64  `db:"id"`
	Kind       string `db:"kind"` // secret, dependency, code
	RepoID     int64  `db:"repo_id"`
	Number     int64  `db:"number"`
	Key        string `db:"key"` // what makes it the same finding next time
	State      string `db:"state"`
	Title      string `db:"title"`
	Severity   string `db:"severity"`
	Path       string `db:"path"`
	Line       int64  `db:"line"`
	CommitID   string `db:"commit_id"`
	Ref        string `db:"ref"`
	Data       Data   `db:"data"`
	Resolution string `db:"resolution"`
	ResolvedBy int64  `db:"resolved_by"`
	Comment    string `db:"comment"`
	ResolvedAt int64  `db:"resolved_at"`
	FixedAt    int64  `db:"fixed_at"`
	CreatedAt  int64  `db:"created_at"`
	UpdatedAt  int64  `db:"updated_at"`
}

func (Alert) Table() string { return "alerts" }

// Advisory describes a vulnerability in a repository.
type Advisory struct {
	ID          int64          `db:"id"`
	RepoID      int64          `db:"repo_id"`
	UID         string         `db:"uid"`
	CVE         string         `db:"cve"`
	Summary     string         `db:"summary"`
	Desc        string         `db:"description"`
	Severity    string         `db:"severity"`
	CVSS        string         `db:"cvss"`
	CWEs        Strings        `db:"cwes"`
	Packages    db.J[[]AdvPkg] `db:"packages"`
	State       string         `db:"state"` // triage, draft, published, closed
	AuthorID    int64          `db:"author_id"`
	Credits     Strings        `db:"credits"`
	Reported    bool           `db:"reported"`
	CreatedAt   int64          `db:"created_at"`
	UpdatedAt   int64          `db:"updated_at"`
	PublishedAt int64          `db:"published_at"`
	ClosedAt    int64          `db:"closed_at"`
}

// AdvPkg is a package an advisory is about.
type AdvPkg struct {
	Ecosystem  string   `json:"ecosystem"`
	Name       string   `json:"name"`
	Vulnerable string   `json:"vulnerable"`
	Patched    string   `json:"patched"`
	Functions  []string `json:"functions"`
}

func (Advisory) Table() string { return "advisories" }

// Autolink turns a prefix into links to another tracker.
type Autolink struct {
	ID           int64  `db:"id"`
	RepoID       int64  `db:"repo_id"`
	Prefix       string `db:"prefix"`
	Template     string `db:"template"`
	Alphanumeric bool   `db:"alphanumeric"`
	CreatedAt    int64  `db:"created_at"`
	UpdatedAt    int64  `db:"updated_at"`
}

func (Autolink) Table() string { return "autolinks" }

// Property is a custom property that an organisation defines for repositories.
type Property struct {
	ID        int64   `db:"id"`
	OrgID     int64   `db:"org_id"`
	Name      string  `db:"name"`
	ValueType string  `db:"value_type"`
	Required  bool    `db:"required"`
	Default   string  `db:"default_value"`
	Desc      string  `db:"description"`
	Allowed   Strings `db:"allowed"`
	EditedBy  string  `db:"editable_by"`
}

func (Property) Table() string { return "properties" }

// Audit is a line of the audit log.
type Audit struct {
	ID        int64  `db:"id"`
	ActorID   int64  `db:"actor_id"`
	Actor     string `db:"actor"` // the name, once the account is deleted
	OrgID     int64  `db:"org_id"`
	RepoID    int64  `db:"repo_id"`
	Action    string `db:"action"`
	Data      Data   `db:"data"`
	IP        string `db:"ip"`
	CreatedAt int64  `db:"created_at"`
}

func (Audit) Table() string { return "audit" }

// Reply is a saved reply.
type Reply struct {
	ID     int64  `db:"id"`
	UserID int64  `db:"user_id"`
	Title  string `db:"title"`
	Body   string `db:"body"`
}

func (Reply) Table() string { return "replies" }

// Invite lets someone register.
type Invite struct {
	ID        int64  `db:"id"`
	Code      string `db:"code"`   // its hash
	Sealed    string `db:"sealed"` // encrypted, to show the address again
	Email     string `db:"email"`
	OrgID     int64  `db:"org_id"`
	Role      string `db:"role"`
	InviterID int64  `db:"inviter_id"`
	UsedBy    int64  `db:"used_by"`
	CreatedAt int64  `db:"created_at"`
}

func (Invite) Table() string { return "invites" }

// Task is a background job.
type Task struct {
	ID        int64  `db:"id"`
	Kind      string `db:"kind"`
	Key       string `db:"key"`
	Payload   string `db:"payload"`
	RunAt     int64  `db:"run_at"`
	Tries     int64  `db:"tries"`
	Error     string `db:"error"`
	CreatedAt int64  `db:"created_at"`
}

func (Task) Table() string { return "queue" }

// Git opens the repository on disk.
func (a *Service) Git(r *Repo) *git.Repo {
	return &git.Repo{Path: a.GitPath(r.Dir), Format: r.Format}
}

func lower(s string) string { return strings.ToLower(s) }
