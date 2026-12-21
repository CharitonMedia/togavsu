package practice

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// Durable is the Postgres practice store. Reads come from the embedded Memory. A service
// mutation runs as one unit (Begin): its practice_records rows (migration 200) and its rows
// in the shared append-only audit_log, written through the writer role, commit in one
// transaction when the service call returns without error. Units are serialized, so a
// check-then-write such as closing an open matter cannot interleave with another write.
// A failed call or commit reloads Memory from Postgres, so the process never keeps a write
// that was not stored.
// ponytail: ceiling: one core process per database and a full load at start; the section 5
// relational tables are not yet the practice source of truth. Concurrent readers can see a
// regular Begin unit's Memory changes before it commits. Transact keeps changes private
// until its database commit succeeds.
// Upgrade path: typed repositories over contacts, matters, matter_parties and notes with SQL
// filters, read inside the same transaction. Trigger: a second core replica, a firm above
// 100k practice rows, or a reader that must never see an uncommitted write.
type Durable struct {
	*Memory
	db     *sql.DB
	ledger *audit.Postgres
	users  func(context.Context, domain.ID) (domain.User, error)

	committedClient  atomic.Pointer[Memory]
	wmu              sync.Mutex
	seq              int64
	pendingUnitSeq   int64
	pending          []pendingPracticeWrite
	pendingSnapshots atomic.Int64
	mixedCustomBatch *mixedCustomReservation
	noGoInFlight     int
	noGoHit          domain.ID
	// project mirrors referenced rows into their section 5 tables (project.go).
	project bool
}

var _ Store = (*Durable)(nil)

type pendingPracticeWrite struct {
	tx      *sql.Tx
	xid     string
	records []pendingPracticeRecord
}

type pendingPracticeRecord struct {
	unit int64
	kind string
	id   string
	body []byte
	seq  int64
	del  bool
}

type record struct {
	kind string
	id   string
	body any
	del  bool
}

