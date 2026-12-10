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

// RestoredModuleData is one module's checked data tar recovered from an archive.
type RestoredModuleData struct {
	Module string
	Path   string
}

func moduleDataName(module string) string { return "modules/" + module + "/data.tar" }

// ValidModuleDataDir reports whether p may hold a module data volume
// (domain.ValidModuleDataDir).
func ValidModuleDataDir(p string) bool { return domain.ValidModuleDataDir(p) }

// checkManifestModuleData checks each module data entry of an unpacked archive:
// its name, its size and hash, and the tar inside.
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
		if err := checkModuleDataTar(p); err != nil {
			return nil, err
		}
		out = append(out, RestoredModuleData{Module: e.Module, Path: p})
	}
	return out, nil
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
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeSymlink, tar.TypeLink:
		default:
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
	helper, err := d.moduleDataHelper(ctx, v.Module, v.Volume, true, nil)
	if err != nil {
		return err
	}
	defer d.removeHelper(ctx, helper)
	return d.getArchive(ctx, helper, ModuleDataMount, w)
}

func (d *DockerRuntime) ImportModuleVolume(ctx context.Context, module string, r io.Reader) error {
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
	for _, id := range running {
		if err := d.Stop(ctx, id); err != nil && !errors.Is(err, errDockerNotModified) {
			return fmt.Errorf("stop module %s: %w", module, err)
		}
	}
	var importErr error
	defer func() {
		for _, id := range running {
			if err := d.Start(context.WithoutCancel(ctx), id); err != nil && !errors.Is(err, errDockerNotModified) {
				importErr = errors.Join(importErr, fmt.Errorf("start module %s: %w", module, err))
			}
		}
	}()
	// The helper empties the volume first, so the restore leaves nothing the backup
	// didn't hold.
	helper, err := d.moduleDataHelper(ctx, module, vol, false, []string{"/bin/sh", "-c", "cd " + ModuleDataMount + " && rm -rf -- ./* ./.[!.]* ./..?*"})
	if err != nil {
		return err
	}
	defer d.removeHelper(ctx, helper)
	if err := d.runHelper(ctx, helper); err != nil {
		return fmt.Errorf("empty module %s volume: %w", module, err)
	}
	if err := d.putArchiveStream(ctx, helper, "/", r); err != nil {
		return fmt.Errorf("write module %s volume: %w", module, err)
	}
	return importErr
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
func (d *DockerRuntime) moduleDataHelper(ctx context.Context, module, volume string, readOnly bool, cmd []string) (string, error) {
	image, err := d.helperImage(ctx)
	if err != nil {
		return "", err
	}
	bind := volume + ":" + ModuleDataMount
	if readOnly {
		bind += ":ro"
	}
	body := map[string]any{
		"Image":           image,
		"User":            "0:0",
		"NetworkDisabled": true,
		"Labels":          map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": module},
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
