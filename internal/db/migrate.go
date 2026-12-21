package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// CoreOwner is the schema_migrations owner for core migrations.
const CoreOwner = "core"

var (
	// ErrChecksum means a migration that already ran was edited.
	ErrChecksum = errors.New("db: migration checksum changed")
	// ErrVersion means a migration version is missing, duplicated, or outside its range.
	ErrVersion = errors.New("db: migration version")
	// ErrTransaction means a migration asked to run outside a transaction.
	ErrTransaction = errors.New("db: NO TRANSACTION is not allowed")
	// ErrNotReversible means a migration has no down section, so Revert can't undo it
	// in place. Revert checks every version before it changes anything.
	ErrNotReversible = errors.New("db: migration has no down section")
)

// Migration is one numbered SQL file.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// ApplySpec selects which migrations to run.
type ApplySpec struct {
	Owner      string
	Schema     string
	Dialect    string
	Migrations []Migration
	// OneTransaction runs every pending migration inside one transaction, each in a
	// savepoint, and commits only when all of them succeed. A failure anywhere rolls
	// every one of them back, so the database is as it was before the run. Postgres
	// only: DDL there is transactional.
	OneTransaction bool
	// Renumbered, when set, is called once the run has moved a migration this
	// install ran under an old number to its new one in schema_migrations. That
	// rewrite commits before the run and no down section puts it back, so a caller
	// that may need to undo the run learns it can't do so in place.
	Renumbered func()
}