// Ordinary practice mutations update Memory before they commit. Approval
// needs the persisted definitions so it cannot observe a pending retirement.
func (d *Durable) committedFields(ctx context.Context) ([]FieldDef, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT body FROM practice_records WHERE kind = 'field'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var defs []FieldDef
	for rows.Next() {
		var raw []byte
		var def FieldDef
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &def); err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

func put(kind string, id domain.ID, body any) record {
	return record{kind: kind, id: string(id), body: body}
}
func drop(kind string, id domain.ID) record { return record{kind: kind, id: string(id), del: true} }

// OpenDurable loads every practice row. users resolves identity users for display and
// ownership; it may be nil in tests.
func OpenDurable(ctx context.Context, pool *sql.DB, users func(context.Context, domain.ID) (domain.User, error)) (*Durable, error) {
	d := &Durable{db: pool, ledger: audit.NewPostgres(pool), users: users}
	if err := d.withResolvedPracticeCommit(ctx, true, d.loadRecords); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Durable) load(ctx context.Context) error {
	return d.loadRecords(ctx, d.db)
}

func (d *Durable) loadRecords(ctx context.Context, conn audit.Querier) error {
	return d.loadSnapshot(ctx, conn, nil)
}

func (d *Durable) loadSnapshot(ctx context.Context, conn audit.Querier, pendingWrites []pendingPracticeWrite) error {
	m := NewMemory()
	rows, err := conn.QueryContext(ctx, `SELECT kind, id, seq, body FROM practice_records ORDER BY seq`)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Joined mutations may already be visible in Memory while their outer
	// transaction is unresolved. Reapply them before publishing a snapshot.
	var recordSeq map[[2]string]int64
	if len(pendingWrites) != 0 {
		recordSeq = make(map[[2]string]int64)
	}
	var maxSeq int64
	for rows.Next() {
		var kind, id, body string
		var seq int64
		if err := rows.Scan(&kind, &id, &seq, &body); err != nil {
			return err
		}
		if recordSeq != nil && (kind == "run" || appendOnlyRecord(kind)) {
			recordSeq[[2]string{kind, id}] = seq
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		if err := m.restore(kind, id, []byte(body)); err != nil {
			return fmt.Errorf("practice: load %s %s: %w", kind, id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Keep the permission rows from the database before replaying joined writes.
	committed := &Memory{
		matters: maps.Clone(m.matters), parties: maps.Clone(m.parties), contacts: maps.Clone(m.contacts),
		emails: maps.Clone(m.emails), addresses: maps.Clone(m.addresses), phones: maps.Clone(m.phones),
	}
	if err := overlayPending(m, pendingWrites, recordSeq); err != nil {
		return err
	}
	d.committedClient.Store(committed)
	if d.Memory == nil {
		d.Memory = m
	} else {
		d.Memory.adopt(m)
	}
	d.seq = max(d.seq, maxSeq)
	return nil
}

// Matter reads from committed data for ordinary callers, including billing.
// A write unit can read its private changes, and a joined transaction queries
// PostgreSQL so it sees its own changes without seeing another writer's edits.
func (d *Durable) Matter(ctx context.Context, id domain.ID) (domain.Matter, error) {
	if d.unitOf(ctx) != nil {
		return d.Memory.Matter(ctx, id)
	}
	if d.needsDatabaseSnapshot(ctx) {
		var raw []byte
		err := audit.Conn(ctx, d.db).QueryRowContext(ctx, `SELECT body FROM practice_records WHERE kind = 'matter' AND id = $1`, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Matter{}, repository.ErrNotFound
		}
		if err != nil {
			return domain.Matter{}, err
		}
		var row domain.Matter
		if err := json.Unmarshal(raw, &row); err != nil {
			return domain.Matter{}, err
		}
		return row, nil
	}
	return d.committedClient.Load().Matter(ctx, id)
}

// A joined transaction can commit before its finish callback publishes the
// committed snapshot. Until that callback finishes, read PostgreSQL directly.
func (d *Durable) needsDatabaseSnapshot(ctx context.Context) bool {
	var zero int64
	return audit.Tx(ctx, d.db) != nil || d.pendingSnapshots.Load() != zero
}

// clientMatterAccess uses the committed indexes for normal policy reads.
func (d *Durable) clientMatterAccess(ctx context.Context, contact, matter domain.ID, days int, now time.Time) (map[domain.ID]bool, error) {
	if d.needsDatabaseSnapshot(ctx) {
		views, err := d.clientMatterViewsFromDatabase(ctx, contact, matter, days, now)
		if err != nil {
			return nil, err
		}
		visible := make(map[domain.ID]bool, len(views))
		for id := range views {
			visible[id] = true
		}
		return visible, nil
	}
	snapshot := d.committedClient.Load()
	snapshot.mu.Lock()
	defer snapshot.mu.Unlock()
	var parties []domain.ID
	if matter.IsZero() {
		parties = snapshot.children().partiesByCon[contact]
	} else {
		parties = snapshot.children().partiesByMatter[matter]
	}
	visible := make(map[domain.ID]bool)
	for _, id := range parties {
		party := snapshot.parties[id]
		if party.ContactID == contact && party.Role == "client" {
			if row, ok := snapshot.matters[party.MatterID]; ok {
				visible[row.ID] = domain.ClientAccessActive(row.Status, row.ClosedOn, days, now)
			}
		}
	}
	return visible, nil
}

// committedClientViews takes the grant, matter and its parties from one
// committed snapshot. Client responses must never reread them from live Memory.
func (d *Durable) committedClientViews(contact, matter domain.ID, days int, now time.Time) map[domain.ID]MatterView {
	snapshot := d.committedClient.Load()
	snapshot.mu.Lock()
	defer snapshot.mu.Unlock()
	index := snapshot.children()
	grants := index.partiesByCon[contact]
	visible := make(map[domain.ID]MatterView)
	for _, id := range grants {
		party := snapshot.parties[id]
		if party.Role != "client" || (!matter.IsZero() && party.MatterID != matter) {
			continue
		}
		if _, found := visible[party.MatterID]; found {
			continue
		}
		if row, ok := snapshot.matters[party.MatterID]; ok && domain.ClientAccessActive(row.Status, row.ClosedOn, days, now) {
			visible[row.ID] = MatterView{Matter: row, Parties: pick(snapshot.parties, index.partiesByMatter[row.ID])}
		}
	}
	return visible
}

// Read grants and matters in the same statement when the owning transaction
// needs to see its own changes.
func (d *Durable) clientMatterViewsFromDatabase(ctx context.Context, contact, matter domain.ID, days int, now time.Time) (map[domain.ID]MatterView, error) {
	rows, err := audit.Conn(ctx, d.db).QueryContext(ctx, `SELECT kind, id, body FROM practice_records
		WHERE kind = 'party' OR (kind = 'matter' AND ($1 = '' OR id = $1))
		ORDER BY kind DESC`, matter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := make(map[domain.ID]bool)
	parties := make(map[domain.ID][]domain.MatterParty)
	visible := make(map[domain.ID]MatterView)
	// Party rows precede matter rows. Both come from the same statement snapshot.
	for rows.Next() {
		var kind string
		var id domain.ID
		var body []byte
		if err := rows.Scan(&kind, &id, &body); err != nil {
			return nil, err
		}
		if kind == "party" {
			var party domain.MatterParty
			if err := json.Unmarshal(body, &party); err != nil {
				return nil, err
			}
			if !matter.IsZero() && party.MatterID != matter {
				continue
			}
			parties[party.MatterID] = append(parties[party.MatterID], party)
			if party.ContactID == contact && party.Role == "client" {
				grants[party.MatterID] = true
			}
			continue
		}
		if grants[id] {
			var row domain.Matter
			if err := json.Unmarshal(body, &row); err != nil {
				return nil, err
			}
			if domain.ClientAccessActive(row.Status, row.ClosedOn, days, now) {
				visible[id] = MatterView{Matter: row, Parties: parties[id]}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return visible, nil
}

// publishClientRows applies only rows whose successful commit is acknowledged.
// The mutation lock serializes publication with recovery.
func (d *Durable) publishClientRows(list []record) {
	snapshot := d.committedClient.Load()
	snapshot.mu.Lock()
	defer snapshot.mu.Unlock()
	for _, rec := range list {
		id := domain.ID(rec.id)
		switch rec.kind {
		case "matter":
			if rec.del {
				delete(snapshot.matters, id)
			} else {
				snapshot.matters[id] = rec.body.(domain.Matter)
			}
		case "contact":
			if rec.del {
				delete(snapshot.contacts, id)
			} else {
				snapshot.contacts[id] = rec.body.(domain.Contact)
			}
		case "address":
			if rec.del {
				delete(snapshot.addresses, id)
			} else {
				snapshot.addresses[id] = rec.body.(domain.ContactAddress)
			}
			snapshot.idx = nil
		case "phone":
			if rec.del {
				delete(snapshot.phones, id)
			} else {
				snapshot.phones[id] = rec.body.(domain.ContactPhone)
			}
			snapshot.idx = nil
		case "email":
			if rec.del {
				delete(snapshot.emails, id)
			} else {
				snapshot.emails[id] = rec.body.(domain.ContactEmail)
			}
			snapshot.idx = nil
		case "party":
			if rec.del {
				delete(snapshot.parties, id)
			} else {
				snapshot.parties[id] = rec.body.(domain.MatterParty)
			}
			snapshot.idx = nil
		}
	}
}

// BillingClients uses one committed view for invoice recipients and bill-to
// details. Pending changes must never reach an invoice or its recipients.
func (d *Durable) BillingClients(ctx context.Context, matter domain.ID) ([]BillingClient, error) {
	var zero int64
	if d.pendingSnapshots.Load() == zero {
		return d.committedClient.Load().BillingClients(matter), nil
	}
	// An invoice must use committed data even when its own transaction can read
	// pending business changes. Read all recipient rows in one statement.
	snapshot, err := d.CommittedContactSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.BillingClients(matter), nil
}

// CommittedContactSnapshot reads committed billing and contact details in one SQL
// statement while a practice commit is still being reconciled.
func (d *Durable) CommittedContactSnapshot(ctx context.Context) (*Memory, error) {
	var zero int64
	if d.pendingSnapshots.Load() == zero {
		current := d.committedClient.Load()
		current.mu.Lock()
		defer current.mu.Unlock()
		return &Memory{
			matters: maps.Clone(current.matters), parties: maps.Clone(current.parties), contacts: maps.Clone(current.contacts),
			emails: maps.Clone(current.emails), addresses: maps.Clone(current.addresses), phones: maps.Clone(current.phones),
		}, nil
	}
	return d.ReadCommittedContactSnapshot(ctx)
}

// ReadCommittedContactSnapshot reads a stable view for decisions that combine party and contact data.
func (d *Durable) ReadCommittedContactSnapshot(ctx context.Context) (*Memory, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT kind,id,body FROM practice_records
		WHERE kind IN ('matter','party','contact','email','address','phone')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshot := NewMemory()
	for rows.Next() {
		var kind, id string
		var raw []byte
		if err := rows.Scan(&kind, &id, &raw); err != nil {
			return nil, err
		}
		if err := snapshot.restore(kind, id, raw); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// LedgerParties sees party changes in the ledger operation's own transaction.
func (d *Durable) LedgerParties(ctx context.Context, matter, contact domain.ID) ([]domain.MatterParty, error) {
	if !d.needsDatabaseSnapshot(ctx) {
		return d.committedClient.Load().Parties(matter, contact), nil
	}
	return queryLedgerParties(ctx, audit.Conn(ctx, d.db), matter, contact)
}

// CommittedParties validates operations that can have external effects.
func (d *Durable) CommittedParties(ctx context.Context, matter, contact domain.ID) ([]domain.MatterParty, error) {
	var zero int64
	if d.pendingSnapshots.Load() == zero {
		return d.committedClient.Load().Parties(matter, contact), nil
	}
	return queryLedgerParties(ctx, d.db, matter, contact)
}

func queryLedgerParties(ctx context.Context, conn audit.Querier, matter, contact domain.ID) ([]domain.MatterParty, error) {
	rows, err := conn.QueryContext(ctx, `SELECT body FROM practice_records WHERE kind = 'party'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parties []domain.MatterParty
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var party domain.MatterParty
		if err := json.Unmarshal(body, &party); err != nil {
			return nil, err
		}
		if (matter.IsZero() || party.MatterID == matter) && (contact.IsZero() || party.ContactID == contact) {
			parties = append(parties, party)
		}
	}
	return parties, rows.Err()
}

func (d *Durable) isCommittedClientContact(ctx context.Context, contact domain.ID) (bool, error) {
	var zero int64
	if d.pendingSnapshots.Load() == zero {
		snapshot := d.committedClient.Load()
		if _, err := snapshot.Contact(ctx, contact); err != nil {
			return false, err
		}
		return slices.ContainsFunc(snapshot.Parties("", contact), func(party domain.MatterParty) bool {
			return party.Role == "client"
		}), nil
	}
	rows, err := d.db.QueryContext(ctx, `SELECT kind, body FROM practice_records
		WHERE kind = 'party' OR (kind = 'contact' AND id = $1)`, contact)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var exists, client bool
	for rows.Next() {
		var kind string
		var raw []byte
		if err := rows.Scan(&kind, &raw); err != nil {
			return false, err
		}
		if kind == "contact" {
			exists = true
			continue
		}
		var party domain.MatterParty
		if err := json.Unmarshal(raw, &party); err != nil {
			return false, err
		}
		client = client || (party.ContactID == contact && party.Role == "client")
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if !exists {
		return false, repository.ErrNotFound
	}
	return client, nil
}

func appendOnlyRecord(kind string) bool {
	switch kind {
	case "audit", "event", "close":
		return true
	default:
		return false
	}
}

// A transaction-level advisory lock taken after a write is released if its
// savepoint rolls back. Recovery can check the witness on its own connection.
const pendingUnitLock = "hashtextextended('togavsu.practice.pending:' || $1::text || ':' || $2::bigint::text, 0)"

func survivingPendingRecords(ctx context.Context, tx audit.Querier, pending pendingPracticeWrite) ([]pendingPracticeRecord, error) {
	var result []pendingPracticeRecord
	var lastUnit int64
	var released bool
	for _, row := range pending.records {
		if row.unit != lastUnit {
			if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock("+pendingUnitLock+")", pending.xid, row.unit).Scan(&released); err != nil {
				return nil, err
			}
			lastUnit = row.unit
		}
		if !released {
			result = append(result, row)
		}
	}
	return result, nil
}

func overlayPending(snapshot *Memory, pendingWrites []pendingPracticeWrite, recordSeq map[[2]string]int64) error {
	var runIndexes map[domain.ID]int
	for _, pending := range pendingWrites {
		for _, r := range pending.records {
			if r.del {
				switch r.kind {
				case "tag":
					delete(snapshot.tags, domain.ID(r.id))
				case "note_tag":
					delete(snapshot.noteTags, domain.ID(r.id))
				case "matter_marker":
					delete(snapshot.pinned, domain.ID(r.id))
				case "value":
					definition, recordID, _ := strings.Cut(r.id, "|")
					delete(snapshot.values, valueKey(domain.ID(definition), domain.ID(recordID)))
				}
				continue
			}
			if r.kind == "run" {
				recordSeq[[2]string{r.kind, r.id}] = r.seq
				var run ConflictRun
				if err := json.Unmarshal(r.body, &run); err != nil {
					return err
				}
				if runIndexes == nil {
					runIndexes = make(map[domain.ID]int, len(snapshot.runs))
					for i, existing := range snapshot.runs {
						runIndexes[existing.ID] = i
					}
				}
				if i, found := runIndexes[run.ID]; found {
					snapshot.runs[i] = run
				} else {
					runIndexes[run.ID] = len(snapshot.runs)
					snapshot.runs = append(snapshot.runs, run)
				}
				continue
			}
			if appendOnlyRecord(r.kind) {
				key := [2]string{r.kind, r.id}
				if _, exists := recordSeq[key]; exists {
					continue
				}
				recordSeq[key] = r.seq
			}
			if err := snapshot.restore(r.kind, r.id, r.body); err != nil {
				return err
			}
		}
	}
	if len(recordSeq) != 0 {
		compare := func(kind string, a, b domain.ID) int {
			return cmp.Compare(recordSeq[[2]string{kind, string(a)}], recordSeq[[2]string{kind, string(b)}])
		}
		slices.SortStableFunc(snapshot.audits, func(a, b storedAudit) int { return compare("audit", a.Entry.ID, b.Entry.ID) })
		slices.SortStableFunc(snapshot.events, func(a, b domain.Event) int { return compare("event", a.ID, b.ID) })
		slices.SortStableFunc(snapshot.closes, func(a, b CloseRecord) int { return compare("close", a.ID, b.ID) })
		slices.SortStableFunc(snapshot.runs, func(a, b ConflictRun) int { return compare("run", a.ID, b.ID) })
	}
	return nil
}

// adopt replaces every collection with f's under m's lock, so readers never see a torn swap.
func (m *Memory) adopt(f *Memory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contacts, m.addresses, m.emails, m.phones, m.tags = f.contacts, f.addresses, f.emails, f.phones, f.tags
	m.matters, m.parties, m.areas, m.counties = f.matters, f.parties, f.areas, f.counties
	m.referrals, m.notes, m.noteTags, m.conflicts, m.reviews = f.referrals, f.notes, f.noteTags, f.conflicts, f.reviews
	m.invoices, m.trust, m.times, m.users = f.invoices, f.trust, f.times, f.users
	m.audits, m.events = f.audits, f.events
	m.fields, m.values, m.markers, m.pinned, m.roles = f.fields, f.values, f.markers, f.pinned, f.roles
	m.closes, m.runs, m.checked = f.closes, f.runs, f.checked
	m.idx, m.gidx, m.sidx, m.keys, m.picks = nil, nil, nil, nil, nil
	// Pending idempotency reservations belong to requests still running in this process.
	for k, rec := range m.idem {
		if _, committed := f.idem[k]; rec.Pending && !committed {
			f.idem[k] = rec
		}
	}
	m.idem = f.idem
}

func into[T any](raw []byte, dst map[domain.ID]T) error {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	var probe struct{ ID domain.ID }
	if err := json.Unmarshal(raw, &probe); err != nil {
		return err
	}
	dst[probe.ID] = v
	return nil
}

func appendTo[T any](raw []byte, dst *[]T) error {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*dst = append(*dst, v)
	return nil
}

// restore puts one stored document back in place. It runs before the store is shared.
func (m *Memory) restore(kind, id string, raw []byte) error {
	switch kind {
	case "contact":
		return into(raw, m.contacts)
	case "address":
		return into(raw, m.addresses)
	case "email":
		return into(raw, m.emails)
	case "phone":
		return into(raw, m.phones)
	case "tag":
		return into(raw, m.tags)
	case "matter":
		return into(raw, m.matters)
	case "party":
		return into(raw, m.parties)
	case "area":
		return into(raw, m.areas)
	case "county":
		return into(raw, m.counties)
	case "referral":
		return into(raw, m.referrals)
	case "note":
		return into(raw, m.notes)
	case "note_tag":
		return into(raw, m.noteTags)
	case "conflict":
		return into(raw, m.conflicts)
	case "review":
		return into(raw, m.reviews)
	case "invoice":
		return into(raw, m.invoices)
	case "trust":
		return into(raw, m.trust)
	case "time":
		return into(raw, m.times)
	case "user":
		return into(raw, m.users)
	case "field":
		return into(raw, m.fields)
	case "marker":
		return into(raw, m.markers)
	case "matter_marker":
		return into(raw, m.pinned)
	case "party_role":
		return into(raw, m.roles)
	case "value":
		var v FieldValue
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		m.values[valueKey(v.DefinitionID, v.RecordID)] = v
	case "audit":
		return appendTo(raw, &m.audits)
	case "event":
		return appendTo(raw, &m.events)
	case "close":
		return appendTo(raw, &m.closes)
	case "run":
		return appendTo(raw, &m.runs)
	case "checked":
		var at time.Time
		if err := json.Unmarshal(raw, &at); err != nil {
			return err
		}
		m.checked[domain.ID(id)] = at
	case "idem":
		var rec idemRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		// A reservation that never completed died with its process; release the key.
		if !rec.Pending {
			m.idem[id] = rec
		}
	case "wall":
		// An old core can persist an obsolete wall row during the update.
		// Ignore it on both initial load and reload.
		return nil
	default:
		return fmt.Errorf("unknown kind")
	}
	return nil
}

// unit collects the rows of one service mutation until it commits.
type unit struct {
	setupErr         error
	readOnlyReplay   bool
	blockedByPending bool
	d                *Durable
	recs             []record
	audits           []domain.AuditEntry
	// pre runs inside the unit's commit transaction before its rows are written (InTx).
	pre []func(context.Context) error
	// noGoHit is published to Memory only after the sealing transaction commits.
	noGoHit *Hit
}

type unitKey struct{}

type finishIdempotencyKey struct{}
type finishNoGoKey struct{}

func (d *Durable) unitOf(ctx context.Context) *unit {
	u, _ := ctx.Value(unitKey{}).(*unit)
	if u == nil || u.d != d {
		return nil
	}
	return u
}

// Different rows can participate in one invariant, such as the primary
// email for a contact or the next matter number. Defer independent writes
// while a joined transaction can still change those invariants.
func (d *Durable) hasForeignPending(tx *sql.Tx) bool {
	for _, pending := range d.pending {
		if pending.tx != tx {
			return true
		}
	}
	return false
}

type mixedCustomReservationKey struct{}

type mixedCustomReservation struct {
	targets  map[domain.ID]struct{}
	contacts map[domain.ID]struct{}
}

// Reserve local validation inputs while the module request is in flight.
// Unrelated ordinary writes can continue without waiting for the module.
func (d *Durable) reserveMixedCustomBatch(ctx context.Context, items []CustomWrite) (context.Context, func(), error) {
	d.wmu.Lock()
	defer d.wmu.Unlock()
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if d.mixedCustomBatch != nil || d.noGoInFlight != int(0) || len(d.pending) != 0 {
		return ctx, nil, pendingWriteConflict()
	}
	reservation := &mixedCustomReservation{targets: map[domain.ID]struct{}{}, contacts: map[domain.ID]struct{}{}}
	for _, item := range items {
		reservation.targets[item.Target.RecordID] = struct{}{}
		if item.Target.RecordType == RecordContact {
			reservation.contacts[item.Target.RecordID] = struct{}{}
		}
		for _, value := range item.Values {
			if id, err := domain.ParseID(strings.TrimSpace(value.Value)); err == nil {
				reservation.contacts[id] = struct{}{}
			}
		}
	}
	for id := range reservation.contacts {
		reservation.targets[id] = struct{}{}
		for _, party := range d.Memory.Parties("", id) {
			reservation.targets[party.MatterID] = struct{}{}
		}
	}
	d.mixedCustomBatch = reservation
	return context.WithValue(ctx, mixedCustomReservationKey{}, reservation), func() {
		d.wmu.Lock()
		d.mixedCustomBatch = nil
		d.wmu.Unlock()
	}, nil
}

// No-Go must be able to finish its sealing hook after refunding and notifying
// the client. It and mixed-batch forwarding cannot hold admission together.
func (d *Durable) reserveNoGo(ctx context.Context, hit domain.ID) (func(), error) {
	if d.unitOf(ctx) != nil || audit.Tx(ctx, d.db) != nil {
		return nil, ErrTransactionOpen
	}
	d.wmu.Lock()
	defer d.wmu.Unlock()
	if d.mixedCustomBatch != nil || len(d.pending) != 0 || d.noGoInFlight != int(0) {
		return nil, pendingWriteConflict()
	}
	d.noGoInFlight++
	d.noGoHit = hit
	return func() {
		d.wmu.Lock()
		d.noGoInFlight--
		d.noGoHit = ""
		d.wmu.Unlock()
	}, nil
}

func (d *Durable) blocksJoinedWrite(tx *sql.Tx) bool {
	return tx != nil && (d.mixedCustomBatch != nil || d.noGoInFlight != int(0))
}

// While a No-Go is delivering its notice, keep its possible recipients stable.
func (d *Durable) noGoBlocksRecipientWrite(rows []record) bool {
	if d.noGoInFlight == int(0) {
		return false
	}
	for _, row := range rows {
		switch row.kind {
		case "party", "contact", "email":
			return true
		}
	}
	return false
}

func (d *Durable) mixedCustomBlocksWrite(ctx context.Context, rows []record, hooks []func(context.Context) error) bool {
	reservation := d.mixedCustomBatch
	if reservation == nil || ctx.Value(mixedCustomReservationKey{}) == reservation {
		return false
	}
	if len(hooks) != 0 {
		return true
	}
	for _, row := range rows {
		var id domain.ID
		switch row.kind {
		case "field":
			return true
		case "matter", "contact":
			id = domain.ID(row.id)
		case "party":
			// Moving a party can change access to its former or new contact.
			if len(reservation.contacts) != 0 {
				return true
			}
		case "value":
			_, recordID, _ := strings.Cut(row.id, "|")
			id = domain.ID(recordID)
		}
		if _, reserved := reservation.targets[id]; reserved {
			return true
		}
	}
	return false
}

// Begin starts a unit of work for one service mutation. Store writes made with the
// returned context are applied to Memory and buffered; done(err) commits them all in one
// transaction when err is nil, and otherwise discards them by reloading Memory. done
// returns the commit error, or err. A nested Begin joins the outer unit.
func (d *Durable) Begin(ctx context.Context) (context.Context, func(error) error) {
	if d.unitOf(ctx) != nil {
		return ctx, func(err error) error { return err }
	}
	startupErr := d.joinPracticeStartup(ctx)
	if !d.wmu.TryLock() {
		noteMutationWait()
		d.wmu.Lock()
	}
	var blockedByPending bool
	if startupErr == nil {
		tx := audit.Tx(ctx, d.db)
		blockedByPending = !d.blocksJoinedWrite(tx) && ctx.Value(finishIdempotencyKey{}) == nil && d.hasForeignPending(tx)
		if d.blocksJoinedWrite(tx) || blockedByPending {
			startupErr = pendingWriteConflict()
		} else {
			startupErr = d.refreshJoinedWrite(ctx, tx)
		}
	}
	u := &unit{d: d, setupErr: startupErr, blockedByPending: blockedByPending}
	return context.WithValue(ctx, unitKey{}, u), func(err error) error {
		defer d.wmu.Unlock()
		if startupErr != nil {
			if u.readOnlyReplay && len(u.recs) == 0 && len(u.audits) == 0 && len(u.pre) == 0 {
				return err
			}
			return startupErr
		}
		if err != nil {
			if len(u.recs) > 0 || len(u.audits) > 0 {
				d.reload(ctx)
			}
			return err
		}
		if err := d.commitWith(ctx, u.recs, u.audits, u.pre); err != nil {
			return err
		}
		if u.noGoHit != nil {
			return d.Memory.SaveHit(context.WithoutCancel(ctx), *u.noGoHit)
		}
		return nil
	}
}

// Pool is the database this store commits on. Callers that join the store's
// transaction through audit.WithTx must pass this pool so the transaction
// identity matches.
func (d *Durable) Pool() *sql.DB {
	if d == nil {
		return nil
	}
	return d.db
}

// InTx runs fn in the transaction that stores the current unit, before its rows, so a
// write outside practice_records (a merge relinking module rows) commits or rolls back
// with the unit. fn finds the transaction with audit.Tx(ctx, pool). Outside a unit fn runs
// in a transaction of its own.
func (d *Durable) InTx(ctx context.Context, fn func(context.Context) error) error {
	if u := d.unitOf(ctx); u != nil {
		if u.setupErr != nil {
			return u.setupErr
		}
		u.pre = append(u.pre, fn)
		return nil
	}
	return audit.WithTx(ctx, d.db, fn)
}

// reload discards a failed unit's Memory changes by loading Memory from Postgres again.
// When that load fails, Memory may still hold a write that was never stored, so the core
// stops instead of serving it. Compose restarts it, and the new process loads the stored
// state or does not start until Postgres is back.
func (d *Durable) reload(ctx context.Context) {
	var err error
	if len(d.pending) == 0 {
		err = d.load(context.WithoutCancel(ctx))
	} else {
		err = d.recoverCommit(ctx, false, nil, "")
	}
	if err != nil {
		stopUnstored(fmt.Errorf("practice: memory may hold a write Postgres did not store and cannot be reloaded: %w", err))
	}
}

// ErrTransactionOpen means Transact was asked to join a transaction or unit that
// this call does not own.
var ErrTransactionOpen = errors.New("practice: transaction already open")

// mutationWaitObserver runs when Transact finds the mutation exclusion already
// held, before this call waits for it.
var mutationWaitObserver atomic.Value

type mutationWaitFunc func()

// SetMutationWaitObserver installs fn for the next contended Transact. The
// returned function restores the previous observer.
func SetMutationWaitObserver(fn func()) func() {
	previous, _ := mutationWaitObserver.Load().(mutationWaitFunc)
	if fn == nil {
		fn = func() {}
	}
	mutationWaitObserver.Store(mutationWaitFunc(fn))
	return func() {
		if previous == nil {
			mutationWaitObserver.Store(mutationWaitFunc(func() {}))
			return
		}
		mutationWaitObserver.Store(previous)
	}
}

func noteMutationWait() {
	fn, _ := mutationWaitObserver.Load().(mutationWaitFunc)
	if fn != nil {
		fn()
	}
}

// Transact runs fn with a practice service whose writes are private until
// PostgreSQL commits. The original service continues to read committed state
// while the transaction is open. The mutation lock excludes competing writes
// through commit and publication of the private state.
func (d *Durable) Transact(ctx context.Context, service *Service, fn func(context.Context, *Service) error) error {
	return d.transact(ctx, service, fn, false)
}

// transactAuditSnapshot gives an export a committed view and records its
// audit before releasing the mutation lock. Only the new audit rows are
// added to the live store.
func (d *Durable) transactAuditSnapshot(ctx context.Context, service *Service, fn func(context.Context, *Service) error) error {
	return d.transact(ctx, service, fn, true)
}

func (d *Durable) transact(ctx context.Context, service *Service, fn func(context.Context, *Service) error, auditOnly bool) error {
	if fn == nil || service == nil || service.db != d || audit.Tx(ctx, d.db) != nil || d.unitOf(ctx) != nil {
		return ErrTransactionOpen
	}
	if !d.wmu.TryLock() {
		noteMutationWait()
		d.wmu.Lock()
	}
	defer d.wmu.Unlock()
	private := &Durable{db: d.db, ledger: d.ledger, users: d.users, project: d.project, pending: d.pending, noGoHit: d.noGoHit}
	if err := private.load(ctx); err != nil {
		return err
	}
	private.seq = max(private.seq, d.seq)
	local := *service
	local.db = private
	if _, ok := local.Policy.Matters.(matterSource); ok {
		local.Policy.Matters = matterSource{&local}
	}
	u := &unit{d: private}
	var snapshotAudits []storedAudit
	if !auditOnly {
		var zero int64
		d.pendingSnapshots.Add(zero + 1)
		defer d.pendingSnapshots.Add(zero - 1)
	}
	if err := audit.WithTx(context.WithValue(ctx, unitKey{}, u), d.db, func(ctx context.Context) error {
		if err := fn(ctx, &local); err != nil {
			return err
		}
		if auditOnly {
			if len(u.pre) != 0 {
				return errors.New("practice: export snapshot cannot run write hooks")
			}
			for _, record := range u.recs {
				row, ok := record.body.(storedAudit)
				if !ok || record.kind != "audit" || record.del {
					return errors.New("practice: export snapshot accepts audit records only")
				}
				snapshotAudits = append(snapshotAudits, row)
			}
		}
		if d.pendingBlocksWrite(ctx, nil, u.recs, u.pre) || d.mixedCustomBlocksWrite(ctx, u.recs, u.pre) || d.noGoBlocksRecipientWrite(u.recs) {
			return pendingWriteConflict()
		}
		if err := lockPracticeCommit(ctx, audit.Conn(ctx, d.db)); err != nil {
			return err
		}
		return private.persistUnit(ctx, u.recs, u.audits, u.pre, nil)
	}); err != nil {
		if audit.CommitOutcomeUnknown(err) {
			if recoveryErr := d.recoverCommit(ctx, auditOnly, snapshotAudits, ""); recoveryErr != nil {
				stopUnstored(fmt.Errorf("practice: cannot reload after an uncertain commit: %w", recoveryErr))
			}
		}
		return err
	}
	if len(u.recs) > 0 || len(u.audits) > 0 {
		if auditOnly {
			d.Memory.mu.Lock()
			d.Memory.audits = append(d.Memory.audits, snapshotAudits...)
			d.Memory.mu.Unlock()
		} else if len(d.pending) == 0 {
			d.publishClientRows(u.recs)
			d.Memory.adopt(private.Memory)
		} else {
			d.reload(ctx)
		}
		d.seq = max(d.seq, private.seq)
	}
	return nil
}

// lockPracticeCommit stays held until PostgreSQL resolves this transaction.
func lockPracticeCommit(ctx context.Context, tx audit.Querier) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('togavsu.practice.commit', 0))`)
	return err
}

// Startup takes this lock exclusively. Joined writers share it so regular
// practice transactions and open joined writers can still run concurrently.
const practiceStartupLock = `hashtextextended('togavsu.practice.startup', 0)`

func (d *Durable) joinPracticeStartup(ctx context.Context) error {
	if tx := audit.Tx(ctx, d.db); tx != nil {
		_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(`+practiceStartupLock+`)`)
		return err
	}
	return nil
}

func lockJoinedPracticeCommit(ctx context.Context, tx audit.Querier, xid string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('togavsu.practice.joined:' || $1::text, 0))`, xid)
	return err
}

// commitRecoveryTimeout caps the period during which uncertain state can block writers.
func commitRecoveryTimeout() time.Duration { return time.Minute }

// recoverCommit takes a fresh snapshot after the relevant transaction resolves.
// The caller holds the in-process mutation lock.
func (d *Durable) recoverCommit(ctx context.Context, auditOnly bool, snapshotAudits []storedAudit, finishedXID string) error {
	recovery, cancel := context.WithTimeout(audit.Detach(context.WithoutCancel(ctx)), commitRecoveryTimeout())
	defer cancel()
	return d.withResolvedPracticeCommit(recovery, false, func(ctx context.Context, tx audit.Querier) error {
		if finishedXID != "" {
			if err := lockJoinedPracticeCommit(ctx, tx, finishedXID); err != nil {
				return err
			}
		}
		if !auditOnly {
			var unresolved []pendingPracticeWrite
			for _, pending := range d.pending {
				var inProgress bool
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(pg_xact_status($1::xid8) = 'in progress', false)`, pending.xid).Scan(&inProgress); err != nil {
					return err
				}
				if !inProgress {
					continue
				}
				current, err := survivingPendingRecords(ctx, tx, pending)
				if err != nil {
					return err
				}
				pending.records = current
				unresolved = append(unresolved, pending)
			}
			if err := d.loadSnapshot(ctx, tx, unresolved); err != nil {
				return err
			}
			d.pending = unresolved
			return nil
		}
		// An export owns only its audit rows. Other transactions can have
		// live edits that have not reached a committed snapshot yet.
		for _, row := range snapshotAudits {
			var seq int64
			err := tx.QueryRowContext(ctx, `SELECT seq FROM practice_records WHERE kind = 'audit' AND id = $1`, row.Entry.ID).Scan(&seq)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			d.Memory.mu.Lock()
			d.Memory.audits = append(d.Memory.audits, row)
			d.Memory.mu.Unlock()
			d.seq = max(d.seq, seq)
		}
		return nil
	})
}

func (d *Durable) withResolvedPracticeCommit(ctx context.Context, startup bool, read func(context.Context, audit.Querier) error) error {
	return audit.WithTx(ctx, d.db, func(ctx context.Context) error {
		tx := audit.Conn(ctx, d.db)
		if _, err := tx.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); err != nil {
			return err
		}
		// A joined writer can invoke a practice-owned transaction while open.
		// Let joined writers finish before holding the practice commit lock.
		if startup {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(`+practiceStartupLock+`)`); err != nil {
				return err
			}
		}
		if err := lockPracticeCommit(ctx, tx); err != nil {
			return err
		}
		return read(ctx, tx)
	})
}

// Reload discards Memory changes whose Postgres rows another service's transaction rolled
// back. A unit that joins that transaction (audit.WithTx) commits its rows inside it, so a
// later failure there undoes the rows but not the Memory change.
func (d *Durable) Reload(ctx context.Context) {
	d.wmu.Lock()
	defer d.wmu.Unlock()
	d.reload(ctx)
}

// stopUnstored ends the process; tests replace it to observe the stop.
var stopUnstored = func(err error) { log.Fatal(err) }

// write runs op on Memory, then commits recs (computed after op) and any audit rows. Inside
// a unit the rows are buffered for the unit's commit instead.
func (d *Durable) write(ctx context.Context, op func() error, recs func() []record, audits []domain.AuditEntry) error {
	return d.writeUnit(ctx, op, recs, audits, false)
}

func (d *Durable) writeUnit(ctx context.Context, op func() error, recs func() []record, audits []domain.AuditEntry, canFinishWhilePending bool, planned ...record) error {
	u := d.unitOf(ctx)
	if u == nil {
		if err := d.joinPracticeStartup(ctx); err != nil {
			return err
		}
		d.wmu.Lock()
		defer d.wmu.Unlock()
		tx := audit.Tx(ctx, d.db)
		if d.blocksJoinedWrite(tx) || (!canFinishWhilePending && d.hasForeignPending(tx)) {
			return pendingWriteConflict()
		}
		if err := d.refreshJoinedWrite(ctx, tx); err != nil {
			return err
		}
	} else if u.setupErr != nil {
		return u.setupErr
	}
	// Known writes can be refused before changing Memory, which is also
	// read by callers that do not take the mutation lock.
	if d.mixedCustomBlocksWrite(ctx, planned, nil) || d.noGoBlocksRecipientWrite(planned) {
		return pendingWriteConflict()
	}
	if err := op(); err != nil {
		return err
	}
	var list []record
	if recs != nil {
		list = recs()
	}
	if u != nil {
		u.recs = append(u.recs, list...)
		u.audits = append(u.audits, audits...)
		return nil
	}
	return d.commit(ctx, list, audits)
}

// refreshJoinedWrite revisits the transaction's rows before a new mutation,
// since the caller may have rolled back to a savepoint.
func (d *Durable) refreshJoinedWrite(ctx context.Context, tx *sql.Tx) error {
	if tx == nil || !slices.ContainsFunc(d.pending, func(pending pendingPracticeWrite) bool { return pending.tx == tx }) {
		return nil
	}
	return d.recoverCommit(ctx, false, nil, "")
}

// commit stores list and appends audits to audit_log in one transaction. The caller holds wmu.
func (d *Durable) commit(ctx context.Context, list []record, audits []domain.AuditEntry) error {
	return d.commitWith(ctx, list, audits, nil)
}

// These rows can finish durable work already performed elsewhere. Disjoint
// keys do not depend on the pending write; the same key still must wait.
func (d *Durable) pendingBlocksWrite(ctx context.Context, tx *sql.Tx, list []record, pre []func(context.Context) error) bool {
	if !d.hasForeignPending(tx) {
		return false
	}
	if len(pre) != 0 {
		return true
	}
	for _, row := range list {
		if row.del {
			return true
		}
		switch row.kind {
		case "audit", "invoice", "trust", "idem":
		case "marker":
			if d.hasForeignRecord(tx, "marker", "") {
				return true
			}
		case "run":
			if ctx.Value(finishNoGoKey{}) == nil {
				return true
			}
		default:
			return true
		}
		for _, pending := range d.pending {
			if pending.tx != tx && slices.ContainsFunc(pending.records, func(prior pendingPracticeRecord) bool {
				return row.kind == prior.kind && row.id == prior.id
			}) {
				return true
			}
		}
	}
	return false
}

func pendingWriteConflict() error {
	return domain.Conflict("Another practice transaction is still in progress. Retry after it finishes.")
}

// commitWith is commit that first runs pre in the same transaction (InTx).
func (d *Durable) commitWith(ctx context.Context, list []record, audits []domain.AuditEntry, pre []func(context.Context) error) error {
	if len(list) == 0 && len(audits) == 0 && len(pre) == 0 {
		return nil
	}
	tx := audit.Tx(ctx, d.db)
	if d.pendingBlocksWrite(ctx, tx, list, pre) || d.mixedCustomBlocksWrite(ctx, list, pre) || d.noGoBlocksRecipientWrite(list) {
		d.reload(ctx)
		return pendingWriteConflict()
	}
	if tx != nil {
		var persisted []pendingPracticeRecord
		err := d.persistUnit(ctx, list, audits, pre, &persisted)
		if err == nil && len(persisted) != 0 {
			err = d.trackPending(ctx, tx, persisted)
		}
		if err != nil {
			d.reload(ctx)
		}
		return err
	}
	var zero int64
	d.pendingSnapshots.Add(zero + 1)
	defer d.pendingSnapshots.Add(zero - 1)
	err := audit.WithTx(ctx, d.db, func(ctx context.Context) error {
		if err := lockPracticeCommit(ctx, audit.Conn(ctx, d.db)); err != nil {
			return err
		}
		return d.persistUnit(ctx, list, audits, pre, nil)
	})
	if audit.CommitOutcomeUnknown(err) {
		if recoveryErr := d.recoverCommit(ctx, false, nil, ""); recoveryErr != nil {
			stopUnstored(fmt.Errorf("practice: cannot reload after an uncertain commit: %w", recoveryErr))
		}
	} else if err != nil {
		d.reload(ctx)
	} else {
		d.publishClientRows(list)
	}
	return err
}

func (d *Durable) trackPending(ctx context.Context, tx *sql.Tx, list []pendingPracticeRecord) error {
	idx := slices.IndexFunc(d.pending, func(pending pendingPracticeWrite) bool { return pending.tx == tx })
	var xid string
	if err := tx.QueryRowContext(ctx, `SELECT pg_current_xact_id()::text`).Scan(&xid); err != nil {
		return err
	}
	// Use a separate lock so recovery can wait for this joined transaction
	// without blocking on any other open joined writes.
	if err := lockJoinedPracticeCommit(ctx, tx, xid); err != nil {
		return err
	}
	d.pendingUnitSeq++
	unit := d.pendingUnitSeq
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock("+pendingUnitLock+")", xid, unit); err != nil {
		return err
	}
	for i := range list {
		list[i].unit = unit
	}
	const notFound = -1
	if idx != notFound {
		d.pending[idx].records = append(d.pending[idx].records, list...)
		return nil
	}
	d.pending = append(d.pending, pendingPracticeWrite{tx: tx, xid: xid, records: list})
	var zero int64
	d.pendingSnapshots.Add(zero + 1)
	audit.OnFinishResult(ctx, tx, func(after context.Context, _ bool) {
		defer d.pendingSnapshots.Add(zero - 1)
		d.wmu.Lock()
		defer d.wmu.Unlock()
		d.pending = slices.DeleteFunc(d.pending, func(item pendingPracticeWrite) bool {
			return item.tx == tx
		})
		// Even an acknowledged outer commit can have rolled back a savepoint.
		if err := d.recoverCommit(after, false, nil, xid); err != nil {
			stopUnstored(fmt.Errorf("practice: cannot reconcile a finished joined transaction: %w", err))
		}
	})
	return nil
}

func (d *Durable) persistUnit(ctx context.Context, list []record, audits []domain.AuditEntry, pre []func(context.Context) error, persisted *[]pendingPracticeRecord) error {
	if len(list) == 0 && len(audits) == 0 && len(pre) == 0 {
		return nil
	}
	return audit.WithTx(ctx, d.db, func(ctx context.Context) error {
		for _, fn := range pre {
			if err := fn(ctx); err != nil {
				return err
			}
		}
		tx := audit.Tx(ctx, d.db)
		for _, r := range list {
			if r.del {
				if _, err := tx.ExecContext(ctx, `DELETE FROM practice_records WHERE kind = $1 AND id = $2`, r.kind, r.id); err != nil {
					return err
				}
				if persisted != nil {
					*persisted = append(*persisted, pendingPracticeRecord{kind: r.kind, id: r.id, del: true})
				}
				continue
			}
			body, err := json.Marshal(r.body)
			if err != nil {
				return err
			}
			d.seq++
			const upsert = `INSERT INTO practice_records (kind, id, seq, body) VALUES ($1, $2, $3, $4)
				ON CONFLICT (kind, id) DO UPDATE SET body = EXCLUDED.body`
			if persisted == nil {
				if _, err := tx.ExecContext(ctx, upsert, r.kind, r.id, d.seq, string(body)); err != nil {
					return err
				}
				continue
			}
			var seq int64
			if err := tx.QueryRowContext(ctx, upsert+" RETURNING seq", r.kind, r.id, d.seq, string(body)).Scan(&seq); err != nil {
				return err
			}
			*persisted = append(*persisted, pendingPracticeRecord{kind: r.kind, id: r.id, body: body, seq: seq})
		}
		if d.project {
			if err := projectRows(ctx, tx, list); err != nil {
				return err
			}
		}
		for _, row := range audits {
			if err := d.ledger.Append(ctx, row); err != nil {
				return err
			}
		}
		return nil
	})
}

func simple(ctx context.Context, d *Durable, op func() error, recs ...record) error {
	return d.writeUnit(ctx, op, func() []record { return recs }, nil, false, recs...)
}

// User prefers the identity users table, so practice sees the signed-in staff.
func (d *Durable) User(ctx context.Context, id domain.ID) (domain.User, error) {
	memo, ok := ctx.Value(settingsMemoKey{}).(*settingsMemo)
	if !ok {
		return d.user(ctx, id)
	}
	memo.mu.Lock()
	u, hit := memo.users[id]
	memo.mu.Unlock()
	if !hit {
		u.row, u.err = d.user(ctx, id)
		memo.mu.Lock()
		memo.users[id] = u
		memo.mu.Unlock()
	}
	return u.row, u.err
}

func (d *Durable) user(ctx context.Context, id domain.ID) (domain.User, error) {
	if d.users != nil {
		if row, err := d.users(ctx, id); err == nil {
			return row, nil
		}
	}
	return d.Memory.User(ctx, id)
}

func (d *Durable) PutUser(ctx context.Context, row domain.User) error {
	return simple(ctx, d, func() error { return d.Memory.PutUser(ctx, row) }, put("user", row.ID, row))
}
func (d *Durable) InsertContact(ctx context.Context, row domain.Contact) error {
	return simple(ctx, d, func() error { return d.Memory.InsertContact(ctx, row) }, put("contact", row.ID, row))
}
func (d *Durable) UpdateContact(ctx context.Context, row domain.Contact) error {
	previous, err := d.Memory.Contact(ctx, row.ID)
	if err != nil {
		return err
	}
	row.CreatedModuleID, row.CreatedWorkflowID = previous.CreatedModuleID, previous.CreatedWorkflowID
	return simple(ctx, d, func() error { return d.Memory.UpdateContact(ctx, row) }, put("contact", row.ID, row))
}
func (d *Durable) InsertAddress(ctx context.Context, row domain.ContactAddress) error {
	return simple(ctx, d, func() error { return d.Memory.InsertAddress(ctx, row) }, put("address", row.ID, row))
}
func (d *Durable) UpdateAddress(ctx context.Context, row domain.ContactAddress) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateAddress(ctx, row) }, put("address", row.ID, row))
}
func (d *Durable) InsertEmail(ctx context.Context, row domain.ContactEmail) error {
	return simple(ctx, d, func() error { return d.Memory.InsertEmail(ctx, row) }, put("email", row.ID, row))
}
func (d *Durable) UpdateEmail(ctx context.Context, row domain.ContactEmail) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateEmail(ctx, row) }, put("email", row.ID, row))
}
func (d *Durable) InsertPhone(ctx context.Context, row domain.ContactPhone) error {
	return simple(ctx, d, func() error { return d.Memory.InsertPhone(ctx, row) }, put("phone", row.ID, row))
}
func (d *Durable) UpdatePhone(ctx context.Context, row domain.ContactPhone) error {
	return simple(ctx, d, func() error { return d.Memory.UpdatePhone(ctx, row) }, put("phone", row.ID, row))
}
func (d *Durable) InsertTag(ctx context.Context, row domain.ContactTag) error {
	return simple(ctx, d, func() error { return d.Memory.InsertTag(ctx, row) }, put("tag", row.ID, row))
}
func (d *Durable) UpdateTag(ctx context.Context, row domain.ContactTag) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateTag(ctx, row) }, put("tag", row.ID, row))
}
func (d *Durable) DeleteTag(ctx context.Context, id domain.ID) error {
	return simple(ctx, d, func() error { return d.Memory.DeleteTag(ctx, id) }, drop("tag", id))
}

func (d *Durable) InsertMatter(ctx context.Context, row domain.Matter, assign func([]string) (string, error)) (domain.Matter, error) {
	var out domain.Matter
	err := d.writeUnit(ctx, func() error {
		var err error
		out, err = d.Memory.InsertMatter(ctx, row, assign)
		return err
	}, func() []record { return []record{put("matter", out.ID, out)} }, nil, false, put("matter", row.ID, row))
	return out, err
}
func (d *Durable) UpdateMatter(ctx context.Context, row domain.Matter) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateMatter(ctx, row) }, put("matter", row.ID, row))
}
func (d *Durable) InsertParty(ctx context.Context, row domain.MatterParty) error {
	return simple(ctx, d, func() error { return d.Memory.InsertParty(ctx, row) }, put("party", row.ID, row))
}
func (d *Durable) UpdateParty(ctx context.Context, row domain.MatterParty) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateParty(ctx, row) }, put("party", row.ID, row))
}

