package pasutasks

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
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
func (s *Service) NoticeVisibility(ctx context.Context, p domain.Principal, lockSource bool) func([]NoticeTarget) (map[NoticeTarget]bool, error) {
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
		rows, err := s.noticeCandidates(ctx, p.UserID, taskIDs, false, lockSource)
		if err != nil {
			return nil, err
		}
		receipts, err := s.noticeCandidates(ctx, p.UserID, inboxIDs, true, lockSource)
		if err != nil {
			return nil, err
		}
		visible := map[NoticeTarget]bool{}
		rows = append(rows, receipts...)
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

type noticeCandidate struct {
	target NoticeTarget
	matter *domain.ID
}

// noticeCandidates uses bounded, parameterized queries and keeps task assignees
// separate from receipt recipients. There is no owner or admin fallback.
func (s *Service) noticeCandidates(ctx context.Context, user domain.ID, ids []domain.ID, receipt, lockSource bool) ([]noticeCandidate, error) {
	query := `SELECT t.id, t.matter_id FROM pasu_tasks t WHERE t.assignee_id = ? AND t.id IN (`
	if receipt {
		query = `SELECT i.id, t.matter_id FROM pasu_inbox i JOIN pasu_tasks t ON t.id = i.task_id
			WHERE i.recipient_id = ? AND i.id IN (`
	}
	tail := ")"
	if lockSource {
		if audit.Tx(ctx, s.Pool) == nil {
			return nil, errors.New("pasu: notice source locking requires the mutation transaction")
		}
		// Assignment and handoff writes lock the canonical task first. A
		// share lock makes their changes and notice mutation mutually ordered.
		// A receipt's recorded task and recipient cannot change on acceptance.
		tail += ` FOR SHARE OF t`
	}
	var out []noticeCandidate
	for group := range slices.Chunk(ids, domain.APIMaxPageSize) {
		bindings := make([]any, 0, 1+len(group))
		bindings = append(bindings, user)
		for _, id := range group {
			bindings = append(bindings, id)
		}
		keys := strings.TrimSuffix(strings.Repeat("?,", len(group)), ",")
		rows, err := audit.QueryRows(ctx, s.q(ctx), func(row audit.RowScanner) (noticeCandidate, error) {
			var c noticeCandidate
			c.target.Receipt = receipt
			err := row.Scan(&c.target.ID, &c.matter)
			return c, err
		}, db.Rebind(query+keys+tail, "postgres"), bindings...)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}
