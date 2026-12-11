package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The carried-object routes open only with the supervisor token, and a put must name
// the object its path names. Both are refused before the files service is asked.
func TestCarryObjectsRoutesNeedTheSupervisor(t *testing.T) {
	b := &backups{secret: "supervisor-token"}
	m := http.NewServeMux()
	m.HandleFunc("POST "+carryObjectsPath+"/check", b.checkCarryObjects)
	m.HandleFunc("PUT "+carryObjectsPath+"/{object_id}", b.putCarryObject)
	send := func(method, path, token, header, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if header != "" {
			r.Header.Set(carryObjectHeader, header)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		name, method, path, token, header, body, code string
	}{
		{"check without token", http.MethodPost, carryObjectsPath + "/check", "", "", `{"objects":[]}`, "unauthenticated"},
		{"check with another token", http.MethodPost, carryObjectsPath + "/check", "staff-session", "", `{"objects":[]}`, "unauthenticated"},
		{"put without token", http.MethodPut, carryObjectsPath + "/v9", "", `{"object_id":"v9"}`, "bytes", "unauthenticated"},
		{"check of something else", http.MethodPost, carryObjectsPath + "/check", "supervisor-token", "", `[`, "validation"},
		{"put naming another object", http.MethodPut, carryObjectsPath + "/v9", "supervisor-token", `{"object_id":"v8"}`, "bytes", "validation"},
		{"put naming no object", http.MethodPut, carryObjectsPath + "/v9", "supervisor-token", "", "bytes", "validation"},
	} {
		w := send(tc.method, tc.path, tc.token, tc.header, tc.body)
		if w.Code < http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
	}
}
