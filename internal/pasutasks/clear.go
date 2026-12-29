package pasutasks

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Clearing takes a finished task off the boards, for everyone, because the boards show
// one shared record. The task keeps its state, version and history. Every move to
// another state puts it back on the boards.

// Clear takes finished tasks off the boards: the one named by id, or, with no id, all
// that f selects and that nobody has changed since seen, so a task that was finished
// after the page was drawn isn't cleared unread. It returns how many it cleared and the
// mark that PutBack takes to undo exactly this.
func (s *Service) Clear(ctx context.Context, p domain.Principal, f TaskQuery, id domain.ID, seen int64) (int, int64, error) {
	if err := authorize(p, taskRead, taskWrite); err != nil {
		return 0, 0, err
	}
	if id != "" {
		t, err := s.accessibleTask(ctx, p, id, taskRead, taskWrite)
		if err != nil {
			return 0, 0, err
		}
		if t.State == "open" {
			return 0, 0, domain.Conflict("This task isn't finished any more, so it stays on the board.")
		}
	}
	on := false
	f.Cleared = &on
	args, err := s.taskArgs(ctx, p, f)
	if err != nil {
		return 0, 0, err
	}
	mark := s.Now().UnixMicro()
	n, err := s.sweep(ctx, p, "false", "true", `UPDATE pasu_tasks SET cleared_at=$12::bigint WHERE `+taskWhere+`
		AND state IN ('done','waived') AND ($13='' OR id=$13) AND ($13<>'' OR updated_at<=$14::bigint) RETURNING id`,
		append(args, mark, id, seen)...)
	return n, mark, err
}

// PutBack returns cleared tasks to the boards: the one named by id, or all that one
// Clear took off under mark.
func (s *Service) PutBack(ctx context.Context, p domain.Principal, id domain.ID, mark int64) (int, error) {
	if err := authorize(p, taskRead, taskWrite); err != nil {
		return 0, err
	}
	if id != "" {
		if _, err := s.accessibleTask(ctx, p, id, taskRead, taskWrite); err != nil {
			return 0, err
		}
	}
	return s.sweep(ctx, p, "true", "false", `UPDATE pasu_tasks SET cleared_at=NULL
		WHERE cleared_at IS NOT NULL AND (($1<>'' AND id=$1) OR ($1='' AND cleared_at=$2::bigint)) RETURNING id`, id, mark)
}

func (s *Service) sweep(ctx context.Context, p domain.Principal, before, after, query string, args ...any) (int, error) {
	var ids []domain.ID
	err := audit.WithTx(ctx, s.Pool, func(ctx context.Context) (err error) {
		if ids, err = audit.QueryRows(ctx, s.q(ctx), scanID, query, args...); err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.record(ctx, p, "pasu_task", id, "cleared", before, after); err != nil {
				return err
			}
		}
		return nil
	})
	return len(ids), err
}

func scanID(r audit.RowScanner) (domain.ID, error) {
	var id domain.ID
	err := r.Scan(&id)
	return id, err
}

// FinishedCount is how many finished tasks of one state are on the boards and how many
// were cleared off them.
type FinishedCount struct{ Shown, Cleared int }

// CountFinished counts the finished tasks that f selects, by state.
func (s *Service) CountFinished(ctx context.Context, p domain.Principal, f TaskQuery) (map[string]FinishedCount, error) {
	f.Cursor, f.Cleared = "", nil
	args, err := s.taskArgs(ctx, p, f)
	if err != nil {
		return nil, err
	}
	out := map[string]FinishedCount{}
	_, err = audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (string, error) {
		var state string
		var n FinishedCount
		err := r.Scan(&state, &n.Shown, &n.Cleared)
		out[state] = n
		return state, err
	}, `SELECT state,count(*) FILTER (WHERE cleared_at IS NULL),count(cleared_at) FROM pasu_tasks
		WHERE `+taskWhere+` AND state IN ('done','waived') GROUP BY state`, args...)
	return out, err
}
