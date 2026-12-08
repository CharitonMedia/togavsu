package core

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestConsultFeeUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored map[string]string
		wantOn string
	}{
		{"no saved fees", nil, "false"},
		{"standard saved", map[string]string{"lawpay.consult_fee_cents": "21300"}, "true"},
		{"emergency saved", map[string]string{"lawpay.emergency_fee_cents": "63700"}, "true"},
		{"both saved", map[string]string{"lawpay.consult_fee_cents": "21300", "lawpay.emergency_fee_cents": "63700"}, "true"},
		{"explicitly off", map[string]string{"lawpay.consult_fee_cents": "21300", "lawpay.consult_fee_enabled": "false"}, "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dsn := testDSN(t)
			pool, err := db.OpenPostgres(dsn, "core")
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			all, err := migrations()
			if err != nil {
				t.Fatal(err)
			}
			var prior []db.Migration
			for _, m := range all {
				if m.Version < 2100 {
					prior = append(prior, m)
				}
			}
			if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: prior}); err != nil {
				t.Fatal(err)
			}
			store := db.SettingsStore{DB: pool, Dialect: "postgres"}
			for key, value := range tc.stored {
				if err := store.Put(ctx, key, value, time.Now(), domain.SystemUserID); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := MigrateCount(ctx, dsn); err != nil || n != 1 {
				t.Fatalf("upgrade applied=%d: %v", n, err)
			}
			aud, err := audit.New(audit.NewMemory(), nil)
			if err != nil {
				t.Fatal(err)
			}
			reg, err := settings.New(store, aud)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"lawpay.consult_fee_enabled": tc.wantOn, "lawpay.consult_fee_cents": "", "lawpay.emergency_fee_cents": ""}
			for key, value := range tc.stored {
				want[key] = value
			}
			for key, value := range want {
				if got, err := reg.Get(ctx, key); err != nil || got != value {
					t.Fatalf("%s = %q, %v; want %q", key, got, err, value)
				}
			}
			if tc.wantOn == "true" {
				var id string
				if err := pool.QueryRow(`SELECT id FROM settings WHERE key = 'lawpay.consult_fee_enabled'`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				if _, err := domain.ParseID(id); err != nil {
					t.Fatalf("switch id = %q: %v", id, err)
				}
			}
			if tc.stored == nil {
				var count int
				if err := pool.QueryRow(`SELECT count(*) FROM settings WHERE key LIKE 'lawpay.%'`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("fresh fee settings: %d, %v", count, err)
				}
			}
			// A later admin choice survives another migration check.
			if err := store.Put(ctx, "lawpay.consult_fee_enabled", "false", time.Now(), domain.SystemUserID); err != nil {
				t.Fatal(err)
			}
			if n, err := MigrateCount(ctx, dsn); err != nil || n != 0 {
				t.Fatalf("repeat applied=%d: %v", n, err)
			}
			if got, _, err := store.Get(ctx, "lawpay.consult_fee_enabled"); err != nil || got != "false" {
				t.Fatalf("admin choice = %q, %v", got, err)
			}
		})
	}
}
