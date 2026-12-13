package scanner

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestMKT07DatabaseUpdateDefaults(t *testing.T) {
	if DefaultSettings().RefreshInterval != 6*time.Hour {
		t.Fatal("database updates must default to every six hours")
	}
	dockerfile, err := os.ReadFile("../scanner.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "DatabaseMirror database.clamav.net") {
		t.Fatal("freshclam mirror differs from MKT-07")
	}
}
