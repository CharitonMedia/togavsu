package marketplace

import (
	"net/http"
	"strings"
	"testing"
)

// TestPublishPage: GET /publish is public, every page's header links to it as "Publish a
// module", it runs no script, its publish command names public_url, it links the module
// kit guide on GitHub, and it mentions the author fee only when fee_mode is not off.
func TestPublishPage(t *testing.T) {
	e := newEnv(t)
	configure(t, e, func(c *Config) { c.PublicURL = "https://marketplace.example.test/" })
	link := `<a href="/publish">Publish a module</a>`
	for _, path := range []string{"/", "/publish", "/listings/no-such-module", "/operator"} {
		if r := e.do("GET", path, "", nil); !strings.Contains(string(r.body), link) {
			t.Errorf("%s: the header has no Publish a module link", path)
		}
	}
	r := e.do("GET", "/publish", "", nil)
	page := string(r.body)
	if r.code != http.StatusOK || !strings.HasPrefix(r.hdr.Get("Content-Type"), "text/html") {
		t.Fatalf("GET /publish: %d %s", r.code, r.hdr.Get("Content-Type"))
	}
	if strings.Contains(strings.ToLower(page), "<script") || !strings.Contains(r.hdr.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("the publish page must run no script")
	}
	// The steps, in order.
	at := 0
	for _, step := range []string{
		"Build the module with the module kit.",
		"Push the container image to a public registry.",
		"Make a signing key.",
		"openssl rand -base64 32 &gt; signing.key",
		"Package the module.",
		"togavsu-module package -installable -dir package -key signing.key",
		"Publish it to this marketplace.",
		"togavsu-module publish -market https://marketplace.example.test -key signing.key",
		"Verify your email address.",
		"Wait for the scan.",
	} {
		i := strings.Index(page[at:], step)
		if i < 0 {
			t.Fatalf("step missing or out of order: %q\n%s", step, page)
		}
		at += i + len(step)
	}
	if !strings.Contains(page, `href="https://github.com/CharitonMedia/togavsu/blob/main/docs/modules/MODULE-KIT.md"`) {
		t.Fatal("no link to the module kit guide on GitHub")
	}
	// fee_mode off (the default): no word of a fee, even with author_fee_cents set.
	if e.m.config().FeeMode != "off" || e.m.config().AuthorFeeCents == 0 {
		t.Fatal("the test expects fee_mode off and a fee amount by default")
	}
	if strings.Contains(strings.ToLower(page), "fee") {
		t.Fatalf("fee_mode off mentions a fee: %s", page)
	}
	for _, mode := range []string{"dummy", "stripe"} {
		configure(t, e, func(c *Config) { c.FeeMode = mode })
		paid := string(e.do("GET", "/publish", "", nil).body)
		if !strings.Contains(paid, `id="author-fee"`) || !strings.Contains(paid, "The fee is USD 20.00, paid once for each author.") || !strings.Contains(paid, "fee_unpaid") {
			t.Fatalf("fee_mode %s: no author fee step: %s", mode, paid)
		}
	}
	// A fee of zero is no fee.
	configure(t, e, func(c *Config) { c.AuthorFeeCents = 0 })
	if free := string(e.do("GET", "/publish", "", nil).body); strings.Contains(strings.ToLower(free), "fee") {
		t.Fatalf("a zero fee is mentioned: %s", free)
	}
	// With no public_url the page says so instead of printing an empty address.
	configure(t, e, func(c *Config) { c.PublicURL = "" })
	bare := string(e.do("GET", "/publish", "", nil).body)
	if strings.Contains(bare, "-market  -key") || !strings.Contains(bare, "The operator hasn't set this marketplace's public address.") {
		t.Fatalf("no public_url: %s", bare)
	}
}
