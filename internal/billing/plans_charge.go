package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// AuthorizeInput is the plan page's submit: the hosted fields token and the
// "I authorize these charges" box.
type AuthorizeInput struct {
	TokenID   string `json:"token_id"`
	Authorize bool   `json:"authorize"`
}

// PlanModuleNotRun refuses a LawPay-only step on a plan a payment module runs. The payer
// enters payment details only on the module's own page, so the core loads no payment
// fields for it.
const PlanModuleNotRun = "This plan runs on a payment module, which charges it on its own dates, so Togavsu can't take a payment for it here. Check the plan with the payment module."

// ErrBrowserOnly refuses an API token, a module or an agent: a plan is authorized, and its
// card changed, only on the client's plan page or the staff phone page (PRD 5.10).
var ErrBrowserOnly = domain.Forbidden("A payment plan is authorized only on the client's plan page or the staff phone page, signed in with a browser.")

func browserSession(p domain.Principal) bool {
	return p.Source == domain.SourceUI && !p.SessionID.IsZero() && p.ModuleID == ""
}

// planKey is the LawPay idempotency key of one plan call with one token. It holds only a
// hash of the token and is stored nowhere.
func planKey(plan domain.ID, call, token string) string {
	sum := sha256.Sum256([]byte(token))
	return "plan-" + string(plan) + "-" + call + "-" + hex.EncodeToString(sum[:])
}

// planActor writes as the system for a client, who has no payment write role, keeping the
// client's user id on the audit rows.
func planActor(p domain.Principal) domain.Principal {
	if ClientOnly(p) {
		a := domain.SystemPrincipal()
		a.UserID = p.UserID
		return a
	}
	return p
}

// planGateway checks LawPay is set up for the plan's destination and returns the account.
func (s *Service) planGateway(ctx context.Context, plan PaymentPlan) (adapters.LawPay, lawPaySettings, string, error) {
	if plan.Processor != BuiltinLawPay {
		return nil, lawPaySettings{}, "", domain.Conflict(PlanModuleNotRun)
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return nil, st, "", err
	}
	account := st.operating
	if plan.Destination == DestTrust {
		if err := s.lawPayTrust(ctx, st); err != nil {
			return nil, st, "", err
		}
		account = st.trust
	}
	if account == "" {
		return nil, st, "", domain.Conflict("Under Administrative > Payments, fill in the LawPay account this plan pays into.")
	}
	if plan.Destination != DestTrust {
		if err := s.operatingOnly(ctx, st); err != nil {
			return nil, st, "", err
		}
	}
	return s.gateway(st), st, account, nil
}

// planChargeGateway is planGateway for a charge: a charge into trust also needs LawPay's own
// word that the account is a trust account. Reading or canceling a plan doesn't. A client
// reads plain words when the firm's LawPay settings are what stops it.
func (s *Service) planChargeGateway(ctx context.Context, p domain.Principal, plan PaymentPlan) (adapters.LawPay, lawPaySettings, string, error) {
	gw, st, account, err := s.planGateway(ctx, plan)
	if err == nil && plan.Destination == DestTrust {
		err = s.trustOnly(ctx, st)
	}
	if err != nil && ClientOnly(p) && plan.Processor == BuiltinLawPay {
		err = s.depositsOff(ctx, plan.MatterID, err)
	}
	return gw, st, account, err
}

