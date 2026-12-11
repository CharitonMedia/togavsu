package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/ledgerseal"
)

// Module logins during a bring-back.
//
// A bring-back stops every core, but a module runs in a separate container with a
// separate database login, and a module that keeps running could move a parent record into a
// walled matter between the recheck and the write. So once the cores have stopped the
// job turns off the login of every role that owns a schema in the core database (each
// module's role owns its schema) and the core's role, ends the sessions they hold, and
// turns the logins back on before it starts the cores again (Carryover.run). The job
// saves the list before it turns any login off, so a supervisor that restarts mid-job
// turns them back on (Carryover.Recover).

// carryLoginsMsg begins the line a job gets when the logins it turned off can't be
// turned back on yet.
const carryLoginsMsg = "Togavsu couldn't turn the database logins of the core and modules back on yet, so they can't reach the database. It keeps trying. Cause: "

// cutLogins turns off the logins a bring-back cuts while the cores are stopped. It
// saves the list on the job with save before it turns any off, so a supervisor that
// restarts mid-job turns them back on; when that save fails it turns nothing off. Any
// error fails the job with nothing written, and the job turns back on whatever is on
// its list (restoreLogins).
func (c *Carryover) cutLogins(ctx context.Context, job *CarryJob, save func() error) error {
	roles, err := c.DB.LoginRoles(ctx)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't read which database logins to turn off while the core was stopped. Cause: %w", err)
	}
	if len(roles) == 0 {
		return nil
	}
	job.LockedRoles = roles
	if err := save(); err != nil {
		job.LockedRoles = nil
		return fmt.Errorf("Togavsu couldn't save which database logins it was about to turn off. Cause: %w", err)
	}
	if err := c.DB.CutLogins(ctx, roles); err != nil {
		return fmt.Errorf("Togavsu couldn't turn off the modules' database logins while the core was stopped. Cause: %w", err)
	}
	return nil
}

// restoreLogins turns back on the logins on the job's list. Once they are on it clears
// the list and saves the job with save (nil saves nothing). When they can't be turned
// on the list stays and the supervisor tries again on its schedule (RetryRestarts);
// when only the save fails the next try finds them on and saves the job then.
func (c *Carryover) restoreLogins(ctx context.Context, job *CarryJob, save func() error) error {
	if len(job.LockedRoles) == 0 {
		return nil
	}
	if err := c.DB.RestoreLogins(ctx, job.LockedRoles); err != nil {
		c.restarts.Store(true)
		c.log().Warn("carry-over: database logins not turned back on", "carryover", job.SetID, "job", job.ID, "error", Scrub(err.Error()))
		return err
	}
	job.LockedRoles = nil
	if save != nil {
		if err := save(); err != nil {
			c.restarts.Store(true)
		}
	}
	return nil
}

// jobSaver saves the job as it reads when called.
func (c *Carryover) jobSaver(job *CarryJob) func() error {
	return func() error {
		err := c.Store.PutJob(job.SetID, *job)
		if err != nil {
			c.log().Warn("carry-over: job state not saved", "carryover", job.SetID, "job", job.ID, "error", Scrub(err.Error()))
		}
		return err
	}
}

// retryJob finishes what an ended job left open: it turns back on the logins it turned
// off, then, for a finished job, starts the cores it stopped (restartJob). The cores
// wait for the logins, since the core's role is among them.
func (c *Carryover) retryJob(ctx context.Context, job CarryJob) error {
	if len(job.LockedRoles) > 0 {
		if err := c.restoreLogins(ctx, &job, c.jobSaver(&job)); err != nil {
			return fmt.Errorf("carry-over %s job %s: turn database logins back on: %w", job.SetID, job.ID, err)
		}
		c.notify("Database logins are back on", "Togavsu turned the database logins of the core and modules back on after a bring-back from carry-over "+job.SetID+".")
	}
	if job.Restart && job.Status != "running" {
		return c.restartJob(ctx, job)
	}
	return nil
}

// carryCutPause is the wait between two reads of the sessions CutLogins ended, while
// they close.
const carryCutPause = 100 * time.Millisecond

// carryCutRefusals is how many reads in a row may find PostgreSQL refusing to end the
// same session before CutLogins gives up on it. A session it signalled is waited for
// with no limit; only a refusal ends the wait.
const carryCutRefusals = 5

// carryRoleList is roles as an SQL list of literals.
func carryRoleList(roles []string) string {
	lits := make([]string, len(roles))
	for i, r := range roles {
		lits[i] = carryLiteral(r)
	}
	return strings.Join(lits, ", ")
}

