package modules

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// Schemas owns module schemas, their database logins and their migrations (PRD 9.9).
// DB is a pool with no search_path restriction; core tables are named core.<table>.
// Module SQL never runs on DB: it runs in sessions signed in as the module's login
// (sessions.go), opened with the password Provision set or, after a restart, the one
// Password returns from the core's sealed copy.
type Schemas struct {
	DB       *sql.DB
	Now      func() time.Time
	Password PasswordSource

	ss         sessions
	relinkGate sync.RWMutex
	// setting, when set, stands in for SHOW max_prepared_transactions (tests only, since
	// the setting changes only when Postgres restarts).
	setting func(context.Context) (string, error)
	// relinkFinish, when set, stands in for finishPrepared when a merge finishes a
	// module's part (tests only, to make that finish fail).
	relinkFinish func(ctx context.Context, gid, owner string, commit bool) error
}

var (
	// ErrChangedMigration is a migration that already ran and whose text changed.
	ErrChangedMigration = errors.New("modules: a migration that already ran was changed")
	// ErrMissingMigration is a package that drops a migration that already ran.
	ErrMissingMigration = errors.New("modules: a migration that already ran is missing from the package")
	// ErrMigrationFailed is a migration that failed and rolled back.
	ErrMigrationFailed = errors.New("modules: migration failed and rolled back")
)

// Owner is the schema_migrations owner for a module's migrations.
func Owner(module string) string { return SchemaFor(module) }

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func quoteLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// RoleName is the module's database login. Roles are cluster-wide, so the name carries a
// tag of the database too; one firm's database is one install.
func (s *Schemas) RoleName(ctx context.Context, module string) (string, error) {
	return s.roleForSchema(ctx, SchemaFor(module))
}

func (s *Schemas) roleForSchema(ctx context.Context, schema string) (string, error) {
	s.ss.mu.Lock()
	tag := s.ss.tag
	s.ss.mu.Unlock()
	if tag == "" {
		var name string
		if err := s.DB.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil {
			return "", err
		}
		sum := sha256.Sum256([]byte(name))
		tag = hex.EncodeToString(sum[:limits().RoleTagBytes])
		s.ss.mu.Lock()
		s.ss.tag = tag
		s.ss.mu.Unlock()
	}
	return schema + "_" + tag, nil
}

