package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

// The public demo build's sign-in page shows only the role buttons and a
// line saying so; every other build keeps the email and password form.
// render takes the demo flag from the build, so this runs in both builds.
func TestLoginTemplateMatchesBuild(t *testing.T) {
	w := httptest.NewRecorder()
	render(w, http.StatusOK, "login", view{Title: "Sign in", Form: map[string]string{}, DemoRoles: []string{"Admin", "Attorney", "Staff", "Accountant", "Client"}, DemoPrompt: demoSignInPrompt})
	body := w.Body.String()
	hasForm := strings.Contains(body, `action="/login"`) && strings.Contains(body, `name="password"`)
	hasDemo := strings.Contains(body, demoSignInPrompt) && strings.Contains(body, "/demo/sign-in/Client")
	if demo.Enabled && (hasForm || !hasDemo) {
		t.Fatal("demo sign-in page should show the prompt and role buttons only:", body)
	}
	if !demo.Enabled && (!hasForm || strings.Contains(body, demoSignInPrompt) || strings.Contains(body, "/demo/sign-in/")) {
		t.Fatal("normal sign-in page should show the email and password form only:", body)
	}
}
