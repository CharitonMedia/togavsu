package supervisor

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A module that declares container.data_dir in its manifest gets one named Docker
// volume for that folder: {ModuleVolumePrefix}{module}_data. Every backup copies each
// module's volume into the archive (modules/{module}/data.tar) and a restore puts it
// back after the database, so module records and module files come from the same
// backup. The volume outlives the container, so a redeploy, an update or a disable
// keeps the data; only an uninstall that deletes the module's data removes it.

// ModuleDataMount is where a helper container mounts a module's volume while the
// supervisor copies it. The copy's top folder in the archive carries this name.
const ModuleDataMount = "/togavsu-data"

// moduleDataRoot is the top folder of every module data tar.
const moduleDataRoot = "togavsu-data"

// DefaultModuleVolumePrefix names module volumes when TOGAVSU_MODULE_VOLUME_PREFIX
// is unset; Compose sets it from the project name.
const DefaultModuleVolumePrefix = "togavsu_mod_"

// ModuleVolume is one module's data volume.
type ModuleVolume struct {
	Module string `json:"module"`
	Volume string `json:"volume"`
}

// ModuleData copies module data volumes for backups and restores. DockerRuntime
// implements it.
type ModuleData interface {
	// ListModuleVolumes returns every module data volume of this installation.
	ListModuleVolumes(ctx context.Context) ([]ModuleVolume, error)
	// FreezeModules pauses the running containers of the named modules and returns
	// a thaw that unpauses them. A backup holds a module still from before the
	// database dump until its volume is copied, so its files match its rows.
	FreezeModules(ctx context.Context, modules []string) (thaw func(), err error)
	// HoldModules stops the running containers of the named modules and returns a
	// release that starts them again, apart from the modules in keepStopped. A
	// restore holds a module down from before the database swap until its volume is
	// written, so the module never runs against restored rows with files from
	// before the restore; a module whose files didn't go back stays down.
	HoldModules(ctx context.Context, modules []string) (release func(ctx context.Context, keepStopped map[string]bool) error, err error)
	// ExportModuleVolume writes the volume's contents to w as a tar whose top
	// folder is togavsu-data. A running module is paused for the copy.
	ExportModuleVolume(ctx context.Context, v ModuleVolume, w io.Writer) error
	// ImportModuleVolume replaces the module's volume contents with the tar in r,
	// creating the volume when the module has none yet. A running module is
	// stopped for the write and started again after it, unless the write failed
	// after the volume was emptied.
	ImportModuleVolume(ctx context.Context, module string, r io.Reader) error
	// RemoveModuleVolume deletes the module's volume. A missing volume is removed.
	RemoveModuleVolume(ctx context.Context, module string) error
	// ShareModules keeps module installs, removals, starts and stops out until
	// done runs, so a backup's list of volumes and the modules it holds still match
	// what is installed when it copies them. Backups and restores share it; a
	// lifecycle change that finds it shared is refused as busy rather than waiting.
	ShareModules() (done func())
	// ModuleVersions returns the installed version of each named module that has a
	// container, read from the container's togavsu.module.version label.
	ModuleVersions(ctx context.Context, modules []string) (map[string]string, error)
}

// ShareModules takes the lifecycle lock shared. A lifecycle change takes it alone
// with TryChangeModules and never waits, so a backup inside a restore can share it
// again without blocking.
func (d *DockerRuntime) ShareModules() func() {
	d.lifecycle.RLock()
	var once sync.Once
	return func() { once.Do(d.lifecycle.RUnlock) }
}

// TryChangeModules takes the lifecycle lock alone for one install, removal, start
// or stop. It reports false while a backup or restore holds it.
func (d *DockerRuntime) TryChangeModules() (func(), bool) {
	if !d.lifecycle.TryLock() {
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(d.lifecycle.Unlock) }, true
}

func (d *DockerRuntime) ModuleVersions(ctx context.Context, modules []string) (map[string]string, error) {
	out := map[string]string{}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			return nil, err
		}
		found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + module}}, false)
		if err != nil {
			return nil, err
		}
		for _, c := range found {
			if v := c.Labels["togavsu.module.version"]; v != "" {
				out[module] = v
				break
			}
		}
	}
	return out, nil
}

