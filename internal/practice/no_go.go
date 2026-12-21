package practice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// NoGoPayment is a prior No-Go attempt or the latest completed payment overall.
// TransactionID is set only for a new eligible LawPay operating consultation refund.
type NoGoPayment struct {
	ID                    domain.ID
	AmountCents           domain.Cents
	Method, TransactionID string
	SkipReason            string
	RefundOutcomeUnknown  bool
	RefundConfirmationID  string
	RefundedAt            *time.Time
	IsProBono             bool
}
type NoGoDeps struct {
	AuditRecords func(context.Context, domain.ID) ([]NoGoAuditRecord, error)
	CheckMail    func(context.Context) error
	Payment      func(context.Context, domain.ID) (*NoGoPayment, error)
	Refund       func(context.Context, NoGoPayment) (string, error)
	SendEmail    func(context.Context, string, string, string) error
	// LockPortal joins the practice transaction; false means no portal account exists.
	LockPortal func(context.Context, domain.ID) (bool, error)
	// SealAudit joins the same core transaction and validates before sealing.
	SealAudit func(context.Context, domain.Meta, NoGoAudit) error
}

func (s *Service) SetNoGo(d NoGoDeps) { s.noGo = &d }

type NoGoResult struct {
	Success        bool      `json:"success"`
	OutcomeUnknown bool      `json:"outcome_unknown,omitempty"`
	AuditRecordID  domain.ID `json:"audit_record_id,omitempty"`
	Errors         []string  `json:"errors"`
}

// NoGoAudit is the core conflict record, independent of the trust ledger seal.
type NoGoAudit struct {
	MatterID                  domain.ID    `json:"matter_id"`
	ContactID                 domain.ID    `json:"contact_id"`
	DecidedBy                 domain.ID    `json:"decided_by"`
	ClientName                string       `json:"client_name"`
	ClientEmail               string       `json:"client_email"`
	ConflictType              string       `json:"conflict_type"`
	ConflictReason            string       `json:"conflict_reason"`
	ConflictFlag              bool         `json:"conflict_flag"`
	SubmittedAt               time.Time    `json:"intake_submitted_at"`
	CheckRunAt                time.Time    `json:"check_run_at"`
	FlagSurfacedAt            time.Time    `json:"flag_surfaced_at"`
	DecisionAt                time.Time    `json:"no_go_decision_at"`
	RefundIssuedAt            *time.Time   `json:"refund_issued_at"`
	RefundConfirmationID      string       `json:"refund_confirmation_id"`
	RefundAmountCents         domain.Cents `json:"refund_amount_cents"`
	RefundError               string       `json:"refund_error"`
	EmailSentAt               time.Time    `json:"email_sent_at"`
	EmailDeliveryConfirmation string       `json:"email_delivery_confirmation"`
	DataPurgeAt               time.Time    `json:"data_purge_at"`
	AccountLockStatus         string       `json:"account_lock_outcome"`
	Advisories                []string     `json:"advisories"`
	AccountLockedAt           *time.Time   `json:"account_locked_at"`
	FieldsDeleted             []string     `json:"fields_deleted"`
	FieldsRetained            []string     `json:"fields_retained"`
}

type noGoRecipient struct {
	contact     domain.Contact
	email       string
	submittedAt time.Time
}

