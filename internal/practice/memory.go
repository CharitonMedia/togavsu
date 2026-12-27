package practice

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// ErrAppendOnly is returned when a caller tries to change an audit or timeline row.
var ErrAppendOnly = errors.New("practice: append only")

type storedAudit struct {
	Entry        domain.AuditEntry
	MatterID     domain.ID
	ContactID    domain.ID
	AttorneyOnly bool
}

// Memory is the process-local practice store.
// ponytail: ceiling: one mutex and a linear scan. Upgrade path: a Postgres Store over the contacts, matters, matter_parties, notes, and audit_log tables already created by migration 0001. trigger: identity passes a Postgres pool into practice.New.
type Memory struct {
	mu sync.Mutex

	contacts  map[domain.ID]domain.Contact
	addresses map[domain.ID]domain.ContactAddress
	emails    map[domain.ID]domain.ContactEmail
	phones    map[domain.ID]domain.ContactPhone
	tags      map[domain.ID]domain.ContactTag
	matters   map[domain.ID]domain.Matter
	parties   map[domain.ID]domain.MatterParty
	areas     map[domain.ID]domain.PracticeArea
	counties  map[domain.ID]domain.County
	referrals map[domain.ID]domain.ReferralSource
	notes     map[domain.ID]domain.Note
	noteTags  map[domain.ID]domain.NoteTag
	conflicts map[domain.ID]domain.ConflictRecord
	reviews   map[domain.ID]domain.ConflictReview
	invoices  map[domain.ID]domain.Invoice
	trust     map[domain.ID]domain.TrustBalance
	users     map[domain.ID]domain.User

	audits []storedAudit
	events []domain.Event

	fields  map[domain.ID]FieldDef
	values  map[string]FieldValue
	markers map[domain.ID]MarkerDef
	pinned  map[domain.ID]MatterMarker
	roles   map[domain.ID]PartyRoleDef
	closes  []CloseRecord
	runs    []ConflictRun
	checked map[domain.ID]time.Time
	idem    map[string]idemRecord

	// idx is the child-row index (memindex.go); nil until first use and after a write.
	idx *childIndex
	// gidx is the per-matter glance index (memindex.go), dropped on invoice, trust and
	// time writes.
	gidx *glanceIndex
	// sidx is the search-text index (memindex.go), dropped on contact, email, phone,
	// matter and invoice writes.
	sidx *searchIndex
	// keys is every matter's MatterKey (MatterKeys), built on first use and dropped on any
	// matter write and on reload. It holds matter data only, never an access decision.
	keys []MatterKey
	// picks is every matter's MatterPick ordered by number then id (MatterPicksByNumber),
	// kept and dropped with keys. Matter data only, never an access decision.
	picks []MatterPick
	// matterIDs and contactIDs are every matter's and every contact's id in list order
	// (creation time, then id), so Matters and Contacts sort once per write, not once per
	// call. Each is built on first use and dropped on any write to its collection and on
	// reload.
	matterIDs, contactIDs []domain.ID
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{
		contacts:  map[domain.ID]domain.Contact{},
		addresses: map[domain.ID]domain.ContactAddress{},
		emails:    map[domain.ID]domain.ContactEmail{},
		phones:    map[domain.ID]domain.ContactPhone{},
		tags:      map[domain.ID]domain.ContactTag{},
		matters:   map[domain.ID]domain.Matter{},
		parties:   map[domain.ID]domain.MatterParty{},
		areas:     map[domain.ID]domain.PracticeArea{},
		counties:  map[domain.ID]domain.County{},
		referrals: map[domain.ID]domain.ReferralSource{},
		notes:     map[domain.ID]domain.Note{},
		noteTags:  map[domain.ID]domain.NoteTag{},
		conflicts: map[domain.ID]domain.ConflictRecord{},
		reviews:   map[domain.ID]domain.ConflictReview{},
		invoices:  map[domain.ID]domain.Invoice{},
		trust:     map[domain.ID]domain.TrustBalance{},
		users:     map[domain.ID]domain.User{},
		fields:    map[domain.ID]FieldDef{},
		values:    map[string]FieldValue{},
		markers:   map[domain.ID]MarkerDef{},
		pinned:    map[domain.ID]MatterMarker{},
		roles:     map[domain.ID]PartyRoleDef{},
		checked:   map[domain.ID]time.Time{},
		idem:      map[string]idemRecord{},
	}
}

