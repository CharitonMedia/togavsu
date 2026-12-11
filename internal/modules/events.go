package modules

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// SignatureHeader carries t=<unix>,v1=<hex>: HMAC-SHA256 of timestamp + "." + raw body,
// keyed with the nonempty module webhook secret.
const SignatureHeader = "X-Togavsu-Signature"

// EventPayload is what a module receives for one event. It names the record; the module
// reads the record through the API, where access applies.
type EventPayload struct {
	ID         string `json:"id"`
	Action     string `json:"action"`
	RecordType string `json:"record_type"`
	RecordID   string `json:"record_id"`
	MatterID   string `json:"matter_id,omitempty"`
	OccurredAt string `json:"occurred_at"`
	Module     string `json:"module"`
	// BackgroundFileAuthorization is set on file.background_authorized, which goes only
	// to the module the grant names.
	BackgroundFileAuthorization json.RawMessage `json:"background_file_authorization,omitempty"`
	// trust.flag_raised carries the balance that went below zero (API contract
	// WebhookEvent), read from the committed flag row.
	ClientID       string `json:"client_id,omitempty"`
	TrustAccountID string `json:"trust_account_id,omitempty"`
	BalanceCents   *int64 `json:"balance_cents,omitempty"`
	TrustEntryID   string `json:"trust_entry_id,omitempty"`
	BalanceScope   string `json:"balance_scope,omitempty"`
	// invoices.* and payments.* (CORE-41) carry the ids and amount of the record they
	// name, never card or bank details. amount_cents is an invoice's balance due.
	InvoiceID    string `json:"invoice_id,omitempty"`
	PlanID       string `json:"plan_id,omitempty"`
	OccurrenceID string `json:"occurrence_id,omitempty"`
	AutopayID    string `json:"autopay_id,omitempty"`
	PaymentID    string `json:"payment_id,omitempty"`
	AmountCents  *int64 `json:"amount_cents,omitempty"`
}

// flagEvent is the below-zero trust warning. Its delivery carries the flag's balance.
const flagEvent = "trust.flag_raised"

