package marketplace_test

import (
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// TestPGPrivateModuleIDsStayHome: the marketplace never learns the id of a module the
// firm signed itself. A module from the marketplace, and one Chariton Media signed
// however it was installed, are still checked.
func TestPGPrivateModuleIDsStayHome(t *testing.T) {
	w := newWorld(t)
	builtIn, builtInPriv, _ := ed25519.GenerateKey(nil)
	firm, firmPriv, _ := ed25519.GenerateKey(nil)
	marketplace.SetBuiltInKeyForTest(t, w.svc, builtIn)
	var asked []string // every module id a request named
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		requests++
		asked = append(asked, r.URL.Query()["module_id"]...)
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/listings/"); ok {
			asked = append(asked, id)
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	w.set.set("modules.marketplace_address", srv.URL)
	private := marketplace.InstalledModule{ID: "firm-secret", Version: "1.0.0", Source: "local", KeyID: marketplace.KeyID(firm)}
	w.inst.m = []marketplace.InstalledModule{
		private,
		{ID: "built-in-file", Version: "1.0.0", Source: "local", KeyID: marketplace.KeyID(builtIn)},
		{ID: "from-market", Version: "1.0.0", Source: "marketplace", KeyID: "ed25519-synthetic-author"},
		{ID: "market-then-firm", Version: "1.0.1", Source: "marketplace", KeyID: marketplace.KeyID(firm)},
	}
	res, err := w.svc.Check(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"built-in-file", "from-market", "market-then-firm"}; !slices.Equal(asked, want) || res.Checked != len(want) {
		t.Fatalf("asked about %v, checked %d, want %v", asked, res.Checked, want)
	}

	// With only private modules there is nothing to ask, and the check still counts as run.
	requests = 0
	w.inst.m = []marketplace.InstalledModule{private}
	if res, err = w.svc.Check(w.ctx); err != nil || res.Checked != 0 || requests != 0 {
		t.Fatalf("only private modules: %+v %v after %d requests", res, err, requests)
	}
	if st, err := w.svc.Status(w.ctx, w.admin); err != nil || st.LastError != "" || st.SucceededAt.IsZero() {
		t.Fatalf("status %+v %v", st, err)
	}

	// Checking an uploaded file asks about its listing only when it isn't private.
	name, pemText := "Firm build key", marketplace.PublicKeyPEM(firm)
	if _, err := w.svc.CreateKey(w.ctx, w.admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); err != nil {
		t.Fatal(err)
	}
	asked = nil
	pkg := modulePackage(t, "firm-secret", "1.0.0")
	if _, err := w.svc.VerifyLocal(w.ctx, w.admin, pkg, marketplace.Sign(firmPriv, pkg), marketplace.KeyID(firm)); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Fatalf("a private upload asked about %v", asked)
	}
	pkg = modulePackage(t, "built-in-file", "1.0.0")
	if _, err := w.svc.VerifyLocal(w.ctx, w.admin, pkg, marketplace.Sign(builtInPriv, pkg), marketplace.KeyID(builtIn)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"built-in-file"}) {
		t.Fatalf("a built-in-key upload asked about %v", asked)
	}
}
