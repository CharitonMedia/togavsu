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

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// Two-phase commit for work that spans a module session and a core session.
//
// A module migration runs in a session signed in as the module, and its row in
// core.schema_migrations is written in a session signed in as the core. Both
// transactions are prepared (PREPARE TRANSACTION), then the decision to commit is
// written durably as a row in core.module_two_phase, and only then are both committed
// (COMMIT PREPARED). A merge's relink works the same way, except that its decision row
// is written inside the merge's core transaction, so the core's commit is the decision.
//
// Each prepared transaction's name (gid) is togavsu-2pc.<kind>.<nonce>.<side>.<tag>.<module>:
// kind is mig or relink, nonce ties the parts of one change together and names its
// decision row, side is core or module, tag is the migration version or the core table
// of a relink. When the core starts, ResolvePrepared finishes whatever a stop left
// prepared: a change with a decision row is committed, every other one is rolled back.

const (
	gidPrefix  = "togavsu-2pc"
	kindMig    = "mig"
	kindRelink = "relink"
	sideCore   = "core"
	sideModule = "module"
)

// TwoPhaseRestartMessage is what an admin reads when Postgres runs with
// max_prepared_transactions at 0. The new compose.yaml sets it, so an install still on
// older files stays at 0 through any number of restarts. No quote marks: tests look for
// the text inside JSON.
const TwoPhaseRestartMessage = "The database is missing a setting Togavsu uses to keep modules apart. Restarting Togavsu does not add it on an install with older files. Replace compose.yaml and the deploy files with the ones from the new release, following Upgrade an older install in docs/release/INSTALL.md, then install the module again."

// TwoPhaseNoticeKind is the admin notification kind that carries TwoPhaseRestartMessage.
const TwoPhaseNoticeKind = "module_isolation_restart"

// ErrTwoPhaseOff is a database whose max_prepared_transactions is 0, so module installs
// and migrations can't commit their module and core parts together.
var ErrTwoPhaseOff = errors.New(TwoPhaseRestartMessage)

// ErrWaitsOnCore is module code that waited on a lock the core's own transaction for the
// same change holds. That wait would never end, so the module's statement is stopped.
var ErrWaitsOnCore = errors.New("modules: the module's code waited on the change Togavsu was making, so it was stopped")

// gidParts are the fields of a prepared transaction's name.
type gidParts struct {
	Kind, Nonce, Side, Tag, Module string
}

func (g gidParts) String() string {
	return strings.Join([]string{gidPrefix, g.Kind, g.Nonce, g.Side, g.Tag, g.Module}, ".")
}

// gidFields is how many dot-separated fields a gid has.
var gidFields = len(strings.Split(gidParts{}.String(), "."))

// parseGID reads a gid that gidParts.String wrote; ok is false for any other name.
func parseGID(gid string) (gidParts, bool) {
	f := strings.SplitN(gid, ".", gidFields)
	if len(f) != gidFields || f[zero] != gidPrefix {
		return gidParts{}, false
	}
	g := gidParts{Kind: f[one], Nonce: f[two], Side: f[two+one], Tag: f[two+two], Module: f[gidFields-one]}
	if g.Nonce == "" || g.Module == "" || (g.Kind != kindMig && g.Kind != kindRelink) || (g.Side != sideCore && g.Side != sideModule) {
		return gidParts{}, false
	}
	return g, true
}

// newNonce names one change across its prepared transactions.
func newNonce() (string, error) {
	b := make([]byte, limits().NonceBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// twoPhaseKey is the advisory lock that keeps ResolvePrepared from deciding a module's
// change while a decision for it is being written. Writers take it shared, ResolvePrepared
// takes it alone.
func twoPhaseKey(module string) int64 {
	sum := sha256.Sum256([]byte("togavsu-module-2pc:" + module))
	return int64(binary.BigEndian.Uint64(sum[:]))
}

func decisionKey(nonce string) int64 {
	sum := sha256.Sum256([]byte("togavsu-module-decision:" + nonce))
	return int64(binary.BigEndian.Uint64(sum[:]))
}

// lockDecisionWriter fences recovery of this particular decision through COMMIT.
// Take it after the backup fence and the module lock.
func lockDecisionWriter(ctx context.Context, tx *sql.Tx, nonce string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, decisionKey(nonce))
	return err
}

// TwoPhaseReady reports ErrTwoPhaseOff when Postgres runs with max_prepared_transactions
// at 0. The setting takes effect only when Postgres restarts.
func (s *Schemas) TwoPhaseReady(ctx context.Context) error {
	var raw string
	if s.setting != nil {
		got, err := s.setting(ctx)
		if err != nil {
			return err
		}
		raw = got
	} else if err := s.DB.QueryRowContext(ctx, `SHOW max_prepared_transactions`).Scan(&raw); err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("modules: max_prepared_transactions reads %q: %w", raw, err)
	}
	if n <= zero {
		return ErrTwoPhaseOff
	}
	return nil
}

