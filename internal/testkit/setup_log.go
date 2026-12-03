package testkit

import (
	"bytes"
	"io"
	"regexp"
	"sync"
	"testing"
)

// setupLogs captures the same output an installer reads with docker compose logs.
var setupLogs sync.Map

type setupLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *setupLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// SetupLog is the setup log sink for this test's core starts, including restarts.
func SetupLog(t *testing.T) io.Writer {
	t.Helper()
	entry, loaded := setupLogs.LoadOrStore(t, &setupLog{})
	if !loaded {
		t.Cleanup(func() { setupLogs.Delete(t) })
	}
	return entry.(*setupLog)
}

var setupCodeLine = regexp.MustCompile(`(?m)^TOGAVSU SETUP CODE: ([2-9A-HJKMNP-Z]{4}-[2-9A-HJKMNP-Z]{4}-[2-9A-HJKMNP-Z]{4})$`)

// SetupCode reads the latest credential from captured core log lines, never HTTP.
func SetupCode(t *testing.T) string {
	t.Helper()
	l := SetupLog(t).(*setupLog)
	l.mu.Lock()
	defer l.mu.Unlock()
	matches := setupCodeLine.FindAllStringSubmatch(l.buf.String(), -1)
	if len(matches) == zero {
		t.Fatal("no setup code in the core log; supply testkit.SetupLog(t) as Config.SetupLog")
	}
	return matches[len(matches)-one][one]
}

// SetupLogText returns a safe snapshot for tests of code rotation and refusal logs.
func SetupLogText(t *testing.T) string {
	t.Helper()
	l := SetupLog(t).(*setupLog)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
