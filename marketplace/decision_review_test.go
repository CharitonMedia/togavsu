package marketplace

import (
	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
	"os"
	"strings"
	"testing"
)

func TestMarketplaceSafetyDecisionAndPRD(t *testing.T) {
	for path, phrases := range map[string][]string{
		"../docs/decisions/2026-12-06-marketplace-safety.md": {
			"Decision owner: Patrick Nolan, product owner.",
			`"I don't want to get into reviewing and having to authorize"`,
			`"Let's build 1-5."`, `"$20 for the fee."`, "supersedes the Nov 17, 2026",
		},
		"../togavsu-core-prd.md": {
			"The operator does not review, test or vouch for modules.",
			"No person reviews submissions.", "Passing the scan is not a warranty.",
			"An automated malware scan is not a review or a warranty.",
			"automatically pulls that module.", "it rescans the version after the scanner's next malware database update.",
			"If the rescan clears it, the module is restored", "If the same malware comes back", "the author is banned automatically",
			"one-time $20 registration fee", "declared network access", "account lockout",
			"Malware scanning (firm files)",
		},
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range phrases {
			if !strings.Contains(string(raw), phrase) {
				t.Errorf("%s missing %q", path, phrase)
			}
		}
	}
}

func TestSafetyNoticeMatchesPRD(t *testing.T) {
	raw, err := os.ReadFile("../togavsu-core-prd.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shared.Notice, "An automated malware scan is not a review or a warranty.") {
		t.Fatal("listing notice omits scan disclaimer")
	}
	if !strings.Contains(string(raw), `"`+shared.Notice+`"`) {
		t.Fatal("listing notice differs from the approved PRD")
	}
}
