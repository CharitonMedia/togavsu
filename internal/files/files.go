package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// NewFile describes a file an in-core producer (upload publish, the editor, Doc
// Tender, the drop folder, a module through the API) adds with its first version.
type NewFile struct {
	// author and status are validated publication metadata; they never change access or the audit caller.
	author           domain.ID
	status           string
	Name             string
	MatterID         domain.ID
	ContactID        domain.ID
	FolderID         domain.ID
	AttorneyOnly     bool
	SharedWithClient bool
	Library          bool
	MediaType        string
	// Source is upload, client_upload, editor, email, zoom, drop_folder, importer or a module id.
	Source string
	// How is the first version's how: upload, editor, editor_run, conversion, grouping or module.
	How string
	// Origin is firm or received. Empty means received for client, email and drop sources.
	Origin string
	// FinancialClass is general, receipt or invoice_pdf. Accountants read only the last two.
	FinancialClass string
	Note           string
	// created adds file.created beside file.version_created (publishFile, bulkFile).
	created bool
	// unassigned is a module's publish with no matter under its unassigned grant,
	// which uploadGrant and checkGrant already allowed.
	unassigned bool
	// Record keeps the file as a record: its content never changes and it can't be
	// trashed, purged or moved to another matter. Only creation sets it (REC-01).
	Record bool
	// Historical import metadata (IMPORT-06). Category reuses the native files.category column.
	Category                string
	Imported                bool
	SourceDate              string
	DocumentType            string
	ImportSummary           string
	SourceStatus            string
	SourceUnavailableReason string
}

// ImportMetadata is the historical source metadata retained on an imported file.
type ImportMetadata struct {
	SourceDate              *string  `json:"source_date"`
	CategoryID              *string  `json:"category_id"`
	DocumentType            *string  `json:"document_type"`
	Summary                 *string  `json:"summary"`
	SourceStatus            string   `json:"source_status"`
	SourceUnavailableReason *string  `json:"source_unavailable_reason"`
	MissingFields           []string `json:"missing_fields"`
}

// FileView is the File contract shape after access checks.
type FileView struct {
	ID         domain.ID  `json:"id"`
	CreatedAt  string     `json:"created_at"`
	CreatedBy  domain.ID  `json:"created_by"`
	UpdatedAt  string     `json:"updated_at"`
	Name       string     `json:"name"`
	Extension  string     `json:"extension"`
	MatterID   *domain.ID `json:"matter_id"`
	ContactID  *domain.ID `json:"contact_id"`
	FolderID   *domain.ID `json:"folder_id"`
	CategoryID *string    `json:"category_id"`
	// DocumentTypeID is the document type staff set, a document_types key.
	DocumentTypeID   *string    `json:"document_type_id"`
	Status           *string    `json:"status"`
	Origin           string     `json:"origin"`
	FinancialClass   *string    `json:"financial_classification"`
	AttorneyOnly     bool       `json:"attorney_only"`
	SharedWithClient bool       `json:"shared_with_client"`
	Library          bool       `json:"library"`
	Source           string     `json:"source"`
	ArrivedAs        string     `json:"arrived_as"`
	LockedFields     []string   `json:"locked_fields"`
	CurrentVersionID *domain.ID `json:"current_version_id"`
	TrashedAt        *string    `json:"trashed_at"`
	TrashedBy        *domain.ID `json:"trashed_by"`
	// Record is true for a file kept as a record (REC-01).
	Record   bool     `json:"record"`
	Warnings []string `json:"warnings"`
	// MarkdownName is the Markdown copy's name: the file's base name with .md.
	MarkdownName string `json:"markdown_name,omitempty"`
	// ImportMetadata carries historical import metadata on firm reads (IMPORT-06).
	ImportMetadata *ImportMetadata `json:"import_metadata,omitempty"`
	// DocTenderLabels is Doc Tender's own output, on firm API reads of a file it has
	// published (Handler.Labels). It is not what staff set.
	DocTenderLabels *DocLabels `json:"doc_tender_labels,omitempty"`
}

// DocLabels is what Doc Tender's label says about a document beyond its name, summary
// and category, as stored on the result. An empty value means the label didn't say.
type DocLabels struct {
	Status     string        `json:"status"`
	Provenance string        `json:"provenance"`
	Parties    []string      `json:"parties"`
	DocType    string        `json:"doc_type"`
	Discovery  *DocDiscovery `json:"discovery"`
}

// DocDiscovery is a discovery document's tags; nil on any other document.
type DocDiscovery struct {
	Role  string `json:"role"`
	Phase string `json:"phase"`
	Kind  string `json:"kind"`
}

