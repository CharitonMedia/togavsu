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

// pasuNoticesVisible checks the surface once for this notification read. The batch
// checker still uses the current recipient/assignee and matter policy for its rows.
func (a *App) pasuNoticesVisible(ctx context.Context, p domain.Principal, lockSource bool) func([]string) (map[string]bool, error) {
	if pasutasks.RequireStaff(p) != nil {
		return nil
	}
	ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
	on, err := pasu.Enabled(ctx, a.Settings, pasu.KanbanInbox)
	if err != nil || !on {
		return nil
	}
	visible := a.PasuTasks.NoticeVisibility(ctx, p, lockSource)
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
		out := map[string]bool{}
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
