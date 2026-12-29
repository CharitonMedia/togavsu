package harness

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Google's program takes seconds to start and serves one conversation. So while someone is
// chatting, the next one is started ahead of time and waits for its question.

// opened is a started program with its conversation, ready for a question.
type opened struct {
	system  string
	rpc     *rpc
	session geminiSession
	done    func()
	expire  *time.Timer
}

// Warm gets the program behind an endpoint going, so that the next answer starts at once.
// system is the text that the next question will come with.
func (m *Manager) Warm(ctx context.Context, endpoint, system string) error {
	own, mark := cut(endpoint)
	switch {
	case own == GeminiEndpoint:
		return m.geminiAhead(ctx, geminiAccounts+mark, geminiSystem(system))
	case len(own) > len(openCodeEndpoint) && own[:len(openCodeEndpoint)] == openCodeEndpoint:
		return m.openCode(ctx, mark, func(openCodeAPI) error { return nil })
	}
	return nil
}

// geminiAhead starts a conversation for later, unless one is waiting or on its way.
func (m *Manager) geminiAhead(ctx context.Context, account, system string) error {
	m.aheadMu.Lock()
	if m.ahead == nil {
		m.ahead, m.starting = map[string]*opened{}, map[string]bool{}
	}
	waiting := m.ahead[account]
	if m.starting[account] || waiting != nil && waiting.system == system && waiting.alive() {
		m.aheadMu.Unlock()
		return nil
	}
	m.starting[account] = true
	round := m.aheadRound
	m.aheadMu.Unlock()

	// The caller's request ends long before this conversation does.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	late := time.AfterFunc(domain.HarnessStart, cancel)
	c, session, end, err := m.geminiOpen(ctx, account, system)
	late.Stop()
	done := func() { end(); cancel() }
	m.aheadMu.Lock()
	defer m.aheadMu.Unlock()
	delete(m.starting, account)
	if err != nil {
		cancel()
		return err
	}
	next := &opened{system: system, rpc: c, session: session, done: done}
	if round != m.aheadRound { // the account changed meanwhile, or the server is closing
		go done()
		return nil
	}
	if old := m.ahead[account]; old != nil {
		old.expire.Stop()
		go old.done()
	}
	m.ahead[account] = next
	next.expire = time.AfterFunc(domain.HarnessIdle, func() {
		m.aheadMu.Lock()
		mine := m.ahead[account] == next
		if mine {
			delete(m.ahead, account)
		}
		m.aheadMu.Unlock()
		if mine {
			next.done()
		}
	})
	return nil
}

func (o *opened) alive() bool {
	select {
	case <-o.rpc.p.done:
		return false
	default:
		return true
	}
}

// geminiTake returns the waiting conversation, or starts one.
func (m *Manager) geminiTake(ctx context.Context, account, system string) (*rpc, geminiSession, func(), error) {
	if ctx.Value(stagedKey{}) != nil { // a new sign-in is being tried; what waits holds the old one
		return m.geminiOpen(ctx, account, system)
	}
	m.aheadMu.Lock()
	o := m.ahead[account]
	if o != nil && (o.system != system || !o.alive()) {
		o = nil
	}
	if o != nil {
		delete(m.ahead, account)
		o.expire.Stop()
	}
	m.aheadMu.Unlock()
	if o == nil {
		return m.geminiOpen(ctx, account, system)
	}
	unwatch := o.rpc.p.watch(ctx)
	return o.rpc, o.session, func() {
		unwatch()
		o.done()
	}, nil
}

// dropAhead ends what waits: its account is about to change, or the server is closing.
func (m *Manager) dropAhead() {
	m.aheadMu.Lock()
	m.aheadRound++
	old := m.ahead
	m.ahead = nil
	if m.starting != nil {
		m.ahead = map[string]*opened{}
	}
	m.aheadMu.Unlock()
	for _, o := range old {
		o.expire.Stop()
		o.done()
	}
}
