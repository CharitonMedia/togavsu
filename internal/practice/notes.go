package practice

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

var scriptBlock = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>`)

// CreateNote stores a matter or contact note. Agent and module bodies are sanitized.
func (s *Service) CreateNote(ctx context.Context, p domain.Principal, in NoteInput) (_ domain.Note, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateNote(ctx, p, in.MatterID, in.ContactID, domain.ActionWrite); err != nil {
		return domain.Note{}, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return domain.Note{}, domain.Invalid("title", "title is required")
	}
	body := sanitizeNote(in.Body, p.Source)
	status := in.Status
	if status == "" {
		status = NoteActive
	}
	if status != NoteActive && status != NoteArchived {
		return domain.Note{}, domain.Invalid("status", "unknown note status")
	}
	origDate := strings.TrimSpace(in.OriginalDate)
	srcAuthor := strings.TrimSpace(in.SourceAuthor)
	hasProvenance := origDate != "" || !in.OriginalAuthorID.IsZero() || srcAuthor != ""
	if in.Imported != nil && !*in.Imported && hasProvenance {
		return domain.Note{}, domain.Invalid("imported", "historical provenance fields require imported to be true")
	}
	imported := (in.Imported != nil && *in.Imported) || hasProvenance
	author := actorID(p)
	if imported {
		if origDate != "" {
			var parseErr error
			origDate, parseErr = parseHistoricalDate("original_date", origDate)
			if parseErr != nil {
				return domain.Note{}, parseErr
			}
		}
		if !in.OriginalAuthorID.IsZero() {
			if _, err := s.db.User(ctx, in.OriginalAuthorID); err != nil {
				return domain.Note{}, domain.Invalid("original_author_id", "unknown original author")
			}
			author = in.OriginalAuthorID
		} else {
			author = domain.SystemUserID
		}
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.Note{}, err
	}
	row := domain.Note{
		Meta: meta, MatterID: in.MatterID, ContactID: in.ContactID, AuthorID: author,
		Title: title, Body: body, Pinned: in.Pinned, Status: status,
		Imported: imported, OriginalDate: origDate, OriginalAuthorID: in.OriginalAuthorID, SourceAuthor: srcAuthor,
	}
	if err := s.db.InsertNote(ctx, row); err != nil {
		return domain.Note{}, err
	}
	if err := s.replaceNoteTags(ctx, p, row.ID, in.Tags); err != nil {
		return domain.Note{}, err
	}
	changes := []change{{
		MatterID: in.MatterID, ContactID: in.ContactID, Entity: "note", EntityID: row.ID, Field: "body", New: title, Kind: "create",
		Action: "note.created", Summary: "Added note " + title,
	}}
	if imported {
		changes[0].Reason = "import"
		changes = append(changes, change{
			MatterID: in.MatterID, ContactID: in.ContactID, Entity: "note", EntityID: row.ID, Field: "import_provenance",
			New: noteImportAuditSummary(row), Reason: "import", Kind: "create", SkipEvent: true,
		})
	}
	if err := s.record(ctx, p, changes); err != nil {
		return domain.Note{}, err
	}
	return row, nil
}

// UpdateNote edits a note the caller can see.
func (s *Service) UpdateNote(ctx context.Context, p domain.Principal, id domain.ID, in NoteInput) (_ domain.Note, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	prev, err := s.db.Note(ctx, id)
	if err != nil {
		return domain.Note{}, missing(err, "note")
	}
	if err := s.gateNote(ctx, p, prev.MatterID, prev.ContactID, domain.ActionWrite); err != nil {
		return domain.Note{}, err
	}
	next := prev
	if strings.TrimSpace(in.Title) != "" {
		next.Title = strings.TrimSpace(in.Title)
	}
	next.Body = sanitizeNote(in.Body, p.Source)
	next.Pinned = in.Pinned
	if in.Status != "" {
		if in.Status != NoteActive && in.Status != NoteArchived {
			return domain.Note{}, domain.Invalid("status", "unknown note status")
		}
		next.Status = in.Status
	}
	next.UpdatedAt = s.clock()
	if err := s.db.UpdateNote(ctx, next); err != nil {
		return domain.Note{}, err
	}
	oldTags := joinTags(s.db.NoteTags(prev.ID))
	if in.Tags != nil {
		if err := s.replaceNoteTags(ctx, p, next.ID, in.Tags); err != nil {
			return domain.Note{}, err
		}
	}
	if err := s.record(ctx, p, noteChanges(prev, next, oldTags, joinTags(s.db.NoteTags(next.ID)), "note.updated", "Updated note "+next.Title)); err != nil {
		return domain.Note{}, err
	}
	return next, nil
}

// GetNote returns a note. The body is sanitized again before it leaves the service.
func (s *Service) GetNote(ctx context.Context, p domain.Principal, id domain.ID) (domain.Note, error) {
	row, err := s.db.Note(ctx, id)
	if err != nil {
		return domain.Note{}, missing(err, "note")
	}
	if err := s.gateNote(ctx, p, row.MatterID, row.ContactID, domain.ActionRead); err != nil {
		return domain.Note{}, err
	}
	return row, nil
}

// ListNotes returns notes the caller can see. Pinned notes come first.
func (s *Service) ListNotes(ctx context.Context, p domain.Principal, filter NoteFilter) ([]domain.Note, string, error) {
	ctx = withSettingsMemo(ctx)
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResNote, Action: domain.ActionRead, MatterID: filter.MatterID}); err != nil {
		return nil, "", err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = s.intSetting(ctx, "notes.page_size", domain.NotesPageSize)
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	// The filters come first and the note gate (role, client scope, contact) runs only on the notes
	// this page reaches, in list order: every note returned is still checked.
	rows := s.db.Notes()
	loc := s.firmZone(ctx)
	idx := make([]int, 0, len(rows))
	for i := range rows {
		row := &rows[i]
		if !filter.MatterID.IsZero() && row.MatterID != filter.MatterID {
			continue
		}
		if !filter.AuthorID.IsZero() && row.AuthorID != filter.AuthorID {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(row.Title), query) && !strings.Contains(strings.ToLower(row.Body), query) {
			continue
		}
		if filter.From != "" && noteEffectiveDate(row, loc) < filter.From {
			continue
		}
		if filter.To != "" && noteEffectiveDate(row, loc) > filter.To {
			continue
		}
		if filter.Tag != "" && !s.noteHasTag(row.ID, filter.Tag) {
			continue
		}
		idx = append(idx, i)
	}
	sort.Slice(idx, func(i, j int) bool { return noteOrder(&rows[idx[i]], &rows[idx[j]]) })
	readable := func(row *domain.Note) bool {
		return s.gateNote(ctx, p, row.MatterID, row.ContactID, domain.ActionRead) == nil
	}
	// A cursor continues after its note when the caller can read that note; otherwise
	// the list starts over, as it always has.
	from := 0
	if filter.Cursor != "" {
		for k, i := range idx {
			if string(rows[i].ID) == filter.Cursor {
				if readable(&rows[i]) {
					from = k + 1
				}
				break
			}
		}
	}
	var out []domain.Note
	for _, i := range idx[from:] {
		if !readable(&rows[i]) {
			continue
		}
		out = append(out, rows[i])
		if len(out) > limit {
			break
		}
	}
	next := ""
	if len(out) > limit {
		next = string(out[limit-1].ID)
		out = out[:limit]
	}
	return out, next, nil
}

func (s *Service) gateNote(ctx context.Context, p domain.Principal, matter, contact domain.ID, action domain.Action) error {
	if matter.IsZero() && contact.IsZero() {
		return domain.Invalid("note", "a note needs a matter or a contact")
	}
	moduleOwn := (p.Source == domain.SourceModule || p.Source == domain.SourceService) && p.ModuleID != "" && p.UserID.IsZero()
	if moduleOwn && action == domain.ActionWrite && s.mailFiling != nil && !matter.IsZero() {
		if err := s.mailFiling(ctx, p, matter); err != nil {
			return err
		}
		if _, err := s.Policy.Matters.View(ctx, p, matter); err != nil {
			return err
		}
		if !contact.IsZero() {
			if err := s.readableContact(ctx, p, contact); err != nil {
				return err
			}
		}
		return nil
	}
	if !matter.IsZero() {
		if err := s.gateMatterShared(ctx, p, matter, action, false); err != nil {
			return err
		}
	}
	ref := domain.ResourceRef{Resource: domain.ResNote, Action: action, MatterID: matter, SharedWithClient: false}
	if _, err := s.gate(ctx, p, ref); err != nil {
		return err
	}
	if !contact.IsZero() {
		if err := s.readableContact(ctx, p, contact); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) replaceNoteTags(ctx context.Context, p domain.Principal, note domain.ID, tags []string) error {
	var rows []domain.NoteTag
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || seen[strings.ToLower(tag)] {
			continue
		}
		seen[strings.ToLower(tag)] = true
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		rows = append(rows, domain.NoteTag{Meta: meta, NoteID: note, Tag: tag})
	}
	return s.db.ReplaceNoteTags(ctx, note, rows)
}

func noteChanges(prev, next domain.Note, oldTags, newTags, action, summary string) []change {
	type pair struct{ field, old, neu string }
	rows := []pair{
		{"title", prev.Title, next.Title},
		{"body", prev.Body, next.Body},
		{"pinned", boolText(prev.Pinned), boolText(next.Pinned)},
		{"status", prev.Status, next.Status},
		{"tags", oldTags, newTags},
	}
	var out []change
	first := true
	for _, row := range rows {
		if row.old == row.neu {
			continue
		}
		ch := change{
			MatterID: next.MatterID, ContactID: next.ContactID, Entity: "note", EntityID: next.ID,
			Field: row.field, Old: row.old, New: row.neu, Kind: kindOf(row.old, row.neu),
		}
		if first {
			ch.Action = action
			ch.Summary = summary
			first = false
		} else {
			ch.SkipEvent = true
		}
		out = append(out, ch)
	}
	return out
}

func joinTags(rows []domain.NoteTag) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, row.Tag)
	}
	return strings.Join(parts, ",")
}

func (s *Service) noteHasTag(note domain.ID, tag string) bool {
	for _, row := range s.db.NoteTags(note) {
		if strings.EqualFold(row.Tag, tag) {
			return true
		}
	}
	return false
}

func sanitizeNote(body string, source domain.ActorSource) string {
	if source != domain.SourceModule && source != domain.SourceAPIToken {
		return body
	}
	body = scriptBlock.ReplaceAllString(body, "")
	var b strings.Builder
	in := false
	for _, r := range body {
		switch {
		case r == '<':
			in = true
		case r == '>' && in:
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// noteOrder is pinned first, newest first, then id, so notes created together keep one
// order from page to page.
func noteOrder(a, b *domain.Note) bool {
	if a.Pinned != b.Pinned {
		return a.Pinned
	}
	ta, tb := noteEffectiveTime(a), noteEffectiveTime(b)
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.ID > b.ID
}

func parseHistoricalDate(field, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) == len(time.DateOnly) {
		if _, err := time.Parse(time.DateOnly, raw); err == nil {
			return raw, nil
		}
		return "", domain.Invalid(field, field+" must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", domain.Invalid(field, field+" must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	return t.UTC().Format(time.RFC3339), nil
}

// noteEffectiveDate is the day a note belongs to in loc, the firm's time zone: the original
// date of an imported note, else the day it was written. A plain original date stays as given.
func noteEffectiveDate(row *domain.Note, loc *time.Location) string {
	if row.Imported && len(row.OriginalDate) == len(time.DateOnly) {
		return row.OriginalDate
	}
	return noteEffectiveTime(row).In(loc).Format(time.DateOnly)
}

func noteEffectiveTime(row *domain.Note) time.Time {
	if row.Imported && row.OriginalDate != "" {
		if len(row.OriginalDate) == len(time.DateOnly) {
			if t, err := time.Parse(time.DateOnly, row.OriginalDate); err == nil {
				return t.UTC()
			}
		}
		if t, err := time.Parse(time.RFC3339Nano, row.OriginalDate); err == nil {
			return t.UTC()
		}
	}
	return row.CreatedAt
}

func noteMissingOriginalFields(row domain.Note) []string {
	missing := []string{}
	if row.OriginalDate == "" {
		missing = append(missing, "original_date")
	}
	if row.OriginalAuthorID.IsZero() && row.SourceAuthor == "" {
		missing = append(missing, "original_author")
	}
	return missing
}

func noteImportAuditSummary(row domain.Note) string {
	date := row.OriginalDate
	if date == "" {
		date = "missing"
	}
	parts := []string{"original_date=" + date}
	if !row.OriginalAuthorID.IsZero() {
		parts = append(parts, "original_author_id="+string(row.OriginalAuthorID))
	}
	if row.SourceAuthor != "" {
		parts = append(parts, "source_author="+row.SourceAuthor)
	}
	if row.OriginalAuthorID.IsZero() && row.SourceAuthor == "" {
		parts = append(parts, "original_author=missing")
	}
	missing := noteMissingOriginalFields(row)
	if len(missing) == 0 {
		parts = append(parts, "missing=none")
	} else {
		parts = append(parts, "missing="+strings.Join(missing, ","))
	}
	return strings.Join(parts, " ")
}

// NoteTags returns tags for a note the caller can read.
func (s *Service) NoteTags(ctx context.Context, p domain.Principal, note domain.ID) ([]domain.NoteTag, error) {
	if _, err := s.GetNote(ctx, p, note); err != nil {
		return nil, err
	}
	return s.db.NoteTags(note), nil
}
