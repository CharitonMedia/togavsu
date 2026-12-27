package core

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestSetupLinkCurrentCodeAndPage(t *testing.T) {
	dsn := testDSN(t)
	app, srv := start(t, dsn)
	ctx := context.Background()
	code := testkit.SetupCode(t)
	var link bytes.Buffer
	printLink := func(host string) string {
		t.Helper()
		link.Reset()
		if err := PrintSetupLink(ctx, dsn, testKey, host, &link); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(link.String())
	}
	address := printLink("firm.example")
	if address != "https://firm.example/setup?code="+code {
		t.Fatal("must retrieve startup code", address)
	}
	if printLink("::1") != "https://[::1]/setup?code="+code {
		t.Fatal("IPv6 URL")
	}
	if printLink("firm.example:8443") != "https://firm.example:8443/setup?code="+code {
		t.Fatal("HTTPS host port URL")
	}
	var sealed []byte
	if err := app.Pool.QueryRow(`SELECT code_sealed FROM core_setup_code WHERE singleton=1`).Scan(&sealed); err != nil || len(sealed) == 0 || bytes.Contains(sealed, []byte(code)) {
		t.Fatal("code not sealed", err)
	}
	beforeLog := testkit.SetupLogText(t)
	c := newClient(t, srv.URL)
	r := c.must(http.StatusOK, "GET", "/setup?code="+code, nil)
	if !strings.Contains(r.body, `name="setup_code" value="`+code+`"`) || !strings.Contains(r.body, "history.replaceState") {
		t.Fatal("code not prefilled or URL cleanup absent")
	}
	raw, err := http.Get(srv.URL + "/setup?code=" + code)
	if err != nil {
		t.Fatal(err)
	}
	raw.Body.Close()
	if raw.Header.Get("Cache-Control") != "no-store" || raw.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("setup page can leak link to cache/referrer")
	}
	if testkit.SetupLogText(t) != beforeLog {
		t.Fatal("GET logged the setup code query")
	}
	c.must(http.StatusForbidden, "POST", "/setup?setup_code="+code+"&code="+code, url.Values{"firm_name": {"Query must not authenticate"}})
	c.must(http.StatusForbidden, "POST", "/setup?code="+code, url.Values{"setup_code": {"WRONG"}})
	r = c.must(http.StatusOK, "GET", "/setup?code=%22%3E%3Cscript%3Ebad%3C%2Fscript%3E", nil)
	if strings.Contains(r.body, `value=""><script>bad</script>`) {
		t.Fatal("unescaped query in field")
	}
	// A code copied before explicit rotation is still refused on submit.
	if err := RegenerateSetupCode(ctx, dsn, testKey, &link); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusForbidden, "POST", "/setup", url.Values{"setup_code": {code}})
	newAddress := printLink("firm.example")
	parsed, err := url.Parse(newAddress)
	if err != nil {
		t.Fatal(err)
	}
	current := parsed.Query().Get("code")
	if current == code || current == "" {
		t.Fatal("setup-link did not follow rotation")
	}
	// A valid code still cannot bypass the real admin password requirement.
	input := setupRequest(current)
	input["password"] = "short"
	c.must(http.StatusBadRequest, "POST", "/api/v1/setup", input)
	input["password"] = adminPassword
	c.must(http.StatusCreated, "POST", "/api/v1/setup", input)
	link.Reset()
	if err := PrintSetupLink(ctx, dsn, testKey, "firm.example", &link); err == nil || link.Len() != 0 {
		t.Fatal("finished install yielded setup link")
	}
	if err := app.Pool.QueryRow(`SELECT code_sealed FROM core_setup_code WHERE singleton=1`).Scan(&sealed); err != nil || len(sealed) != 0 {
		t.Fatal("finished install retained retrievable code", err)
	}
	log := testkit.SetupLogText(t)
	if strings.Contains(log, "?code=") || strings.Contains(log, "?setup_code=") {
		t.Fatal("request query logged")
	}
}

func TestSetupLinkIssuesForHashOnlyOrEmptyRow(t *testing.T) {
	dsn := testDSN(t)
	app, _ := start(t, dsn)
	ctx := context.Background()
	for _, update := range []string{`UPDATE core_setup_code SET code_sealed=NULL`, `UPDATE core_setup_code SET code_hash=NULL,code_sealed=NULL`} {
		if _, err := app.Pool.Exec(update); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := PrintSetupLink(ctx, dsn, testKey, "192.168.1.5", &out); err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(strings.TrimSpace(out.String()))
		if err != nil {
			t.Fatal(err)
		}
		code := parsed.Query().Get("code")
		hash, _, _ := codeState(t, app)
		if !matchesSetupCode(hash, code) || !strings.HasPrefix(out.String(), "https://192.168.1.5/setup?code=") {
			t.Fatal("issued code not current")
		}
	}
	var out bytes.Buffer
	if err := PrintSetupLink(ctx, dsn, bytes.Repeat([]byte{99}, 32), "firm.example", &out); err == nil || out.Len() != 0 {
		t.Fatal("wrong encryption key accepted")
	}
}
