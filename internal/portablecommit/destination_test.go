package portablecommit

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestChildFactsMatchReorderedMultisets(t *testing.T) {
	emails := []domain.ContactEmail{
		{Label: "work", Email: "synthetic@example.test", EffectiveFrom: "2026-01-02", Primary: true},
		{Label: "work", Email: "synthetic@example.test", EffectiveFrom: "2026-01-02", Primary: true},
		{Label: "home", Email: "other@example.test", EffectiveTo: "2026-02-01"},
	}
	wantEmails := []email{
		{Label: textPtr("home"), Email: "other@example.test", EffectiveTo: textPtr("2026-02-01")},
		{Label: textPtr("work"), Email: "synthetic@example.test", EffectiveFrom: textPtr("2026-01-02"), Primary: flagPtr(true)},
		{Label: textPtr("work"), Email: "synthetic@example.test", EffectiveFrom: textPtr("2026-01-02"), Primary: flagPtr(true)},
	}
	if !sameEmails(emails, wantEmails) {
		t.Fatal("reordered duplicate emails did not match")
	}
	if sameEmails(emails[:1], wantEmails) {
		t.Fatal("a shorter email multiset matched")
	}

	phones := []domain.ContactPhone{
		{Label: "mobile", PhoneE164: "+16605550100", EffectiveTo: "2026-03-01"},
		{Label: "desk", PhoneE164: "+16605550100", EffectiveFrom: "2026-01-02", Primary: true},
	}
	wantPhones := []phone{
		{Label: textPtr("desk"), PhoneE164: "+16605550100", EffectiveFrom: textPtr("2026-01-02"), Primary: flagPtr(true)},
		{Label: textPtr("mobile"), PhoneE164: "+16605550100", EffectiveTo: textPtr("2026-03-01")},
	}
	if !samePhones(phones, wantPhones) {
		t.Fatal("reordered phones that share a number did not match")
	}
	wantPhones[0].EffectiveTo = textPtr("2026-04-01")
	if samePhones(phones, wantPhones) {
		t.Fatal("a different phone end date matched")
	}

	addresses := []domain.ContactAddress{
		{Label: "office", Line1: "1 Synthetic Way", Line2: "Suite A", City: "Kirksville", Region: "MO", PostalCode: "63501", Country: "US", EffectiveFrom: "2026-01-02", Primary: true},
		{Label: "mail", Line1: "1 Synthetic Way", Line2: "Suite B", City: "Kirksville", Region: "MO", PostalCode: "63501", Country: "US", EffectiveTo: "2026-05-01"},
	}
	wantAddresses := []addr{
		{Label: textPtr("mail"), Line1: textPtr("1 Synthetic Way"), Line2: textPtr("Suite B"), City: textPtr("Kirksville"), Region: textPtr("MO"), PostalCode: textPtr("63501"), Country: textPtr("US"), EffectiveTo: textPtr("2026-05-01")},
		{Label: textPtr("office"), Line1: textPtr("1 Synthetic Way"), Line2: textPtr("Suite A"), City: textPtr("Kirksville"), Region: textPtr("MO"), PostalCode: textPtr("63501"), Country: textPtr("US"), EffectiveFrom: textPtr("2026-01-02"), Primary: flagPtr(true)},
	}
	if !sameAddresses(addresses, wantAddresses) {
		t.Fatal("reordered addresses that share a street did not match")
	}
	wantAddresses[0].Line2 = textPtr("Suite C")
	if sameAddresses(addresses, wantAddresses) {
		t.Fatal("a different suite matched")
	}
}

func textPtr(value string) *string { return &value }

func flagPtr(value bool) *bool { return &value }
