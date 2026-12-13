package dashboard

import (
	"strings"
	"testing"
)

// TestWidgetsAndNavUseTheManifestModuleID: dashboard widgets and sidebar entries refuse a
// module id the manifest pattern refuses, such as a 64-character id.
func TestWidgetsAndNavUseTheManifestModuleID(t *testing.T) {
	long := "a" + strings.Repeat("b", 63)
	w := []ManifestWidget{{ID: "hours", Title: "Hours", Target: "/hours", W: 2, H: 2}}
	if err := ValidateManifestWidgets(long, w); err == nil {
		t.Fatal("a 64-character module id passed the widget check")
	}
	if err := ValidateManifestWidgets("matter-clock", w); err != nil {
		t.Fatalf("matter-clock widgets: %v", err)
	}
	// The id check runs before the service touches its nav state.
	s := &Service{}
	entry := []ModuleNavEntry{{ID: "hours", Section: SectionActivity, Label: "Hours", Path: "/modules/x/tabs/hours"}}
	if err := s.AddModuleNav(long, entry, nil); err == nil {
		t.Fatal("a 64-character module id passed the sidebar check")
	}
}
