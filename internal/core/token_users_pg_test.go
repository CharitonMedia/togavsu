package core

import (
	"net/http"
	"testing"
)

// An admin's API token with users:write adds a person, as the API says it does, and one
// without the scope doesn't.
func TestTokenCreatesUser(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	token := func(scopes ...string) *client {
		c := newClient(t, srv.URL)
		c.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "users", "scopes": scopes}).json, "secret")
		return c
	}
	body := func(email string) map[string]any {
		return map[string]any{"name": "Robin Sample", "email": email, "roles": []string{"client"}, "password": "synthetic-password-robin"}
	}
	made := token("users:read", "users:write").must(http.StatusCreated, "POST", "/api/v1/users", body("robin@client.example"))
	if str(t, made.json, "email") != "robin@client.example" {
		t.Fatal(made.body)
	}
	token("users:read").must(http.StatusForbidden, "POST", "/api/v1/users", body("other@client.example"))
}
