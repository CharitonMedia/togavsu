package practice

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// AddParty links a contact to a matter. The matter shows an unchecked-conflicts badge until a check includes the party.
func (s *Service) AddParty(ctx context.Context, p domain.Principal, matter domain.ID, in PartyInput) (_ domain.MatterParty, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, matter, domain.ActionWrite); err != nil {
		return domain.MatterParty{}, err
	}
	if err := s.readableContact(ctx, p, in.ContactID); err != nil {
		return domain.MatterParty{}, err
	}
	roles := s.listSetting(ctx, "practice.party_roles", domain.DefaultPartyRoles())
	if !containsString(roles, in.Role) {
		return domain.MatterParty{}, domain.Invalid("role", "unknown party role")
	}
	if in.Primary {
		if err := s.demotePrimary(ctx, p, matter, in.Role, domain.ID("")); err != nil {
			return domain.MatterParty{}, err
		}
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.MatterParty{}, err
	}
	row := domain.MatterParty{
		Meta: meta, MatterID: matter, ContactID: in.ContactID, Role: in.Role, Primary: in.Primary,
		RoleAttributes: in.RoleAttributes, ServiceAddress: in.ServiceAddress, Notes: in.Notes,
	}
	if err := s.db.InsertParty(ctx, row); err != nil {
		return domain.MatterParty{}, err
	}
	contact, _ := s.db.Contact(ctx, in.ContactID)
	if err := s.record(ctx, p, []change{{
		MatterID: matter, Entity: "matter_party", EntityID: row.ID, Field: "role", New: in.Role, Kind: "create",
		Action: "matter.party_added", Summary: "Added " + contact.FullName + " as " + in.Role,
	}}); err != nil {
		return domain.MatterParty{}, err
	}
	return row, nil
}

// UpdateParty edits a party. Taking someone out of the client role is refused for the
// same money reasons as RemoveParty: trust pays out only to a client link, and an unpaid
// invoice needs a client to owe it.
func (s *Service) UpdateParty(ctx context.Context, p domain.Principal, id domain.ID, in PartyInput) (row domain.MatterParty, err error) {
	if in.Role == partyClient {
		return s.updateParty(ctx, p, id, in)
	}
	err = s.withoutMoney(ctx, func() error {
		row, err = s.updateParty(ctx, p, id, in)
		return err
	})
	return row, err
}

func (s *Service) updateParty(ctx context.Context, p domain.Principal, id domain.ID, in PartyInput) (_ domain.MatterParty, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	prev, err := s.db.Party(ctx, id)
	if err != nil {
		return domain.MatterParty{}, missing(err, "party")
	}
	if err := s.gateMatter(ctx, p, prev.MatterID, domain.ActionWrite); err != nil {
		return domain.MatterParty{}, err
	}
	roles := s.listSetting(ctx, "practice.party_roles", domain.DefaultPartyRoles())
	if !containsString(roles, in.Role) {
		return domain.MatterParty{}, domain.Invalid("role", "unknown party role")
	}
	if prev.Role == partyClient && in.Role != partyClient {
		holds, err := s.removalHolds(ctx, prev)
		if err != nil {
			return domain.MatterParty{}, err
		}
		if len(holds) > 0 {
			return domain.MatterParty{}, domain.Conflict(s.partyName(ctx, prev) + " can't stop being a client on this matter because of " + strings.Join(holds, "; ") + ". Settle that first.")
		}
	}
	next := prev
	next.Role = in.Role
	next.Primary = in.Primary
	next.RoleAttributes = in.RoleAttributes
	next.ServiceAddress = in.ServiceAddress
	next.Notes = in.Notes
	next.UpdatedAt = s.clock()
	if next.Primary {
		if err := s.demotePrimary(ctx, p, next.MatterID, next.Role, next.ID); err != nil {
			return domain.MatterParty{}, err
		}
	}
	if err := s.db.UpdateParty(ctx, next); err != nil {
		return domain.MatterParty{}, err
	}
	if err := s.record(ctx, p, partyChanges(prev, next)); err != nil {
		return domain.MatterParty{}, err
	}
	return next, nil
}

// SetPartyHolds connects trust and billing: fn names each reason money keeps contact on
// matter, such as a trust balance. Until it is set, no money is checked. hold runs a func
// while no money can be saved, by taking the locks trust and billing save under, so a
// party can't leave between fn's answer and the change. It runs before the practice
// store's lock is taken, the order trust and billing take the locks in.
func (s *Service) SetPartyHolds(fn func(ctx context.Context, matter, contact domain.ID) ([]string, error), hold func(ctx context.Context, fn func() error) error) {
	s.partyHolds, s.holdMoney = fn, hold
}

// withoutMoney runs fn while no money can be saved (SetPartyHolds).
func (s *Service) withoutMoney(ctx context.Context, fn func() error) error {
	if s.holdMoney == nil {
		return fn()
	}
	return s.holdMoney(ctx, fn)
}

