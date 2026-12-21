package trust

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const pasuHistoryPath = "/pasu/notices"

// Recovered rows without positive native origin still receive native checks
// on live surfaces, but do not gain expanded historical access.
const archivedPasuNoticeSQL = nativePasuNoticeSQL + ` AND EXISTS (
	SELECT 1 FROM events e WHERE e.record_id=n.id
		AND e.record_type='` + domain.PasuNoticeEventRecord + `'
		AND e.action='` + domain.PasuNoticeCreatedEvent + `')`

type pasuHistoryEvent struct {
	At    time.Time
	Actor string
	Label string
}

func canReadPasuHistory(p domain.Principal) bool {
	return !p.UserID.IsZero() && p.Source == domain.SourceUI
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
		n.Link = path
	}
	return n
}

// HistoricalPasuLink resolves original notification destinations to an owned
// history entry. Old shared destinations with multiple matches open the archive
// instead of guessing which historical notice the old link meant.
func (s *Service) HistoricalPasuLink(ctx context.Context, p domain.Principal, original string) (string, error) {
	if !canReadPasuHistory(p) {
		return "", nil
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanNotification,
		notificationColumns+` WHERE n.user_id=$1 AND n.link=$2 AND `+archivedPasuNoticeSQL+` ORDER BY n.id DESC LIMIT 2`,
		p.UserID, original)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	if len(rows) > 1 {
		return pasuHistoryPath, nil
	}
	return rows[0].PasuHistoryPath(), nil
}

// pasuNoticeHistoryPage is independent of current board, task and receipt
// state. It renders only the stored notice, not the current task contents.
func (h *Handler) pasuNoticeHistoryPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "notification_id")
	ctx := r.Context()
	filter := ` WHERE id=$1 AND user_id=$2 AND ` + archivedPasuNoticeSQL
	args := []any{id, p.UserID}
	if canInspectPasuHistory(p) {
		filter = ` WHERE id=$1 AND ` + archivedPasuNoticeSQL
		args = []any{id}
	}
	if !canReadPasuHistory(p) || id.IsZero() {
		h.fail(w, r, domain.NotFound("notification"))
		return
	}
	rows, err := audit.QueryRows(ctx, h.Svc.q(ctx), scanNotification, notificationColumns+filter, args...)
	if err != nil || len(rows) == 0 {
		if err == nil {
			err = domain.NotFound("notification")
		}
		h.fail(w, r, err)
		return
	}
	v := &view{Title: "Pasu notice history", Path: r.URL.Path, PasuNoticeHistory: &rows[0],
		Zone: h.Svc.zone(ctx), CanInspectPasuHistory: canInspectPasuHistory(p)}
	v.PasuHistoryEvents, err = audit.QueryRows(ctx, h.Svc.q(ctx), func(row audit.RowScanner) (pasuHistoryEvent, error) {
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
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if original, err := url.Parse(rows[0].Link); err == nil && !original.IsAbs() && original.Host == "" && original.Path == "/pasu" {
		source := original.Query().Get("focus_task")
		if source == "" {
			source = original.Query().Get("focus_receipt")
		}
		if record, err := domain.ParseID(source); err == nil && !record.IsZero() {
			v.PasuHistoricalSource = string(record)
			q := original.Query()
			q.Set("live", "1")
			original.RawQuery = q.Encode()
			v.PasuCurrentLink = original.RequestURI()
		}
	}
	h.renderPasuHistory(w, r, v)
}

func (h *Handler) pasuNotesArchivePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	firm := r.URL.Query().Get("view") == "firm"
	if err != nil || !canReadPasuHistory(p) || (firm && !canInspectPasuHistory(p)) {
		if err == nil {
			err = domain.Forbidden("this notice archive is not available to this caller")
		}
		h.fail(w, r, err)
		return
	}
	const pageSize = domain.APIPageSizeDefault
	cursor := r.URL.Query().Get("cursor")
	query := notificationColumns + ` WHERE ` + archivedPasuNoticeSQL
	args := []any{pageSize + 1, p.UserID, firm}
	query += ` AND ($2 = n.user_id OR $3)`
	if cursor != "" {
		id, err := domain.ParseID(cursor)
		if err != nil || id.IsZero() {
			h.fail(w, r, domain.Invalid("cursor", "Invalid notice history cursor."))
			return
		}
		query += ` AND n.id < $4`
		args = append(args, id)
	}
	rows, err := audit.QueryRows(r.Context(), h.Svc.q(r.Context()), scanNotification, query+` ORDER BY n.id DESC LIMIT $1`, args...)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	title := "My Pasu notice history"
	if firm {
		title = "Firm Pasu notice history"
	}
	v := &view{Title: title, Path: r.URL.Path, Notes: rows, CanInspectPasuHistory: canInspectPasuHistory(p), Zone: h.Svc.zone(r.Context())}
	if len(rows) > pageSize {
		v.Notes = rows[:pageSize]
		q := url.Values{"cursor": {string(v.Notes[len(v.Notes)-1].ID)}}
		if firm {
			q.Set("view", "firm")
		}
		v.OlderPasuNotices = pasuHistoryPath + "?" + q.Encode()
	}
	h.renderPasuHistory(w, r, v)
}

func (h *Handler) renderPasuHistory(w http.ResponseWriter, r *http.Request, v *view) {
	w.Header().Set("Cache-Control", "no-store")
	h.render(w, r, "pasu-history.html", v)
}