func ready(ctx context.Context) error {
	return ctx.Err()
}

func (m *Memory) PutUser(_ context.Context, row domain.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[row.ID] = row
	return nil
}

func (m *Memory) User(_ context.Context, id domain.ID) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) InsertContact(ctx context.Context, row domain.Contact) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.contacts[row.ID]; ok {
		return repository.ErrConflict
	}
	m.contacts[row.ID] = row
	m.sidx, m.contactIDs = nil, nil
	return nil
}

func (m *Memory) UpdateContact(ctx context.Context, row domain.Contact) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.contacts[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.contacts[row.ID] = row
	m.sidx, m.contactIDs = nil, nil
	return nil
}

func (m *Memory) Contact(_ context.Context, id domain.ID) (domain.Contact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.contacts[id]
	if !ok {
		return domain.Contact{}, repository.ErrNotFound
	}
	return row, nil
}

// allValues is every row in created order (memindex.go). It preserves a non-nil empty
// slice for lists serialized as JSON arrays.
func allValues[T any](rows map[domain.ID]T, key func(*T) orderKey) []T {
	if out := ordered(rows, nil, key); out != nil {
		return out
	}
	return []T{}
}

func (m *Memory) Contacts() []domain.Contact {
	m.mu.Lock()
	defer m.mu.Unlock()
	return inOrder(m.contacts, m.contactOrder())
}

