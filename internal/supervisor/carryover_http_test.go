package supervisor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCarryoverHTTP(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	ops := &Operations{Gate: c.Gate, Carryover: c}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	base := "/v1/carryovers/" + carryTestSet

	res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers", "")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	var list struct {
		Carryovers []map[string]any `json:"carryovers"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Carryovers) != 1 {
		t.Fatalf("%s %v", body, err)
	}
	for _, field := range []string{"id", "restore_id", "backup_id", "safety_backup_id", "created_at", "counts", "history"} {
		if _, ok := list.Carryovers[0][field]; !ok {
			t.Fatalf("list lacks %s: %s", field, body)
		}
	}

	res, body = authJSON(t, srv.URL, http.MethodGet, base, "")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	var detail struct {
		ID     string `json:"id"`
		Counts struct {
			Pending  int `json:"pending"`
			LeftOut  int `json:"left_out"`
			Conflict int `json:"conflict"`
		} `json:"counts"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &detail); err != nil || detail.ID != carryTestSet || len(detail.Items) != 11 || detail.Counts.Pending != 4 {
		t.Fatalf("%s %v", body, err)
	}
	for _, field := range []string{"key", "table", "record_id", "op", "status", "history_count"} {
		if _, ok := detail.Items[0][field]; !ok {
			t.Fatalf("item lacks %s: %v", field, detail.Items[0])
		}
	}
	if strings.Contains(string(body), `"saved"`) || strings.Contains(string(body), `"restored"`) || strings.Contains(string(body), "edited") {
		t.Fatalf("detail carries row values: %s", body)
	}

	res, body = authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers/carry-20261211T010203Z-00000000000000ff", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers/..%2f..%2fetc", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %s", res.StatusCode, body)
	}

	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["notable","pending"],"by":"u1"}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"items":["notable"]`) || !strings.Contains(string(body), "carryover_not_ready") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["pending"],"bogus":1}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, "/v1/carryovers/carry-20261211T010203Z-00000000000000ff/bring-back", `{"all":true}`)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %s", res.StatusCode, body)
	}

	release, ok := c.Gate.Try()
	if !ok {
		t.Fatal("gate")
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["pending"],"by":"u1"}`)
	release()
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "operation_in_progress") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}

	// An older core still sends the matters and wall versions it checked; they are
	// accepted and not read, so stale values refuse nothing.
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["pending"],"by":"u1","expect":{"pending":"m9"},"expect_walls":{"m9":"stale"}}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	var job CarryJob
	if err := json.Unmarshal(body, &job); err != nil || job.Status != "running" || job.SetID != carryTestSet {
		t.Fatalf("%s %v", body, err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	res, body = authJSON(t, srv.URL, http.MethodGet, base+"/jobs/"+job.ID, "")
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"status":"completed"`) || !strings.Contains(string(body), `"carryover_id":"`+carryTestSet+`"`) {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodGet, base+"/jobs/job-20261211T000000Z-0000000000000009", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %s", res.StatusCode, body)
	}

	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/leave-out", `{"items":["same"],"by":"u2"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if err := json.Unmarshal(body, &detail); err != nil || detail.Counts.LeftOut != 2 {
		t.Fatalf("%s %v", body, err)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/leave-out", `{"items":["pending"],"expect":{},"expect_walls":{}}`)
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("left out an applied item: %d %s", res.StatusCode, body)
	}

	res, body = authJSON(t, srv.URL, http.MethodDelete, base, "")
	if res.StatusCode != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, _ = authJSON(t, srv.URL, http.MethodDelete, base, `{"expect":{},"expect_walls":{}}`)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("second delete %d", res.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/carryovers", nil)
	unauth, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", unauth.StatusCode)
	}
}

func TestCarryoverHTTPOpenRestoreBlocksBringBack(t *testing.T) {
	c, _, _, order := testCarryover(t)
	journal := OpenJournal(t.TempDir() + "/j.jsonl")
	if err := journal.Put(journalRecord{Record: RestoreRecord{ID: "restore-20261211T000000Z-0000000000000001", Status: "running", Started: time.Now()}, Phase: phaseApplied}); err != nil {
		t.Fatal(err)
	}
	ops := &Operations{Gate: c.Gate, Carryover: c, Journal: journal}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	res, body := authJSON(t, srv.URL, http.MethodPost, "/v1/carryovers/"+carryTestSet+"/bring-back", `{"all":true}`)
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "recovery_required") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if len(*order) != 0 {
		t.Fatalf("%v", *order)
	}
}

func TestCarryoverHTTPUnconfigured(t *testing.T) {
	srv := httptest.NewServer(NewMux("local-token", &Operations{Gate: &Gate{}}, nil))
	defer srv.Close()
	res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers", "")
	if res.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"carryovers":[]}` {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, _ = authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers/"+carryTestSet, "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d", res.StatusCode)
	}
}
