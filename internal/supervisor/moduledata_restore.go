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
	// release starts the module containers the restore stopped before the safety
	// backup, apart from those in keepStopped, and ends the restore's share of the
	// module lifecycle lock.
	release func(ctx context.Context, keepStopped map[string]bool) error
	// unshare ends the restore's share of the module lifecycle lock and leaves
	// the modules as they are; release runs it too.
	unshare func()
	// installed is each held module's version when the restore stopped it.
	installed map[string]string
	// listed, versions: the backup's record of the modules installed when it was
	// taken (Manifest.ModulesListed, ModuleVersions).
	listed   bool
	versions map[string]string
}

// releaseModules starts what the hold stopped, once, leaving the modules in
// keepStopped down.
func (k keptModuleData) releaseModules(ctx context.Context, keepStopped map[string]bool) error {
	if k.release == nil {
		return nil
	}
	return k.release(ctx, keepStopped)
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
	unshare := md.ShareModules()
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
		release: func(ctx context.Context, keepStopped map[string]bool) error {
			defer unshare()
			return release(ctx, keepStopped)
		},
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
		if err := k.releaseModules(context.Background(), nil); err != nil {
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
		return o.importModuleData(done)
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
		if item.ModuleData != filesPending && item.ModuleData != moduleDataUnconfirmed {
			return rec
		}
		line := "Module files weren't put back because the supervisor restarted during the restore. Restore this backup again to bring them back."
		if item.ModuleData == moduleDataUnconfirmed {
			line = "Module files weren't put back because Togavsu couldn't confirm the database swap during the restore. Restore this backup again to bring them back."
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
		if err := kept.releaseModules(context.WithoutCancel(ctx), nil); err != nil {
			rec.ModuleData = []string{"not started again after the restore: " + Scrub(err.Error())}
			rec.ModuleDataFailed = true
			slog.Error("restore: modules not started again", "restore", rec.ID, "err", err)
			o.noteModuleData(rec, kept.safety, true)
		}
		return rec
	}
	var lines []string
	failed := false
	inBackup := map[string]bool{}
	// A module whose files didn't go back, or whose installed version isn't the one
	// the backup's files and rows came from, stays stopped, so it doesn't run
	// against the restored rows with files or code that don't match them.
	down := map[string]bool{}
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
		default:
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
	if err := kept.releaseModules(context.WithoutCancel(ctx), down); err != nil {
		failed = true
		lines = append(lines, "not started again after the restore: "+Scrub(err.Error()))
		slog.Error("restore: modules not started again", "restore", rec.ID, "err", err)
	}
	rec.ModuleData = lines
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
		defer md.ShareModules()()
	}
	if err := r.RecoverModuleData(ctx, keepDown); err != nil {
		slog.Error("module data recovery", "err", err)
	}
}