func optID(id domain.ID) *domain.ID {
	if id == "" {
		return nil
	}
	return &id
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func view(f fileRow, warnings []string) FileView {
	if warnings == nil {
		warnings = []string{}
	}
	v := FileView{
		ID: f.ID, CreatedAt: domain.FormatUTC(f.CreatedAt), CreatedBy: f.CreatedBy, UpdatedAt: domain.FormatUTC(f.UpdatedAt),
		Name: f.Name, Extension: f.Extension, MatterID: optID(f.MatterID), ContactID: optID(f.ContactID),
		FolderID: optID(domain.ID(f.Folder)), CategoryID: optString(f.Category), DocumentTypeID: optString(f.DocumentTypeID), Status: optString(f.Status),
		Origin: f.Origin, AttorneyOnly: f.AttorneyOnly, SharedWithClient: f.SharedWithClient, Library: f.Library,
		Source: f.Source, ArrivedAs: f.ArrivedName, LockedFields: lockedFields(f), CurrentVersionID: optID(f.CurrentVersionID),
		TrashedBy: optID(f.TrashedBy), Record: f.Record, Warnings: warnings, MarkdownName: MarkdownName(f.Name),
		ImportMetadata: fileImportMetadata(f),
	}
	if f.FinancialClass != "" && f.FinancialClass != string(domain.FileGeneral) {
		v.FinancialClass = optString(f.FinancialClass)
	}
	if f.TrashedAt != zero {
		at := domain.FormatUTC(domain.FromUnixMicro(f.TrashedAt))
		v.TrashedAt = &at
	}
	return v
}

// viewFor shapes a file for p: client portal reads do not expose internal import metadata.
func viewFor(p domain.Principal, f fileRow, warnings []string) FileView {
	v := view(f, warnings)
	if clientOnly(p) {
		v.ImportMetadata = nil
	}
	return v
}

func fileMissingImportFields(f fileRow) []string {
	missing := []string{}
	if f.SourceDate == "" {
		missing = append(missing, "source_date")
	}
	if f.SourceCategory == "" {
		missing = append(missing, "category_id")
	}
	if f.DocumentType == "" {
		missing = append(missing, "document_type")
	}
	if f.ImportSummary == "" {
		missing = append(missing, "summary")
	}
	return missing
}

func fileImportMetadata(f fileRow) *ImportMetadata {
	if !f.Imported {
		return nil
	}
	status := f.SourceStatus
	if status == "" {
		status = "available"
	}
	return &ImportMetadata{
		SourceDate:              optString(f.SourceDate),
		CategoryID:              optString(f.SourceCategory),
		DocumentType:            optString(f.DocumentType),
		Summary:                 optString(f.ImportSummary),
		SourceStatus:            status,
		SourceUnavailableReason: optString(f.SourceUnavailableReason),
		MissingFields:           fileMissingImportFields(f),
	}
}

func fileImportAuditSummary(f fileRow) string {
	status := f.SourceStatus
	if status == "" {
		status = "available"
	}
	date := f.SourceDate
	if date == "" {
		date = "missing"
	}
	cat := f.SourceCategory
	if cat == "" {
		cat = "missing"
	}
	docType := f.DocumentType
	if docType == "" {
		docType = "missing"
	}
	sumState := "present"
	if f.ImportSummary == "" {
		sumState = "missing"
	}
	parts := []string{
		"source_status=" + status,
		"source_date=" + date,
		"category_id=" + cat,
		"document_type=" + docType,
		"summary=" + sumState,
	}
	if f.SourceUnavailableReason != "" {
		parts = append(parts, "source_unavailable_reason="+f.SourceUnavailableReason)
	}
	missing := fileMissingImportFields(f)
	if len(missing) == 0 {
		parts = append(parts, "missing=none")
	} else {
		parts = append(parts, "missing="+strings.Join(missing, ","))
	}
	return strings.Join(parts, " ")
}

func parseSourceDate(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) == len(time.DateOnly) {
		if _, err := time.Parse(time.DateOnly, raw); err == nil {
			return raw, nil
		}
		return "", domain.Invalid("source_date", "source_date must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", domain.Invalid("source_date", "source_date must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	return t.UTC().Format(time.RFC3339), nil
}

// ClientImportRefusal answers a client portal user who attempts to set historical import metadata.
const ClientImportRefusal = "Only the firm can publish imported file metadata."

type validatedImportMeta struct {
	category                string
	imported                bool
	sourceDate              string
	documentType            string
	summary                 string
	sourceStatus            string
	sourceUnavailableReason string
}

func validateImportMeta(p domain.Principal, in Publish) (validatedImportMeta, error) {
	var out validatedImportMeta
	if in.CategoryID != nil {
		out.category = strings.TrimSpace(*in.CategoryID)
	}
	out.sourceDate = strings.TrimSpace(in.SourceDate)
	out.documentType = strings.TrimSpace(in.DocumentType)
	out.summary = strings.TrimSpace(in.Summary)
	out.sourceStatus = strings.TrimSpace(in.SourceStatus)
	out.sourceUnavailableReason = strings.TrimSpace(in.SourceUnavailableReason)
	hasImportFields := out.sourceDate != "" || out.documentType != "" || out.summary != "" ||
		out.sourceStatus != "" || out.sourceUnavailableReason != ""
	if (in.Imported != nil && *in.Imported || hasImportFields || in.CategoryID != nil) && clientOnly(p) {
		return validatedImportMeta{}, domain.Forbidden(ClientImportRefusal)
	}
	if in.Imported != nil && !*in.Imported && (hasImportFields || in.CategoryID != nil) {
		return validatedImportMeta{}, domain.Invalid("imported", "import metadata fields require imported to be true")
	}
	out.imported = (in.Imported != nil && *in.Imported) || hasImportFields
	if in.CategoryID != nil && !out.imported {
		return validatedImportMeta{}, domain.Invalid("category_id", "category_id on publish is only allowed for historical imports")
	}
	if out.sourceDate != "" {
		parsed, err := parseSourceDate(out.sourceDate)
		if err != nil {
			return validatedImportMeta{}, err
		}
		out.sourceDate = parsed
	}
	if out.imported {
		switch out.sourceStatus {
		case "":
			if out.sourceUnavailableReason != "" {
				return validatedImportMeta{}, domain.Invalid("source_unavailable_reason", "source_unavailable_reason requires source_status unavailable")
			}
			out.sourceStatus = "available"
		case "available":
			if out.sourceUnavailableReason != "" {
				return validatedImportMeta{}, domain.Invalid("source_unavailable_reason", "source_unavailable_reason is only allowed when source_status is unavailable")
			}
		case "unavailable":
			if out.sourceUnavailableReason == "" {
				return validatedImportMeta{}, domain.Invalid("source_unavailable_reason", "source_unavailable_reason is required when source_status is unavailable")
			}
		default:
			return validatedImportMeta{}, domain.Invalid("source_status", "source_status must be available or unavailable")
		}
	}
	return out, nil
}

// MarkdownName is a file's Markdown copy name: the base name with .md. It is computed
// from the current name, so a rename carries the copy's name with it.
func MarkdownName(name string) string {
	ext := path.Ext(name)
	if strings.EqualFold(ext, ".md") {
		return name
	}
	return strings.TrimSuffix(name, ext) + ".md"
}

func extensionOf(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

func validName(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return domain.Invalid("name", "a file needs a name")
	case !utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00"):
		return domain.Invalid("name", "a file name cannot contain slashes or control characters")
	case len(name) > maxName:
		return domain.Invalid("name", "the file name is too long")
	}
	return nil
}

// maxName is the common file-system name limit in bytes.
const maxName = 1<<8 - 1

// libraryPlacement refuses a library file that names a matter or contact.
func libraryPlacement(library bool, matter, contact domain.ID) error {
	if !library {
		return nil
	}
	if matter != "" {
		return domain.Invalid("matter_id", "a library file has no matter")
	}
	if contact != "" {
		return domain.Invalid("contact_id", "a library file has no contact")
	}
	return nil
}

func validHow(how string) bool {
	switch how {
	case "upload", "editor", "editor_run", "conversion", "grouping", "module":
		return true
	}
	return false
}

// mediaTypeOf guesses a media type from the name's extension.
func mediaTypeOf(name string) string {
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// receivedSource is a source whose files come from clients or other parties.
func receivedSource(src string) bool {
	switch src {
	case "client_upload", "email", "zoom":
		return true
	}
	return false
}

// storeBytes streams r to the default backend under key and returns the backend and
// the SHA-256 it hashed on the way. A size or declared hash mismatch removes the bytes.
func (s *Service) storeBytes(ctx context.Context, key domain.ID, r io.Reader, size int64, wantSHA string) (location, string, error) {
	if size < zero {
		return location{}, "", domain.Invalid("size_bytes", "size must be known")
	}
	max, err := s.intSetting(ctx, "files.max_upload_bytes")
	if demo.Enabled && max > demo.MaxUploadBytes {
		max = demo.MaxUploadBytes
	}
	if err != nil {
		return location{}, "", err
	}
	if size > max {
		return location{}, "", domain.Invalid("size_bytes", fmt.Sprintf("the largest file is %d bytes", max))
	}
	h := storage.NewHashingReader(io.LimitReader(r, size))
	loc, err := s.putObject(ctx, string(key), h, size)
	if err != nil {
		return location{}, "", err
	}
	if h.N != size || longerThan(r) || (wantSHA != "" && h.Sum() != wantSHA) {
		s.dropObject(ctx, loc)
		return location{}, "", domain.Conflict("the bytes stored do not match the declared size and sha256")
	}
	return loc, h.Sum(), nil
}

// longerThan reports whether r still has bytes after its declared size was read, so
// a stream longer than declared is refused instead of saved truncated.
func longerThan(r io.Reader) bool {
	var one [1]byte
	n, _ := io.ReadFull(r, one[:])
	return n > int(zero)
}

// dropObject deletes stored bytes; used to undo a put whose record did not commit.
func (s *Service) dropObject(ctx context.Context, loc location) {
	if raw, _, err := s.adapter(ctx, loc.Backend); err == nil {
		_ = raw.Delete(context.WithoutCancel(ctx), loc.Key)
	}
}

// Create adds a file and its first version from r, for in-core producers.
func (s *Service) Create(ctx context.Context, p domain.Principal, nf NewFile, r io.Reader, size int64) (FileView, error) {
	return s.create(ctx, p, nf, r, size, "", nil)
}

func (s *Service) create(ctx context.Context, p domain.Principal, nf NewFile, r io.Reader, size int64, wantSHA string,
	extra func(ctx context.Context, f fileRow, v domain.FileVersion) error) (FileView, error) {
	if err := validName(nf.Name); err != nil {
		return FileView{}, err
	}
	if nf.How == "" {
		nf.How = "upload"
	}
	if !validHow(nf.How) {
		return FileView{}, domain.Invalid("how", "unknown version source")
	}
	if nf.Source == "" {
		nf.Source = sourceFor(p)
	}
	if nf.MediaType == "" {
		nf.MediaType = mediaTypeOf(nf.Name)
	}
	if nf.Origin == "" {
		nf.Origin = "firm"
		if receivedSource(nf.Source) {
			nf.Origin = "received"
		}
	}
	if nf.Origin != "firm" && nf.Origin != "received" {
		return FileView{}, domain.Invalid("origin", "origin is firm or received")
	}
	if nf.Source == "client_upload" && clientOnly(p) {
		// The client uploaded it, so it is shared with them and never attorney-only.
		nf.SharedWithClient, nf.AttorneyOnly = true, false
	}
	class := nf.FinancialClass
	if class == "" {
		class = string(domain.FileGeneral)
	}
	switch domain.FileClass(class) {
	case domain.FileGeneral, domain.FileReceipt, domain.FileInvoicePDF:
	case domain.FileTrustRecord:
		if p.Source != domain.SourceSystem {
			return FileView{}, domain.Invalid("financial_classification", "unknown class")
		}
	default:
		return FileView{}, domain.Invalid("financial_classification", "unknown class")
	}
	if err := libraryPlacement(nf.Library, nf.MatterID, nf.ContactID); err != nil {
		return FileView{}, err
	}
	if nf.unassigned {
		if nf.MatterID != "" || nf.AttorneyOnly {
			return FileView{}, domain.Forbidden("an unassigned module file has no matter and is not attorney-only")
		}
	} else if err := s.canWriteTo(ctx, p, nf.MatterID, nf.ContactID, nf.AttorneyOnly); err != nil {
		return FileView{}, err
	}
	if err := s.checkFolder(ctx, nf.FolderID, nf.MatterID); err != nil {
		return FileView{}, err
	}
	if nf.Category != "" {
		if !nf.Imported {
			return FileView{}, domain.Invalid("category_id", "category_id on publish is only allowed for historical imports")
		}
		ok, err := s.st.categoryExists(ctx, nf.Category)
		if err != nil {
			return FileView{}, err
		}
		if !ok {
			return FileView{}, domain.Invalid("category_id", "unknown category")
		}
	}
	by := actor(p, domain.SystemUserID)
	if nf.author != "" {
		by = nf.author
	}
	fm, err := s.meta(by)
	if err != nil {
		return FileView{}, err
	}
	vm, err := s.meta(by)
	if err != nil {
		return FileView{}, err
	}
	loc, sha, err := s.storeBytes(ctx, vm.ID, r, size, wantSHA)
	if err != nil {
		return FileView{}, err
	}
	status := nf.status
	if status == "" && nf.Origin == "received" {
		status = "received"
	}
	sourceCat := ""
	if nf.Imported {
		sourceCat = nf.Category
	}
	f := fileRow{File: domain.File{
		Meta: fm, Name: nf.Name, Extension: extensionOf(nf.Name), MatterID: nf.MatterID, ContactID: nf.ContactID,
		Folder: string(nf.FolderID), Category: nf.Category, Status: status, Origin: nf.Origin, AttorneyOnly: nf.AttorneyOnly,
		SharedWithClient: nf.SharedWithClient, Library: nf.Library, Source: nf.Source, ArrivedName: nf.Name,
		LockedFields: "[]", CurrentVersionID: vm.ID,
	}, FinancialClass: class, Record: nf.Record,
		Imported: nf.Imported, SourceDate: nf.SourceDate, SourceCategory: sourceCat, DocumentType: nf.DocumentType,
		ImportSummary: nf.ImportSummary, SourceStatus: nf.SourceStatus, SourceUnavailableReason: nf.SourceUnavailableReason}
	if nf.Imported && f.Category != "" {
		lock(&f, "category")
	}
	v := domain.FileVersion{
		Meta: vm, FileID: fm.ID, Number: int(zero) + 1, StorageBackendID: loc.Backend, StorageKey: string(vm.ID), SizeBytes: size,
		SHA256: sha, MediaType: nf.MediaType, SavedBy: by, SavedAt: us(vm.CreatedAt), How: nf.How, Note: nf.Note,
	}
	var warnings []string
	if nf.MatterID != "" {
		if warnings, err = s.duplicateWarnings(ctx, p, nf.MatterID, sha); err != nil {
			s.dropObject(ctx, loc)
			return FileView{}, err
		}
	}
	err = s.tx(ctx, func(ctx context.Context) error {
		if err := s.st.insertFile(ctx, f); err != nil {
			return err
		}
		if err := s.st.appendVersion(ctx, v); err != nil {
			return err
		}
		if err := s.st.setLocation(ctx, v.ID, "version", loc, us(vm.CreatedAt)); err != nil {
			return err
		}
		if err := s.record(ctx, p, "file", f.ID, "name", "", f.Name); err != nil {
			return err
		}
		if err := s.record(ctx, p, "file", f.ID, "version", "", versionNote(v)); err != nil {
			return err
		}
		if f.Category != "" {
			if err := s.record(ctx, p, "file", f.ID, "category", "", f.Category); err != nil {
				return err
			}
		}
		if f.Imported {
			if err := s.record(ctx, p, "file", f.ID, "import_metadata", "", fileImportAuditSummary(f)); err != nil {
				return err
			}
		}
		if nf.created {
			if err := s.event(ctx, p, f, "file.created", "Created "+f.Name); err != nil {
				return err
			}
		}
		if err := s.event(ctx, p, f, "file.version_created", domain.FileAddedSummary+f.Name); err != nil {
			return err
		}
		if extra != nil {
			return extra(ctx, f, v)
		}
		return nil
	})
	if err != nil {
		s.dropObject(ctx, loc)
		return FileView{}, err
	}
	if b := batchOf(ctx); b != nil {
		// The bulk transaction has not committed yet.
		b.rollback = append(b.rollback, func(after context.Context) { s.dropObject(context.WithoutCancel(after), loc) })
		b.commit = append(b.commit, func(after context.Context) { s.versionCreated(after, f, v) })
		return viewFor(p, f, warnings), nil
	}
	s.versionCreated(ctx, f, v)
	return viewFor(p, f, warnings), nil
}

func versionNote(v domain.FileVersion) string {
	return fmt.Sprintf("v%d %s %s %d bytes", v.Number, v.How, v.SHA256, v.SizeBytes)
}

func (s *Service) versionCreated(ctx context.Context, f fileRow, v domain.FileVersion) {
	if s.onVersion != nil {
		s.onVersion(context.WithoutCancel(ctx), VersionCreated{
			FileID: f.ID, VersionID: v.ID, MatterID: f.MatterID, Number: v.Number, How: v.How, Source: f.Source, Library: f.Library,
			FinancialClass: f.FinancialClass,
		})
	}
}

// SaveOptions describe a new version.
type SaveOptions struct {
	How       string
	MediaType string
	Note      string
	// Extension, when set, changes the file's extension (the editor saves other
	// formats as DOCX).
	Extension string
	// CheckLocked, when set, runs inside the transaction while the file row lock
	// is held, before the new version is appended. Returning an error aborts the
	// save and drops the staged bytes.
	CheckLocked func(FileView) error
}

// SaveVersion adds the next version of a file from r. Nothing is overwritten.
func (s *Service) SaveVersion(ctx context.Context, p domain.Principal, fileID domain.ID, r io.Reader, size int64, opt SaveOptions) (VersionView, error) {
	return s.saveVersion(ctx, p, fileID, r, size, "", opt, nil)
}

func (s *Service) saveVersion(ctx context.Context, p domain.Principal, fileID domain.ID, r io.Reader, size int64, wantSHA string,
	opt SaveOptions, extra func(ctx context.Context, v domain.FileVersion) error) (VersionView, error) {
	if opt.How == "" {
		opt.How = "upload"
	}
	if !validHow(opt.How) {
		return VersionView{}, domain.Invalid("how", "unknown version source")
	}
	f, err := s.loadFile(ctx, fileID)
	if err != nil {
		return VersionView{}, err
	}
	if err := s.writable(ctx, p, f); err != nil {
		return VersionView{}, err
	}
	if err := keptAsRecord(f); err != nil {
		return VersionView{}, err
	}
	if f.TrashedAt != zero {
		return VersionView{}, domain.Conflict("restore the file from the trash before saving to it")
	}
	by := actor(p, f.CreatedBy)
	vm, err := s.meta(by)
	if err != nil {
		return VersionView{}, err
	}
	loc, sha, err := s.storeBytes(ctx, vm.ID, r, size, wantSHA)
	if err != nil {
		return VersionView{}, err
	}
	var v domain.FileVersion
	err = s.tx(ctx, func(ctx context.Context) error {
		f, err := s.st.lockFile(ctx, fileID)
		if err != nil {
			return err
		}
		if err := s.writable(ctx, p, f); err != nil {
			return err
		}
		if err := keptAsRecord(f); err != nil {
			return err
		}
		if f.TrashedAt != zero || f.PurgedAt != zero {
			return domain.Conflict("restore the file from the trash before saving to it")
		}
		if opt.CheckLocked != nil {
			if err := opt.CheckLocked(view(f, nil)); err != nil {
				return err
			}
		}
		prior, err := s.st.listVersions(ctx, fileID)
		if err != nil {
			return err
		}
		media := opt.MediaType
		if media == "" && len(prior) > 0 {
			media = prior[len(prior)-1].MediaType
		}
		v = domain.FileVersion{
			Meta: vm, FileID: fileID, Number: len(prior) + 1, StorageBackendID: loc.Backend, StorageKey: string(vm.ID),
			SizeBytes: size, SHA256: sha, MediaType: media, SavedBy: by, SavedAt: us(vm.CreatedAt), How: opt.How, Note: opt.Note,
		}
		if err := s.st.appendVersion(ctx, v); err != nil {
			return err
		}
		if err := s.st.setLocation(ctx, v.ID, "version", loc, us(vm.CreatedAt)); err != nil {
			return err
		}
		old := f.Name
		f.CurrentVersionID, f.UpdatedAt = v.ID, vm.CreatedAt
		if ext := strings.ToLower(strings.TrimPrefix(opt.Extension, ".")); ext != "" && ext != f.Extension {
			f.Name = strings.TrimSuffix(f.Name, path.Ext(f.Name)) + "." + ext
			f.Extension = ext
		}
		if err := s.st.updateFile(ctx, f); err != nil {
			return err
		}
		if old != f.Name {
			if err := s.record(ctx, p, "file", f.ID, "name", old, f.Name); err != nil {
				return err
			}
		}
		if err := s.record(ctx, p, "file", f.ID, "version", "", versionNote(v)); err != nil {
			return err
		}
		if err := s.event(ctx, p, f, "file.version_created", fmt.Sprintf("Saved version %d of %s", v.Number, f.Name)); err != nil {
			return err
		}
		if extra != nil {
			return extra(ctx, v)
		}
		return nil
	})
	if err != nil {
		s.dropObject(ctx, loc)
		return VersionView{}, err
	}
	if b := batchOf(ctx); b != nil {
		savedFile, getErr := s.st.getFile(ctx, fileID)
		b.rollback = append(b.rollback, func(after context.Context) { s.dropObject(context.WithoutCancel(after), loc) })
		if getErr == nil {
			b.commit = append(b.commit, func(after context.Context) { s.versionCreated(after, savedFile, v) })
		}
		return s.versionView(ctx, v)
	}
	f, err = s.st.getFile(ctx, fileID)
	if err == nil {
		s.versionCreated(ctx, f, v)
	}
	return s.versionView(ctx, v)
}

// Get reads one file the caller may see.
func (s *Service) Get(ctx context.Context, p domain.Principal, id domain.ID) (FileView, error) {
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return FileView{}, err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return FileView{}, err
	}
	return viewFor(p, f, nil), nil
}

// LockFile reads one file under FOR UPDATE inside the caller's transaction,
// verifying read access while the row lock is held.
func (s *Service) LockFile(ctx context.Context, p domain.Principal, id domain.ID) (FileView, error) {
	f, err := s.lockedFile(ctx, id)
	if err != nil {
		return FileView{}, err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return FileView{}, err
	}
	return viewFor(p, f, nil), nil
}

// CheckEventVisibility checks the retained row's current placement for event delivery.
// Purging removes bytes and ordinary read access, but must not suppress file.purged
// or earlier events still awaiting enqueue. No file content or metadata is returned.
func (s *Service) CheckEventVisibility(ctx context.Context, p domain.Principal, id domain.ID) error {
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return err
	}
	// Reuse the normal read policy, ignoring only the purge marker on this copy.
	f.PurgedAt = zero
	return s.visible(ctx, p, f)
}

// ListQuery filters a file list. Text matches the name and the newest Markdown copy.
type ListQuery struct {
	MatterID  domain.ID
	ContactID domain.ID
	FolderID  *domain.ID
	Trashed   bool
	Library   *bool
	// CategoryID and DocumentTypeID match a catalog row's key or id.
	CategoryID     string
	DocumentTypeID string
	AttorneyOnly   *bool
	Text           string
	Cursor         domain.ID
	Limit          int
}

// List returns the files the caller may see, in id order, with the next cursor.
// Every row passes the same role, client-scope and attorney-only check as a direct read.
func (s *Service) List(ctx context.Context, p domain.Principal, q ListQuery) ([]FileView, domain.ID, error) {
	fq := fileQuery{MatterID: q.MatterID, ContactID: q.ContactID, Trashed: q.Trashed, Library: q.Library, Text: q.Text, CurrentText: clientOnly(p), After: q.Cursor,
		Category: q.CategoryID, DocumentType: q.DocumentTypeID, AttorneyOnly: q.AttorneyOnly}
	if q.FolderID != nil {
		folder := string(*q.FolderID)
		fq.Folder = &folder
	}
	views := map[domain.ID]domain.MatterView{}
	if q.MatterID != "" {
		view, err := s.policy.Matters.View(ctx, p, q.MatterID)
		if err != nil {
			return nil, "", err
		}
		if clientOnly(p) && !p.HasRole(domain.RoleAccountant) && !view.ClientMatter {
			return nil, "", domain.NotFound("matter")
		}
		views[q.MatterID] = view
	}
	var out []FileView
	for {
		if q.Limit > int(zero) {
			fq.Limit = q.Limit + 1
		}
		rows, err := s.st.listFiles(ctx, fq)
		if err != nil {
			return nil, "", err
		}
		for _, f := range rows {
			fq.After = f.ID
			d, err := s.decide(ctx, p, f, domain.ActionRead, views)
			if err != nil {
				return nil, "", err
			}
			if !d.Allow {
				continue
			}
			if q.Limit > int(zero) && len(out) == q.Limit {
				return out, out[len(out)-1].ID, nil
			}
			out = append(out, viewFor(p, f, nil))
		}
		if q.Limit <= int(zero) || len(rows) < fq.Limit {
			return out, "", nil
		}
	}
}

// Search is Files search: the name and the Markdown copy, inside the caller's access. A
// client's search skips a copy made from an older version, so until a new version is
// processed it matches on the name alone.
func (s *Service) Search(ctx context.Context, p domain.Principal, text string, limit int) ([]FileView, error) {
	if strings.TrimSpace(text) == "" {
		return []FileView{}, nil
	}
	out, _, err := s.List(ctx, p, ListQuery{Text: text, Limit: limit})
	return out, err
}

// SearchExcerpt is the text of the file's Markdown copy around the first match of
// query, search.excerpt_chars characters long. It's empty when there's no copy or
// the copy doesn't hold query. It reads only as far as the excerpt needs, at most
// searchReadCap bytes, and a bad or missing copy is an error here but never an
// admin alert: opening or downloading the file is what raises that.
func (s *Service) SearchExcerpt(ctx context.Context, p domain.Principal, fileID domain.ID, query string) (string, error) {
	n, err := s.intSetting(ctx, "search.excerpt_chars")
	if err != nil {
		return "", err
	}
	f, err := s.loadFile(ctx, fileID)
	if err != nil {
		return "", err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return "", err
	}
	// Only the current version's Markdown copy, and none from a quarantined version,
	// which every other read holds back until the caller confirms.
	if f.CurrentVersionID == "" {
		return "", nil
	}
	v, err := s.st.getVersion(ctx, f.CurrentVersionID)
	if err != nil {
		return "", err
	}
	q, err := s.st.quarantined(ctx, v)
	if err != nil || q {
		return "", err
	}
	rs, err := s.st.renditionsOf(ctx, f.ID, "")
	if err != nil {
		return "", err
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].Kind == "markdown" && rs[i].FileVersionID == v.ID {
			return s.excerptFrom(ctx, renditionObject(rs[i], f.ID), query, int(n))
		}
	}
	return "", nil
}

// searchReadCap is the most of a Markdown copy search reads for one excerpt.
const searchReadCap = 256 << 10

// excerptFrom reads o until the excerpt is settled, the copy ends, or the cap.
// A copy that ends inside the cap is checked against its checksum; a longer one
// is read only in part, so it isn't. Nothing here alerts the admins.
func (s *Service) excerptFrom(ctx context.Context, o object, query string, n int) (string, error) {
	loc, err := s.st.location(ctx, o.ID, o.Home)
	if err != nil {
		return "", err
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return "", err
	}
	v, err := storage.OpenVerified(ctx, b, loc.Key, o.Size, o.SHA)
	if err != nil {
		return "", err
	}
	defer v.Close()
	buf := make([]byte, 0, 32<<10)
	chunk := make([]byte, 32<<10)
	for len(buf) < searchReadCap {
		want := min(len(chunk), searchReadCap-len(buf))
		k, err := v.Read(chunk[:want])
		buf = append(buf, chunk[:k]...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if _, settled := excerptOf(string(buf), query, n); settled {
			break
		}
	}
	text, _ := excerptOf(string(buf), query, n)
	return text, nil
}

// excerpt is up to n characters of text centred on the first case-insensitive match
// of query, with runs of white space as one space. No match gives "".
func excerpt(text, query string, n int) string {
	out, _ := excerptOf(text, query, n)
	return out
}

// excerptOf is excerpt, and whether more text after this could no longer change it.
func excerptOf(text, query string, n int) (string, bool) {
	body := []rune(strings.Join(strings.Fields(text), " "))
	q := []rune(strings.Join(strings.Fields(query), " "))
	if len(q) == 0 || n <= 0 {
		return "", true
	}
	at := -1
	for i := 0; i+len(q) <= len(body) && at < 0; i++ {
		at = i
		for j, r := range q {
			if unicode.ToLower(body[i+j]) != unicode.ToLower(r) {
				at = -1
				break
			}
		}
	}
	if at < 0 {
		return "", false
	}
	start := at - (n-len(q))/2
	// The window is settled once the text runs a few characters past it, clear of
	// a word or character cut at the end of what's been read.
	settled := max(start, 0)+n+4 < len(body)
	if start+n > len(body) {
		start = len(body) - n
	}
	if start < 0 {
		start = 0
	}
	end := start + n
	if end > len(body) {
		end = len(body)
	}
	return strings.TrimSpace(string(body[start:end])), settled
}

// matterReadable is the full matter read check for what describes a matter itself:
// its folders and its Files tab (matter number and status). It applies the role
// and client rules practice uses for the matter record: a client
// reads only a matter they are a party to, and an accountant, who cannot read
// matters, sees none. Every refusal is not found, so a matter's existence leaks to no
// one who couldn't open it. (List does not use it: an accountant may still list a
// matter's receipts, and each row there passes the file decision anyway.)
func (s *Service) matterReadable(ctx context.Context, p domain.Principal, matter domain.ID) error {
	if _, err := domain.ParseID(string(matter)); err != nil {
		return domain.NotFound("matter")
	}
	view, err := s.policy.Matters.View(ctx, p, matter)
	if err != nil {
		return err
	}
	d := domain.Decide(p, domain.AccessInput{
		Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: matter,
		ClientMatter: view.ClientMatter, SharedWithClient: view.ClientMatter,
	})
	if !d.Allow {
		return domain.NotFound("matter")
	}
	return nil
}

func (s *Service) checkFolder(ctx context.Context, folder, matter domain.ID) error {
	if folder == "" {
		return nil
	}
	f, err := s.st.getFolder(ctx, folder)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && f.MatterID != matter) {
		return domain.Invalid("folder_id", "the folder is not one of this file's matter folders")
	}
	return err
}

// change applies one field edit with its audit row and timeline event. The row is
// read FOR UPDATE, so the whole-row write never puts back a version, name, folder or
// lock that a concurrent save or edit committed first.
func (s *Service) change(ctx context.Context, p domain.Principal, id domain.ID, field string, apply func(f *fileRow) (old, new string, err error)) (FileView, error) {
	var out fileRow
	err := s.tx(ctx, func(ctx context.Context) error {
		f, err := s.lockedFile(ctx, id)
		if err != nil {
			return err
		}
		if err := s.writable(ctx, p, f); err != nil {
			return err
		}
		old, nv, err := apply(&f)
		if err != nil {
			return err
		}
		if old == nv {
			out = f
			return nil
		}
		f.UpdatedAt = s.now().UTC()
		if err := s.st.updateFile(ctx, f); err != nil {
			return err
		}
		if err := s.record(ctx, p, "file", f.ID, field, old, nv); err != nil {
			return err
		}
		if err := s.event(ctx, p, f, "file.updated", fmt.Sprintf("Changed %s of %s", field, f.Name)); err != nil {
			return err
		}
		if field == "trashed_at" && old == "" && nv != "" {
			if err := s.event(ctx, p, f, "file.trashed", "Trashed "+f.Name); err != nil {
				return err
			}
		}
		out = f
		return nil
	})
	if err != nil {
		return FileView{}, err
	}
	return viewFor(p, out, nil), nil
}

// Rename sets the file's one name. The extension stays; a person's rename locks the
// name so Doc Tender never changes it.
func (s *Service) Rename(ctx context.Context, p domain.Principal, id domain.ID, name string) (FileView, error) {
	name = strings.TrimSpace(name)
	return s.change(ctx, p, id, "name", func(f *fileRow) (string, string, error) {
		next := name
		if f.Extension != "" {
			next = strings.TrimSuffix(name, path.Ext(name))
			if !strings.EqualFold(path.Ext(name), "."+f.Extension) {
				next = name
			}
			next += "." + f.Extension
		}
		if strings.TrimSpace(strings.TrimSuffix(next, "."+f.Extension)) == "" {
			return "", "", domain.Invalid("name", "Type a name for the file.")
		}
		if err := validName(next); err != nil {
			return "", "", err
		}
		old := f.Name
		f.Name = next
		lock(f, "name")
		return old, next, nil
	})
}

// MoveToFolder moves a file between its matter's folders. Bytes never move. A
// person's move locks the folder so Doc Tender never refiles it.
func (s *Service) MoveToFolder(ctx context.Context, p domain.Principal, id domain.ID, folder domain.ID) (FileView, error) {
	return s.change(ctx, p, id, "folder", func(f *fileRow) (string, string, error) {
		if err := s.checkFolder(ctx, folder, f.MatterID); err != nil {
			return "", "", err
		}
		old := f.Folder
		f.Folder = string(folder)
		lock(f, "folder")
		return old, f.Folder, nil
	})
}

// MarkStatus is Mark draft, final, executed or filed. A model never calls it.
// A module service can mark its own published files. CORE-25 also permits a
// signature module to mark its signed fee-agreement copy executed.
func (s *Service) MarkStatus(ctx context.Context, p domain.Principal, id domain.ID, status string) (FileView, error) {
	switch status {
	case "draft", "final", "executed", "filed", "received":
	default:
		return FileView{}, domain.Invalid("status", "status is draft, final, executed, filed, or received")
	}
	if p.Source == domain.SourceService && p.ModuleID != "" && p.UserID.IsZero() {
		own, err := s.st.moduleOwnsFile(ctx, p.ModuleID, id)
		if err != nil {
			return FileView{}, err
		}
		if !own {
			return s.signatureMarkExecuted(ctx, p, id, status)
		}
	}
	return s.change(ctx, p, id, "status", func(f *fileRow) (string, string, error) {
		old := f.Status
		f.Status = status
		return old, status, nil
	})
}

// signatureMarkExecuted is CORE-25: the signature module marks its signed copy executed.
func (s *Service) signatureMarkExecuted(ctx context.Context, p domain.Principal, id domain.ID, status string) (FileView, error) {
	if status != "executed" {
		return FileView{}, &domain.APIError{Code: "scope_denied", Message: "a signature service call may only mark the signed file executed"}
	}
	if s.feeSignedFile == nil {
		return FileView{}, &domain.APIError{Code: "scope_denied", Message: "operation does not allow a module service call"}
	}
	ok, err := s.feeSignedFile(ctx, p.ModuleID, id)
	if err != nil {
		return FileView{}, err
	}
	if !ok {
		return FileView{}, &domain.APIError{Code: "scope_denied", Message: "operation does not allow a module service call"}
	}
	var out fileRow
	err = s.tx(ctx, func(ctx context.Context) error {
		f, err := s.lockedFile(ctx, id)
		if err != nil {
			return err
		}
		if f.PurgedAt != zero {
			return domain.NotFound("file")
		}
		// Refuse an attorney-only file before any status write or FileView return,
		// matching moduleDecision for service tokens.
		if f.AttorneyOnly {
			return domain.NotFound("file")
		}
		old := f.Status
		if old == status {
			out = f
			return nil
		}
		f.Status = status
		f.UpdatedAt = s.now().UTC()
		if err := s.st.updateFile(ctx, f); err != nil {
			return err
		}
		if err := s.record(ctx, p, "file", f.ID, "status", old, status); err != nil {
			return err
		}
		if err := s.event(ctx, p, f, "file.updated", fmt.Sprintf("Changed status of %s", f.Name)); err != nil {
			return err
		}
		out = f
		return nil
	})
	if err != nil {
		return FileView{}, err
	}
	return view(out, nil), nil
}

// Peek returns a file with no caller ACL, for cross-service links that already know the
// caller may name it (CORE-25 signed copy check).
func (s *Service) Peek(ctx context.Context, id domain.ID) (FileView, error) {
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return FileView{}, err
	}
	if f.PurgedAt != zero {
		return FileView{}, domain.NotFound("file")
	}
	return view(f, nil), nil
}

