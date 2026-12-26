package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const updateCleanupTimeout = 30 * time.Second

// Release is one signed core image advertised by the release index.
type Release struct {
	Image   string
	Version string
}

// Registry returns the newest core release. An empty index URL is not a
// permission to install an unsigned image.
type Registry interface {
	Latest(ctx context.Context) (Release, error)
}

// SignatureVerifier checks the Togavsu release key. A missing key rejects
// the image.
type SignatureVerifier interface {
	Verify(ctx context.Context, image string) error
}

// Migrator applies the new image's migrations. ran is true when a migration
// was applied, including a migration that later failed.
type Migrator interface {
	Apply(ctx context.Context, image string) (ran bool, err error)
}

// MigrationReverter undoes migrations an update applied, with the down sections in
// the new image, in one transaction. It returns ErrMigrationNotReversible, having
// changed nothing, when one of them has no down section. name is the one-shot
// container to use, already in the update journal.
type MigrationReverter interface {
	Revert(ctx context.Context, image, name string, versions []int) error
}

// revertRunner is a MigrationReverter that reports its one-shot's container ID
// before the undo starts. Docker saves that container's log under its ID, so
// Recover reads a removed undo's report by the journaled ID.
type revertRunner interface {
	RunRevert(ctx context.Context, image, name string, versions []int, created func(id string) error) error
}

// ContainerInfo is one container the supervisor started or found.
type ContainerInfo struct {
	ID      string
	Name    string
	Image   string
	Labels  map[string]string
	Aliases []string
	State   string
	Running bool
}

