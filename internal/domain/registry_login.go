package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// DockerHubHost is the registry of an image that names no host.
const DockerHubHost = "docker.io"

var registryHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*(:([1-9][0-9]*))?$`)

// RegistryLogin signs in to the one private registry a firm keeps its modules in. The
// core hands it to the supervisor beside a deployment; it is never one of the module's
// secrets. Printing it shows only the host.
type RegistryLogin struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Format keeps the login out of every printed form.
func (l RegistryLogin) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprint(f, "registry login for "+l.Host)
}

// For reports whether image is on the login's registry.
func (l RegistryLogin) For(image string) bool {
	return registryHost(l.Host) == ImageRegistryHost(image)
}

// ImageRegistryHost is the lower-case registry host (with any port) Docker pulls image
// from. As Docker reads it, the part before the first slash is a host only when it has a
// dot, a colon or a capital letter or is localhost; anything else is on docker.io.
func ImageRegistryHost(image string) string {
	first, _, ok := strings.Cut(image, "/")
	if !ok || (!strings.ContainsAny(first, ".:") && first != "localhost" && first == strings.ToLower(first)) {
		return DockerHubHost
	}
	return registryHost(first)
}

// registryHost folds case and Docker Hub's older name.
func registryHost(host string) string {
	host = strings.ToLower(host)
	if host == "index."+DockerHubHost {
		return DockerHubHost
	}
	return host
}

// ValidRegistryHost reports whether s is a registry host an image can name: a host and
// an optional port, with no scheme, path or login.
func ValidRegistryHost(s string) bool {
	m := registryHostRe.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	if port := m[len(m)-1]; port != "" {
		_, err := strconv.ParseUint(port, 10, 16) // a port is a 16-bit number
		return err == nil
	}
	return strings.Contains(s, ".") || strings.EqualFold(s, "localhost")
}
