package courtcal

import (
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	StatusPending  = "pending"
	StatusAccepted = "accepted"
	StatusDeclined = "declined"
	StatusDeferred = "deferred"
	StatusNeeds    = "needs_resolution"
	StatusMerged   = "merged"

	jobQueued  = "queued"
	jobRunning = "running"
	jobDone    = "done"
	jobFailed  = "failed"

	markerPrefix = "courtcal:"
)

// Proposal is one proposed calendar row still tied to the source that produced it.
type Proposal struct {
	ID               domain.ID
	CreatedAt        time.Time
	UpdatedAt        time.Time
	FileID           domain.ID
	VersionID        domain.ID
	RenditionID      domain.ID
	MatterID         domain.ID
	Fingerprint      string
	Kind             string
	Title            string
	Date             string
	Time             string
	EndTime          string
	DueOn            string
	Location         string
	Page             string
	Excerpt          string
	Anchor           string
	Status           string
	Resolution       string
	Conflict         string
	AttorneyOnly     bool
	Calculated       bool
	TargetEventID    domain.ID
	ResultEventID    domain.ID
	ResultDeadlineID domain.ID
	DecidedBy        domain.ID
	DecidedAt        time.Time
	Sources          []SourceRef
}

// SourceRef is one file version a proposal was seen in.
type SourceRef struct {
	FileID    domain.ID
	VersionID domain.ID
}

// Decision is one accept, decline, defer, or edit. Rows are append-only.
type Decision struct {
	ID         domain.ID
	At         time.Time
	ProposalID domain.ID
	Actor      domain.ID
	Action     string
	Detail     string
}

// Rule is a firm deadline rule. Nothing is calculated unless the phrase is in the
// source and the anchor date was extracted from that source.
type Rule struct {
	ID         domain.ID
	Phrase     string
	Anchor     string
	OffsetDays int
	Title      string
	Active     bool
}

// Job is one durable extraction queued from a published version.
type Job struct {
	ID          domain.ID
	CreatedAt   time.Time
	FileID      domain.ID
	VersionID   domain.ID
	RenditionID domain.ID
	MatterID    domain.ID
	Status      string
	Attempts    int
	NextAt      time.Time
	LastError   string
	LeaseOwner  string
	LeaseUntil  time.Time
}

// Source is the document text bound to one committed version.
type Source struct {
	FileID       domain.ID
	VersionID    domain.ID
	RenditionID  domain.ID
	MatterID     domain.ID
	MatterStatus string
	AttorneyOnly bool
	Name         string
	Text         string
	RefYear      int
	Responsible  domain.ID
	Linked       []domain.ID
}

// Notice is an in-app notification. Title and body stay generic: they do not carry
// the document title or its text.
type Notice struct {
	User   domain.ID
	Title  string
	Body   string
	Link   string
	Matter domain.ID
}

// Edits are the fields a reviewer changed before deciding.
type Edits struct {
	Title               *string
	Kind                *string
	Date                *string
	Time                *string
	EndTime             *string
	Location            *string
	MatterID            *domain.ID
	DueOn               *string
	TargetEventID       *domain.ID
	ConfirmSource       bool
	ConfirmCalendarText bool
}

// ListFilter selects proposals. Unresolved limits the queue to rows still waiting.
type ListFilter struct {
	Unresolved bool
	FileID     domain.ID
	MatterID   domain.ID
}

func unresolved(status string) bool {
	return status == StatusPending || status == StatusDeferred || status == StatusNeeds
}
