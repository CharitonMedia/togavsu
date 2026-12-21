package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
)

// MaxProjectionBytes bounds the normalized record bytes and per-record export IDs for one upload.
const MaxProjectionBytes = 32 << 20

const (
	defaultMaxRecords      = 256 << 10
	defaultMaxFindings     = 1<<13 + 1<<10 + 1<<9 + 1<<8 + 1<<4
	defaultMaxMembers      = 256 << 10
	defaultMaxArchiveBytes = 32 << 20

	authorizationNotEvaluated = "not_evaluated"
	sourceBindingUnverified   = "unverified"
	declarationPassed         = "passed"
	recordShapePassed         = "passed"
	recordShapeFindings       = "findings"
	schemaKeywordsNotApplied  = "not_applied"
)

// errJobScope is returned when a second archive is offered to a job that has
// no verified source binding. The error carries no staged record contents.
var errJobScope = errors.New("unverified staging job already has an archive")

// beforePublish runs with the store lock held, after the next job is built and
// before it replaces the published job. Tests use it to cancel in that window.
var beforePublish = func(ctx context.Context) error { return ctx.Err() }

// Store holds accepted portable records in process memory.
//
// ponytail: ceiling: the job and its projections live only in this process, so a
// restart drops them and they are not encrypted at rest. Upgrade path: Repository
// persists the verified snapshot and preview with the core field key. trigger: a
// caller still uses Store and must resume that preview after the process exits.
type Store struct {
	mu sync.Mutex

	// job is published only after the snapshot is verified and the caller is
	// still active. It stays internal until a verified binding exists.
	job                *stagingJob
	maxRecords         int
	maxProjectionBytes int
	maxFindings        int
	maxMembers         int
	maxArchiveBytes    int
}

type stagingJob struct {
	snapshot       string
	records        map[string]storedRecord
	claimedSystem  string
	claimedDataset string
	exportID       string
}

type storedRecord struct {
	identity       Identity
	projection     []byte
	posting        string
	postingReason  string
	reconciliation string
	exportIDs      []string
}

type limits struct {
	records         int
	projectionBytes int
	findings        int
	members         int
	archiveBytes    int
}

// Identity is the record identity inside one staging job. A self-declared
// source system or dataset is not part of it and is not an authorized binding.
type Identity struct {
	Entity   string `json:"entity"`
	SourceID string `json:"source_id"`
}

func (id Identity) key() string {
	return id.Entity + "\x00" + id.SourceID
}

func lessIdentity(a, b Identity) bool {
	if rank, other := entityRank(a.Entity), entityRank(b.Entity); rank != other {
		return rank < other
	}
	if a.Entity != b.Entity {
		return a.Entity < b.Entity
	}
	return a.SourceID < b.SourceID
}

const allocationsMatch = "allocations_match"

// StagedRecord is the caller-visible result for one source record. The
// projection stays in the job and is not returned here.
// For payments, allocations_match means only that the allocations in the
// archive match its payment amount. Independent reconciliation is pending.
type StagedRecord struct {
	Identity       Identity `json:"identity"`
	SourceRow      uint64   `json:"source_row,omitempty"`
	SourceArea     string   `json:"source_area,omitempty"`
	Disposition    string   `json:"disposition"`
	Posting        string   `json:"posting"`
	PostingReason  string   `json:"posting_reason,omitempty"`
	Reconciliation string   `json:"reconciliation,omitempty"`
	ExportIDs      []string `json:"export_ids"`
}

// Finding is one record-shape exception. Messages are fixed and do not include
// archive paths or unrecognized source text.
type Finding struct {
	Code                 string `json:"code"`
	MissingDocumentBytes bool   `json:"missing_document_bytes,omitempty"`
	Entity               string `json:"entity,omitempty"`
	SourceID             string `json:"source_id,omitempty"`
	SourceRow            uint64 `json:"source_row,omitempty"`
	SourceArea           string `json:"source_area,omitempty"`
	Message              string `json:"message"`
}

