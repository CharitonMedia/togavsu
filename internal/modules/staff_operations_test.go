package modules_test

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A manifest lists under staff_operations the operations it may call for a signed-in
// staff member only by naming them. A name that is no operationId, or one listed twice,
// is refused.
func TestManifestStaffOperations(t *testing.T) {
	m, err := modules.ParseManifest([]byte(layoutBase + "staff_operations:\n  - adoptIntakeWorkflow\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.AllowsStaffOperation("adoptIntakeWorkflow") || m.AllowsStaffOperation("createContact") {
		t.Fatalf("staff_operations read as %v", m.StaffOperations)
	}
	if none, err := modules.ParseManifest([]byte(layoutBase)); err != nil || none.AllowsStaffOperation("adoptIntakeWorkflow") {
		t.Fatalf("a manifest that lists nothing allows the operation: %v", err)
	}
	for name, list := range map[string]string{
		"not an operationId": "  - \"adopt intake\"\n",
		"listed twice":       "  - adoptIntakeWorkflow\n  - adoptIntakeWorkflow\n",
	} {
		if _, err := modules.ParseManifest([]byte(layoutBase + "staff_operations:\n" + list)); err == nil {
			t.Errorf("%s: the manifest was accepted", name)
		}
	}
}