// decide writes the decision to commit the change named nonce, after checking that
// every gid in gids is prepared. ok is false, with nothing written, when one isn't (a
// ResolvePrepared in another process rolled it back).
func (s *Schemas) decide(ctx context.Context, module, kind, nonce string, gids []string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockModuleDecision(ctx, tx); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, twoPhaseKey(module)); err != nil {
		return false, err
	}
	if err := lockDecisionWriter(ctx, tx, nonce); err != nil {
		return false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_prepared_xacts WHERE database = current_database() AND gid = ANY($1)`, gids).Scan(&n); err != nil {
		return false, err
	}
	if n != len(gids) {
		return false, nil
	}
	if err := recordDecision(ctx, tx, module, kind, nonce, s.now()); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// lockModuleDecision goes before module-specific locks, so a backup can wait for
// existing decisions while the background resolver continues to finish them.
func lockModuleDecision(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, domain.ModuleSnapshotLock)
	return err
}

// recordDecision inserts the decision row in q's transaction.
func recordDecision(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, module, kind, nonce string, at time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO core.module_two_phase (nonce, module_id, kind, decided_at) VALUES ($1, $2, $3, $4)`,
		nonce, module, kind, at.UnixMicro())
	return err
}

// lockOutcome holds a session lock across the decision read and the prepared
// transaction finishes, which PostgreSQL requires outside a transaction.
func (s *Schemas) lockOutcome(ctx context.Context, key int64, wait bool) (*sql.Conn, func(), error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var held bool
	if wait {
		_, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key)
		held = err == nil
	} else {
		err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&held)
	}
	if err != nil {
		discard(conn)
		return nil, nil, err
	}
	if !held {
		_ = conn.Close()
		return nil, nil, nil
	}
	return conn, func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, key); err != nil {
			discard(conn)
			return
		}
		_ = conn.Close()
	}, nil
}