// Metadata is updateFileMetadata. Nil fields stay as they are.
type Metadata struct {
	AttorneyOnly     *bool      `json:"attorney_only"`
	SharedWithClient *bool      `json:"shared_with_client"`
	CategoryID       *string    `json:"category_id"`
	DocumentTypeID   *string    `json:"document_type_id"`
	MatterID         *domain.ID `json:"matter_id"`
	ContactID        *domain.ID `json:"contact_id"`
}

// UpdateMetadata changes flags, category, document type and placement. The document type
// is a value from the firm's catalog; "" clears it. A person's category and
// matter lock those fields. Making a file attorney-only needs attorney access. Moving
// a file to another matter stops sharing it with the client.
func (s *Service) UpdateMetadata(ctx context.Context, p domain.Principal, id domain.ID, m Metadata) (FileView, error) {
	var out FileView
	err := s.tx(ctx, func(ctx context.Context) error {
		f, err := s.lockedFile(ctx, id)
		if err != nil {
			return err
		}
		if err := s.writable(ctx, p, f); err != nil {
			return err
		}
		next := f
		if m.AttorneyOnly != nil {
			next.AttorneyOnly = *m.AttorneyOnly
		}
		if m.SharedWithClient != nil {
			next.SharedWithClient = *m.SharedWithClient
		}
		if m.CategoryID != nil && *m.CategoryID != f.Category {
			if *m.CategoryID != "" {
				ok, err := s.st.categoryExists(ctx, *m.CategoryID)
				if err != nil {
					return err
				}
				if !ok {
					return domain.Invalid("category_id", "unknown category")
				}
			}
			next.Category = *m.CategoryID
			lock(&next, "category")
		}
		if m.DocumentTypeID != nil && *m.DocumentTypeID != f.DocumentTypeID {
			if *m.DocumentTypeID != "" {
				ok, err := s.st.documentTypeActive(ctx, *m.DocumentTypeID)
				if err != nil {
					return err
				}
				if !ok {
					return domain.Invalid("document_type_id", "unknown or retired document type")
				}
			}
			next.DocumentTypeID = *m.DocumentTypeID
		}
		if m.MatterID != nil && *m.MatterID != f.MatterID {
			// A record file with no matter yet can be filed on one; once filed it stays.
			if f.Record && f.MatterID != "" {
				return keptAsRecord(f)
			}
			if f.Library {
				return domain.Invalid("matter_id", "a library file has no matter")
			}
			next.MatterID = *m.MatterID
			next.Folder = ""
			// The new matter can have a different client: sharing starts over there, even
			// when this same request asks for it.
			next.SharedWithClient = false
			lock(&next, "matter")
		}
		if m.ContactID != nil {
			if f.Library && *m.ContactID != "" {
				return domain.Invalid("contact_id", "a library file has no contact")
			}
			next.ContactID = *m.ContactID
		}
		if next.MatterID != f.MatterID || next.ContactID != f.ContactID || next.AttorneyOnly != f.AttorneyOnly {
			if err := s.canWriteTo(ctx, p, next.MatterID, next.ContactID, next.AttorneyOnly); err != nil {
				return err
			}
		}
		next.UpdatedAt = s.now().UTC()
		if err := s.st.updateFile(ctx, next); err != nil {
			return err
		}
		for _, c := range []struct{ field, old, new string }{
			{"attorney_only", fmt.Sprint(f.AttorneyOnly), fmt.Sprint(next.AttorneyOnly)},
			{"shared_with_client", fmt.Sprint(f.SharedWithClient), fmt.Sprint(next.SharedWithClient)},
			{"category", f.Category, next.Category},
			{"document_type_id", f.DocumentTypeID, next.DocumentTypeID},
			{"matter_id", string(f.MatterID), string(next.MatterID)},
			{"contact_id", string(f.ContactID), string(next.ContactID)},
		} {
			if c.old == c.new {
				continue
			}
			if err := s.record(ctx, p, "file", f.ID, c.field, c.old, c.new); err != nil {
				return err
			}
		}
		summary := "Changed " + next.Name
		if next.SharedWithClient && !f.SharedWithClient {
			summary = domain.FileSharedSummary + next.Name + " with the client"
		}
		if err := s.event(ctx, p, next, "file.updated", summary); err != nil {
			return err
		}
		out = viewFor(p, next, nil)
		return nil
	})
	return out, err
}

