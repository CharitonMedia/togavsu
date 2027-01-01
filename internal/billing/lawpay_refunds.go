package billing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// LawPayRefundReason is the reason on a refund Togavsu read from LawPay.
const LawPayRefundReason = "Refunded in LawPay"

// lawPayVoided is the status of a charge canceled before it settled.
const lawPayVoided = "VOIDED"

// operatingOnly refuses an operating charge unless LawPay itself says the account under
// LawPay operating account is the firm's and isn't a trust account. A wrong id pasted on
// the Payments tab would otherwise put an earned fee into trust.
func (s *Service) operatingOnly(ctx context.Context, st lawPaySettings) error {
	why := s.accountKind(ctx, st, st.operating, false, "LawPay operating account")
	if why == "" {
		return nil
	}
	return &PaymentError{Code: "operating_account_unconfirmed", HTTPStatus: http.StatusConflict,
		Message: why + " Nothing was charged. An admin can fix LawPay operating account under Administrative > Payments."}
}

// trustOnly is the same check the other way round: a trust deposit is refused unless LawPay
// itself says the account under LawPay trust account is the firm's and is a trust account,
// so client money never lands in operating.
func (s *Service) trustOnly(ctx context.Context, st lawPaySettings) error {
	why := s.accountKind(ctx, st, st.trust, true, "LawPay trust account")
	if why == "" {
		return nil
	}
	return &PaymentError{Code: "trust_account_unconfirmed", HTTPStatus: http.StatusConflict,
		Message: why + " Nothing was charged. An admin can fix LawPay trust account under Administrative > Payments."}
}

// accountKind asks LawPay whether id is one of the firm's accounts and whether it is a trust
// account, and says in words what is wrong with it, or nothing when it is as wanted. An
// account LawPay has confirmed isn't asked about again until the core restarts or the
// settings change. setting names the id's box on the Payments tab.
func (s *Service) accountKind(ctx context.Context, st lawPaySettings, id string, trust bool, setting string) string {
	reader, ok := s.gateway(st).(adapters.AccountReader)
	if !ok {
		return ""
	}
	confirmed := sha256.Sum256([]byte(st.base + "\n" + st.secret + "\n" + setting + "\n" + id))
	if _, ok := s.accountsSeen.Load(confirmed); ok {
		return ""
	}
	is, isnt := "is", "isn't"
	if !trust {
		is, isnt = isnt, is
	}
	accounts, err := reader.Accounts(ctx)
	if err != nil {
		log.Printf("lawpay accounts: %v", err)
		return "LawPay didn't confirm that the account under " + setting + " " + is + " a trust account."
	}
	a, found := findAccount(accounts, id)
	if !found {
		return "LawPay doesn't list the account under " + setting + " as one of the firm's."
	}
	if a.Trust != trust {
		return "LawPay says the account under " + setting + " " + isnt + " a trust account."
	}
	s.accountsSeen.Store(confirmed, true)
	return ""
}

// CheckLawPayRefund reads one built-in LawPay operating payment from LawPay and records
// money LawPay gave back that Togavsu doesn't show yet. Refunds are made in LawPay; this
// only brings them in. A trust deposit's refund belongs in the trust ledger instead.
func (s *Service) CheckLawPayRefund(ctx context.Context, p domain.Principal, id domain.ID) (Payment, error) {
	if !domain.FirmPerson(p) {
		return Payment{}, domain.Forbidden("your role can't refund a payment")
	}
	if err := viewerless(p); err != nil {
		return Payment{}, err
	}
	pay, err := s.Payment(ctx, p, id)
	if err != nil {
		return Payment{}, err
	}
	if err := s.allowPayment(ctx, p, domain.ActionWrite, pay); err != nil {
		return Payment{}, err
	}
	if pay.Source != BuiltinLawPay || pay.ReferenceNumber == "" {
		return Payment{}, domain.Conflict("only a payment charged through built-in LawPay can be checked in LawPay")
	}
	if pay.Destination != DestOperating {
		return Payment{}, domain.Conflict("Reverse a refunded trust deposit's entry in the trust ledger")
	}
	return s.readLawPayRefund(ctx, p, pay)
}

