package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Files search text after a carry-over.
//
// file_search_text holds, for each file, the lowercased text of its newest Markdown
// copy; AddRendition writes it in the same transaction as the rendition row. The table
// only projects other rows, so supervisor carry-over leaves it out and writes the
// rendition rows it brings back, and their bytes, straight into the database. Without
// a rebuild, a Markdown copy brought back that way opens, but Files search never finds
// text that only that copy holds.
//
// RebuildSearchText puts the table back in line with the renditions. The core runs it
// each time its background work starts, and every bring-back stops and starts the cores,
// so a carried Markdown copy is searchable once the cores are back, and a core or
// supervisor that stops part way through tries again at its next start. It reads which
// files have no search text, or search text from a copy that is no longer their newest,
// and reads the bytes and writes the row for those files only; a file whose search text
// already matches is never read again. A purged file keeps no search text, as Purge
// leaves none. Files under a matter wall are rebuilt like any other file, as
// AddRendition writes their search text: the wall is applied when a search lists files.

// SearchRebuild counts what RebuildSearchText changed.
type SearchRebuild struct {
	// Written is the number of files whose search text was written from their newest
	// Markdown copy.
	Written int `json:"written"`
	// Removed is the number of search text rows removed because their file was purged
	// or has no Markdown copy.
	Removed int `json:"removed"`
}

// searchCopy is one Markdown copy of a file that is not purged.
type searchCopy struct {
	File      domain.ID
	Rendition domain.ID
	Number    int
	MadeAt    int64
}

// searchHeld is one file_search_text row and whether its file is purged.
type searchHeld struct {
	File      domain.ID
	Rendition domain.ID
	Purged    bool
}

// searchFix is one file whose search text has to change. Rendition is the Markdown copy
// to write it from, or empty when the file's row is to be removed.
type searchFix struct {
	File      domain.ID
	Rendition domain.ID
}

// newerCopy reports whether a is a newer Markdown copy than b. Each new copy of a file
// takes the next number for its kind, so the highest number is the newest; the time it
// was made, then the id, only settle a tie that a normal write never leaves.
func newerCopy(a, b searchCopy) bool {
	if a.Number != b.Number {
		return a.Number > b.Number
	}
	if a.MadeAt != b.MadeAt {
		return a.MadeAt > b.MadeAt
	}
	return a.Rendition > b.Rendition
}

// searchFixes compares the Markdown copies of files that are not purged with the search
// text rows there are, and lists, by file id, every file whose row is missing, names a
// copy that is not the newest, or belongs to a purged file or a file with no copy.
func searchFixes(copies []searchCopy, held []searchHeld) []searchFix {
	newest := map[domain.ID]searchCopy{}
	for _, c := range copies {
		if cur, ok := newest[c.File]; !ok || newerCopy(c, cur) {
			newest[c.File] = c
		}
	}
	have := map[domain.ID]domain.ID{}
	var out []searchFix
	for _, h := range held {
		if _, ok := newest[h.File]; h.Purged || !ok {
			out = append(out, searchFix{File: h.File})
			continue
		}
		have[h.File] = h.Rendition
	}
	for file, c := range newest {
		if have[file] != c.Rendition {
			out = append(out, searchFix{File: file, Rendition: c.Rendition})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}

// RebuildSearchText writes the search text of every file whose row is missing or names
// an older Markdown copy, and removes the row of a purged file. A file whose copy can't
// be read is left as it is and named in the error, and the other files still go ahead;
// the next run tries it again.
func (s *Service) RebuildSearchText(ctx context.Context) (SearchRebuild, error) {
	var out SearchRebuild
	copies, err := s.st.markdownCopies(ctx, "")
	if err != nil {
		return out, err
	}
	held, err := s.st.heldSearchText(ctx, "")
	if err != nil {
		return out, err
	}
	var errs []error
	for _, fix := range searchFixes(copies, held) {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		done, err := s.fixSearchText(ctx, fix)
		if err != nil {
			errs = append(errs, fmt.Errorf("files: search text of file %s: %w", fix.File, err))
			continue
		}
		switch {
		case !done:
		case fix.Rendition == "":
			out.Removed++
		default:
			out.Written++
		}
	}
	return out, errors.Join(errs...)
}

// fixSearchText applies one fix. The copy's bytes are read first, outside the
// transaction; the file's row is then locked and the fix checked again, so a save or a
// purge that settled the file meanwhile is left alone and nothing is written.
func (s *Service) fixSearchText(ctx context.Context, fix searchFix) (bool, error) {
	var text []byte
	if fix.Rendition != "" {
		r, err := s.st.getRendition(ctx, fix.Rendition)
		if err != nil {
			return false, err
		}
		if text, err = s.readCopy(ctx, renditionObject(r, fix.File)); err != nil {
			return false, err
		}
	}
	done := false
	err := s.tx(ctx, func(ctx context.Context) error {
		if _, err := s.st.lockFile(ctx, fix.File); err != nil {
			return err
		}
		copies, err := s.st.markdownCopies(ctx, fix.File)
		if err != nil {
			return err
		}
		held, err := s.st.heldSearchText(ctx, fix.File)
		if err != nil {
			return err
		}
		if !slices.Contains(searchFixes(copies, held), fix) {
			return nil
		}
		done = true
		if fix.Rendition == "" {
			return s.st.deleteSearchText(ctx, fix.File)
		}
		return s.st.setSearchText(ctx, fix.File, fix.Rendition, string(text))
	})
	if err != nil {
		return false, err
	}
	return done, nil
}

// readCopy reads a whole stored object through its location's encryption and checks its
// size and SHA-256.
func (s *Service) readCopy(ctx context.Context, o object) ([]byte, error) {
	loc, err := s.st.location(ctx, o.ID, o.Home)
	if err != nil {
		return nil, err
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return nil, err
	}
	v, err := storage.OpenVerified(ctx, b, loc.Key, o.Size, o.SHA)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	return io.ReadAll(v)
}

// markdownCopies lists the Markdown copies of files that are not purged, of one file
// when file is set.
func (s *store) markdownCopies(ctx context.Context, file domain.ID) ([]searchCopy, error) {
	query := `SELECT v.file_id, r.id, r.number, r.made_at FROM file_renditions r
JOIN file_versions v ON v.id = r.file_version_id JOIN files f ON f.id = v.file_id
WHERE r.kind = 'markdown' AND f.purged_at = 0`
	var args []any
	if file != "" {
		query += " AND v.file_id = ?"
		args = append(args, file)
	}
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []searchCopy
	for rows.Next() {
		var c searchCopy
		if err := rows.Scan(&c.File, &c.Rendition, &c.Number, &c.MadeAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// heldSearchText lists the search text rows there are, with whether each file is
// purged, of one file when file is set.
func (s *store) heldSearchText(ctx context.Context, file domain.ID) ([]searchHeld, error) {
	query := `SELECT t.file_id, t.rendition_id, f.purged_at FROM file_search_text t JOIN files f ON f.id = t.file_id`
	var args []any
	if file != "" {
		query += " WHERE t.file_id = ?"
		args = append(args, file)
	}
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []searchHeld
	for rows.Next() {
		var h searchHeld
		var purged int64
		if err := rows.Scan(&h.File, &h.Rendition, &purged); err != nil {
			return nil, err
		}
		h.Purged = purged != zero
		out = append(out, h)
	}
	return out, rows.Err()
}
