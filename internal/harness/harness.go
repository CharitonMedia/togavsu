// Package harness runs the providers' own sign-in programs, so a person signs in on the
// provider's website and the models of that account can be used in Togavsu:
//
//   - OpenCode, which also signs in ChatGPT, Grok, GitHub Copilot and OpenCode accounts
//   - Claude Code, for Claude
//   - Antigravity, for Gemini
//
// Every program is a pinned, checksummed release that is downloaded the first time it is
// needed. It runs without tools: it answers one request and cannot read files, run commands
// or change anything. Where the kernel allows it, it is also confined to its own folder.
//
// The sign-in state machine follows T3 Code (MIT) and OpenMausBot (Apache-2.0); see
// third-party/harness/NOTICE.
package harness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Service is one thing a person can sign in to.
type Service string

const (
	Claude   Service = "claude"
	Gemini   Service = "gemini"
	ChatGPT  Service = "chatgpt"
	Grok     Service = "grok"
	OpenCode Service = "opencode"
	Copilot  Service = "copilot"
	// OpenRouter needs no program: its website makes a key for Togavsu.
	OpenRouter Service = "openrouter"
)

// Endpoints name what a saved connection talks to. An OpenCode endpoint is the prefix and
// OpenCode's own provider ID.
const (
	ClaudeEndpoint   = "claude-code"
	GeminiEndpoint   = "antigravity"
	openCodeEndpoint = "opencode."
)

// One service can hold several accounts. The first has the service's own endpoint; the
// second ends in _2, and so on. Each keeps its sign-in apart from the others.
var accountMark = regexp.MustCompile(`_[0-9]+$`)

// Account names the endpoint of a service's nth account.
func (i Info) Account(n int) string {
	if n <= domain.HarnessFirstAccount {
		return i.Endpoint
	}
	return fmt.Sprintf("%s_%d", i.Endpoint, n)
}

// cut splits an endpoint into the service's own and the account's mark.
func cut(endpoint string) (string, string) {
	mark := accountMark.FindString(endpoint)
	return strings.TrimSuffix(endpoint, mark), mark
}

// Info describes a sign-in service on screen.
type Info struct {
	Service  Service `json:"id"`
	Name     string  `json:"name"`
	Through  string  `json:"through"`
	Endpoint string  `json:"-"`
	method   string  // OpenCode's sign-in method
}

// Services lists the sign-ins in the order the screen shows them.
func Services() []Info {
	return []Info{
		{Service: Gemini, Name: "Gemini", Through: "Antigravity", Endpoint: GeminiEndpoint},
		{Service: Claude, Name: "Claude", Through: "Claude Code", Endpoint: ClaudeEndpoint},
		{Service: ChatGPT, Name: "ChatGPT", Through: "Codex, in OpenCode", Endpoint: openCodeEndpoint + "openai", method: "chatgpt-headless"},
		{Service: Grok, Name: "Grok", Through: "OpenCode", Endpoint: openCodeEndpoint + "xai", method: "device"},
		{Service: OpenCode, Name: "OpenCode", Through: "OpenCode", Endpoint: openCodeEndpoint + "opencode", method: "device"},
		{Service: Copilot, Name: "GitHub Copilot", Through: "OpenCode", Endpoint: openCodeEndpoint + "github-copilot", method: "device"},
		{Service: OpenRouter, Name: "OpenRouter"},
	}
}

// Lookup finds a sign-in service.
func Lookup(s Service) (Info, bool) {
	for _, info := range Services() {
		if info.Service == s {
			return info, true
		}
	}
	return Info{}, false
}

// ForEndpoint finds the service that a saved connection was made with, with the endpoint of
// that connection's account.
func ForEndpoint(endpoint string) (Info, bool) {
	own, _ := cut(endpoint)
	for _, info := range Services() {
		if info.Endpoint == own && own != "" {
			info.Endpoint = endpoint
			return info, true
		}
	}
	return Info{}, false
}

var (
	// ErrSignedOut means the account is no longer signed in.
	ErrSignedOut = errors.New("this account is signed out; sign in again")
	// ErrRefused means the program answered with a failure instead of text.
	ErrRefused = errors.New("the model did not answer")
	// ErrPart means the model cannot take this kind of file.
	ErrPart = errors.New("this connection cannot read that kind of file")
	// ErrBusy means another sign-in to the same service is running.
	ErrBusy = errors.New("a sign-in to this service is already running")
	// ErrFlow means the sign-in is not there any more.
	ErrFlow = errors.New("this sign-in is no longer active; start again")
)

// Model is one model an account offers.
type Model struct {
	ID      string
	Name    string
	Efforts []string
	// Speech marks a model that turns recordings into text, and does nothing else.
	Speech bool
	// Decision marks a model that picks one of the choices it is given, and says how sure it is.
	Decision bool
}

// Part is text, or a file when Data is set.
type Part struct {
	Text      string
	MediaType string
	Name      string
	Data      []byte
}

// Request is one question. It carries no history of its own and leaves none behind.
type Request struct {
	Model  string
	Effort string
	System string
	Parts  []Part
	// Sending runs right before the request leaves. An error stops it.
	Sending func(context.Context) error
	// Settings are what the model is asked to work with. See Controls.
	Settings Settings
	// Words, when set, gets each piece of the answer as the program hands it over. The
	// reply still holds the whole answer.
	Words func(string)
}

// said passes on a piece of a running answer.
func (r Request) said(piece string) {
	if r.Words != nil && piece != "" {
		r.Words(piece)
	}
}

