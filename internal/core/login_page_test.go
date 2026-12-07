package core

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

// The public demo build's sign-in page prints the Demo login above the normal
// form and offers the other roles as buttons; every other build shows only the
// email and password form.
// render takes the demo flag from the build, so this runs in both builds.
func TestLoginTemplateMatchesBuild(t *testing.T) {
	w := httptest.NewRecorder()
	render(w, http.StatusOK, "login", view{Title: "Sign in", Form: map[string]string{}, DemoRoles: []string{"Admin", "Attorney", "Staff", "Accountant", "Client"}, DemoPrompt: demoSignInPrompt, DemoRolesPrompt: demoSignInRolesPrompt})
	body := w.Body.String()
	hasForm := strings.Contains(body, `action="/login"`) && strings.Contains(body, `name="password"`)
	prompt := html.EscapeString(demoSignInPrompt)
	hasDemo := strings.Contains(body, prompt) && strings.Contains(body, "/demo/sign-in/Client")
	if demo.Enabled && (!hasForm || !hasDemo || !strings.Contains(body, `type="text"`)) {
		t.Fatal("demo sign-in page should print the Demo login, the form and the role buttons:", body)
	}
	if !demo.Enabled && (!hasForm || strings.Contains(body, prompt) || strings.Contains(body, "/demo/sign-in/")) {
		t.Fatal("normal sign-in page should show the email and password form only:", body)
	}
}