func (s *Service) executeNoGo(ctx context.Context, p domain.Principal, matter domain.ID, conflictType, reason string, recipient noGoRecipient, saveOutcome func(context.Context, NoGoResult) error) NoGoResult {
	result := NoGoResult{Errors: []string{}}
	contact, email := recipient.contact, recipient.email
	now := s.clock()
	record := NoGoAudit{MatterID: matter, ContactID: contact.ID, DecidedBy: actorID(p), ClientName: contact.FullName, ClientEmail: email, ConflictType: conflictType, ConflictReason: reason, ConflictFlag: true, SubmittedAt: recipient.submittedAt, CheckRunAt: recipient.submittedAt, FlagSurfacedAt: recipient.submittedAt, DecisionAt: now,
		FieldsDeleted: []string{"intake_dob", "opposing_party", "situation_brief", "intake_flags"}, FieldsRetained: []string{"full_name", "email", "phone", "conflict_flag", "audit_timestamps"}}
	if at, ok := s.db.EarliestConflictReview(matter); ok {
		record.CheckRunAt, record.FlagSurfacedAt = at, at
	}
	payment, err := s.noGo.Payment(ctx, matter)
	if err != nil {
		record.RefundError = err.Error()
	} else if payment == nil {
		record.RefundError = "No confirmed payment found for matter"
	} else if payment.RefundConfirmationID != "" && payment.RefundedAt != nil {
		record.RefundIssuedAt = payment.RefundedAt
		record.RefundConfirmationID = payment.RefundConfirmationID
		record.RefundAmountCents = payment.AmountCents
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
	note := "The firm will contact you about your consultation fee."
	if record.RefundIssuedAt != nil && record.RefundConfirmationID != "" {
		note = "Your consultation fee has been refunded in full."
	} else if payment != nil && payment.IsProBono {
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
	if err := s.noGo.SendEmail(ctx, email, firm+" — Important Notice", text); err != nil {
		result.Errors = append(result.Errors, "Email error: "+err.Error())
		addRefundOutcome(&result, record)
		return result
	}
	record.EmailSentAt = s.clock()
	record.EmailDeliveryConfirmation = "sent"
	// External refund and email have already happened. Failure of this unit rolls
	// back the purge, lock and audit together, as in lib/no-go.ts.
	ctx, done := s.unit(ctx)
	err = func() error {
		// Refund and delivery may have overlapped an ordinary matter edit.
		m, err := s.db.Matter(ctx, matter)
		if err != nil {
			return err
		}
		m.IntakeDOB, m.OpposingParty, m.SituationBrief = nil, nil, nil
		m.IntakeFlags = []string{}
		m.Status = StatusConflictNoGo
		m.IntakeConflictsResult = "no_go"
		m.UpdatedAt = s.clock()
		if err := s.db.UpdateMatter(ctx, m); err != nil {
			return err
		}
		if err := s.db.PurgeIntakeReplays(ctx, matter); err != nil {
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
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		if s.noGo.SealAudit == nil {
			return errors.New("conflict audit seal is unavailable")
		}
		if err := s.noGo.SealAudit(ctx, meta, record); err != nil {
			return err
		}
		result.AuditRecordID = meta.ID
		if err := s.record(ctx, p, []change{{MatterID: matter, Entity: "conflict_no_go", EntityID: meta.ID, Field: "audit_record_id", New: string(meta.ID), Kind: "create", AttorneyOnly: true, Action: "conflict.no_go", Summary: "Conflict No-Go intake purge and account lock"}}); err != nil {
			return err
		}
		if saveOutcome != nil {
			committed := result
			committed.Success = true
			return saveOutcome(ctx, committed)
		}
		return nil
	}()
	err = done(err)
	if audit.CommitOutcomeUnknown(err) && !result.AuditRecordID.IsZero() {
		if s.noGo.AuditRecords == nil {
			result.OutcomeUnknown = true
			result.Errors = append(result.Errors, "The sealed No-Go audit could not be verified.")
			addRefundOutcome(&result, record)
			return result
		}
		verifyCtx, cancel := context.WithTimeout(audit.Detach(context.WithoutCancel(ctx)), commitRecoveryTimeout())
		records, verifyErr := s.noGo.AuditRecords(verifyCtx, matter)
		cancel()
		if verifyErr != nil {
			result.OutcomeUnknown = true
			result.Errors = append(result.Errors, "Could not verify the sealed No-Go audit: "+verifyErr.Error())
			addRefundOutcome(&result, record)
			return result
		} else {
			for _, committed := range records {
				if committed.ID == result.AuditRecordID && committed.SealedAt != nil {
					result.Success = true
					result.Errors = append(result.Errors, "The commit response failed, but the sealed No-Go audit was confirmed.")
					return result
				}
			}
		}
	}
	if err != nil {
		result.AuditRecordID = ""
		result.Errors = append(result.Errors, "Transaction error: "+err.Error())
		addRefundOutcome(&result, record)
		return result
	}
	result.Success = true
	return result
}

// External effects survive a failed sequence. Staff need the refund receipt on
// the failed decision even though its conflict audit was rolled back.
func addRefundOutcome(result *NoGoResult, record NoGoAudit) {
	if record.RefundIssuedAt != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Refund issued: %s (%d cents); the refund stands", record.RefundConfirmationID, record.RefundAmountCents))
	}
}

// checkNoGo refuses to start before the decision or any external effect is recorded.
// prepareNoGo binds preflight and delivery to one committed recipient.
func (s *Service) prepareNoGo(ctx context.Context, matter domain.ID) (noGoRecipient, error) {
	store := s.db
	if durable, ok := store.(*Durable); ok {
		snapshot, err := durable.ReadCommittedContactSnapshot(ctx)
		if err != nil {
			return noGoRecipient{}, err
		}
		store = snapshot
	}
	row, err := store.Matter(ctx, matter)
	if err != nil {
		return noGoRecipient{}, err
	}
	var client domain.MatterParty
	for _, party := range store.Parties(matter, "") {
		if party.Role != "client" {
			continue
		}
		if client.ContactID.IsZero() || (party.Primary && !client.Primary) ||
			(party.Primary == client.Primary && party.ContactID < client.ContactID) {
			client = party
		}
	}
	if client.ContactID.IsZero() {
		return noGoRecipient{}, domain.Conflict("Client email for matter not found")
	}
	contact, err := store.Contact(ctx, client.ContactID)
	if err != nil {
		return noGoRecipient{}, err
	}
	var email domain.ContactEmail
	today := s.today(ctx)
	for _, candidate := range store.Emails(contact.ID) {
		if candidate.Email == "" || !effectiveOn(candidate.EffectiveFrom, candidate.EffectiveTo, today) {
			continue
		}
		if email.Email == "" || (candidate.Primary && !email.Primary) ||
			(candidate.Primary == email.Primary && candidate.ID < email.ID) {
			email = candidate
		}
	}
	if email.Email == "" {
		return noGoRecipient{}, domain.Conflict("Client email for matter not found")
	}
	if s.noGo.CheckMail != nil {
		if err := s.noGo.CheckMail(ctx); err != nil {
			return noGoRecipient{}, err
		}
	}
	return noGoRecipient{contact: contact, email: email.Email, submittedAt: row.CreatedAt}, nil
}

// NoGoAuditRecord includes the immutable seal and the only appendable field.
type NoGoAuditRecord struct {
	NoGoAudit
	ID            domain.ID          `json:"id"`
	SealedAt      *time.Time         `json:"sealed_at"`
	LoginAttempts []NoGoLoginAttempt `json:"login_attempts"`
}
type NoGoLoginAttempt struct {
	UserID  domain.ID `json:"user_id"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
}

// NoGoAudits applies the same matter access and attorney-only reason rule as conflict reads.
func (s *Service) NoGoAudits(ctx context.Context, p domain.Principal, matter domain.ID) ([]NoGoAuditRecord, error) {
	if err := s.gateMatterShared(ctx, p, matter, domain.ActionRead, false); err != nil {
		return nil, err
	}

	if s.noGo == nil || s.noGo.AuditRecords == nil {
		return nil, domain.Conflict("conflict audit storage unavailable")
	}
	rows, err := s.noGo.AuditRecords(ctx, matter)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if !p.HasRole(domain.RoleAttorney) {
			rows[i].ConflictReason = "[redacted]"
		}
	}
	return rows, nil
}
