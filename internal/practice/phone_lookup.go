package practice

import (
	"context"
	"sort"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PhoneMatch is one contact holding a looked-up phone number (CORE-43), with the open
// and on-hold matters the caller may read. It is the contract's PhoneLookupContact.
// HasHiddenMatters is set only for a module's own token (no user behind it): it is true
// when the contact is a party on at least one matter, of any status, that the module may
// not read (a wall or access), and says nothing else about that matter, so a texting module
// knows not to auto-file a text on the only matter it sees. A person, or a module acting
// for one, always gets false, because a staff user outside a wall must learn nothing
// about the walled matter, not even that one exists (PRD sections 2 and 9).
type PhoneMatch struct {
	ContactID        domain.ID          `json:"contact_id"`
	Name             string             `json:"name"`
	PhoneID          domain.ID          `json:"phone_id"`
	Matters          []PhoneMatchMatter `json:"matters"`
	HasHiddenMatters bool               `json:"has_hidden_matters"`
}

// PhoneMatchMatter is the contract's PhoneLookupMatter: an open or on-hold matter by its
// number and name.
type PhoneMatchMatter struct {
	ID     domain.ID `json:"id"`
	Number string    `json:"number"`
	Name   string    `json:"name"`
	Status string    `json:"status"`
}

// LookupPhone returns every contact whose current phone number, read as E.164, is e164,
// so a texting module can match a number without listing every contact (CORE-43). Each
// contact carries its open and on-hold matters that p may read; a walled matter p is
// outside of is left out. A contact whose only matters are walled for p still comes
// back, with its name and no matter, so a text from that number goes to triage rather
// than to a new contact (PRD CU3-04). For a module's own token, has_hidden_matters tells
// it that at least one matter it can't read has the contact as a party, with no id,
// count, name or status; for anyone else it is false.
// Nothing else about the contact is returned.
// ponytail: ceiling: one pass over the cached phone rows per lookup. Upgrade path: an
// indexed normalized-number column. Trigger: a lookup's p95 passes 100 ms.
func (s *Service) LookupPhone(ctx context.Context, p domain.Principal, e164 string) ([]PhoneMatch, error) {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionRead}); err != nil {
		return nil, err
	}
	if !domain.ValidLookupE164(e164) {
		return nil, domain.Invalid("e164", "Enter the number in E.164 form, a plus and the country code then the number, such as +15555550100.")
	}
	today := s.today(ctx)
	// Only a module's own token learns that hidden matters exist.
	flagHidden := p.ModuleID != "" && p.UserID.IsZero()
	seen := map[domain.ID]bool{}
	out := []PhoneMatch{}
	for _, phone := range s.db.Phones(domain.ID("")) {
		if seen[phone.ContactID] || (phone.EffectiveTo != "" && phone.EffectiveTo <= today) {
			continue
		}
		if n, ok := domain.NormalizePhone(phone.PhoneE164); !ok || n != e164 {
			continue
		}
		c, err := s.db.Contact(ctx, phone.ContactID)
		if err != nil {
			continue
		}
		seen[phone.ContactID] = true
		match := PhoneMatch{ContactID: c.ID, Name: contactName(c), PhoneID: phone.ID, Matters: []PhoneMatchMatter{}}
		for _, party := range s.db.Parties(domain.ID(""), c.ID) {
			m, err := s.db.Matter(ctx, party.MatterID)
			if err != nil {
				continue
			}
			if !s.visibleMatter(ctx, p, party.MatterID) {
				match.HasHiddenMatters = flagHidden
				continue
			}
			if m.Status != StatusOpen && m.Status != StatusOnHold {
				continue
			}
			match.Matters = append(match.Matters, PhoneMatchMatter{ID: m.ID, Number: m.Number, Name: m.Name, Status: m.Status})
		}
		sort.SliceStable(match.Matters, func(i, j int) bool { return match.Matters[i].Number > match.Matters[j].Number })
		out = append(out, match)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// contactName is the name a lookup shows for a contact.
func contactName(c domain.Contact) string {
	if c.FullName != "" {
		return c.FullName
	}
	if c.GivenName != "" && c.FamilyName != "" {
		return c.GivenName + " " + c.FamilyName
	}
	return c.GivenName + c.FamilyName
}
