package inference

import (
	"context"
	"errors"
	"time"
)

// ErrRetryableProvider is the only upstream outcome that can use an explicit
// fallback. A policy denial, cancellation, adapter/config error, or other
// failure must not silently cause another send.
var ErrRetryableProvider = errors.New("approved inference provider may be retried")

type Request struct {
	Primary  Key
	Fallback *Key
	Class    DataClass
}

// Dispatch identifies an authorized adapter invocation. The workspace that
// opened the request provides the scoped prompt via Send's closure, not policy.
type Dispatch struct {
	Connection Connection
	Model      string
	Operation  Operation
	Class      DataClass
	Receipt    Receipt
}

type Attempt struct {
	Receipt   Receipt
	Succeeded bool
}

type Result struct {
	Content  []byte
	Attempts []Attempt
}

// Gateway is configured by core; CheckGrant must verify the current trusted
// actor, scope, operation, model grant and relevant record/classification on
// each call. Passing a bool or letting callers choose a weaker classification
// is not a valid implementation of CheckGrant.
type Gateway struct {
	Current    func(context.Context) (Registry, error)
	CheckGrant func(context.Context, Key, DataClass) error
	Send       func(context.Context, Dispatch) ([]byte, error)
	Now        func() time.Time
}

// Call delegates only approved named attempts to Send. It never consults a
// separate default or secondary setting after this decision.
// An ambiguous write or sent-without-response must not be classified as retryable.
func (g Gateway) Call(ctx context.Context, req Request) (Result, error) {
	var res Result
	if g.Current == nil || g.CheckGrant == nil || g.Send == nil || g.Now == nil {
		return res, ErrConfig
	}
	var retryable bool
	try := func(k Key, fellBack bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := g.CheckGrant(ctx, k, req.Class); err != nil {
			return ErrDenied
		}
		r, err := g.Current(ctx)
		if err != nil {
			return ErrConfig
		}
		c, rec, err := r.Evaluate(k, req.Class, g.Now())
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rec.FellBack = fellBack
		body, err := g.Send(ctx, Dispatch{Connection: c, Model: k.Model, Operation: k.Operation, Class: req.Class, Receipt: rec})
		if errors.Is(err, ErrDenied) {
			return ErrDenied
		}
		if errors.Is(err, ErrConfig) {
			return ErrConfig
		}
		res.Attempts = append(res.Attempts, Attempt{Receipt: rec, Succeeded: err == nil})
		if cause := ctx.Err(); cause != nil {
			return cause
		}
		if err != nil {
			retryable = errors.Is(err, ErrRetryableProvider)
			// Do not reflect a raw response body, provider URL or key.
			return ErrProvider
		}
		res.Content = body
		return nil
	}
	err := try(req.Primary, false)
	if err != nil && retryable && req.Fallback != nil && *req.Fallback != req.Primary &&
		req.Fallback.Operation == req.Primary.Operation {
		err = try(*req.Fallback, true)
	}
	return res, err
}
