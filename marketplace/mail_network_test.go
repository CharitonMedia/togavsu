package marketplace

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestListingMailNetworkDescription(t *testing.T) {
	raw := []byte(`{"network":[{"host_setting":"mail_host","port":993,"reason":"Read firm mail."}],"settings":[{"key":"mail_host","label":"IMAP server","type":"string"}]}`)
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	listing := viewOf(&State{}, ListingRecord{ID: "mail", Versions: []Version{{Version: "1.0.0", Manifest: obj}}})
	if len(listing.Network) != 1 || !strings.Contains(listing.Network[0], "Firm mail server (the address in the IMAP server setting), port 993: Read firm mail.") {
		t.Fatalf("listing: %+v", listing)
	}
}

func TestListingHTTPSNetworkDescription(t *testing.T) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(`{"network":[{"host_setting":"sign_url","port":443,"reason":"Send agreements for signature."}],"settings":[{"key":"sign_url","label":"E-signature server","type":"string"}]}`), &obj); err != nil {
		t.Fatal(err)
	}
	listing := viewOf(&State{}, ListingRecord{ID: "sign", Versions: []Version{{Version: "1.0.0", Manifest: obj}}})
	if len(listing.Network) != 1 || listing.Network[0] != "Server at the address in the E-signature server setting, port 443: Send agreements for signature." {
		t.Fatalf("listing: %+v", listing)
	}
}