// EntityCoverage is the declared stream compared with what this slice could stage.
type EntityCoverage struct {
	Entity   string `json:"entity"`
	Declared uint64 `json:"declared"`
	Ready    uint64 `json:"ready"`
	Held     uint64 `json:"held"`
	Status   string `json:"status"`
}

// Preview is the caller-visible result of one stage attempt. DeclarationCheck
// reports VerifyCoreSchemas. RecordShapeCheck reports this package's shape
// findings. Claimed source fields are not a binding. ContentDigest identifies
// the published job and does not include record projections. DomainWrites is
// always 0 and CommitAllowed is always false.
type Preview struct {
	ClaimedSourceSystem    string           `json:"claimed_source_system,omitempty"`
	ClaimedSourceDatasetID string           `json:"claimed_source_dataset_id,omitempty"`
	SourceBinding          string           `json:"source_binding"`
	ExportID               string           `json:"export_id"`
	Completeness           string           `json:"completeness"`
	DeclarationCheck       string           `json:"declaration_check"`
	RecordShapeCheck       string           `json:"record_shape_check"`
	SchemaKeywords         string           `json:"schema_keywords"`
	Coverage               []EntityCoverage `json:"coverage"`
	Records                []StagedRecord   `json:"records"`
	Findings               []Finding        `json:"findings"`
	NativeFindings         []Finding        `json:"native_findings,omitempty"`
	ExcludedModuleMembers  int              `json:"excluded_module_members"`
	IgnoredTabularViews    int              `json:"ignored_tabular_views"`
	ContentDigest          string           `json:"content_digest"`
	DomainWrites           int              `json:"domain_writes"`
	CommitAllowed          bool             `json:"commit_allowed"`
	ReviewBlocked          bool             `json:"review_blocked"`
	Authorization          string           `json:"authorization"`
}

// NewStore returns an empty in-memory stage store with the default bounds.
func NewStore() *Store {
	return &Store{
		maxRecords:         defaultMaxRecords,
		maxProjectionBytes: MaxProjectionBytes,
		maxFindings:        defaultMaxFindings,
		maxMembers:         defaultMaxMembers,
		maxArchiveBytes:    defaultMaxArchiveBytes,
	}
}

func (s *Store) currentLimits() limits {
	return limits{s.maxRecords, s.maxProjectionBytes, s.maxFindings, s.maxMembers, s.maxArchiveBytes}
}

