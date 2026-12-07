package marketplace_test

import (
	"context"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReportClientAnswersAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		bad        bool
	}{{"accepted", `{"message":"Under review"}`, 202, false}, {"limited", `{"status":429,"code":"rate_limited","detail":"Try again tomorrow."}`, 429, true}, {"bad response", `[]`, 200, true}, {"redirect", `{}`, 302, true}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := &marketplace.Client{Address: func(context.Context) string { return srv.URL }, HTTP: srv.Client()}
			answer, err := client.Report(context.Background(), "clock", "1.0.0", "Unexpected access.")
			if (err != nil) != tc.bad {
				t.Fatalf("answer=%v error=%v", answer, err)
			}
			if tc.name == "limited" && !strings.Contains(err.Error(), "Try again tomorrow.") {
				t.Fatal(err)
			}
		})
	}
	for _, tc := range []struct {
		body   string
		hidden bool
	}{
		{`{"status":"rescan_queued","hidden":true}`, true},
		{`{"status":"received_protected","hidden":false}`, false},
		{`{"status":"under_review"}`, true},
		{`{"status":"under_review","hidden":false}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(tc.body))
		}))
		client := &marketplace.Client{Address: func(context.Context) string { return srv.URL }, HTTP: srv.Client()}
		answer, err := client.Report(context.Background(), "clock", "1.0.0", "check")
		srv.Close()
		if err != nil || answer["hidden"] != tc.hidden {
			t.Fatalf("body=%s answer=%v err=%v", tc.body, answer, err)
		}
	}
	warning := marketplace.Warning(marketplace.KindMalware, "")
	if warning != "A security scan found malware in this module. The marketplace pulled it and banned its author. Disable it now." {
		t.Fatal(warning)
	}
}
