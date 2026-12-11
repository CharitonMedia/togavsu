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
	// installed is each held module's version when the restore stopped it.
	installed map[string]string
	// listed, versions: the backup's record of the modules installed when it was
	// taken (Manifest.ModulesListed, ModuleVersions).
	listed   bool
	versions map[string]string
	// heldAtBackup are the modules a restore had left stopped when the backup was
	// taken (Manifest.ModulesHeld).
	heldAtBackup map[string]bool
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
	return k.release(ctx, outcome, rest)
}

// modulesAfterFiles is a restore's hold once its module files are written: the
// modules it keeps stopped are decided, and the rest wait for the restore's file
// import, so no module writes rows that a rollback to the safety backup would drop.
type modulesAfterFiles struct {
	k       keptModuleData
	outcome map[string]HoldOutcome
}

// startModulesAfterFiles decides the modules the restore rec left waiting. keep
// names modules to leave stopped instead, such as those a rollback's module data
// didn't put back; keepAll leaves them all stopped. A module that doesn't start is
// named in the returned record's module lines and in the admin's notice.
func (o *Operations) startModulesAfterFiles(rec RestoreRecord, keep map[string]bool, keepAll bool) RestoreRecord {
	o.jobsMu.Lock()
	p, ok := o.moduleWaiting[rec.ID]
	delete(o.moduleWaiting, rec.ID)
	o.jobsMu.Unlock()
	if !ok {
		return rec
	}
	outcome := map[string]HoldOutcome{}
	for m, out := range p.outcome {
		outcome[m] = out
	}
	rest := HoldResume
	if keepAll {
		rest = HoldKeep
		outcome = map[string]HoldOutcome{}
	}
	for m := range keep {
		outcome[m] = HoldKeep
	}
	err := p.k.finish(context.Background(), outcome, rest)
	if err == nil {
		return rec
	}
	slog.Error("restore: modules not started again", "restore", rec.ID, "err", err)
	rec.ModuleData = append(append([]string(nil), rec.ModuleData...), "not started again after the restore: "+Scrub(err.Error()))
	rec.ModuleDataFailed = true
	o.noteModuleData(rec, p.k.safety, true)
	return rec
}

// waitForFiles keeps the restore's hold until its file import is done.
func (o *Operations) waitForFiles(id string, k keptModuleData, outcome map[string]HoldOutcome) {
	o.jobsMu.Lock()
	defer o.jobsMu.Unlock()
	if o.moduleWaiting == nil {
		o.moduleWaiting = map[string]modulesAfterFiles{}
	}
	o.moduleWaiting[id] = modulesAfterFiles{k: k, outcome: outcome}
}

