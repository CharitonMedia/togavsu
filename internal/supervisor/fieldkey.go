package supervisor

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// fieldKeyTable is the restored database's core_field_key table, schema qualified
// for psql sessions that do not put core on the search path.
const fieldKeyTable = "core." + fieldkey.Table

// DatabaseFieldKey returns the Store.FieldKey reader for the live database: the key
// sealed in its core_field_key row, opened with the installation key, or the
// installation key itself when there is no row. With no installation key it returns
// nil, and the archive is written without a field key.
func DatabaseFieldKey(bin, databaseURL string, installed []byte) func(context.Context) ([]byte, error) {
	if bin == "" {
		bin = "psql"
	}
	return func(ctx context.Context) ([]byte, error) {
		if len(installed) == 0 {
			return nil, nil
		}
		wrapped, err := readWrappedFieldKey(ctx, bin, databaseURL)
		if err != nil {
			return nil, err
		}
		if wrapped == "" {
			return append([]byte(nil), installed...), nil
		}
		return fieldkey.Unwrap(installed, wrapped)
	}
}

// readWrappedFieldKey is the core_field_key row's value, or "" when the table or the
// row is absent.
func readWrappedFieldKey(ctx context.Context, bin, databaseURL string) (string, error) {
	ok, err := relationExists(ctx, bin, databaseURL, fieldKeyTable)
	if err != nil || !ok {
		return "", err
	}
	rows, err := psqlLines(ctx, bin, databaseURL, "SELECT wrapped FROM "+fieldKeyTable+" WHERE singleton = 1")
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rows[0], nil
}

func relationExists(ctx context.Context, bin, databaseURL, name string) (bool, error) {
	if !safeTable(name) {
		return false, ErrBadRequest
	}
	rows, err := psqlLines(ctx, bin, databaseURL, "SELECT to_regclass('"+name+"') IS NOT NULL")
	if err != nil {
		return false, err
	}
	return len(rows) == 1 && rows[0] == "t", nil
}

type fieldKeyReportKey struct{}

// WithFieldKeyReport sets the hook ApplyProductRestore calls, before the swap, with
// the secrets in the loaded copy that do not open with the field key this
// installation will use. An error from the hook stops the restore before the swap.
func WithFieldKeyReport(ctx context.Context, hook func(reenter []string) error) context.Context {
	return context.WithValue(ctx, fieldKeyReportKey{}, hook)
}

func reportFieldKey(ctx context.Context, reenter []string) error {
	hook, _ := ctx.Value(fieldKeyReportKey{}).(func([]string) error)
	if hook == nil {
		return nil
	}
	return hook(reenter)
}

// adoptFieldKey runs on the loaded copy (target, as the admin) before the swap. When
// the archive carries a field key that is not this installation's, it is sealed with
// the installation key into core_field_key, so the restarted core opens the firm's
// sealed fields with it. The installation key needs no row, so a stale one is removed.
// An archive without a key keeps a row only if it opens here. It then reports what
// does not open with the key the core will use: nothing, unless the archive came
// from another computer without its key.
func adoptFieldKey(ctx context.Context, bin, target, owner string, installed, archived []byte) ([]string, error) {
	core, err := schemaExists(ctx, bin, target, "core")
	if err != nil || !core {
		return nil, err
	}
	if len(installed) == 0 {
		if archived != nil {
			return nil, errors.New("this installation has no field key (FIELD_KEY_FILE) to keep the restored one under")
		}
		return nil, nil
	}
	use := installed
	switch {
	case archived != nil && !bytes.Equal(archived, installed):
		wrapped, err := fieldkey.Wrap(installed, archived)
		if err != nil {
			return nil, err
		}
		if strings.Trim(wrapped, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/=:") != "" {
			return nil, errors.New("field key: unexpected sealed form")
		}
		stmt := "CREATE TABLE IF NOT EXISTS " + fieldKeyTable + " (singleton integer PRIMARY KEY CHECK (singleton = 1), wrapped text NOT NULL); " +
			"INSERT INTO " + fieldKeyTable + " (singleton, wrapped) VALUES (1, '" + wrapped + "') ON CONFLICT (singleton) DO UPDATE SET wrapped = EXCLUDED.wrapped"
		if owner != "" {
			stmt = "SET ROLE " + owner + "; " + stmt
		}
		if err := psqlExec(ctx, bin, target, stmt); err != nil {
			return nil, fmt.Errorf("field key: %w", err)
		}
		use = archived
	default:
		wrapped, err := readWrappedFieldKey(ctx, bin, target)
		if err != nil {
			return nil, err
		}
		if wrapped == "" {
			break
		}
		if key, uerr := fieldkey.Unwrap(installed, wrapped); archived == nil && uerr == nil {
			use = key
			break
		}
		// The archive's own key is the installation key, or the row was sealed on
		// another computer and would stop the core from starting.
		if err := psqlExec(ctx, bin, target, "DELETE FROM "+fieldKeyTable); err != nil {
			return nil, fmt.Errorf("field key: %w", err)
		}
	}
	return unopenedSecrets(ctx, bin, target, use)
}

