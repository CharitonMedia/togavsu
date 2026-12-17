package portableexport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	formatID         = "togavsu-portable-data"
	formatVersion    = 1 << 0
	contactEntity    = "contacts"
	schemaPath       = "schemas/contacts.schema.json"
	dataPath         = "data/contacts.jsonl"
	csvPath          = "data/contacts.csv"
	manifestName     = "manifest.json"
	readmeName       = "README.txt"
	checksumName     = "checksums.sha256"
	maxRecordLine    = 1 << 20
	maxManifestBytes = 1 << 20
	maxStreamIDs     = 256 << 10
	maxStreamIDBytes = 16 << 20
	// archiveMode is rw-r--r--, the regular-file mode the verifier accepts.
	archiveMode = 1<<8 | 1<<7 | 1<<5 | 1<<2
	// sealPrefix is the contact sealer's marker. This package never opens it.
	sealPrefix = "enc:v1:"
)

var (
	errSealed    = errors.New("portableexport: sealed value")
	errDuplicate = errors.New("portableexport: duplicate id")
	errSecret    = errors.New("portableexport: secret field")
	errScope     = errors.New("portableexport: contacts category is not requested")
	errShort     = errors.New("portableexport: short write")
	errGap       = errors.New("portableexport: unknown coverage gap")
)

// ContactsRequest is the authorized contacts projection to archive.
// Categories names the caller's requested categories. An empty list means
// contacts only. A request that does not include contacts is refused before
// any contact value is read.
type ContactsRequest struct {
	ExportID           string
	ApplicationVersion string
	CreatedAt          time.Time
	Source             SourceIdentity
	Categories         []string
	Gaps               []CoverageCode
	Contacts           []Contact
}

// SourceIdentity is the authorized source of the dataset. The writer copies
// these fields and does not derive them from the export id, a name, or a row.
type SourceIdentity struct {
	System    string
	DatasetID string
}

// CoverageCode selects an approved coverage gap. Manifest text for each code is fixed.
type CoverageCode string

// CoverageSourceOffline reports that a requested contact source could not be read.
const CoverageSourceOffline CoverageCode = "source_offline"

// Contact is one authorized person or organization, without ciphertext.
type Contact struct {
	ID                 string
	Kind               string
	FullName           string
	GivenName          string
	MiddleName         string
	FamilyName         string
	PreferredName      string
	Prefix             string
	Suffix             string
	AlsoKnownAs        string
	DateOfBirth        string
	DateOfDeath        string
	EntityType         string
	FormationState     string
	FormationDate      string
	Archived           bool
	Source             string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	CreatedBy          string
	CreatedModuleID    string
	CreatedWorkflowID  string
	Emails             []Email
	Phones             []Phone
	Addresses          []Address
	Tags               []Tag
	CustomFields       []CustomField
	HistoryUnavailable bool
	Identifier         Identifier
}

// Identifier is the SSN or EIN projection. Included writes Plain into JSONL.
// Unavailable omits Plain and marks the archive partial. Otherwise Plain is
// omitted and adds no warning, which is how a redacted staff view stays silent.
type Identifier struct {
	Plain       string
	Included    bool
	Unavailable bool
}

// Email is one historical email address.
type Email struct {
	ID            string
	Label         string
	Primary       bool
	Email         string
	EffectiveFrom string
	EffectiveTo   string
}

// Phone is one historical E.164 number.
type Phone struct {
	ID            string
	Label         string
	Primary       bool
	PhoneE164     string
	EffectiveFrom string
	EffectiveTo   string
}

// Address is one historical postal address.
type Address struct {
	ID            string
	Label         string
	Primary       bool
	Line1         string
	Line2         string
	City          string
	Region        string
	PostalCode    string
	Country       string
	EffectiveFrom string
	EffectiveTo   string
}

// Tag is one free tag.
type Tag struct {
	ID  string
	Tag string
}

