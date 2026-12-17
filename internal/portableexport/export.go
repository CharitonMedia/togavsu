package portableexport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	formatID      = "togavsu-portable-data"
	formatVersion = 1
	contactEntity = "contacts"
	schemaPath    = "schemas/contacts.schema.json"
	dataPath      = "data/contacts.jsonl"
	csvPath       = "data/contacts.csv"
	manifestName  = "manifest.json"
	readmeName    = "README.txt"
	checksumName  = "checksums.sha256"
	// sealPrefix is the contact sealer's marker. This package never opens it.
	sealPrefix = "enc:v1:"
)

var (
	errSealed    = errors.New("portableexport: sealed value")
	errDuplicate = errors.New("portableexport: duplicate id")
	errSecret    = errors.New("portableexport: secret field")
)

// ContactsRequest is the authorized contacts projection to archive.
// Categories names the caller's requested categories. An empty list means
// contacts only. Any other category stays out of the ZIP and is warned.
type ContactsRequest struct {
	ExportID           string
	ApplicationVersion string
	CreatedAt          time.Time
	Categories         []string
	Gaps               []Gap
	Contacts           []Contact
}

// Gap is a caller-declared coverage gap. Detail must not carry record ids or secrets.
type Gap struct {
	Code   string
	Detail string
}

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

// CustomField is one authorized custom value. Withheld writes a reason and
// drops Value, including when Value still holds a hidden contact id.
type CustomField struct {
	DefinitionID string
	Key          string
	Label        string
	Type         string
	Value        string
	Withheld     bool
}

// WriteContacts writes one contacts archive. On error, discard any bytes
// already written to dst; a failed write is not a published archive.
//
// ponytail: ceiling: the ZIP is assembled in memory and published in one write. Upgrade path: stream members to an encrypted temp file and publish by rename. trigger: a contacts export exceeds the memory available to the core process, or this writer gains document bytes.
func WriteContacts(ctx context.Context, dst io.Writer, req ContactsRequest) error {
	if dst == nil {
		return errors.New("portableexport: destination required")
	}
	blob, err := buildContacts(ctx, req)
	if err != nil {
		return err
	}
	return publish(ctx, dst, blob)
}

func publish(ctx context.Context, dst io.Writer, blob []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := dst.Write(blob)
	if err != nil {
		return fmt.Errorf("publish archive: %w", err)
	}
	if n != len(blob) {
		return errors.New("publish archive: short write")
	}
	return nil
}

func buildContacts(ctx context.Context, req ContactsRequest) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prepared, err := prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	members := []member{
		{readmeName, []byte(readmeText)},
		{csvPath, prepared.csv},
		{dataPath, prepared.jsonl},
		{manifestName, prepared.manifest},
		{schemaPath, []byte(contactSchema)},
	}
	slices.SortFunc(members, func(a, b member) int { return strings.Compare(a.name, b.name) })
	var sums strings.Builder
	for _, member := range members {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(member.body), member.name)
	}
	members = append(members, member{checksumName, []byte(sums.String())})
	return zipMembers(prepared.created, members)
}

type member struct {
	name string
	body []byte
}

