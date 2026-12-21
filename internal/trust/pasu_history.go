package trust

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const pasuHistoryPath = "/pasu/notices"
const pasuHistoryAPIPath = "/api/v1/pasu/notices"

// Recovered rows without positive native origin still receive native checks
// on live surfaces, but do not gain expanded historical access.
const archivedPasuNoticeSQL = nativePasuNoticeSQL + ` AND EXISTS (
	SELECT 1 FROM events e WHERE e.record_id=n.id
		AND e.record_type='` + domain.PasuNoticeEventRecord + `'
		AND e.action='` + domain.PasuNoticeCreatedEvent + `')`

type pasuHistoryEvent struct {
	At    time.Time `json:"at"`
	Actor string    `json:"actor_id"`
	Label string    `json:"label"`
}

func canReadPasuHistory(p domain.Principal) bool {
	return !p.UserID.IsZero() && (p.Source == domain.SourceUI ||
		(p.Source == domain.SourceAPIToken && slices.Contains(p.Scopes, "notifications:read"))) &&
		(p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff) || p.HasRole(domain.RoleAccountant))
}

func canInspectPasuHistory(p domain.Principal) bool {
	return canReadPasuHistory(p) && p.HasRole(domain.RoleAdmin)
}

func (n Notification) PasuHistoryPath() string {
	if !n.archivedPasu {
		return ""
	}
	return pasuHistoryPath + "/" + string(n.ID)
}

func (n Notification) withPasuHistoryLink() Notification {
	if path := n.PasuHistoryPath(); path != "" {
		n.Link = pasuHistoryAPIPath + "/" + string(n.ID)
	}
	return n
}

// HistoricalPasuLink resolves original notification destinations to an owned
// history entry. Old shared destinations with multiple matches open the archive
// instead of guessing which historical notice the old link meant.
func (s *Service) HistoricalPasuLink(ctx context.Context, p domain.Principal, original string) (string, error) {
	if !canReadPasuHistory(p) || p.Source != domain.SourceUI {
		return "", nil
	}
	var id domain.ID
	var found bool
	err := s.q(ctx).QueryRowContext(ctx, `SELECT count(*) > 0,
		CASE WHEN count(*) = 1 THEN min(match.id::text) ELSE '' END
		FROM (SELECT n.id FROM notifications n WHERE n.user_id=$1 AND n.link=$2 AND `+
		archivedPasuNoticeSQL+` LIMIT 2) match`, p.UserID, original).Scan(&found, &id)
	if err != nil || !found {
		return "", err
	}
	if id.IsZero() {
		return pasuHistoryPath, nil
	}
	return pasuHistoryPath + "/" + string(id), nil
}

type pasuArchiveEntry struct {
	Notice      Notification       `json:"notice"`
	Actions     []pasuHistoryEvent `json:"actions"`
	Source      string             `json:"source_id,omitempty"`
	CurrentLink string             `json:"current_link,omitempty"`
}

func pasuArchiveScopes(p domain.Principal) (tasks, inbox bool) {
	if p.Source == domain.SourceUI {
		return true, true
	}
	return slices.Contains(p.Scopes, "pasu_tasks:read"), slices.Contains(p.Scopes, "pasu_inbox:read")
}

const pasuArchiveScopeSQL = ` AND (($4 AND n.link LIKE '/pasu?focus_task=%') OR
	($5 AND n.link LIKE '/pasu?focus_receipt=%'))`

// PasuNoticeArchiveReadable also guards the linked shared audit rows.
func (s *Service) PasuNoticeArchiveReadable(ctx context.Context, p domain.Principal, id domain.ID) bool {
	_, err := s.pasuArchivedNotice(ctx, p, id)
	return err == nil
}

func (s *Service) pasuArchivedNotice(ctx context.Context, p domain.Principal, id domain.ID) (Notification, error) {
	if !canReadPasuHistory(p) || id.IsZero() {
		return Notification{}, domain.NotFound("notification")
	}
	tasks, inbox := pasuArchiveScopes(p)
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanNotification, notificationColumns+
		` WHERE n.id=$1 AND (n.user_id=$2 OR $3) AND `+archivedPasuNoticeSQL+pasuArchiveScopeSQL,
		id, p.UserID, canInspectPasuHistory(p), tasks, inbox)
	if err != nil {
		return Notification{}, err
	}
	if len(rows) == 0 {
		return Notification{}, domain.NotFound("notification")
	}
	return rows[0], nil
}

func (s *Service) pasuArchiveEntry(ctx context.Context, p domain.Principal, id domain.ID) (pasuArchiveEntry, error) {
	var entry pasuArchiveEntry
	err := audit.WithReadSnapshot(ctx, s.db, func(ctx context.Context) error {
		n, err := s.pasuArchivedNotice(ctx, p, id)
		if err != nil {
			return err
		}
		entry.Notice = n
		entry.Actions, err = s.pasuArchiveActions(ctx, id)
		return err
	})
	if err != nil {
		return pasuArchiveEntry{}, err
	}
	if entry.Actions == nil {
		entry.Actions = []pasuHistoryEvent{}
	}
	return pasuArchiveSource(entry, p), nil
}

