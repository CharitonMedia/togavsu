package trust

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

const firmPasuHistoryPath = "/trust/notifications/pasu-history"

type pasuHistoryEvent struct {
	At    time.Time
	Actor string
	Label string
}

func canInspectPasuHistory(p domain.Principal) bool {
	return !p.UserID.IsZero() && p.HasRole(domain.RoleAdmin) && p.Source != domain.SourceModule && p.Source != domain.SourceAPIToken
}

func (n Notification) PasuHistoryPath() string {
	if !n.nativePasu {
		return ""
	}
	return "/trust/notifications/" + string(n.ID) + "/history"
}

// HistoricalPasuLink resolves original notification destinations to an owned
// history entry, so bookmarks issued before the stable history route still work.
func (s *Service) HistoricalPasuLink(ctx context.Context, p domain.Principal, original string) (string, error) {
	if p.UserID.IsZero() || p.Source == domain.SourceModule || p.Source == domain.SourceAPIToken {
		return "", nil
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanNotification,
		notificationColumns+` WHERE n.user_id=$1 AND n.link=$2 AND `+nativePasuNoticeSQL+` ORDER BY n.id DESC LIMIT 1`,
		p.UserID, original)
	if err != nil || len(rows) == 0 {
		return "", err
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
	filter := ` WHERE id=$1 AND user_id=$2 AND ` + nativePasuNoticeSQL
	args := []any{id, p.UserID}
	if canInspectPasuHistory(p) {
		filter = ` WHERE id=$1 AND ` + nativePasuNoticeSQL
		args = args[:1]
	}
	if p.UserID.IsZero() || id.IsZero() || p.Source == domain.SourceAPIToken || p.Source == domain.SourceModule {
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
	h.renderPasuHistory(w, r, p, v)
}

func (h *Handler) firmPasuNotesPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil || !canInspectPasuHistory(p) {
		if err == nil {
			err = domain.Forbidden("only an administrator can inspect firm notice history")
		}
		h.fail(w, r, err)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	query := notificationColumns + ` WHERE ` + nativePasuNoticeSQL
	args := []any{domain.APIPageSizeDefault + 1}
	if cursor != "" {
		id, err := domain.ParseID(cursor)
		if err != nil || id.IsZero() {
			h.fail(w, r, domain.Invalid("cursor", "Invalid notice history cursor."))
			return
		}
		query += ` AND n.id < $2`
		args = append(args, id)
	}
	rows, err := audit.QueryRows(r.Context(), h.Svc.q(r.Context()), scanNotification, query+` ORDER BY n.id DESC LIMIT $1`, args...)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := &view{Title: "Firm Pasu notice history", Path: r.URL.Path, Notes: rows,
		FirmPasuHistory: true, CanInspectPasuHistory: true, Zone: h.Svc.zone(r.Context())}
	if len(rows) > domain.APIPageSizeDefault {
		v.Notes = rows[:domain.APIPageSizeDefault]
		v.OlderPasuNotices = firmPasuHistoryPath + "?cursor=" + url.QueryEscape(string(v.Notes[len(v.Notes)-1].ID))
	}
	h.renderPasuHistory(w, r, p, v)
}

func (h *Handler) renderPasuHistory(w http.ResponseWriter, r *http.Request, p domain.Principal, v *view) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.arrange(w, r, p, v, pagelayout.TrustNotifications()) {
		return
	}
	h.render(w, r, "notifications.html", v)
}
