package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"
)

const (
	defaultMaxRecords         = 256 << 10
	defaultMaxProjectionBytes = 32 << 20
	defaultMaxFindings        = 10000
	defaultMaxMembers         = 256 << 10
	defaultMaxExportAttempts  = 32

	authorizationNotEvaluated  = "not_evaluated"
	schemaValidationNotApplied = "not_applied"
)

// Store holds accepted portable records in process memory.
//
// ponytail: ceiling: a restart drops accepted identities, so rerun safety holds
// only inside this process. Upgrade path: persist identity, canonical projection,
// and export attempts in core-owned storage. trigger: the commit slice has to
// resume a preview after the process exits.
type Store struct {
	mu sync.Mutex

	records            map[string]storedRecord
	maxRecords         int
	maxProjectionBytes int
	maxFindings        int
	maxMembers         int
	maxExportAttempts  int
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
	exportAttempts  int
}

// Identity is the stable import identity. The archive export ID is an attempt,
// not part of the identity.
type Identity struct {
	SourceSystem    string `json:"source_system,omitempty"`
	SourceDatasetID string `json:"source_dataset_id,omitempty"`
	Entity          string `json:"entity"`
	SourceID        string `json:"source_id"`
}

func (id Identity) key() string {
	return id.SourceSystem + "\x00" + id.SourceDatasetID + "\x00" + id.Entity + "\x00" + id.SourceID
}

func lessIdentity(a, b Identity) bool {
	if rank, other := entityRank(a.Entity), entityRank(b.Entity); rank != other {
		return rank < other
	}
	if a.Entity != b.Entity {
		return a.Entity < b.Entity
	}
	if a.SourceID != b.SourceID {
		return a.SourceID < b.SourceID
	}
	if a.SourceSystem != b.SourceSystem {
		return a.SourceSystem < b.SourceSystem
	}
	return a.SourceDatasetID < b.SourceDatasetID
}

// StagedRecord is one source record in a preview. Held and conflict records are
// reported here and are not inserted. Posting blocked means this slice did not
// post the record.
type StagedRecord struct {
	Identity       Identity        `json:"identity"`
	Disposition    string          `json:"disposition"`
	Projection     json.RawMessage `json:"projection,omitempty"`
	Posting        string          `json:"posting"`
	PostingReason  string          `json:"posting_reason,omitempty"`
	Reconciliation string          `json:"reconciliation,omitempty"`
	ExportIDs      []string        `json:"export_ids"`
}

// Finding is one explicit staging exception. Field values that were refused are
// not copied into the message.
type Finding struct {
	Code     string `json:"code"`
	Entity   string `json:"entity,omitempty"`
	SourceID string `json:"source_id,omitempty"`
	Message  string `json:"message"`
}

// EntityCoverage is the declared stream compared with what this slice could stage.
type EntityCoverage struct {
	Entity   string `json:"entity"`
	Declared uint64 `json:"declared"`
	Ready    uint64 `json:"ready"`
	Held     uint64 `json:"held"`
	Status   string `json:"status"`
}

// Preview is the result of one stage attempt. ContentDigest covers accepted
// store contents after the attempt, so an identical rerun keeps the same digest.
// DomainWrites is always 0 and CommitAllowed is always false.
type Preview struct {
	SourceSystem        string           `json:"source_system,omitempty"`
	SourceDatasetID     string           `json:"source_dataset_id,omitempty"`
	ExportID            string           `json:"export_id"`
	Completeness        string           `json:"completeness"`
	Coverage            []EntityCoverage `json:"coverage"`
	Records             []StagedRecord   `json:"records"`
	Findings            []Finding        `json:"findings"`
	ExcludedModulePaths []string         `json:"excluded_module_paths"`
	IgnoredTabularViews []string         `json:"ignored_tabular_views"`
	SchemaValidation    string           `json:"schema_validation"`
	ContentDigest       string           `json:"content_digest"`
	DomainWrites        int              `json:"domain_writes"`
	CommitAllowed       bool             `json:"commit_allowed"`
	ReviewBlocked       bool             `json:"review_blocked"`
	Authorization       string           `json:"authorization"`
}

// NewStore returns an empty in-memory stage store with the default bounds.
func NewStore() *Store {
	return &Store{
		records:            map[string]storedRecord{},
		maxRecords:         defaultMaxRecords,
		maxProjectionBytes: defaultMaxProjectionBytes,
		maxFindings:        defaultMaxFindings,
		maxMembers:         defaultMaxMembers,
		maxExportAttempts:  defaultMaxExportAttempts,
	}
}

func (s *Store) currentLimits() limits {
	return limits{s.maxRecords, s.maxProjectionBytes, s.maxFindings, s.maxMembers, s.maxExportAttempts}
}

