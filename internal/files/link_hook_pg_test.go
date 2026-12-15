package files

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGLinkHookJoinsTheLinkTransaction(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(e.staff, NewFile{Name: "notice.txt", MatterID: e.open}, "notice")
	b := e.create(e.staff, NewFile{Name: "order.txt", MatterID: e.open}, "order")
	e.svc.SetOnLink(func(ctx context.Context, from, to domain.ID, _ string) error {
		var n int
		err := audit.Conn(ctx, e.pool).QueryRowContext(ctx, `SELECT COUNT(*) FROM file_links WHERE from_file_id = $1 AND to_file_id = $2`, string(from), string(to)).Scan(&n)
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("the link row was not in the link transaction")
		}
		return errors.New("stop before commit")
	})
	if _, err := e.svc.Link(ctx, e.staff, a.ID, b.ID, "attachment"); err == nil {
		t.Fatal("a failed reconciliation still saved the link")
	}
	var left int
	if err := e.pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_links WHERE from_file_id = $1`, string(a.ID)).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("the link committed without its reconciliation: %d", left)
	}
}
