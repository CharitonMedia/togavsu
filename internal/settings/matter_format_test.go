package settings_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestMatterNumberFormatCheckedOnSave: a format that can't number a matter is refused
// when saved, with the matter numbering parser's own message.
func TestMatterNumberFormatCheckedOnSave(t *testing.T) {
	reg, err := settings.New(settings.NewMemory(), &recordAudit{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}}
	for _, bad := range []string{"NNNN", "YYYY-", "", "CASE-2026-0001"} {
		_, err := reg.Set(ctx, "firm.matter_number_format", bad, admin)
		if !errors.Is(err, settings.ErrInvalid) || !strings.Contains(err.Error(), "YYYY") {
			t.Errorf("%q saved: %v", bad, err)
		}
	}
	for _, good := range []string{"YYYY-NNNN", "M-NNNN/YYYY"} {
		if _, err := reg.Set(ctx, "firm.matter_number_format", good, admin); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	_, err = reg.Set(ctx, "firm.matter_number_format", "NNNN", admin)
	if msg := settings.UIError("firm.matter_number_format", err); !strings.Contains(msg, "such as YYYY-NNNN") {
		t.Fatalf("UI message = %q", msg)
	}
}