func zipMembers(modified time.Time, members []member) ([]byte, error) {
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, member := range members {
		header := &zip.FileHeader{Name: member.name, Method: zip.Store, Modified: modified}
		header.SetMode(0o644)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(member.body); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type preparedArchive struct {
	created  time.Time
	manifest []byte
	jsonl    []byte
	csv      []byte
}

func prepare(ctx context.Context, req ContactsRequest) (preparedArchive, error) {
	created, err := utcTimestamp(req.CreatedAt)
	if err != nil {
		return preparedArchive{}, fmt.Errorf("portableexport: created_at: %w", err)
	}
	if err := requiredToken("export_id", req.ExportID); err != nil {
		return preparedArchive{}, err
	}
	if err := requiredToken("application_version", req.ApplicationVersion); err != nil {
		return preparedArchive{}, err
	}
	contacts, err := normalizeContacts(ctx, req.Contacts)
	if err != nil {
		return preparedArchive{}, err
	}
	categories, extra, err := classifyCategories(req.Categories)
	if err != nil {
		return preparedArchive{}, err
	}
	forbidden := forbiddenText(contacts)
	for _, category := range categories {
		if containsAny(category, forbidden) {
			return preparedArchive{}, errors.New("portableexport: category contains a withheld value")
		}
	}
	warnings := baselineWarnings(extra)
	if slices.ContainsFunc(contacts, func(c Contact) bool { return c.HistoryUnavailable }) {
		warnings = append(warnings, reason{Code: "unavailable_contact_history", Detail: "contact history could not be read"})
	}
	if slices.ContainsFunc(contacts, func(c Contact) bool { return c.Identifier.Unavailable }) {
		warnings = append(warnings, reason{Code: "unavailable_identifier", Detail: "authorized identifier could not be represented"})
	}
	for _, gap := range req.Gaps {
		if !validCode(gap.Code) || gap.Detail == "" || strings.ContainsAny(gap.Detail, "\r\n\x00") {
			return preparedArchive{}, errors.New("portableexport: invalid coverage gap")
		}
		if err := rejectSealed(gap.Detail); err != nil {
			return preparedArchive{}, err
		}
		if containsAny(gap.Detail, forbidden) {
			return preparedArchive{}, errors.New("portableexport: coverage gap contains a withheld value")
		}
		warnings = append(warnings, reason{Code: gap.Code, Detail: gap.Detail})
	}
	slices.SortFunc(warnings, func(a, b reason) int {
		if n := strings.Compare(a.Code, b.Code); n != 0 {
			return n
		}
		return strings.Compare(a.Detail, b.Detail)
	})
	jsonl, err := encodeContacts(contacts)
	if err != nil {
		return preparedArchive{}, err
	}
	table, err := encodeCSV(contacts)
	if err != nil {
		return preparedArchive{}, err
	}
	manifest, err := marshalJSON(manifestDoc{
		Format: formatID, FormatVersion: formatVersion, ExportID: req.ExportID,
		ApplicationVersion: req.ApplicationVersion, CreatedAt: created, Completeness: "partial",
		Scope:    scopeDoc{Categories: categories},
		Entities: []entityDoc{{Name: contactEntity, Count: len(contacts), Schema: schemaPath, SchemaVersion: formatVersion}},
		Exclusions: []reason{
			{Source: "documents", Reason: "not_requested"},
			{Source: "modules", Reason: "not_requested"},
			{Source: "other_core_entities", Reason: "contacts_writer"},
		},
		Warnings: warnings,
		Modules:  []struct{}{},
	})
	if err != nil {
		return preparedArchive{}, err
	}
	when, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return preparedArchive{}, err
	}
	return preparedArchive{created: when, manifest: manifest, jsonl: jsonl, csv: table}, nil
}

func classifyCategories(categories []string) (requested, extra []string, err error) {
	if len(categories) == 0 {
		return []string{contactEntity}, nil, nil
	}
	seen := map[string]struct{}{}
	for _, category := range categories {
		if category == "" || category != strings.TrimSpace(category) || strings.ContainsAny(category, "\r\n\x00/") {
			return nil, nil, errors.New("portableexport: invalid category")
		}
		if err := rejectSealed(category); err != nil {
			return nil, nil, err
		}
		if _, ok := seen[category]; ok {
			continue
		}
		seen[category] = struct{}{}
		requested = append(requested, category)
		if category != contactEntity {
			extra = append(extra, category)
		}
	}
	slices.Sort(extra)
	return requested, extra, nil
}

func baselineWarnings(extra []string) []reason {
	warnings := []reason{
		{Code: "omitted_dependency", Detail: "matter_parties"},
		{Code: "unreconciled_source", Detail: "practice_records"},
	}
	for _, category := range extra {
		warnings = append(warnings, reason{Code: "unsupported_category", Detail: category})
	}
	return warnings
}

func forbiddenText(contacts []Contact) []string {
	var out []string
	add := func(value string) {
		if value != "" {
			out = append(out, value)
		}
	}
	for _, contact := range contacts {
		add(contact.ID)
		if !contact.Identifier.Included || contact.Identifier.Unavailable {
			add(contact.Identifier.Plain)
		}
		for _, field := range contact.CustomFields {
			add(field.DefinitionID)
			if field.Withheld {
				add(field.Value)
			}
		}
		for _, email := range contact.Emails {
			add(email.ID)
		}
		for _, phone := range contact.Phones {
			add(phone.ID)
		}
		for _, address := range contact.Addresses {
			add(address.ID)
		}
		for _, tag := range contact.Tags {
			add(tag.ID)
		}
	}
	return out
}

// containsAny reports whether text is exactly one of parts, or contains a long part.
// Short values match only the whole string so a single letter cannot reject an unrelated gap.
func containsAny(text string, parts []string) bool {
	for _, part := range parts {
		if part == "" {
			continue
		}
		if text == part || len(part) >= 8 && strings.Contains(text, part) {
			return true
		}
	}
	return false
}

type manifestDoc struct {
	Format             string      `json:"format"`
	FormatVersion      int         `json:"format_version"`
	ExportID           string      `json:"export_id"`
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

func validCode(code string) bool {
	if code == "" || code[0] < 'a' || code[0] > 'z' {
		return false
	}
	for _, r := range code[1:] {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return false
	}
	return true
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

manifest.json records the requested scope, entity counts, bundled schema path, exclusions, warnings and completeness. partial means a named gap remains. This contacts writer always reports partial: matter_parties are omitted so matter ids are not published without a matters stream, and practice_records contact copies are not compared here. Warnings do not include withheld record identifiers or secret values.

data/contacts.jsonl is authoritative: one UTF-8 JSON object per line, with the contact's native id. schemas/contacts.schema.json is the bundled schema for that stream. data/contacts.csv is a tabular view of the same contacts, with spreadsheet formula protection. The CSV omits attorney-only identifiers even when the JSONL includes an authorized value.

Verify the archive before trusting it:

  go run ./cmd/verify-portable-integrity -archive archive.zip -core-inventory

A failed write is not a published archive. Discard any partial bytes when the writer returns an error.
`

const contactSchema = `{"type":"object","required":["id","kind","archived"],"properties":{"id":{"type":"string","minLength":1},"kind":{"type":"string","enum":["person","organization"]},"archived":{"type":"boolean"},"ssn_ein":{"type":"string"},"emails":{"type":"array"},"phones":{"type":"array"},"addresses":{"type":"array"},"tags":{"type":"array"},"custom_fields":{"type":"array"},"history":{"type":"object"}}}`