// Runtime is the Docker socket, held only by the supervisor.
type Runtime interface {
	ListCores(ctx context.Context) ([]ContainerInfo, error)
	ListAllCores(ctx context.Context) ([]ContainerInfo, error)
	Inspect(ctx context.Context, id string) (ContainerInfo, error)
	Pull(ctx context.Context, image string) error
	StartCore(ctx context.Context, image, name string) (ContainerInfo, error)
	Start(ctx context.Context, id string) error
	WaitHealthy(ctx context.Context, id string, timeout time.Duration) error
	Stop(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	StartModule(ctx context.Context, name string) error
	StopModule(ctx context.Context, name string) error
}

// ProxySwitcher points Caddy at the new core.
type ProxySwitcher interface {
	Switch(ctx context.Context, upstream string) error
}

// UpdateResult is the outcome of one update attempt.
type UpdateResult struct {
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	From         string `json:"from,omitempty"`
	To           string `json:"to,omitempty"`
	BackupID     string `json:"backup_id,omitempty"`
	MigrationRan bool   `json:"migration_ran"`
	Restored     bool   `json:"restored"`
	Rollback     string `json:"rollback,omitempty"`
	StopError    string `json:"stop_error,omitempty"`
}

// Updater runs the nightly swap. It refuses a bad signature or health check
// and leaves the previous core running.
type Updater struct {
	PublicDemo DemoCheck
	Now        func() time.Time
	Window     Window
	Paused     bool
	// Live, when set, gives the current window and pause from the admin
	// page and replaces Window and Paused.
	Live     func(context.Context) ScheduleSettings
	Registry Registry
	Verifier SignatureVerifier
	Runtime  Runtime
	Migrator Migrator
	Backup   func(ctx context.Context, reason string) (BackupMeta, error)
	// Reverter undoes the migrations of an update that stopped after they
	// committed. The previous core keeps serving while it runs, and rows written
	// since stay.
	Reverter MigrationReverter
	// Restore puts the pre-update backup back when the migrations can't be
	// undone in place. It must stop every core first (Operations.RestoreForUpdate),
	// so nothing writes while the dump loads. Changes made after the backup are
	// lost.
	Restore func(ctx context.Context, id string) error
	// RestoreBegun reports the status of a restore a failed update already ran for
	// a backup (Operations.UpdateRestoreStatus). It is checked before every restore,
	// so a restore the update journal failed to record isn't run again.
	RestoreBegun  func(backupID string) (status string, found bool, err error)
	Proxy         ProxySwitcher
	Notify        func(ctx context.Context, subject, body string)
	Ledger        *Ledger
	HealthTimeout time.Duration
	Journal       *UpdateJournal
	UpstreamFile  string

	// startedMu guards startedOp, the update whose new core this supervisor asked
	// Docker to start, for an Updater with no journal.
	startedMu sync.Mutex
	startedOp string
}

type migrationStatus struct {
	Known bool
	Ran   bool
	// Applied lists the versions the run committed, when the image reports them.
	Applied        []int
	Name           string
	ID             string
	CleanupPending bool
}

// migrationStep journals a step of the migrate one-shot before it is taken. Its
// "migration_reported" step carries what core migrate reported, before the container
// (and with it the log) is removed; an error there stops the update.
type migrationStep func(phase string, st migrationStatus) error

type migrationRunner interface {
	RunMigration(ctx context.Context, image, name string, before migrationStep) (migrationStatus, error)
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

// Apply checks the window, signature, backup, migration, health, and proxy
// switch, in that order.
func (u *Updater) Apply(ctx context.Context, force bool) (UpdateResult, error) {
	if err := refusePublicDemo(ctx, u.PublicDemo, false); err != nil {
		return UpdateResult{Status: "refused", Reason: err.Error()}, err
	}
	now := u.now()
	window, paused := u.Window, u.Paused
	if !force && u.Live != nil {
		cur := u.Live(ctx)
		window, paused = cur.Schedule.Window, cur.Paused
	}
	if !force && paused {
		return UpdateResult{Status: "refused", Reason: "paused"}, ErrUpdatesPaused
	}
	if !force && !window.Contains(now) {
		return UpdateResult{Status: "refused", Reason: "outside_window"}, ErrOutsideWindow
	}
	if u.Registry == nil || u.Verifier == nil || u.Runtime == nil || u.Proxy == nil {
		return UpdateResult{Status: "refused", Reason: "not_configured"}, ErrReleaseIndexUnconfigured
	}
	if err := u.Recover(ctx); err != nil {
		return UpdateResult{Status: "refused", Reason: "cleanup_unreconciled", Rollback: "cleanup_unreconciled"}, err
	}
	current, err := u.servingCore(ctx)
	if err != nil {
		return UpdateResult{Status: "refused", Reason: "proxy_unknown"}, err
	}
	release, err := u.Registry.Latest(ctx)
	if err != nil {
		return UpdateResult{Status: "refused", From: current.Image}, err
	}
	curVer := versionOf(current)
	if release.Version != "" && curVer != "" {
		if !newer(release.Version, curVer) {
			return UpdateResult{Status: "up_to_date", From: curVer, To: release.Version}, nil
		}
	} else if release.Image == "" || release.Image == current.Image {
		return UpdateResult{Status: "up_to_date", From: current.Image, To: release.Image}, nil
	}
	if err := ImmutableImage(release.Image); err != nil {
		u.notify(ctx, "Update refused: no image digest in the release", "The release index named the new core image without a fixed digest, so Togavsu didn't install it. The current version is still running.")
		return UpdateResult{Status: "refused", Reason: "digest", From: current.Image, To: release.Image}, err
	}
	if err := u.Verifier.Verify(ctx, release.Image); err != nil {
		u.record("update", map[string]string{"status": "refused", "reason": "signature", "image": release.Image})
		// A missing release key is the known pending state of an install
		// without signed releases (AC-016). It is refused and recorded, and
		// it does not mail the admin every night.
		if errors.Is(err, ErrReleaseKeyUnconfigured) {
			return UpdateResult{Status: "refused", Reason: "not_configured", From: current.Image, To: release.Image}, err
		}
		u.notify(ctx, "Update refused: signature check failed", "The new core image didn't pass the signature check against the Togavsu release key, so Togavsu didn't install it. The current version is still running.")
		return UpdateResult{Status: "refused", Reason: "signature", From: current.Image, To: release.Image}, ErrSignature
	}
	if err := u.Runtime.Pull(ctx, release.Image); err != nil {
		u.notify(ctx, "Update refused: download failed", "The new core image passed its signature check, but Togavsu couldn't download it. The current version is still running.")
		return UpdateResult{Status: "refused", Reason: "pull", From: current.Image, To: release.Image}, err
	}
	// Nothing changes before the pre-update backup exists, so a failure after it
	// can always be rolled back to it.
	if u.Backup == nil {
		return UpdateResult{Status: "refused", Reason: "backup", From: current.Image, To: release.Image}, ErrBackupUnconfigured
	}
	meta, err := u.Backup(ctx, reasonPreUpdate)
	if err != nil || meta.ID == "" {
		if err == nil {
			err = ErrBackupUnconfigured
		}
		u.notify(ctx, "Update refused: pre-update backup failed", "Togavsu backs up the database before every update. That backup failed, so the update didn't start. The current version is still running.")
		return UpdateResult{Status: "refused", Reason: "backup", From: current.Image, To: release.Image}, err
	}
	backupID := meta.ID
	ran := false
	if u.Migrator == nil {
		u.abort(ctx, backupID, backupID, ran, nil, nil, "migrator", release.Image)
		return UpdateResult{Status: "refused", Reason: "migrator", From: current.Image, To: release.Image, BackupID: backupID}, ErrMigratorUnconfigured
	}
	opID := backupID
	if opID == "" {
		opID, err = newBackupID(u.now())
		if err != nil {
			return UpdateResult{Status: "refused", Reason: "migration", From: current.Image, To: release.Image}, err
		}
	}
	st, err := u.runMigration(ctx, opID, backupID, release.Image, current)
	ran = st.Known && st.Ran
	applied := st.Applied
	if ran && err == nil {
		// Journal the committed versions now (a Docker migrator already did, before
		// removing its container), so a supervisor that stops before the update
		// settles still knows what to undo. Each later step replaces the reason, or
		// drops the hold once the rollback ran or the update completed.
		u.holdRollbackFor(opID, backupID, ran, applied, release.Image, "interrupted", false)
	}
	if !st.CleanupPending && errors.Is(err, ErrMigrationUnknown) {
		// Docker already removed the migration one-shot. Resolve any recoverable
		// report and finish the rollback now, while the update gate is held.
		target := st.ID
		if target == "" {
			target = st.Name
		}
		if _, absent := u.inspectFresh(target); errors.Is(absent, ErrNotFound) {
			var logs string
			if r, ok := u.Runtime.(savedLogReader); ok && st.ID != "" {
				logs, _ = r.SavedLog(st.ID, logLabelMigrate)
			}
			known := completeMigrateReport(logs)
			if known {
				st = migrationReport(st.Name, st.ID, logs)
			}
			needsRollback := !known || st.Ran
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status, rec.Phase, rec.Cleanup = "failed", "failed", ""
				rec.ReportRead = true
				rec.MigrationRan = "unknown"
				if known {
					rec.MigrationRan = strconv.FormatBool(st.Ran)
				}
				rec.RollbackPending = needsRollback
				rec.RollbackApplied = st.Applied
				rec.RollbackReason, rec.RollbackImage, rec.BackupID = "migration", release.Image, backupID
			})
			if !needsRollback {
				u.notify(ctx, "Update stopped: database migration failed", "The migration report confirms no database changes. The current version is still running.")
			}
			rolled := u.abort(ctx, opID, backupID, needsRollback, st.Applied, nil, "migration", release.Image)
			_ = u.finalize(opID, "failed", "failed")
			return mergeRollback(UpdateResult{Status: "refused", Reason: "migration", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: known && st.Ran}, rolled, err)
		}
	}
	if st.CleanupPending || errors.Is(err, ErrMigrationUnknown) {
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "running"
			rec.Phase = "migration_unknown"
			rec.Cleanup = "migration"
			rec.MigrationName = st.Name
			rec.MigrationID = st.ID
			rec.MigrationRan = "unknown"
			rec.BackupID = backupID
			rec.CurrentID = current.ID
			rec.CurrentName = current.Name
		})
		cause := "the container that ran its database changes couldn't be removed"
		if errors.Is(err, ErrMigrationUnknown) {
			cause = "Togavsu couldn't tell whether its database changes finished"
		}
		body := "Togavsu stopped the update to " + release.Image + " because " + cause + ". The current version is still running. Togavsu removes that container the next time the supervisor starts and before the next update."
		if ran {
			// The migrations committed. Recover undoes them once the container is
			// confirmed gone and the update is marked failed.
			u.holdRollbackFor(opID, backupID, ran, applied, release.Image, "migration", false)
			body += " The update's database changes went in. Togavsu undoes them once that container is gone, and emails you what it did."
		} else if !st.Known {
			// The outcome is unknown, so the changes may have gone in. Togavsu can't
			// tell which ones to undo; going back is the admin's call.
			body += " Some of the update's database changes may have gone in. Before it removes that container, Togavsu reads the report in it. If the report lists changes that went in, Togavsu undoes them and emails you what it did. If not, Togavsu can't tell which went in"
			if backupID != "" {
				body += ", so it restores backup " + backupID + ", taken just before the update, and emails you what it did. Togavsu is down while it loads, and changes made since that backup are lost; the safety backup Togavsu takes just before the restore keeps them."
			} else {
				body += ", and it has no pre-update backup, so it leaves the database as it is."
			}
		}
		u.notify(ctx, "Update needs attention: database change container not removed", body)
		_ = u.note(opID, func(rec *updateIntent) { rec.UnknownNoticeSent = true })
		return UpdateResult{Status: "refused", Reason: "migration", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran, Rollback: "cleanup_unreconciled"}, err
	}
	if err != nil {
		if !ran {
			u.notify(ctx, "Update stopped: database migration failed", "Togavsu stopped the update to "+release.Image+" because its database changes failed before any went in, so the database is as it was. The current version is still running; nothing else needs doing. Cause: "+Scrub(err.Error()))
		}
		reason := "migration"
		if errors.Is(err, ErrMigrationNotJournaled) {
			reason = "journal"
		}
		rolled := u.abort(ctx, opID, backupID, ran, applied, nil, reason, release.Image)
		var cerr error
		if errors.Is(err, ErrMigrationNotJournaled) && !u.reportHandled(opID) {
			// The report is in no journal record, so the container that holds it stays
			// for Recover to read.
			cerr = errors.New("core migrate's report isn't in the update journal")
		} else {
			cerr = u.confirmMigrationGone(opID, st)
		}
		if cerr != nil {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status = "running"
				rec.Phase = cleanupPhase(rec.Phase)
				rec.Cleanup = "migration"
				rec.Finished = time.Time{}
			})
		} else if rolled.Mode == "cleanup_unreconciled" {
			_ = u.keepPending(opID, "migration", "migration_cleanup")
		} else {
			_ = u.finalize(opID, "failed", "failed")
		}
		return mergeRollback(UpdateResult{Status: "refused", Reason: "migration", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran}, rolled, err)
	}
	nextName, err := nextCoreName(u.now())
	if err != nil {
		rolled := u.abort(ctx, opID, backupID, ran, applied, nil, "start", release.Image)
		_ = u.finalize(opID, "failed", "failed")
		return mergeRollback(UpdateResult{Status: "refused", Reason: "start", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran}, rolled, err)
	}
	next, err := u.startCandidate(ctx, opID, release.Image, nextName, current, backupID)
	if err != nil {
		startReason := "start"
		if errors.Is(err, ErrUpdateJournal) {
			startReason = "journal"
		}
		// The new core has to be gone before its database changes are undone, or it
		// could keep working against a schema that is being taken out from under it.
		cerr := u.confirmCandidateGone(opID, next)
		if cerr != nil {
			_ = u.keepPending(opID, "replacement", "candidate_cleanup")
			if next.Name != "" || next.ID != "" {
				_ = u.note(opID, func(rec *updateIntent) {
					if next.ID != "" {
						rec.NextID = next.ID
					}
					if next.Name != "" {
						rec.NextName = next.Name
					}
				})
			}
		}
		rolled := u.abort(ctx, opID, backupID, ran, applied, cerr, startReason, release.Image)
		if cerr == nil {
			_ = u.finalize(opID, "failed", "failed")
		}
		if !ran && startReason == "journal" {
			u.notify(ctx, "Update stopped: update records not written", "Togavsu stopped the update to "+release.Image+" because it couldn't write its update records, so it didn't start the new core. The current version is still running. Cause: "+Scrub(err.Error()))
		} else if !ran {
			u.notify(ctx, "Update stopped: new core didn't start", "The new core container didn't start. The current version is still running.")
		}
		return mergeRollback(UpdateResult{Status: "refused", Reason: startReason, From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran}, rolled, err)
	}
	timeout := u.HealthTimeout
	if timeout == 0 {
		timeout = time.Minute
	}
	if err := u.Runtime.WaitHealthy(ctx, next.ID, timeout); err != nil {
		rolled := u.abort(ctx, opID, backupID, ran, applied, confirmAbsent(next.ID, logLabelCore, u.Runtime), "health", release.Image)
		if rolled.Mode == "cleanup_unreconciled" {
			_ = u.keepPending(opID, "replacement", "candidate_started")
		} else {
			_ = u.finalize(opID, "failed", "failed")
		}
		if !ran {
			u.notify(ctx, "Update stopped: new core failed its health check", "The new core started but failed its health check. The current version is still running.")
		}
		return mergeRollback(UpdateResult{Status: "refused", Reason: "health", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran, Rollback: rolled.Mode}, rolled, ErrHealth)
	}
	upstream := next.Name + ":8080"
	if err := u.note(opID, func(rec *updateIntent) {
		rec.Status = "running"
		rec.Phase = "switch_intended"
		// From here Caddy may send requests to the new core, so a supervisor that
		// stops now must not undo its changes by itself.
		if rec.RollbackPending {
			rec.RollbackMayHaveServed = true
		}
		rec.SwitchTo = upstream
		rec.NextID = next.ID
		rec.NextName = next.Name
		rec.CurrentID = current.ID
		rec.CurrentName = current.Name
		rec.BackupID = backupID
	}); err != nil {
		return UpdateResult{Status: "refused", Reason: "proxy", From: current.Image, To: release.Image, BackupID: backupID}, err
	}
	switchErr := u.Proxy.Switch(ctx, upstream)
	if errors.Is(switchErr, ErrProxyUnreconciled) {
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "running"
			rec.Phase = "proxy_unreconciled"
			rec.Cleanup = "proxy_unreconciled"
			rec.SwitchTo = upstream
			rec.NextID = next.ID
			rec.NextName = next.Name
		})
		served := mayHaveServed(switchErr)
		u.holdRollback(opID, backupID, ran, applied, release.Image, served)
		body := "Togavsu couldn't confirm where Caddy, its web server, sends requests. Caddy may still send them to the new core, so that container was left running. Togavsu checks again the next time the supervisor starts and before the next update."
		subject := "Update needs attention: web server may still use the new core"
		switch {
		case !served:
			subject = "Update needs attention: web server settings unreadable"
			body = "Togavsu couldn't read the settings of Caddy, its web server, so it never switched requests to the new version. The new core was left running until Togavsu confirms where Caddy sends requests. It checks again the next time the supervisor starts and before the next update."
			if ran {
				body += " The new version started, so it may have saved data in the update's database changes, and Togavsu leaves them in place. Once it confirms the current version is serving, Togavsu emails you which backup to restore, and going back is your call."
			}
		case ran:
			body += " Staff may have saved work through the new version, so Togavsu won't undo its database changes on its own. If the current version turns out to be the one serving, Togavsu emails you which backup to restore, and going back is your call."
		}
		u.notify(ctx, subject, body)
		return UpdateResult{Status: "refused", Reason: "proxy", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran, Rollback: "proxy_unreconciled"}, switchErr
	}
	routed, routeErr := u.finishSwitch(ctx, opID, current, next, upstream, switchErr)
	if routeErr != nil {
		result := UpdateResult{Status: "refused", Reason: "proxy", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran, Rollback: routed}
		served := mayHaveServed(switchErr)
		if routed == "previous_serving" && ran {
			// Caddy still sends requests to the previous core and the new one is gone.
			// The new core started and passed its health check, so it may have changed
			// data, and Caddy may have sent it requests. Its database changes stay and
			// the admin decides.
			rolled := u.leaveForAdmin(ctx, backupID, release.Image)
			u.dropHold(opID)
			u.record("update", map[string]string{
				"status":   "refused",
				"reason":   "proxy",
				"image":    release.Image,
				"backup":   backupID,
				"restored": "false",
				"rollback": rolled.Mode,
			})
			return mergeRollback(result, rolled, routeErr)
		}
		// Where requests go, or whether the new core is gone, isn't settled yet.
		// Recover settles it. The new core started, so the database changes stay
		// either way; if the previous core turns out to be serving, the admin is
		// emailed which backup to restore.
		u.holdRollback(opID, backupID, ran, applied, release.Image, served)
		return result, routeErr
	}
	result := UpdateResult{Status: "applied", From: current.Image, To: release.Image, BackupID: backupID, MigrationRan: ran}
	_ = u.note(opID, func(rec *updateIntent) {
		rec.Status = "completed"
		rec.Phase = "completed"
		rec.Cleanup = ""
		rec.Finished = u.now().UTC()
		rec.RollbackPending = false
		rec.RollbackStarted = false
		rec.RollbackMayHaveServed = false
		rec.RollbackApplied = nil
	})
	u.record("update", map[string]string{
		"status":   "applied",
		"from":     current.Image,
		"to":       release.Image,
		"backup":   backupID,
		"migrated": strconv.FormatBool(ran),
	})
	return result, nil
}

