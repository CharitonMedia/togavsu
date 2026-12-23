// Package pasuassist turns one bounded office objective into a reviewable
// scoped plan and runs its specialist stages through already approved
// inference routes (PASU-08). It is a leaf service: it reads pinned inputs
// and writes versioned artifacts through files, and it links canonical
// Pasu tasks, but it never files, messages, moves money or generates
// integration architecture. Every stage effect stays inside one plan's
// single run, fenced by a lease and recorded as immutable checkpoints.
package pasuassist

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

type Service struct {
	Pool             *sql.DB
	Audit            *audit.Service
	Access           access.Gate
	Files            *files.Service
	Tasks            *pasutasks.Service
	Now              func() time.Time
	RequireNewMatter func(context.Context, domain.ID) error
	// RequireBots checks the firm's bots surface switch before admitting a new
	// run or committing worker effects.
	RequireBots func(context.Context) error
	// RevalidateCommit reloads live user/token write authority inside the final
	// stage commit transaction before writing an artifact or mutating a task.
	RevalidateCommit func(ctx context.Context, p domain.Principal, matterID *domain.ID, hasTask bool) (domain.Principal, error)
	// ApprovedModels projects the currently approved bot-stage routes for one
	// data class. Core binds it to the inference registry; the client never
	// sees connection secrets or unapproved routes.
	ApprovedModels func(ctx context.Context, p domain.Principal, class inference.DataClass) ([]ModelOption, error)
	// Dispatch performs exactly one approved model call for one stage attempt
	// and returns the raw answer text. Core binds it to callPasuInference;
	// the service never reaches a provider itself.
	Dispatch func(ctx context.Context, p domain.Principal, in DispatchInput) (string, error)
}

const (
	planRead  = "pasu_assistant:read"
	planWrite = "pasu_assistant:write"
	fileRead  = "files:read"
	fileWrite = "files:write"
)

// authorize guards one assistant operation. Pasu tasks and files apply their
// own service-level scope checks when an operation links or writes them.
func authorize(p domain.Principal, scopes ...string) error {
	if err := pasutasks.RequireStaff(p); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken {
		for _, scope := range scopes {
			if !slices.Contains(p.Scopes, scope) {
				return domain.Forbidden("missing Pasu assistant scope: " + scope)
			}
		}
	}
	return nil
}

type StageKind string

const (
	DocumentSummary    StageKind = "document_summary"
	SchedulingProposal StageKind = "scheduling_proposal"
	Draft              StageKind = "draft"
)

func validKind(kind StageKind) bool {
	switch kind {
	case DocumentSummary, SchedulingProposal, Draft:
		return true
	}
	return false
}

type Artifact struct {
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
}

type CheckResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

// ModelOption is one approved bot-stage route a worker may select for an
// attempt. Availability mirrors the catalog projection: unknown, available
// or unavailable.
type ModelOption struct {
	ConnectionID       string `json:"connection_id"`
	ConnectionRevision uint64 `json:"connection_revision"`
	Model              string `json:"model"`
	Availability       string `json:"availability"`
}

// DispatchInput carries one bounded attempt to the core inference hook. It
// never carries credentials, a host path or another stage's material.
type DispatchInput struct {
	ConnectionID       string
	ConnectionRevision uint64
	Model              string
	Class              inference.DataClass
	MatterID           *domain.ID
	Objective          string
	StageKind          StageKind
	Title              string
	Instructions       string
	Input              *InputDocument
	InputFileID        *domain.ID
	InputVersionID     *domain.ID
	Attempt            int
}

// InputDocument is one resolved, size-capped pinned input.
type InputDocument struct {
	Name      string
	MediaType string
	Text      string
}

type PlanStage struct {
	ID                 domain.ID  `json:"id"`
	Position           int        `json:"position"`
	Kind               StageKind  `json:"kind"`
	Title              string     `json:"title"`
	Instructions       string     `json:"instructions,omitempty"`
	OutputName         string     `json:"output_name"`
	InputFileID        *domain.ID `json:"input_file_id,omitempty"`
	InputVersionID     *domain.ID `json:"input_version_id,omitempty"`
	ReviewRequired     bool       `json:"review_required"`
	RequiresAssignment bool       `json:"requires_assignment"`
	TaskID             *domain.ID `json:"task_id,omitempty"`
	DependsOn          []int      `json:"depends_on"`
}

