package domain

import "context"

// AfterResponse holds work a handler wants done only once its response is sure to
// be sent. A wrapper that may still throw a handler's response away (the include=
// reader in internal/modules) puts one on the request's context; the handler adds
// to it instead of acting at once, and the wrapper runs it just before it answers.
type AfterResponse struct {
	fns []func(context.Context) error
}

type afterResponseKey struct{}

// WithAfterResponse returns ctx carrying a new AfterResponse.
func WithAfterResponse(ctx context.Context) (context.Context, *AfterResponse) {
	a := &AfterResponse{}
	return context.WithValue(ctx, afterResponseKey{}, a), a
}

// AfterResponseFrom returns the AfterResponse on ctx, or nil when no wrapper set one.
func AfterResponseFrom(ctx context.Context) *AfterResponse {
	a, _ := ctx.Value(afterResponseKey{}).(*AfterResponse)
	return a
}

// Add queues fn.
func (a *AfterResponse) Add(fn func(context.Context) error) { a.fns = append(a.fns, fn) }

// Run runs the queued work in order and stops at the first error.
func (a *AfterResponse) Run(ctx context.Context) error {
	for _, fn := range a.fns {
		if err := fn(ctx); err != nil {
			return err
		}
	}
	a.fns = nil
	return nil
}
