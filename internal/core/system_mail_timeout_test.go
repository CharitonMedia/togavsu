package core

import (
	"testing"
	"time"
)

func TestSystemMailerClientHasTimeout(t *testing.T) {
	m := &systemMailer{}
	c := m.client()
	if c == nil || c.Timeout <= 0 {
		t.Fatalf("default client timeout = %v, want > 0", c.Timeout)
	}
	if c.Timeout > 10*time.Minute {
		t.Fatalf("default client timeout %v is unbounded for practical purposes", c.Timeout)
	}
}
