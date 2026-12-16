package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
)

// Stored bytes of carried file versions and renditions.
//
// A version or rendition row points to an object in storage. Carry-over writes the row
// back, and the bytes must be there for the core to open it. A restore deletes no stored
// bytes, so the bytes of a version saved after the backup point are normally still where
// staff saved them. They can still be missing or damaged (the storage lost them, or
// someone emptied a folder), and the safety backup can't help: it is taken while the core
// is stopped, so it has no file export (Store.Create).
//
// So the supervisor asks the running core (CoreCarryObjectsPath) whether each object is
// in storage with the size and SHA-256 its row records:
//
//   - When the list is read, a quick check: the object is there with the right size.
//     A missing or damaged object is refused when nothing can put it back: no backup on
//     this computer carries a file export, or an earlier bring-back searched the
//     same exports with the same passphrase. Unreadable backups can be retried.
//   - When a bring-back starts, before the cores stop, a full check: the core reads
//     each object whole through its location's encryption and checks its SHA-256. A
//     missing or damaged object is looked for in the backups on this computer that carry
//     a file export, newest first; a copy whose manifest SHA-256 and size match is sent
//     to the core, which writes it where the row will point and checks it there. Only
//     when every object reads back whole are the rows written. Otherwise the job fails
//     with nothing written, and the list refuses the objects no backup holds.
//
// Nothing deletes an object that no row names, so bytes checked or put back before the
// cores stop are still there when the rows are written a moment later.

// CoreCarryObjectsPath is the core's internal route for carried objects. POST
// <path>/check answers whether each named object's bytes are in storage; PUT
// <path>/{object_id} writes one object's bytes where its row will point. Both take the
// supervisor token as a bearer.
const CoreCarryObjectsPath = "/internal/v1/carry-objects"

// carryObjectHeader is the header a PUT names its object in (core carryObjectHeader).
const carryObjectHeader = "X-Togavsu-Carry-Object"

// CarryObject is a carried version or rendition as the core checks it
// (files.CarryObject).
type CarryObject struct {
	ObjectID  string               `json:"object_id"`
	Kind      string               `json:"kind"`
	BackendID string               `json:"storage_backend_id"`
	Key       string               `json:"storage_key"`
	Size      int64                `json:"size_bytes"`
	SHA256    string               `json:"sha256"`
	Location  *CarryObjectLocation `json:"location,omitempty"`
}

// CarryObjectLocation is the location row a carried object comes back with.
type CarryObjectLocation struct {
	BackendID string `json:"storage_backend_id"`
	Key       string `json:"storage_key"`
	Sealed    bool   `json:"sealed"`
}

// CarryObjectState is the core's answer for one object (files.CarryObjectState).
type CarryObjectState struct {
	ObjectID string `json:"object_id"`
	State    string `json:"state"`
	Error    string `json:"error,omitempty"`
}

// The states the core answers.
const (
	carryObjectOK         = "ok"
	carryObjectMissing    = "missing"
	carryObjectDamaged    = "damaged"
	carryObjectNoStorage  = "no_storage"
	carryObjectUnreadable = "unreadable"
)

// CarryObjects checks and puts back the stored bytes of carried objects through the
// running core. CoreFiles is the one the supervisor uses.
type CarryObjects interface {
	CheckCarryObjects(ctx context.Context, objs []CarryObject, full bool) ([]CarryObjectState, error)
	PutCarryObject(ctx context.Context, o CarryObject, r io.Reader) error
}

const (
	carryBytesLost        = "This file's contents aren't in storage on this server, and no backup on this computer holds them, so written back the file couldn't be opened. Upload the file again."
	carryBytesNoStorage   = "The storage this file's contents are kept on isn't set up on this server since the restore. Bring that storage back first, then this file."
	carryBytesUnreachable = "Togavsu couldn't reach the storage to check that this file's contents are there, so it won't write this back yet. Open the list again later."
	carryBytesRecover     = "This file's contents aren't in storage on this server. Bringing it back first looks for them in the backups on this computer and puts them back; if none holds them, nothing is written."
	carryBytesBackupRetry = "This file's contents aren't in storage on this server, and Togavsu couldn't check the available backups. Try bringing the file back again when the backups are available."
)

