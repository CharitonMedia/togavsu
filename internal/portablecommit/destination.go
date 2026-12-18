package portablecommit

import (
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type emailFact struct {
	label, email, from, to string
	primary                bool
}

type phoneFact struct {
	label, phone, from, to string
	primary                bool
}

type addressFact struct {
	label, line1, line2, city, region, postal, country, from, to string
	primary                                                      bool
}

func sameDestination(got domain.Contact, emails []domain.ContactEmail, phones []domain.ContactPhone, addresses []domain.ContactAddress, tags []domain.ContactTag, want projection, createdBy domain.ID) bool {
	if got.CreatedBy != createdBy || got.CreatedModuleID != "" || got.CreatedWorkflowID != "" {
		return false
	}
	if got.Kind != want.Kind || got.FullName != want.FullName || got.GivenName != want.GivenName || got.MiddleName != want.MiddleName || got.FamilyName != want.FamilyName {
		return false
	}
	if got.PreferredName != want.PreferredName || got.Prefix != want.Prefix || got.Suffix != want.Suffix || got.AlsoKnownAs != want.AlsoKnownAs {
		return false
	}
	if got.DateOfBirth != want.DateOfBirth || got.DateOfDeath != want.DateOfDeath || got.EntityType != want.EntityType {
		return false
	}
	if got.FormationState != want.FormationState || got.FormationDate != want.FormationDate || got.Archived != want.Archived || got.Source != want.Source {
		return false
	}
	if got.SSNEINCiphertext != want.SSN {
		return false
	}
	if !sameEmails(emails, want.Emails) || !samePhones(phones, want.Phones) || !sameAddresses(addresses, want.Addresses) || !sameTags(tags, want.Tags) {
		return false
	}
	return true
}

func sameEmails(got []domain.ContactEmail, want []email) bool {
	left := make([]emailFact, len(got))
	for i, row := range got {
		left[i] = emailFact{row.Label, row.Email, row.EffectiveFrom, row.EffectiveTo, row.Primary}
	}
	right := make([]emailFact, len(want))
	for i, row := range want {
		right[i] = emailFact{text(row.Label), row.Email, text(row.EffectiveFrom), text(row.EffectiveTo), flag(row.Primary)}
	}
	sortFacts := func(rows []emailFact) {
		slices.SortFunc(rows, func(a, b emailFact) int {
			return strings.Compare(emailKey(a), emailKey(b))
		})
	}
	sortFacts(left)
	sortFacts(right)
	return slices.Equal(left, right)
}

func samePhones(got []domain.ContactPhone, want []phone) bool {
	left := make([]phoneFact, len(got))
	for i, row := range got {
		left[i] = phoneFact{row.Label, row.PhoneE164, row.EffectiveFrom, row.EffectiveTo, row.Primary}
	}
	right := make([]phoneFact, len(want))
	for i, row := range want {
		right[i] = phoneFact{text(row.Label), row.PhoneE164, text(row.EffectiveFrom), text(row.EffectiveTo), flag(row.Primary)}
	}
	sortFacts := func(rows []phoneFact) {
		slices.SortFunc(rows, func(a, b phoneFact) int {
			return strings.Compare(phoneKey(a), phoneKey(b))
		})
	}
	sortFacts(left)
	sortFacts(right)
	return slices.Equal(left, right)
}

func sameAddresses(got []domain.ContactAddress, want []addr) bool {
	left := make([]addressFact, len(got))
	for i, row := range got {
		left[i] = addressFact{row.Label, row.Line1, row.Line2, row.City, row.Region, row.PostalCode, row.Country, row.EffectiveFrom, row.EffectiveTo, row.Primary}
	}
	right := make([]addressFact, len(want))
	for i, row := range want {
		right[i] = addressFact{text(row.Label), text(row.Line1), text(row.Line2), text(row.City), text(row.Region), text(row.PostalCode), text(row.Country), text(row.EffectiveFrom), text(row.EffectiveTo), flag(row.Primary)}
	}
	sortFacts := func(rows []addressFact) {
		slices.SortFunc(rows, func(a, b addressFact) int {
			return strings.Compare(addressKey(a), addressKey(b))
		})
	}
	sortFacts(left)
	sortFacts(right)
	return slices.Equal(left, right)
}

func emailKey(row emailFact) string {
	return strings.Join([]string{row.email, row.label, row.from, row.to, yesNo(row.primary)}, "\x00")
}

func phoneKey(row phoneFact) string {
	return strings.Join([]string{row.phone, row.label, row.from, row.to, yesNo(row.primary)}, "\x00")
}

func addressKey(row addressFact) string {
	return strings.Join([]string{row.line1, row.line2, row.city, row.region, row.postal, row.country, row.label, row.from, row.to, yesNo(row.primary)}, "\x00")
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func sameTags(got []domain.ContactTag, want []tag) bool {
	left := make([]string, len(got))
	for i, row := range got {
		left[i] = row.Tag
	}
	right := make([]string, len(want))
	for i, row := range want {
		right[i] = row.Tag
	}
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}