// finishDecision waits for the writer's transaction to end before reading its
// outcome. Recovery takes only this decision's lock: a backup can hold the fence
// while waiting for settlement, and another writer of the same module can hold
// the module lock while waiting for this decision's prepared rows.
func (s *Schemas) finishDecision(ctx context.Context, nonce string, finish func(*sql.Conn, bool) error) (decisionOutcome, error) {
	var out decisionOutcome
	conn, unlock, err := s.lockOutcome(ctx, decisionKey(nonce), true)
	if err != nil {
		return out, err
	}
	defer unlock()
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.module_two_phase WHERE nonce = $1)`, nonce).Scan(&out.committed); err != nil {
		return out, err
	}
	if err := finish(conn, out.committed); err != nil {
		return out, err
	}
	if out.committed {
		if _, err := conn.ExecContext(ctx, `DELETE FROM core.module_two_phase WHERE nonce = $1`, nonce); err != nil {
			log.Printf("modules: remove the decision row of %s: %v", nonce, err)
			out.cleanupErr = err
		}
	}
	return out, nil
}

type decisionOutcome struct {
	committed  bool
	cleanupErr error
}

// undefinedObject is Postgres's 42704, which COMMIT PREPARED and ROLLBACK PREPARED
// answer for a gid that is no longer prepared.
func undefinedObject(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42704"
}

// finishPrepared commits or rolls back the prepared transaction gid that owner prepared,
// on a core session. Only the role that prepared a transaction may finish it, so the
// session takes owner's role for that one statement. COMMIT PREPARED and ROLLBACK
// PREPARED run no module code: a module's deferred triggers ran before PREPARE. A gid
// that is no longer prepared (another finish got there first) counts as done.
func (s *Schemas) finishPrepared(ctx context.Context, gid, owner string, commit bool) error {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return finishOn(ctx, conn, gid, owner, commit)
}

// finishOn runs the prepared transaction command on conn and restores its role.
func finishOn(ctx context.Context, conn *sql.Conn, gid, owner string, commit bool) error {
	var me string
	if err := conn.QueryRowContext(ctx, `SELECT current_user`).Scan(&me); err != nil {
		discard(conn)
		return err
	}
	if owner != me {
		if _, err := conn.ExecContext(ctx, `SET ROLE `+quoteIdent(owner)); err != nil {
			discard(conn)
			return err
		}
	}
	verb := `ROLLBACK PREPARED `
	if commit {
		verb = `COMMIT PREPARED `
	}
	_, err := conn.ExecContext(ctx, verb+quoteLit(gid))
	if owner != me {
		if _, rerr := conn.ExecContext(ctx, `RESET ROLE`); rerr != nil {
			discard(conn)
			if err == nil || undefinedObject(err) {
				return rerr
			}
			return err
		}
	}
	if undefinedObject(err) {
		return nil
	}
	return err
}

// prepared is one row of pg_prepared_xacts with a parsed gid.
type prepared struct {
	GID, Owner string
	Parts      gidParts
}

// listPrepared lists this database's prepared transactions that gidParts names, for
// module only when module isn't "".
func listPrepared(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, module string) ([]prepared, error) {
	rows, err := q.QueryContext(ctx, `SELECT gid, owner FROM pg_prepared_xacts WHERE database = current_database() AND gid LIKE $1 ORDER BY gid`, gidPrefix+".%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prepared
	for rows.Next() {
		var p prepared
		if err := rows.Scan(&p.GID, &p.Owner); err != nil {
			return nil, err
		}
		parts, ok := parseGID(p.GID)
		if !ok || (module != "" && parts.Module != module) {
			continue
		}
		p.Parts = parts
		out = append(out, p)
	}
	return out, rows.Err()
}

// Resolved counts what ResolvePrepared finished.
type Resolved struct {
	Committed, RolledBack int
}

// ResolvePrepared finishes the changes a stop left prepared in this database, module by
// module: every part of a change with a decision row is committed, every part of a change
// without one is rolled back, and decision rows with no part left are removed. It holds
// each module's advisory lock alone while it decides, so a decision being written in
// another session is either seen or comes after. The core runs it when it starts.
func (s *Schemas) ResolvePrepared(ctx context.Context) (Resolved, error) {
	return s.settle(ctx, true)
}

// SettleDecided finishes, during normal operation, what a merge or a migration left
// prepared: the parts of every change that has a decision row are committed, a merge's
// module part with no decision row is rolled back (its merge ended without committing),
// and decision rows with no part left are removed. A migration's part with no decision
// row is left alone, since it may still be on its way to one. A module whose advisory
// lock another session holds (a merge or a decision in progress) is left for the next
// round. The core runs it on its background schedule.
func (s *Schemas) SettleDecided(ctx context.Context) (Resolved, error) {
	return s.settle(ctx, false)
}

// settle is ResolvePrepared when atStart, else SettleDecided.
func (s *Schemas) settle(ctx context.Context, atStart bool) (Resolved, error) {
	var out Resolved
	mods := map[string]bool{}
	all, err := listPrepared(ctx, s.DB, "")
	if err != nil {
		return out, err
	}
	for _, p := range all {
		if atStart || p.Parts.Kind == kindRelink {
			mods[p.Parts.Module] = true
		}
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT module_id FROM core.module_two_phase`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return out, err
		}
		mods[m] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	names := make([]string, zero, len(mods))
	for m := range mods {
		names = append(names, m)
	}
	sort.Strings(names)
	var errs []error
	for _, m := range names {
		got, err := s.resolveModule(ctx, m, atStart)
		out.Committed += got.Committed
		out.RolledBack += got.RolledBack
		if err != nil {
			errs = append(errs, fmt.Errorf("module %s: %w", m, err))
		}
	}
	return out, errors.Join(errs...)
}

