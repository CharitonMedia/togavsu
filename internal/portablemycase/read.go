package portablemycase

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	completenessPartial = "partial"

	kindMalformed   = "malformed"
	kindMissing     = "missing"
	kindUnsupported = "unsupported"
)

// Limits bound a single read. Crossing one fails the read instead of
// returning a shortened export.
var (
	maxMemberBytes int64 = 32 << 20
	maxRows              = 100000
	maxMembers           = 128
)

var (
	errMemberTooLarge = errors.New("mycase export member exceeds size limit")
	errTooManyRows    = errors.New("mycase export member exceeds row limit")
)

// Finding reports one malformed, missing, or unsupported export fact.
type Finding struct {
	Kind   string `json:"kind"`
	Member string `json:"member,omitempty"`
	Row    int    `json:"row,omitempty"`
	Field  string `json:"field,omitempty"`
	Detail string `json:"detail"`
}

// Cell is one source value kept under the header MyCase wrote.
type Cell struct {
	Header string `json:"header"`
	Value  string `json:"value"`
}

// Row is one CSV record whose columns are not canonical fields.
type Row struct {
	Member string `json:"member"`
	File   string `json:"file"`
	Row    int    `json:"row"`
	Cells  []Cell `json:"unmapped_cells"`
}

// Result is a partial reading of a MyCase export.
// Contacts, matters, and companies are rows from those areas only.
// None of them carry a destination id or a mapped field.
type Result struct {
	Completeness string    `json:"completeness"`
	Contacts     []Row     `json:"contacts"`
	Matters      []Row     `json:"matters"`
	Companies    []Row     `json:"companies"`
	Other        []Row     `json:"other"`
	Findings     []Finding `json:"findings"`
}

type memberRole string

const (
	roleOther     memberRole = "other"
	roleContacts  memberRole = "contacts"
	roleMatters   memberRole = "matters"
	roleCompanies memberRole = "companies"
	roleDocuments memberRole = "documents"
	roleLedger    memberRole = "ledger"
)

type memberSpec struct {
	label string
	role  memberRole
}

// backupMembers follows the labels in the migration article, including the
// trust-activity label past the article's count of 16.
var backupMembers = []memberSpec{
	{label: "Account activity", role: roleLedger},
	{label: "Appointments", role: roleOther},
	{label: "Cases", role: roleMatters},
	{label: "Clients", role: roleContacts},
	{label: "Companies", role: roleCompanies},
	{label: "Documents", role: roleDocuments},
	{label: "Emails", role: roleOther},
	{label: "Expenses", role: roleOther},
	{label: "Flat fees", role: roleOther},
	{label: "Invoice discounts", role: roleOther},
	{label: "Invoices", role: roleOther},
	{label: "Locations", role: roleOther},
	{label: "Messages", role: roleOther},
	{label: "Tasks", role: roleOther},
	{label: "Text messages", role: roleOther},
	{label: "Time entries", role: roleOther},
	{label: "Trust activity", role: roleLedger},
}

var membersByKey = func() map[string]memberSpec {
	out := make(map[string]memberSpec, len(backupMembers))
	for _, spec := range backupMembers {
		out[memberKey(spec.label)] = spec
	}
	return out
}()

// ReadContactsExport reads the Settings → Import/Export → Contacts CSV.
func ReadContactsExport(ctx context.Context, input io.Reader) (Result, error) {
	return readSingleCSV(ctx, input, memberSpec{label: "Contacts", role: roleContacts}, "contacts.csv")
}

// ReadCasesExport reads the Settings → Import/Export → Cases CSV.
func ReadCasesExport(ctx context.Context, input io.Reader) (Result, error) {
	return readSingleCSV(ctx, input, memberSpec{label: "Cases", role: roleMatters}, "cases.csv")
}

