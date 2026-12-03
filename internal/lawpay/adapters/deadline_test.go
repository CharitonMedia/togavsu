package adapters

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Deliver partial JSON first, then finish only once cancellation is observable.
// EOF is intentional: net/http preserves it even when Client.Timeout has fired.
type deadlineBody struct {
	ctx    context.Context
	reader io.Reader
	end    error
	cancel context.CancelFunc
	closed bool
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == io.EOF {
		if b.cancel != nil {
			b.cancel()
		}
		<-b.ctx.Done()
		return n, b.end
	}
	return n, err
}

func (b *deadlineBody) Close() error { b.closed = true; return nil }

func TestLawPayHTTPTimeoutAfterTruncatedBody(t *testing.T) {
	methods := []struct {
		name string
		call func(context.Context, *LawPayHTTP) error
	}{
		{"Charge", func(ctx context.Context, g *LawPayHTTP) error {
			_, err := g.Charge(ctx, ChargeRequest{AmountCents: 100})
			return err
		}},
		{"Refund", func(ctx context.Context, g *LawPayHTTP) error {
			_, err := g.Refund(ctx, "synthetic", 100)
			return err
		}},
		{"Transaction", func(ctx context.Context, g *LawPayHTTP) error {
			_, err := g.Transaction(ctx, "synthetic")
			return err
		}},
		{"TransactionByReference", func(ctx context.Context, g *LawPayHTTP) error {
			_, err := g.TransactionByReference(ctx, "synthetic")
			return err
		}},
		{"Check", func(ctx context.Context, g *LawPayHTTP) error { return g.Check(ctx) }},
	}
	for _, method := range methods {
		for _, bound := range []string{"adapter", "caller_deadline", "caller_cancel"} {
			for _, end := range []struct {
				name string
				err  error
			}{{"EOF", io.EOF}, {"read_error", io.ErrUnexpectedEOF}} {
				for _, status := range []int{http.StatusOK, http.StatusUnprocessableEntity} {
					name := method.name + "/" + bound + "/" + end.name + "/" + http.StatusText(status)
					t.Run(name, func(t *testing.T) {
						ctx := context.Background()
						var cancel context.CancelFunc
						timeout := time.Minute
						switch bound {
						case "adapter":
							timeout = time.Millisecond
						case "caller_deadline":
							ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
							defer cancel()
						case "caller_cancel":
							ctx, cancel = context.WithCancel(ctx)
							defer cancel()
						}
						var body *deadlineBody
						client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
							if r.URL.Host != "lawpay.invalid" {
								t.Fatalf("outside host refused: %s", r.URL.Host)
							}
							if _, ok := r.Context().Deadline(); !ok {
								t.Fatal("request has no deadline")
							}
							body = &deadlineBody{ctx: r.Context(), reader: strings.NewReader(`{"id":"incomplete`), end: end.err}
							if bound == "caller_cancel" {
								body.cancel = cancel
							}
							return &http.Response{StatusCode: status, Body: body}, nil
						})}
						gateway := NewLawPayHTTP("https://lawpay.invalid", "", client, timeout)
						err := method.call(ctx, gateway)
						var timeoutErr net.Error
						if !errors.As(err, &timeoutErr) || !timeoutErr.Timeout() || Declined(err) || NotFound(err) {
							t.Fatalf("expired truncated response classified incorrectly: %v", err)
						}
						if body == nil || !body.closed {
							t.Fatal("response body was not closed")
						}
					})
				}
			}
		}
	}
}
