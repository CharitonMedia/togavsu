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
	"github.com/CharitonMedia/togavsu/internal/settings"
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
// sealed with a field key the restore did not have. A secret setting that does not
// open with key is the proof: it then lists each such setting, and the storage
// backends, module secrets, two-factor enrollments and sealed client identifiers in
// the copy, which were sealed with the same missing key.
func unopenedSecrets(ctx context.Context, bin, target string, key []byte) ([]string, error) {
	ok, err := relationExists(ctx, bin, target, "core.settings")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := psqlLines(ctx, bin, target, "SELECT encode(convert_to(key, 'UTF8'), 'hex') || '|' || value FROM core.settings WHERE value LIKE 'enc:v1:%' ORDER BY key")
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for _, d := range settings.Definitions() {
		labels[d.Key] = d.Label
	}
	var out []string
	for _, row := range rows {
		hexKey, value, _ := strings.Cut(row, "|")
		name, err := hex.DecodeString(hexKey)
		if err != nil {
			return nil, fmt.Errorf("settings key: %w", err)
		}
		if settings.Opens(key, value) {
			continue
		}
		label := labels[string(name)]
		if label == "" {
			label = string(name)
		}
		out = append(out, "Setting: "+label+" ("+string(name)+")")
	}
	if len(out) == 0 {
		return nil, nil
	}
	names, err := hexColumn(ctx, bin, target, "core.storage_backends", "name", "settings_ciphertext <> ''")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		out = append(out, "Storage backend connection settings: "+n)
	}
	modules, err := hexColumn(ctx, bin, target, "core.module_secrets", "module_id", "true")
	if err != nil {
		return nil, err
	}
	for _, m := range modules {
		out = append(out, "Module secrets: "+m)
	}
	if n, err := countRows(ctx, bin, target, "core.totp_secrets", "true"); err != nil {
		return nil, err
	} else if n > 0 {
		out = append(out, "Two-factor sign-in: "+strconv.FormatInt(n, 10)+" enrollment(s); those users set it up again")
	}
	if n, err := countRows(ctx, bin, target, "core.practice_records", "body LIKE '%enc:v1:%'"); err != nil {
		return nil, err
	} else if n > 0 {
		out = append(out, "Sealed client identifiers: "+strconv.FormatInt(n, 10)+" record(s)")
	}
	return out, nil
}

// hexColumn returns the distinct values of column in table where cond holds, read
// hex encoded so a name with any character survives psql's line output.
func hexColumn(ctx context.Context, bin, target, table, column, cond string) ([]string, error) {
	ok, err := relationExists(ctx, bin, target, table)
	if err != nil || !ok || !ident(column) {
		return nil, err
	}
	rows, err := psqlLines(ctx, bin, target, "SELECT DISTINCT encode(convert_to("+column+", 'UTF8'), 'hex') FROM "+table+" WHERE "+cond)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, row := range rows {
		raw, err := hex.DecodeString(row)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", table, column, err)
		}
		out = append(out, string(raw))
	}
	sort.Strings(out)
	return out, nil
}

func countRows(ctx context.Context, bin, target, table, cond string) (int64, error) {
	ok, err := relationExists(ctx, bin, target, table)
	if err != nil || !ok {
		return 0, err
	}
	rows, err := psqlLines(ctx, bin, target, "SELECT count(*) FROM "+table+" WHERE "+cond)
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 {
		return 0, fmt.Errorf("%s: unexpected count", table)
	}
	return strconv.ParseInt(rows[0], 10, 64)
}