type rollbackOutcome struct {
	Restored bool
	Mode     string
	Err      error
}

// abort records the refused attempt with its reason and image in the update
// history (GET /v1/updates). When the new version's migrations committed, it puts
// the database back (rollback), but only once the new core is confirmed gone:
// removeErr says it may still be there, and then the rollback is journaled and
// Recover runs it after the container is removed.
func (u *Updater) abort(ctx context.Context, opID, backupID string, migrated bool, applied []int, removeErr error, reason, image string) rollbackOutcome {
	// The HTTP request may already be canceled. The notices use a fresh bounded
	// context, made after the removal so its time isn't spent. Putting the
	// database back has no time limit: stopping it halfway helps nobody.
	cleanCtx, cancel := context.WithTimeout(context.Background(), updateCleanupTimeout)
	defer cancel()
	out := rollbackOutcome{}
	if removeErr != nil {
		out.Mode = "cleanup_unreconciled"
		out.Err = fmt.Errorf("%w: %v", ErrCleanupUnreconciled, removeErr)
		body := "The new core container from the stopped update is still there. It isn't serving requests. Togavsu refuses another update until it's gone, and tries to remove it again the next time the supervisor starts and before the next update."
		if migrated {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.RollbackPending = true
				rec.RollbackApplied = append([]int(nil), applied...)
				rec.RollbackReason = reason
				rec.RollbackImage = image
				rec.BackupID = backupID
			})
			body += " The update's database changes are still in place. Togavsu undoes them once that container is gone, and emails you what it did."
		}
		u.notify(cleanCtx, "Update needs attention: stopped core container not removed", body)
	} else if migrated {
		state := recoveryState{Open: true, Snapshot: backupID != "", CoreStarted: u.candidateStarted(opID), Stopped: true}
		switch recoveryDecision(state) {
		case recoverLeaveForAdmin:
			// The new core started, so it may have changed data before it stopped
			// (startCandidate), and undoing its database changes could delete that.
			// The admin decides.
			out = u.leaveForAdmin(ctx, backupID, image)
		default:
			// recoverRollback, or recoverNoSnapshot, which rollback handles too.
			out = u.rollback(context.WithoutCancel(ctx), opID, backupID, image, reason, applied)
		}
		u.dropHold(opID)
	}
	u.record("update", map[string]string{
		"status":   "refused",
		"reason":   reason,
		"image":    image,
		"backup":   backupID,
		"restored": strconv.FormatBool(out.Restored),
		"rollback": out.Mode,
	})
	return out
}

// holdRollback journals the database rollback for an update whose migrations
// committed but whose outcome Recover settles later. finishPendingRollback runs
// it when that update ends failed and drops it when the new core ends up serving.
// served says the new core may have answered requests before the update stopped.
func (u *Updater) holdRollback(opID, backupID string, migrated bool, applied []int, image string, served bool) {
	u.holdRollbackFor(opID, backupID, migrated, applied, image, "proxy", served)
}

func (u *Updater) holdRollbackFor(opID, backupID string, migrated bool, applied []int, image, reason string, served bool) {
	if !migrated {
		return
	}
	_ = u.note(opID, func(rec *updateIntent) {
		rec.RollbackPending = true
		rec.RollbackApplied = append([]int(nil), applied...)
		rec.RollbackReason = reason
		rec.RollbackImage = image
		rec.RollbackMayHaveServed = served
		rec.BackupID = backupID
	})
}

// candidateStarted reports whether the update's new core may have started, and
// so may have changed data in its startup work or background workers. A journal
// that can't be read counts as started, so the changes stay.
func (u *Updater) candidateStarted(opID string) bool {
	u.startedMu.Lock()
	here := opID != "" && u.startedOp == opID
	u.startedMu.Unlock()
	if u.Journal == nil {
		return here
	}
	rec, ok, err := u.Journal.Latest(opID)
	return err != nil || (ok && rec.CandidateStarted)
}

// setStarted records in memory whether this supervisor asked Docker to start the
// update's new core; the journal records it for a supervisor that restarts.
func (u *Updater) setStarted(opID string, started bool) {
	u.startedMu.Lock()
	defer u.startedMu.Unlock()
	switch {
	case started:
		u.startedOp = opID
	case u.startedOp == opID:
		u.startedOp = ""
	}
}

// dropHold clears the journaled rollback once it ran here, so Recover doesn't
// run it again.
func (u *Updater) dropHold(opID string) {
	_ = u.note(opID, func(rec *updateIntent) {
		// The report is handled, so Recover never reads it again and repeats the undo.
		rec.ReportRead = true
		rec.RollbackPending = false
		rec.RollbackStarted = false
		rec.RollbackMayHaveServed = false
		rec.RollbackApplied = nil
	})
}

// reportHandled reports whether the journal records that core migrate's report was
// handled: its undo was journaled as begun, or the update settled it.
func (u *Updater) reportHandled(opID string) bool {
	if u.Journal == nil {
		return true
	}
	rec, ok, err := u.Journal.Latest(opID)
	return err == nil && ok && rec.ReportRead
}

// mayHaveServed reports whether the new core could have answered requests after
// Proxy.Switch: only a switch Caddy never took rules that out.
func mayHaveServed(switchErr error) bool {
	return !errors.Is(switchErr, ErrSwitchNotApplied)
}

// leaveForAdmin handles a stopped update whose new core may have answered
// requests. Staff may have saved work in the update's database changes, and
// undoing them, or restoring the pre-update backup, would delete it. Togavsu
// never makes that call by itself: it leaves the changes in place and emails the
// admin which backup to restore if they decide to go back.
func (u *Updater) leaveForAdmin(ctx context.Context, backupID, image string) rollbackOutcome {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateCleanupTimeout)
	defer cancel()
	body := "Togavsu stopped the update to " + image + ", and the current version is running again. The new version started before it stopped, so it may have saved data, from its startup work, background jobs or staff requests, in the update's database changes. Togavsu left those changes in place rather than delete that work. Going back is your call."
	if backupID != "" {
		body += " To go back, restore backup " + backupID + ", taken just before the update, in Backups. Togavsu is down while it loads, and changes made since that backup are lost; the safety backup Togavsu takes just before the restore keeps them."
	} else {
		body += " To go back, restore the last backup from before the update in Backups. Togavsu is down while it loads, and changes made since that backup are lost."
	}
	u.notify(ctx, "Update stopped: database changes left for you", body)
	return rollbackOutcome{Mode: "preserved_writes"}
}

// stopCause says in plain words why an update stopped, for the email to the admin.
func stopCause(reason string) string {
	switch reason {
	case "migration":
		return "finishing its database changes failed"
	case "start":
		return "the new version's core didn't start"
	case "health":
		return "the new version's core started but failed its health check"
	case "proxy":
		return "the web server kept sending requests to the current version"
	case "interrupted":
		return "the supervisor stopped before the update finished"
	case "journal":
		return "it couldn't record which database changes went in"
	default:
		return "a step of the update failed"
	}
}

