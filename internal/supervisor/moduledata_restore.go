package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// keptModuleData is a restore's hold on its modules and its checked module data,
// moved out of the archive's workspace so it outlives Store.Restore.
type keptModuleData struct {
	entries []RestoredModuleData
	cleanup func()
	// safety is the backup this restore took first; it holds the module data that
	// was there before.
	safety string
	// release decides, module by module, what runs once the restore is done with
	// the modules (HoldModules).
	release func(ctx context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error
	// unshare ends the restore's share of the module lifecycle lock.
	unshare func()
	// installed is each held module's version when the restore stopped it, and
	// installedDeployments the fingerprint of its logins then.
	installed            map[string]string
	installedDeployments map[string]string
	runningBefore        map[string]bool
	ready                map[string]bool
	warned               bool
	// listed, versions: the backup's record of the modules installed when it was
	// taken (Manifest.ModulesListed, ModuleVersions).
	listed   bool
	versions map[string]string
	// deployments is the backup's record of each module's logins
	// (Manifest.ModuleDeployments).
	deployments map[string]string
	// heldAtBackup are the modules a restore had left stopped when the backup was
	// taken (Manifest.ModulesHeld).
	heldAtBackup map[string]bool
	// databaseOnly are the running modules with no data volume. The restore stops
	// them too, since they write to the database, and starts them again only once the
	// restore has finished, file import included, and only when the restored
	// database had each running at the version installed now.
	databaseOnly []string
	// databaseOnlyVersions is each database-only module's version when the restore
	// stopped it.
	databaseOnlyVersions map[string]string
	// databaseOnlyDeployments is the fingerprint of each database-only module's
	// logins when the restore stopped it.
	databaseOnlyDeployments map[string]string
}

// outcomes is outcome with every database-only module started again, unless outcome
// names it.
func (k keptModuleData) outcomes(outcome map[string]HoldOutcome) map[string]HoldOutcome {
	return k.databaseOnlyAs(HoldResume, outcome)
}

// databaseOnlyAs is outcome with every database-only module given as, unless
// outcome names it.
func (k keptModuleData) databaseOnlyAs(as HoldOutcome, outcome map[string]HoldOutcome) map[string]HoldOutcome {
	if len(k.databaseOnly) == 0 {
		return outcome
	}
	out := map[string]HoldOutcome{}
	for _, m := range k.databaseOnly {
		out[m] = as
	}
	for m, o := range outcome {
		out[m] = o
	}
	return out
}

// databaseOnlyMismatch returns, for each database-only module the restored database
// can't run as it is now, why: the backup didn't have it running, had another
// version running, or had it running with other logins. Disabling and enabling a
// module gives it a new database password and core token without changing its
// version, and the restored records name the old ones, so a module whose logins the
// backup didn't record, or recorded as others, stays stopped until an admin
// reconnects it. An archive that doesn't list its modules can't say, so every
// database-only module stays stopped after it.
func (k keptModuleData) databaseOnlyMismatch() map[string]string {
	out := map[string]string{}
	for _, m := range k.databaseOnly {
		have, backed := k.databaseOnlyVersions[m], k.versions[m]
		switch {
		case !k.listed:
			out[m] = m + ": stopped: this backup doesn't say which modules were running when it was taken, so start it once you've checked it works with the restored records."
		case backed == "":
			out[m] = m + ": stopped: it wasn't running when this backup was taken, so the restored database may not have it installed. Install or start it again to use it."
		case have != "" && backed != have:
			out[m] = m + ": stopped: the backup had version " + backed + " running and version " + have + " is installed. Install version " + backed + " to run it."
		case k.deployments[m] == "" || k.deployments[m] != k.databaseOnlyDeployments[m]:
			out[m] = m + ": stopped: " + loginsChanged(k.deployments[m])
		}
	}
	return out
}

// loginsChanged says why a module's logins may not match the restored records,
// given the backup's fingerprint of them, and how to reconnect it.
func loginsChanged(backed string) string {
	why := "this backup didn't record which logins it ran with, so the restored records may not match the logins it has now."
	if backed != "" {
		why = "it was set up again with new logins after this backup was taken, so the restored records name its old ones."
	}
	return why + " Use Reconnect under Administrative > Modules and marketplace after checking the files."
}

// finish runs the release with outcome and rest, then ends the restore's share of
// the lifecycle lock.
func (k keptModuleData) finish(ctx context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error {
	if k.unshare != nil {
		defer k.unshare()
	}
	if k.release == nil {
		return nil
	}
	return k.release(ctx, k.outcomes(outcome), rest)
}

// modulesAfterFiles is a restore's hold once its module files are written: every
// module it stopped is marked to stay stopped, and the hold lasts until the
// restore's file import is done, so no admin start runs a module that would write
// rows a rollback to the safety backup would drop.
type modulesAfterFiles struct {
	k keptModuleData
}

// releaseModulesAfterFiles ends the hold of the restore rec once its file import
// is done. Every module the restore stopped stays stopped until an admin starts it,
// so none runs against the restored rows before someone has looked at it; the
// restore's notice names them. Holding until now keeps installs, starts and stops
// out while a file write could still roll the database back.
//
// A database-only module the restore stopped starts again here, once the restore is
// done, if the restored database had it running at the version installed now;
// otherwise it stays stopped and its line says why.
func (o *Operations) releaseModulesAfterFiles(rec RestoreRecord) RestoreRecord {
	return o.releaseModulesAfter(rec, databaseOnlyChecked)
}

// How a restore's hold ends for its database-only modules.
type databaseOnlyEnd int

const (
	// databaseOnlyChecked starts each one the restored database had running at the
	// version installed now.
	databaseOnlyChecked databaseOnlyEnd = iota
	// databaseOnlyRolledBack starts them all: a rollback put back the database they
	// were running on.
	databaseOnlyRolledBack
	// databaseOnlyKept leaves them all stopped.
	databaseOnlyKept
)

func (o *Operations) releaseModulesAfter(rec RestoreRecord, end databaseOnlyEnd) RestoreRecord {
	o.jobsMu.Lock()
	p, ok := o.moduleWaiting[rec.ID]
	delete(o.moduleWaiting, rec.ID)
	o.jobsMu.Unlock()
	if !ok {
		return rec
	}
	outcome := map[string]HoldOutcome{}
	var lines []string
	switch end {
	case databaseOnlyChecked:
		for m := range p.k.ready {
			outcome[m] = HoldResume
		}
		mismatch := p.k.databaseOnlyMismatch()
		for _, m := range p.k.databaseOnly {
			if why, bad := mismatch[m]; bad {
				outcome[m] = HoldKeep
				lines = append(lines, why)
				slog.Warn("restore: database-only module stays stopped", "restore", rec.ID, "module", m, "reason", why)
			}
		}
	case databaseOnlyKept:
		for _, m := range p.k.databaseOnly {
			outcome[m] = HoldKeep
			lines = append(lines, m+": stopped: putting the previous database back didn't finish, so start it once the database is right.")
		}
	}
	err := p.k.finish(context.Background(), outcome, HoldKeep)
	if err == nil && end == databaseOnlyChecked {
		var stillStopped []string
		for _, m := range rec.ModulesStopped {
			if !p.k.ready[m] {
				stillStopped = append(stillStopped, m)
			}
		}
		rec.ModulesStopped = stillStopped
	}
	rec.ModuleData = append(append([]string(nil), rec.ModuleData...), lines...)
	for m, o := range outcome {
		if o == HoldKeep && !contains(rec.ModulesStopped, m) {
			rec.ModulesStopped = append(rec.ModulesStopped, m)
		}
	}
	sort.Strings(rec.ModulesStopped)
	if err != nil {
		slog.Error("restore: modules not marked stopped", "restore", rec.ID, "err", err)
		rec.ModuleData = append(rec.ModuleData, "not marked stopped after the restore, though they stay stopped: "+Scrub(err.Error()))
		rec.ModuleDataFailed = true
	}
	o.noteModuleData(rec, p.k.safety, rec.ModuleDataFailed || err != nil || len(lines) > 0, p.k.warned)
	return rec
}

// waitForFiles keeps the restore's hold until its file import is done.
func (o *Operations) waitForFiles(id string, k keptModuleData) {
	o.jobsMu.Lock()
	defer o.jobsMu.Unlock()
	if o.moduleWaiting == nil {
		o.moduleWaiting = map[string]modulesAfterFiles{}
	}
	o.moduleWaiting[id] = modulesAfterFiles{k: k}
}

// leaveModulesWaiting ends the restore's share of the lifecycle lock. The modules
// it stopped are already marked to stay stopped (importModuleData); a module whose
// mark didn't save keeps its restart marker, which names this restore, so the
// supervisor's next start keeps it stopped too.
func (o *Operations) leaveModulesWaiting(id string) {
	o.jobsMu.Lock()
	p, ok := o.moduleWaiting[id]
	delete(o.moduleWaiting, id)
	o.jobsMu.Unlock()
	if ok {
		if err := p.k.finish(context.Background(), p.k.databaseOnlyAs(HoldKeep, nil), HoldKeep); err != nil {
			slog.Error("restore: pending modules not marked stopped", "restore", id, "err", err)
		}
	}
}

// moduleData is the runtime's module data copier, or nil when it has none.
func (o *Operations) moduleData() ModuleData {
	md, _ := o.Runtime.(ModuleData)
	return md
}

// holdModules stops every module with a data volume before the restore's safety
// backup and keeps them stopped until their files are back, so no module writes
// anything between the safety backup's copy and the swap that the safety backup
// would not hold. Installs, removals, starts and stops are refused as busy for the
// same span.
func (o *Operations) holdModules(ctx context.Context, id string) error {
	md := o.moduleData()
	if md == nil {
		return nil
	}
	shared, err := takeLocks(modulesShared(md))
	if err != nil {
		return err
	}
	unshare := shared.release
	vols, err := md.ListModuleVolumes(ctx)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	modules := make([]string, 0, len(vols))
	for _, v := range vols {
		modules = append(modules, v.Module)
	}
	// A module with no data volume still writes to the database with its login, so
	// it stops too, or it could write to the database the dump replaces.
	running, err := md.RunningModules(ctx)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	withVolume := map[string]bool{}
	for _, m := range modules {
		withVolume[m] = true
	}
	runningBefore := map[string]bool{}
	heldBefore, err := md.HeldModules(ctx)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	var databaseOnly []string
	for _, m := range running {
		if !heldBefore[m] {
			runningBefore[m] = true
		}
		if !withVolume[m] {
			databaseOnly = append(databaseOnly, m)
		}
	}
	installed, err := md.ModuleVersions(ctx, modules)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	installedDeployments, err := md.ModuleDeployments(ctx, modules)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	databaseOnlyVersions, err := md.ModuleVersions(ctx, databaseOnly)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	databaseOnlyDeployments, err := md.ModuleDeployments(ctx, databaseOnly)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	release, err := md.HoldModules(WithHoldOwner(ctx, id), append(append([]string(nil), modules...), databaseOnly...))
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	k := keptModuleData{
		cleanup:                 func() {},
		databaseOnly:            databaseOnly,
		databaseOnlyVersions:    databaseOnlyVersions,
		databaseOnlyDeployments: databaseOnlyDeployments,
		installed:               installed,
		installedDeployments:    installedDeployments,
		runningBefore:           runningBefore,
		unshare:                 unshare,
		release:                 release,
	}
	o.jobsMu.Lock()
	if o.moduleSpool == nil {
		o.moduleSpool = map[string]keptModuleData{}
	}
	o.moduleSpool[id] = k
	o.jobsMu.Unlock()
	return nil
}

// keepModuleData spools the restore's module data next to the restore's hold, so
// it can be written once the database it matches is live.
func (o *Operations) keepModuleData(id string, payload RestorePayload, safety string) error {
	o.jobsMu.Lock()
	k, ok := o.moduleSpool[id]
	o.jobsMu.Unlock()
	if !ok {
		return errors.New("module data: the restore holds no modules")
	}
	k.safety = safety
	k.listed = payload.Manifest.ModulesListed
	k.versions = payload.Manifest.ModuleVersions
	k.deployments = payload.Manifest.ModuleDeployments
	k.heldAtBackup = map[string]bool{}
	for _, m := range payload.Manifest.ModulesHeld {
		k.heldAtBackup[m] = true
	}
	if len(payload.ModuleData) > 0 {
		dir, cleanup, err := o.Store.plaintextWorkspace("restore-modules-")
		if err != nil {
			return err
		}
		kept := make([]RestoredModuleData, 0, len(payload.ModuleData))
		for _, e := range payload.ModuleData {
			dest := filepath.Join(dir, e.Module+".tar")
			if err := os.Rename(e.Path, dest); err != nil {
				cleanup()
				return err
			}
			kept = append(kept, RestoredModuleData{Module: e.Module, Path: dest, Unusable: e.Unusable, NotQuiet: e.NotQuiet, Omitted: e.Omitted})
		}
		k.entries = kept
		k.cleanup = cleanup
	}
	o.jobsMu.Lock()
	o.moduleSpool[id] = k
	o.jobsMu.Unlock()
	return nil
}

func (o *Operations) takeModuleData(id string) (keptModuleData, bool) {
	o.jobsMu.Lock()
	defer o.jobsMu.Unlock()
	k, ok := o.moduleSpool[id]
	delete(o.moduleSpool, id)
	return k, ok
}

// takeModuleDataForImport takes the spool and counts the import in FileHold until
// done is called.
func (o *Operations) takeModuleDataForImport(id string) (keptModuleData, bool, func()) {
	o.jobsMu.Lock()
	defer o.jobsMu.Unlock()
	k, ok := o.moduleSpool[id]
	delete(o.moduleSpool, id)
	if !ok {
		return k, false, func() {}
	}
	o.moduleImporting++
	var once sync.Once
	return k, true, func() {
		once.Do(func() {
			o.jobsMu.Lock()
			o.moduleImporting--
			o.jobsMu.Unlock()
		})
	}
}

// dropModuleData removes a spool that no step wrote, such as after a restore that
// failed before the swap.
func (o *Operations) dropModuleData(id string) {
	if k, ok := o.takeModuleData(id); ok {
		if err := k.finish(context.Background(), nil, HoldResume); err != nil {
			slog.Error("restore: modules not started again", "restore", id, "err", err)
		}
		k.cleanup()
	}
}

// settleModuleData handles a spool that no step wrote once a restore returns.
// A restore that ended without the swap taking effect starts the held modules on
// their untouched files. A restore left open after the journal recorded the swap's
// commit writes the volumes now, since the restored database is live. One left open
// before the swap was confirmed keeps the modules stopped, as the core is, and
// records why; the next recovery starts them or keeps them stopped once it knows
// which database is live.
func (o *Operations) settleModuleData(id string, done RestoreRecord) RestoreRecord {
	o.jobsMu.Lock()
	_, ok := o.moduleSpool[id]
	o.jobsMu.Unlock()
	if !ok {
		return done
	}
	if done.Status != "running" {
		o.dropModuleData(id)
		return done
	}
	if db := o.databaseOf(id); db != nil && db.SwapCommitted && !db.SwapRolledBack {
		// The files aren't in yet; the modules wait for the recovery that finishes
		// the restore.
		done = o.importModuleData(done)
		o.leaveModulesWaiting(id)
		return done
	}
	k, ok := o.takeModuleData(id)
	if !ok {
		return done
	}
	k.cleanup()
	// The modules stay stopped with their restart markers: the supervisor's next
	// recovery starts them if the swap rolled back and keeps them stopped if it
	// committed (importModuleData).
	if k.unshare != nil {
		k.unshare()
	}
	item, _ := o.journalItem(id)
	phase := item.Phase
	if phase == "" {
		phase = phaseSwapIntended
	}
	saved, err := o.persist(done, phase, func(cur *journalRecord) { cur.ModuleData = moduleDataUnconfirmed })
	if err != nil {
		slog.Error("restore: module data state not saved", "restore", id, "err", err)
		return done
	}
	slog.Warn("restore: module data not written; the swap is unconfirmed, modules stay stopped", "restore", id)
	return saved
}

func clearModuleData(cur *journalRecord) {
	cur.ModuleData = ""
	cur.ModuleDataSafety = ""
}

// importModuleData writes each module's data volume from the restored backup as soon
// as the swap commits, before the core starts, so module files match module records
// even when the core doesn't come back and the restore stays pending. A
// module that fails is reported and the others still go back; the restore itself
// goes on, since the database is in place. A module whose
// volume is here but not in the backup is left as it was.
func (o *Operations) importModuleData(rec RestoreRecord) RestoreRecord {
	item, _ := o.journalItem(rec.ID)
	kept, ok, done := o.takeModuleDataForImport(rec.ID)
	defer done()
	md := o.moduleData()
	if !ok {
		if item.ModuleData != filesPending && item.ModuleData != moduleDataUnconfirmed && item.ModuleData != moduleDataListed {
			return rec
		}
		line := "Module files weren't put back because the supervisor restarted during the restore. Restore this backup again to bring them back."
		switch item.ModuleData {
		case moduleDataUnconfirmed:
			line = "Module files weren't put back because Togavsu couldn't confirm the database swap during the restore. Restore this backup again to bring them back."
		case moduleDataListed:
			line = "Modules the restore stopped stay stopped because the supervisor restarted before it checked which were installed after this backup. Restore this backup again, or start each one that the restored database has."
		}
		rec.ModuleData = []string{line}
		rec.ModuleDataFailed = true
		// The restored database is live and the modules' files are from before, so
		// the modules the restore stopped stay stopped until a restore puts their
		// files back or the admin starts them.
		o.leaveModulesDown()
		if md != nil {
			if held, err := md.HeldModules(context.Background()); err == nil {
				for m := range held {
					rec.ModulesStopped = append(rec.ModulesStopped, m)
				}
				sort.Strings(rec.ModulesStopped)
			}
		}
		o.noteModuleData(rec, item.ModuleDataSafety, true, false)
		return rec
	}
	defer kept.cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), o.restoreTimeout())
	defer cancel()
	// Each module's state folder and step go to the restore's record on disk before
	// the step runs, so the supervisor's next start knows which folder to settle.
	ctx = WithModuleProgress(WithHoldOwner(ctx, rec.ID), func(module string, s ModuleStep) error {
		return o.saveModuleStep(rec.ID, module, s)
	})
	// An archive from an older supervisor says nothing about modules: their files
	// stay as they were, and the modules stay stopped like every module a restore
	// stopped.
	var lines []string
	failed, warned := false, false
	inBackup := map[string]bool{}
	// Every module the restore stopped stays stopped until an admin starts it. A
	// module whose files didn't go back, or whose installed version isn't the one
	// the backup's files and rows came from, also gets the reason on its line, since
	// starting it as it is would run it against rows its files or code don't match.
	down := map[string]bool{}
	var replayed []string
	kept.ready = map[string]bool{}
	// A volume this restore may create goes to its record before the write that
	// creates it, so a rollback to the safety backup, which has no copy of it,
	// removes it. When the volumes can't be listed every module written is
	// recorded: the rollback removes only a volume its safety backup has no copy
	// of, and that backup copied every volume there was.
	existing := map[string]bool{}
	if md != nil {
		if vols, err := md.ListModuleVolumes(ctx); err == nil {
			for _, v := range vols {
				existing[v.Module] = true
			}
		} else {
			slog.Warn("restore: module volumes not listed; every module written is recorded as new", "restore", rec.ID, "err", err)
		}
	}
	for _, e := range kept.entries {
		inBackup[e.Module] = true
		if e.Unusable == "" && !existing[e.Module] {
			if err := o.saveModuleVolumeAdded(rec.ID, e.Module); err != nil {
				failed = true
				down[e.Module] = true
				lines = append(lines, e.Module+": not put back, and stopped: "+Scrub(err.Error()))
				slog.Error("restore: module data not put back", "restore", rec.ID, "module", e.Module, "err", err)
				continue
			}
		}
		if e.Unusable != "" {
			failed = true
			down[e.Module] = true
			lines = append(lines, e.Module+": not put back, and stopped: the backup's copy can't be written back: "+Scrub(e.Unusable))
			slog.Error("restore: module data unusable", "restore", rec.ID, "module", e.Module, "reason", e.Unusable)
			continue
		}
		err := importOne(ctx, md, e)
		if err != nil {
			failed = true
			down[e.Module] = true
			lines = append(lines, e.Module+": not put back, and stopped: "+Scrub(err.Error()))
			slog.Error("restore: module data not put back", "restore", rec.ID, "module", e.Module, "err", err)
			continue
		}
		replayed = append(replayed, e.Module)
		slog.Info("restore: module data put back", "restore", rec.ID, "module", e.Module)
		have, backed := kept.installed[e.Module], kept.versions[e.Module]
		var line string
		switch {
		case !kept.listed:
			line = e.Module + ": put back from the backup"
		case have == "":
			line = e.Module + ": put back from the backup; it isn't installed here, so install it to use them"
		case backed != "" && backed != have:
			failed = true
			down[e.Module] = true
			line = e.Module + ": put back from the backup, and stopped: the backup holds version " + backed + " and version " + have + " is installed. Install version " + backed + " to run it."
			slog.Warn("restore: module stopped; installed version differs from the backup's", "restore", rec.ID, "module", e.Module, "backup", backed, "installed", have)
		case kept.heldAtBackup[e.Module]:
			failed = true
			down[e.Module] = true
			line = e.Module + ": put back from the backup, and stopped: it was stopped when this backup was taken because its files and records didn't match. Restore a backup from before then, or start it once its files are right."
			slog.Warn("restore: module stopped; it was held when the backup was taken", "restore", rec.ID, "module", e.Module)
		default:
			line = e.Module + ": put back from the backup"
		}
		// The module installed now may run with other logins than the restored
		// records name, so starting it as it is won't reconnect it.
		if kept.listed && have != "" && (backed == "" || backed == have) {
			if dep := kept.deployments[e.Module]; dep == "" || dep != kept.installedDeployments[e.Module] {
				warned = true
				if !strings.HasSuffix(line, ".") {
					line += "."
				}
				line += " It may not connect as it is: " + loginsChanged(dep)
			}
		}
		// The backup copied this module before it finished its in-flight work, so
		// a record it had just saved may have no file yet.
		if e.NotQuiet != "" {
			warned = true
			if !strings.HasSuffix(line, ".") {
				line += "."
			}
			line += " It hadn't finished its work when the backup was taken, so a file that goes with one of its last records may be missing: " + Scrub(e.NotQuiet)
			slog.Warn("restore: module data was copied before the module finished its work", "restore", rec.ID, "module", e.Module, "reason", e.NotQuiet)
		}
		// The copy left out entries a restore can't write back, so they aren't there.
		if len(e.Omitted) > 0 {
			warned = true
			if !strings.HasSuffix(line, ".") {
				line += "."
			}
			line += fmt.Sprintf(" The backup left out %d %s a restore can't write back, so %s: %s", len(e.Omitted), plural(len(e.Omitted), "entry", "entries"), plural(len(e.Omitted), "it isn't there", "they aren't there"), Scrub(omittedList(e.Omitted)))
			slog.Warn("restore: module data entries the backup left out aren't put back", "restore", rec.ID, "module", e.Module, "entries", e.Omitted)
		}
		if kept.runningBefore[e.Module] && kept.listed && have != "" && backed == have && kept.deployments[e.Module] != "" && kept.deployments[e.Module] == kept.installedDeployments[e.Module] && !kept.heldAtBackup[e.Module] && e.NotQuiet == "" && len(e.Omitted) == 0 {
			kept.ready[e.Module] = true
		}
		lines = append(lines, line)
	}
	// A rollback removes each volume the restore it undoes created, since the
	// safety backup it puts back was taken before that volume existed.
	removed := map[string]bool{}
	for _, m := range item.RemoveModuleVolumes {
		if inBackup[m] {
			continue
		}
		var err error
		if md == nil {
			err = ErrNotFound
		} else {
			err = md.RemoveModuleVolume(ctx, m)
		}
		if err != nil {
			failed = true
			down[m] = true
			lines = append(lines, m+": stopped, with the files the undone restore added still in place: they couldn't be removed: "+Scrub(err.Error()))
			slog.Error("restore: module data the undone restore added not removed", "restore", rec.ID, "module", m, "err", err)
			continue
		}
		removed[m] = true
		lines = append(lines, m+": files the undone restore added are removed; this backup has none for it")
		slog.Info("restore: module data the undone restore added removed", "restore", rec.ID, "module", m)
	}
	var extra []string
	for m := range kept.installed {
		if !inBackup[m] {
			extra = append(extra, m)
		}
	}
	if md != nil {
		if vols, err := md.ListModuleVolumes(ctx); err == nil {
			for _, v := range vols {
				if !inBackup[v.Module] && !contains(extra, v.Module) {
					extra = append(extra, v.Module)
				}
			}
		}
	}
	sort.Strings(extra)
	for _, m := range extra {
		if removed[m] {
			continue
		}
		if _, was := kept.versions[m]; kept.listed && !was && kept.installed[m] != "" {
			// The restored database has no record of a module installed after the
			// backup, so it stays stopped until it is installed again.
			failed = true
			down[m] = true
			lines = append(lines, m+": kept as it was, and stopped: it was installed after this backup, so the restored database doesn't have it. Install it again to use it.")
			slog.Warn("restore: module stopped; installed after the backup", "restore", rec.ID, "module", m)
			continue
		}
		lines = append(lines, m+": kept as it was; the backup has no files for it")
		slog.Info("restore: module data kept; not in the backup", "restore", rec.ID, "module", m)
	}
	// Every module with a container stays stopped; the hold marks them all now and
	// lasts until the restore's files are in (releaseModulesAfterFiles).
	for m, version := range kept.installed {
		if version != "" {
			down[m] = true
		}
	}
	if kept.release != nil {
		// The database-only modules stay held until the restore is done
		// (releaseModulesAfterFiles): the core hasn't checked the restored database
		// yet, and a rollback could still drop what they write.
		leave := map[string]HoldOutcome{}
		for m := range kept.ready {
			leave[m] = HoldLeave
		}
		if err := kept.release(context.WithoutCancel(ctx), kept.databaseOnlyAs(HoldLeave, leave), HoldKeep); err != nil {
			failed = true
			lines = append(lines, "not marked stopped after the restore, though they stay stopped: "+Scrub(err.Error()))
			slog.Error("restore: modules not marked stopped", "restore", rec.ID, "err", err)
		}
	}
	kept.warned = warned
	o.waitForFiles(rec.ID, kept)
	rec.ModuleData = lines
	rec.ModulesStopped = rec.ModulesStopped[:0]
	for m := range down {
		rec.ModulesStopped = append(rec.ModulesStopped, m)
	}
	sort.Strings(rec.ModulesStopped)
	rec.ModuleDataFailed = failed
	phase := item.Phase
	if phase == "" {
		phase = phaseApplied
	}
	if saved, err := o.persist(rec, phase, func(cur *journalRecord) { clearModuleData(cur); cur.ModuleReplayed = replayed }); err == nil {
		rec = saved
	} else {
		// Unjournaled replay is not enough evidence to start a writer.
		kept.ready = nil
		o.waitForFiles(rec.ID, kept)
		rec.ModuleDataFailed = true
		rec.ModuleData = append(rec.ModuleData, "Could not record the completed module imports; modules stay stopped.")
	}
	return rec
}

