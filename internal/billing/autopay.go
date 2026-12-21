package billing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Invoice autopay (batch 3 PRD 5.7). A client who pays on a matter in the portal can tick
// the autopay box; that charge becomes the source, and each invoice the core then sends on
// the matter is scheduled for its due date from the source charge, when its balance is at
// or under the client's cap: with LawPay's ScheduleFromCharge, or with schedule_invoice on
// the payment.plans.v1 module that made the source charge (PRD 5.8, autopay_module.go).
// The processor keeps the card or bank token; Togavsu keeps the charge id, the cap and the
// words the client agreed to. Togavsu never retries a charge.

// Events the autopay work emits on the module bus (CORE-41). They carry the charge id,
// which the core turns into ids and an amount for modules; never card or bank details.
const (
	EventAutopayScheduled = "payments.autopay_scheduled"
	EventAutopayFailed    = "payments.autopay_failed"
	// EventAutopayStopped is the stop endpoint's own event.
	EventAutopayStopped = "invoice_autopay.stopped"
	// EventAutopayChargeChecked is the checked endpoint's own event: staff checked a charge
	// a payment module couldn't cancel.
	EventAutopayChargeChecked = "invoice_autopay.charge_checked"
	// AutopayChargeRecord is the record type of those events.
	AutopayChargeRecord = "invoice_autopay_charge"
	// AutopayRecord is the record and audit entity type of an autopay authorization.
	AutopayRecord = "invoice_autopay"
)

// autopayOne counts what PRD 5.7 fixes at one: one occurrence per scheduled charge, one
// interval apart, the soonest start one day out, and a charge's first attempt.
const (
	_ = iota
	autopayOne
)

// AutopayOffer is what the pay page shows beside the autopay box: the cap it fills in and
// the words the client agrees to, with {firm_name} filled in.
type AutopayOffer struct {
	Offered           bool         `json:"offered"`
	DefaultCapCents   domain.Cents `json:"default_cap_cents"`
	AuthorizationText string       `json:"authorization_text"`
}

// AutopayFilter narrows the autopay list.
type AutopayFilter struct {
	MatterID domain.ID
	Status   string
}

type autopayKey struct{}

// inAutopay marks work the autopay code started, so the after-commit hook doesn't start
// a second sync from inside the first one.
func inAutopay(ctx context.Context) bool { return ctx.Value(autopayKey{}) != nil }

func (s *Service) autopayOn() bool { return s.autopayDB != nil }

// autopayOffer reports whether the pay page shows the autopay box now: with built-in
// LawPay, or with a processor module that has its payment.plans.v1 setup and also
// provides start_autopay_payment (PRD 5.8). The pay page has no card or bank account
// fields for a module, so the client can pay a module only on the page that operation
// opens; a module with only the five base operations gets no box, and keeps its plans and
// its running autopays.
func (s *Service) autopayOffer(ctx context.Context) AutopayOffer {
	return s.autopayOfferFor(ctx, s.setting(ctx, "payments.processor"))
}

func (s *Service) autopayOfferFor(ctx context.Context, processor string) AutopayOffer {
	out := AutopayOffer{DefaultCapCents: domain.Cents(s.settingInt(ctx, "payments.autopay_default_cap_cents")),
		AuthorizationText: s.autopayText(ctx)}
	out.Offered = s.autopayOn() && s.setting(ctx, "payments.autopay_enabled") == "true" && s.autopayCheckoutReady(ctx, processor)
	return out
}

func (s *Service) autopayText(ctx context.Context) string {
	return strings.ReplaceAll(s.setting(ctx, "payments.autopay_authorization_text"), "{firm_name}", s.setting(ctx, "firm.name"))
}

// errAutopayModule refuses autopay with a processor module that lacks its
// payment.plans.v1 setup or start_autopay_payment.
func errAutopayModule() error {
	return &PaymentError{Message: "The firm's payment module doesn't support autopay, so no charge was made. Untick the autopay box and pay again.", Code: "autopay_unavailable", HTTPStatus: http.StatusConflict}
}

// autopayAsk is the pay page's autopay box as a pay request carries it.
type autopayAsk struct {
	On           bool
	CapCents     *domain.Cents
	Text         string
	IP           string
	AuthorizedAt time.Time
}

func (in PayInput) autopayAsk() autopayAsk {
	return autopayAsk{On: in.Autopay, CapCents: in.AutopayCapCents, Text: in.AutopayAuthorizationText, IP: in.ClientIP}
}

// checkAutopayInput runs before the charge, so a pay request whose autopay part can't be
// kept charges nothing. processor is the one that will make the charge: built-in LawPay
// or the selected processor module.
func (s *Service) checkAutopayInput(ctx context.Context, p domain.Principal, in autopayAsk, processor string, matter, contact domain.ID) error {
	if !in.On {
		if in.CapCents != nil || in.Text != "" {
			return domain.Invalid("autopay", "Tick the autopay box to set an autopay limit, or leave the limit out.")
		}
		return nil
	}
	// Only the client, signed in on the pay page, can authorize autopay. Staff, an API
	// token and a module acting for the client can't tick the box for them (PRD 5.10).
	if !ClientOnly(p) || p.SessionID.IsZero() || !p.TokenID.IsZero() || p.ModuleID != "" {
		return domain.Forbidden("Only the client can turn on autopay, from the pay page in their portal. No charge was made.")
	}
	if processor != BuiltinLawPay && !s.autopayCheckoutReady(ctx, processor) {
		return errAutopayModule()
	}
	if !s.autopayOfferFor(ctx, processor).Offered {
		return &PaymentError{Message: "Autopay isn't offered right now, so no charge was made. Untick the autopay box and pay again.", Code: "autopay_unavailable", HTTPStatus: http.StatusConflict}
	}
	if in.CapCents == nil || *in.CapCents <= noCents {
		return domain.Invalid("autopay_cap_cents", "Enter an autopay limit per invoice, or untick the autopay box. No charge was made.")
	}
	if in.Text != s.autopayText(ctx) {
		return &PaymentError{Message: "The autopay terms changed after this page opened, so no charge was made. Reload the page, read the new terms and pay again.", Code: "autopay_terms_changed", HTTPStatus: http.StatusConflict}
	}
	// The autopay this one replaces must be reachable, so its scheduled charges can move.
	olds, err := s.queryAutopay(ctx, `WHERE matter_id = $1 AND contact_id = $2 AND status = 'active'`, matter, contact)
	if err != nil {
		return err
	}
	for _, old := range olds {
		if !s.autopayProcessorReady(ctx, old.Processor) {
			return &PaymentError{Message: autopayUnreachable(s.autopayProcessorName(ctx, old.Processor)) + " Your current autopay can't be changed until then, so no charge was made. Untick the autopay box to pay without it.",
				Code: "module_unreachable", HTTPStatus: http.StatusConflict}
		}
	}
	return nil
}

// autopaySource is the charge a new autopay is given on: the processor that made it, its
// own id for the charge, and the payment it recorded.
type autopaySource struct {
	Processor string
	ChargeID  string
	PaymentID domain.ID
}

