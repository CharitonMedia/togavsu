package core

import (
	"context"
	"net/url"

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
	// The client access window counts the firm's calendar days.
	now := a.firmTime(db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool)), a.now())
	return a.Store.NoticeMatterViews(ctx, p, lock, now, a.intSetting)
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

// pasuNoticesVisible uses current recipient/assignee and matter policy.
// Writes additionally order themselves against board switch changes.
func (a *App) pasuNoticesVisible(ctx context.Context, p domain.Principal, lockSource bool) func([]string) (map[string]bool, error) {
	if pasutasks.RequireStaff(p) != nil {
		return nil
	}
	tx := audit.Tx(ctx, a.Pool)
	ctx = db.SettingsReadInTx(ctx, a.Pool, tx)
	if !lockSource {
		on, err := pasu.Enabled(ctx, a.Settings, pasu.KanbanInbox)
		if err != nil || !on {
			return nil
		}
	}
	visible := a.PasuTasks.NoticeVisibility(ctx, p, lockSource)
	checkGate := lockSource
	enabled := true
	return func(links []string) (map[string]bool, error) {
		targetFor := make(map[string]pasutasks.NoticeTarget, len(links))
		targetSet := make(map[pasutasks.NoticeTarget]bool, len(links))
		targets := make([]pasutasks.NoticeTarget, 0, len(links))
		for _, link := range links {
			t, ok := pasuNoticeTarget(link)
			if !ok {
				continue
			}
			targetFor[link] = t
			if !targetSet[t] {
				targetSet[t] = true
				targets = append(targets, t)
			}
		}
		allowed, err := visible(targets)
		if err != nil {
			return nil, err
		}
		if checkGate && len(allowed) != 0 {
			// Wait for canonical sources first, then freeze the gate. A
			// disable that completed during that wait wins the race.
			if err := db.LockSettingRead(ctx, tx, string(pasu.KanbanInbox)); err != nil {
				return nil, err
			}
			enabled, err = pasu.Enabled(ctx, a.Settings, pasu.KanbanInbox)
			if err != nil {
				return nil, err
			}
			checkGate = false
		}
		out := map[string]bool{}
		if !enabled {
			return out, nil
		}
		for link, target := range targetFor {
			if allowed[target] {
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