// AsModule runs fn in a read-only transaction in a session signed in as the module's
// login. A module owns its schema and can replace a table with a view or add functions
// and triggers through its login at any time; whatever it put there runs as the module
// when the core reads it (include=, views, holders). The session never belongs to the
// core's role, so RESET ROLE in module code only returns to the module's login. A
// module whose login is off answers ErrLoginOff.
func (s *Schemas) AsModule(ctx context.Context, schema string, fn func(tx *sql.Tx) error) error {
	role, err := s.roleForSchema(ctx, schema)
	if err != nil {
		return err
	}
	conn, err := s.moduleConn(ctx, schema, role)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func randomSecret() (string, error) {
	b := make([]byte, limits().SecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Provision creates (or unlocks) the module's schema and login. The login owns only its
// schema, may reference core record ids for foreign keys, and has no other grant, so it
// can't read core tables or another module's schema. It returns the role and its new
// password, which is handed to the module as a Docker secret.
func (s *Schemas) Provision(ctx context.Context, module string) (role, password string, err error) {
	role, err = s.RoleName(ctx, module)
	if err != nil {
		return "", "", err
	}
	password, err = randomSecret()
	if err != nil {
		return "", "", err
	}
	schema := SchemaFor(module)
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
		return "", "", err
	}
	stmts := []string{}
	if !exists {
		stmts = append(stmts, `CREATE ROLE `+quoteIdent(role)+` LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD `+quoteLit(password))
	} else {
		stmts = append(stmts, `ALTER ROLE `+quoteIdent(role)+` LOGIN PASSWORD `+quoteLit(password))
	}
	stmts = append(stmts,
		`GRANT `+quoteIdent(role)+` TO CURRENT_USER`,
		`CREATE SCHEMA IF NOT EXISTS `+quoteIdent(schema)+` AUTHORIZATION `+quoteIdent(role),
	)
	for i, st := range stmts {
		if _, err := s.DB.ExecContext(ctx, st); err != nil {
			if i > zero {
				s.remember(role, password)
			}
			return "", "", fmt.Errorf("modules: provision %s: %w", module, err)
		}
	}
	s.remember(role, password)
	if err := s.grant(ctx, module, role); err != nil {
		return "", "", err
	}
	return role, password, nil
}

// grant gives the module's login its schema, the objects in it and its few core
// grants. Each statement can run again.
func (s *Schemas) grant(ctx context.Context, module, role string) error {
	schema := SchemaFor(module)
	stmts := []string{
		`GRANT ` + quoteIdent(role) + ` TO CURRENT_USER`,
		`ALTER SCHEMA ` + quoteIdent(schema) + ` OWNER TO ` + quoteIdent(role),
		`REVOKE ALL ON SCHEMA ` + quoteIdent(schema) + ` FROM PUBLIC`,
		`ALTER ROLE ` + quoteIdent(role) + ` SET search_path TO ` + quoteIdent(schema),
		`GRANT USAGE ON SCHEMA core TO ` + quoteIdent(role),
	}
	tables := make([]string, 0, len(coreRecords))
	for _, t := range coreRecords {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	for _, t := range tables {
		// Column-level REFERENCES on id only: enough for a foreign key, no read.
		stmts = append(stmts, `GRANT REFERENCES (id) ON core.`+quoteIdent(t)+` TO `+quoteIdent(role))
	}
	for _, st := range stmts {
		if _, err := s.DB.ExecContext(ctx, st); err != nil {
			return fmt.Errorf("modules: grant %s: %w", module, err)
		}
	}
	return s.giveObjects(ctx, module, schema, role)
}

// giveObjects makes role the owner of every object in schema it doesn't own yet. A
// restore loads the dump without owners or grants, as the core's login, so after one
// the module's tables, views, sequences, functions and types belong to the core.
// Indexes, triggers and a column's sequence follow their table.
func (s *Schemas) giveObjects(ctx context.Context, module, schema, role string) error {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW'
		         WHEN 'f' THEN 'FOREIGN TABLE' WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END,
		       quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
		   AND pg_get_userbyid(c.relowner) <> $2
		   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass
		         AND d.objid = c.oid AND d.deptype IN ('a', 'i', 'e'))
		UNION ALL
		SELECT 'ROUTINE', quote_ident(n.nspname) || '.' || quote_ident(p.proname)
		         || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname = $1 AND pg_get_userbyid(p.proowner) <> $2
		   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass
		         AND d.objid = p.oid AND d.deptype IN ('i', 'e'))
		UNION ALL
		SELECT CASE t.typtype WHEN 'd' THEN 'DOMAIN' ELSE 'TYPE' END,
		       quote_ident(n.nspname) || '.' || quote_ident(t.typname)
		  FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
		 WHERE n.nspname = $1 AND pg_get_userbyid(t.typowner) <> $2
		   AND t.typtype IN ('c', 'd', 'e', 'r') AND t.typelem = 0
		   AND (t.typrelid = 0 OR (SELECT c.relkind FROM pg_class c WHERE c.oid = t.typrelid) = 'c')
		   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass
		         AND d.objid = t.oid AND d.deptype = 'e')`, schema, role)
	if err != nil {
		return fmt.Errorf("modules: grant %s: %w", module, err)
	}
	var stmts []string
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			rows.Close()
			return fmt.Errorf("modules: grant %s: %w", module, err)
		}
		stmts = append(stmts, `ALTER `+kind+` `+name+` OWNER TO `+quoteIdent(role))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("modules: grant %s: %w", module, err)
	}
	for _, st := range stmts {
		if _, err := s.DB.ExecContext(ctx, st); err != nil {
			return fmt.Errorf("modules: grant %s: %w", module, err)
		}
	}
	return nil
}

// Reclaim gives an installed module's login back its schema and grants, without a new
// password, when the schema is there. A restore onto another server brings the schema
// back without the login, since logins live outside the database; Reclaim then makes
// the login again, unable to sign in until the core sets the password its record
// holds (matchLogin). The core runs it for every installed module at start, before an
// admin starts a module a restore stopped.
func (s *Schemas) Reclaim(ctx context.Context, module string) error {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return err
	}
	var roleThere, schemaThere bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1),
		EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $2)`, role, SchemaFor(module)).Scan(&roleThere, &schemaThere); err != nil {
		return err
	}
	if !schemaThere {
		return nil
	}
	if !roleThere {
		for _, st := range []string{
			`CREATE ROLE ` + quoteIdent(role) + ` NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION`,
			`GRANT ` + quoteIdent(role) + ` TO CURRENT_USER`,
		} {
			if _, err := s.DB.ExecContext(ctx, st); err != nil {
				return fmt.Errorf("modules: reclaim %s: %w", module, err)
			}
		}
	}
	return s.grant(ctx, module, role)
}

// RoleExists reports whether the module's login is present.
func (s *Schemas) RoleExists(ctx context.Context, module string) (bool, error) {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return false, err
	}
	var ok bool
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&ok)
	return ok, err
}

