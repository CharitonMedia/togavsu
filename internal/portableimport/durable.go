package portableimport

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	stagingMagic  = "TGVIMP1\n"
	fileLock      = "lock"
	scopeLockDir  = "locks"
	filePending   = "pending"
	filePublished = "published"
	fileMeta      = "meta.json"
	fileCancelled = "cancelled"
	fileInstallID = "install-id"
	// fileProvisionList records data directories created below an existing
	// anchor. It lives in that anchor, which this code does not create.
	fileProvisionList = ".togavsu-provisioned"
	stampPartialExt   = ".partial"
	statePublished    = "published"
	stateCancelled    = "cancelled"
)

// ErrKeyUnavailable means the core field key is missing, the wrong length, or
// does not open the sealed bytes. The staging record is not served.
var ErrKeyUnavailable = errors.New("portable import staging key is unavailable")

// ErrScope means the sealed bytes are not bound to the requested owner and job.
var ErrScope = errors.New("portable import staging scope does not match")

// ErrCorrupt means the sealed bytes failed an integrity check. Nothing from
// them is served.
var ErrCorrupt = errors.New("portable import staging failed integrity")

// ErrNotPublished means this scope has no committed preview.
var ErrNotPublished = errors.New("portable import staging is not published")

// ErrCancelled means this scope was cancelled. Resume and a later stage both
// fail closed until Cleanup removes the scope.
var ErrCancelled = errors.New("portable import staging was cancelled")

// beforeDurablePublish runs after the sealed pending file is on disk and
// before it becomes the published preview. A failure leaves the published
// preview unchanged. Tests use it to cancel or interrupt that window.
var beforeDurablePublish = func(ctx context.Context) error { return ctx.Err() }

// durableWrite stores ciphertext. Tests replace it to inject a failed write.
var durableWrite = writeNewFile

// afterScopeLocked runs with the scope lock held and the lifecycle lock
// released. Tests block here so cleanup overlaps a waiter.
var afterScopeLocked = func() error { return nil }

// beforeScopeExclusion runs while cleanup holds the lifecycle lock, immediately
// before it flocks a scope. Tests use it to see that the waiter still excludes
// cleanup.
var beforeScopeExclusion = func() {}

// persistDir syncs a directory. A new directory entry is durable only after
// its parent has been synced. Tests record the order and inject failures.
var persistDir = syncDir

// Scope is the authorized owner and job the sealed bytes are bound to.
// It is not a manifest source system or dataset.
type Scope struct {
	Owner string
	Job   string
}

// CleanupResult counts what Cleanup removed. RemovedJobs includes published
// previews and cancellation markers. RemovedPartials are unpublished files
// removed while a newer job was kept, or a scope that never published.
type CleanupResult struct {
	RemovedJobs     int
	RemovedPartials int
}

// Repository stores one verified archive snapshot and its published preview
// per scope. Bytes on disk are AES-256-GCM under the core field key, bound to
// the scope. Manifest source fields stay inside that ciphertext as unverified
// claims. A later association file in that scope binds the snapshot digest to
// independent evidence; writing it does not authorize the caller or allow
// commit. There is no approval route, signature, or domain write.
// A document approval seal may sit beside the contact approval seal. It does
// not write a destination file.
// Scope locks live outside the scope directory, so cleanup can remove a
// scope without unlinking a lock a waiter still holds. Owner and job are
// rejected when they contain a NUL, before any path or key binding is computed.
//
// Cleanup removes records strictly older than the cutoff supplied by Core.
// This store is not a schema migration. MigrationRanges has no portable-import
// block, and the integration lead owns any future number.
type Repository struct {
	root      string
	key       []byte
	now       func() time.Time
	installID string
	// abandonDocument records a terminal audit row for a pending document
	// approval before that seal is discarded. A nil hook keeps the seal.
	abandonDocument func(context.Context, Scope, DocumentApproval) error
	abandonContact  func(context.Context, ContactApproval) error
}

type durableBody struct {
	SnapshotDigest            string          `json:"snapshot_digest"`
	Snapshot                  []byte          `json:"snapshot"`
	Preview                   Preview         `json:"preview"`
	Records                   []durableRecord `json:"records"`
	RequiredReferencesChecked bool            `json:"required_references_checked,omitempty"`
}

type durableRecord struct {
	Entity         string   `json:"entity"`
	SourceID       string   `json:"source_id"`
	Projection     []byte   `json:"projection"`
	Posting        string   `json:"posting"`
	PostingReason  string   `json:"posting_reason,omitempty"`
	Reconciliation string   `json:"reconciliation,omitempty"`
	ExportIDs      []string `json:"export_ids"`
}

type diskStamp struct {
	State string `json:"state"`
	At    string `json:"at"`
}

// OpenRepository prepares dir under an existing parent provided by the caller
// and keeps a copy of the 32-byte core field key. The caller owns the
// durability of that parent. An invalid key fails before creating dir.
func OpenRepository(dir string, key []byte) (*Repository, error) {
	return openRepository(dir, key, "")
}

// OpenRepositoryWithInstallationID uses the destination identity restored with
// the database. Preview files on the data volume are scoped to that identity.
func OpenRepositoryWithInstallationID(dir string, key []byte, id string) (*Repository, error) {
	if !ValidInstallationID(id) {
		return nil, errors.New("portable import installation identity is invalid")
	}
	return openRepository(dir, key, id)
}

// OpenLegacyRepository opens staging under an existing volume identity.
// A volume without an identity returns os.ErrNotExist without creating one.
func OpenLegacyRepository(dir string, key []byte) (*Repository, error) {
	if len(key) != sha256.Size {
		return nil, ErrKeyUnavailable
	}
	if dir == "" {
		return nil, errors.New("portable import staging directory is required")
	}
	raw, err := os.ReadFile(filepath.Join(dir, fileInstallID))
	if err != nil {
		return nil, err
	}
	id, err := parseInstallID(raw)
	if err != nil {
		return nil, err
	}
	return openRepository(dir, key, id)
}

