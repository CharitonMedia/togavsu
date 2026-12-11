package supervisor

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// keptModuleData is a restore's checked module data, moved out of the archive's
// workspace so it outlives Store.Restore.
type keptModuleData struct {
	entries []RestoredModuleData
	cleanup func()
	// safety is the backup this restore took first; it holds the module data that
	// was there before.
	safety string
	// release starts the module containers the restore stopped before the swap.
	release func(context.Context) error
}

// releaseModules starts what the hold stopped, once.
func (k keptModuleData) releaseModules(ctx context.Context) error {
	if k.release == nil {
		return nil
	}
	return k.release(ctx)
}

// moduleData is the runtime's module data copier, or nil when it has none.
func (o *Operations) moduleData() ModuleData {
	md, _ := o.Runtime.(ModuleData)
	return md
}

// keepModuleData spools the restore's module data and stops the modules it holds,
// so none of them runs from the database swap until its volume is written.
func (o *Operations) keepModuleData(ctx context.Context, id string, entries []RestoredModuleData, safety string) error {
	dir, cleanup, err := o.Store.plaintextWorkspace("restore-modules-")
	if err != nil {
		return err
	}
	kept := make([]RestoredModuleData, 0, len(entries))
	modules := make([]string, 0, len(entries))
	for _, e := range entries {
		dest := filepath.Join(dir, e.Module+".tar")
		if err := os.Rename(e.Path, dest); err != nil {
			cleanup()
			return err
		}
		kept = append(kept, RestoredModuleData{Module: e.Module, Path: dest, Unusable: e.Unusable})
		if e.Unusable == "" {
			modules = append(modules, e.Module)
		}
	}
	release, err := o.moduleData().HoldModules(ctx, modules)
	if err != nil {
		cleanup()
		return err
	}
	o.jobsMu.Lock()
	if o.moduleSpool == nil {
		o.moduleSpool = map[string]keptModuleData{}
	}
	o.moduleSpool[id] = keptModuleData{entries: kept, cleanup: cleanup, safety: safety, release: release}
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
		if err := k.releaseModules(context.Background()); err != nil {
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
// records why; the supervisor's next start runs them again.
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
		o.noteModuleData(rec, item.ModuleDataSafety, true)
		return rec
	}
	defer kept.cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), o.restoreTimeout())
	defer cancel()
	var lines []string
	failed := false
	inBackup := map[string]bool{}
	for _, e := range kept.entries {
		inBackup[e.Module] = true
		if e.Unusable != "" {
			failed = true
			lines = append(lines, e.Module+": not put back: the backup's copy can't be written back: "+Scrub(e.Unusable))
			slog.Error("restore: module data unusable", "restore", rec.ID, "module", e.Module, "reason", e.Unusable)
			continue
		}
		err := importOne(ctx, md, e)
		if err != nil {
			failed = true
			lines = append(lines, e.Module+": not put back: "+Scrub(err.Error()))
			slog.Error("restore: module data not put back", "restore", rec.ID, "module", e.Module, "err", err)
			continue
		}
		lines = append(lines, e.Module+": put back from the backup")
		slog.Info("restore: module data put back", "restore", rec.ID, "module", e.Module)
	}
	if err := kept.releaseModules(context.WithoutCancel(ctx)); err != nil {
		failed = true
		lines = append(lines, "not started again after the restore: "+Scrub(err.Error()))
		slog.Error("restore: modules not started again", "restore", rec.ID, "err", err)
	}
	if md != nil {
		if vols, err := md.ListModuleVolumes(ctx); err == nil {
			var extra []string
			for _, v := range vols {
				if !inBackup[v.Module] {
					extra = append(extra, v.Module)
				}
			}
			sort.Strings(extra)
			for _, m := range extra {
				lines = append(lines, m+": kept as it was; the backup has no files for it")
				slog.Info("restore: module data kept; not in the backup", "restore", rec.ID, "module", m)
			}
		}
	}
	rec.ModuleData = lines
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
	body := "The backup's database was restored. Some module files weren't:\n\n" + strings.Join(rec.ModuleData, "\n")
	if safety != "" {
		body += "\n\nBackup " + safety + ", taken just before this restore, holds the module files that were there before."
	}
	_ = o.Outbox.Notify(context.Background(), "Restore needs attention: module files", body)
}