// Login turns the module's login on with password, the one the module's record holds,
// so a module record that a restore brought back signs in with what it hands the module.
func (s *Schemas) Login(ctx context.Context, module, password string) error {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `ALTER ROLE `+quoteIdent(role)+` LOGIN PASSWORD `+quoteLit(password)); err != nil {
		return err
	}
	s.remember(role, password)
	return nil
}

// SchemaExists reports whether the module's schema is present (kept data).
func (s *Schemas) SchemaExists(ctx context.Context, module string) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, SchemaFor(module)).Scan(&ok)
	return ok, err
}

// Applied returns the module's recorded migrations: version to checksum.
func (s *Schemas) Applied(ctx context.Context, module string) (map[int]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT version, checksum FROM core.schema_migrations WHERE owner = $1 AND version > 0`, Owner(module))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		out[v] = sum
	}
	return out, rows.Err()
}

// CheckHistory refuses a package whose migrations rewrite or drop one that already ran
// (PRD 6, 9.9). It runs before anything is applied.
func (s *Schemas) CheckHistory(ctx context.Context, module string, ms []db.Migration) error {
	applied, err := s.Applied(ctx, module)
	if err != nil {
		return err
	}
	return CheckChecksums(applied, ms)
}

// CheckChecksums is the checksum rule of CheckHistory with the applied history in hand
// (version to checksum): every applied version must still be in ms with the same
// checksum. New versions are fine.
func CheckChecksums(applied map[int]string, ms []db.Migration) error {
	byVersion := map[int]db.Migration{}
	for _, m := range ms {
		byVersion[m.Version] = m
	}
	versions := make([]int, 0, len(applied))
	for v := range applied {
		versions = append(versions, v)
	}
	sort.Ints(versions)
	for _, v := range versions {
		m, ok := byVersion[v]
		if !ok {
			return fmt.Errorf("%w: version %d", ErrMissingMigration, v)
		}
		if m.Checksum != applied[v] {
			return fmt.Errorf("%w: %s", ErrChangedMigration, m.Name)
		}
	}
	return nil
}

// upSection drops a goose Down section, so only the Up statements run.
func upSection(sqlText string) string {
	var out []string
	for _, line := range strings.Split(sqlText, "\n") {
		if strings.EqualFold(strings.TrimSpace(strings.ReplaceAll(line, "--", "")), "+goose down") {
			break
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// Migrate applies every migration not yet recorded, in order, each in its own
// transaction, in a session signed in as the module's login with search_path set to its
// schema; the core.schema_migrations row is written in a core session and both commit
// together (twophase.go). A failure rolls that migration back and stops; earlier
// migrations of the same run stay applied, which expand-then-contract keeps compatible
// with the running version (PRD 9.9). A module whose login is off (disabled) has it
// turned on for the run and off again after, since only a signed-in session can migrate.
func (s *Schemas) Migrate(ctx context.Context, module, role string, ms []db.Migration) (int, error) {
	// A previous process may have recorded a migration before its DDL settled.
	// Never report an install/update complete while such a decision is pending.
	if err := s.settleMigrationBeforeRetry(ctx, module); err != nil {
		return 0, err
	}
	if err := s.CheckHistory(ctx, module, ms); err != nil {
		return 0, err
	}
	applied, err := s.Applied(ctx, module)
	if err != nil {
		return 0, err
	}
	var todo []db.Migration
	for _, m := range ms {
		if _, ok := applied[m.Version]; !ok {
			todo = append(todo, m)
		}
	}
	if len(todo) == zero {
		return zero, s.settleMigrationBeforeRetry(ctx, module)
	}
	if err := s.TwoPhaseReady(ctx); err != nil {
		return zero, err
	}
	var canLogin bool
	if err := s.DB.QueryRowContext(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`, role).Scan(&canLogin); err != nil {
		return zero, fmt.Errorf("modules: read the login of %s: %w", module, err)
	}
	if !canLogin {
		if err := s.Unlock(ctx, module); err != nil {
			return zero, err
		}
		defer func() {
			if err := s.Lock(context.WithoutCancel(ctx), module); err != nil {
				log.Printf("modules: turn the login of %s off again after its migrations: %v", module, err)
			}
		}()
	}
	ran := zero
	for _, m := range todo {
		if err := s.applyOne(ctx, module, role, m); err != nil {
			return ran, err
		}
		ran++
	}
	return ran, nil
}