// carryObjectOf is the object a version or rendition item writes, with the location row
// it comes back with (loc, when there is one), or false when the row doesn't say where
// its bytes are or what they must read as.
func carryObjectOf(it CarryItem, loc *CarryItem) (CarryObject, bool) {
	val := carryRowVal(it.SavedColumns, it.Saved)
	o := CarryObject{ObjectID: val("id"), Kind: carryObjectKind(it.Table), BackendID: val("storage_backend_id"),
		Key: val("storage_key"), SHA256: val("sha256")}
	if _, err := fmt.Sscan(val("size_bytes"), &o.Size); err != nil {
		return o, false
	}
	if loc != nil {
		lv := carryRowVal(loc.SavedColumns, loc.Saved)
		o.Location = &CarryObjectLocation{BackendID: lv("storage_backend_id"), Key: lv("storage_key"), Sealed: lv("sealed") != "0"}
	}
	return o, o.ObjectID != "" && o.Kind != "" && o.BackendID != "" && o.Key != "" && o.SHA256 != ""
}

// carryLocationOf finds among items the location row of a version or rendition.
func carryLocationOf(items []*CarryItem, it CarryItem) *CarryItem {
	for _, l := range items {
		if l.Table != carryLocationTable || l.History || l.Op == CarryDeleted || l.Saved == nil {
			continue
		}
		val := carryRowVal(l.SavedColumns, l.Saved)
		if val("object_id") == it.RecordID && val("object_kind") == carryObjectKind(it.Table) {
			return l
		}
	}
	return nil
}

// carryWritesObject reports whether it writes a version or rendition row.
func carryWritesObject(it CarryItem) bool {
	return carryObjectKind(it.Table) != "" && !it.History && it.Op != CarryDeleted && it.Saved != nil
}

// carryLostKey names an object no backup holds, for lostBytes.
func carryLostKey(o CarryObject) string {
	return fmt.Sprintf("%s/%s/%s/%d", o.Kind, o.ObjectID, o.SHA256, o.Size)
}

type carryExportFile struct {
	id, checksum string
	info         os.FileInfo
}

type carryExportScan struct {
	passHash [sha256.Size]byte
	archives []carryExportFile
}

