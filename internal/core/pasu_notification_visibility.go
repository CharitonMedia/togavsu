package core

import (
	"context"
	"net/url"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

func (a *App) noticeRecipientRoles(ctx context.Context, id domain.ID) (string, error) {
	var roles string
	err := audit.Conn(ctx, a.Pool).QueryRowContext(ctx,
		`SELECT roles FROM users WHERE id=$1 AND active=1 FOR SHARE`, id).Scan(&roles)
	return roles, err
}

func (a *App) noticeMatterViews(ctx context.Context, p domain.Principal, lock bool) (func([]domain.ID) (map[domain.ID]domain.MatterView, error), error) {
	return a.Store.NoticeMatterViews(ctx, p, lock, a.now().UTC())
}

// requireCommittedPasuBoard is the final native UI write gate. Taking the
// shared settings lock after the canonical write avoids reversing the
// task-then-setting lock order; rejection rolls back the entire action.
func (a *App) requireCommittedPasuBoard(ctx context.Context) error {
	tx := audit.Tx(ctx, a.Pool)
	if err := db.LockSettingRead(ctx, tx, string(pasu.KanbanInbox)); err != nil {
		return err
	}
	return pasu.Require(db.SettingsReadInTx(ctx, a.Pool, tx), a.Settings, pasu.KanbanInbox)
}

// Notification history belongs to the authenticated recipient. The service
// selecting rows already enforces that recipient. Scoped bearer tokens
// retain the corresponding task/inbox read scope; no live assignment,
// source lookup, or board switch can remove a historic notice.
func (a *App) pasuNoticesVisible(_ context.Context, p domain.Principal, _ bool) func([]string) (map[string]bool, error) {
	if p.UserID.IsZero() || p.Source == domain.SourceModule || p.Source == domain.SourceSystem {
		return nil
	}
	return func(links []string) (map[string]bool, error) {
		out := make(map[string]bool, len(links))
		for _, link := range links {
			if p.Source != domain.SourceAPIToken {
				out[link] = true
				continue
			}
			target, ok := pasuNoticeTarget(link)
			if !ok {
				continue
			}
			scope := "pasu_tasks:read"
			if target.Receipt {
				scope = "pasu_inbox:read"
			}
			if slices.Contains(p.Scopes, scope) {
				out[link] = true
			}
		}
		return out, nil
	}
}

func pasuNoticeTarget(link string) (pasutasks.NoticeTarget, bool) {
	u, err := url.Parse(link)
	if err != nil || u.IsAbs() || u.Host != "" || u.Path != pasuPath {
		return pasutasks.NoticeTarget{}, false
	}
	sel := readPasuSelection(u.Query())
	switch {
	case sel.Tab == pasuMy && sel.Member == "" && sel.Task != "" && sel.Receipt == "":
		id, err := domain.ParseID(sel.Task)
		return pasutasks.NoticeTarget{ID: id}, err == nil
	case sel.Tab == pasuInbox && sel.Member == "" && sel.Receipt != "" && sel.Task == "":
		id, err := domain.ParseID(sel.Receipt)
		return pasutasks.NoticeTarget{ID: id, Receipt: true}, err == nil
	default:
		return pasutasks.NoticeTarget{}, false
	}
}

// pasuNoticeDeletionRecord retains only the source scope class of a notice
// whose link is about to be removed, not its source record ID or contents.
func pasuNoticeDeletionRecord(link string) string {
	target, ok := pasuNoticeTarget(link)
	if !ok {
		return ""
	}
	if target.Receipt {
		return domain.PasuInboxNoticeDeletionRecord
	}
	return domain.PasuTaskNoticeDeletionRecord
}