// ReadBackup reads a full-backup ZIP of CSV areas.
func ReadBackup(ctx context.Context, input io.ReaderAt, size int64) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	archive, err := zip.NewReader(input, size)
	if err != nil {
		return Result{}, fmt.Errorf("open mycase backup: %w", err)
	}
	if len(archive.File) > maxMembers {
		return Result{}, fmt.Errorf("mycase backup exceeds %d members", maxMembers)
	}
	files := make([]*zip.File, 0, len(archive.File))
	seenPath := make(map[string]struct{}, len(archive.File))
	seenLabel := make(map[string]string)
	for _, member := range archive.File {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		name := member.Name
		if strings.HasSuffix(name, "/") && member.FileInfo().IsDir() {
			continue
		}
		if !safeMemberName(name) || !member.Mode().IsRegular() {
			return Result{}, fmt.Errorf("invalid mycase backup member %q", name)
		}
		if _, exists := seenPath[name]; exists {
			return Result{}, fmt.Errorf("duplicate mycase backup member %q", name)
		}
		seenPath[name] = struct{}{}
		spec, recognized, _ := classifyMember(name)
		if recognized {
			if previous, exists := seenLabel[spec.label]; exists {
				return Result{}, fmt.Errorf("duplicate mycase backup area %q in %q and %q", spec.label, previous, name)
			}
			seenLabel[spec.label] = name
		}
		files = append(files, member)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	result := newResult()
	present := make(map[string]bool, len(backupMembers))
	for _, member := range files {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		spec, recognized, csvFile := classifyMember(member.Name)
		if !recognized {
			result.Findings = append(result.Findings, Finding{
				Kind: kindUnsupported, Member: member.Name,
				Detail: "backup member is not one of the files named in the MyCase migration article",
			})
			continue
		}
		present[spec.label] = true
		if !csvFile {
			result.Findings = append(result.Findings, Finding{
				Kind: kindUnsupported, Member: spec.label, Field: member.Name,
				Detail: "documented backup area is not a .csv member",
			})
			continue
		}
		body, err := member.Open()
		if err != nil {
			return Result{}, fmt.Errorf("open mycase backup member %q: %w", member.Name, err)
		}
		rows, findings, readErr := readCSV(ctx, spec.label, member.Name, body)
		closeErr := body.Close()
		if readErr != nil {
			return Result{}, fmt.Errorf("read mycase backup member %q: %w", member.Name, readErr)
		}
		if closeErr != nil {
			return Result{}, fmt.Errorf("close mycase backup member %q: %w", member.Name, closeErr)
		}
		appendArea(&result, spec, rows, findings)
	}
	for _, spec := range backupMembers {
		if !present[spec.label] {
			result.Findings = append(result.Findings, Finding{
				Kind: kindMissing, Member: spec.label,
				Detail: "documented backup area is absent",
			})
		}
	}
	result.Findings = append(result.Findings, backupCoverageFindings()...)
	sortResult(&result)
	return result, nil
}

func readSingleCSV(ctx context.Context, input io.Reader, spec memberSpec, file string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	rows, findings, err := readCSV(ctx, spec.label, file, input)
	if err != nil {
		return Result{}, err
	}
	result := newResult()
	appendArea(&result, spec, rows, findings)
	result.Findings = append(result.Findings, Finding{
		Kind:   kindMissing,
		Detail: "published MyCase export documentation names no column headers and no native identifier column",
	}, Finding{
		Kind:   kindMissing,
		Detail: "the export does not record whether archived records were included",
	}, Finding{
		Kind:   kindUnsupported,
		Detail: "this slice writes no contacts, matters, files, or ledger entries",
	})
	sortResult(&result)
	return result, nil
}

func newResult() Result {
	return Result{Completeness: completenessPartial}
}

func appendArea(result *Result, spec memberSpec, rows []Row, findings []Finding) {
	result.Findings = append(result.Findings, findings...)
	switch spec.role {
	case roleContacts:
		result.Contacts = append(result.Contacts, rows...)
	case roleMatters:
		result.Matters = append(result.Matters, rows...)
	case roleCompanies:
		result.Companies = append(result.Companies, rows...)
	default:
		result.Other = append(result.Other, rows...)
	}
	if spec.role == roleDocuments {
		result.Findings = append(result.Findings, Finding{
			Kind: kindUnsupported, Member: spec.label,
			Detail: "the documents member is a file list; original bytes are not in the backup",
		})
	}
	if spec.role == roleLedger {
		result.Findings = append(result.Findings, Finding{
			Kind: kindUnsupported, Member: spec.label,
			Detail: "account and trust activity are not posted; this slice creates no ledger entries",
		})
	}
}

func backupCoverageFindings() []Finding {
	return []Finding{
		{
			Kind:   kindMissing,
			Detail: "published MyCase export documentation names no column headers and no native identifier column",
		},
		{
			Kind:   kindMissing,
			Detail: "the backup does not record whether it includes archived items or only linked cases",
		},
		{
			Kind:   kindMissing,
			Detail: "document bytes, invoice and intake form PDFs, task comments, and linked emails are excluded from the full backup",
		},
		{
			Kind:   kindUnsupported,
			Detail: "this slice writes no contacts, matters, files, or ledger entries",
		},
	}
}

func classifyMember(name string) (memberSpec, bool, bool) {
	extension := path.Ext(name)
	stem := name
	if extension != "" {
		stem = strings.TrimSuffix(name, extension)
	}
	spec, recognized := membersByKey[memberKey(stem)]
	return spec, recognized, strings.EqualFold(extension, ".csv")
}

func memberKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.NewReplacer("_", " ", "-", " ").Replace(name)
	return strings.Join(strings.Fields(name), " ")
}

