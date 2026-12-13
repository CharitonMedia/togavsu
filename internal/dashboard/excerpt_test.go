package dashboard

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A copy that can't be read shows no excerpt and doesn't fail the search; the
// failure is logged once per search, not once per hit.
func TestQuietExcerptsDropErrorsAndLogOnce(t *testing.T) {
	var buf bytes.Buffer
	prior := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prior) })
	read := func(_ context.Context, _ domain.Principal, id domain.ID, _ string) (string, error) {
		if id == "good" {
			return "the zephyr doctrine", nil
		}
		return "", errors.New("integrity check failed")
	}
	ex := quietExcerpts(read)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if got := ex(ctx, attyP, "bad", "zephyr"); got != "" {
			t.Fatalf("bad copy excerpt = %q", got)
		}
	}
	if got := ex(ctx, attyP, "good", "zephyr"); got != "the zephyr doctrine" {
		t.Fatalf("good copy excerpt = %q", got)
	}
	if n := strings.Count(buf.String(), "search excerpt"); n != 1 {
		t.Fatalf("logged %d times: %q", n, buf.String())
	}
}
