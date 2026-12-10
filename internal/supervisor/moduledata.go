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
	// release that starts them again. A restore holds a module down from before the
	// database swap until its volume is written, so the module never runs against
	// restored rows with files from before the restore.
	HoldModules(ctx context.Context, modules []string) (release func(context.Context) error, err error)
	// ExportModuleVolume writes the volume's contents to w as a tar whose top
	// folder is togavsu-data. A running module is paused for the copy.
	ExportModuleVolume(ctx context.Context, v ModuleVolume, w io.Writer) error
	// ImportModuleVolume replaces the module's volume contents with the tar in r,
	// creating the volume when the module has none yet. A running module is
	// stopped for the write and started again after it.
	ImportModuleVolume(ctx context.Context, module string, r io.Reader) error
	// RemoveModuleVolume deletes the module's volume. A missing volume is removed.
	RemoveModuleVolume(ctx context.Context, module string) error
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
		if !moduleTarEntryKept(hdr.Typeflag) {
			skipped = append(skipped, hdr.Name)
			continue
		}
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
	var paused []string
	var once sync.Once
	thaw := func() {
		once.Do(func() {
			for _, id := range paused {
				if err := d.call(context.WithoutCancel(ctx), http.MethodPost, dockerAPI+"/containers/"+id+"/unpause", nil, nil); err != nil {
					slog.Error("module left paused after a backup", "container", id, "err", err)
				}
			}
		})
	}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			thaw()
			return func() {}, err
		}
		running, err := d.runningModuleContainers(ctx, module)
		if err != nil {
			thaw()
			return func() {}, err
		}
		for _, id := range running {
			if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/pause", nil, nil); err != nil {
				thaw()
				return func() {}, fmt.Errorf("pause module %s: %w", module, err)
			}
			paused = append(paused, id)
		}
	}
	return thaw, nil
}

func (d *DockerRuntime) HoldModules(ctx context.Context, modules []string) (func(context.Context) error, error) {
	type hold struct {
		module, marker string
		stopped        []string
	}
	var holds []*hold
	var once sync.Once
	var released error
	release := func(ctx context.Context) error {
		once.Do(func() {
			var errs []error
			for _, h := range holds {
				for _, id := range h.stopped {
					if err := d.Start(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
						errs = append(errs, fmt.Errorf("start module %s: %w", h.module, err))
					}
				}
				d.removeHelper(ctx, h.marker)
			}
			released = errors.Join(errs...)
		})
		return released
	}
	for _, module := range modules {
		if err := safeModule(module); err != nil {
			_ = release(context.WithoutCancel(ctx))
			return nil, err
		}
		running, err := d.runningModuleContainers(ctx, module)
		if err != nil {
			_ = release(context.WithoutCancel(ctx))
			return nil, err
		}
		if len(running) == 0 {
			continue
		}
		vol, err := d.ensureModuleVolume(ctx, module)
		if err != nil {
			_ = release(context.WithoutCancel(ctx))
			return nil, err
		}
		// The marker names the containers this hold stops, so a supervisor that
		// dies before the release starts them again (RecoverModuleData).
		marker, err := d.moduleDataHelper(ctx, module, vol, true, nil, map[string]string{helperRestart: strings.Join(running, ",")})
		if err != nil {
			_ = release(context.WithoutCancel(ctx))
			return nil, err
		}
		h := &hold{module: module, marker: marker}
		holds = append(holds, h)
		for _, id := range running {
			if err := d.Stop(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
				_ = release(context.WithoutCancel(ctx))
				return nil, fmt.Errorf("stop module %s: %w", module, err)
			}
			h.stopped = append(h.stopped, id)
		}
	}
	return release, nil
}

// RecoverModuleData undoes what a supervisor that stopped mid-copy left behind on
// this installation: it starts the module containers a restore's write had
// stopped, removes the helper containers, and unpauses any paused container of a
// module with a data volume. Nothing else pauses one. Helpers and containers of
// another stack on the same engine are left alone.
func (d *DockerRuntime) RecoverModuleData(ctx context.Context) error {
	var errs []error
	helpers, err := d.listByLabel(ctx, "togavsu.role=module-data-helper", "")
	if err != nil {
		return err
	}
	for _, h := range helpers {
		module := h.Labels["togavsu.helper.module"]
		if safeModule(module) != nil || h.Labels[helperVolume] != d.ModuleVolumeName(module) {
			continue
		}
		for _, id := range strings.Split(h.Labels[helperRestart], ",") {
			if id == "" {
				continue
			}
			if err := d.Start(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) && !errors.Is(err, ErrNotFound) {
				errs = append(errs, fmt.Errorf("start module %s: %w", module, err))
				continue
			}
			slog.Warn("started a module a stopped restore left stopped", "module", module, "container", id)
		}
		if err := d.Remove(ctx, h.ID); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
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
	running, err := d.runningModuleContainers(ctx, v.Module)
	if err != nil {
		return err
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
	// so a supervisor that dies mid-write starts them again (RecoverModuleData).
	// It empties the volume first, so the restore leaves nothing the backup didn't
	// hold.
	helper, err := d.moduleDataHelper(ctx, module, vol, false, []string{"/bin/sh", "-c", "cd " + ModuleDataMount + " && rm -rf -- ./* ./.[!.]* ./..?*"},
		map[string]string{helperRestart: strings.Join(running, ",")})
	if err != nil {
		return err
	}
	// Defers run last first: the modules start, then the helper goes.
	defer d.removeHelper(ctx, helper)
	var stopped []string
	defer func() {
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
		return fmt.Errorf("empty module %s volume: %w", module, err)
	}
	if err := d.putArchiveStream(ctx, helper, "/", r); err != nil {
		return fmt.Errorf("write module %s volume: %w", module, err)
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
		if c.Running || c.State == "running" {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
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