// Stage verifies the archive and merges supported records into the store.
// Verification failures, cancellation, and bound failures leave the store unchanged.
func (s *Store) Stage(ctx context.Context, archive io.ReaderAt, size int64) (Preview, error) {
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	lim := s.currentLimits()
	parsed, err := readArchive(ctx, archive, size, lim)
	if err != nil {
		return Preview{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply(parsed, lim)
}

func (s *Store) apply(in parsedArchive, lim limits) (Preview, error) {
	next := cloneRecords(s.records)
	findings := append([]Finding(nil), in.findings...)
	records := make([]StagedRecord, 0, len(in.open)+len(in.held))
	if in.provenanceOK {
		for _, row := range sortedDecoded(in.open) {
			staged, extra, err := mergeRecord(next, row, in, lim)
			if err != nil {
				return Preview{}, err
			}
			if extra != nil {
				findings = append(findings, *extra)
			}
			records = append(records, staged)
		}
		if len(next) > lim.records {
			return Preview{}, fmt.Errorf("portable import record limit exceeded")
		}
		if storedProjectionBytes(next) > lim.projectionBytes {
			return Preview{}, fmt.Errorf("portable import projection limit exceeded")
		}
	} else {
		for _, row := range sortedDecoded(in.open) {
			records = append(records, previewRecord(row, in, "held", []string{in.exportID}))
		}
	}
	for _, row := range sortedDecoded(in.held) {
		records = append(records, previewRecord(row, in, "held", []string{in.exportID}))
		if row.holdCode != "" {
			findings = append(findings, Finding{Code: row.holdCode, Entity: row.entity, SourceID: row.sourceID, Message: row.holdMessage})
		}
	}
	if len(findings) > lim.findings {
		return Preview{}, fmt.Errorf("portable import finding limit exceeded")
	}
	if in.provenanceOK {
		s.records = next
	}
	sort.Slice(records, func(i, j int) bool { return lessIdentity(records[i].Identity, records[j].Identity) })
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
		ExportID:            in.exportID,
		Completeness:        in.completeness,
		Coverage:            append([]EntityCoverage(nil), in.coverage...),
		Records:             records,
		Findings:            findings,
		ExcludedModulePaths: append([]string(nil), in.modules...),
		IgnoredTabularViews: append([]string(nil), in.tables...),
		SchemaValidation:    schemaValidationNotApplied,
		ContentDigest:       digestRecords(s.records),
		DomainWrites:        0,
		CommitAllowed:       false,
		ReviewBlocked:       len(findings) > 0,
		Authorization:       authorizationNotEvaluated,
	}
	if in.provenanceOK {
		preview.SourceSystem = in.system
		preview.SourceDatasetID = in.dataset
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
	if preview.ExcludedModulePaths == nil {
		preview.ExcludedModulePaths = []string{}
	}
	if preview.IgnoredTabularViews == nil {
		preview.IgnoredTabularViews = []string{}
	}
	return preview, nil
}

func mergeRecord(next map[string]storedRecord, row *decoded, in parsedArchive, lim limits) (StagedRecord, *Finding, error) {
	id := Identity{in.system, in.dataset, row.entity, row.sourceID}
	existing, ok := next[id.key()]
	if !ok {
		if len(next)+1 > lim.records {
			return StagedRecord{}, nil, fmt.Errorf("portable import record limit exceeded")
		}
		stored := storedRecord{
			identity: id, projection: bytes.Clone(row.projection),
			posting: row.posting, postingReason: row.postingReason, reconciliation: row.reconciliation,
			exportIDs: []string{in.exportID},
		}
		next[id.key()] = stored
		return previewRecord(row, in, "inserted", stored.exportIDs), nil, nil
	}
	if bytes.Equal(existing.projection, row.projection) {
		exports, remembered := rememberExport(existing.exportIDs, in.exportID, lim.exportAttempts)
		if remembered {
			existing.exportIDs = exports
			next[id.key()] = existing
		}
		staged := previewRecord(row, in, "unchanged", existing.exportIDs)
		if !remembered {
			return staged, &Finding{Code: "attempt_limit", Entity: row.entity, SourceID: row.sourceID, Message: "export attempt was not recorded"}, nil
		}
		return staged, nil, nil
	}
	shown := *row
	shown.projection = existing.projection
	shown.posting = existing.posting
	shown.postingReason = existing.postingReason
	shown.reconciliation = existing.reconciliation
	finding := Finding{Code: "conflicting_rerun", Entity: row.entity, SourceID: row.sourceID, Message: "source identity is already staged with a different projection"}
	return previewRecord(&shown, in, "conflict", existing.exportIDs), &finding, nil
}

func rememberExport(ids []string, id string, limit int) ([]string, bool) {
	for _, existing := range ids {
		if existing == id {
			return ids, true
		}
	}
	if len(ids) >= limit {
		return ids, false
	}
	next := append(append([]string(nil), ids...), id)
	sort.Strings(next)
	return next, true
}

func previewRecord(row *decoded, in parsedArchive, disposition string, exportIDs []string) StagedRecord {
	ids := append([]string(nil), exportIDs...)
	if ids == nil {
		ids = []string{}
	}
	var projection json.RawMessage
	if len(row.projection) > 0 {
		projection = json.RawMessage(bytes.Clone(row.projection))
	}
	return StagedRecord{
		Identity:       Identity{in.system, in.dataset, row.entity, row.sourceID},
		Disposition:    disposition,
		Projection:     projection,
		Posting:        row.posting,
		PostingReason:  row.postingReason,
		Reconciliation: row.reconciliation,
		ExportIDs:      ids,
	}
}

func cloneRecords(in map[string]storedRecord) map[string]storedRecord {
	out := make(map[string]storedRecord, len(in))
	for key, row := range in {
		row.projection = bytes.Clone(row.projection)
		row.exportIDs = append([]string(nil), row.exportIDs...)
		out[key] = row
	}
	return out
}

func storedProjectionBytes(records map[string]storedRecord) int {
	total := 0
	for _, row := range records {
		total += len(row.projection)
	}
	return total
}

func digestRecords(records map[string]storedRecord) string {
	rows := make([]storedRecord, 0, len(records))
	for _, row := range records {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return lessIdentity(rows[i].identity, rows[j].identity) })
	hash := sha256.New()
	for _, row := range rows {
		hash.Write([]byte(row.identity.SourceSystem))
		hash.Write([]byte{0})
		hash.Write([]byte(row.identity.SourceDatasetID))
		hash.Write([]byte{0})
		hash.Write([]byte(row.identity.Entity))
		hash.Write([]byte{0})
		hash.Write([]byte(row.identity.SourceID))
		hash.Write([]byte{0})
		hash.Write(row.projection)
		hash.Write([]byte{'\n'})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
