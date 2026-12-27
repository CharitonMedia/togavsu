package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/moduleproxy"
)

// ModuleDeployment is the core's PUT /v1/modules/{name} body (internal/modules.Deployment).
// Secrets become files under ModuleSecretsDir in the module container; they are never
// placed in the container environment, labels or the supervisor's disk. A label holds
// only their fingerprint (deploymentFingerprint).
type ModuleDeployment struct {
	Egress  string            `json:"egress"`
	Module  string            `json:"module"`
	Version string            `json:"version"`
	Image   string            `json:"image"`
	Digest  string            `json:"digest"`
	Port    int               `json:"port"`
	Secrets map[string]string `json:"secrets"`
	// DataDir, when set, is the folder in the container where the module keeps its
	// own files. It is a named volume that outlives the container and is copied into
	// every backup.
	DataDir string `json:"data_dir,omitempty"`
	// RegistryLogin, when set, signs the image pull in to the login's registry. It isn't
	// a module secret: the container, its labels and the fingerprint never carry it.
	RegistryLogin *domain.RegistryLogin `json:"registry_login,omitempty"`
}

// ModuleRuntime creates and removes module containers. DockerRuntime implements it.
type ModuleRuntime interface {
	DeployModule(ctx context.Context, d ModuleDeployment) error
	RemoveModule(ctx context.Context, name string) error
}

