package doctender

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// DocumentType is one document_types row: a value from the firm's own type list that
// staff set on a file. Doc Tender never sets it.
type DocumentType struct {
	ID          domain.ID `json:"id"`
	CreatedAt   string    `json:"created_at"`
	CreatedBy   domain.ID `json:"created_by"`
	UpdatedAt   string    `json:"updated_at"`
	Key         string    `json:"key"`
	Description string    `json:"description"`
	Active      bool      `json:"active"`
}

// DocumentTypeWrite creates or changes a document type. Nil fields are left alone on update.
type DocumentTypeWrite struct {
	Key         *string `json:"key"`
	Description *string `json:"description"`
	Active      *bool   `json:"active"`
}

func (in DocumentTypeWrite) apply(t DocumentType) (DocumentType, error) {
	if in.Key != nil {
		t.Key = strings.TrimSpace(*in.Key)
	}
	if in.Description != nil {
		t.Description = strings.TrimSpace(*in.Description)
	}
	if in.Active != nil {
		t.Active = *in.Active
	}
	if t.Key == "" || slugKey(t.Key) != t.Key {
		return t, domain.Invalid("key", "a document type key uses only lowercase letters, digits, and underscores")
	}
	if t.Description == "" {
		return t, domain.Invalid("description", "a document type needs a description of what it covers")
	}
	return t, nil
}

const documentTypeCols = `id, created_at, created_by, updated_at, name, description, active`

func scanDocumentType(sc interface{ Scan(...any) error }) (DocumentType, error) {
	var t DocumentType
	var created, updated int64
	var active int
	err := sc.Scan(&t.ID, &created, &t.CreatedBy, &updated, &t.Key, &t.Description, &active)
	t.CreatedAt, t.UpdatedAt, t.Active = domain.FormatUTC(fromUS(created)), domain.FormatUTC(fromUS(updated)), active == one
	return t, err
}

