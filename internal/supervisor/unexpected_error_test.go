package supervisor

import (
	"errors"
	"strings"
	"testing"
)

// An unexpected supervisor error says what failed and what to do, not "internal error".
func TestUnexpectedErrorMessageIsPlain(t *testing.T) {
	msg := publicMessage(errors.New("boom"))
	if msg == "internal error" || strings.Contains(msg, "boom") || !strings.Contains(msg, "supervisor's log") {
		t.Fatal(msg)
	}
}
