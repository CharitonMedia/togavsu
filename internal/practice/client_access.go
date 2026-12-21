package practice

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ClientInvitationDetails binds invitation eligibility and contact details to one snapshot.
func (s *Service) ClientInvitationDetails(ctx context.Context, p domain.Principal, contact domain.ID, moduleGrant bool) (name, email string, err error) {
	local := *s
	if durable, ok := s.db.(*Durable); ok {
		snapshot, err := durable.ReadCommittedContactSnapshot(ctx)
		if err != nil {
			return "", "", err
		}
		local.db = snapshot
	}
	if moduleGrant {
		err = local.AssertModuleClientInvitation(ctx, p, contact)
	} else {
		err = local.AssertReadableClientParty(ctx, p, contact)
	}
	if err != nil {
		return "", "", err
	}
	name, err = local.ContactDisplayName(ctx, contact)
	if err != nil {
		return "", "", err
	}
	email, err = local.PrimaryContactEmail(ctx, contact)
	return name, email, err
}

// AssertReadableClientParty returns nil when contact is a client party on a matter
// the caller can read (CORE-14). Otherwise not_found.
func (s *Service) AssertReadableClientParty(ctx context.Context, p domain.Principal, contact domain.ID) error {
	if contact.IsZero() {
		return domain.NotFound("contact")
	}
	store, err := s.booksReadStore(ctx)
	if err != nil {
		return err
	}
	if _, err := store.Contact(ctx, contact); err != nil {
		return missing(err, "contact")
	}
	for _, party := range store.Parties(domain.ID(""), contact) {
		if party.Role != "client" {
			continue
		}
		if s.visibleMatter(ctx, p, party.MatterID) {
			return nil
		}
	}
	return domain.NotFound("contact")
}

// PrimaryContactEmail is the contact's current primary email, or empty.
func (s *Service) PrimaryContactEmail(ctx context.Context, contact domain.ID) (string, error) {
	store, err := s.booksReadStore(ctx)
	if err != nil {
		return "", err
	}
	if e := currentPrimaryEmailRow(store.Emails(contact), s.today(ctx)); e != nil {
		return e.Email, nil
	}
	return "", nil
}

// ContactDisplayName is the contact's full name for a new portal user.
func (s *Service) ContactDisplayName(ctx context.Context, contact domain.ID) (string, error) {
	store, err := s.booksReadStore(ctx)
	if err != nil {
		return "", err
	}
	row, err := store.Contact(ctx, contact)
	if err != nil {
		return "", missing(err, "contact")
	}
	if row.FullName != "" {
		return row.FullName, nil
	}
	name := strings.TrimSpace(row.GivenName + " " + row.FamilyName)
	if name != "" {
		return name, nil
	}
	return "Client", nil
}

// AssertModuleClientInvitation admits only contacts created by this module's
// verified public workflow. Service tokens still need that creation provenance.
func (s *Service) AssertModuleClientInvitation(ctx context.Context, p domain.Principal, contact domain.ID) error {
	approved := false
	for _, scope := range p.Scopes {
		if scope == "client_access:write" {
			approved = true
		}
	}
	if !approved {
		return &domain.APIError{Code: "scope_denied", Message: "client_access:write approval is required"}
	}
	row, err := s.db.Contact(ctx, contact)
	if err != nil {
		return missing(err, "contact")
	}
	if p.ModuleID == "" || !p.UserID.IsZero() || row.CreatedModuleID != p.ModuleID || row.CreatedWorkflowID == "" ||
		(p.PublicWorkflowID != "" && row.CreatedWorkflowID != p.PublicWorkflowID) {
		return domain.NotFound("contact")
	}
	return s.readableContact(ctx, p, contact)
}
