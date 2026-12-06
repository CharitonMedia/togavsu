package marketplace_test

import (
	"encoding/json"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPGMalwareAlertDelivery(t *testing.T) {
	w := newWorld(t)
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "1.0.0"}}
	srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/alerts":
			json.NewEncoder(out).Encode(map[string]any{"data": []marketplace.Alert{{ID: "malware-1", ModuleID: "matter-clock", Kind: marketplace.KindMalware, CreatedAt: w.now}}})
		default:
			http.NotFound(out, r)
		}
	}))
	defer srv.Close()
	w.set.m["modules.marketplace_address"] = srv.URL
	for i := 0; i < 2; i++ {
		res, err := w.svc.Check(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(res.New) != 1 || res.New[0].Kind != marketplace.KindMalware) {
			t.Fatalf("alerts: %+v", res)
		}
	}
	if n := w.count(`SELECT COUNT(*) FROM module_alerts WHERE kind='malware'`); n != 1 {
		t.Fatalf("malware alerts: %d", n)
	}
	if n := w.count(`SELECT COUNT(*) FROM notifications WHERE kind='module_alert'`); n != 2 {
		t.Fatalf("notifications: %d", n)
	}
	if n := w.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_alert'`); n != 1 {
		t.Fatalf("mail: %d", n)
	}
	var body string
	if err := w.db.QueryRowContext(w.ctx, `SELECT body FROM mail_outbox WHERE kind='module_alert'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, marketplace.Warning(marketplace.KindMalware, "")) || !strings.Contains(body, "Nothing has been switched off. You decide") {
		t.Fatalf("mail body: %s", body)
	}
}