func importOne(ctx context.Context, md ModuleData, e RestoredModuleData) error {
	if md == nil {
		return ErrNotFound
	}
	f, err := os.Open(e.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	return md.ImportModuleVolume(ctx, e.Module, f)
}

// noteModuleData emails the admins the modules the restore left stopped, with each
// module's line, and how to start them. failed marks a restore whose module files
// didn't all go back as asked; warned, one whose backup copied a module before it
// finished its work.
func (o *Operations) noteModuleData(rec RestoreRecord, safety string, failed, warned bool) {
	if o.Outbox == nil || (!failed && !warned && len(rec.ModulesStopped) == 0) {
		return
	}
	subject := "Restore finished: start these modules"
	body := "The backup's database was restored."
	if failed || warned {
		subject = "Restore needs attention: module files"
		body += " Some modules need attention."
	}
	if len(rec.ModulesStopped) > 0 {
		body += "\n\nThese modules stay stopped until you start them: " + strings.Join(rec.ModulesStopped, ", ") + ". Check each line below first. To reconnect an enabled module after correcting the problem, open Administrative > Modules and use Reconnect."
	}
	if len(rec.ModuleData) > 0 {
		body += "\n\n" + strings.Join(rec.ModuleData, "\n")
	}
	if safety != "" {
		body += "\n\nBackup " + safety + ", taken just before this restore, holds the module files that were there before."
	}
	_ = o.Outbox.Notify(context.Background(), subject, body)
}

// leaveModulesDown turns the restart markers of the modules a restore stopped into
// held markers, so neither this supervisor nor its next start runs them on files
// that don't match the live database.
func (o *Operations) leaveModulesDown() {
	r, ok := o.Runtime.(moduleRecovery)
	if !ok {
		return
	}
	if err := r.RecoverModuleData(context.Background(), nil); err != nil {
		slog.Error("restore: modules not marked stopped", "err", err)
	}
}

// moduleRecovery is the runtime's cleanup of what a stopped module data copy
// left behind (DockerRuntime.RecoverModuleData).
type moduleRecovery interface {
	RecoverModuleData(ctx context.Context, keep func(restore string) bool) error
}

// recoverModules settles what a stopped module data copy left behind once the
// restore journal is recovered. A module a restore stopped stays stopped when that
// restore put the backup's database in place or isn't settled yet, and starts again
// when it didn't take effect. A stop that names no restore stays while any restore
// is unsettled.
func (o *Operations) recoverModules(ctx context.Context) {
	r, ok := o.Runtime.(moduleRecovery)
	if !ok {
		return
	}
	unsettled := o.blockUnresolved() != nil
	keep := func(restore string) bool {
		if restore == "" {
			return unsettled
		}
		return o.restoreTouchedModules(restore)
	}
	if md := o.moduleData(); md != nil {
		if held, err := takeLocks(modulesShared(md)); err == nil {
			defer held.release()
		}
	}
	o.settleModuleSteps(ctx)
	if err := r.RecoverModuleData(ctx, keep); err != nil {
		slog.Error("module data recovery", "err", err)
	}
}

// moduleSettler puts back a half-done module import by the state folder a
// restore's record names (DockerRuntime.SettleModuleState).
type moduleSettler interface {
	SettleModuleState(ctx context.Context, module, st string) error
}

// saveModuleStep saves module's import step to restore id's record on disk.
func (o *Operations) saveModuleStep(id, module string, s ModuleStep) error {
	if o.Journal == nil {
		return nil
	}
	o.journalMu.Lock()
	defer o.journalMu.Unlock()
	cur, ok, err := o.Journal.Latest(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("restore %s has no record", id)
	}
	steps := make(map[string]ModuleStep, len(cur.ModuleSteps)+1)
	for m, v := range cur.ModuleSteps {
		steps[m] = v
	}
	steps[module] = s
	cur.ModuleSteps = steps
	return o.Journal.Put(cur)
}

// saveModuleVolumeAdded adds module to the restore's list of volumes it creates.
func (o *Operations) saveModuleVolumeAdded(id, module string) error {
	if o.Journal == nil {
		return nil
	}
	o.journalMu.Lock()
	defer o.journalMu.Unlock()
	cur, ok, err := o.Journal.Latest(id)
	if err != nil {
		return fmt.Errorf("save the new volume of module %s: %w", module, err)
	}
	if !ok {
		return fmt.Errorf("save the new volume of module %s: restore %s has no record", module, id)
	}
	if contains(cur.ModuleVolumesAdded, module) {
		return nil
	}
	cur.ModuleVolumesAdded = append(append([]string(nil), cur.ModuleVolumesAdded...), module)
	if err := o.Journal.Put(cur); err != nil {
		return fmt.Errorf("save the new volume of module %s: %w", module, err)
	}
	return nil
}

// settleModuleSteps reads, at startup, each restore record that names a module
// import a supervisor stopped partway through, and puts back what that import
// left half done in the module's volume. A module whose folder can't be settled
// keeps the step open for the next start; the restore that touched it keeps it
// stopped.
func (o *Operations) settleModuleSteps(ctx context.Context) {
	s, ok := o.Runtime.(moduleSettler)
	if !ok || o.Journal == nil {
		return
	}
	recs, err := o.Journal.OpenModuleSteps()
	if err != nil {
		slog.Error("restore: module restore steps not read", "err", err)
		return
	}
	for _, rec := range recs {
		modules := make([]string, 0, len(rec.ModuleSteps))
		for m := range rec.ModuleSteps {
			modules = append(modules, m)
		}
		sort.Strings(modules)
		for _, m := range modules {
			step := rec.ModuleSteps[m]
			if !step.open() {
				continue
			}
			if err := s.SettleModuleState(ctx, m, step.State); err != nil {
				slog.Error("restore: module files a stopped restore left half done not put back; the module stays stopped", "restore", rec.Record.ID, "module", m, "step", step.Step, "err", err)
				continue
			}
			slog.Warn("restore: put back module files a stopped restore left half done", "restore", rec.Record.ID, "module", m, "step", step.Step)
			if err := o.saveModuleStep(rec.Record.ID, m, ModuleStep{State: step.State, Step: moduleStepSettled}); err != nil {
				slog.Error("restore: module restore step not saved", "restore", rec.Record.ID, "module", m, "err", err)
			}
		}
	}
}

// restoreTouchedModules reports whether the restore id may have put the backup's
// database in place over the modules it stopped: its swap committed, or the
// journal can't say it ended without one.
func (o *Operations) restoreTouchedModules(id string) bool {
	item, ok := o.journalItem(id)
	if !ok || !item.terminal() {
		return true
	}
	db := item.Database
	return db != nil && db.SwapCommitted && !db.SwapRolledBack
}

// backupCoversModuleData confirms that backup holds a copy of module's data volume
// before the volume is deleted. A module with no volume needs no copy.
func (o *Operations) backupCoversModuleData(ctx context.Context, md ModuleData, module, backup string) error {
	vols, err := md.ListModuleVolumes(ctx)
	if err != nil {
		return err
	}
	has := false
	for _, v := range vols {
		if v.Module == module {
			has = true
		}
	}
	if !has {
		return nil
	}
	if o.Store == nil {
		return fmt.Errorf("%w: this supervisor keeps no backups", ErrNoModuleCopy)
	}
	meta, err := o.Store.lookup(backup)
	if err != nil {
		return fmt.Errorf("%w: backup %s: %v", ErrNoModuleCopy, backup, err)
	}
	if meta.Source != "" || meta.Deleting {
		return fmt.Errorf("%w: backup %s isn't a usable backup from this installation", ErrNoModuleCopy, backup)
	}
	listed := false
	for _, m := range meta.ModuleData {
		listed = listed || m == module
	}
	if !listed {
		return ErrNoModuleCopy
	}
	// A restore since the backup that put back another backup's files and rows for
	// the module leaves this backup without what a delete would remove, whatever the
	// module's restored record says about when its data last changed. A restore of
	// this backup puts back what it holds.
	if after, err := o.restoreSince(meta.CreatedAt, backup, module); err != nil {
		return fmt.Errorf("%w: can't tell whether a restore replaced the module's files after backup %s: %v", ErrNoModuleCopy, backup, err)
	} else if after != "" {
		return fmt.Errorf("%w: restore %s replaced the module's files after backup %s was taken; take a new backup first", ErrNoModuleCopy, after, backup)
	}
	// The record alone isn't enough: the archive itself has to open, pass its
	// checks and hold a copy of the module's files a restore can put back.
	// The passphrase is read here, not taken from Store: a supervisor that hasn't run
	// a backup or restore since it started has none cached there.
	pass, err := o.readPass()
	if err != nil {
		return fmt.Errorf("%w: backup %s can't be opened: %v", ErrNoModuleCopy, backup, err)
	}
	err = o.Store.Restore(ctx, backup, pass, func(_ context.Context, p RestorePayload) error {
		// A copy taken while the module was still working, or one that left entries
		// out, is not the module's whole data.
		for _, e := range p.Manifest.ModuleData {
			if e.Module != module {
				continue
			}
			if e.NotQuiet != "" {
				return fmt.Errorf("%w: backup %s copied module %s while it was still working (%s); take a new backup first", ErrNoModuleCopy, backup, module, e.NotQuiet)
			}
			if len(e.Omitted) > 0 {
				return fmt.Errorf("%w: backup %s left out %d of module %s's entries: %s", ErrNoModuleCopy, backup, len(e.Omitted), module, omittedList(e.Omitted))
			}
		}
		for _, e := range p.ModuleData {
			if e.Module != module {
				continue
			}
			if e.Unusable != "" {
				return fmt.Errorf("%w: backup %s holds a copy of module %s's files a restore can't use: %s", ErrNoModuleCopy, backup, module, e.Unusable)
			}
			return nil
		}
		return fmt.Errorf("%w: backup %s's archive holds no copy of module %s's files", ErrNoModuleCopy, backup, module)
	})
	if err != nil && !errors.Is(err, ErrNoModuleCopy) {
		return fmt.Errorf("%w: backup %s can't be read back: %v", ErrNoModuleCopy, backup, err)
	}
	return err
}

// omittedList names up to ten entries a module copy left out, with how many more.
func omittedList(names []string) string {
	const show = 10
	if len(names) <= show {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:show], ", ") + fmt.Sprintf(" and %d more", len(names)-show)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// restoreSince returns a restore that may have put other module files in place than
// backup holds, at or after t, the time backup was taken: one that hasn't finished,
// or, among the ones that finished after t with their swap committed, the latest,
// unless it put back backup itself. Empty when there is none.
func (o *Operations) restoreSince(t time.Time, backup, module string) (string, error) {
	if o.Journal == nil {
		return "", nil
	}
	all, err := o.Journal.read()
	if err != nil {
		return "", err
	}
	var ids []string
	for id := range all {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	latest, latestFrom := "", ""
	var latestAt time.Time
	for _, id := range ids {
		item := all[id]
		if !o.restoreTouchedModules(id) {
			continue
		}
		if !item.terminal() || item.Record.Finished.IsZero() {
			return id, nil
		}
		at := item.Record.Finished
		if at.Before(t) {
			continue
		}
		if latest == "" || !at.Before(latestAt) {
			latest, latestFrom, latestAt = id, item.Record.BackupID, at
		}
	}
	if latest == "" {
		return "", nil
	}
	if latestFrom == backup && all[latest].Record.Status == "completed" && contains(all[latest].ModuleReplayed, module) {
		return "", nil
	}
	return latest, nil
}
