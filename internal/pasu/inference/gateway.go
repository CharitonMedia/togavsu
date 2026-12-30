package inference

import (
	"context"
	"errors"
	"time"
)

type Request struct {
	Primary Key
	Class   DataClass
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

// Call delegates only the approved named attempt to Send. It never consults a
// separate default or secondary setting.
func (g Gateway) Call(ctx context.Context, req Request) (Result, error) {
	var res Result
	if g.Current == nil || g.CheckGrant == nil || g.Send == nil || g.Now == nil {
		return res, ErrConfig
	}
	try := func(k Key) error {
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
			// Do not reflect a raw response body, provider URL or key.
			for _, known := range []error{ErrDeclined, ErrNoCredit} {
				if errors.Is(err, known) {
					return errors.Join(ErrProvider, known)
				}
			}
			return ErrProvider
		}
		res.Content = body
		return nil
	}
	if err := try(req.Primary); err != nil {
		return res, err
	}
	return res, nil
}
