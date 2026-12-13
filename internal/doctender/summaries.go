package doctender

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// FileSummary is one file's Doc Tender summary: the summary of its newest result.
type FileSummary struct {
	FileID  domain.ID `json:"file_id"`
	Summary string    `json:"summary"`
}

// Summaries reads the newest Doc Tender summary of each file p may read, for the
// popup on every file link and for agents. Each file goes through the files service
// as p, so a matter wall, a role or attorney-only hides it exactly as it hides the
// file: a file p can't read, and a file with no summary yet, is simply left out. Only
// firm staff read summaries; anyone else gets none.
func (s *Service) Summaries(ctx context.Context, p domain.Principal, ids []domain.ID) ([]FileSummary, error) {
	if p.Source != domain.SourceSystem && !staffLike(p) {
		return []FileSummary{}, nil
	}
	limit, err := s.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return nil, err
	}
	if len(ids) > limit {
		return nil, domain.Invalid("file_id", fmt.Sprintf("ask for at most %d files at a time (api.max_page_size)", limit))
	}
	seen := map[domain.ID]bool{}
	var readable []domain.ID
	for _, id := range ids {
		if _, err := domain.ParseID(string(id)); err != nil || seen[id] {
			continue
		}
		seen[id] = true
		f, err := s.visibleFile(ctx, p, id)
		if err != nil {
			var api *domain.APIError
			if errors.As(err, &api) && (api.Code == domain.CodeNotFound || api.Code == domain.CodeForbidden) {
				continue
			}
			return nil, err
		}
		if f.AttorneyOnly && p.Source != domain.SourceSystem && !reviewer(p) {
			continue
		}
		readable = append(readable, f.ID)
	}
	out := []FileSummary{}
	if len(readable) == zero {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(readable)), ",")
	args := make([]any, zero, len(readable))
	for _, id := range readable {
		args = append(args, string(id))
	}
	rows, err := s.query(ctx, `SELECT file_id, summary FROM doc_tender_results WHERE file_id IN (`+marks+`) ORDER BY file_id, created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	newest := map[domain.ID]string{}
	for rows.Next() {
		var id, summary string
		if err := rows.Scan(&id, &summary); err != nil {
			return nil, err
		}
		if _, done := newest[domain.ID(id)]; done {
			continue
		}
		newest[domain.ID(id)] = strings.TrimSpace(summary)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Keep the caller's order.
	for _, id := range readable {
		if sum := newest[id]; sum != "" {
			out = append(out, FileSummary{FileID: id, Summary: sum})
		}
	}
	return out, nil
}

// SummaryMap is Summaries keyed by file, for pages that draw a list.
func (s *Service) SummaryMap(ctx context.Context, p domain.Principal, ids []domain.ID) (map[domain.ID]string, error) {
	limit, err := s.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return nil, err
	}
	out := map[domain.ID]string{}
	for start := zero; start < len(ids); start += limit {
		end := min(start+limit, len(ids))
		rows, err := s.Summaries(ctx, p, ids[start:end])
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.FileID] = r.Summary
		}
	}
	return out, nil
}
