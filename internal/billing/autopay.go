package billing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// Invoice autopay (batch 3 PRD 5.7). A client who pays on a matter in the portal can tick
// the autopay box; that charge becomes the source, and each invoice the core then sends on
// the matter is scheduled with LawPay's ScheduleFromCharge for its due date, when its
// balance is at or under the client's cap. LawPay keeps the card or bank token; Togavsu
// keeps the charge id, the cap and the words the client agreed to. Togavsu never retries
// a charge.

// Events the autopay work emits on the module bus (CORE-41). They carry the charge id,
// which the core turns into ids and an amount for modules; never card or bank details.
const (
	EventAutopayScheduled = "payments.autopay_scheduled"
	EventAutopayFailed    = "payments.autopay_failed"
	// EventAutopayStopped is the stop endpoint's own event.
	EventAutopayStopped = "invoice_autopay.stopped"
	// AutopayChargeRecord is the record type of those events.
	AutopayChargeRecord = "invoice_autopay_charge"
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

// Offer reports whether the pay page shows the autopay box now. Only built-in LawPay
// offers autopay. payment.plans.v1 covers plans only and reserves schedule_invoice and
// cancel_scheduled, so with a processor module autopay isn't offered and the core never
// asks a module to schedule or cancel an invoice charge.
func (s *Service) autopayOffer(ctx context.Context) AutopayOffer {
	out := AutopayOffer{DefaultCapCents: domain.Cents(s.settingInt(ctx, "payments.autopay_default_cap_cents")),
		AuthorizationText: s.autopayText(ctx)}
	out.Offered = s.autopayOn() && s.setting(ctx, "payments.autopay_enabled") == "true" && s.setting(ctx, "payments.processor") == BuiltinLawPay
	return out
}

func (s *Service) autopayText(ctx context.Context) string {
	return strings.ReplaceAll(s.setting(ctx, "payments.autopay_authorization_text"), "{firm_name}", s.setting(ctx, "firm.name"))
}

// errAutopayModule refuses autopay while a processor module takes payments. Autopay is
// offered only with built-in LawPay (payment.plans.v1 covers plans only).
func errAutopayModule() error {
	return &PaymentError{Message: "Autopay works only when the firm takes payments with LawPay, and this firm uses a payment module. No charge was made. Untick the autopay box and pay again.", Code: "autopay_unavailable", HTTPStatus: http.StatusConflict}
}

// checkAutopayInput runs before the charge, so a pay request whose autopay part can't be
// kept charges nothing.
func (s *Service) checkAutopayInput(ctx context.Context, p domain.Principal, in PayInput) error {
	if !in.Autopay {
		if in.AutopayCapCents != nil || in.AutopayAuthorizationText != "" {
			return domain.Invalid("autopay", "Tick the autopay box to set an autopay limit, or leave the limit out.")
		}
		return nil
	}
	// Only the client, signed in on the pay page, can authorize autopay. Staff, an API
	// token and a module acting for the client can't tick the box for them (PRD 5.10).
	if !ClientOnly(p) || p.SessionID.IsZero() || !p.TokenID.IsZero() || p.ModuleID != "" {
		return domain.Forbidden("Only the client can turn on autopay, from the pay page in their portal. No charge was made.")
	}
	if s.setting(ctx, "payments.processor") != BuiltinLawPay {
		return errAutopayModule()
	}
	if !s.autopayOffer(ctx).Offered {
		return &PaymentError{Message: "Autopay isn't offered right now, so no charge was made. Untick the autopay box and pay again.", Code: "autopay_unavailable", HTTPStatus: http.StatusConflict}
	}
	if in.AutopayCapCents == nil || *in.AutopayCapCents <= noCents {
		return domain.Invalid("autopay_cap_cents", "Enter an autopay limit per invoice, or untick the autopay box. No charge was made.")
	}
	if in.AutopayAuthorizationText != s.autopayText(ctx) {
		return &PaymentError{Message: "The autopay terms changed after this page opened, so no charge was made. Reload the page, read the new terms and pay again.", Code: "autopay_terms_changed", HTTPStatus: http.StatusConflict}
	}
	return nil
}

// turnOnAutopay stores the authorization with the charge it was given on. An earlier
// autopay for the same client and matter stops, and its scheduled charges move to the new
// source. It runs after the payment is recorded; a failure here leaves the payment as it
// is and comes back as a note.
func (s *Service) turnOnAutopay(ctx context.Context, p domain.Principal, in PayInput, contact, matter domain.ID, res PayResult) (domain.ID, error) {
	actor := domain.SystemPrincipal()
	actor.UserID = p.UserID
	now := s.now()
	id, err := s.d.NewID()
	if err != nil {
		return "", err
	}
	row := InvoiceAutopay{ID: id, MatterID: matter, ContactID: contact, ClientUserID: p.UserID, SourceChargeID: res.TransactionID,
		SourcePaymentID: res.PaymentID, CapCents: *in.AutopayCapCents, AuthorizationText: in.AutopayAuthorizationText,
		AuthorizedAt: now, AuthorizedIP: in.ClientIP, Status: AutopayActive, CreatedAt: now, UpdatedAt: now}
	replaced := false
	err = s.write(context.WithValue(ctx, autopayKey{}, true), actor, func(t *txn) error {
		olds, err := s.queryAutopay(t.ctx, `WHERE matter_id = $1 AND contact_id = $2 AND status = 'active' FOR UPDATE`, matter, contact)
		if err != nil {
			return err
		}
		for _, old := range olds {
			before := old
			old.Status, old.StoppedAt, old.StoppedBy, old.UpdatedAt = AutopayStopped, &now, p.UserID, now
			if err := s.updateAutopay(t.ctx, old); err != nil {
				return err
			}
			if err := t.diff("invoice_autopay", old.ID, autopayAudit(before), autopayAudit(old), "Replaced by autopay "+string(id)); err != nil {
				return err
			}
			replaced = true
		}
		if err := s.insertAutopay(t.ctx, row); err != nil {
			return err
		}
		return t.created("invoice_autopay", id, autopayAudit(row), "Client turned on invoice autopay with LawPay charge "+res.TransactionID)
	})
	if err != nil {
		return "", err
	}
	if replaced {
		s.syncMatter(ctx, matter)
	}
	return id, nil
}

// autopayAudit is the audit view of an autopay: everything but the display names.
func autopayAudit(a InvoiceAutopay) InvoiceAutopay {
	a.MatterName, a.ContactName, a.Charges = "", "", nil
	return a
}

func chargeAudit(c AutopayCharge) AutopayCharge {
	c.InvoiceNumber = ""
	return c
}

// afterCommit runs after every billing write: an invoice that was sent, or whose balance
// or status changed, gets its scheduled charge made, kept, moved or cancelled.
func (s *Service) afterCommit(ctx context.Context, t *txn) {
	if !s.autopayOn() || inAutopay(ctx) || len(t.mirror) == 0 {
		return
	}
	sent := map[domain.ID]bool{}
	for _, e := range t.events {
		if e.Action == "invoice.sent" && e.RecordType == "invoice" {
			sent[e.RecordID] = true
		}
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	for id := range t.mirror {
		if err := s.syncInvoice(ctx, id, sent[id]); err != nil {
			log.Printf("autopay: invoice %s: %v", id, err)
		}
	}
}

// syncMatter re-checks every invoice on matter that has a scheduled charge, so the
// charges follow a new autopay source.
func (s *Service) syncMatter(ctx context.Context, matter domain.ID) {
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	rows, err := s.queryCharges(ctx, `WHERE matter_id = $1 AND status = 'scheduled' ORDER BY created_at`, matter)
	if err != nil {
		log.Printf("autopay: matter %s: %v", matter, err)
		return
	}
	for _, c := range rows {
		if err := s.syncInvoice(ctx, c.InvoiceID, false); err != nil {
			log.Printf("autopay: invoice %s: %v", c.InvoiceID, err)
		}
	}
}

// syncInvoice compares what LawPay should hold for the invoice with the charge it holds.
// sent is true when the invoice was just sent: only a send schedules a new charge. A
// charge whose date has come is left to the poll, since LawPay may be charging it.
// With a processor module nothing new is scheduled and no over-limit email goes out, but
// a charge LawPay already holds still follows its invoice: it is kept while it matches
// and cancelled when the invoice is paid, voided, written off or changes.
func (s *Service) syncInvoice(ctx context.Context, id domain.ID, sent bool) error {
	lawpay := s.setting(ctx, "payments.processor") == BuiltinLawPay
	cur, err := s.scheduledCharge(ctx, id)
	if err != nil || cur == nil && (!sent || !lawpay) {
		return err
	}
	today := s.today(ctx)
	if cur != nil && cur.ScheduledFor <= today {
		return nil
	}
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return err
	}
	var ap *InvoiceAutopay
	if inv.Open() {
		if ap, err = s.matterAutopay(ctx, inv.MatterID); err != nil {
			return err
		}
	}
	if ap != nil && cur == nil {
		// A new schedule needs autopay still offered, and never repeats a charge that was
		// already paid or failed for this invoice.
		done, err := s.queryCharges(ctx, `WHERE invoice_id = $1 AND status IN ('paid', 'failed')`, id)
		if err != nil {
			return err
		}
		if len(done) > 0 || s.setting(ctx, "payments.autopay_enabled") != "true" {
			ap = nil
		}
	}
	start := inv.DueOn
	if start == "" || start <= today {
		start = addDays(today, autopayOne)
	}
	over := ap != nil && inv.BalanceDueCents > ap.CapCents
	if cur != nil {
		if ap != nil && !over && cur.AutopayID == ap.ID && cur.AmountCents == inv.BalanceDueCents && cur.ScheduledFor == start {
			return nil
		}
		if err := s.cancelCharge(ctx, *cur, "Invoice "+inv.Number+" changed before its autopay date"); err != nil {
			return err
		}
	}
	if !lawpay {
		return nil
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

// scheduleCharge asks LawPay for one charge of the balance on start from the autopay's
// source charge, then records it. The idempotency key names the invoice, the attempt,
// the amount and the date, so asking again after an unclear answer makes no second
// charge.
func (s *Service) scheduleCharge(ctx context.Context, ap InvoiceAutopay, inv Invoice, start string) error {
	g, _, err := s.autopayGateway(ctx)
	if err != nil {
		return err
	}
	prior, err := s.queryCharges(ctx, `WHERE invoice_id = $1`, inv.ID)
	if err != nil {
		return err
	}
	key := autopayKeyFor("schedule", string(inv.ID), strconv.Itoa(len(prior)), string(ap.ID), inv.BalanceDueCents.String(), start)
	rec, err := g.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: ap.SourceChargeID, AmountCents: int64(inv.BalanceDueCents),
		Schedule: adapters.Schedule{Start: start, IntervalUnit: adapters.IntervalMonth, IntervalDelay: autopayOne}, MaxOccurrences: autopayOne, IdempotencyKey: key})
	if err == nil && rec.ID == "" {
		err = fmt.Errorf("LawPay returned no scheduled charge id")
	}
	if err != nil {
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+" could not schedule invoice "+inv.Number+": "+err.Error(), "", "")
		return err
	}
	now := s.now()
	id, err := s.d.NewID()
	if err != nil {
		return err
	}
	row := AutopayCharge{ID: id, AutopayID: ap.ID, InvoiceID: inv.ID, MatterID: inv.MatterID, ScheduledID: rec.ID, AmountCents: inv.BalanceDueCents,
		ScheduledFor: start, Status: AutopayChargeScheduled, CreatedAt: now, UpdatedAt: now}
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if err := s.insertCharge(t.ctx, row); err != nil {
			return err
		}
		if err := t.created(AutopayChargeRecord, id, chargeAudit(row), "Autopay "+string(ap.ID)+" scheduled invoice "+inv.Number); err != nil {
			return err
		}
		return t.event(EventAutopayScheduled, AutopayChargeRecord, id, inv.MatterID,
			"Autopay scheduled "+dollars(row.AmountCents)+" for invoice "+inv.Number+" on "+start, false)
	})
	if err != nil {
		// LawPay holds a charge Togavsu couldn't record: cancel it rather than let it run.
		if _, cerr := g.CancelScheduled(ctx, rec.ID, autopayKeyFor("cancel", rec.ID)); cerr != nil {
			s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-ORPHAN", "Autopay "+string(ap.ID)+" scheduled LawPay charge "+rec.ID+" for invoice "+inv.Number+" but could not record or cancel it: "+cerr.Error(), "", "")
		}
		return err
	}
	return nil
}