// turnOnAutopay stores the authorization with the charge it was given on, in a
// transaction of its own (enrollAutopayIn). A portal or processor payment saves its
// autopay in the transaction that records the payment (enrollWithPayment), so a crash
// after that commit can't keep the payment and lose the client's consent; turnOnAutopay
// is the second try when that save failed and the payment committed without it. A
// failure here leaves the payment as it is and comes back as a note. client is the
// client user who ticked the box.
func (s *Service) turnOnAutopay(ctx context.Context, client domain.ID, in autopayAsk, contact, matter domain.ID, src autopaySource) (domain.ID, error) {
	actor := domain.SystemPrincipal()
	actor.UserID = client
	var id domain.ID
	err := s.write(context.WithValue(ctx, autopayKey{}, true), actor, func(t *txn) error {
		var err error
		id, err = s.enrollAutopayIn(t, client, in, contact, matter, src)
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// lockAutopayConsent serializes enrollment and explicit withdrawal for a payer/matter
// across core processes, including when no active consent row exists.
func (s *Service) lockAutopayConsent(t *txn, matter, contact domain.ID) error {
	_, err := s.apConn(t.ctx).ExecContext(t.ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "autopay-consent:"+string(matter)+":"+string(contact))
	return err
}

// enrollAutopayIn saves, in t, the autopay client asked for with src: the cap, the words
// they agreed to, when and from where. An earlier autopay for the same client and matter
// stops, and the work of moving its scheduled charges to the new source commits with it;
// write runs that work after the commit (t.autopayMatters) and the minute tick finishes
// what a crash leaves.
func (s *Service) enrollAutopayIn(t *txn, client domain.ID, in autopayAsk, contact, matter domain.ID, src autopaySource) (domain.ID, error) {
	if err := s.lockAutopayConsent(t, matter, contact); err != nil {
		return "", err
	}
	now := s.now()
	id, err := s.d.NewID()
	if err != nil {
		return "", err
	}
	authorizedAt := in.AuthorizedAt
	if authorizedAt.IsZero() {
		authorizedAt = now
	}
	row := InvoiceAutopay{ID: id, MatterID: matter, ContactID: contact, ClientUserID: client, SourceChargeID: src.ChargeID,
		SourcePaymentID: src.PaymentID, Processor: processorOf(src.Processor), CapCents: *in.CapCents, AuthorizationText: in.Text,
		AuthorizedAt: authorizedAt, AuthorizedIP: in.IP, Status: AutopayActive, CreatedAt: now, UpdatedAt: now}
	olds, err := s.queryAutopay(t.ctx, `WHERE matter_id = $1 AND contact_id = $2 AND status = 'active' FOR UPDATE`, matter, contact)
	if err != nil {
		return "", err
	}
	// An earlier consent may be completed after a newer checkout. Keep that
	// consent with its payment, but never reactivate an older source, even if
	// the newer authorization was subsequently stopped.
	newer, err := s.queryAutopay(t.ctx, `WHERE matter_id = $1 AND contact_id = $2 AND (authorized_at > $3 OR (explicitly_stopped AND stopped_at >= $3))`, matter, contact, authorizedAt)
	if err != nil {
		return "", err
	}
	if len(newer) > 0 {
		row.Status, row.StoppedAt, row.StoppedBy = AutopayStopped, &now, client
		if err := s.insertAutopay(t.ctx, row); err != nil {
			return "", err
		}
		return id, t.created(AutopayRecord, id, autopayAudit(row), "Earlier client consent recorded without superseding newer consent or explicit stop")
	}
	for _, old := range olds {
		before := old
		old.Status, old.StoppedAt, old.StoppedBy, old.UpdatedAt = AutopayStopped, &now, client, now
		if err := s.updateAutopay(t.ctx, old); err != nil {
			return "", err
		}
		if err := t.diff(AutopayRecord, old.ID, autopayAudit(before), autopayAudit(old), "Replaced by autopay "+string(id)); err != nil {
			return "", err
		}
	}
	if err := s.insertAutopay(t.ctx, row); err != nil {
		return "", err
	}
	if len(olds) > 0 {
		// The work of moving the matter's scheduled charges commits with the new
		// source, so a crash after this commit can't leave a charge on the old one.
		if err := s.queueMatterSync(t.ctx, matter); err != nil {
			return "", err
		}
		t.autopayMatters = append(t.autopayMatters, matter)
	}
	return id, t.created(AutopayRecord, id, autopayAudit(row), "Client turned on invoice autopay with "+s.autopayProcessorName(t.ctx, row.Processor)+" charge "+src.ChargeID)
}

// enrollWithPayment is enrollAutopayIn inside the transaction that records the payment
// src names, under a savepoint: the autopay and the consent it holds commit with the
// payment, never after it. When the autopay can't be saved, failed says why and only the
// savepoint rolls back, with the audit rows and work enrollAutopayIn queued, so the
// payment still commits and its caller tries once more on its own (turnOnAutopay). fatal
// is an error that leaves t unusable; the whole write must then fail.
func (s *Service) enrollWithPayment(t *txn, client domain.ID, in autopayAsk, contact, matter domain.ID, src autopaySource) (id domain.ID, failed, fatal error) {
	changes, events, matters := len(t.changes), len(t.events), len(t.autopayMatters)
	undo := func() {
		t.changes, t.events, t.autopayMatters = t.changes[:changes], t.events[:events], t.autopayMatters[:matters]
	}
	tx := audit.Tx(t.ctx, s.autopayDB)
	if tx == nil {
		// No database transaction to join (a store without one): save it as turnOnAutopay
		// would, right here.
		if id, failed = s.enrollAutopayIn(t, client, in, contact, matter, src); failed != nil {
			undo()
			return "", failed, nil
		}
		return id, nil, nil
	}
	if _, err := tx.ExecContext(t.ctx, `SAVEPOINT autopay_enroll`); err != nil {
		return "", nil, err
	}
	if id, failed = s.enrollAutopayIn(t, client, in, contact, matter, src); failed != nil {
		undo()
		if _, err := tx.ExecContext(t.ctx, `ROLLBACK TO SAVEPOINT autopay_enroll`); err != nil {
			return "", nil, err
		}
		id = ""
	}
	if _, err := tx.ExecContext(t.ctx, `RELEASE SAVEPOINT autopay_enroll`); err != nil {
		return "", nil, err
	}
	return id, failed, nil
}

// paymentStopped makes a portal or processor payment return right after the transaction
// that records it commits, before anything after that commit runs, as a crash there would.
// Tests set it with StopAfterPaymentForTest.
var paymentStopped atomic.Bool

// StopAfterPaymentForTest stops (or lets go on again) a portal LawPay payment and a
// processor module's payment callback right after the payment's transaction commits, so a
// test can show what that commit holds when the process dies there.
func StopAfterPaymentForTest(stop bool) { paymentStopped.Store(stop) }

// autopayAudit is the audit view of an autopay: everything but the display names.
func autopayAudit(a InvoiceAutopay) InvoiceAutopay {
	a.MatterName, a.ContactName, a.ProcessorName, a.Attention, a.Charges = "", "", "", "", nil
	return a
}

func chargeAudit(c AutopayCharge) AutopayCharge {
	c.InvoiceNumber, c.Attention = "", ""
	return c
}

// queueAutopaySync saves, in the billing write's own transaction, an invoice_autopay_sync
// row for each invoice t changed that autopay may need to act on: one with a scheduled
// charge or a call that got no answer, one with a failed charge whose processor hasn't
// settled it (the processor may still retry it, so a write that leaves the invoice owing
// less than that charge cancels those retries: cancelRetriesNotWanted), one that already
// has a row (a sync may be working it now), or one t sent on a matter with an active
// autopay. A new row, and an existing
// row on each write, gets a new version from the invoice_autopay_sync_version sequence,
// which never hands out a value twice. A sync that read the invoice before this write
// commits keeps the row, even when another sync deleted the row it read and this write
// saved a new one, and the invoice is compared again. afterCommit works the rows after the commit and the minute
// tick finishes any a crash left, so the change and the work it calls for commit together.
func (s *Service) queueAutopaySync(t *txn) error {
	if !s.autopayOn() || inAutopay(t.ctx) || len(t.mirror) == 0 {
		return nil
	}
	now := s.now()
	for id, inv := range t.mirror {
		if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at)
SELECT $1, $2 OR EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled'), 1, $4, $4
WHERE EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled')
 OR EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND status = 'failed' AND NOT processor_settled)
 OR EXISTS (SELECT 1 FROM invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting')
 OR EXISTS (SELECT 1 FROM invoice_autopay_sync WHERE invoice_id = $1)
 OR ($2 AND EXISTS (SELECT 1 FROM invoice_autopay WHERE matter_id = $3 AND status = 'active'))
ON CONFLICT (invoice_id) DO UPDATE SET sent = invoice_autopay_sync.sent OR EXCLUDED.sent, seq = invoice_autopay_sync.seq + 1, version = nextval('invoice_autopay_sync_version'), updated_at = EXCLUDED.updated_at`,
			string(id), t.autopaySent == id && !inv.AutopayDeliveryPending, string(inv.MatterID), now); err != nil {
			return err
		}
	}
	return nil
}

// afterCommit runs after every billing write: an invoice that was sent, or whose balance
// or status changed, gets its scheduled charge made, kept, moved or cancelled, from the
// invoice_autopay_sync rows the write saved.
func (s *Service) afterCommit(ctx context.Context, t *txn) {
	if !s.autopayOn() || inAutopay(ctx) || len(t.mirror) == 0 || autopaySyncStopped.Load() {
		return
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	for id := range t.mirror {
		if err := s.runAutopaySync(ctx, id); err != nil {
			log.Printf("autopay: invoice %s: %v", id, err)
		}
	}
}

// autopaySyncStopped makes afterCommit, and turnOnAutopay after it replaces an autopay,
// return before they work the rows a write saved, as a crash right after the commit
// would. Tests set it with StopAutopaySyncForTest.
var autopaySyncStopped atomic.Bool

// StopAutopaySyncForTest stops (or starts again) the work afterCommit does after a billing
// write, and the work turnOnAutopay does after a new autopay replaces an old one, so a
// test can show that the minute tick finishes what a crash after the commit left.
func StopAutopaySyncForTest(stop bool) { autopaySyncStopped.Store(stop) }

// autopayInvoiceRead runs right after a sync reads the invoice and before it saves any
// call, so a test can commit a billing write at that point. Tests set it with
// OnAutopayInvoiceReadForTest.
var autopayInvoiceRead atomic.Pointer[func(domain.ID)]

// OnAutopayInvoiceReadForTest sets (or, with nil, clears) a func that each invoice sync
// runs after it reads the invoice and before it saves a schedule or cancel call.
func OnAutopayInvoiceReadForTest(f func(invoice domain.ID)) {
	if f == nil {
		autopayInvoiceRead.Store(nil)
		return
	}
	autopayInvoiceRead.Store(&f)
}

// errAutopaySyncWaits is syncInvoice's answer when the invoice needs a new charge on an
// autopay whose processor module is disabled or lost its payment.plans.v1 setup: nothing
// is scheduled now, and the invoice's work stays saved for when the module is back.
var errAutopaySyncWaits = errors.New("billing: the autopay's module can't be reached, so the invoice waits for it")

// runAutopaySync works the invoice's invoice_autopay_sync row, if any, and deletes it once
// the invoice is settled: the sync finished, the processor gave a clear answer that was
// recorded, or a schedule call that got no answer is stored for the minute tick to send
// again. An invoice whose new charge waits for an autopay module that is disabled or lost
// its setup keeps its row, so the minute tick schedules it once the module is back. A cancel that got no answer keeps the row: the charge it cancels may still need
// its replacement, so the row stays until the cancel is confirmed and the replacement is
// scheduled. A row left by any other failure is tried again by the minute tick, and a
// write that commits while the sync runs gives the row a new version, so it stays for
// the next sync. The delete compares the version the sync read, which a row saved again
// after another core's sync deleted it never repeats. Callers hold autopayMu.
func (s *Service) runAutopaySync(ctx context.Context, id domain.ID) error {
	var sent bool
	var version int64
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT sent, version FROM invoice_autopay_sync WHERE invoice_id = $1`, id).Scan(&sent, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.syncInvoice(ctx, id, sent)
	if errors.Is(err, errAutopaySyncWaits) {
		// The row stays, still marked sent, so the minute tick schedules the invoice once
		// the autopay's module is back.
		return nil
	}
	if errors.Is(err, errAutopayRetriesLive) {
		// The processor didn't confirm a cancel of a failed charge's retries on an invoice
		// that no longer owes it. The row stays, so the minute tick asks again.
		return err
	}
	if err != nil {
		var pe *PaymentError
		if !errors.As(err, &pe) {
			waiting, werr := s.waitingCall(ctx, `invoice_id = $1`, id)
			if werr != nil || waiting == nil {
				return err
			}
		}
	}
	cancel, cerr := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND invoice_id = $1`, id)
	if cerr != nil || cancel != nil {
		return errors.Join(err, cerr)
	}
	if _, derr := s.apConn(ctx).ExecContext(ctx, `DELETE FROM invoice_autopay_sync WHERE invoice_id = $1 AND version = $2`, id, version); derr != nil && err == nil {
		err = derr
	}
	return err
}

// finishAutopaySyncs works every invoice_autopay_sync row a crash or a failure left. The
// minute tick runs it before sending calls again. A row whose invoice has a call waiting
// for a module that can't be reached now stays for a later tick.
func (s *Service) finishAutopaySyncs(ctx context.Context) error {
	if !s.autopayOn() {
		return nil
	}
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT invoice_id FROM invoice_autopay_sync ORDER BY created_at, invoice_id`)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	var first error
	for _, id := range ids {
		if !s.callModuleReady(ctx, id) {
			continue
		}
		if err := s.runAutopaySync(ctx, id); err != nil {
			log.Printf("autopay: invoice %s: %v", id, err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}

// matterSyncInvoices are the invoices on matter $1 that hold a scheduled charge, a failed
// charge its processor hasn't settled (the processor may still retry it on the old
// source), or a module call that got no answer, each with whether it holds a scheduled
// charge. A failed charge doesn't count as scheduled, so its invoice is compared as one
// that wasn't sent and gets no new charge.
const matterSyncInvoices = `SELECT invoice_id, bool_or(scheduled) AS scheduled, min(created_at) AS first_at FROM (
 SELECT invoice_id, true AS scheduled, created_at FROM invoice_autopay_charges WHERE matter_id = $1 AND status = 'scheduled'
 UNION ALL
 SELECT invoice_id, false, created_at FROM invoice_autopay_charges WHERE matter_id = $1 AND status = 'failed' AND NOT processor_settled
 UNION ALL
 SELECT c.invoice_id, false, c.created_at FROM invoice_autopay_module_calls c JOIN invoice_autopay a ON a.id = c.autopay_id WHERE a.matter_id = $1 AND c.status = 'waiting'
) x GROUP BY invoice_id`

// queueMatterSync saves, in the transaction that replaces the matter's autopay, an
// invoice_autopay_sync row for every invoice on matter that holds a scheduled charge, a
// failed charge its processor hasn't settled, or a module call that got no answer, so the
// change of source and the work of moving those charges commit together. A row already
// there is marked sent when the invoice holds a scheduled charge and gets a new version,
// so a sync that read the old autopay before this commit keeps the row and the invoice is
// compared again. syncMatter works the rows right after the commit, and the minute tick
// finishes any a crash left: each scheduled charge on the old source is cancelled there
// and scheduled again on the new one, and each failed charge on the old source has its
// processor retries cancelled (cancelRetriesNotWanted), with no new charge for its invoice.
// A cancel the processor doesn't confirm keeps the row, so the minute tick sends it again.
func (s *Service) queueMatterSync(ctx context.Context, matter domain.ID) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at)
SELECT invoice_id, scheduled, 1, $2, $2 FROM (`+matterSyncInvoices+`) w
ON CONFLICT (invoice_id) DO UPDATE SET sent = invoice_autopay_sync.sent OR EXCLUDED.sent, seq = invoice_autopay_sync.seq + 1, version = nextval('invoice_autopay_sync_version'), updated_at = EXCLUDED.updated_at`,
		string(matter), s.now())
	return err
}

// syncMatter re-checks every invoice on matter that has a scheduled charge, a failed
// charge its processor hasn't settled, or a module call that got no answer, so the
// charges follow a new autopay source and nothing more runs on the old one. turnOnAutopay
// saved each invoice's work as an invoice_autopay_sync row in the transaction that
// replaced the source; syncSaved saves one for any invoice that got a charge or call
// since, so a cancel confirmed before a crash still gets its replacement from the minute
// tick.
func (s *Service) syncMatter(ctx context.Context, matter domain.ID) {
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT invoice_id FROM (`+matterSyncInvoices+`) w ORDER BY first_at, invoice_id`, matter)
	if err != nil {
		log.Printf("autopay: matter %s: %v", matter, err)
		return
	}
	ids, err := scanIDs(rows)
	if err != nil {
		log.Printf("autopay: matter %s: %v", matter, err)
		return
	}
	for _, id := range ids {
		if err := s.syncSaved(ctx, id); err != nil {
			log.Printf("autopay: invoice %s: %v", id, err)
		}
	}
}

// saveSentSync saves the invoice's invoice_autopay_sync row as a sent invoice, or marks
// the row there sent and gives it a new version, so the minute tick compares the invoice
// again and may schedule it.
func (s *Service) saveSentSync(ctx context.Context, id domain.ID) error {
	now := s.now()
	_, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at) VALUES ($1, true, 1, $2, $2)
ON CONFLICT (invoice_id) DO UPDATE SET sent = true, seq = invoice_autopay_sync.seq + 1, version = nextval('invoice_autopay_sync_version'), updated_at = EXCLUDED.updated_at`, string(id), now)
	return err
}

// syncSaved saves an invoice_autopay_sync row for the invoice, unless one is there, then
// works it, so the work stays saved until the invoice is settled. Callers hold autopayMu.
func (s *Service) syncSaved(ctx context.Context, id domain.ID) error {
	if _, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at)
SELECT $1, EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled'), 1, $2, $2
ON CONFLICT (invoice_id) DO NOTHING`, string(id), s.now()); err != nil {
		return err
	}
	return s.runAutopaySync(ctx, id)
}

// syncInvoice compares what the processor should hold for the invoice with the charge it
// holds. sent is true when the invoice was just sent: only a send schedules a new charge.
// A charge whose date has come is left alone, since the processor may be charging it.
// Each charge stays with the processor recorded on it and each new one goes to the
// autopay's recorded processor, whatever payments.processor says now. A processor module
// that is disabled or lost its payment.plans.v1 setup gets no call: its charge stays as it
// is and nothing new is scheduled for its autopay now. An invoice that needs a new charge
// on such an autopay answers errAutopaySyncWaits, so its work stays saved and the charge
// is scheduled once the module is back. A charge staff need to check holds the invoice until
// they mark it checked. A module charge flagged occurrence_mismatch or transaction_conflict
// whose schedule may still run is still cancelled with its module when the invoice no
// longer matches it; the flag and its hold stay, and a cancel that got no answer keeps the
// invoice's saved work (runAutopaySync) until the module confirms it. A module call that got no answer is sent again first, only while
// the state it was made for holds; a schedule_invoice call whose autopay was turned off or
// replaced is abandoned instead, and the invoice is compared as a sent one, so the new
// autopay schedules it with a new request_id. A failed charge the processor may still
// retry is cancelled with its processor once the invoice no longer owes its amount or the
// charge's autopay was replaced or turned off (cancelRetriesNotWanted).
func (s *Service) syncInvoice(ctx context.Context, id domain.ID, sent bool) error {
	abandoned, err := s.retireAutopayCalls(ctx, id)
	if err != nil {
		return err
	}
	again, err := s.retryScheduleCall(ctx, id)
	if err != nil {
		return err
	}
	sent = sent || abandoned || again
	if err := s.cancelRetriesNotWanted(ctx, id); err != nil {
		return err
	}
	cur, err := s.scheduledCharge(ctx, id)
	if err != nil || cur == nil && !sent {
		return err
	}
	today := s.today(ctx)
	if cur != nil {
		waiting, err := s.cancelWaiting(ctx, *cur)
		if err != nil {
			return err
		}
		if waiting {
			// A cancel that got no answer is sent again first; the invoice is then
			// compared as if it had no charge.
			err := s.cancelCharge(ctx, *cur, "Autopay cancel sent again")
			if err != nil && !errors.Is(err, errAutopayAlreadyCharged) {
				return err
			}
			// The invoice had a charge, so it was sent and may get a new schedule.
			sent = true
			if cur, err = s.scheduledCharge(ctx, id); err != nil {
				return err
			}
		}
	}
	// An invoice another autopay charge was already collected for is charged no second time.
	// A charge marked paid holds its invoice from any new schedule, so a scheduled charge
	// beside it is one scheduled before that money came in: most often the replacement of a
	// cancelled charge the processor ran anyway, whose money is set aside for staff
	// (setAsideCharge). It is cancelled with its processor through the stored cancel call,
	// whatever its date, and nothing new is scheduled. A cancel that gets no answer stays
	// waiting and keeps the invoice's saved work, so the minute tick sends it again.
	if cur != nil && (cur.AttentionCode == "" || scheduleMayRun(*cur)) {
		taken, err := s.invoiceCollected(ctx, id, cur.ID)
		if err != nil {
			return err
		}
		if taken {
			err := s.cancelCharge(ctx, *cur, "Another autopay charge for this invoice was already collected, so this one is cancelled and autopay charges the invoice no second time")
			if errors.Is(err, errAutopayAlreadyCharged) {
				// It ran before the cancel; its occurrence event records the money once.
				return nil
			}
			return err
		}
	}
	// A charge staff need to check is left alone, except a module charge flagged
	// occurrence_mismatch or transaction_conflict whose schedule may still run
	// (scheduleMayRun): it is still compared with the invoice, and cancelled with its
	// module when the invoice was paid, voided or credited or its balance or due date
	// changed, so the client is never charged for an invoice that no longer owes it. Its
	// flag stays (cancelledFlagged) and holds the invoice from a new schedule until staff
	// mark it checked.
	held := cur != nil && scheduleMayRun(*cur)
	if cur != nil && cur.AttentionCode != "" && !held {
		return nil
	}
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return err
	}
	if f := autopayInvoiceRead.Load(); f != nil {
		(*f)(id)
	}
	var ap *InvoiceAutopay
	if inv.Open() && !inv.AutopayDeliveryPending {
		if ap, err = s.matterAutopay(ctx, inv.MatterID); err != nil {
			return err
		}
	}
	if ap != nil && cur == nil {
		// A new schedule needs autopay still offered and its processor reachable, and never
		// repeats a charge that was already paid or failed for this invoice. A schedule_unknown
		// hold staff marked collected counts as paid here.
		done, err := s.queryCharges(ctx, `WHERE invoice_id = $1 AND status IN ('paid', 'failed')`, id)
		if err != nil {
			return err
		}
		// Nor does it schedule while a schedule whose outcome is unknown stands: the processor
		// may hold that charge, so a second one could charge the invoice twice. An
		// occurrence_mismatch or transaction_conflict charge no longer scheduled holds the
		// invoice the same way until staff mark it checked: its module confirmed a cancel of
		// the old schedule (cancelledFlagged), but what it reported isn't checked yet.
		unknown, err := s.queryCharges(ctx, `WHERE invoice_id = $1 AND attention IN ($2, $3, $4)`, id, attentionScheduleUnknown, attentionMismatch, attentionConflict)
		if err != nil {
			return err
		}
		if len(done) > 0 || len(unknown) > 0 || s.setting(ctx, "payments.autopay_enabled") != "true" {
			ap = nil
		} else if !s.autopayProcessorReady(ctx, ap.Processor) {
			// The autopay's module is disabled or lost its setup. The invoice still needs its
			// charge once the module is back, so the work stays saved.
			return errAutopaySyncWaits
		}
	}
	start := inv.DueOn
	if start == "" || start <= today {
		start = addDays(today, autopayOne)
	}
	over := ap != nil && inv.BalanceDueCents > ap.CapCents
	if cur != nil {
		// A due date already reached must not postpone an otherwise unchanged charge.
		sameDate := cur.ScheduledFor == start || (cur.ScheduledFor <= today && inv.DueOn <= cur.ScheduledFor)
		if ap != nil && !over && cur.AutopayID == ap.ID && cur.AmountCents == inv.BalanceDueCents && sameDate {
			return nil
		}
		err := s.cancelCharge(ctx, *cur, "Invoice "+inv.Number+" changed before its autopay date")
		if errors.Is(err, errAutopayAlreadyCharged) {
			// The processor already ran it; its occurrence event records the payment.
			return nil
		}
		if err != nil {
			return err
		}
		if held {
			// The module confirmed the flagged schedule won't run; the charge keeps its flag
			// and holds the invoice, so nothing new is scheduled until staff check it.
			return nil
		}
		if ap != nil && !s.autopayProcessorReady(ctx, ap.Processor) {
			// The old charge is cancelled; the new one waits for the autopay's module.
			return errAutopaySyncWaits
		}
	}
	if over {
		s.overLimitEmail(ctx, *ap, inv)
		return nil
	}
	if ap == nil {
		return nil
	}
	return s.scheduleCharge(ctx, *ap, inv, start)
}