// AuthorizePlan takes the client's or the staff phone authorization and sets the plan up in
// LawPay (PRD 5.5, PLN-03, PLN-04, PLN-09). It never charges twice: a plan that isn't
// offered is refused, and an unclear answer leaves the plan offered with nothing more done.
func (s *Service) AuthorizePlan(ctx context.Context, p domain.Principal, id domain.ID, in AuthorizeInput, ip string) (PaymentPlan, error) {
	if !browserSession(p) {
		return PaymentPlan{}, ErrBrowserOnly
	}
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	kind, text := AuthorizedByClient, s.PlanAuthorizationText(ctx)
	if ClientOnly(p) {
		if err := s.readPlan(ctx, p, plan); err != nil {
			return PaymentPlan{}, err
		}
	} else {
		if err := s.writePlan(ctx, p, plan.MatterID); err != nil {
			return PaymentPlan{}, err
		}
		if s.setting(ctx, "payments.plan_allow_staff_enrollment") != "true" {
			return PaymentPlan{}, domain.Forbidden("Phone enrollment is off. The client can authorize the plan from the link in their email, or an admin can turn on Staff can enroll by phone in Administrative > Payments.")
		}
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil {
			return PaymentPlan{}, err
		}
		kind, text = AuthorizedByPhone, "Authorized by phone, recorded by "+u.Name
	}
	if plan.Status != PlanOffered {
		return PaymentPlan{}, domain.Conflict("This plan is " + strings.ToLower(planStatusLabel(plan.Status)) + ", so it can't be authorized again.")
	}
	if !in.Authorize {
		return PaymentPlan{}, domain.Invalid("authorize", "Tick I authorize these charges to set up the plan.")
	}
	if plan.FirstOn <= s.today(ctx) && onModule(plan) {
		return PaymentPlan{}, domain.Conflict("The first installment date has passed. Ask the firm to change the plan's first date.")
	}
	if onModule(plan) {
		// payment.plans.v1: the payer enters the card or bank account on the module's own
		// page, so no token comes here.
		return s.authorizeOnModule(ctx, p, plan, kind, text, ip)
	}
	if strings.TrimSpace(in.TokenID) == "" {
		return PaymentPlan{}, domain.Invalid("token_id", "Enter the card or bank account details.")
	}
	if plan.FirstOn <= s.today(ctx) {
		return PaymentPlan{}, domain.Conflict("The first installment date has passed. Ask the firm to change the plan's first date.")
	}
	gw, st, account, err := s.planChargeGateway(ctx, p, plan)
	if err != nil {
		return PaymentPlan{}, err
	}
	unit, delay, err := planUnit(plan.Interval)
	if err != nil {
		return PaymentPlan{}, err
	}
	m, err := s.matter(ctx, plan.MatterID)
	if err != nil {
		return PaymentPlan{}, err
	}
	// The payer stays on the matter until the plan LawPay sets up is recorded.
	end, ok := s.beginCharge(plan.MatterID, plan.PayerContactID)
	if !ok {
		return PaymentPlan{}, errPlanPayer()
	}
	defer end()
	schedule := adapters.Schedule{Start: plan.FirstOn, IntervalUnit: unit, IntervalDelay: delay}
	rest := plan.TotalCents - plan.DownPaymentCents
	description := "Payment plan, matter " + m.Number
	var tx adapters.Transaction
	var recurringID string
	if positive(int64(plan.DownPaymentCents)) {
		tx, err = gw.Charge(ctx, adapters.ChargeRequest{AccountID: account, TokenID: in.TokenID, Reference: string(plan.ID), AmountCents: int64(plan.DownPaymentCents),
			Recurring: &adapters.RecurringElement{Description: description, AmountCents: int64(plan.InstallmentCents), Schedule: schedule,
				MaxOccurrences: plan.InstallmentCount, MaxAmountCents: int64(rest)},
			IdempotencyKey: planKey(plan.ID, "authorize", in.TokenID)})
		if err = s.chargeError(ctx, tx, err, plan.DownPaymentCents, plan.MatterID); err != nil {
			return PaymentPlan{}, err
		}
		recurringID = tx.RecurringChargeID
	} else {
		rec, err := gw.CreateRecurring(ctx, adapters.RecurringRequest{Description: description, AccountID: account, TokenID: in.TokenID, Reference: string(plan.ID),
			AmountCents: int64(plan.InstallmentCents), Schedule: schedule, MaxOccurrences: plan.InstallmentCount, MaxAmountCents: int64(rest),
			IdempotencyKey: planKey(plan.ID, "authorize", in.TokenID)})
		if err = s.recurringError(ctx, err, rec.ID, plan.MatterID); err != nil {
			return PaymentPlan{}, err
		}
		recurringID = rec.ID
	}
	before := plan
	now := s.now()
	plan.RecurringID, plan.AuthorizationText, plan.AuthorizedAt, plan.AuthorizedByUserID = recurringID, text, &now, p.UserID
	plan.AuthorizedKind, plan.AuthorizedIP = kind, clip(ip, maxIPChars)
	if kind == AuthorizedByPhone {
		plan.RecordedBy = p.UserID
	}
	plan.Status = PlanActive
	if recurringID == "" {
		plan.Status = PlanSetupFailed
	}
	wctx := context.WithoutCancel(ctx)
	err = s.write(wctx, planActor(p), func(t *txn) error {
		if positive(int64(plan.DownPaymentCents)) {
			pay, err := s.planPayment(t, plan, plan.DownPaymentCents, tx, st.trustID)
			if err != nil {
				return err
			}
			plan.DownPaymentID = pay.ID
		}
		if err := t.updatePlan(plan); err != nil {
			return err
		}
		if err := t.diff(RecordPlan, plan.ID, before, plan, kind); err != nil {
			return err
		}
		if plan.Status == PlanActive {
			return t.event(EventPlanActivated, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" authorized", false)
		}
		return nil
	})
	if err != nil {
		s.logPaymentError(wctx, plan.MatterID, "PAY-PLAN-POST", fmt.Sprintf("Plan %s set up in LawPay (transaction %s, recurring charge %s) but Togavsu could not record it: %v", plan.ID, tx.ID, recurringID, err))
		s.sendPlanSetupEmail(wctx, plan, tx.ID, recurringID, true)
		return PaymentPlan{}, &PaymentError{Message: "LawPay set up your plan, but Togavsu couldn't record it. Please contact the firm before you try again.", Code: "post_charge_write_failed", TransactionID: tx.ID, HTTPStatus: http.StatusInternalServerError}
	}
	if plan.Status == PlanSetupFailed {
		s.sendPlanSetupEmail(wctx, plan, tx.ID, "", false)
	}
	return s.GetPlan(wctx, planReader(p), plan.ID)
}

