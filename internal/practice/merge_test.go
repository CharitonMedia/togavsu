package practice

import (
	"errors"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestMergeResultWaitsForRelink(t *testing.T) {
	pending := true
	rows := []Relinked{{ModuleID: "synthetic", Rows: 1, Pending: func() bool { return pending }}}
	out, err := mergeResult(tid(1), tid(2), rows)
	var apiErr *domain.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != domain.CodeMergePending ||
		apiErr.HTTPStatus() != http.StatusServiceUnavailable || out.ArchivedID != tid(1) || out.SurvivorID != tid(2) {
		t.Fatalf("unsettled merge returned %+v, %v", out, err)
	}
	pending = false
	out, err = mergeResult(tid(1), tid(2), rows)
	if err != nil || out.ArchivedID != tid(1) || out.SurvivorID != tid(2) || len(out.Relinked) != 1 {
		t.Fatalf("settled merge returned %+v, %v", out, err)
	}
}