func schemaExists(ctx context.Context, bin, databaseURL, name string) (bool, error) {
	if !ident(name) {
		return false, ErrBadRequest
	}
	rows, err := psqlLines(ctx, bin, databaseURL, "SELECT to_regnamespace('"+name+"') IS NOT NULL")
	if err != nil {
		return false, err
	}
	return len(rows) == 1 && rows[0] == "t", nil
}

// unopenedSecrets lists, for the admin, what must be entered again because it was
// sealed with a field key the restore did not have. Each store is checked on its own,
// value by value, because an older install may keep its secret settings in plain text
// while its other stores are sealed: secret settings by key, storage backends and
// modules by name (a module's secrets and its secret settings), and counts of two-factor enrollments and client records. A setting
// line is "Setting: <key>"; the core shows it with the setting's label.
func unopenedSecrets(ctx context.Context, bin, target string, key []byte) ([]string, error) {
	var out []string
	rows, err := hexPairs(ctx, bin, target, "core.settings", "key", "value", "value LIKE 'enc:v1:%'")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if !fieldkey.OpensSealed(key, r.value) {
			out = append(out, "Setting: "+r.name)
		}
	}
	rows, err = hexPairs(ctx, bin, target, "core.storage_backends", "name", "settings_ciphertext", "settings_ciphertext <> ''")
	if err != nil {
		return nil, err
	}
	for _, name := range failing(rows, func(v string) bool { return fieldkey.OpensStorageSettings(key, v) }) {
		out = append(out, "Storage backend connection settings: "+name)
	}
	rows, err = hexPairs(ctx, bin, target, "core.module_secrets", "module_id", "value", "value <> ''")
	if err != nil {
		return nil, err
	}
	// A module's secret settings are sealed the same way as its secrets; plain
	// settings never carry the v1: seal prefix the modules service writes.
	settingRows, err := hexPairs(ctx, bin, target, "core.module_settings", "module_id", "value", "value LIKE 'v1:%'")
	if err != nil {
		return nil, err
	}
	rows = append(rows, settingRows...)
	for _, name := range failing(rows, func(v string) bool { return fieldkey.OpensModuleSecret(key, v) }) {
		out = append(out, "Module secrets: "+name)
	}
	rows, err = hexPairs(ctx, bin, target, "core.totp_secrets", "user_id", "ciphertext", "ciphertext LIKE 'enc:v1:%'")
	if err != nil {
		return nil, err
	}
	if n := len(failing(rows, func(v string) bool { return fieldkey.OpensSealed(key, v) })); n > 0 {
		out = append(out, "Two-factor sign-in: "+strconv.Itoa(n)+" enrollment(s); those users set it up again")
	}
	ok, err := relationExists(ctx, bin, target, "core.practice_records")
	if err != nil {
		return nil, err
	}
	if ok {
		lines, err := psqlLines(ctx, bin, target, "SELECT encode(convert_to(r.kind || '/' || r.id, 'UTF8'), 'hex') || '|' || m[1] "+
			"FROM core.practice_records r, regexp_matches(r.body, '(enc:v1:[A-Za-z0-9+/=]+)', 'g') AS m WHERE r.body LIKE '%enc:v1:%'")
		if err != nil {
			return nil, err
		}
		rows, err := splitPairs(lines)
		if err != nil {
			return nil, err
		}
		if n := len(failing(rows, func(v string) bool { return fieldkey.OpensSealed(key, v) })); n > 0 {
			out = append(out, "Sealed client identifiers: "+strconv.Itoa(n)+" record(s)")
		}
	}
	return out, nil
}

type namedValue struct{ name, value string }

// hexPairs reads name and value from table where cond holds; the name travels hex
// encoded so any character survives psql's line output. A missing table has none.
func hexPairs(ctx context.Context, bin, target, table, name, value, cond string) ([]namedValue, error) {
	ok, err := relationExists(ctx, bin, target, table)
	if err != nil || !ok || !ident(name) || !ident(value) {
		return nil, err
	}
	lines, err := psqlLines(ctx, bin, target, "SELECT encode(convert_to("+name+"::text, 'UTF8'), 'hex') || '|' || "+value+" FROM "+table+" WHERE "+cond+" ORDER BY 1")
	if err != nil {
		return nil, err
	}
	return splitPairs(lines)
}

func splitPairs(lines []string) ([]namedValue, error) {
	out := make([]namedValue, 0, len(lines))
	for _, line := range lines {
		hexName, value, _ := strings.Cut(line, "|")
		raw, err := hex.DecodeString(hexName)
		if err != nil {
			return nil, fmt.Errorf("sealed value name: %w", err)
		}
		out = append(out, namedValue{name: string(raw), value: value})
	}
	return out, nil
}

// failing is the sorted distinct names with at least one value that does not open.
func failing(rows []namedValue, opens func(string) bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		if !seen[r.name] && !opens(r.value) {
			seen[r.name] = true
			out = append(out, r.name)
		}
	}
	sort.Strings(out)
	return out
}
