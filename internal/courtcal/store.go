package courtcal

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Store is the proposal queue, its jobs, and firm deadline rules.
type Store interface {
	Enqueue(ctx context.Context, j Job) (bool, error)
	Claim(ctx context.Context, owner string, now time.Time, lease time.Duration) (Job, bool, error)
	// Requeue and Finish act only on the claim named by owner and token. A different
	// claim, including one taken after a new rendition, is left alone.
	Requeue(ctx context.Context, id domain.ID, owner, token, status, errText string, next time.Time) error
	Finish(ctx context.Context, id domain.ID, owner, token string) error
	JobByVersion(ctx context.Context, file, version domain.ID) (Job, bool, error)

	Insert(ctx context.Context, p Proposal) (Proposal, bool, error)
	AddSource(ctx context.Context, id, file, version domain.ID) error
	Get(ctx context.Context, id domain.ID) (Proposal, error)
	List(ctx context.Context, f ListFilter) ([]Proposal, error)
	ByFile(ctx context.Context, file domain.ID) ([]Proposal, error)
	// Update locks the proposal and calls fn with the transaction context. Decisions
	// returned from fn are written before the lock is released, in the same transaction.
	Update(ctx context.Context, id domain.ID, fn func(context.Context, Proposal) (Proposal, []Decision, error)) (Proposal, error)
	AddDecision(ctx context.Context, d Decision) error
	Decisions(ctx context.Context, id domain.ID) ([]Decision, error)
	Rules(ctx context.Context) ([]Rule, error)
	PutRule(ctx context.Context, r Rule) error
	// Link records that two files are one filing, so a later extraction can
	// reconcile them even when their fingerprints differ.
	Link(ctx context.Context, a, b domain.ID) error
	Linked(ctx context.Context, file domain.ID) ([]domain.ID, error)
	// Combine locks keep and drop together. It marks drop merged only when both
	// rows are still undecided, then applies fn to keep, so a fingerprint copied
	// from drop does not collide with drop's still-active row.
	Combine(ctx context.Context, keep, drop domain.ID, fn func(context.Context, Proposal) (Proposal, error)) (Proposal, bool, error)
	// Lock holds ids, in id order, for the whole of fn. Linking, merging, and
	// approval of one setting take this lock together so two proposals cannot
	// both create an event. A Lock inside a Lock on the same store joins it.
	Lock(ctx context.Context, ids []domain.ID, fn func(context.Context) error) error
}