// cancelCharge cancels a scheduled charge at LawPay and marks it cancelled. A charge
// LawPay already ran is left for the poll to record.
func (s *Service) cancelCharge(ctx context.Context, c AutopayCharge, reason string) error {
	g, _, err := s.autopayGateway(ctx)
	if err != nil {
		return err
	}
	if _, err := g.CancelScheduled(ctx, c.ScheduledID, autopayKeyFor("cancel", c.ScheduledID)); err != nil {
		rec, gerr := g.GetScheduled(ctx, c.ScheduledID)
		if gerr != nil || rec.Status != adapters.RecurringCancelled {
			s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" could not be cancelled: "+err.Error(), "", "")
			return err
		}
	}
	return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil || row.Status != AutopayChargeScheduled {
			return err
		}
		before := *row
		row.Status, row.UpdatedAt = AutopayChargeCancelled, s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), reason)
	})
}

func autopayKeyFor(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "autopay-" + hex.EncodeToString(sum[:])
}

// PollAutopayIfDue reads the scheduled charges whose date has come (or comes tomorrow,
// in case LawPay's day starts before the firm's) from LawPay, paced by
// payments.plan_poll_minutes (PRD 5.6). The core's minute tick calls it. The payment plan
// work registers that setting; until it is in the registry, each tick reads.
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
	if !due {
		return nil
	}
	by := addDays(s.today(ctx), autopayOne)
	return s.pollCharges(ctx, func(c AutopayCharge) bool { return c.ScheduledFor <= by })
}

