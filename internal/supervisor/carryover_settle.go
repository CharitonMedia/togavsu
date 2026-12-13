package supervisor

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Settling a bring-back's write before the cores start.
//
// A core rebuilds the trust balances from the ledger when it starts, and raises its
// below-zero flags, notifications and email then. A core that started while a
// bring-back's write could still change the ledger (a write session still open, or a step
// still prepared) would keep balances that miss what that write then commits. So the
// cores a bring-back stopped start again only once its write is settled, in every path:
// after the write, after a write that failed, at startup and on the scheduled retry.
//
// Settled means the database shows no session of the write (application_name
// togavsu-carry-<job>, or that name and a hyphen for a session of one of its steps), no
// transaction it prepared, and the commit record was read (Carryover.outcome). To get
// there the supervisor ends every session of the write that is still there
// (CarryDB.EndWrite): its psql has returned, or the supervisor restarted, so nothing
// more of the write comes through it, and ending it ends its transaction. A step saved
// as committing is then committed with COMMIT PREPARED, and any other transaction the
// write prepared is rolled back with ROLLBACK PREPARED (CarryDB.EndPrepared). Only then
// is the outcome recorded, the module logins turned back on and the cores started
// (startJobCores, the one way they start).
//
// When the database can't be reached to settle the write, the cores stay stopped (a
// core can't run without the database anyway) and the logins stay off. The supervisor
// keeps trying on its schedule, with no limit, and the admin gets one notice for the
// job (CarryJob.HeldNotice).

// carryHeldError is a core start held back because the job's write couldn't be settled:
// the database couldn't be reached to end its sessions, settle what it prepared or read
// its commit record.
type carryHeldError struct{ cause error }

func (e *carryHeldError) Error() string {
	return "the database can't be reached to confirm the bring-back's write ended, so the core stays stopped: " + e.cause.Error()
}

func (e *carryHeldError) Unwrap() error { return e.cause }

// carryHeldMsg begins the line a job gets while its cores wait for the database.
const carryHeldMsg = "Togavsu can't reach the database to confirm the write ended, so the core stays stopped and the module logins stay off until it can. It keeps trying, and starts the core once the database answers. Cause: "

// startJobCores is the one way the cores a bring-back stopped start again. The caller
// read the job's outcome already. It settles the job's write first (outcome): no session
// of it left, nothing it prepared left, and its commit record read. When that can't be
// done it starts nothing and returns a carryHeldError; the caller keeps the job's
// Restart mark and the scheduled retry tries again. Then it starts each core on Stopped
// and waits for it to be healthy (startCores).
func (c *Carryover) startJobCores(ctx context.Context, job *CarryJob) error {
	if len(job.Stopped) == 0 || c.Runtime == nil {
		return nil
	}
	if _, err := c.outcome(ctx, job); err != nil {
		return &carryHeldError{cause: err}
	}
	return c.startCores(ctx, job.Stopped)
}

// holdCores keeps a job's cores stopped and its logins off while its write can't be
// settled: it marks the cores owed (Restart, when the job stopped any), keeps the
// scheduled retry on, and tells the admin once for the job (HeldNotice). The caller saves
// the job.
func (c *Carryover) holdCores(job *CarryJob, cause error) {
	if len(job.Stopped) > 0 {
		job.Restart = true
	}
	c.restarts.Store(true)
	if job.HeldNotice {
		return
	}
	job.HeldNotice = true
	body := "Togavsu is finishing a bring-back from carry-over " + job.SetID + ", but it can't reach the database to confirm the write ended."
	if len(job.Stopped) > 0 {
		body += " Togavsu stays stopped until the database answers, so no trust balance is rebuilt while the write could still change the ledger. It keeps trying, and starts again once the database answers."
	} else {
		body += " It keeps trying, and finishes once the database answers."
	}
	if cause != nil {
		body += " Cause: " + Scrub(cause.Error())
	}
	c.notify("Togavsu is finishing a bring-back", body)
}

// carryWithLine adds line to a job's error.
func carryWithLine(msg, line string) string {
	return strings.TrimSpace(msg + " " + line)
}

// buildCarryEndWrite signals every session of name's write in this database to end (a
// session named name, or name and a hyphen: a session of one of its steps), and lists
// each one it found with whether PostgreSQL took the signal: "<pid> true" or "<pid> false".
func buildCarryEndWrite(name string) string {
	return carrySession + "SELECT a.pid::text || ' ' || pg_catalog.pg_terminate_backend(a.pid)::text FROM pg_catalog.pg_stat_activity a\n" +
		"WHERE a.datname = current_database() AND a.pid <> pg_catalog.pg_backend_pid() AND (a.application_name = " + carryLiteral(name) +
		" OR starts_with(a.application_name, " + carryLiteral(name+"-") + "));\n"
}

// EndWrite ends every session of job's write still in the database and returns once
// none is left: see CarryDB. A session PostgreSQL took the signal for is waited for
// however long it takes to close. One it refuses to end on two reads in a row fails the
// call, and the caller tries again on its schedule.
func (p PsqlCarry) EndWrite(ctx context.Context, job string) error {
	name := carryWriteName(job)
	refused := map[string]bool{}
	for {
		out, stderr, err := p.run(ctx, buildCarryEndWrite(name))
		if err != nil {
			return fmt.Errorf("carry-over write sessions: psql: %w: %s", err, carryPsqlError(stderr))
		}
		left, still := 0, map[string]bool{}
		for _, line := range strings.Split(out, "\n") {
			pid, took, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			left++
			if took == "true" {
				continue
			}
			if refused[pid] {
				return fmt.Errorf("carry-over write sessions: the database refused to end the write's session %s", pid)
			}
			still[pid] = true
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