// RemoveParty takes a party off its matter. The contact stays, and so do conflict checks
// already run. It is refused while money on the matter depends on the party. The check and
// the removal happen while no money can be saved (withoutMoney).
func (s *Service) RemoveParty(ctx context.Context, p domain.Principal, id domain.ID, reason string) error {
	return s.withoutMoney(ctx, func() error { return s.removeParty(ctx, p, id, reason) })
}

func (s *Service) removeParty(ctx context.Context, p domain.Principal, id domain.ID, reason string) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, err := s.db.Party(ctx, id)
	if err != nil {
		return missing(err, "party")
	}
	if err := s.gateMatter(ctx, p, row.MatterID, domain.ActionWrite); err != nil {
		return err
	}
	name := s.partyName(ctx, row)
	holds, err := s.removalHolds(ctx, row)
	if err != nil {
		return err
	}
	if len(holds) > 0 {
		return domain.Conflict(name + " can't be taken off this matter because of " + strings.Join(holds, "; ") + ". Settle that first.")
	}
	if err := s.db.DeleteParty(ctx, id); err != nil {
		return missing(err, "party")
	}
	reason = strings.TrimSpace(reason)
	return s.record(ctx, p, []change{
		{MatterID: row.MatterID, Entity: "matter_party", EntityID: id, Field: "role", Old: row.Role, Reason: reason, Kind: "delete",
			Action: "matter.party_removed", Summary: "Removed " + name + " as " + row.Role},
		{MatterID: row.MatterID, Entity: "matter_party", EntityID: id, Field: "contact_id", Old: string(row.ContactID), Reason: reason,
			Kind: "delete", SkipEvent: true},
	})
}

// partyName is how a refusal or the history names the party's contact.
func (s *Service) partyName(ctx context.Context, row domain.MatterParty) string {
	if contact, err := s.db.Contact(ctx, row.ContactID); err == nil && contact.FullName != "" {
		return contact.FullName
	}
	return "This person"
}

// removalHolds names each reason row can't be removed, or can't leave the client role. Billing and trust find a person by
// their party link, and trust only by a client link, so another link that does the same
// job lifts the money reasons.
func (s *Service) removalHolds(ctx context.Context, row domain.MatterParty) ([]string, error) {
	linked, otherClient := false, false
	for _, party := range s.db.Parties(row.MatterID, domain.ID("")) {
		if party.ID == row.ID {
			continue
		}
		otherClient = otherClient || party.Role == partyClient
		linked = linked || party.ContactID == row.ContactID && (party.Role == partyClient || row.Role != partyClient)
	}
	var holds []string
	if !linked && s.partyHolds != nil {
		found, err := s.partyHolds(ctx, row.MatterID, row.ContactID)
		if err != nil {
			return nil, err
		}
		holds = found
	}
	if row.Role == partyClient && !otherClient {
		for _, invoice := range s.db.Invoices() {
			if invoice.MatterID == row.MatterID && invoice.Status != "void" && invoice.Status != "paid" && invoice.BalanceDueCents > domain.Cents(none) {
				holds = append(holds, "an unpaid invoice on this matter, which has no other client")
				break
			}
		}
	}
	return holds, nil
}

func (s *Service) demotePrimary(ctx context.Context, p domain.Principal, matter domain.ID, role string, keep domain.ID) error {
	for _, existing := range s.db.Parties(matter, domain.ID("")) {
		if existing.ID == keep || existing.Role != role || !existing.Primary {
			continue
		}
		existing.Primary = false
		existing.UpdatedAt = s.clock()
		if err := s.db.UpdateParty(ctx, existing); err != nil {
			return err
		}
		if err := s.record(ctx, p, []change{{
			MatterID: matter, Entity: "matter_party", EntityID: existing.ID, Field: "primary",
			Old: "true", New: "false", Kind: "update", SkipEvent: true,
		}}); err != nil {
			return err
		}
	}
	return nil
}

func partyChanges(prev, next domain.MatterParty) []change {
	type pair struct{ field, old, neu string }
	rows := []pair{
		{"role", prev.Role, next.Role},
		{"primary", boolText(prev.Primary), boolText(next.Primary)},
		{"role_attributes", prev.RoleAttributes, next.RoleAttributes},
		{"service_address", prev.ServiceAddress, next.ServiceAddress},
		{"notes", prev.Notes, next.Notes},
	}
	var out []change
	first := true
	for _, row := range rows {
		if row.old == row.neu {
			continue
		}
		ch := change{
			MatterID: next.MatterID, Entity: "matter_party", EntityID: next.ID,
			Field: row.field, Old: row.old, New: row.neu, Kind: "update",
		}
		if first {
			ch.Action = "matter.party_updated"
			ch.Summary = "Updated a party"
			first = false
		} else {
			ch.SkipEvent = true
		}
		out = append(out, ch)
	}
	return out
}