func safeMemberName(name string) bool {
	if name == "" || path.Base(name) != name || name == "." || name == ".." {
		return false
	}
	if strings.ContainsRune(name, 0) || strings.ContainsAny(name, `/\`) {
		return false
	}
	return utf8.ValidString(name)
}

func readCSV(ctx context.Context, member, file string, input io.Reader) ([]Row, []Finding, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	buffered := bufio.NewReader(input)
	prefix, err := buffered.Peek(3)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, err
	}
	if bytes.Equal(prefix, []byte{0xEF, 0xBB, 0xBF}) {
		if _, err := buffered.Discard(3); err != nil {
			return nil, nil, err
		}
	}
	reader := csv.NewReader(&byteCap{r: buffered, max: maxMemberBytes})
	reader.ReuseRecord = false
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, []Finding{{
			Kind: kindMalformed, Member: member,
			Detail: "csv has no header row",
		}}, nil
	}
	if errors.Is(err, errMemberTooLarge) {
		return nil, nil, err
	}
	if err != nil {
		return nil, []Finding{{
			Kind: kindMalformed, Member: member,
			Detail: "csv header is malformed: " + err.Error(),
		}}, nil
	}
	seen := make(map[string]struct{}, len(header))
	var findings []Finding
	for _, column := range header {
		if column == "" || !utf8.ValidString(column) {
			return nil, []Finding{{
				Kind: kindMalformed, Member: member,
				Detail: "csv header has a blank or non-UTF-8 column",
			}}, nil
		}
		if _, exists := seen[column]; exists {
			return nil, []Finding{{
				Kind: kindMalformed, Member: member, Field: column,
				Detail: "csv header repeats a column",
			}}, nil
		}
		seen[column] = struct{}{}
		findings = append(findings, Finding{
			Kind: kindUnsupported, Member: member, Field: column,
			Detail: "published MyCase export documentation does not define this column",
		})
	}
	findings = append(findings, Finding{
		Kind: kindMissing, Member: member,
		Detail: "native source id is not mapped because the published export documentation names no identifier column",
	})
	reader.FieldsPerRecord = len(header)
	var rows []Row
	for rowNumber := 1; ; rowNumber++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errMemberTooLarge) {
			return nil, nil, err
		}
		if rowNumber > maxRows {
			return nil, nil, fmt.Errorf("%w", errTooManyRows)
		}
		if err != nil {
			detail := "csv row is malformed: " + err.Error()
			if !errors.Is(err, csv.ErrFieldCount) {
				detail = "csv parsing stopped on this row; later rows were not read: " + err.Error()
			}
			findings = append(findings, Finding{
				Kind: kindMalformed, Member: member, Row: rowNumber, Detail: detail,
			})
			if errors.Is(err, csv.ErrFieldCount) {
				continue
			}
			break
		}
		cells := make([]Cell, 0, len(record))
		rowMalformed := false
		for i, value := range record {
			if !utf8.ValidString(value) {
				findings = append(findings, Finding{
					Kind: kindMalformed, Member: member, Row: rowNumber, Field: header[i],
					Detail: "csv cell is not UTF-8",
				})
				rowMalformed = true
				break
			}
			if formulaLike(value) {
				findings = append(findings, Finding{
					Kind: kindUnsupported, Member: member, Row: rowNumber, Field: header[i],
					Detail: "cell begins with a spreadsheet formula prefix and is preserved unchanged",
				})
			}
			cells = append(cells, Cell{Header: header[i], Value: value})
		}
		if rowMalformed {
			continue
		}
		rows = append(rows, Row{Member: member, File: file, Row: rowNumber, Cells: cells})
	}
	return rows, findings, nil
}

func formulaLike(value string) bool {
	if value == "" {
		return false
	}
	switch value[0] {
	case '=', '+', '@', '\t', '\r':
		return true
	case '-':
		if len(value) == 1 {
			return true
		}
		next := value[1]
		return next < '0' || next > '9'
	default:
		return false
	}
}

type byteCap struct {
	r   io.Reader
	n   int64
	max int64
}

func (b *byteCap) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.n > b.max {
		return n, errMemberTooLarge
	}
	return n, err
}

func sortResult(result *Result) {
	sortRows(result.Contacts)
	sortRows(result.Matters)
	sortRows(result.Companies)
	sortRows(result.Other)
	sort.Slice(result.Findings, func(i, j int) bool {
		a, b := result.Findings[i], result.Findings[j]
		if a.Member != b.Member {
			return a.Member < b.Member
		}
		if a.Row != b.Row {
			return a.Row < b.Row
		}
		if a.Field != b.Field {
			return a.Field < b.Field
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Detail < b.Detail
	})
}

func sortRows(rows []Row) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Member != rows[j].Member {
			return rows[i].Member < rows[j].Member
		}
		return rows[i].Row < rows[j].Row
	})
}