func (d *Durable) InsertArea(ctx context.Context, row domain.PracticeArea) error {
	return simple(ctx, d, func() error { return d.Memory.InsertArea(ctx, row) }, put("area", row.ID, row))
}
func (d *Durable) UpdateArea(ctx context.Context, row domain.PracticeArea) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateArea(ctx, row) }, put("area", row.ID, row))
}
func (d *Durable) InsertCounty(ctx context.Context, row domain.County) error {
	return simple(ctx, d, func() error { return d.Memory.InsertCounty(ctx, row) }, put("county", row.ID, row))
}
func (d *Durable) UpdateCounty(ctx context.Context, row domain.County) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateCounty(ctx, row) }, put("county", row.ID, row))
}
func (d *Durable) InsertReferral(ctx context.Context, row domain.ReferralSource) error {
	return simple(ctx, d, func() error { return d.Memory.InsertReferral(ctx, row) }, put("referral", row.ID, row))
}
func (d *Durable) UpdateReferral(ctx context.Context, row domain.ReferralSource) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateReferral(ctx, row) }, put("referral", row.ID, row))
}
func (d *Durable) InsertNote(ctx context.Context, row domain.Note) error {
	return simple(ctx, d, func() error { return d.Memory.InsertNote(ctx, row) }, put("note", row.ID, row))
}
func (d *Durable) UpdateNote(ctx context.Context, row domain.Note) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateNote(ctx, row) }, put("note", row.ID, row))
}
func (d *Durable) InsertNoteTag(ctx context.Context, row domain.NoteTag) error {
	return simple(ctx, d, func() error { return d.Memory.InsertNoteTag(ctx, row) }, put("note_tag", row.ID, row))
}
func (d *Durable) DeleteNoteTag(ctx context.Context, id domain.ID) error {
	return simple(ctx, d, func() error { return d.Memory.DeleteNoteTag(ctx, id) }, drop("note_tag", id))
}

