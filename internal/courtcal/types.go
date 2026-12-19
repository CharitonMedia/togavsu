package courtcal

import (
	"strconv"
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
	ID          domain.ID
	CreatedAt   time.Time
	UpdatedAt   time.Time
	FileID      domain.ID
	VersionID   domain.ID
	RenditionID domain.ID
	MatterID    domain.ID
	Fingerprint string
	Kind        string
	Title       string
	Date        string
	Time        string
	// TimeFrom is the file that supplied Time when that file is not the primary file.
	// A later read hides the time when the caller cannot read TimeFrom.
	TimeFrom domain.ID
	EndTime  string
	DueOn    string
	Location string
	// LocationFrom is the file that supplied Location when that file is not the
	// primary file. A courtroom the notice itself states leaves it empty. A later
	// read hides the courtroom when the caller cannot read LocationFrom.
	LocationFrom domain.ID
	// Supersedes is the accepted proposal whose calendar entry a newer version of
	// an attachment changed. The old entry stays on the calendar, marked
	// superseded, and this one waits in the review queue.
	Supersedes       domain.ID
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

// Seen is the revision a reviewer must send back, as Unix microseconds.
func (p Proposal) Seen() string {
	return strconv.FormatInt(domain.UnixMicroUTC(p.UpdatedAt), 10)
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
	// ClaimToken is the worker's claim. Finish and requeue must present it.
	ClaimToken string
}

// Source is the document text bound to one committed version.
type Source struct {
	FileID       domain.ID
	VersionID    domain.ID
	RenditionID  domain.ID
	MatterID     domain.ID
	MatterStatus string
	AttorneyOnly bool
	// ExpectCourt is set when a person dropped the file on the court-date import,
	// or a publication was already recognized as a notice. An ordinary document
	// without it and without notice language is not turned into a review item.
	ExpectCourt bool
	Name        string
	Text        string
	RefYear     int
	Responsible domain.ID
	Linked      []domain.ID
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
	// extractedTitle is the proposal's title as read from the document, before the
	// reviewer's edits. The service sets it; a request can't.
	extractedTitle string

	Title               *string    `json:"title"`
	Kind                *string    `json:"kind"`
	Date                *string    `json:"date"`
	Time                *string    `json:"time"`
	EndTime             *string    `json:"end_time"`
	Location            *string    `json:"location"`
	MatterID            *domain.ID `json:"matter_id"`
	DueOn               *string    `json:"due_on"`
	TargetEventID       *domain.ID `json:"target_event_id"`
	ConfirmSource       bool       `json:"confirm_source"`
	ConfirmCalendarText bool       `json:"confirm_calendar_text"`
	// SeenUpdatedAt is the proposal revision the reviewer was looking at, as Unix
	// microseconds. Approval refuses a revision it does not name.
	SeenUpdatedAt *string `json:"seen_updated_at"`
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
