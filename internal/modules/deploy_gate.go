package modules

import (
	"context"
	"errors"
)

// ErrRedeployed is why a held call's context ends when the module is updated,
// enabled again or turned off before the module started to answer the call.
var ErrRedeployed = errors.New("modules: the module's deployment changed before it answered the call")

// deployGate keeps a bot's module call on the deployment its operation was read
// from. A call holds the gate from just before it is sent until the module starts to
// answer. A redeploy or stop closes the gate to new calls and cuts off the held ones
// through their contexts before it swaps or stops the container; it never waits for
// them, so a module that stops answering can't hold up its own update or disable, or
// any other module's. A request already sent to the old container stays there; one
// that would reach the new container is never sent.
type deployGate struct {
	changing []struct{}                            // one entry per deployment under way
	held     map[*heldCall]context.CancelCauseFunc // calls bound to the current deployment, not yet answering
}

func (s *Service) gate(id string) *deployGate {
	if s.gates == nil {
		s.gates = map[string]*deployGate{}
	}
	g := s.gates[id]
	if g == nil {
		g = &deployGate{held: map[*heldCall]context.CancelCauseFunc{}}
		s.gates[id] = g
	}
	return g
}

// HoldDeploy binds a call to the deployment counted as deploys (see Deploys). It
// reports false when that deployment is gone or one is under way, so the call must
// not be sent. Otherwise the call goes out on the returned context, which a
// deployment change that starts before release runs ends with ErrRedeployed as its
// cause. Call release once the module starts to answer; later calls do nothing.
func (s *Service) HoldDeploy(ctx context.Context, id string, deploys uint64) (call context.Context, release func(), ok bool) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	g := s.gate(id)
	if len(g.changing) > 0 || s.Deploys(id) != deploys {
		return ctx, func() {}, false
	}
	call, cancel := context.WithCancelCause(ctx)
	h := &heldCall{}
	g.held[h] = cancel
	return call, func() {
		s.gateMu.Lock()
		defer s.gateMu.Unlock()
		delete(g.held, h)
	}, true
}

// beginDeploy closes the gate to new calls and cuts off the held ones. It doesn't
// wait for them: their requests end with their contexts, before the container moves.
func (s *Service) beginDeploy(id string) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	g := s.gate(id)
	g.changing = append(g.changing, struct{}{})
	for h, cancel := range g.held {
		cancel(ErrRedeployed)
		delete(g.held, h)
	}
}

// endDeploy opens the gate again, after deployed has moved the count.
func (s *Service) endDeploy(id string) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	g := s.gate(id)
	g.changing = g.changing[:len(g.changing)-1]
}

// heldCall is one call holding a gate.
type heldCall struct{ _ byte }
