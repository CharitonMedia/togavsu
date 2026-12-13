package settings

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

// The supervisor saves the install value for these keys the first time it reads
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
		if !strings.Contains(def.More, "The first time the supervisor reads this setting, it saves the") || !strings.Contains(def.More, "the server was installed with.") {
			t.Errorf("%s More doesn't say the install value is saved: %q", def.Key, def.More)
		}
	}
	for k := range keys {
		t.Errorf("no definition for %s", k)
	}
}

// TestSupervisorDefaultsMatch: once the install values are saved, the supervisor
// takes a key with no row as its default here, so its copy has to match.
func TestSupervisorDefaultsMatch(t *testing.T) {
	want := supervisor.ScheduleSettingDefaults()
	for _, def := range Definitions() {
		v, ok := want[def.Key]
		if !ok {
			continue
		}
		delete(want, def.Key)
		if def.Default != v {
			t.Errorf("%s default is %q here and %q in the supervisor", def.Key, def.Default, v)
		}
	}
	for k := range want {
		t.Errorf("the supervisor reads %s, which isn't a setting", k)
	}
}
