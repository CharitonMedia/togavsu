package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const (
	defaultInstallProject = "togavsu"
	moduleProjectLabel    = "togavsu.project"
	moduleManagedLabel    = "togavsu.managed"
	moduleRuntimeInfix    = "-mod-"
	maxCanonicalProject   = 64
	maxDockerName         = 255
	maxModuleName         = 63
	projectHashSuffixLen  = 8
	modulePairHashLen     = 12
)

// project is this installation's Compose project. Container names, labels and
// cleanup stay inside it so two stacks on one engine never share a module.
func (d *DockerRuntime) project() string {
	if p := strings.TrimSpace(d.Project); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("TOGAVSU_PROJECT")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("COMPOSE_PROJECT_NAME")); p != "" {
		return p
	}
	if p := projectFromResourceName(d.ModuleNetwork, "_modules"); p != "" {
		return p
	}
	if p := projectFromResourceName(d.Network, "_default"); p != "" {
		return p
	}
	if p := projectFromResourceName(d.explicitModuleVolumePrefix(), "_mod_"); p != "" {
		return p
	}
	return defaultInstallProject
}

func projectFromResourceName(name, suffix string) string {
	n := strings.TrimSpace(name)
	if n == "" || !strings.HasSuffix(n, suffix) {
		return ""
	}
	return strings.TrimSuffix(n, suffix)
}

