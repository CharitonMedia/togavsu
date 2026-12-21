package pasutasks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// NoticeTarget names either a canonical task assignment or an Inbox receipt.
// The two namespaces require different scopes and must not substitute for one another.
type NoticeTarget struct {
	ID      domain.ID
	Receipt bool
}

// NoticeVisibility returns a read-only batch checker for this viewer. Only rows
// currently assigned or addressed to them are candidates, even for an administrator.
func (s *Service) NoticeVisibility(ctx context.Context, p domain.Principal) func([]NoticeTarget) (map[NoticeTarget]bool, error) {
	canTask := authorize(p, taskRead) == nil
	canInbox := authorize(p, inboxRead) == nil
	matterAccess := map[domain.ID]bool{}
	return func(targets []NoticeTarget) (map[NoticeTarget]bool, error) {
		taskIDs, inboxIDs := []domain.ID{}, []domain.ID{}
		for _, t := range targets {
			switch {
			case t.Receipt && canInbox:
				inboxIDs = append(inboxIDs, t.ID)
			case !t.Receipt && canTask:
				taskIDs = append(taskIDs, t.ID)
			}
		}
		visible := map[NoticeTarget]bool{}
		if len(taskIDs) == 0 && len(inboxIDs) == 0 {
			return visible, nil
		}
		tasks, err := json.Marshal(taskIDs)
		if err != nil {
			return nil, err
		}
		inbox, err := json.Marshal(inboxIDs)
		if err != nil {
			return nil, err
		}
		type candidate struct {
			target NoticeTarget
			matter *domain.ID
		}
		rows, err := audit.QueryRows(ctx, s.q(ctx), func(row audit.RowScanner) (candidate, error) {
			var c candidate
			err := row.Scan(&c.target.ID, &c.target.Receipt, &c.matter)
			return c, err
		}, `SELECT t.id, false, t.matter_id FROM pasu_tasks t
			WHERE t.assignee_id = $1 AND t.id IN (SELECT jsonb_array_elements_text($2::jsonb))
			UNION ALL
			SELECT i.id, true, t.matter_id FROM pasu_inbox i JOIN pasu_tasks t ON t.id = i.task_id
			WHERE i.recipient_id = $1 AND i.id IN (SELECT jsonb_array_elements_text($3::jsonb))`,
			p.UserID, string(tasks), string(inbox))
		if err != nil {
			return nil, err
		}
		for _, c := range rows {
			if c.matter == nil {
				visible[c.target] = true
				continue
			}
			ok, cached := matterAccess[*c.matter]
			if !cached {
				err := s.allowMatter(ctx, p, c.matter)
				ok = err == nil
				if !ok {
					var problem *domain.APIError
					if !errors.As(err, &problem) || (problem.HTTPStatus() != http.StatusUnauthorized && problem.HTTPStatus() != http.StatusForbidden && problem.HTTPStatus() != http.StatusNotFound) {
						return nil, err
					}
				}
				matterAccess[*c.matter] = ok
			}
			if ok {
				visible[c.target] = true
			}
		}
		return visible, nil
	}
}