func (s *Service) autopayGateway(ctx context.Context) (adapters.LawPay, lawPaySettings, error) {
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return nil, st, err
	}
	return s.gateway(st), st, nil
}

// outcomeUnknown is the outcome stored on a LawPay schedule call whose answer stayed
// unclear until its date came, when asking again could no longer tell.
const outcomeUnknown = "outcome_unknown"

// The points of a LawPay schedule call a test can hold it at (OnLawPayScheduleForTest).
const (
	// LawPayScheduleAnswered is after LawPay answered the call with a scheduled charge and
	// before that charge is recorded.
	LawPayScheduleAnswered = "answered"
	// LawPayScheduleDateCame is after the call was read with its date come and before it is
	// answered outcome_unknown.
	LawPayScheduleDateCame = "date_came"
)

// lawPayScheduleHook runs at each point of a LawPay schedule call, so a test can run
// another core there. Tests set it with OnLawPayScheduleForTest.
var lawPayScheduleHook atomic.Pointer[func(domain.ID, string)]

// OnLawPayScheduleForTest sets (or, with nil, clears) a func that each LawPay schedule
// call runs at LawPayScheduleAnswered and LawPayScheduleDateCame.
func OnLawPayScheduleForTest(f func(invoice domain.ID, point string)) {
	if f == nil {
		lawPayScheduleHook.Store(nil)
		return
	}
	lawPayScheduleHook.Store(&f)
}

// lawPayRefused reports whether err is LawPay's clear refusal of a request: a 4xx answer
// other than a timeout, a conflict (an idempotent request still running), too early or
// too many requests. Anything else (no answer, a 5xx, an unreadable body) is unclear.
func lawPayRefused(err error) (*adapters.LawPayError, bool) {
	var lp *adapters.LawPayError
	if !errors.As(err, &lp) {
		return nil, false
	}
	switch lp.HTTPStatus {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooEarly, http.StatusTooManyRequests:
		return lp, false
	}
	return lp, lp.HTTPStatus >= http.StatusBadRequest && lp.HTTPStatus < http.StatusInternalServerError
}

// finishLawPaySchedule sends a stored LawPay schedule call: ScheduleFromCharge from the
// call's autopay's source charge, for the call's amount and date, with an idempotency key
// made from the call's request_id, so asking again after an unclear answer gets the same
// scheduled charge back and never a second one. The charge LawPay returns is recorded for
// the call's own autopay; the caller then compares it with the invoice as it is now, so
// one for an invoice that was paid, voided or credited meanwhile, or for an autopay that
// was turned off or replaced, is cancelled before its date. An unclear answer keeps the
// call waiting for the next sync or timed read. A clear refusal answers the call; while
// its autopay holds and the invoice is open, the client and responsible attorney get the
// failed-charge email. A call still unclear when its date comes can't be asked again
// (LawPay takes no schedule that starts today or earlier), so it is answered as
// outcome_unknown, a schedule_unknown charge holds the invoice from any new schedule until
// staff mark it checked, and the responsible attorney is asked to check LawPay. Only a
// call still waiting is answered that way. Another core may be receiving LawPay's answer
// to the same call at that moment; the charge it names is still recorded, and the hold
// lifted, while staff haven't checked it (recordScheduledCall). It reports whether the
// call ended with no charge for an autopay that no longer holds.
func (s *Service) finishLawPaySchedule(ctx context.Context, call autopayCall) (bool, error) {
	ctx = audit.Detach(ctx)
	ap, err := s.autopayRow(ctx, call.AutopayID, false)
	if err != nil {
		return false, err
	}
	inv, err := s.invoice(ctx, call.InvoiceID)
	if err != nil {
		return false, err
	}
	holds := scheduleCallState(ap) == call.State
	if call.ScheduledFor <= s.today(ctx) {
		if f := lawPayScheduleHook.Load(); f != nil {
			(*f)(call.InvoiceID, LawPayScheduleDateCame)
		}
		// The answer and its hold commit together, so a crash between them never leaves the
		// call answered with nothing holding the invoice. The call's row lock orders this
		// with another core that is recording LawPay's answer to the same call: the call is
		// answered outcome_unknown only while it is still waiting, so a charge that core
		// recorded first is kept as it is, with no hold and no email.
		unknown := false
		if err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			unknown = false
			var status string
			if err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT status FROM invoice_autopay_module_calls WHERE request_id = $1 FOR UPDATE`, call.RequestID).Scan(&status); err != nil {
				return err
			}
			if status != "waiting" {
				return nil
			}
			if err := s.answerCall(t.ctx, call.RequestID, outcomeUnknown); err != nil {
				return err
			}
			unknown = true
			_, err := s.holdUnknownIn(t, call)
			return err
		}); err != nil || !unknown {
			return false, err
		}
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+" asked LawPay to schedule "+dollars(call.AmountCents)+" for invoice "+inv.Number+
			" on "+call.ScheduledFor+" but got no clear answer before that date. LawPay may run that charge without Togavsu recording it. Check the scheduled charges in LawPay.")
		s.scheduleUnknownEmail(ctx, ap, inv, call)
		return false, nil
	}
	g, _, err := s.autopayGateway(ctx)
	if err != nil {
		return false, err
	}
	rec, err := g.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: ap.SourceChargeID, AmountCents: int64(call.AmountCents),
		Schedule:       adapters.Schedule{Start: call.ScheduledFor, IntervalUnit: adapters.IntervalMonth, IntervalDelay: autopayOne},
		MaxOccurrences: autopayOne, IdempotencyKey: autopayKeyFor("schedule", call.RequestID)})
	if err == nil && rec.ID == "" {
		err = errors.New("LawPay returned no scheduled charge id")
	}
	if err == nil {
		if f := lawPayScheduleHook.Load(); f != nil {
			(*f)(call.InvoiceID, LawPayScheduleAnswered)
		}
		return false, s.recordScheduledCall(ctx, call, ap, inv, rec.ID)
	}
	lp, refused := lawPayRefused(err)
	if !refused {
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+" couldn't confirm whether LawPay scheduled invoice "+inv.Number+
			"; Togavsu asks again with the same idempotency key on the next read: "+err.Error())
		return false, err
	}
	if err := s.answerCall(ctx, call.RequestID, "refused:"+lp.SafeCode()); err != nil {
		return false, err
	}
	s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+": LawPay didn't schedule invoice "+inv.Number+": "+lp.SafeMessage()+" ("+lp.Error()+")")
	if !holds {
		return true, nil
	}
	if inv.Open() {
		s.failedEmail(ctx, ap, inv, AutopayCharge{AmountCents: call.AmountCents, ScheduledFor: call.ScheduledFor})
	}
	return false, nil
}

// cancelCharge cancels a scheduled charge with the processor recorded on it and marks it
// cancelled. A charge LawPay already ran is left for the poll to record; a module's
// already_charged answer is errAutopayAlreadyCharged, left for its occurrence event.
func (s *Service) cancelCharge(ctx context.Context, c AutopayCharge, reason string) error {
	if processorOf(c.Processor) != BuiltinLawPay {
		return s.cancelOnModuleCharge(ctx, c, reason)
	}
	return s.cancelOnLawPayCharge(ctx, c, reason)
}

// cancelOnLawPayCharge asks LawPay to cancel a scheduled charge. The cancel is stored as a
// waiting cancel_scheduled call (module lawpay) before it is sent, as a module's is, so
// one that gets no clear answer is sent again with the same idempotency key by the next
// sync, the minute tick's retry and a stop, until LawPay confirms it: its answer, or a read
// of the scheduled charge, names that scheduled charge and shows it cancelled. A success
// answer that shows it still active, or names another id, confirms nothing. The charge stays
// scheduled meanwhile and the poll still records anything LawPay charges. A cancel LawPay
// clearly refuses, or one still unclear when the charge's date comes (LawPay may be
// running it), is answered, the charge is marked cancel_unknown for staff to check, which
// holds its invoice until they mark it checked, and the responsible attorney is emailed to
// check LawPay. A cancel_scheduled call whose charge is no longer scheduled with the same
// id is abandoned (retireAutopayCalls). A stop also cancels a failed charge LawPay hasn't
// settled, since LawPay may retry it: the same call and confirmation rules apply, a
// confirmed cancel leaves the charge failed for the read to settle, and one LawPay doesn't
// confirm refuses the stop (failedCancelUnconfirmed).
func (s *Service) cancelOnLawPayCharge(ctx context.Context, c AutopayCharge, reason string) error {
	ctx = audit.Detach(ctx)
	if _, err := s.retireAutopayCalls(ctx, c.InvoiceID); err != nil {
		return err
	}
	call, err := s.cancelCall(ctx, c)
	if err != nil {
		return err
	}
	g, _, err := s.autopayGateway(ctx)
	if err != nil {
		return err
	}
	// Only an answer that names this scheduled charge and shows it cancelled confirms the
	// cancel. Any other answer, even a success, is read back from LawPay; if the read
	// doesn't show it cancelled either, the cancel stays waiting and is sent again.
	rec, err := g.CancelScheduled(ctx, c.ScheduledID, autopayKeyFor("cancel", c.ScheduledID))
	if err == nil && !cancelledAt(rec, c.ScheduledID) {
		err = errors.New("LawPay did not confirm cancellation of the requested scheduled charge")
	}
	if err != nil {
		if back, gerr := g.GetScheduled(ctx, c.ScheduledID); gerr == nil && cancelledAt(back, c.ScheduledID) {
			err = nil
		}
	}
	if err == nil {
		return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.answerCall(t.ctx, call.RequestID, AutopayChargeCancelled); err != nil {
				return err
			}
			row, err := s.chargeRow(t.ctx, c.ID, true)
			if err != nil || row == nil || row.Status != AutopayChargeScheduled {
				return err
			}
			before := *row
			row.Status, row.AttentionCode, row.UpdatedAt = AutopayChargeCancelled, "", s.now()
			if err := s.updateCharge(t.ctx, *row); err != nil {
				return err
			}
			return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), reason)
		})
	}
	lp, refused := lawPayRefused(err)
	if c.Status == AutopayChargeFailed {
		return s.failedCancelUnconfirmed(ctx, c, call.RequestID, refused, lp, err)
	}
	if !refused && c.ScheduledFor > s.today(ctx) {
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" couldn't be confirmed cancelled; Togavsu asks LawPay again on the next read: "+err.Error())
		return err
	}
	outcome := outcomeUnknown
	if refused {
		outcome = "refused:" + lp.SafeCode()
	}
	// The answer and the staff flag commit together, so a failed flag write leaves the
	// cancel waiting to be sent again instead of a live charge with no flag.
	if werr := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if err := s.answerCall(t.ctx, call.RequestID, outcome); err != nil {
			return err
		}
		return s.setChargeAttentionIn(t, c.ID, attentionCancelUnknown, "LawPay didn't confirm a cancel")
	}); werr != nil {
		return werr
	}
	c.AttentionCode = attentionCancelUnknown
	msg := s.chargeAttention(ctx, c)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+": "+msg+" LawPay said: "+err.Error())
	s.cancelUnknownEmail(ctx, c)
	return &PaymentError{Message: msg, Code: "autopay_cancel_failed", HTTPStatus: http.StatusBadGateway}
}

// failedCancelUnconfirmed answers a cancel of a failed charge's LawPay retries that LawPay
// didn't confirm, and refuses the stop that asked for it (409). Nothing else sends that
// cancel again, so the call is answered instead of left waiting; the next stop asks again
// with the same idempotency key, so a cancel LawPay made from this try is confirmed then.
// The charge keeps its status and the read keeps recording anything LawPay collects.
func (s *Service) failedCancelUnconfirmed(ctx context.Context, c AutopayCharge, request string, refused bool, lp *adapters.LawPayError, err error) error {
	outcome := outcomeUnknown
	if refused {
		outcome = "refused:" + lp.SafeCode()
	}
	if aerr := s.answerCall(ctx, request, outcome); aerr != nil {
		return aerr
	}
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" failed, LawPay may still retry it, and LawPay didn't confirm a cancel of those retries: "+err.Error())
	return s.retriesUnconfirmed(ctx, "LawPay", c)
}

// retriesUnconfirmed refuses a stop (409) because the processor named name didn't confirm
// that a failed charge's retries are cancelled, so it could still collect the charge.
func (s *Service) retriesUnconfirmed(ctx context.Context, name string, c AutopayCharge) error {
	number := string(c.InvoiceID)
	if inv, ierr := s.invoice(ctx, c.InvoiceID); ierr == nil {
		number = inv.Number
	}
	return &PaymentError{Message: "The autopay charge of " + dollars(c.AmountCents) + " for invoice " + number + " failed, and " + name + " may still try it again by itself. " +
		name + " didn't confirm a cancel of that charge, so it could still collect it, and autopay is still on. Try again in a few minutes. If this keeps happening, the firm can check the charge in " + name + ".",
		Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
}

// cancelledAt reports whether a LawPay answer names scheduled charge id and shows it
// cancelled.
func cancelledAt(rec adapters.Recurring, id string) bool {
	return rec.ID == id && rec.Status == adapters.RecurringCancelled
}

func autopayKeyFor(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "autopay-" + hex.EncodeToString(sum[:])
}

// PollAutopayIfDue reads the LawPay charges whose date has come (or comes tomorrow, in
// case LawPay's day starts before the firm's) from LawPay, paced by
// payments.plan_poll_minutes (PRD 5.6). On every call, whatever that pace, it finishes the
// autopay work billing writes left, sends again any schedule or cancel call to LawPay or
// call to a payment module that got no clear answer, with its same request_id, and
// applies paid charges still waiting to be applied. The core's minute tick calls it.
// Until payments.plan_poll_minutes is in the registry, each tick reads.
func (s *Service) PollAutopayIfDue(ctx context.Context) error {
	if !s.autopayOn() {
		return nil
	}
	minutes, paced := s.settingIntOK(ctx, "payments.plan_poll_minutes")
	s.autopayPollMu.Lock()
	due := !paced || s.autopayPolled.IsZero() || s.now().Sub(s.autopayPolled) >= time.Duration(minutes)*lawPayMinute
	if due {
		s.autopayPolled = s.now()
	}
	s.autopayPollMu.Unlock()
	var err error
	if due {
		by := addDays(s.today(ctx), autopayOne)
		err = s.pollCharges(ctx, func(c AutopayCharge) bool { return c.ScheduledFor <= by })
	}
	if serr := s.finishAutopaySyncs(ctx); err == nil {
		err = serr
	}
	if rerr := s.retryModuleCalls(ctx); err == nil {
		err = rerr
	}
	if aerr := s.finishApplications(ctx); err == nil {
		err = aerr
	}
	return err
}

// PollAutopay reads every scheduled LawPay charge's occurrences from LawPay and records
// what it finds: a paid charge once, keyed by its transaction id, and a failed one once.
// Money is written only from what the LawPay API returns. A payment module reports its
// own charges with events instead. PollAutopay also sends again any schedule call to
// LawPay or call to a module that got no clear answer.
func (s *Service) PollAutopay(ctx context.Context) error {
	err := s.pollCharges(ctx, func(AutopayCharge) bool { return true })
	if serr := s.finishAutopaySyncs(ctx); err == nil {
		err = serr
	}
	if rerr := s.retryModuleCalls(ctx); err == nil {
		err = rerr
	}
	if aerr := s.finishApplications(ctx); err == nil {
		err = aerr
	}
	return err
}

// A charge LawPay already holds is read and recorded whatever payments.processor says
// now, so a switch to a processor module never leaves a paid charge unrecorded.
func (s *Service) pollCharges(ctx context.Context, pick func(AutopayCharge) bool) error {
	if !s.autopayOn() {
		return nil
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	// A failed charge is read too, however long after its date, until LawPay settles it:
	// LawPay may retry it on its own and collect, and that money must still be recorded once.
	rows, err := s.queryCharges(ctx, `WHERE processor = $1 AND (status = 'scheduled' OR status = 'failed' AND NOT processor_settled)
 ORDER BY scheduled_for, id`, BuiltinLawPay)
	if err != nil {
		return err
	}
	var firstErr error
	for _, c := range rows {
		if !pick(c) {
			continue
		}
		g, st, err := s.autopayGateway(ctx)
		if err != nil {
			return err
		}
		if err := s.readLawPayCharge(ctx, g, st, c); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// readLawPayCharge reads one LawPay charge's occurrences and records what it finds: a paid
// occurrence once, a failed one once, and a failed charge LawPay finished as settled. It
// answers the first error. Callers hold autopayMu.
func (s *Service) readLawPayCharge(ctx context.Context, g adapters.LawPay, st lawPaySettings, c AutopayCharge) error {
	occ, err := g.ListOccurrences(ctx, c.ScheduledID)
	if err != nil {
		return err
	}
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	paid := false
	for _, o := range occ {
		switch o.Status {
		case adapters.OccurrencePaid:
			if o.TransactionID != "" {
				paid = true
				keep(s.recordAutopayPaid(ctx, c, o, st))
			}
		case adapters.OccurrenceFailed:
			reason := fmt.Sprintf("LawPay reported the charge failed after %d attempts.", o.Attempts)
			if o.Attempts == autopayOne {
				reason = "LawPay reported the charge failed."
			}
			keep(s.recordChargeFailed(ctx, c, reason, nil))
		}
	}
	if c.Status == AutopayChargeFailed && !paid {
		keep(s.settleFailedCharge(ctx, g, c, occ))
	}
	return firstErr
}

// settleFailedCharge marks a failed LawPay charge settled once LawPay reads it as finished
// with no further attempts: every occurrence ignored, or the scheduled charge cancelled.
// The read then stops reading it. Until then LawPay may still retry it and collect.
func (s *Service) settleFailedCharge(ctx context.Context, g adapters.LawPay, c AutopayCharge, occ []adapters.Occurrence) error {
	finished := len(occ) > 0
	for _, o := range occ {
		if o.Status != adapters.OccurrenceIgnored {
			finished = false
		}
	}
	if !finished {
		rec, err := g.GetScheduled(ctx, c.ScheduledID)
		if err != nil {
			return err
		}
		finished = cancelledAt(rec, c.ScheduledID)
	}
	if !finished {
		return nil
	}
	_, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay_charges SET processor_settled = true WHERE id = $1 AND status = 'failed'`, c.ID)
	return err
}