// maxIPChars bounds the stored IP address.
const maxIPChars = len("ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255")

// planReader reads back as the caller.
func planReader(p domain.Principal) domain.Principal { return p }

// recurringError maps a CreateRecurring or UpdateRecurringMethod answer the way the pay
// page maps a charge: LawPay's refusal is shown in the fixed words for its code (never
// LawPay's own, PLN-13), anything unclear is payment_outcome_unknown and nothing else
// happens.
func (s *Service) recurringError(ctx context.Context, err error, id string, matter domain.ID) error {
	if err != nil {
		var lp *adapters.LawPayError
		if errors.As(err, &lp) {
			return s.lawPayRefusal(ctx, matter, lp, "Nothing was charged or changed.")
		}
		s.logPaymentError(ctx, matter, "PAY-LP-EXC", err.Error())
		return &PaymentError{Message: "Togavsu couldn't confirm whether LawPay set up the plan. Please contact the firm before you try again.", Code: "payment_outcome_unknown", HTTPStatus: http.StatusBadGateway}
	}
	if id == "" {
		s.logPaymentError(ctx, matter, "PAY-PLAN-UNKNOWN", "LawPay returned no recurring charge id")
		return &PaymentError{Message: "Togavsu couldn't confirm whether LawPay set up the plan. Please contact the firm before you try again.", Code: "payment_outcome_unknown", HTTPStatus: http.StatusBadGateway}
	}
	return nil
}

