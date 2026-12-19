package portabledocumentapproval

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

// UserDirectory reads one user. The identity user store implements it.
type UserDirectory interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

// DestinationAuthorizer checks the current permission to add a file at a
// matter and folder. An implementation must apply matter walls and must not
// store a file or a byte.
type DestinationAuthorizer interface {
	AuthorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID domain.ID) error
}

func administrator(principal domain.Principal) bool {
	return !principal.UserID.IsZero() && principal.ModuleID == "" && principal.PublicWorkflowID == "" && !principal.MustChangePassword && principal.HasRole(domain.RoleAdmin) &&
		(principal.Source == domain.SourceUI || principal.Source == domain.SourceAPIToken)
}

// CommitScope is the bearer scope a commit needs. Adding a file through the
// file routes needs files:write, and committing an approved original adds one.
const CommitScope = "files:write"

// RequireCommitScope refuses a bearer caller whose token does not hold
// files:write, as identity.Caller.RequireScopes does for the file routes. A
// signed-in session is authorized by role and passes. It reads nothing, so it
// can run before any staged data is read and inside the file transaction. A
// refusal is ErrUnavailable, the same response as any other unauthorized
// caller.
func RequireCommitScope(principal domain.Principal) error {
	switch principal.Source {
	case domain.SourceAPIToken, domain.SourceModule, domain.SourceService:
	default:
		return nil
	}
	for _, scope := range principal.Scopes {
		if scope == CommitScope {
			return nil
		}
	}
	return ErrUnavailable
}

// Committer is one commit request's authorization. It is decided once, in
// the request's preflight, and carried through that request's revalidation,
// file write, replay, and result. It has two parts: the caller (a current
// trusted administrator with a live credential and, for a bearer token,
// files:write) and, as soon as the stored approval names them, the approved
// destination and the original approver (a current trusted administrator
// with permission, including matter walls, to add a file there). Nothing
// later in the same request reads either person's user row, role, account
// state, session, token, or scopes again to decide whether the request may
// continue, whether the caller and the approver are the same person or not.
// A new request authorizes again from scratch, so a revocation, sign-out,
// expiry, deactivation, or role change of either person refuses every
// request that starts after it.
//
// What is written is not part of this decision. The approval revision and
// evidence, the approval operation and its publication audit, the staged
// original, the destination folder's placement, and the file service's own
// matter-wall rule for the write are still checked throughout the request.
//
// The zero value authorizes nothing. Only AuthorizeCaller,
// AuthorizeCallerDestination, and AuthorizeApprover produce one that does.
type Committer struct {
	principal   domain.Principal
	authorized  bool
	destination bool
	matterID    string
	folderID    string
	approver    domain.ID
}

// Principal is the caller as it authenticated at the start of this request.
// It attributes the request's audit rows and file writes.
func (c Committer) Principal() domain.Principal { return c.principal }

// ApprovedBy reports whether approver is the original approver whose
// authority this request decided in its preflight. It reads nothing.
func (c Committer) ApprovedBy(approver domain.ID) bool {
	return c.authorized && c.destination && !c.approver.IsZero() && c.approver == approver
}

// AuthorizeCaller decides, once at the start of a commit request, whether
// principal is a current trusted administrator of this installation who may
// commit: a bearer token must also hold files:write. It does not read an
// upload, an approval, or a revision. A refusal is ErrUnavailable. The
// caller's credential (session or token row) is checked by the commit service
// alongside this, before any staged data is read.
func (s *Service) AuthorizeCaller(ctx context.Context, principal domain.Principal) (Committer, error) {
	if s == nil {
		return Committer{}, ErrUnavailable
	}
	if err := s.authorizeCommitter(ctx, principal); err != nil {
		return Committer{}, err
	}
	return Committer{principal: principal, authorized: true}, nil
}

