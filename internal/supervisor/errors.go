package supervisor

import (
	"errors"
	"fmt"
)

var (
	ErrPassphraseRequired = errors.New("backup passphrase is not set")
	ErrDecrypt            = errors.New("backup could not be decrypted")
	ErrChecksum           = errors.New("backup checksum mismatch")
	ErrNotFound           = errors.New("not found")
	ErrOutsideWindow      = errors.New("outside update window")
	ErrUpdatesPaused      = errors.New("updates are paused")
	ErrSignature          = errors.New("image signature rejected")
	// ErrReleaseKeyUnconfigured is a signature refusal because no release
	// key is installed. It is still ErrSignature for callers and the API.
	ErrReleaseKeyUnconfigured   = fmt.Errorf("%w: release key is not configured", ErrSignature)
	ErrBusy                     = errors.New("another supervisor operation is running")
	ErrReleaseIndexUnconfigured = errors.New("release index is not configured")
	ErrMigratorUnconfigured     = errors.New("migrator is not configured")
	ErrBackupUnconfigured       = errors.New("pre-update backup is not configured")
	ErrNoCore                   = errors.New("no core container is running")
	ErrUnsafePath               = errors.New("archive path is unsafe")
	ErrBadRequest               = errors.New("bad request")
	ErrUnauthorized             = errors.New("unauthorized")
	ErrHealth                   = errors.New("health check failed")
	ErrArchive                  = errors.New("backup archive is invalid")
	ErrDestination              = errors.New("backup destination failed")
	// ErrRemoteUncertain means the wait for a destination ended while the
	// remote work may still be running. A blocked filesystem call is not
	// cancelled; the operation stays tracked until that call returns.
	ErrRemoteUncertain = fmt.Errorf("%w: remote operation outcome is uncertain", ErrDestination)
	// ErrMigrationNotReversible means a migration the update applied has no down
	// section, so it can't be undone in place and the pre-update backup is restored.
	ErrMigrationNotReversible = errors.New("migration has no down section")
	// ErrRevertCleanup means migrate-down's one-shot container couldn't be removed,
	// whatever the undo did. On its own it means the undo committed and stands.
	ErrRevertCleanup = errors.New("migrate-down container not removed")
	// ErrRevertAfterCommit means migrate-down reported its undo committed and then
	// exited with an error (the ledger check after it, say). The undo stands.
	ErrRevertAfterCommit = errors.New("migrate-down failed after its undo committed")
	// ErrMigrationNotJournaled means core migrate's report couldn't be written to the
	// update journal. The update stops and undoes the changes while it still has them.
	ErrMigrationNotJournaled = errors.New("migration result not written to the update journal")
	// ErrUpdateJournal means the update journal couldn't be written before an undo,
	// so nothing was undone. The update never falls back to a backup restore on it.
	ErrUpdateJournal = errors.New("update journal not written")
	// ErrRevertFailed means migrate-down didn't start or exited with an error, so
	// nothing was undone.
	ErrRevertFailed      = errors.New("migrate-down failed")
	ErrRestoreCleanup    = errors.New("restored database is live and the previous database was not dropped")
	ErrProxyUnreconciled = errors.New("caddy kept the new upstream and it could not be rolled back")
	// ErrSwitchNotApplied means Caddy never took the new upstream: the switch was
	// refused before or by /load, so the new core answered no requests.
	ErrSwitchNotApplied    = errors.New("caddy did not take the new upstream")
	ErrCleanupUnreconciled = errors.New("aborted update container was not stopped and removed")
	ErrMigrationUnknown    = errors.New("migration outcome is unknown")
	ErrProxyUnknown        = errors.New("caddy upstream is not one managed container")
	ErrShuttingDown        = errors.New("supervisor is shutting down")
	ErrRecoveryRequired    = errors.New("a restore is waiting for recovery")
	// ErrNoModuleCopy refuses to delete a module's data volume when the backup the
	// delete relies on holds no copy of it.
	ErrNoModuleCopy = errors.New("the backup has no copy of the module's files")
	// errFilesLost is a committed restore whose spooled file export did not survive
	// a supervisor restart, so the core never wrote those bytes.
	errFilesLost              = errors.New("the restore's file export was lost before the core wrote it")
	ErrFileRestoreUnsupported = errors.New("archived file bytes cannot be restored until a storage backend adapter exists")
	// ErrBackupExists means an imported archive names a backup id that is
	// already on the local volume. That archive is restored by backup_id.
	ErrBackupExists = errors.New("a backup with this id is already on the local volume; restore it by backup_id")
	// ErrModuleImage means Docker couldn't download a module's image: the registry
	// refused the pull, doesn't have the image, or didn't answer.
	ErrModuleImage = errors.New("the module's image couldn't be downloaded")
	// ErrVolumeMismatch means an owned module container still mounts a data volume
	// whose name this installation would replace. Retrying will not settle it.
	ErrVolumeMismatch = errors.New("module data volume does not match this installation")
	// ErrTooLarge means an uploaded or fetched archive passed the size bound.
	ErrTooLarge = errors.New("backup archive is larger than the restore size limit")
)