// autopayNudge reads the scheduled charges a LawPay webhook names. The webhook itself
// changes nothing: only the LawPay API's answer is recorded.
func (s *Service) autopayNudge(ctx context.Context, raw []byte) {
	if !s.autopayOn() {
		return
	}
	if err := s.pollCharges(ctx, func(c AutopayCharge) bool { return bytes.Contains(raw, []byte(c.ScheduledID)) }); err != nil {
		log.Printf("autopay webhook read: %v", err)
	}
}

// recordAutopayPaid writes a charge LawPay reports paid, for the amount LawPay reports it
// collected. That amount may differ from the scheduled one; the deposit is what LawPay
// collected. A paid occurrence whose amount is missing, zero or negative says nothing
// about how much was collected, so nothing is posted: the charge is flagged
// amount_unknown for staff (flagUnknownAmount) and stays held, and each later read reads
// it again and records it once LawPay reports a positive amount.
func (s *Service) recordAutopayPaid(ctx context.Context, c AutopayCharge, o adapters.Occurrence, st lawPaySettings) error {
	if !positive(o.AmountCents) {
		return s.flagUnknownAmount(ctx, c, o)
	}
	amount := domain.Cents(o.AmountCents)
	// The deposit goes to the trust account the autopay's source charge was paid into, not
	// whichever one the LawPay settings name now, so a settings change between enrollment
	// and settlement never credits another ledger. Only that account matters: a cleared or
	// changed setting doesn't block recording money LawPay already collected. Recording
	// checks the account is active, and sends the missed-charge email when it isn't.
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	trust, method := s.autopaySourceTrust(ctx, ap)
	if trust.IsZero() {
		if err := s.lawPayTrust(ctx, st); err != nil {
			return err
		}
		trust = st.trustID
	}
	if method == "" {
		method = "card"
	}
	return s.recordChargePaid(ctx, c, paidCharge{TransactionID: o.TransactionID, AmountCents: amount, TrustID: trust, Source: BuiltinLawPay, Method: method})
}

// paidCharge is one charge a processor reports paid.
type paidCharge struct {
	TransactionID string
	AmountCents   domain.Cents
	// TrustID is the core trust account the deposit is recorded in.
	TrustID domain.ID
	// Source and Method are the payment's source (the processor) and method.
	Source, Method string
	// Charge is the autopay charge the money is reported for. A deposit a set-aside event
	// recorded for one charge belongs to that charge: autopayDeposit never hands it to
	// another (depositAsideElsewhere).
	Charge domain.ID
	// Aside is set when setAsideCharge records the money as set-aside money for Charge. Only
	// then may a deposit a set-aside event recorded for Charge be reused: any other path that
	// finds one answers *reuseConflict, so set-aside money stays set aside and is never
	// marked as the charge's payment or applied to its invoice.
	Aside bool
	// Mark runs first in the recording transaction: a module event's dedupe row. When it
	// is set the charge is recorded paid from scheduled or failed (the processor's own
	// retry), a repeat of its own transaction records nothing, and any other status
	// answers errChargeNotOwn so the event is set aside (setAsideCharge). A failure to
	// record sends no email because the module pushes the event again. Without Mark (a
	// LawPay read) a scheduled or failed charge is recorded paid: LawPay may collect a
	// failed occurrence on its own retry.
	Mark func(t *txn) error
}

// errChargeNotOwn: by the time a module's occurrence event was recorded, the charge was no
// longer one the core holds as scheduled for its autopay, so the event is set aside.
var errChargeNotOwn = errors.New("billing: the autopay charge isn't held as scheduled")

// recordChargePaid writes the paid charge as a completed payment and its trust deposit on
// the matter, where portal payments go, once. With payments.autopay_apply_to_invoice on,
// the system then applies it to the invoice it was for. A charge recorded after its
// autopay was turned off or replaced (autopayChanged) is never applied: a module's event
// for it answers errChargeNotOwn and is set aside, and money a LawPay read finds for it is
// deposited once, applied to nothing, and the charge is marked paid with attention
// set_aside for staff (changedChargeAttention).
func (s *Service) recordChargePaid(ctx context.Context, c AutopayCharge, in paidCharge) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	in.Charge = c.ID
	var pay Payment
	recorded, lost, changed := false, false, false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		recorded, lost, changed = false, false, false
		if in.Mark != nil {
			if err := in.Mark(t); err != nil {
				return err
			}
		}
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil {
			return err
		}
		// A charge recorded after its autopay was turned off or replaced is never a current
		// autopay payment (autopayChanged): a module's event for it is set aside, and money a
		// LawPay read finds for it is deposited and set aside below.
		if changed, err = s.autopayChanged(t.ctx, row.ID); err != nil {
			return err
		}
		if in.Mark != nil && (changed || row.Status == AutopayChargeCancelled || row.Status == AutopayChargePaid && row.TransactionID != in.TransactionID) {
			return errChargeNotOwn
		}
		if row.Status == AutopayChargePaid || in.Mark == nil && row.Status != AutopayChargeScheduled && row.Status != AutopayChargeFailed {
			return nil
		}
		pay, err = s.autopayDeposit(t, ap, in)
		if err != nil {
			return err
		}
		// A transaction is one charge's: one another charge already holds (two held charges
		// on the matter reported with the same transaction) answers *chargeConflict, and the
		// transaction rolls back, so the deposit above records nothing a second time.
		if err := s.transactionHeldElsewhere(t, *row, in.TransactionID); err != nil {
			return err
		}
		now := s.now()
		before := *row
		row.Status, row.TransactionID, row.PaymentID, row.AttentionCode, row.UpdatedAt = AutopayChargePaid, in.TransactionID, pay.ID, "", now
		// The application to the invoice runs after this commits; apply_pending keeps it
		// due until the transaction that applies it clears it (finishApplications). Money
		// collected for a payer who is no longer a client on the matter was deposited set
		// aside (autopayDeposit) and is applied to nothing; staff decide.
		stands, err := s.autopayPayerStands(t.ctx, ap)
		if err != nil {
			return err
		}
		lost = !stands
		row.ApplyPending = !lost && !changed && s.setting(t.ctx, "payments.autopay_apply_to_invoice") == "true"
		if changed {
			// The money is in trust once, applied to nothing; staff check it and decide.
			row.AttentionCode = attentionSetAside
		}
		if err := s.updateCharge(t.ctx, *row); err != nil {
			// A payment is the deposit of at most one charge (invoice_autopay_charges_payment):
			// one another charge already holds rolls the whole recording back, and the charge is
			// flagged like any other reused payment that isn't its deposit.
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == pgUniqueViolation && pg.ConstraintName == "invoice_autopay_charges_payment" {
				return &reuseConflict{Why: "is already recorded for another autopay charge"}
			}
			return err
		}
		recorded = true
		note := "Autopay " + string(ap.ID) + " charge paid and deposited to trust"
		if lost {
			note += ", set aside because its payer is no longer a client on the matter"
		}
		if changed {
			note += ", set aside because the charge was scheduled for an autopay that was turned off or replaced; it isn't applied to the invoice"
		}
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), note)
	})
	if errors.Is(err, errEventRepeat) {
		return nil
	}
	var dc *depositConflict
	var cc *chargeConflict
	var rc *reuseConflict
	if errors.Is(err, errChargeNotOwn) || in.Mark != nil && (errors.As(err, &dc) || errors.As(err, &cc) || errors.As(err, &rc)) {
		return err
	}
	if errors.As(err, &rc) {
		// A LawPay read: the transaction is already recorded as a payment that isn't this
		// charge's trust deposit. Nothing was recorded; the charge is flagged for staff.
		return s.flagReusedPayment(ctx, c, ap, in, rc)
	}
	if err != nil {
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-POST", "Autopay charge "+string(c.ID)+" was paid by "+s.autopayProcessorName(ctx, c.Processor)+" transaction "+in.TransactionID+" but could not be recorded: "+err.Error())
		if in.Mark == nil {
			s.autopayMissedEmail(ctx, ap, in.AmountCents, in.TransactionID)
		}
		return err
	}
	if !recorded {
		return nil
	}
	if lost {
		s.payerLostAttention(ctx, ap, c, pay)
		return nil
	}
	if changed {
		s.changedChargeAttention(ctx, ap, c, pay)
		return nil
	}
	if err := s.finishApplication(ctx, c.ID); err != nil && in.Mark == nil {
		return err
	}
	return nil
}

// payerLostAttention logs an autopay charge whose money was collected after its payer
// stopped being a client party on the matter, and tells the matter's responsible attorney
// and admins once the recording commits. The deposit is in trust in the
// payer's name, applied to no invoice; staff decide whether the firm keeps or refunds it.
func (s *Service) payerLostAttention(ctx context.Context, ap InvoiceAutopay, c AutopayCharge, pay Payment) {
	ctx = context.WithoutCancel(ctx)
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-ASIDE", name+" collected autopay charge "+string(c.ID)+" with transaction "+pay.ReferenceNumber+
		", but the autopay's payer is no longer a client on this matter. Togavsu recorded it as a trust deposit in the payer's name, applied it to no invoice, and set it aside for staff to check.")
	text := name + " collected " + dollars(pay.AmountCents) + " for an autopay charge after the person who turned on autopay stopped being a client on this matter. " +
		"Togavsu recorded the money once as a trust deposit on the matter in their name, but didn't apply it to the invoice. " +
		"Check the charge with the payment processor and decide whether the firm keeps the money or refunds it." +
		"\nPayment id: " + string(pay.ID) + "\nTransaction id: " + pay.ReferenceNumber
	s.sendMatterAttention(ctx, c.MatterID, ap.ContactID, "Check an autopay payment from someone no longer a client", text, "/billing/autopay/"+string(ap.ID))
}

// changedChargeAttention logs a charge whose processor collected it although it was
// scheduled for an autopay that was turned off or replaced (autopayChanged), and tells
// staff once the recording commits. The money is a trust deposit on the
// matter, applied to no invoice, and the charge is marked paid with attention set_aside,
// so autopay never charges the invoice for it again.
func (s *Service) changedChargeAttention(ctx context.Context, ap InvoiceAutopay, c AutopayCharge, pay Payment) {
	ctx = context.WithoutCancel(ctx)
	name := s.autopayProcessorName(ctx, c.Processor)
	number := string(c.InvoiceID)
	if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
		number = inv.Number
	}
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-ASIDE", name+" collected autopay charge "+string(c.ID)+" for invoice "+number+" with transaction "+pay.ReferenceNumber+
		", a charge scheduled for an autopay that was turned off or replaced. Togavsu recorded it as a trust deposit on the matter, applied it to no invoice, and set it aside for staff to check.")
	text := name + " collected " + dollars(pay.AmountCents) + " for invoice " + number + " from the card or bank account of an autopay that was turned off or replaced before " + name +
		"'s answer to the schedule came. It isn't a payment under the autopay now in place. Togavsu recorded the money once as a trust deposit on the matter, but didn't apply it to the invoice. " +
		"The charge is marked paid, so autopay won't charge this invoice again. Check the charge with " + name + ", apply the deposit to the invoice by hand if it belongs there or refund it, then mark the charge as checked on the autopay page." +
		"\nPayment id: " + string(pay.ID) + "\nTransaction id: " + pay.ReferenceNumber
	s.sendAutopayAttention(ctx, ap, "Check an autopay charge with "+name, text)
}

// flagUnknownAmount flags a LawPay charge amount_unknown when LawPay reports it paid with
// no amount, or an amount of zero or less: Togavsu can't tell how much was collected, so
// no payment or trust deposit is posted, nothing is applied to the invoice and the charge
// isn't marked paid. It stays scheduled or failed, so each later read reads it again; once
// LawPay reports a positive amount for it, the read records it paid for that amount and
// clears the flag. The flag is set once, with an audit row, PAY-AUTOPAY-POST is logged
// and staff are told once after it commits; each later read that finds the
// amount still missing changes nothing. A charge staff mark checked is marked paid
// (MarkAutopayChargeChecked): LawPay collected it, and staff record the money by hand.
func (s *Service) flagUnknownAmount(ctx context.Context, c AutopayCharge, o adapters.Occurrence) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	// The adapter reads an absent or null amount as zero, so zero covers both.
	reported := "no amount, or an amount of zero"
	if negative(o.AmountCents) {
		reported = "an amount below zero"
	}
	flagged := false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		flagged = false
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil || row.AttentionCode == attentionAmountUnknown || row.Status != AutopayChargeScheduled && row.Status != AutopayChargeFailed {
			return err
		}
		before := *row
		row.AttentionCode, row.UpdatedAt = attentionAmountUnknown, s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		flagged = true
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "LawPay reported charge "+c.ScheduledID+" paid with transaction "+o.TransactionID+
			" but with "+reported+"; nothing was posted, the charge wasn't marked paid and it was flagged for staff")
	})
	if err != nil || !flagged {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	number := string(c.InvoiceID)
	if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
		number = inv.Number
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-POST", "Autopay charge "+string(c.ID)+" for invoice "+number+" was reported paid by "+name+" transaction "+o.TransactionID+
		" with "+reported+", so Togavsu can't tell how much was collected. Nothing was posted; the charge was flagged for staff and is read again.")
	text := name + " reported the autopay charge for invoice " + number + " paid, but with " + reported + ", so Togavsu can't tell how much it collected. " +
		"Togavsu didn't mark the charge paid, posted no trust deposit and applied nothing to invoice " + number + ". " +
		"Togavsu reads the charge again, and records it once " + name + " reports the amount it collected. " +
		"Check the transaction with " + name + ". If it never reports the amount, record the money by hand and mark the charge as checked on the autopay page. " +
		name + " collected it, so the check marks the charge paid and autopay never charges this invoice again."
	s.sendAutopayAttention(ctx, ap, "Check an autopay charge with "+name, text+"\nScheduled charge id: "+c.ScheduledID+"\nTransaction id: "+o.TransactionID)
	return nil
}

