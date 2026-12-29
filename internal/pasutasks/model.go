// Package pasutasks owns native tasks and their recipient inbox references.
// Calendar deadlines and viewer layouts retain separate ownership.
package pasutasks

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type Task struct {
	ID          domain.ID  `json:"id"`
	MatterID    *domain.ID `json:"matter_id"`
	AssigneeID  *domain.ID `json:"assignee_id"`
	CreatedBy   domain.ID  `json:"created_by"`
	CreatedAt   string     `json:"created_at"`
	UpdatedAt   string     `json:"updated_at"`
	Version     int64      `json:"version"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	InProgress  bool       `json:"in_progress"` // someone has started this open task
	Cleared     bool       `json:"-"`           // finished and taken off the boards, which only the boards ask about
	Lane        string     `json:"lane"`
	Priority    string     `json:"priority"`
	DueOn       string     `json:"due_on"`
	Source      string     `json:"source"`
	Artifact    *Artifact  `json:"artifact,omitempty"`
	Stage       *Stage     `json:"stage,omitempty"`
}

type Draft struct {
	MatterID    *domain.ID `json:"matter_id"`
	AssigneeID  *domain.ID `json:"assignee_id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Lane        string     `json:"lane"`
	Priority    string     `json:"priority"`
	DueOn       string     `json:"due_on"`
	// Untold leaves out the notice to the assignee, for whoever tells them in another way.
	Untold bool `json:"-"`
}

type Edit struct {
	Version     int64   `json:"version"`
	Title       *string `json:"title"`
	Description *string `json:"description"`
	State       *string `json:"state"`
	// Left out of the stored request when absent, so a retry sent before an
	// upgrade still matches its receipt after it.
	InProgress *bool   `json:"in_progress,omitempty"`
	Lane       *string `json:"lane"`
	Priority   *string `json:"priority"`
	DueOn      *string `json:"due_on"`
}

type Artifact struct {
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
}

// Stage contains opaque references to versioned runtime records, never paths or
// approvals. The runtime validates current scope before a reference is attached
// or returned. No REST/MCP operation accepts this type as input.
type Stage struct {
	RunID        domain.ID `json:"run_id"`
	StageID      domain.ID `json:"stage_id"`
	CheckpointID domain.ID `json:"checkpoint_id"`
}

type Comment struct {
	ID        domain.ID `json:"id"`
	TaskID    domain.ID `json:"task_id"`
	CreatedBy domain.ID `json:"created_by"`
	CreatedAt string    `json:"created_at"`
	Body      string    `json:"body"`
}

type InboxItem struct {
	ID                  domain.ID `json:"id"`
	TaskID              domain.ID `json:"task_id"`
	SenderID            domain.ID `json:"sender_id"`
	RecipientID         domain.ID `json:"recipient_id"`
	CreatedAt           string    `json:"created_at"`
	AcceptedAt          *string   `json:"accepted_at"`
	AcceptedTaskVersion *int64    `json:"accepted_task_version"`
}

type Handoff struct {
	TaskID      domain.ID `json:"task_id"`
	RecipientID domain.ID `json:"recipient_id"`
	RequestKey  string    `json:"request_key"`
}

type VerifyArtifact func(context.Context, domain.Principal, *domain.ID, Artifact) error
type VerifyStage func(context.Context, domain.Principal, *domain.ID, Stage) error

type TaskQuery struct {
	Mine       bool
	Matter     *domain.ID
	Assignee   *domain.ID
	Assignment string // empty, assigned or unassigned
	State      string
	InProgress *bool // nil for either; true or false selects within open work
	Cleared    *bool // nil for either; true for tasks cleared off the boards, false for the rest
	Lane       string
	Priority   string
	Cursor     domain.ID
	Limit      int
}

// Notice is native only; a mutation supplies a fixed notice type and its target.
type Notice struct {
	Recipient domain.ID
	TaskID    domain.ID
	ReceiptID domain.ID // present for a handoff, absent for direct assignment
}

type PageInfo struct {
	Limit      int        `json:"limit"`
	NextCursor *domain.ID `json:"next_cursor"`
}

type Page[T any] struct {
	Data []T      `json:"data"`
	Page PageInfo `json:"page"`
}
