package marketplace

import (
	"errors"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"strings"
	"testing"
)

func TestUnknownLoginDoesPasswordWork(t *testing.T) {
	e := newEnv(t)
	_ = e.author("Login", "login@example.test")
	checks := []string{}
	e.m.verifyPassword = func(password, hash string) bool {
		checks = append(checks, hash)
		return identity.VerifyPassword(password, hash)
	}
	for _, email := range []string{"login@example.test", "unknown@example.test"} {
		if _, err := e.m.Login(email, "wrong password"); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	if len(checks) != 2 {
		t.Fatalf("password checks: %d", len(checks))
	}
	for _, hash := range checks {
		if !strings.HasPrefix(hash, "$argon2id$") {
			t.Fatalf("dummy hash is not Argon2: %q", hash)
		}
	}
	// The work parameters must match. Salts and checksums should differ.
	if strings.Split(checks[0], "$")[3] != strings.Split(checks[1], "$")[3] {
		t.Fatal("dummy hash work differs")
	}
	if err := e.m.commit(func(st *State) error {
		st.Authors = append(st.Authors, Author{ID: "no-password", Email: "empty@example.test"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Login("empty@example.test", strings.Repeat("x", 64)); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("missing credential accepted dummy password")
	}
	if _, err := e.m.Login("unknown@example.test", strings.Repeat("x", 64)); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("dummy password logged in")
	}
}
