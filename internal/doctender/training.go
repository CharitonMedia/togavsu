package doctender

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TrainingRow is one line of the category training file: a categorized document's
// name, the text Doc Tender read and its category. Corrected is set when a person
// chose the category (it is locked), the strongest signal for retraining.
type TrainingRow struct {
	FileID    domain.ID `json:"file_id"`
	Name      string    `json:"name"`
	Text      string    `json:"text"`
	Category  string    `json:"category"`
	Corrected bool      `json:"corrected"`
}

// CategoryTraining writes the firm's categorized documents as JSON lines for
// retraining the category model (deploy/laya/train.py). Admins only. Only files the
// admin can open are written, so a matter wall holds here as everywhere else; trashed
// files and files with no Markdown copy are left out. Each row's text is cut to what the
// model reads. The export is audited before and after it streams.
func (s *Service) CategoryTraining(ctx context.Context, p domain.Principal, w io.Writer) (int, error) {
	if err := adminOnly(p); err != nil {
		return zero, err
	}
	rows, err := s.query(ctx, `SELECT f.id, f.name, f.category, f.locked_fields, r.markdown_rendition_id
FROM files f JOIN doc_tender_results r ON r.file_id = f.id
WHERE f.category IS NOT NULL AND f.trashed_at = 0 AND r.markdown_rendition_id IS NOT NULL
AND r.created_at = (SELECT MAX(x.created_at) FROM doc_tender_results x WHERE x.file_id = f.id)
ORDER BY f.id`)
	if err != nil {
		return zero, err
	}
	type pick struct {
		id, name, category, locked string
		rendition                  sql.NullString
	}
	var picks []pick
	for rows.Next() {
		var k pick
		if err := rows.Scan(&k.id, &k.name, &k.category, &k.locked, &k.rendition); err != nil {
			rows.Close()
			return zero, err
		}
		picks = append(picks, k)
	}
	if err := rows.Close(); err != nil {
		return zero, err
	}
	// The export is recorded before any text leaves, so a stream that breaks partway is
	// still on the audit log; the count sent is recorded when it finishes.
	if s.d.Audit != nil {
		if _, err := s.d.Audit.Record(ctx, p, audit.Change{Entity: "doc_tender_training_export", EntityID: p.UserID, Field: "started", New: strconv.Itoa(len(picks))}); err != nil {
			return zero, err
		}
	}
	enc := json.NewEncoder(w)
	n := zero
	seen := map[string]bool{}
	for _, k := range picks {
		if seen[k.id] || !k.rendition.Valid {
			continue
		}
		seen[k.id] = true
		if _, err := s.d.Files.Get(ctx, p, domain.ID(k.id)); err != nil {
			continue
		}
		d, err := s.d.Files.OpenRendition(ctx, p, domain.ID(k.id), domain.ID(k.rendition.String), true)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(d.Body)
		d.Close()
		if err != nil {
			return n, err
		}
		var locked []string
		_ = json.Unmarshal([]byte(k.locked), &locked)
		text := strings.TrimSpace(markdownBody(string(raw)))
		if text == "" {
			continue
		}
		// Training reads no more than the category model does.
		if r := []rune(text); len(r) > layaTextChars {
			text = string(r[:layaTextChars])
		}
		if err := enc.Encode(TrainingRow{FileID: domain.ID(k.id), Name: k.name, Text: text, Category: k.category, Corrected: contains(locked, "category")}); err != nil {
			return n, err
		}
		n++
	}
	if s.d.Audit != nil {
		if _, err := s.d.Audit.Record(ctx, p, audit.Change{Entity: "doc_tender_training_export", EntityID: p.UserID, Field: "documents", New: strconv.Itoa(n)}); err != nil {
			return n, err
		}
	}
	return n, nil
}
