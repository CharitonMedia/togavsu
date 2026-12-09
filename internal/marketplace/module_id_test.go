package marketplace

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestModuleIDFollowsTheManifestPattern: the marketplace takes the same module ids as the
// manifest (domain.ModuleIDPattern), not the old 64-character form.
func TestModuleIDFollowsTheManifestPattern(t *testing.T) {
	for id, want := range map[string]bool{
		"matter-clock":                true,
		"ab":                          true,
		"a" + strings.Repeat("b", 41): true,
		"a" + strings.Repeat("b", 42): false,
		"a" + strings.Repeat("b", 63): false,
		"1clock":                      false,
		"x":                           false,
		"clock-":                      false,
	} {
		if got := ValidModuleID(id); got != want || domain.ValidModuleID(id) != want {
			t.Errorf("%q: marketplace %v, domain %v, want %v", id, got, domain.ValidModuleID(id), want)
		}
	}
}