// PollAutopay reads every scheduled charge's occurrences from LawPay and records what it
// finds: a paid charge once, keyed by its transaction id, and a failed one once. Money is
// written only from what the LawPay API returns.
func (s *Service) PollAutopay(ctx context.Context) error {
	return s.pollCharges(ctx, func(AutopayCharge) bool { return true })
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
	rows, err := s.queryCharges(ctx, `WHERE status = 'scheduled' ORDER BY scheduled_for, id`)
	if err != nil {
		return err
	}
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, c := range rows {
		if !pick(c) {
			continue
		}
		g, st, err := s.autopayGateway(ctx)
		if err != nil {
			return err
		}
		occ, err := g.ListOccurrences(ctx, c.ScheduledID)
		if err != nil {
			keep(err)
			continue
		}
		for _, o := range occ {
			switch o.Status {
			case adapters.OccurrencePaid:
				if o.TransactionID != "" {
					keep(s.recordAutopayPaid(ctx, c, o, st))
				}
			case adapters.OccurrenceFailed:
				keep(s.recordAutopayFailed(ctx, c, o))
			}
		}
	}
	return firstErr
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

// recordAutopayPaid writes the paid charge as a completed LawPay payment and its trust
// deposit on the matter, where portal payments go. With payments.autopay_apply_to_invoice
// on, the system then applies it to the invoice it was for.
func (s *Service) recordAutopayPaid(ctx context.Context, c AutopayCharge, o adapters.Occurrence, st lawPaySettings) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	if err := s.lawPayTrust(ctx, st); err != nil {
		return err
	}
	amount := domain.Cents(o.AmountCents)
	if amount <= noCents {
		amount = c.AmountCents
	}
	var pay Payment
	recorded := false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil || row.Status != AutopayChargeScheduled {
			return err
		}
		pay, err = s.buildPayment(t.ctx, t.p, PaymentInput{ContactID: ap.ContactID, MatterID: ap.MatterID, AmountCents: amount, Destination: DestTrust,
			TrustAccountID: st.trustID, Method: "card", Status: PayCompleted, ReferenceNumber: o.TransactionID})
		if err != nil {
			return err
		}
		now := s.now()
		pay.Source, pay.FeeType, pay.ProcessedAt = BuiltinLawPay, "trust_deposit", &now
		if err := s.insertPayment(t, &pay); err != nil {
			return err
		}
		before := *row
		row.Status, row.TransactionID, row.PaymentID, row.UpdatedAt = AutopayChargePaid, o.TransactionID, pay.ID, now
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		recorded = true
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "Autopay "+string(ap.ID)+" charge paid and deposited to trust")
	})
	if err != nil {
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-POST", "Autopay charge "+string(c.ID)+" was paid by LawPay transaction "+o.TransactionID+" but could not be recorded: "+err.Error(), "", "")
		s.sendMissedChargeEmail(ctx, ap.ContactID, ap.MatterID, amount, DestTrust, o.TransactionID)
		return err
	}
	if !recorded || s.setting(ctx, "payments.autopay_apply_to_invoice") != "true" {
		return nil
	}
	if err := s.applyAutopay(ctx, ap, c, pay, st); err != nil {
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-APPLY", "Autopay charge "+string(c.ID)+" was deposited to trust but not applied to its invoice: "+err.Error(), "", "")
		return err
	}
	return nil
}