// exportScan identifies the archive files a negative search result applies to.
// A missing file can come back even while its backup metadata stays the same.
func (c *Carryover) exportScan(exports []BackupMeta, pass string) *carryExportScan {
	scan := &carryExportScan{passHash: sha256.Sum256([]byte(pass))}
	for _, meta := range exports {
		path, err := c.Backups.contained(meta.ID, ".tgbk")
		if err != nil {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		scan.archives = append(scan.archives, carryExportFile{meta.ID, meta.SHA256, info})
	}
	return scan
}

func (s *carryExportScan) matches(other *carryExportScan) bool {
	return s != nil && other != nil && s.passHash == other.passHash && slices.EqualFunc(s.archives, other.archives, func(a, b carryExportFile) bool {
		return a.id == b.id && a.checksum == b.checksum && os.SameFile(a.info, b.info) &&
			a.info.Size() == b.info.Size() && a.info.Mode() == b.info.Mode() && a.info.ModTime().Equal(b.info.ModTime())
	})
}

// carryBytesCheck runs after evaluate has every status. It asks the core, quickly,
// whether the bytes of each version or rendition still to come back are in storage. Then
// a location row whose version or rendition can't come back is held with it
// (carryCompanionsFollow), so no location row comes back beside an object whose bytes
// failed the check.
func (c *Carryover) carryBytesCheck(ctx context.Context, setID string, evals []carryEval) {
	c.carryObjectsCheck(ctx, setID, evals)
	carryCompanionsFollow(evals)
}

// carryObjectsCheck is carryBytesCheck's question to the core.
func (c *Carryover) carryObjectsCheck(ctx context.Context, setID string, evals []carryEval) {
	if c.Objects == nil {
		return
	}
	comps := carryCompanions(evals)
	var open []*carryEval
	var objs []CarryObject
	for i := range evals {
		e := &evals[i]
		if !carryWritesObject(e.item) || e.status == CarryApplied || e.status == CarryLeftOut || (e.base != CarryPending && e.base != CarryConflict) {
			continue
		}
		var locs []*CarryItem
		for _, d := range comps[e] {
			locs = append(locs, &d.item)
		}
		o, ok := carryObjectOf(e.item, carryLocationOf(locs, e.item))
		if !ok {
			e.base, e.status, e.reason = CarryRefused, CarryRefused, carryBytesUnchecked
			continue
		}
		open = append(open, e)
		objs = append(objs, o)
	}
	if len(objs) == 0 {
		return
	}
	states, err := c.Objects.CheckCarryObjects(ctx, objs, false)
	if err == nil && len(states) != len(objs) {
		err = fmt.Errorf("the core answered for %d of %d files", len(states), len(objs))
	}
	if err != nil {
		c.log().Warn("carry-over: stored file contents not checked", "carryover", setID, "error", Scrub(err.Error()))
	}
	exports := -1
	var backupsErr error
	var scan *carryExportScan
	for j, e := range open {
		state := carryObjectUnreadable
		if err == nil {
			state = states[j].State
		}
		switch state {
		case carryObjectOK:
			continue
		case carryObjectMissing, carryObjectDamaged:
			if exports < 0 {
				list, listErr := c.fileExports()
				exports, backupsErr = len(list), listErr
				if backupsErr == nil && exports > 0 {
					pass, passErr := c.Store.pass()
					backupsErr = passErr
					if backupsErr == nil {
						scan = c.exportScan(list, pass)
					}
				}
			}
			key := carryLostKey(objs[j])
			lost, cached := c.lostBytes.Load(key)
			if cached && !scan.matches(lost.(*carryExportScan)) {
				c.lostBytes.CompareAndDelete(key, lost)
				cached = false
			}
			switch {
			case cached || (backupsErr == nil && exports == 0):
				e.base, e.status, e.reason = CarryRefused, CarryRefused, carryBytesLost
			case e.reason != "":
			case backupsErr != nil || scan == nil:
				e.reason = carryBytesBackupRetry
			default:
				e.reason = carryBytesRecover
			}
		case carryObjectNoStorage:
			e.base, e.status, e.reason = CarryRefused, CarryRefused, carryBytesNoStorage
		default:
			e.base, e.status, e.reason = CarryRefused, CarryRefused, carryBytesUnreachable
		}
	}
}

// carryBytesReady runs when a bring-back starts, before the cores stop. Every version or
// rendition the job writes must read back whole from storage, or be put back from a
// backup on this computer, or the job writes nothing.
func (c *Carryover) carryBytesReady(ctx context.Context, setID string, items []CarryItem, checked map[string]carryStorageCheck) error {
	if c.Objects == nil {
		return nil
	}
	ptrs := make([]*CarryItem, len(items))
	backendChanges := make(map[string]bool)
	for i := range items {
		it := &items[i]
		ptrs[i] = it
		if it.Table == "core.storage_backends" {
			// Carry-over upserts the saved row, including settings an admin
			// may have edited since the restore, even for a name-only change.
			columns, row := carryRowOf(*it)
			backendChanges[carryRowVal(columns, row)("id")] = true
		}
	}
	var objs []CarryObject
	var keys []string
	for _, it := range items {
		if !carryWritesObject(it) {
			continue
		}
		o, ok := carryObjectOf(it, carryLocationOf(ptrs, it))
		if !ok {
			return fmt.Errorf("the saved record %s doesn't say where its file contents are or what they must read as", it.Key)
		}
		// With no carried location, the core can use an existing live location
		// instead of the backend named by the object row.
		if len(backendChanges) > 0 && (o.Location == nil || backendChanges[""] || backendChanges[o.Location.BackendID]) {
			return fmt.Errorf("bring back the storage changes first, then bring back %s so Togavsu can check its contents at the effective destination", it.Key)
		}
		objs = append(objs, o)
		keys = append(keys, it.Key)
	}
	if len(objs) == 0 {
		return nil
	}
	versions, err := c.DB.StorageVersions(ctx, objs)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't read the files' storage configuration: %w", err)
	}
	if len(versions) != len(objs) {
		return fmt.Errorf("Togavsu couldn't read the storage configuration for all selected files")
	}
	for i, key := range keys {
		checked[key] = carryStorageCheck{object: objs[i], version: versions[i]}
	}
	states, err := c.Objects.CheckCarryObjects(ctx, objs, true)
	if err == nil && len(states) != len(objs) {
		err = fmt.Errorf("the core answered for %d of %d files", len(states), len(objs))
	}
	if err != nil {
		return fmt.Errorf("Togavsu couldn't check that the files' contents are in storage: %w", err)
	}
	var missing []CarryObject
	var missingKeys, noStorage, unreadable []string
	for j, st := range states {
		switch st.State {
		case carryObjectOK:
		case carryObjectMissing, carryObjectDamaged:
			missing = append(missing, objs[j])
			missingKeys = append(missingKeys, keys[j])
		case carryObjectNoStorage:
			noStorage = append(noStorage, keys[j])
		default:
			unreadable = append(unreadable, keys[j])
		}
	}
	switch {
	case len(noStorage) > 0:
		return fmt.Errorf("the storage the contents of %s are kept on isn't set up on this server; bring that storage back first", strings.Join(noStorage, ", "))
	case len(unreadable) > 0:
		return fmt.Errorf("Togavsu couldn't read the stored contents of %s to check them; try again later", strings.Join(unreadable, ", "))
	case len(missing) == 0:
		return nil
	}
	left, err := c.recoverCarryBytes(ctx, setID, missing)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't put back the stored contents of %s: %w", strings.Join(missingKeys, ", "), err)
	}
	if len(left) > 0 {
		var lost []string
		for _, o := range left {
			lost = append(lost, keys[slices.IndexFunc(objs, func(x CarryObject) bool { return x.ObjectID == o.ObjectID && x.Kind == o.Kind })])
		}
		return fmt.Errorf("the contents of %s aren't in storage on this server and no backup on this computer holds them, so written back they couldn't be opened", strings.Join(lost, ", "))
	}
	return nil
}

