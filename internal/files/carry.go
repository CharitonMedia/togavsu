package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Carry-over objects.
//
// After a restore the supervisor can write back file versions and renditions staff
// saved after the backup point (supervisor carry-over). Their rows are not in the
// restored database yet, so RestoreBytes, which reads each object from that database,
// can't check or write their bytes. The supervisor names each one here instead, with
// the row's storage, size and SHA-256 and the location row it writes with it, and asks
// whether the bytes are in storage and read back whole. When they aren't, it hands the
// bytes from a backup that holds them, and they are written where the row will point,
// with that location's encryption, before the row is written.

// CarryObject is a version or rendition row the supervisor is about to write back.
type CarryObject struct {
	ObjectID domain.ID `json:"object_id"`
	// Kind is version or rendition.
	Kind      string    `json:"kind"`
	BackendID domain.ID `json:"storage_backend_id"`
	Key       string    `json:"storage_key"`
	Size      int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"`
	// Location is the file_object_locations row written with the object, if any.
	// Without one, the live row for the object is used, or the object row's storage.
	Location *CarryLocation `json:"location,omitempty"`
}

// CarryLocation is a saved file_object_locations row.
type CarryLocation struct {
	BackendID domain.ID `json:"storage_backend_id"`
	Key       string    `json:"storage_key"`
	Sealed    bool      `json:"sealed"`
}

// The states CheckCarryObjects reports.
const (
	// CarryObjectOK: the bytes are there (and, on a full check, read back whole).
	CarryObjectOK = "ok"
	// CarryObjectMissing: the storage has nothing under the key.
	CarryObjectMissing = "missing"
	// CarryObjectDamaged: the bytes there have another size or SHA-256, or fail to open.
	CarryObjectDamaged = "damaged"
	// CarryObjectNoStorage: the storage the object names is not on this database.
	CarryObjectNoStorage = "no_storage"
	// CarryObjectUnreadable: the storage could not be asked (it is down or refused).
	CarryObjectUnreadable = "unreadable"
)