// leaveModulesWaiting ends the restore's share of the lifecycle lock and leaves
// the modules it left waiting stopped with their restart markers; the supervisor's
// next recovery starts them once it knows which database is live.
func (o *Operations) leaveModulesWaiting(id string) {
	o.jobsMu.Lock()
	p, ok := o.moduleWaiting[id]
	delete(o.moduleWaiting, id)
	o.jobsMu.Unlock()
	if ok && p.k.unshare != nil {
		p.k.unshare()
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
	installed, err := md.ModuleVersions(ctx, modules)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	release, err := md.HoldModules(ctx, modules)
	if err != nil {
		unshare()
		return fmt.Errorf("module data: %w", err)
	}
	k := keptModuleData{
		cleanup:   func() {},
		installed: installed,
		unshare:   unshare,
		release:   release,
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
			kept = append(kept, RestoredModuleData{Module: e.Module, Path: dest, Unusable: e.Unusable})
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
		o.noteModuleData(rec, item.ModuleDataSafety, true)
		return rec
	}
	defer kept.cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), o.restoreTimeout())
	defer cancel()
	// An archive from an older supervisor says nothing about modules; their files
	// and their containers stay as they were.
	if !kept.listed && len(kept.entries) == 0 {
		o.waitForFiles(rec.ID, kept, nil)
		return rec
	}
	var lines []string
	failed := false
	inBackup := map[string]bool{}
	// A module whose files didn't go back, or whose installed version isn't the one
	// the backup's files and rows came from, stays stopped, so it doesn't run
	// against the restored rows with files or code that don't match them.
	down := map[string]bool{}
	settled := map[string]bool{}
	for _, e := range kept.entries {
		inBackup[e.Module] = true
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
		slog.Info("restore: module data put back", "restore", rec.ID, "module", e.Module)
		have, backed := kept.installed[e.Module], kept.versions[e.Module]
		switch {
		case !kept.listed:
			lines = append(lines, e.Module+": put back from the backup")
		case have == "":
			lines = append(lines, e.Module+": put back from the backup; it isn't installed here, so install it to use them")
		case backed != "" && backed != have:
			failed = true
			down[e.Module] = true
			lines = append(lines, e.Module+": put back from the backup, and stopped: the backup holds version "+backed+" and version "+have+" is installed. Install version "+backed+" to run it.")
			slog.Warn("restore: module stopped; installed version differs from the backup's", "restore", rec.ID, "module", e.Module, "backup", backed, "installed", have)
		case kept.heldAtBackup[e.Module]:
			failed = true
			down[e.Module] = true
			lines = append(lines, e.Module+": put back from the backup, and stopped: it was stopped when this backup was taken because its files and records didn't match. Restore a backup from before then, or start it once its files are right.")
			slog.Warn("restore: module stopped; it was held when the backup was taken", "restore", rec.ID, "module", e.Module)
		default:
			// Files, rows and version all come from the backup: a module an earlier
			// restore left stopped can run again.
			settled[e.Module] = true
			lines = append(lines, e.Module+": put back from the backup")
		}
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
	// The modules that stay down are marked now; the rest start once the restore's
	// files are in (startModulesAfterFiles), or after a rollback settles.
	keep := map[string]HoldOutcome{}
	for m := range down {
		keep[m] = HoldKeep
	}
	if kept.release != nil {
		if err := kept.release(context.WithoutCancel(ctx), keep, HoldLeave); err != nil {
			failed = true
			lines = append(lines, "not marked stopped after the restore: "+Scrub(err.Error()))
			slog.Error("restore: modules not marked stopped", "restore", rec.ID, "err", err)
		}
	}
	later := map[string]HoldOutcome{}
	for m := range settled {
		later[m] = HoldSettled
	}
	o.waitForFiles(rec.ID, kept, later)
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
	if saved, err := o.persist(rec, phase, clearModuleData); err == nil {
		rec = saved
	}
	o.noteModuleData(rec, kept.safety, failed)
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

// noteModuleData emails the admin when a module's files weren't put back.
func (o *Operations) noteModuleData(rec RestoreRecord, safety string, failed bool) {
	if !failed || o.Outbox == nil {
		return
	}
	body := "The backup's database was restored. Some modules need attention:\n\n" + strings.Join(rec.ModuleData, "\n")
	if safety != "" {
		body += "\n\nBackup " + safety + ", taken just before this restore, holds the module files that were there before."
	}
	_ = o.Outbox.Notify(context.Background(), "Restore needs attention: module files", body)
}

// leaveModulesDown turns the restart markers of the modules a restore stopped into
// held markers, so neither this supervisor nor its next start runs them on files
// that don't match the live database.
func (o *Operations) leaveModulesDown() {
	r, ok := o.Runtime.(moduleRecovery)
	if !ok {
		return
	}
	if err := r.RecoverModuleData(context.Background(), true); err != nil {
		slog.Error("restore: modules not marked stopped", "err", err)
	}
}

// moduleRecovery is the runtime's cleanup of what a stopped module data copy
// left behind (DockerRuntime.RecoverModuleData).
type moduleRecovery interface {
	RecoverModuleData(ctx context.Context, keepDown bool) error
}

// recoverModules settles what a stopped module data copy left behind once the
// restore journal is recovered. A restore still unresolved keeps the modules it
// stopped stopped, since which database is live isn't settled.
func (o *Operations) recoverModules(ctx context.Context) {
	r, ok := o.Runtime.(moduleRecovery)
	if !ok {
		return
	}
	keepDown := o.blockUnresolved() != nil
	if md := o.moduleData(); md != nil {
		if held, err := takeLocks(modulesShared(md)); err == nil {
			defer held.release()
		}
	}
	if err := r.RecoverModuleData(ctx, keepDown); err != nil {
		slog.Error("module data recovery", "err", err)
	}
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
	// The record alone isn't enough: the archive itself has to open, pass its
	// checks and hold a copy of the module's files a restore can put back.
	// The passphrase is read here, not taken from Store: a supervisor that hasn't run
	// a backup or restore since it started has none cached there.
	pass, err := o.readPass()
	if err != nil {
		return fmt.Errorf("%w: backup %s can't be opened: %v", ErrNoModuleCopy, backup, err)
	}
	err = o.Store.Restore(ctx, backup, pass, func(_ context.Context, p RestorePayload) error {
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
