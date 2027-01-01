package core

import (
	"slices"
	"strings"
	"testing"
)

// The owner's ruling of January 1, 2027: Togavsu vouches for no AI company. The setup page
// gives each one's own claims with a link, in an order that favors none.
func TestSetupVouchesForNoAICompany(t *testing.T) {
	rows := aiPrivacy()
	if !slices.IsSortedFunc(rows, func(a, b aiPrivacyRow) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) }) {
		t.Error("the companies aren't in the order of the alphabet")
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.Policy, "https://") || r.Training == "" || r.Kept == "" || r.Agreement == "" {
			t.Errorf("%+v is missing something", r)
		}
	}
}