// withFlag fills a trust.flag_raised payload from the core flag row it names, as the
// trust domain's own event data does: a client or account balance counts only the
// matters outside every wall (trust_flag_parts), so a walled matter's money never shows
// through the total. A flag a trust module raised has no core row and goes out without
// the balance fields.
func (s *Service) withFlag(ctx context.Context, p *EventPayload, flag domain.ID) error {
	var account sql.NullString
	var cents int64
	err := s.q(ctx).QueryRowContext(ctx, `SELECT client_id, trust_account_id, balance_cents, trust_entry_id, scope FROM core.trust_flags WHERE id = $1`,
		string(flag)).Scan(&p.ClientID, &account, &cents, &p.TrustEntryID, &p.BalanceScope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.BalanceScope != "matter" {
		if cents, err = s.unwalledFlagParts(ctx, flag); err != nil {
			return err
		}
	}
	p.TrustAccountID, p.BalanceCents = account.String, &cents
	return nil
}

func (s *Service) unwalledFlagParts(ctx context.Context, flag domain.ID) (int64, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT matter_id, balance_cents FROM core.trust_flag_parts WHERE flag_id = $1`, string(flag))
	if err != nil {
		return 0, err
	}
	parts := map[domain.ID]int64{}
	for rows.Next() {
		var matter string
		var v int64
		if err := rows.Scan(&matter, &v); err != nil {
			rows.Close()
			return 0, err
		}
		parts[domain.ID(matter)] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var total int64
	for matter, v := range parts {
		view, err := s.d.Walls.View(ctx, domain.Principal{}, matter)
		if err != nil {
			return 0, err
		}
		if !view.Walled {
			total += v
		}
	}
	return total, nil
}

// grantEvent is the action whose delivery carries a background file publication grant.
const grantEvent = "file.background_authorized"

// grantRecipient reads the grant behind a file.background_authorized event: the one
// module it is delivered to, and the authorization it carries.
func (s *Service) grantRecipient(ctx context.Context, grant domain.ID) (string, json.RawMessage, error) {
	var module, body string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT module_id, authorization_body FROM core.file_publication_grants WHERE id = $1`, string(grant)).Scan(&module, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return module, json.RawMessage(body), err
}

// Subscribed reports whether a manifest subscription list matches action.
func Subscribed(subs []string, action string) bool {
	for _, s := range subs {
		if s == action {
			return true
		}
		if prefix, ok := strings.CutSuffix(s, ".*"); ok && strings.HasPrefix(action, prefix+".") {
			return true
		}
	}
	return false
}

const cursorID = "module-events"

// Pump reads events from core.events and queues one delivery per subscribed, enabled
// module with events:read approved. Every write in the core adds an event row, so this
// delivers every subscribed write without each domain calling the module runtime. A
// module's own lifecycle events are not sent to modules.
//
// core.events.created_at is set by the writer before its transaction commits, so an
// event can become visible after a later one. The cursor is therefore a safe horizon,
// not the last row seen: each pump rescans every event at or after the horizon, and the
// (module_id, event_id) unique index keeps a rescanned event from being queued twice.
// The horizon only moves up to the start of the oldest open transaction in this
// database, less a lookback margin for writers that stamp created_at just before BEGIN
// or whose sessions this role can't see.
//
// ponytail: ceiling: each pump rescans the events of the lookback window plus the
// oldest open transaction; a long open transaction (a pg_dump) widens the rescan.
// Upgrade path: a commit-ordered outbox written in the writer's transaction. Trigger:
// a pump takes longer than its tick or rescans more than a few thousand events.
func (s *Service) Pump(ctx context.Context) (int, error) {
	mods, err := s.Enabled(ctx)
	if err != nil {
		return 0, err
	}
	queued := zero
	err = s.commit(ctx, func(ctx context.Context) error {
		horizon, err := s.pumpHorizon(ctx)
		if err != nil {
			return err
		}
		safe, err := s.safeHorizon(ctx)
		if err != nil {
			return err
		}
		pageAt, pageID := horizon, "" // id > '' takes every event stamped at the horizon
		for {
			rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, created_at, action, record_type, record_id, COALESCE(matter_id, ''), module_id FROM core.events
WHERE created_at > $1 OR (created_at = $1 AND id > $2) ORDER BY created_at, id LIMIT $3`, pageAt, pageID, limits().PumpBatch)
			if err != nil {
				return err
			}
			type ev struct {
				id, action, rtype, rid, matter, module string
				at                                     int64
			}
			var evs []ev
			for rows.Next() {
				var e ev
				if err := rows.Scan(&e.id, &e.at, &e.action, &e.rtype, &e.rid, &e.matter, &e.module); err != nil {
					rows.Close()
					return err
				}
				evs = append(evs, e)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, e := range evs {
				n, err := s.enqueue(ctx, mods, domain.Event{Meta: domain.Meta{ID: domain.ID(e.id), CreatedAt: time.UnixMicro(e.at).UTC()}, Action: e.action,
					RecordType: e.rtype, RecordID: domain.ID(e.rid), MatterID: domain.ID(e.matter), ModuleID: e.module})
				if err != nil {
					return err
				}
				queued += n
			}
			if len(evs) < limits().PumpBatch {
				break
			}
			last := evs[len(evs)-1]
			pageAt, pageID = last.at, last.id
		}
		// Every event stamped before safe has committed and was visible to this scan.
		next := horizon
		if safe > next {
			next = safe
		}
		_, err = s.q(ctx).ExecContext(ctx, `UPDATE core.module_event_cursor SET last_created_at = $1, last_event_id = '', updated_at = $2 WHERE id = $3`,
			next, s.now().UnixMicro(), cursorID)
		return err
	})
	return queued, err
}

// pumpHorizon locks and returns the pump cursor, creating it on the first pump.
func (s *Service) pumpHorizon(ctx context.Context) (int64, error) {
	var at int64
	err := s.q(ctx).QueryRowContext(ctx, `SELECT last_created_at FROM core.module_event_cursor WHERE id = $1 FOR UPDATE`, cursorID).Scan(&at)
	if !errors.Is(err, sql.ErrNoRows) {
		return at, err
	}
	now := s.now().UnixMicro()
	if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO core.module_event_cursor (id, created_at, updated_at, created_by, last_created_at, last_event_id) VALUES ($1,$2,$2,'',0,'') ON CONFLICT (id) DO NOTHING`, cursorID, now); err != nil {
		return 0, err
	}
	err = s.q(ctx).QueryRowContext(ctx, `SELECT last_created_at FROM core.module_event_cursor WHERE id = $1 FOR UPDATE`, cursorID).Scan(&at)
	return at, err
}

// safeHorizon is the earliest created_at a not-yet-visible event could still carry:
// the start of the oldest other open transaction in this database, or now, less the
// lookback margin.
func (s *Service) safeHorizon(ctx context.Context) (int64, error) {
	var oldest sql.NullInt64
	if err := s.q(ctx).QueryRowContext(ctx, `SELECT (EXTRACT(EPOCH FROM MIN(xact_start)) * 1000000)::BIGINT FROM pg_stat_activity
WHERE datname = current_database() AND pid <> pg_backend_pid() AND xact_start IS NOT NULL`).Scan(&oldest); err != nil {
		return 0, err
	}
	at := s.now().UnixMicro()
	if oldest.Valid && oldest.Int64 < at {
		at = oldest.Int64
	}
	lookback, err := time.ParseDuration(strconv.Itoa(int(limits().PumpLookbackSeconds)) + "s")
	if err != nil {
		return 0, err
	}
	return at - lookback.Microseconds(), nil
}

// enqueue queues one delivery of ev per subscribed, enabled module with events:read.
// A module's own lifecycle events are not sent to modules. A repeated event id is
// queued once per module. An action with a CORE-41 name (busAliases) is queued under
// that name too, with its own stable id and the alias's own read scopes.
func (s *Service) enqueue(ctx context.Context, mods []*Installed, ev domain.Event) (int, error) {
	if ev.RecordType == "module" || ev.ID.IsZero() || directEvents[ev.Action] {
		return zero, nil
	}
	queued, err := s.enqueueOne(ctx, mods, ev)
	if err != nil {
		return queued, err
	}
	alias, ok, err := aliasEvent(ev)
	if err != nil || !ok {
		return queued, err
	}
	n, err := s.enqueueOne(ctx, mods, alias)
	return queued + n, err
}

func (s *Service) enqueueOne(ctx context.Context, mods []*Installed, ev domain.Event) (int, error) {
	queued := zero
	now := s.now().UnixMicro()
	at := ev.CreatedAt
	if at.IsZero() {
		at = s.now()
	}
	var recipient string
	var grant json.RawMessage
	if ev.Action == grantEvent {
		var err error
		if recipient, grant, err = s.grantRecipient(ctx, ev.RecordID); err != nil || recipient == "" {
			return zero, err
		}
	}
	for _, m := range mods {
		switch {
		case recipient != "":
			// The grant goes to the module it names, and to no other.
			if m.ID != recipient {
				continue
			}
		case !m.Approved["events:read"] || !Subscribed(m.Manifest.Events, ev.Action):
			continue
		}
		if recipient == "" {
			ok, err := s.moduleMayRead(ctx, m, ev)
			if err != nil {
				log.Printf("modules: drop event %s for %s: visibility: %v", ev.ID, m.ID, err)
				continue
			}
			if !ok {
				continue
			}
		}
		payload := EventPayload{ID: string(ev.ID), Action: ev.Action, RecordType: ev.RecordType, RecordID: string(ev.RecordID),
			MatterID: string(ev.MatterID), OccurredAt: at.UTC().Format(time.RFC3339Nano), Module: m.ID, BackgroundFileAuthorization: grant}
		if ev.Action == flagEvent {
			if err := s.withFlag(ctx, &payload, ev.RecordID); err != nil {
				return queued, err
			}
		}
		if err := s.withDetail(ctx, &payload, ev); err != nil {
			return queued, err
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return queued, err
		}
		id, err := domain.NewID()
		if err != nil {
			return queued, err
		}
		res, err := s.q(ctx).ExecContext(ctx, `INSERT INTO core.module_deliveries (id, created_at, updated_at, created_by, module_id, event_id, action, payload, status, attempts, next_attempt_at, last_error, delivered_at)
VALUES ($1,$2,$2,'',$3,$4,$5,$6,'pending',0,$2,'',0) ON CONFLICT (module_id, event_id) DO NOTHING`, string(id), now, m.ID, string(ev.ID), ev.Action, string(body))
		if err != nil {
			return queued, err
		}
		if n, _ := res.RowsAffected(); n > int64(zero) {
			queued++
		}
	}
	return queued, nil
}

// moduleMayRead reports whether module m may receive ev, or see it in its delivery
// history: the same rules a module's API read meets. m must hold the read scopes the API
// contract publishes for the event (x-togavsu-event-scopes; a custom_field.* event takes
// the read scope of the record type it is on), and an event about a walled
// matter is withheld, since a module's own service principal is outside every wall.
// Payments, files and books keep their live record checks. A core action with no scope
// entry is not delivered. An appended timeline action, which is never a core action
// (api.CoreReservedAction), needs events:read and the subscription, like reading it from
// listEvents, plus the same wall and money record checks; under the payment or trust root
// it also needs payments:read or trust:read (moneyReadScopes). A contact event (record type
// contact, a contact's address, email, phone or tag, or any contact.* action) goes only
// to a module that could read the contact itself: a contact only on walled matters is
// hidden, as getContact hides it from the module. Targeted grants
// (file.background_authorized and the direct events) are not checked here.
func (s *Service) moduleMayRead(ctx context.Context, m *Installed, ev domain.Event) (bool, error) {
	return s.mayRead(ctx, m, ev, nil)
}

// readCache keeps one request's lookups so a long listing makes each once: a module's
// view of a matter wall, and whether a module may read a contact or a contact's child
// record. Keys are module id and record.
type readCache struct {
	walls    map[[2]string]domain.WallView
	contacts map[[2]string]bool
}

func newReadCache() *readCache {
	return &readCache{walls: map[[2]string]domain.WallView{}, contacts: map[[2]string]bool{}}
}

// ContactChildReader reads a contact's address, email, phone or tag as p, and fails as
// getContact does when p may not see the contact. The core contact service implements it.
type ContactChildReader interface {
	GetAddress(ctx context.Context, p domain.Principal, id domain.ID) (domain.ContactAddress, error)
	GetEmail(ctx context.Context, p domain.Principal, id domain.ID) (domain.ContactEmail, error)
	GetPhone(ctx context.Context, p domain.Principal, id domain.ID) (domain.ContactPhone, error)
	GetTag(ctx context.Context, p domain.Principal, id domain.ID) (domain.ContactTag, error)
}

// contactChildren are the record types of a contact's child rows.
var contactChildren = map[string]bool{"contact_address": true, "contact_email": true, "contact_phone": true, "contact_tag": true}

// contactEvent reports whether ev is about a contact and must follow its visibility.
func contactEvent(ev domain.Event) bool {
	return ev.RecordType == "contact" || contactChildren[ev.RecordType] || strings.HasPrefix(ev.Action, "contact.")
}

// contactReadable reports whether module m may read the contact ev is about, by the read
// the module's own service call would make (getContact, or getContactAddress and the
// other child reads, as a staff service principal with no user, so outside every wall).
// A record that is gone or hidden is not readable.
func (s *Service) contactReadable(ctx context.Context, m *Installed, ev domain.Event, cache *readCache) (bool, error) {
	record := ev.RecordType + ":" + string(ev.RecordID)
	if !contactChildren[ev.RecordType] {
		record = "contact:" + string(ev.RecordID)
	}
	key := [2]string{m.ID, record}
	if ok, seen := cache.contacts[key]; seen {
		return ok, nil
	}
	if s.d.Contacts == nil {
		return false, nil
	}
	p := domain.Principal{Source: domain.SourceService, ModuleID: m.ID, Roles: []domain.Role{domain.RoleStaff}}
	var err error
	if contactChildren[ev.RecordType] {
		children, ok := s.d.Contacts.(ContactChildReader)
		if !ok {
			return false, nil
		}
		switch ev.RecordType {
		case "contact_address":
			_, err = children.GetAddress(ctx, p, ev.RecordID)
		case "contact_email":
			_, err = children.GetEmail(ctx, p, ev.RecordID)
		case "contact_phone":
			_, err = children.GetPhone(ctx, p, ev.RecordID)
		default:
			_, err = children.GetTag(ctx, p, ev.RecordID)
		}
	} else {
		_, err = s.d.Contacts.GetContact(ctx, p, ev.RecordID)
	}
	if err != nil {
		var de *domain.APIError
		if !errors.As(err, &de) || (de.Code != domain.CodeNotFound && de.Code != domain.CodeForbidden) {
			return false, err
		}
	}
	cache.contacts[key] = err == nil
	return err == nil, nil
}

// customFieldReadScopes is the contract's _CUSTOM_FIELD_READ: the scope a module needs
// to receive a custom_field.* event, by the type of the record the value is on.
var customFieldReadScopes = map[string][]string{
	"contact":    {"contacts:read"},
	"matter":     {"matters:read"},
	"time_entry": {"time:read"},
	"expense":    {"expenses:read"},
}

// moneyReadScopes is the floor for any payment or trust event, an appended timeline
// action under those roots included: payments:read for a payment, trust:read for trust.
func moneyReadScopes(ev domain.Event) []string {
	var out []string
	if ev.PaymentEvent() || strings.HasPrefix(ev.Action, "payment.") {
		out = append(out, "payments:read")
	}
	if strings.HasPrefix(ev.Action, "trust.") || strings.HasPrefix(ev.RecordType, "trust") {
		out = append(out, "trust:read")
	}
	return out
}

// mayRead is moduleMayRead with a cache for one request (nil for a single check).
func (s *Service) mayRead(ctx context.Context, m *Installed, ev domain.Event, cache *readCache) (bool, error) {
	if cache == nil {
		cache = newReadCache()
	}
	scopes, known, err := api.CoreEventReadScopes(ev.Action)
	if err != nil {
		return false, err
	}
	if strings.HasPrefix(ev.Action, "custom_field.") {
		// A custom field event takes the read scope of the record it is on, as the
		// contract's event_read_scopes does. A definition event, or a value on any other
		// record type, has no read scope and is not delivered.
		scopes, known = customFieldReadScopes[ev.RecordType], true
	}
	switch {
	case known && len(scopes) == 0:
		// A core event with no domain read (auth.*, mail.sent) is not delivered.
		return false, nil
	case !known && api.CoreReservedAction(ev.Action):
		// A core action the contract gives no read scope (conflict.checked, county.*,
		// core.*, calendar.*, trust.entry_reversed, ...) is not delivered. No other
		// action's or root's scope stands in for it.
		return false, nil
	}
	// A fresh slice, so the shared registry's slice is never appended to.
	need := append(append([]string(nil), scopes...), moneyReadScopes(ev)...)
	for _, scope := range need {
		if !m.Approved[scope] {
			return false, nil
		}
	}
	if !ev.MatterID.IsZero() {
		if s.d.Walls == nil {
			return false, nil
		}
		key := [2]string{m.ID, string(ev.MatterID)}
		view, seen := cache.walls[key]
		if !seen {
			if view, err = s.d.Walls.View(ctx, domain.Principal{Source: domain.SourceService, ModuleID: m.ID}, ev.MatterID); err != nil {
				return false, err
			}
			cache.walls[key] = view
		}
		if view.Walled && !view.Allows {
			return false, nil
		}
	}
	if contactEvent(ev) {
		if ok, err := s.contactReadable(ctx, m, ev, cache); err != nil || !ok {
			return false, err
		}
	}
	// Payments and their related money events follow the contact's current walls too.
	if ev.PaymentEvent() {
		if s.d.PaymentReadable == nil {
			return false, nil
		}
		if ok, err := s.d.PaymentReadable(ctx, m.ID, ev); err != nil || !ok {
			return false, err
		}
	}
	// An upload event goes only to the module that opened the upload.
	if ev.RecordType == "file_upload" && ev.ModuleID != m.ID {
		return false, nil
	}
	// Ordinary file events expose file identifiers. Check the same live service
	// principal read policy before queueing them.
	if ev.RecordType == "file" && strings.HasPrefix(ev.Action, "file.") {
		if !m.Approved["files:read"] || s.d.FileReadable == nil {
			return false, nil
		}
		if ok, err := s.d.FileReadable(ctx, m.ID, ev.RecordID); err != nil || !ok {
			return false, err
		}
	}
	if m.Approved["books:read"] {
		drop, err := s.dropBooksEvent(ctx, m.ID, ev)
		if err != nil || drop {
			return false, err
		}
	}
	return true, nil
}

// dropBooksEvent reports whether a books:read module must not receive ev (CORE-02):
// money events on a walled matter, and contact.updated for a contact getBooksContact
// would not return. moduleID authenticates the books-reader principal used for contact
// payment/trust lookups so an Unauthenticated error cannot stall the pump cursor.
func (s *Service) dropBooksEvent(ctx context.Context, moduleID string, ev domain.Event) (bool, error) {
	if booksMoneyEvent(ev.Action) && !ev.MatterID.IsZero() {
		if s.d.Walls == nil {
			return true, nil
		}
		view, err := s.d.Walls.View(ctx, domain.Principal{
			Source: domain.SourceService, ModuleID: moduleID, Roles: []domain.Role{domain.RoleAccountant},
		}, ev.MatterID)
		if err != nil {
			return false, err
		}
		return view.Walled && !view.Allows, nil
	}
	if ev.Action == "contact.updated" {
		if s.d.BooksContactOK == nil {
			return true, nil
		}
		ok, err := s.d.BooksContactOK(ctx, moduleID, ev.RecordID)
		if err != nil {
			return false, err
		}
		return !ok, nil
	}
	return false, nil
}

func booksMoneyEvent(action string) bool {
	for _, prefix := range []string{"invoice.", "invoices.", "payment.", "payments.", "expense.", "trust."} {
		if strings.HasPrefix(action, prefix) {
			return true
		}
	}
	return false
}

// Publish queues deliveries for events a domain keeps outside core.events (billing and
// practice keep theirs in their record stores today). The core calls it after the
// write commits; Pump covers the rows in core.events.
func (s *Service) Publish(ctx context.Context, events ...domain.Event) (int, error) {
	mods, err := s.Enabled(ctx)
	if err != nil {
		return 0, err
	}
	total := zero
	err = s.commit(ctx, func(ctx context.Context) error {
		for _, ev := range events {
			n, err := s.enqueue(ctx, mods, ev)
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	return total, err
}

// RetryDelay is the wait after failed try number attempt of attempts, spread over
// window the same way as module event delivery. Core's queued system mail uses it.
func RetryDelay(attempt, attempts int, window time.Duration) time.Duration {
	return retryDelay(attempt, attempts, window)
}

// retryDelay spreads attempts over the webhook window: delays double, and all of them
// together add up to the window (PRD 8.7 default: 8 attempts over 24 hours).
func retryDelay(attempt, attempts int, window time.Duration) time.Duration {
	if attempts <= one {
		return window
	}
	// Floats, not shifts: api.webhook_attempts goes to 100, past what a uint64 holds.
	total := math.Exp2(float64(attempts-one)) - float64(one)
	return time.Duration(float64(window) * math.Exp2(float64(attempt-one)) / total)
}

func (s *Service) intSetting(ctx context.Context, key string) (int, error) {
	v, err := s.d.Settings.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(v)
}

// TimestampHeader carries the decimal Unix delivery time (batch 1 wire format).
const TimestampHeader = "X-Togavsu-Timestamp"

// SignWebhook preserves the batch 2 raw-body signature API. For timestamped
// core deliveries use SignTimestampedWebhook or SignWebhookHeaders.
func SignWebhook(secret string, at time.Time, body []byte) string {
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SignTimestampedWebhook signs the v1.0.0 wire format. The timestamp is inside
// the HMAC, so changing it cannot extend the receiver's five-minute window.
func SignTimestampedWebhook(secret string, at time.Time, body []byte) string {
	if secret == "" {
		return ""
	}
	stamp := WebhookTimestamp(at)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return "t=" + stamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook accepts the timestamped v1.0.0 signature and batch 2's raw-body
// sha256 signature. Use VerifyWebhookHeaders to check a separate timestamp too.
func VerifyWebhook(secret, header string, body []byte, now time.Time, tolerance time.Duration) error {
	return verifyWebhook(secret, header, "", body, now, tolerance)
}

func verifyWebhook(secret, header, stamp string, body []byte, now time.Time, tolerance time.Duration) error {
	if secret == "" {
		return errors.New("modules: empty webhook secret")
	}
	if tolerance == 0 {
		tolerance = 5 * time.Minute
	}
	if tolerance < 0 || tolerance > 5*time.Minute {
		return errors.New("modules: invalid webhook tolerance")
	}
	var digest, expected string
	if strings.HasPrefix(header, "t=") {
		signedStamp, sig, ok := strings.Cut(strings.TrimPrefix(header, "t="), ",v1=")
		if !ok || (stamp != "" && stamp != signedStamp) {
			return errors.New("modules: malformed or mismatched webhook timestamp")
		}
		stamp, digest = signedStamp, sig
		at, err := webhookTime(stamp)
		if err != nil {
			return err
		}
		_, expected, _ = strings.Cut(SignTimestampedWebhook(secret, at, body), ",v1=")
	} else if strings.HasPrefix(header, "sha256=") {
		digest = strings.TrimPrefix(header, "sha256=")
		expected = strings.TrimPrefix(SignWebhook(secret, now, body), "sha256=")
	} else {
		return errors.New("modules: malformed webhook signature")
	}
	if stamp != "" {
		at, err := webhookTime(stamp)
		if err != nil {
			return err
		}
		delta := now.Sub(at)
		if delta > tolerance || delta < -tolerance {
			return errors.New("modules: webhook timestamp outside window")
		}
	}
	provided, err := hex.DecodeString(digest)
	if err != nil || len(provided) != sha256.Size {
		return errors.New("modules: malformed webhook signature")
	}
	want, _ := hex.DecodeString(expected)
	if !hmac.Equal(want, provided) {
		return errors.New("modules: webhook signature doesn't match")
	}
	return nil
}

func webhookTime(stamp string) (time.Time, error) {
	at, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || strconv.FormatInt(at, 10) != stamp {
		return time.Time{}, errors.New("modules: missing or malformed webhook timestamp")
	}
	return time.Unix(at, 0), nil
}

// SignWebhookHeaders returns the core's timestamp-authenticated signature and the
// matching timestamp header. An empty secret returns nil; senders refuse delivery.
func SignWebhookHeaders(secret string, at time.Time, body []byte) http.Header {
	if secret == "" {
		return nil
	}
	return http.Header{SignatureHeader: {SignTimestampedWebhook(secret, at, body)}, TimestampHeader: {WebhookTimestamp(at)}}
}

// VerifyWebhookHeaders accepts both signature forms, checking the separate timestamp
// when present. For t=,v1= it must match the authenticated timestamp. Legacy sha256=
// timestamps are unsigned; durable event-id deduplication remains required.
func VerifyWebhookHeaders(secret string, headers http.Header, body []byte, now time.Time, tolerance time.Duration) error {
	if stamps, present := headers[http.CanonicalHeaderKey(TimestampHeader)]; present && (len(stamps) != 1 || stamps[0] == "") {
		return errors.New("modules: malformed webhook timestamp")
	}
	return verifyWebhook(secret, headers.Get(SignatureHeader), headers.Get(TimestampHeader), body, now, tolerance)
}

// Deliver sends every due delivery once, by signed webhook. A failure is retried on the
// schedule from api.webhook_attempts and api.webhook_window_hours; the last failure
// marks the delivery failed.
func (s *Service) Deliver(ctx context.Context) (sent int, err error) {
	if demo.Enabled {
		return 0, domain.Forbidden(demo.Unavailable)
	}
	attempts, err := s.intSetting(ctx, "api.webhook_attempts")
	if err != nil {
		return 0, err
	}
	hours, err := s.intSetting(ctx, "api.webhook_window_hours")
	if err != nil {
		return 0, err
	}
	window, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return 0, err
	}
	now := s.now()
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT d.id, d.module_id, d.payload, d.attempts, m.webhook_secret, d.task_authorization, d.created_by FROM core.module_deliveries d
JOIN core.modules m ON m.id = d.module_id WHERE d.status = 'pending' AND d.next_attempt_at <= $1 AND m.enabled = 1 ORDER BY d.next_attempt_at, d.id LIMIT $2`,
		now.UnixMicro(), limits().PumpBatch)
	if err != nil {
		return 0, err
	}
	type due struct {
		id, module, payload, secret, grant, sender string
		attempts                                   int
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.module, &d.payload, &d.attempts, &d.secret, &d.grant, &d.sender); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, d)
	}
	rows.Close()
	for _, d := range list {
		secret, err := s.open(d.secret)
		if err != nil {
			return sent, err
		}
		grant, err := s.open(d.grant)
		if err != nil {
			return sent, err
		}
		body, withheld, derr := s.sendable(ctx, d.module, d.sender, d.payload)
		if derr == nil && !withheld {
			derr = s.post(ctx, d.module, secret, grant, d.sender, body)
		}
		n := d.attempts + 1
		at := s.now()
		switch {
		case withheld:
			// A wall or a scope change since the event was queued: never send it.
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE core.module_deliveries SET status = 'failed', attempts = $1, last_error = $2, updated_at = $3 WHERE id = $4`, d.attempts, errWithheld, at.UnixMicro(), d.id)
		case derr == nil:
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE core.module_deliveries SET status = 'delivered', attempts = $1, delivered_at = $2, last_error = '', updated_at = $2 WHERE id = $3`, n, at.UnixMicro(), d.id)
			sent++
		case n >= attempts:
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE core.module_deliveries SET status = 'failed', attempts = $1, last_error = $2, updated_at = $3 WHERE id = $4`, n, derr.Error(), at.UnixMicro(), d.id)
		default:
			next := at.Add(retryDelay(n, attempts, window))
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE core.module_deliveries SET attempts = $1, next_attempt_at = $2, last_error = $3, updated_at = $4 WHERE id = $5`, n, next.UnixMicro(), derr.Error(), at.UnixMicro(), d.id)
		}
		if err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// errWithheld is the last_error of a queued core event the module may no longer read.
const errWithheld = "withheld: the module may no longer read this event"

// sendable returns the body to send for a queued delivery, or withheld when the module
// may no longer read the core event (moduleMayRead), for example a wall raised after it
// was queued. A trust.flag_raised body is rebuilt from the flag now, so a client or
// account balance counts only the matters outside every wall at send time.
func (s *Service) sendable(ctx context.Context, module, sender, payload string) (body []byte, withheld bool, err error) {
	var p EventPayload
	if err := json.Unmarshal([]byte(payload), &p); err != nil || !coreBroadcast(sender, p.Action) {
		return []byte(payload), false, nil
	}
	in, err := s.Installed(ctx, module)
	if err != nil {
		return nil, false, err
	}
	ev, err := s.deliveryEvent(ctx, p.ID, module, payload)
	if err != nil {
		return nil, false, err
	}
	ok, err := s.moduleMayRead(ctx, in, ev)
	if err != nil || !ok {
		return nil, err == nil, err
	}
	if p.Action != flagEvent {
		return []byte(payload), false, nil
	}
	if err := s.withFlag(ctx, &p, domain.ID(p.RecordID)); err != nil {
		return nil, false, err
	}
	body, err = json.Marshal(p)
	return body, false, err
}

func (s *Service) post(ctx context.Context, module, secret, grant, sender string, body []byte) error {
	if secret == "" {
		return errors.New("modules: empty webhook secret")
	}
	in, err := s.Installed(ctx, module)
	if err != nil {
		return err
	}
	if s.d.Runtime == nil {
		return errors.New("no module runtime")
	}
	path := in.Manifest.Container.Events
	if path == "" {
		path = "/events"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.d.Runtime.BaseURL(module), "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	at := s.now()
	headers := SignWebhookSenderHeaders(secret, at, sender, body)
	// Only empty created_by identifies a core emission. A module-originated row
	// claiming a reserved identity must fail, including on retries of old rows.
	if sender == "" {
		headers = SignCoreWebhookHeaders(secret, at, body)
	}
	if headers == nil {
		return errors.New("modules: invalid or reserved webhook sender")
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	if grant != "" {
		req.Header.Set(TaskAuthorizationHeader, grant)
	}
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, limits().WebhookBodyBytes))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("module answered %s", resp.Status)
	}
	return nil
}

// Delivery is one webhook delivery for the API.
type Delivery struct {
	ID        string `json:"id"`
	Module    string `json:"module_id"`
	EventID   string `json:"event_id"`
	Action    string `json:"action"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error"`
}

// DeliveryQuery pages the delivery history: Module narrows it to one module, Cursor is
// the previous page's next_cursor and Limit the page size.
type DeliveryQuery struct {
	Module, Cursor string
	Limit          int
}

// Deliveries lists deliveries newest first (admin), one page at a time, and returns the
// next page's cursor ("" on the last page). A delivery history follows the underlying
// record: a row about a matter the admin is walled from is left out, and so is a core
// event the module may not read now (moduleMayRead). Rows are read from the database a
// page at a time and filtered until the page is full, as the core's event feed does;
// matter and module lookups are made once per request.
func (s *Service) Deliveries(ctx context.Context, p domain.Principal, q DeliveryQuery) ([]Delivery, string, error) {
	if err := requireAdmin(p); err != nil {
		return nil, "", err
	}
	if q.Limit < one {
		q.Limit = one
	}
	at, id, err := parseAICursor(q.Cursor)
	if err != nil {
		return nil, "", err
	}
	type row struct {
		Delivery
		created         int64
		payload, sender string
	}
	out := []Delivery{}
	mods := map[string]*Installed{}
	readable := map[domain.ID]bool{}
	cache := newReadCache()
	var deliveryCursor string
	for {
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, created_at, module_id, event_id, action, status, attempts, last_error, payload, created_by FROM core.module_deliveries
WHERE ($1 = '' OR module_id = $1)
AND (CAST($2 AS bigint) = 0 OR created_at < CAST($2 AS bigint) OR (created_at = CAST($2 AS bigint) AND id < CAST($3 AS text)))
ORDER BY created_at DESC, id DESC LIMIT $4`, q.Module, at, id, q.Limit+one)
		if err != nil {
			return nil, "", err
		}
		var batch []row
		for rows.Next() {
			var d row
			if err := rows.Scan(&d.ID, &d.created, &d.Module, &d.EventID, &d.Action, &d.Status, &d.Attempts, &d.LastError, &d.payload, &d.sender); err != nil {
				rows.Close()
				return nil, "", err
			}
			batch = append(batch, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, "", err
		}
		for _, d := range batch {
			at, id = d.created, d.ID
			ev, err := s.deliveryEvent(ctx, d.EventID, d.Module, d.payload)
			if err != nil {
				return nil, "", err
			}
			if !ev.MatterID.IsZero() {
				ok, seen := readable[ev.MatterID]
				if !seen {
					dec, err := s.canReadMatter(ctx, p, ev.MatterID)
					if err != nil {
						return nil, "", err
					}
					ok = dec.Allow
					readable[ev.MatterID] = ok
				}
				if !ok {
					continue
				}
			}
			if coreBroadcast(d.sender, d.Action) {
				m, ok := mods[d.Module]
				if !ok {
					if m, err = s.Installed(ctx, d.Module); err != nil {
						var apiErr *domain.APIError
						if !errors.As(err, &apiErr) || apiErr.Code != domain.CodeNotFound {
							return nil, "", err
						}
						// A removed module holds no scopes now.
						m = &Installed{ID: d.Module, Approved: map[string]bool{}}
					}
					mods[d.Module] = m
				}
				// A lookup failure leaves the row out, as enqueue drops the event.
				if visible, err := s.mayRead(ctx, m, ev, cache); err != nil || !visible {
					continue
				}
			}
			if len(out) == q.Limit {
				// A further visible row exists: the page ends at the previous one.
				return out, deliveryCursor, nil
			}
			out = append(out, d.Delivery)
			deliveryCursor = aiCursor(d.created, d.ID)
		}
		if len(batch) <= q.Limit {
			return out, "", nil
		}
	}
}

// coreBroadcast reports whether a queued delivery is a core event sent to its
// subscribers, the kind enqueue checks with moduleMayRead. Module-originated rows (a
// created_by) and targeted grants are not.
func coreBroadcast(sender, action string) bool {
	return sender == "" && action != grantEvent && !directEvents[action]
}

// deliveryEvent reads back the event a queued payload names. A file_upload event is
// queued only to the module that opened the upload, so the row's module is its owner.
// The payload names the receiving module, not the one the event came from, so a
// payment_plan_occurrence event reads its processor module from its core.events row:
// the installment id is that processor's, and the payment read matches it by both.
func (s *Service) deliveryEvent(ctx context.Context, eventID, module, payload string) (domain.Event, error) {
	var p EventPayload
	_ = json.Unmarshal([]byte(payload), &p)
	ev := domain.Event{Meta: domain.Meta{ID: domain.ID(eventID)}, Action: p.Action, RecordType: p.RecordType,
		RecordID: domain.ID(p.RecordID), MatterID: domain.ID(p.MatterID)}
	switch ev.RecordType {
	case "file_upload":
		ev.ModuleID = module
	case occurrenceRecord:
		err := s.q(ctx).QueryRowContext(ctx, `SELECT module_id FROM core.events WHERE id = $1`, eventID).Scan(&ev.ModuleID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ev, err
		}
	}
	return ev, nil
}

// occurrenceRecord is the record type of a payments.plan_occurrence_* event (billing's
// RecordPlanOccurrence).
const occurrenceRecord = "payment_plan_occurrence"

// Run pumps and delivers until ctx ends, every interval. The core starts it beside its
// other background jobs.
// ponytail: ceiling: one in-process ticker, like the trust mail loop. Upgrade path: the
// Postgres job queue (PRD 6) owns delivery and retries. Trigger: the job queue ships.
func (s *Service) Run(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := s.Pump(ctx); err != nil && ctx.Err() == nil {
			logf("modules: event pump: %v", err)
		}
		if _, err := s.Deliver(ctx); err != nil && ctx.Err() == nil {
			logf("modules: webhooks: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// WebhookTimestamp is the canonical decimal value for the separate timestamp header.
func WebhookTimestamp(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }
