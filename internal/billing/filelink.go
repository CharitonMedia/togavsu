package billing

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// FileLink adapts the one file store (internal/files) to billing's Receipts and InvoiceFiles
// seams. Every read runs as the caller through files.Service, so a receipt check gets the
// files service's own roles, client scope, attorney-only and accountant rules.
type FileLink struct {
	Svc *files.Service
}

// NewFileLink returns the adapter.
func NewFileLink(svc *files.Service) (*FileLink, error) {
	if svc == nil {
		return nil, errors.New("billing: file link needs the files service")
	}
	return &FileLink{Svc: svc}, nil
}

var (
	_ Receipts              = (*FileLink)(nil)
	_ InvoiceFiles          = (*FileLink)(nil)
	_ DocumentOfRecordFiles = (*FileLink)(nil)
	_ SignedCopies          = (*FileLink)(nil)
	_ MatterFiles           = (*FileLink)(nil)
)

// CheckDocumentOfRecord implements DocumentOfRecordFiles.
func (l *FileLink) CheckDocumentOfRecord(ctx context.Context, p domain.Principal, matter, fileID domain.ID) (domain.ID, error) {
	if fileID.IsZero() {
		return "", domain.Invalid("document_of_record_file_id", "is required")
	}
	f, err := l.Svc.Get(ctx, p, fileID)
	if err != nil {
		return "", domain.Invalid("document_of_record_file_id", "file is missing or not readable")
	}
	if f.TrashedAt != nil {
		return "", domain.Invalid("document_of_record_file_id", "file is trashed")
	}
	if f.MatterID == nil || *f.MatterID != matter {
		return "", domain.Invalid("document_of_record_file_id", "file is not on the invoice's matter")
	}
	if f.AttorneyOnly {
		return "", domain.Invalid("document_of_record_file_id", "an attorney-only file cannot be a document of record")
	}
	if f.CurrentVersionID == nil || f.CurrentVersionID.IsZero() {
		return "", domain.NotFound("file version")
	}
	return *f.CurrentVersionID, nil
}

// ShareDocumentOfRecord implements DocumentOfRecordFiles.
func (l *FileLink) ShareDocumentOfRecord(ctx context.Context, p domain.Principal, fileID domain.ID) error {
	f, err := l.Svc.Get(ctx, p, fileID)
	if err != nil {
		return domain.Invalid("document_of_record_file_id", "file is missing or not readable")
	}
	if f.SharedWithClient {
		return nil
	}
	yes := true
	_, err = l.Svc.UpdateMetadata(ctx, p, fileID, files.Metadata{SharedWithClient: &yes})
	if err != nil {
		return domain.Invalid("document_of_record_file_id", "could not share the file with the client")
	}
	return nil
}

// DocumentDownloadPath implements DocumentOfRecordFiles.
func (l *FileLink) DocumentDownloadPath(ctx context.Context, p domain.Principal, fileID, versionID domain.ID) (string, error) {
	if versionID.IsZero() {
		return "", domain.NotFound("document of record version")
	}
	if _, err := l.Svc.Version(ctx, p, fileID, versionID); err != nil {
		return "", err
	}
	return "/api/v1/files/" + string(fileID) + "/versions/" + string(versionID) + "/download", nil
}

// ReadDocumentBytes implements DocumentOfRecordFiles using the immutable pinned version.
func (l *FileLink) ReadDocumentBytes(ctx context.Context, p domain.Principal, fileID, versionID domain.ID, confirm bool) ([]byte, string, error) {
	if versionID.IsZero() {
		return nil, "", domain.NotFound("document of record version")
	}
	d, err := l.Svc.OpenVersion(ctx, p, fileID, versionID, confirm)
	if err != nil {
		return nil, "", err
	}
	defer d.Close()
	raw, err := io.ReadAll(d.Body)
	return raw, d.MediaType, err
}

