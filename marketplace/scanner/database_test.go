package scanner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDatabaseMetadataRequiresAuthentication(t *testing.T) {
	s := fixture(t, "clean")
	for _, tc := range []struct {
		method, token string
		status        int
	}{
		{"GET", "", http.StatusUnauthorized},
		{"POST", "Bearer " + s.token, http.StatusMethodNotAllowed},
		{"GET", "Bearer " + s.token, http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, "/v1/database", nil)
		req.Header.Set("Authorization", tc.token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("database status %d, want %d: %s", w.Code, tc.status, w.Body)
		}
		if w.Code == http.StatusOK {
			var engine Engine
			if err := json.Unmarshal(w.Body.Bytes(), &engine); err != nil || engine.ClamAVDB != "27800/Dec 6 2026" {
				t.Fatalf("database metadata %+v %v", engine, err)
			}
		}
	}
	assertCleanup(t, s)
}