type Plan struct {
	ID        domain.ID   `json:"id"`
	MatterID  *domain.ID  `json:"matter_id"`
	CreatedBy domain.ID   `json:"created_by"`
	CreatedAt string      `json:"created_at"`
	UpdatedAt string      `json:"updated_at"`
	Version   int64       `json:"version"`
	Title     string      `json:"title"`
	Objective string      `json:"objective"`
	State     string      `json:"state"`
	DecidedBy *domain.ID  `json:"decided_by,omitempty"`
	DecidedAt string      `json:"decided_at,omitempty"`
	Stages    []PlanStage `json:"stages"`
	Run       *RunView    `json:"run,omitempty"`
}

type StageRun struct {
	StageID    domain.ID   `json:"stage_id"`
	Position   int         `json:"position"`
	Kind       StageKind   `json:"kind"`
	Title      string      `json:"title"`
	State      string      `json:"state"`
	Attempt    int         `json:"attempt"`
	LastActor  *domain.ID  `json:"last_actor,omitempty"`
	Artifact   *Artifact   `json:"artifact,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	UpdatedAt  string      `json:"updated_at"`
}

// Checkpoint is the immutable outcome of one stage attempt. Detail and checks
// are sanitized: they never carry prompt text, provider material or secrets.
type Checkpoint struct {
	ID           domain.ID     `json:"id"`
	StageID      domain.ID     `json:"stage_id"`
	Attempt      int           `json:"attempt"`
	Actor        domain.ID     `json:"actor"`
	CreatedAt    string        `json:"created_at"`
	FinishedAt   string        `json:"finished_at,omitempty"`
	Outcome      string        `json:"outcome"`
	ConnectionID string        `json:"connection_id"`
	Model        string        `json:"model"`
	Detail       string        `json:"detail,omitempty"`
	Checks       []CheckResult `json:"checks"`
	Artifact     *Artifact     `json:"artifact,omitempty"`
}

type RunView struct {
	ID          domain.ID  `json:"id"`
	PlanID      domain.ID  `json:"plan_id"`
	StartedBy   domain.ID  `json:"started_by"`
	StartedAt   string     `json:"started_at"`
	UpdatedAt   string     `json:"updated_at"`
	Version     int64      `json:"version"`
	State       string     `json:"state"`
	FinishedAt  string     `json:"finished_at,omitempty"`
	PauseReason string     `json:"pause_reason"`
	Stages      []StageRun `json:"stages"`
}

// Orientation is what a fresh authorized worker reads before its first
// attempt: the stage contract, dependency states, the attempt history and
// the currently approved model routes for this plan's data class.
type Orientation struct {
	PlanID      domain.ID     `json:"plan_id"`
	MatterID    *domain.ID    `json:"matter_id"`
	Objective   string        `json:"objective"`
	DataClass   string        `json:"data_class"`
	Stage       PlanStage     `json:"stage"`
	DependsOn   []StageRun    `json:"depends_on"`
	Checkpoints []Checkpoint  `json:"checkpoints"`
	Models      []ModelOption `json:"models"`
}

type ProposeInput struct {
	MatterID       *domain.ID   `json:"matter_id"`
	Objective      string       `json:"objective"`
	Title          string       `json:"title,omitempty"`
	InputFileID    *domain.ID   `json:"input_file_id,omitempty"`
	InputVersionID *domain.ID   `json:"input_version_id,omitempty"`
	Stages         []StageDraft `json:"stages,omitempty"`
}

type StageDraft struct {
	Kind               StageKind  `json:"kind"`
	Title              string     `json:"title,omitempty"`
	Instructions       string     `json:"instructions,omitempty"`
	OutputName         string     `json:"output_name,omitempty"`
	InputFileID        *domain.ID `json:"input_file_id,omitempty"`
	InputVersionID     *domain.ID `json:"input_version_id,omitempty"`
	ReviewRequired     bool       `json:"review_required,omitempty"`
	RequiresAssignment *bool      `json:"requires_assignment,omitempty"`
	DependsOn          []int      `json:"depends_on,omitempty"`
}

type EditInput struct {
	Version   int64        `json:"version"`
	Title     string       `json:"title,omitempty"`
	Objective string       `json:"objective,omitempty"`
	Stages    []StageDraft `json:"stages"`
}

type DecisionInput struct {
	Version  int64  `json:"version"`
	Decision string `json:"decision"`
}

type ExecuteInput struct {
	ConnectionID       string `json:"connection_id"`
	ConnectionRevision uint64 `json:"connection_revision"`
	Model              string `json:"model"`
}

type ReviewInput struct {
	Decision string `json:"decision"`
}
