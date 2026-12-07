package modules_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

func TestPGModuleReportRoute(t *testing.T) {
	e := newEnv(t)
	signed := e.build(nil)
	var pkg marketplace.SignedPackage
	if err := json.Unmarshal(signed, &pkg); err != nil {
		t.Fatal(err)
	}
	reports := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/listings/matter-clock":
			json.NewEncoder(w).Encode(marketplace.Listing{ID: "matter-clock", ModuleID: "matter-clock", Name: "Matter Clock", Version: "1.0.0"})
		case "/v1/listings/matter-clock/versions/1.0.0/package":
			json.NewEncoder(w).Encode(pkg)
		case "/v1/signing-keys":
			json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		case "/v1/reports":
			if r.Method != "POST" {
				t.Error("report was not POST")
			}
			reports++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["module_id"] != "matter-clock" || body["version"] != "1.0.0" || body["reason"] != "Unexpected mail access." || body["source"] != "firm" {
				t.Errorf("report body: %v", body)
			}
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"id":"report-1","hidden":true,"message":"Thanks. This listing is under review."}`))
		default:
			t.Errorf("unexpected marketplace request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	if _, err := e.app.Settings.Set(e.ctx, "modules.marketplace_address", remote.URL, e.admin); err != nil {
		t.Fatal(err)
	}
	r := e.do("POST", "/api/v1/modules", map[string]string{"source": "marketplace", "listing_id": "matter-clock", "version": "1.0.0"}, e.as("admin")...)
	if r.code != 202 {
		t.Fatal(r.body)
	}
	e.approveAll("matter-clock")
	for _, tc := range []struct {
		user, reason string
		status       int
	}{{"staff", "Unexpected mail access.", 403}, {"admin", "", 400}, {"admin", strings.Repeat("a", 501), 400}} {
		r := e.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": tc.reason}, e.as(tc.user)...)
		if r.code != tc.status {
			t.Fatalf("%+v: %d %s", tc, r.code, r.body)
		}
	}
	if reports != 0 {
		t.Fatal("invalid report reached the marketplace")
	}
	r = e.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."}, e.as("admin")...)
	if r.code != 200 || r.json["id"] != "report-1" || r.json["hidden"] != true || reports != 1 {
		t.Fatalf("report: %d %s calls=%d", r.code, r.body, reports)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='report' AND reason='Unexpected mail access.'`); n != 1 {
		t.Fatalf("report audits: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.events WHERE action='module.reported'`); n != 1 {
		t.Fatalf("report events: %d", n)
	}
}

func TestPGLocalModuleCannotBeReported(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	r := e.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."}, e.as("admin")...)
	if r.code != http.StatusConflict {
		t.Fatalf("local report: %d %s", r.code, r.body)
	}
}