// PublicCode maps an error to a stable API code. Unknown errors become
// "internal" so connection strings and host details stay in the log.
func PublicCode(err error) (code string, status int) {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return "unauthorized", 401
	case errors.Is(err, ErrNotFound):
		return "not_found", 404
	case errors.Is(err, ErrPassphraseRequired):
		return "passphrase_required", 409
	case errors.Is(err, ErrOutsideWindow):
		return "outside_update_window", 409
	case errors.Is(err, ErrUpdatesPaused):
		return "updates_paused", 409
	case errors.Is(err, ErrVolumeMismatch):
		return "module_volume_mismatch", 409
	case errors.Is(err, ErrBusy):
		return "operation_in_progress", 409
	case errors.Is(err, ErrShuttingDown):
		return "shutting_down", 409
	case errors.Is(err, ErrRecoveryRequired):
		return "recovery_required", 409
	case errors.Is(err, ErrFileRestoreUnsupported):
		return "file_restore_unsupported", 409
	case errors.Is(err, ErrBackupExists):
		return "backup_exists", 409
	case errors.Is(err, ErrTooLarge):
		return "too_large", 413
	case errors.Is(err, ErrPublicDemo):
		return "demo_unavailable", 403
	case errors.Is(err, ErrBadRequest):
		return "bad_request", 400
	case errors.Is(err, ErrCarryUnreadable):
		return "carryover_unreadable", 409
	case errors.Is(err, ErrDecrypt):
		return "decrypt_failed", 400
	case errors.Is(err, ErrChecksum), errors.Is(err, ErrUnsafePath), errors.Is(err, ErrArchive):
		return "invalid_backup", 422
	case errors.Is(err, ErrSignature), errors.Is(err, ErrHealth):
		return "update_refused", 422
	case errors.Is(err, ErrReleaseIndexUnconfigured), errors.Is(err, ErrMigratorUnconfigured):
		return "not_configured", 503
	case errors.Is(err, ErrNoCore):
		return "no_core", 409
	case errors.Is(err, ErrModuleImage):
		return "module_image_unavailable", 502
	case errors.Is(err, ErrDestination):
		return "destination_failed", 502
	case errors.Is(err, ErrRestoreCleanup):
		return "restore_cleanup_pending", 409
	case errors.Is(err, ErrProxyUnreconciled):
		return "proxy_unreconciled", 409
	case errors.Is(err, ErrCleanupUnreconciled):
		return "cleanup_unreconciled", 409
	case errors.Is(err, ErrMigrationUnknown):
		return "migration_unknown", 409
	case errors.Is(err, ErrProxyUnknown):
		return "proxy_unknown", 409
	case errors.Is(err, ErrNoModuleCopy):
		return "backup_lacks_module_data", 409
	case errors.Is(err, ErrPinned):
		return "backup_pinned", 409
	case errors.Is(err, ErrBackupUnreadable):
		return "backup_unreadable", 409
	case errors.Is(err, errForeignVolume):
		return "volume_not_module_data", 409
	default:
		return "internal", 500
	}
}