// ValidInstallationID accepts generated identities and legacy document provenance tokens.
func ValidInstallationID(id string) bool {
	return id != "" && id != "." && id != ".." && len(id) <= 1<<8-1 && utf8.ValidString(id) &&
		!strings.ContainsAny(id, `/\`) && strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < int(0)
}

func openRepository(dir string, key []byte, id string) (*Repository, error) {
	if len(key) != sha256.Size {
		return nil, ErrKeyUnavailable
	}
	if dir == "" {
		return nil, errors.New("portable import staging directory is required")
	}
	// The root's directory entry lives in its parent. Sync that parent, then
	// the locks directory entry in the root, before the repository can report
	// success. A retry syncs those entries again when they are already visible.
	dir = filepath.Clean(dir)
	if err := mkdirDurable(dir, filepath.Dir(dir)); err != nil {
		return nil, err
	}
	if err := mkdirDurable(filepath.Join(dir, scopeLockDir), dir); err != nil {
		return nil, err
	}
	repo := &Repository{root: dir, key: append([]byte(nil), key...), now: time.Now}
	if id == "" {
		var err error
		id, err = loadInstallID(dir)
		if err != nil {
			return nil, err
		}
	}
	repo.installID = id
	return repo, nil
}

// WithInstallationID opens another namespace on the same staging volume.
func (r *Repository) WithInstallationID(id string) (*Repository, error) {
	if err := r.available(); err != nil {
		return nil, err
	}
	return OpenRepositoryWithInstallationID(r.root, r.key, id)
}

// InstallationID is the stable destination identity for this repository.
func (r *Repository) InstallationID() string {
	if r == nil {
		return ""
	}
	return r.installID
}

func loadInstallID(root string) (string, error) {
	unlock, err := lockDir(root)
	if err != nil {
		return "", err
	}
	defer unlock()
	path := filepath.Join(root, fileInstallID)
	raw, err := os.ReadFile(path)
	if err == nil {
		id, parseErr := parseInstallID(raw)
		if parseErr != nil {
			return "", parseErr
		}
		if err := persistDir(root); err != nil {
			return "", err
		}
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id, err := NewInstallationID()
	if err != nil {
		return "", err
	}
	tmp := path + stampPartialExt
	if err := removeIfExists(tmp); err != nil {
		return "", err
	}
	if err := writeNewFile(tmp, []byte(id+"\n")); err != nil {
		return "", err
	}
	err = os.Link(tmp, path)
	_ = os.Remove(tmp)
	if errors.Is(err, os.ErrExist) {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return "", readErr
		}
		return parseInstallID(raw)
	}
	if err != nil {
		return "", err
	}
	if err := persistDir(root); err != nil {
		return "", err
	}
	return id, nil
}

// NewInstallationID generates an opaque destination namespace.
func NewInstallationID() (string, error) {
	buf := make([]byte, sha256.Size>>1)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ErrInvalidLegacyInstallationID identifies a malformed staging identity file.
var ErrInvalidLegacyInstallationID = errors.New("portable import installation identity is invalid")

func parseInstallID(raw []byte) (string, error) {
	id := strings.TrimSuffix(string(raw), "\n")
	if len(id) != hex.EncodedLen(sha256.Size>>1) || strings.TrimSpace(id) != id {
		return "", ErrInvalidLegacyInstallationID
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", ErrInvalidLegacyInstallationID
	}
	return id, nil
}

// Stage copies archive once, checks that snapshot, and publishes one preview
// for the scope. The same snapshot returns the published preview unchanged.
// A different snapshot is refused. Cancellation, an injected failure, a
// missing key, or a corrupt published file leaves the published preview
// unchanged.
func (r *Repository) Stage(ctx context.Context, scope Scope, archive io.ReaderAt, size int64) (Preview, error) {
	return r.StageConverted(ctx, scope, archive, size, SourceReview{})
}

// SourceLocation identifies an original row in a converted upload.
type SourceLocation struct {
	Area string
	Row  uint64
}

// SourceReview carries diagnostics produced by a native import adapter.
type SourceReview struct {
	Rows     map[string]SourceLocation
	Findings []Finding
}

// StageConverted seals the preview with original source locations and conversion findings.
func (r *Repository) StageConverted(ctx context.Context, scope Scope, archive io.ReaderAt, size int64, source SourceReview) (Preview, error) {
	if err := r.available(); err != nil {
		return Preview{}, err
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	if err := checkScope(scope); err != nil {
		return Preview{}, err
	}
	lim := NewStore().currentLimits()
	snapshot, err := snapshotArchive(ctx, archive, size, int64(lim.archiveBytes))
	if err != nil {
		return Preview{}, err
	}
	sum := sha256.Sum256(snapshot)
	digest := hex.EncodeToString(sum[:])
	unlock, err := r.lockScope(scope, true)
	if err != nil {
		return Preview{}, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	if r.cancelled(scope) {
		return Preview{}, ErrCancelled
	}
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return Preview{}, err
	}
	if published {
		if body.SnapshotDigest != digest {
			return Preview{}, errJobScope
		}
		// The published file can be visible after rename while this directory
		// sync is still failing. A same-archive retry must sync it before
		// acknowledging the preview. A different archive stays a conflict.
		if err := ctx.Err(); err != nil {
			return Preview{}, err
		}
		return acknowledgePublication(r.scopePath(scope), body.Preview)
	}
	adopted, ok, err := r.adoptPending(scope, digest)
	if err != nil {
		return Preview{}, err
	}
	if ok {
		return adopted, nil
	}
	parsed, err := readArchive(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), lim)
	if err != nil {
		return Preview{}, err
	}
	parsed.snapshotDigest = digest
	preview, job, err := previewJob(parsed, lim)
	if err != nil {
		return Preview{}, err
	}
	for i := range preview.Findings {
		finding := &preview.Findings[i]
		if location, ok := source.Rows[finding.SourceID]; ok {
			finding.SourceRow = location.Row
			finding.SourceArea = location.Area
		}
	}
	for i := range preview.Records {
		record := &preview.Records[i]
		if location, ok := source.Rows[record.Identity.SourceID]; ok {
			record.SourceRow = location.Row
			record.SourceArea = location.Area
		}
	}
	preview.Findings = retainedArchiveFindings(preview.Findings)
	preview.NativeFindings = source.Findings
	stored, err := roundTripPreview(preview)
	if err != nil {
		return Preview{}, err
	}
	sealedBody := durableBody{
		SnapshotDigest: digest, Snapshot: append([]byte(nil), snapshot...),
		Preview: stored, Records: recordsFromJob(job),
		RequiredReferencesChecked: true,
	}
	if err := verifyBody(sealedBody); err != nil {
		return Preview{}, err
	}
	raw, err := json.Marshal(sealedBody)
	if err != nil {
		return Preview{}, ErrCorrupt
	}
	sealed, err := seal(r.key, scope, raw)
	if err != nil {
		return Preview{}, err
	}
	dir := r.scopePath(scope)
	if err := durableWrite(filepath.Join(dir, filePending), sealed); err != nil {
		return Preview{}, err
	}
	if err := persistDir(dir); err != nil {
		return Preview{}, err
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	if err := beforeDurablePublish(ctx); err != nil {
		return Preview{}, err
	}
	if err := r.commitPending(scope); err != nil {
		return Preview{}, err
	}
	return acknowledgePublication(dir, stored)
}

// Resume returns the published preview for scope. It checks the scope binding,
// the field key, the snapshot digest, and that the preview is still an
// unverified, uncommitted claim.
func (r *Repository) Resume(ctx context.Context, scope Scope) (Preview, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return Preview{}, err
	}
	return body.Preview, nil
}

// StagedContacts reads, decrypts, and verifies the published job once. The
// digest and contact projections come from that same snapshot. A missing
// contact is absent from the map.
func (r *Repository) StagedContacts(ctx context.Context, scope Scope) (Preview, string, map[string][]byte, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return Preview{}, "", nil, err
	}
	if err := refreshStagedFindings(ctx, &body); err != nil {
		return Preview{}, "", nil, err
	}
	projections := make(map[string][]byte, len(body.Records))
	for _, row := range body.Records {
		if row.Entity != "contacts" {
			continue
		}
		projections[row.SourceID] = append([]byte(nil), row.Projection...)
	}
	return body.Preview, body.SnapshotDigest, projections, nil
}

// VerifiedPreview returns staged findings with dependency checks applied to older uploads.
func (r *Repository) VerifiedPreview(ctx context.Context, scope Scope) (Preview, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return Preview{}, err
	}
	if err := refreshStagedFindings(ctx, &body); err != nil {
		return Preview{}, err
	}
	return body.Preview, nil
}

func refreshStagedFindings(ctx context.Context, body *durableBody) error {
	var noSourceRow uint64
	native := body.Preview.ClaimedSourceSystem == "mycase"
	missingContactRows := !native && slices.ContainsFunc(body.Preview.Records, func(record StagedRecord) bool {
		return record.Identity.Entity == "contacts" && record.SourceRow == noSourceRow
	})
	truncated := slices.ContainsFunc(body.Preview.Findings, func(finding Finding) bool {
		return finding.Code == "findings_truncated"
	})
	if !body.RequiredReferencesChecked || missingContactRows || truncated {
		// Older sealed previews may have skipped dependency checks or omitted row locations.
		lim := NewStore().currentLimits()
		parsed, err := readArchive(ctx, bytes.NewReader(body.Snapshot), int64(len(body.Snapshot)), lim)
		if errors.Is(err, errProjectionLimit) {
			// The sealed snapshot and accepted projections are already verified.
			// A newer reader's diagnostic expansion must not revoke those projections.
			body.Preview.Findings = append(body.Preview.Findings, Finding{Code: "diagnostic_refresh_limit"})
			return nil
		}
		if errors.Is(err, errRenditionExclusion) {
			// A sealed older upload can contain rendition exclusions its reader ignored.
			body.Preview.Findings = append(body.Preview.Findings, Finding{Code: "diagnostic_rendition_exclusion", Entity: "file_renditions"})
			return nil
		}
		if err != nil {
			return err
		}
		current, _, err := previewJob(parsed, lim)
		if err != nil {
			return err
		}
		if !body.RequiredReferencesChecked || truncated {
			// Converted rows keep their source CSV location in the sealed records.
			locations := make(map[Identity]StagedRecord)
			for _, record := range body.Preview.Records {
				if record.SourceArea != "" {
					locations[record.Identity] = record
				}
			}
			for i := range current.Findings {
				finding := &current.Findings[i]
				if record, ok := locations[Identity{Entity: finding.Entity, SourceID: finding.SourceID}]; ok {
					finding.SourceArea = record.SourceArea
					finding.SourceRow = record.SourceRow
				} else if native {
					// Canonical JSONL order can differ from the source CSV.
					finding.SourceRow = noSourceRow
				}
			}
			body.Preview.Findings = current.Findings
			body.Preview.RecordShapeCheck = current.RecordShapeCheck
			body.Preview.ReviewBlocked = current.ReviewBlocked
		}
		if missingContactRows {
			for i := range body.Preview.Records {
				record := &body.Preview.Records[i]
				if record.Identity.Entity == "contacts" && record.SourceRow == noSourceRow {
					if row := knownDependency(record.Identity.Entity, record.Identity.SourceID, parsed.open, parsed.held); row != nil {
						record.SourceRow = row.sourceRow
					}
				}
			}
		}
	}
	return nil
}

// ContactSnapshot returns the published preview and every contact projection
// from one read of the staged job. Callers reuse the map instead of reading
// the job again for each contact. A missing record is absent from the map.
func (r *Repository) ContactSnapshot(ctx context.Context, scope Scope) (Preview, map[string][]byte, error) {
	preview, _, projections, err := r.StagedContacts(ctx, scope)
	return preview, projections, err
}

// Projection returns one stored projection for an authorized scope. A missing
// record returns a nil slice. The bytes are not written to disk again.
func (r *Repository) Projection(ctx context.Context, scope Scope, entity, sourceID string) ([]byte, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return nil, err
	}
	for _, row := range body.Records {
		if row.Entity == entity && row.SourceID == sourceID {
			return append([]byte(nil), row.Projection...), nil
		}
	}
	return nil, nil
}

// Cancel marks the scope cancelled and removes any published or pending bytes.
// A repeated call succeeds. Later Stage and Resume fail closed until Cleanup
// removes the marker.
func (r *Repository) Cancel(ctx context.Context, scope Scope) error {
	return r.cancel(ctx, scope, true, nil, nil)
}

// CancelWithApprovalHistory verifies stored approval intents against the
// active audit history before removing their seals.
func (r *Repository) CancelWithApprovalHistory(ctx context.Context, scope Scope, resolved func(context.Context, string, string) (bool, error), noOutstanding func(context.Context) (bool, error)) error {
	return r.cancel(ctx, scope, true, resolved, noOutstanding)
}

// CancelIfPresent removes a failed upload's staged data without creating a
// cancellation marker for an upload that never reached the repository.
func (r *Repository) CancelIfPresent(ctx context.Context, scope Scope) error {
	return r.cancel(ctx, scope, false, nil, nil)
}

func (r *Repository) cancel(ctx context.Context, scope Scope, create bool, resolved func(context.Context, string, string) (bool, error), noOutstanding func(context.Context) (bool, error)) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkScope(scope); err != nil {
		return err
	}
	unlock, err := r.lockScope(scope, create)
	if !create && errors.Is(err, ErrNotPublished) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := r.scopePath(scope)
	blocked, err := r.keepUnauditedApproval(ctx, dir, scope, resolved, noOutstanding)
	if err != nil {
		return err
	}
	if blocked {
		if err := checkContactApprovalRemoval(dir); err != nil {
			return err
		}
		if err := checkDocumentApprovalRemoval(dir); err != nil {
			return err
		}
		return ErrApprovalAuditPending
	}
	if err := r.abandonDocumentPendingLocked(ctx, scope, resolved); err != nil {
		return err
	}
	if err := writeStamp(dir, fileCancelled, stateCancelled, r.clock()); err != nil {
		return err
	}
	// Retain the digest source until both dependent approval seals are
	// removed so an interrupted cancellation can verify them again.
	if err := r.removeContactApprovals(dir); err != nil {
		return err
	}
	if err := r.removeDocumentApprovals(dir); err != nil {
		return err
	}
	for _, name := range []string{filePublished, filePending, fileMeta, fileBinding, fileBindingPending,
		string(SourceIntakeMarker), string(SourceReviewMarker),
		string(SourceIntakeMarker) + stampPartialExt, string(SourceReviewMarker) + stampPartialExt} {
		if err := removeIfExists(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return persistDir(dir)
}

// Cleanup removes published previews, cancellation markers, and unpublished
// partials whose time is strictly before the caller's cutoff.
//
// Lock order is the lifecycle lock for the whole walk, then each scope lock,
// and later each evidence-reference lock before that reference's temporary
// files are removed. Scope and evidence locks are not inside the directories
// this removes. Registration drops the lifecycle lock after it holds the
// evidence lock, so the lifecycle lock alone does not exclude that writer.
func (r *Repository) Cleanup(ctx context.Context, cutoff time.Time) (CleanupResult, error) {
	return r.CleanupHistorical(ctx, cutoff, nil, nil, nil)
}

// CleanupDirectory enforces retention on an existing volume while its import
// identity is unavailable. It does not create an installation identity.
func CleanupDirectory(ctx context.Context, dir string, key []byte, cutoff time.Time, noOutstanding func(context.Context) (bool, error)) (CleanupResult, error) {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return CleanupResult{}, nil
	} else if err != nil {
		return CleanupResult{}, err
	}
	return (&Repository{root: filepath.Clean(dir), key: key}).CleanupHistorical(ctx, cutoff, nil, nil, noOutstanding)
}

// CleanupHistorical can expire a seal when its intent has no active audit or
// the active ledger contains its publication outcome.
func (r *Repository) CleanupHistorical(ctx context.Context, cutoff time.Time, scopes []Scope, resolved func(context.Context, string, string) (bool, error), noOutstanding func(context.Context) (bool, error)) (CleanupResult, error) {
	var result CleanupResult
	if err := r.available(); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	historical := make(map[string]Scope, len(scopes))
	for _, scope := range scopes {
		historical[scopeDigest(scope)] = scope
	}
	unlock, err := lockDir(r.root)
	if err != nil {
		return result, err
	}
	defer unlock()
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return result, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !entry.IsDir() || !scopeDirName(entry.Name()) {
			continue
		}
		dir := filepath.Join(r.root, entry.Name())
		// Scope exclusion uses locks/<hash>, which this removal does not
		// unlink. Hold the lifecycle lock, then that scope lock, so a waiter
		// and a later recreation flock the same inode.
		beforeScopeExclusion()
		release, err := lockFile(filepath.Join(r.root, scopeLockDir, entry.Name()))
		if err != nil {
			return result, err
		}
		job, partial, cleanErr := r.cleanupDir(ctx, dir, cutoff, historical[entry.Name()], resolved, noOutstanding)
		release()
		if cleanErr != nil {
			return result, cleanErr
		}
		if job {
			result.RemovedJobs++
		}
		if partial {
			result.RemovedPartials++
		}
	}
	// Profile installs hold the lifecycle lock for the whole write, so this walk
	// already excludes them. Evidence installs drop that lock and keep the
	// evidence-reference lock, so those temps are reclaimed under that lock.
	removed, err := r.reclaimAbandonedTemps(cutoff)
	if err != nil {
		return result, err
	}
	result.RemovedPartials += removed
	return result, nil
}

func (r *Repository) reclaimAbandonedTemps(cutoff time.Time) (int, error) {
	removed, err := r.reclaimEvidenceTemps(cutoff)
	if err != nil {
		return removed, err
	}
	n, err := reclaimPartials(filepath.Join(r.root, dirProfiles), cutoff)
	return removed + n, err
}

func (r *Repository) reclaimEvidenceTemps(cutoff time.Time) (int, error) {
	root := filepath.Join(r.root, dirEvidence)
	firms, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var removed int
	for _, firm := range firms {
		if !firm.IsDir() || !scopeDirName(firm.Name()) {
			continue
		}
		refs, err := os.ReadDir(filepath.Join(root, firm.Name()))
		if err != nil {
			return removed, err
		}
		for _, ref := range refs {
			if !ref.IsDir() || !scopeDirName(ref.Name()) {
				continue
			}
			release, err := lockFile(r.evidenceLockFromHashes(firm.Name(), ref.Name()))
			if err != nil {
				return removed, err
			}
			n, cleanErr := reclaimPartials(filepath.Join(root, firm.Name(), ref.Name()), cutoff)
			release()
			removed += n
			if cleanErr != nil {
				return removed, cleanErr
			}
		}
	}
	return removed, nil
}

func reclaimPartials(dir string, cutoff time.Time) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var removed int
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			n, err := reclaimPartials(path, cutoff)
			removed += n
			if err != nil {
				return removed, err
			}
			continue
		}
		if !strings.HasSuffix(entry.Name(), stampPartialExt) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return removed, err
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func (r *Repository) load(ctx context.Context, scope Scope) (durableBody, error) {
	if err := r.available(); err != nil {
		return durableBody{}, err
	}
	if err := ctx.Err(); err != nil {
		return durableBody{}, err
	}
	if err := checkScope(scope); err != nil {
		return durableBody{}, err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return durableBody{}, err
	}
	defer unlock()
	if r.cancelled(scope) {
		return durableBody{}, ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return durableBody{}, err
	}
	if !ok {
		return durableBody{}, ErrNotPublished
	}
	return body, nil
}

// OpenSnapshot returns a copy of the published archive and its digest.
// A cancelled or unpublished scope fails closed. The preview is not rewritten.
func (r *Repository) OpenSnapshot(ctx context.Context, scope Scope) ([]byte, string, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return nil, "", err
	}
	if len(body.Snapshot) == 0 || body.SnapshotDigest == "" {
		return nil, "", ErrCorrupt
	}
	sum := sha256.Sum256(body.Snapshot)
	if hex.EncodeToString(sum[:]) != body.SnapshotDigest {
		return nil, "", ErrCorrupt
	}
	return append([]byte(nil), body.Snapshot...), body.SnapshotDigest, nil
}

func (r *Repository) available() error {
	if r == nil || len(r.key) != sha256.Size {
		return ErrKeyUnavailable
	}
	return nil
}

func checkScope(scope Scope) error {
	// NUL would alias distinct pairs in a separator encoding. Reject it before
	// any path, digest, or additional-data computation.
	if scope.Owner == "" || scope.Job == "" || strings.Contains(scope.Owner, "\x00") || strings.Contains(scope.Job, "\x00") {
		return ErrScope
	}
	return nil
}

func (r *Repository) clock() time.Time {
	if r.now == nil {
		return time.Now()
	}
	return r.now()
}

func (r *Repository) scopePath(scope Scope) string {
	return filepath.Join(r.root, scopeDigest(scope))
}

func (r *Repository) scopeLockPath(scope Scope) string {
	return filepath.Join(r.root, scopeLockDir, scopeDigest(scope))
}

// HasUploadHistory checks for a retained upload lock. A preview lookup cannot
// create it. The caller must independently verify the job's audit history.
func (r *Repository) HasUploadHistory(scope Scope) (bool, error) {
	if err := r.available(); err != nil {
		return false, err
	}
	if err := checkScope(scope); err != nil {
		return false, err
	}
	info, err := os.Lstat(r.uploadLockPath(scope))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

func (r *Repository) uploadLockPath(scope Scope) string {
	return filepath.Join(r.root, scopeLockDir, "upload-"+scopeDigest(scope))
}

// ExclusionBusy reports whether the scope exclusion is already held. A busy
// result does not take the lock. Callers use it to see that a commit still
// holds the exclusion.
func (r *Repository) ExclusionBusy(scope Scope) (bool, error) {
	f, err := os.OpenFile(r.scopeLockPath(scope), os.O_RDWR, fsModeFile)
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if flockBusy(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// uploadLockBusy runs when LockUpload finds the upload exclusion already held,
// before this call waits. Tests use it to see that a contender reached the lock.
var uploadLockBusy = func() {}

// SetUploadLockObserver installs fn for the next contended LockUpload calls.
// The returned function restores the previous observer.
func SetUploadLockObserver(fn func()) func() {
	previous := uploadLockBusy
	if fn == nil {
		fn = func() {}
	}
	uploadLockBusy = fn
	return func() { uploadLockBusy = previous }
}

// LockUpload excludes intake publication and confirmation for one staged upload
// across processes that share this repository directory. The lock file is
// distinct from the scope flock. Callers acquire it before any root, evidence,
// or scope lock and release it before returning. Do not call LockUpload again
// while holding it, and do not acquire it from a function that already holds a
// repository lock: those locks are taken only inside repository methods after
// this one.
func (r *Repository) LockUpload(ctx context.Context, scope Scope) (func(), error) {
	if err := r.available(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkScope(scope); err != nil {
		return nil, err
	}
	locks := filepath.Join(r.root, scopeLockDir)
	if err := mkdirDurable(locks, r.root); err != nil {
		return nil, err
	}
	path := r.uploadLockPath(scope)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, fsModeFile)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if flockBusy(err) {
		uploadLockBusy()
		if err = ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func flockBusy(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

func (r *Repository) lockScope(scope Scope, create bool) (func(), error) {
	// Lifecycle lock, then the stable scope lock. Drop the lifecycle lock
	// once the scope lock is held so cleanup can walk other scopes. The scope
	// lock file stays under locks/ when the scope directory is removed.
	releaseRoot, err := lockDir(r.root)
	if err != nil {
		return nil, err
	}
	rootHeld := true
	defer func() {
		if rootHeld {
			releaseRoot()
		}
	}()
	locks := filepath.Join(r.root, scopeLockDir)
	if err := mkdirDurable(locks, r.root); err != nil {
		return nil, err
	}
	releaseScope, err := lockFile(r.scopeLockPath(scope))
	if err != nil {
		return nil, err
	}
	if err := persistDir(locks); err != nil {
		releaseScope()
		return nil, err
	}
	dir := r.scopePath(scope)
	if create {
		if err := ensureScopeDir(dir); err != nil {
			releaseScope()
			return nil, err
		}
	} else if _, err := os.Stat(dir); err != nil {
		releaseScope()
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotPublished
		}
		return nil, err
	}
	rootHeld = false
	releaseRoot()
	if err := afterScopeLocked(); err != nil {
		releaseScope()
		return nil, err
	}
	return releaseScope, nil
}

// ensureScopeDir creates dir when it is missing, then syncs its parent. Stage
// and Cancel call this before they can report success, including when the
// directory already exists, so a failed parent sync is not skipped on retry.
// The parent of a scope directory is the repository root. The scope directory
// itself is synced again after its files are installed.
func ensureScopeDir(dir string) error {
	_, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, fsModeDir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return persistDir(filepath.Dir(dir))
}

func (r *Repository) cancelled(scope Scope) bool {
	_, err := os.Stat(filepath.Join(r.scopePath(scope), fileCancelled))
	return err == nil
}

// publishedBodyHook counts or observes each decrypt of a published staged job.
// Production leaves it empty. Tests use it to catch a return to per-contact reads.
var publishedBodyHook = func() {}

// SetPublishedBodyHook installs that observer. A nil function clears it.
// The returned function restores the previous observer.
func SetPublishedBodyHook(fn func()) func() {
	previous := publishedBodyHook
	if fn == nil {
		fn = func() {}
	}
	publishedBodyHook = fn
	return func() { publishedBodyHook = previous }
}

func (r *Repository) publishedBody(scope Scope) (durableBody, bool, error) {
	publishedBodyHook()
	raw, err := os.ReadFile(filepath.Join(r.scopePath(scope), filePublished))
	if errors.Is(err, os.ErrNotExist) {
		return durableBody{}, false, nil
	}
	if err != nil {
		return durableBody{}, false, err
	}
	body, err := decodeSealed(r.key, scope, raw)
	if err != nil {
		return durableBody{}, false, err
	}
	if err := verifyBody(body); err != nil {
		return durableBody{}, false, err
	}
	normalizePaymentStatus(&body.Preview)
	return body, true, nil
}

func normalizePaymentStatus(preview *Preview) {
	for i := range preview.Records {
		record := &preview.Records[i]
		if record.Identity.Entity == "payments" && record.Reconciliation == "matched" {
			record.Reconciliation = allocationsMatch
		}
	}
}

func (r *Repository) adoptPending(scope Scope, digest string) (Preview, bool, error) {
	path := filepath.Join(r.scopePath(scope), filePending)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Preview{}, false, nil
	}
	if err != nil {
		return Preview{}, false, err
	}
	body, err := decodeSealed(r.key, scope, raw)
	if errors.Is(err, ErrKeyUnavailable) {
		return Preview{}, false, err
	}
	if err != nil || body.SnapshotDigest != digest || verifyBody(body) != nil {
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return Preview{}, false, rmErr
		}
		return Preview{}, false, nil
	}
	if err := r.commitPending(scope); err != nil {
		return Preview{}, false, err
	}
	// commitPending synced after rename. Sync again here so this return is
	// not an acknowledgement unless the scope directory sync still succeeds.
	preview, err := acknowledgePublication(r.scopePath(scope), body.Preview)
	if err != nil {
		return Preview{}, false, err
	}
	return preview, true, nil
}

func (r *Repository) commitPending(scope Scope) error {
	dir := r.scopePath(scope)
	if err := os.Rename(filepath.Join(dir, filePending), filepath.Join(dir, filePublished)); err != nil {
		return err
	}
	// The sealed preview is already the published record. A stamp failure
	// leaves retention to the published file's own time. The following sync
	// is what makes the rename durable; its failure keeps Stage from
	// acknowledging the publication.
	_ = writeStamp(dir, fileMeta, statePublished, r.clock())
	return persistDir(dir)
}

// acknowledgePublication syncs the scope directory and only then returns the
// preview. Callers use it for a publication that is already visible, including
// a same-archive retry after a sync failure.
func acknowledgePublication(dir string, preview Preview) (Preview, error) {
	if err := persistDir(dir); err != nil {
		return Preview{}, err
	}
	normalizePaymentStatus(&preview)
	return preview, nil
}

// retainedArchiveFindings bounds the encrypted preview independently of its
// projections. Verified reads rebuild overflow from the encrypted source archive.
func retainedArchiveFindings(findings []Finding) []Finding {
	const maxFindingBytes = 32 << 20
	const findingFields = len(`{"code":"","entity":"","source_id":"","source_area":"","source_row":18446744073709551615,"missing_document_bytes":true,"message":""},`)
	var total int
	for i, finding := range findings {
		total += findingFields + len(finding.Code) + len(finding.Entity) + 6*len(finding.SourceID) +
			len(finding.SourceArea) + len(finding.Message)
		if total > maxFindingBytes {
			return append(findings[:i:i], Finding{Code: "findings_truncated"})
		}
	}
	return findings
}

func previewJob(in parsedArchive, lim limits) (Preview, *stagingJob, error) {
	job, err := newJob(in, lim)
	if err != nil {
		return Preview{}, nil, err
	}
	preview := publicPreview(in, job.records, "inserted")
	return preview, job, nil
}

func recordsFromJob(job *stagingJob) []durableRecord {
	if job == nil {
		return []durableRecord{}
	}
	rows := make([]durableRecord, 0, len(job.records))
	for _, row := range job.records {
		rows = append(rows, durableRecord{
			Entity: row.identity.Entity, SourceID: row.identity.SourceID,
			Projection:     append([]byte(nil), row.projection...),
			Posting:        row.posting,
			PostingReason:  row.postingReason,
			Reconciliation: row.reconciliation,
			ExportIDs:      append([]string(nil), row.exportIDs...),
		})
	}
	return rows
}

func roundTripPreview(preview Preview) (Preview, error) {
	raw, err := json.Marshal(preview)
	if err != nil {
		return Preview{}, ErrCorrupt
	}
	var stored Preview
	if json.Unmarshal(raw, &stored) != nil {
		return Preview{}, ErrCorrupt
	}
	return stored, nil
}

func verifyBody(body durableBody) error {
	sum := sha256.Sum256(body.Snapshot)
	if hex.EncodeToString(sum[:]) != body.SnapshotDigest {
		return ErrCorrupt
	}
	records := make(map[string]storedRecord, len(body.Records))
	for _, row := range body.Records {
		id := Identity{Entity: row.Entity, SourceID: row.SourceID}
		if _, exists := records[id.key()]; exists {
			return ErrCorrupt
		}
		records[id.key()] = storedRecord{
			identity: id, projection: append([]byte(nil), row.Projection...),
			posting: row.Posting, postingReason: row.PostingReason, reconciliation: row.Reconciliation,
			exportIDs: append([]string(nil), row.ExportIDs...),
		}
	}
	if digestRecords(records) != body.Preview.ContentDigest {
		return ErrCorrupt
	}
	if !closedPreview(body.Preview) {
		return ErrCorrupt
	}
	return nil
}

func closedPreview(preview Preview) bool {
	var none int
	return preview.SourceBinding == sourceBindingUnverified && !preview.CommitAllowed && preview.DomainWrites == none && preview.Authorization == authorizationNotEvaluated
}

func seal(key []byte, scope Scope, plain []byte) ([]byte, error) {
	return sealWith(key, scopeAAD(scope), plain)
}

func decodeSealed(key []byte, scope Scope, blob []byte) (durableBody, error) {
	plain, err := openWith(key, scopeAAD(scope), blob)
	if err != nil {
		return durableBody{}, err
	}
	var body durableBody
	if json.Unmarshal(plain, &body) != nil {
		return durableBody{}, ErrCorrupt
	}
	return body, nil
}

func sealWith(key, aad, plain []byte) ([]byte, error) {
	if len(key) != sha256.Size {
		return nil, ErrKeyUnavailable
	}
	block, err := aes.NewCipher(deriveKey(key))
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := aead.Seal(nil, nonce, plain, aad)
	var out []byte
	out = append(out, stagingMagic...)
	out = append(out, keyCheck(key)...)
	out = append(out, scopeCheck(key, aad)...)
	out = append(out, nonce...)
	out = append(out, sealed...)
	return out, nil
}

func openWith(key, aad, blob []byte) ([]byte, error) {
	if len(key) != sha256.Size {
		return nil, ErrKeyUnavailable
	}
	header := len(stagingMagic)
	scopeAt := header + sha256.Size
	nonceAt := scopeAt + sha256.Size
	if len(blob) < nonceAt || string(blob[:header]) != stagingMagic {
		return nil, ErrCorrupt
	}
	if !hmac.Equal(blob[header:scopeAt], keyCheck(key)) {
		return nil, ErrKeyUnavailable
	}
	if !hmac.Equal(blob[scopeAt:nonceAt], scopeCheck(key, aad)) {
		return nil, ErrScope
	}
	block, err := aes.NewCipher(deriveKey(key))
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	rest := blob[nonceAt:]
	if len(rest) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrCorrupt
	}
	plain, err := aead.Open(nil, rest[:aead.NonceSize()], rest[aead.NonceSize():], aad)
	if err != nil {
		return nil, ErrCorrupt
	}
	return plain, nil
}

func deriveKey(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("togavsu/portable-import/staging/aead"))
	return mac.Sum(nil)
}

func keyCheck(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("togavsu/portable-import/staging/key"))
	return mac.Sum(nil)
}

func scopeCheck(key, aad []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("togavsu/portable-import/staging/scope"))
	_, _ = mac.Write(aad)
	return mac.Sum(nil)
}

func scopeDigest(scope Scope) string {
	mac := sha256.New()
	_, _ = mac.Write(prefixed(scope.Owner))
	_, _ = mac.Write(prefixed(scope.Job))
	return hex.EncodeToString(mac.Sum(nil))
}

func prefixed(s string) []byte {
	out := binary.BigEndian.AppendUint64(nil, uint64(len(s)))
	return append(out, s...)
}

func scopeAAD(scope Scope) []byte {
	out := append([]byte(nil), "togavsu/portable-import/staging/v1"...)
	out = append(out, prefixed(scope.Owner)...)
	out = append(out, prefixed(scope.Job)...)
	return out
}

func scopeDirName(name string) bool {
	if len(name) != hex.EncodedLen(sha256.Size) {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func (r *Repository) cleanupDir(ctx context.Context, dir string, cutoff time.Time, historical Scope, resolved func(context.Context, string, string) (bool, error), noOutstanding func(context.Context) (bool, error)) (bool, bool, error) {
	at, published := markerTime(dir)
	if !published {
		at, published = publishedTime(dir)
	}
	if !published || at.Before(cutoff) {
		if blocked, err := r.keepUnauditedApproval(ctx, dir, historical, resolved, noOutstanding); err != nil || blocked {
			return false, false, err
		}
	}
	if published {
		if at.Before(cutoff) {
			if err := r.releaseExpiredDocumentPending(ctx, dir, resolved); err != nil {
				if !errors.Is(err, ErrDocumentApprovalIntentPending) {
					return false, false, err
				}
				if blocked, err := preserveUnknownApproval(ctx, noOutstanding); err != nil || blocked {
					return false, false, err
				}
			}
			if err := removeScopeDir(dir); err != nil {
				return false, false, err
			}
			return true, false, nil
		}
		removed, err := removeStaleScratch(dir, cutoff)
		return false, removed, err
	}
	removed, err := removeStaleScratch(dir, cutoff)
	if err != nil {
		return false, false, err
	}
	if !removed {
		return false, false, nil
	}
	empty, err := onlyLockRemains(dir)
	if err != nil {
		return false, true, err
	}
	if empty {
		if err := removeScopeDir(dir); err != nil {
			return false, true, err
		}
	}
	return false, true, nil
}

func (r *Repository) keepUnauditedApproval(ctx context.Context, dir string, scope Scope, resolved func(context.Context, string, string) (bool, error), noOutstanding func(context.Context) (bool, error)) (bool, error) {
	contact := checkContactApprovalRemoval(dir)
	document := checkDocumentApprovalRemoval(dir)
	if contact != nil && !errors.Is(contact, ErrApprovalAuditPending) {
		return false, contact
	}
	if document != nil && !errors.Is(document, ErrDocumentApprovalAuditPending) {
		return false, document
	}
	hasContact, hasDocument := contact != nil, document != nil
	var hasPendingContact, hasPendingDocument bool
	if resolved != nil || noOutstanding != nil {
		var err error
		hasContact, err = publishedApprovalExists(dir, fileContactApproval)
		if err != nil {
			return false, err
		}
		hasDocument, err = publishedApprovalExists(dir, fileDocumentApproval)
		if err != nil {
			return false, err
		}
		hasPendingContact, err = publishedApprovalExists(dir, fileContactApprovalPending)
		if err != nil {
			return false, err
		}
	}
	if noOutstanding != nil {
		var err error
		hasPendingDocument, err = publishedApprovalExists(dir, fileDocumentApprovalPending)
		if err != nil {
			return false, err
		}
	}
	if r.abandonContact != nil && resolved == nil && noOutstanding == nil {
		var err error
		hasPendingContact, err = publishedApprovalExists(dir, fileContactApprovalPending)
		if err != nil {
			return false, err
		}
	}
	if !hasContact && !hasDocument && !hasPendingContact && !hasPendingDocument {
		return false, nil
	}
	if scope.Owner == "" || resolved == nil && (hasContact || hasDocument || r.abandonContact == nil) {
		return preserveUnknownApproval(ctx, noOutstanding)
	}
	body, ok, err := r.publishedBody(scope)
	if errors.Is(err, ErrCorrupt) || errors.Is(err, ErrKeyUnavailable) || errors.Is(err, ErrScope) {
		return preserveUnknownApproval(ctx, noOutstanding)
	}
	if err != nil {
		return true, err
	}
	if !ok {
		return preserveUnknownApproval(ctx, noOutstanding)
	}
	for _, file := range []struct {
		name  string
		found bool
	}{{fileContactApproval, hasContact}, {fileContactApprovalPending, hasPendingContact}} {
		if !file.found {
			continue
		}
		seal, found, err := r.readContactApproval(scope, body.SnapshotDigest, file.name)
		if errors.Is(err, ErrCorrupt) {
			return preserveUnknownApproval(ctx, noOutstanding)
		}
		if err != nil || !found {
			return true, err
		}
		if resolved != nil {
			allowed, err := resolved(ctx, seal.IntentAuditID, seal.OutcomeAuditID)
			if err != nil {
				return true, err
			}
			if allowed {
				continue
			}
		}
		if file.name != fileContactApprovalPending || r.abandonContact == nil {
			return true, nil
		}
		if err := r.abandonContact(ctx, seal); err != nil {
			return true, err
		}
	}
	if hasDocument {
		seal, found, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApproval)
		if errors.Is(err, ErrCorrupt) {
			return preserveUnknownApproval(ctx, noOutstanding)
		}
		if err != nil || !found {
			return true, err
		}
		if allowed, err := resolved(ctx, seal.IntentAuditID, seal.OutcomeAuditID); err != nil || !allowed {
			return true, err
		}
	}
	return false, nil
}

func publishedApprovalExists(dir, name string) (bool, error) {
	_, err := os.Stat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// An unreadable or unidentifiable seal can expire once the active ledger
// establishes that there are no unresolved approval intents anywhere.
func preserveUnknownApproval(ctx context.Context, noOutstanding func(context.Context) (bool, error)) (bool, error) {
	if noOutstanding == nil {
		return true, nil
	}
	clear, err := noOutstanding(ctx)
	return !clear, err
}

func removeScopeDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return persistDir(filepath.Dir(dir))
}

func markerTime(dir string) (time.Time, bool) {
	path := filepath.Join(dir, fileCancelled)
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return stampTime(path, info.ModTime()), true
}

func publishedTime(dir string) (time.Time, bool) {
	info, err := os.Stat(filepath.Join(dir, filePublished))
	if err != nil {
		return time.Time{}, false
	}
	return stampTime(filepath.Join(dir, fileMeta), info.ModTime()), true
}

func stampTime(path string, fallback time.Time) time.Time {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	var stamp diskStamp
	if json.Unmarshal(raw, &stamp) != nil {
		return fallback
	}
	at, err := time.Parse(time.RFC3339Nano, stamp.At)
	if err != nil {
		return fallback
	}
	return at
}

func removeStaleScratch(dir string, cutoff time.Time) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	var removed bool
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (name != filePending && !strings.HasSuffix(name, stampPartialExt)) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return removed, err
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed = true
	}
	return removed, nil
}

func onlyLockRemains(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() != fileLock {
			return false, nil
		}
	}
	return true, nil
}

func writeStamp(dir, name, state string, at time.Time) error {
	raw, err := json.Marshal(diskStamp{State: state, At: at.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	tmp := path + stampPartialExt
	if err := removeIfExists(tmp); err != nil {
		return err
	}
	if err := writeNewFile(tmp, raw); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return persistDir(dir)
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fsModeFile)
	if err != nil {
		return err
	}
	n, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || n != len(data) || serr != nil || cerr != nil {
		_ = os.Remove(path)
	}
	if werr != nil {
		return werr
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	if serr != nil {
		return serr
	}
	return cerr
}

func lockDir(dir string) (func(), error) {
	return lockFile(filepath.Join(dir, fileLock))
}

// lockWaitObserver runs when a lock is already held, before this call waits.
// Tests use it to see that a contender has reached the exclusion.
var lockWaitObserver atomic.Value

type lockWaitFunc func()

// SetLockWaitObserver installs fn for the next contended repository lock.
// The returned function restores the previous observer. An uncontended lock
// does not call fn.
func SetLockWaitObserver(fn func()) func() {
	previous, _ := lockWaitObserver.Load().(lockWaitFunc)
	if fn == nil {
		fn = func() {}
	}
	lockWaitObserver.Store(lockWaitFunc(fn))
	return func() {
		if previous == nil {
			lockWaitObserver.Store(lockWaitFunc(func() {}))
			return
		}
		lockWaitObserver.Store(previous)
	}
}

func noteLockWait() {
	fn, _ := lockWaitObserver.Load().(lockWaitFunc)
	if fn != nil {
		fn()
	}
}

func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, fsModeFile)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if flockBusy(err) {
		noteLockWait()
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// ProvisionDirectory creates path beneath the deepest existing directory and
// syncs that anchor and every directory down through path. The anchor is
// recorded before any child is created. A later call, including one reached
// through a symlink or a directory beneath the recorded path, uses that
// record. A visible child is not treated as proof that its parent entry was
// synced. The walk does not continue above the anchor.
func ProvisionDirectory(path string) error {
	path, err := canonicalProvisionPath(path)
	if err != nil {
		return err
	}
	anchor, err := findProvisionAnchor(path)
	if err != nil {
		return err
	}
	if anchor != path {
		if err := recordProvisioned(anchor, path); err != nil {
			return err
		}
	}
	return mkdirDurable(path, anchor)
}

func canonicalProvisionPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	path = filepath.Clean(path)
	existing, err := deepestExisting(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)
	if existing == path {
		return resolved, nil
	}
	rel, err := filepath.Rel(existing, path)
	if err != nil {
		return "", err
	}
	if !withinOwned(existing, path) {
		return "", errors.New("portable import provision path escaped its anchor")
	}
	return filepath.Clean(filepath.Join(resolved, rel)), nil
}

func findProvisionAnchor(path string) (string, error) {
	existing, err := deepestExisting(path)
	if err != nil {
		return "", err
	}
	anchor := existing
	cur := existing
	for {
		claims, err := provisionRecord(cur)
		if err != nil {
			return "", err
		}
		branch := provisionBranch(cur, path)
		for _, claim := range claims {
			if branch != "" && branch == provisionBranch(cur, claim) {
				anchor = cur
				break
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return anchor, nil
		}
		cur = parent
	}
}

// Siblings below the same first child also depend on its entry in the anchor.
func provisionBranch(anchor, path string) string {
	if path == anchor || !withinOwned(anchor, path) {
		return ""
	}
	rel, err := filepath.Rel(anchor, path)
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(rel, string(filepath.Separator))
	return first
}

func deepestExisting(path string) (string, error) {
	cur := path
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("portable import data path %q is not a directory", cur)
			}
			return cur, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", errors.New("portable import data directory has no parent")
		}
		cur = parent
	}
}

func provisionRecord(dir string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, fileProvisionList))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("portable import provision anchor is invalid")
	}
	var claims []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		if !filepath.IsAbs(line) || line != filepath.Clean(line) {
			return nil, errors.New("portable import provision anchor is invalid")
		}
		resolved, err := canonicalProvisionPath(line)
		if err != nil {
			return nil, err
		}
		claims = append(claims, resolved)
	}
	if len(claims) == 0 {
		return nil, errors.New("portable import provision anchor is invalid")
	}
	return claims, nil
}

func recordProvisioned(anchor, path string) error {
	if !filepath.IsAbs(path) || strings.Contains(path, "\n") {
		return errors.New("portable import provision anchor is invalid")
	}
	unlock, err := lockFile(filepath.Join(anchor, fileProvisionList+".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	claims, err := provisionRecord(anchor)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		if claim == path {
			return persistDir(anchor)
		}
	}
	marker := filepath.Join(anchor, fileProvisionList)
	raw, err := os.ReadFile(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(raw) >= 1 && !strings.HasSuffix(string(raw), "\n") {
		raw = append(raw, '\n')
	}
	raw = append(raw, path...)
	raw = append(raw, '\n')
	tmp := marker + stampPartialExt
	if err := removeIfExists(tmp); err != nil {
		return err
	}
	if err := writeNewFile(tmp, raw); err != nil {
		return err
	}
	if err := os.Rename(tmp, marker); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return persistDir(anchor)
}

// mkdirDurable creates path and every missing directory below bound. bound is
// the highest owned directory this call may sync: the repository root for
// records inside it, or the repository root's parent when creating the root.
// Entries that already exist are synced again, parent before child, so a
// retry finishes a parent sync that failed after the directory was created.
// The walk stops at bound.
func mkdirDurable(path, bound string) error {
	path = filepath.Clean(path)
	bound = filepath.Clean(bound)
	if path != bound && !withinOwned(bound, path) {
		return fmt.Errorf("durable directory is outside its owned root")
	}
	info, err := os.Stat(bound)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("durable directory root %q is not a directory", bound)
	}
	if path != bound {
		rel, err := filepath.Rel(bound, path)
		if err != nil {
			return err
		}
		cur := bound
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if part == "" || part == "." {
				continue
			}
			cur = filepath.Join(cur, part)
			if _, err := os.Stat(cur); errors.Is(err, os.ErrNotExist) {
				if err := os.Mkdir(cur, fsModeDir); err != nil && !errors.Is(err, os.ErrExist) {
					return err
				}
			} else if err != nil {
				return err
			}
		}
	}
	return syncOwned(path, bound)
}

// syncOwned syncs bound and every directory from bound down through path.
// Parent directories are synced before their children. path must be bound or
// a directory inside it.
func syncOwned(path, bound string) error {
	var chain []string
	for cur := path; ; cur = filepath.Dir(cur) {
		chain = append(chain, cur)
		if cur == bound {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return errors.New("durable directory walk left the owned root")
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		if err := persistDir(chain[i]); err != nil {
			return err
		}
	}
	return nil
}

func withinOwned(bound, path string) bool {
	rel, err := filepath.Rel(bound, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	cerr := f.Close()
	if err != nil {
		return err
	}
	return cerr
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Owner-only directory and file modes. The widths are masked, which keeps
// them a mode calculation rather than a bare setting.
const (
	fsModeDir  = os.ModePerm & 0o700
	fsModeFile = os.ModePerm & 0o600
)