// CarryObjectState is the answer for one object.
type CarryObjectState struct {
	ObjectID domain.ID `json:"object_id"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
}

var carrySHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (o CarryObject) valid() error {
	switch {
	case o.ObjectID.IsZero():
		return domain.Invalid("object_id", "an object id is required")
	case o.Kind != "version" && o.Kind != "rendition":
		return domain.Invalid("kind", "kind is version or rendition")
	case o.BackendID.IsZero() || o.Key == "":
		return domain.Invalid("storage_key", "the object's storage and key are required")
	case o.Size < zero || !carrySHA.MatchString(o.SHA256):
		return domain.Invalid("sha256", "the object's size and SHA-256 are required")
	case o.Location != nil && (o.Location.BackendID.IsZero() || o.Location.Key == ""):
		return domain.Invalid("location", "a location names its storage and key")
	}
	return nil
}

// carryLocation is where a carried object's bytes are read and written: the location
// row written with it, else the live one, else the object row's storage.
func (s *Service) carryLocation(ctx context.Context, o CarryObject) (location, error) {
	if o.Location != nil {
		return location{Backend: o.Location.BackendID, Key: o.Location.Key, Sealed: o.Location.Sealed, known: true}, nil
	}
	return s.st.location(ctx, o.ObjectID, location{Backend: o.BackendID, Key: o.Key})
}

// CheckCarryObjects reports, for each object, whether its bytes are in storage. A quick
// check reads the stored size (a sealed object's opened size); a full check reads the
// whole object and checks its SHA-256 through the location's encryption.
func (s *Service) CheckCarryObjects(ctx context.Context, p domain.Principal, objs []CarryObject, full bool) ([]CarryObjectState, error) {
	if err := admin(p); err != nil {
		return nil, err
	}
	for _, o := range objs {
		if err := o.valid(); err != nil {
			return nil, err
		}
	}
	out := make([]CarryObjectState, len(objs))
	for i, o := range objs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[i] = CarryObjectState{ObjectID: o.ObjectID, State: CarryObjectOK}
		if err := s.checkCarryObject(ctx, o, full); err != nil {
			out[i].State, out[i].Error = carryObjectState(err), err.Error()
		}
	}
	return out, nil
}

func (s *Service) checkCarryObject(ctx context.Context, o CarryObject, full bool) error {
	loc, err := s.carryLocation(ctx, o)
	if err != nil {
		return err
	}
	if err := storage.CheckKey(loc.Key); err != nil {
		return fmt.Errorf("%w: %v", storage.ErrIntegrity, err)
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return err
	}
	if full {
		return storage.Check(ctx, b, loc.Key, o.Size, o.SHA256)
	}
	info, err := b.Stat(ctx, loc.Key)
	if err != nil {
		return err
	}
	if info.Size != o.Size {
		return fmt.Errorf("%w: %d bytes stored, the record says %d", storage.ErrIntegrity, info.Size, o.Size)
	}
	return nil
}

func carryObjectState(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return CarryObjectMissing
	case errors.Is(err, storage.ErrIntegrity):
		return CarryObjectDamaged
	case errors.Is(err, repository.ErrNotFound):
		return CarryObjectNoStorage
	}
	return CarryObjectUnreadable
}

// PutCarryObject writes the bytes of a carried object where its row will point, with
// that location's encryption, and checks them there. It is refused for an object this
// database already lists (a restore's file import writes those), and for a key another
// object's row or location names, so it never replaces anyone else's bytes. Bytes that
// already read back whole are left alone; a missing or damaged copy is replaced. r must
// hold exactly the object's bytes: a stream of another size or SHA-256 is refused and
// what it wrote is removed.
func (s *Service) PutCarryObject(ctx context.Context, p domain.Principal, o CarryObject, r io.Reader) error {
	if err := admin(p); err != nil {
		return err
	}
	if err := o.valid(); err != nil {
		return err
	}
	if _, err := s.knownObject(ctx, o.ObjectID); err == nil {
		return domain.Conflict("this database already lists object " + string(o.ObjectID))
	}
	loc, err := s.carryLocation(ctx, o)
	if err != nil {
		return err
	}
	if err := storage.CheckKey(loc.Key); err != nil {
		return domain.Invalid("storage_key", err.Error())
	}
	if taken, err := s.st.keyTaken(ctx, loc.Backend, loc.Key, o.ObjectID); err != nil {
		return err
	} else if taken {
		return domain.Conflict("another stored file uses key " + loc.Key + " on that storage")
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return err
	}
	switch err := storage.Check(ctx, b, loc.Key, o.Size, o.SHA256); {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrIntegrity), errors.Is(err, storage.ErrNotFound):
	default:
		return fmt.Errorf("files: read the stored copy of %s: %w", o.ObjectID, err)
	}
	if raw, _, err := s.adapter(ctx, loc.Backend); err == nil {
		_ = raw.Delete(ctx, loc.Key)
	}
	h := storage.NewHashingReader(io.LimitReader(r, o.Size))
	if err := b.Put(ctx, loc.Key, h, o.Size); err != nil {
		s.dropObject(ctx, loc)
		return fmt.Errorf("files: put back %s: %w", o.ObjectID, err)
	}
	if h.N != o.Size || h.Sum() != o.SHA256 || longerThan(r) {
		s.dropObject(ctx, loc)
		return fmt.Errorf("files: put back %s: the bytes sent are not the object's: %w", o.ObjectID, storage.ErrIntegrity)
	}
	if err := storage.Check(ctx, b, loc.Key, o.Size, o.SHA256); err != nil {
		s.dropObject(ctx, loc)
		return fmt.Errorf("files: put back %s: %w", o.ObjectID, err)
	}
	return nil
}

// keyTaken reports whether a version, rendition or location row other than object's
// names key on backend.
func (s *store) keyTaken(ctx context.Context, backend domain.ID, key string, object domain.ID) (bool, error) {
	var n int64
	err := s.row(ctx, `SELECT
  (SELECT COUNT(*) FROM file_versions WHERE storage_backend_id = ? AND storage_key = ? AND id <> ?) +
  (SELECT COUNT(*) FROM file_renditions WHERE storage_backend_id = ? AND storage_key = ? AND id <> ?) +
  (SELECT COUNT(*) FROM file_object_locations WHERE storage_backend_id = ? AND storage_key = ? AND object_id <> ?)`,
		backend, key, object, backend, key, object, backend, key, object).Scan(&n)
	return n > zero, err
}