// ManifestModuleData describes one module's data volume inside an archive.
type ManifestModuleData struct {
	Module string `json:"module"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// RestoredModuleData is one module's data tar recovered from an archive. Unusable
// says why a tar whose size and hash match can't go back; the restore then names the
// module and goes on with the database and the other modules.
type RestoredModuleData struct {
	Module   string
	Path     string
	Unusable string
}

func moduleDataName(module string) string { return "modules/" + module + "/data.tar" }

// ValidModuleDataDir reports whether p may hold a module data volume
// (domain.ValidModuleDataDir).
func ValidModuleDataDir(p string) bool { return domain.ValidModuleDataDir(p) }

// checkManifestModuleData checks each module data entry of an unpacked archive:
// its name, its size and hash, and the tar inside. A bad name, size or hash refuses
// the archive; a tar that can't go back marks only that module.
func checkManifestModuleData(work string, entries []ManifestModuleData) ([]RestoredModuleData, error) {
	seen := map[string]bool{}
	var out []RestoredModuleData
	for _, e := range entries {
		if safeModule(e.Module) != nil || seen[e.Module] || e.Name != moduleDataName(e.Module) {
			return nil, ErrArchive
		}
		seen[e.Module] = true
		p := filepath.Join(work, filepath.FromSlash(e.Name))
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() != e.Bytes {
			return nil, ErrChecksum
		}
		got, err := hashFile(p)
		if err != nil || got != e.SHA256 {
			return nil, ErrChecksum
		}
		r := RestoredModuleData{Module: e.Module, Path: p}
		if err := checkModuleDataTar(p); err != nil {
			r.Unusable = err.Error()
		}
		out = append(out, r)
	}
	return out, nil
}

// moduleTarEntryKept reports whether a module data tar may hold an entry of this
// kind: folders, files and links. Pipes, devices and sockets aren't copied.
func moduleTarEntryKept(flag byte) bool {
	switch flag {
	case tar.TypeDir, tar.TypeReg, tar.TypeSymlink, tar.TypeLink:
		return true
	}
	return false
}

// moduleTarFilter is the check every module copy passes through at backup time.
var moduleTarFilter = filterModuleDataTar

// filterModuleDataTar copies the engine's tar of a module volume to w, leaving out
// entries a restore can't write back, such as a named pipe the module made. It
// returns the names it left out. An entry outside togavsu-data fails the copy.
func filterModuleDataTar(r io.Reader, w io.Writer) (skipped []string, err error) {
	tr := tar.NewReader(r)
	tw := tar.NewWriter(w)
	links := newTarLinks()
	kept := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return skipped, err
		}
		name := path.Clean(hdr.Name)
		if name != moduleDataRoot && !strings.HasPrefix(name, moduleDataRoot+"/") {
			return skipped, fmt.Errorf("entry %q: %w", hdr.Name, ErrUnsafePath)
		}
		if !moduleTarEntryKept(hdr.Typeflag) || links.check(hdr) != nil {
			skipped = append(skipped, hdr.Name)
			continue
		}
		links.add(hdr)
		if err := tw.WriteHeader(hdr); err != nil {
			return skipped, err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return skipped, err
		}
		kept++
	}
	if kept == 0 {
		return skipped, errors.New("the copy was empty")
	}
	return skipped, tw.Close()
}

// checkModuleDataTar reads a module data tar to the end and refuses one that is
// damaged or holds anything other than folders, files and links under togavsu-data.
func checkModuleDataTar(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	links := newTarLinks()
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("module data: %w", ErrArchive)
		}
		name := path.Clean(hdr.Name)
		if name != moduleDataRoot && !strings.HasPrefix(name, moduleDataRoot+"/") {
			return fmt.Errorf("module data entry %q: %w", hdr.Name, ErrUnsafePath)
		}
		if !moduleTarEntryKept(hdr.Typeflag) {
			return fmt.Errorf("module data entry %q: %w", hdr.Name, ErrUnsafePath)
		}
		if err := links.check(hdr); err != nil {
			return fmt.Errorf("module data entry %q: %w", hdr.Name, err)
		}
		links.add(hdr)
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return fmt.Errorf("module data: %w", ErrArchive)
		}
		entries++
	}
	if entries == 0 {
		return fmt.Errorf("module data is empty: %w", ErrArchive)
	}
	return nil
}

// tarLinks tracks a module data tar's links as it is read, so no entry is written
// through a link and no link reaches outside togavsu-data.
type tarLinks struct {
	symlinks map[string]bool
	files    map[string]bool
}

func newTarLinks() *tarLinks {
	return &tarLinks{symlinks: map[string]bool{}, files: map[string]bool{}}
}

// check refuses an entry under an earlier symbolic link, a symbolic link whose
// target is absolute or climbs out of togavsu-data, and a hard link to anything
// but an earlier file in the tar.
func (l *tarLinks) check(hdr *tar.Header) error {
	name := path.Clean(hdr.Name)
	for dir := path.Dir(name); dir != moduleDataRoot && dir != "." && dir != "/"; dir = path.Dir(dir) {
		if l.symlinks[dir] {
			return fmt.Errorf("written through a link: %w", ErrUnsafePath)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		target := hdr.Linkname
		if target == "" || path.IsAbs(target) {
			return fmt.Errorf("link target %q: %w", target, ErrUnsafePath)
		}
		if !insideModuleData(path.Join(path.Dir(name), target)) {
			return fmt.Errorf("link target %q: %w", target, ErrUnsafePath)
		}
	case tar.TypeLink:
		target := path.Clean(hdr.Linkname)
		if !insideModuleData(target) || target == moduleDataRoot || !l.files[target] {
			return fmt.Errorf("link target %q: %w", hdr.Linkname, ErrUnsafePath)
		}
	}
	return nil
}

func (l *tarLinks) add(hdr *tar.Header) {
	name := path.Clean(hdr.Name)
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		l.symlinks[name] = true
	case tar.TypeReg:
		l.files[name] = true
	}
}

func insideModuleData(p string) bool {
	p = path.Clean(p)
	return p == moduleDataRoot || strings.HasPrefix(p, moduleDataRoot+"/")
}

// --- Docker implementation ---

func (d *DockerRuntime) moduleVolumePrefix() string {
	if p := strings.TrimSpace(d.ModuleVolumePrefix); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("TOGAVSU_MODULE_VOLUME_PREFIX")); p != "" {
		return p
	}
	return DefaultModuleVolumePrefix
}

// ModuleVolumeName is the module's data volume on this installation.
func (d *DockerRuntime) ModuleVolumeName(module string) string {
	return d.moduleVolumePrefix() + module + "_data"
}

func (d *DockerRuntime) ensureModuleVolume(ctx context.Context, module string) (string, error) {
	name := d.ModuleVolumeName(module)
	body := map[string]any{
		"Name":   name,
		"Labels": map[string]string{"togavsu.role": "module-data", "togavsu.module": module},
	}
	if err := d.call(ctx, http.MethodPost, dockerAPI+"/volumes/create", body, nil); err != nil {
		return "", fmt.Errorf("create module volume: %w", err)
	}
	return name, nil
}

func (d *DockerRuntime) ListModuleVolumes(ctx context.Context) ([]ModuleVolume, error) {
	raw, err := json.Marshal(map[string][]string{"label": {"togavsu.role=module-data"}})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Volumes []struct {
			Name   string            `json:"Name"`
			Labels map[string]string `json:"Labels"`
		} `json:"Volumes"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/volumes?filters="+url.QueryEscape(string(raw)), nil, &listed); err != nil {
		return nil, err
	}
	var out []ModuleVolume
	for _, v := range listed.Volumes {
		module := v.Labels["togavsu.module"]
		// Another stack on the same engine uses another prefix; its volumes aren't ours.
		if safeModule(module) != nil || v.Name != d.ModuleVolumeName(module) {
			continue
		}
		out = append(out, ModuleVolume{Module: module, Volume: v.Name})
	}
	return out, nil
}