func canonicalInstallProject(name string) bool {
	if name == "" || len(name) > maxCanonicalProject {
		return false
	}
	for i, c := range name {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if i == 0 {
			if !alnum {
				return false
			}
			continue
		}
		if !alnum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// dockerProjectPrefix is the container-name prefix for a raw Compose project.
// Canonical names, including 64-character names, stay intact unless they contain
// the -mod- separator. Any sanitization, truncation, leading non-alphanumeric,
// or embedded -mod- adds a hash of the raw name so two distinct projects never
// share a prefix and every Docker container name starts with [a-zA-Z0-9].
// The default project stays togavsu.
func dockerProjectPrefix(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" || name == defaultInstallProject {
		return defaultInstallProject
	}
	if canonicalInstallProject(name) && !strings.Contains(name, moduleRuntimeInfix) {
		return name
	}
	return hashedProjectPrefix(name)
}

func hashedProjectPrefix(raw string) string {
	var b strings.Builder
	for i, c := range raw {
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_':
			b.WriteRune(c)
		case c == '-' && i > 0:
			b.WriteByte('-')
		default:
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-_.")
	if base == "" || !dockerNameStart(base[0]) {
		base = "p" + strings.TrimLeft(base, "-_.")
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := hex.EncodeToString(sum[:projectHashSuffixLen/2])
	maxPrefix := maxDockerName - len(moduleRuntimeInfix) - maxModuleName - 1 - modulePairHashLen
	prefix := base + "-" + suffix
	if len(prefix) <= maxPrefix {
		return prefix
	}
	keep := maxPrefix - 1 - len(suffix)
	if keep < 1 {
		keep = 1
	}
	if keep > len(base) {
		keep = len(base)
	}
	trimmed := strings.TrimRight(base[:keep], "-_.")
	if trimmed == "" || !dockerNameStart(trimmed[0]) {
		trimmed = "p"
	}
	return trimmed + "-" + suffix
}

func dockerNameStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// moduleRuntimeName is the Docker container name of a module on this installation.
// The default project keeps the historical togavsu-mod-{id} name. Every other
// (project, module) pair gets a hyphen-free prefix plus a hash of the raw pair
// so two distinct pairs never share a name and no non-default name can equal
// togavsu-mod-{module}.
func (d *DockerRuntime) moduleRuntimeName(module string) string {
	return moduleContainerName(d.project(), module)
}

func moduleContainerName(project, module string) string {
	project = strings.TrimSpace(project)
	if project == "" || project == defaultInstallProject {
		return defaultInstallProject + moduleRuntimeInfix + module
	}
	prefix := strings.ReplaceAll(dockerProjectPrefix(project), "-", "_")
	if prefix == "" || prefix == defaultInstallProject || !dockerNameStart(prefix[0]) {
		sum := sha256.Sum256([]byte(project))
		prefix = "p" + hex.EncodeToString(sum[:4])
	}
	sum := sha256.Sum256([]byte(project + "\x00" + module))
	suffix := hex.EncodeToString(sum[:modulePairHashLen/2])
	name := prefix + moduleRuntimeInfix + module + "-" + suffix
	if len(name) <= maxDockerName {
		return name
	}
	budget := maxDockerName - len(moduleRuntimeInfix) - 1 - len(suffix)
	if budget < 2 {
		budget = 2
	}
	keepPrefix := len(prefix)
	if keepPrefix > budget-1 {
		keepPrefix = budget - 1
	}
	if keepPrefix < 1 {
		keepPrefix = 1
	}
	trimmedPrefix := strings.TrimRight(prefix[:keepPrefix], "-_.")
	if trimmedPrefix == "" || !dockerNameStart(trimmedPrefix[0]) {
		trimmedPrefix = "p"
	}
	remain := budget - len(trimmedPrefix)
	trimmedModule := module
	if remain < len(trimmedModule) {
		if remain < 1 {
			remain = 1
		}
		if remain > len(module) {
			remain = len(module)
		}
		trimmedModule = module[:remain]
	}
	return trimmedPrefix + moduleRuntimeInfix + trimmedModule + "-" + suffix
}

func moduleFilterName(filters map[string][]string) string {
	for _, label := range filters["label"] {
		if name, ok := strings.CutPrefix(label, "togavsu.module="); ok {
			return name
		}
	}
	return ""
}

func (d *DockerRuntime) filterOwnedModules(found []ContainerInfo, module string) []ContainerInfo {
	out := found[:0]
	for _, c := range found {
		if d.ownsListedModule(c, module) {
			out = append(out, c)
		}
	}
	return out
}

func togavsuLabeledModule(labels map[string]string, module string) bool {
	if labels == nil {
		return false
	}
	if role := labels["togavsu.role"]; role != "" && role != "module" {
		return false
	}
	got := labels["togavsu.module"]
	if module != "" && got != "" && got != module {
		return false
	}
	if module != "" && got == module {
		return true
	}
	return labels[moduleManagedLabel] == "true" && (got == "" || got == module)
}

// ownsListedModule reports a container the network-scoped list already returned.
// A project label from another installation is never ours. The engine list is
// already filtered by togavsu.module, so unlabeled name inspection is checked
// separately in ownsInspectedModule.
func (d *DockerRuntime) ownsListedModule(c ContainerInfo, module string) bool {
	if role := c.Labels["togavsu.role"]; role != "" && role != "module" {
		return false
	}
	if got := c.Labels["togavsu.module"]; module != "" && got != "" && got != module {
		return false
	}
	if p := c.Labels[moduleProjectLabel]; p != "" && p != d.project() {
		return false
	}
	return true
}

func (d *DockerRuntime) ownsInspectedModule(inspected moduleInspect, module string) bool {
	if !d.ownsListedModule(ContainerInfo{Name: strings.TrimPrefix(inspected.Name, "/"), Labels: inspected.Labels}, module) {
		return false
	}
	if p := inspected.Labels[moduleProjectLabel]; p != "" {
		return p == d.project()
	}
	if !togavsuLabeledModule(inspected.Labels, module) {
		return false
	}
	if d.onInstallNetwork(inspected) {
		return true
	}
	// A container attached to another installation's network is never ours,
	// even when a mount or volume name happens to match.
	if d.attachedOffInstallNetwork(inspected) {
		return false
	}
	return d.mountsModuleVolume(inspected, module)
}

func (d *DockerRuntime) attachedOffInstallNetwork(inspected moduleInspect) bool {
	if len(inspected.NetworkSettings.Networks) == 0 {
		return false
	}
	return !d.onInstallNetwork(inspected)
}

func (d *DockerRuntime) onInstallNetwork(inspected moduleInspect) bool {
	for _, network := range []string{strings.TrimSpace(d.ModuleNetwork), strings.TrimSpace(d.Network)} {
		if network == "" {
			continue
		}
		if _, ok := inspected.NetworkSettings.Networks[network]; ok {
			return true
		}
	}
	return false
}

func (d *DockerRuntime) mountsModuleVolume(inspected moduleInspect, module string) bool {
	want := d.ModuleVolumeName(module)
	for _, m := range inspected.Mounts {
		if m.Name == want || m.Source == want {
			return true
		}
	}
	return false
}

func (d *DockerRuntime) namedModuleContainers(ctx context.Context, module string, found []ContainerInfo) ([]ContainerInfo, error) {
	seen := map[string]bool{}
	for _, c := range found {
		seen[c.ID] = true
	}
	var extra []ContainerInfo
	for _, name := range []string{d.moduleRuntimeName(module), ModuleContainerName(module)} {
		inspected, err := d.inspectModuleContainer(ctx, name)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if seen[inspected.ID] || !d.ownsInspectedModule(inspected, module) {
			continue
		}
		seen[inspected.ID] = true
		extra = append(extra, inspected.info())
	}
	return extra, nil
}

func (d *DockerRuntime) refuseBusyModuleTargets(ctx context.Context, module string) error {
	if err := d.refuseForeignModuleName(ctx, module); err != nil {
		return err
	}
	return d.refuseUnownedLegacyName(ctx, module)
}

func (d *DockerRuntime) refuseForeignModuleName(ctx context.Context, module string) error {
	name := d.moduleRuntimeName(module)
	inspected, err := d.inspectModuleContainer(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.ownsInspectedModule(inspected, module) {
		return nil
	}
	return fmt.Errorf("%w: container name %s is in use by another container", ErrBusy, name)
}

func (d *DockerRuntime) refuseUnownedLegacyName(ctx context.Context, module string) error {
	name := ModuleContainerName(module)
	if name == d.moduleRuntimeName(module) {
		return nil
	}
	inspected, err := d.inspectModuleContainer(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.ownsInspectedModule(inspected, module) {
		return nil
	}
	if d.attachedOffInstallNetwork(inspected) {
		return nil
	}
	if d.onInstallNetwork(inspected) || d.mountsModuleVolume(inspected, module) {
		return fmt.Errorf("%w: container name %s is in use by another container", ErrBusy, name)
	}
	return nil
}

func (d *DockerRuntime) moduleContainerNameOK(got, module string) bool {
	return got == d.moduleRuntimeName(module) || got == ModuleContainerName(module)
}

func (d *DockerRuntime) ourHelper(h ContainerInfo) bool {
	if p := h.Labels[moduleProjectLabel]; p != "" && p != d.project() {
		return false
	}
	return true
}

type moduleInspect struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Image  string            `json:"Image"`
	Labels map[string]string `json:"-"`
	State  struct {
		Status  string `json:"Status"`
		Running bool   `json:"Running"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	NetworkSettings struct {
		Networks map[string]struct {
			Aliases  []string `json:"Aliases"`
			DNSNames []string `json:"DNSNames"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
}

func inspectImageRef(inspected moduleInspect) string {
	if inspected.Config.Image != "" {
		return inspected.Config.Image
	}
	return inspected.Image
}

func (m moduleInspect) info() ContainerInfo {
	name := strings.TrimPrefix(m.Name, "/")
	state := m.State.Status
	labels := m.Labels
	if labels == nil {
		labels = m.Config.Labels
	}
	return ContainerInfo{ID: m.ID, Name: name, Image: inspectImageRef(m), Labels: labels, State: state, Running: m.State.Running || state == "running"}
}

func (d *DockerRuntime) inspectModuleContainer(ctx context.Context, idOrName string) (moduleInspect, error) {
	var inspected moduleInspect
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+url.PathEscape(idOrName)+"/json", nil, &inspected); err != nil {
		return moduleInspect{}, err
	}
	if inspected.Labels == nil {
		inspected.Labels = inspected.Config.Labels
	}
	inspected.Image = inspectImageRef(inspected)
	if inspected.ID == "" {
		inspected.ID = idOrName
	}
	return inspected, nil
}
