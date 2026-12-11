package modules

import "context"

// deployGate keeps a bot's module call on the deployment its operation was read
// from. A call holds the gate from just before it is sent until the module has the
// request. A redeploy or stop closes the gate to new calls, waits for the held ones
// to be sent, and only then swaps the container. A request already sent to the old
// container stays there; one that would reach the new container is never sent.
type deployGate struct {
	changing []struct{}             // one entry per deployment under way
	held     map[*heldCall]struct{} // calls bound to the current deployment, not yet sent
	idle     chan struct{}          // closed when held empties while a deployment waits
}

func (s *Service) gate(id string) *deployGate {
	if s.gates == nil {
		s.gates = map[string]*deployGate{}
	}
	g := s.gates[id]
	if g == nil {
		g = &deployGate{held: map[*heldCall]struct{}{}}
		s.gates[id] = g
	}
	return g
}

// HoldDeploy binds a call to the deployment counted as deploys (see Deploys). It
// reports false when that deployment is gone or one is under way, so the call must
// not be sent. Otherwise the module is not redeployed or stopped until release runs.
// Call release once the request is sent; later calls do nothing.
func (s *Service) HoldDeploy(id string, deploys uint64) (release func(), ok bool) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	g := s.gate(id)
	if len(g.changing) > 0 || s.Deploys(id) != deploys {
		return func() {}, false
	}
	call := &heldCall{}
	g.held[call] = struct{}{}
	return func() {
		s.gateMu.Lock()
		defer s.gateMu.Unlock()
		if _, ok := g.held[call]; !ok {
			return
		}
		delete(g.held, call)
		if len(g.held) == 0 && g.idle != nil {
			close(g.idle)
			g.idle = nil
		}
	}, true
}

// beginDeploy closes the gate to new calls and waits for held calls to be sent.
func (s *Service) beginDeploy(ctx context.Context, id string) {
	s.gateMu.Lock()
	g := s.gate(id)
	g.changing = append(g.changing, struct{}{})
	var wait chan struct{}
	if len(g.held) > 0 {
		if g.idle == nil {
			g.idle = make(chan struct{})
		}
		wait = g.idle
	}
	s.gateMu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		}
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