// flagReusedPayment flags a LawPay charge transaction_conflict when LawPay reports it paid
// with a transaction Togavsu already holds as a payment that isn't the charge's trust
// deposit (*reuseConflict). The charge isn't marked paid and nothing is posted or applied.
// The flag is set once, with an audit row, and staff are told once after
// it commits; each later read that finds the same payment changes nothing. A pending
// payment posts its own trust deposit when LawPay completes it, and the next read then
// records the charge paid with it and clears the flag, if it is then this charge's deposit.
// A charge staff mark checked is marked paid (MarkAutopayChargeChecked).
func (s *Service) flagReusedPayment(ctx context.Context, c AutopayCharge, ap InvoiceAutopay, in paidCharge, rc *reuseConflict) error {
	flagged := false
	err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil || row.AttentionCode == attentionConflict || row.Status != AutopayChargeScheduled && row.Status != AutopayChargeFailed {
			return err
		}
		before := *row
		row.AttentionCode, row.UpdatedAt = attentionConflict, s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		flagged = true
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "LawPay reported charge "+c.ScheduledID+" paid with transaction "+in.TransactionID+
			", already recorded as a payment that "+rc.Why+"; the charge wasn't marked paid, nothing was recorded and it was flagged for staff")
	})
	if err != nil || !flagged {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	number := string(c.InvoiceID)
	if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
		number = inv.Number
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-ASIDE", name+" reported charge "+c.ScheduledID+" for invoice "+number+" paid with transaction "+in.TransactionID+
		", which Togavsu already holds as a payment that "+rc.Why+". It isn't this charge's trust deposit, so the charge wasn't marked paid and was flagged for staff to check.")
	text := name + " reported the autopay charge for invoice " + number + " paid, with a transaction Togavsu already holds as a " + name + " payment. That payment " + rc.Why +
		", so it isn't this charge's trust deposit. Togavsu didn't mark the charge paid, recorded nothing more for it and applied nothing to invoice " + number +
		". The invoice gets no new autopay charge until this is checked. Reconcile that payment with " + name + "."
	if strings.Contains(rc.Why, "pending") {
		text += " If " + name + " completes it as this charge's trust deposit first, Togavsu records the charge paid with it on its next read and clears this flag."
	}
	text += " Then mark the charge as checked on the autopay page. " + name + " collected it, so the check marks the charge paid and autopay never charges this invoice again; apply the money to the invoice by hand."
	s.sendAutopayAttention(ctx, ap, "Check an autopay charge with "+name, text+"\nScheduled charge id: "+c.ScheduledID+"\nTransaction id: "+in.TransactionID)
	return nil
}

// finishApplications applies every paid charge still waiting to be applied to its
// invoice: one whose application a crash or an error stopped after its deposit was
// recorded. The polls run it, so the application of PLN-12 always finishes, once.
func (s *Service) finishApplications(ctx context.Context) error {
	rows, err := s.queryCharges(ctx, `WHERE status = 'paid' AND apply_pending ORDER BY updated_at, id`)
	if err != nil {
		return err
	}
	var firstErr error
	for _, c := range rows {
		if err := s.finishApplication(ctx, c.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// finishApplication applies a paid charge's deposit to its invoice, in one transaction
// with clearing apply_pending, so the deposit is applied once. An invoice that is no
// longer open, or a refusal the next try would get again, clears it without applying,
// and the refusal is logged for the firm.
func (s *Service) finishApplication(ctx context.Context, id domain.ID) error {
	c, err := s.chargeRow(ctx, id, false)
	if err != nil || c == nil || !c.ApplyPending || c.Status != AutopayChargePaid {
		return err
	}
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	pay, err := s.payment(ctx, c.PaymentID)
	if err != nil {
		return err
	}
	err = s.applyAutopay(ctx, ap, *c, pay, pay.TrustAccountID)
	if err == nil {
		return nil
	}
	var stale *staleFit
	if errors.As(err, &stale) {
		// The balance moved after the application sized it, so nothing was applied. That
		// isn't a refusal: apply_pending stays set, and the next tick sizes it again.
		return nil
	}
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-APPLY", "Autopay charge "+string(c.ID)+" was deposited to trust but not applied to its invoice: "+err.Error())
	var de *domain.APIError
	if errors.As(err, &de) && (de.Code == domain.CodeConflict || de.Code == domain.CodeValidation) {
		return s.clearApplyPending(ctx, nil, c.ID)
	}
	return err
}

// clearApplyPending marks a charge's application done, in t when it is set.
func (s *Service) clearApplyPending(ctx context.Context, t *txn, id domain.ID) error {
	q := s.apConn(ctx)
	if t != nil {
		q = s.apConn(t.ctx)
		ctx = t.ctx
	}
	_, err := q.ExecContext(ctx, `UPDATE invoice_autopay_charges SET apply_pending = false WHERE id = $1`, id)
	return err
}

// autopayDeposit records a charge's money as a completed trust deposit on the autopay's
// matter, where portal payments go. Every autopay path records through here, so one rule
// keeps the money once: a processor transaction is deposited once across every matter.
// invoice_autopay_deposits holds each deposit by processor and transaction id (its primary
// key holds under concurrency, and t also takes the lock on that pair,
// lockProcessorTransaction, so two paths racing for the same transaction wait for each
// other, a processor's payment under its grant included). A transaction already deposited on this
// matter returns that deposit instead of a second one only when it is this money: for the
// payer and amount reported, in the trust account in names (depositMisfit), and not money a
// set-aside event recorded for another charge (depositAsideElsewhere) or, outside
// setAsideCharge, for this one (depositAsideFor). Anything else answers *reuseConflict; one already
// deposited on another matter answers *depositConflict and records nothing, so the caller
// sets the event aside.
// One already recorded as some other payment from the same processor is reused only when
// it is this charge's trust deposit; otherwise it answers *reuseConflict and records
// nothing.
func (s *Service) autopayDeposit(t *txn, ap InvoiceAutopay, in paidCharge) (Payment, error) {
	if in.TransactionID != "" {
		if err := s.lockProcessorTransaction(t, in.Source, in.TransactionID); err != nil {
			return Payment{}, err
		}
		var matter, payment string
		err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT matter_id, payment_id FROM invoice_autopay_deposits WHERE processor = $1 AND transaction_id = $2`,
			in.Source, in.TransactionID).Scan(&matter, &payment)
		switch {
		case err == nil && domain.ID(matter) != ap.MatterID:
			return Payment{}, &depositConflict{Matter: domain.ID(matter), PaymentID: domain.ID(payment)}
		case err == nil:
			// Money set aside for one charge stays that charge's: another charge reported with
			// the same transaction takes nothing from it, so it is never marked paid with it,
			// never applied to its invoice and never counted as its set-aside money.
			elsewhere, err := s.depositAsideElsewhere(t, in)
			if err != nil {
				return Payment{}, err
			}
			if elsewhere {
				return Payment{}, &reuseConflict{Why: "was set aside for another autopay charge"}
			}
			// Money set aside for this charge stays set aside too: only another set-aside
			// event of the charge reuses it. A later report that would mark the charge paid
			// with it, such as one with the scheduled amount after a mismatched one set its
			// money aside, records nothing and flags the charge.
			if !in.Aside {
				// A transaction another charge already holds answers *chargeConflict, which
				// names that charge's invoice, before the deposit is compared with this one.
				if err := s.transactionHeldElsewhere(t, AutopayCharge{ID: in.Charge, Processor: in.Source}, in.TransactionID); err != nil {
					return Payment{}, err
				}
				own, err := s.depositAsideFor(t, in)
				if err != nil {
					return Payment{}, err
				}
				if own {
					return Payment{}, &reuseConflict{Why: "was set aside for this charge for staff to check"}
				}
			}
			pay, err := s.payment(t.ctx, domain.ID(payment))
			if err != nil {
				return Payment{}, err
			}
			// The deposit is reused only when it is this money: for the payer and amount
			// reported, in the trust account the autopay's source payment went to.
			if why := depositMisfit(ap, in, pay); why != "" {
				return Payment{}, &reuseConflict{Why: why}
			}
			return pay, nil
		case !errors.Is(err, sql.ErrNoRows):
			return Payment{}, err
		}
		// A payment from the same processor with the same reference, recorded another way, is
		// the same money. It counts as this deposit only when it is one: a completed trust
		// deposit on this matter for this client and amount, in the trust account in names,
		// posted to the trust ledger and held by nothing else (reusedDepositMisfit). Anything else answers *reuseConflict,
		// so nothing is posted, saved or applied and the caller flags the charge. A pending
		// payment is left as it is: it posts its own trust deposit when its processor
		// completes it, and only then can a later report of the transaction count it.
		found, err := s.autopayPaymentsByReference(t, in.Source, in.TransactionID)
		if err != nil {
			return Payment{}, err
		}
		var match *Payment
		for i := range found {
			if match != nil {
				return Payment{}, &reuseConflict{Why: "is recorded more than once"}
			}
			match = &found[i]
		}
		if match != nil {
			why, err := s.reusedDepositMisfit(t, ap, in, *match)
			if err != nil {
				return Payment{}, err
			}
			if why != "" {
				return Payment{}, &reuseConflict{Why: why}
			}
			return *match, s.saveAutopayDeposit(t, in, ap.MatterID, match.ID)
		}
	}
	pay, err := s.buildPayment(t.ctx, t.p, PaymentInput{ContactID: ap.ContactID, MatterID: ap.MatterID, AmountCents: in.AmountCents, Destination: DestTrust,
		TrustAccountID: in.TrustID, Method: in.Method, Status: PayCompleted, ReferenceNumber: in.TransactionID})
	if err != nil {
		return Payment{}, err
	}
	now := s.now()
	pay.Source, pay.FeeType, pay.ProcessedAt = in.Source, "trust_deposit", &now
	// The processor already took the money. A payer who is no longer a client party on the
	// matter (moved to another role such as witness after the charge was scheduled) still
	// gets the deposit in their name, set aside (txn.aside): trust takes it while they are
	// still a party, and it is applied to nothing, so collected money never stays outside
	// the ledger.
	// The transaction's key (claimTransactionPayment) is claimed before anything posts, so
	// a payment another path already holds for it stops this deposit here.
	if in.TransactionID != "" {
		if err := s.saveAutopayDeposit(t, in, ap.MatterID, pay.ID); err != nil {
			return Payment{}, err
		}
	}
	stands, err := s.autopayPayerStands(t.ctx, ap)
	if err != nil {
		return Payment{}, err
	}
	prior := t.aside
	if !stands {
		t.aside = pay.ID
	}
	err = s.insertPayment(t, &pay)
	t.aside = prior
	if err != nil {
		return Payment{}, err
	}
	return pay, nil
}

// lockProcessorTransaction takes, in t, the lock on one processor transaction (processor
// and transaction id) that every path recording its money shares: an autopay deposit
// (autopayDeposit) and a payment a processor records under its grant
// (CreateProcessorPayment). Whichever records the transaction first commits before the
// other reads, so the second finds the first's payment and records no second deposit.
func (s *Service) lockProcessorTransaction(t *txn, processor, transaction string) error {
	_, err := s.apConn(t.ctx).ExecContext(t.ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "autopay-deposit:"+processor+":"+transaction)
	return err
}

// depositAsideElsewhere reports whether a set-aside event of a charge other than
// in.Charge recorded the processor's deposit of in.TransactionID (its
// deposit_transaction_id). That deposit is the other charge's set-aside money, held there
// for staff, so it is not this charge's.
func (s *Service) depositAsideElsewhere(t *txn, in paidCharge) (bool, error) {
	var held bool
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_module_events
 WHERE module_id = $1 AND deposit_transaction_id = $2 AND charge_id <> $3)`, in.Source, in.TransactionID, string(in.Charge)).Scan(&held)
	return held, err
}

// depositAsideFor reports whether a set-aside event of in.Charge itself recorded the
// processor's deposit of in.TransactionID: that deposit is the charge's set-aside money.
func (s *Service) depositAsideFor(t *txn, in paidCharge) (bool, error) {
	var held bool
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_module_events
 WHERE module_id = $1 AND deposit_transaction_id = $2 AND charge_id = $3 AND set_aside)`, in.Source, in.TransactionID, string(in.Charge)).Scan(&held)
	return held, err
}

// saveAutopayDeposit records, in t, that the processor's transaction is deposited as
// payment on matter. A second deposit of the same transaction fails on the primary key,
// so the whole recording rolls back. It also claims the transaction for payment
// (claimTransactionPayment), the key every path that records the transaction shares: when
// another payment already holds it, such as one a processor grant recorded, it answers
// *reuseConflict and the caller records nothing and flags the charge.
func (s *Service) saveAutopayDeposit(t *txn, in paidCharge, matter, payment domain.ID) error {
	err := s.claimTransactionPayment(t, in.Source, in.TransactionID, payment)
	var taken *transactionTaken
	if errors.As(err, &taken) {
		return &reuseConflict{Why: "is recorded as another payment"}
	}
	if err != nil {
		return err
	}
	_, err = s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_deposits (processor, transaction_id, matter_id, payment_id, created_at) VALUES ($1,$2,$3,$4,$5)`,
		in.Source, in.TransactionID, string(matter), string(payment), s.now())
	return err
}

// depositConflict: the processor's transaction is already deposited on another matter, so
// nothing is recorded for it again.
type depositConflict struct {
	// Matter and PaymentID are the matter and the deposit the transaction is recorded on.
	Matter, PaymentID domain.ID
}

func (e *depositConflict) Error() string {
	// The error names the transaction, not the other matter.
	return "billing: the processor transaction is already deposited on another matter"
}

// chargeConflict: the processor's transaction is already recorded on another autopay
// charge on the same matter, so the charge reported with it can't be marked paid with it.
type chargeConflict struct {
	// Charge is the charge that holds the transaction.
	Charge domain.ID
}

func (e *chargeConflict) Error() string {
	return "billing: the processor transaction is already recorded on autopay charge " + string(e.Charge)
}

// transactionHeldElsewhere answers *chargeConflict when a charge other than c already
// holds transaction from c's processor. It runs in t under the deposit's lock on that
// transaction (autopayDeposit), so two recordings of one transaction wait for each other.
func (s *Service) transactionHeldElsewhere(t *txn, c AutopayCharge, transaction string) error {
	if transaction == "" {
		return nil
	}
	var other string
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT id FROM invoice_autopay_charges WHERE processor = $1 AND lawpay_transaction_id = $2 AND id <> $3 ORDER BY id LIMIT 1`,
		processorOf(c.Processor), transaction, string(c.ID)).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &chargeConflict{Charge: domain.ID(other)}
}

// errAlreadyApplied rolls back an application another read already made.
var errAlreadyApplied = errors.New("billing: the autopay deposit was already applied")

// autopayApplyRead runs right after an application reads the invoice and before the
// transaction that applies the deposit, so a test can commit a billing write at that
// point. Tests set it with OnAutopayApplyReadForTest.
var autopayApplyRead atomic.Pointer[func(domain.ID)]

// OnAutopayApplyReadForTest sets (or, with nil, clears) a func that each autopay
// application runs after it reads the invoice and before it applies the deposit.
func OnAutopayApplyReadForTest(f func(invoice domain.ID)) {
	if f == nil {
		autopayApplyRead.Store(nil)
		return
	}
	autopayApplyRead.Store(&f)
}

// autopayApplyFit runs inside the applying transaction, right after it sizes the
// application from the invoice it read and before it applies the deposit, so a test can
// have another core write to the invoice at that point. Tests set it with
// OnAutopayApplyFitForTest.
var autopayApplyFit atomic.Pointer[func(domain.ID)]

// OnAutopayApplyFitForTest sets (or, with nil, clears) a func that each autopay application
// runs in its transaction after it sizes the application and before it applies it.
func OnAutopayApplyFitForTest(f func(invoice domain.ID)) {
	if f == nil {
		autopayApplyFit.Store(nil)
		return
	}
	autopayApplyFit.Store(&f)
}

// applyAutopay moves the deposit from trust to the invoice it was scheduled for, as a
// system trust-to-invoice application audited with the autopay id. The amount is decided
// in the applying transaction, from the deposit and the invoice as it reads them: the
// smaller of what remains of the deposit (depositLeft) and the balance due. A payment or
// credit that commits after the read above leaves a smaller application, and an invoice
// paid in full by then gets none: apply_pending is cleared as finished and the deposit
// stays in trust. A refund or reversal of the deposit that commits before the application
// leaves a smaller one too, and a deposit with nothing left gets none, so the application
// never draws on the client's other trust money. It is also never more than the client's
// trust balance on the matter in the deposit's trust account (trustAvailable), read under
// the same lock: when staff withdrew or applied some of that money elsewhere before the
// application ran, it applies only what is still there, or nothing, the invoice owes the
// rest, and staff are told (shortAttention), so trust never goes below zero. The
// transaction holds the invoice's row lock from its read to its commit, so a payment or
// credit on another core waits for it and then reads the balance it left, and trust's
// write lock from the deposit's read to its commit, so a refund, reversal, withdrawal or
// transfer on another core either commits before that read or waits for the application.
func (s *Service) applyAutopay(ctx context.Context, ap InvoiceAutopay, c AutopayCharge, pay Payment, trustID domain.ID) error {
	inv, err := s.invoice(ctx, c.InvoiceID)
	if err != nil {
		return err
	}
	if !inv.Open() {
		return s.clearApplyPending(ctx, nil, c.ID)
	}
	if f := autopayApplyRead.Load(); f != nil {
		(*f)(inv.ID)
	}
	// spent is set when the deposit had nothing left to apply. short is set when the
	// client's trust balance held less than the application would otherwise take: wanted
	// is that amount and avail what the balance held, which is what is applied.
	spent, short := false, false
	var wanted, avail domain.Cents
	fit := func(t *txn, now Invoice) (domain.Cents, error) {
		spent, short = false, false
		if !now.Open() {
			return 0, nil
		}
		left, err := s.depositLeft(t, pay.ID)
		if err != nil {
			return 0, err
		}
		spent = !positive(int64(left))
		amount := min(left, now.BalanceDueCents)
		if !spent {
			// depositLeft took trust's write lock, so this balance holds until the commit.
			if avail, err = s.trustAvailable(t, now.MatterID, ap.ContactID, trustID); err != nil {
				return 0, err
			}
			if avail < amount {
				short, wanted, amount = true, amount, avail
			}
		}
		if f := autopayApplyFit.Load(); f != nil {
			(*f)(now.ID)
		}
		return amount, nil
	}
	_, _, err = s.applyTrust(ctx, domain.SystemPrincipal(), inv.ID, ap.ContactID, trustID, pay.AmountCents,
		"Applied to invoice "+inv.Number+" by autopay "+string(ap.ID), fit, func(t *txn, applied Payment) error {
			row, err := s.chargeRow(t.ctx, c.ID, true)
			if err != nil {
				return err
			}
			if row == nil || !row.ApplyPending {
				// Another read applied it first.
				return errAlreadyApplied
			}
			switch {
			case short && applied.ID.IsZero():
				t.audit(AutopayChargeRecord, c.ID, "apply_pending", "true", "false", "Autopay "+string(ap.ID)+" applied nothing to invoice "+inv.Number+": the client's trust balance on the matter was used for something else before the application ran, so none of the "+dollars(wanted)+" it would have applied was left")
			case short:
				t.audit(AutopayChargeRecord, c.ID, "applied_payment_id", "", string(applied.ID), "Autopay "+string(ap.ID)+" applied "+dollars(avail)+" of its trust deposit to invoice "+inv.Number+", not "+dollars(wanted)+": the rest of the client's trust balance on the matter was used for something else before the application ran")
			case applied.ID.IsZero() && spent:
				t.audit(AutopayChargeRecord, c.ID, "apply_pending", "true", "false", "Autopay "+string(ap.ID)+" applied nothing to invoice "+inv.Number+": its trust deposit was refunded or reversed first, so none of it was left to apply")
			case applied.ID.IsZero():
				t.audit(AutopayChargeRecord, c.ID, "apply_pending", "true", "false", "Autopay "+string(ap.ID)+" applied nothing: invoice "+inv.Number+" had no balance due, so its deposit stays in trust")
			default:
				t.audit(AutopayChargeRecord, c.ID, "applied_payment_id", "", string(applied.ID), "Autopay "+string(ap.ID)+" applied its trust deposit to invoice "+inv.Number)
			}
			return s.clearApplyPending(ctx, t, c.ID)
		})
	if errors.Is(err, errAlreadyApplied) {
		return nil
	}
	if err == nil && short {
		s.shortAttention(ctx, ap, c, inv, wanted, avail)
	}
	return err
}

// trustAvailable is the client's trust balance on the matter in the trust account, read
// with trust's own balance reader in t, after trust's write lock: a withdrawal, transfer,
// refund or reversal either committed before this read and is counted, or waits for t.
// A balance at or below zero has nothing available.
func (s *Service) trustAvailable(t *txn, matter, client, account domain.ID) (domain.Cents, error) {
	rows, err := s.d.Trust.Balances(t.ctx, matter)
	if err != nil {
		return noCents, err
	}
	var sum domain.Cents
	for _, r := range rows {
		if r.ClientID == client && r.AccountID == account {
			sum += r.BalanceCents
		}
	}
	if !positive(int64(sum)) {
		return noCents, nil
	}
	return sum, nil
}

// shortAttention logs an autopay application that applied less than its deposit would
// have, or nothing, because staff had already withdrawn or applied some of the client's
// trust money on the matter, and tells the responsible attorney and admins once the
// application commits. The invoice still owes the rest; autopay doesn't
// charge it again, and staff decide how the rest is paid.
func (s *Service) shortAttention(ctx context.Context, ap InvoiceAutopay, c AutopayCharge, inv Invoice, wanted, applied domain.Cents) {
	ctx = context.WithoutCancel(ctx)
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-LOW", "Autopay charge "+string(c.ID)+" for invoice "+inv.Number+" was deposited to trust, but only "+dollars(applied)+
		" of the "+dollars(wanted)+" it would have applied was still in the client's trust balance on the matter when the application ran. Togavsu applied "+dollars(applied)+" and left the rest owing on the invoice.")
	text := name + " collected an autopay charge for invoice " + inv.Number + " and Togavsu recorded it as a trust deposit. Before Togavsu applied it to the invoice, some of the client's trust money on the matter was withdrawn or applied elsewhere, " +
		"so only " + dollars(applied) + " of the " + dollars(wanted) + " was still in trust. Togavsu applied " + dollars(applied) + " to the invoice and didn't take trust below zero. " +
		"The invoice still owes the rest, and autopay won't charge it again. Check the client's trust ledger and decide how the rest is paid." +
		"\nInvoice: " + inv.Number + "\nAutopay charge id: " + string(c.ID)
	s.sendAutopayAttention(ctx, ap, "Check an autopay payment applied short", text)
}

// depositLeft is what remains in trust of the autopay deposit payment id, read in t after
// trust's write lock, the lock every trust refund and reversal takes before it posts: a
// refund or reversal either committed before this read and is counted, or waits for t.
// A deposit that is reversed (in billing, or its entry on the trust page), is no longer a
// completed trust deposit, or is refunded in full has none left. Otherwise it is the
// deposit's amount less its completed refunds and its refunds still pending, so a pending
// refund is never applied away before it completes.
func (s *Service) depositLeft(t *txn, id domain.ID) (domain.Cents, error) {
	if err := s.d.Trust.Lock(t.ctx); err != nil {
		return noCents, err
	}
	dep, err := s.payment(t.ctx, id)
	if err != nil {
		return noCents, err
	}
	if dep.Status != PayCompleted || dep.Destination != DestTrust || dep.TrustEntryID.IsZero() {
		return noCents, nil
	}
	reversal, err := s.d.Trust.Reversal(t.ctx, dep.MatterID, dep.TrustEntryID)
	if err != nil {
		return noCents, err
	}
	if !reversal.IsZero() {
		return noCents, nil
	}
	pending, err := s.refundedPending(t.ctx, dep.ID)
	if err != nil {
		return noCents, err
	}
	left := dep.AmountCents - dep.RefundedCents - pending
	if !positive(int64(left)) {
		return noCents, nil
	}
	return left, nil
}

// recordChargeFailed marks a scheduled charge failed, once, with reason for staff. The
// invoice stays open; the client and the responsible attorney get an email, and nothing
// in Togavsu tries the charge again. The invoice's work is saved in the same transaction
// (queueRetryCheck), so the next sync cancels the processor's own retries of the charge if
// the invoice no longer owes it. mark is a module event's dedupe row, written in the same
// transaction.
func (s *Service) recordChargeFailed(ctx context.Context, c AutopayCharge, reason string, mark func(t *txn) error) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	changed := false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if mark != nil {
			if err := mark(t); err != nil {
				return err
			}
		}
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil {
			return err
		}
		if mark != nil && row.Status == AutopayChargeCancelled {
			return errChargeNotOwn
		}
		if row.Status != AutopayChargeScheduled {
			return nil
		}
		before := *row
		row.Status, row.FailureReason, row.AttentionCode, row.UpdatedAt = AutopayChargeFailed, reason, "", s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		if err := t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "Autopay "+string(ap.ID)+" charge failed"); err != nil {
			return err
		}
		if err := s.queueRetryCheck(t, row.InvoiceID); err != nil {
			return err
		}
		changed = true
		return t.event(EventAutopayFailed, AutopayChargeRecord, row.ID, row.MatterID, "Autopay charge of "+dollars(row.AmountCents)+" failed", false)
	})
	if errors.Is(err, errEventRepeat) {
		return nil
	}
	if err != nil || !changed {
		return err
	}
	inv, err := s.invoice(ctx, c.InvoiceID)
	if err != nil {
		return err
	}
	s.failedEmail(ctx, ap, inv, c)
	return nil
}

// queueRetryCheck saves the invoice's invoice_autopay_sync row in t, the transaction that
// marks one of its charges failed. The processor may retry a failed charge by itself and
// collect the whole amount, and the invoice may no longer owe it: it was paid or credited
// while the charge waited, and the cancel of that charge was never confirmed (it was
// marked cancel_unknown or cancel_not_found for staff, or the charge's date had come), so
// the sync that started that cancel already finished and deleted its row. Without a row,
// nothing would compare the invoice with the failed charge until another billing write.
// With it, the next sync (the minute tick's) runs cancelRetriesNotWanted, which cancels
// those retries when the invoice no longer owes the charge or its autopay was replaced or
// turned off, and changes nothing when the invoice still owes it. A row already there
// gets a new version, so a sync that read it before this commit keeps it. The row is
// never marked sent, so it schedules nothing new.
func (s *Service) queueRetryCheck(t *txn, invoice domain.ID) error {
	_, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at) VALUES ($1, false, 1, $2, $2)
ON CONFLICT (invoice_id) DO UPDATE SET seq = invoice_autopay_sync.seq + 1, version = nextval('invoice_autopay_sync_version'), updated_at = EXCLUDED.updated_at`,
		string(invoice), s.now())
	return err
}

