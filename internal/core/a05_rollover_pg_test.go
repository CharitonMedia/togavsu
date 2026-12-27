package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestA05LiveTrustRollover(t *testing.T) {
	for _, first := range []string{"balances", "glance", "preview", "close", "status", "retry"} {
		t.Run(first, func(t *testing.T) {
			midnight := time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC)
			var clock atomic.Int64
			clock.Store(midnight.Add(-time.Minute).Unix())
			f := newFin(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() } })
			f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
			matter, client := f.matter("Maturing funds", "maturity@client.example", nil)
			id, err := domain.NewID()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			stamp := midnight.Add(-time.Minute).UnixMicro()
			if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
 VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',40000,'ach','Leftover receipt')`, id, stamp, f.adminID, f.account, client, matter); err != nil {
				t.Fatal(err)
			}
			if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
 VALUES ($1,$2,$3,$1,'','2026-06-16','')`, id, stamp, f.adminID); err != nil {
				t.Fatal(err)
			}
			if err := f.app.Trust.RebuildBalances(ctx); err != nil {
				t.Fatal(err)
			}
			copies := func(want int64) {
				t.Helper()
				var got int64
				if err := f.app.Pool.QueryRow("SELECT balance_cents FROM trust_balance_cache WHERE matter_id=$1", matter).Scan(&got); err != nil || got != want {
					t.Fatalf("SQL cache %d, want %d: %v", got, want, err)
				}
				var raw []byte
				if err := f.app.Pool.QueryRow("SELECT body FROM practice_records WHERE kind='trust'").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var stored domain.TrustBalance
				if err := json.Unmarshal(raw, &stored); err != nil || int64(stored.BalanceCents) != want {
					t.Fatalf("durable practice copy %s, want %d: %v", raw, want, err)
				}
				rows := f.app.Store.TrustBalances()
				if len(rows) != 1 || int64(rows[0].BalanceCents) != want {
					t.Fatalf("practice copy %v, want %d", rows, want)
				}
			}
			balances := func(want int64) {
				t.Helper()
				data := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter, nil))
				var got int64
				for _, r := range data {
					if r["matter_id"] == matter {
						got = int64(r["balance_cents"].(float64))
					}
				}
				if got != want {
					t.Fatalf("balances %v, want %d", data, want)
				}
			}
			glance := func(want int64) {
				t.Helper()
				v, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter))
				if err != nil || int64(v.Glance.TrustCents) != want {
					t.Fatalf("At a Glance %v, want %d: %v", v.Glance, want, err)
				}
			}
			preview := func(want bool) {
				t.Helper()
				p := f.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/close-preview", nil)
				if strings.Contains(p.body, "nonzero_trust") != want || want && !strings.Contains(p.body, "400.00") {
					t.Fatalf("close preview %s", p.body)
				}
			}
			balances(0)
			copies(0)
			glance(0)
			preview(false)
			clock.Store(midnight.Unix())
			switch first {
			case "balances":
				balances(40000)
			case "glance":
				glance(40000)
			case "preview":
				preview(true)
			case "close":
				r := f.atty.must(http.StatusOK, "POST", "/api/v1/matters/"+matter+"/close", map[string]any{"reason": "settled", "acknowledge": true})
				if !strings.Contains(r.body, "nonzero_trust") || !strings.Contains(r.body, "400.00") {
					t.Fatalf("close %s", r.body)
				}
			case "retry":
				// A real failure in practice_records must roll back the cache and
				// leave Memory unchanged. One connection catches nested pool reads.
				f.app.Pool.SetMaxOpenConns(1)
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if _, err := f.app.Pool.ExecContext(ctx, `ALTER TABLE practice_records ADD CONSTRAINT reject_trust CHECK (kind <> 'trust') NOT VALID`); err != nil {
					t.Fatal(err)
				}
				if _, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter)); err == nil || !strings.Contains(err.Error(), "reject_trust") {
					t.Fatalf("sink failure: %v", err)
				}
				copies(0)
				if _, err := f.app.Pool.ExecContext(ctx, "ALTER TABLE practice_records DROP CONSTRAINT reject_trust"); err != nil {
					t.Fatal(err)
				}
				if _, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter)); err != nil {
					t.Fatal(err)
				}
				f.app.Pool.SetMaxOpenConns(0)
			case "status":
				if _, err := f.app.Trust.FlatFeeStatus(ctx, domain.SystemPrincipal(), domain.ID(matter)); err != nil {
					t.Fatal(err)
				}
			}
			copies(40000)
			balances(40000)
			glance(40000)
			preview(true)
		})
	}
}