// ModuleHealth is one module container's current state, for the core to report
// starting, running, or failed after a start or a reconnect.
type ModuleHealth struct {
	Module  string `json:"module"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	Version string `json:"version,omitempty"`
}

// ModuleSecretsDir is where a module reads its secret files (the Docker secrets
// convention the sample module's -secrets flag defaults to).
const ModuleSecretsDir = "/run/secrets"

// ModuleUser is the unprivileged uid:gid every module container runs as
// (CoreUID:CoreGID, same as compose.yaml's core user).
const ModuleUser = "65532:65532"

const (
	moduleUID          = CoreUID
	maxModuleSecrets   = 32
	maxModuleSecretLen = 64 << 10
)

// ModuleContainerName is the network alias of a module; the core reaches it at
// http://togavsu-mod-{id}:{port} (internal/core.ModuleURL). The Docker container
// name is scoped to the installation (DockerRuntime.moduleRuntimeName). The
// default project keeps togavsu-mod-{id}; every other project uses a
// collision-resistant hash-disambiguated (project, module) name.
func ModuleContainerName(name string) string { return "togavsu-mod-" + name }

// ModuleImageRef pins the manifest image to its digest.
func ModuleImageRef(image, digest string) string { return image + "@" + digest }

// Validate checks the deployment against the path name before Docker sees any of it.
func (d ModuleDeployment) Validate(name string) error {
	if err := safeModule(name); err != nil {
		return err
	}
	if d.Egress != "proxy" {
		return fmt.Errorf("%w: egress must be proxy", ErrBadRequest)
	}
	if d.Module != name {
		return fmt.Errorf("%w: module %q does not match the path", ErrBadRequest, d.Module)
	}
	if d.Image == "" || strings.Contains(d.Image, "@") {
		return fmt.Errorf("%w: module image must be a name without a digest", ErrBadRequest)
	}
	if err := ImmutableImage(ModuleImageRef(d.Image, d.Digest)); err != nil {
		return fmt.Errorf("%w: module image must be pinned to sha256:<64 hex chars>", ErrBadRequest)
	}
	if d.Port < 1 || d.Port > 65535 {
		return fmt.Errorf("%w: module port", ErrBadRequest)
	}
	if d.DataDir != "" && !ValidModuleDataDir(d.DataDir) {
		return fmt.Errorf("%w: module data folder %q", ErrBadRequest, d.DataDir)
	}
	if len(d.Secrets) > maxModuleSecrets {
		return fmt.Errorf("%w: too many module secrets", ErrBadRequest)
	}
	for key, val := range d.Secrets {
		if !safeSecretName(key) {
			return fmt.Errorf("%w: module secret name %q", ErrBadRequest, key)
		}
		if len(val) > maxModuleSecretLen {
			return fmt.Errorf("%w: module secret %s is too large", ErrBadRequest, key)
		}
	}
	return nil
}

func safeSecretName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// moduleSecretsTar is the archive uploaded into the created, not yet started,
// container: one 0400 file per secret owned by the module user and, when the module
// keeps data, its data folder owned by the module user so a new volume is writable.
func moduleSecretsTar(secrets map[string]string, dataDir string, now time.Time) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if dataDir != "" {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimPrefix(dataDir, "/") + "/", Mode: 0o700, Uid: moduleUID, Gid: moduleUID, ModTime: now}); err != nil {
			return nil, err
		}
	}
	dir := strings.TrimPrefix(ModuleSecretsDir, "/") + "/"
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir, Mode: 0o500, Uid: moduleUID, Gid: moduleUID, ModTime: now}); err != nil {
		return nil, err
	}
	for key, val := range secrets {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: dir + key, Mode: 0o400, Uid: moduleUID, Gid: moduleUID, Size: int64(len(val)), ModTime: now}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(val)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// moduleDeploymentLabel holds the fingerprint of the logins a module container was
// deployed with (deploymentFingerprint).
const moduleDeploymentLabel = "togavsu.module.deployment"

// deploymentFingerprint is a SHA-256 over a module's secrets, keys sorted, so a
// backup can record which logins each module ran with and a restore can tell when
// the module running now has others (it was disabled and enabled again, which gives
// it a new database password and core token). The secrets are random, so the
// fingerprint gives nothing of them away.
func deploymentFingerprint(secrets map[string]string) string {
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte("togavsu module deployment v1\n"))
	for _, k := range keys {
		fmt.Fprintf(h, "%d:%s%d:%s", len(k), k, len(secrets[k]), secrets[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DeployModule replaces the module's container with one created from the pinned image,
// with its secrets written as files and the alias togavsu-mod-{id} on the stack network.
// The container name is scoped to this installation. The container is left created;
// POST /v1/modules/{name}/start runs it.
//
// ponytail: secrets live in the container's writable layer (removed with the container),
// ceiling: they sit on the Docker host disk while the container exists, upgrade: a tmpfs
// mount populated by an init step, trigger: phase 7 release hardening or a host-disk audit.
func (d *DockerRuntime) DeployModule(ctx context.Context, dep ModuleDeployment) error {
	if err := dep.Validate(dep.Module); err != nil {
		return err
	}
	if strings.TrimSpace(d.Network) == "" || strings.TrimSpace(d.ModuleNetwork) == "" {
		return errors.New("docker network is not configured")
	}
	ref := ModuleImageRef(dep.Image, dep.Digest)
	if err := d.ensureImage(ctx, ref, dep.RegistryLogin); err != nil {
		return err
	}
	if err := d.refuseBusyModuleTargets(ctx, dep.Module); err != nil {
		return err
	}
	if err := d.refuseModuleVolumeSwitch(ctx, dep.Module, dep.DataDir); err != nil {
		return err
	}
	if err := d.RemoveModule(ctx, dep.Module); err != nil {
		return err
	}
	if err := d.refuseBusyModuleTargets(ctx, dep.Module); err != nil {
		return err
	}
	name := d.moduleRuntimeName(dep.Module)
	alias := ModuleContainerName(dep.Module)
	port := strconv.Itoa(dep.Port) + "/tcp"
	labels := map[string]string{
		"togavsu.role":           "module",
		"togavsu.module":         dep.Module,
		"togavsu.module.version": dep.Version,
		moduleProjectLabel:       d.project(),
		moduleDeploymentLabel:    deploymentFingerprint(dep.Secrets),
	}
	host := map[string]any{
		"NetworkMode":   d.ModuleNetwork,
		"CapDrop":       []string{"ALL"},
		"SecurityOpt":   []string{"no-new-privileges:true"},
		"RestartPolicy": map[string]any{"Name": "unless-stopped"},
	}
	if dep.DataDir != "" {
		vol, err := d.ensureModuleVolume(ctx, dep.Module)
		if err != nil {
			return err
		}
		host["Binds"] = []string{vol + ":" + dep.DataDir}
		labels["togavsu.module.data_dir"] = dep.DataDir
	}
	body := map[string]any{
		"Image":        ref,
		"User":         ModuleUser,
		"Labels":       labels,
		"ExposedPorts": map[string]any{port: map[string]any{}},
		"HostConfig":   host,
		"NetworkingConfig": map[string]any{
			"EndpointsConfig": map[string]any{
				d.ModuleNetwork: map[string]any{"Aliases": []string{alias}},
			},
		},
	}

	if dep.Egress == "proxy" {
		body["Env"] = []string{"HTTPS_PROXY=http://core:" + moduleproxy.Port, "HTTP_PROXY=http://core:" + moduleproxy.Port, "NO_PROXY=core,postgres,localhost,127.0.0.1", "https_proxy=http://core:" + moduleproxy.Port, "http_proxy=http://core:" + moduleproxy.Port, "no_proxy=core,postgres,localhost,127.0.0.1"}
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/create?name="+url.QueryEscape(name), body, &created); err != nil {
		return fmt.Errorf("create module container: %w", err)
	}
	archive, err := moduleSecretsTar(dep.Secrets, dep.DataDir, time.Now())
	if err != nil {
		return errors.Join(err, d.Remove(ctx, created.ID))
	}
	if err := d.putArchive(ctx, created.ID, "/", archive); err != nil {
		return errors.Join(fmt.Errorf("write module secrets: %w", err), d.Remove(ctx, created.ID))
	}
	return nil
}

// RemoveModule force-removes every container this installation owns for the module.
// A module with no container is already removed. An unrelated container is never
// stopped or removed, even when it holds a legacy name.
func (d *DockerRuntime) RemoveModule(ctx context.Context, name string) error {
	if err := safeModule(name); err != nil {
		return err
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + name}}, false)
	if err != nil {
		return err
	}
	for _, c := range found {
		d.SaveLogs(ctx, c.ID, c.Name)
		if err := d.Remove(ctx, c.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// ensureImage uses a local copy of the pinned image when the engine has one (an
// air-gapped load) and pulls it otherwise.
func (d *DockerRuntime) ensureImage(ctx context.Context, ref string, login *domain.RegistryLogin) error {
	err := d.call(ctx, http.MethodGet, dockerAPI+"/images/"+ref+"/json", nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if login != nil && !login.For(ref) {
		login = nil
	}
	err = d.pull(ctx, ref, login)
	if errors.Is(err, errPullRefused) {
		// The registry's own words stay out of the answer: they can repeat the login.
		return fmt.Errorf("%w from %s", ErrModuleImage, domain.ImageRegistryHost(ref))
	}
	return err
}

func (d *DockerRuntime) putArchive(ctx context.Context, id, path string, archive []byte) error {
	ctx, cancel := boundDocker(ctx, dockerWaitLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, d.base()+dockerAPI+"/containers/"+id+"/archive?path="+url.QueryEscape(path), bytes.NewReader(archive))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	res, err := dockerHTTPClient(d.Client).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("docker archive %s", res.Status)
	}
	return nil
}

// RecoverPreparedModule reverses an interrupted uninstall only for the same
// deployment, without clearing a restore hold or settling a volume swap.
func (d *DockerRuntime) RecoverPreparedModule(ctx context.Context, dep ModuleDeployment) error {
	if err := dep.Validate(dep.Module); err != nil {
		return err
	}
	held, err := d.HeldModules(ctx)
	if err != nil {
		return err
	}
	if held[dep.Module] {
		return fmt.Errorf("%w: module %s is held after a restore", ErrBusy, dep.Module)
	}
	states, err := d.recordedStates(ctx, dep.Module)
	if err != nil {
		return err
	}
	if len(states) != 0 {
		return fmt.Errorf("%w: unsettled module volume", ErrBusy)
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + dep.Module}}, false)
	if err != nil {
		return err
	}
	if len(found) != 1 {
		return fmt.Errorf("%w: expected one existing deployment of %s", ErrBusy, dep.Module)
	}
	c := found[0]
	if !d.moduleContainerNameOK(c.Name, dep.Module) || c.Image != ModuleImageRef(dep.Image, dep.Digest) ||
		c.Labels["togavsu.role"] != "module" ||
		c.Labels["togavsu.module.version"] != dep.Version ||
		c.Labels["togavsu.module.data_dir"] != dep.DataDir {
		return fmt.Errorf("%w: existing module deployment differs from the recorded deployment", ErrBusy)
	}
	if fingerprint, present := c.Labels[moduleDeploymentLabel]; present {
		if fingerprint != deploymentFingerprint(dep.Secrets) {
			return fmt.Errorf("%w: existing module deployment differs from the recorded deployment", ErrBusy)
		}
	} else if dep.DataDir != "" || !d.matchesLegacyModuleSecrets(ctx, c.ID, dep.Secrets) {
		return fmt.Errorf("%w: cannot verify the legacy module deployment", ErrBusy)
	}
	return d.Start(ctx, c.ID)
}

// Legacy database-only deployments have no fingerprint label. Verify the
// installed credentials directly before restarting the existing container.
func (d *DockerRuntime) matchesLegacyModuleSecrets(ctx context.Context, id string, secrets map[string]string) bool {
	if len(secrets) == 0 {
		return false
	}
	ctx, cancel := boundDocker(ctx, dockerWaitLimit)
	defer cancel()
	for name, want := range secrets {
		if !d.matchesLegacyModuleSecret(ctx, id, name, want) {
			return false
		}
	}
	return true
}

func (d *DockerRuntime) matchesLegacyModuleSecret(ctx context.Context, id, name, want string) bool {
	archive, err := d.openContainerArchive(ctx, id, ModuleSecretsDir+"/"+name)
	if err != nil {
		return false
	}
	defer archive.Close()
	tr := tar.NewReader(io.LimitReader(archive, maxModuleSecretLen+8<<10))
	h, err := tr.Next()
	if err != nil || h.Name != name || h.Typeflag != tar.TypeReg || h.Size != int64(len(want)) {
		return false
	}
	raw, err := io.ReadAll(tr)
	return err == nil && string(raw) == want
}
