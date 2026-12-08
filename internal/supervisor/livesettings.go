package supervisor

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Admin page settings the scheduler follows.
const (
	keyFirmTimeZone     = "firm.time_zone"
	keyWindowStart      = "updates.window_start"
	keyWindowEnd        = "updates.window_end"
	keyUpdatesPaused    = "updates.paused"
	keyBackupTime       = "backups.nightly_time"
	keyLocalRetention   = "backups.local_retention_days"
	keyTestRestoreDay   = "backups.test_restore_day"
	keyLogRetentionDays = "backups.log_retention_days"
)

var scheduleKeys = []string{
	keyFirmTimeZone, keyWindowStart, keyWindowEnd, keyUpdatesPaused,
	keyBackupTime, keyLocalRetention, keyTestRestoreDay, keyLogRetentionDays,
}

// coreSettingsTable is the core's settings table, schema qualified for psql.
const coreSettingsTable = "core.settings"

// ScheduleSettings is what the scheduler needs from the admin page.
type ScheduleSettings struct {
	Schedule       Schedule
	Paused         bool
	LocalRetention time.Duration
	LogRetention   time.Duration
}

// SettingsReader returns the saved values for the schedule keys. A key the
// admin never saved is absent from the map.
type SettingsReader func(ctx context.Context) (map[string]string, error)

// DatabaseSettings reads the schedule keys from the core settings table.
func DatabaseSettings(bin, databaseURL string) SettingsReader {
	return databaseSettings(bin, databaseURL, coreSettingsTable)
}

func databaseSettings(bin, databaseURL, table string) SettingsReader {
	if bin == "" {
		bin = "psql"
	}
	return func(ctx context.Context) (map[string]string, error) {
		if !safeTable(table) {
			return nil, ErrBadRequest
		}
		quoted := make([]string, len(scheduleKeys))
		for i, k := range scheduleKeys {
			quoted[i] = "'" + k + "'"
		}
		rows, err := psqlLines(ctx, bin, databaseURL,
			"SELECT key || '=' || value FROM "+table+" WHERE key IN ("+strings.Join(quoted, ", ")+")")
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(rows))
		for _, row := range rows {
			if k, v, ok := strings.Cut(row, "="); ok {
				out[k] = v
			}
		}
		return out, nil
	}
}

// LiveSettings rereads the admin page's schedule settings on every call.
// When the database can't be read it returns the last values it read, or
// the environment defaults before any read has worked.
type LiveSettings struct {
	read SettingsReader
	mu   sync.Mutex
	last ScheduleSettings
}

// NewLiveSettings starts from fallback, the environment values.
func NewLiveSettings(fallback ScheduleSettings, read SettingsReader) *LiveSettings {
	return &LiveSettings{read: read, last: fallback}
}

// Current returns the settings to use now. The error is the read failure,
// if any; the settings returned are usable either way.
func (l *LiveSettings) Current(ctx context.Context) (ScheduleSettings, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.read == nil {
		return l.last, errors.New("no settings reader")
	}
	saved, err := l.read(ctx)
	if err != nil {
		return l.last, err
	}
	l.last = applySettings(l.last, saved)
	return l.last, nil
}

// Settings is Current without the error, for callers that only need values.
func (l *LiveSettings) Settings(ctx context.Context) ScheduleSettings {
	cur, _ := l.Current(ctx)
	return cur
}

// applySettings builds the schedule from saved values. A key the admin never
// saved takes the admin page default. A value that doesn't parse keeps prev.
func applySettings(prev ScheduleSettings, saved map[string]string) ScheduleSettings {
	value := func(key string) string {
		if v, ok := saved[key]; ok {
			return strings.TrimSpace(v)
		}
		return settingDefault(key)
	}
	next := prev
	loc, err := domain.LoadZone(value(keyFirmTimeZone))
	if err != nil {
		loc = time.UTC
	}
	next.Schedule.Location = loc
	next.Schedule.Window.Location = loc
	if d, err := ParseClock(value(keyWindowStart)); err == nil {
		next.Schedule.Window.Start = d
	}
	if d, err := ParseClock(value(keyWindowEnd)); err == nil {
		next.Schedule.Window.End = d
	}
	if d, err := ParseClock(value(keyBackupTime)); err == nil {
		next.Schedule.BackupAt = d
	}
	if b, err := strconv.ParseBool(value(keyUpdatesPaused)); err == nil {
		next.Paused = b
	}
	if n, err := strconv.Atoi(value(keyTestRestoreDay)); err == nil && n >= 1 && n <= 28 {
		next.Schedule.TestRestoreDay = n
	}
	if n, err := strconv.Atoi(value(keyLocalRetention)); err == nil && n >= 1 {
		next.LocalRetention = time.Duration(n) * 24 * time.Hour
	}
	if n, err := strconv.Atoi(value(keyLogRetentionDays)); err == nil && n >= 1 {
		next.LogRetention = time.Duration(n) * 24 * time.Hour
	}
	return next
}

var scheduleDefaults = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	for _, def := range settings.Definitions() {
		out[def.Key] = def.Default
	}
	return out
})

func settingDefault(key string) string {
	return scheduleDefaults()[key]
}
