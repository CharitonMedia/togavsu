package doctender

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// reasonEdit marks a job for a new version of a file Doc Tender already published:
// someone edited or replaced it (PRD 8.21 "Edits").
const reasonEdit = "edit"

// editChange is how much of the text has to change before an edit gets a new summary:
// more than a tenth of the words.
const editChange = 0.10

// published says whether Doc Tender already published a result for the file.
func (s *Service) published(ctx context.Context, fileID domain.ID) (bool, error) {
	var n int
	err := s.row(ctx, `SELECT COUNT(*) FROM doc_tender_results WHERE file_id = ?`, string(fileID)).Scan(&n)
	return n > zero, err
}

// enqueueEdit queues an edited version to run once the file has sat unchanged for
// doctender.edit_settle. A newer edit inside that wait replaces the older one, so a
// file saved every few seconds is read once, after the last save.
func (s *Service) enqueueEdit(ctx context.Context, ev files.VersionCreated) error {
	settle, err := s.duration(ctx, "doctender.edit_settle")
	if err != nil {
		return err
	}
	now := us(s.now())
	if _, err := s.exec(ctx, `DELETE FROM doc_tender_jobs j WHERE j.file_id = ? AND j.reason = ? AND j.status = ? AND j.attempts = 0
  AND j.file_version_id <> ? AND j.lease_until < ? AND NOT EXISTS (SELECT 1 FROM doc_tender_units u WHERE u.job_id = j.id)`,
		string(ev.FileID), reasonEdit, StatusQueued, string(ev.VersionID), now); err != nil {
		return err
	}
	id, err := s.id()
	if err != nil {
		return err
	}
	at := now + int64(settle/microUnit)
	_, err = s.exec(ctx, `INSERT INTO doc_tender_jobs (id, created_at, updated_at, created_by, file_version_id, stage, status, attempts,
next_attempt_at, last_error, lease_owner, lease_until, file_id, matter_id, kind, reason)
VALUES (?,?,?,?,?,?,?,0,?,'','',0,?,?,?,?) ON CONFLICT DO NOTHING`, id, now, now, string(s.d.System.UserID), string(ev.VersionID), stageCheck, StatusQueued, at,
		nullID(ev.FileID), nullID(ev.MatterID), kindFile, reasonEdit)
	return err
}

// previousLabel is what the file's latest result published: its label, and the text of
// its Markdown copy (without the header) to measure the edit against. ok is false when
// there is no earlier result or its copy cannot be read.
func (s *Service) previousLabel(ctx context.Context, fileID domain.ID) (l Label, text string, ok bool, err error) {
	var parts, summary, fields, labels string
	var rendition sql.NullString
	err = s.row(ctx, `SELECT name_parts, COALESCE(summary, ''), critical_fields, labels, markdown_rendition_id FROM doc_tender_results
WHERE file_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, string(fileID)).Scan(&parts, &summary, &fields, &labels, &rendition)
	if errors.Is(err, sql.ErrNoRows) {
		return l, "", false, nil
	}
	if err != nil {
		return l, "", false, err
	}
	var np struct {
		WhatItIs string  `json:"what_it_is"`
		DocDate  *string `json:"doc_date"`
	}
	_ = json.Unmarshal([]byte(parts), &np)
	l.WhatItIs, l.Summary = np.WhatItIs, summary
	if np.DocDate != nil {
		l.DocDate = *np.DocDate
	}
	_ = json.Unmarshal([]byte(fields), &l.Fields)
	var tags struct {
		Status     string     `json:"status"`
		Provenance string     `json:"provenance"`
		Parties    []string   `json:"parties"`
		DocType    string     `json:"doc_type"`
		Discovery  *Discovery `json:"discovery"`
	}
	_ = json.Unmarshal([]byte(labels), &tags)
	l.Status, l.Provenance, l.Parties, l.DocType, l.Discovery = tags.Status, tags.Provenance, tags.Parties, tags.DocType, tags.Discovery
	if !rendition.Valid || rendition.String == "" {
		return l, "", false, nil
	}
	d, err := s.d.Files.OpenRendition(ctx, s.d.System, fileID, domain.ID(rendition.String), true)
	if err != nil {
		return l, "", false, nil
	}
	defer d.Close()
	raw, err := io.ReadAll(d.Body)
	if err != nil {
		return l, "", false, nil
	}
	return l, markdownBody(string(raw)), true, nil
}

// markdownBody is a Markdown copy without the header markdownCopy writes.
func markdownBody(md string) string {
	if strings.HasPrefix(md, "---\n") {
		if k := strings.Index(md[len("---\n"):], "\n---\n\n"); k >= zero {
			return md[len("---\n")+k+len("\n---\n\n"):]
		}
	}
	return md
}

// textChange is the share of words that differ between two texts, counted as a bag of
// words so a long document is measured in one pass: 0 is the same words, 1 none shared.
func textChange(a, b string) float64 {
	wa, wb := words(a), words(b)
	n := max(len(wa), len(wb))
	if n == zero {
		return float64(zero)
	}
	count := make(map[string]int, len(wa))
	for _, w := range wa {
		count[w]++
	}
	same := zero
	for _, w := range wb {
		if count[w] > zero {
			count[w]--
			same++
		}
	}
	return float64(n-same) / float64(n)
}

// editLabel decides the label for an edit. When the text changed by more than a tenth
// it returns nil, and the label step runs for a new summary; otherwise it returns the
// earlier result's label as a passed unit, and no model is called.
func (s *Service) editLabel(ctx context.Context, w *work, c *content) (*Unit, error) {
	prev, text, ok, err := s.previousLabel(ctx, w.file.ID)
	if err != nil || !ok {
		return nil, err
	}
	if textChange(text, c.Body) > editChange {
		return nil, nil
	}
	return &Unit{Name: "label", Method: "earlier version", Text: jsonText(prev), Status: unitPassed,
		CheckResult: "the text changed by a tenth or less, so the earlier summary stands"}, nil
}
