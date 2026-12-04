package practice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// NoGoPayment is the latest completed payment overall. TransactionID is set only
// when it is a LawPay operating consultation eligible for the No-Go refund.
type NoGoPayment struct {
	ID                    domain.ID
	AmountCents           domain.Cents
	Method, TransactionID string
	SkipReason            string
	IsProBono             bool
}
type NoGoDeps struct {
	Payment   func(context.Context, domain.ID) (*NoGoPayment, error)
	Refund    func(context.Context, NoGoPayment) (string, error)
	SendEmail func(context.Context, string, string, string) error
	// LockPortal joins the practice transaction; false means no portal account exists.
	LockPortal func(context.Context, domain.ID) (bool, error)
}

func (s *Service) SetNoGo(d NoGoDeps) { s.noGo = &d }

type NoGoResult struct {
	Success       bool      `json:"success"`
	AuditRecordID domain.ID `json:"audit_record_id,omitempty"`
	Errors        []string  `json:"errors"`
}

// NoGoAudit is sealed by the existing append-only audit ledger in the same
// transaction as the intake purge and portal lock.
type NoGoAudit struct {
	MatterID, ContactID, DecidedBy                        domain.ID
	ClientName, ClientEmail, ConflictType, ConflictReason string
	SubmittedAt, CheckRunAt, FlagSurfacedAt, DecisionAt   time.Time
	RefundIssuedAt                                        *time.Time
	RefundConfirmationID                                  string
	RefundAmountCents                                     domain.Cents
	RefundError                                           string
	EmailSentAt, DataPurgeAt                              time.Time
	AccountLockStatus                                     string
	Advisories                                            []string
	AccountLockedAt                                       *time.Time
	FieldsDeleted, FieldsRetained                         []string
}

func (s *Service) executeNoGo(ctx context.Context, p domain.Principal, matter domain.ID, conflictType, reason string) NoGoResult {
	result := NoGoResult{Errors: []string{}}
	m, err := s.db.Matter(ctx, matter)
	if err != nil {
		result.Errors = append(result.Errors, err.Error())
		return result
	}
	var contact domain.Contact
	for _, party := range s.db.Parties(matter, "") {
		if party.Role == "client" {
			contact, err = s.db.Contact(ctx, party.ContactID)
			break
		}
	}
	email := ""
	for _, v := range s.db.Emails(contact.ID) {
		if v.EffectiveTo == "" {
			email = v.Email
			if v.Primary {
				break
			}
		}
	}
	if contact.ID.IsZero() || email == "" {
		result.Errors = append(result.Errors, "Client email for matter not found")
		return result
	}
	now := s.clock()
	record := NoGoAudit{MatterID: matter, ContactID: contact.ID, DecidedBy: actorID(p), ClientName: contact.FullName, ClientEmail: email, ConflictType: conflictType, ConflictReason: reason, SubmittedAt: m.CreatedAt, CheckRunAt: m.CreatedAt, FlagSurfacedAt: m.CreatedAt, DecisionAt: now,
		FieldsDeleted: []string{"intake_dob", "opposing_party", "situation_brief", "intake_flags"}, FieldsRetained: []string{"full_name", "email", "phone", "conflict_flag", "audit_timestamps"}}
	for _, run := range s.db.Runs(matter) {
		if record.CheckRunAt == m.CreatedAt || run.CreatedAt.Before(record.CheckRunAt) {
			record.CheckRunAt = run.CreatedAt
			record.FlagSurfacedAt = run.CreatedAt
		}
	}
	payment, err := s.noGo.Payment(ctx, matter)
	if err != nil {
		record.RefundError = err.Error()
	} else if payment == nil {
		record.RefundError = "No confirmed payment found for matter"
	} else if payment.SkipReason != "" {
		record.RefundError = payment.SkipReason
	} else if payment.IsProBono || payment.Method != "card" || payment.TransactionID == "" {
		record.RefundError = "Latest completed payment is not an eligible LawPay operating card consultation (method: " + payment.Method + "); not refunded"
	} else {
		id, e := s.noGo.Refund(ctx, *payment)
		if id != "" {
			at := s.clock()
			record.RefundIssuedAt = &at
			record.RefundConfirmationID = id
			record.RefundAmountCents = payment.AmountCents
		}
		if e != nil {
			record.RefundError = "Refund failed: " + e.Error()
		}
	}
	if record.RefundError != "" {
		result.Errors = append(result.Errors, record.RefundError)
	}
	note := "Your consultation fee has been refunded in full."
	if payment != nil && payment.IsProBono {
		note = "As this was a pro bono matter, no refund is applicable."
	}
	firm := s.setting(ctx, "firm.name", "")
	representation := "in this matter"
	if conflictType == "client_level" {
		representation = ""
	}
	text := fmt.Sprintf("We have determined that a conflict exists that prevents %s from representing you%s. %s We are unable to provide further information or explanation. — %s", firm, func() string {
		if representation != "" {
			return " " + representation
		}
		return ""
	}(), note, firm)
	if err = s.noGo.SendEmail(ctx, email, firm+" — Important Notice", text); err != nil {
		result.Errors = append(result.Errors, "Email error: "+err.Error())
		return result
	}
	record.EmailSentAt = s.clock()
	// External refund and email have already happened. Failure of this unit rolls
	// back the purge, lock and audit together, as in lib/no-go.ts.
	ctx, done := s.unit(ctx)
	err = func() error {
		for _, value := range s.db.Values(matter) {
			for _, key := range record.FieldsDeleted {
				if value.Key != key {
					continue
				}
				value.Value = ""
				if key == "intake_flags" {
					value.Value = "[]"
				}
				if err := s.db.PutValue(ctx, value); err != nil {
					return err
				}
			}
		}
		m.Stage = "conflict_no_go"
		m.UpdatedAt = s.clock()
		if err := s.db.UpdateMatter(ctx, m); err != nil {
			return err
		}
		record.DataPurgeAt = s.clock()
		if s.noGo.LockPortal == nil {
			return errors.New("portal lock is unavailable")
		}
		locked, err := s.noGo.LockPortal(ctx, contact.ID)
		if err != nil {
			return err
		}
		if locked {
			at := s.clock()
			record.AccountLockedAt = &at
			record.AccountLockStatus = "locked"
		} else {
			record.AccountLockStatus = "not locked"
			result.Errors = append(result.Errors, "Client portal account not found; not locked")
		}
		record.Advisories = append([]string{}, result.Errors...)
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		result.AuditRecordID = meta.ID
		return s.record(ctx, p, []change{{MatterID: matter, Entity: "conflict_no_go", EntityID: meta.ID, Field: "sealed_record", New: string(raw), Kind: "create", AttorneyOnly: true, Action: "conflict.no_go", Summary: "Conflict No-Go intake purge and portal lock"}})
	}()
	err = done(err)
	if err != nil {
		result.AuditRecordID = ""
		result.Errors = append(result.Errors, "Transaction error: "+err.Error())
		return result
	}
	result.Success = true
	return result
}
