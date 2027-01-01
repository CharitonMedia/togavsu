package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// The payment page: one payment, its refunds, and the actions on it. Every action calls the
// service function its API endpoint calls, so the rules and permissions are the same.

// paymentScreen is the payment page's content.
type paymentScreen struct {
	Payment
	Payer      string
	Refunds    []refundLine
	InvoiceNum string
	// Reversed is the day the payment was reversed, in the firm's time zone.
	Reversed string
	// Left is what a refund may still return: the amount less completed and pending refunds.
	Left domain.Cents
	// Split is set when the trust entry is already reversed though the payment is completed.
	Split bool
	// Held says why a payment made from trust can't be reversed: it has a refund.
	Held string
	// Console is set on a LawPay payment, which LawPay's own console refunds.
	Console bool
	// CheckRefund is set when a paid out refund needs the refund check's number.
	CheckRefund bool
	// Key is a fresh idempotency key for the page's forms; each form's address is part of it.
	Key string
	// What this viewer may do now.
	CanReverse, CanRefund, CanPayRefund, CanFailRefund, CanComplete, CanFail bool
	// CanCheck is set on a LawPay operating payment that may have a refund to bring in.
	CanCheck bool
}

// refundLine is one refund and the day it was recorded, in the firm's time zone.
type refundLine struct {
	Refund
	Day string
}

// Pending reports whether a refund still waits to be finished, for the template.
func (r Refund) Pending() bool { return r.Status == RefundPending }

// reversedInTrust reports whether the trust ledger is where p's entry is reversed. A flat
// fee's is, and syncFlatFee brings billing in line. So is a built-in LawPay deposit's:
// billing refuses to reverse one, and LawPay's webhook leaves a completed payment alone, so
// the ledger is the only place to record money the bank took back. Such a deposit is
// applied to no invoice, so no invoice is left wrongly paid.
func (p Payment) reversedInTrust() bool { return p.MatterFee || p.Source == BuiltinLawPay }

// PaymentForTrustEntry names the payment each of these trust entries belongs to: a completed
// payment's own entry, or the entry a completed refund paid out. An entry with neither is
// left out, and so is a payment's the trust ledger reverses (reversedInTrust).
// ponytail: ceiling: reads every payment and refund per call. Upgrade path: an indexed
// trust_entry_id column on billing_records. Trigger: the payments list is slow to open,
// which reads the same rows.
func (s *Service) PaymentForTrustEntry(ctx context.Context, entries ...domain.ID) (map[domain.ID]trust.EntryOwner, error) {
	asked := map[domain.ID]bool{}
	for _, id := range entries {
		asked[id] = !id.IsZero()
	}
	out := map[domain.ID]trust.EntryOwner{}
	pays, err := listOf[Payment](ctx, s.d.Store, kindPayment)
	if err != nil {
		return nil, err
	}
	for _, p := range pays {
		if asked[p.TrustEntryID] && p.Status == PayCompleted && !p.reversedInTrust() {
			out[p.TrustEntryID] = trust.EntryOwner{PaymentID: p.ID}
		}
	}
	refunds, err := listOf[Refund](ctx, s.d.Store, kindRefund)
	if err != nil {
		return nil, err
	}
	for _, r := range refunds {
		if asked[r.TrustEntryID] && r.Status == RefundCompleted {
			out[r.TrustEntryID] = trust.EntryOwner{PaymentID: r.PaymentID, Refund: true}
		}
	}
	return out, nil
}

