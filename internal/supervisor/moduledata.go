package supervisor

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"sort"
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

// DefaultModuleVolumePrefix names module volumes for the default togavsu
// installation when TOGAVSU_MODULE_VOLUME_PREFIX is unset. Other installations
// use {project}_mod_ unless Compose or the environment sets an explicit prefix.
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
	// release that decides, module by module, what runs afterwards (HoldOutcome;
	// modules outcome doesn't name get rest). A module is decided once; HoldLeave
	// decides nothing, so a later call can. A restore holds a module down from
	// before the database swap until its volume is written and the restore's files
	// are in, so the module never runs against restored rows with files from
	// before the restore, and never writes rows a rollback would drop.
	HoldModules(ctx context.Context, modules []string) (release func(ctx context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error, err error)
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
	// ModuleDeployments returns, for each named module that has a container, the
	// fingerprint of the logins it was deployed with, read from the container's
	// togavsu.module.deployment label. A module deployed before the label existed
	// has none. Disabling and enabling a module gives it new logins, and with them
	// a new fingerprint, while its version stays the same.
	ModuleDeployments(ctx context.Context, modules []string) (map[string]string, error)
	// HeldModules returns the modules a restore left stopped because their files
	// and rows didn't match. A backup records them, so restoring it stops them again.
	HeldModules(ctx context.Context) (map[string]bool, error)
	// RunningModules returns every module with a container that runs, a module with
	// no data volume included, sorted. A restore stops them all, since a module
	// writes to the database with its login.
	RunningModules(ctx context.Context) ([]string, error)
}

// HoldOutcome is what a hold's release does with one module.
type HoldOutcome int

const (
	// HoldResume starts the containers this hold stopped. Containers an earlier
	// restore left stopped stay stopped.
	HoldResume HoldOutcome = iota
	// HoldKeep leaves every container of the module stopped and marks them held,
	// so the supervisor's next start leaves them stopped too.
	HoldKeep
	// HoldSettled starts the module, containers an earlier restore left stopped
	// included: the restore put back files and rows that match.
	HoldSettled
	// HoldLeave decides nothing yet: what this hold stopped stays stopped with its
	// restart marker, which the supervisor's next start acts on.
	HoldLeave
)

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
	return d.moduleLabel(ctx, modules, "togavsu.module.version")
}

func (d *DockerRuntime) ModuleDeployments(ctx context.Context, modules []string) (map[string]string, error) {
	return d.moduleLabel(ctx, modules, moduleDeploymentLabel)
}

