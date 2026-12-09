package supervisor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func envFallback() ScheduleSettings {
	return ScheduleSettings{
		Schedule:       testSchedule(),
		LocalRetention: 30 * 24 * time.Hour,
		LogRetention:   400 * 24 * time.Hour,
	}
}

func fixedReader(saved map[string]string, err *error) SettingsReader {
	return func(context.Context) (map[string]string, error) {
		if err != nil && *err != nil {
			return nil, *err
		}
		return saved, nil
	}
}

func TestLiveSettingsUsesFirmZoneAcrossDST(t *testing.T) {
	live := NewLiveSettings(envFallback(), fixedReader(map[string]string{
		"firm.time_zone":       "America/Chicago",
		"updates.window_start": "02:00",
		"updates.window_end":   "04:00",
		"backups.nightly_time": "01:00",
	}, nil))
	cur, err := live.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := cur.Schedule
	chicago, _ := time.LoadLocation("America/Chicago")
	// Winter: 1:05 a.m. Central is 07:05 UTC.
	winter := time.Date(2026, 1, 15, 7, 5, 0, 0, time.UTC)
	if due := s.Due(winter, ScheduleState{}, false); !due.Backup || due.Update {
		t.Fatalf("winter 1:05 a.m. Central: %+v", due)
	}
	// 06:30 UTC is 12:30 a.m. Central, before the backup time.
	if due := s.Due(time.Date(2026, 1, 15, 6, 30, 0, 0, time.UTC), ScheduleState{}, false); due.Backup {
		t.Fatal("backup ran at 12:30 a.m. Central")
	}
	// Summer: 1:05 a.m. Central is 06:05 UTC.
	if due := s.Due(time.Date(2026, 7, 15, 6, 5, 0, 0, time.UTC), ScheduleState{}, false); !due.Backup {
		t.Fatalf("summer 1:05 a.m. Central: %+v", due)
	}
	if !s.Window.Contains(time.Date(2026, 7, 15, 7, 30, 0, 0, time.UTC)) {
		t.Fatal("2:30 a.m. CDT is outside the window")
	}
	if s.Window.Contains(time.Date(2026, 7, 15, 9, 30, 0, 0, time.UTC)) {
		t.Fatal("4:30 a.m. CDT is inside the window")
	}
	// Spring forward, 8 March 2026: 2:00 to 3:00 a.m. doesn't exist. The
	// window still opens at 3:00 a.m. CDT and runs once that day.
	jump := time.Date(2026, 3, 8, 3, 0, 0, 0, chicago)
	if jump.UTC() != time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC) {
		t.Fatalf("zone data: %v", jump.UTC())
	}
	state := ScheduleState{LastBackup: time.Date(2026, 3, 8, 1, 0, 0, 0, chicago)}
	if due := s.Due(jump, state, false); !due.Update {
		t.Fatalf("update didn't run on the spring-forward day: %+v", due)
	}
	// Fall back, 1 November 2026: 1:00 to 2:00 a.m. happens twice. The
	// backup runs on the first pass only.
	first := time.Date(2026, 11, 1, 6, 5, 0, 0, time.UTC) // 1:05 a.m. CDT
	second := first.Add(time.Hour)                        // 1:05 a.m. CST
	if due := s.Due(first, ScheduleState{}, false); !due.Backup {
		t.Fatalf("first 1:05 a.m.: %+v", due)
	}
	if due := s.Due(second, ScheduleState{LastBackup: first}, false); due.Backup {
		t.Fatal("backup ran twice on the fall-back day")
	}
}

func TestLiveSettingsBadZoneKeepsPreviousZone(t *testing.T) {
	chicago, _ := time.LoadLocation("America/Chicago")
	fallback := envFallback()
	fallback.Schedule.Location = chicago
	fallback.Schedule.Window.Location = chicago
	saved := map[string]string{"firm.time_zone": "America/New_York"}
	live := NewLiveSettings(fallback, fixedReader(saved, nil))
	if cur, _ := live.Current(context.Background()); cur.Schedule.Location.String() != "America/New_York" {
		t.Fatalf("saved zone: %v", cur.Schedule.Location)
	}
	saved["firm.time_zone"] = "Mars/Olympus"
	cur, _ := live.Current(context.Background())
	if cur.Schedule.Location.String() != "America/New_York" || cur.Schedule.Window.Location.String() != "America/New_York" {
		t.Fatalf("bad zone: got %v", cur.Schedule.Location)
	}
	// A bad zone on the first read keeps the install zone.
	first, _ := NewLiveSettings(fallback, fixedReader(map[string]string{"firm.time_zone": "Mars/Olympus"}, nil)).Current(context.Background())
	if first.Schedule.Location != chicago {
		t.Fatalf("bad zone on first read: %v", first.Schedule.Location)
	}
	// Blank is UTC, as the admin page says.
	blank, _ := NewLiveSettings(fallback, fixedReader(map[string]string{"firm.time_zone": ""}, nil)).Current(context.Background())
	if blank.Schedule.Location != time.UTC {
		t.Fatalf("blank zone: %v", blank.Schedule.Location)
	}
}