// helperRestart labels a module data helper with the module containers it stopped,
// so a supervisor that dies mid-write starts them again at its next start.
const helperRestart = "togavsu.helper.restart"

// helperVolume labels a module data helper with the volume it mounts. The volume
// name carries this installation's prefix, so recovery leaves another stack's
// helpers on the same engine alone.
const helperVolume = "togavsu.helper.volume"

func (d *DockerRuntime) FreezeModules(ctx context.Context, modules []string) (func(), error) {
	var paused, stopped []string
	var once sync.Once
	thaw := func() {
		once.Do(func() {
			for _, id := range paused {
				if err := d.call(context.WithoutCancel(ctx), http.MethodPost, dockerAPI+"/containers/"+id+"/unpause", nil, nil); err != nil {
					slog.Error("module left paused after a backup", "container", id, "err", err)
				}
			}
			for _, id := range stopped {
				if err := d.Start(context.WithoutCancel(ctx), id); err != nil && !errors.Is(err, errDockerNotModified) {
					slog.Error("module left stopped after a backup", "container", id, "err", err)
				}
			}
		})
	}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			thaw()
			return func() {}, err
		}
		found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + module}}, false)
		if err != nil {
			thaw()
			return func() {}, err
		}
		for _, c := range found {
			if !activeState(c) {
				continue
			}
			// Docker can't pause a container it is restarting, so that one is
			// stopped for the copy and started again with the thaw.
			if c.State == "restarting" {
				if err := d.Stop(ctx, c.ID); err != nil && !errors.Is(err, errDockerNotModified) {
					thaw()
					return func() {}, fmt.Errorf("stop module %s: %w", module, err)
				}
				stopped = append(stopped, c.ID)
				continue
			}
			if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+c.ID+"/pause", nil, nil); err != nil {
				thaw()
				return func() {}, fmt.Errorf("pause module %s: %w", module, err)
			}
			paused = append(paused, c.ID)
		}
	}
	return thaw, nil
}

