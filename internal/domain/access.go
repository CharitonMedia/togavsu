package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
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

// storedID matches one whole id.
var storedID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// storedRefs lists the record ids a stored request, answer or path refers to. Only typed
// references count: in JSON, a string under a key named id, *_id or *_ids, or a path
// segment of a string under a link key (link, url, href, path, or one ending in _link,
// _url or _path). A string that is itself JSON, such as a processor receipt kept as
// text, is read the same way. Anything that isn't JSON is read as a path. An id that
// only shows up inside free text, such as a note, is not a reference.
func storedRefs(raw []byte) []ID {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var refs []ID
	var v any
	if json.Unmarshal(raw, &v) == nil {
		collectRefs(v, "", &refs, 0)
		return refs
	}
	return pathRefs(string(raw))
}

func collectRefs(v any, key string, refs *[]ID, depth int) {
	if depth > 32 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			collectRefs(child, strings.ToLower(k), refs, depth+1)
		}
	case []any:
		for _, child := range x {
			collectRefs(child, key, refs, depth+1)
		}
	case string:
		switch {
		case idKey(key) && storedID.MatchString(x):
			*refs = append(*refs, ID(strings.ToLower(x)))
		case linkKey(key):
			*refs = append(*refs, pathRefs(x)...)
		default:
			s := strings.TrimSpace(x)
			if len(s) > 1 && (s[0] == '{' || s[0] == '[') {
				var inner any
				if json.Unmarshal([]byte(s), &inner) == nil {
					collectRefs(inner, key, refs, depth+1)
				}
			}
		}
	}
}

func idKey(key string) bool {
	return key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_ids")
}

func linkKey(key string) bool {
	switch key {
	case "link", "url", "href", "path":
		return true
	}
	return strings.HasSuffix(key, "_link") || strings.HasSuffix(key, "_url") || strings.HasSuffix(key, "_path")
}

// pathRefs lists the path segments of s that are whole ids.
func pathRefs(s string) []ID {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	var refs []ID
	for _, seg := range strings.Split(s, "/") {
		if storedID.MatchString(seg) {
			refs = append(refs, ID(strings.ToLower(seg)))
		}
	}
	return refs
}

// RecordMatters is a WallReader that also names the matters a stored record sits on
// when the record isn't a matter, such as the matters a contact is a party to.
type RecordMatters interface {
	RecordMatters(ctx context.Context, id ID) ([]ID, error)
}

// ReplayBlocked reports whether a stored answer, an Idempotency-Key replay or a kept
// page, must not be shown to pr again. Every id the stored request or answer refers to
// (storedRefs; an id inside free text such as a note is not a reference) is read as a matter through the wall reader and Decide, the rule every matter read
// applies. When the wall reader is also a RecordMatters, an id that sits on matters
// (a contact on its matters) is kept back unless pr can read at least one of them, as
// a contact read is. When Decide refuses pr one of them for its wall, the whole answer
// is kept back, so someone walled out after the first request never gets that answer
// again. An admin passes every wall (PassesWalls), so an admin's replay is shown. An
// id on no matter has no wall and passes; only the wall is judged here, since the
// first request already passed every other check.
func (p Policy) ReplayBlocked(ctx context.Context, pr Principal, stored ...[]byte) (bool, error) {
	if pr.Source == SourceSystem || PassesWalls(pr) {
		return false, nil
	}
	if p.Walls == nil {
		for _, raw := range stored {
			if len(storedRefs(raw)) > 0 {
				return false, ErrWallReader
			}
		}
		return false, nil
	}
	records, _ := p.Walls.(RecordMatters)
	seen := map[ID]bool{}
	for _, raw := range stored {
		for _, id := range storedRefs(raw) {
			if seen[id] {
				continue
			}
			seen[id] = true
			walled, err := p.wallBlocks(ctx, pr, id)
			if err != nil || walled {
				return walled, err
			}
			if records == nil {
				continue
			}
			matters, err := records.RecordMatters(ctx, id)
			if err != nil {
				return false, err
			}
			readable := len(matters) == 0
			for _, matter := range matters {
				walled, err := p.wallBlocks(ctx, pr, matter)
				if err != nil {
					return false, err
				}
				if !walled {
					readable = true
					break
				}
			}
			if !readable {
				return true, nil
			}
		}
	}
	return false, nil
}

// wallBlocks reports whether Decide refuses pr a read of matter for its wall.
func (p Policy) wallBlocks(ctx context.Context, pr Principal, matter ID) (bool, error) {
	view, err := p.Walls.View(ctx, pr, matter)
	if err != nil {
		return false, err
	}
	in := AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, Walled: view.Walled, WallAllows: view.Allows, ClientMatter: view.ClientMatter}
	d := Decide(pr, in)
	return !d.Allow && d.Reason == ReasonMatterWall, nil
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
	if attorneyOnly(in) && !p.HasRole(RoleAttorney) && (!p.HasRole(RoleAdmin) || in.Resource == ResConflictReason) {
		// An attorney-only file is hidden. A client-only principal does not get redacted field access,
		// but another role that already grants the read keeps that redacted access.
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

// redactedFieldRead reports whether a non-attorney role grants a redacted read.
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
		if roleAllowsOne(role, in) {
			return true
		}
	}
	return false
}

func roleAllowsOne(role Role, in AccessInput) bool {
	switch role {
	case RoleAdmin:
		return true
	case RoleAttorney:
		if in.Resource == ResSettings && in.Action != ActionRead {
			return false
		}
		if in.Resource == ResUser && in.Action != ActionRead {
			return false
		}
		return true
	case RoleStaff:
		switch in.Action {
		case ActionTrustWithdraw, ActionConflictDecide, ActionApproveInvoice:
			return false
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