// NudgeRefunds reads from LawPay each operating charge a LawPay notice says was refunded or
// voided, and records what LawPay answers. The notice itself records nothing, and any other
// notice reads nothing.
func (s *Service) NudgeRefunds(ctx context.Context, raw []byte) {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return
	}
	data := object(body, "data")
	charges := map[string]bool{}
	for _, tx := range []map[string]any{body, data, object(body, "transaction"), object(body, "charge"), object(data, "transaction")} {
		if id, ok := tx["charge_id"].(string); ok {
			charges[id] = true
		}
		status, _ := tx["status"].(string)
		back, _ := tx["amount_refunded"].(float64)
		if id, ok := tx["id"].(string); ok && (strings.EqualFold(status, lawPayVoided) || positive(int64(back))) {
			charges[id] = true
		}
	}
	for id := range charges {
		pays, _, err := findOf[Payment](ctx, s.d.Store, kindPayment, Where{LawPayTransactionID: id})
		if err != nil {
			log.Printf("lawpay refund read: %v", err)
			return
		}
		for _, pay := range pays {
			// A No-Go refund Togavsu started records itself (RefundNoGoConsult).
			if pay.Source != BuiltinLawPay || pay.ReferenceNumber != id || pay.Destination != DestOperating || pay.Status != PayCompleted || pay.RefundStartedAt != nil {
				continue
			}
			if _, err := s.readLawPayRefund(ctx, domain.SystemPrincipal(), pay); err != nil {
				log.Printf("lawpay refund read for payment %s: %v", pay.ID, err)
			}
		}
	}
}

func object(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// readLawPayRefund asks LawPay what charge pay gave back and records the part Togavsu
// doesn't show, as a completed refund. A charge voided before it settled gave back all.
func (s *Service) readLawPayRefund(ctx context.Context, p domain.Principal, pay Payment) (Payment, error) {
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return Payment{}, err
	}
	tx, err := s.gateway(st).Transaction(ctx, pay.ReferenceNumber)
	if err != nil {
		log.Printf("lawpay transaction read for payment %s: %v", pay.ID, err)
		return Payment{}, domain.Conflict("LawPay didn't answer, so nothing changed. Try again in a few minutes.")
	}
	returned := domain.Cents(tx.RefundedCents)
	if tx.Status == lawPayVoided {
		returned = pay.AmountCents
	}
	if tx.ID != pay.ReferenceNumber || tx.AmountCents != int64(pay.AmountCents) || returned > pay.AmountCents {
		return Payment{}, domain.Conflict("LawPay's record of this charge doesn't match the payment. Compare them in the LawPay console.")
	}
	var out Payment
	err = s.write(ctx, p, func(t *txn) error {
		row, err := s.payment(t.ctx, pay.ID)
		if err != nil {
			return err
		}
		out = row
		missing := returned - row.RefundedCents
		if row.Status != PayCompleted || !positive(int64(missing)) {
			return nil
		}
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		refund := Refund{Meta: meta, PaymentID: row.ID, AmountCents: missing, Reason: LawPayRefundReason,
			ReferenceNumber: row.ReferenceNumber, Status: RefundCompleted, Source: BuiltinLawPay}
		if err := s.completeRefund(t, &row, &refund); err != nil {
			return err
		}
		out = row
		return s.saveRefund(t, row, refund)
	})
	return out, err
}

// saveRefund stores a new completed refund with its payment, the module-linkable copies of
// both, and their history.
func (s *Service) saveRefund(t *txn, pay Payment, row Refund) error {
	if err := t.put(kindPayment, pay.ID, pay); err != nil {
		return err
	}
	if err := t.put(kindRefund, row.ID, row); err != nil {
		return err
	}
	// SQL payment_refunds / payments columns are the module-linkable mirror (CORE-22/24).
	if err := s.syncCorePaymentRefund(t.ctx, pay); err != nil {
		return err
	}
	if err := s.upsertCoreRefund(t.ctx, row); err != nil {
		return err
	}
	if err := t.created("payment_refund", row.ID, RefundView(row), ""); err != nil {
		return err
	}
	if err := t.event(RefundEventCreated, "payment_refund", row.ID, pay.MatterID, "Refund "+money(row.AmountCents)+" created", false); err != nil {
		return err
	}
	if row.Status != RefundCompleted {
		return nil
	}
	return t.event(RefundEventCompleted, "payment_refund", row.ID, pay.MatterID, "Refund "+money(row.AmountCents)+" completed", false)
}
