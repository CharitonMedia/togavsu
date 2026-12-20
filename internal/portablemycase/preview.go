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
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

const (
	gapPhone             = "phone_not_staged"
	gapArchived          = "archived_not_staged"
	gapName              = "name_unmapped"
	gapInvalidName       = "name_invalid"
	gapCollision         = "identity_collision"
	gapMalformed         = "identity_malformed"
	gapUnusable          = "identity_unusable"
	gapUnsupported       = "unsupported_entity"
	gapTitle             = "matter_title_unavailable"
	gapTitleInvalid      = "matter_title_invalid"
	gapPracticeArea      = "matter_practice_area_unavailable"
	gapClient            = "matter_client_unavailable"
	gapParty             = "party_link_unestablished"
	maxPreviewLine       = 1 << 20
	maxPreviewID         = 1 << 10
	maxMatterText        = 1 << 10
	previewFormatVersion = 1 << 0
	// previewMode is rw-------, a regular file mode the archive verifier accepts.
	previewMode         = 1<<8 | 1<<7
	previewFormat       = "togavsu-portable-data"
	previewSchema       = "schemas/contacts.schema.json"
	previewContacts     = "data/contacts.jsonl"
	previewMatterSchema = "schemas/matters.schema.json"
	previewMatters      = "data/matters.jsonl"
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
	SourceUploadSHA256 string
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

// UploadProblem explains why a diagnostic preview cannot be staged for approval.
// Report text stays fixed and never includes source values or file names.
func (r Report) UploadProblem() string {
	const identityProblem = "MyCase records must have usable, unique source IDs."
	for _, finding := range r.Findings {
		switch finding.Kind {
		case kindNoHeader, kindMalformed, kindRowWidth, kindParseStopped, kindHeaderNotUTF8:
			return "The MyCase export contains an unreadable CSV or a row that does not match its header."
		case kindIDColumnMissing, kindIDMissing, kindIDRepeated:
			return identityProblem
		case kindMemberNotCSV:
			switch finding.Area {
			case areaContacts, areaCompanies, areaMatters:
				return "A contacts, companies, or cases member in the MyCase backup is not a CSV."
			}
		case kindHeaderAmbiguous, kindCellNotUTF8:
			switch finding.Field {
			case fieldSourceID:
				return identityProblem
			case fieldGivenName, fieldMiddleName, fieldFamilyName, fieldName:
				return "A MyCase contact or company name is ambiguous or unreadable."
			}
		}
	}
	for _, gap := range r.Gaps {
		switch gap.Code {
		case gapCollision, gapMalformed, gapUnusable:
			return identityProblem
		case gapName:
			return "MyCase contacts and companies must have a nonblank name."
		case gapInvalidName:
			return "A MyCase contact or company name contains unsupported text."
		case gapBundleLayout:
			return "Each file in a MyCase documents bundle must sit under a folder named for its MyCase case ID, as <MyCase case ID>/<file name>, with a usable case ID and file name."
		case gapBundleDuplicate:
			return "A MyCase documents bundle lists the same file path twice."
		case gapBundleList:
			return "The togavsu-case-folders.csv list in a MyCase documents bundle must have the header MyCase ID,Folder and one row per top folder, each with a usable MyCase ID."
		}
	}
	if len(r.Records) == 0 {
		return "The upload contains no supported MyCase records."
	}
	return ""
}

type canonicalContact struct {
	ID                     string   `json:"id"`
	Kind                   string   `json:"kind"`
	FullName               *string  `json:"full_name,omitempty"`
	GivenName              *string  `json:"given_name,omitempty"`
	MiddleName             *string  `json:"middle_name,omitempty"`
	FamilyName             *string  `json:"family_name,omitempty"`
	UnresolvedSourceFields []string `json:"unresolved_source_fields,omitempty"`
}

// canonicalMatter is one staged case. Title is the Case/Matter Name and
// PracticeArea the source Practice Area label, both trimmed source text and
// omitted when unavailable. The MyCase cases export has no verified client
// column, so Client is always the withheld reference: the staged matter
// rules require one, and no client is invented or linked.
type canonicalMatter struct {
	ID           string           `json:"id"`
	Title        *string          `json:"title,omitempty"`
	Client       *withheldContact `json:"client,omitempty"`
	PracticeArea *string          `json:"practice_area,omitempty"`
}

type withheldContact struct {
	Entity   string `json:"entity"`
	Withheld bool   `json:"withheld"`
	Reason   string `json:"reason"`
}

// matterClientWithheld is the withheld-client reason on every staged MyCase
// matter.
const matterClientWithheld = portableimport.MyCaseClientUnavailable

func withheldClient() *withheldContact {
	return &withheldContact{Entity: areaContacts, Withheld: true, Reason: matterClientWithheld}
}

type previewDraft struct {
	record canonicalContact
	ref    RecordRef
	gaps   []Gap
}

type matterDraft struct {
	id           string
	title        *string
	practiceArea *string
	ref          RecordRef
	gaps         []Gap
}

// PreviewContactsExport reads a MyCase contacts CSV and builds a partial
// canonical archive.
func PreviewContactsExport(ctx context.Context, input io.Reader, meta PreviewMeta) ([]byte, Report, error) {
	result, err := ReadContactsExport(ctx, input)
	if err != nil {
		return nil, Report{}, err
	}
	return BuildPreview(ctx, result, meta)
}

// PreviewCasesExport reads a MyCase cases CSV and builds a partial canonical
// archive. A case is staged by MyCase ID with its Case/Matter Name and
// Practice Area text. The confirmed cases export does not establish a client
// or party link.
func PreviewCasesExport(ctx context.Context, input io.Reader, meta PreviewMeta) ([]byte, Report, error) {
	result, err := ReadCasesExport(ctx, input)
	if err != nil {
		return nil, Report{}, err
	}
	return BuildPreview(ctx, result, meta)
}

// PreviewBackup reads a MyCase backup ZIP and builds a partial canonical
// archive from the mapped contact, company, and case rows.
func PreviewBackup(ctx context.Context, input io.ReaderAt, size int64, meta PreviewMeta) ([]byte, Report, error) {
	result, err := ReadBackup(ctx, input, size)
	if err != nil {
		return nil, Report{}, err
	}
	return BuildPreview(ctx, result, meta)
}

// BuildPreview writes the canonical archive for an already-read MyCase result.
// Contacts and companies share the contacts stream. Cases are a matters stream
// of MyCase IDs. The archive is partial. It is returned only after the
// canonical schema check accepts it, including each stream's aggregate ID
// limits. It is not a domain write.
func BuildPreview(ctx context.Context, result Result, meta PreviewMeta) ([]byte, Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, Report{}, err
	}
	if err := meta.validate(); err != nil {
		return nil, Report{}, err
	}
	report := Report{
		Records:    []RecordRef{},
		Gaps:       []Gap{},
		Findings:   copyFindings(result.Findings),
		Unresolved: copyUnresolved(result.Unresolved),
	}
	contactLines, contactRefs, contactGaps, err := selectDrafts(append(draftPeople(result.Contacts), draftCompanies(result.Companies)...))
	if err != nil {
		return nil, Report{}, err
	}
	matterLines, matterRefs, matterGaps, err := selectMatters(draftMatters(result.Matters))
	if err != nil {
		return nil, Report{}, err
	}
	report.Records = append(contactRefs, matterRefs...)
	report.Gaps = append(contactGaps, matterGaps...)
	sortGaps(report.Gaps)
	contacts, err := joinLines(contactLines)
	if err != nil {
		return nil, Report{}, err
	}
	var matters []byte
	if len(matterLines) > 0 {
		matters, err = joinLines(matterLines)
		if err != nil {
			return nil, Report{}, err
		}
	}
	archive, err := writePreviewArchive(meta, contacts, matters, previewWarnings(report))
	if err != nil {
		return nil, Report{}, err
	}
	if _, err := portabledata.VerifyCoreSchemas(ctx, bytes.NewReader(archive), int64(len(archive))); err != nil {
		return nil, Report{}, err
	}
	return archive, report, nil
}

