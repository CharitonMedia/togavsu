package portabledocuments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const (
	codeMissingBytes     = "missing_bytes"
	codeUnsafePath       = "unsafe_path"
	codeContradictory    = "contradictory"
	codeUnresolved       = "unresolved"
	codeDuplicate        = "duplicate"
	codeUndeclaredMember = "undeclared_member"
	entityFiles          = "files"
	entityVersions       = "file_versions"
	entityRenditions     = "file_renditions"
	entityLinks          = "file_links"
	entityDocuments      = "documents"
	kindMarkdown         = "markdown"
	kindPreview          = "pdf_preview"
	kindGrouped          = "grouped_pdf"
	linkPhotos           = "photos_of"
	linkConversion       = "conversion_of"
	linkAttachment       = "email_attachment"
)

// ErrInvalid means the archive's document metadata and bytes do not agree.
var ErrInvalid = errors.New("document validation failed")

// Finding is one failed document check. ID is a record identifier, never a
// display name or archive path.
type Finding struct {
	Code   string `json:"code"`
	Entity string `json:"entity,omitempty"`
	ID     string `json:"id,omitempty"`
}

// Exclusion is a declared omission. A partial archive lists these explicitly.
type Exclusion struct {
	Entity string `json:"entity"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

// Result is the read-only outcome. It counts verified bytes and records
// exclusions. It does not retain archive payloads or protected filenames.
type Result struct {
	Completeness string      `json:"completeness"`
	Versions     int         `json:"versions"`
	Renditions   int         `json:"renditions"`
	Exclusions   []Exclusion `json:"exclusions,omitempty"`
	Findings     []Finding   `json:"findings,omitempty"`
}

type versionRec struct {
	id         string
	fileID     string
	number     uint64
	size       uint64
	sha        string
	quarantine bool
	member     string
	hasMember  bool
	usable     bool
}

type renditionRec struct {
	id        string
	versionID string
	size      uint64
	sha       string
	member    string
	hasMember bool
	usable    bool
}

type renditionKey struct {
	versionID string
	kind      string
	number    uint64
}

type fileRec struct {
	id      string
	current string
}

type planned struct {
	path   string
	entity string
	id     string
	sha    string
	size   uint64
}

// Validate checks document metadata and bytes in a portable ZIP.
//
// The directory and checksum list are pinned before the shared schema check.
// Later reads use that pin. A source that changes between the two reads fails
// closed. Declared members above the read ceiling are rejected before they
// are opened.
func Validate(ctx context.Context, input io.ReaderAt, size int64) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	archive, err := openArchive(input, size)
	if err != nil {
		return Result{}, sanitize(err)
	}
	if err := archive.rejectOversized(); err != nil {
		return Result{}, err
	}
	if err := archive.pinChecksums(ctx); err != nil {
		return Result{}, sanitize(err)
	}
	header, err := portabledata.VerifyCoreSchemas(ctx, input, size)
	if err != nil {
		return Result{}, sanitize(err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := archive.confirmChecksumPin(ctx); err != nil {
		return Result{}, sanitize(err)
	}
	return validatePinned(ctx, archive, header.Completeness)
}

// Open validates a regular file without writing it.
func Open(ctx context.Context, path string) (Result, error) {
	file, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Result{}, err
	}
	if !info.Mode().IsRegular() {
		return Result{}, errors.New("archive must be a regular file")
	}
	return Validate(ctx, file, info.Size())
}

// FormatResult renders a successful validation without filenames, payloads,
// or record IDs.
func FormatResult(result Result) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Document validation passed. Declared completeness: %s.\n", result.Completeness)
	fmt.Fprintf(&text, "Verified original versions: %d.\n", result.Versions)
	fmt.Fprintf(&text, "Verified renditions: %d.\n", result.Renditions)
	fmt.Fprintf(&text, "Exclusions: %d.\n", len(result.Exclusions))
	return text.String()
}

func validatePinned(ctx context.Context, archive *archiveFiles, completeness string) (Result, error) {
	check := &checker{ctx: ctx, archive: archive, completeness: completeness}
	fields, err := check.manifest()
	if err != nil {
		return Result{}, sanitize(err)
	}
	rawExclusions, err := exclusionValues(fields["exclusions"])
	if err != nil {
		return Result{}, sanitize(err)
	}
	files, err := check.files()
	if err != nil {
		return Result{}, sanitize(err)
	}
	versions, err := check.versions()
	if err != nil {
		return Result{}, sanitize(err)
	}
	renditions, err := check.renditions(versions)
	if err != nil {
		return Result{}, sanitize(err)
	}
	if err := check.links(); err != nil {
		return Result{}, sanitize(err)
	}
	check.relate(files, versions)
	scope, withheldVersions, withheldRenditions := check.bindExclusions(rawExclusions, versions, renditions)
	plans, known := check.plan(versions, renditions, scope, withheldVersions, withheldRenditions)
	check.unknownDocuments(known)
	if err := check.consume(plans); err != nil {
		return Result{}, sanitize(err)
	}
	result := check.result()
	if len(result.Findings) != 0 {
		return result, result.failure()
	}
	return result, nil
}

type checker struct {
	ctx            context.Context
	archive        *archiveFiles
	completeness   string
	versionCount   int
	renditionCount int
	findings       []Finding
	exclusions     []Exclusion
	idCache        map[string]map[string]struct{}
	err            error
}

func (c *checker) add(code, entity, id string) {
	if !safeToken(id) {
		id = ""
	}
	c.findings = append(c.findings, Finding{Code: code, Entity: entity, ID: id})
}

func (c *checker) files() (map[string]fileRec, error) {
	records := map[string]fileRec{}
	err := c.eachRecord("data/files.jsonl", func(fields map[string]json.RawMessage) error {
		id, ok := parseString(fields["id"])
		if !ok || !safeToken(id) {
			c.add(codeUnsafePath, entityFiles, "")
			return nil
		}
		if _, exists := records[id]; exists {
			c.add(codeDuplicate, entityFiles, id)
			return nil
		}
		current, ok := c.requiredRef(fields["current_version"], entityVersions, entityFiles, id)
		if !ok {
			return nil
		}
		if _, ok := c.optionalRef(fields["matter"], "matters", entityFiles, id); !ok {
			return nil
		}
		if _, ok := c.optionalRef(fields["contact"], "contacts", entityFiles, id); !ok {
			return nil
		}
		if _, ok := c.optionalRef(fields["folder"], "folders", entityFiles, id); !ok {
			return nil
		}
		records[id] = fileRec{id: id, current: current}
		return nil
	})
	c.remember(entityFiles, keysOf(records))
	return records, err
}

func keysOf(records map[string]fileRec) map[string]struct{} {
	set := make(map[string]struct{}, len(records))
	for id := range records {
		set[id] = struct{}{}
	}
	return set
}

func (c *checker) versions() (map[string]versionRec, error) {
	records := map[string]versionRec{}
	numbers := map[string]map[uint64]struct{}{}
	err := c.eachRecord("data/file_versions.jsonl", func(fields map[string]json.RawMessage) error {
		record := c.version(fields, numbers)
		if record.id == "" {
			return nil
		}
		if _, exists := records[record.id]; exists {
			c.add(codeDuplicate, entityVersions, record.id)
			return nil
		}
		records[record.id] = record
		return nil
	})
	c.remember(entityVersions, versionIDs(records))
	return records, err
}

func versionIDs(records map[string]versionRec) map[string]struct{} {
	set := make(map[string]struct{}, len(records))
	for id := range records {
		set[id] = struct{}{}
	}
	return set
}

func (c *checker) version(fields map[string]json.RawMessage, numbers map[string]map[uint64]struct{}) versionRec {
	id, ok := parseString(fields["id"])
	if !ok || !safeToken(id) {
		c.add(codeUnsafePath, entityVersions, "")
		return versionRec{}
	}
	fileID, ok := c.requiredRef(fields["file"], entityFiles, entityVersions, id)
	if !ok {
		return versionRec{id: id}
	}
	number, ok := parseUint(fields["number"])
	if !ok || !positive(number) {
		c.add(codeContradictory, entityVersions, id)
		return versionRec{id: id, fileID: fileID}
	}
	if numbers[fileID] == nil {
		numbers[fileID] = map[uint64]struct{}{}
	}
	if _, exists := numbers[fileID][number]; exists {
		c.add(codeDuplicate, entityVersions, id)
	}
	numbers[fileID][number] = struct{}{}
	media, mediaOK := parseString(fields["media_type"])
	size, sizeOK := parseUint(fields["size_bytes"])
	sum, sumOK := parseString(fields["sha256"])
	stamp, stampOK := parseString(fields["saved_at"])
	quarantine, flagOK := parseBool(fields["quarantined"])
	member, hasMember, memberOK := optionalMember(fields["member"])
	usable := mediaOK && validMedia(media) && sizeOK && sumOK && validDigest(sum) && stampOK && validStamp(stamp) && flagOK && memberOK
	if !usable {
		c.add(codeContradictory, entityVersions, id)
	}
	return versionRec{
		id: id, fileID: fileID, number: number, size: size, sha: sum,
		quarantine: quarantine, member: member, hasMember: hasMember, usable: usable,
	}
}

func (c *checker) renditions(versions map[string]versionRec) (map[string]renditionRec, error) {
	records := map[string]renditionRec{}
	seen := map[renditionKey]struct{}{}
	err := c.eachRecord("data/file_renditions.jsonl", func(fields map[string]json.RawMessage) error {
		record := c.rendition(fields, versions, seen)
		if record.id == "" {
			return nil
		}
		if _, exists := records[record.id]; exists {
			c.add(codeDuplicate, entityRenditions, record.id)
			return nil
		}
		records[record.id] = record
		return nil
	})
	c.remember(entityRenditions, renditionIDs(records))
	return records, err
}

func renditionIDs(records map[string]renditionRec) map[string]struct{} {
	set := make(map[string]struct{}, len(records))
	for id := range records {
		set[id] = struct{}{}
	}
	return set
}

func (c *checker) rendition(fields map[string]json.RawMessage, versions map[string]versionRec, seen map[renditionKey]struct{}) renditionRec {
	id, ok := parseString(fields["id"])
	if !ok || !safeToken(id) {
		c.add(codeUnsafePath, entityRenditions, "")
		return renditionRec{}
	}
	versionID, ok := c.requiredRef(fields["file_version"], entityVersions, entityRenditions, id)
	if !ok {
		return renditionRec{id: id}
	}
	if _, exists := versions[versionID]; !exists {
		c.add(codeUnresolved, entityRenditions, id)
	}
	kind, kindOK := parseString(fields["kind"])
	number, numberOK := parseUint(fields["number"])
	media, mediaOK := parseString(fields["media_type"])
	size, sizeOK := parseUint(fields["size_bytes"])
	sum, sumOK := parseString(fields["sha256"])
	stamp, stampOK := parseString(fields["made_at"])
	member, hasMember, memberOK := optionalMember(fields["member"])
	usable := kindOK && validRenditionKind(kind) && numberOK && positive(number) && mediaOK && validMedia(media) && sizeOK && sumOK && validDigest(sum) && stampOK && validStamp(stamp) && memberOK
	if !usable {
		c.add(codeContradictory, entityRenditions, id)
	}
	if usable {
		key := renditionKey{versionID: versionID, kind: kind, number: number}
		if _, exists := seen[key]; exists {
			c.add(codeDuplicate, entityRenditions, id)
		}
		seen[key] = struct{}{}
	}
	return renditionRec{
		id: id, versionID: versionID, size: size, sha: sum, member: member, hasMember: hasMember, usable: usable,
	}
}

func (c *checker) links() error {
	seen := map[string]struct{}{}
	return c.eachRecord("data/file_links.jsonl", func(fields map[string]json.RawMessage) error {
		id, ok := parseString(fields["id"])
		if !ok || !safeToken(id) {
			c.add(codeUnsafePath, entityLinks, "")
			return nil
		}
		if _, exists := seen[id]; exists {
			c.add(codeDuplicate, entityLinks, id)
			return nil
		}
		seen[id] = struct{}{}
		from, fromOK := c.requiredRef(fields["from_file"], entityFiles, entityLinks, id)
		to, toOK := c.requiredRef(fields["to_file"], entityFiles, entityLinks, id)
		kind, kindOK := parseString(fields["kind"])
		if !kindOK || !validLinkKind(kind) || !fromOK || !toOK || from == "" || to == "" {
			if kindOK && !validLinkKind(kind) {
				c.add(codeContradictory, entityLinks, id)
			}
			return nil
		}
		return nil
	})
}

func (c *checker) relate(files map[string]fileRec, versions map[string]versionRec) {
	for _, version := range versions {
		if version.fileID == "" {
			continue
		}
		if _, ok := files[version.fileID]; !ok {
			c.add(codeUnresolved, entityVersions, version.id)
		}
	}
	for _, file := range files {
		version, ok := versions[file.current]
		if !ok {
			c.add(codeUnresolved, entityFiles, file.id)
			continue
		}
		if version.fileID != file.id {
			c.add(codeContradictory, entityFiles, file.id)
		}
	}
}

func (c *checker) plan(versions map[string]versionRec, renditions map[string]renditionRec, scope bool, withheldVersions, withheldRenditions map[string]string) ([]planned, map[string]struct{}) {
	known := map[string]struct{}{}
	var plans []planned
	for _, version := range versions {
		path, ok := originalPath(version.fileID, version.id)
		if !ok {
			c.add(codeUnsafePath, entityVersions, "")
			continue
		}
		known[path] = struct{}{}
		if version.hasMember && version.member != path {
			c.add(codeContradictory, entityVersions, version.id)
			continue
		}
		if !version.usable {
			continue
		}
		withheld := scope || withheldVersions[version.id] != ""
		if version.quarantine && !withheld {
			c.add(codeContradictory, entityVersions, version.id)
			withheld = true
		}
		item := planned{path: path, entity: entityVersions, id: version.id, sha: version.sha, size: version.size}
		c.queue(item, withheld, &plans)
	}
	for _, rendition := range renditions {
		version, ok := versions[rendition.versionID]
		if !ok {
			continue
		}
		path, ok := renditionPath(version.fileID, version.id, rendition.id)
		if !ok {
			c.add(codeUnsafePath, entityRenditions, "")
			continue
		}
		known[path] = struct{}{}
		if rendition.hasMember && rendition.member != path {
			c.add(codeContradictory, entityRenditions, rendition.id)
			continue
		}
		if !rendition.usable {
			continue
		}
		parentClosed := scope || withheldVersions[version.id] != "" || version.quarantine
		withheld := parentClosed || withheldRenditions[rendition.id] != ""
		item := planned{path: path, entity: entityRenditions, id: rendition.id, sha: rendition.sha, size: rendition.size}
		c.queue(item, withheld, &plans)
	}
	return plans, known
}

func (c *checker) queue(item planned, withheld bool, plans *[]planned) {
	_, present := c.archive.members[item.path]
	if present && withheld {
		c.add(codeContradictory, item.entity, item.id)
		return
	}
	if !present && !withheld {
		c.add(codeMissingBytes, item.entity, item.id)
		return
	}
	if present {
		*plans = append(*plans, item)
	}
}

func (c *checker) unknownDocuments(known map[string]struct{}) {
	for name := range c.archive.members {
		class := classify(name)
		if class.kind == "other" {
			continue
		}
		if class.kind == "unsafe" {
			c.add(codeUnsafePath, entityDocuments, "")
			continue
		}
		if _, ok := known[name]; !ok {
			c.add(codeUndeclaredMember, entityDocuments, "")
		}
	}
}

func (c *checker) consume(plans []planned) error {
	for _, item := range plans {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		member := c.archive.members[item.path]
		if item.size > maxVersionBytes || item.size != member.UncompressedSize64 {
			c.add(codeContradictory, item.entity, item.id)
			continue
		}
		got, err := hashMember(c.ctx, member, item.size)
		if err != nil {
			if errors.Is(err, errSize) {
				c.add(codeContradictory, item.entity, item.id)
				continue
			}
			return err
		}
		if got != c.archive.checksums[item.path] {
			return errors.New("consumed bytes differ from verified checksum")
		}
		if got != item.sha {
			c.add(codeContradictory, item.entity, item.id)
			continue
		}
		if item.entity == entityRenditions {
			c.renditionCount++
			continue
		}
		c.versionCount++
	}
	return nil
}

func (c *checker) result() Result {
	findings := append([]Finding(nil), c.findings...)
	exclusions := append([]Exclusion(nil), c.exclusions...)
	sortFindings(findings)
	sortExclusions(exclusions)
	return Result{
		Completeness: c.completeness,
		Versions:     c.versionCount,
		Renditions:   c.renditionCount,
		Exclusions:   exclusions,
		Findings:     findings,
	}
}

func (result Result) failure() error {
	parts := make([]string, len(result.Findings))
	for i, finding := range result.Findings {
		text := finding.Code
		if finding.Entity != "" {
			text += " " + finding.Entity
		}
		if finding.ID != "" {
			text += " " + finding.ID
		}
		parts[i] = text
	}
	return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(parts, "; "))
}

func positive(number uint64) bool {
	var zero uint64
	return number != zero
}
