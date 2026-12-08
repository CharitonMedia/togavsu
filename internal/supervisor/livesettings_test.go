package supervisor

import (
	"context"
	"errors"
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

func TestLiveSettingsZoneFallsBackToUTC(t *testing.T) {
	for _, zone := range []string{"", "Mars/Olympus"} {
		live := NewLiveSettings(envFallback(), fixedReader(map[string]string{"firm.time_zone": zone}, nil))
		cur, _ := live.Current(context.Background())
		if cur.Schedule.Location != time.UTC || cur.Schedule.Window.Location != time.UTC {
			t.Fatalf("zone %q: got %v", zone, cur.Schedule.Location)
		}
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

func TestLiveSettingsUnsavedKeysUseAdminDefaults(t *testing.T) {
	fallback := envFallback()
	fallback.Schedule.BackupAt = 5 * time.Hour
	fallback.Paused = true
	fallback.LocalRetention = 3 * 24 * time.Hour
	cur, err := NewLiveSettings(fallback, fixedReader(map[string]string{}, nil)).Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cur.Schedule.BackupAt != time.Hour || cur.Paused || cur.LocalRetention != 30*24*time.Hour ||
		cur.LogRetention != 400*24*time.Hour || cur.Schedule.TestRestoreDay != 1 ||
		cur.Schedule.Window.Start != 2*time.Hour || cur.Schedule.Window.End != 4*time.Hour {
		t.Fatalf("defaults %+v", cur)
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
