package domain

import (
	"context"
	"errors"
	"strings"
)

// Action is the operation a service asks the policy to allow.
type Action string

const (
	ActionRead           Action = "read"
	ActionWrite          Action = "write"
	ActionTrustWithdraw  Action = "trust_withdraw"
	ActionTrustDeposit   Action = "trust_deposit"
	ActionConflictDecide Action = "conflict_decide"
	ActionApproveInvoice Action = "approve_invoice"
)

// Resource is the kind of record being checked.
type Resource string

const (
	ResMatter           Resource = "matter"
	ResContact          Resource = "contact"
	ResNote             Resource = "note"
	ResFile             Resource = "file"
	ResInvoice          Resource = "invoice"
	ResPayment          Resource = "payment"
	ResTrust            Resource = "trust"
	ResConflictReason   Resource = "conflict_reason"
	ResSensitiveContact Resource = "sensitive_contact"
	ResBillingReport    Resource = "billing_report"
	ResSettings         Resource = "settings"
	ResUser             Resource = "user"
	ResCalendar         Resource = "calendar"
	ResTime             Resource = "time"
	ResExpense          Resource = "expense"
)

// FileClass distinguishes files an accountant may read from the rest.
type FileClass string

const (
	FileGeneral    FileClass = "general"
	FileReceipt    FileClass = "receipt"
	FileInvoicePDF FileClass = "invoice_pdf"
	// FileTrustRecord is a trust record the trust service saves, such as a signed
	// reconciliation report (PRD batch 3 section 7.8). Only the system reads or writes it
	// through files; people reach it through trust, which applies trust roles.
	FileTrustRecord FileClass = "trust_record"
)

// Decision reasons are stable strings for API errors.
const (
	ReasonUnauthenticated = "unauthenticated"
	ReasonRole            = "role"
	ReasonAttorneyOnly    = "attorney_only"
	ReasonClientScope     = "client_scope"
	ReasonSystem          = "system"
)

// AccessInput is the pure policy input. The caller has already resolved client scope.
type AccessInput struct {
	Resource         Resource
	Action           Action
	MatterID         ID
	AttorneyOnly     bool
	FileClass        FileClass
	ClientMatter     bool
	SharedWithClient bool
}

// Decision is the policy answer. Redact means the record may be returned with attorney-only values removed.
type Decision struct {
	Allow  bool
	Redact bool
	Reason string
}

// ResourceRef is what a service passes to Policy.Authorize.
type ResourceRef struct {
	Resource         Resource
	Action           Action
	ID               ID
	MatterID         ID
	AttorneyOnly     bool
	FileClass        FileClass
	SharedWithClient bool
}

// MatterView is what identity loads for one caller on one matter. Every signed-in
// staff, attorney and admin user reaches every matter (decision of Dec 19, 2026).
// ClientMatter reports a client user who is a client party on the
// matter inside the client access window.
type MatterView struct {
	ClientMatter bool
}

// MatterReader loads a caller's view of one matter. Identity implements it.
type MatterReader interface {
	View(ctx context.Context, p Principal, matterID ID) (MatterView, error)
}

// ErrMatterReader is returned when a matter-scoped check has no matter reader.
var ErrMatterReader = errors.New("access: matter reader required")

// Policy checks roles and client scope. It does not query SQL itself.
type Policy struct {
	Matters MatterReader
}

// Authorize resolves client scope, then applies Decide.
func (p Policy) Authorize(ctx context.Context, pr Principal, ref ResourceRef) (Decision, error) {
	in := AccessInput{
		Resource:         ref.Resource,
		Action:           ref.Action,
		MatterID:         ref.MatterID,
		AttorneyOnly:     ref.AttorneyOnly,
		FileClass:        ref.FileClass,
		SharedWithClient: ref.SharedWithClient,
	}
	if ref.MatterID != "" {
		if p.Matters == nil {
			return Decision{}, ErrMatterReader
		}
		view, err := p.Matters.View(ctx, pr, ref.MatterID)
		if err != nil {
			return Decision{}, err
		}
		in.ClientMatter = view.ClientMatter
	}
	return Decide(pr, in), nil
}

// Decide applies the role and client-scope rules. Client scope is already resolved.
func Decide(p Principal, in AccessInput) Decision {
	if p.Source == SourceSystem {
		return Decision{Allow: true, Reason: ReasonSystem}
	}
	// A module service principal with roles (the books reader, CORE-02) has no user id.
	// Any other caller still needs a user.
	if len(p.Roles) == 0 {
		return Decision{Allow: false, Reason: ReasonUnauthenticated}
	}
	if p.UserID.IsZero() && !(p.Source == SourceService && p.ModuleID != "") {
		return Decision{Allow: false, Reason: ReasonUnauthenticated}
	}
	if !roleAllows(p, in) {
		if clientDenied(p, in) {
			return Decision{Allow: false, Reason: ReasonClientScope}
		}
		return Decision{Allow: false, Reason: ReasonRole}
	}
	// Attorneys, staff and admins see the same case and client information, SSN, EIN,
	// conflict reasons and attorney-only files included. The flag keeps such a record
	// from accountants and a module's own token; it never walls off the firm's people. A
	// client reads a file by SharedWithClient alone. A module token with a staff role
	// keeps the redacted read it always had.
	if attorneyOnly(in) && !FirmPerson(p) && !clientReadsFile(p, in) {
		if in.Resource == ResFile || in.Action != ActionRead || !redactedFieldRead(p) {
			return Decision{Allow: false, Reason: ReasonAttorneyOnly}
		}
		return Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}
	}
	return Decision{Allow: true}
}