func joinLines(lines [][]byte) ([]byte, error) {
	var body bytes.Buffer
	for _, line := range lines {
		if len(line) > maxPreviewLine {
			return nil, errors.New("mycase preview record exceeds size limit")
		}
		body.Write(line)
	}
	return body.Bytes(), nil
}

func (m PreviewMeta) validate() error {
	if strings.TrimSpace(m.ExportID) == "" || strings.TrimSpace(m.ApplicationVersion) == "" || m.CreatedAt.IsZero() {
		return errors.New("mycase preview metadata is incomplete")
	}
	return nil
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

func draftMatters(rows []Matter) []matterDraft {
	drafts := make([]matterDraft, 0, len(rows))
	for _, row := range rows {
		id := canonicalID(areaMatters, row.SourceID)
		draft := matterDraft{id: id, ref: RecordRef{
			CanonicalID: id, Area: areaMatters, SourceID: row.SourceID, Kind: "matter", Row: row.Row,
		}}
		if !stageableSourceID(areaMatters, row.SourceID) {
			draft.gaps = append(draft.gaps, Gap{Code: identityCode(row.SourceID), Area: areaMatters, Row: row.Row, SourceID: row.SourceID})
			drafts = append(drafts, draft)
			continue
		}
		draft.title, draft.gaps = matterText(row.Title, gapTitle, gapTitleInvalid, "title", draft)
		draft.practiceArea, draft.gaps = matterText(row.PracticeArea, gapPracticeArea, gapPracticeArea, "practice_area", draft)
		drafts = append(drafts, draft)
	}
	return drafts
}

// matterText trims a mapped case cell. A nil, blank, or unsupported cell is
// not staged and is reported with the missing or invalid code.
func matterText(value *string, missing, invalid, field string, draft matterDraft) (*string, []Gap) {
	gaps := draft.gaps
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil, append(gaps, Gap{Code: missing, Area: areaMatters, Row: draft.ref.Row, Field: field, SourceID: draft.ref.SourceID})
	}
	text := strings.TrimSpace(*value)
	if !validMatterText(text) {
		return nil, append(gaps, Gap{Code: invalid, Area: areaMatters, Row: draft.ref.Row, Field: field, SourceID: draft.ref.SourceID})
	}
	return &text, gaps
}

