package modules

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5"
)

// Postgres refuses a prepared transaction name longer than this many bytes.
const maxGIDBytes = 200

func TestGIDRoundTrip(t *testing.T) {
	long := strings.Repeat("m", 63)
	table := strings.Repeat("t", 63)
	for _, g := range []gidParts{
		{Kind: kindMig, Nonce: "0123abcd", Side: sideModule, Tag: "1000", Module: "matter-clock"},
		{Kind: kindMig, Nonce: "0123abcd", Side: sideCore, Tag: "1000", Module: "matter-clock"},
		{Kind: kindRelink, Nonce: strings.Repeat("f", 24), Side: sideModule, Tag: table, Module: long},
		{Kind: kindRelink, Nonce: "aa", Side: sideModule, Tag: "matters", Module: "a_b-c"},
	} {
		s := g.String()
		if len(s) > maxGIDBytes {
			t.Fatalf("gid %q is %d bytes", s, len(s))
		}
		got, ok := parseGID(s)
		if !ok || got != g {
			t.Fatalf("parseGID(%q) = %+v %v, want %+v", s, got, ok, g)
		}
	}
}

func TestParseGIDRefusesOtherNames(t *testing.T) {
	for _, s := range []string{
		"",
		"togavsu-2pc",
		"other.mig.n.core.1.m",
		"togavsu-2pc.drop.n.core.1.m",
		"togavsu-2pc.mig.n.both.1.m",
		"togavsu-2pc.mig..core.1.m",
		"togavsu-2pc.mig.n.core.1.",
		"togavsu-2pc.mig.n.core.1",
	} {
		if g, ok := parseGID(s); ok {
			t.Fatalf("parseGID(%q) accepted %+v", s, g)
		}
	}
}

func TestNewNonceDiffers(t *testing.T) {
	a, err := newNonce()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newNonce()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || strings.Contains(a, ".") || len(a) != limits().NonceBytes*two {
		t.Fatalf("nonces %q and %q", a, b)
	}
}

func TestModuleConfigSignsInAsModule(t *testing.T) {
	base, err := pgx.ParseConfig("postgres://core:core-secret@db.example:5433/firm?sslmode=disable&search_path=core&application_name=togavsu")
	if err != nil {
		t.Fatal(err)
	}
	cfg := moduleConfig(base, "mod_clock_ab12", "module-secret")
	if cfg.User != "mod_clock_ab12" || cfg.Password != "module-secret" {
		t.Fatalf("signed in as %q with %q", cfg.User, cfg.Password)
	}
	if cfg.Host != base.Host || cfg.Port != base.Port || cfg.Database != base.Database {
		t.Fatalf("module session reaches %s:%d/%s, core %s:%d/%s", cfg.Host, cfg.Port, cfg.Database, base.Host, base.Port, base.Database)
	}
	if _, ok := cfg.RuntimeParams["search_path"]; ok {
		t.Fatalf("module session keeps the core's search_path: %v", cfg.RuntimeParams)
	}
	if cfg.RuntimeParams["application_name"] != "togavsu" {
		t.Fatalf("module session drops other settings: %v", cfg.RuntimeParams)
	}
	if base.User != "core" || base.Password != "core-secret" || base.RuntimeParams["search_path"] != "core" {
		t.Fatal("moduleConfig changed the core's settings")
	}
}

func TestTwoPhaseReadyReadsSetting(t *testing.T) {
	s := &Schemas{}
	s.setting = func(context.Context) (string, error) { return "0", nil }
	if err := s.TwoPhaseReady(context.Background()); !errors.Is(err, ErrTwoPhaseOff) || err.Error() != TwoPhaseRestartMessage {
		t.Fatalf("setting 0: %v", err)
	}
	// A restart does not fix an install whose compose.yaml lacks the setting.
	if !strings.Contains(TwoPhaseRestartMessage, "Upgrade an older install in docs/release/INSTALL.md") || strings.Contains(TwoPhaseRestartMessage, "Restart Togavsu") {
		t.Fatalf("message does not point to the upgrade steps: %s", TwoPhaseRestartMessage)
	}
	s.setting = func(context.Context) (string, error) { return "100", nil }
	if err := s.TwoPhaseReady(context.Background()); err != nil {
		t.Fatalf("setting 100: %v", err)
	}
}

func TestSessionsRememberAndForget(t *testing.T) {
	s := &Schemas{}
	s.remember("mod_a", "first")
	if ms := s.ss.pools["mod_a"]; ms == nil || ms.password != "first" {
		t.Fatal("remember kept no password")
	}
	s.remember("mod_a", "second")
	if s.ss.pools["mod_a"].password != "second" {
		t.Fatal("remember kept the old password")
	}
	s.forget("mod_a")
	if _, ok := s.ss.pools["mod_a"]; ok {
		t.Fatal("forget kept the password")
	}
}

func TestRelinkGateRefusesOverlappingReadsAndMerge(t *testing.T) {
	s := &Schemas{}
	requirePending := func(write bool) {
		t.Helper()
		_, release, err := s.EnterRelinkGate(t.Context(), write)
		var apiErr *domain.APIError
		if release != nil || !errors.As(err, &apiErr) || apiErr.Code != domain.CodeMergePending {
			t.Fatalf("write=%t: expected pending error, got %v", write, err)
		}
	}
	s.relinkGate.Lock()
	requirePending(false)
	requirePending(true)
	s.relinkGate.Unlock()

	s.relinkGate.RLock()
	requirePending(true)
	s.relinkGate.RUnlock()
}
