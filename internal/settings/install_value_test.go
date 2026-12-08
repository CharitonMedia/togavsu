package settings

import (
	"strings"
	"testing"
)

// The supervisor keeps the install value for these keys until an admin saves
// them; their More text has to say so.
func TestScheduleSettingsSayInstallValueApplies(t *testing.T) {
	keys := map[string]bool{
		"firm.time_zone": true, "updates.window_start": true, "updates.window_end": true,
		"updates.paused": true, "backups.nightly_time": true, "backups.local_retention_days": true,
		"backups.test_restore_day": true, "backups.log_retention_days": true,
	}
	for _, def := range Definitions() {
		if !keys[def.Key] {
			continue
		}
		delete(keys, def.Key)
		if !strings.Contains(def.More, "Until an admin saves this setting,") || !strings.Contains(def.More, "set when the server was installed") {
			t.Errorf("%s More doesn't say the install value applies: %q", def.Key, def.More)
		}
	}
	for k := range keys {
		t.Errorf("no definition for %s", k)
	}
}