// buildCarryLoginRoles is the read of the roles to cut: roles that can log in, are no
// superuser and own a schema in this database, and app, never the role the session runs as.
func buildCarryLoginRoles(app string) string {
	owner := "EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n WHERE n.nspowner = r.oid)"
	if app != "" {
		owner = "(" + owner + " OR r.rolname = " + carryLiteral(app) + ")"
	}
	return carrySession + "SELECT coalesce(json_agg(r.rolname::text ORDER BY r.rolname), '[]') FROM pg_catalog.pg_roles r\n" +
		"WHERE r.rolcanlogin AND NOT r.rolsuper AND r.rolname <> session_user AND r.rolname <> current_user AND " + owner + ";\n"
}

// LoginRoles lists the roles a bring-back turns off: see CarryDB.
func (p PsqlCarry) LoginRoles(ctx context.Context) ([]string, error) {
	out, stderr, err := p.run(ctx, buildCarryLoginRoles(p.App))
	if err != nil {
		return nil, fmt.Errorf("carry-over logins: psql: %w: %s", err, carryPsqlError(stderr))
	}
	var roles []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &roles); err != nil {
		return nil, fmt.Errorf("carry-over logins: %w", err)
	}
	return roles, nil
}

// buildCarryCut turns the logins of roles off in one transaction.
func buildCarryCut(roles []string) string {
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN;\n")
	for _, r := range roles {
		s.WriteString("ALTER ROLE " + ledgerseal.QuoteIdent(r) + " NOLOGIN;\n")
	}
	s.WriteString("COMMIT;\n")
	return s.String()
}

// buildCarryEnd signals every session roles hold on this database to end, and lists
// each one it found with whether PostgreSQL took the signal: "<pid> t" or "<pid> f".
func buildCarryEnd(roles []string) string {
	return carrySession + "SELECT a.pid::text || ' ' || pg_catalog.pg_terminate_backend(a.pid)::text FROM pg_catalog.pg_stat_activity a\n" +
		"WHERE a.datname = current_database() AND a.pid <> pg_catalog.pg_backend_pid() AND a.usename IN (" + carryRoleList(roles) + ");\n"
}

// CutLogins turns off the login of each role, then ends their sessions on this
// database and reads again until none is left. A session PostgreSQL took the signal
// for is waited for however long it takes to close; a session it refuses to end
// carryCutRefusals reads in a row fails the cut. The caller turns the logins back on
// either way (RestoreLogins).
func (p PsqlCarry) CutLogins(ctx context.Context, roles []string) error {
	if len(roles) == 0 {
		return nil
	}
	if _, stderr, err := p.run(ctx, buildCarryCut(roles)); err != nil {
		return fmt.Errorf("carry-over logins off: psql: %w: %s", err, carryPsqlError(stderr))
	}
	refused := map[string]int{}
	for {
		out, stderr, err := p.run(ctx, buildCarryEnd(roles))
		if err != nil {
			return fmt.Errorf("carry-over sessions: psql: %w: %s", err, carryPsqlError(stderr))
		}
		left, still := 0, map[string]int{}
		for _, line := range strings.Split(out, "\n") {
			pid, took, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			left++
			if took == "t" {
				continue
			}
			still[pid] = refused[pid] + 1
			if still[pid] >= carryCutRefusals {
				return fmt.Errorf("carry-over sessions: the database refused to end a module's session %d times", still[pid])
			}
		}
		if left == 0 {
			return nil
		}
		refused = still
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(carryCutPause):
		}
	}
}

// buildCarryLocked reads which of roles exist and can't log in now.
func buildCarryLocked(roles []string) string {
	return carrySession + "SELECT coalesce(json_agg(r.rolname::text ORDER BY r.rolname), '[]') FROM pg_catalog.pg_roles r\n" +
		"WHERE NOT r.rolcanlogin AND r.rolname IN (" + carryRoleList(roles) + ");\n"
}

// buildCarryRestore turns the logins of roles back on in one transaction.
func buildCarryRestore(roles []string) string {
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN;\n")
	for _, r := range roles {
		s.WriteString("ALTER ROLE " + ledgerseal.QuoteIdent(r) + " LOGIN;\n")
	}
	s.WriteString("COMMIT;\n")
	return s.String()
}

// RestoreLogins turns the login of each role back on. It reads first which of them
// exist and can't log in, so a role dropped since is skipped and one already back on
// is left alone; calling it again changes nothing.
func (p PsqlCarry) RestoreLogins(ctx context.Context, roles []string) error {
	if len(roles) == 0 {
		return nil
	}
	out, stderr, err := p.run(ctx, buildCarryLocked(roles))
	if err != nil {
		return fmt.Errorf("carry-over logins on: psql: %w: %s", err, carryPsqlError(stderr))
	}
	var locked []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &locked); err != nil {
		return fmt.Errorf("carry-over logins on: %w", err)
	}
	if len(locked) == 0 {
		return nil
	}
	if _, stderr, err := p.run(ctx, buildCarryRestore(locked)); err != nil {
		return fmt.Errorf("carry-over logins on: psql: %w: %s", err, carryPsqlError(stderr))
	}
	return nil
}