// planPayment records money LawPay charged for a plan: a trust deposit on the matter, or an
// operating payment applied to the plan's invoices oldest first, with any excess left
// unapplied. The payment's reference is the LawPay transaction id, which is unique.
func (s *Service) planPayment(t *txn, plan PaymentPlan, amount domain.Cents, tx adapters.Transaction, trustID domain.ID) (Payment, error) {
	in := PaymentInput{ContactID: plan.PayerContactID, MatterID: plan.MatterID, AmountCents: amount, Destination: plan.Destination,
		Method: "card", Status: PayCompleted, ReferenceNumber: tx.ID}
	if strings.EqualFold(tx.MethodType, "bank") {
		in.Method = "ach"
	}
	source := BuiltinLawPay
	if onModule(plan) {
		// The module doesn't say whether it charged a card or a bank account.
		in.Method, source = "other", plan.Processor
	}
	if plan.Destination == DestTrust {
		in.TrustAccountID = trustID
	}
	row, err := s.buildPayment(t.ctx, t.p, in)
	if err != nil {
		return Payment{}, err
	}
	now := s.now()
	row.Source, row.FeeType, row.ProcessedAt, row.PlanID = source, "payment_plan", &now, plan.ID
	// One processor transaction is one payment across every path that records it
	// (claimTransactionPayment): one a processor grant or an autopay deposit already holds
	// is refused here, before anything posts, and the plan records nothing for it.
	err = s.claimTransactionPayment(t, row.Source, row.ReferenceNumber, row.ID)
	var taken *transactionTaken
	if errors.As(err, &taken) {
		return Payment{}, domain.Conflict("That transaction id is already recorded as another payment.")
	}
	if err != nil {
		return Payment{}, err
	}
	if plan.Destination == DestOperating {
		if err := s.applyPlanInvoices(t, plan, &row); err != nil {
			return Payment{}, err
		}
	}
	if err := s.insertPayment(t, &row); err != nil {
		return Payment{}, err
	}
	return row, nil
}

// applyPlanInvoices applies an operating plan payment to the plan's invoices, oldest first.
func (s *Service) applyPlanInvoices(t *txn, plan PaymentPlan, row *Payment) error {
	var invs []Invoice
	for _, id := range plan.InvoiceIDs {
		inv, err := s.invoice(t.ctx, id)
		if err != nil {
			return err
		}
		invs = append(invs, inv)
	}
	sort.SliceStable(invs, func(i, j int) bool {
		if invs[i].IssuedOn != invs[j].IssuedOn {
			return invs[i].IssuedOn < invs[j].IssuedOn
		}
		return invs[i].Number < invs[j].Number
	})
	left := row.AmountCents
	for _, inv := range invs {
		if !positive(int64(left)) {
			break
		}
		if !inv.Open() || !positive(int64(inv.BalanceDueCents)) {
			continue
		}
		part := min(left, inv.BalanceDueCents)
		if err := s.applyToInvoice(t, inv.ID, part); err != nil {
			return err
		}
		row.PlanApplications = append(row.PlanApplications, PlanApplication{InvoiceID: inv.ID, AmountCents: part})
		left -= part
	}
	row.UnappliedCents = left
	return nil
}

// unapplyPlanPayment takes amount of an operating plan payment back off the plan's
// invoices it was applied to (PlanApplications), as a refund or a reversal of a payment
// with one invoice takes its amount back off that invoice. done is how much of the
// payment earlier refunds already took back. The money comes back in the opposite order
// it went on: the unapplied excess first, which is on no invoice, then the applications,
// the last applied first. A payment with no applications changes no invoice.
func (s *Service) unapplyPlanPayment(t *txn, pay Payment, done, amount domain.Cents) error {
	from, to := done, done+amount
	at := pay.UnappliedCents
	for i := len(pay.PlanApplications) - planOne; i >= planZero; i-- {
		a := pay.PlanApplications[i]
		lo, hi := at, at+a.AmountCents
		at = hi
		if part := min(hi, to) - max(lo, from); positive(int64(part)) {
			if err := s.applyToInvoice(t, a.InvoiceID, -part); err != nil {
				return err
			}
		}
	}
	return nil
}