// autopayAccess checks one read or write of an autopay. A client sees only their own
// autopay on a matter shared with them; staff need the payment permission. Another
// client's autopay answers not found.
func (s *Service) autopayAccess(ctx context.Context, p domain.Principal, ap InvoiceAutopay, act domain.Action) error {
	hidden := domain.NotFound("invoice_autopay")
	if ClientOnly(p) {
		if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: ap.MatterID, SharedWithClient: true}); err != nil {
			return hidden
		}
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil || u.ContactID.IsZero() || u.ContactID != ap.ContactID {
			return hidden
		}
		return nil
	}
	err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResPayment, Action: act, MatterID: ap.MatterID})
	if access.IsNotFound(err) {
		return hidden
	}
	return err
}

func (s *Service) autopayReady() error {
	if !s.autopayOn() {
		return domain.NotFound("invoice_autopay")
	}
	return nil
}

// ListAutopay lists the autopays the caller may see, newest first, with their charges.
func (s *Service) ListAutopay(ctx context.Context, p domain.Principal, f AutopayFilter) ([]InvoiceAutopay, error) {
	if err := s.autopayReady(); err != nil {
		return []InvoiceAutopay{}, nil
	}
	if f.Status != "" && f.Status != AutopayActive && f.Status != AutopayStopped {
		return nil, domain.Invalid("status", "Status must be active or stopped.")
	}
	if !ClientOnly(p) {
		if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResPayment, Action: domain.ActionRead}); err != nil && !access.IsNotFound(err) {
			return nil, err
		}
	}
	if err := s.checkBillingMatterFilter(ctx, p, f.MatterID); err != nil {
		return nil, err
	}
	rows, err := s.queryAutopay(ctx, `WHERE ($1 = '' OR matter_id = $1) AND ($2 = '' OR status = $2) ORDER BY authorized_at DESC, id DESC`, f.MatterID, f.Status)
	if err != nil {
		return nil, err
	}
	out := []InvoiceAutopay{}
	for _, a := range rows {
		if s.autopayAccess(ctx, p, a, domain.ActionRead) == nil {
			out = append(out, a)
		}
	}
	return s.withCharges(ctx, out)
}

// GetAutopay reads one autopay with its charges.
func (s *Service) GetAutopay(ctx context.Context, p domain.Principal, id domain.ID) (InvoiceAutopay, error) {
	if err := s.autopayReady(); err != nil {
		return InvoiceAutopay{}, err
	}
	a, err := s.autopayRow(ctx, id, false)
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if err := s.autopayAccess(ctx, p, a, domain.ActionRead); err != nil {
		return InvoiceAutopay{}, err
	}
	rows, err := s.withCharges(ctx, []InvoiceAutopay{a})
	if err != nil {
		return InvoiceAutopay{}, err
	}
	return rows[0], nil
}

func (s *Service) withCharges(ctx context.Context, rows []InvoiceAutopay) ([]InvoiceAutopay, error) {
	ids := make([]domain.ID, len(rows))
	for i, a := range rows {
		ids[i] = a.ID
	}
	charges, err := s.chargesOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if m, err := s.d.Practice.Matter(ctx, rows[i].MatterID); err == nil {
			rows[i].MatterName = m.Number + " " + m.Name
		}
		if c, err := s.d.Practice.Contact(ctx, rows[i].ContactID); err == nil {
			rows[i].ContactName = c.FullName
		}
		if list := charges[rows[i].ID]; list != nil {
			rows[i].Charges = list
		}
		rows[i] = s.viewAutopay(ctx, rows[i])
	}
	return rows, nil
}

