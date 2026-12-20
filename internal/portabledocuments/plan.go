package portabledocuments

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	// DispositionInserted means the file's verified originals and destination
	// anchors are ready for a later insert. This package does not insert them.
	DispositionInserted = "inserted"
	// DispositionHeld means the file or link stays out of the write set.
	DispositionHeld = "held"
)

// verifiedRelationship is files.Link's stored kind for an API relationship.
// The file service accepts conversion_of, grouped_photo_source, and attachment,
// and stores conversion_of, photos_of, and email_attachment.
var verifiedRelationship = map[string]string{
	linkConversion: "conversion_of",
	linkPhotos:     "grouped_photo_source",
	linkAttachment: "attachment",
}

// Mapping is one explicit source id and the destination id a later write may use.
type Mapping struct {
	SourceID      string
	DestinationID string
}

// Mappings are the only destination matter, contact, and folder ids Plan will use.
type Mappings struct {
	Matters  []Mapping
	Contacts []Mapping
	Folders  []Mapping
}

// Handoff is the read-only destination plan for one archive.
//
// DomainWrites is always 0 and CommitAllowed is always false. Display names,
// access flags, and the other fields listed in Exclusions are not invented.
type Handoff struct {
	Completeness  string         `json:"completeness"`
	Documents     []DocumentPlan `json:"documents"`
	LinkIntents   []LinkIntent   `json:"link_intents"`
	HeldLinks     []HeldLink     `json:"held_links"`
	Findings      []Finding      `json:"findings"`
	Exclusions    []Exclusion    `json:"exclusions"`
	Renditions    int            `json:"renditions"`
	DomainWrites  int            `json:"domain_writes"`
	CommitAllowed bool           `json:"commit_allowed"`
	ReviewBlocked bool           `json:"review_blocked"`
}

// DocumentPlan is one source file in source version order.
type DocumentPlan struct {
	SourceID       string        `json:"source_id"`
	Disposition    string        `json:"disposition"`
	Code           string        `json:"code,omitempty"`
	CurrentVersion string        `json:"current_version"`
	Matter         Anchor        `json:"matter"`
	Contact        Anchor        `json:"contact"`
	Folder         Anchor        `json:"folder"`
	Versions       []VersionPlan `json:"versions"`
}

// Anchor is one source reference and, when it resolved, its destination id.
type Anchor struct {
	SourceID      string `json:"source_id,omitempty"`
	DestinationID string `json:"destination_id,omitempty"`
	Withheld      string `json:"withheld,omitempty"`
	Code          string `json:"code,omitempty"`
}

