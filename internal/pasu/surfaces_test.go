package pasu

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type readSetting func(context.Context, string) (string, error)

func (f readSetting) Get(ctx context.Context, key string) (string, error) {
	return f(ctx, key)
}

func TestSwitchFailsClosed(t *testing.T) {
	ctx := context.Background()
	reads := 0
	unread := readSetting(func(context.Context, string) (string, error) {
		reads++
		return "true", nil
	})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		reader  Reader
		surface Surface
	}{
		{"unrelated key", ctx, unread, "firm.name"},
		{"canceled", canceled, unread, Bots},
		{"missing reader", ctx, nil, Bots},
		{"corrupt value", ctx, readSetting(func(context.Context, string) (string, error) { return "1", nil }), Chat},
		{"store error", ctx, readSetting(func(context.Context, string) (string, error) { return "true", errors.New("offline") }), KanbanInbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if on, err := Enabled(tc.ctx, tc.reader, tc.surface); on || err == nil {
				t.Fatalf("Enabled = %v, %v; want false and an error", on, err)
			}
			if err := Require(tc.ctx, tc.reader, tc.surface); err == nil {
				t.Fatal("Require allowed an unavailable or invalid switch")
			}
		})
	}
	if reads != 0 {
		t.Fatalf("read settings %d times for a non-Pasu or canceled request", reads)
	}
}

func TestRequireReadsCurrentValue(t *testing.T) {
	raw := "true"
	reader := readSetting(func(_ context.Context, key string) (string, error) {
		if key != string(Chat) {
			t.Fatalf("read %q, want %q", key, Chat)
		}
		return raw, nil
	})
	ctx := context.Background()
	if err := Require(ctx, reader, Chat); err != nil {
		t.Fatal(err)
	}
	raw = "false"
	var apiErr *domain.APIError
	if err := Require(ctx, reader, Chat); !errors.As(err, &apiErr) || apiErr.Code != domain.CodeForbidden {
		t.Fatalf("denial after disable = %v, want forbidden", err)
	}
}