// Reply is the model's answer.
type Reply struct {
	Text         string
	InputTokens  int
	OutputTokens int
}

// Vault keeps the sign-ins that OpenCode holds. The core seals them in its settings. Each
// mark has a list of its own: "" for every service's first account, "_2" for the second.
type Vault interface {
	Load(ctx context.Context, mark string) ([]byte, error)
	Save(ctx context.Context, mark string, value []byte) error
}

// Manager owns the programs, their folders and the running sign-ins.
type Manager struct {
	// Dir holds the programs and the Claude and Gemini sign-ins.
	Dir   string
	HTTP  *http.Client
	Vault Vault
	Log   *slog.Logger
	// Confine is the command that confines a program (core harness-exec). Empty runs the
	// program directly.
	Confine []string
	// Programs replaces a pinned program with a local one, for tests.
	Programs map[string]string
	// Network is what a program needs from the server to reach the internet, such as a
	// proxy. Nothing else of the server's own environment reaches one.
	Network []string
	// Env adds variables to every program, for tests.
	Env []string
	Now func() time.Time

	mu       sync.Mutex
	flows    map[string]*flow
	turns    map[Service]chan struct{} // the end of each service's latest sign-in
	installs map[string]*install
	// whoseAsked holds the endpoints that AskWhose has handled.
	whoseAsked map[string]bool
	servers    map[string]*server // OpenCode, one for each account mark
	hears      map[string]bool    // the Grok accounts, by mark, that may transcribe
	// gemini guards the saved Google token while a run copies or renews it.
	gemini sync.RWMutex
	// aheadMu guards the Gemini conversations that were started ahead of their question.
	aheadMu    sync.Mutex
	ahead      map[string]*opened
	starting   map[string]bool
	aheadRound int
	runDir     string
	runLock    *os.File
	closed     bool
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) logger() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.New(slog.DiscardHandler)
}

// folder makes a private folder below Dir.
func (m *Manager) folder(parts ...string) (string, error) {
	path := filepath.Join(append([]string{m.Dir}, parts...)...)
	return path, os.MkdirAll(path, 0o700)
}

// scratch makes a folder for one run; remove it when the run ends.
func (m *Manager) scratch() (string, error) {
	base, err := m.runs()
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "run-")
}

var errClosed = errors.New("the server is stopping")

// Close stops the programs and every sign-in. Nothing starts after it.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	flows := make([]*flow, 0, len(m.flows))
	for _, f := range m.flows {
		flows = append(flows, f)
	}
	m.mu.Unlock()
	for _, f := range flows {
		f.end(Cancelled, "The server stopped. Start again.")
	}
	m.dropAhead()
	m.mu.Lock()
	servers := slices.Collect(maps.Values(m.servers))
	m.mu.Unlock()
	for _, s := range servers {
		s.stop()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runDir != "" {
		_ = os.RemoveAll(m.runDir)
		_ = m.runLock.Close()
	}
}

// Known reports whether a saved connection can name this endpoint.
func Known(endpoint string) bool {
	own, _ := cut(endpoint)
	id, ok := strings.CutPrefix(own, openCodeEndpoint)
	return own == ClaudeEndpoint || own == GeminiEndpoint || ok && id != ""
}

// Models lists what the signed-in account offers.
func (m *Manager) Models(ctx context.Context, endpoint string) ([]Model, error) {
	own, mark := cut(endpoint)
	switch own {
	case ClaudeEndpoint:
		return m.claudeModels(ctx, claudeAccounts+mark)
	case GeminiEndpoint:
		return m.geminiModels(ctx, geminiAccounts+mark)
	}
	if id, ok := strings.CutPrefix(own, openCodeEndpoint); ok && id != "" {
		models, err := m.openCodeModels(ctx, mark, id)
		if err == nil && id == grokProvider {
			models = m.addSpeech(ctx, mark, models)
		}
		return models, err
	}
	return nil, ErrSignedOut
}

// Call asks one question.
func (m *Manager) Call(ctx context.Context, endpoint string, req Request) (Reply, error) {
	own, mark := cut(endpoint)
	switch own {
	case ClaudeEndpoint:
		return m.claudeCall(ctx, claudeAccounts+mark, req)
	case GeminiEndpoint:
		return m.geminiCall(ctx, geminiAccounts+mark, req)
	}
	if id, ok := strings.CutPrefix(own, openCodeEndpoint); ok && id != "" {
		return m.openCodeCall(ctx, mark, id, req)
	}
	return Reply{}, ErrSignedOut
}

// SignOut removes the account from this server.
func (m *Manager) SignOut(ctx context.Context, endpoint string) error {
	own, mark := cut(endpoint)
	switch own {
	case ClaudeEndpoint:
		return m.claudeSignOut(ctx, claudeAccounts+mark)
	case GeminiEndpoint:
		return m.geminiSignOut(geminiAccounts + mark)
	}
	if id, ok := strings.CutPrefix(own, openCodeEndpoint); ok && id != "" {
		return m.openCodeSignOut(ctx, mark, id)
	}
	return nil
}

func (r Request) sending(ctx context.Context) error {
	if r.Sending == nil {
		return nil
	}
	return r.Sending(ctx)
}

// efforts maps a program's own names to the ones Togavsu shows.
func efforts(raw []string) []string {
	known := map[string]bool{"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if known[v] {
			out = append(out, v)
		}
	}
	return out
}