// RecordRefusal is the sentence every refused change to a record file gets (REC-02).
const RecordRefusal = "This file is kept as a record and can't be changed or deleted."

// ClientRecordRefusal answers a client portal user who asks to publish a record.
const ClientRecordRefusal = "Only the firm can keep a file as a record."

// keptAsRecord refuses a change to a record file's content or place: a new or
// restored version, trash, purge or a move to another matter. Admins are refused too.
// The database guard in migration 2320 refuses the same changes from any other route.
func keptAsRecord(f fileRow) error {
	if f.Record {
		return domain.Conflict(RecordRefusal)
	}
	return nil
}

// Trash moves a file to the trash, where it stays listed and restorable.
func (s *Service) Trash(ctx context.Context, p domain.Principal, id domain.ID) (FileView, error) {
	return s.change(ctx, p, id, "trashed_at", func(f *fileRow) (string, string, error) {
		if err := keptAsRecord(*f); err != nil {
			return "", "", err
		}
		if f.TrashedAt != zero {
			return "x", "x", nil
		}
		f.TrashedAt, f.TrashedBy = us(s.now()), actor(p, domain.SystemUserID)
		return "", domain.FormatUTC(domain.FromUnixMicro(f.TrashedAt)), nil
	})
}

// Restore takes a file out of the trash.
func (s *Service) Restore(ctx context.Context, p domain.Principal, id domain.ID) (FileView, error) {
	return s.change(ctx, p, id, "trashed_at", func(f *fileRow) (string, string, error) {
		if f.TrashedAt == zero {
			return "", "", nil
		}
		old := domain.FormatUTC(domain.FromUnixMicro(f.TrashedAt))
		f.TrashedAt, f.TrashedBy = zero, ""
		return old, "", nil
	})
}

