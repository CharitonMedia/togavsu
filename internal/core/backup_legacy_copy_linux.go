//go:build linux

package core

import (
	"os"
	"syscall"
)

// fileIdentity is the device, inode and change time an open file's own Stat
// reports. Writing to a file, or changing its mode or name, moves its change time.
func fileIdentity(st os.FileInfo) (dev, ino uint64, changed int64) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	return uint64(sys.Dev), sys.Ino, sys.Ctim.Nano()
}
