package dashboard

import "testing"

// Every admin tab sits in exactly one sidebar group, in the five headed groups; a tab
// no group names lands in System.
func TestAdminTabGroups(t *testing.T) {
	groups := adminTabGroups()
	want := []string{"Firm", "Practice", "Documents", "Look and screens", "System"}
	if len(groups) != len(want) {
		t.Fatalf("got %d groups, want %d", len(groups), len(want))
	}
	seen := map[string]string{}
	for i, g := range groups {
		if g.Label != want[i] {
			t.Errorf("group %d is %q, want %q", i, g.Label, want[i])
		}
		for _, tab := range g.Tabs {
			if prev, dup := seen[tab.ID]; dup {
				t.Errorf("tab %s is in %s and %s", tab.ID, prev, g.Label)
			}
			seen[tab.ID] = g.Label
		}
	}
	for _, id := range AdminTabIDs() {
		if seen[id] == "" {
			t.Errorf("tab %s is in no group", id)
		}
	}
	if seen["firm_profile"] != "Firm" || seen["time_billing"] != "Practice" || seen["doc_tender"] != "Documents" || seen["help"] != "Look and screens" || seen["system"] != "System" {
		t.Errorf("tabs in the wrong groups: %v", seen)
	}

	saved := adminTabs
	defer func() { adminTabs = saved }()
	adminTabs = append(append([]struct{ ID, Label string }{}, saved...), struct{ ID, Label string }{"new_tab", "New tab"})
	groups = adminTabGroups()
	sys := groups[len(groups)-1].Tabs
	if sys[len(sys)-1].ID != "new_tab" {
		t.Errorf("an unlisted tab should land at the end of System: %v", sys)
	}
}
