package settings

import "testing"

func TestInternalAddress(t *testing.T) {
	for value, want := range map[string]bool{
		"http://laya:8000":           true,
		"http://laya:8000/":          true,
		"https://laya":               true,
		"http://localhost:8000":      true,
		"http://127.0.0.1:9":         true,
		"http://10.1.2.3:8000":       false,
		"http://192.168.1.120:8000":  false,
		"https://10.1.2.3:8000":      true,
		"https://192.168.1.120:8000": true,
		"http://[::1]:8000":          true,
		"https://example.com":        false,
		"http://8.8.8.8:8000":        false,
		"http://laya.evil.test":      false,
		"http://postgres:5432":       false,
		"http://laya-gpu:8000":       true,
		"ftp://laya":                 false,
		"http://user:pw@laya:8000":   false,
		"http://laya:8000/x":         false,
		"http://laya:8000?a=1":       false,
		"laya:8000":                  false,
		"":                           false,
	} {
		if got := InternalAddress(value); got != want {
			t.Errorf("InternalAddress(%q) = %v, want %v", value, got, want)
		}
	}
	def := Definition{Key: "doctender.laya_url", Kind: KindString, Optional: true, Special: "internal_url"}
	if err := validateSpecial(def, ""); err != nil {
		t.Errorf("empty refused: %v", err)
	}
	if err := validateSpecial(def, "https://example.com"); err == nil {
		t.Error("public host accepted")
	}
}