func (d *DockerRuntime) HoldModules(ctx context.Context, modules []string) (func(context.Context, map[string]bool) error, error) {
	type hold struct {
		module, marker string
		stopped        []string
		// held are the markers of an earlier restore that left this module down;
		// they go once this hold's release decides what runs.
		held []string
	}
	var holds []*hold
	var once sync.Once
	var released error
	release := func(ctx context.Context, keepStopped map[string]bool) error {
		once.Do(func() {
			var errs []error
			for _, h := range holds {
				if keepStopped[h.module] {
					// The module stays down until a restore puts its files back or the
					// admin starts it; the held marker says so to later restores and to
					// the supervisor's next start.
					if len(h.stopped) > 0 {
						if _, err := d.markHeld(ctx, h.module, h.stopped); err != nil {
							errs = append(errs, fmt.Errorf("mark module %s stopped: %w", h.module, err))
							continue
						}
					}
				} else {
					started := true
					for _, id := range h.stopped {
						if err := d.Start(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) && !errors.Is(err, ErrNotFound) {
							errs = append(errs, fmt.Errorf("start module %s: %w", h.module, err))
							started = false
						}
					}
					if !started {
						// The marker keeps the restart intent for the next start.
						continue
					}
				}
				for _, id := range h.held {
					d.removeHelper(ctx, id)
				}
				if h.marker != "" {
					d.removeHelper(ctx, h.marker)
				}
			}
			released = errors.Join(errs...)
		})
		return released
	}
	held, err := d.heldMarkers(ctx)
	if err != nil {
		return nil, err
	}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			_ = release(context.WithoutCancel(ctx), nil)
			return nil, err
		}
		running, err := d.runningModuleContainers(ctx, module)
		if err != nil {
			_ = release(context.WithoutCancel(ctx), nil)
			return nil, err
		}
		// A module an earlier restore left down comes into this hold, so this
		// restore starts it once its files are back.
		h := &hold{module: module}
		toStart := append([]string(nil), running...)
		for _, m := range held[module] {
			h.held = append(h.held, m.ID)
			for _, id := range strings.Split(m.Labels[helperHeld], ",") {
				if id != "" && !contains(toStart, id) {
					toStart = append(toStart, id)
				}
			}
		}
		if len(toStart) == 0 {
			continue
		}
		vol, err := d.ensureModuleVolume(ctx, module)
		if err != nil {
			_ = release(context.WithoutCancel(ctx), nil)
			return nil, err
		}
		// The marker names the containers this hold stops, so a supervisor that
		// dies before the release starts them again (RecoverModuleData).
		marker, err := d.moduleDataHelper(ctx, module, vol, true, nil, map[string]string{helperRestart: strings.Join(toStart, ",")})
		if err != nil {
			_ = release(context.WithoutCancel(ctx), nil)
			return nil, err
		}
		h.marker = marker
		holds = append(holds, h)
		for _, id := range toStart {
			if !contains(running, id) {
				h.stopped = append(h.stopped, id)
				continue
			}
			if err := d.Stop(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
				_ = release(context.WithoutCancel(ctx), nil)
				return nil, fmt.Errorf("stop module %s: %w", module, err)
			}
			h.stopped = append(h.stopped, id)
		}
	}
	return release, nil
}

// helperHeld labels a marker for module containers a restore left stopped because
// their files didn't go back or don't match the restored module. The supervisor's
// next start leaves them stopped; the next restore takes them into its hold and
// starts them once their files are back.
const helperHeld = "togavsu.helper.held"

// markHeld leaves a held marker on the module's volume for the containers ids.
func (d *DockerRuntime) markHeld(ctx context.Context, module string, ids []string) (string, error) {
	vol, err := d.ensureModuleVolume(ctx, module)
	if err != nil {
		return "", err
	}
	return d.moduleDataHelper(context.WithoutCancel(ctx), module, vol, true, nil, map[string]string{helperHeld: strings.Join(ids, ",")})
}