func (d *Durable) ReplaceNoteTags(ctx context.Context, note domain.ID, rows []domain.NoteTag) error {
	var recs []record
	return d.write(ctx, func() error {
		for _, old := range d.Memory.NoteTags(note) {
			recs = append(recs, drop("note_tag", old.ID))
		}
		return d.Memory.ReplaceNoteTags(ctx, note, rows)
	}, func() []record {
		for _, row := range rows {
			recs = append(recs, put("note_tag", row.ID, row))
		}
		return recs
	}, nil)
}

func (d *Durable) InsertConflict(ctx context.Context, row domain.ConflictRecord) error {
	return simple(ctx, d, func() error { return d.Memory.InsertConflict(ctx, row) }, put("conflict", row.ID, row))
}
func (d *Durable) UpdateConflict(ctx context.Context, row domain.ConflictRecord) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateConflict(ctx, row) }, put("conflict", row.ID, row))
}
func (d *Durable) InsertReview(ctx context.Context, row domain.ConflictReview) error {
	return simple(ctx, d, func() error { return d.Memory.InsertReview(ctx, row) }, put("review", row.ID, row))
}
func (d *Durable) PutInvoice(ctx context.Context, row domain.Invoice) error {
	mirror := put("invoice", row.ID, row)
	return d.writeUnit(ctx, func() error { return d.Memory.PutInvoice(ctx, row) },
		func() []record { return []record{mirror} }, nil, true, mirror)
}
func (d *Durable) PutTrust(ctx context.Context, row domain.TrustBalance) error {
	mirror := put("trust", row.ID, row)
	return d.writeUnit(ctx, func() error { return d.Memory.PutTrust(ctx, row) },
		func() []record { return []record{mirror} }, nil, true, mirror)
}
func (d *Durable) PutTime(ctx context.Context, row domain.TimeEntry) error {
	return simple(ctx, d, func() error { return d.Memory.PutTime(ctx, row) }, put("time", row.ID, row))
}