// moduleLabel returns label's value on each named module's container, for the
// modules whose container has it.
func (d *DockerRuntime) moduleLabel(ctx context.Context, modules []string, label string) (map[string]string, error) {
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
			if v := c.Labels[label]; v != "" {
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
	// NotQuiet says why the module didn't report its in-flight work finished
	// before the copy. The copy still came from the same paused moment as the
	// rows, but a write the module was making then may have its row without its
	// file. Empty when the module answered quiet, or isn't running.
	NotQuiet string `json:"not_quiet,omitempty"`
	// Omitted names the entries of the module's folder the copy left out because a
	// restore can't write them back (a named pipe, a device, a hard link to a file
	// outside the copy). A copy with omissions is restored as it is, and is never
	// used to clear the module's data when it is uninstalled.
	Omitted []string `json:"omitted,omitempty"`
}

// RestoredModuleData is one module's data tar recovered from an archive. Unusable
// says why a tar whose size and hash match can't go back; the restore then names the
// module and goes on with the database and the other modules.
type RestoredModuleData struct {
	Module   string
	Path     string
	Unusable string
	// NotQuiet is why the module hadn't finished its in-flight work when the
	// backup copied it (ManifestModuleData.NotQuiet).
	NotQuiet string
	// Omitted are the entries the copy left out (ManifestModuleData.Omitted).
	Omitted []string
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
		r := RestoredModuleData{Module: e.Module, Path: p, NotQuiet: e.NotQuiet, Omitted: e.Omitted}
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
	var unfinished []string
	defer func() {
		if err == nil && len(unfinished) > 0 {
			err = unfinishedSwapError{states: unfinished}
		}
	}()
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
		if st := unfinishedSwapState(name); st != "" && !contains(unfinished, st) {
			unfinished = append(unfinished, st)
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

// unfinishedSwapError is a volume copy that holds a restore's state folder with
// files moved aside: a swap that failed, and whose putting back failed too, left the
// module's files there. A restore drops state folders from what it writes, so an
// archive of that copy would lose them; the backup settles the swap first or fails.
type unfinishedSwapError struct {
	states []string
}

func (e unfinishedSwapError) Error() string {
	return "a restore that didn't finish left this module's files moved aside in " + strings.Join(e.states, ", ") + "; they have to be put back before the module's files can be backed up. Restarting the supervisor puts them back"
}

// unfinishedSwapState returns the state folder when name is inside one that holds
// files moved aside (old) or the marker of a swap partway in (in).
func unfinishedSwapState(name string) string {
	rel, ok := strings.CutPrefix(name, moduleDataRoot+"/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rel, "/", 3)
	if len(parts) < 2 || !validModuleState(parts[0]) {
		return ""
	}
	if parts[1] == "old" || parts[1] == "in" {
		return parts[0]
	}
	return ""
}

// moduleStateSettler is a runtime that can put back a swap a restore left half done.
type moduleStateSettler interface {
	// SettleModuleStates puts back the files of each named state folder. It
	// refuses while the module runs.
	SettleModuleStates(ctx context.Context, module string, states []string) error
}

// SettleModuleStates puts back the files a half-done swap left aside in each
// named state folder, so a backup can copy the module's files. A module with a
// running container is left as it is.
func (d *DockerRuntime) SettleModuleStates(ctx context.Context, module string, states []string) error {
	if err := safeModule(module); err != nil {
		return err
	}
	running, err := d.runningModuleContainers(ctx, module)
	if err != nil {
		return err
	}
	if len(running) > 0 {
		return fmt.Errorf("module %s is running", module)
	}
	// Names found in an untrusted module volume are not recovery authority.
	// Only a supervisor-created Docker marker naming this exact volume and
	// state folder can authorize the destructive settlement step.
	recorded, err := d.recordedStates(ctx, module)
	if err != nil {
		return err
	}
	for _, state := range states {
		if !validModuleState(state) || !contains(recorded, state) {
			return fmt.Errorf("module %s has an unverified restore state %q; no files changed", module, state)
		}
	}
	return d.settleStates(ctx, module, states)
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
	rootSeen := false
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
		if name == moduleDataRoot {
			if rootSeen || hdr.Typeflag != tar.TypeDir {
				return fmt.Errorf("module data must have one directory at %s: %w", moduleDataRoot, ErrUnsafePath)
			}
			rootSeen = true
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
	}
	if !rootSeen {
		return fmt.Errorf("module data is missing the %s directory: %w", moduleDataRoot, ErrArchive)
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

// check refuses an entry under an earlier symbolic link, a symbolic link with no
// target, and a hard link to anything but an earlier file in the tar. A symbolic
// link is kept as a link whatever it points at, absolute paths included: a restore
// writes the link itself and never writes through one, so its target only matters
// to the module, which made it.
func (l *tarLinks) check(hdr *tar.Header) error {
	name := path.Clean(hdr.Name)
	for dir := path.Dir(name); dir != moduleDataRoot && dir != "." && dir != "/"; dir = path.Dir(dir) {
		if l.symlinks[dir] {
			return fmt.Errorf("written through a link: %w", ErrUnsafePath)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		if hdr.Linkname == "" {
			return fmt.Errorf("link with no target: %w", ErrUnsafePath)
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

func (d *DockerRuntime) explicitModuleVolumePrefix() string {
	if p := strings.TrimSpace(d.ModuleVolumePrefix); p != "" {
		return p
	}
	return strings.TrimSpace(os.Getenv("TOGAVSU_MODULE_VOLUME_PREFIX"))
}

func (d *DockerRuntime) moduleVolumePrefix() string {
	if p := d.explicitModuleVolumePrefix(); p != "" {
		return p
	}
	project := d.project()
	if project == "" || project == defaultInstallProject {
		return DefaultModuleVolumePrefix
	}
	return project + "_mod_"
}

// ModuleVolumeName is the module's data volume on this installation.
func (d *DockerRuntime) ModuleVolumeName(module string) string {
	return d.moduleVolumePrefix() + module + "_data"
}

func (d *DockerRuntime) ensureModuleVolume(ctx context.Context, module string) (string, error) {
	if err := d.refuseModuleVolumeSwitch(ctx, module, ""); err != nil {
		return "", err
	}
	name := d.ModuleVolumeName(module)
	body := map[string]any{
		"Name":   name,
		"Labels": map[string]string{"togavsu.role": "module-data", "togavsu.module": module},
	}
	if err := d.call(ctx, http.MethodPost, dockerAPI+"/volumes/create", body, nil); err != nil {
		return "", fmt.Errorf("create module volume: %w", err)
	}
	// Docker answers a create for a name that is taken with the volume already there,
	// labels and all. One this installation didn't make for this module isn't used.
	if err := d.checkModuleVolume(ctx, name, module); err != nil {
		return "", err
	}
	return name, nil
}

// errForeignVolume marks a volume with a module volume's name that this
// installation didn't make for that module.
var errForeignVolume = errors.New("a volume with that name exists and isn't this module's data volume")

// checkModuleVolume confirms the volume name carries the labels this installation
// gives module's data volume, so a deploy, a backup copy and a delete all work on
// the same volume and never on one another program made. It returns ErrNotFound
// when there is no such volume.
func (d *DockerRuntime) checkModuleVolume(ctx context.Context, name, module string) error {
	var got struct {
		Labels map[string]string `json:"Labels"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/volumes/"+url.PathEscape(name), nil, &got); err != nil {
		return err
	}
	if got.Labels["togavsu.role"] != "module-data" || got.Labels["togavsu.module"] != module {
		return fmt.Errorf("module %s volume %s: %w", module, name, errForeignVolume)
	}
	return nil
}

func (d *DockerRuntime) RunningModules(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	networks := []string{strings.TrimSpace(d.ModuleNetwork)}
	if n := strings.TrimSpace(d.Network); n != networks[0] {
		networks = append(networks, n)
	}
	for _, network := range networks {
		if network == "" {
			continue
		}
		found, err := d.listOnNetwork(ctx, map[string][]string{"label": {"togavsu.module"}}, false, network)
		if err != nil {
			return nil, err
		}
		for _, c := range found {
			if !d.ownsListedModule(c, "") {
				continue
			}
			module := c.Labels["togavsu.module"]
			if safeModule(module) != nil || seen[module] || !activeState(c) {
				continue
			}
			seen[module] = true
			out = append(out, module)
		}
	}
	sort.Strings(out)
	return out, nil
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
	if err := d.refuseOwnedModuleVolumeMismatches(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// refuseOwnedModuleVolumeMismatches stops listing and backups from silently
// dropping a volume an owned module container still mounts under another name.
func (d *DockerRuntime) refuseOwnedModuleVolumeMismatches(ctx context.Context) error {
	seen := map[string]bool{}
	networks := []string{strings.TrimSpace(d.ModuleNetwork)}
	if n := strings.TrimSpace(d.Network); n != networks[0] {
		networks = append(networks, n)
	}
	for _, network := range networks {
		if network == "" {
			continue
		}
		found, err := d.listOnNetwork(ctx, map[string][]string{"label": {"togavsu.module"}}, false, network)
		if err != nil {
			return err
		}
		for _, c := range found {
			if !d.ownsListedModule(c, "") {
				continue
			}
			module := c.Labels["togavsu.module"]
			if safeModule(module) != nil || seen[module] {
				continue
			}
			seen[module] = true
			if err := d.refuseModuleVolumeSwitch(ctx, module, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseModuleVolumeSwitch leaves an owned module container and its verified
// data volume in place when this installation would otherwise mount a different
// volume name. Inferring a project must not create an empty replacement volume.
// The check inspects every named volume on the existing container, including a
// mount at a previous data_dir, so a changed incoming path cannot hide it.
func (d *DockerRuntime) refuseModuleVolumeSwitch(ctx context.Context, module, dataDir string) error {
	if err := safeModule(module); err != nil {
		return err
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + module}}, false)
	if err != nil {
		return err
	}
	want := d.ModuleVolumeName(module)
	for _, c := range found {
		inspected, err := d.inspectModuleContainer(ctx, c.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if !d.ownsInspectedModule(inspected, module) {
			continue
		}
		got, err := d.mismatchedModuleDataVolume(ctx, inspected, module, dataDir, want)
		if err != nil {
			return err
		}
		if got == "" {
			continue
		}
		return moduleVolumeRecoveryError(module, got, want)
	}
	return nil
}

func (d *DockerRuntime) mismatchedModuleDataVolume(ctx context.Context, inspected moduleInspect, module, dataDir, want string) (string, error) {
	dests := moduleDataDestinations(inspected, dataDir)
	for _, m := range inspected.Mounts {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = strings.TrimSpace(m.Source)
		}
		if name == "" || name == want {
			continue
		}
		verified := false
		if err := d.checkModuleVolume(ctx, name, module); err == nil {
			verified = true
		} else if !errors.Is(err, ErrNotFound) && !errors.Is(err, errForeignVolume) {
			return "", err
		}
		if dests[m.Destination] || verified {
			return name, nil
		}
	}
	return "", nil
}

func moduleDataDestinations(inspected moduleInspect, dataDir string) map[string]bool {
	dests := map[string]bool{"/data": true}
	if dest := strings.TrimSpace(dataDir); dest != "" {
		dests[dest] = true
	}
	if dest := strings.TrimSpace(inspected.Labels["togavsu.module.data_dir"]); dest != "" {
		dests[dest] = true
	}
	return dests
}

func moduleVolumeRecoveryError(module, current, want string) error {
	prefix := strings.TrimSuffix(current, module+"_data")
	if prefix == current || prefix == "" {
		return fmt.Errorf("%w: module %s still stores data in volume %s, not %s; migrate the volume before redeploying", ErrVolumeMismatch, module, current, want)
	}
	return fmt.Errorf("%w: module %s still stores data in volume %s, not %s; set TOGAVSU_MODULE_VOLUME_PREFIX=%s or migrate the volume before redeploying", ErrVolumeMismatch, module, current, want, prefix)
}

// helperRestart labels a module data helper with the module containers it stopped,
// so a supervisor that dies mid-write starts them again at its next start.
const helperRestart = "togavsu.helper.restart"

// helperRestore labels a restore hold's restart marker with that restore's id, so
// the supervisor's next start keeps the module stopped when that restore put the
// backup's database in place, and starts it when the restore didn't take effect.
const helperRestore = "togavsu.helper.restore"

type holdOwnerKey struct{}

// WithHoldOwner names the restore whose HoldModules runs under ctx.
func WithHoldOwner(ctx context.Context, restore string) context.Context {
	return context.WithValue(ctx, holdOwnerKey{}, restore)
}

func holdOwner(ctx context.Context) string {
	id, _ := ctx.Value(holdOwnerKey{}).(string)
	return id
}

// ModuleStep is where one module's import stands: the state folder in its volume
// and the step about to run there. A restore saves it to its record on disk before
// each step, so a supervisor that stops partway reads at its next start which
// folder to settle, even when the helper that names it is gone.
type ModuleStep struct {
	State string `json:"state"`
	Step  string `json:"step"`
}

// The steps a ModuleStep names. Settle puts back a half-done swap; done and
// settled leave nothing in the volume to put back.
const (
	moduleStepPrepare = "prepare"
	moduleStepWrite   = "write"
	moduleStepSwap    = "swap"
	moduleStepDiscard = "discard"
	moduleStepSettle  = "settle"
	moduleStepDone    = "done"
	moduleStepSettled = "settled"
)

// open reports a step a supervisor may have stopped partway through.
func (s ModuleStep) open() bool {
	return s.Step != moduleStepDone && s.Step != moduleStepSettled && validModuleState(s.State)
}

type moduleProgressKey struct{}

// WithModuleProgress has ImportModuleVolume pass each step to save before it runs.
// A step that can't be saved doesn't run.
func WithModuleProgress(ctx context.Context, save func(module string, s ModuleStep) error) context.Context {
	return context.WithValue(ctx, moduleProgressKey{}, save)
}

func moduleProgress(ctx context.Context, module, st, step string) error {
	save, _ := ctx.Value(moduleProgressKey{}).(func(string, ModuleStep) error)
	if save == nil {
		return nil
	}
	if err := save(module, ModuleStep{State: st, Step: step}); err != nil {
		return fmt.Errorf("save module %s restore step %s: %w", module, step, err)
	}
	return nil
}

// helperVolume labels a module data helper with the volume it mounts. The volume
// name carries this installation's prefix, so recovery leaves another stack's
// helpers on the same engine alone.
const helperVolume = "togavsu.helper.volume"

// helperState labels an import's restart marker with the name of the state folder
// that import made in the volume. Recovery settles only the folders these labels
// name: the volume is the module's to write, so nothing in it is taken as proof
// that a folder holds the supervisor's restore state.
const helperState = "togavsu.helper.state"

// helperBackupStop identifies restart markers created before stopping a
// restarting container for a backup.
const helperBackupStop = "togavsu.helper.backup-stop"

func (d *DockerRuntime) FreezeModules(ctx context.Context, modules []string) (func(), error) {
	var paused []string
	type restart struct {
		module, marker, id string
		stopUnconfirmed    bool
	}
	var stopped []restart
	var once sync.Once
	thaw := func() {
		once.Do(func() {
			ctx := context.WithoutCancel(ctx)
			for _, id := range paused {
				if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/unpause", nil, nil); err != nil {
					slog.Error("module left paused after a backup", "container", id, "err", err)
				}
			}
			for _, r := range stopped {
				if r.stopUnconfirmed {
					// An active container could still have a stop in flight.
					// Keep the intent unless Docker confirms it has exited.
					var info struct {
						State struct {
							Status string `json:"Status"`
						} `json:"State"`
					}
					err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+r.id+"/json", nil, &info)
					if errors.Is(err, ErrNotFound) {
						d.removeHelper(ctx, r.marker)
						continue
					}
					if err != nil || (info.State.Status != "exited" && info.State.Status != "dead") {
						continue
					}
				}
				if err := d.Start(ctx, r.id); err != nil && !errors.Is(err, ErrNotFound) {
					// The marker keeps the restart intent for RecoverModuleData.
					slog.Error("module left stopped after a backup", "module", r.module, "container", r.id, "err", err)
					continue
				}
				d.removeHelper(ctx, r.marker)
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
			// A marker names the container first, so a supervisor that dies before
			// the thaw starts it again (RecoverModuleData).
			if c.State == "restarting" {
				vol, err := d.ensureModuleVolume(ctx, module)
				if err != nil {
					thaw()
					return func() {}, fmt.Errorf("stop module %s: %w", module, err)
				}
				marker, err := d.moduleDataHelper(ctx, module, vol, true, nil, map[string]string{helperRestart: c.ID, helperBackupStop: "true"})
				if err != nil {
					thaw()
					return func() {}, fmt.Errorf("stop module %s: %w", module, err)
				}
				stopped = append(stopped, restart{module: module, marker: marker, id: c.ID})
				if err := d.Stop(ctx, c.ID); err != nil && !errors.Is(err, errDockerNotModified) {
					stopped[len(stopped)-1].stopUnconfirmed = true
					thaw()
					return func() {}, fmt.Errorf("stop module %s: %w", module, err)
				}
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

func (d *DockerRuntime) HoldModules(ctx context.Context, modules []string) (func(context.Context, map[string]HoldOutcome, HoldOutcome) error, error) {
	type hold struct {
		module, marker string
		// stopped are the containers this hold stopped; prior are the containers
		// an earlier restore left stopped, named by its held markers.
		stopped, prior []string
		held           []string
		decided        bool
	}
	var holds []*hold
	var mu sync.Mutex
	start := func(ctx context.Context, h *hold, ids []string) error {
		var errs []error
		for _, id := range ids {
			if err := d.Start(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) && !errors.Is(err, ErrNotFound) {
				errs = append(errs, fmt.Errorf("start module %s: %w", h.module, err))
			}
		}
		return errors.Join(errs...)
	}
	release := func(ctx context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error {
		mu.Lock()
		defer mu.Unlock()
		var errs []error
		for _, h := range holds {
			out, named := outcome[h.module]
			if !named {
				out = rest
			}
			if h.decided || out == HoldLeave {
				continue
			}
			switch out {
			case HoldKeep:
				// The module stays down until a restore puts back files and rows that
				// match, or the admin starts it; the held marker says so to later
				// restores and to the supervisor's next start.
				if len(h.stopped) > 0 {
					ids := append(append([]string(nil), h.prior...), h.stopped...)
					if _, err := d.markHeld(ctx, h.module, ids); err != nil {
						// The module is still decided: nothing later in this hold starts
						// it, and its restart marker names the restore, so the
						// supervisor's next start keeps it stopped too.
						errs = append(errs, fmt.Errorf("mark module %s stopped: %w", h.module, err))
						h.decided = true
						continue
					}
					for _, id := range h.held {
						d.removeHelper(ctx, id)
					}
				}
			case HoldSettled:
				if err := start(ctx, h, append(append([]string(nil), h.stopped...), h.prior...)); err != nil {
					// The markers keep the restart intent for the next start.
					errs = append(errs, err)
					continue
				}
				for _, id := range h.held {
					d.removeHelper(ctx, id)
				}
			default:
				// Only what this hold stopped starts; an earlier hold stays.
				if err := start(ctx, h, h.stopped); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			h.decided = true
			if h.marker != "" {
				d.removeHelper(ctx, h.marker)
			}
		}
		return errors.Join(errs...)
	}
	fail := func(err error) (func(context.Context, map[string]HoldOutcome, HoldOutcome) error, error) {
		_ = release(context.WithoutCancel(ctx), nil, HoldResume)
		return nil, err
	}
	held, err := d.heldMarkers(ctx)
	if err != nil {
		return nil, err
	}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			return fail(err)
		}
		running, err := d.runningModuleContainers(ctx, module)
		if err != nil {
			return fail(err)
		}
		h := &hold{module: module}
		for _, m := range held[module] {
			h.held = append(h.held, m.ID)
			for _, id := range splitIDs(m.Labels[helperHeld]) {
				if !contains(h.prior, id) && !contains(running, id) {
					h.prior = append(h.prior, id)
				}
			}
		}
		if len(running) == 0 && len(h.prior) == 0 {
			continue
		}
		mu.Lock()
		holds = append(holds, h)
		mu.Unlock()
		if len(running) == 0 {
			continue
		}
		vol, err := d.markerVolume(ctx, module)
		if err != nil {
			return fail(err)
		}
		// The marker names the containers this hold stops, so a supervisor that
		// dies before the release starts them again (RecoverModuleData).
		labels := map[string]string{helperRestart: strings.Join(running, ",")}
		if owner := holdOwner(ctx); owner != "" {
			labels[helperRestore] = owner
		}
		marker, err := d.moduleDataHelper(ctx, module, vol, true, nil, labels)
		if err != nil {
			return fail(err)
		}
		h.marker = marker
		for _, id := range running {
			// Counted before the call: Docker may stop it and lose the answer, and the
			// release's start of a container that runs changes nothing.
			h.stopped = append(h.stopped, id)
			if err := d.Stop(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
				return fail(fmt.Errorf("stop module %s: %w", module, err))
			}
		}
	}
	return release, nil
}

// HeldModules returns the modules with a held marker.
func (d *DockerRuntime) HeldModules(ctx context.Context) (map[string]bool, error) {
	held, err := d.heldMarkers(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for m, markers := range held {
		if len(markers) > 0 {
			out[m] = true
		}
	}
	return out, nil
}

// helperHeld labels a marker for module containers a restore left stopped because
// their files didn't go back or don't match the restored module. The supervisor's
// next start leaves them stopped, and so does a later restore, unless it puts back
// files and rows that match (HoldSettled). An admin's start clears the marker.
const helperHeld = "togavsu.helper.held"

// markerVolume is the volume a module's marker mounts: its data volume, or "" for a
// module with none, whose marker mounts nothing, so a hold makes no volume for it.
func (d *DockerRuntime) markerVolume(ctx context.Context, module string) (string, error) {
	name := d.ModuleVolumeName(module)
	switch err := d.checkModuleVolume(ctx, name, module); {
	case err == nil:
		return name, nil
	case errors.Is(err, ErrNotFound):
		return "", nil
	default:
		return "", err
	}
}

// markHeld leaves a held marker on the module's volume for the containers ids.
func (d *DockerRuntime) markHeld(ctx context.Context, module string, ids []string) (string, error) {
	vol, err := d.markerVolume(ctx, module)
	if err != nil {
		return "", err
	}
	return d.moduleDataHelper(context.WithoutCancel(ctx), module, vol, true, nil, map[string]string{helperHeld: strings.Join(ids, ",")})
}

// clearHeld removes module's held markers once the admin has started it.
func (d *DockerRuntime) clearHeld(ctx context.Context, module string) error {
	held, err := d.heldMarkers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range held[module] {
		if err := d.Remove(ctx, m.ID); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
		if !d.ourHelper(h) || safeModule(module) != nil || h.Labels[helperVolume] != d.ModuleVolumeName(module) || h.Labels[helperHeld] == "" {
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
// Then it starts the module containers a restore had stopped, unless keep says so
// for the restore that stopped them (the restore named on the marker, or "" for a
// marker that names none; a nil keep keeps them all); then they stay stopped behind
// a held marker until the admin starts them, as they do when a volume can't be
// settled. It removes the other helpers and unpauses any paused container of a
// module with a data volume. Nothing else pauses one. Helpers and containers of
// another stack on the same engine are left alone.
func (d *DockerRuntime) RecoverModuleData(ctx context.Context, keep func(restore string) bool) error {
	var errs []error
	helpers, err := d.listByLabel(ctx, "togavsu.role=module-data-helper", "")
	if err != nil {
		return err
	}
	type intent struct {
		restart, held  []string
		backupStops    map[string]bool
		restartMarkers []string
		owners         []string
		states         []string
		heldMarkers    []ContainerInfo
	}
	intents := map[string]*intent{}
	var modules []string
	for _, h := range helpers {
		module := h.Labels["togavsu.helper.module"]
		if !d.ourHelper(h) || safeModule(module) != nil || h.Labels[helperVolume] != d.ModuleVolumeName(module) {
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
			in = &intent{backupStops: map[string]bool{}}
			intents[module] = in
			modules = append(modules, module)
		}
		if held {
			in.heldMarkers = append(in.heldMarkers, h)
			in.held = append(in.held, splitIDs(h.Labels[helperHeld])...)
			continue
		}
		in.restartMarkers = append(in.restartMarkers, h.ID)
		in.owners = append(in.owners, h.Labels[helperRestore])
		ids := splitIDs(h.Labels[helperRestart])
		in.restart = append(in.restart, ids...)
		if h.Labels[helperBackupStop] == "true" {
			for _, id := range ids {
				in.backupStops[id] = true
			}
		}
		if st := h.Labels[helperState]; st != "" {
			in.states = append(in.states, st)
		}
	}
	for _, module := range modules {
		in := intents[module]
		if len(in.restartMarkers) > 0 {
			// A write a dead supervisor left half done goes back to the files from
			// before; a module whose volume can't be settled stays stopped.
			if err := d.settleStates(ctx, module, in.states); err != nil {
				errs = append(errs, fmt.Errorf("settle module %s files: %w", module, err))
				slog.Error("module left stopped: its files couldn't be settled", "module", module, "err", err)
				continue
			}
			keepDown := false
			for _, owner := range in.owners {
				keepDown = keepDown || keep == nil || keep(owner)
			}
			if keepDown {
				if _, err := d.markHeld(ctx, module, in.restart); err != nil {
					errs = append(errs, fmt.Errorf("mark module %s stopped: %w", module, err))
					continue
				}
				slog.Warn("module left stopped until an admin starts it: the restore that stopped it put the backup's database in place, or isn't settled", "module", module)
			} else {
				started := true
				for _, id := range in.restart {
					if in.backupStops[id] {
						// Complete any earlier stop before starting. An
						// already-running reply to Start could race that stop.
						err := d.Stop(ctx, id)
						if errors.Is(err, ErrNotFound) {
							continue
						}
						if err != nil && !errors.Is(err, errDockerNotModified) {
							errs = append(errs, fmt.Errorf("reconcile stop for module %s: %w", module, err))
							started = false
							continue
						}
					}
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
	if v.Volume != d.ModuleVolumeName(v.Module) {
		return fmt.Errorf("module %s volume %s: %w", v.Module, v.Volume, errForeignVolume)
	}
	if err := d.checkModuleVolume(ctx, v.Volume, v.Module); err != nil {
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
// which step and $2 names the import's state folder. An import writes the
// backup's copy into a stage inside the volume first, so a write that fails
// partway leaves the module's files as they were.
//
//   - settle puts back the files of a swap a supervisor that died partway left
//     half done and removes the state folder.
//   - prepare makes the state folder and an empty stage in it.
//   - swap moves the current files aside, marks that they are all aside, moves
//     the staged copy in, and removes what it moved aside. A move that fails puts
//     the current files back.
//   - discard removes the stage, and the state folder once nothing is aside.
//
// All restore state lives in one folder at the volume's top, named
// .togavsu-restore- and a random part for each import. The supervisor records
// that name on the import's restart marker (helperState) before the folder
// exists, and every step works only on the folder it is given, so a module file
// of a similar name is never taken for restore state. The folder also holds the
// file sig with moduleStateSig, and a step leaves a folder without it, or one
// that is a link, alone. Swap leaves aside everything but its own folder. In it,
// new is the stage, old holds the current files moved aside, done is old once
// the swap committed, and the marker in tells settle and a failed swap which half
// the swap reached, holding the folder's owner and mode from before. Without in,
// the files outside the state folder are current files that weren't moved yet, so
// putting back only moves the aside ones back. With it, every file outside the
// state folder came from the stage and is removed first; in goes before the
// aside files move back, so a putting back cut short by a crash never removes a
// current file on its next try. Archived entries are module data, even if their
// names and contents resemble restore state; only trusted supervisor markers
// identify state for settlement. A collision with this import name fails closed.
const moduleSwapScript = `set -u
cd ` + ModuleDataMount + ` || exit 1
sig=` + moduleStateSig + `
ours() {
  case "${1##*/}" in .togavsu-restore-*) ;; *) return 1;; esac
  [ -d "$1" ] && [ ! -L "$1" ] && [ -f "$1/sig" ] && [ ! -L "$1/sig" ] || return 1
  read -r s < "$1/sig" && [ "$s" = "$sig" ]
}
drop() {
  rm -rf -- "$1/in" "$1/new" "$1/done" && rm -f -- "$1/sig" && rmdir -- "$1"
}
undo() {
  if [ -e "$st/in" ]; then
    for f in * .[!.]* ..?*; do
      [ -e "$f" ] || [ -L "$f" ] || continue
      [ "$f" = "$st" ] || rm -rf -- "$f" || return 1
    done
    if read -r ug md < "$st/in"; then chown "$ug" . && chmod "$md" . || return 1; fi
    rm -f -- "$st/in" || return 1
  fi
  for f in "$st/old"/* "$st/old"/.[!.]* "$st/old"/..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    mv -- "$f" . || return 1
  done
  rmdir -- "$st/old"
}
st=${2:-}
case "$st" in .togavsu-restore-[0-9a-f]*) ;; *) exit 2 ;; esac
case "$1" in
settle)
  ours "$st" || exit 0
  rm -rf -- "$st/done" || exit 1
  if [ -d "$st/old" ]; then undo || exit 1; fi
  drop "$st" ;;
prepare)
  mkdir -m 700 -- "$st" || exit 1
  { printf '%s\n' "$sig" > "$st/sig" && mkdir -m 700 -- "$st/new"; } || { rm -rf -- "$st"; exit 1; } ;;
swap)
  ours "$st" && [ -d "$st/new/togavsu-data" ] && [ ! -L "$st/new/togavsu-data" ] && [ ! -e "$st/old" ] && [ ! -e "$st/in" ] || exit 1
  [ ! -e "$st/new/togavsu-data/$st" ] && [ ! -L "$st/new/togavsu-data/$st" ] || exit 1
  mkdir -m 700 -- "$st/old" || exit 1
  for f in * .[!.]* ..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    [ "$f" = "$st" ] && continue
    mv -- "$f" "$st/old/" || { undo; exit 1; }
  done
  stat -c '%u:%g %a' . > "$st/in" || { undo; exit 1; }
  for f in "$st/new"/togavsu-data/* "$st/new"/togavsu-data/.[!.]* "$st/new"/togavsu-data/..?*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    mv -- "$f" . || { undo; exit 1; }
  done
  chown "$(stat -c %u:%g "$st/new/togavsu-data")" . && chmod "$(stat -c %a "$st/new/togavsu-data")" . || { undo; exit 1; }
  mv -- "$st/old" "$st/done" || { undo; exit 1; }
  drop "$st" ;;
discard)
  ours "$st" || exit 0
  rm -rf -- "$st/new" || exit 1
  [ -e "$st/old" ] || drop "$st" ;;
*) exit 2 ;;
esac
`

// moduleStateSig is the content of a restore state folder's sig file.
const moduleStateSig = "togavsu-module-restore-state-1"

// moduleStateBytes is how many random bytes name a state folder.
const moduleStateBytes = 16

// newModuleState names a state folder for one import.
func newModuleState() (string, error) {
	b := make([]byte, moduleStateBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return ".togavsu-restore-" + hex.EncodeToString(b), nil
}

// moduleStage is where, inside the volume, an import with state folder st writes
// the backup's copy.
func moduleStage(st string) string {
	return ModuleDataMount + "/" + st + "/new"
}

func volumeScript(step, st string) []string {
	return []string{"/bin/sh", "-c", moduleSwapScript, "module-data", step, st}
}

// runVolumeStep runs one step of moduleSwapScript in a helper of its own.
func (d *DockerRuntime) runVolumeStep(ctx context.Context, module, vol, step, st string) error {
	helper, err := d.moduleDataHelper(ctx, module, vol, false, volumeScript(step, st), nil)
	if err != nil {
		return err
	}
	defer d.removeHelper(ctx, helper)
	return d.runHelper(ctx, helper)
}

// settleStates puts back the files of each import, by the state folder its marker
// names, that a supervisor which died partway left half done.
func (d *DockerRuntime) settleStates(ctx context.Context, module string, states []string) error {
	if len(states) == 0 {
		return nil
	}
	if err := d.endVolumeHelpers(ctx, module); err != nil {
		return err
	}
	for _, st := range states {
		if !validModuleState(st) {
			continue
		}
		if err := d.runVolumeStep(ctx, module, d.ModuleVolumeName(module), "settle", st); err != nil {
			return err
		}
	}
	return nil
}

// validModuleState reports a state folder name newModuleState makes.
func validModuleState(st string) bool {
	const prefix = ".togavsu-restore-"
	rest, ok := strings.CutPrefix(st, prefix)
	if !ok || len(rest) != hex.EncodedLen(moduleStateBytes) {
		return false
	}
	_, err := hex.DecodeString(rest)
	return err == nil
}

// recordedStates is the state folder of each import into module whose restart
// marker is still there: a supervisor stopped partway through it.
func (d *DockerRuntime) recordedStates(ctx context.Context, module string) ([]string, error) {
	helpers, err := d.listByLabel(ctx, "togavsu.helper.module="+module, "")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, h := range helpers {
		if !d.ourHelper(h) || h.Labels["togavsu.role"] != "module-data-helper" || h.Labels[helperVolume] != d.ModuleVolumeName(module) {
			continue
		}
		if _, restart := h.Labels[helperRestart]; restart && h.Labels[helperState] != "" {
			out = append(out, h.Labels[helperState])
		}
	}
	return out, nil
}

// ImportModuleVolume writes the backup's copy into a stage inside the volume and
// swaps it in only once it is whole, so a write that fails partway (a full disk,
// an engine error) leaves the module's files as they were. A running module is
// stopped for the write and started again after it, unless the swap itself failed
// and left the files uncertain; then it stays stopped. A swap that fails is put
// back at once; when that can't finish, the helper that names the state folder
// stays, so the supervisor's next start puts it back. Each step is passed to the
// save WithModuleProgress gives before it runs.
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
	// An earlier import a supervisor left half done is put back first.
	earlier, err := d.recordedStates(ctx, module)
	if err != nil {
		return err
	}
	if err := d.settleStates(ctx, module, earlier); err != nil {
		return fmt.Errorf("settle module %s files: %w", module, err)
	}
	st, err := newModuleState()
	if err != nil {
		return err
	}
	if err := moduleProgress(ctx, module, st, moduleStepPrepare); err != nil {
		return err
	}
	labels := map[string]string{helperRestart: strings.Join(running, ","), helperState: st}
	if owner := holdOwner(ctx); owner != "" {
		labels[helperRestore] = owner
	}
	helper, err := d.moduleDataHelper(ctx, module, vol, false, volumeScript("prepare", st), labels)
	if err != nil {
		return err
	}
	// Defers run last first: the modules start, then the helper goes, unless the
	// state folder may still hold files moved aside.
	keepMarker := false
	defer func() {
		if !keepMarker {
			d.removeHelper(ctx, helper)
		}
	}()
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
	// discard drops the stage of a write that didn't reach the swap; the module's
	// files were never touched.
	discard := func(cause error) error {
		if err := moduleProgress(context.WithoutCancel(ctx), module, st, moduleStepDiscard); err != nil {
			cause = errors.Join(cause, err)
		}
		if err := d.runVolumeStep(context.WithoutCancel(ctx), module, vol, "discard", st); err != nil {
			uncertain = true
			return cause
		}
		d.saveEnd(ctx, module, st, moduleStepSettled)
		return cause
	}
	if err := moduleProgress(ctx, module, st, moduleStepWrite); err != nil {
		return discard(err)
	}
	if err := d.putArchiveStream(ctx, helper, moduleStage(st), r); err != nil {
		return discard(fmt.Errorf("write module %s volume: %w", module, err))
	}
	if err := moduleProgress(ctx, module, st, moduleStepSwap); err != nil {
		return discard(err)
	}
	if err := d.runVolumeStep(ctx, module, vol, "swap", st); err != nil {
		// The swap may have stopped after moving some files aside. Settle puts them
		// back; a swap that finished before the error leaves settle nothing to do.
		uncertain = true
		err = fmt.Errorf("swap in module %s files: %w", module, err)
		if perr := moduleProgress(context.WithoutCancel(ctx), module, st, moduleStepSettle); perr != nil {
			err = errors.Join(err, perr)
		}
		if serr := d.runVolumeStep(context.WithoutCancel(ctx), module, vol, "settle", st); serr != nil {
			keepMarker = true
			return errors.Join(err, fmt.Errorf("put back module %s files: %w", module, serr))
		}
		d.saveEnd(ctx, module, st, moduleStepSettled)
		return err
	}
	d.saveEnd(ctx, module, st, moduleStepDone)
	return nil
}

// saveEnd saves that an import left nothing to put back. One that isn't saved
// leaves the record at an earlier step, and settling then finds nothing to do.
func (d *DockerRuntime) saveEnd(ctx context.Context, module, st, step string) {
	if err := moduleProgress(context.WithoutCancel(ctx), module, st, step); err != nil {
		slog.Warn("module restore step not saved; the next start checks the folder again", "module", module, "err", err)
	}
}

// SettleModuleState puts back what an import into module left half done in the
// state folder st, as a restore's record names it. A volume that is gone has
// nothing to put back.
func (d *DockerRuntime) SettleModuleState(ctx context.Context, module, st string) error {
	if err := safeModule(module); err != nil {
		return err
	}
	if !validModuleState(st) {
		return fmt.Errorf("module %s: %q isn't a restore state folder", module, st)
	}
	name := d.ModuleVolumeName(module)
	if err := d.checkModuleVolume(ctx, name, module); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if err := d.endVolumeHelpers(ctx, module); err != nil {
		return err
	}
	return d.runVolumeStep(ctx, module, name, "settle", st)
}

// endVolumeHelpers ends every helper a supervisor that died left running on the
// module's volume, so none still moves files while settle puts them back. A step
// or copy helper is removed; a marker is stopped and kept, since its labels name
// the modules to start again and the hold.
func (d *DockerRuntime) endVolumeHelpers(ctx context.Context, module string) error {
	name := d.ModuleVolumeName(module)
	helpers, err := d.listByLabel(ctx, "togavsu.helper.module="+module, "")
	if err != nil {
		return err
	}
	for _, h := range helpers {
		if !d.ourHelper(h) || h.Labels["togavsu.role"] != "module-data-helper" || h.Labels[helperVolume] != name {
			continue
		}
		_, restart := h.Labels[helperRestart]
		if restart || h.Labels[helperHeld] != "" {
			err = d.Stop(ctx, h.ID)
		} else {
			err = d.Remove(ctx, h.ID)
		}
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, errDockerNotModified) {
			return fmt.Errorf("end module %s helper %s: %w", module, h.ID, err)
		}
	}
	return nil
}

func (d *DockerRuntime) RemoveModuleVolume(ctx context.Context, module string) error {
	if err := safeModule(module); err != nil {
		return err
	}
	name := d.ModuleVolumeName(module)
	// A module a restore left stopped has a marker helper that mounts the volume,
	// and Docker won't remove a volume in use. The module is going, so its markers go,
	// a marker of a module with no volume included.
	helpers, err := d.listByLabel(ctx, "togavsu.role=module-data-helper", "")
	if err != nil {
		return err
	}
	for _, h := range helpers {
		if d.ourHelper(h) && h.Labels["togavsu.helper.module"] == module && h.Labels[helperVolume] == name {
			if err := d.Remove(ctx, h.ID); err != nil && !errors.Is(err, ErrNotFound) {
				return fmt.Errorf("remove module %s helper: %w", module, err)
			}
		}
	}
	if err := d.checkModuleVolume(ctx, name, module); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	err = d.call(ctx, http.MethodDelete, dockerAPI+"/volumes/"+url.PathEscape(name), nil, nil)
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
	var binds []string
	label := volume
	if volume != "" {
		bind := volume + ":" + ModuleDataMount
		if readOnly {
			bind += ":ro"
		}
		binds = []string{bind}
	} else {
		// A marker for a module with no data volume mounts nothing; the label still
		// names the module's volume name, as every marker's does.
		label = d.ModuleVolumeName(module)
	}
	labels := map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": module, helperVolume: label, moduleProjectLabel: d.project()}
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
			"Binds":       binds,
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
	r, err := d.openContainerArchive(ctx, id, p)
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = io.Copy(w, r)
	return err
}

func (d *DockerRuntime) openContainerArchive(ctx context.Context, id, p string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base()+dockerAPI+"/containers/"+id+"/archive?path="+url.QueryEscape(p), nil)
	if err != nil {
		return nil, err
	}
	res, err := d.streamClient().Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		defer res.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return nil, fmt.Errorf("docker archive %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	return res.Body, nil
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