// CustomField is one authorized custom value. Withheld writes a fixed reason
// and ignores Value, so a hidden link does not change the archive or its success.
type CustomField struct {
	DefinitionID string
	Key          string
	Label        string
	Type         string
	Value        string
	Withheld     bool
}

// WriteContacts streams one contacts archive into dst. dst is the caller's
// unpublished encrypted sink. This function does not store the ZIP and does
// not publish it to a response. A returned error means the sink must be
// discarded; bytes already written are not an archive. Record lines and the
// manifest stop at the offline verifier's published bounds, 1 MiB each, with
// at most 262,144 record ids and 16 MiB of id text in the contacts stream.
func WriteContacts(ctx context.Context, dst io.Writer, req ContactsRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if dst == nil {
		return errors.New("portableexport: destination required")
	}
	created, err := utcTimestamp(req.CreatedAt)
	if err != nil {
		return fmt.Errorf("portableexport: created_at: %w", err)
	}
	when, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return err
	}
	if err := requiredToken("export_id", req.ExportID); err != nil {
		return err
	}
	if err := requiredToken("application_version", req.ApplicationVersion); err != nil {
		return err
	}
	if err := requiredToken("source_system", req.Source.System); err != nil {
		return err
	}
	if err := requiredToken("source_dataset_id", req.Source.DatasetID); err != nil {
		return err
	}
	scope, err := classifyScope(req.Categories)
	if err != nil {
		return err
	}
	if !scope.contacts {
		return errScope
	}
	order, err := contactOrder(ctx, req.Contacts)
	if err != nil {
		return err
	}
	warnings, err := coverageWarnings(scope, req.Contacts, req.Gaps)
	if err != nil {
		return err
	}
	manifest, err := manifestBytes(req, created, len(order), scope, warnings)
	if err != nil {
		return err
	}
	if len(manifest) > maxManifestBytes {
		return errors.New("portableexport: manifest exceeds size limit")
	}
	return streamArchive(ctx, fullWriter{dst}, when, req, order, manifest)
}

type requestScope struct {
	contacts  bool
	documents bool
	modules   bool
	other     bool
}

func classifyScope(categories []string) (requestScope, error) {
	if len(categories) == 0 {
		return requestScope{contacts: true}, nil
	}
	var scope requestScope
	seen := map[string]struct{}{}
	for _, category := range categories {
		if category == "" || category != strings.TrimSpace(category) || strings.ContainsAny(category, "\r\n\x00/") {
			return requestScope{}, errors.New("portableexport: invalid category")
		}
		if err := rejectSealed(category); err != nil {
			return requestScope{}, err
		}
		if _, ok := seen[category]; ok {
			continue
		}
		seen[category] = struct{}{}
		switch category {
		case contactEntity:
			scope.contacts = true
		case "documents":
			scope.documents = true
		case "modules":
			scope.modules = true
		default:
			scope.other = true
		}
	}
	return scope, nil
}

func scopeCategories(scope requestScope) []string {
	var out []string
	if scope.contacts {
		out = append(out, contactEntity)
	}
	if scope.documents {
		out = append(out, "documents")
	}
	if scope.modules {
		out = append(out, "modules")
	}
	if scope.other {
		out = append(out, "other")
	}
	return out
}

func exclusionsFor(scope requestScope) []reason {
	var out []reason
	if !scope.documents {
		out = append(out, reason{Source: "documents", Reason: "not_requested"})
	}
	if !scope.modules {
		out = append(out, reason{Source: "modules", Reason: "not_requested"})
	}
	out = append(out, reason{Source: "other_core_entities", Reason: "contacts_writer"})
	return out
}