// validMatterText accepts one line of printable text the staged matter rules
// and the practice service keep as is: no control character, no stored
// ciphertext marker, at most maxMatterText bytes.
func validMatterText(text string) bool {
	if len(text) > maxMatterText || !utf8.ValidString(text) || strings.Contains(text, "enc:v1:") {
		return false
	}
	return !strings.ContainsFunc(text, unicode.IsControl)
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
	if row.Archived != nil || row.archivedUnmapped {
		record.UnresolvedSourceFields = append(record.UnresolvedSourceFields, "archived")
	}
	if row.WorkPhone != nil || row.HomePhone != nil || row.MobilePhone != nil || row.phonesUnmapped {
		record.UnresolvedSourceFields = append(record.UnresolvedSourceFields, "phones")
	}
	record.GivenName = row.GivenName
	record.MiddleName = row.MiddleName
	record.FamilyName = row.FamilyName
	record.FullName = personFullName(row)
	if !validContactNames(record.GivenName, record.MiddleName, record.FamilyName, record.FullName) {
		draft.gaps = append(draft.gaps, Gap{Code: gapInvalidName, Area: areaContacts, Row: row.Row, SourceID: row.SourceID})
	} else if record.FullName == nil {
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
	if row.Archived != nil || row.archivedUnmapped {
		record.UnresolvedSourceFields = []string{"archived"}
		draft.gaps = append(draft.gaps, Gap{Code: gapArchived, Area: areaCompanies, Row: row.Row, Field: fieldArchived, SourceID: row.SourceID})
	}
	if row.phonesUnmapped {
		record.UnresolvedSourceFields = append(record.UnresolvedSourceFields, "phones")
		draft.gaps = append(draft.gaps, Gap{Code: gapPhone, Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
	}
	if !stageableSourceID(areaCompanies, row.SourceID) {
		draft.gaps = append(draft.gaps, Gap{Code: identityCode(row.SourceID), Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
		return draft
	}
	if row.Name != nil {
		record.FullName = normalizedFullName(*row.Name)
	}
	if !validContactNames(row.Name) {
		draft.gaps = append(draft.gaps, Gap{Code: gapInvalidName, Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
	} else if record.FullName == nil {
		draft.gaps = append(draft.gaps, Gap{Code: gapName, Area: areaCompanies, Row: row.Row, SourceID: row.SourceID})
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

func personFullName(row Contact) *string {
	var parts []string
	for _, value := range []*string{row.GivenName, row.MiddleName, row.FamilyName} {
		if value != nil && *value != "" {
			parts = append(parts, *value)
		}
	}
	return normalizedFullName(strings.Join(parts, " "))
}

func normalizedFullName(name string) *string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	return &name
}

func validContactNames(parts ...*string) bool {
	for _, part := range parts {
		if part != nil && !portabledata.ValidContactText(*part) {
			return false
		}
	}
	return true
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

func selectMatters(drafts []matterDraft) ([][]byte, []RecordRef, []Gap, error) {
	counts := make(map[string]int, len(drafts))
	for _, draft := range drafts {
		if strings.TrimSpace(draft.ref.SourceID) == "" {
			continue
		}
		counts[draft.id]++
	}
	var gaps []Gap
	kept := make([]matterDraft, 0, len(drafts))
	var accepted, idBytes int
	for _, draft := range drafts {
		if strings.TrimSpace(draft.ref.SourceID) == "" {
			gaps = append(gaps, draft.gaps...)
			if !hasGapCode(draft.gaps, gapUnusable) {
				gaps = append(gaps, Gap{Code: gapUnusable, Area: draft.ref.Area, Row: draft.ref.Row, SourceID: draft.ref.SourceID})
			}
			continue
		}
		if counts[draft.id] > one {
			gaps = append(gaps, Gap{Code: gapCollision, Area: draft.ref.Area, Row: draft.ref.Row, SourceID: draft.ref.SourceID})
			continue
		}
		if !portabledata.StreamAcceptsID(accepted, idBytes, len(draft.id)) {
			return nil, nil, nil, errPreviewIDLimit
		}
		accepted++
		idBytes += len(draft.id)
		gaps = append(gaps, draft.gaps...)
		gaps = append(gaps, matterHoldGaps(draft.ref)...)
		kept = append(kept, draft)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].id < kept[j].id })
	lines := make([][]byte, 0, len(kept))
	refs := make([]RecordRef, 0, len(kept))
	for _, draft := range kept {
		line, err := encodeJSONLine(canonicalMatter{ID: draft.id, Title: draft.title, Client: withheldClient(), PracticeArea: draft.practiceArea})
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

// matterHoldGaps reports why a kept case has no client: the export has no
// verified client column, and no party link. A missing or invalid title or
// practice area is reported where the case is drafted. Archive warnings
// repeat each code once, so the per-case rows do not multiply source text
// into the manifest.
func matterHoldGaps(ref RecordRef) []Gap {
	return []Gap{
		{Code: gapClient, Area: ref.Area, Row: ref.Row, Field: "client", SourceID: ref.SourceID},
		{Code: gapParty, Area: ref.Area, Row: ref.Row, SourceID: ref.SourceID},
	}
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
	return encodeJSONLine(record)
}

func encodeJSONLine(record any) ([]byte, error) {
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
	partial := "Only mapped MyCase contact and company fields are in the contacts stream."
	if matterRecords(report) {
		partial = "Mapped MyCase contact and company fields are in the contacts stream. Matters are staged by MyCase ID with the Case/Matter Name and Practice Area text."
	}
	seen := map[string]string{"mycase_partial": partial}
	details := map[string]string{
		gapPhone:           "MyCase phone text is not a verified E.164 value and has no source phone identity.",
		gapArchived:        "MyCase archived text has no verified boolean encoding.",
		gapName:            "No mapped name was available for the canonical full name.",
		gapInvalidName:     "A mapped MyCase contact or company name contains unsupported text.",
		gapCollision:       "Rows that share a MyCase area and ID were left out of the canonical stream.",
		gapMalformed:       "A MyCase ID was not a usable canonical identity.",
		gapUnusable:        "A MyCase row had no usable ID.",
		gapUnsupported:     "A MyCase area other than contacts, companies, or matters was not staged.",
		gapTitle:           "A MyCase case has no Case/Matter Name, so no title is staged and no matter is created for it.",
		gapTitleInvalid:    "A MyCase Case/Matter Name contains unsupported text, so no title is staged and no matter is created for it.",
		gapPracticeArea:    "A MyCase case has no usable Practice Area, so no practice area is staged and no matter is created for it.",
		gapClient:          "No verified MyCase case column provides a client, so each matter's client reference is withheld and no client is linked.",
		gapParty:           "The confirmed MyCase cases export does not establish a party link, so no matter party is staged. Party role, opened date, destination status, access grant, and matter wall membership are not mapped.",
		kindRelationship:   "A MyCase relationship column is not a verified contact link and was not staged.",
		kindHeaderRepeated: "A repeated MyCase header is ambiguous and was not mapped.",
		kindMemberUnknown:  "A backup member was not a recognized MyCase area.",
		kindLedgerUnposted: "A MyCase ledger was not posted.",
		kindBytesAbsent:    "Document bytes were not included.",
		gapBundleUnknown:   "A file in the MyCase documents bundle is not under a usable case folder. It is kept, and the file step reports it.",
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

func matterRecords(report Report) bool {
	for _, ref := range report.Records {
		if ref.Area == areaMatters {
			return true
		}
	}
	return false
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

func writePreviewArchive(meta PreviewMeta, contacts, matters []byte, warnings []previewWarning) ([]byte, error) {
	manifest, err := previewManifest(meta, contacts, matters, warnings)
	if err != nil {
		return nil, err
	}
	members := map[string][]byte{
		"manifest.json": manifest,
		"README.txt":    []byte(previewReadme),
		previewSchema:   []byte(contactsPreviewSchema),
		previewContacts: contacts,
	}
	if matters != nil {
		members[previewMatterSchema] = []byte(mattersPreviewSchema)
		members[previewMatters] = matters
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

func previewManifest(meta PreviewMeta, contacts, matters []byte, warnings []previewWarning) ([]byte, error) {
	entities := []map[string]any{{
		"name": "contacts", "count": bytes.Count(contacts, []byte("\n")), "schema": previewSchema,
	}}
	if matters != nil {
		entities = append(entities, map[string]any{
			"name": "matters", "count": bytes.Count(matters, []byte("\n")), "schema": previewMatterSchema,
		})
	}
	return manifestWith(meta, entities, warnings)
}

// manifestWith encodes a partial preview manifest for the given core entities.
func manifestWith(meta PreviewMeta, entities []map[string]any, warnings []previewWarning) ([]byte, error) {
	doc := struct {
		Format             string           `json:"format"`
		FormatVersion      int              `json:"format_version"`
		ExportID           string           `json:"export_id"`
		ApplicationVersion string           `json:"application_version"`
		CreatedAt          string           `json:"created_at"`
		Completeness       string           `json:"completeness"`
		SourceSystem       string           `json:"source_system,omitempty"`
		SourceDatasetID    string           `json:"source_dataset_id,omitempty"`
		SourceUploadSHA256 string           `json:"source_upload_sha256,omitempty"`
		Entities           []map[string]any `json:"entities"`
		Warnings           []previewWarning `json:"warnings"`
	}{
		Format: previewFormat, FormatVersion: previewFormatVersion, ExportID: meta.ExportID,
		ApplicationVersion: meta.ApplicationVersion,
		CreatedAt:          meta.CreatedAt.UTC().Format(time.RFC3339Nano),
		Completeness:       completenessPartial,
		SourceSystem:       meta.System,
		SourceDatasetID:    meta.DatasetID,
		SourceUploadSHA256: meta.SourceUploadSHA256,
		Entities:           entities,
		Warnings:           warnings,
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

const previewReadme = `Partial preview from a MyCase export.
The archive format identifier is togavsu-portable-data. That identifier names the portable archive format. It is not a claim that the source system is Togavsu.
Source system and dataset fields in manifest.json are caller-supplied claims and are not verified.
A canonical contact id is the MyCase area, a colon, and the MyCase ID, so a person and a company can share a MyCase ID.
A person's full name joins the nonempty mapped given, middle, and family parts with one space. A company full name comes from the mapped company cell. Full names have surrounding whitespace removed. A missing or blank full name is omitted. Phone text and archived text are not copied.
A canonical matter id is matters, a colon, and the MyCase ID. A matter's title is the Case/Matter Name cell and its practice_area is the Practice Area cell, each with surrounding whitespace removed and left out when blank. practice_area is the source label, not a Togavsu practice area. The client reference is withheld with reason source_client_unavailable: the export has no verified client column. Open date and attorney headers stay unresolved, so this archive does not establish a party link and does not add a client role, date, destination status, access grant, or matter wall.
A kept matter names a missing client and an unestablished party link as separate warnings, and a missing or unsupported title or practice area as its own warning. Each warning is one fixed reason and does not repeat a source cell.
Records outside contacts, companies, and matters are not canonical records.
Completeness is partial. This archive does not post or approve domain records.
`

const contactsPreviewSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string","minLength":1},"kind":{"type":"string"},"full_name":{"type":"string"},"given_name":{"type":"string"},"middle_name":{"type":"string"},"family_name":{"type":"string"},"unresolved_source_fields":{"type":"array","items":{"enum":["archived","phones"]},"minItems":1,"uniqueItems":true}},"additionalProperties":false}`

const mattersPreviewSchema = `{"type":"object","required":["id","client"],"properties":{"id":{"type":"string","minLength":1},"title":{"type":"string","minLength":1},"client":{"type":"object","required":["entity","withheld","reason"],"properties":{"entity":{"const":"contacts"},"withheld":{"const":true},"reason":{"type":"string","minLength":1}},"additionalProperties":false},"practice_area":{"type":"string","minLength":1}},"additionalProperties":false}`