// rollback puts the database back as it was before an update whose migrations
// committed and whose new core never started. The previous core is still serving,
// so it first undoes just those migrations in place with their down sections, in
// one transaction; rows written since stay. When that isn't possible (a migration
// has no down section, the undo failed or its outcome isn't known, or the versions
// aren't known), it restores the pre-update backup, which stops every core while
// the dump loads and drops changes made after the backup. The restore swaps the
// whole database in and ends every session on the old one, so an undo whose
// outcome isn't known can't change it afterwards. Either way it emails the admin
// what failed and what was put back. Nothing before the new core starts leaves the
// update half done.
func (u *Updater) rollback(ctx context.Context, opID, backupID, image, reason string, applied []int) rollbackOutcome {
	cause := "Togavsu stopped the update to " + image + " because " + stopCause(reason) + "."
	var revertErr error
	switch {
	case len(applied) == 0:
		revertErr = errors.New("the new version didn't report database changes that can be undone in place")
	case u.Reverter == nil:
		revertErr = errors.New("undoing database changes is not configured")
	default:
		revertErr = u.revert(ctx, opID, image, applied)
		if revertErr == nil {
			u.notify(ctx, "Update undone: database changes reversed", cause+" It undid the update's database changes. Every record staff saved is still there, including anything saved during the update. The current version kept running the whole time, so nothing else needs doing.")
			return rollbackOutcome{Mode: "migrations_reversed"}
		}
		if errors.Is(revertErr, ErrRevertAfterCommit) {
			u.notify(ctx, "Update undone: database changes reversed", cause+" It undid the update's database changes. Every record staff saved is still there, including anything saved during the update. The current version kept running the whole time. The undo finished, but the check that ran right after it reported an error ("+Scrub(revertErr.Error())+"); the saved migrate log in the supervisor's log folder has the details.")
			return rollbackOutcome{Mode: "migrations_reversed"}
		}
	}
	why := "It couldn't undo the update's database changes in place (" + Scrub(revertErr.Error()) + ")"
	if errors.Is(revertErr, ErrMigrationUnknown) {
		why = "It couldn't tell whether undoing the update's database changes finished (" + Scrub(revertErr.Error()) + ")"
	}
	return u.restoreForRollback(ctx, opID, backupID, cause, why)
}

// restoreForRollback restores the pre-update backup for a rollback whose undo
// couldn't put the database back. recoveryDecision has already read the restore
// journal, so this backup wasn't restored for the update before.
func (u *Updater) restoreForRollback(ctx context.Context, opID, backupID, cause, why string) rollbackOutcome {
	if u.Restore == nil || backupID == "" {
		u.notify(ctx, "Update stopped: database changes not undone", cause+" "+why+" and has no pre-update backup, so those changes are still in the database. The current version is still running. To go back, restore the last backup from before the update in Backups. Togavsu is down while it loads, and changes made since that backup are lost.")
		return rollbackOutcome{Mode: "preserved_writes"}
	}
	_ = u.note(opID, func(rec *updateIntent) { rec.RestoreStarted = true })
	if err := u.Restore(ctx, backupID); err != nil {
		u.notify(ctx, "Update rollback failed", cause+" "+why+", and restoring pre-update backup "+backupID+" failed too. Cause: "+Scrub(err.Error())+". Restore that backup from Backups before staff go back to work.")
		return rollbackOutcome{Mode: "failed", Err: err}
	}
	u.notify(ctx, "Update undone: pre-update backup restored", cause+" "+why+", so it restored backup "+backupID+", taken just before the update, and started the current version again. Togavsu was down while the backup loaded. Anything staff saved after that backup is gone from the database. The safety backup Togavsu took just before the restore still has it.")
	return rollbackOutcome{Restored: true, Mode: "backup_restored"}
}

// revert runs the Reverter under a journaled one-shot name, so a supervisor that
// stops partway removes the container when it starts again.
func (u *Updater) revert(ctx context.Context, opID, image string, applied []int) error {
	name, err := nextMigrateName(u.now())
	if err != nil {
		return err
	}
	prev := ""
	if err := u.note(opID, func(rec *updateIntent) {
		prev = rec.Status
		rec.RevertName = name
		rec.Status = "running"
		// The undo is journaled as begun before it runs, whoever asked for it, so a
		// supervisor that stops partway restores the backup instead of running it
		// again.
		rec.RollbackPending = true
		rec.RollbackStarted = true
		rec.ReportRead = true
		rec.RollbackApplied = append([]int(nil), applied...)
		if rec.RollbackImage == "" {
			rec.RollbackImage = image
		}
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrUpdateJournal, err)
	}
	if runner, ok := u.Reverter.(revertRunner); ok {
		err = runner.RunRevert(ctx, image, name, applied, func(id string) error {
			return u.note(opID, func(rec *updateIntent) { rec.RevertID = id })
		})
	} else {
		err = u.Reverter.Revert(ctx, image, name, applied)
	}
	// When the one-shot container may still be there, its name stays in the journal
	// so Recover removes it. The undo itself is settled here and emailed by rollback.
	left := errors.Is(err, ErrMigrationUnknown) || errors.Is(err, ErrRevertCleanup)
	undone := err == nil || ((errors.Is(err, ErrRevertCleanup) || errors.Is(err, ErrRevertAfterCommit)) && !revertDidNotCommit(err))
	_ = u.note(opID, func(rec *updateIntent) {
		if left {
			rec.RevertSettled = true
		} else {
			rec.RevertName = ""
			rec.RevertID = ""
		}
		rec.RevertUndone = undone
		if prev == "failed" || prev == "completed" {
			rec.Status = prev
		}
	})
	if undone {
		// The undo committed; at most a check after it, or removing its finished
		// container, failed. Only the first is worth the admin's attention.
		if errors.Is(err, ErrRevertAfterCommit) {
			return err
		}
		return nil
	}
	return err
}

// revertDidNotCommit reports a migrate-down that undid nothing or whose outcome
// isn't known, as opposed to one whose only fault was leaving its container.
func revertDidNotCommit(err error) bool {
	return errors.Is(err, ErrRevertFailed) || errors.Is(err, ErrMigrationNotReversible) || errors.Is(err, ErrMigrationUnknown)
}

func mergeRollback(result UpdateResult, rolled rollbackOutcome, primary error) (UpdateResult, error) {
	result.Restored = rolled.Restored
	result.Rollback = rolled.Mode
	if rolled.Err != nil {
		if primary != nil {
			primary = fmt.Errorf("%w; rollback failed: %v", primary, rolled.Err)
		} else {
			primary = rolled.Err
		}
	}
	return result, primary
}

func (u *Updater) notify(ctx context.Context, subject, body string) {
	if u.Notify != nil {
		u.Notify(ctx, subject, body)
	}
}

func (u *Updater) record(kind string, fields map[string]string) {
	if u.Ledger != nil {
		_, _ = u.Ledger.Append(kind, "supervisor", fields)
	}
}

func nextMigrateName(now time.Time) (string, error) {
	id, err := newBackupID(now)
	if err != nil {
		return "", err
	}
	return "togavsu-migrate-" + id[len(id)-12:], nil
}

func nextCoreName(now time.Time) (string, error) {
	id, err := newBackupID(now)
	if err != nil {
		return "", err
	}
	return "togavsu-core-" + id[len(id)-12:], nil
}

// ImmutableImage requires name@sha256:<64 hex> so a mutable tag cannot select
// a different image from the local cache after verification.
func ImmutableImage(ref string) error {
	at := strings.LastIndex(ref, "@")
	if at <= 0 || !strings.HasPrefix(ref[at+1:], "sha256:") {
		return fmt.Errorf("%w: release image must be name@sha256:<64 hex chars>", ErrBadRequest)
	}
	sum := ref[at+len("@sha256:"):]
	if len(sum) != 64 {
		return fmt.Errorf("%w: release image digest length", ErrBadRequest)
	}
	for _, c := range sum {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("%w: release image digest", ErrBadRequest)
		}
	}
	if strings.ContainsAny(ref[:at], " \t\r\n") {
		return fmt.Errorf("%w: release image name", ErrBadRequest)
	}
	return nil
}

type liveProxy interface {
	ActiveUpstream(context.Context) (string, error)
}

func (u *Updater) servingCore(ctx context.Context) (ContainerInfo, error) {
	proxy, ok := u.Proxy.(liveProxy)
	if !ok {
		return ContainerInfo{}, ErrProxyUnknown
	}
	dial, err := proxy.ActiveUpstream(ctx)
	if err != nil || dial == "" {
		if err == nil {
			err = ErrProxyUnknown
		}
		return ContainerInfo{}, err
	}
	host, port, err := splitUpstream(dial)
	if err != nil || port == "" {
		return ContainerInfo{}, ErrProxyUnknown
	}
	hits, err := u.containersForHost(ctx, host)
	if err != nil {
		return ContainerInfo{}, err
	}
	if len(hits) != 1 {
		return ContainerInfo{}, ErrProxyUnknown
	}
	return hits[0], nil
}

func (u *Updater) containersForHost(ctx context.Context, host string) ([]ContainerInfo, error) {
	cores, err := u.Runtime.ListCores(ctx)
	if err != nil {
		return nil, err
	}
	var hits []ContainerInfo
	for _, core := range cores {
		if containerMatchesHost(core, host) {
			hits = append(hits, core)
		}
	}
	return hits, nil
}

func containerMatchesHost(core ContainerInfo, host string) bool {
	if host == "" {
		return false
	}
	if core.Name == host || core.ID == host {
		return true
	}
	for _, alias := range core.Aliases {
		if alias == host {
			return true
		}
	}
	return false
}

func sameCore(a, b ContainerInfo) bool {
	if a.ID != "" && b.ID != "" {
		return a.ID == b.ID
	}
	return a.Name != "" && a.Name == b.Name
}