// settleMigrationBeforeRetry attempts normal decision recovery without rolling
// back undecided migration participants. If another worker holds the recovery
// lock, or settlement cannot finish, the retry must not report success.
func (s *Schemas) settleMigrationBeforeRetry(ctx context.Context, module string) error {
	pending := func() (bool, error) {
		var found bool
		err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.module_two_phase WHERE module_id = $1 AND kind = $2)`, module, kindMig).Scan(&found)
		return found, err
	}
	found, err := pending()
	if err != nil || !found {
		return err
	}
	if _, err := s.resolveModule(ctx, module, false); err != nil {
		return err
	}
	found, err = pending()
	if err != nil {
		return err
	}
	if found {
		return fmt.Errorf("modules: migration settlement for %s is still pending; retry after recovery", module)
	}
	return nil
}

// migrationLock is the advisory lock that runs one module's migrations one at a time.
func migrationLock(module string) int64 {
	sum := sha256.Sum256([]byte("togavsu-module-migrations:" + module))
	return int64(binary.BigEndian.Uint64(sum[:]))
}

// applyOne runs m in a module session and records it in a core session, under the
// module's migration lock (held by the core transaction), and commits both with
// two-phase commit: the module part and the core part are prepared, the decision is
// written to core.module_two_phase, then both are committed. Any failure before the
// decision rolls back whatever was prepared, so a failed migration leaves no prepared
// transaction and no schema_migrations row. A failure after the decision leaves the
// rest for SettleDecided on the core's background schedule, or for ResolvePrepared
// when the core next starts.
func (s *Schemas) applyOne(ctx context.Context, module, role string, m db.Migration) error {
	if err := s.TwoPhaseReady(ctx); err != nil {
		return err
	}
	clean := context.WithoutCancel(ctx)
	core, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	coreOpen := false
	defer func() {
		if coreOpen {
			endTx(core)
		} else {
			_ = core.Close()
		}
	}()
	if _, err := core.ExecContext(ctx, `BEGIN`); err != nil {
		discard(core)
		return err
	}
	coreOpen = true
	if _, err := core.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock(module)); err != nil {
		return err
	}
	var done bool
	if err := core.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.schema_migrations WHERE owner = $1 AND version = $2)`, Owner(module), m.Version).Scan(&done); err != nil {
		return err
	}
	if done {
		return nil
	}
	corePID, err := backendPID(ctx, core)
	if err != nil {
		return err
	}
	schema := SchemaFor(module)
	mod, err := s.moduleConn(ctx, schema, role)
	if err != nil {
		return err
	}
	modOpen := false
	defer func() {
		if modOpen {
			endTx(mod)
		} else {
			_ = mod.Close()
		}
	}()
	if _, err := mod.ExecContext(ctx, `BEGIN`); err != nil {
		discard(mod)
		return err
	}
	modOpen = true
	if _, err := mod.ExecContext(ctx, `SET LOCAL search_path TO `+quoteIdent(schema)); err != nil {
		return err
	}
	modPID, err := backendPID(ctx, mod)
	if err != nil {
		return err
	}
	if err := s.watched(ctx, corePID, modPID, func() error {
		_, err := mod.ExecContext(ctx, upSection(m.SQL))
		return err
	}); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrMigrationFailed, m.Name, err)
	}
	nonce, err := newNonce()
	if err != nil {
		return err
	}
	tag := strconv.Itoa(m.Version)
	modGID := gidParts{Kind: kindMig, Nonce: nonce, Side: sideModule, Tag: tag, Module: module}.String()
	coreGID := gidParts{Kind: kindMig, Nonce: nonce, Side: sideCore, Tag: tag, Module: module}.String()
	var coreUser string
	if err := core.QueryRowContext(ctx, `SELECT current_user`).Scan(&coreUser); err != nil {
		return err
	}
	var tried []prepared
	undo := func(err error) error {
		for _, p := range tried {
			if ferr := s.finishPrepared(clean, p.GID, p.Owner, false); ferr != nil {
				log.Printf("modules: roll back %s after a failed migration: %v", p.GID, ferr)
			}
		}
		return err
	}
	tried = append(tried, prepared{GID: modGID, Owner: role})
	if _, err := mod.ExecContext(ctx, `PREPARE TRANSACTION `+quoteLit(modGID)); err != nil {
		return undo(fmt.Errorf("%w: %s: %v", ErrMigrationFailed, m.Name, err))
	}
	modOpen = false
	if _, err := core.ExecContext(ctx, `INSERT INTO core.schema_migrations (owner, version, checksum, applied_at) VALUES ($1, $2, $3, $4)`,
		Owner(module), m.Version, m.Checksum, s.now().UnixMicro()); err != nil {
		return undo(err)
	}
	tried = append(tried, prepared{GID: coreGID, Owner: coreUser})
	if _, err := core.ExecContext(ctx, `PREPARE TRANSACTION `+quoteLit(coreGID)); err != nil {
		return undo(err)
	}
	coreOpen = false
	ok, decisionErr := s.decide(ctx, module, kindMig, nonce, []string{modGID, coreGID})
	if !ok {
		if decisionErr != nil {
			return undo(decisionErr)
		}
		return undo(fmt.Errorf("%w: %s: another Togavsu process rolled it back", ErrMigrationFailed, m.Name))
	}
	return s.finishMigration(clean, module, m, nonce, tried, decisionErr)
}