func TestLiveSettingsReadsEveryScheduleKey(t *testing.T) {
	saved := map[string]string{
		"firm.time_zone":               "America/New_York",
		"updates.window_start":         "23:30",
		"updates.window_end":           "01:15",
		"updates.paused":               "true",
		"backups.nightly_time":         "22:45",
		"backups.local_retention_days": "14",
		"backups.test_restore_day":     "15",
		"backups.log_retention_days":   "90",
	}
	cur, err := NewLiveSettings(envFallback(), fixedReader(saved, nil)).Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := cur.Schedule
	if s.Location.String() != "America/New_York" || s.Window.Start != 23*time.Hour+30*time.Minute ||
		s.Window.End != time.Hour+15*time.Minute || s.BackupAt != 22*time.Hour+45*time.Minute || s.TestRestoreDay != 15 {
		t.Fatalf("schedule %+v", s)
	}
	if !cur.Paused || cur.LocalRetention != 14*24*time.Hour || cur.LogRetention != 90*24*time.Hour {
		t.Fatalf("settings %+v", cur)
	}
}

func TestLiveSettingsUnsavedKeysKeepInstallValues(t *testing.T) {
	chicago, _ := time.LoadLocation("America/Chicago")
	fallback := envFallback()
	fallback.Schedule.Location = chicago
	fallback.Schedule.Window.Location = chicago
	fallback.Schedule.BackupAt = 5 * time.Hour
	fallback.Schedule.Window.Start = 6 * time.Hour
	fallback.Schedule.Window.End = 7 * time.Hour
	fallback.Schedule.TestRestoreDay = 9
	fallback.Paused = true
	fallback.LocalRetention = 90 * 24 * time.Hour
	fallback.LogRetention = 800 * 24 * time.Hour
	saved := map[string]string{}
	live := NewLiveSettings(fallback, fixedReader(saved, nil))
	cur, err := live.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cur.Schedule.Location != chicago || cur.Schedule.BackupAt != 5*time.Hour || !cur.Paused ||
		cur.LocalRetention != 90*24*time.Hour || cur.LogRetention != 800*24*time.Hour ||
		cur.Schedule.TestRestoreDay != 9 || cur.Schedule.Window.Start != 6*time.Hour || cur.Schedule.Window.End != 7*time.Hour {
		t.Fatalf("unsaved keys didn't keep install values: %+v", cur)
	}
	// A saved key overrides; a reset key goes back to the install value.
	saved["updates.paused"] = "false"
	saved["backups.local_retention_days"] = "10"
	if cur, _ = live.Current(context.Background()); cur.Paused || cur.LocalRetention != 10*24*time.Hour {
		t.Fatalf("saved keys: %+v", cur)
	}
	delete(saved, "updates.paused")
	delete(saved, "backups.local_retention_days")
	if cur, _ = live.Current(context.Background()); !cur.Paused || cur.LocalRetention != 90*24*time.Hour {
		t.Fatalf("reset keys: %+v", cur)
	}
	// A saved value that doesn't parse keeps the value in use.
	saved["backups.nightly_time"] = "03:15"
	live.Current(context.Background())
	saved["backups.nightly_time"] = "25:99"
	if cur, _ = live.Current(context.Background()); cur.Schedule.BackupAt != 3*time.Hour+15*time.Minute {
		t.Fatalf("bad saved value: %+v", cur)
	}
}