func (m *Memory) InsertAddress(ctx context.Context, row domain.ContactAddress) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addresses[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) UpdateAddress(ctx context.Context, row domain.ContactAddress) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.addresses[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.addresses[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) Addresses(contact domain.ID) []domain.ContactAddress {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !contact.IsZero() {
		return pick(m.addresses, m.children().addresses[contact])
	}
	return ordered(m.addresses, nil, func(r *domain.ContactAddress) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertEmail(ctx context.Context, row domain.ContactEmail) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.emails[row.ID] = row
	m.idx, m.sidx = nil, nil
	return nil
}

func (m *Memory) UpdateEmail(ctx context.Context, row domain.ContactEmail) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.emails[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.emails[row.ID] = row
	m.idx, m.sidx = nil, nil
	return nil
}

func (m *Memory) Emails(contact domain.ID) []domain.ContactEmail {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !contact.IsZero() {
		return pick(m.emails, m.children().emails[contact])
	}
	return ordered(m.emails, nil, func(r *domain.ContactEmail) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertPhone(ctx context.Context, row domain.ContactPhone) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phones[row.ID] = row
	m.idx, m.sidx = nil, nil
	return nil
}

func (m *Memory) UpdatePhone(ctx context.Context, row domain.ContactPhone) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.phones[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.phones[row.ID] = row
	m.idx, m.sidx = nil, nil
	return nil
}

func (m *Memory) Phone(_ context.Context, id domain.ID) (domain.ContactPhone, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.phones[id]
	if !ok {
		return domain.ContactPhone{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) Phones(contact domain.ID) []domain.ContactPhone {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !contact.IsZero() {
		return pick(m.phones, m.children().phones[contact])
	}
	return ordered(m.phones, nil, func(r *domain.ContactPhone) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertTag(ctx context.Context, row domain.ContactTag) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) UpdateTag(ctx context.Context, row domain.ContactTag) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tags[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.tags[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) DeleteTag(ctx context.Context, id domain.ID) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tags[id]; !ok {
		return repository.ErrNotFound
	}
	delete(m.tags, id)
	m.idx = nil
	return nil
}

func (m *Memory) Tags(contact domain.ID) []domain.ContactTag {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !contact.IsZero() {
		return pick(m.tags, m.children().tags[contact])
	}
	return ordered(m.tags, nil, func(r *domain.ContactTag) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertMatter(ctx context.Context, row domain.Matter, assign func([]string) (string, error)) (domain.Matter, error) {
	if err := ready(ctx); err != nil {
		return domain.Matter{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.matters[row.ID]; ok {
		return domain.Matter{}, repository.ErrConflict
	}
	if row.Number == "" {
		nums := make([]string, 0, len(m.matters))
		for _, existing := range m.matters {
			nums = append(nums, existing.Number)
		}
		number, err := assign(nums)
		if err != nil {
			return domain.Matter{}, err
		}
		row.Number = number
	}
	for _, existing := range m.matters {
		if existing.Number == row.Number {
			return domain.Matter{}, repository.ErrConflict
		}
	}
	m.matters[row.ID] = row
	m.sidx, m.keys, m.picks, m.matterIDs = nil, nil, nil, nil
	return row, nil
}

func (m *Memory) UpdateMatter(ctx context.Context, row domain.Matter) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.matters[row.ID]; !ok {
		return repository.ErrNotFound
	}
	for _, existing := range m.matters {
		if existing.ID != row.ID && existing.Number == row.Number {
			return repository.ErrConflict
		}
	}
	m.matters[row.ID] = row
	m.sidx, m.keys, m.picks, m.matterIDs = nil, nil, nil, nil
	return nil
}

func (m *Memory) Matter(_ context.Context, id domain.ID) (domain.Matter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.matters[id]
	if !ok {
		return domain.Matter{}, repository.ErrNotFound
	}
	return row, nil
}

// MattersMatching returns the matters whose lowercased name, number and case number,
// joined by spaces, match. match runs under the store's lock and must not call the store.
func (m *Memory) MattersMatching(match func(hay []byte) bool) []domain.ID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return matching(m.search().matters, match)
}

// ContactsMatching returns the contacts whose search text matches: the lowercased name
// fields, then the contact's emails and phones in the child index's order, joined by
// spaces. match runs under the store's lock and must not call the store.
func (m *Memory) ContactsMatching(match func(hay []byte) bool) []domain.ID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return matching(m.search().contacts, match)
}

// InvoicesMatching returns the invoices whose lowercased number matches. match runs
// under the store's lock and must not call the store.
func (m *Memory) InvoicesMatching(match func(hay []byte) bool) []domain.Invoice {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Invoice
	for _, id := range matching(m.search().invoices, match) {
		if row, ok := m.invoices[id]; ok {
			out = append(out, row)
		}
	}
	return out
}

// MatterPick is the part of a matter a pick list shows and filters on.
type MatterPick struct {
	ID                   domain.ID
	Number, Name, Status string
}

// MatterPicks lists every matter's pick-list fields: a form's matter picker over 20,000
// matters copies these instead of whole matters (AC-017). Callers still check access to
// each matter they show. The list is in no set order; MatterPicksByNumber is the ordered one.
func (m *Memory) MatterPicks() []MatterPick {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]MatterPick, 0, len(m.matters))
	for id, row := range m.matters {
		out = append(out, MatterPick{ID: id, Number: row.Number, Name: row.Name, Status: row.Status})
	}
	return out
}

// MatterPicksByNumber is MatterPicks ordered by number, then id, for pick lists. The slice
// is shared by every caller until the next matter write and must not be modified.
func (m *Memory) MatterPicksByNumber() []MatterPick {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.picks == nil {
		out := make([]MatterPick, 0, len(m.matters))
		for id := range m.matters {
			row := m.matters[id]
			out = append(out, MatterPick{ID: id, Number: row.Number, Name: row.Name, Status: row.Status})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Number != out[j].Number {
				return out[i].Number < out[j].Number
			}
			return out[i].ID < out[j].ID
		})
		m.picks = out
	}
	return m.picks
}

// MatterKey is the part of a matter a count filters on.
type MatterKey struct {
	ID, PracticeAreaID       domain.ID
	ResponsibleAttorneyID    domain.ID
	AssignedStaffIDs         []domain.ID
	Status, OpenedOn, Number string
}

func matterKeyOf(id domain.ID, row *domain.Matter) MatterKey {
	return MatterKey{ID: id, PracticeAreaID: row.PracticeAreaID, ResponsibleAttorneyID: row.ResponsibleAttorneyID,
		AssignedStaffIDs: row.AssignedStaff(), Status: row.Status, OpenedOn: row.OpenedOn, Number: row.Number}
}

// MatterKeys lists every matter's key: a count over 20,000 matters reads these, not
// whole matters. The slice is shared by every caller until the next matter write and
// must not be modified. It is in no set order: its readers count the keys, look a matter
// up in them, or put them in an order of their own that ends on the id.
func (m *Memory) MatterKeys() []MatterKey {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		out := make([]MatterKey, 0, len(m.matters))
		for id := range m.matters {
			row := m.matters[id]
			out = append(out, matterKeyOf(id, &row))
		}
		m.keys = out
	}
	return m.keys
}

func (m *Memory) Matters() []domain.Matter {
	m.mu.Lock()
	defer m.mu.Unlock()
	return inOrder(m.matters, m.matterOrder())
}

func (m *Memory) InsertParty(ctx context.Context, row domain.MatterParty) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.parties[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) UpdateParty(ctx context.Context, row domain.MatterParty) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.parties[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.parties[row.ID] = row
	m.idx = nil
	return nil
}

func (m *Memory) DeleteParty(ctx context.Context, id domain.ID) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.parties[id]; !ok {
		return repository.ErrNotFound
	}
	delete(m.parties, id)
	m.idx = nil
	return nil
}

func (m *Memory) Party(_ context.Context, id domain.ID) (domain.MatterParty, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.parties[id]
	if !ok {
		return domain.MatterParty{}, repository.ErrNotFound
	}
	return row, nil
}

// Parties lists a matter's parties, a contact's, the parties that are both, or with neither
// id every party: the primary ones first, then by creation time, then by id. Callers pick
// a party by its place in this list (a module that sends a document to the first client),
// so the order is fixed here, where every caller gets it.
func (m *Memory) Parties(matter, contact domain.ID) []domain.MatterParty {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !matter.IsZero():
		rows := pick(m.parties, m.children().partiesByMatter[matter])
		if contact.IsZero() {
			return rows
		}
		var out []domain.MatterParty
		for _, row := range rows {
			if row.ContactID == contact {
				out = append(out, row)
			}
		}
		return out
	case !contact.IsZero():
		return pick(m.parties, m.children().partiesByCon[contact])
	}
	return ordered(m.parties, nil, partyKey)
}

func (m *Memory) InsertArea(ctx context.Context, row domain.PracticeArea) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.areas[row.ID] = row
	return nil
}

func areaNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (m *Memory) InsertAreaIfAbsent(ctx context.Context, row domain.PracticeArea) (domain.PracticeArea, bool, error) {
	if err := ready(ctx); err != nil {
		return domain.PracticeArea{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	want := areaNameKey(row.Name)
	for _, existing := range m.areas {
		if areaNameKey(existing.Name) == want {
			return existing, false, nil
		}
	}
	m.areas[row.ID] = row
	return row, true, nil
}

func (m *Memory) UpdateArea(ctx context.Context, row domain.PracticeArea) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.areas[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.areas[row.ID] = row
	return nil
}

func (m *Memory) Area(_ context.Context, id domain.ID) (domain.PracticeArea, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.areas[id]
	if !ok {
		return domain.PracticeArea{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) Areas() []domain.PracticeArea {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.areas, func(r *domain.PracticeArea) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertCounty(ctx context.Context, row domain.County) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counties[row.ID] = row
	return nil
}

func (m *Memory) UpdateCounty(ctx context.Context, row domain.County) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.counties[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.counties[row.ID] = row
	return nil
}

func (m *Memory) Counties() []domain.County {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.counties, func(r *domain.County) orderKey { return created(&r.Meta) })
}

func (m *Memory) County(_ context.Context, id domain.ID) (domain.County, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.counties[id]
	if !ok {
		return domain.County{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) InsertReferral(ctx context.Context, row domain.ReferralSource) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.referrals[row.ID] = row
	return nil
}

func (m *Memory) UpdateReferral(ctx context.Context, row domain.ReferralSource) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.referrals[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.referrals[row.ID] = row
	return nil
}

func (m *Memory) Referrals() []domain.ReferralSource {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.referrals, func(r *domain.ReferralSource) orderKey { return created(&r.Meta) })
}

func (m *Memory) Referral(_ context.Context, id domain.ID) (domain.ReferralSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.referrals[id]
	if !ok {
		return domain.ReferralSource{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) InsertNote(ctx context.Context, row domain.Note) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes[row.ID] = row
	return nil
}

func (m *Memory) UpdateNote(ctx context.Context, row domain.Note) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.notes[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.notes[row.ID] = row
	return nil
}

func (m *Memory) Note(_ context.Context, id domain.ID) (domain.Note, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.notes[id]
	if !ok {
		return domain.Note{}, repository.ErrNotFound
	}
	return row, nil
}

// Notes lists every note in no set order: ListNotes, its one reader, puts them in an order
// of its own that ends on the id, so sorting 20,000 notes here first would be wasted.
func (m *Memory) Notes() []domain.Note {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.AppendSeq(make([]domain.Note, 0, len(m.notes)), maps.Values(m.notes))
}

func (m *Memory) InsertNoteTag(ctx context.Context, row domain.NoteTag) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noteTags[row.ID] = row
	return nil
}

func (m *Memory) DeleteNoteTag(ctx context.Context, id domain.ID) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.noteTags[id]; !ok {
		return repository.ErrNotFound
	}
	delete(m.noteTags, id)
	return nil
}

func (m *Memory) NoteTags(note domain.ID) []domain.NoteTag {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ordered(m.noteTags, func(r *domain.NoteTag) bool { return note.IsZero() || r.NoteID == note },
		func(r *domain.NoteTag) orderKey { return created(&r.Meta) })
}

func (m *Memory) ReplaceNoteTags(ctx context.Context, note domain.ID, rows []domain.NoteTag) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, row := range m.noteTags {
		if row.NoteID == note {
			delete(m.noteTags, id)
		}
	}
	for _, row := range rows {
		m.noteTags[row.ID] = row
	}
	return nil
}

func (m *Memory) InsertConflict(ctx context.Context, row domain.ConflictRecord) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.conflicts[row.ID] = row
	return nil
}

func (m *Memory) UpdateConflict(ctx context.Context, row domain.ConflictRecord) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.conflicts[row.ID]; !ok {
		return repository.ErrNotFound
	}
	m.conflicts[row.ID] = row
	return nil
}

func (m *Memory) Conflict(_ context.Context, id domain.ID) (domain.ConflictRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.conflicts[id]
	if !ok {
		return domain.ConflictRecord{}, repository.ErrNotFound
	}
	return row, nil
}

func (m *Memory) ConflictRecords() []domain.ConflictRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.conflicts, func(r *domain.ConflictRecord) orderKey { return created(&r.Meta) })
}

func (m *Memory) InsertReview(ctx context.Context, row domain.ConflictReview) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reviews[row.ID] = row
	return nil
}

// EarliestConflictReview is the PMS audit timestamp source, independent of when
// checks ran. Durable inherits this read over its loaded review records.
func (m *Memory) EarliestConflictReview(matter domain.ID) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first time.Time
	found := false
	for _, row := range m.reviews {
		if row.MatterID == matter && (!found || row.CreatedAt.Before(first)) {
			first, found = row.CreatedAt, true
		}
	}
	return first, found
}

func (m *Memory) PutInvoice(ctx context.Context, row domain.Invoice) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invoices[row.ID] = row
	m.gidx, m.sidx = nil, nil
	return nil
}

func (m *Memory) Invoices() []domain.Invoice {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.invoices, func(r *domain.Invoice) orderKey { return created(&r.Meta) })
}

