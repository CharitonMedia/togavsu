package modules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Prepared transactions and sessions that aren't Togavsu's own two-phase work.

// CarryPrefix starts the name of every prepared transaction a bring-back (carry-over)
// writes (togavsu-carry-<job>-w<n>-<i>) and the application_name of every session it
// writes in (togavsu-carry-<job>); the supervisor names them (carryWriteName).
const CarryPrefix = "togavsu-carry-"

// carryOpenSQL counts the bring-back's prepared transactions and sessions in this
// database. pg_prepared_xacts is readable by every role, and pg_stat_activity shows
// every session's application_name to every role.
const carryOpenSQL = `SELECT
  (SELECT COUNT(*) FROM pg_catalog.pg_prepared_xacts WHERE database = current_database() AND starts_with(gid, $1))
+ (SELECT COUNT(*) FROM pg_catalog.pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND starts_with(application_name, $1))`

// CarryOverOpen reports whether a bring-back is still writing to the database q reads:
// a transaction it prepared, or a session it writes in, is there.
func CarryOverOpen(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	var n int64
	if err := q.QueryRowContext(ctx, carryOpenSQL, CarryPrefix).Scan(&n); err != nil {
		return false, fmt.Errorf("modules: look for a bring-back that is still writing: %w", err)
	}
	return n > int64(zero), nil
}

// WaitCarryOver returns once no bring-back is writing to the database q reads, so the
// core computes trust balances and runs the below-zero check over every ledger row the
// bring-back wrote. It looks again every carry_wait_check_millis, with no overall limit,
// and logs once that it is waiting. It returns early only when ctx ends or a check fails.
func WaitCarryOver(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, logf func(string, ...any), verify func(context.Context) (bool, error)) error {
	every, err := time.ParseDuration(strconv.Itoa(int(limits().CarryWaitCheckMillis)) + "ms")
	if err != nil {
		return fmt.Errorf("modules: carry_wait_check_millis: %w", err)
	}
	logged := false
	for {
		open, err := CarryOverOpen(ctx, q)
		if err != nil {
			return err
		}
		if open && verify != nil {
			open, err = verify(ctx)
			if err != nil {
				return err
			}
		}
		if !open {
			if logged {
				logf("core: the bring-back finished; starting")
			}
			return nil
		}
		if !logged {
			logf("core: waiting for a bring-back from a backup to finish writing before trust balances are computed")
			logged = true
		}
		t := time.NewTimer(every)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// StrayPreparedNoticeKind is the admin notification kind that names a module whose own
// prepared transaction Togavsu rolled back.
const StrayPreparedNoticeKind = "module_prepared_rolled_back"

// strayPreparedMessage is the notice an admin reads for module.
func strayPreparedMessage(module string) string {
	return "Module " + module + " left a database transaction prepared, which held locks that nothing would release. Togavsu rolled it back. If this keeps happening, ask the module's maker about it."
}

// ownPrepared reports whether gid is a name Togavsu gives a prepared transaction: a
// two-phase change's (togavsu-2pc.) or a bring-back's (togavsu-carry-). Those are
// settled by ResolvePrepared and SettleDecided, and by the supervisor.
func ownPrepared(gid string) bool {
	return strings.HasPrefix(gid, gidPrefix+".") || strings.HasPrefix(gid, CarryPrefix)
}

// RollbackStray rolls back every prepared transaction in this database that a module's
// login prepared under a name Togavsu doesn't give (ownPrepared). Module code can
// PREPARE its own transaction, which would keep its locks with nothing left to commit
// it. It returns the modules it rolled back for, in order. A transaction that ended by
// itself after the list was read counts as rolled back.
func (s *Schemas) RollbackStray(ctx context.Context) ([]string, error) {
	return s.rollbackStray(ctx, false)
}

func (s *Schemas) rollbackStray(ctx context.Context, atStart bool) ([]string, error) {
	owners, err := s.moduleRoles(ctx)
	if err != nil || len(owners) == zero {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT gid, owner FROM pg_catalog.pg_prepared_xacts WHERE database = current_database() ORDER BY gid`)
	if err != nil {
		return nil, err
	}
	type stray struct{ gid, owner, module string }
	var found []stray
	for rows.Next() {
		var gid, owner string
		if err := rows.Scan(&gid, &owner); err != nil {
			rows.Close()
			return nil, err
		}
		if mod, ok := owners[owner]; ok && (!ownPrepared(gid) || (atStart && strings.HasPrefix(gid, CarryPrefix))) {
			found = append(found, stray{gid, owner, mod})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var mods []string
	var errs []error
	for _, p := range found {
		if err := s.finishPrepared(ctx, p.gid, p.owner, false); err != nil {
			errs = append(errs, fmt.Errorf("roll back %s of module %s: %w", p.gid, p.module, err))
			continue
		}
		if !seen[p.module] {
			seen[p.module] = true
			mods = append(mods, p.module)
		}
	}
	sort.Strings(mods)
	return mods, errors.Join(errs...)
}

// moduleRoles maps each module's database login to the module, for every module in
// core.modules whatever its status.
func (s *Schemas) moduleRoles(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, db_role FROM core.modules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type mod struct{ id, role string }
	var all []mod
	for rows.Next() {
		var m mod
		if err := rows.Scan(&m.id, &m.role); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range all {
		if m.role != "" {
			out[m.role] = m.id
		}
		role, err := s.RoleName(ctx, m.id)
		if err != nil {
			return nil, err
		}
		out[role] = m.id
	}
	return out, nil
}

// rollbackStray is RollbackStray followed by one notice to each active admin per module
// it rolled back for. An admin who still has an unread notice for that module gets no
// second one.
func (s *Service) rollbackStray(ctx context.Context, atStart bool) error {
	mods, rerr := s.schemas.rollbackStray(ctx, atStart)
	if len(mods) == zero {
		return rerr
	}
	log.Printf("modules: rolled back transactions these modules left prepared: %s", strings.Join(mods, ", "))
	admins, err := s.activeAdmins(ctx)
	if err != nil {
		return errors.Join(rerr, err)
	}
	for _, m := range mods {
		msg := strayPreparedMessage(m)
		for _, u := range admins {
			id, err := domain.NewID()
			if err != nil {
				return errors.Join(rerr, err)
			}
			if _, err := s.d.DB.ExecContext(ctx, `INSERT INTO core.notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
SELECT $1, $2, $2, $3, $4, $5, $6, $7, NULL, 0
WHERE NOT EXISTS (SELECT 1 FROM core.notifications WHERE kind = $5 AND user_id = $4 AND title = $6 AND read_at = 0)`,
				string(id), domain.UnixMicroUTC(s.now()), string(domain.SystemUserID), u, StrayPreparedNoticeKind, msg, "/admin?tab=modules"); err != nil {
				return errors.Join(rerr, err)
			}
		}
	}
	return rerr
}

// SettlePrepared is the background schedule's pass over prepared transactions: it
// finishes merges and migrations whose decision is recorded (SettleDecided) and rolls
// back what a module prepared on its own (RollbackStray), telling the admins.
func (s *Service) SettlePrepared(ctx context.Context) error {
	res, serr := s.schemas.SettleDecided(ctx)
	if res.Committed > zero || res.RolledBack > zero {
		log.Printf("modules: finished prepared module work: %d committed, %d rolled back", res.Committed, res.RolledBack)
	}
	return errors.Join(serr, s.rollbackStray(ctx, false))
}