// splitAmong picks the payments whose trust entry was reversed in the trust ledger while
// billing still counts them as completed, leaving out those the trust ledger reverses.
func (s *Service) splitAmong(ctx context.Context, pays []Payment) ([]Payment, error) {
	if s.d.Trust == nil {
		return nil, nil
	}
	reversed, err := s.d.Trust.Reversals(ctx)
	if err != nil {
		return nil, err
	}
	var out []Payment
	for _, p := range pays {
		if p.Status != PayCompleted || p.reversedInTrust() || p.TrustEntryID.IsZero() {
			continue
		}
		if _, ok := reversed[p.TrustEntryID]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// WarnSplitPayments logs each payment splitAmong finds. The core calls it once at start. It
// changes no money: staff finish each one with Reverse on the payment's page.
func (s *Service) WarnSplitPayments(ctx context.Context) {
	pays, err := listOf[Payment](ctx, s.d.Store, kindPayment)
	if err == nil {
		pays, err = s.splitAmong(ctx, pays)
	}
	if err != nil {
		log.Printf("billing: looking for payments whose trust entry was reversed: %v", err)
		return
	}
	for _, p := range pays {
		log.Printf("billing: warning: payment %s is completed, but its trust entry %s was reversed in the trust ledger. Open the payment and click Reverse to finish it.", p.ID, p.TrustEntryID)
	}
}

func (h *Handler) paymentPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx, s := r.Context(), h.Svc
	if ClientOnly(p) {
		return "", domain.NotFound("payment")
	}
	pay, err := s.Payment(ctx, p, domain.ID(r.PathValue("payment_id")))
	if err != nil {
		return "", err
	}
	v := paymentScreen{Payment: pay, Payer: s.clientName(ctx, pay.ContactID), Console: pay.Source == BuiltinLawPay,
		CheckRefund: pay.Destination == DestTrust && pay.Method == "check"}
	refunds, err := s.ListPaymentRefunds(ctx, p, pay.ID)
	if err != nil {
		return "", err
	}
	v.Left = pay.AmountCents - pay.RefundedCents
	for _, ref := range refunds {
		v.Refunds = append(v.Refunds, refundLine{Refund: ref, Day: s.firmTime(ctx, ref.CreatedAt).Format(dateLayout)})
		if ref.Pending() {
			v.Left -= ref.AmountCents
		}
	}
	if pay.ReversedAt != nil {
		v.Reversed = s.firmTime(ctx, *pay.ReversedAt).Format(dateLayout)
	}
	if !pay.InvoiceID.IsZero() {
		if inv, err := s.Invoice(ctx, p, pay.InvoiceID); err == nil {
			v.InvoiceNum = inv.Number
		}
	}
	split, err := s.splitAmong(ctx, []Payment{pay})
	if err != nil {
		return "", err
	}
	v.Split = len(split) > 0
	if pay.Status == PayCompleted && !v.Split {
		if v.Held, err = s.refundHold(ctx, pay); err != nil {
			return "", err
		}
	}
	key, err := s.d.NewID()
	if err != nil {
		return "", err
	}
	v.Key = string(key)
	h.paymentActions(ctx, p, &v)
	h.names(r, pg, pay.MatterID)
	if err := h.fillTrustAccountLabels(ctx, pg, []Payment{pay}); err != nil {
		return "", err
	}
	pg.Title, pg.Pay = "Payment", v
	return "payment.html", nil
}

// paymentActions sets which actions the service would accept from p, by the checks
// ReversePaymentOn, CreatePaymentRefund, SetPaymentRefundStatus and UpdatePaymentStatus make.
func (h *Handler) paymentActions(ctx context.Context, p domain.Principal, v *paymentScreen) {
	s, pay := h.Svc, v.Payment
	if viewerless(p) != nil {
		return
	}
	if v.Console {
		v.CanCheck = pay.Status == PayCompleted && pay.Destination == DestOperating && pay.ReferenceNumber != "" && positive(int64(pay.AmountCents-pay.RefundedCents)) &&
			domain.FirmPerson(p) && s.allowPayment(ctx, p, domain.ActionWrite, pay) == nil
		return
	}
	trustOK := func(act domain.Action) bool {
		return s.d.Trust != nil && s.allow(ctx, p, domain.ResTrust, act, pay.MatterID) == nil
	}
	write := s.allowPayment(ctx, p, domain.ActionWrite, pay) == nil
	inTrust := pay.Destination == DestTrust
	refunds := write && domain.FirmPerson(p)
	payOut := refunds && (!inTrust || trustOK(domain.ActionTrustWithdraw))
	v.CanReverse = pay.Status == PayCompleted && !pay.TrustSynced && s.allowPayment(ctx, p, domain.ActionApproveInvoice, pay) == nil &&
		(pay.TrustEntryID.IsZero() || trustOK(domain.ActionTrustWithdraw))
	v.CanReverse = v.CanReverse && v.Held == ""
	// A deposit already reversed in trust holds nothing to refund; Reverse finishes it.
	v.CanRefund = payOut && pay.Status == PayCompleted && positive(int64(v.Left)) && !v.Split
	// A pending refund of a deposit that was reversed can only fail (depositReversed).
	v.CanPayRefund, v.CanFailRefund = payOut && !((inTrust || pay.fromTrust()) && (pay.Status == PayReversed || v.Split)), refunds
	v.CanFail = write && pay.Status == PayPending
	v.CanComplete = v.CanFail && (!inTrust || trustOK(domain.ActionTrustDeposit))
}

// paymentRoutes posts the payment page's forms.
func (h *Handler) paymentRoutes(post func(string, func(*http.Request, domain.Principal) (string, string, error))) {
	// Every form returns to the payment, and one key makes one change however often it is
	// submitted.
	action := func(pattern string, fn func(ctx context.Context, r *http.Request, p domain.Principal, id domain.ID) (string, error)) {
		post("POST /billing/payments/{payment_id}/"+pattern, func(r *http.Request, p domain.Principal) (string, string, error) {
			id := domain.ID(r.PathValue("payment_id"))
			back := "/billing/payments/" + string(id)
			ctx, claim := withFormClaim(r, p, id)
			notice, err := fn(ctx, r, p, id)
			if errors.Is(err, errIdemClaimed) {
				notice, err = h.Svc.formRepeat(ctx, claim)
			}
			return back, notice, err
		})
	}
	action("reverse", func(ctx context.Context, r *http.Request, p domain.Principal, id domain.ID) (string, error) {
		_, err := h.Svc.ReversePaymentOn(ctx, p, id, r.FormValue("reason"), r.FormValue("effective_on"))
		return "Payment reversed.", err
	})
	action("check-refund", func(ctx context.Context, _ *http.Request, p domain.Principal, id domain.ID) (string, error) {
		pay, err := h.Svc.CheckLawPayRefund(ctx, p, id)
		if err != nil {
			return "", err
		}
		if !positive(int64(pay.RefundedCents)) {
			return "LawPay shows no refund of this payment.", nil
		}
		return "LawPay shows " + money(pay.RefundedCents) + " refunded.", nil
	})
	action("refund", func(ctx context.Context, r *http.Request, p domain.Principal, id domain.ID) (string, error) {
		amount, err := formCents(r, "amount")
		if err != nil {
			return "", err
		}
		row, err := h.Svc.CreatePaymentRefund(ctx, p, id, RefundInput{AmountCents: amount, Reason: r.FormValue("reason"),
			ReferenceNumber: r.FormValue("reference_number"), Status: r.FormValue("status")})
		if err != nil {
			return "", err
		}
		if row.Pending() {
			return "Pending refund of " + money(row.AmountCents) + " recorded. Finish it under Refunds.", nil
		}
		return "Refund of " + money(row.AmountCents) + " recorded.", nil
	})
	action("status", func(ctx context.Context, r *http.Request, p domain.Principal, id domain.ID) (string, error) {
		row, err := h.Svc.UpdatePaymentStatus(ctx, p, id, r.FormValue("status"))
		return "Payment marked " + row.Status + ".", err
	})
	action("refunds/{refund_id}/status", func(ctx context.Context, r *http.Request, p domain.Principal, id domain.ID) (string, error) {
		row, err := h.Svc.SetPaymentRefundStatus(ctx, p, id, domain.ID(r.PathValue("refund_id")),
			RefundStatusInput{Status: r.FormValue("status"), ReferenceNumber: r.FormValue("reference_number")}, "")
		return "Refund marked " + row.Status + ".", err
	})
}

// formClaim is a screen form's idempotency key. The first write made with its context binds
// the key in its own transaction (claimForm), so a second submit writes nothing.
type formClaim struct {
	id       string
	legacyID string
	legacyFP string
	key      string
	invoice  domain.ID
	user     domain.ID
	rec      idemRecord
	used     bool
}

type formClaimKey struct{}

// withFormClaim gives the request's context the form's key. A form with no key claims
// nothing. record is the record the form changes, which the stored key names.
func withFormClaim(r *http.Request, p domain.Principal, record domain.ID) (context.Context, *formClaim) {
	key := strings.TrimSpace(r.PostForm.Get("idempotency_key"))
	if key == "" {
		return r.Context(), nil
	}
	fields := map[string][]string{}
	for k, vs := range r.PostForm {
		if k != "csrf" {
			fields[k] = vs
		}
	}
	// Encoding strings can't fail, and a map's keys encode in order.
	sent, _ := json.Marshal(fields)
	body, _ := json.Marshal(map[string]domain.ID{"id": record})
	scope := r.URL.Path
	fp := digest(sent)
	legacyID, legacyFP := "", ""
	if applyTrustHTML(r) {
		scope = applyTrustHTMLScope
		legacyID = digest([]byte("form|" + string(p.UserID) + "|" + r.URL.Path + "|" + key))
		legacyFP = fp
		fp = digest(append(append([]byte{}, sent...), []byte("|"+string(record))...))
	}
	claim := &formClaim{id: digest([]byte("form|" + string(p.UserID) + "|" + scope + "|" + key)),
		legacyID: legacyID, legacyFP: legacyFP, key: key, invoice: record, user: p.UserID,
		rec: idemRecord{Fingerprint: fp, Status: http.StatusSeeOther, Body: body}}
	return context.WithValue(r.Context(), formClaimKey{}, claim), claim
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// claimForm binds the form's key inside t, before t changes anything. A change that fails
// rolls the key back with it, so the corrected form can be sent again.
func (t *txn) claimForm() error {
	claim, _ := t.ctx.Value(formClaimKey{}).(*formClaim)
	if claim == nil || claim.used {
		return nil
	}
	claim.used = true
	if claim.legacyID != "" {
		if _, found, err := t.s.idemRecord(t.ctx, claim.legacyID); err != nil {
			return err
		} else if found {
			return errIdemClaimed
		}
		if _, found, err := t.s.otherApplyTrustHTMLLegacy(t.ctx, claim.user, claim.key, string(claim.invoice)); err != nil {
			return err
		} else if found {
			return domain.Conflict("This form was already sent with other details. Check the payment before you send it again.")
		}
	}
	return t.bindKey(claim.id, claim.rec)
}

// formRepeat answers a form whose key is already bound: the same details changed nothing
// this time, and different ones are refused.
func (s *Service) formRepeat(ctx context.Context, claim *formClaim) (string, error) {
	held, found, err := s.idemRecord(ctx, claim.id)
	if err != nil {
		return "", err
	}
	if !found && claim.legacyID != "" {
		held, found, err = s.idemRecord(ctx, claim.legacyID)
		if err != nil {
			return "", err
		}
	}
	if !found && claim.legacyID != "" {
		held, found, err = s.otherApplyTrustHTMLLegacy(ctx, claim.user, claim.key, string(claim.invoice))
		if err != nil {
			return "", err
		}
		if found {
			return "", domain.Conflict("This form was already sent with other details. Check the payment before you send it again.")
		}
	}
	if !found {
		return "", ErrNotFound
	}
	if stored := storedFormInvoiceID(held.Body); stored != "" && !claim.invoice.IsZero() && stored != string(claim.invoice) {
		return "", domain.Conflict("This form was already sent with other details. Check the payment before you send it again.")
	}
	if stored := storedApplyTrustInvoiceID(held.Body); stored != "" && !claim.invoice.IsZero() && stored != string(claim.invoice) {
		return "", domain.Conflict("This form was already sent with other details. Check the payment before you send it again.")
	}
	if !fingerprintMatches(held.Fingerprint, claim.rec.Fingerprint, claim.legacyFP) {
		return "", domain.Conflict("This form was already sent with other details. Check the payment before you send it again.")
	}
	return "Already saved. Sending the form again changed nothing.", nil
}