var migrationName = regexp.MustCompile(`^(\d+)_([a-z0-9_]+)\.sql$`)
var identName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const schemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  owner TEXT NOT NULL,
  version INTEGER NOT NULL,
  checksum TEXT NOT NULL,
  applied_at BIGINT NOT NULL,
  PRIMARY KEY (owner, version)
)`

// Embedded loads the SQL files shipped in this package.
func Embedded() ([]Migration, error) {
	return LoadFS(migrationFS)
}

// SchemaSQL returns the embedded migration text.
func SchemaSQL() (string, error) {
	ms, err := Embedded()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range ms {
		b.WriteString(m.SQL)
		if !strings.HasSuffix(m.SQL, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// LoadFS reads numbered SQL files from fsys.
func LoadFS(fsys fs.FS) ([]Migration, error) {
	var out []Migration
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".sql") {
			return err
		}
		base := path.Base(name)
		m := migrationName.FindStringSubmatch(base)
		if m == nil {
			return fmt.Errorf("%w: %s", ErrVersion, base)
		}
		version, err := strconv.Atoi(m[1])
		if err != nil || version < 1 {
			return fmt.Errorf("%w: %s", ErrVersion, base)
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		out = append(out, Migration{
			Version:  version,
			Name:     strings.TrimSuffix(base, ".sql"),
			SQL:      string(body),
			Checksum: hex.EncodeToString(sum[:]),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// Rebind converts ? placeholders to $1 style for Postgres.
func Rebind(query, dialect string) string {
	if dialect != "postgres" {
		return query
	}
	var b strings.Builder
	n := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			n++
			continue
		}
		b.WriteByte(query[i])
	}
	return b.String()
}

// Apply runs migrations with goose on one connection. When Schema is set, that connection uses it
// for the whole run and RESET search_path before the connection returns to the pool.
func Apply(ctx context.Context, db *sql.DB, spec ApplySpec) error {
	_, err := ApplyCount(ctx, db, spec)
	return err
}

// ApplyCount is Apply that also reports how many migrations were applied, counting the ones
// applied before a later migration failed. `core migrate` prints it for the update migrator.
func ApplyCount(ctx context.Context, db *sql.DB, spec ApplySpec) (int, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return ApplyCountConn(ctx, conn, spec)
}

// ApplyCountConn is ApplyCount on one session the caller has already checked out, as
// ApplySealed does after SET ROLE. The session's search_path is restored afterwards.
func ApplyCountConn(ctx context.Context, conn *sql.Conn, spec ApplySpec) (int, error) {
	versions, err := ApplyVersionsConn(ctx, conn, spec)
	return len(versions), err
}

// ApplyVersionsConn is ApplyCountConn that returns the versions applied, in order. With
// OneTransaction a failed run returns none, because none of them stayed.
func ApplyVersionsConn(ctx context.Context, conn *sql.Conn, spec ApplySpec) ([]int, error) {
	return migrateOnHeldConn(ctx, conn, spec, func(ctx context.Context, provider *goose.Provider) ([]int, error) {
		results, err := provider.Up(ctx)
		var partial *goose.PartialError
		if errors.As(err, &partial) {
			results = partial.Applied
		}
		var applied []int
		for _, r := range results {
			if r != nil && r.Error == nil && r.Source != nil {
				applied = append(applied, int(r.Source.Version))
			}
		}
		return applied, err
	})
}

// ErrCommitUnknown is a one-transaction run whose COMMIT returned an error: the
// changes may or may not have gone in.
var ErrCommitUnknown = errors.New("db: commit outcome unknown")

// RevertConn undoes versions with their down sections, newest first, in one
// transaction, and removes their schema_migrations rows. Before anything runs it checks
// that each version is one of spec.Migrations and has a down section; otherwise it
// returns ErrNotReversible and changes nothing. A failure while undoing rolls the whole
// revert back.
func RevertConn(ctx context.Context, conn *sql.Conn, spec ApplySpec, versions []int) error {
	if len(versions) == 0 {
		return nil
	}
	byVersion := map[int]Migration{}
	for _, m := range spec.Migrations {
		byVersion[m.Version] = m
	}
	order := append([]int(nil), versions...)
	sort.Sort(sort.Reverse(sort.IntSlice(order)))
	for i, v := range order {
		m, ok := byVersion[v]
		if !ok {
			return fmt.Errorf("%w: version %d is not in this release", ErrNotReversible, v)
		}
		if !HasDown(m.SQL) {
			return fmt.Errorf("%w: version %d", ErrNotReversible, v)
		}
		if i > 0 && order[i-1] == v {
			return fmt.Errorf("%w: %d listed twice", ErrVersion, v)
		}
	}
	spec.OneTransaction = true
	_, err := migrateOnHeldConn(ctx, conn, spec, func(ctx context.Context, provider *goose.Provider) ([]int, error) {
		var done []int
		for _, v := range order {
			if _, err := provider.ApplyVersion(ctx, int64(v), false); err != nil {
				return done, fmt.Errorf("revert %d: %w", v, err)
			}
			done = append(done, v)
		}
		return done, nil
	})
	return err
}

// HasDown reports whether sqlText has a goose Down section that does something. A
// missing section, an empty one, and the "SELECT 1;" placeholder that ensureGoose adds
// all count as no down section.
func HasDown(sqlText string) bool {
	lines := strings.Split(sqlText, "\n")
	start := -1
	for i, line := range lines {
		if gooseAnnotation(line, "Down") {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return false
	}
	var body strings.Builder
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		body.WriteString(trimmed)
		body.WriteByte(' ')
	}
	text := strings.TrimSpace(body.String())
	text = strings.TrimSpace(strings.TrimRight(text, "; "))
	return text != "" && !strings.EqualFold(text, "SELECT 1")
}

// gooseAnnotation reports whether line is the goose annotation "-- +goose <word>".
func gooseAnnotation(line, word string) bool {
	line = strings.TrimSpace(strings.TrimRight(line, "\r"))
	if !strings.HasPrefix(line, "--") {
		return false
	}
	fields := strings.Fields(strings.TrimPrefix(line, "--"))
	return len(fields) == 2 && fields[0] == "+goose" && strings.EqualFold(fields[1], word)
}

// migrationAfterSearchPath, when set, runs after search_path changes and before goose.
// Tests use it to force a preparation failure. Production leaves it nil.
var migrationAfterSearchPath func(context.Context, *sql.Conn) error

// migrateOnHeldConn validates spec, then runs it on one checked-out connection and
// restores search_path before the caller puts it back, including when preparation fails.
// With spec.OneTransaction, run happens inside one transaction that commits only when
// run returns no error; otherwise it rolls back and the returned versions are nil.
func migrateOnHeldConn(ctx context.Context, conn *sql.Conn, spec ApplySpec, run func(context.Context, *goose.Provider) ([]int, error)) ([]int, error) {
	if spec.Owner == "" {
		return nil, fmt.Errorf("%w: owner is required", ErrVersion)
	}
	if spec.Schema != "" && !identName.MatchString(spec.Schema) {
		return nil, fmt.Errorf("%w: schema %q", ErrVersion, spec.Schema)
	}
	if len(spec.Migrations) == 0 {
		return nil, nil
	}
	seen := map[int]bool{}
	for _, m := range spec.Migrations {
		if m.Version < 1 || seen[m.Version] {
			return nil, fmt.Errorf("%w: %d", ErrVersion, m.Version)
		}
		seen[m.Version] = true
		if gooseNoTransaction(m.SQL) {
			return nil, fmt.Errorf("%w: version %d", ErrTransaction, m.Version)
		}
	}
	files, sums, err := gooseFS(spec.Migrations)
	if err != nil {
		return nil, err
	}
	store := &ledgerStore{owner: spec.Owner, dialect: spec.Dialect, checksums: sums}

	if spec.Dialect == "postgres" {
		// One run at a time per schema: the ledger read before and after a run then
		// shows only this run's commits, never another process's.
		key := "togavsu.migrate:" + spec.Schema
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
			return nil, fmt.Errorf("lock migrations: %w", err)
		}
		defer func() {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
		}()
	}
	changed := false
	defer func() {
		if changed {
			_, _ = conn.ExecContext(context.Background(), "RESET search_path")
		}
	}()
	if spec.Schema != "" {
		if _, err := conn.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+spec.Schema); err != nil {
			return nil, err
		}
		if _, err := conn.ExecContext(ctx, "SET search_path TO "+spec.Schema); err != nil {
			return nil, err
		}
		changed = true
		if migrationAfterSearchPath != nil {
			if err := migrationAfterSearchPath(ctx, conn); err != nil {
				return nil, err
			}
		}
	}
	var versions []int
	err = conn.Raw(func(raw any) error {
		dc, ok := raw.(driver.Conn)
		if !ok {
			return fmt.Errorf("db: driver connection is %T", raw)
		}
		state := &heldState{}
		private := sql.OpenDB(&heldConnector{conn: dc, state: state})
		private.SetMaxOpenConns(1)
		private.SetMaxIdleConns(1)
		defer private.Close()
		if err := ensureLedger(ctx, private, store); err != nil {
			return err
		}
		moved, err := store.carryMoved(ctx, private)
		if moved && spec.Renumbered != nil {
			spec.Renumbered()
		}
		if err != nil {
			return err
		}
		var before map[int]bool
		if !spec.OneTransaction {
			before, err = ledgerVersions(ctx, private, store, spec.Schema)
			if err != nil {
				return err
			}
		}
		provider, err := goose.NewProvider("", private, files,
			goose.WithStore(store),
			goose.WithSessionLocker(schemaSession{schema: spec.Schema}),
			goose.WithAllowOutofOrder(pendingReusedVersion(spec, before)),
			goose.WithDisableGlobalRegistry(true),
		)
		if err != nil {
			return err
		}
		if !spec.OneTransaction {
			var runErr error
			versions, runErr = run(ctx, provider)
			if runErr == nil {
				return nil
			}
			// Each migration commits on its own, and a COMMIT whose reply was lost
			// may have gone in. The ledger, not goose's results, says which did.
			after, err := ledgerVersions(ctx, private, store, spec.Schema)
			if err != nil {
				return fmt.Errorf("%w: %w (ledger unreadable: %v)", ErrCommitUnknown, runErr, err)
			}
			versions = versions[:0]
			for _, m := range spec.Migrations {
				if after[m.Version] && !before[m.Version] {
					versions = append(versions, m.Version)
				}
			}
			sort.Ints(versions)
			return runErr
		}
		if err := state.begin(ctx, dc); err != nil {
			return err
		}
		done, runErr := run(ctx, provider)
		if runErr != nil {
			return errors.Join(runErr, state.end(dc, false))
		}
		if err := state.end(dc, true); err != nil {
			// The COMMIT may have reached the server before the error.
			return fmt.Errorf("%w: %w", ErrCommitUnknown, err)
		}
		versions = done
		return nil
	})
	return versions, err
}

// A migration may reuse the vacated version even if the database already ran
// newer SQL. Permit out-of-order application only for that single gap.
func pendingReusedVersion(spec ApplySpec, applied map[int]bool) bool {
	var latest int
	for version := range applied {
		latest = max(latest, version)
	}
	for _, moved := range movedMigrations {
		old := int(moved.from)
		if !moved.reusedFromVersion || moved.owner != spec.Owner || applied[old] || !applied[int(moved.to)] {
			continue
		}
		return onlyMigrationGap(spec.Migrations, applied, old, latest)
	}
	// Main can already have the decision-model migration when the independent
	// portable import migration tail arrives. Only those additive tables may
	// fill the older gaps for that upgrade.
	if spec.Owner != CoreOwner {
		return false
	}
	var decisionModelApplied, portableGap bool
	for _, migration := range spec.Migrations {
		if migration.Name == "2460_keep_existing_decision_model" {
			decisionModelApplied = applied[migration.Version]
		}
		if migration.Version >= latest || applied[migration.Version] {
			continue
		}
		switch migration.Name {
		case "2441_portable_contact_provenance", "2450_portable_document_provenance", "2451_portable_document_versions":
			portableGap = true
		default:
			return false
		}
	}
	return decisionModelApplied && portableGap
}

func onlyMigrationGap(migrations []Migration, applied map[int]bool, old, latest int) bool {
	for _, migration := range migrations {
		if migration.Version < latest && migration.Version != old && !applied[migration.Version] {
			return false
		}
	}
	return true
}

// ledgerVersions reads which of the owner's versions schema_migrations holds. Goose's
// session lock resets search_path when a run ends, so a schema's ledger is found by
// setting it again first.
func ledgerVersions(ctx context.Context, db *sql.DB, store *ledgerStore, schema string) (map[int]bool, error) {
	if schema != "" {
		if _, err := db.ExecContext(ctx, "SET search_path TO "+schema); err != nil {
			return nil, err
		}
	}
	rows, err := store.ListMigrations(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(rows))
	for _, r := range rows {
		out[int(r.Version)] = true
	}
	return out, nil
}

func ensureLedger(ctx context.Context, db *sql.DB, store *ledgerStore) error {
	exists, err := store.TableExists(ctx, db)
	if err != nil || exists {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.CreateVersionTable(ctx, tx); err != nil {
		return err
	}
	if err := store.ensureBaseline(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// heldConnector serves one already checked-out driver connection to a private pool.
type heldConnector struct {
	conn  driver.Conn
	state *heldState
}

func (c *heldConnector) Connect(context.Context) (driver.Conn, error) {
	return &heldConn{raw: c.conn, state: c.state}, nil
}

// heldState is the one outer transaction of a OneTransaction run. While it is open,
// each transaction goose begins is a savepoint inside it.
type heldState struct {
	open bool
	next int
}

func execRaw(ctx context.Context, conn driver.Conn, query string) error {
	e, ok := conn.(driver.ExecerContext)
	if !ok {
		return fmt.Errorf("db: driver connection %T cannot run %q", conn, query)
	}
	_, err := e.ExecContext(ctx, query, nil)
	return err
}

func (s *heldState) begin(ctx context.Context, conn driver.Conn) error {
	if s == nil {
		return errors.New("db: one-transaction run has no state")
	}
	if err := execRaw(ctx, conn, "BEGIN"); err != nil {
		return err
	}
	s.open = true
	return nil
}

// end commits or rolls back the outer transaction. It runs on a context that isn't
// canceled, so a canceled run still rolls back before the session is reused.
func (s *heldState) end(conn driver.Conn, commit bool) error {
	if s == nil || !s.open {
		return nil
	}
	s.open = false
	query := "ROLLBACK"
	if commit {
		query = "COMMIT"
	}
	err := execRaw(context.Background(), conn, query)
	if err != nil && commit {
		_ = execRaw(context.Background(), conn, "ROLLBACK")
	}
	return err
}

// savepointTx is one goose transaction inside the outer transaction.
type savepointTx struct {
	conn driver.Conn
	name string
}

func (t savepointTx) Commit() error {
	return execRaw(context.Background(), t.conn, "RELEASE SAVEPOINT "+t.name)
}

func (t savepointTx) Rollback() error {
	return execRaw(context.Background(), t.conn, "ROLLBACK TO SAVEPOINT "+t.name)
}

func (c *heldConnector) Driver() driver.Driver { return heldDriver{} }

type heldDriver struct{}

func (heldDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("db: migration driver is not opened by name")
}

// heldConn delegates to the checked-out session and refuses to close it.
// Close is a no-op so the private pool cannot return the session to the caller early.
type heldConn struct {
	raw   driver.Conn
	state *heldState
}

func (h *heldConn) Prepare(query string) (driver.Stmt, error) { return h.raw.Prepare(query) }
func (h *heldConn) Close() error                              { return nil }

func (h *heldConn) Begin() (driver.Tx, error) {
	return h.BeginTx(context.Background(), driver.TxOptions{})
}

func (h *heldConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if p, ok := h.raw.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return h.raw.Prepare(query)
}

func (h *heldConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if h.state != nil && h.state.open {
		h.state.next++
		name := "togavsu_step_" + strconv.Itoa(h.state.next)
		if err := execRaw(ctx, h.raw, "SAVEPOINT "+name); err != nil {
			return nil, err
		}
		return savepointTx{conn: h.raw, name: name}, nil
	}
	if b, ok := h.raw.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return h.raw.Begin()
}

func (h *heldConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if e, ok := h.raw.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (h *heldConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := h.raw.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (h *heldConn) Ping(ctx context.Context) error {
	if p, ok := h.raw.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (h *heldConn) CheckNamedValue(v *driver.NamedValue) error {
	if c, ok := h.raw.(driver.NamedValueChecker); ok {
		return c.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func gooseFS(ms []Migration) (fs.FS, map[int64]string, error) {
	files := fstest.MapFS{}
	sums := map[int64]string{}
	for _, m := range ms {
		body := m.SQL
		sum := m.Checksum
		if sum == "" {
			raw := sha256.Sum256([]byte(body))
			sum = hex.EncodeToString(raw[:])
		}
		sums[int64(m.Version)] = sum
		name := fmt.Sprintf("%05d_migration.sql", m.Version)
		files[name] = &fstest.MapFile{Data: []byte(ensureGoose(body))}
	}
	return files, sums, nil
}

func ensureGoose(sqlText string) string {
	if strings.Contains(sqlText, "+goose Up") {
		return sqlText
	}
	return "-- +goose Up\n" + sqlText + "\n-- +goose Down\nSELECT 1;\n"
}

// gooseNoTransaction reports whether goose would disable the per-migration transaction.
// The match follows goose's annotation rule: a full line "-- +goose NO TRANSACTION", case-insensitive,
// with no leading whitespace. Apply rejects that directive before any statement runs.
func gooseNoTransaction(sqlText string) bool {
	for _, line := range strings.Split(sqlText, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		cmd := strings.ReplaceAll(line, "--", "")
		if !strings.Contains(cmd, "+goose") {
			continue
		}
		cmd = strings.Replace(cmd, "+goose", "", 1)
		if strings.Contains(cmd, "+goose") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(cmd), "NO TRANSACTION") {
			return true
		}
	}
	return false
}

// schemaSession pins search_path to the migration connection goose checks out, then resets it.
type schemaSession struct {
	schema string
}

func (s schemaSession) SessionLock(ctx context.Context, conn *sql.Conn) error {
	if s.schema == "" {
		return nil
	}
	if _, err := conn.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+s.schema); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SET search_path TO "+s.schema); err != nil {
		return fmt.Errorf("set search_path: %w", err)
	}
	return nil
}

func (s schemaSession) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	if s.schema == "" {
		return nil
	}
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "RESET search_path")
	return err
}