// AuthorizeCallerDestination adds to the preflight decision the caller's
// permission, including matter walls, to add a file at the approved matter
// and folder. The commit service calls it as soon as the stored approval
// names that destination, before the staged archive or evidence is read. The
// returned Committer is bound to that destination; revalidation refuses it
// for any other.
func (s *Service) AuthorizeCallerDestination(ctx context.Context, c Committer, matterID, folderID string) (Committer, error) {
	if err := ctx.Err(); err != nil {
		return Committer{}, err
	}
	if s == nil || !c.authorized {
		return Committer{}, ErrUnavailable
	}
	if err := s.authorizeDestination(ctx, c.principal, matterID, folderID); err != nil {
		return Committer{}, err
	}
	c.destination, c.matterID, c.folderID = true, matterID, folderID
	return c, nil
}

// AuthorizeApprover completes the preflight decision with the original
// approver named by the stored approval: a current trusted administrator of
// this installation (installation, active, not required to change password,
// admin role, stored user row) with permission, including matter walls, to
// add a file at the destination c is bound to. It is read once, here, whether
// the approver is the caller or someone else; nothing later in the request
// reads the approver's user row or role again. A refusal is stale: the
// approval no longer stands as approved for a request that starts now.
func (s *Service) AuthorizeApprover(ctx context.Context, c Committer, approver domain.ID) (Committer, error) {
	if err := ctx.Err(); err != nil {
		return Committer{}, err
	}
	if s == nil || !c.authorized || !c.destination || s.installID == "" {
		return Committer{}, ErrUnavailable
	}
	if approver.IsZero() {
		return Committer{}, ErrStale
	}
	if err := s.authorizeStored(ctx, approver); err != nil {
		return Committer{}, ErrStale
	}
	stored, err := s.storedPrincipal(ctx, approver)
	if err != nil {
		return Committer{}, ErrStale
	}
	if err := s.authorizeDestination(ctx, stored, c.matterID, c.folderID); err != nil {
		return Committer{}, ErrStale
	}
	c.approver = approver
	return c, nil
}

// covers reports whether c was authorized in this request's preflight for
// exactly this destination and this original approver.
func (c Committer) covers(matterID, folderID string, approver domain.ID) bool {
	return c.ApprovedBy(approver) && c.matterID == matterID && c.folderID == folderID
}

// authorizeCommitter is authorizeActor for a step that writes a file or
// returns one already written: the scope is checked first, before any read.
// A commit request runs it once, through AuthorizeCaller; the standalone
// Revalidate runs it for its own call.
func (s *Service) authorizeCommitter(ctx context.Context, principal domain.Principal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := RequireCommitScope(principal); err != nil {
		return err
	}
	return s.authorizeActor(ctx, principal)
}

func (s *Service) authorizeActor(ctx context.Context, principal domain.Principal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !administrator(principal) || s.installID == "" {
		return ErrUnavailable
	}
	return s.authorizeStored(ctx, principal.UserID)
}

func (s *Service) authorizeStored(ctx context.Context, id domain.ID) error {
	if err := s.gate.Allows(ctx, domain.Principal{UserID: id}, s.installID); err != nil {
		return ErrUnavailable
	}
	if _, err := s.storedPrincipal(ctx, id); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) storedPrincipal(ctx context.Context, id domain.ID) (domain.Principal, error) {
	user, err := s.users.Get(ctx, id)
	if err != nil || !user.Active || user.MustChangePassword || user.ID != id {
		return domain.Principal{}, ErrUnavailable
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return domain.Principal{}, ErrUnavailable
	}
	return domain.Principal{UserID: user.ID, Roles: roles, Source: domain.SourceUI}, nil
}

func installGate(users UserDirectory, installID string) (portablesource.FirmGate, error) {
	return portablesource.NewInstallGate(users, installID)
}

func destinationErr(err error) error {
	if err == nil {
		return nil
	}
	var api *domain.APIError
	if !errors.As(err, &api) {
		return ErrUnavailable
	}
	switch api.Code {
	case domain.CodeNotFound, domain.CodeForbidden:
		return Denial{Reason: ReasonUnauthorized}
	case domain.CodeValidation:
		return Denial{Reason: ReasonRejected}
	default:
		return ErrUnavailable
	}
}