// Purge empties a trashed file: an admin types its name, every stored copy of its
// versions and renditions is deleted with its search text, and the record stays for
// the audit log.
func (s *Service) Purge(ctx context.Context, p domain.Principal, id domain.ID, confirmName string) error {
	if err := admin(p); err != nil {
		return err
	}
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return err
	}
	if err := keptAsRecord(f); err != nil {
		return err
	}
	if f.TrashedAt == zero {
		return domain.Conflict("only a file in the trash can be emptied")
	}
	if confirmName != f.Name {
		return domain.Invalid("confirm_name", "type the file's name to empty it from the trash")
	}
	var objs []object
	err = s.tx(ctx, func(ctx context.Context) error {
		// Recheck under the row lock: a concurrent Restore or rename must not be purged
		// over, and the object list is read after any save in flight has committed.
		f, err := s.lockedFile(ctx, id)
		if err != nil {
			return err
		}
		if f.TrashedAt == zero || f.PurgedAt != zero {
			return domain.Conflict("only a file in the trash can be emptied")
		}
		if confirmName != f.Name {
			return domain.Invalid("confirm_name", "type the file's name to empty it from the trash")
		}
		if s.PurgeHolders != nil {
			holders, err := s.PurgeHolders(ctx, f.ID)
			if err != nil {
				return err
			}
			if len(holders) > 0 {
				return domain.Conflict("file is retained by modules: " + strings.Join(holders, ", "))
			}
		}
		if objs, err = s.objectsOf(ctx, f.ID); err != nil {
			return err
		}
		// The search copy of the Markdown text goes with the file's bytes.
		if err := s.st.deleteSearchText(ctx, f.ID); err != nil {
			return err
		}
		f.PurgedAt, f.PurgedBy, f.UpdatedAt = us(s.now()), p.UserID, s.now().UTC()
		if err := s.st.updateFile(ctx, f); err != nil {
			return err
		}
		if err := s.record(ctx, p, "file", f.ID, "purged_at", "", domain.FormatUTC(domain.FromUnixMicro(f.PurgedAt))); err != nil {
			return err
		}
		return s.event(ctx, p, f, "file.purged", "Emptied "+f.Name+" from the trash")
	})
	if err != nil {
		return err
	}
	if b := batchOf(ctx); b != nil {
		// The enclosing transaction has not committed yet: the bytes go once it has.
		b.commit = append(b.commit, func(after context.Context) { s.dropPurged(context.WithoutCancel(after), objs) })
		return nil
	}
	s.dropPurged(ctx, objs)
	return nil
}

