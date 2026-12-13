package doctender

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestSecondaryFastModel: ai.secondary_fast_model is the secondary's fast tier. A
// fast-tier call on the primary falls back to it, and it checks when the secondary has
// no strong model.
func TestSecondaryFastModel(t *testing.T) {
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.anthropic_api_key", "k")
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "anthropic")
	set("ai.primary_strong_model", "claude-strong")
	set("ai.primary_fast_model", "claude-fast")
	set("ai.secondary_provider", "openai")
	set("ai.secondary_fast_model", "gpt-fast")
	r := &Router{Settings: reg}

	// No secondary strong model: the secondary's fast model checks.
	if got, err := r.Route(ctx, TaskOCR, true); err != nil || got != (Route{"openai", "gpt-fast"}) {
		t.Fatalf("check route = %v %v", got, err)
	}
	// It's also the only secondary model, so a strong call falls back to it.
	if fb, ok := r.fallbackRoute(ctx, TaskOCR, Route{"anthropic", "claude-strong"}); !ok || fb != (Route{"openai", "gpt-fast"}) {
		t.Fatalf("strong fallback = %v %v", fb, ok)
	}
	set("ai.secondary_strong_model", "gpt-strong")
	if got, _ := r.Route(ctx, TaskOCR, true); got != (Route{"openai", "gpt-strong"}) {
		t.Fatalf("check route with a strong model = %v", got)
	}
	// Same tier: strong falls back to strong, fast to fast.
	if fb, ok := r.fallbackRoute(ctx, TaskOCR, Route{"anthropic", "claude-strong"}); !ok || fb != (Route{"openai", "gpt-strong"}) {
		t.Fatalf("strong fallback = %v %v", fb, ok)
	}
	if fb, ok := r.fallbackRoute(ctx, TaskOCR, Route{"anthropic", "claude-fast"}); !ok || fb != (Route{"openai", "gpt-fast"}) {
		t.Fatalf("fast fallback = %v %v", fb, ok)
	}
}
