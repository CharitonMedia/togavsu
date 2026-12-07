package fieldkey

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestWrapOpensOnlyWithTheInstallationKey(t *testing.T) {
	installed := bytes.Repeat([]byte{1}, Size)
	firm := bytes.Repeat([]byte{2}, Size)
	wrapped, err := Wrap(installed, firm)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wrapped, base64.StdEncoding.EncodeToString(firm)) {
		t.Fatal("wrapped value holds the key in plain form")
	}
	got, err := Unwrap(installed, wrapped)
	if err != nil || !bytes.Equal(got, firm) {
		t.Fatalf("unwrap %x %v", got, err)
	}
	if _, err := Unwrap(bytes.Repeat([]byte{3}, Size), wrapped); !errors.Is(err, ErrForeign) {
		t.Fatalf("another installation key: %v", err)
	}
	if _, err := Unwrap(installed, "enc:v1:"+strings.TrimPrefix(wrapped, prefix)); !errors.Is(err, ErrForeign) {
		t.Fatalf("wrong prefix: %v", err)
	}
	if _, err := Wrap(installed, firm[:16]); err == nil {
		t.Fatal("a short field key was wrapped")
	}
}