func attorneyOnly(in AccessInput) bool {
	return in.AttorneyOnly || in.Resource == ResConflictReason || in.Resource == ResSensitiveContact
}

// clientReadsFile reports whether p reads this file as its client: the file is shared, on
// the client's own matter or contact, and a client user is signed in.
func clientReadsFile(p Principal, in AccessInput) bool {
	return in.Resource == ResFile && !p.UserID.IsZero() && p.HasRole(RoleClient) && roleAllowsOne(RoleClient, in)
}

// FirmPerson reports whether p is a person at the firm, an attorney, staff member or
// admin, signed in or working through an agent or module on that person's behalf. Each
// sees the same case and client information. A module's own token, with no person
// behind it, is not one.
func FirmPerson(p Principal) bool {
	if p.UserID.IsZero() {
		return false
	}
	return p.HasRole(RoleAttorney) || p.HasRole(RoleStaff) || p.HasRole(RoleAdmin)
}

// redactedFieldRead reports whether a role other than attorney grants a redacted read.
// RoleClient does not, and it does not cancel a role that does.
func redactedFieldRead(p Principal) bool {
	for _, role := range p.Roles {
		if role == RoleStaff || role == RoleAdmin {
			return true
		}
	}
	return false
}

func clientDenied(p Principal, in AccessInput) bool {
	if !p.HasRole(RoleClient) || p.HasRole(RoleAdmin) || p.HasRole(RoleAttorney) || p.HasRole(RoleStaff) {
		return false
	}
	if in.Action != ActionRead {
		return false
	}
	if in.Resource == ResTrust {
		return !in.ClientMatter
	}
	return !in.ClientMatter || !in.SharedWithClient
}

func roleAllows(p Principal, in AccessInput) bool {
	for _, role := range p.Roles {
		if role == RoleStaff && p.UserID.IsZero() {
			// A module's service token that core gives the staff role keeps the narrow
			// reach it always had; no person stands behind it.
			if moduleStaffAllows(in) {
				return true
			}
			continue
		}
		if roleAllowsOne(role, in) {
			return true
		}
	}
	return false
}

// moduleStaffAllows is what a module's service token with the staff role may do:
// read and write case records and post trust deposits, never trust withdrawals,
// conflict decisions, invoice approval, settings or users.
func moduleStaffAllows(in AccessInput) bool {
	switch in.Action {
	case ActionRead, ActionWrite, ActionTrustDeposit:
	default:
		return false
	}
	if in.Resource == ResTrust && in.Action == ActionWrite {
		return false
	}
	if in.Resource == ResSettings || in.Resource == ResUser || in.Resource == ResBillingReport {
		return in.Action == ActionRead
	}
	return true
}

func roleAllowsOne(role Role, in AccessInput) bool {
	switch role {
	case RoleAdmin:
		return true
	case RoleAttorney, RoleStaff:
		// Staff do everything an attorney does: case work, billing, trust, conflict
		// decisions and approvals. Changing settings, users, access and roles stays
		// with admins. A firm narrows staff only through its admin page settings.
		if in.Resource == ResSettings && in.Action != ActionRead {
			return false
		}
		if in.Resource == ResUser && in.Action != ActionRead {
			return false
		}
		return true
	case RoleAccountant:
		if in.Action != ActionRead {
			return false
		}
		switch in.Resource {
		case ResInvoice, ResPayment, ResTrust, ResBillingReport:
			return true
		case ResFile:
			return in.FileClass == FileReceipt || in.FileClass == FileInvoicePDF
		default:
			return false
		}
	case RoleClient:
		if in.Action != ActionRead || !in.ClientMatter {
			return false
		}
		switch in.Resource {
		case ResSettings, ResUser, ResBillingReport, ResConflictReason, ResSensitiveContact:
			return false
		case ResTrust:
			// CORE-12: a client reads own trust on a readable matter; SharedWithClient is not used.
			return true
		default:
			return in.SharedWithClient
		}
	default:
		return false
	}
}

// FileSharedSummary starts the summary of the timeline row written when a file is shared
// with the client, and FileAddedSummary the row of a new file.
const (
	FileSharedSummary = "Shared "
	FileAddedSummary  = "Added "
)

// ClientSeesFileEvent reports whether a client may see a timeline row about a file shared
// with them. They see that it was shared or added. The files service's other rows, about
// versions, names, statuses, downloads and the trash, are the firm's, as the file's
// history is. A row another service or a module writes keeps its own client-visible mark.
func ClientSeesFileEvent(action, summary string) bool {
	switch action {
	case "file.updated":
		return strings.HasPrefix(summary, FileSharedSummary)
	case "file.version_created":
		return strings.HasPrefix(summary, FileAddedSummary)
	case "file.created":
		return true
	}
	return !strings.HasPrefix(action, "file.")
}