// fileExports lists the backups on this computer that carry a file export, newest first.
func (c *Carryover) fileExports() ([]BackupMeta, error) {
	if c.Backups == nil {
		return nil, nil
	}
	list, err := c.Backups.List()
	if err != nil {
		c.log().Warn("carry-over: backups not listed", "error", Scrub(err.Error()))
		return nil, fmt.Errorf("list backups: %w", err)
	}
	list = slices.DeleteFunc(list, func(m BackupMeta) bool { return !m.Files || m.Deleting })
	slices.SortStableFunc(list, func(a, b BackupMeta) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return list, nil
}

// recoverCarryBytes looks for each object in the file exports of the backups on this
// computer, newest first, and has the core write the first copy whose manifest size and
// SHA-256 match. A backup read error leaves the search inconclusive for any objects
// still missing after the other backups are checked. A core refusal stops the search.
func (c *Carryover) recoverCarryBytes(ctx context.Context, setID string, objs []CarryObject) ([]CarryObject, error) {
	want := map[string]CarryObject{}
	for _, o := range objs {
		want[o.ObjectID] = o
	}
	exports, err := c.fileExports()
	if err != nil {
		return nil, err
	}
	var pass string
	if len(exports) > 0 {
		if pass, err = c.Store.pass(); err != nil {
			return nil, err
		}
	}
	scan := c.exportScan(exports, pass)
	var exportErr error
	for _, meta := range exports {
		if len(want) == 0 {
			break
		}
		var putErr error
		err := c.Backups.Restore(ctx, meta.ID, pass, func(ctx context.Context, p RestorePayload) error {
			if p.FileBytes == "" {
				return fmt.Errorf("%w: the backup has no file export", ErrArchive)
			}
			var readErr error
			putErr, readErr = c.putFromExport(ctx, p.FileBytes, want)
			return errors.Join(putErr, readErr)
		})
		if putErr != nil {
			return nil, putErr
		}
		if err != nil {
			c.log().Warn("carry-over: a backup's file export was not read", "carryover", setID, "backup", meta.ID, "error", Scrub(err.Error()))
			if exportErr == nil {
				exportErr = fmt.Errorf("read file export from backup %s: %w", meta.ID, err)
			}
		}
	}
	if len(want) > 0 && exportErr != nil {
		return nil, exportErr
	}
	var left []CarryObject
	for _, o := range objs {
		if _, ok := want[o.ObjectID]; ok {
			left = append(left, o)
			if scan != nil && len(exports) > 0 {
				c.lostBytes.Store(carryLostKey(o), scan)
			}
		}
	}
	return left, nil
}

// putFromExport sends the core every wanted object a file export holds with the
// object's size and SHA-256, and takes it out of want once the core has written it. It
// returns the core's refusal, which stops the search, apart from an export it couldn't
// read, which only passes over that backup.
func (c *Carryover) putFromExport(ctx context.Context, path string, want map[string]CarryObject) (putErr, readErr error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != fileManifestName || hdr.Size > maxFileManifest {
		return nil, fmt.Errorf("%w: the file export has no manifest", ErrArchive)
	}
	var list []exportObject
	if err := json.NewDecoder(io.LimitReader(tr, hdr.Size)).Decode(&list); err != nil {
		return nil, fmt.Errorf("%w: file manifest: %v", ErrArchive, err)
	}
	listed := map[string]exportObject{}
	for _, o := range list {
		listed[o.ObjectID] = o
	}
	for len(want) > 0 {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			for id, o := range want {
				if m, ok := listed[id]; ok && m.Size == o.Size && m.SHA256 == o.SHA256 {
					return nil, fmt.Errorf("%w: the file export is missing a listed object", ErrArchive)
				}
			}
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: file export: %v", ErrArchive, err)
		}
		id, ok := strings.CutPrefix(hdr.Name, "objects/")
		o, wanted := want[id]
		m, inManifest := listed[id]
		if !ok || !wanted || !inManifest || hdr.Typeflag != tar.TypeReg || hdr.Size != o.Size || m.Size != o.Size || m.SHA256 != o.SHA256 {
			continue
		}
		if err := c.Objects.PutCarryObject(ctx, o, io.LimitReader(tr, o.Size)); err != nil {
			return err, nil
		}
		delete(want, id)
	}
	return nil, nil
}