func (m *Memory) PutTrust(ctx context.Context, row domain.TrustBalance) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trust[row.ID] = row
	m.gidx = nil
	return nil
}

func (m *Memory) TrustBalances() []domain.TrustBalance {
	m.mu.Lock()
	defer m.mu.Unlock()
	return allValues(m.trust, func(r *domain.TrustBalance) orderKey { return created(&r.Meta) })
}

func (m *Memory) AppendAudit(ctx context.Context, rows []storedAudit, events []domain.Event) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audits = append(m.audits, rows...)
	m.events = append(m.events, events...)
	return nil
}

func (m *Memory) Audit(_ context.Context, id domain.ID) (storedAudit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.audits {
		if row.Entry.ID == id {
			return row, nil
		}
	}
	return storedAudit{}, repository.ErrNotFound
}

func (m *Memory) Audits() []storedAudit {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]storedAudit, len(m.audits))
	copy(out, m.audits)
	return out
}

// AuditsByID returns the rows with these ids, copying no others. It reads newest first and
// stops once it has them all, since a page of the log is usually recent.
func (m *Memory) AuditsByID(ids []domain.ID) map[domain.ID]storedAudit {
	want := make(map[domain.ID]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	out := make(map[domain.ID]storedAudit, len(want))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range slices.Backward(m.audits) {
		if len(out) == len(want) {
			break
		}
		if want[row.Entry.ID] {
			out[row.Entry.ID] = row
		}
	}
	return out
}

// UpdateAudit refuses the change. The stored row stays byte for byte.
func (m *Memory) UpdateAudit(context.Context, domain.AuditEntry) error {
	return ErrAppendOnly
}

// DeleteAudit refuses the change. The stored row stays byte for byte.
func (m *Memory) DeleteAudit(context.Context, domain.ID) error {
	return ErrAppendOnly
}

func (m *Memory) Events() []domain.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Event, len(m.events))
	copy(out, m.events)
	return out
}

func (m *Memory) Event(_ context.Context, id domain.ID) (domain.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.events {
		if row.ID == id {
			return row, nil
		}
	}
	return domain.Event{}, repository.ErrNotFound
}

// UpdateEvent refuses the change.
func (m *Memory) UpdateEvent(context.Context, domain.Event) error {
	return ErrAppendOnly
}

// DeleteEvent refuses the change.
func (m *Memory) DeleteEvent(context.Context, domain.ID) error {
	return ErrAppendOnly
}

func (m *Memory) PutField(ctx context.Context, row FieldDef) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fields[row.ID] = copyField(row)
	return nil
}

func (m *Memory) Field(_ context.Context, id domain.ID) (FieldDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.fields[id]
	if !ok {
		return FieldDef{}, repository.ErrNotFound
	}
	return copyField(row), nil
}

func (m *Memory) Fields() []FieldDef {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := allValues(m.fields, func(r *FieldDef) orderKey { return orderKey{at: r.CreatedAt, id: r.ID} })
	for i := range out {
		out[i] = copyField(out[i])
	}
	return out
}

func valueKey(def, record domain.ID) string {
	return string(def) + "\x00" + string(record)
}

func (m *Memory) PutValue(ctx context.Context, row FieldValue) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[valueKey(row.DefinitionID, row.RecordID)] = row
	return nil
}

func (m *Memory) DeleteValues(ctx context.Context, record domain.ID) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, row := range m.values {
		if row.RecordID == record {
			delete(m.values, k)
		}
	}
	return nil
}

// Values lists a record's custom field values by field id: a value has no creation time or
// id of its own.
func (m *Memory) Values(record domain.ID) []FieldValue {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ordered(m.values, func(r *FieldValue) bool { return r.RecordID == record },
		func(r *FieldValue) orderKey { return orderKey{id: r.DefinitionID} })
}

func (m *Memory) EnsureMarkers(ctx context.Context, labels []string, at time.Time, actor domain.ID, ids func() (domain.ID, error)) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	have := map[string]bool{}
	for _, row := range m.markers {
		have[row.Label] = true
	}
	for _, label := range labels {
		if have[label] {
			continue
		}
		id, err := ids()
		if err != nil {
			return err
		}
		m.markers[id] = MarkerDef{ID: id, Label: label, CreatedAt: at, CreatedBy: actor, UpdatedAt: at}
		have[label] = true
	}
	return nil
}