// UpdatePlanMethod sends the client's new card or bank account token to LawPay for the
// plan's later installments (PLN-06). A past due installment stays past due.
func (s *Service) UpdatePlanMethod(ctx context.Context, p domain.Principal, id domain.ID, in AuthorizeInput) (PaymentPlan, error) {
	if !browserSession(p) || !ClientOnly(p) {
		return PaymentPlan{}, domain.Forbidden("The client changes the card or bank account from their plan page, signed in with a browser.")
	}
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.readPlan(ctx, p, plan); err != nil {
		return PaymentPlan{}, err
	}
	if !running(plan.Status) || plan.RecurringID == "" {
		return PaymentPlan{}, domain.Conflict("This plan is " + strings.ToLower(planStatusLabel(plan.Status)) + ", so there's no card or bank account to change.")
	}
	if onModule(plan) {
		return s.methodOnModule(ctx, p, plan)
	}
	if strings.TrimSpace(in.TokenID) == "" {
		return PaymentPlan{}, domain.Invalid("token_id", "Enter the new card or bank account details.")
	}
	gw, _, _, err := s.planGateway(ctx, plan)
	if err != nil {
		return PaymentPlan{}, err
	}
	rec, err := gw.UpdateRecurringMethod(ctx, plan.RecurringID, in.TokenID, planKey(plan.ID, "method", in.TokenID))
	var lp *adapters.LawPayError
	if err != nil && !errors.As(err, &lp) || err == nil && rec.ID == "" {
		return PaymentPlan{}, s.methodOutcomeUnknown(context.WithoutCancel(ctx), p, plan, err)
	}
	if err = s.recurringError(ctx, err, rec.ID, plan.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	err = s.write(context.WithoutCancel(ctx), planActor(p), func(t *txn) error {
		t.audit(RecordPlan, plan.ID, "payment_method", "", "changed by the client", "")
		if err := t.event(EventPlanMethodChanged, RecordPlan, plan.ID, plan.MatterID, "Payment plan card or bank account changed", false); err != nil {
			return err
		}
		return t.updatePlan(plan)
	})
	if err != nil {
		return PaymentPlan{}, err
	}
	return s.GetPlan(ctx, p, id)
}

// methodOutcomeUnknown handles an unclear answer to a card or bank account change
// (payment.plans.v1 outcome_unknown for update_method). The plan keeps its status and
// recurring charge, so the method on file is taken to be the old one. The change is noted
// in the plan's history and staff are told to check LawPay. Nothing tries it again.
func (s *Service) methodOutcomeUnknown(ctx context.Context, p domain.Principal, plan PaymentPlan, cause error) error {
	why := "LawPay returned no recurring charge id"
	if cause != nil {
		why = cause.Error()
	}
	s.logPaymentError(ctx, plan.MatterID, "PAY-PLAN-METHOD-UNKNOWN", fmt.Sprintf("Plan %s card change not confirmed: %s", plan.ID, why))
	if err := s.write(ctx, planActor(p), func(t *txn) error {
		t.audit(RecordPlan, plan.ID, "payment_method", "", "change not confirmed by LawPay", "")
		return nil
	}); err != nil {
		logPlan("plan %s: %v", plan.ID, err)
	}
	s.sendMethodUnknown(ctx, plan)
	return &PaymentError{Message: "Togavsu couldn't confirm whether LawPay changed your card. Your plan stays as it was, and the firm will check with LawPay. Please contact the firm before you try again.",
		Code: "payment_outcome_unknown", HTTPStatus: http.StatusBadGateway}
}

// CancelPlan stops a running plan in LawPay, then marks it cancelled once LawPay confirms
// (PLN-08). Past payments stay. Staff with billing write access, or the paying client, may
// cancel.
func (s *Service) CancelPlan(ctx context.Context, p domain.Principal, id domain.ID) (PaymentPlan, error) {
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if ClientOnly(p) {
		if err := s.readPlan(ctx, p, plan); err != nil {
			return PaymentPlan{}, err
		}
	} else if err := s.writePlan(ctx, p, plan.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	if plan.Status == PlanOffered {
		return PaymentPlan{}, domain.Conflict("This plan isn't authorized yet. Withdraw it instead.")
	}
	if !running(plan.Status) && plan.Status != PlanSetupFailed {
		return PaymentPlan{}, domain.Conflict("This plan is already " + strings.ToLower(planStatusLabel(plan.Status)) + ".")
	}
	if onModule(plan) {
		if err := s.cancelOnModule(ctx, p, plan); err != nil {
			return PaymentPlan{}, err
		}
	} else if plan.RecurringID != "" {
		gw, _, _, err := s.planGateway(ctx, plan)
		if err != nil {
			return PaymentPlan{}, err
		}
		rec, err := gw.CancelRecurring(ctx, plan.RecurringID, planKey(plan.ID, "cancel", plan.RecurringID))
		if err != nil {
			var lp *adapters.LawPayError
			if errors.As(err, &lp) {
				return PaymentPlan{}, &PaymentError{Message: "LawPay didn't cancel the plan: " + lp.SafeMessage() + " The plan is still running. Check the plan in LawPay.", Code: lp.SafeCode(), HTTPStatus: http.StatusBadGateway}
			}
			return PaymentPlan{}, &PaymentError{Message: "Togavsu couldn't reach LawPay to cancel the plan. The plan is still running. Try again in a few minutes.", Code: "lawpay_unavailable", HTTPStatus: http.StatusBadGateway}
		}
		if rec.Status != adapters.RecurringCancelled {
			return PaymentPlan{}, &PaymentError{Message: "LawPay didn't confirm the cancel, so the plan is still running. Check the plan in LawPay.", Code: "cancel_not_confirmed", HTTPStatus: http.StatusBadGateway}
		}
		// LawPay may have charged an installment since the last poll, and a cancelled plan
		// is never polled again, so its occurrences are read and recorded now, before the
		// plan is marked cancelled. If that read fails the plan stays running in Togavsu and
		// polls keep reading it; a cancel again sends LawPay the same idempotency key.
		if running(plan.Status) {
			if err := s.recordPlan(ctx, plan); err != nil {
				logPlan("read plan %s before marking it cancelled: %v", plan.ID, err)
				return PaymentPlan{}, &PaymentError{Message: "LawPay cancelled the plan, but Togavsu couldn't read its last installments, so the plan still shows as running here. Nothing more will be charged. Cancel it again in a few minutes to finish.",
					Code: "cancel_not_recorded", HTTPStatus: http.StatusBadGateway}
			}
			if plan, err = s.loadPlan(ctx, id); err != nil {
				return PaymentPlan{}, err
			}
			if !running(plan.Status) {
				// The last installments paid the plan in full: it is completed, not cancelled.
				return s.GetPlan(ctx, p, id)
			}
		}
	}
	before := plan
	now := s.now()
	plan.Status, plan.CancelledAt, plan.CancelledBy, plan.AttentionCode = PlanCancelled, &now, actor(p), keptAttention(plan.AttentionCode)
	err = s.write(context.WithoutCancel(ctx), planActor(p), func(t *txn) error {
		if err := t.updatePlan(plan); err != nil {
			return err
		}
		if err := t.diff(RecordPlan, plan.ID, before, plan, "cancelled"); err != nil {
			return err
		}
		return t.event(EventPlanCancelled, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" cancelled", false)
	})
	if err != nil {
		return PaymentPlan{}, err
	}
	return s.GetPlan(ctx, p, id)
}

// TakeInstallmentInput is staff taking a past due installment as a one-time payment.
type TakeInstallmentInput struct {
	OccurrenceID string `json:"occurrence_id"`
	TokenID      string `json:"token_id"`
}

// TakeInstallment charges one past due installment once, from the staff plan page with
// hosted fields, and counts it toward the plan (PRD 5.6). LawPay's own schedule is untouched.
func (s *Service) TakeInstallment(ctx context.Context, p domain.Principal, id domain.ID, in TakeInstallmentInput) (PaymentPlan, error) {
	if !browserSession(p) || ClientOnly(p) {
		return PaymentPlan{}, domain.Forbidden("Staff take a past due installment from the plan page, signed in with a browser.")
	}
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.writePlan(ctx, p, plan.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	if !running(plan.Status) {
		return PaymentPlan{}, domain.Conflict("This plan is " + strings.ToLower(planStatusLabel(plan.Status)) + ", so it has no installment to take.")
	}
	occs, err := s.planOccurrences(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	var occ *PlanOccurrence
	for i := range occs {
		if occs[i].OccurrenceID == in.OccurrenceID {
			occ = &occs[i]
		}
	}
	if occ == nil {
		return PaymentPlan{}, domain.NotFound("installment")
	}
	if occ.Status != InstallmentFailed {
		return PaymentPlan{}, domain.Conflict("Only a past due installment can be taken here.")
	}
	if strings.TrimSpace(in.TokenID) == "" {
		return PaymentPlan{}, domain.Invalid("token_id", "Enter the card or bank account details.")
	}
	gw, st, account, err := s.planChargeGateway(ctx, p, plan)
	if err != nil {
		return PaymentPlan{}, err
	}
	tx, err := gw.Charge(ctx, adapters.ChargeRequest{AccountID: account, TokenID: in.TokenID, Reference: string(plan.ID) + "/" + occ.OccurrenceID,
		AmountCents: int64(occ.AmountCents), IdempotencyKey: planKey(plan.ID, "take-"+occ.OccurrenceID, in.TokenID)})
	if err = s.chargeError(ctx, tx, err, occ.AmountCents, plan.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	wctx := context.WithoutCancel(ctx)
	err = s.write(wctx, p, func(t *txn) error {
		pay, err := s.planPayment(t, plan, occ.AmountCents, tx, st.trustID)
		if err != nil {
			return err
		}
		occ.Status, occ.TransactionID, occ.PaymentID, occ.LastReadAt = InstallmentTaken, tx.ID, pay.ID, s.now()
		if err := t.putOccurrence(*occ); err != nil {
			return err
		}
		if err := t.occurrenceEvent(plan, EventPlanOccurrencePaid, occ.OccurrenceID, "Plan installment of "+planMoney(occ.AmountCents)+" taken by staff"); err != nil {
			return err
		}
		return s.settlePlanStatus(t, plan)
	})
	if err != nil {
		s.logPaymentError(wctx, plan.MatterID, "PAY-DB-POST", fmt.Sprintf("Post-charge DB write failed for LawPay txn %s amount=%d: %v", tx.ID, occ.AmountCents, err))
		s.sendPlanMissedCharge(wctx, plan, occ.AmountCents, tx.ID)
		return PaymentPlan{}, &PaymentError{Message: "The card was charged but Togavsu couldn't record it. Don't charge it again; check LawPay for transaction " + tx.ID + ".", Code: "post_charge_write_failed", TransactionID: tx.ID, HTTPStatus: http.StatusInternalServerError}
	}
	return s.GetPlan(wctx, p, id)
}

// settlePlanStatus moves a running plan to completed when every installment is paid, to
// past_due while any is failed, and back to active otherwise.
func (s *Service) settlePlanStatus(t *txn, plan PaymentPlan) error {
	occs, err := s.planOccurrences(t.ctx, plan.ID)
	if err != nil {
		return err
	}
	var paid int
	failed := false
	for _, o := range occs {
		switch o.Status {
		case InstallmentPaid, InstallmentTaken:
			paid++
		case InstallmentFailed:
			failed = true
		}
	}
	next := plan.Status
	switch {
	case paid >= plan.InstallmentCount:
		next = PlanCompleted
	case failed:
		next = PlanPastDue
	default:
		next = PlanActive
	}
	if next == plan.Status || !running(plan.Status) {
		return nil
	}
	before := plan
	plan.Status = next
	if err := t.updatePlan(plan); err != nil {
		return err
	}
	if err := t.diff(RecordPlan, plan.ID, before, plan, ""); err != nil {
		return err
	}
	if next == PlanCompleted {
		return t.event(EventPlanCompleted, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" paid in full", false)
	}
	return nil
}

func logPlan(format string, args ...any) { log.Printf("payment plans: "+format, args...) }
