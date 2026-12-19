package calsync

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// Account states.
const (
	StatusNew   = "not_tested"
	StatusOK    = "ok"
	StatusError = "error"
)

// Copy states (PRD 6.6).
const (
	StateSent    = "sent"
	StateNotSent = "not_sent"
	StateFailed  = "failed"
)

// Pending operations a not-sent copy waits to send, in the order they were changed.
const (
	OpCreate = "create"
	OpUpdate = "update"
	OpDelete = "delete"
)

// Account is one connected provider account (calendar_accounts). The credential is in
// the sealed settings store under SecretRef; nothing here is secret.
type Account struct {
	ID       domain.ID
	Provider string
	Label    string
	// Settings are the non-secret sign-in details: the Google service account's email,
	// or the Microsoft tenant id and client id.
	Settings  AccountSettings
	SecretRef string
	// DelegatedAdmin is the Google Workspace admin email for domain-wide delegation.
	DelegatedAdmin string
	Status         string
	LastError      string
	CreatedAt      time.Time
}

// AccountSettings are the non-secret fields of an account.
type AccountSettings struct {
	ServiceAccountEmail string `json:"service_account_email,omitempty"`
	TenantID            string `json:"tenant_id,omitempty"`
	ClientID            string `json:"client_id,omitempty"`
}

// Link ties one outside calendar to the firm or one user (calendar_links).
type Link struct {
	ID        domain.ID
	AccountID domain.ID
	// OwnerUserID is zero for the firm calendar.
	OwnerUserID        domain.ID
	ExternalCalendarID string
	SyncToken          string
	WatchID            string
	WatchResource      string
	WatchExpires       time.Time
	// WatchTokenHash is the SHA-256 of the push token; the token itself is never kept.
	WatchTokenHash string
	LastSyncAt     time.Time
	LastError      string
	CreatedAt      time.Time
}

// Firm reports whether the link is the firm calendar.
func (l Link) Firm() bool { return l.OwnerUserID.IsZero() }

// Copy is one event's copy in one linked calendar (calendar_event_copies).
type Copy struct {
	ID              domain.ID
	EventID         domain.ID
	LinkID          domain.ID
	ExternalID      string
	ETag            string
	ExternalUpdated time.Time
	LastPushed      time.Time
	State           string
	LastError       string
	// Pending is the operation a not-sent copy waits to send; Seq orders them.
	Pending string
	Seq     int64
	// Busy records whether the last successful send omitted the title.
	Busy bool
	// Source marks the copy an external event came in from.
	Source bool
	// Attempts counts the tries to send the waiting change that the outside calendar
	// refused. At calendar.sync_retry_limit the copy is marked failed and left out of
	// the queue, so it stops holding up the rest.
	Attempts int
}

// noTries is a copy's Attempts once it is sent or changed again.
const noTries = pgFalse

// Deleted is an event deleted from an outside calendar, kept so it can be restored
// from the event's history.
type Deleted struct {
	Event     calendar.Event
	Summary   string
	DeletedAt time.Time
}

// Store is calsync's persistence. Postgres writes join the open audit transaction, so a
// copy row commits or rolls back with the calendar write it belongs to.
type Store interface {
	Accounts(ctx context.Context) ([]Account, error)
	Account(ctx context.Context, id domain.ID) (Account, error)
	PutAccount(ctx context.Context, a Account) error
	DeleteAccount(ctx context.Context, id domain.ID) error

	Links(ctx context.Context) ([]Link, error)
	Link(ctx context.Context, id domain.ID) (Link, error)
	PutLink(ctx context.Context, l Link) error
	DeleteLink(ctx context.Context, id domain.ID) error

	// Copies lists an event's copies.
	Copies(ctx context.Context, event domain.ID) ([]Copy, error)
	// LinkCopies lists every copy in one linked calendar.
	LinkCopies(ctx context.Context, link domain.ID) ([]Copy, error)
	// CopyByExternal finds the copy of an outside event; repository.ErrNotFound if none.
	CopyByExternal(ctx context.Context, link domain.ID, external string) (Copy, error)
	PutCopy(ctx context.Context, c Copy) error
	// SaveRefresh saves the result only while the reconciled copy is unchanged.
	SaveRefresh(ctx context.Context, before, after Copy) (bool, error)
	// AckQueuedRefresh records a successful remote write alongside a newer queued operation.
	AckQueuedRefresh(ctx context.Context, before, after Copy) error
	DeleteCopy(ctx context.Context, id domain.ID) error
	// Pending lists not-sent copies in the order they were changed.
	Pending(ctx context.Context) ([]Copy, error)
	// NextSeq is the next change order number.
	NextSeq(ctx context.Context) (int64, error)

	PutDeleted(ctx context.Context, d Deleted) error
	DeletedEvent(ctx context.Context, id domain.ID) (Deleted, error)
	DeletedEvents(ctx context.Context) ([]Deleted, error)
	DropDeleted(ctx context.Context, id domain.ID) error
}

