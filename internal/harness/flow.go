package harness

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Phase is where a sign-in stands.
type Phase string

const (
	Starting  Phase = "starting"  // the program is being fetched or started
	Waiting   Phase = "waiting"   // the person signs in on the provider's website
	Verifying Phase = "verifying" // the provider's answer is being checked
	Succeeded Phase = "succeeded"
	Failed    Phase = "failed"
	Expired   Phase = "expired"
	Cancelled Phase = "cancelled"
)

func (p Phase) over() bool { return p != Starting && p != Waiting && p != Verifying }

const (
	flowLife  = domain.HarnessSignInLife
	flowKeep  = domain.HarnessSignInKept
	codeWait  = domain.HarnessCodeWait
	maxCode   = 16 << 10
	pollEvery = domain.HarnessPoll
)

// Flow is a sign-in as the screen shows it. Only the person who started it sees the link
// and the code.
type Flow struct {
	ID      string  `json:"id"`
	Service Service `json:"service"`
	Phase   Phase   `json:"phase"`
	// URL is the provider's sign-in page.
	URL string `json:"url"`
	// Code is what the person types on that page, when the provider uses one.
	Code string `json:"code"`
	// Paste is true when the page shows a code to paste back here.
	Paste     bool      `json:"paste"`
	Message   string    `json:"message"`
	ExpiresAt time.Time `json:"expires_at"`
	// ConnectionID names what a finished sign-in connected.
	ConnectionID string `json:"connection_id"`
}

type flow struct {
	mu     sync.Mutex
	view   Flow
	owner  string
	cancel context.CancelFunc
	codes  chan string
	// secret is a key that the provider made for this sign-in. Only ready sees it.
	secret string
	// account is a new Claude or Gemini sign-in that is not in use yet; settle puts a new
	// OpenCode sign-in to use, or takes it back.
	account *staged
	settle  func(ctx context.Context, keep bool) error
	// kept is set once the sign-in is being saved: from then on it can't be cancelled.
	kept  bool
	ended time.Time
	now   func() time.Time
}

// stage hands over the folder of a sign-in under way. It is removed unless it proves itself.
func (f *flow) stage(s staged) { f.account = &s }

func (f *flow) set(change func(*Flow)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.view.Phase.over() {
		change(&f.view)
	}
}

// keep marks the sign-in as proven, unless it was cancelled or replaced first.
func (f *flow) keep() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.view.Phase.over() {
		return context.Canceled
	}
	f.kept = true
	return nil
}

// end closes the sign-in once; what the provider gave for it is cleared. Cancelling one
// that is already being saved does nothing.
func (f *flow) end(phase Phase, message string) {
	f.mu.Lock()
	if f.kept && phase == Cancelled {
		f.mu.Unlock()
		return
	}
	if !f.view.Phase.over() {
		f.view.Phase, f.view.Message = phase, message
		f.view.URL, f.view.Code, f.view.Paste = "", "", false
		f.ended = f.now()
	}
	f.mu.Unlock()
	f.cancel()
}

func (f *flow) snapshot() Flow {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view
}

// waiting shows the provider's page. The address must be the provider's own.
func (f *flow) waiting(link, code string, paste bool) {
	f.set(func(v *Flow) { v.Phase, v.URL, v.Code, v.Paste = Waiting, link, code, paste })
}

// failure is a message that is safe and useful to show as it is.
type failure string

func (e failure) Error() string { return string(e) }

// Ready tries a new account and saves its connection.
type Ready func(ctx context.Context, info Info, secret string, keep func() error) (connectionID string, err error)

