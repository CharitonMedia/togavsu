package practice

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// unknownSource stands in for a source date or author an import did not carry. The import
// date is never shown in its place.
const unknownSource = "Unknown"

// NoteLine is a note as a list shows it, with who wrote it and when. On an imported note
// Author and Date are the source's, and ImportedBy and ImportedAt say who brought it in.
type NoteLine struct {
	domain.Note
	Author     string
	Date       string
	ImportedBy string
	ImportedAt string
}

func (h *Handler) noteLines(ctx context.Context, rows []domain.Note) []NoteLine {
	loc, err := domain.LoadZone(h.Svc.setting(ctx, "firm.time_zone", "UTC"))
	if err != nil {
		loc = time.UTC
	}
	names := map[domain.ID]string{}
	name := func(id domain.ID) string {
		if _, ok := names[id]; !ok {
			names[id] = h.userName(ctx, id)
		}
		return names[id]
	}
	known := func(v string) string {
		if v == "" {
			return unknownSource
		}
		return v
	}
	out := make([]NoteLine, 0, len(rows))
	for _, row := range rows {
		line := NoteLine{Note: row}
		if !row.Imported {
			line.Author, line.Date = known(name(row.AuthorID)), Stamp(row.CreatedAt.In(loc))
			out = append(out, line)
			continue
		}
		author := name(row.OriginalAuthorID)
		switch {
		case author == "":
			author = row.SourceAuthor
		case row.SourceAuthor != "" && row.SourceAuthor != author:
			author += " (" + row.SourceAuthor + " in the source)"
		}
		line.Author, line.Date = known(author), known(historicalDate(row.OriginalDate, loc))
		line.ImportedBy, line.ImportedAt = known(name(row.CreatedBy)), Stamp(row.CreatedAt.In(loc))
		out = append(out, line)
	}
	return out
}

// historicalDate shows a stored original date: a plain date as it is, a timestamp in the
// firm's time zone.
func historicalDate(raw string, loc *time.Location) string {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return Stamp(t.In(loc))
	}
	return Day(raw)
}