// Memory is the in-process Store the package tests use.
type Memory struct {
	mu       sync.Mutex
	accounts map[domain.ID]Account
	links    map[domain.ID]Link
	copies   map[domain.ID]Copy
	deleted  map[domain.ID]Deleted
	seq      int64
}

var _ Store = (*Memory)(nil)

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{accounts: map[domain.ID]Account{}, links: map[domain.ID]Link{}, copies: map[domain.ID]Copy{}, deleted: map[domain.ID]Deleted{}}
}

func (m *Memory) Accounts(context.Context) ([]Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Account, 0, len(m.accounts))
	for _, a := range m.accounts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) Account(_ context.Context, id domain.ID) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[id]
	if !ok {
		return Account{}, repository.ErrNotFound
	}
	return a, nil
}

func (m *Memory) PutAccount(_ context.Context, a Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[a.ID] = a
	return nil
}

func (m *Memory) DeleteAccount(_ context.Context, id domain.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.accounts, id)
	return nil
}

func (m *Memory) Links(context.Context) ([]Link, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Link, 0, len(m.links))
	for _, l := range m.links {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) Link(_ context.Context, id domain.ID) (Link, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.links[id]
	if !ok {
		return Link{}, repository.ErrNotFound
	}
	return l, nil
}

func (m *Memory) PutLink(_ context.Context, l Link) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.links[l.ID] = l
	return nil
}

func (m *Memory) DeleteLink(_ context.Context, id domain.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.links, id)
	for cid, c := range m.copies {
		if c.LinkID == id {
			delete(m.copies, cid)
		}
	}
	return nil
}

func (m *Memory) copiesWhere(keep func(Copy) bool) []Copy {
	var out []Copy
	for _, c := range m.copies {
		if keep(c) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Memory) Copies(_ context.Context, event domain.ID) ([]Copy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.copiesWhere(func(c Copy) bool { return c.EventID == event }), nil
}

func (m *Memory) LinkCopies(_ context.Context, link domain.ID) ([]Copy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.copiesWhere(func(c Copy) bool { return c.LinkID == link }), nil
}

func (m *Memory) CopyByExternal(_ context.Context, link domain.ID, external string) (Copy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.copies {
		if c.LinkID == link && c.ExternalID == external && external != "" {
			return c, nil
		}
	}
	return Copy{}, repository.ErrNotFound
}

func (m *Memory) PutCopy(_ context.Context, c Copy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, o := range m.copies {
		if id != c.ID && c.ExternalID != "" && o.LinkID == c.LinkID && o.ExternalID == c.ExternalID {
			return domain.Conflict("that outside event already has a copy")
		}
	}
	m.copies[c.ID] = c
	return nil
}

func (m *Memory) SaveRefresh(_ context.Context, before, after Copy) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.copies[before.ID] != before {
		return false, nil
	}
	m.copies[after.ID] = after
	return true, nil
}

func (m *Memory) AckQueuedRefresh(_ context.Context, before, after Copy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.copies[before.ID]
	if ok && c.Pending != "" && c.Seq > before.Seq && c.ExternalID == before.ExternalID && c.ETag == before.ETag {
		c.ExternalID, c.ETag, c.ExternalUpdated, c.Busy = after.ExternalID, after.ETag, after.ExternalUpdated, after.Busy
		m.copies[c.ID] = c
	}
	return nil
}

func (m *Memory) DeleteCopy(_ context.Context, id domain.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.copies, id)
	return nil
}

func (m *Memory) Pending(context.Context) ([]Copy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.copiesWhere(func(c Copy) bool { return c.State == StateNotSent && c.Pending != "" })
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func (m *Memory) NextSeq(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	return m.seq, nil
}

func (m *Memory) PutDeleted(_ context.Context, d Deleted) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted[d.Event.ID] = d
	return nil
}

func (m *Memory) DeletedEvent(_ context.Context, id domain.ID) (Deleted, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deleted[id]
	if !ok {
		return Deleted{}, repository.ErrNotFound
	}
	return d, nil
}

func (m *Memory) DeletedEvents(context.Context) ([]Deleted, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Deleted, 0, len(m.deleted))
	for _, d := range m.deleted {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeletedAt.After(out[j].DeletedAt) })
	return out, nil
}

func (m *Memory) DropDeleted(_ context.Context, id domain.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.deleted, id)
	return nil
}