// ResolveMatterFileName implements DocumentOfRecordFiles.
func (l *FileLink) ResolveMatterFileName(ctx context.Context, p domain.Principal, matter domain.ID, name string) (domain.ID, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", domain.Invalid("document_file_name", "is required")
	}
	rows, _, err := l.Svc.List(ctx, p, files.ListQuery{MatterID: matter})
	if err != nil {
		return "", err
	}
	var match domain.ID
	for _, f := range rows {
		if f.TrashedAt != nil {
			continue
		}
		if f.Name != name {
			continue
		}
		if !match.IsZero() {
			return "", domain.Invalid("document_file_name", "file name "+name+" matches more than one file on the matter")
		}
		match = f.ID
	}
	if match.IsZero() {
		return "", domain.Invalid("document_file_name", "no file named "+name+" on the matter")
	}
	return match, nil
}

// CheckMatterFile implements SignedCopies: fileID is an untrashed file on matter that p
// may read. Anything else answers not found.
func (l *FileLink) CheckMatterFile(ctx context.Context, p domain.Principal, matter, fileID domain.ID) error {
	f, err := l.Svc.Get(ctx, p, fileID)
	if err != nil {
		return err
	}
	if f.TrashedAt != nil || f.MatterID == nil || *f.MatterID != matter {
		return domain.NotFound("file")
	}
	return nil
}

// MatterFileExists implements MatterFiles: fileID is an untrashed file on matter, with no
// caller ACL (CORE-25 signature service call).
func (l *FileLink) MatterFileExists(ctx context.Context, matter, fileID domain.ID) error {
	f, err := l.Svc.Peek(ctx, fileID)
	if err != nil {
		return err
	}
	if f.TrashedAt != nil || f.MatterID == nil || *f.MatterID != matter {
		return domain.NotFound("file")
	}
	return nil
}

func isReceipt(f files.FileView, matter domain.ID) bool {
	return f.TrashedAt == nil && f.MatterID != nil && *f.MatterID == matter &&
		f.FinancialClass != nil && *f.FinancialClass == string(domain.FileReceipt)
}

// CheckReceipt implements Receipts. A file p cannot read, a trashed file, a file on another
// matter and a file that is not classed as a receipt all answer not found.
func (l *FileLink) CheckReceipt(ctx context.Context, p domain.Principal, matter, fileID domain.ID) error {
	f, err := l.Svc.Get(ctx, p, fileID)
	if err != nil {
		return err
	}
	if !isReceipt(f, matter) {
		return domain.NotFound("receipt file")
	}
	return nil
}

// ReceiptFiles implements Receipts: every untrashed receipt on the matter that p may read.
func (l *FileLink) ReceiptFiles(ctx context.Context, p domain.Principal, matter domain.ID) ([]ReceiptFile, error) {
	rows, _, err := l.Svc.List(ctx, p, files.ListQuery{MatterID: matter})
	if err != nil {
		return nil, err
	}
	var out []ReceiptFile
	for _, f := range rows {
		if isReceipt(f, matter) {
			out = append(out, ReceiptFile{ID: f.ID, Name: f.Name})
		}
	}
	return out, nil
}

// AddReceipt implements Receipts: a new file record classed receipt on the matter, created as
// p, so the files service applies its own write check (roles, accountant read-only).
func (l *FileLink) AddReceipt(ctx context.Context, p domain.Principal, matter domain.ID, name string, r io.Reader, size int64) (domain.ID, error) {
	f, err := l.Svc.Create(ctx, p, files.NewFile{
		Name: name, MatterID: matter, Origin: "firm", How: "upload",
		FinancialClass: string(domain.FileReceipt), Note: "Expense receipt from billing",
	}, r, size)
	if err != nil {
		return "", err
	}
	return f.ID, nil
}