// applyAutopay moves the deposit from trust to the invoice it was scheduled for, as a
// system trust-to-invoice application audited with the autopay id.
func (s *Service) applyAutopay(ctx context.Context, ap InvoiceAutopay, c AutopayCharge, pay Payment, st lawPaySettings) error {
	inv, err := s.invoice(ctx, c.InvoiceID)
	if err != nil {
		return err
	}
	if !inv.Open() {
		return nil
	}
	amount := min(pay.AmountCents, inv.BalanceDueCents)
	_, _, err = s.applyTrust(ctx, domain.SystemPrincipal(), inv.ID, ap.ContactID, st.trustID, amount,
		"Applied to invoice "+inv.Number+" by autopay "+string(ap.ID), func(t *txn, applied Payment) error {
			t.audit(AutopayChargeRecord, c.ID, "applied_payment_id", "", string(applied.ID), "Autopay "+string(ap.ID)+" applied its trust deposit to invoice "+inv.Number)
			return nil
		})
	return err
}

// recordAutopayFailed marks a failed charge failed, once. The invoice stays open; the
// client and the responsible attorney get an email, and nothing tries the charge again.
func (s *Service) recordAutopayFailed(ctx context.Context, c AutopayCharge, o adapters.Occurrence) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	changed := false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil || row == nil || row.Status != AutopayChargeScheduled {
			return err
		}
		before := *row
		row.Status, row.UpdatedAt = AutopayChargeFailed, s.now()
		row.FailureReason = fmt.Sprintf("LawPay reported the charge failed after %d attempts.", o.Attempts)
		if o.Attempts == autopayOne {
			row.FailureReason = "LawPay reported the charge failed."
		}
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		if err := t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "Autopay "+string(ap.ID)+" charge failed"); err != nil {
			return err
		}
		changed = true
		return t.event(EventAutopayFailed, AutopayChargeRecord, row.ID, row.MatterID, "Autopay charge of "+dollars(row.AmountCents)+" failed", false)
	})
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