func coverageWarnings(scope requestScope, contacts []Contact, gaps []CoverageCode) ([]reason, error) {
	warnings := []reason{
		{Code: "omitted_dependency", Detail: "matter_parties"},
		{Code: "unreconciled_source", Detail: "practice_records"},
	}
	if scope.documents {
		warnings = append(warnings, reason{Code: "unsupported_category", Detail: "documents"})
	}
	if scope.modules {
		warnings = append(warnings, reason{Code: "unsupported_category", Detail: "modules"})
	}
	if scope.other {
		warnings = append(warnings, reason{Code: "unsupported_category", Detail: "other"})
	}
	for _, contact := range contacts {
		if contact.HistoryUnavailable {
			warnings = append(warnings, reason{Code: "unavailable_contact_history", Detail: "contact history could not be read"})
			break
		}
	}
	for _, contact := range contacts {
		if contact.Identifier.Unavailable {
			warnings = append(warnings, reason{Code: "unavailable_identifier", Detail: "authorized identifier could not be represented"})
			break
		}
	}
	for _, gap := range gaps {
		warning, err := gapWarning(gap)
		if err != nil {
			return nil, err
		}
		warnings = append(warnings, warning)
	}
	slices.SortFunc(warnings, func(a, b reason) int {
		if a.Code != b.Code {
			return strings.Compare(a.Code, b.Code)
		}
		return strings.Compare(a.Detail, b.Detail)
	})
	return warnings, nil
}

func gapWarning(code CoverageCode) (reason, error) {
	switch code {
	case CoverageSourceOffline:
		return reason{Code: "source_offline", Detail: "requested contact source could not be read"}, nil
	default:
		return reason{}, errGap
	}
}

func manifestBytes(req ContactsRequest, created string, count int, scope requestScope, warnings []reason) ([]byte, error) {
	return marshalJSON(manifestDoc{
		Format: formatID, FormatVersion: formatVersion, ExportID: req.ExportID,
		SourceSystem: req.Source.System, SourceDatasetID: req.Source.DatasetID,
		ApplicationVersion: req.ApplicationVersion, CreatedAt: created, Completeness: "partial",
		Scope:      scopeDoc{Categories: scopeCategories(scope)},
		Entities:   []entityDoc{{Name: contactEntity, Count: count, Schema: schemaPath, SchemaVersion: formatVersion}},
		Exclusions: exclusionsFor(scope),
		Warnings:   warnings,
		Modules:    []struct{}{},
	})
}

type digestLine struct {
	name string
	sum  string
}

func streamArchive(ctx context.Context, dst io.Writer, modified time.Time, req ContactsRequest, order []int, manifest []byte) error {
	archive := zip.NewWriter(dst)
	var sums []digestLine
	write := func(name string, body func(io.Writer) error) error {
		sum, err := writeHashed(ctx, archive, modified, name, body)
		if err != nil {
			return err
		}
		sums = append(sums, digestLine{name: name, sum: sum})
		return nil
	}
	if err := write(readmeName, func(w io.Writer) error { return writeAll(w, []byte(readmeText)) }); err != nil {
		return err
	}
	if err := write(csvPath, func(w io.Writer) error { return writeCSV(ctx, w, req.Contacts, order) }); err != nil {
		return err
	}
	if err := write(dataPath, func(w io.Writer) error { return writeJSONL(ctx, w, req.Contacts, order) }); err != nil {
		return err
	}
	if err := write(manifestName, func(w io.Writer) error { return writeAll(w, manifest) }); err != nil {
		return err
	}
	if err := write(schemaPath, func(w io.Writer) error { return writeAll(w, []byte(contactSchema)) }); err != nil {
		return err
	}
	slices.SortFunc(sums, func(a, b digestLine) int { return strings.Compare(a.name, b.name) })
	var checksums strings.Builder
	for _, line := range sums {
		fmt.Fprintf(&checksums, "%s  %s\n", line.sum, line.name)
	}
	if err := writeStored(ctx, archive, modified, checksumName, []byte(checksums.String())); err != nil {
		return err
	}
	return archive.Close()
}

