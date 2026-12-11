package modulekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// CU3-04: the kit's lookup path keeps the plus, and the core's answer decodes into the
// kit's types, has_hidden_matters included.
func TestPhoneLookupPathAndShapeCU304(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("e164")
		_, _ = w.Write([]byte(`{"data":[{"contact_id":"c1","name":"Avery Sample","phone_id":"p1","matters":[{"id":"m1","number":"2026-0001","name":"Sample v. Placeholder","status":"open"}],"has_hidden_matters":true}]}`))
	}))
	defer srv.Close()
	res, err := srv.Client().Get(srv.URL + PhoneLookupPath("+15555550100"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got != "+15555550100" {
		t.Fatalf("core read e164 %q", got)
	}
	var body struct {
		Data []PhoneLookupContact `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 1 || body.Data[0].Name != "Avery Sample" || len(body.Data[0].Matters) != 1 ||
		body.Data[0].Matters[0].Number != "2026-0001" || body.Data[0].Matters[0].Name != "Sample v. Placeholder" || !body.Data[0].HasHiddenMatters {
		t.Fatalf("decoded %+v", body.Data)
	}
}