func (s *Service) unchecked(matter domain.ID) bool {
	for _, party := range s.db.Parties(matter, domain.ID("")) {
		checked, ok := s.db.Checked(party.ID)
		if !ok || checked.Before(party.UpdatedAt) {
			return true
		}
	}
	return false
}

// CreateArea stores a practice area. Admin only.
func (s *Service) CreateArea(ctx context.Context, p domain.Principal, name, matterTypes string, stages []string) (_ domain.PracticeArea, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSettings, Action: domain.ActionWrite}); err != nil {
		return domain.PracticeArea{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.PracticeArea{}, domain.Invalid("name", "name is required")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.PracticeArea{}, err
	}
	raw, err := marshalStrings(stages)
	if err != nil {
		return domain.PracticeArea{}, err
	}
	row := domain.PracticeArea{Meta: meta, Name: name, MatterTypes: matterTypes, Stages: raw, Active: true}
	if err := s.db.InsertArea(ctx, row); err != nil {
		return domain.PracticeArea{}, err
	}
	if err := s.record(ctx, p, []change{{
		Entity: "practice_area", EntityID: row.ID, Field: "name", New: row.Name, Kind: "create",
		Action: "practice_area.created", Summary: "Added practice area " + row.Name,
	}}); err != nil {
		return domain.PracticeArea{}, err
	}
	return row, nil
}

// EnsureArea stores a practice area unless one with the same trimmed name already
// exists under Unicode case folding. The UI form uses this so concurrent submits
// share one row. Admin only.
func (s *Service) EnsureArea(ctx context.Context, p domain.Principal, name, matterTypes string, stages []string) (_ domain.PracticeArea, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSettings, Action: domain.ActionWrite}); err != nil {
		return domain.PracticeArea{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.PracticeArea{}, domain.Invalid("name", "name is required")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.PracticeArea{}, err
	}
	raw, err := marshalStrings(stages)
	if err != nil {
		return domain.PracticeArea{}, err
	}
	row := domain.PracticeArea{Meta: meta, Name: name, MatterTypes: matterTypes, Stages: raw, Active: true}
	stored, created, err := s.db.InsertAreaIfAbsent(ctx, row)
	if err != nil {
		return domain.PracticeArea{}, err
	}
	if !created {
		return stored, nil
	}
	if err := s.record(ctx, p, []change{{
		Entity: "practice_area", EntityID: stored.ID, Field: "name", New: stored.Name, Kind: "create",
		Action: "practice_area.created", Summary: "Added practice area " + stored.Name,
	}}); err != nil {
		return domain.PracticeArea{}, err
	}
	return stored, nil
}

// CreateCounty stores a county.
func (s *Service) CreateCounty(ctx context.Context, p domain.Principal, name, state string) (_ domain.County, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSettings, Action: domain.ActionWrite}); err != nil {
		return domain.County{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.County{}, err
	}
	row := domain.County{Meta: meta, Name: strings.TrimSpace(name), State: strings.TrimSpace(state)}
	if row.Name == "" || row.State == "" {
		return domain.County{}, domain.Invalid("name", "name and state are required")
	}
	if err := s.db.InsertCounty(ctx, row); err != nil {
		return domain.County{}, err
	}
	if err := s.record(ctx, p, []change{{
		Entity: "county", EntityID: row.ID, Field: "name", New: row.Name, Kind: "create",
		Action: "county.created", Summary: "Added county " + row.Name,
	}}); err != nil {
		return domain.County{}, err
	}
	return row, nil
}

// CreateReferral stores a referral source.
func (s *Service) CreateReferral(ctx context.Context, p domain.Principal, name, kind string, contact domain.ID) (_ domain.ReferralSource, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSettings, Action: domain.ActionWrite}); err != nil {
		return domain.ReferralSource{}, err
	}
	switch kind {
	case "person", "organization", "advertising", "web", "other":
	default:
		return domain.ReferralSource{}, domain.Invalid("kind", "unknown referral kind")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ReferralSource{}, err
	}
	row := domain.ReferralSource{Meta: meta, Name: strings.TrimSpace(name), Kind: kind, ContactID: contact, Active: true}
	if row.Name == "" {
		return domain.ReferralSource{}, domain.Invalid("name", "name is required")
	}
	if err := s.db.InsertReferral(ctx, row); err != nil {
		return domain.ReferralSource{}, err
	}
	if err := s.record(ctx, p, []change{{
		Entity: "referral_source", EntityID: row.ID, Field: "name", New: row.Name, Kind: "create",
		Action: "referral_source.created", Summary: "Added referral source " + row.Name,
	}}); err != nil {
		return domain.ReferralSource{}, err
	}
	return row, nil
}
