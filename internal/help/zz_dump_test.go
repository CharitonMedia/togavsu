package help

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// throwaway: what the help desk hands a model for each line of a file
func TestZZDump(t *testing.T) {
	in, out := os.Getenv("DUMP_IN"), os.Getenv("DUMP_OUT")
	if in == "" {
		t.Skip()
	}
	svc := newSvc(t, fakeSettings{})
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var all []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		role, q, ok := strings.Cut(line, "|")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		role, q = strings.TrimSpace(role), strings.TrimSpace(q)
		q, _, _ = strings.Cut(q, " | ")
		who := staff
		as := role
		if as == "other" {
			as = "staff"
		}
		who.Roles = []domain.Role{domain.Role(as)}
		b, err := svc.Brief(context.Background(), who, Question{Text: q, Offers: true})
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, p := range b.Passages {
			found = append(found, p.TopicID+"/"+p.Heading)
		}
		all = append(all, map[string]any{"role": role, "q": q, "prompt": b.Prompt, "found": found})
	}
	j, _ := json.Marshal(all)
	if err := os.WriteFile(out, j, 0o644); err != nil {
		t.Fatal(err)
	}
}