func writeHashed(ctx context.Context, archive *zip.Writer, modified time.Time, name string, body func(io.Writer) error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out, err := newMember(archive, modified, name)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	if err := body(io.MultiWriter(out, sum)); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func writeStored(ctx context.Context, archive *zip.Writer, modified time.Time, name string, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	out, err := newMember(archive, modified, name)
	if err != nil {
		return err
	}
	return writeAll(out, body)
}

func newMember(archive *zip.Writer, modified time.Time, name string) (io.Writer, error) {
	header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: modified}
	header.SetMode(archiveMode)
	return archive.CreateHeader(header)
}

func writeAll(w io.Writer, body []byte) error {
	_, err := w.Write(body)
	return err
}

type fullWriter struct{ w io.Writer }

func (f fullWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		return n, err
	}
	if n != len(p) {
		return n, errShort
	}
	return n, nil
}

type manifestDoc struct {
	Format             string      `json:"format"`
	FormatVersion      int         `json:"format_version"`
	ExportID           string      `json:"export_id"`
	SourceSystem       string      `json:"source_system"`
	SourceDatasetID    string      `json:"source_dataset_id"`
	ApplicationVersion string      `json:"application_version"`
	CreatedAt          string      `json:"created_at"`
	Completeness       string      `json:"completeness"`
	Scope              scopeDoc    `json:"scope"`
	Entities           []entityDoc `json:"entities"`
	Exclusions         []reason    `json:"exclusions"`
	Warnings           []reason    `json:"warnings"`
	Modules            []struct{}  `json:"modules"`
}

type scopeDoc struct {
	Categories []string `json:"categories"`
}

type entityDoc struct {
	Name          string `json:"name"`
	Count         int    `json:"count"`
	Schema        string `json:"schema"`
	SchemaVersion int    `json:"schema_version"`
}

type reason struct {
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
	Source string `json:"source,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func marshalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func utcTimestamp(value time.Time) (string, error) {
	if value.IsZero() {
		return "", errors.New("required")
	}
	text := value.UTC().Format(time.RFC3339Nano)
	if !strings.HasSuffix(text, "Z") {
		return "", errors.New("must be UTC")
	}
	return text, nil
}

func requiredToken(name, value string) error {
	if value == "" || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("portableexport: %s required", name)
	}
	return rejectSealed(value)
}

func rejectSealed(value string) error {
	if strings.Contains(value, sealPrefix) {
		return errSealed
	}
	return nil
}

const readmeText = `Togavsu portable data archive
Format: togavsu-portable-data version 1

This ZIP is a business export of authorized contacts. It is not a TOGAVBK1 backup and cannot restore an installation.

manifest.json records the source system, source dataset id, requested scope, entity counts, bundled schema path, exclusions, warnings and completeness. partial means a named gap remains. This contacts writer always reports partial: matter_parties are omitted so matter ids are not published without a matters stream, and practice_records contact copies are not compared here. Warnings use fixed reason codes and do not include caller text, withheld record identifiers, or secret values. Exclusions name options that were not requested.

data/contacts.jsonl is authoritative: one UTF-8 JSON object per line, with the contact's native id. schemas/contacts.schema.json is the bundled schema for that stream. data/contacts.csv is a tabular view of the same contacts, with spreadsheet formula protection. The CSV omits attorney-only identifiers even when the JSONL includes an authorized value.

Verify the archive before trusting it:

  go run ./cmd/verify-portable-integrity -archive archive.zip -core-schemas

The caller supplies an unpublished encrypted sink. A failed write is not a published archive. Discard the sink when the writer returns an error.
`

const contactSchema = `{"type":"object","required":["id","kind","archived"],"properties":{"id":{"type":"string","minLength":1},"kind":{"type":"string","enum":["person","organization"]},"archived":{"type":"boolean"},"ssn_ein":{"type":"string"},"emails":{"type":"array"},"phones":{"type":"array"},"addresses":{"type":"array"},"tags":{"type":"array"},"custom_fields":{"type":"array"},"history":{"type":"object"}}}`
