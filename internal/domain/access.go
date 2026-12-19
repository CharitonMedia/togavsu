package domain

import (
	"context"
	"errors"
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
	// through files; people reach it through trust, which applies trust roles and walls.
	FileTrustRecord FileClass = "trust_record"
)

// Decision reasons are stable strings for API errors.
const (
	ReasonUnauthenticated = "unauthenticated"
	ReasonMatterWall      = "matter_wall"
	ReasonRole            = "role"
	ReasonAttorneyOnly    = "attorney_only"
	ReasonClientScope     = "client_scope"
	ReasonSystem          = "system"
)

// AccessInput is the pure policy input. The caller has already resolved the wall.
type AccessInput struct {
	Resource         Resource
	Action           Action
	MatterID         ID
	Walled           bool
	WallAllows       bool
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

// WallView is the matter-wall slice identity loads for one caller.
type WallView struct {
	Walled       bool
	Allows       bool
	ClientMatter bool
}

// PassesWalls reports a principal no matter wall keeps out: a signed-in user who holds
// the admin role. Patrick ruled on Dec 11, 2026: "An admin can't admin if they are walled
// out." Walls still hold for every other role, and a module's service principal (no user)
// stays outside every wall.
func PassesWalls(p Principal) bool {
	return !p.UserID.IsZero() && p.HasRole(RoleAdmin)
}

// Blocks reports whether this wall keeps p out: the matter is walled, p is not on the
// wall, and p is not an admin.
func (v WallView) Blocks(p Principal) bool {
	return v.Walled && !v.Allows && !PassesWalls(p)
}

// WallReader loads wall membership. Identity implements it.
type WallReader interface {
	View(ctx context.Context, p Principal, matterID ID) (WallView, error)
}

// ErrWallReader is returned when a matter-scoped check has no wall reader.
var ErrWallReader = errors.New("access: wall reader required")

// Policy checks roles and matter walls. It does not query SQL itself.
type Policy struct {
	Walls WallReader
}

// Authorize resolves the wall, then applies Decide.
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
		if p.Walls == nil {
			return Decision{}, ErrWallReader
		}
		view, err := p.Walls.View(ctx, pr, ref.MatterID)
		if err != nil {
			return Decision{}, err
		}
		in.Walled = view.Walled
		in.WallAllows = view.Allows
		in.ClientMatter = view.ClientMatter
	}
	return Decide(pr, in), nil
}

// Decide applies the role and wall rules. Walls are already resolved.
func Decide(p Principal, in AccessInput) Decision {
	if p.Source == SourceSystem {
		return Decision{Allow: true, Reason: ReasonSystem}
	}
	// A module service principal with roles (the books reader, CORE-02) has no user id
	// and sits outside every wall. Any other caller still needs a user.
	if len(p.Roles) == 0 {
		return Decision{Allow: false, Reason: ReasonUnauthenticated}
	}
	if p.UserID.IsZero() && !(p.Source == SourceService && p.ModuleID != "") {
		return Decision{Allow: false, Reason: ReasonUnauthenticated}
	}
	if in.MatterID != "" && in.Walled && !in.WallAllows && !PassesWalls(p) {
		return Decision{Allow: false, Reason: ReasonMatterWall}
	}
	if !roleAllows(p, in) {
		if clientDenied(p, in) {
			return Decision{Allow: false, Reason: ReasonClientScope}
		}
		return Decision{Allow: false, Reason: ReasonRole}
	}
	// Attorneys, staff and admins see the same case and client information, SSN, EIN,
	// conflict reasons and attorney-only files included. The flag keeps such a record
	// from clients, accountants and a module's own token; it never walls off the firm's
	// people. A module token with a staff role keeps the redacted read it always had.
	if attorneyOnly(in) && !FirmPerson(p) {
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

// FirmPerson reports whether p is a person at the firm, an attorney, staff member or
// admin, signed in or working through an agent or module on that person's behalf. Each
// sees the same case and client information. A module's own token, with no person
// behind it, is not one.
// ClientOnly reports whether p is a client and holds no firm role (admin,
// attorney, staff or accountant), so a client's own-record rules apply to it alone.
func ClientOnly(p Principal) bool {
	return p.HasRole(RoleClient) && !p.HasRole(RoleAdmin) && !p.HasRole(RoleAttorney) && !p.HasRole(RoleStaff) && !p.HasRole(RoleAccountant)
}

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