// dropPurged deletes every stored copy of a purged file's objects.
func (s *Service) dropPurged(ctx context.Context, objs []object) {
	for _, o := range objs {
		loc, err := s.st.location(ctx, o.ID, o.Home)
		if err == nil {
			s.dropObject(ctx, loc)
		}
		// A storage move keeps the old copy until it is confirmed, and a stopped run
		// can leave a copy on its target: those go too, so no byte of the file is left.
		copies, err := s.st.moveCopies(ctx, o.ID)
		if err != nil {
			continue
		}
		for _, c := range copies {
			if c.Backend != loc.Backend || c.Key != loc.Key {
				s.dropObject(ctx, c)
			}
		}
		_ = s.st.closeMoveCopies(context.WithoutCancel(ctx), o.ID)
	}
}

// objectsOf lists a file's stored objects: every version and rendition.
func (s *Service) objectsOf(ctx context.Context, file domain.ID) ([]object, error) {
	vs, err := s.st.listVersions(ctx, file)
	if err != nil {
		return nil, err
	}
	var out []object
	for _, v := range vs {
		out = append(out, versionObject(v))
	}
	rs, err := s.st.renditionsOf(ctx, file, "")
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		out = append(out, renditionObject(r, file))
	}
	return out, nil
}

// HistoryEntry is the FileHistoryEntry contract shape.
type HistoryEntry struct {
	At        string     `json:"at"`
	ActorID   *domain.ID `json:"actor_id"`
	ActorKind string     `json:"actor_kind"`
	Kind      string     `json:"kind"`
	Field     string     `json:"field"`
	OldValue  string     `json:"old_value"`
	NewValue  string     `json:"new_value"`
}