// DocumentTypes lists the firm's document types for staff, retired ones included. A
// non-nil active keeps only the types with that flag.
func (s *Service) DocumentTypes(ctx context.Context, p domain.Principal, active *bool) ([]DocumentType, error) {
	if err := staffRead(p); err != nil {
		return nil, err
	}
	q, args := `SELECT `+documentTypeCols+` FROM document_types`, []any{}
	if active != nil {
		q, args = q+` WHERE active = ?`, append(args, bit(*active))
	}
	rows, err := s.query(ctx, q+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DocumentType{}
	for rows.Next() {
		t, err := scanDocumentType(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetDocumentType reads one document type.
func (s *Service) GetDocumentType(ctx context.Context, p domain.Principal, id domain.ID) (DocumentType, error) {
	if err := staffRead(p); err != nil {
		return DocumentType{}, err
	}
	t, err := scanDocumentType(s.row(ctx, `SELECT `+documentTypeCols+` FROM document_types WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return DocumentType{}, domain.NotFound("document_type")
	}
	return t, err
}

// CreateDocumentTypes adds a list of types in one transaction, so a firm can load its
// whole list at setup: every type is added, or none is.
func (s *Service) CreateDocumentTypes(ctx context.Context, p domain.Principal, in []DocumentTypeWrite) ([]DocumentType, error) {
	if err := adminOnly(p); err != nil {
		return nil, err
	}
	out := make([]DocumentType, zero, len(in))
	err := s.tx(ctx, func(ctx context.Context) error {
		for _, w := range in {
			t, err := w.apply(DocumentType{Active: true})
			if err != nil {
				return err
			}
			var n int
			if err := s.row(ctx, `SELECT COUNT(*) FROM document_types WHERE name = ?`, t.Key).Scan(&n); err != nil {
				return err
			}
			if n > zero {
				return domain.Conflict("a document type with the key " + t.Key + " exists")
			}
			if t.ID, err = s.id(); err != nil {
				return err
			}
			at := us(s.now())
			if _, err := s.exec(ctx, `INSERT INTO document_types (`+documentTypeCols+`) VALUES (?,?,?,?,?,?,?)`,
				t.ID, at, string(p.UserID), at, t.Key, t.Description, bit(t.Active)); err != nil {
				return err
			}
			if err := s.auditDocumentType(ctx, p, t.ID, "created", "", t.Key); err != nil {
				return err
			}
			if err := s.appendEvent(ctx, "doc_tender.document_type_updated", "document_type", t.ID, "", "Document type "+t.Key+" added"); err != nil {
				return err
			}
			if t, err = s.GetDocumentType(ctx, p, t.ID); err != nil {
				return err
			}
			out = append(out, t)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateDocumentType edits or retires a type. A retired type stays on the files that
// have it; a key in use by files can't be renamed.
func (s *Service) UpdateDocumentType(ctx context.Context, p domain.Principal, id domain.ID, in DocumentTypeWrite) (DocumentType, error) {
	if err := adminOnly(p); err != nil {
		return DocumentType{}, err
	}
	old, err := s.GetDocumentType(ctx, p, id)
	if err != nil {
		return DocumentType{}, err
	}
	t, err := in.apply(old)
	if err != nil {
		return DocumentType{}, err
	}
	err = s.tx(ctx, func(ctx context.Context) error {
		if t.Key != old.Key {
			var used, taken int
			if err := s.row(ctx, `SELECT COUNT(*) FROM files WHERE document_type_id = ?`, old.Key).Scan(&used); err != nil {
				return err
			}
			if used > zero {
				return domain.Conflict("files use this document type; retire it and add a new one instead")
			}
			if err := s.row(ctx, `SELECT COUNT(*) FROM document_types WHERE name = ?`, t.Key).Scan(&taken); err != nil {
				return err
			}
			if taken > zero {
				return domain.Conflict("a document type with the key " + t.Key + " exists")
			}
		}
		if _, err := s.exec(ctx, `UPDATE document_types SET name = ?, description = ?, active = ?, updated_at = ? WHERE id = ?`,
			t.Key, t.Description, bit(t.Active), us(s.now()), id); err != nil {
			return err
		}
		for _, ch := range []struct{ f, o, n string }{{"key", old.Key, t.Key}, {"description", old.Description, t.Description},
			{"active", fmt.Sprint(old.Active), fmt.Sprint(t.Active)}} {
			if ch.o != ch.n {
				if err := s.auditDocumentType(ctx, p, id, ch.f, ch.o, ch.n); err != nil {
					return err
				}
			}
		}
		return s.appendEvent(ctx, "doc_tender.document_type_updated", "document_type", id, "", "Document type "+t.Key+" changed")
	})
	if err != nil {
		return DocumentType{}, err
	}
	return s.GetDocumentType(ctx, p, id)
}

func bit(on bool) int {
	if on {
		return one
	}
	return zero
}

func (s *Service) auditDocumentType(ctx context.Context, p domain.Principal, id domain.ID, field, old, new string) error {
	if s.d.Audit == nil {
		return nil
	}
	_, err := s.d.Audit.Record(ctx, p, audit.Change{Entity: "document_type", EntityID: id, Field: field, Old: old, New: new})
	return err
}

// documentTypeLines reads the settings page's list: one type a line, its key, a colon,
// then what it covers.
func documentTypeLines(text string) ([]DocumentTypeWrite, error) {
	var out []DocumentTypeWrite
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		key, covers, ok := strings.Cut(line, ":")
		if !ok {
			return nil, domain.Invalid("types", "write each line as a key, a colon, then what it covers: "+line)
		}
		out = append(out, DocumentTypeWrite{Key: &key, Description: &covers})
	}
	if len(out) == zero {
		return nil, domain.Invalid("types", "enter at least one document type")
	}
	return out, nil
}

// parseLabels reads a result's labels column. A version labeled before labels were
// stored has empty values.
func parseLabels(raw string) files.DocLabels {
	var l files.DocLabels
	_ = json.Unmarshal([]byte(raw), &l)
	if l.Parties == nil {
		l.Parties = []string{}
	}
	return l
}

// FileLabels is the newest published labels of each file, for the files API and the file
// page. The caller has already read every file as p. Only firm staff get labels, and a
// token needs doc_tender:read, as it does for getDocTenderResult; anyone else gets none.
func (s *Service) FileLabels(ctx context.Context, p domain.Principal, ids []domain.ID) (map[domain.ID]files.DocLabels, error) {
	out := map[domain.ID]files.DocLabels{}
	if len(ids) == zero || !staffLike(p) || (len(p.Scopes) > zero && !slices.Contains(p.Scopes, "doc_tender:read")) {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = string(id)
	}
	rows, err := s.query(ctx, `SELECT DISTINCT ON (file_id) file_id, labels FROM doc_tender_results
WHERE file_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) ORDER BY file_id, created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		out[domain.ID(id)] = parseLabels(raw)
	}
	return out, rows.Err()
}
