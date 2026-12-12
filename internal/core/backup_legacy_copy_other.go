//go:build !linux

package core

import "os"

// fileIdentity has nothing beyond size and time to add on this system, so a
// kept copy is named by its path, size and modification time.
func fileIdentity(os.FileInfo) (dev, ino uint64, changed int64) { return }