// StopAutopay turns an autopay off: it cancels every charge its processor still holds for
// it, then marks it stopped. That includes a failed charge its processor hasn't settled,
// since the processor may retry it (stopLawPayRetries, stopModuleRetries). If the
// processor doesn't confirm a cancel, or its module can't be reached, autopay stays on and
// the caller is told why. A schedule_unknown hold on the autopay refuses the stop (409)
// until staff mark it checked, since the processor may still run a charge Togavsu can't
// cancel (stopHeld). A charge the module says already ran is left for its occurrence
// event. Stopping a stopped autopay answers success only once nothing under it can still
// collect. A replacement marks the old autopay stopped before its processor confirms the
// cancels, so a charge still scheduled on the old card or bank account, a schedule call
// with no answer yet, a schedule_unknown hold, or a failed charge the processor may still
// retry refuses the stop (409); a scheduled charge with no cancel waiting gets one saved
// for the minute tick, and a failed charge's cancel is sent again (stopStoppedCharges).
//
// Another core may be scheduling an invoice for the autopay while it stops. A schedule
// claim (claimScheduleCall) takes the autopay's row lock and checks the autopay is active
// before it saves its call, and the stop marks the autopay stopped under that same row
// lock, only once no schedule_invoice call for it is waiting (claimed, or sent with no
// answer yet) and no charge the stop hasn't dealt with is scheduled, retrying or held
// (stopBusy). A claim that comes after that commit finds the autopay stopped and asks the
// processor for nothing. A call claimed before it is found there, and the stop goes round
// again: it sends that call again with its own request_id, so it gets the same scheduled
// charge back, and cancels that charge, as it does for any call that got no answer. After
// stopPasses rounds that each found new work, the stop is refused (409) with autopay
// still on.
func (s *Service) StopAutopay(ctx context.Context, p domain.Principal, id domain.ID) (InvoiceAutopay, error) {
	if err := s.autopayReady(); err != nil {
		return InvoiceAutopay{}, err
	}
	a, err := s.autopayRow(ctx, id, false)
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if err := s.autopayAccess(ctx, p, a, domain.ActionWrite); err != nil {
		return InvoiceAutopay{}, err
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	if a.Status == AutopayStopped {
		if err := s.stopStoppedCharges(ctx, id); err != nil {
			return InvoiceAutopay{}, err
		}
		return s.GetAutopay(ctx, p, id)
	}
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	actor := p
	if ClientOnly(p) {
		// The client role stays read-only; this write carries out the client's own stop.
		actor = domain.SystemPrincipal()
		actor.UserID = p.UserID
	}
	dealt := map[domain.ID]bool{}
	sawWork := false
	for {
		handled, err := s.stopCharges(ctx, a, id)
		if err != nil {
			return InvoiceAutopay{}, err
		}
		progressed := false
		for _, c := range handled {
			if !dealt[c] {
				dealt[c], progressed = true, true
			}
		}
		busy := false
		err = s.write(ctx, actor, func(t *txn) error {
			busy = false
			if err := s.lockAutopayConsent(t, a.MatterID, a.ContactID); err != nil {
				return err
			}
			row, err := s.autopayRow(t.ctx, id, true)
			if err != nil {
				return err
			}
			if busy, err = s.stopBusy(t, id, handled); err != nil || busy {
				return err
			}
			if row.Status != AutopayActive {
				return nil
			}
			before := row
			now := s.now()
			row.Status, row.StoppedAt, row.StoppedBy, row.UpdatedAt = AutopayStopped, &now, actor.EventActor(), now
			if !p.UserID.IsZero() {
				row.StoppedBy = p.UserID
			}
			if err := s.updateAutopay(t.ctx, row); err != nil {
				return err
			}
			if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay SET explicitly_stopped = true WHERE id = $1`, row.ID); err != nil {
				return err
			}
			if err := t.diff(AutopayRecord, row.ID, autopayAudit(before), autopayAudit(row), "Autopay turned off"); err != nil {
				return err
			}
			return t.event(EventAutopayStopped, AutopayRecord, row.ID, row.MatterID, "Invoice autopay turned off", false)
		})
		if err != nil {
			return InvoiceAutopay{}, err
		}
		if !busy {
			return s.GetAutopay(ctx, p, id)
		}
		logPlan("autopay %s: an invoice was being scheduled for it while it stopped; the stop deals with that schedule first", id)
		// The first round that finds work left goes round again to deal with it; a later
		// round that finds work left and dealt with nothing new gives up.
		if sawWork && !progressed {
			return InvoiceAutopay{}, &PaymentError{Message: "An invoice is being scheduled for this autopay right now, so autopay is still on. Try again in a minute.",
				Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
		}
		sawWork = true
	}
}

// stopCharges is one round of a stop's work with the processor, before the autopay is
// marked stopped: it finishes the autopay's schedule calls that got no answer, refuses
// the stop while a schedule_unknown hold stands, and cancels every scheduled charge and
// every failed charge the processor hasn't settled. It returns the charges it dealt with,
// so the stop's last check (stopBusy) looks only for work that came after. Callers hold
// autopayMu.
func (s *Service) stopCharges(ctx context.Context, a InvoiceAutopay, id domain.ID) ([]domain.ID, error) {
	// A schedule_invoice call that got no answer may have made a charge: it is finished
	// first, so that charge is cancelled too.
	if err := s.retryAutopayCalls(ctx, id); err != nil {
		return nil, stopRefused(s.autopayProcessorName(ctx, a.Processor), err)
	}
	// A schedule whose outcome stayed unknown (holdUnknownIn), including one the retry above
	// just answered, may be a charge the processor still holds and runs. Togavsu has no
	// scheduled id to cancel it with, and its date has come, so nothing Togavsu can ask
	// confirms it won't run: the stop is refused, before anything is cancelled, until staff
	// check it with the processor and mark it checked.
	held, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND attention = $2 ORDER BY scheduled_for, id`, id, attentionScheduleUnknown)
	if err != nil {
		return nil, err
	}
	if len(held) > 0 {
		return nil, s.stopHeld(ctx, held[0])
	}
	var handled []domain.ID
	pending, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND status = 'scheduled' ORDER BY scheduled_for, id`, id)
	if err != nil {
		return nil, err
	}
	for _, c := range pending {
		if c.AttentionCode == attentionCancelNotFound {
			return nil, &PaymentError{Message: s.chargeAttention(ctx, c) + " Autopay is still on until then.", Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
		}
		err := s.cancelCharge(ctx, c, "Autopay "+string(id)+" turned off")
		if errors.Is(err, errAutopayAlreadyCharged) {
			// The charge ran; the module's occurrence event records it.
			handled = append(handled, c.ID)
			continue
		}
		if err != nil {
			return nil, stopRefused(s.autopayProcessorName(ctx, c.Processor), err)
		}
		handled = append(handled, c.ID)
	}
	// A failed charge the processor hasn't settled may still be collected by the
	// processor's own retry, so it is cancelled with its processor too before autopay is
	// off: at LawPay (stopLawPayRetries), or with its module's cancel_scheduled, which
	// answers cancelled only once the processor's retries are ended or cancelled
	// (stopModuleRetries).
	retrying, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND status = 'failed' AND NOT processor_settled ORDER BY scheduled_for, id`, id)
	if err != nil {
		return nil, err
	}
	for _, c := range retrying {
		stopRetries := s.stopLawPayRetries
		if processorOf(c.Processor) != BuiltinLawPay {
			stopRetries = s.stopModuleRetries
		}
		if err := stopRetries(ctx, c, "Autopay "+string(id)+" turned off"); err != nil {
			var pe *PaymentError
			if errors.As(err, &pe) && pe.HTTPStatus == http.StatusConflict {
				return nil, pe
			}
			return nil, stopRefused(s.autopayProcessorName(ctx, c.Processor), err)
		}
		handled = append(handled, c.ID)
	}
	return handled, nil
}

// stopStoppedCharges is a stop of an autopay that is already stopped, as one a new card or
// bank account replaced. The replacement marks the old autopay stopped before its
// processor confirms the cancels the sync then sends, so the old card or bank account may
// still hold charges the processor can collect. The stop looks at every one of them and
// is refused (409) while any can still collect:
//   - a schedule_unknown hold, whose charge the processor may still hold (staff check it);
//   - a schedule_invoice call that got no answer yet, which may have made a charge (the
//     minute tick sends it again, and the sync cancels any charge it made);
//   - a scheduled charge: one flagged cancel_not_found or cancel_unknown waits for staff,
//     and any other gets its cancel_scheduled call saved for the minute tick when none is
//     waiting (cancelCall), the same stored call a sync or a stop sends, for LawPay and a
//     module alike, so the processor is asked until it confirms;
//   - a failed charge its processor hasn't settled, whose retries may still collect it:
//     that cancel is sent again now with the stop's rules (stopLawPayRetries,
//     stopModuleRetries).
//
// The invoice's saved work stays for each one, so the minute tick keeps asking. With
// nothing left that can collect, it changes nothing and the stop succeeds.
func (s *Service) stopStoppedCharges(ctx context.Context, id domain.ID) error {
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	var live error
	keep := func(err error) {
		if live == nil {
			live = err
		}
	}
	held, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND attention = $2 ORDER BY scheduled_for, id`, id, attentionScheduleUnknown)
	if err != nil {
		return err
	}
	for _, c := range held {
		name := s.autopayProcessorName(ctx, c.Processor)
		keep(stoppedLive("Togavsu asked " + name + " to schedule the autopay charge of " + dollars(c.AmountCents) + " for invoice " + s.invoiceNumber(ctx, c.InvoiceID) + " on " + c.ScheduledFor +
			" and never got a clear answer, so " + name + " may still hold that charge and run it. The firm needs to check the scheduled charges in " + name +
			", cancel that charge there if it is still scheduled, and mark it as checked on this autopay, choosing what " + name + " did."))
	}
	call, err := s.waitingCall(ctx, `operation = 'schedule_invoice' AND autopay_id = $1 ORDER BY created_at LIMIT 1`, id)
	if err != nil {
		return err
	}
	if call != nil {
		name := s.autopayProcessorName(ctx, call.Module)
		keep(stoppedLive("Togavsu asked " + name + " to schedule an autopay charge of " + dollars(call.AmountCents) +
			" for invoice " + s.invoiceNumber(ctx, call.InvoiceID) + " and has no clear answer yet, so " + name + " may hold that charge. Togavsu asks " + name + " again every minute and cancels the charge if it was made. Try again in a few minutes."))
	}
	pending, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND status = 'scheduled' ORDER BY scheduled_for, id`, id)
	if err != nil {
		return err
	}
	for _, c := range pending {
		name := s.autopayProcessorName(ctx, c.Processor)
		what := "the autopay charge of " + dollars(c.AmountCents) + " for invoice " + s.invoiceNumber(ctx, c.InvoiceID) + " on " + c.ScheduledFor + " is still scheduled with " + name
		if c.AttentionCode == attentionCancelNotFound || c.AttentionCode == attentionCancelUnknown {
			keep(stoppedLive(what + ", so it could still collect it. " + s.chargeAttention(ctx, c)))
			continue
		}
		if _, err := s.cancelCall(ctx, c); err != nil {
			return err
		}
		if err := s.keepSyncWork(ctx, c.InvoiceID); err != nil {
			return err
		}
		keep(stoppedLive(what + ", and " + name + " hasn't confirmed a cancel of it yet, so it could still collect it. Togavsu asks " + name +
			" again every minute. Try again in a few minutes. If this keeps happening, the firm can check the charge in " + name + "."))
	}
	retrying, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND status = 'failed' AND NOT processor_settled ORDER BY scheduled_for, id`, id)
	if err != nil {
		return err
	}
	for _, c := range retrying {
		stopRetries := s.stopLawPayRetries
		if processorOf(c.Processor) != BuiltinLawPay {
			stopRetries = s.stopModuleRetries
		}
		err := stopRetries(ctx, c, "Autopay "+string(id)+" turned off again")
		var pe *PaymentError
		if err == nil || !errors.As(err, &pe) {
			if err != nil {
				return err
			}
			continue
		}
		// The sync's saved work sends the cancel again on the minute tick until the
		// processor confirms it.
		if err := s.keepSyncWork(ctx, c.InvoiceID); err != nil {
			return err
		}
		name := s.autopayProcessorName(ctx, c.Processor)
		keep(stoppedLive("the autopay charge of " + dollars(c.AmountCents) + " for invoice " + s.invoiceNumber(ctx, c.InvoiceID) + " failed, and " + name +
			" didn't confirm a cancel of its own retries of that charge, so it could still collect it. Togavsu asks " + name + " again every minute. Try again in a few minutes. " +
			"If this keeps happening, the firm can check the charge in " + name + "."))
	}
	return live
}

// stoppedLive refuses (409) a stop of an autopay that is already off because a charge
// under it can still collect; what says which charge and why.
func stoppedLive(what string) error {
	return &PaymentError{Message: "Autopay is off, but " + what, Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
}

// invoiceNumber is the invoice's number, or its id when it can't be read.
func (s *Service) invoiceNumber(ctx context.Context, id domain.ID) string {
	if inv, err := s.invoice(ctx, id); err == nil {
		return inv.Number
	}
	return string(id)
}

// keepSyncWork saves the invoice's invoice_autopay_sync row, unless one is there, so the
// minute tick works the invoice until it is settled.
func (s *Service) keepSyncWork(ctx context.Context, id domain.ID) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at)
SELECT $1, EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled'), 1, $2, $2
ON CONFLICT (invoice_id) DO NOTHING`, string(id), s.now())
	return err
}