// AppendAudit stores the practice view of each row and appends the entry to audit_log
// in the same transaction, so every practice write is in the shared ledger.
func (d *Durable) AppendAudit(ctx context.Context, rows []storedAudit, events []domain.Event) error {
	recs := make([]record, 0, len(rows)+len(events))
	entries := make([]domain.AuditEntry, 0, len(rows))
	for _, row := range rows {
		recs = append(recs, put("audit", row.Entry.ID, row))
		entries = append(entries, row.Entry)
	}
	for _, ev := range events {
		recs = append(recs, put("event", ev.ID, ev))
	}
	return d.writeUnit(ctx, func() error { return d.Memory.AppendAudit(ctx, rows, events) }, func() []record { return recs }, entries, len(events) == 0)
}

func (d *Durable) PutField(ctx context.Context, row FieldDef) error {
	return simple(ctx, d, func() error { return d.Memory.PutField(ctx, row) }, put("field", row.ID, row))
}
func (d *Durable) PutValue(ctx context.Context, row FieldValue) error {
	return simple(ctx, d, func() error { return d.Memory.PutValue(ctx, row) },
		record{kind: "value", id: string(row.DefinitionID) + "|" + string(row.RecordID), body: row})
}

func (d *Durable) DeleteValues(ctx context.Context, recordID domain.ID) (err error) {
	ctx, done := d.Begin(ctx)
	defer func() { err = done(err) }()
	rows := d.Memory.Values(recordID)
	recs := make([]record, 0, len(rows))
	for _, row := range rows {
		recs = append(recs, record{kind: "value", id: string(row.DefinitionID) + "|" + string(row.RecordID), del: true})
	}
	return simple(ctx, d, func() error { return d.Memory.DeleteValues(ctx, recordID) }, recs...)
}

