package domain

import (
	"path"
	"strings"
)

// ValidModuleDataDir reports whether p may be a module's data folder
// (manifest container.data_dir): an absolute, clean path of plain characters,
// at most ModuleDataDirMaxLen long, outside the system folders a container needs to run and
// outside /togavsu-data, where the supervisor mounts the folder to copy it.
func ValidModuleDataDir(p string) bool {
	if p == "/" || len(p) > ModuleDataDirMaxLen || !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	for _, c := range p {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	top, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	switch top {
	case "proc", "sys", "dev", "run", "etc", "bin", "sbin", "lib", "lib32", "lib64", "libx32", "usr", "boot", "togavsu-data":
		return false
	}
	return p != "/var/run" && !strings.HasPrefix(p, "/var/run/")
}
