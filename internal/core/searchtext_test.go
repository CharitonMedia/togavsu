package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/files"
)

// TestRebuildSearchTextLogs checks the start-up step without a database: it runs the
// rebuild once, logs what it changed and the files it could not read, and says nothing
// when there was nothing to do or the core is stopping.
func TestRebuildSearchTextLogs(t *testing.T) {
	run := func(ctx context.Context, n files.SearchRebuild, err error) []string {
		var lines []string
		calls := 0
		rebuildSearchText(ctx, func(context.Context) (files.SearchRebuild, error) {
			calls++
			return n, err
		}, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
		if calls != 1 {
			t.Fatalf("rebuild ran %d times", calls)
		}
		return lines
	}
	ctx := context.Background()
	if got := run(ctx, files.SearchRebuild{}, nil); len(got) != 0 {
		t.Fatalf("nothing to do logged %q", got)
	}
	got := run(ctx, files.SearchRebuild{Written: 2, Removed: 1}, nil)
	if len(got) != 1 || !strings.Contains(got[0], "wrote 2, removed 1") {
		t.Fatalf("counts logged %q", got)
	}
	got = run(ctx, files.SearchRebuild{Written: 1}, errors.New("file f1: not found"))
	if len(got) != 2 || !strings.Contains(got[1], "file f1: not found") {
		t.Fatalf("failure logged %q", got)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if got := run(stopped, files.SearchRebuild{}, context.Canceled); len(got) != 0 {
		t.Fatalf("a stopping core logged %q", got)
	}
}
