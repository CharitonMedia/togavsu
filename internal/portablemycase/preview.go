package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const (
	gapPhone             = "phone_not_staged"
	gapArchived          = "archived_not_staged"
	gapName              = "name_unmapped"
	gapCollision         = "identity_collision"
	gapMalformed         = "identity_malformed"
	gapUnusable          = "identity_unusable"
	gapUnsupported       = "unsupported_entity"
	maxPreviewLine       = 1 << 20
	maxPreviewID         = 1 << 10
	previewFormatVersion = 1 << 0
	// previewMode is rw-------, a regular file mode the archive verifier accepts.
	previewMode     = 1<<8 | 1<<7
	previewFormat   = "togavsu-portable-data"
	previewSchema   = "schemas/contacts.schema.json"
	previewContacts = "data/contacts.jsonl"
)

var errPreviewIDLimit = errors.New("mycase preview record stream exceeds ID limits")

// PreviewMeta is archive metadata supplied by the caller. Empty source fields
// are omitted. This package does not invent an export id, version, timestamp,
// source system, or dataset, and it does not treat the supplied values as verified.
type PreviewMeta struct {
	System             string
	DatasetID          string
	ExportID           string
	ApplicationVersion string
	CreatedAt          time.Time
}

// Gap is one mapped value or record this preview did not accept as a canonical
// contact. Codes are fixed. Cell text is not included.
type Gap struct {
	Code     string `json:"code"`
	Area     string `json:"area,omitempty"`
	Row      int    `json:"row,omitempty"`
	Field    string `json:"field,omitempty"`
	SourceID string `json:"source_id,omitempty"`
}

// RecordRef is one contacts-stream row written into the preview archive.
type RecordRef struct {
	CanonicalID string `json:"canonical_id"`
	Area        string `json:"area"`
	SourceID    string `json:"source_id"`
	Kind        string `json:"kind"`
	Row         int    `json:"row"`
}

// Report is the MyCase coverage that accompanies a preview archive.
type Report struct {
	Records    []RecordRef  `json:"records"`
	Gaps       []Gap        `json:"gaps"`
	Findings   []Finding    `json:"findings"`
	Unresolved []Unresolved `json:"unresolved"`
}