func (m *Memory) Marker(id domain.ID) (MarkerDef, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.markers[id]
	return row, ok
}

// MarkerByLabel finds the firm marker with label, preferring an active one. Module
// markers are pinned by id only.
func (m *Memory) MarkerByLabel(label string) (MarkerDef, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found MarkerDef
	ok := false
	for _, row := range m.markers {
		if row.Label != label || row.ModuleID != "" {
			continue
		}
		if !ok || (found.Inactive && !row.Inactive) || (found.Inactive == row.Inactive && row.ID < found.ID) {
			found, ok = row, true
		}
	}
	return found, ok
}

func (m *Memory) PutMarker(ctx context.Context, row MarkerDef) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.markers[row.ID] = row
	return nil
}

// Markers returns every marker definition in id (creation) order.
func (m *Memory) Markers() []MarkerDef {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]MarkerDef, 0, len(m.markers))
	for _, row := range m.markers {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Memory) PutPartyRole(ctx context.Context, row PartyRoleDef) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.roles {
		if other.ID != row.ID && other.Key == row.Key {
			return repository.ErrConflict
		}
	}
	m.roles[row.ID] = row
	return nil
}

// PartyRoles returns every party-role record in id (creation) order.
func (m *Memory) PartyRoles() []PartyRoleDef {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PartyRoleDef, 0, len(m.roles))
	for _, row := range m.roles {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// UpdateMatterMarker replaces a pinned marker; the same marker twice on a matter is a conflict.
func (m *Memory) UpdateMatterMarker(ctx context.Context, row MatterMarker) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.pinned[row.ID]; !ok {
		return repository.ErrNotFound
	}
	for id, existing := range m.pinned {
		if id != row.ID && existing.MatterID == row.MatterID && existing.MarkerID == row.MarkerID && existing.PracticeAreaID == row.PracticeAreaID {
			return repository.ErrConflict
		}
	}
	m.pinned[row.ID] = row
	return nil
}

func (m *Memory) PutMatterMarker(ctx context.Context, row MatterMarker) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.pinned {
		if existing.MatterID == row.MatterID && existing.MarkerID == row.MarkerID && existing.PracticeAreaID == row.PracticeAreaID {
			return repository.ErrConflict
		}
	}
	m.pinned[row.ID] = row
	return nil
}

func (m *Memory) MatterMarkers(matter domain.ID) []MatterMarker {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ordered(m.pinned, func(r *MatterMarker) bool { return matter.IsZero() || r.MatterID == matter },
		func(r *MatterMarker) orderKey { return orderKey{at: r.CreatedAt, id: r.ID} })
}

func (m *Memory) AppendClose(ctx context.Context, row CloseRecord) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row.Warnings = append([]Warning(nil), row.Warnings...)
	m.closes = append(m.closes, row)
	return nil
}

func (m *Memory) LatestClose(matter domain.ID) (CloseRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found CloseRecord
	ok := false
	for _, row := range m.closes {
		if row.MatterID == matter {
			found = row
			found.Warnings = append([]Warning(nil), row.Warnings...)
			ok = true
		}
	}
	return found, ok
}

func (m *Memory) AppendRun(ctx context.Context, row ConflictRun) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row.Hits = append([]Hit(nil), row.Hits...)
	row.Names = append([]string(nil), row.Names...)
	m.runs = append(m.runs, row)
	return nil
}

func (m *Memory) Runs(matter domain.ID) []ConflictRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ConflictRun
	for _, row := range m.runs {
		if !matter.IsZero() && row.MatterID != matter {
			continue
		}
		copyRun := row
		copyRun.Hits = append([]Hit(nil), row.Hits...)
		copyRun.Names = append([]string(nil), row.Names...)
		out = append(out, copyRun)
	}
	return out
}

