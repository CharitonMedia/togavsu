package practice

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// BooksMatter is the CORE-02 getBooksMatter projection.
type BooksMatter struct {
	ID                        domain.ID `json:"id"`
	Number                    string    `json:"number"`
	Name                      string    `json:"name"`
	Status                    string    `json:"status"`
	ClientContactID           any       `json:"client_contact_id"`
	ResponsibleAttorneyUserID any       `json:"responsible_attorney_user_id"`
}

// BooksContact is the CORE-02 getBooksContact projection.
type BooksContact struct {
	ID               domain.ID            `json:"id"`
	Kind             string               `json:"kind"`
	DisplayName      string               `json:"display_name"`
	GivenName        string               `json:"given_name"`
	FamilyName       string               `json:"family_name"`
	OrganizationName string               `json:"organization_name"`
	Email            string               `json:"email"`
	Phone            string               `json:"phone"`
	BillingAddress   *BooksBillingAddress `json:"billing_address"`
	Archived         bool                 `json:"archived"`
}

// BooksBillingAddress is the contact's primary current mailing address.
type BooksBillingAddress struct {
	Line1      string `json:"line1"`
	Line2      string `json:"line2"`
	City       string `json:"city"`
	Region     string `json:"region"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

// BooksMatter returns a matter for the books reader. Every matter is readable to it;
// the accountant role alone does not grant ResMatter, so no matter gate runs here.
func (s *Service) BooksMatter(ctx context.Context, p domain.Principal, id domain.ID) (BooksMatter, error) {
	if id.IsZero() {
		return BooksMatter{}, domain.NotFound("matter")
	}
	store, err := s.booksReadStore(ctx)
	if err != nil {
		return BooksMatter{}, err
	}
	row, err := store.Matter(ctx, id)
	if err != nil {
		return BooksMatter{}, missing(err, "matter")
	}
	var client any
	for _, party := range store.Parties(id, domain.ID("")) {
		if party.Role == "client" && party.Primary {
			client = string(party.ContactID)
			break
		}
	}
	if client == nil {
		for _, party := range store.Parties(id, domain.ID("")) {
			if party.Role == "client" {
				client = string(party.ContactID)
				break
			}
		}
	}
	var attorney any
	if !row.ResponsibleAttorneyID.IsZero() {
		attorney = string(row.ResponsibleAttorneyID)
	}
	return BooksMatter{
		ID: row.ID, Number: row.Number, Name: row.Name, Status: row.Status,
		ClientContactID: client, ResponsibleAttorneyUserID: attorney,
	}, nil
}

// IsClientContact reports a contact that is a client party on at least one matter
// (CORE-02 getBooksContact).
func (s *Service) IsClientContact(ctx context.Context, contact domain.ID) (bool, error) {
	if contact.IsZero() {
		return false, nil
	}
	if store, ok := s.db.(*Durable); ok {
		client, err := store.isCommittedClientContact(ctx, contact)
		return client, missing(err, "contact")
	}
	if _, err := s.db.Contact(ctx, contact); err != nil {
		return false, missing(err, "contact")
	}
	for _, party := range s.db.Parties(domain.ID(""), contact) {
		if party.Role == "client" {
			return true, nil
		}
	}
	return false, nil
}

// BooksContact returns the billing fields of a contact for the books reader. The caller
// must already have checked readability (CORE-02).
func (s *Service) BooksContact(ctx context.Context, id domain.ID) (BooksContact, error) {
	store, err := s.booksReadStore(ctx)
	if err != nil {
		return BooksContact{}, err
	}
	return s.projectBooksContact(ctx, store, id)
}

// BooksContactAndClientStatus binds the client-party check to the displayed fields.
func (s *Service) BooksContactAndClientStatus(ctx context.Context, id domain.ID) (BooksContact, bool, error) {
	store := s.db
	if durable, ok := store.(*Durable); ok {
		snapshot, err := durable.ReadCommittedContactSnapshot(ctx)
		if err != nil {
			return BooksContact{}, false, err
		}
		store = snapshot
	}
	out, err := s.projectBooksContact(ctx, store, id)
	if err != nil {
		return BooksContact{}, false, err
	}
	for _, party := range store.Parties("", id) {
		if party.Role == "client" {
			return out, true, nil
		}
	}
	return out, false, nil
}

func (s *Service) projectBooksContact(ctx context.Context, store Store, id domain.ID) (BooksContact, error) {
	row, err := store.Contact(ctx, id)
	if err != nil {
		return BooksContact{}, missing(err, "contact")
	}
	today := s.today(ctx)
	out := BooksContact{
		ID: row.ID, Kind: row.Kind, GivenName: row.GivenName, FamilyName: row.FamilyName,
		Archived: row.Archived,
	}
	if row.Kind == KindOrganization {
		out.OrganizationName = row.FullName
	}
	out.DisplayName = row.FullName
	if out.DisplayName == "" {
		out.DisplayName = strings.TrimSpace(row.GivenName + " " + row.FamilyName)
	}
	if e := currentPrimaryEmailRow(store.Emails(id), today); e != nil {
		out.Email = e.Email
	}
	if ph := currentPrimaryPhoneRow(store.Phones(id), today); ph != nil {
		out.Phone = ph.PhoneE164
	}
	if addr := currentPrimaryAddressRow(store.Addresses(id), today); addr != nil {
		out.BillingAddress = &BooksBillingAddress{
			Line1: addr.Line1, Line2: addr.Line2, City: addr.City,
			Region: addr.Region, PostalCode: addr.PostalCode, Country: addr.Country,
		}
	}
	return out, nil
}

func (s *Service) booksReadStore(ctx context.Context) (Store, error) {
	if store, ok := s.db.(*Durable); ok {
		return store.CommittedContactSnapshot(ctx)
	}
	return s.db, nil
}