func (d *Durable) EnsureMarkers(ctx context.Context, labels []string, at time.Time, actor domain.ID, ids func() (domain.ID, error)) error {
	// Every matter view calls this; when each label already has its marker there is
	// nothing to store, so skip the transaction.
	all := true
	for _, label := range labels {
		if _, ok := d.Memory.MarkerByLabel(label); !ok {
			all = false
			break
		}
	}
	if all {
		return ready(ctx)
	}
	var recs []record
	return d.writeUnit(ctx, func() error {
		if d.hasForeignRecord(audit.Tx(ctx, d.db), "marker", "") {
			// A read can use the current marker catalog. Defer materialization
			// until the other writer's label changes have settled.
			return nil
		}
		var missingLabels []string
		for _, label := range labels {
			if _, ok := d.Memory.MarkerByLabel(label); !ok {
				missingLabels = append(missingLabels, label)
			}
		}
		if err := d.Memory.EnsureMarkers(ctx, missingLabels, at, actor, ids); err != nil {
			return err
		}
		for _, label := range missingLabels {
			if row, ok := d.Memory.MarkerByLabel(label); ok {
				recs = append(recs, put("marker", row.ID, row))
			}
		}
		return nil
	}, func() []record { return recs }, nil, true)
}

func (d *Durable) PutMatterMarker(ctx context.Context, row MatterMarker) error {
	return simple(ctx, d, func() error { return d.Memory.PutMatterMarker(ctx, row) }, put("matter_marker", row.ID, row))
}
func (d *Durable) UpdateMatterMarker(ctx context.Context, row MatterMarker) error {
	return simple(ctx, d, func() error { return d.Memory.UpdateMatterMarker(ctx, row) }, put("matter_marker", row.ID, row))
}
func (d *Durable) PutMarker(ctx context.Context, row MarkerDef) error {
	return simple(ctx, d, func() error { return d.Memory.PutMarker(ctx, row) }, put("marker", row.ID, row))
}
func (d *Durable) PutPartyRole(ctx context.Context, row PartyRoleDef) error {
	return simple(ctx, d, func() error { return d.Memory.PutPartyRole(ctx, row) }, put("party_role", row.ID, row))
}
func (d *Durable) AppendClose(ctx context.Context, row CloseRecord) error {
	return simple(ctx, d, func() error { return d.Memory.AppendClose(ctx, row) }, put("close", row.ID, row))
}
func (d *Durable) AppendRun(ctx context.Context, row ConflictRun) error {
	return simple(ctx, d, func() error { return d.Memory.AppendRun(ctx, row) }, put("run", row.ID, row))
}

