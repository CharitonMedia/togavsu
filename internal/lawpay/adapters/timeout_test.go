package adapters

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLawPayHTTPTimeoutIncludesResponseBody(t *testing.T) {
	for _, headers := range []bool{false, true} {
		t.Run(map[bool]string{false: "headers", true: "body"}[headers], func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if headers {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"incomplete`)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			client := server.Client()
			gateway := NewLawPayHTTP(server.URL, "", client, time.Second)
			if gateway.HTTP == client || client.Timeout != 0 || gateway.HTTP.Transport != client.Transport {
				t.Fatal("constructor mutated the injected client or dropped its transport")
			}
			_, err := gateway.Transaction(context.Background(), "synthetic")
			var timeout net.Error
			if !errors.As(err, &timeout) || !timeout.Timeout() || Declined(err) {
				t.Fatalf("timeout classified incorrectly: %v", err)
			}
		})
	}
}