// SignIn starts a sign-in for one person. A second person gets ErrBusy; the same person
// starting again replaces the first try. ready runs after the account works, before the
// sign-in reads as done, and returns the connection it made. It calls keep right before it
// saves anything, and stops if that fails: the sign-in was cancelled or replaced. secret is
// the key that a provider without a program made. Until ready returns, the account that was
// in use stays in use.
// endpoint names the account to sign in to; empty means the service's first.
func (m *Manager) SignIn(ctx context.Context, service Service, endpoint, owner string, ready Ready) (Flow, error) {
	info, ok := Lookup(service)
	if !ok {
		return Flow{}, ErrFlow
	}
	if endpoint != "" {
		if info, ok = ForEndpoint(endpoint); !ok || info.Service != service {
			return Flow{}, ErrFlow
		}
	}
	run := map[Service]func(context.Context, *flow, Info) error{Claude: m.claudeSignIn, Gemini: m.geminiSignIn, OpenRouter: m.openRouterSignIn}[service]
	if run == nil {
		run = m.openCodeSignIn
	}
	m.mu.Lock()
	var old *flow
	for id, f := range m.flows {
		v := f.snapshot()
		if v.Phase.over() {
			if m.now().Sub(f.ended) > flowKeep {
				delete(m.flows, id)
			}
			continue
		}
		if v.Service == service {
			if f.owner != owner {
				m.mu.Unlock()
				return Flow{}, ErrBusy
			}
			old = f
		}
	}
	life, cancel := context.WithTimeout(context.WithoutCancel(ctx), flowLife)
	f := &flow{owner: owner, cancel: cancel, codes: make(chan string, 1), now: m.now,
		view: Flow{ID: rand.Text(), Service: service, Phase: Starting, ExpiresAt: m.now().Add(flowLife).UTC()}}
	if m.flows == nil {
		m.flows = map[string]*flow{}
	}
	m.flows[f.view.ID] = f
	// One sign-in per service touches its accounts at a time: a new one waits until the one
	// before it has been kept or taken back.
	if m.turns == nil {
		m.turns = map[Service]chan struct{}{}
	}
	before, done := m.turns[service], make(chan struct{})
	m.turns[service] = done
	m.mu.Unlock()
	if old != nil {
		old.end(Cancelled, "Replaced by a newer sign-in.")
	}
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		err := life.Err()
		if err == nil {
			err = run(life, f, info)
		}
		if err == nil {
			f.set(func(v *Flow) { v.Phase, v.URL, v.Code, v.Paste = Verifying, "", "", false })
			err = m.prove(life, f, info, ready)
		}
		if err != nil {
			m.drop(life, f)
		}
		var shown failure
		switch {
		case err == nil:
			f.end(Succeeded, "")
		case errors.Is(life.Err(), context.DeadlineExceeded):
			f.end(Expired, "The sign-in took too long. Start again.")
		case errors.As(err, &shown):
			f.end(Failed, string(shown))
		case errors.Is(err, ErrDownload):
			f.end(Failed, "Togavsu could not download "+info.Through+". Check this server's internet connection, then try again.")
		default:
			m.logger().Warn("sign-in failed", "service", service, "error", err)
			f.end(Failed, info.Name+" sign-in did not finish. Start again.")
		}
	}()
	return f.snapshot(), nil
}

// prove lets ready try the new account, then puts it to use.
func (m *Manager) prove(ctx context.Context, f *flow, info Info, ready Ready) error {
	try := ctx
	if f.account != nil {
		try = context.WithValue(ctx, stagedKey{}, *f.account)
	}
	id, err := ready(try, info, f.secret, f.keep)
	if err == nil {
		err = f.keep()
	}
	if err != nil {
		return err
	}
	if f.account != nil {
		err = m.useAccount(*f.account)
	} else if f.settle != nil {
		err = f.settle(context.WithoutCancel(ctx), true)
	}
	if err == nil {
		f.set(func(v *Flow) { v.ConnectionID = id })
	}
	return err
}

// drop takes back a sign-in that did not finish.
func (m *Manager) drop(ctx context.Context, f *flow) {
	if f.account != nil {
		_ = os.RemoveAll(f.account.dir)
	}
	if f.settle != nil {
		if err := f.settle(context.WithoutCancel(ctx), false); err != nil {
			m.logger().Warn("take back an unfinished sign-in", "service", f.view.Service, "error", err)
		}
	}
}

func (m *Manager) find(id, owner string) (*flow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.flows[id]
	if f == nil || f.owner != owner {
		return nil, ErrFlow
	}
	return f, nil
}

// SignInStatus reads a sign-in; only the person who started it can.
func (m *Manager) SignInStatus(id, owner string) (Flow, error) {
	f, err := m.find(id, owner)
	if err != nil {
		return Flow{}, err
	}
	return f.snapshot(), nil
}

// SubmitCode hands the pasted code to the program that asked for it. It is kept nowhere.
func (m *Manager) SubmitCode(id, owner, code string) (Flow, error) {
	f, err := m.find(id, owner)
	if err != nil {
		return Flow{}, err
	}
	code = strings.TrimSpace(code)
	if code == "" || len(code) > maxCode || strings.ContainsAny(code, "\r\n\x00") {
		return Flow{}, failure("Paste the whole code from the sign-in page.")
	}
	if v := f.snapshot(); v.Phase != Waiting || !v.Paste {
		return Flow{}, ErrFlow
	}
	select {
	case f.codes <- code:
		f.set(func(v *Flow) { v.Phase, v.Paste = Verifying, false })
	default:
	}
	return f.snapshot(), nil
}

// CancelSignIn stops a sign-in.
func (m *Manager) CancelSignIn(id, owner string) error {
	f, err := m.find(id, owner)
	if err != nil {
		return err
	}
	f.end(Cancelled, "Sign-in cancelled.")
	return nil
}

// Message returns the words of an error that may be shown to a person.
func Message(err error) (string, bool) {
	var shown failure
	if errors.As(err, &shown) {
		return string(shown), true
	}
	for _, known := range []error{ErrSignedOut, ErrRefused, ErrPart, ErrBusy, ErrFlow, ErrDownload} {
		if errors.Is(err, known) {
			text := known.Error()
			return strings.ToUpper(text[:1]) + text[1:] + ".", true
		}
	}
	return "", false
}

// trusted returns a sign-in address when it is https on one of the provider's own hosts.
func trusted(raw string, hosts ...string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return u.String(), true
		}
	}
	return "", false
}
