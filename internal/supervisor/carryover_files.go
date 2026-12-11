package supervisor

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
)

// File bytes and carry-over.
//
// A file version or rendition row points to bytes on a storage backend: its
// storage_backend_id and storage_key (the object's id), or the file_object_locations row
// that repoints it and records whether those bytes are sealed. A sealed object is
// AES-GCM under a key the core derives from the field key it runs with
// (internal/storage Sealed, internal/files Service.blobKey).
//
// The safety backup a restore takes skips the file export (Store.Create: the core is
// stopped then), so it holds no file contents. Nothing removes the bytes of an object the
// restored database doesn't list either: a restore writes only the objects the archive
// holds, each under its id, and the core has no sweep of unlisted objects. So the bytes
// of a version saved after the backup are normally still where staff saved them, sealed
// under the field key the core used before the restore. That is the key the safety
// backup carries in its manifest.
//
// This file checks the key. When the field key the core uses now is the safety backup's,
// the bytes open as they did before the restore. When it isn't (the restore adopted an
// archive's key from another computer), or either key can't be read, an object whose
// bytes may be sealed is refused: written back, it would point the core at contents it
// couldn't open, and the job would still report it as brought back.
//
// Whether the bytes are there at all, with the size and SHA-256 the row records, is asked
// of the running core, and missing bytes are put back from a backup that holds them
// before the rows are written (carryover_bytes.go).

// carryFileObjects are the tables whose rows point to stored bytes, with the column
// that holds the object id.
var carryFileObjects = map[string]string{
	"core.file_versions":         "id",
	"core.file_renditions":       "id",
	"core.file_object_locations": "object_id",
}

const (
	carryBytesKeyChanged = "The file's contents on this server were sealed with a key Togavsu no longer uses since the restore, so written back the file couldn't be opened. Upload the file again."
	carryBytesUnchecked  = "Togavsu couldn't check that the file's contents on this server open with the key it uses now, so it won't write this back. Open the list again later, or upload the file again."
)

// carryFileBytes reports whether it writes a row that points to stored bytes.
func carryFileBytes(it CarryItem) bool {
	_, ok := carryFileObjects[it.Table]
	return ok && it.Op != CarryDeleted
}

// carryFilePlain reports whether it is a location row whose saved value says its bytes
// are not sealed, so no key is needed to open them.
func carryFilePlain(it CarryItem) bool {
	if it.Table != "core.file_object_locations" {
		return false
	}
	for i, c := range it.SavedColumns {
		if c == "sealed" && i < len(it.Saved) {
			return it.Saved[i] == "0"
		}
	}
	return false
}

// carryFilesCheck returns the check evaluate runs on each item: the reason an item
// pointing to stored bytes is refused, or "". liveKey returns the field key the running
// core uses. The safety backup's key sum is read once, and only for an item that needs
// it: from the set, or for a set saved before the sum was kept, from the safety backup.
func (c *Carryover) carryFilesCheck(ctx context.Context, set CarrySet, liveKey func() ([]byte, error)) func(CarryItem, *CarryMark) string {
	checked, same := false, false
	var cause error
	return func(it CarryItem, mark *CarryMark) string {
		if mark != nil && mark.State == CarryApplied {
			return ""
		}
		if !carryFileBytes(it) || carryFilePlain(it) || !c.checksFileBytes() {
			return ""
		}
		if !checked {
			checked = true
			same, cause = c.carrySameFieldKey(ctx, set, liveKey)
			if cause != nil {
				c.log().Warn("carry-over: file contents not checked", "carryover", set.ID, "safety_backup", set.SafetyID, "error", Scrub(cause.Error()))
			}
		}
		switch {
		case cause != nil:
			return carryBytesUnchecked
		case !same:
			return carryBytesKeyChanged
		}
		return ""
	}
}

// checksFileBytes reports whether the safety backup's key can be asked for. Without
// Backups no set is collected, so only a set saved by hand (a test) goes unchecked.
func (c *Carryover) checksFileBytes() bool {
	return c.SafetyFieldKey != nil || c.Backups != nil
}

// carrySameFieldKey reports whether the field key the core uses now is the one the
// safety backup carries. The safety backup's key sum comes from the set when it was kept
// there at collection (CarrySet.SafetyKeySum), and otherwise from the safety backup. A
// key missing on either side is an error: nothing can be checked against it.
func (c *Carryover) carrySameFieldKey(ctx context.Context, set CarrySet, liveKey func() ([]byte, error)) (bool, error) {
	now, err := liveKey()
	if err != nil {
		return false, err
	}
	if len(now) == 0 {
		return false, errors.New("this installation has no field key")
	}
	saved, err := c.setKeySum(ctx, set)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(now)
	return subtle.ConstantTimeCompare(sum[:], saved[:]) == 1, nil
}

// carryKeySum is the hex SHA-256 of a field key, as CarrySet.SafetyKeySum keeps it, or ""
// for no key.
func carryKeySum(key []byte) string {
	if len(key) == 0 {
		return ""
	}
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// setKeySum returns the SHA-256 of the field key the set's safety backup carries: the
// sum kept in the set when it has one, so the safety backup need not be read and may
// be gone, and for a set saved before the sum was kept, the sum read from the safety
// backup (safetyKeySum).
func (c *Carryover) setKeySum(ctx context.Context, set CarrySet) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	if set.SafetyKeySum == "" {
		return c.safetyKeySum(ctx, set.SafetyID)
	}
	raw, err := hex.DecodeString(set.SafetyKeySum)
	if err != nil || len(raw) != sha256.Size {
		return sum, errors.New("carry-over " + set.ID + " holds a damaged field key fingerprint")
	}
	copy(sum[:], raw)
	return sum, nil
}

// safetyKeySum returns the SHA-256 of the field key a safety backup carries. A backup
// never changes, so a sum once read is kept for the life of the process; only the sum
// is kept, never the key.
func (c *Carryover) safetyKeySum(ctx context.Context, safetyID string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	if v, ok := c.safetyKeys.Load(safetyID); ok {
		return v.([sha256.Size]byte), nil
	}
	key, err := c.readSafetyKey(ctx, safetyID)
	defer clear(key)
	if err != nil {
		return sum, err
	}
	if len(key) == 0 {
		return sum, errors.New("safety backup " + safetyID + " carries no field key")
	}
	sum = sha256.Sum256(key)
	c.safetyKeys.Store(safetyID, sum)
	return sum, nil
}

// readSafetyKey is SafetyFieldKey, or by default the key in the safety backup's
// manifest, opened with the backup passphrase. The default decrypts the archive, as
// Collect does; the safety backup holds no file export, so that is its dump.
func (c *Carryover) readSafetyKey(ctx context.Context, safetyID string) ([]byte, error) {
	if c.SafetyFieldKey != nil {
		key, err := c.SafetyFieldKey(ctx, safetyID)
		return append([]byte(nil), key...), err
	}
	if c.Backups == nil || c.Store == nil {
		return nil, errors.New("carry-over is not configured")
	}
	pass, err := c.Store.pass()
	if err != nil {
		return nil, err
	}
	var key []byte
	err = c.Backups.Restore(ctx, safetyID, pass, func(_ context.Context, p RestorePayload) error {
		key = append([]byte(nil), p.FieldKey...)
		return nil
	})
	return key, err
}