// finishMigration settles a migration after its decision writer tried COMMIT.
// decisionErr can be a lost answer even when the decision committed.
func (s *Schemas) finishMigration(ctx context.Context, module string, m db.Migration, nonce string, parts []prepared, decisionErr error) error {
	var recorded bool
	outcome, err := s.finishDecision(ctx, nonce, func(conn *sql.Conn, commit bool) error {
		if !commit && decisionErr != nil {
			// A resolver that committed our parts may already have removed the
			// decision. Its migration record survives that cleanup.
			err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.schema_migrations WHERE owner = $1 AND version = $2 AND checksum = $3)`,
				Owner(module), m.Version, m.Checksum).Scan(&recorded)
			if err != nil || recorded {
				return err
			}
		}
		for _, p := range parts {
			if err := finishOn(ctx, conn, p.GID, p.Owner, commit || decisionErr == nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("modules: migration %s of %s couldn't be settled and Togavsu retries settlement: %w", m.Name, module, errors.Join(decisionErr, err))
	}
	if outcome.committed || recorded {
		return nil
	}
	return decisionErr
}

func (s *Schemas) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// afterNoLogin, set only by tests, runs in Lock between turning the login off and
// ending the module's sessions.
var afterNoLogin func(module string)

// Lock turns off the module's login and ends its sessions; the schema stays, so a
// reinstall picks it up (uninstall with Keep data).
func (s *Schemas) Lock(ctx context.Context, module string) error {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `ALTER ROLE `+quoteIdent(role)+` NOLOGIN`); err != nil {
		return err
	}
	s.forget(role)
	if afterNoLogin != nil {
		afterNoLogin(module)
	}
	_, err = s.DB.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = $1`, role)
	return err
}

// Unlock turns the module's login back on with its current password, undoing Lock
// when a Delete data backup fails.
func (s *Schemas) Unlock(ctx context.Context, module string) error {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `ALTER ROLE `+quoteIdent(role)+` LOGIN`)
	return err
}

// Drop deletes the module's schema, its migration records and its login. The caller has
// already confirmed and backed up (Service.Uninstall).
func (s *Schemas) Drop(ctx context.Context, module string) error {
	role, err := s.RoleName(ctx, module)
	if err != nil {
		return err
	}
	if err := s.Lock(ctx, module); err != nil && !isUndefinedRole(err) {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, st := range []string{
		`DROP SCHEMA IF EXISTS ` + quoteIdent(SchemaFor(module)) + ` CASCADE`,
	} {
		if _, err := tx.ExecContext(ctx, st); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM core.schema_migrations WHERE owner = $1`, Owner(module)); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
		return err
	}
	if exists {
		for _, st := range []string{`DROP OWNED BY ` + quoteIdent(role), `DROP ROLE ` + quoteIdent(role)} {
			if _, err := tx.ExecContext(ctx, st); err != nil {
				return err
			}
		}
	}
	s.forget(role)
	return tx.Commit()
}

func isUndefinedRole(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42704"
}

// coreLink is one module column that points at a core table's id.
type coreLink struct {
	Schema, Table, Column string
	PrimaryKey            bool
}

func (s *Schemas) links(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, coreTable string) ([]coreLink, error) {
	rows, err := q.QueryContext(ctx, `
SELECT n.nspname, c.relname, a.attname,
       EXISTS (SELECT 1 FROM pg_constraint pk WHERE pk.conrelid = c.oid AND pk.contype = 'p' AND pk.conkey = con.conkey)
FROM pg_constraint con
JOIN pg_class c ON c.oid = con.conrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_class t ON t.oid = con.confrelid
JOIN pg_namespace tn ON tn.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = con.conkey[1]
WHERE con.contype = 'f' AND tn.nspname = 'core' AND t.relname = $1 AND n.nspname LIKE 'mod\_%'
ORDER BY n.nspname, c.relname, a.attname`, coreTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coreLink
	for rows.Next() {
		var l coreLink
		if err := rows.Scan(&l.Schema, &l.Table, &l.Column, &l.PrimaryKey); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// moduleForSchema maps mod_<id> back to the installed module id.
func (s *Schemas) moduleForSchema(ctx context.Context, schema string) string {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM core.modules`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && SchemaFor(id) == schema {
				return id
			}
		}
	}
	return strings.TrimPrefix(schema, "mod_")
}

