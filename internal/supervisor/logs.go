package supervisor

import (
	"os"
	"path/filepath"
	"time"
)

// PruneLogFiles removes supervisor log files older than retention, the
// backups.log_retention_days setting (default 400 days), the logs saved from
// removed containers included. A retention of zero or less removes nothing.
// Docker's own log retention is a separate host setting and is not shortened here.
func PruneLogFiles(dir string, now time.Time, retention time.Duration) (int, error) {
	if retention <= 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-retention)
	n := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			return n, err
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(filepath.Join(dir, ent.Name())); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}