func TestLiveSettingsUnreadableDatabase(t *testing.T) {
	fallback := envFallback()
	fallback.Schedule.BackupAt = 3 * time.Hour
	readErr := errors.New("psql: connection refused")
	saved := map[string]string{"backups.nightly_time": "00:30", "updates.paused": "true"}
	live := NewLiveSettings(fallback, fixedReader(saved, &readErr))
	ctx := context.Background()
	// Before any read works: the environment values.
	cur, err := live.Current(ctx)
	if err == nil || cur.Schedule.BackupAt != 3*time.Hour || cur.Paused {
		t.Fatalf("first boot: %+v %v", cur, err)
	}
	readErr = nil
	if cur, err = live.Current(ctx); err != nil || cur.Schedule.BackupAt != 30*time.Minute || !cur.Paused {
		t.Fatalf("after a good read: %+v %v", cur, err)
	}
	// The database goes away: the last values read stay.
	readErr = errors.New("psql: server closed the connection")
	if cur, err = live.Current(ctx); err == nil || cur.Schedule.BackupAt != 30*time.Minute || !cur.Paused {
		t.Fatalf("after a failed read: %+v %v", cur, err)
	}
}

func TestSchedulerTickFollowsPausedSetting(t *testing.T) {
	clock := time.Date(2026, 3, 4, 2, 30, 0, 0, time.UTC)
	ops := scheduleOps(t, &clock, nil)
	updates := 0
	ops.Updater = &Updater{
		Now:    func() time.Time { return clock },
		Window: Window{Start: 2 * time.Hour, End: 4 * time.Hour},
		Live: func(context.Context) ScheduleSettings {
			return ScheduleSettings{Schedule: testSchedule(), Paused: true}
		},
	}
	saved := map[string]string{"updates.paused": "true", "backups.nightly_time": "01:00"}
	live := NewLiveSettings(envFallback(), fixedReader(saved, nil))
	sched := &Scheduler{Ops: ops, Settings: live.Current}
	// Mark today's backup done so only the update is in question.
	if _, err := ops.Ledger.Append("backup", "supervisor", map[string]string{"id": "x", "reason": reasonNightly}); err != nil {
		t.Fatal(err)
	}
	if err := sched.Tick(context.Background(), clock); err != nil {
		t.Fatal(err)
	}
	if !sched.Current().Paused {
		t.Fatal("the scheduler didn't take the paused setting")
	}
	events, _ := ops.Ledger.List("")
	for _, ev := range events {
		if ev.Kind == "update" || ev.Kind == eventScheduled {
			updates++
		}
	}
	if updates != 0 {
		t.Fatalf("a paused install ran %d update attempts", updates)
	}
	// The admin's Update now still runs while paused.
	if _, err := ops.Updater.Apply(context.Background(), true); errors.Is(err, ErrUpdatesPaused) {
		t.Fatal("Update now was refused while paused")
	}
	if _, err := ops.Updater.Apply(context.Background(), false); !errors.Is(err, ErrUpdatesPaused) {
		t.Fatalf("scheduled update while paused: %v", err)
	}
}

func TestSchedulerTickUsesSettingsRetention(t *testing.T) {
	clock := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	ops := scheduleOps(t, &clock, nil)
	saved := map[string]string{"backups.local_retention_days": "7", "backups.log_retention_days": "60", "backups.test_restore_day": "12"}
	sched := &Scheduler{Ops: ops, Settings: NewLiveSettings(envFallback(), fixedReader(saved, nil)).Current}
	if err := sched.Tick(context.Background(), clock); err != nil {
		t.Fatal(err)
	}
	cur := sched.Current()
	if cur.LocalRetention != 7*24*time.Hour || cur.LogRetention != 60*24*time.Hour || sched.Schedule.TestRestoreDay != 12 {
		t.Fatalf("retention %+v", cur)
	}
}

// fakeSettingsTable behaves like core.settings under the settings registry:
// saving a setting's default deletes its row.
type fakeSettingsTable struct {
	rows    map[string]string
	seedErr error
	seeds   int
}

func (f *fakeSettingsTable) read(context.Context) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range f.rows {
		out[k] = v
	}
	return out, nil
}

func (f *fakeSettingsTable) seed(_ context.Context, values map[string]string) error {
	f.seeds++
	if f.seedErr != nil {
		return f.seedErr
	}
	if _, done := f.rows[keyInstallSaved]; done {
		return nil
	}
	for k, v := range values {
		if _, ok := f.rows[k]; !ok {
			f.rows[k] = v
		}
	}
	f.rows[keyInstallSaved] = "true"
	return nil
}

// save is the admin page saving value for key.
func (f *fakeSettingsTable) save(key, value string) {
	if value == settingDefaults[key] {
		delete(f.rows, key)
		return
	}
	f.rows[key] = value
}