// Stage copies archive once, checks that snapshot, and publishes one job.
// A later call with the same snapshot reports the job unchanged. A different
// snapshot is refused until a verified binding exists. Cancellation before
// publication leaves the published job unchanged.
func (s *Store) Stage(ctx context.Context, archive io.ReaderAt, size int64) (Preview, error) {
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	lim := s.currentLimits()
	snapshot, err := snapshotArchive(ctx, archive, size, int64(lim.archiveBytes))
	if err != nil {
		return Preview{}, err
	}
	parsed, err := readArchive(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), lim)
	if err != nil {
		return Preview{}, err
	}
	sum := sha256.Sum256(snapshot)
	parsed.snapshotDigest = hex.EncodeToString(sum[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	return s.apply(ctx, parsed, lim)
}

func snapshotArchive(ctx context.Context, archive io.ReaderAt, size, max int64) ([]byte, error) {
	if size < int64(0) || size > max {
		return nil, fmt.Errorf("portable import archive limit exceeded")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	var got int64
	for got < size {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := archive.ReadAt(buf[got:], got)
		got += int64(n)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if got == size {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
		if n == int(0) {
			return nil, io.ErrUnexpectedEOF
		}
	}
	return buf, nil
}

func (s *Store) apply(ctx context.Context, in parsedArchive, lim limits) (Preview, error) {
	if s.job != nil && s.job.snapshot != in.snapshotDigest {
		return Preview{}, errJobScope
	}
	disposition := "unchanged"
	records := map[string]storedRecord{}
	var built *stagingJob
	if s.job != nil {
		records = s.job.records
	} else {
		job, err := newJob(in, lim)
		if err != nil {
			return Preview{}, err
		}
		built = job
		records = job.records
		disposition = "inserted"
	}
	preview := publicPreview(in, records, disposition)
	preview.Findings = appendFindings(make([]Finding, 0), lim.findings, preview.Findings...)
	if built != nil {
		if err := ctx.Err(); err != nil {
			return Preview{}, err
		}
		if err := beforePublish(ctx); err != nil {
			return Preview{}, err
		}
		s.job = built
	}
	return preview, nil
}

func newJob(in parsedArchive, lim limits) (*stagingJob, error) {
	records := make(map[string]storedRecord, len(in.open))
	var total int
	for _, row := range in.open {
		if len(records)+1 > lim.records {
			return nil, fmt.Errorf("portable import record limit exceeded")
		}
		total += len(row.projection)
		if total > lim.projectionBytes {
			return nil, fmt.Errorf("portable import projection limit exceeded")
		}
		id := Identity{row.entity, row.sourceID}
		records[id.key()] = storedRecord{
			identity: id, projection: bytes.Clone(row.projection),
			posting: row.posting, postingReason: row.postingReason, reconciliation: row.reconciliation,
			exportIDs: []string{in.exportID},
		}
	}
	return &stagingJob{
		snapshot: in.snapshotDigest, records: records,
		claimedSystem: in.system, claimedDataset: in.dataset, exportID: in.exportID,
	}, nil
}

// appendFindings bounds diagnostics independently of record eligibility.
func appendFindings(existing []Finding, limit int, added ...Finding) []Finding {
	var none int
	if limit <= none {
		return existing
	}
	remaining := limit - len(existing)
	if len(added) <= remaining {
		return append(existing, added...)
	}
	if remaining > none {
		existing = append(existing, added[:remaining]...)
	}
	existing[len(existing)-1] = Finding{Code: "findings_truncated"}
	return existing
}

func publicPreview(in parsedArchive, records map[string]storedRecord, readyDisposition string) Preview {
	findings := make([]Finding, 0, len(in.findings)+len(in.held)+len(in.manifestFindings))
	for _, finding := range in.findings {
		if row := knownDependency(finding.Entity, finding.SourceID, in.open, in.held); row != nil {
			finding.SourceRow = row.sourceRow
		}
		finding.Message = shapeMessage(finding.Code)
		findings = append(findings, finding)
	}
	staged := make([]StagedRecord, 0, len(in.open)+len(in.held))
	for _, row := range sortedDecoded(in.open) {
		staged = append(staged, publicRecord(row, readyDisposition, []string{in.exportID}))
	}
	for _, row := range sortedDecoded(in.held) {
		staged = append(staged, publicRecord(row, "held", []string{in.exportID}))
		if row.holdCode != "" && row.holdCode != "unsupported_entity" {
			findings = append(findings, Finding{Code: row.holdCode, Entity: row.entity, SourceID: row.sourceID, SourceRow: row.sourceRow, MissingDocumentBytes: row.holdCode == "missing_dependency" && row.missingDocumentBytes, Message: shapeMessage(row.holdCode)})
		}
	}
	shape := recordShapePassed
	blocked := len(findings) > 0
	if blocked {
		shape = recordShapeFindings
	}
	findings = append(findings, in.manifestFindings...)
	sort.Slice(staged, func(i, j int) bool { return lessIdentity(staged[i].Identity, staged[j].Identity) })
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Code != findings[j].Code {
			return findings[i].Code < findings[j].Code
		}
		if findings[i].Entity != findings[j].Entity {
			return findings[i].Entity < findings[j].Entity
		}
		if findings[i].SourceID != findings[j].SourceID {
			return findings[i].SourceID < findings[j].SourceID
		}
		return findings[i].Message < findings[j].Message
	})
	preview := Preview{
		ClaimedSourceSystem: in.system, ClaimedSourceDatasetID: in.dataset,
		SourceBinding: sourceBindingUnverified, ExportID: in.exportID, Completeness: in.completeness,
		DeclarationCheck: declarationPassed, RecordShapeCheck: shape, SchemaKeywords: schemaKeywordsNotApplied,
		Coverage: append([]EntityCoverage(nil), in.coverage...), Records: staged, Findings: findings,
		ExcludedModuleMembers: in.moduleCount, IgnoredTabularViews: in.tableCount,
		ContentDigest: digestRecords(records), DomainWrites: int(0), CommitAllowed: false,
		ReviewBlocked: blocked, Authorization: authorizationNotEvaluated,
	}
	if preview.Coverage == nil {
		preview.Coverage = []EntityCoverage{}
	}
	if preview.Records == nil {
		preview.Records = []StagedRecord{}
	}
	if preview.Findings == nil {
		preview.Findings = []Finding{}
	}
	return preview
}

func publicRecord(row *decoded, disposition string, exportIDs []string) StagedRecord {
	ids := append([]string(nil), exportIDs...)
	if ids == nil {
		ids = []string{}
	}
	return StagedRecord{
		Identity: Identity{row.entity, row.sourceID}, Disposition: disposition, SourceRow: row.sourceRow,
		Posting: row.posting, PostingReason: row.postingReason, Reconciliation: row.reconciliation,
		ExportIDs: ids,
	}
}

func shapeMessage(code string) string {
	switch code {
	case "source_offline":
		return "a requested contact source was unavailable"
	case "unavailable_identifier":
		return "a contact identifier could not be exported"
	case "unavailable_contact_history":
		return "some contact history could not be exported"
	case "unsupported_category":
		return "the exporter omitted a requested category"
	case "basic_contacts_only":
		return "the contacts download omits related records and document bytes"
	case "omitted_dependency":
		return "the export does not contain matter-party relationships"
	case "unreconciled_source":
		return "the exporter did not reconcile practice records"
	case "stale_current_version":
		return "the file points to an older version even though a newer version is present"
	case "unexpected_document_bytes":
		return "the archive includes document bytes marked for exclusion or quarantine"
	case "malformed_record":
		return "record does not match the staged shape"
	case "unsupported_field":
		return "record has a field that is not staged"
	case "unsupported_entity":
		return "core entity is not staged"
	case "missing_dependency":
		return "a required dependency is missing"
	case "invalid_dependency":
		return "a required dependency does not match the referring record"
	case "dependency_held":
		return "a required dependency is staged but unavailable"
	case "withheld_required_reference":
		return "a required reference is withheld"
	case "checksum_mismatch":
		return "file version checksum does not match"
	case "size_mismatch":
		return "file version size does not match"
	case "invalid_refund_amount":
		return "a completed refund lacks a valid positive amount"
	case "reconciliation_mismatch":
		return "financial records do not reconcile"
	case "unsupported_posting":
		return "record cannot be posted by the current destination path"
	case "partial_payment_discloses_total":
		return "partial payment included an amount that was not staged"
	case "module_data_excluded":
		return "module members were excluded from core staging"
	case "unreferenced_document":
		return "a document member is not referenced by a staged file version"
	default:
		return "record was not staged"
	}
}

func digestRecords(records map[string]storedRecord) string {
	rows := make([]storedRecord, 0, len(records))
	for _, row := range records {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return lessIdentity(rows[i].identity, rows[j].identity) })
	hash := sha256.New()
	for _, row := range rows {
		hash.Write([]byte(row.identity.Entity))
		hash.Write([]byte{byte(0)})
		hash.Write([]byte(row.identity.SourceID))
		hash.Write([]byte{byte(0)})
		hash.Write(row.projection)
		hash.Write([]byte{'\n'})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
