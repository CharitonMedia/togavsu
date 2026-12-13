package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// The public restore status carries the modules the restore left stopped, as the
// supervisor reports them, so an admin can see which to start.
func TestRestoreStatusNamesTheModulesLeftStopped(t *testing.T) {
	var rec supRestore
	raw := `{"id":"r","status":"completed","module_data":["docs: put back from the backup"],"modules_stopped":["docs","intake"]}`
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatal(err)
	}
	out := restoreJSON(rec, "")
	got, _ := out["modules_stopped"].([]string)
	if strings.Join(got, ",") != "docs,intake" {
		t.Fatalf("modules_stopped %v", out["modules_stopped"])
	}
	if _, ok := restoreJSON(supRestore{ID: "r"}, "")["modules_stopped"]; ok {
		t.Fatal("modules_stopped shown for a restore that left none stopped")
	}
}
