package modules

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"
)

func TestPublicWorkflowRequiresCoreSignedStep(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := &Service{d: Deps{Key: []byte("synthetic-core-key"), Now: func() time.Time { return now }}}
	token, err := IssueStepToken(s.PublicStepKey(), "intake", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := s.PublicWorkflow(token, "intake")
	if err != nil || workflow == "" {
		t.Fatalf("verified workflow: %q %v", workflow, err)
	}
	if again, err := s.PublicWorkflow(token, "intake"); err != nil || again != workflow {
		t.Fatal("same credential lost its workflow")
	}
	other, err := IssueStepToken(s.PublicStepKey(), "intake", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	if another, err := s.PublicWorkflow(other, "intake"); err != nil || another == workflow {
		t.Fatal("independent steps share a workflow")
	}
	forged, err := IssueStepToken([]byte("synthetic-module-webhook-secret"), "intake", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	// Even a correctly signed legacy credential without a nonce cannot prove a workflow.
	raw, err := json.Marshal(StepToken{ModuleID: "intake", ExpiresAt: now.Add(time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.PublicStepKey())
	mac.Write([]byte(payload))
	noWorkflow := payload + "." + hex.EncodeToString(mac.Sum(nil))
	for _, tc := range []struct{ name, token, module string }{
		{"wrong module", token, "another-intake"},
		{"module signed", forged, "intake"},
		{"tampered", "x" + token, "intake"},
		{"missing workflow", noWorkflow, "intake"},
		{"empty", "", "intake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := s.PublicWorkflow(tc.token, tc.module); err == nil || got != "" {
				t.Fatalf("unverified workflow accepted: %q %v", got, err)
			}
		})
	}
	now = now.Add(2 * time.Minute)
	if got, err := s.PublicWorkflow(token, "intake"); err == nil || got != "" {
		t.Fatalf("expired workflow accepted: %q %v", got, err)
	}
}