func splitUpstream(dial string) (string, string, error) {
	return net.SplitHostPort(dial)
}

func (u *Updater) note(id string, mutate func(*updateIntent)) error {
	if u.Journal == nil || id == "" {
		return nil
	}
	rec, ok, err := u.Journal.Latest(id)
	if err != nil {
		return err
	}
	if !ok {
		rec.ID = id
		rec.Status = "running"
		rec.Started = u.now().UTC()
	}
	if mutate != nil {
		mutate(&rec)
	}
	rec.ID = id
	return u.Journal.Put(rec)
}

func (u *Updater) runMigration(ctx context.Context, opID, backupID, image string, current ContainerInfo) (migrationStatus, error) {
	name, err := nextMigrateName(u.now())
	if err != nil {
		return migrationStatus{}, err
	}
	if err := u.note(opID, func(rec *updateIntent) {
		rec.Status = "running"
		rec.Phase = "migration_intended"
		rec.MigrationName = name
		rec.MigrationImage = image
		rec.BackupID = backupID
		rec.CurrentID = current.ID
		rec.CurrentName = current.Name
	}); err != nil {
		return migrationStatus{}, err
	}
	if runner, ok := u.Migrator.(migrationRunner); ok {
		return runner.RunMigration(ctx, image, name, func(phase string, st migrationStatus) error {
			id := st.ID
			return u.note(opID, func(rec *updateIntent) {
				rec.Phase = phase
				rec.MigrationName = name
				if id != "" {
					rec.MigrationID = id
				}
				if phase == "migration_reported" && st.Ran {
					// The committed versions go in the journal before the container
					// that reported them is removed, so a restart still knows them.
					rec.RollbackPending = true
					rec.RollbackApplied = append([]int(nil), st.Applied...)
					rec.RollbackReason = "interrupted"
					rec.RollbackImage = image
					rec.RollbackMayHaveServed = false
					rec.BackupID = backupID
				}
			})
		})
	}
	ran, err := u.Migrator.Apply(ctx, image)
	if errors.Is(err, ErrMigrationUnknown) {
		return migrationStatus{Name: name, CleanupPending: true}, err
	}
	return migrationStatus{Known: true, Ran: ran, Name: name}, err
}

// markStarting journals that the new core is about to start. From here it may
// change data, so a stop leaves the update's database changes for the admin.
func markStarting(rec *updateIntent) {
	rec.Phase = "candidate_starting"
	rec.CandidateStarted = true
}

// journalErr marks a failed update journal write, so the update stops for that
// reason and never restores the backup because of it.
func journalErr(err error) error {
	return fmt.Errorf("%w: %v", ErrUpdateJournal, err)
}

func (u *Updater) startCandidate(ctx context.Context, opID, image, name string, current ContainerInfo, backupID string) (ContainerInfo, error) {
	if err := u.note(opID, func(rec *updateIntent) {
		rec.Status = "running"
		rec.Phase = "candidate_intended"
		rec.NextName = name
		rec.CurrentID = current.ID
		rec.CurrentName = current.Name
		rec.BackupID = backupID
	}); err != nil {
		return ContainerInfo{}, journalErr(err)
	}
	factory, ok := u.Runtime.(interface {
		CreateCore(context.Context, string, string) (ContainerInfo, error)
	})
	var info ContainerInfo
	var err error
	if ok {
		info, err = factory.CreateCore(ctx, image, name)
		if err != nil {
			found, ferr := u.inspectFresh(name)
			if ferr == nil && found.ID != "" {
				info = found
				err = nil
			} else if errors.Is(ferr, ErrNotFound) {
				return ContainerInfo{}, err
			} else {
				_ = u.keepPending(opID, "replacement", "candidate_intended")
				return ContainerInfo{Name: name}, err
			}
		}
	} else {
		if err := u.note(opID, markStarting); err != nil {
			return ContainerInfo{}, journalErr(err)
		}
		u.setStarted(opID, true)
		info, err = u.Runtime.StartCore(ctx, image, name)
		if err != nil {
			if info.Name == "" {
				info.Name = name
			}
			return info, err
		}
	}
	if info.Name == "" {
		info.Name = name
	}
	if err := u.note(opID, func(rec *updateIntent) {
		rec.Phase = "candidate_created"
		rec.NextID = info.ID
		rec.NextName = info.Name
	}); err != nil {
		return info, journalErr(err)
	}
	if ok {
		if err := u.note(opID, markStarting); err != nil {
			return info, journalErr(err)
		}
		u.setStarted(opID, true)
		if serr := u.Runtime.Start(ctx, info.ID); serr != nil {
			found, ferr := u.Runtime.Inspect(ctx, info.ID)
			if ferr == nil && found.State == "created" {
				// Do not remove the proof that Docker never started the candidate.
				// confirmCandidateGone retries the journal write before removal.
				u.setStarted(opID, false)
				if jerr := u.note(opID, func(rec *updateIntent) { rec.CandidateStarted = false }); jerr != nil {
					return found, errors.Join(serr, journalErr(jerr))
				}
			}
			if ferr != nil || !found.Running {
				if cerr := confirmAbsent(info.ID, logLabelCore, u.Runtime); cerr != nil {
					_ = u.note(opID, func(rec *updateIntent) {
						rec.Status = "running"
						rec.Cleanup = "replacement"
						rec.NextID = info.ID
						rec.NextName = info.Name
					})
				}
				return info, serr
			}
		}
	}
	return info, nil
}

func (u *Updater) finishSwitch(ctx context.Context, opID string, current, next ContainerInfo, upstream string, switchErr error) (string, error) {
	if errors.Is(switchErr, ErrProxyUnreconciled) {
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "running"
			rec.Cleanup = "proxy_unreconciled"
			rec.Phase = "proxy_unknown"
		})
		return "proxy_unreconciled", switchErr
	}
	if switchErr != nil && !errors.Is(switchErr, ErrProxyUnreconciled) {
		live, lerr := u.readLive(ctx)
		if lerr != nil || live == "" {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status = "running"
				rec.Cleanup = "proxy_unreconciled"
				rec.Phase = "proxy_unknown"
			})
			return "proxy_unknown", ErrProxyUnknown
		}
		return u.route(ctx, opID, current, next, live, switchErr)
	}
	if switchErr == nil {
		live, lerr := u.readLive(ctx)
		if lerr != nil {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status = "running"
				rec.Cleanup = "proxy_unreconciled"
				rec.Phase = "proxy_unknown"
			})
			return "proxy_unknown", ErrProxyUnknown
		}
		return u.route(ctx, opID, current, next, live, nil)
	}
	return "", nil
}

func (u *Updater) route(ctx context.Context, opID string, current, next ContainerInfo, live string, cause error) (string, error) {
	host, port, err := splitUpstream(live)
	hits, herr := u.containersForHost(ctx, host)
	if err != nil || herr != nil || port == "" || len(hits) != 1 {
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "running"
			rec.Cleanup = "proxy_unreconciled"
			rec.Phase = "proxy_unknown"
		})
		if err == nil {
			err = herr
		}
		if err == nil {
			err = ErrProxyUnknown
		}
		return "proxy_unknown", err
	}
	hit := hits[0]
	switch {
	case sameCore(hit, next):
		if err := u.persistObservedRoute(live); err != nil {
			_ = u.keepPending(opID, "route_file", "route_unpersisted")
			return "route_unpersisted", err
		}
		if err := confirmAbsent(current.ID, logLabelCore, u.Runtime); err != nil {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status = "running"
				rec.Cleanup = "previous"
				rec.Phase = "candidate_serving"
				rec.CurrentID = current.ID
			})
			return "cleanup_unreconciled", err
		}
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "completed"
			rec.Phase = "completed"
			rec.Cleanup = ""
			rec.Finished = u.now().UTC()
		})
		return "", nil
	case sameCore(hit, current):
		if err := u.persistObservedRoute(live); err != nil {
			_ = u.keepPending(opID, "route_file", "route_unpersisted")
			return "route_unpersisted", err
		}
		if err := confirmAbsent(next.ID, logLabelCore, u.Runtime); err != nil {
			_ = u.note(opID, func(rec *updateIntent) {
				rec.Status = "running"
				rec.Cleanup = "replacement"
				rec.NextID = next.ID
				rec.NextName = next.Name
			})
			return "cleanup_unreconciled", err
		}
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "failed"
			rec.Phase = "failed"
			rec.Cleanup = ""
			rec.Finished = u.now().UTC()
		})
		if cause == nil {
			cause = errors.New("caddy still serves the previous core")
		}
		return "previous_serving", cause
	default:
		_ = u.note(opID, func(rec *updateIntent) {
			rec.Status = "running"
			rec.Cleanup = "proxy_unreconciled"
			rec.Phase = "proxy_unknown"
		})
		return "proxy_unknown", ErrProxyUnknown
	}
}

func (u *Updater) persistObservedRoute(live string) error {
	if u == nil || u.UpstreamFile == "" {
		return nil
	}
	return writeFileAtomic(u.UpstreamFile, []byte(strings.TrimSpace(live)+"\n"), 0o644)
}

// confirmCandidateGone removes a container that may exist because its
// unique name was stored before create. A nil create reply is not proof
// the container is absent. An inspect error leaves the attempt pending.
func (u *Updater) confirmMigrationGone(opID string, st migrationStatus) error {
	id, name := st.ID, st.Name
	if u != nil && u.Journal != nil && opID != "" {
		rec, ok, err := u.Journal.Latest(opID)
		if err != nil {
			return err
		}
		if ok {
			if id == "" {
				id = rec.MigrationID
			}
			if name == "" {
				name = rec.MigrationName
			}
			if id == "" && name == "" && strings.HasPrefix(rec.Phase, "migration") {
				return errors.New("migration name was not observed")
			}
		}
	}
	target := id
	if target == "" {
		target = name
	}
	if target == "" {
		return nil
	}
	if u == nil || u.Runtime == nil {
		return errors.New("migration was not observed")
	}
	return confirmAbsent(target, logLabelMigrate, u.Runtime)
}