// heldMarkers returns this installation's held markers by module.
func (d *DockerRuntime) heldMarkers(ctx context.Context) (map[string][]ContainerInfo, error) {
	helpers, err := d.listByLabel(ctx, "togavsu.role=module-data-helper", "")
	if err != nil {
		return nil, err
	}
	out := map[string][]ContainerInfo{}
	for _, h := range helpers {
		module := h.Labels["togavsu.helper.module"]
		if safeModule(module) != nil || h.Labels[helperVolume] != d.ModuleVolumeName(module) || h.Labels[helperHeld] == "" {
			continue
		}
		out[module] = append(out[module], h)
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// RecoverModuleData undoes what a supervisor that stopped mid-copy left behind on
// this installation. It runs after the restore journal is recovered, so it knows
// whether the database the modules would run against is settled. For each volume
// a restore was writing, it first puts back the files of a swap left half done.
// Then it starts the module containers a restore had stopped, unless keepDown says
// the restore left module files that don't match the database; then they stay
// stopped behind a held marker, as they do when a start fails or a volume can't be
// settled. It removes the other helpers and unpauses any paused container of a
// module with a data volume. Nothing else pauses one. Helpers and containers of
// another stack on the same engine are left alone.
func (d *DockerRuntime) RecoverModuleData(ctx context.Context, keepDown bool) error {
	var errs []error
	helpers, err := d.listByLabel(ctx, "togavsu.role=module-data-helper", "")
	if err != nil {
		return err
	}
	type intent struct {
		restart, held  []string
		restartMarkers []string
		heldMarkers    []ContainerInfo
	}
	intents := map[string]*intent{}
	var modules []string
	for _, h := range helpers {
		module := h.Labels["togavsu.helper.module"]
		if safeModule(module) != nil || h.Labels[helperVolume] != d.ModuleVolumeName(module) {
			continue
		}
		_, restart := h.Labels[helperRestart]
		held := h.Labels[helperHeld] != ""
		if !restart && !held {
			// A copy or a step of a write; removing it ends a step still running.
			if err := d.Remove(ctx, h.ID); err != nil && !errors.Is(err, ErrNotFound) {
				errs = append(errs, err)
			}
			continue
		}
		in := intents[module]
		if in == nil {
			in = &intent{}
			intents[module] = in
			modules = append(modules, module)
		}
		if held {
			in.heldMarkers = append(in.heldMarkers, h)
			in.held = append(in.held, splitIDs(h.Labels[helperHeld])...)
			continue
		}
		in.restartMarkers = append(in.restartMarkers, h.ID)
		in.restart = append(in.restart, splitIDs(h.Labels[helperRestart])...)
	}
	for _, module := range modules {
		in := intents[module]
		if len(in.restartMarkers) > 0 {
			// A write a dead supervisor left half done goes back to the files from
			// before; a module whose volume can't be settled stays stopped.
			if err := d.runVolumeStep(ctx, module, d.ModuleVolumeName(module), "settle"); err != nil {
				errs = append(errs, fmt.Errorf("settle module %s files: %w", module, err))
				slog.Error("module left stopped: its files couldn't be settled", "module", module, "err", err)
				continue
			}
			if keepDown {
				if _, err := d.markHeld(ctx, module, in.restart); err != nil {
					errs = append(errs, fmt.Errorf("mark module %s stopped: %w", module, err))
					continue
				}
				slog.Warn("module left stopped: the restore that stopped it didn't put its files back", "module", module)
			} else {
				started := true
				for _, id := range in.restart {
					if err := d.Start(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) && !errors.Is(err, ErrNotFound) {
						errs = append(errs, fmt.Errorf("start module %s: %w", module, err))
						started = false
						continue
					}
					slog.Warn("started a module a stopped restore left stopped", "module", module, "container", id)
				}
				if !started {
					// The marker keeps the restart intent for the next start.
					continue
				}
			}
			for _, id := range in.restartMarkers {
				if err := d.Remove(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
					errs = append(errs, err)
				}
			}
		}
		// A held marker goes once nothing it names is stopped: the admin started
		// the module or removed it.
		if len(in.heldMarkers) == 0 {
			continue
		}
		found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + module}}, false)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		stillDown := false
		for _, c := range found {
			if contains(in.held, c.ID) && !(c.Running || c.State == "running") {
				stillDown = true
			}
		}
		if stillDown {
			continue
		}
		for _, m := range in.heldMarkers {
			if err := d.Remove(ctx, m.ID); err != nil && !errors.Is(err, ErrNotFound) {
				errs = append(errs, err)
			}
		}
	}
	vols, err := d.ListModuleVolumes(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, v := range vols {
		found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + v.Module}}, false)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, c := range found {
			if c.State != "paused" {
				continue
			}
			if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+c.ID+"/unpause", nil, nil); err != nil {
				errs = append(errs, fmt.Errorf("unpause module %s: %w", v.Module, err))
				continue
			}
			slog.Warn("unpaused a module a stopped backup left paused", "module", v.Module, "container", c.ID)
		}
	}
	return errors.Join(errs...)
}