// VersionPlan is one source version. Number is the archived number.
type VersionPlan struct {
	SourceID  string `json:"source_id"`
	Number    uint64 `json:"number"`
	MediaType string `json:"media_type"`
	SizeBytes uint64 `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	SavedAt   string `json:"saved_at"`
	Original  string `json:"original"`
	Reason    string `json:"reason,omitempty"`
}

// LinkIntent is a file-service relationship both endpoints can accept.
type LinkIntent struct {
	SourceID          string `json:"source_id"`
	FromSource        string `json:"from_source"`
	ToSource          string `json:"to_source"`
	ArchiveKind       string `json:"archive_kind"`
	Relationship      string `json:"relationship"`
	DestinationMatter string `json:"destination_matter"`
}

// HeldLink is a relationship that is not a write intent.
type HeldLink struct {
	SourceID    string `json:"source_id"`
	FromSource  string `json:"from_source"`
	ToSource    string `json:"to_source"`
	ArchiveKind string `json:"archive_kind"`
	Disposition string `json:"disposition"`
	Code        string `json:"code"`
}

type indexedDestination struct {
	id   string
	code string
}

// Plan builds a destination handoff from one immutable archive.
//
// The archive is checked with the same reader Prepare uses. A checksum or
// other integrity failure returns no handoff. Cancellation returns no handoff.
// mappings are explicit; a source id that is missing, repeated with two
// destinations, or not a destination UUIDv7 does not receive a guessed id.
func Plan(ctx context.Context, input io.ReaderAt, size int64, mappings Mappings) (*Handoff, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	check, err := evaluate(ctx, input, size)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := check.result()
	if err := blockFindings(result); err != nil {
		return nil, err
	}
	prep, err := check.preparation(result)
	if err != nil {
		return nil, err
	}
	return planPreparation(ctx, prep, mappings)
}

func blockFindings(result Result) error {
	blocked := make([]Finding, 0, len(result.Findings))
	for _, finding := range result.Findings {
		if finding.Code == codeUnsupported && finding.Entity == entityLinks {
			continue
		}
		blocked = append(blocked, finding)
	}
	if len(blocked) == 0 {
		return nil
	}
	failed := result
	failed.Findings = blocked
	return failed.failure()
}

func planPreparation(ctx context.Context, prep *Preparation, mappings Mappings) (*Handoff, error) {
	matters := indexMappings(mappings.Matters)
	contacts := indexMappings(mappings.Contacts)
	folders := indexMappings(mappings.Folders)
	documents := make([]DocumentPlan, 0, len(prep.Files))
	bySource := make(map[string]DocumentPlan, len(prep.Files))
	findings := map[string]Finding{}
	for _, file := range prep.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		document := planDocument(file, matters, contacts, folders)
		documents = append(documents, document)
		bySource[document.SourceID] = document
		noteDocument(findings, document)
	}
	intents := []LinkIntent{}
	held := []HeldLink{}
	for _, link := range prep.Links {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		intent, heldLink := planLink(link, bySource)
		if intent != nil {
			intents = append(intents, *intent)
			continue
		}
		held = append(held, heldLink)
		addFinding(findings, Finding{Code: heldLink.Code, Entity: entityLinks, ID: heldLink.SourceID})
	}
	exclusions := append(contractExclusions(), prep.Exclusions...)
	sortExclusions(exclusions)
	listed := make([]Finding, 0, len(findings))
	for _, finding := range findings {
		listed = append(listed, finding)
	}
	sortFindings(listed)
	return &Handoff{
		Completeness:  prep.Completeness,
		Documents:     documents,
		LinkIntents:   intents,
		HeldLinks:     held,
		Findings:      listed,
		Exclusions:    exclusions,
		Renditions:    prep.Renditions,
		DomainWrites:  int(0),
		CommitAllowed: false,
		ReviewBlocked: true,
	}, nil
}

func planDocument(file File, matters, contacts, folders map[string]indexedDestination) DocumentPlan {
	matter := resolveAnchor(file.Matter, matters)
	contact := resolveAnchor(file.Contact, contacts)
	folder := resolveAnchor(file.Folder, folders)
	versions := make([]VersionPlan, len(file.Versions))
	for i, version := range file.Versions {
		versions[i] = VersionPlan{
			SourceID: version.ID, Number: version.Number, MediaType: version.MediaType,
			SizeBytes: version.SizeBytes, SHA256: version.SHA256, SavedAt: version.SavedAt,
			Original: version.Original, Reason: version.Reason,
		}
	}
	code := documentCode(file, matter, contact, folder, versions)
	disposition := DispositionHeld
	if code == "" {
		disposition = DispositionInserted
	}
	return DocumentPlan{
		SourceID: file.ID, Disposition: disposition, Code: code, CurrentVersion: file.CurrentVersion,
		Matter: matter, Contact: contact, Folder: folder, Versions: versions,
	}
}

func documentCode(file File, matter, contact, folder Anchor, versions []VersionPlan) string {
	var ranked []string
	if !file.Approved || !versionsVerified(versions) {
		ranked = append(ranked, codeWithheld)
	}
	if !currentIsLast(file.CurrentVersion, versions) {
		ranked = append(ranked, codeContradictory)
	}
	if file.restricted {
		ranked = append(ranked, codeUnsupported)
	}
	ranked = append(ranked, matter.Code, contact.Code, folder.Code)
	if folder.DestinationID != "" && matter.DestinationID == "" {
		ranked = append(ranked, codeUnresolved)
	}
	if matter.Code == "" && contact.Code == "" && folder.Code == "" && matter.DestinationID == "" && contact.DestinationID == "" {
		ranked = append(ranked, codeUnresolved)
	}
	return highest(ranked)
}

func versionsVerified(versions []VersionPlan) bool {
	if len(versions) == 0 {
		return false
	}
	for _, version := range versions {
		if version.Original != OriginalVerified || !validMedia(version.MediaType) || !validDigest(version.SHA256) || !validStamp(version.SavedAt) {
			return false
		}
	}
	return true
}

func currentIsLast(current string, versions []VersionPlan) bool {
	if len(versions) == 0 || current == "" {
		return false
	}
	return versions[len(versions)-1].SourceID == current
}

func highest(codes []string) string {
	// Earlier codes outrank later ones. An empty code is not a finding.
	for _, want := range []string{codeContradictory, codeUnsupported, codeWithheld, codeUnresolved} {
		for _, code := range codes {
			if code == want {
				return want
			}
		}
	}
	return ""
}

func resolveAnchor(ref Reference, index map[string]indexedDestination) Anchor {
	if ref.Withheld != "" {
		code := codeWithheld
		if ref.ID != "" {
			code = codeContradictory
		}
		return Anchor{SourceID: ref.ID, Withheld: ref.Withheld, Code: code}
	}
	if ref.ID == "" {
		return Anchor{}
	}
	got, ok := index[ref.ID]
	if !ok {
		return Anchor{SourceID: ref.ID, Code: codeUnresolved}
	}
	if got.code != "" {
		return Anchor{SourceID: ref.ID, Code: got.code}
	}
	return Anchor{SourceID: ref.ID, DestinationID: got.id}
}

func indexMappings(rows []Mapping) map[string]indexedDestination {
	index := make(map[string]indexedDestination, len(rows))
	for _, row := range rows {
		// Source ids follow the stored mapping rule, so a canonical
		// "matters:<MyCase ID>" from the persistent mapping resolves here.
		if !identityToken(row.SourceID) {
			continue
		}
		destination, ok := canonicalDestination(row.DestinationID)
		next := indexedDestination{id: destination}
		if !ok {
			next = indexedDestination{code: codeContradictory}
		}
		prev, seen := index[row.SourceID]
		if !seen {
			index[row.SourceID] = next
			continue
		}
		if prev.code != "" || next.code != "" || prev.id != next.id {
			index[row.SourceID] = indexedDestination{code: codeContradictory}
		}
	}
	return index
}

func canonicalDestination(value string) (string, bool) {
	id, err := domain.ParseID(value)
	if err != nil {
		return "", false
	}
	return string(id), true
}

func planLink(link Link, documents map[string]DocumentPlan) (*LinkIntent, HeldLink) {
	held := HeldLink{
		SourceID: link.ID, FromSource: link.FromFile, ToSource: link.ToFile,
		ArchiveKind: link.Kind, Disposition: DispositionHeld,
	}
	relationship, verified := verifiedRelationship[link.Kind]
	if !verified {
		held.Code = codeUnsupported
		return nil, held
	}
	from, fromOK := documents[link.FromFile]
	to, toOK := documents[link.ToFile]
	if !fromOK || !toOK || link.FromFile == "" || link.ToFile == "" {
		held.Code = codeUnresolved
		return nil, held
	}
	if link.FromFile == link.ToFile {
		held.Code = codeContradictory
		return nil, held
	}
	if from.Disposition != DispositionInserted || to.Disposition != DispositionInserted {
		held.Code = codeUnresolved
		return nil, held
	}
	if from.Matter.DestinationID == "" || from.Matter.DestinationID != to.Matter.DestinationID {
		held.Code = codeContradictory
		return nil, held
	}
	return &LinkIntent{
		SourceID: link.ID, FromSource: link.FromFile, ToSource: link.ToFile,
		ArchiveKind: link.Kind, Relationship: relationship, DestinationMatter: from.Matter.DestinationID,
	}, HeldLink{}
}

func noteDocument(findings map[string]Finding, document DocumentPlan) {
	if document.Code != "" {
		addFinding(findings, Finding{Code: document.Code, Entity: entityFiles, ID: document.SourceID})
	}
	for _, anchor := range []Anchor{document.Matter, document.Contact, document.Folder} {
		if anchor.Code != "" {
			addFinding(findings, Finding{Code: anchor.Code, Entity: entityFiles, ID: document.SourceID})
		}
	}
}

func addFinding(findings map[string]Finding, finding Finding) {
	findings[finding.Code+"\x00"+finding.Entity+"\x00"+finding.ID] = finding
}

func contractExclusions() []Exclusion {
	reasons := []struct{ entity, reason string }{
		{entityFiles, "display_name_unavailable"},
		{entityFiles, "arrived_name_unavailable"},
		{entityFiles, "attorney_only_unavailable"},
		{entityFiles, "shared_with_client_unavailable"},
		{entityFiles, "library_unavailable"},
		{entityFiles, "origin_unavailable"},
		{entityFiles, "source_unavailable"},
		{entityFiles, "version_how_unavailable"},
		{entityFiles, "status_unavailable"},
		{entityFiles, "category_unavailable"},
		{entityFiles, "financial_class_unavailable"},
		{entityFiles, "record_flag_unavailable"},
		{entityFiles, "note_unavailable"},
		{entityVersions, "service_assigns_version_number"},
		{entityVersions, "service_rejects_declared_digest"},
		{entityRenditions, "rendition_bytes_closed"},
		{"folders", "matter_membership_unchecked"},
	}
	exclusions := make([]Exclusion, len(reasons))
	for i, reason := range reasons {
		exclusions[i] = Exclusion{Entity: reason.entity, Reason: reason.reason}
	}
	return exclusions
}

// FormatHandoff renders counts only. It omits record ids, names, and digests.
func FormatHandoff(handoff *Handoff) string {
	if handoff == nil {
		return ""
	}
	var inserted, held int
	for _, document := range handoff.Documents {
		switch document.Disposition {
		case DispositionInserted:
			inserted++
		case DispositionHeld:
			held++
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Document destination plan. Declared completeness: %s.\n", handoff.Completeness)
	fmt.Fprintf(&text, "Files: %d.\n", len(handoff.Documents))
	fmt.Fprintf(&text, "Ready files: %d.\n", inserted)
	fmt.Fprintf(&text, "Held files: %d.\n", held)
	fmt.Fprintf(&text, "Link intents: %d.\n", len(handoff.LinkIntents))
	fmt.Fprintf(&text, "Held links: %d.\n", len(handoff.HeldLinks))
	fmt.Fprintf(&text, "Verified renditions left closed: %d.\n", handoff.Renditions)
	fmt.Fprintf(&text, "Exclusions: %d.\n", len(handoff.Exclusions))
	fmt.Fprintf(&text, "Domain writes: %d.\n", handoff.DomainWrites)
	return text.String()
}
