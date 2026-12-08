package supervisor

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
// the environment values before any read has worked.
type LiveSettings struct {
	read SettingsReader
	mu   sync.Mutex
	env  ScheduleSettings
	last ScheduleSettings
}

// NewLiveSettings starts from fallback, the environment values the server
// was installed with. They stay in force for every key the admin never saved.
func NewLiveSettings(fallback ScheduleSettings, read SettingsReader) *LiveSettings {
	return &LiveSettings{read: read, env: fallback, last: fallback}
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
	l.last = applySettings(l.env, l.last, saved)
	return l.last, nil
}

// Settings is Current without the error, for callers that only need values.
func (l *LiveSettings) Settings(ctx context.Context) ScheduleSettings {
	cur, _ := l.Current(ctx)
	return cur
}

// applySettings lays saved values over env, the install values. A key the
// admin never saved keeps its env value, so an upgrade changes nothing until
// someone saves. A saved value that doesn't parse, or a zone that won't load,
// keeps the value in prev.
func applySettings(env, prev ScheduleSettings, saved map[string]string) ScheduleSettings {
	next := env
	value := func(key string) (string, bool) {
		v, ok := saved[key]
		return strings.TrimSpace(v), ok
	}
	if v, ok := value(keyFirmTimeZone); ok {
		// Blank means UTC, as on the admin page.
		loc, err := domain.LoadZone(v)
		if err != nil {
			loc = prev.Schedule.Location
		}
		next.Schedule.Location = loc
		next.Schedule.Window.Location = loc
	}
	clock := func(key string, envVal, prevVal time.Duration) time.Duration {
		v, ok := value(key)
		if !ok {
			return envVal
		}
		if d, err := ParseClock(v); err == nil {
			return d
		}
		return prevVal
	}
	next.Schedule.Window.Start = clock(keyWindowStart, env.Schedule.Window.Start, prev.Schedule.Window.Start)
	next.Schedule.Window.End = clock(keyWindowEnd, env.Schedule.Window.End, prev.Schedule.Window.End)
	next.Schedule.BackupAt = clock(keyBackupTime, env.Schedule.BackupAt, prev.Schedule.BackupAt)
	if v, ok := value(keyUpdatesPaused); ok {
		next.Paused = prev.Paused
		if b, err := strconv.ParseBool(v); err == nil {
			next.Paused = b
		}
	}
	if v, ok := value(keyTestRestoreDay); ok {
		next.Schedule.TestRestoreDay = prev.Schedule.TestRestoreDay
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 28 {
			next.Schedule.TestRestoreDay = n
		}
	}
	days := func(key string, envVal, prevVal time.Duration) time.Duration {
		v, ok := value(key)
		if !ok {
			return envVal
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			return time.Duration(n) * 24 * time.Hour
		}
		return prevVal
	}
	next.LocalRetention = days(keyLocalRetention, env.LocalRetention, prev.LocalRetention)
	next.LogRetention = days(keyLogRetentionDays, env.LogRetention, prev.LogRetention)
	return next
}