// resolveModule settles module's prepared changes. atStart waits for the module's
// advisory lock and rolls back every part with no decision row; otherwise it only tries
// the lock and leaves undecided parts alone.
func (s *Schemas) resolveModule(ctx context.Context, module string, atStart bool) (Resolved, error) {
	var out Resolved
	conn, unlock, err := s.lockOutcome(ctx, twoPhaseKey(module), atStart)
	if err != nil || conn == nil {
		return out, err
	}
	defer unlock()
	parts, err := listPrepared(ctx, conn, module)
	if err != nil {
		return out, err
	}
	byNonce := map[string][]prepared{}
	for _, p := range parts {
		byNonce[p.Parts.Nonce] = append(byNonce[p.Parts.Nonce], p)
	}
	rows, err := conn.QueryContext(ctx, `SELECT nonce FROM core.module_two_phase WHERE module_id = $1`, module)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return out, err
		}
		if _, ok := byNonce[n]; !ok {
			byNonce[n] = nil
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	nonces := make([]string, zero, len(byNonce))
	for nonce := range byNonce {
		nonces = append(nonces, nonce)
	}
	sort.Strings(nonces)
	var errs []error
	for _, nonce := range nonces {
		outcome, err := s.finishDecision(ctx, nonce, func(conn *sql.Conn, commit bool) error {
			// A migration can have prepared its parts before the decision writer takes
			// the module lock. During normal operation leave those parts to the writer.
			var partErrs []error
			parts := byNonce[nonce]
			// Publish a migration's version only after its DDL is committed.
			// GID order puts the core first; if the module cannot settle, the
			// core participant must stay prepared with the durable decision.
			sort.SliceStable(parts, func(i, j int) bool {
				return parts[i].Parts.Side == sideModule && parts[j].Parts.Side != sideModule
			})
			for _, p := range parts {
				if !commit && !atStart && p.Parts.Kind == kindMig {
					continue
				}
				// Foreground recovery may have finished a part since our first list.
				var exists bool
				if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_prepared_xacts WHERE database = current_database() AND gid = $1)`, p.GID).Scan(&exists); err != nil {
					return errors.Join(append(partErrs, err)...)
				}
				if !exists {
					continue
				}
				if err := finishOn(ctx, conn, p.GID, p.Owner, commit); err != nil {
					partErrs = append(partErrs, fmt.Errorf("%s: %w", p.GID, err))
					if commit && p.Parts.Kind == kindMig {
						return errors.Join(partErrs...)
					}
				} else if commit {
					out.Committed++
				} else {
					out.RolledBack++
				}
			}
			return errors.Join(partErrs...)
		})
		if err != nil {
			errs = append(errs, err)
		}
		if outcome.cleanupErr != nil {
			errs = append(errs, outcome.cleanupErr)
		}
	}
	return out, errors.Join(errs...)
}

// waitsOnSQL reports whether backend $1 waits, directly or through other waiting
// sessions, on backend $2.
const waitsOnSQL = `WITH RECURSIVE b(pid) AS (
  SELECT unnest(pg_blocking_pids($1))
  UNION
  SELECT unnest(pg_blocking_pids(b.pid)) FROM b WHERE b.pid <> 0
) SELECT EXISTS (SELECT 1 FROM b WHERE pid = $2)`

// watched runs run, a statement on the module session modPID, while it checks whether that
// session waits on corePID, the core session whose transaction belongs to the same change.
// That wait would never end, because the core session waits for run. When it happens the
// module's statement is cancelled and watched reports ErrWaitsOnCore.
func (s *Schemas) watched(ctx context.Context, corePID, modPID int, run func() error) error {
	done := make(chan struct{})
	var stopped atomic.Bool
	var wg sync.WaitGroup
	wg.Add(one)
	go func() {
		defer wg.Done()
		every, err := time.ParseDuration(strconv.Itoa(int(limits().WaitCheckMillis)) + "ms")
		if err != nil {
			log.Printf("modules: wait_check_millis: %v", err)
			return
		}
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			var waits bool
			if err := s.DB.QueryRowContext(ctx, waitsOnSQL, modPID, corePID).Scan(&waits); err != nil || !waits {
				continue
			}
			stopped.Store(true)
			if _, err := s.DB.ExecContext(ctx, `SELECT pg_cancel_backend($1)`, modPID); err != nil {
				log.Printf("modules: stop a module statement that waits on the core: %v", err)
			}
			return
		}
	}()
	err := run()
	close(done)
	wg.Wait()
	if err != nil && stopped.Load() {
		return fmt.Errorf("%w: %v", ErrWaitsOnCore, err)
	}
	return err
}

// backendPID is the server process of conn's session (or tx's).
func backendPID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int, error) {
	var pid int
	err := q.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid)
	return pid, err
}
