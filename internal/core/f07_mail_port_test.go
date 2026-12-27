package core

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestF07SMTPPortRangeReportsUnconfigured(t *testing.T) {
	ctx := context.Background()
	mem := settings.NewMemory()
	for k, v := range map[string]string{"mail.smtp_host": "127.0.0.1", "mail.smtp_from": "firm@example.test"} {
		if err := mem.Put(ctx, k, v, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := settings.New(mem, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	mailer := &systemMailer{Settings: reg}

	for _, port := range []string{"0", "-1", "65536"} {
		if err := mem.Put(ctx, "mail.smtp_port", port, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
		if err := mailer.Configured(ctx); err == nil {
			t.Fatalf("port %s reported mail ready", port)
		}
	}
	for _, port := range []string{"1", "25", "587", "65535"} {
		if err := mem.Put(ctx, "mail.smtp_port", port, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
		if err := mailer.Configured(ctx); err != nil {
			t.Fatalf("port %s reported unconfigured: %v", port, err)
		}
	}
}
