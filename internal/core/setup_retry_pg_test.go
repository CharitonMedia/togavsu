package core

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestSetupValidationRetry(t *testing.T) {
	for _, route := range []string{"/setup", "/api/v1/setup"} {
		t.Run(route, func(t *testing.T) {
			app, srv := start(t, testDSN(t))
			c := newClient(t, srv.URL)
			code := testkit.SetupCode(t)
			before := setupCounts(t, app)
			hash, failures, complete := codeState(t, app)
			input := setupRequest(code)
			submit := func(status int) resp {
				t.Helper()
				if route == "/setup" {
					form := url.Values{}
					for k, v := range input {
						form.Set(k, v)
					}
					return c.must(status, "POST", route, form)
				}
				return c.must(status, "POST", route, input)
			}
			for _, invalid := range []struct{ field, value string }{
				{"password", "short11char"},
				{"backup_passphrase", "short11pass"},
				{"time_zone", "Not/AZone"},
			} {
				old := input[invalid.field]
				input[invalid.field] = invalid.value
				r := submit(http.StatusBadRequest)
				if after := setupCounts(t, app); after != before {
					t.Fatal("invalid setup wrote persistent account or settings data")
				}
				newHash, newFailures, newComplete := codeState(t, app)
				if !bytes.Equal(newHash, hash) || newFailures != failures || newComplete != complete {
					t.Fatal("validation failure changed the setup code state")
				}
				if route == "/setup" {
					if !strings.Contains(r.body, `name="setup_code" value="`+code+`"`) {
						t.Error("validation retry lost the valid setup code")
					}
					if !strings.Contains(r.body, "Your setup code is still valid") {
						t.Error("validation retry does not explain that the code is reusable")
					}
					if strings.Contains(r.body, input["password"]) || strings.Contains(r.body, input["backup_passphrase"]) {
						t.Error("validation retry echoed a password or backup passphrase")
					}
					if !strings.Contains(r.body, `autocomplete="off" autocapitalize="characters" autocorrect="off" spellcheck="false"`) {
						t.Error("setup code is not configured for reliable manual entry")
					}
				} else {
					noCredential(t, r.body, code)
				}
				input[invalid.field] = old
			}
			if route == "/setup" {
				// A refused code is dropped from the tab, so it can't come back on a reload.
				form := url.Values{}
				for k, v := range input {
					form.Set(k, v)
				}
				form.Set("setup_code", "AAAA-AAAA-AAAA")
				refused := c.do("POST", route, form)
				if refused.code == http.StatusOK || !strings.Contains(refused.body, "sessionStorage.removeItem('togavsu-setup-code')") || strings.Contains(refused.body, "sessionStorage.getItem") {
					t.Errorf("refused code: status %d, or the page still restores it", refused.code)
				}
				submit(http.StatusSeeOther)
			} else {
				submit(http.StatusCreated)
			}
			hash, failures, complete = codeState(t, app)
			if hash != nil || failures != 0 || complete != 1 {
				t.Fatal("successful setup did not retire the code")
			}
			submit(http.StatusConflict)
		})
	}
}