// Holders names the modules whose rows point at core record id in coreTable. A core
// record they point to can't be hard-deleted (ON DELETE RESTRICT); the core shows these
// names (PRD 9.9).
func (s *Schemas) Holders(ctx context.Context, coreTable string, id domain.ID) ([]string, error) {
	links, err := s.links(ctx, s.DB, coreTable)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range links {
		var hit bool
		q := `SELECT EXISTS (SELECT 1 FROM ` + quoteIdent(l.Schema) + `.` + quoteIdent(l.Table) + ` WHERE ` + quoteIdent(l.Column) + ` = $1)`
		err := s.AsModule(ctx, l.Schema, func(tx *sql.Tx) error { return tx.QueryRowContext(ctx, q, string(id)).Scan(&hit) })
		switch {
		case errors.Is(err, ErrLoginOff):
			// A module whose login is off (disabled, or uninstalled with its data kept)
			// can't be read as itself. Its table is read as the module's role from a
			// core session when that read can run none of the module's code; when it
			// can't be read that way, its rows may still point at the record, so it
			// counts as holding it.
			got, safe, perr := s.plainHolds(ctx, l, id)
			if perr != nil {
				return nil, perr
			}
			hit = got || !safe
		case err != nil:
			return nil, err
		}
		if hit {
			mod := s.moduleForSchema(ctx, l.Schema)
			if !seen[mod] {
				seen[mod] = true
				out = append(out, mod)
			}
		}
	}
	return out, nil
}

// plainReadSQL reports whether a plain SELECT of column $3 of table $2 in schema $1, with
// a built-in equality operator, runs none of the module's code: the table is an ordinary
// table (no view, no partitioned or foreign table), row level security is off, the
// column has a built-in base type, and no index expression, partial index predicate or
// extended statistics expression is there for the planner to evaluate. Triggers, rules
// on other commands, defaults and checks don't run for a SELECT, and only a superuser
// can add operator classes, access methods or types to pg_catalog.
const plainReadSQL = `SELECT EXISTS (
SELECT 1 FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attname = $3 AND NOT a.attisdropped
JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
JOIN pg_catalog.pg_namespace tn ON tn.oid = t.typnamespace
WHERE n.nspname = $1 AND c.relname = $2
  AND c.relkind = 'r' AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity
  AND t.typtype = 'b' AND tn.nspname = 'pg_catalog'
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid AND (i.indexprs IS NOT NULL OR i.indpred IS NOT NULL))
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_statistic_ext x WHERE x.stxrelid = c.oid AND x.stxexprs IS NOT NULL))`

// plainHolds reads an ordinary table only for a disabled, drained module.
// ErrLoginOff also covers an incorrect password for an enabled login, which
// cannot use this fallback. The relation is locked under the module role and
// the catalog check repeated before executing any SELECT on its data.
func (s *Schemas) plainHolds(ctx context.Context, l coreLink, id domain.ID) (hit, safe bool, err error) {
	role, err := s.roleForSchema(ctx, l.Schema)
	if err != nil {
		return false, false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()
	offline := func() (bool, error) {
		if _, err := tx.ExecContext(ctx, `SELECT pg_catalog.pg_stat_clear_snapshot()`); err != nil {
			return false, err
		}
		var off bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1 AND NOT rolcanlogin)
            AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity WHERE usename = $1)`, role).Scan(&off)
		return off, err
	}
	off, err := offline()
	if err != nil || !off {
		return false, false, err
	}
	if err := tx.QueryRowContext(ctx, plainReadSQL, l.Schema, l.Table, l.Column).Scan(&safe); err != nil || !safe {
		return false, false, err
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE `+quoteIdent(role)); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && (pg.Code == "42704" || pg.Code == "42501") {
			return false, false, nil
		}
		return false, false, err
	}
	for _, st := range []string{`SET LOCAL search_path TO pg_catalog`, `SET LOCAL constraint_exclusion TO off`} {
		if _, err := tx.ExecContext(ctx, st); err != nil {
			return false, false, err
		}
	}
	rel := quoteIdent(l.Schema) + "." + quoteIdent(l.Table)
	// SHARE ROW EXCLUSIVE conflicts with index creation, RLS/DDL changes,
	// and concurrent writes. NOWAIT fails closed rather than blocking a merge.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE ONLY `+rel+` IN SHARE ROW EXCLUSIVE MODE NOWAIT`); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && (pg.Code == "55P03" || pg.Code == "42P01" || pg.Code == "42501" || pg.Code == "42809") {
			return false, false, nil
		}
		return false, false, err
	}
	off, err = offline()
	if err != nil || !off {
		return false, false, err
	}
	if err := tx.QueryRowContext(ctx, plainReadSQL, l.Schema, l.Table, l.Column).Scan(&safe); err != nil || !safe {
		return false, false, err
	}
	q := `SELECT EXISTS (SELECT 1 FROM ONLY ` + rel + ` WHERE ` + quoteIdent(l.Column) + ` OPERATOR(pg_catalog.=) $1)`
	if err := tx.QueryRowContext(ctx, q, string(id)).Scan(&hit); err != nil {
		return false, false, err
	}
	return hit, true, nil
}

