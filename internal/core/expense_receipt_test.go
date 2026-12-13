package core

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReceiptFormCSRFReplaysBody(t *testing.T) {
	const start = "--receipt-boundary\r\n"
	const csrf = "Content-Disposition: form-data; name=\"csrf\"\r\n\r\nsession-token\r\n"
	const file = "Content-Disposition: form-data; name=\"receipt\"; filename=\"receipt.pdf\"\r\n\r\n"
	const end = "\r\n--receipt-boundary--\r\n"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"csrf first", start + csrf + start + file + strings.Repeat("\x00\xff\r\n", 64<<10) + end, "session-token"},
		{"small preceding field", start + "Content-Disposition: form-data; name=\"other\"\r\n\r\nvalue\r\n" + start + csrf + "--receipt-boundary--\r\n", "session-token"},
		{"file first", start + file + "content\r\n" + start + csrf + end, ""},
		{"past cap", start + "Content-Disposition: form-data; name=\"other\"\r\n\r\n" + strings.Repeat("x", 64<<10) + "\r\n" + start + csrf + end, ""},
		{"oversized csrf", start + "Content-Disposition: form-data; name=\"csrf\"\r\n\r\n" + strings.Repeat("x", 64<<10) + end, ""},
		{"truncated csrf", start + "Content-Disposition: form-data; name=\"csrf\"\r\n\r\nsession-token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/billing/expenses/x/receipt", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "multipart/form-data; boundary=receipt-boundary")
			if got := receiptFormCSRF(r); got != tc.want {
				t.Errorf("csrf = %q, want %q", got, tc.want)
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != tc.body {
				t.Fatalf("request body changed: got %d bytes, want %d, error %v", len(body), len(tc.body), err)
			}
			if r.MultipartForm != nil || r.PostForm != nil {
				t.Fatal("scan must leave form parsing to billing")
			}
		})
	}
}