func (d *Durable) SaveHit(ctx context.Context, hit Hit) error {
	if hit.NoGo != nil && d.unitOf(ctx) == nil {
		ctx = context.WithValue(ctx, finishNoGoKey{}, true)
	}
	return d.writeUnit(ctx, func() error { return d.Memory.SaveHit(ctx, hit) }, func() []record {
		run, _, ok := d.Memory.FindHit(hit.ID)
		if !ok {
			return nil
		}
		return []record{put("run", run.ID, run)}
	}, nil, hit.NoGo != nil)
}

// stageSealedNoGo writes the successful hit with the seal without exposing it
// through shared Memory while the transaction is still in progress.
func (d *Durable) stageSealedNoGo(ctx context.Context, run ConflictRun, hit Hit) error {
	u := d.unitOf(ctx)
	if u == nil || audit.Tx(ctx, d.db) != nil {
		return ErrTransactionOpen
	}
	if u.setupErr != nil {
		return u.setupErr
	}
	run.Hits = slices.Clone(run.Hits)
	for i := range run.Hits {
		if run.Hits[i].ID == hit.ID {
			run.Hits[i] = hit
			u.recs = append(u.recs, put("run", run.ID, run))
			u.noGoHit = &hit
			return nil
		}
	}
	return repository.ErrNotFound
}