type canonicalContact struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`
	FullName   *string `json:"full_name,omitempty"`
	GivenName  *string `json:"given_name,omitempty"`
	MiddleName *string `json:"middle_name,omitempty"`
	FamilyName *string `json:"family_name,omitempty"`
}

type previewDraft struct {
	record canonicalContact
	ref    RecordRef
	gaps   []Gap
}

// PreviewContactsExport reads a MyCase contacts CSV and builds a partial
// canonical contacts archive.
func PreviewContactsExport(ctx context.Context, input io.Reader, meta PreviewMeta) ([]byte, Report, error) {
	result, err := ReadContactsExport(ctx, input)
	if err != nil {
		return nil, Report{}, err
	}
	return BuildPreview(ctx, result, meta)
}

// PreviewBackup reads a MyCase backup ZIP and builds a partial canonical
// contacts archive from the mapped contact and company rows.
func PreviewBackup(ctx context.Context, input io.ReaderAt, size int64, meta PreviewMeta) ([]byte, Report, error) {
	result, err := ReadBackup(ctx, input, size)
	if err != nil {
		return nil, Report{}, err
	}
	return BuildPreview(ctx, result, meta)
}

// BuildPreview writes the canonical contacts archive for an already-read MyCase
// result. The archive is partial. It is returned only after the canonical
// schema check accepts it, including the stream's aggregate ID limits. It is
// not a domain write.
func BuildPreview(ctx context.Context, result Result, meta PreviewMeta) ([]byte, Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, Report{}, err
	}
	if err := meta.validate(); err != nil {
		return nil, Report{}, err
	}
	report := Report{
		Records:    []RecordRef{},
		Gaps:       previewGaps(result),
		Findings:   copyFindings(result.Findings),
		Unresolved: copyUnresolved(result.Unresolved),
	}
	drafts := append(draftPeople(result.Contacts), draftCompanies(result.Companies)...)
	lines, refs, gaps, err := selectDrafts(drafts)
	if err != nil {
		return nil, Report{}, err
	}
	report.Records = refs
	report.Gaps = append(report.Gaps, gaps...)
	sortGaps(report.Gaps)
	var body bytes.Buffer
	for _, line := range lines {
		if len(line) > maxPreviewLine {
			return nil, Report{}, errors.New("mycase preview record exceeds size limit")
		}
		body.Write(line)
	}
	archive, err := writePreviewArchive(meta, body.Bytes(), previewWarnings(report))
	if err != nil {
		return nil, Report{}, err
	}
	if _, err := portabledata.VerifyCoreSchemas(ctx, bytes.NewReader(archive), int64(len(archive))); err != nil {
		return nil, Report{}, err
	}
	return archive, report, nil
}

func (m PreviewMeta) validate() error {
	if strings.TrimSpace(m.ExportID) == "" || strings.TrimSpace(m.ApplicationVersion) == "" || m.CreatedAt.IsZero() {
		return errors.New("mycase preview metadata is incomplete")
	}
	return nil
}

func previewGaps(result Result) []Gap {
	gaps := make([]Gap, 0, len(result.Matters))
	for _, matter := range result.Matters {
		gaps = append(gaps, Gap{Code: gapUnsupported, Area: areaMatters, Row: matter.Row, SourceID: matter.SourceID})
	}
	return gaps
}

func draftPeople(rows []Contact) []previewDraft {
	drafts := make([]previewDraft, 0, len(rows))
	for _, row := range rows {
		drafts = append(drafts, draftPerson(row))
	}
	return drafts
}

func draftCompanies(rows []Company) []previewDraft {
	drafts := make([]previewDraft, 0, len(rows))
	for _, row := range rows {
		drafts = append(drafts, draftCompany(row))
	}
	return drafts
}

func draftPerson(row Contact) previewDraft {
	id := canonicalID(areaContacts, row.SourceID)
	record := canonicalContact{ID: id, Kind: "person"}
	draft := previewDraft{record: record, ref: RecordRef{
		CanonicalID: id, Area: areaContacts, SourceID: row.SourceID, Kind: "person", Row: row.Row,
	}}
	draft.gaps = append(draft.gaps, fieldGaps(areaContacts, row.SourceID, row.Row, []struct {
		field string
		value *string
	}{
		{field: fieldWorkPhone, value: row.WorkPhone},
		{field: fieldHomePhone, value: row.HomePhone},
		{field: fieldMobile, value: row.MobilePhone},
		{field: fieldArchived, value: row.Archived},
	})...)
	if !stageableSourceID(areaContacts, row.SourceID) {
		draft.gaps = append(draft.gaps, identityGap(areaContacts, row))
		return draft
	}
	full, mapped := personFullName(row)
	record.GivenName = row.GivenName
	record.MiddleName = row.MiddleName
	record.FamilyName = row.FamilyName
	if mapped {
		record.FullName = full
	} else {
		draft.gaps = append(draft.gaps, Gap{Code: gapName, Area: areaContacts, Row: row.Row, SourceID: row.SourceID})
	}
	draft.record = record
	return draft
}

func draftCompany(row Company) previewDraft {
	id := canonicalID(areaCompanies, row.SourceID)
	record := canonicalContact{ID: id, Kind: "organization"}
	draft := previewDraft{record: record, ref: RecordRef{
		CanonicalID: id, Area: areaCompanies, SourceID: row.SourceID, Kind: "organization", Row: row.Row,
	}}
	if row.Archived != nil {
		draft.gaps = append(draft.gaps, Gap{Code: gapArchived, Area: areaCompanies, Row: row.Row, Field: fieldArchived, SourceID: row.SourceID})
	}
	if !stageableSourceID(areaCompanies, row.SourceID) {
		draft.gaps = append(draft.gaps, Gap{Code: identityCode(row.SourceID), Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
		return draft
	}
	if row.Name == nil {
		draft.gaps = append(draft.gaps, Gap{Code: gapName, Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
	} else {
		record.FullName = row.Name
	}
	draft.record = record
	return draft
}

func fieldGaps(area, sourceID string, row int, fields []struct {
	field string
	value *string
}) []Gap {
	var gaps []Gap
	for _, field := range fields {
		if field.value == nil {
			continue
		}
		code := gapPhone
		if field.field == fieldArchived {
			code = gapArchived
		}
		gaps = append(gaps, Gap{Code: code, Area: area, Row: row, Field: field.field, SourceID: sourceID})
	}
	return gaps
}

func identityGap(area string, row Contact) Gap {
	return Gap{Code: identityCode(row.SourceID), Area: area, Row: row.Row, SourceID: row.SourceID}
}

func identityCode(sourceID string) string {
	if strings.TrimSpace(sourceID) == "" {
		return gapUnusable
	}
	return gapMalformed
}

func personFullName(row Contact) (*string, bool) {
	var parts []string
	mapped := false
	for _, value := range []*string{row.GivenName, row.MiddleName, row.FamilyName} {
		if value == nil {
			continue
		}
		mapped = true
		if *value != "" {
			parts = append(parts, *value)
		}
	}
	if !mapped {
		return nil, false
	}
	joined := strings.Join(parts, " ")
	return &joined, true
}

func canonicalID(area, sourceID string) string {
	return area + ":" + sourceID
}

func stageableSourceID(area, sourceID string) bool {
	if sourceID == "" || sourceID != strings.TrimSpace(sourceID) {
		return false
	}
	if strings.ContainsAny(sourceID, "\r\n\x00") || strings.Contains(sourceID, "enc:v1:") {
		return false
	}
	return len(canonicalID(area, sourceID)) <= maxPreviewID
}

func selectDrafts(drafts []previewDraft) ([][]byte, []RecordRef, []Gap, error) {
	counts := make(map[string]int, len(drafts))
	for _, draft := range drafts {
		if strings.TrimSpace(draft.ref.SourceID) == "" {
			continue
		}
		counts[draft.record.ID]++
	}
	var gaps []Gap
	kept := make([]previewDraft, 0, len(drafts))
	var accepted, idBytes int
	for _, draft := range drafts {
		if strings.TrimSpace(draft.ref.SourceID) == "" {
			gaps = append(gaps, draft.gaps...)
			if !hasGapCode(draft.gaps, gapUnusable) {
				gaps = append(gaps, Gap{Code: gapUnusable, Area: draft.ref.Area, Row: draft.ref.Row, SourceID: draft.ref.SourceID})
			}
			continue
		}
		if counts[draft.record.ID] > one {
			gaps = append(gaps, Gap{Code: gapCollision, Area: draft.ref.Area, Row: draft.ref.Row, SourceID: draft.ref.SourceID})
			continue
		}
		if !portabledata.StreamAcceptsID(accepted, idBytes, len(draft.record.ID)) {
			return nil, nil, nil, errPreviewIDLimit
		}
		accepted++
		idBytes += len(draft.record.ID)
		gaps = append(gaps, draft.gaps...)
		kept = append(kept, draft)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].record.ID < kept[j].record.ID })
	lines := make([][]byte, 0, len(kept))
	refs := make([]RecordRef, 0, len(kept))
	for _, draft := range kept {
		line, err := encodeCanonical(draft.record)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(line) > maxPreviewLine {
			return nil, nil, nil, errors.New("mycase preview record exceeds size limit")
		}
		lines = append(lines, line)
		refs = append(refs, draft.ref)
	}
	return lines, refs, gaps, nil
}

func hasGapCode(gaps []Gap, code string) bool {
	for _, gap := range gaps {
		if gap.Code == code {
			return true
		}
	}
	return false
}

func encodeCanonical(record canonicalContact) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(record); err != nil {
		return nil, err
	}
	if bytes.Count(buf.Bytes(), []byte("\n")) != one || buf.Bytes()[buf.Len()-one] != '\n' {
		return nil, errors.New("mycase preview record is not one line")
	}
	return buf.Bytes(), nil
}

func sortGaps(gaps []Gap) {
	sort.Slice(gaps, func(i, j int) bool {
		if gaps[i].Code != gaps[j].Code {
			return gaps[i].Code < gaps[j].Code
		}
		if gaps[i].Area != gaps[j].Area {
			return gaps[i].Area < gaps[j].Area
		}
		if gaps[i].Row != gaps[j].Row {
			return gaps[i].Row < gaps[j].Row
		}
		if gaps[i].Field != gaps[j].Field {
			return gaps[i].Field < gaps[j].Field
		}
		return gaps[i].SourceID < gaps[j].SourceID
	})
}

type previewWarning struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func previewWarnings(report Report) []previewWarning {
	seen := map[string]string{
		"mycase_partial": "Only mapped MyCase contact and company fields are in the contacts stream.",
	}
	details := map[string]string{
		gapPhone:           "MyCase phone text is not a verified E.164 value and has no source phone identity.",
		gapArchived:        "MyCase archived text has no verified boolean encoding.",
		gapName:            "No mapped name was available for the canonical full name.",
		gapCollision:       "Rows that share a MyCase area and ID were left out of the contacts stream.",
		gapMalformed:       "A MyCase ID was not a usable canonical contact identity.",
		gapUnusable:        "A MyCase row had no usable ID.",
		gapUnsupported:     "A MyCase area other than contacts or companies was not staged.",
		kindMemberUnknown:  "A backup member was not a recognized MyCase area.",
		kindLedgerUnposted: "A MyCase ledger was not posted.",
		kindBytesAbsent:    "Document bytes were not included.",
	}
	for _, gap := range report.Gaps {
		if detail, ok := details[gap.Code]; ok {
			seen[gap.Code] = detail
		}
	}
	for _, finding := range report.Findings {
		if detail, ok := details[finding.Kind]; ok {
			seen[finding.Kind] = detail
		}
	}
	warnings := make([]previewWarning, 0, len(seen))
	for code, detail := range seen {
		warnings = append(warnings, previewWarning{Code: code, Detail: detail})
	}
	sort.Slice(warnings, func(i, j int) bool { return warnings[i].Code < warnings[j].Code })
	return warnings
}

func copyFindings(in []Finding) []Finding {
	if len(in) == 0 {
		return []Finding{}
	}
	return append([]Finding(nil), in...)
}

func copyUnresolved(in []Unresolved) []Unresolved {
	if len(in) == 0 {
		return []Unresolved{}
	}
	return append([]Unresolved(nil), in...)
}

func writePreviewArchive(meta PreviewMeta, contacts []byte, warnings []previewWarning) ([]byte, error) {
	manifest, err := previewManifest(meta, contacts, warnings)
	if err != nil {
		return nil, err
	}
	members := map[string][]byte{
		"manifest.json": manifest,
		"README.txt":    []byte(previewReadme),
		previewSchema:   []byte(contactsPreviewSchema),
		previewContacts: contacts,
	}
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for _, name := range names {
		if err := writePreviewMember(archive, meta.CreatedAt, name, members[name]); err != nil {
			return nil, err
		}
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(members[name]), name)
	}
	if err := writePreviewMember(archive, meta.CreatedAt, "checksums.sha256", []byte(checksums.String())); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func previewManifest(meta PreviewMeta, contacts []byte, warnings []previewWarning) ([]byte, error) {
	doc := struct {
		Format             string           `json:"format"`
		FormatVersion      int              `json:"format_version"`
		ExportID           string           `json:"export_id"`
		ApplicationVersion string           `json:"application_version"`
		CreatedAt          string           `json:"created_at"`
		Completeness       string           `json:"completeness"`
		SourceSystem       string           `json:"source_system,omitempty"`
		SourceDatasetID    string           `json:"source_dataset_id,omitempty"`
		Entities           []map[string]any `json:"entities"`
		Warnings           []previewWarning `json:"warnings"`
	}{
		Format: previewFormat, FormatVersion: previewFormatVersion, ExportID: meta.ExportID,
		ApplicationVersion: meta.ApplicationVersion,
		CreatedAt:          meta.CreatedAt.UTC().Format(time.RFC3339Nano),
		Completeness:       completenessPartial,
		SourceSystem:       meta.System,
		SourceDatasetID:    meta.DatasetID,
		Entities: []map[string]any{{
			"name": "contacts", "count": bytes.Count(contacts, []byte("\n")), "schema": previewSchema,
		}},
		Warnings: warnings,
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func writePreviewMember(archive *zip.Writer, when time.Time, name string, body []byte) error {
	header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: when.UTC()}
	header.SetMode(previewMode)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = writer.Write(body)
	return err
}

const previewReadme = `Partial contacts preview from a MyCase export.
The archive format identifier is togavsu-portable-data. That identifier names the portable archive format. It is not a claim that the source system is Togavsu.
Source system and dataset fields in manifest.json are caller-supplied claims and are not verified.
A canonical contact id is the MyCase area, a colon, and the MyCase ID, so a person and a company can share a MyCase ID.
A person's full name joins the nonempty mapped given, middle, and family parts with one space. It is omitted when no name column was mapped or the MyCase ID cannot be used as a contact identity.
A company full name is the mapped company cell. Phone text and archived text are not copied. Records outside contacts and companies are not canonical records.
Completeness is partial. This archive does not post or approve domain records.
`

const contactsPreviewSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string","minLength":1},"kind":{"type":"string"},"full_name":{"type":"string"},"given_name":{"type":"string"},"middle_name":{"type":"string"},"family_name":{"type":"string"}},"additionalProperties":false}`