// History is the file's history card: field edits and version saves together, from
// the audit log, oldest first. It names earlier versions and what staff changed, so a
// client is refused.
func (s *Service) History(ctx context.Context, p domain.Principal, id domain.ID) ([]HistoryEntry, error) {
	if clientOnly(p) {
		return nil, domain.Forbidden("a file's history is for the firm")
	}
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return nil, err
	}
	rows, err := s.audit.ForEntity(ctx, "file", id)
	if err != nil {
		return nil, err
	}
	if rows, err = s.historyFor(ctx, p, f, rows); err != nil {
		return nil, err
	}
	out := make([]HistoryEntry, 0, len(rows))
	for _, a := range rows {
		kind := "field_edit"
		if a.Field == "version" {
			kind = "version_save"
		}
		actorKind := map[string]string{"api_token": "agent", "module": "module", "system": "system"}[a.Source]
		if actorKind == "" {
			actorKind = "staff"
			if a.Role == string(domain.RoleClient) {
				actorKind = "client"
			}
		}
		out = append(out, HistoryEntry{At: domain.FormatUTC(a.CreatedAt), ActorID: optID(a.ActorID), ActorKind: actorKind,
			Kind: kind, Field: a.Field, OldValue: a.OldValue, NewValue: a.NewValue})
	}
	return out, nil
}

