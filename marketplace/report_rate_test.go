package marketplace

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMKT11ReportRequestAllowanceIsIndependent(t *testing.T) {
	for _, reportFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "auth first", true: "reports first"}[reportFirst], func(t *testing.T) {
			e := newEnv(t)
			cfg := e.m.config()
			cfg.IPRequestsPerMinute = 2
			cfg.ReportRequestsPerMinute = 3
			s, err := NewServer(e.m, cfg, opToken, func() time.Time { return e.now })
			if err != nil {
				t.Fatal(err)
			}
			reached := 0
			h := s.rateLimits(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++; w.WriteHeader(http.StatusNoContent) }))
			request := func(path string, want int) {
				t.Helper()
				r := httptest.NewRequest(http.MethodPost, path, nil)
				r.RemoteAddr = "192.0.2.1:1234"
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s: %d, want %d: %s", path, w.Code, want, w.Body.String())
				}
			}
			auth := func() {
				request("/v1/sessions", 204)
				request("/v1/authors", 204)
				request("/operator/login", 429)
			}
			reports := func() {
				request("/v1/reports", 204)
				request("/listings/example/report", 204)
				request("/v1/reports", 204)
				request("/listings/example/report", 429)
			}
			if reportFirst {
				reports()
				auth()
			} else {
				auth()
				reports()
			}
			if reached != 5 {
				t.Fatalf("allowed %d requests", reached)
			}
			e.now = e.now.Add(time.Minute)
			request("/v1/reports", 204)
			request("/v1/sessions", 204)
		})
	}
}

func TestMKT11ReportRequestSettingValidation(t *testing.T) {
	e := newEnv(t)
	cfg := e.m.config()
	for _, limit := range []int{0, -1} {
		cfg.ReportRequestsPerMinute = limit
		if err := validateConfig(cfg); err == nil {
			t.Fatalf("accepted report request limit %d", limit)
		}
	}
}