// autopayAccess checks one read or write of an autopay. A client sees only their own
// autopay on a matter shared with them; staff need the payment permission and pass the
// matter wall. A wall or another client's autopay answers not found.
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
	}
	return rows, nil
}

// StopAutopay turns an autopay off: it cancels every charge LawPay still holds for it,
// then marks it stopped. If LawPay doesn't confirm a cancel, autopay stays on and the
// caller is asked to try again. Stopping a stopped autopay changes nothing.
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
	if a.Status == AutopayStopped {
		return s.GetAutopay(ctx, p, id)
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	pending, err := s.queryCharges(ctx, `WHERE autopay_id = $1 AND status = 'scheduled' ORDER BY scheduled_for, id`, id)
	if err != nil {
		return InvoiceAutopay{}, err
	}
	for _, c := range pending {
		if err := s.cancelCharge(ctx, c, "Autopay "+string(id)+" turned off"); err != nil {
			return InvoiceAutopay{}, &PaymentError{Message: "LawPay didn't confirm a cancel, so autopay is still on. Try again in a few minutes.", Code: "autopay_cancel_failed", HTTPStatus: http.StatusBadGateway}
		}
	}
	actor := p
	if ClientOnly(p) {
		// The client role stays read-only; this write carries out the client's own stop.
		actor = domain.SystemPrincipal()
		actor.UserID = p.UserID
	}
	err = s.write(ctx, actor, func(t *txn) error {
		row, err := s.autopayRow(t.ctx, id, true)
		if err != nil || row.Status != AutopayActive {
			return err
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
		if err := t.diff("invoice_autopay", row.ID, autopayAudit(before), autopayAudit(row), "Autopay turned off"); err != nil {
			return err
		}
		return t.event(EventAutopayStopped, "invoice_autopay", row.ID, row.MatterID, "Invoice autopay turned off", false)
	})
	if err != nil {
		return InvoiceAutopay{}, err
	}
	return s.GetAutopay(ctx, p, id)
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
	return s.scheduledCharge(ctx, invoice)
}

// AutopayCharge reads one charge for a module event's detail. It takes no principal; the
// bus has already applied the module's scopes and walls to the event.
func (s *Service) AutopayChargeDetail(ctx context.Context, id domain.ID) (*AutopayCharge, error) {
	if !s.autopayOn() {
		return nil, nil
	}
	return s.chargeRow(ctx, id, false)
}

// The autopay emails go through system mail, best effort, like the missed-charge email:
// a failed send is logged and nothing retries it.

func (s *Service) autopayContactEmail(ctx context.Context, contact domain.ID) string {
	today := s.today(ctx)
	pick := ""
	for _, e := range s.d.Practice.Emails(contact) {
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

// autopayWallOK reports whether user may be told about matter in an autopay email. On a
// walled matter only people on the wall may; an error counts as outside it.
func (s *Service) autopayWallOK(ctx context.Context, user, matter domain.ID) bool {
	v, err := s.d.Walls.View(ctx, domain.Principal{UserID: user}, matter)
	return err == nil && (!v.Walled || v.Allows)
}

// autopayWalledText is what an autopay email says to someone outside a walled matter's
// wall: no matter, no client and no link, only that something needs a look.
const autopayWalledText = "An autopay charge at %s needs attention. The matter is walled, so this email doesn't name it. Please contact the firm."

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
	if !s.autopayWallOK(ctx, ap.ClientUserID, m.ID) {
		s.autopayMail(ctx, s.autopayContactEmail(ctx, ap.ContactID), "An autopay charge needs attention", fmt.Sprintf(autopayWalledText, firm))
	} else {
		s.autopayMail(ctx, s.autopayContactEmail(ctx, ap.ContactID), subject, fmt.Sprintf(
			"Invoice %s from %s on %s has a balance of %s, which is over your autopay limit of %s per invoice. It won't be charged automatically. Please pay it from your client portal or contact the firm.%s",
			inv.Number, firm, m.Name, dollars(inv.BalanceDueCents), dollars(ap.CapCents), s.portalLine(ctx, inv.ID)))
	}
	if !s.autopayWallOK(ctx, m.ResponsibleAttorneyID, m.ID) {
		return
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), subject, fmt.Sprintf(
		"Invoice %s on %s %s has a balance of %s, which is over the autopay limit of %s per invoice that %s set. Nothing was scheduled. The client got an email asking them to pay it another way.",
		inv.Number, m.Number, m.Name, dollars(inv.BalanceDueCents), dollars(ap.CapCents), client))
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
	if !s.autopayWallOK(ctx, ap.ClientUserID, m.ID) {
		s.autopayMail(ctx, s.autopayContactEmail(ctx, ap.ContactID), "An autopay charge needs attention", fmt.Sprintf(autopayWalledText, firm))
	} else {
		s.autopayMail(ctx, s.autopayContactEmail(ctx, ap.ContactID), subject, fmt.Sprintf(
			"The autopay charge of %s for invoice %s from %s, set for %s, didn't go through. The invoice is still open and won't be charged again automatically. Please pay it from your client portal or contact the firm.%s",
			dollars(c.AmountCents), inv.Number, firm, c.ScheduledFor, s.portalLine(ctx, inv.ID)))
	}
	if !s.autopayWallOK(ctx, m.ResponsibleAttorneyID, m.ID) {
		return
	}
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), subject, fmt.Sprintf(
		"The autopay charge of %s for invoice %s on %s %s, set for %s, didn't go through. %s got an email. The invoice is still open and Togavsu won't try the charge again.",
		dollars(c.AmountCents), inv.Number, m.Number, m.Name, c.ScheduledFor, client))
}

// Dollars writes cents as the autopay screens and emails show money, such as $2,000.00.
func Dollars(c domain.Cents) string { return dollars(c) }