func (d *Durable) MarkChecked(ctx context.Context, party domain.ID, at time.Time) error {
	return simple(ctx, d, func() error { return d.Memory.MarkChecked(ctx, party, at) }, record{kind: "checked", id: string(party), body: at})
}

func (d *Durable) TakeMatterMarker(ctx context.Context, id domain.ID) (MatterMarker, error) {
	var out MatterMarker
	err := d.write(ctx, func() error {
		var err error
		out, err = d.Memory.TakeMatterMarker(ctx, id)
		return err
	}, func() []record { return []record{drop("matter_marker", out.ID)} }, nil)
	return out, err
}

func (d *Durable) DeleteMatterMarker(ctx context.Context, matter domain.ID, label string, area domain.ID) (MatterMarker, error) {
	var out MatterMarker
	err := d.write(ctx, func() error {
		var err error
		out, err = d.Memory.DeleteMatterMarker(ctx, matter, label, area)
		return err
	}, func() []record { return []record{drop("matter_marker", out.ID)} }, nil)
	return out, err
}

func (d *Durable) hasForeignRecord(tx *sql.Tx, kind, id string) bool {
	for _, pending := range d.pending {
		if pending.tx == tx {
			continue
		}
		for _, row := range pending.records {
			if row.kind == kind && (id == "" || row.id == id) {
				return true
			}
		}
	}
	return false
}

// A committed response can be replayed while unrelated writes are pending.
// A response written by an unfinished transaction is only visible to its owner.
func (d *Durable) IdemClaim(ctx context.Context, key string, rec idemRecord) (idemRecord, bool, error) {
	u := d.unitOf(ctx)
	if u == nil {
		d.wmu.Lock()
		defer d.wmu.Unlock()
	} else if u.setupErr != nil && !u.blockedByPending {
		return idemRecord{}, false, u.setupErr
	}
	tx := audit.Tx(ctx, d.db)
	if u == nil {
		if err := d.refreshJoinedWrite(ctx, tx); err != nil {
			return idemRecord{}, false, err
		}
	}
	if d.hasForeignRecord(tx, "idem", key) {
		return idemRecord{}, false, pendingWriteConflict()
	}
	if d.hasForeignPending(tx) {
		if prior, ok := d.Memory.IdemGet(key); !ok || prior.Pending {
			return idemRecord{}, false, pendingWriteConflict()
		}
	}
	row, replay, err := d.Memory.IdemClaim(ctx, key, rec)
	if u != nil && u.blockedByPending && replay && err == nil {
		u.readOnlyReplay = true
	}
	return row, replay, err
}

func (d *Durable) IdemComplete(ctx context.Context, key string, rec idemRecord) error {
	return d.write(ctx, func() error { return d.Memory.IdemComplete(ctx, key, rec) }, func() []record {
		stored, ok := d.Memory.IdemGet(key)
		if !ok {
			return nil
		}
		return []record{{kind: "idem", id: key, body: stored}}
	}, nil)
}

func (d *Durable) IdemPut(ctx context.Context, key string, rec idemRecord) error {
	return d.IdemComplete(ctx, key, rec)
}

// Kinds reports stored row counts per kind, for restore and acceptance checks.
func (d *Durable) Kinds(ctx context.Context) (map[string]int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT kind, count(*) FROM practice_records GROUP BY kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, err
		}
		out[kind] = n
	}
	return out, rows.Err()
}

// FileAttorneyOnly resolves the current file flag for event visibility. A missing
// file matches the core feed's historical LEFT JOIN / COALESCE rule.
func (d *Durable) FileAttorneyOnly(ctx context.Context, id domain.ID) (bool, error) {
	var only bool
	err := audit.Conn(ctx, d.db).QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM core.files WHERE id=$1 AND attorney_only<>0)`, string(id)).Scan(&only)
	return only, err
}

// ReadEvents reads the append-only stream all domains and modules publish.
func (d *Durable) ReadEvents(ctx context.Context, matter domain.ID, since time.Time) ([]domain.Event, error) {
	// An unprojected standalone practice store still owns its document event stream.
	if !d.project {
		return d.Memory.Events(), nil
	}

	q := `SELECT id,created_at,updated_at,created_by,actor_kind,actor_id,action,record_type,record_id,COALESCE(matter_id,''),summary,client_visible,module_id FROM core.events WHERE created_at >= $1`
	args := []any{domain.UnixMicroUTC(since)}
	if !matter.IsZero() {
		q += ` AND matter_id=$2`
		args = append(args, string(matter))
	}
	rows, err := audit.Conn(ctx, d.db).QueryContext(ctx, q+` ORDER BY created_at,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Event
	for rows.Next() {
		var ev domain.Event
		var at, updated int64
		var visible int
		if err := rows.Scan(&ev.ID, &at, &updated, &ev.CreatedBy, &ev.ActorKind, &ev.ActorID, &ev.Action, &ev.RecordType, &ev.RecordID, &ev.MatterID, &ev.Summary, &visible, &ev.ModuleID); err != nil {
			return nil, err
		}
		ev.CreatedAt = domain.FromUnixMicro(at)
		ev.UpdatedAt = domain.FromUnixMicro(updated)
		ev.ClientVisible = visible != int(0)
		out = append(out, ev)
	}
	return out, rows.Err()
}
