package trust

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// ReportFiles keeps each signed reconciliation's report PDF on the core's files as a trust
// record (PRD batch 3 section 7.8). The core sets Service.Reports; without it sign-off is
// refused, because the report is part of signing.
type ReportFiles interface {
	// SaveReport stores a new trust record file and answers its file and version ids.
	SaveReport(ctx context.Context, by domain.ID, name string, pdf []byte) (fileID, versionID domain.ID, err error)
	// ReadReport answers the bytes of one saved version.
	ReadReport(ctx context.Context, fileID, versionID domain.ID) ([]byte, error)
}

// ReportRenderer draws the report PDF with the core's PDF writer (the invoice PDF's).
// The core sets Service.RenderPDF.
type ReportRenderer func(ctx context.Context, doc ReportDoc) ([]byte, error)

// ReportDoc is the report as the PDF writer takes it: a title, label and value facts, and
// headed sections of text and tables.
type ReportDoc struct {
	Title    string
	Facts    []ReportFact
	Sections []ReportSection
	Footer   string
}

// ReportFact is one label and value line.
type ReportFact struct {
	Label, Value string
}

// ReportSection is a heading with paragraphs and a table. Total is a bold last row.
type ReportSection struct {
	Heading string
	Text    []string
	Columns []ReportColumn
	Rows    [][]string
	Total   []string
	Empty   string
	// key names the section's CSV export.
	key string
}

// ReportColumn is a table column with its share of the width.
type ReportColumn struct {
	Name  string
	Share float64
	Right bool
}

// FileReports is ReportFiles on the one file store. Files are written and read as the
// system: trust has already checked the caller's roles and walls, and the files screens
// never show a trust record (files.Service refuses its class to anyone else).
type FileReports struct {
	Svc *files.Service
}

// NewFileReports returns the adapter.
func NewFileReports(svc *files.Service) (*FileReports, error) {
	if svc == nil {
		return nil, errors.New("trust: report files need the files service")
	}
	return &FileReports{Svc: svc}, nil
}

// SaveReport implements ReportFiles.
func (f *FileReports) SaveReport(ctx context.Context, by domain.ID, name string, pdf []byte) (domain.ID, domain.ID, error) {
	p := domain.Principal{Source: domain.SourceSystem, UserID: by}
	v, err := f.Svc.Create(ctx, p, files.NewFile{
		Name: name, MediaType: "application/pdf", Source: "trust", How: "upload", Origin: "firm",
		FinancialClass: string(domain.FileTrustRecord), Note: "Signed trust reconciliation report",
	}, bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		return "", "", err
	}
	if v.CurrentVersionID == nil {
		return "", "", errors.New("trust: the report file has no version")
	}
	return v.ID, *v.CurrentVersionID, nil
}

// ReadReport implements ReportFiles.
func (f *FileReports) ReadReport(ctx context.Context, fileID, versionID domain.ID) ([]byte, error) {
	d, err := f.Svc.OpenVersion(ctx, domain.SystemPrincipal(), fileID, versionID, false)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return io.ReadAll(d.Body)
}