// --- the core client ---

func (c CoreFiles) carryURL(path string) string {
	return strings.TrimSuffix(c.url(), CoreFilesPath) + CoreCarryObjectsPath + path
}

// CheckCarryObjects asks the core whether each object's bytes are in storage: with
// full, read whole and checked against the SHA-256; without, the stored size.
func (c CoreFiles) CheckCarryObjects(ctx context.Context, objs []CarryObject, full bool) ([]CarryObjectState, error) {
	if c.Token == "" {
		return nil, errors.New("core files: no supervisor token")
	}
	body, err := json.Marshal(map[string]any{"full": full, "objects": objs})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.carryURL("/check"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("core files: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, coreStatus(res)
	}
	var out struct {
		Objects []CarryObjectState `json:"objects"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("core files: %w", err)
	}
	return out.Objects, nil
}

// PutCarryObject sends one object's bytes to the core, which writes them where the
// object's row will point and checks them there.
func (c CoreFiles) PutCarryObject(ctx context.Context, o CarryObject, r io.Reader) error {
	if c.Token == "" {
		return errors.New("core files: no supervisor token")
	}
	head, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if o.Size == 0 {
		r = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.carryURL("/"+url.PathEscape(o.ObjectID)), r)
	if err != nil {
		return err
	}
	req.ContentLength = o.Size
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(carryObjectHeader, string(head))
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("core files: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return coreStatus(res)
	}
	return nil
}
