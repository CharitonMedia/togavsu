package supervisor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// keyInstallSaved marks that the install values were saved as settings. No
// setting on the admin page reads it.
const keyInstallSaved = "supervisor.install_values_saved"

// settingDefaults are the admin page defaults for the schedule keys, the value a
// key has when it has no row. The settings registry deletes the row when an admin
// saves the default, so once the install values are saved a missing row means this.
var settingDefaults = map[string]string{
	keyFirmTimeZone:     "",
	keyWindowStart:      "02:00",
	keyWindowEnd:        "04:00",
	keyUpdatesPaused:    "false",
	keyBackupTime:       "01:00",
	keyLocalRetention:   "30",
	keyTestRestoreDay:   "1",
	keyLogRetentionDays: "400",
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

// ScheduleSettingDefaults returns a copy of the admin page defaults the
// supervisor assumes for the schedule keys.
func ScheduleSettingDefaults() map[string]string {
	out := make(map[string]string, len(settingDefaults))
	for k, v := range settingDefaults {
		out[k] = v
	}
	return out
}

// SettingsReader returns the saved values for the schedule keys, and
// keyInstallSaved once the install values were saved. A key with no row is
// absent from the map.
type SettingsReader func(ctx context.Context) (map[string]string, error)

// SettingsSeeder saves values, keyed by setting, for each key that has no row,
// and marks the install values saved, all in one transaction. It saves nothing
// once the mark is there.
type SettingsSeeder func(ctx context.Context, values map[string]string) error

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
		quoted := make([]string, 0, len(scheduleKeys)+1)
		for _, k := range append(append([]string(nil), scheduleKeys...), keyInstallSaved) {
			quoted = append(quoted, sqlString(k))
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

// DatabaseSeeder saves the install values in the core settings table.
func DatabaseSeeder(bin, databaseURL string) SettingsSeeder {
	return databaseSeeder(bin, databaseURL, coreSettingsTable)
}

func databaseSeeder(bin, databaseURL, table string) SettingsSeeder {
	if bin == "" {
		bin = "psql"
	}
	return func(ctx context.Context, values map[string]string) error {
		if !safeTable(table) {
			return ErrBadRequest
		}
		_, err := psqlLines(ctx, bin, databaseURL, seedSQL(table, values))
		return err
	}
}

// seedSQL is one psql command, so it runs as one transaction. It saves each
// value over a reference row the core wrote at install and nobody changed since,
// and as a new row where the key has none, and writes an audit_log row for each
// value it saves, as the system user. It writes nothing to an empty table, so the
// core's reference seed, which runs only on an empty table, still runs.
func seedSQL(table string, values map[string]string) string {
	const now = "(extract(epoch FROM clock_timestamp()) * 1000000)::bigint"
	schema, _, _ := strings.Cut(table, ".")
	audit := schema + ".audit_log"
	system := sqlString(string(domain.SystemUserID))
	marked := "SELECT 1 FROM " + table + " WHERE key = " + sqlString(keyInstallSaved)
	seeded := "EXISTS (SELECT 1 FROM " + table + ")"
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	if len(keys) > 0 {
		rows := make([]string, len(keys))
		for i, k := range keys {
			rows[i] = "(" + sqlString(k) + ", " + sqlString(values[k]) + ", " + sqlString(settingDefaults[k]) + ")"
		}
		fmt.Fprintf(&b, "WITH v(key, value, def) AS (VALUES %s), "+
			"up AS (UPDATE %s s SET value = v.value, updated_at = %s FROM v "+
			"WHERE s.key = v.key AND s.value = v.def AND s.created_by = %s AND s.created_at = s.updated_at "+
			"AND NOT EXISTS (%s) RETURNING s.key, v.def AS old, v.value AS new), "+
			"ins AS (INSERT INTO %s (id, created_at, updated_at, created_by, key, value) "+
			"SELECT 'supervisor.install.' || v.key, %s, %s, %s, v.key, v.value FROM v "+
			"WHERE %s AND NOT EXISTS (%s) AND NOT EXISTS (SELECT 1 FROM %s s WHERE s.key = v.key) "+
			"RETURNING key, value) "+
			"INSERT INTO %s (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason) "+
			"SELECT gen_random_uuid()::text, %s, %s, %s, %s, '', 'system', 'setting', c.key, 'value', c.old, c.new, %s "+
			"FROM (SELECT key, old, new FROM up UNION ALL SELECT ins.key, v.def, ins.value FROM ins JOIN v ON v.key = ins.key) c; ",
			strings.Join(rows, ", "), table, now, system, marked,
			table, now, now, system, seeded, marked, table,
			audit, now, now, system, system, sqlString("install value saved by the supervisor"))
	}
	fmt.Fprintf(&b, "INSERT INTO %s (id, created_at, updated_at, created_by, key, value) "+
		"SELECT %s, %s, %s, %s, %s, 'true' WHERE %s AND NOT EXISTS (%s);",
		table, sqlString(keyInstallSaved), now, now, system, sqlString(keyInstallSaved), seeded, marked)
	return b.String()
}

// sqlString quotes s as an SQL string literal.
func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// installValues formats the install values the way the admin page saves them,
// keeping only the ones that differ from the admin page default.
func installValues(env ScheduleSettings) map[string]string {
	clock := func(d time.Duration) string {
		return fmt.Sprintf("%02d:%02d", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	zone := ""
	if loc := env.Schedule.Location; loc != nil && loc.String() != "UTC" {
		zone = loc.String()
	}
	all := map[string]string{
		keyFirmTimeZone:     zone,
		keyWindowStart:      clock(env.Schedule.Window.Start),
		keyWindowEnd:        clock(env.Schedule.Window.End),
		keyUpdatesPaused:    strconv.FormatBool(env.Paused),
		keyBackupTime:       clock(env.Schedule.BackupAt),
		keyLocalRetention:   strconv.Itoa(int(env.LocalRetention / (24 * time.Hour))),
		keyTestRestoreDay:   strconv.Itoa(env.Schedule.TestRestoreDay),
		keyLogRetentionDays: strconv.Itoa(int(env.LogRetention / (24 * time.Hour))),
	}
	out := map[string]string{}
	for k, v := range all {
		if v != settingDefaults[k] {
			out[k] = v
		}
	}
	return out
}

// LiveSettings rereads the admin page's schedule settings on every call.
// When the database can't be read it returns the last values it read, or
// the environment values before any read has worked.
//
// The first read that works saves the install values as settings through Seed,
// over rows the core wrote at install and nobody changed, so the admin page shows
// the values in use. After that, a key with no row has
// the admin page default, because saving the default deletes the row. With no
// Seed, or until Seed works, a key with no row keeps its environment value.
type LiveSettings struct {
	// Seed saves the install values. Nil saves nothing.
	Seed SettingsSeeder

	read SettingsReader
	mu   sync.Mutex
	env  ScheduleSettings
	last ScheduleSettings
	// zone is last's time zone, readable while Current holds mu, since a read can log.
	zone atomic.Pointer[time.Location]
}

// NewLiveSettings starts from fallback, the environment values the server
// was installed with.
func NewLiveSettings(fallback ScheduleSettings, read SettingsReader) *LiveSettings {
	l := &LiveSettings{read: read, env: fallback, last: fallback}
	l.zone.Store(fallback.Schedule.Location)
	return l
}

// Zone is the firm's time zone as last read, for log lines. Unset is UTC.
func (l *LiveSettings) Zone() *time.Location {
	if l != nil {
		if loc := l.zone.Load(); loc != nil {
			return loc
		}
	}
	return time.UTC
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
	var seedErr error
	if _, done := saved[keyInstallSaved]; !done && l.Seed != nil {
		if seedErr = l.Seed(ctx, installValues(l.env)); seedErr == nil {
			if again, err := l.read(ctx); err == nil {
				saved = again
			}
		}
	}
	base := l.env
	if _, done := saved[keyInstallSaved]; done {
		base = applySettings(l.env, l.env, settingDefaults)
	}
	l.last = applySettings(base, l.last, saved)
	l.zone.Store(l.last.Schedule.Location)
	if seedErr != nil {
		return l.last, fmt.Errorf("saving the install values as settings: %w", seedErr)
	}
	return l.last, nil
}

// Settings is Current without the error, for callers that only need values.
func (l *LiveSettings) Settings(ctx context.Context) ScheduleSettings {
	cur, _ := l.Current(ctx)
	return cur
}

// applySettings lays saved values over env, the values for keys with no row.
// A saved value that doesn't parse, or a zone that won't load, keeps the value
// in prev.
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