// TestLiveSettingsSavesInstallValuesOnce: the install values become settings on
// the first read, and after that an admin who saves the default value gets it,
// though the row is gone.
func TestLiveSettingsSavesInstallValuesOnce(t *testing.T) {
	chicago, _ := time.LoadLocation("America/Chicago")
	fallback := envFallback()
	fallback.Schedule.Location = chicago
	fallback.Schedule.Window.Location = chicago
	fallback.Paused = true
	fallback.LocalRetention = 90 * 24 * time.Hour
	table := &fakeSettingsTable{rows: map[string]string{keyBackupTime: "00:45"}}
	live := NewLiveSettings(fallback, table.read)
	live.Seed = table.seed
	ctx := context.Background()
	cur, err := live.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.Paused || cur.LocalRetention != 90*24*time.Hour || cur.Schedule.Location.String() != "America/Chicago" || cur.Schedule.BackupAt != 45*time.Minute {
		t.Fatalf("after saving install values: %+v", cur)
	}
	want := map[string]string{keyUpdatesPaused: "true", keyLocalRetention: "90", keyFirmTimeZone: "America/Chicago", keyBackupTime: "00:45", keyInstallSaved: "true"}
	if len(table.rows) != len(want) {
		t.Fatalf("rows = %v", table.rows)
	}
	for k, v := range want {
		if table.rows[k] != v {
			t.Fatalf("rows = %v", table.rows)
		}
	}
	// Turning pause off saves the default, which deletes the row.
	table.save(keyUpdatesPaused, "false")
	table.save(keyLocalRetention, "30")
	if cur, _ = live.Current(ctx); cur.Paused || cur.LocalRetention != 30*24*time.Hour {
		t.Fatalf("after saving defaults: %+v", cur)
	}
	if table.seeds != 1 {
		t.Fatalf("seeded %d times", table.seeds)
	}
	if _, ok := table.rows[keyUpdatesPaused]; ok {
		t.Fatalf("pause row came back: %v", table.rows)
	}
}

// TestLiveSettingsSeedFailureKeepsInstallValues: until the install values are
// saved, a key with no row keeps its environment value, and the save is tried again.
func TestLiveSettingsSeedFailureKeepsInstallValues(t *testing.T) {
	fallback := envFallback()
	fallback.Paused = true
	table := &fakeSettingsTable{rows: map[string]string{}, seedErr: errors.New("psql: permission denied")}
	live := NewLiveSettings(fallback, table.read)
	live.Seed = table.seed
	ctx := context.Background()
	cur, err := live.Current(ctx)
	if err == nil || !cur.Paused {
		t.Fatalf("failed save: %+v %v", cur, err)
	}
	table.seedErr = nil
	if cur, err = live.Current(ctx); err != nil || !cur.Paused || table.rows[keyUpdatesPaused] != "true" {
		t.Fatalf("second try: %+v %v %v", cur, err, table.rows)
	}
}

// TestInstallValuesSkipDefaults: values equal to the admin page default aren't
// saved, so a plain install adds only the mark.
func TestInstallValuesSkipDefaults(t *testing.T) {
	plain := ScheduleSettings{
		Schedule:       Schedule{Location: time.UTC, Window: Window{Start: 2 * time.Hour, End: 4 * time.Hour, Location: time.UTC}, BackupAt: time.Hour, TestRestoreDay: 1},
		LocalRetention: 30 * 24 * time.Hour,
		LogRetention:   400 * 24 * time.Hour,
	}
	if got := installValues(plain); len(got) != 0 {
		t.Fatalf("plain install saves %v", got)
	}
	plain.Schedule.Window.Start = 2*time.Hour + 30*time.Minute
	plain.Schedule.TestRestoreDay = 15
	got := installValues(plain)
	if len(got) != 2 || got[keyWindowStart] != "02:30" || got[keyTestRestoreDay] != "15" {
		t.Fatalf("got %v", got)
	}
}

func TestSeedSQLQuotesValues(t *testing.T) {
	q := seedSQL("core.settings", map[string]string{keyFirmTimeZone: "it's"})
	if !strings.Contains(q, "'it''s'") || strings.Count(q, "INSERT INTO core.settings") != 2 || strings.Count(q, "UPDATE core.settings") != 1 || strings.Count(q, "INSERT INTO core.audit_log") != 1 {
		t.Fatalf("sql = %s", q)
	}
	if q := seedSQL("core.settings", nil); strings.Count(q, "INSERT") != 1 {
		t.Fatalf("empty seed sql = %s", q)
	}
}