// historyFor redacts a file's history for a caller who may not see attorney-only files.
// It leaves out every row recorded while the file was attorney-only and every change
// of the flag itself, and blanks the old value of each field's first change after an
// attorney-only stretch, since that value was set while the file was hidden.
func (s *Service) historyFor(ctx context.Context, p domain.Principal, f fileRow, rows []domain.AuditEntry) ([]domain.AuditEntry, error) {
	hidden := f
	hidden.AttorneyOnly = true
	d, err := s.decide(ctx, p, hidden, domain.ActionRead, nil)
	if err != nil {
		return nil, err
	}
	if d.Allow && !d.Redact {
		return rows, nil
	}
	restricted := f.AttorneyOnly
	for _, a := range rows {
		if a.Field == "attorney_only" {
			restricted = a.OldValue == "true"
			break
		}
	}
	var out []domain.AuditEntry
	fresh := map[string]bool{}
	after := false
	for _, a := range rows {
		if a.Field == "attorney_only" {
			if restricted && a.NewValue != "true" {
				after, fresh = true, map[string]bool{}
			}
			restricted = a.NewValue == "true"
			continue
		}
		if restricted {
			continue
		}
		if after && !fresh[a.Field] {
			a.OldValue = ""
		}
		fresh[a.Field] = true
		out = append(out, a)
	}
	return out, nil
}