// stopBusy reports, in the stop's transaction that holds the autopay's row lock, whether
// schedule work for the autopay came after the stop's round with the processor
// (stopCharges): a schedule_invoice call waiting for it, claimed or sent with no answer
// yet, or a charge that round didn't deal with that is scheduled, failed with retries
// the processor hasn't settled, or held as schedule_unknown. Every schedule claim takes
// the same row lock first (claimScheduleCall), so none can save a call between this check
// and the stop's commit.
func (s *Service) stopBusy(t *txn, id domain.ID, handled []domain.ID) (bool, error) {
	done := make([]string, len(handled))
	for i, c := range handled {
		done[i] = string(c)
	}
	var busy bool
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_module_calls WHERE autopay_id = $1 AND status = 'waiting' AND operation = 'schedule_invoice')
 OR EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE autopay_id = $1 AND (status = 'scheduled' OR status = 'failed' AND NOT processor_settled OR attention = $2)
 AND NOT (id = ANY (string_to_array($3, ','))))`, string(id), attentionScheduleUnknown, strings.Join(done, ",")).Scan(&busy)
	return busy, err
}

// stopLawPayRetries cancels at LawPay the scheduled charge of a failed charge LawPay hasn't
// settled, so LawPay's own retry can't collect it once autopay is off. The charge is read
// first, so a retry LawPay already collected is recorded and one LawPay already finished
// is settled, and nothing is cancelled for either. A confirmed cancel is read again, so the
// charge is settled now when LawPay shows it cancelled; a read that fails leaves that to
// the timed read, which still records anything LawPay collected before the cancel.
// Callers hold autopayMu.
func (s *Service) stopLawPayRetries(ctx context.Context, c AutopayCharge, reason string) error {
	g, st, err := s.autopayGateway(ctx)
	if err != nil {
		return err
	}
	if err := s.readLawPayCharge(ctx, g, st, c); err != nil {
		log.Printf("autopay charge %s: read before stop: %v", c.ID, err)
	}
	cur, err := first(s.queryCharges(ctx, `WHERE id = $1 AND status = 'failed' AND NOT processor_settled`, c.ID))
	if err != nil || cur == nil {
		return err
	}
	if err := s.cancelOnLawPayCharge(ctx, *cur, reason); err != nil {
		return err
	}
	if err := s.readLawPayCharge(ctx, g, st, *cur); err != nil {
		log.Printf("autopay charge %s: read after its retries were cancelled: %v", c.ID, err)
	}
	return nil
}

// errAutopayRetriesLive is a sync's answer when an invoice no longer owes a failed
// charge and the charge's processor didn't confirm a cancel of its retries, so it could
// still collect the charge. runAutopaySync keeps the invoice's saved work, and the minute
// tick asks again.
var errAutopayRetriesLive = errors.New("billing: a failed autopay charge's processor retries aren't confirmed cancelled")

// cancelRetriesNotWanted cancels the processor's retries of each failed charge on the
// invoice that its processor hasn't settled, once nothing should collect that charge any
// more: the invoice no longer owes its amount (it was paid, voided or written off, or a
// payment or credit left a smaller balance), or the charge's autopay is no longer active
// because the client gave a new card or bank account that replaced it, or autopay was
// turned off. The processor may retry a failed charge by itself and collect the whole
// amount, on the old card or account too, so the sync sends the cancel a stop sends
// (stopLawPayRetries, stopModuleRetries), with the same rules. LawPay's charge is read
// first, so a retry it already collected is recorded and one it already finished is
// settled, with nothing to cancel. Nothing is settled until the processor confirms the
// cancel. A cancel it doesn't confirm answers errAutopayRetriesLive, so the invoice's work
// stays saved and the minute tick asks again; the read and the module's events still
// record anything collected meanwhile. A charge on a module that can't be reached now gets
// no call, and the work waits for the module (errAutopaySyncWaits). An invoice that still
// owes the charge, on the autopay that is still active, keeps its retries. Cancelling the
// retries never schedules a new charge: an invoice with a failed charge gets no new one.
// Callers hold autopayMu.
func (s *Service) cancelRetriesNotWanted(ctx context.Context, id domain.ID) error {
	retrying, err := s.queryCharges(ctx, `WHERE invoice_id = $1 AND status = 'failed' AND NOT processor_settled ORDER BY scheduled_for, id`, id)
	if err != nil || len(retrying) == 0 {
		return err
	}
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return err
	}
	var errs []error
	waits := false
	for _, c := range retrying {
		reason := "Invoice " + inv.Number + " no longer owes the failed autopay charge"
		collected, err := s.invoiceCollected(ctx, id, c.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if collected {
			reason = "Another autopay charge for invoice " + inv.Number + " was already collected"
		}
		if !collected && inv.Open() && inv.BalanceDueCents >= c.AmountCents {
			ap, err := s.autopayRow(ctx, c.AutopayID, false)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if ap.Status == AutopayActive {
				continue
			}
			reason = "Autopay " + string(c.AutopayID) + " was replaced or turned off"
		}
		stopRetries := s.stopLawPayRetries
		if processorOf(c.Processor) != BuiltinLawPay {
			if !s.autopayProcessorReady(ctx, c.Processor) {
				waits = true
				continue
			}
			stopRetries = s.stopModuleRetries
		}
		if err := stopRetries(ctx, c, reason); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", errAutopayRetriesLive, errors.Join(errs...))
	}
	if waits {
		return errAutopaySyncWaits
	}
	return nil
}

// stopHeld refuses a stop (409) while a schedule_unknown hold stands on the autopay. The
// processor may still run the charge the hold stands for, and Togavsu can't find it to
// cancel it: LawPay is asked for nothing, since its API looks a scheduled charge up only
// by the id Togavsu never got. Once staff mark the hold checked, the stop goes on.
func (s *Service) stopHeld(ctx context.Context, c AutopayCharge) error {
	number := string(c.InvoiceID)
	if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
		number = inv.Number
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	return &PaymentError{Message: "Togavsu asked " + name + " to schedule the autopay charge of " + dollars(c.AmountCents) + " for invoice " + number + " on " + c.ScheduledFor +
		" and never got a clear answer, so " + name + " may still hold that charge and run it. Togavsu has no record of it to cancel, so autopay is still on. " +
		"The firm needs to check the scheduled charges in " + name + ", cancel that charge there if it is still scheduled, and mark it as checked on this autopay, choosing what " + name + " did. Then autopay can be turned off.",
		Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
}

// stopRefused is a stop that couldn't cancel a charge, in plain words.
func stopRefused(name string, err error) error {
	var pe *PaymentError
	if errors.As(err, &pe) && (pe.Code == "module_unreachable" || pe.Code == "autopay_cancel_failed") {
		return &PaymentError{Message: pe.Message + " Autopay is still on.", Code: pe.Code, HTTPStatus: pe.HTTPStatus}
	}
	return &PaymentError{Message: name + " didn't confirm a cancel, so autopay is still on. Try again in a few minutes.", Code: "autopay_cancel_failed", HTTPStatus: http.StatusBadGateway}
}

// InvoiceAutopayCharge is the invoice's scheduled autopay charge for the staff invoice
// page ("Autopay on {date}"), when the caller may read the invoice's payments.
func (s *Service) InvoiceAutopayCharge(ctx context.Context, p domain.Principal, invoice domain.ID) (*AutopayCharge, error) {
	if !s.autopayOn() {
		return nil, nil
	}
	inv, err := s.invoice(ctx, invoice)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionRead, inv.MatterID); err != nil {
		return nil, nil
	}
	c, err := s.scheduledCharge(ctx, invoice)
	if err != nil || c == nil {
		return c, err
	}
	v := s.viewCharge(ctx, *c)
	return &v, nil
}

// AutopayCharge reads one charge for a module event's detail. It takes no principal; the
// bus has already applied the module's scopes to the event.
func (s *Service) AutopayChargeDetail(ctx context.Context, id domain.ID) (*AutopayCharge, error) {
	if !s.autopayOn() {
		return nil, nil
	}
	return s.chargeRow(ctx, id, false)
}

// The autopay emails go through system mail, best effort, like the missed-charge email:
// a failed send is logged and nothing retries it.

func contactEmailOn(emails []domain.ContactEmail, today string) string {
	pick := ""
	for _, e := range emails {
		if e.Email == "" || e.EffectiveTo != "" && e.EffectiveTo < today || e.EffectiveFrom != "" && e.EffectiveFrom > today {
			continue
		}
		if pick == "" || e.Primary {
			pick = e.Email
		}
		if e.Primary {
			break
		}
	}
	return pick
}

// autopayNotificationContact checks party status and email in the same committed view.
func (s *Service) autopayNotificationContact(ctx context.Context, ap InvoiceAutopay) (bool, string, error) {
	var contacts interface {
		Parties(domain.ID, domain.ID) []domain.MatterParty
		Emails(domain.ID) []domain.ContactEmail
	} = s.d.Practice
	if committed, ok := s.d.Practice.(interface {
		CommittedContactSnapshot(context.Context) (*practice.Memory, error)
	}); ok {
		snapshot, err := committed.CommittedContactSnapshot(ctx)
		if err != nil {
			return false, "", err
		}
		contacts = snapshot
	}
	for _, party := range contacts.Parties(ap.MatterID, ap.ContactID) {
		if party.Role == "client" {
			return true, contactEmailOn(contacts.Emails(ap.ContactID), s.today(ctx)), nil
		}
	}
	return false, "", nil
}

// autopayMissedEmail sends the missed-charge email for a LawPay autopay charge Togavsu
// couldn't record.
func (s *Service) autopayMissedEmail(ctx context.Context, ap InvoiceAutopay, amount domain.Cents, transaction string) {
	s.sendMissedChargeEmail(ctx, ap.ContactID, ap.MatterID, amount, DestTrust, transaction)
}

// autopayStaffRecipient checks current account activity and firm roles before emailing.
func (s *Service) autopayStaffRecipient(ctx context.Context, user domain.ID) bool {
	u, err := s.d.Practice.User(ctx, user)
	if err != nil {
		return false
	}
	roles, err := domain.ParseRoles(u.Roles)
	return err == nil && activeBillingStaff(u, roles)
}

// autopayPayerMayReceiveDetails applies the live portal policy before disclosing
// invoice details to the enrolled payer.
func (s *Service) autopayPayerMayReceiveDetails(ctx context.Context, ap InvoiceAutopay) bool {
	u, err := s.d.Practice.User(ctx, ap.ClientUserID)
	if err != nil || !u.Active {
		return false
	}
	roles, err := domain.ParseRoles(u.Roles)
	p := domain.Principal{UserID: u.ID, Roles: roles}
	return err == nil && ClientOnly(p) && s.autopayAccess(ctx, p, ap, domain.ActionRead) == nil
}

// autopayPayerGoneText tells staff why the payer got no autopay email. A payer who is no
// longer a client party on the matter (autopayPayerStands, the check scheduling uses) has
// lost portal access to it, so an autopay email to them names no invoice, amount, date or
// portal link; they get none at all, and only staff are told.
const autopayPayerGoneText = "The payer is no longer a client on this matter, so Togavsu sent them no email about it."

func (s *Service) attorneyEmail(ctx context.Context, m domain.Matter) string {
	if s.lawpay.Users == nil || m.ResponsibleAttorneyID.IsZero() {
		return ""
	}
	users, err := s.lawpay.Users(ctx)
	if err != nil {
		return ""
	}
	for _, u := range users {
		if u.ID == m.ResponsibleAttorneyID {
			return u.Email
		}
	}
	return ""
}

func (s *Service) autopayMail(ctx context.Context, to, subject, text string) {
	if s.d.Mail == nil || to == "" {
		return
	}
	if err := s.d.Mail.Send(ctx, Message{To: []string{to}, Subject: subject, Text: text}); err != nil {
		log.Printf("autopay email %q failed: %v", subject, err)
	}
}

func (s *Service) portalLine(ctx context.Context, invoice domain.ID) string {
	if s.PortalLink == nil {
		return ""
	}
	if link := s.PortalLink(ctx, invoice); link != "" {
		return "\n\nView and pay it here: " + link
	}
	return ""
}

func (s *Service) overLimitEmail(ctx context.Context, ap InvoiceAutopay, inv Invoice) {
	m, err := s.d.Practice.Matter(ctx, inv.MatterID)
	if err != nil {
		return
	}
	firm := s.setting(ctx, "firm.name")
	client := ""
	if c, err := s.d.Practice.Contact(ctx, ap.ContactID); err == nil {
		client = c.FullName
	}
	subject := "Invoice " + inv.Number + " is over the autopay limit"
	told := "The client got an email asking them to pay it another way."
	stands, email, recipientErr := s.autopayNotificationContact(ctx, ap)
	switch {
	case recipientErr != nil:
		log.Printf("autopay recipient lookup failed: %v", recipientErr)
		told = "Togavsu could not verify the payer's email address, so it sent them no email."
	case !stands:
		told = autopayPayerGoneText
	case !s.autopayPayerMayReceiveDetails(ctx, ap):
		told = "The payer's client portal access is inactive, so Togavsu sent them no email about it."
	case email == "":
		told = "The payer has no current email address, so Togavsu sent them no email."
	default:
		s.autopayMail(ctx, email, subject, fmt.Sprintf(
			"Invoice %s from %s on %s has a balance of %s, which is over your autopay limit of %s per invoice. It won't be charged automatically. Please pay it from your client portal or contact the firm.%s",
			inv.Number, firm, m.Name, dollars(inv.BalanceDueCents), dollars(ap.CapCents), s.portalLine(ctx, inv.ID)))
	}
	if !s.autopayStaffRecipient(ctx, m.ResponsibleAttorneyID) {
		return
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), subject, fmt.Sprintf(
		"Invoice %s on %s %s has a balance of %s, which is over the autopay limit of %s per invoice that %s set. Nothing was scheduled. %s",
		inv.Number, m.Number, m.Name, dollars(inv.BalanceDueCents), dollars(ap.CapCents), client, told))
}

func (s *Service) failedEmail(ctx context.Context, ap InvoiceAutopay, inv Invoice, c AutopayCharge) {
	m, err := s.d.Practice.Matter(ctx, inv.MatterID)
	if err != nil {
		return
	}
	firm := s.setting(ctx, "firm.name")
	client := ""
	if ct, err := s.d.Practice.Contact(ctx, ap.ContactID); err == nil {
		client = ct.FullName
	}
	subject := "Autopay for invoice " + inv.Number + " didn't go through"
	processor := s.autopayProcessorName(ctx, c.Processor)
	// A retry that goes through pays the invoice only when the firm applies autopay
	// deposits to invoices; otherwise it waits in trust for staff, and the portal still
	// shows the invoice open, so the client is told to ask the firm before paying again.
	clientRetry := "if it goes through, the invoice shows as paid in your client portal and you have nothing more to do. To avoid paying twice, check your client portal before you pay another way, or contact the firm."
	firmRetry := "a retry that goes through still pays the invoice."
	if s.setting(ctx, "payments.autopay_apply_to_invoice") != "true" {
		clientRetry = "if it goes through, the firm holds the payment and applies it to the invoice, so your client portal can show the invoice open for a while after it went through. To avoid paying twice, contact the firm before you pay another way."
		firmRetry = "a retry that goes through is recorded as a trust deposit on the matter and doesn't pay the invoice until you apply it."
	}
	told := client + " got an email."
	stands, email, recipientErr := s.autopayNotificationContact(ctx, ap)
	switch {
	case recipientErr != nil:
		log.Printf("autopay recipient lookup failed: %v", recipientErr)
		told = "Togavsu could not verify the payer's email address, so it sent them no email."
	case !stands:
		told = autopayPayerGoneText
	case !s.autopayPayerMayReceiveDetails(ctx, ap):
		told = "The payer's client portal access is inactive, so Togavsu sent them no email about it."
	case email == "":
		told = "The payer has no current email address, so Togavsu sent them no email."
	default:
		s.autopayMail(ctx, email, subject, fmt.Sprintf(
			"The autopay charge of %s for invoice %s from %s, set for %s, didn't go through. The invoice is still open. %s may try the same charge again by itself over the next few days; %s%s",
			dollars(c.AmountCents), inv.Number, firm, c.ScheduledFor, processor, clientRetry, s.portalLine(ctx, inv.ID)))
	}
	if !s.autopayStaffRecipient(ctx, m.ResponsibleAttorneyID) {
		return
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), subject, fmt.Sprintf(
		"The autopay charge of %s for invoice %s on %s %s, set for %s, didn't go through. %s The invoice is still open. Togavsu won't ask for the charge again, but %s may retry it by itself, and %s",
		dollars(c.AmountCents), inv.Number, m.Number, m.Name, c.ScheduledFor, told, processor, firmRetry))
}

// scheduleUnknownEmail asks the responsible attorney to check LawPay for
// a schedule whose outcome Togavsu couldn't learn before its date.
func (s *Service) scheduleUnknownEmail(ctx context.Context, ap InvoiceAutopay, inv Invoice, call autopayCall) {
	m, err := s.d.Practice.Matter(ctx, inv.MatterID)
	if err != nil || !s.autopayStaffRecipient(ctx, m.ResponsibleAttorneyID) {
		return
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), "Check LawPay for the autopay of invoice "+inv.Number, fmt.Sprintf(
		"Togavsu asked LawPay to schedule the autopay charge of %s for invoice %s on %s %s, set for %s, but couldn't get a clear answer before that date. LawPay may run that charge without Togavsu recording it, and Togavsu won't ask again. The invoice gets no new autopay charge until you check. Check the scheduled charges in LawPay and record any payment it made by hand. Then mark the charge as checked in Togavsu under Money > Payments > Invoice autopay and choose the answer that matches: LawPay collected the charge, or LawPay confirmed it won't run. Only the second lets autopay schedule the invoice again, so a payment you recorded by hand is never charged twice.",
		dollars(call.AmountCents), inv.Number, m.Number, m.Name, call.ScheduledFor))
}

// cancelUnknownEmail asks the responsible attorney to check LawPay for a
// scheduled charge Togavsu couldn't get LawPay to confirm cancelled.
func (s *Service) cancelUnknownEmail(ctx context.Context, c AutopayCharge) {
	m, err := s.d.Practice.Matter(ctx, c.MatterID)
	if err != nil || !s.autopayStaffRecipient(ctx, m.ResponsibleAttorneyID) {
		return
	}
	number := string(c.InvoiceID)
	if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
		number = inv.Number
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), "Check LawPay for the autopay of invoice "+number, fmt.Sprintf(
		"Togavsu asked LawPay to cancel the autopay charge of %s for invoice %s on %s %s, set for %s, but LawPay didn't confirm the cancel. LawPay may still run that charge; if it does, Togavsu records it as a trust deposit on the matter. Check the scheduled charges in LawPay, cancel or refund it there if it shouldn't run, then mark the charge as checked in Togavsu under Money > Payments > Invoice autopay.",
		dollars(c.AmountCents), number, m.Number, m.Name, c.ScheduledFor))
}

// Dollars writes cents as the autopay screens and emails show money, such as $2,000.00.
func Dollars(c domain.Cents) string { return dollars(c) }