func (m *Memory) FindHit(id domain.ID) (ConflictRun, Hit, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, run := range m.runs {
		for _, hit := range run.Hits {
			if hit.ID == id {
				return run, hit, true
			}
		}
	}
	return ConflictRun{}, Hit{}, false
}

func (m *Memory) SaveHit(ctx context.Context, hit Hit) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.runs {
		for j := range m.runs[i].Hits {
			if m.runs[i].Hits[j].ID == hit.ID {
				m.runs[i].Hits[j] = hit
				return nil
			}
		}
	}
	return repository.ErrNotFound
}

func (m *Memory) MarkChecked(ctx context.Context, party domain.ID, at time.Time) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checked[party] = at
	return nil
}

func (m *Memory) Checked(party domain.ID) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.checked[party]
	return at, ok
}

func (m *Memory) TakeMatterMarker(ctx context.Context, id domain.ID) (MatterMarker, error) {
	if err := ready(ctx); err != nil {
		return MatterMarker{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.pinned[id]
	if !ok {
		return MatterMarker{}, repository.ErrNotFound
	}
	delete(m.pinned, id)
	return row, nil
}

func (m *Memory) DeleteMatterMarker(ctx context.Context, matter domain.ID, label string, area domain.ID) (MatterMarker, error) {
	if err := ready(ctx); err != nil {
		return MatterMarker{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, row := range m.pinned {
		if row.MatterID == matter && row.Label == label && row.PracticeAreaID == area {
			delete(m.pinned, id)
			return row, nil
		}
	}
	return MatterMarker{}, repository.ErrNotFound
}

func (m *Memory) IdemGet(key string) (idemRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.idem[key]
	if !ok {
		return idemRecord{}, false
	}
	rec.Body = append([]byte(nil), rec.Body...)
	return rec, true
}

// IdemClaim reserves a key before the operation runs. A second caller with the same
// key waits out the first reservation instead of creating another row.
func (m *Memory) IdemClaim(ctx context.Context, key string, rec idemRecord) (idemRecord, bool, error) {
	if err := ready(ctx); err != nil {
		return idemRecord{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if prev, ok := m.idem[key]; ok {
		if prev.Actor != rec.Actor || prev.Op != rec.Op || prev.Target != rec.Target || prev.Fingerprint != rec.Fingerprint {
			return idemRecord{}, false, domain.Conflict("idempotency key was already used")
		}
		if prev.Pending {
			return idemRecord{}, false, domain.Conflict("idempotency key is in progress")
		}
		prev.Body = append([]byte(nil), prev.Body...)
		return prev, true, nil
	}
	rec.Pending = true
	rec.Body = nil
	m.idem[key] = rec
	return idemRecord{}, false, nil
}

// IdemComplete stores the result of a reservation made by IdemClaim.
func (m *Memory) IdemComplete(ctx context.Context, key string, rec idemRecord) error {
	if err := ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.idem[key]
	if !ok || prev.Actor != rec.Actor || prev.Op != rec.Op || prev.Target != rec.Target || prev.Fingerprint != rec.Fingerprint {
		return domain.Conflict("idempotency key was already used")
	}
	if !prev.Pending {
		return nil
	}
	rec.Pending = false
	rec.Body = append([]byte(nil), rec.Body...)
	m.idem[key] = rec
	return nil
}

// IdemAbort drops a reservation when the operation did not finish.
func (m *Memory) IdemAbort(key string, rec idemRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.idem[key]
	if !ok || !prev.Pending {
		return
	}
	if prev.Actor != rec.Actor || prev.Op != rec.Op || prev.Target != rec.Target || prev.Fingerprint != rec.Fingerprint {
		return
	}
	delete(m.idem, key)
}

func (m *Memory) IdemPut(ctx context.Context, key string, rec idemRecord) error {
	return m.IdemComplete(ctx, key, rec)
}

func copyField(row FieldDef) FieldDef {
	row.PracticeAreaIDs = append([]domain.ID(nil), row.PracticeAreaIDs...)
	row.Options = append([]string(nil), row.Options...)
	return row
}
