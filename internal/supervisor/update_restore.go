package supervisor

import (
	"context"
	"errors"
)

// RestoreSourceUpdate marks a restore that a failed update ran to put the database
// back as it was before the update.
const RestoreSourceUpdate = "update-rollback"

// RestoreForUpdate restores the pre-update backup backupID for an update that failed
// after its migrations changed the database and couldn't undo them in place. Update
// already holds the gate and has run recovery, so this admits the restore under that
// gate instead of taking it again, then runs it like any other restore: it stops every
// core, takes a safety backup, loads the archive and starts the stopped cores again.
// Changes made after the backup are lost; the safety backup keeps them.
func (o *Operations) RestoreForUpdate(ctx context.Context, backupID string) error {
	if o.shutting.Load() {
		return ErrShuttingDown
	}
	pass, err := o.snapshotPass()
	if err != nil {
		_, ferr := o.failedRestore(backupID, RestoreSourceUpdate, err)
		return ferr
	}
	if o.ApplyDump == nil && o.ApplyRestore == nil {
		_, ferr := o.failedRestore(backupID, RestoreSourceUpdate, errors.New("database restore is not configured"))
		return ferr
	}
	man, err := o.Store.Validate(backupID, pass)
	if err == nil && (len(man.Files) > 0 || (man.FileBytes != nil && o.RestoreFiles == nil)) {
		err = ErrFileRestoreUnsupported
	}
	if err != nil {
		_, ferr := o.failedRestore(backupID, RestoreSourceUpdate, err)
		return ferr
	}
	opID, err := newRestoreOpID(o.now())
	if err != nil {
		return err
	}
	rec := RestoreRecord{ID: opID, BackupID: backupID, Source: RestoreSourceUpdate, Status: "accepted", Started: o.now().UTC()}
	if _, err := o.persist(rec, phaseAccepted, nil); err != nil {
		return err
	}
	o.active.Add(1)
	done, err := o.runRestore(rec, o.active.Done)
	if err == nil && done.Status != "completed" {
		err = errors.New("restore " + done.ID + " ended " + done.Status)
	}
	return err
}

// UpdateRestoreStatus reports the status of the newest restore a failed update ran
// for backupID, read from the restore journal. The updater checks it before it
// restores, so a restore that began while the update journal couldn't record it
// isn't run a second time.
func (o *Operations) UpdateRestoreStatus(backupID string) (status string, found bool, err error) {
	if o.Journal == nil {
		return "", false, nil
	}
	rec, ok, err := o.Journal.UpdateRestore(backupID)
	if err != nil || !ok {
		return "", false, err
	}
	return rec.Status, true, nil
}