// SaveInvoicePDF implements InvoiceFiles. Billing has already authorized the caller on the
// invoice, so the write runs as the system acting for by: a client or accountant download
// stores the PDF without needing file-write rights, and the file's created_by and saved_by
// name the person. The file is shared with the client once the invoice has gone to them.
func (l *FileLink) SaveInvoicePDF(ctx context.Context, by domain.ID, inv Invoice, fileID domain.ID, pdf []byte) (domain.ID, error) {
	p := domain.Principal{Source: domain.SourceSystem, UserID: by}
	note := "Invoice " + inv.Number + " (" + inv.Status + ") from billing"
	keep, err := l.stillInvoicePDF(ctx, fileID, inv.MatterID)
	if err != nil {
		return "", err
	}
	if keep {
		_, err := l.Svc.SaveVersion(ctx, p, fileID, bytes.NewReader(pdf), int64(len(pdf)),
			files.SaveOptions{How: "upload", MediaType: "application/pdf", Note: note})
		if err == nil {
			return fileID, nil
		}
		// A file someone trashed or purged is not written to again: a new record starts.
		var ae *domain.APIError
		if !errors.As(err, &ae) || (ae.Code != domain.CodeNotFound && ae.Code != domain.CodeConflict) {
			return "", err
		}
	}
	f, err := l.Svc.Create(ctx, p, files.NewFile{
		Name: "invoice-" + inv.Number + ".pdf", MatterID: inv.MatterID, MediaType: "application/pdf",
		SharedWithClient: sharedWithClient(inv), Source: "billing", How: "upload", Origin: "firm",
		FinancialClass: string(domain.FileInvoicePDF), Note: note,
	}, bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		return "", err
	}
	return f.ID, nil
}

// stillInvoicePDF reports whether fileID is still this matter's invoice PDF record. A file a
// person moved to another matter or purged gets no further versions from billing.
func (l *FileLink) stillInvoicePDF(ctx context.Context, fileID, matter domain.ID) (bool, error) {
	if fileID.IsZero() {
		return false, nil
	}
	f, err := l.Svc.Get(ctx, domain.SystemPrincipal(), fileID)
	var ae *domain.APIError
	if errors.As(err, &ae) && ae.Code == domain.CodeNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return f.MatterID != nil && *f.MatterID == matter &&
		f.FinancialClass != nil && *f.FinancialClass == string(domain.FileInvoicePDF), nil
}

// maxLogoBytes bounds the firm logo file the invoice PDF reads.
const maxLogoBytes = 8 << 20

// Logo implements Deps.Logo: the current version of the firm logo file named by
// firm.logo_file_id. Every invoice reader, a client included, sees the firm's logo, so it is
// read as the system for rendering and is not logged as a download. It must be a firm library
// file that is not attorney-only; any other file prints no logo.
func (l *FileLink) Logo(ctx context.Context, fileID domain.ID) ([]byte, error) {
	sys := domain.SystemPrincipal()
	f, err := l.Svc.Get(ctx, sys, fileID)
	if err != nil {
		return nil, err
	}
	if f.TrashedAt != nil || f.CurrentVersionID == nil || f.CurrentVersionID.IsZero() {
		return nil, domain.NotFound("logo file")
	}
	// The system read passes every check, so only a firm library file may be the logo:
	// never a matter or contact file, and never an attorney-only one.
	if !f.Library || f.MatterID != nil || f.ContactID != nil || f.AttorneyOnly {
		return nil, domain.NotFound("logo file")
	}
	// A version the virus scanner quarantined never prints: the processing read skips the
	// quarantine gate, and a client's PDF would carry the flagged bytes.
	v, err := l.Svc.Version(ctx, sys, fileID, *f.CurrentVersionID)
	if err != nil {
		return nil, err
	}
	if v.Quarantined {
		return nil, domain.NotFound("logo file")
	}
	d, err := l.Svc.OpenForProcessing(ctx, sys, fileID, *f.CurrentVersionID)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	b, err := io.ReadAll(io.LimitReader(d.Body, maxLogoBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxLogoBytes {
		return nil, errors.New("billing: logo file is too large")
	}
	return b, nil
}

// SentDocument reports whether an invoice on matter that the client got names this exact
// file version as its document of record, so they can still open it after a newer version
// (files.SetSentToClient).
func (s *Service) SentDocument(ctx context.Context, matter, fileID, versionID domain.ID) (bool, error) {
	if matter.IsZero() {
		return false, nil
	}
	rows, _, err := findOf[Invoice](ctx, s.d.Store, kindInvoice, Where{MatterID: matter})
	if err != nil {
		return false, err
	}
	for _, inv := range rows {
		if inv.MatterID == matter && inv.DocumentOfRecordFileID == fileID && inv.DocumentOfRecordVersionID == versionID && sharedWithClient(inv) {
			return true, nil
		}
	}
	return false, nil
}