func (s *Service) pasuArchiveActions(ctx context.Context, id domain.ID) ([]pasuHistoryEvent, error) {
	return audit.QueryRows(ctx, s.q(ctx), func(row audit.RowScanner) (pasuHistoryEvent, error) {
		var event pasuHistoryEvent
		var timestamp int64
		var action string
		err := row.Scan(&timestamp, &event.Actor, &action)
		event.At = fromMicro(timestamp)
		switch action {
		case domain.PasuNoticeCreatedEvent:
			event.Label = "Notice delivered"
		case domain.PasuNoticeReadEvent:
			event.Label = "Notice marked read"
		case domain.PasuNoticeDeletedEvent:
			event.Label = "Notice dismissed"
		}
		return event, err
	}, `SELECT created_at,actor_id,action FROM events WHERE record_id=$1
		AND record_type IN ($2,$3,$4) AND action IN ($5,$6,$7)
		ORDER BY created_at,id LIMIT $8`, id,
		domain.PasuNoticeEventRecord, domain.PasuTaskNoticeDeletionRecord, domain.PasuInboxNoticeDeletionRecord,
		domain.PasuNoticeCreatedEvent, domain.PasuNoticeReadEvent, domain.PasuNoticeDeletedEvent, domain.APIPageSizeDefault)
}

func pasuArchiveSource(entry pasuArchiveEntry, p domain.Principal) pasuArchiveEntry {
	if original, err := url.Parse(entry.Notice.Link); err == nil && !original.IsAbs() && original.Host == "" && original.Path == "/pasu" {
		source := original.Query().Get("focus_task")
		if source == "" {
			source = original.Query().Get("focus_receipt")
		}
		if record, err := domain.ParseID(source); err == nil && !record.IsZero() {
			entry.Source = string(record)
			q := original.Query()
			q.Set("live", "1")
			switch {
			case p.UserID == entry.Notice.UserID:
				original.RawQuery = q.Encode()
				entry.CurrentLink = original.RequestURI()
			}
			// The exact personal destination is not valid for another
			// viewer, even when an administrator can inspect the archive.
		}
	}
	return entry
}

func (s *Service) pasuArchivePage(ctx context.Context, p domain.Principal, firm bool, cursor string, limit int) (Page[Notification], error) {
	if !canReadPasuHistory(p) || (firm && !canInspectPasuHistory(p)) {
		return Page[Notification]{}, domain.Forbidden("this notice archive is not available to this caller")
	}
	tasks, inbox := pasuArchiveScopes(p)
	if !tasks && !inbox {
		return Page[Notification]{}, domain.Forbidden("Pasu task or inbox read scope is required")
	}
	limit, err := s.pageLimit(ctx, limit)
	if err != nil {
		return Page[Notification]{}, err
	}
	query := notificationColumns + ` WHERE ` + archivedPasuNoticeSQL + ` AND ($2 = n.user_id OR $3)` + pasuArchiveScopeSQL
	args := []any{limit + 1, p.UserID, firm, tasks, inbox}
	if cursor != "" {
		id, err := domain.ParseID(cursor)
		if err != nil || id.IsZero() {
			return Page[Notification]{}, domain.Invalid("cursor", "Invalid notice history cursor.")
		}
		query += ` AND n.id < $6`
		args = append(args, id)
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanNotification, query+` ORDER BY n.id DESC LIMIT $1`, args...)
	if err != nil {
		return Page[Notification]{}, err
	}
	if rows == nil {
		rows = []Notification{}
	}
	page := Page[Notification]{Items: rows, Limit: limit}
	if len(rows) > limit {
		page.Items, page.NextCursor = rows[:limit], string(rows[limit-1].ID)
	}
	return page, nil
}

func (h *Handler) pasuNoticeHistoryPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	entry, err := h.Svc.pasuArchiveEntry(r.Context(), p, pathID(r, "notification_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := &view{Title: "Pasu notice history", Path: r.URL.Path, PasuNoticeHistory: &entry.Notice,
		Zone: h.Svc.zone(r.Context()), CanInspectPasuHistory: canInspectPasuHistory(p),
		PasuHistoryEvents: entry.Actions, PasuHistoricalSource: entry.Source, PasuCurrentLink: entry.CurrentLink}
	h.renderPasuHistory(w, r, v)
}

func (h *Handler) pasuNotesArchivePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	firm := r.URL.Query().Get("view") == "firm"
	var defaultLimit int
	page, err := h.Svc.pasuArchivePage(r.Context(), p, firm, r.URL.Query().Get("cursor"), defaultLimit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	title := "My Pasu notice history"
	if firm {
		title = "Firm Pasu notice history"
	}
	v := &view{Title: title, Path: r.URL.Path, Notes: page.Items, CanInspectPasuHistory: canInspectPasuHistory(p), Zone: h.Svc.zone(r.Context())}
	if page.NextCursor != "" {
		q := url.Values{"cursor": {page.NextCursor}}
		if firm {
			q.Set("view", "firm")
		}
		v.OlderPasuNotices = pasuHistoryPath + "?" + q.Encode()
	}
	h.renderPasuHistory(w, r, v)
}

func (h *Handler) getPasuNoticeHistory(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	w.Header().Set("Cache-Control", "no-store")
	entry, err := h.Svc.pasuArchiveEntry(r.Context(), p, pathID(r, "notification_id"))
	entry.Notice = entry.Notice.withPasuHistoryLink()
	writeResult(w, http.StatusOK, entry, err)
}

func (h *Handler) listPasuNoticeHistory(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	w.Header().Set("Cache-Control", "no-store")
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	page, err := h.Svc.pasuArchivePage(r.Context(), p, q.Get("view") == "firm", q.Get("cursor"), limit)
	for i := range page.Items {
		page.Items[i] = page.Items[i].withPasuHistoryLink()
	}
	writePage(w, page, err)
}

func (h *Handler) renderPasuHistory(w http.ResponseWriter, r *http.Request, v *view) {
	w.Header().Set("Cache-Control", "no-store")
	h.render(w, r, "pasu-history.html", v)
}