func splitIDs(list string) []string {
	var out []string
	for _, id := range strings.Split(list, ",") {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// listByLabel lists containers on any network with the label, and the status
// when one is given.
func (d *DockerRuntime) listByLabel(ctx context.Context, label, status string) ([]ContainerInfo, error) {
	filters := map[string][]string{"label": {label}}
	if status != "" {
		filters["status"] = []string{status}
	}
	raw, err := json.Marshal(filters)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("all", "1")
	q.Set("filters", string(raw))
	var listed []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
		State  string            `json:"State"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/json?"+q.Encode(), nil, &listed); err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(listed))
	for _, c := range listed {
		out = append(out, ContainerInfo{ID: c.ID, Labels: c.Labels, State: c.State, Running: c.State == "running"})
	}
	return out, nil
}

func (d *DockerRuntime) ExportModuleVolume(ctx context.Context, v ModuleVolume, w io.Writer) error {
	if err := safeModule(v.Module); err != nil {
		return err
	}
	if v.Volume != d.ModuleVolumeName(v.Module) {
		return fmt.Errorf("%w: volume %q is not module %s's", ErrBadRequest, v.Volume, v.Module)
	}
	// The volume must still be there: binding a missing one would create an empty
	// volume without its labels and copy nothing.
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/volumes/"+url.PathEscape(v.Volume), nil, nil); err != nil {
		return fmt.Errorf("module %s volume: %w", v.Module, err)
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + v.Module}}, false)
	if err != nil {
		return err
	}
	var running []string
	for _, c := range found {
		if c.Running || c.State == "running" {
			running = append(running, c.ID)
		}
	}
	// Pausing freezes the module's processes for the copy, so the archive never
	// holds a file the module was halfway through writing.
	var paused []string
	defer func() {
		for _, id := range paused {
			if err := d.call(context.WithoutCancel(ctx), http.MethodPost, dockerAPI+"/containers/"+id+"/unpause", nil, nil); err != nil {
				slog.Error("module left paused after a backup copy", "module", v.Module, "container", id, "err", err)
			}
		}
	}()
	for _, id := range running {
		if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/pause", nil, nil); err != nil {
			return fmt.Errorf("pause module %s: %w", v.Module, err)
		}
		paused = append(paused, id)
	}
	helper, err := d.moduleDataHelper(ctx, v.Module, v.Volume, true, nil, nil)
	if err != nil {
		return err
	}
	defer d.removeHelper(ctx, helper)
	return d.getArchive(ctx, helper, ModuleDataMount, w)
}

// moduleSwapScript runs in a helper with the volume at ModuleDataMount; $1 says
// which step. An import writes the backup's copy into a stage inside the volume
// first, so a write that fails partway leaves the module's files as they were.
//
//   - settle puts back the files of a swap a supervisor that died partway left
//     half done and removes any stage.
//   - prepare settles, then makes an empty stage.
//   - swap moves the current files aside, moves the staged copy in, and removes
//     what it moved aside. A move that fails puts the current files back.
//   - discard removes the stage.
const moduleSwapScript = `set -u
cd ` + ModuleDataMount + ` || exit 1
new=.togavsu-restore-new old=.togavsu-restore-old done=.togavsu-restore-done
own() { case "$1" in "$new"|"$old"|"$done") return 0;; esac; return 1; }
undo() {
  for f in * .[!.]* ..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    own "$f" || rm -rf -- "$f" || return 1
  done
  for f in "$old"/* "$old"/.[!.]* "$old"/..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    mv -- "$f" . || return 1
  done
  rmdir -- "$old"
}
settle() {
  rm -rf -- "$done" || return 1
  if [ -d "$old" ]; then undo || return 1; fi
  rm -rf -- "$new"
}
case "$1" in
settle)
  settle ;;
prepare)
  settle && mkdir -m 700 -- "$new" ;;
swap)
  [ -d "$new/togavsu-data" ] && [ ! -e "$old" ] || exit 1
  mkdir -m 700 -- "$old" || exit 1
  for f in * .[!.]* ..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    own "$f" && continue
    mv -- "$f" "$old/" || { undo; exit 1; }
  done
  for f in "$new"/togavsu-data/* "$new"/togavsu-data/.[!.]* "$new"/togavsu-data/..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    mv -- "$f" . || { undo; exit 1; }
  done
  chown "$(stat -c %u:%g "$new/togavsu-data")" . && chmod "$(stat -c %a "$new/togavsu-data")" . || { undo; exit 1; }
  mv -- "$old" "$done" && rm -rf -- "$new" "$done" ;;
discard)
  rm -rf -- "$new" ;;
*) exit 2 ;;
esac
`

// moduleStage is where, inside the volume, an import writes the backup's copy.
const moduleStage = ModuleDataMount + "/.togavsu-restore-new"

func volumeScript(step string) []string {
	return []string{"/bin/sh", "-c", moduleSwapScript, "module-data", step}
}

// runVolumeStep runs one step of moduleSwapScript in a helper of its own.
func (d *DockerRuntime) runVolumeStep(ctx context.Context, module, vol, step string) error {
	helper, err := d.moduleDataHelper(ctx, module, vol, false, volumeScript(step), nil)
	if err != nil {
		return err
	}
	defer d.removeHelper(ctx, helper)
	return d.runHelper(ctx, helper)
}

// ImportModuleVolume writes the backup's copy into a stage inside the volume and
// swaps it in only once it is whole, so a write that fails partway (a full disk,
// an engine error) leaves the module's files as they were. A running module is
// stopped for the write and started again after it, unless the swap itself failed
// and left the files uncertain; then it stays stopped.
func (d *DockerRuntime) ImportModuleVolume(ctx context.Context, module string, r io.Reader) (importErr error) {
	if err := safeModule(module); err != nil {
		return err
	}
	vol, err := d.ensureModuleVolume(ctx, module)
	if err != nil {
		return err
	}
	running, err := d.runningModuleContainers(ctx, module)
	if err != nil {
		return err
	}
	// The helper exists before any module stops and names the ones it will stop,
	// so a supervisor that dies mid-write starts them again (RecoverModuleData)
	// once recovery has run the prepare step, which puts back a half-done swap.
	helper, err := d.moduleDataHelper(ctx, module, vol, false, volumeScript("prepare"),
		map[string]string{helperRestart: strings.Join(running, ",")})
	if err != nil {
		return err
	}
	// Defers run last first: the modules start, then the helper goes.
	defer d.removeHelper(ctx, helper)
	var stopped []string
	uncertain := false
	defer func() {
		if uncertain {
			return
		}
		for _, id := range stopped {
			if err := d.Start(context.WithoutCancel(ctx), id); err != nil && !errors.Is(err, errDockerNotModified) {
				importErr = errors.Join(importErr, fmt.Errorf("start module %s: %w", module, err))
			}
		}
	}()
	for _, id := range running {
		if err := d.Stop(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
			return fmt.Errorf("stop module %s: %w", module, err)
		}
		stopped = append(stopped, id)
	}
	if err := d.runHelper(ctx, helper); err != nil {
		uncertain = true
		return fmt.Errorf("prepare module %s volume: %w", module, err)
	}
	if err := d.putArchiveStream(ctx, helper, moduleStage, r); err != nil {
		if derr := d.runVolumeStep(context.WithoutCancel(ctx), module, vol, "discard"); derr != nil {
			uncertain = true
		}
		return fmt.Errorf("write module %s volume: %w", module, err)
	}
	if err := d.runVolumeStep(ctx, module, vol, "swap"); err != nil {
		uncertain = true
		_ = d.runVolumeStep(context.WithoutCancel(ctx), module, vol, "discard")
		return fmt.Errorf("swap in module %s files: %w", module, err)
	}
	return nil
}

func (d *DockerRuntime) RemoveModuleVolume(ctx context.Context, module string) error {
	if err := safeModule(module); err != nil {
		return err
	}
	err := d.call(ctx, http.MethodDelete, dockerAPI+"/volumes/"+url.PathEscape(d.ModuleVolumeName(module)), nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (d *DockerRuntime) runningModuleContainers(ctx context.Context, module string) ([]string, error) {
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + module}}, false)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, c := range found {
		if activeState(c) {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// activeState reports a container that runs or will run again by itself: Docker
// shows one its restart policy is bringing back as restarting.
func activeState(c ContainerInfo) bool {
	return c.Running || c.State == "running" || c.State == "restarting"
}

// moduleDataHelper creates (and does not start) a short-lived container with the
// volume mounted at ModuleDataMount and no network. With cmd it runs as root to
// empty the volume; without cmd it is only a mount for the archive calls.
func (d *DockerRuntime) moduleDataHelper(ctx context.Context, module, volume string, readOnly bool, cmd []string, extra map[string]string) (string, error) {
	image, err := d.helperImage(ctx)
	if err != nil {
		return "", err
	}
	bind := volume + ":" + ModuleDataMount
	if readOnly {
		bind += ":ro"
	}
	labels := map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": module, helperVolume: volume}
	for k, v := range extra {
		labels[k] = v
	}
	body := map[string]any{
		"Image":           image,
		"User":            "0:0",
		"NetworkDisabled": true,
		"Labels":          labels,
		"HostConfig": map[string]any{
			"NetworkMode": "none",
			"Binds":       []string{bind},
			"CapDrop":     []string{"ALL"},
			"CapAdd":      []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
			"SecurityOpt": []string{"no-new-privileges:true"},
		},
	}
	if len(cmd) > 0 {
		body["Entrypoint"] = cmd
		body["Cmd"] = []string{}
	} else {
		body["Entrypoint"] = []string{"/bin/true"}
		body["Cmd"] = []string{}
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/create", body, &created); err != nil {
		return "", fmt.Errorf("create module data helper: %w", err)
	}
	return created.ID, nil
}

func (d *DockerRuntime) removeHelper(ctx context.Context, id string) {
	_ = d.Remove(context.WithoutCancel(ctx), id)
}

// runHelper starts the helper and waits for it to exit 0.
func (d *DockerRuntime) runHelper(ctx context.Context, id string) error {
	if err := d.Start(ctx, id); err != nil {
		return err
	}
	var waited struct {
		StatusCode int `json:"StatusCode"`
		Error      *struct {
			Message string `json:"Message"`
		} `json:"Error"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base()+dockerAPI+"/containers/"+id+"/wait", nil)
	if err != nil {
		return err
	}
	res, err := d.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return fmt.Errorf("docker wait %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	if err := json.NewDecoder(res.Body).Decode(&waited); err != nil {
		return err
	}
	if waited.Error != nil && waited.Error.Message != "" {
		return errors.New(waited.Error.Message)
	}
	if waited.StatusCode != 0 {
		return fmt.Errorf("exit status %d", waited.StatusCode)
	}
	return nil
}

// helperImage is the image module data helpers run from: HelperImage when set,
// otherwise the supervisor's own image, which has a shell. It is read once.
func (d *DockerRuntime) helperImage(ctx context.Context) (string, error) {
	if img := strings.TrimSpace(d.HelperImage); img != "" {
		return img, nil
	}
	if img := strings.TrimSpace(os.Getenv("TOGAVSU_HELPER_IMAGE")); img != "" {
		return img, nil
	}
	d.helperMu.Lock()
	defer d.helperMu.Unlock()
	if d.helperResolved != "" {
		return d.helperResolved, nil
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "", fmt.Errorf("find the supervisor image for module data: %w", errors.Join(err, errors.New("no hostname")))
	}
	var self struct {
		Image string `json:"Image"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+url.PathEscape(host)+"/json", nil, &self); err != nil {
		return "", fmt.Errorf("find the supervisor image for module data (set TOGAVSU_HELPER_IMAGE): %w", err)
	}
	if self.Image == "" {
		return "", errors.New("find the supervisor image for module data: the engine named no image (set TOGAVSU_HELPER_IMAGE)")
	}
	d.helperResolved = self.Image
	return self.Image, nil
}

// getArchive streams the tar of path in container id into w. Only ctx bounds it,
// since a large volume takes as long as it takes.
func (d *DockerRuntime) getArchive(ctx context.Context, id, p string, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base()+dockerAPI+"/containers/"+id+"/archive?path="+url.QueryEscape(p), nil)
	if err != nil {
		return err
	}
	res, err := d.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return fmt.Errorf("docker archive %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	_, err = io.Copy(w, res.Body)
	return err
}

// putArchiveStream extracts the tar in r at p inside container id, keeping each
// entry's owner and mode. Only ctx bounds it.
func (d *DockerRuntime) putArchiveStream(ctx context.Context, id, p string, r io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, d.base()+dockerAPI+"/containers/"+id+"/archive?path="+url.QueryEscape(p), r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	res, err := d.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return fmt.Errorf("docker archive %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// streamClient is the engine client without the whole-request time limit, for
// copies whose length depends on how much data a module keeps. ctx still ends them.
func (d *DockerRuntime) streamClient() *http.Client {
	c := *dockerHTTPClient(d.Client)
	c.Timeout = 0
	return &c
}