func (u *Updater) confirmCandidateGone(opID string, info ContainerInfo) error {
	id, name := info.ID, info.Name
	if u != nil && u.Journal != nil && opID != "" {
		rec, ok, err := u.Journal.Latest(opID)
		if err != nil {
			return err
		}
		if ok {
			if id == "" {
				id = rec.NextID
			}
			if name == "" {
				name = rec.NextName
			}
			if id == "" && name == "" && strings.HasPrefix(rec.Phase, "candidate") {
				return errors.New("candidate name was not observed")
			}
		}
	}
	target := id
	if target == "" {
		target = name
	}
	if target == "" || u == nil || u.Runtime == nil {
		if target == "" {
			return nil
		}
		return errors.New("candidate was not observed")
	}
	// A failed write clearing the start intent must not erase Docker's evidence.
	// Persist the confirmed never-started state before removing the container.
	if u.Journal != nil {
		rec, ok, err := u.Journal.Latest(opID)
		if err != nil {
			return err
		}
		if ok && rec.CandidateStarted {
			if err := u.clearUnstartedCandidate(context.Background(), &rec, target); err != nil {
				return err
			}
		}
	}
	return confirmAbsent(target, logLabelCore, u.Runtime)
}

func (u *Updater) inspectFresh(id string) (ContainerInfo, error) {
	if u == nil || u.Runtime == nil || id == "" {
		return ContainerInfo{}, errors.New("container was not observed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateCleanupTimeout)
	defer cancel()
	return u.Runtime.Inspect(ctx, id)
}

func (u *Updater) pending(opID string) bool {
	if u == nil || u.Journal == nil || opID == "" {
		return false
	}
	rec, ok, err := u.Journal.Latest(opID)
	return err == nil && ok && rec.Cleanup != "" && !rec.terminal()
}

func (u *Updater) finalize(opID, status, phase string) error {
	return u.note(opID, func(rec *updateIntent) {
		rec.Status = status
		rec.Phase = phase
		rec.Cleanup = ""
		rec.Finished = u.now().UTC()
	})
}

// cleanupPhase is the phase journaled while a migration container waits to be
// removed. A phase that says core migrate may have started, or what it reported,
// stays, so the recovery that finally removes the container still reads the
// saved migrate log.
func cleanupPhase(phase string) string {
	switch phase {
	case "migration_starting", "migration_reported", "migration_unknown":
		return phase
	}
	return "migration_intended"
}

func (u *Updater) keepPending(opID, cleanup, phase string) error {
	return u.note(opID, func(rec *updateIntent) {
		rec.Status = "running"
		rec.Phase = phase
		rec.Cleanup = cleanup
		rec.Finished = time.Time{}
	})
}

func (u *Updater) readLive(ctx context.Context) (string, error) {
	proxy, ok := u.Proxy.(liveProxy)
	if !ok {
		return "", ErrProxyUnknown
	}
	return proxy.ActiveUpstream(ctx)
}

func (u *Updater) Recover(ctx context.Context) error {
	if u == nil || u.Journal == nil {
		return nil
	}
	pending, err := u.Journal.Incomplete()
	if err != nil {
		return err
	}
	var errs []error
	for _, item := range pending {
		if err := u.reconcileUpdate(ctx, item); err != nil {
			errs = append(errs, err)
			continue
		}
		// reconcileUpdate may have found the rollback in a saved migrate log, so the
		// journal, not the item read before it, says whether one is held.
		// An undo container still named and not settled means the supervisor stopped
		// while the undo ran.
		cut := item.RevertName != "" && !item.RevertSettled
		if err := u.finishPendingRollback(ctx, item.ID, cut); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// recoveryStep is what Togavsu does with an update whose database rollback is
// still open: the rows of the table in togavsu-core-prd.md section 6.
type recoveryStep int

const (
	// recoverNothing: no rollback is open.
	recoverNothing recoveryStep = iota
	// recoverNoSnapshot: there is no pre-update backup. An update never changes the
	// database before that backup exists, so only an older journal gets here; the
	// admin is emailed.
	recoverNoSnapshot
	// recoverLeaveForAdmin: the new core has started, so it may have saved data on
	// the new schema. The changes stay and the admin is emailed which backup to
	// restore: that is the admin's call.
	recoverLeaveForAdmin
	// recoverRestored: the restore journal shows the pre-update backup restored for
	// this update. It isn't restored again; the admin is emailed.
	recoverRestored
	// recoverRestoreUnfinished: the restore journal shows a restore of that backup
	// still under way after restore recovery ran. A second one isn't started; the
	// admin is emailed.
	recoverRestoreUnfinished
	// recoverUndone: the undo's report says it committed, so the database is
	// already rolled back and no backup is restored. The admin is emailed.
	recoverUndone
	// recoverRestore: the undo began and didn't report a commit (it failed, was cut
	// off, or its report can't be read), or a restore that began didn't finish, so
	// the pre-update backup is restored.
	recoverRestore
	// recoverRollback: the update stopped and the undo never began, so it runs now:
	// the undo, or the pre-update backup when the undo can't put the database back.
	recoverRollback
)

// restoreState is what the restore journal, written apart from the update
// journal, says about a restore of the update's pre-update backup.
type restoreState int

const (
	restoreNone restoreState = iota
	restoreCompleted
	restoreFailed
	restoreUnfinished
)

// recoveryState is everything the rollback decision reads.
type recoveryState struct {
	// Open: a database rollback is still open for this update.
	Open bool
	// Snapshot: the pre-update backup exists.
	Snapshot bool
	// CoreStarted: the new core may have started (candidate_started, or it may
	// have served).
	CoreStarted bool
	// UndoBegun: migrate-down was journaled as begun.
	UndoBegun bool
	// UndoDone: migrate-down's report says its undo committed.
	UndoDone bool
	// Stopped: the update has ended failed, so a rollback that never began runs.
	Stopped bool
	// Restore: what the restore journal says about the pre-update backup.
	Restore restoreState
}

func recoveryStateOf(rec updateIntent, restore restoreState) recoveryState {
	return recoveryState{
		Open:        rec.RollbackPending,
		Snapshot:    rec.BackupID != "",
		CoreStarted: rec.CandidateStarted || rec.RollbackMayHaveServed,
		UndoBegun:   rec.RollbackStarted,
		UndoDone:    rec.RevertUndone,
		Stopped:     rec.Status == "failed",
		Restore:     restore,
	}
}

// recoveryDecision is the one place Togavsu decides how a failed update's database
// is put back, for the update path and for every recovery after a restart. Each
// case is a row of the table in togavsu-core-prd.md section 6: no snapshot, the
// new core started, or the new core never started. Before the new core starts
// nothing is left partial: a committed undo keeps the rolled-back database, and
// anything else restores the snapshot.
func recoveryDecision(s recoveryState) recoveryStep {
	switch {
	case !s.Open:
		return recoverNothing
	case !s.Stopped && !s.UndoBegun && s.Restore == restoreNone:
		// The update hasn't ended (it may yet finish on the new core), and no
		// rollback began.
		return recoverNothing
	case !s.Snapshot:
		return recoverNoSnapshot
	case s.CoreStarted:
		return recoverLeaveForAdmin
	case s.Restore == restoreCompleted:
		return recoverRestored
	case s.Restore == restoreUnfinished:
		return recoverRestoreUnfinished
	case s.UndoDone:
		return recoverUndone
	case s.UndoBegun || s.Restore == restoreFailed:
		return recoverRestore
	default:
		return recoverRollback
	}
}

// restoreStateOf reads the restore journal for a restore of backupID that an update
// rollback began.
func (u *Updater) restoreStateOf(backupID string) (restoreState, error) {
	if u.RestoreBegun == nil || backupID == "" {
		return restoreNone, nil
	}
	status, found, err := u.RestoreBegun(backupID)
	switch {
	case err != nil:
		return restoreNone, err
	case !found:
		return restoreNone, nil
	case status == "completed":
		return restoreCompleted, nil
	case status == "failed":
		return restoreFailed, nil
	default:
		return restoreUnfinished, nil
	}
}

// finishPendingRollback settles an update whose database rollback is still open
// after a restart, or that abort held back until the new core was confirmed gone,
// as recoveryDecision says. cut says the supervisor stopped while the undo ran; it
// only changes the wording of the email.
func (u *Updater) finishPendingRollback(ctx context.Context, opID string, cut bool) error {
	rec, ok, err := u.Journal.Latest(opID)
	if err != nil || !ok || !rec.RollbackPending {
		return err
	}
	restore, err := u.restoreStateOf(rec.BackupID)
	if err != nil {
		// Without the restore journal Togavsu can't tell whether this backup was
		// already restored, so it decides nothing and tries again on the next start.
		return fmt.Errorf("read the restore journal: %w", err)
	}
	out := rollbackOutcome{Mode: "none"}
	cause := "Togavsu stopped the update to " + rec.RollbackImage + " because " + stopCause(rec.RollbackReason) + "."
	recorded := true
	switch recoveryDecision(recoveryStateOf(rec, restore)) {
	case recoverNoSnapshot:
		out = u.restoreForRollback(context.WithoutCancel(ctx), opID, "", cause, "It couldn't confirm that the update's database changes were undone")
	case recoverLeaveForAdmin:
		out = u.leaveForAdmin(ctx, rec.BackupID, rec.RollbackImage)
	case recoverRestored:
		u.notify(ctx, "Update undone: pre-update backup restored", cause+" It restored backup "+rec.BackupID+", taken just before the update, and started the current version again. Anything staff saved after that backup is gone from the database. The safety backup Togavsu took just before the restore still has it.")
		out = rollbackOutcome{Restored: true, Mode: "backup_restored"}
	case recoverRestoreUnfinished:
		u.notify(ctx, "Update needs attention: restoring the backup was interrupted", cause+" Togavsu began restoring backup "+rec.BackupID+" for this update, and that restore hasn't finished. It doesn't start it again. Backups shows what happened; if the database wasn't restored, restore backup "+rec.BackupID+", taken just before the update, in Backups before staff go back to work.")
		out = rollbackOutcome{Mode: "interrupted"}
	case recoverUndone:
		u.notify(ctx, "Update undone: database changes reversed", cause+" It undid the update's database changes. Every record staff saved is still there, including anything saved during the update. The current version kept running the whole time, so nothing else needs doing.")
		out = rollbackOutcome{Mode: "migrations_reversed"}
	case recoverRestore:
		why := "It couldn't tell whether undoing the update's database changes finished, because the supervisor stopped while that undo ran"
		switch {
		case restore == restoreFailed:
			why = "It couldn't undo the update's database changes in place, and an earlier restore of the pre-update backup didn't finish"
		case !cut:
			why = "It couldn't confirm that undoing the update's database changes finished"
		}
		out = u.restoreForRollback(context.WithoutCancel(ctx), opID, rec.BackupID, cause, why)
	case recoverRollback:
		out = u.rollback(context.WithoutCancel(ctx), opID, rec.BackupID, rec.RollbackImage, rec.RollbackReason, rec.RollbackApplied)
	default:
		recorded = false
	}
	if recorded {
		u.record("update", map[string]string{
			"status":   "rolled_back",
			"reason":   rec.RollbackReason,
			"image":    rec.RollbackImage,
			"backup":   rec.BackupID,
			"restored": strconv.FormatBool(out.Restored),
			"rollback": out.Mode,
		})
	}
	if err := u.note(opID, func(rec *updateIntent) {
		rec.RollbackPending = false
		rec.RollbackStarted = false
		rec.RollbackMayHaveServed = false
		rec.RollbackApplied = nil
	}); err != nil {
		return err
	}
	return out.Err
}

// savedLogReader reads the newest log the supervisor saved for a container.
type savedLogReader interface {
	SavedLog(id, label string) (string, error)
}

// recoverMigrationReport applies core migrate's report, read by journalMigrateReport,
// to an update whose supervisor stopped before journaling it. Committed migrations
// are held for Recover to undo. With an unknown outcome the new core never started,
// so the pre-update backup is held for Recover to restore; only an update with no
// backup is emailed to the admin instead, unless told says the admin already has
// that email. A run that changed nothing needs neither. It reports whether it sent
// that email.
func (u *Updater) recoverMigrationReport(ctx context.Context, item *updateIntent, logs string, told bool) bool {
	switch {
	case strings.Contains(logs, "migrated=false"):
		item.MigrationRan = "false"
		return false
	case completeMigrateReport(logs) && item.MigrationImage != "":
		item.MigrationRan = "true"
		item.RollbackPending = true
		item.RollbackApplied = undoableVersions(logs)
		item.RollbackReason = "interrupted"
		item.RollbackImage = item.MigrationImage
		item.RollbackMayHaveServed = false
		return false
	}
	item.MigrationRan = "unknown"
	if item.BackupID != "" {
		// No list of versions, so the rollback restores the backup.
		item.RollbackPending = true
		item.RollbackApplied = nil
		item.RollbackReason = "interrupted"
		item.RollbackImage = item.MigrationImage
		item.RollbackMayHaveServed = false
		return false
	}
	if told {
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateCleanupTimeout)
	defer cancel()
	body := "The supervisor stopped while an update's database changes were running, and Togavsu can't tell which of them went in. The current version is running. Togavsu has no pre-update backup, so it leaves the database as it is. If staff see errors, restore the last backup from before the update in Backups. Togavsu is down while it loads, and changes made since that backup are lost."
	u.notify(cctx, "Update needs attention: database changes may have gone in", body)
	return true
}

// containerLogReader reads a container's output straight from Docker.
type containerLogReader interface {
	ContainerLog(ctx context.Context, id string) (string, error)
}

// stoppedOneShotLog stops a core migrate or migrate-down one-shot and reads its
// output: from Docker, or, once Docker no longer has the container, from the log
// the supervisor saved. It reads nothing while the container may still be running,
// because a running one-shot can still add to its report.
// errReportUnreadable means Docker shows the one-shot stopped but couldn't hand
// over its log.
var errReportUnreadable = errors.New("read migrate report")

// unreadableReportTries is how many recoveries in a row may find a stopped
// one-shot's log unreadable before its report counts as unknown. Until then the
// container stays for the next try, since the read may work then.
const unreadableReportTries = 3

// readOrGiveUp turns the last of unreadableReportTries failed reads of a stopped
// one-shot's log into an empty report, which counts as an unknown outcome. Any
// earlier failed read adds to the count and is returned, keeping the container.
func readOrGiveUp(logs string, err error, failures *int) (string, error) {
	if !errors.Is(err, errReportUnreadable) {
		return logs, err
	}
	*failures++
	if *failures < unreadableReportTries {
		return "", err
	}
	return "", nil
}

func (u *Updater) stoppedOneShotLog(id, savedID string) (string, error) {
	stop, cancel := context.WithTimeout(context.Background(), updateCleanupTimeout)
	serr := u.Runtime.Stop(stop, id)
	cancel()
	if serr != nil && !errors.Is(serr, ErrNotFound) {
		// A failed stop can leave the one-shot running, and its log would then be a
		// snapshot it can still add to. The report is read only once Docker shows
		// the container stopped or gone; otherwise it stays for the next try.
		look, cancelLook := context.WithTimeout(context.Background(), updateCleanupTimeout)
		info, ierr := u.Runtime.Inspect(look, id)
		cancelLook()
		if ierr != nil && !errors.Is(ierr, ErrNotFound) {
			return "", fmt.Errorf("stop migrate container: %v; confirm it stopped: %w", serr, ierr)
		}
		if ierr == nil && info.Running {
			return "", fmt.Errorf("stop migrate container: %w", serr)
		}
	}
	logs := ""
	gone := true
	if r, ok := u.Runtime.(containerLogReader); ok {
		read, cancelRead := context.WithTimeout(context.Background(), updateCleanupTimeout)
		live, err := r.ContainerLog(read, id)
		cancelRead()
		switch {
		case err == nil:
			logs, gone = live, false
		case !errors.Is(err, ErrNotFound):
			return "", fmt.Errorf("%w: %v", errReportUnreadable, err)
		}
	}
	if gone && savedID != "" {
		if r, ok := u.Runtime.(savedLogReader); ok {
			logs, _ = r.SavedLog(savedID, logLabelMigrate)
		}
	}
	return logs, nil
}

// journalMigrateReport reads core migrate's report from its one-shot container and
// writes what it found to the journal, before that container is removed. The
// container is stopped first so its log is final. Only a container Docker no longer
// has is read from the log saved when it was removed. A failed read or journal
// write returns an error, and the caller keeps the container for the next try. A
// stopped container whose log still can't be read after unreadableReportTries
// recoveries counts as an unknown outcome, so the pre-update backup is restored.
func (u *Updater) journalMigrateReport(ctx context.Context, item *updateIntent, id string, told bool) error {
	raw, rerr := u.stoppedOneShotLog(id, id)
	logs, err := readOrGiveUp(raw, rerr, &item.ReportReadFailures)
	if err != nil {
		return err
	}
	// The report is applied to a copy, so a failed write leaves the caller's record
	// as it was and the next try reads the report again.
	read := *item
	if u.recoverMigrationReport(ctx, &read, logs, told) {
		read.UnknownNoticeSent = true
	}
	read.ReportRead = true
	if err := u.Journal.Put(read); err != nil {
		return fmt.Errorf("%w: %v", ErrUpdateJournal, err)
	}
	*item = read
	return nil
}

func (u *Updater) reconcileUpdate(ctx context.Context, item updateIntent) error {
	if item.RevertName != "" {
		// The undo's one-shot container is still recorded. When RevertSettled is set,
		// the undo ended in the supervisor that ran it and the admin was emailed;
		// only the container is left. Otherwise the supervisor stopped mid-undo: its
		// report is read and journaled before the container is removed, and
		// finishPendingRollback restores the pre-update backup unless the report shows
		// the undo committed.
		if !item.RevertSettled && !item.RevertUndone {
			// Docker saves a removed undo's log under its container ID, so only the
			// journaled ID finds it; a name would match other one-shots' logs.
			id := item.RevertID
			if id == "" {
				id = item.RevertName
			}
			raw, rerr := u.stoppedOneShotLog(id, item.RevertID)
			logs, err := readOrGiveUp(raw, rerr, &item.RevertReadFailures)
			if err != nil {
				item.Status = "running"
				_ = u.Journal.Put(item)
				return err
			}
			if v := revertedValue(logs); v != "" && v != "none" {
				read := item
				read.RevertUndone = true
				if err := u.Journal.Put(read); err != nil {
					return fmt.Errorf("%w: %v", ErrUpdateJournal, err)
				}
				item = read
			}
		}
		gone := item.RevertID
		if gone == "" {
			gone = item.RevertName
		}
		if err := confirmAbsent(gone, logLabelMigrate, u.Runtime); err != nil {
			item.Status = "running"
			_ = u.Journal.Put(item)
			return err
		}
		item.RevertName = ""
		item.RevertID = ""
		item.RevertSettled = false
		if err := u.Journal.Put(item); err != nil {
			return err
		}
	}
	if item.Cleanup == "migration" || item.Phase == "migration_unknown" || item.Phase == "migration_reported" || item.Phase == "migration_starting" || item.Phase == "migration_created" || item.Phase == "migration_intended" {
		id := item.MigrationID
		if id == "" {
			id = item.MigrationName
		}
		if id == "" {
			item.Status = "running"
			item.Cleanup = "migration"
			item.Phase = cleanupPhase(item.Phase)
			_ = u.Journal.Put(item)
			return errors.New("migration name was not observed")
		}
		// migration_unknown means Docker's reply was lost while core migrate ran.
		started := item.Phase == "migration_starting" || item.Phase == "migration_unknown"
		if item.NextID == "" && item.NextName == "" && started && !item.RollbackPending && !item.ReportRead {
			// The supervisor stopped, or lost Docker's reply, after core migrate
			// started and before its report went in the journal. The one-shot
			// container holds the report, so the report goes in the journal first,
			// and the container is removed only after that write is confirmed.
			told := item.Phase == "migration_unknown" && item.UnknownNoticeSent
			if err := u.journalMigrateReport(ctx, &item, id, told); err != nil {
				item.Status = "running"
				item.Cleanup = "migration"
				_ = u.Journal.Put(item)
				return err
			}
		}
		if err := confirmAbsent(id, logLabelMigrate, u.Runtime); err != nil {
			item.Status = "running"
			item.Cleanup = "migration"
			item.Phase = cleanupPhase(item.Phase)
			_ = u.Journal.Put(item)
			return err
		}
		item.Cleanup = ""
		if item.NextID == "" && item.NextName == "" {
			item.Status = "failed"
			item.Phase = "failed"
			if item.MigrationRan == "" {
				item.MigrationRan = "unknown"
			}
			item.Finished = u.now().UTC()
			return u.Journal.Put(item)
		}
	}
	live, lerr := u.readLive(ctx)
	if item.NextID != "" || item.NextName != "" {
		if lerr != nil || live == "" {
			return ErrProxyUnknown
		}
		host, port, herr := splitUpstream(live)
		hits, merr := u.containersForHost(ctx, host)
		if herr != nil || merr != nil || port == "" || len(hits) != 1 {
			item.Cleanup = "proxy_unreconciled"
			item.Status = "running"
			_ = u.Journal.Put(item)
			return ErrProxyUnknown
		}
		hit := hits[0]
		switch {
		case hit.ID == item.NextID || (item.NextName != "" && hit.Name == item.NextName):
			if err := u.persistObservedRoute(live); err != nil {
				item.Status = "running"
				item.Cleanup = "route_file"
				item.Phase = "route_unpersisted"
				_ = u.Journal.Put(item)
				return err
			}
			if item.CurrentID != "" {
				if err := confirmAbsent(item.CurrentID, logLabelCore, u.Runtime); err != nil {
					item.Cleanup = "previous"
					_ = u.Journal.Put(item)
					return err
				}
			}
			item.Status = "completed"
			item.Phase = "completed"
			item.Cleanup = ""
			item.Finished = u.now().UTC()
			return u.Journal.Put(item)
		case hit.ID == item.CurrentID || (item.CurrentName != "" && (hit.Name == item.CurrentName || containerMatchesHost(hit, item.CurrentName))):
			if err := u.persistObservedRoute(live); err != nil {
				item.Status = "running"
				item.Cleanup = "route_file"
				item.Phase = "route_unpersisted"
				_ = u.Journal.Put(item)
				return err
			}
			id := item.NextID
			if id == "" {
				id = item.NextName
			}
			if err := u.clearUnstartedCandidate(ctx, &item, id); err != nil {
				item.Status = "running"
				item.Cleanup = "replacement"
				_ = u.Journal.Put(item)
				return err
			}
			if err := confirmAbsent(id, logLabelCore, u.Runtime); err != nil {
				item.Cleanup = "replacement"
				_ = u.Journal.Put(item)
				return err
			}
			item.Status = "failed"
			item.Phase = "failed"
			item.Cleanup = ""
			item.Finished = u.now().UTC()
			return u.Journal.Put(item)
		default:
			item.Cleanup = "proxy_unreconciled"
			item.Status = "running"
			_ = u.Journal.Put(item)
			return ErrProxyUnknown
		}
	}
	if item.Cleanup == "proxy_unreconciled" {
		return ErrProxyUnknown
	}
	item.Status = "failed"
	item.Cleanup = ""
	item.Finished = u.now().UTC()
	return u.Journal.Put(item)
}

// clearUnstartedCandidate reads Docker's state for the new core before recovery
// removes it. The supervisor journals that the new core is starting just before
// it asks Docker to start it, so a stop between the two leaves the core in
// Docker's created state: it never ran and changed nothing, and the started mark
// is cleared in the journal before the container goes. Any other state, or a
// failed read, leaves the mark, because the core may have run.
func (u *Updater) clearUnstartedCandidate(ctx context.Context, item *updateIntent, id string) error {
	if !item.CandidateStarted || id == "" || u.Runtime == nil {
		return nil
	}
	found, err := u.Runtime.Inspect(ctx, id)
	if err != nil || found.State != "created" {
		return nil
	}
	cleared := *item
	cleared.CandidateStarted = false
	if err := u.Journal.Put(cleared); err != nil {
		return journalErr(err)
	}
	*item = cleared
	return nil
}

// logSaver is the Runtime that can save a container's logs before removing it.
type logSaver interface {
	SaveLogs(ctx context.Context, id, label string)
}

// Labels for the saved log file of a container confirmAbsent removes.
const (
	logLabelCore    = "core"
	logLabelMigrate = "migrate"
)

// confirmAbsent stops, saves the logs of and removes a container, then checks
// it's gone. The stop and the log save can take most of a minute together.
func confirmAbsent(id, label string, rt Runtime) error {
	if id == "" || rt == nil {
		return errors.New("container was not observed")
	}
	stop, cancelStop := context.WithTimeout(context.Background(), updateCleanupTimeout)
	_ = rt.Stop(stop, id)
	cancelStop()
	// Docker deletes a container's logs with it, so they're saved to the log folder
	// after the stop, with its last lines, and before the remove.
	if s, ok := rt.(logSaver); ok {
		s.SaveLogs(context.Background(), id, label)
	}
	clean, cancel := context.WithTimeout(context.Background(), updateCleanupTimeout)
	defer cancel()
	_ = rt.Remove(clean, id)
	_, err := rt.Inspect(clean, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("container %s still present", id)
}

func versionOf(c ContainerInfo) string {
	if c.Labels != nil && c.Labels["togavsu.version"] != "" {
		return c.Labels["togavsu.version"]
	}
	return ""
}

func newer(latest, current string) bool {
	if latest == "" {
		return false
	}
	if current == "" {
		return true
	}
	lp, okL := parseSemver(latest)
	cp, okC := parseSemver(current)
	if !okL || !okC {
		return latest != current
	}
	for i := 0; i < 3; i++ {
		if lp[i] != cp[i] {
			return lp[i] > cp[i]
		}
	}
	return false
}

func parseSemver(v string) ([3]int, bool) {
	v = strings.TrimPrefix(v, "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

// CLIVerifier runs cosign against the release public key. Without a key it
// rejects the image and does not claim the image is signed. The check is
// "cosign verify --key": a key file and the registry, nothing else on the
// network. scripts/ci/test-supervisor-signatures.sh runs the same call with the
// image's cosign and no route out, and checks that a wrong key, a changed image
// and a missing signature are each refused.
type CLIVerifier struct {
	Cosign  string
	KeyPath string
	// Flags are extra cosign verify flags from COSIGN_VERIFY_FLAGS, limited to
	// AllowedCosignFlags. An install whose release signatures are not in the
	// public transparency log, or a local test registry, sets them.
	Flags []string
	Run   func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// AllowedCosignFlags are the only cosign verify flags COSIGN_VERIFY_FLAGS may
// set. Each one loosens transport or the transparency-log check; none skips
// the signature check against the release key.
var AllowedCosignFlags = map[string]bool{
	"--insecure-ignore-tlog=true":    true,
	"--allow-http-registry=true":     true,
	"--allow-insecure-registry=true": true,
}

// ParseCosignFlags splits COSIGN_VERIFY_FLAGS on whitespace and refuses any
// flag outside AllowedCosignFlags.
func ParseCosignFlags(raw string) ([]string, error) {
	var out []string
	for _, f := range strings.Fields(raw) {
		if !AllowedCosignFlags[f] {
			return nil, fmt.Errorf("COSIGN_VERIFY_FLAGS %q: %w", f, ErrBadRequest)
		}
		out = append(out, f)
	}
	return out, nil
}

func (v CLIVerifier) Verify(ctx context.Context, image string) error {
	if v.KeyPath == "" {
		return ErrReleaseKeyUnconfigured
	}
	if image == "" {
		return ErrSignature
	}
	bin := v.Cosign
	if bin == "" {
		bin = "cosign"
	}
	run := v.Run
	if run == nil {
		run = execCombined
	}
	args := append([]string{"verify", "--key", v.KeyPath}, v.Flags...)
	out, err := run(ctx, bin, append(args, image)...)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrSignature, Scrub(strings.TrimSpace(string(out))))
	}
	return nil
}
