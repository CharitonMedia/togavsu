package supervisor

import (
	"context"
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
	moduleRuntimeInfix    = "-mod-"
)

// project is this installation's Compose project. Container names, labels and
// cleanup stay inside it so two stacks on one engine never share a module.
func (d *DockerRuntime) project() string {
	if p := strings.TrimSpace(d.Project); safeProject(p) {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("TOGAVSU_PROJECT")); safeProject(p) {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("COMPOSE_PROJECT_NAME")); safeProject(p) {
		return p
	}
	if n := strings.TrimSpace(d.ModuleNetwork); strings.HasSuffix(n, "_modules") {
		if p := strings.TrimSuffix(n, "_modules"); safeProject(p) {
			return p
		}
	}
	if n := strings.TrimSpace(d.Network); strings.HasSuffix(n, "_default") {
		if p := strings.TrimSuffix(n, "_default"); safeProject(p) {
			return p
		}
	}
	if prefix := d.moduleVolumePrefix(); strings.HasSuffix(prefix, "_mod_") {
		if p := strings.TrimSuffix(prefix, "_mod_"); safeProject(p) {
			return p
		}
	}
	return defaultInstallProject
}

func safeProject(name string) bool {
	if name == "" || len(name) > 63 {
		return false
	}
	for i, c := range name {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || (c == '-' && i > 0)
		if !ok {
			return false
		}
	}
	return true
}

// moduleRuntimeName is the Docker container name of a module on this installation.
// The default project keeps the historical togavsu-mod-{id} name.
func (d *DockerRuntime) moduleRuntimeName(module string) string {
	return d.project() + moduleRuntimeInfix + module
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

// ownsListedModule reports a container the network-scoped list already returned.
// A project label from another installation is never ours. Legacy containers on
// this installation's networks with no project label stay manageable.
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
	if d.onInstallNetwork(inspected) {
		return inspected.Labels["togavsu.module"] == module || inspected.Labels["togavsu.module"] == ""
	}
	return d.mountsModuleVolume(inspected, module)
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
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
}

func (m moduleInspect) info() ContainerInfo {
	name := strings.TrimPrefix(m.Name, "/")
	state := m.State.Status
	image := m.Image
	if image == "" {
		image = m.Config.Image
	}
	labels := m.Labels
	if labels == nil {
		labels = m.Config.Labels
	}
	return ContainerInfo{ID: m.ID, Name: name, Image: image, Labels: labels, State: state, Running: m.State.Running || state == "running"}
}

func (d *DockerRuntime) inspectModuleContainer(ctx context.Context, idOrName string) (moduleInspect, error) {
	var inspected moduleInspect
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+url.PathEscape(idOrName)+"/json", nil, &inspected); err != nil {
		return moduleInspect{}, err
	}
	if inspected.Labels == nil {
		inspected.Labels = inspected.Config.Labels
	}
	if inspected.Image == "" {
		inspected.Image = inspected.Config.Image
	}
	if inspected.ID == "" {
		inspected.ID = idOrName
	}
	return inspected, nil
}