// DeleteBlocked turns the foreign-key error Postgres raises when a core record with
// module rows is deleted into a conflict that names the module.
func (s *Schemas) DeleteBlocked(ctx context.Context, err error) (error, bool) {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23503" {
		return err, false
	}
	var schema string
	qerr := s.DB.QueryRowContext(ctx, `SELECT n.nspname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid
JOIN pg_namespace n ON n.oid = c.relnamespace WHERE con.conname = $1 AND n.nspname LIKE 'mod\_%' LIMIT 1`, pg.ConstraintName).Scan(&schema)
	if qerr != nil {
		return err, false
	}
	return domain.Conflict("module " + s.moduleForSchema(ctx, schema) + " has rows linked to this record, so it can't be deleted"), true
}

// Relinked is how many rows of one module a Relink moved. Pending reports
// whether any of the merge's module participants still needs settlement.
type Relinked struct {
	Module  string
	Rows    int
	Pending func() bool
}

// relinkPart is one module's prepared share of a relink.
type relinkPart struct {
	gid, role, nonce string
}

// Relink moves module rows from one core record to another as a core merge does (PRD
// 9.9), and reports the rows it moved per module, in module order. tx is the merge's
// transaction, which audit.WithTx opened. Each module's rows are changed in a session
// signed in as the module's login, so a trigger it added runs as the module and RESET
// ROLE there never reaches the core's role. That session's transaction is prepared, its
// decision row is written in tx, and once tx has committed or rolled back the module's
// part follows it (audit.OnFinish); a stop in between is settled by ResolvePrepared.
// Before any module code runs, tx locks the merged record's row, which the merge goes on
// to write, so module code can't hold a lock the merge needs; module code that waits on
// tx instead is stopped and the merge refused (ErrWaitsOnCore). An extension row keyed by
// the record can't be moved onto a record that already has one; the merge is refused
// naming the module. A module whose login is off refuses the merge if a
// reference exists or its absence cannot be verified safely.
func (s *Schemas) Relink(ctx context.Context, tx *sql.Tx, coreTable string, from, to domain.ID) ([]Relinked, error) {
	links, err := s.links(ctx, tx, coreTable)
	if err != nil || len(links) == zero {
		return nil, err
	}
	if err := s.TwoPhaseReady(ctx); err != nil {
		return nil, err
	}
	if err := lockModuleDecision(ctx, tx); err != nil {
		return nil, err
	}
	ctx, release, err := s.EnterRelinkGate(ctx, true)
	if err != nil {
		return nil, err
	}
	var parts []relinkPart
	var settled atomic.Bool
	if !audit.OnFinish(ctx, tx, func(ctx context.Context) {
		defer release()
		settled.Store(s.finishRelink(ctx, parts))
	}) {
		release()
		return nil, errors.New("modules: a relink runs only inside the merge's audit.WithTx transaction")
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM core.`+quoteIdent(coreTable)+` WHERE id = $1 FOR UPDATE`, string(from)); err != nil {
		return nil, err
	}
	corePID, err := backendPID(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Relinked
	for start := zero; start < len(links); {
		end := start + one
		for end < len(links) && links[end].Schema == links[start].Schema {
			end++
		}
		schema := links[start].Schema
		mod := s.moduleForSchema(ctx, schema)
		got, part, err := s.relinkModule(ctx, tx, corePID, mod, coreTable, links[start:end], from, to)
		if part.gid != "" {
			parts = append(parts, part)
		}
		if err != nil {
			return nil, err
		}
		if part.gid != "" {
			out = append(out, Relinked{Module: mod, Rows: got, Pending: func() bool { return !settled.Load() }})
		}
		start = end
	}
	return out, nil
}

// relinkModule moves one module's rows in a session signed in as the module and prepares
// that transaction, writing its decision row in tx. part names the prepared transaction
// once PREPARE was tried, so a failure still rolls it back.
func (s *Schemas) relinkModule(ctx context.Context, tx *sql.Tx, corePID int, mod, coreTable string, links []coreLink, from, to domain.ID) (rows int, part relinkPart, err error) {
	schema := links[zero].Schema
	role, err := s.roleForSchema(ctx, schema)
	if err != nil {
		return zero, part, err
	}
	// Shared, so ResolvePrepared waits for this merge before it decides the module.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, twoPhaseKey(mod)); err != nil {
		return zero, part, err
	}
	conn, err := s.moduleConn(ctx, schema, role)
	if errors.Is(err, ErrLoginOff) {
		for _, link := range links {
			hit, safe, checkErr := s.plainHolds(ctx, link, from)
			if checkErr != nil {
				return zero, part, checkErr
			}
			if hit || !safe {
				return zero, part, domain.Conflict("module " + mod + " is turned off and may have rows linked to this record; turn it on before merging")
			}
		}
		return zero, part, nil
	}
	if err != nil {
		return zero, part, err
	}
	open := false
	defer func() {
		if open {
			endTx(conn)
		} else {
			_ = conn.Close()
		}
	}()
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		discard(conn)
		return zero, part, err
	}
	open = true
	modPID, err := backendPID(ctx, conn)
	if err != nil {
		return zero, part, err
	}
	for _, l := range links {
		target := quoteIdent(l.Schema) + `.` + quoteIdent(l.Table)
		if l.PrimaryKey {
			var both bool
			q := `SELECT EXISTS (SELECT 1 FROM ` + target + ` WHERE ` + quoteIdent(l.Column) + ` = $1) AND EXISTS (SELECT 1 FROM ` + target + ` WHERE ` + quoteIdent(l.Column) + ` = $2)`
			if err := s.watched(ctx, corePID, modPID, func() error {
				return conn.QueryRowContext(ctx, q, string(from), string(to)).Scan(&both)
			}); err != nil {
				return zero, part, relinkRefusal(mod, err)
			}
			if both {
				return zero, part, domain.Conflict("module " + mod + " has an extension row on both records; resolve it in the module before merging")
			}
		}
		var n int64
		if err := s.watched(ctx, corePID, modPID, func() error {
			res, err := conn.ExecContext(ctx, `UPDATE `+target+` SET `+quoteIdent(l.Column)+` = $1 WHERE `+quoteIdent(l.Column)+` = $2`, string(to), string(from))
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err
		}); err != nil {
			return zero, part, relinkRefusal(mod, err)
		}
		rows += int(n)
	}
	nonce, err := newNonce()
	if err != nil {
		return zero, part, err
	}
	if err := lockDecisionWriter(ctx, tx, nonce); err != nil {
		return zero, part, err
	}
	part = relinkPart{gid: gidParts{Kind: kindRelink, Nonce: nonce, Side: sideModule, Tag: coreTable, Module: mod}.String(), role: role, nonce: nonce}
	if err := s.watched(ctx, corePID, modPID, func() error {
		_, err := conn.ExecContext(ctx, `PREPARE TRANSACTION `+quoteLit(part.gid))
		return err
	}); err != nil {
		return zero, part, relinkRefusal(mod, err)
	}
	open = false
	if err := recordDecision(ctx, tx, mod, kindRelink, nonce, s.now()); err != nil {
		return zero, part, err
	}
	return rows, part, nil
}

// relinkRefusal names the module whose code stopped a relink.
func relinkRefusal(mod string, err error) error {
	if errors.Is(err, ErrWaitsOnCore) {
		return domain.Conflict("module " + mod + " waited on this merge while its rows were moved, so the merge was stopped; nothing was changed")
	}
	return fmt.Errorf("modules: move the rows of module %s: %w", mod, err)
}

// finishRelink settles each prepared participant using the durable decision.
// Unresolved participants are left for SettleDecided or ResolvePrepared.
func (s *Schemas) finishRelink(ctx context.Context, parts []relinkPart) bool {
	settled := true
	for _, p := range parts {
		out, err := s.finishDecision(ctx, p.nonce, func(conn *sql.Conn, commit bool) error {
			if s.relinkFinish != nil {
				return s.relinkFinish(ctx, p.gid, p.role, commit)
			}
			return finishOn(ctx, conn, p.gid, p.role, commit)
		})
		if err = errors.Join(err, out.cleanupErr); err != nil {
			settled = false
			log.Printf("modules: finish %s: %v. Togavsu retries settlement in the background", p.gid, err)
		}
	}
	return settled
}
