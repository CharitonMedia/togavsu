package harness

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// OpenCode runs as one small server on this machine's loopback address, behind a random
// password. It keeps everything in memory: the sign-ins are sealed in Togavsu's settings,
// and questions and answers are never written to disk.

const (
	openCodeIdle  = domain.HarnessIdle
	openCodeStart = domain.HarnessStart
	openCodeAgent = "togavsu"
	// openCodeSettings leaves the model no tools at all.
	openCodeSettings = `{
  "autoupdate": false,
  "share": "disabled",
  "default_agent": "togavsu",
  "agents": {
    "togavsu": {
      "mode": "primary",
      "system": "Follow the instructions and answer the message.",
      "permissions": [{"action": "*", "resource": "*", "effect": "deny"}]
    }
  }
}`
	maxInstructions = 32 << 10
	// openCodeHand gives the model our instructions word for word and the settings of one
	// call. OpenCode has no field for either: it wraps instructions in a description of its
	// own working folder, and sets only the length of an answer.
	openCodeHand = `export default {
  id: "togavsu",
  setup: async (ctx) => {
    await ctx.session.hook("context", (event) => {
      for (const part of event.system) {
        const ours = (part.metadata?.experimental?.instructions ?? []).find((entry) => entry.key.endsWith("togavsu"))
        const text = /<context key="togavsu">\n([^]*)\n<\/context>/.exec(ours?.text ?? "")?.[1]
        if (text) {
          event.system = [{ type: "text", text }]
          break
        }
      }
      const asked = event.messages.findLast((message) => message.role === "user")?.metadata?.settings
      if (asked) Object.assign(event.options, asked)
    })
  },
}
`
)

var (
	openCodeCode  = regexp.MustCompile(`(?i)code: ?([A-Z0-9]{3,12}(?:-[A-Z0-9]{2,12})*)`)
	openCodeHosts = map[Service][]string{
		ChatGPT:  {"openai.com", "chatgpt.com"},
		Grok:     {"x.ai", "grok.com"},
		OpenCode: {"opencode.ai"},
		Copilot:  {"github.com"},
	}
)

// server is the running OpenCode. mu guards it; seal keeps one save of the sign-ins at a
// time, so an older list never overwrites a newer one.
type server struct {
	mark  string // the accounts it holds, see Vault
	mu    sync.Mutex
	seal  sync.Mutex
	p     *process
	dir   string
	at    openCodeAPI
	saved [sha256.Size]byte
	// trial holds, for each provider with a sign-in under way, the accounts from before it.
	// Only those are saved until the new account has proven itself.
	trial map[string][]openCodeCredential
	users int
	idle  *time.Timer
	// asked holds the tokens whose account the provider was asked for.
	asked map[[sha256.Size]byte]bool
}

// serverFor returns the OpenCode that holds the accounts with this mark.
func (m *Manager) serverFor(mark string) *server {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[mark]
	if s == nil {
		s = &server{mark: mark}
		if m.servers == nil {
			m.servers = map[string]*server{}
		}
		m.servers[mark] = s
	}
	return s
}

// openCodeAPI is where one started server answers. A restarted one has another password.
type openCodeAPI struct{ base, password string }

func (s *server) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *server) stopLocked() {
	if s.idle != nil {
		s.idle.Stop()
	}
	if s.p != nil {
		s.p.stop()
		_ = os.RemoveAll(s.dir)
		s.p = nil
	}
}

func (s *server) alive() bool {
	if s.p == nil {
		return false
	}
	select {
	case <-s.p.done:
		return false
	default:
		return true
	}
}

// openCode hands a running server to use and keeps it up while anyone uses it.
func (m *Manager) openCode(ctx context.Context, mark string, use func(openCodeAPI) error) error {
	// Fetch the program first: a long download must not hold the lock.
	program, err := m.program(ctx, programOpenCode)
	if err != nil {
		return err
	}
	s := m.serverFor(mark)
	s.mu.Lock()
	if !s.alive() {
		s.stopLocked()
		if err := m.startOpenCode(ctx, s, program); err != nil {
			s.stopLocked()
			s.mu.Unlock()
			return err
		}
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	s.users++
	at := s.at
	s.mu.Unlock()
	err = use(at)
	m.nameOpenCode(context.WithoutCancel(ctx), s, at)
	if serr := m.sealOpenCode(context.WithoutCancel(ctx), s, at); serr != nil {
		m.logger().Error("save OpenCode sign-ins", "error", serr)
	}
	s.mu.Lock()
	s.users--
	if s.users == 0 {
		s.idle = time.AfterFunc(openCodeIdle, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.users == 0 {
				s.stopLocked()
			}
		})
	}
	s.mu.Unlock()
	return err
}

// startOpenCode runs with s.mu held. Nobody sees the server before its sign-ins are back.
func (m *Manager) startOpenCode(ctx context.Context, s *server, program string) error {
	var err error
	if s.dir, err = m.scratch(); err != nil {
		return err
	}
	work, config := filepath.Join(s.dir, "work"), filepath.Join(s.dir, ".config", "opencode")
	if err := errors.Join(os.MkdirAll(work, 0o700), os.MkdirAll(config, 0o700)); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(config, "opencode.jsonc"), []byte(openCodeSettings), 0o600); err != nil {
		return err
	}
	hands := filepath.Join(config, "plugins")
	if err := errors.Join(os.MkdirAll(hands, 0o700), os.WriteFile(filepath.Join(hands, "togavsu.js"), []byte(openCodeHand), 0o600)); err != nil {
		return err
	}
	s.at = openCodeAPI{password: rand.Text()}
	p, err := m.start(program, []string{"serve", "--hostname", "127.0.0.1", "--port", "0"}, work, []string{s.dir},
		"HOME="+s.dir, "OPENCODE_DB=:memory:", "OPENCODE_SERVER_PASSWORD="+s.at.password)
	if err != nil {
		return err
	}
	s.p = p
	address := make(chan string, 1)
	go func() {
		defer close(address)
		lines := bufio.NewScanner(p.stdout)
		for sent := false; lines.Scan(); {
			if _, at, ok := strings.Cut(lines.Text(), "listening on "); ok && !sent {
				sent = true
				address <- strings.TrimSpace(at)
			}
		}
	}()
	select {
	case at, ok := <-address:
		if !ok || !strings.HasPrefix(at, "http://127.0.0.1:") {
			return errors.New("opencode did not start: " + p.failure())
		}
		s.at.base = at
	case <-time.After(openCodeStart):
		return errors.New("opencode did not start in time")
	case <-ctx.Done():
		return ctx.Err()
	}
	if m.Vault == nil {
		return nil
	}
	raw, err := m.Vault.Load(ctx, s.mark)
	if err != nil {
		return err
	}
	s.saved = sha256.Sum256(raw)
	if len(raw) == 0 {
		return nil
	}
	var saved []openCodeCredential
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	for _, c := range saved {
		if err := s.at.add(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

type openCodeCredential struct {
	ID          string          `json:"id"`
	Integration string          `json:"integrationID"`
	Label       string          `json:"label"`
	Active      bool            `json:"active"`
	Value       json.RawMessage `json:"value"`
}

func (s openCodeAPI) add(ctx context.Context, c openCodeCredential) error {
	return s.api(ctx, http.MethodPost, "/api/credential", map[string]any{"id": c.ID, "integrationID": c.Integration, "label": c.Label, "value": c.Value, "activate": c.Active}, nil)
}

func (s openCodeAPI) remove(ctx context.Context, c openCodeCredential) error {
	return s.api(ctx, http.MethodDelete, "/api/credential/"+url.PathEscape(c.ID), nil, nil)
}

func (s openCodeAPI) credentials(ctx context.Context) ([]openCodeCredential, error) {
	var out struct {
		Data []openCodeCredential `json:"data"`
	}
	err := s.api(ctx, http.MethodGet, "/api/credential", nil, &out)
	return out.Data, err
}

// proven leaves out accounts whose sign-in is still under way, and keeps the older ones as
// they were. s.seal is held.
func (s *server) proven(list []openCodeCredential) []openCodeCredential {
	out := make([]openCodeCredential, 0, len(list))
	for _, c := range list {
		if before, under := s.trial[c.Integration]; under {
			at := slices.IndexFunc(before, func(b openCodeCredential) bool { return b.ID == c.ID })
			if at < 0 {
				continue
			}
			c.Active = before[at].Active
		}
		out = append(out, c)
	}
	return out
}

// try starts or ends a provider's trial.
func (s *server) try(provider string, before []openCodeCredential, on bool) {
	s.seal.Lock()
	defer s.seal.Unlock()
	if !on {
		delete(s.trial, provider)
		return
	}
	if s.trial == nil {
		s.trial = map[string][]openCodeCredential{}
	}
	s.trial[provider] = before
}

// sealOpenCode saves the sign-ins when one was added, renewed or removed.
func (m *Manager) sealOpenCode(ctx context.Context, s *server, at openCodeAPI) error {
	if m.Vault == nil {
		return nil
	}
	s.seal.Lock()
	defer s.seal.Unlock()
	ctx, cancel := context.WithTimeout(ctx, domain.HarnessKeyWait)
	defer cancel()
	list, err := at.credentials(ctx)
	if err != nil {
		return err
	}
	list = s.proven(list)
	raw := []byte{}
	if len(list) > 0 {
		if raw, err = json.Marshal(list); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256(raw)
	if sum == s.saved || s.at != at {
		return nil
	}
	if err := m.Vault.Save(ctx, s.mark, raw); err != nil {
		return err
	}
	s.saved = sum
	return nil
}

type apiError struct {
	Status  int
	Tag     string `json:"_tag"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("opencode %d %s: %s", e.Status, e.Tag, brief(e.Message))
}

// loopback never uses a proxy: the server is on this machine.
var loopback = &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: domain.HarnessLocalIdleConns}}

func (s openCodeAPI) api(ctx context.Context, method, path string, body, result any) error {
	var in io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, in)
	if err != nil {
		return err
	}
	req.SetBasicAuth("opencode", s.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := loopback.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLineBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		out := &apiError{}
		_ = json.Unmarshal(raw, out)
		out.Status = resp.StatusCode
		return out
	}
	if result == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, result)
}

// words passes on the pieces of one session's answer as the server hears them. It returns
// once the server listens, so no piece is missed. An answer doesn't depend on it: when the
// pieces can't be had, the whole text still comes at the end.
func (s openCodeAPI) words(ctx context.Context, session string, said func(string)) func() {
	ctx, stop := context.WithCancel(ctx)
	ready, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var once sync.Once
		defer once.Do(func() { close(ready) })
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/api/event?types=session.text.delta", nil)
		if err != nil {
			return
		}
		req.SetBasicAuth("opencode", s.password)
		resp, err := loopback.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_ = Events(resp.Body, func(data []byte) error {
			once.Do(func() { close(ready) }) // the first event only says that the server listens
			var event struct {
				Type string `json:"type"`
				Data struct {
					Session string `json:"sessionID"`
					Delta   string `json:"delta"`
				} `json:"data"`
			}
			if json.Unmarshal(data, &event) == nil && event.Type == "session.text.delta" && event.Data.Session == session {
				said(event.Data.Delta)
			}
			return nil
		})
	}()
	select {
	case <-ready:
	case <-ctx.Done():
	}
	return func() {
		stop()
		<-done
	}
}

// begin starts a sign-in. A server that has just started can fail its first one, so a
// server error is tried again; a refusal is not.
func (s openCodeAPI) begin(ctx context.Context, path, method string, result any) error {
	for try := domain.HarnessBeginTries; ; try-- {
		err := s.api(ctx, http.MethodPost, path, map[string]any{"methodID": method}, result)
		var failed *apiError
		if !errors.As(err, &failed) || failed.Status < http.StatusInternalServerError || try <= 1 {
			return err
		}
		select {
		case <-time.After(domain.HarnessListPause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *Manager) openCodeSignIn(ctx context.Context, f *flow, info Info) error {
	own, mark := cut(info.Endpoint)
	provider, held := strings.TrimPrefix(own, openCodeEndpoint), m.serverFor(mark)
	root := "/api/integration/" + url.PathEscape(provider) + "/connect/oauth"
	return m.openCode(ctx, mark, func(s openCodeAPI) error {
		before, err := s.credentials(ctx)
		if err != nil {
			return err
		}
		before = slices.DeleteFunc(before, func(c openCodeCredential) bool { return c.Integration != provider })
		held.try(provider, before, true)
		f.settle = func(ctx context.Context, keep bool) error { return m.settleOpenCode(ctx, held, provider, before, keep) }
		var try struct {
			Data struct {
				ID           string `json:"attemptID"`
				URL          string `json:"url"`
				Instructions string `json:"instructions"`
				Mode         string `json:"mode"`
			} `json:"data"`
		}
		if err := s.begin(ctx, root, info.method, &try); err != nil {
			m.logger().Warn("start sign-in", "service", info.Service, "error", err)
			return failure(info.Name + " could not start the sign-in. Check this server's internet connection, then try again.")
		}
		attempt := root + "/" + url.PathEscape(try.Data.ID)
		finished := false
		defer func() {
			if !finished {
				stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
				defer cancel()
				_ = s.api(stop, http.MethodDelete, attempt, nil, nil)
			}
		}()
		link, ok := trusted(try.Data.URL, openCodeHosts[info.Service]...)
		if !ok {
			return errors.New("the sign-in address is not the provider's own")
		}
		code := ""
		if found := openCodeCode.FindStringSubmatch(try.Data.Instructions); found != nil {
			code = found[1]
		}
		f.waiting(link, code, try.Data.Mode == "code")
		for {
			select {
			case pasted := <-f.codes:
				if err := s.api(ctx, http.MethodPost, attempt+"/complete", map[string]any{"code": pasted}, nil); err != nil {
					return failure(info.Name + " did not accept that code. Start again.")
				}
			case <-time.After(pollEvery):
			case <-ctx.Done():
				return ctx.Err()
			}
			var state struct {
				Data struct {
					Status  string `json:"status"`
					Message string `json:"message"`
				} `json:"data"`
			}
			if err := s.api(ctx, http.MethodGet, attempt, nil, &state); err != nil {
				return err
			}
			switch state.Data.Status {
			case "complete":
				finished = true
				return nil
			case "failed":
				finished = true
				m.logger().Warn("sign-in failed", "service", info.Service, "detail", brief(state.Data.Message))
				return failure(info.Name + " did not finish the sign-in. Start again.")
			case "expired":
				finished = true
				return failure("That sign-in link expired. Start again.")
			}
		}
	})
}

// settleOpenCode leaves one account per service: the new one when it is kept, otherwise
// what was there before the sign-in. The result is saved before it counts.
func (m *Manager) settleOpenCode(ctx context.Context, held *server, provider string, before []openCodeCredential, keep bool) error {
	ctx, cancel := context.WithTimeout(ctx, openCodeStart)
	defer cancel()
	return m.openCode(ctx, held.mark, func(s openCodeAPI) error {
		list, err := s.credentials(ctx)
		if err != nil {
			return err
		}
		var older, newer []openCodeCredential
		for _, c := range list {
			switch {
			case c.Integration != provider:
			case slices.ContainsFunc(before, func(b openCodeCredential) bool { return b.ID == c.ID }):
				older = append(older, c)
			default:
				newer = append(newer, c)
			}
		}
		if keep {
			if len(newer) == 0 {
				return errors.New("the new sign-in is gone")
			}
			// Save the new account while the older one is still there to fall back on.
			held.try(provider, nil, false)
			if err := m.sealOpenCode(ctx, held, s); err != nil {
				held.try(provider, before, true)
				return err
			}
			for _, c := range older {
				if err := s.remove(ctx, c); err != nil {
					m.logger().Warn("remove the older sign-in", "provider", provider, "error", err)
				}
			}
			return nil
		}
		for _, c := range newer {
			if err := s.remove(ctx, c); err != nil {
				return err
			}
		}
		if len(newer) > 0 {
			for _, c := range older {
				// Adding it again makes it the one in use, if it was.
				c.Active = slices.ContainsFunc(before, func(b openCodeCredential) bool { return b.ID == c.ID && b.Active })
				if err := errors.Join(s.remove(ctx, c), s.add(ctx, c)); err != nil {
					return err
				}
			}
		}
		held.try(provider, nil, false)
		return nil
	})
}

func (m *Manager) openCodeSignOut(ctx context.Context, mark, provider string) error {
	return m.openCode(ctx, mark, func(s openCodeAPI) error {
		list, err := s.credentials(ctx)
		if err != nil {
			return err
		}
		for _, c := range list {
			if c.Integration == provider {
				if err := s.remove(ctx, c); err != nil {
					return err
				}
			}
		}
		return m.sealOpenCode(ctx, m.serverFor(mark), s)
	})
}

// names returns what OpenCode calls its providers.
func (s openCodeAPI) names(ctx context.Context) map[string]string {
	var got struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	out := map[string]string{}
	if s.api(ctx, http.MethodGet, "/api/provider", nil, &got) == nil {
		for _, v := range got.Data {
			out[v.ID] = v.Name
		}
	}
	return out
}

// trouble returns what OpenCode says is wrong with the account of provider, if anything.
func (s openCodeAPI) trouble(ctx context.Context, provider string) string {
	var got struct {
		Data struct {
			Connections []struct {
				Status struct {
					Message string `json:"message"`
				} `json:"status"`
			} `json:"connections"`
		} `json:"data"`
	}
	if s.api(ctx, http.MethodGet, "/api/integration/"+url.PathEscape(provider), nil, &got) == nil {
		for _, c := range got.Data.Connections {
			if c.Status.Message != "" {
				return brief(c.Status.Message)
			}
		}
	}
	return "it reports no problem"
}

// ownProvider is OpenCode's own service. Its account can also bring other providers with it,
// such as an OpenCode Go plan or what a workspace set up; their models carry the provider's
// name in front, see routed.
const ownProvider = "opencode"

// brings reports whether an account of provider is what offers a model of other.
func (m *Manager) brings(provider, other string) bool {
	if other == provider {
		return true
	}
	return provider == ownProvider && other != "" && !slices.ContainsFunc(Services(), func(i Info) bool { return i.Endpoint == openCodeEndpoint+other })
}

// routed returns the provider and the model that a listed name stands for.
func (m *Manager) routed(provider, model string) (string, string) {
	if other, id, ok := strings.Cut(model, "/"); ok && provider == ownProvider && m.brings(provider, other) {
		return other, id
	}
	return provider, model
}

func (m *Manager) openCodeModels(ctx context.Context, mark, provider string) ([]Model, error) {
	var out []Model
	err := m.openCode(ctx, mark, func(s openCodeAPI) error {
		list, err := s.credentials(ctx)
		if err != nil {
			return err
		}
		signedIn := false
		for _, c := range list {
			signedIn = signedIn || c.Integration == provider
		}
		if !signedIn && len(m.Env) == 0 {
			return ErrSignedOut
		}
		// The list fills in shortly after the server starts or an account is added. For a moment
		// it holds every model of the provider, then only the ones this account may use, so wait
		// until it stays the same. OpenCode's own list starts with only the free models, for as
		// long as the account's settings take to arrive.
		var before []Model
		names := map[string]string{}
		for try, same := int(0), int(0); ; try++ {
			var got struct {
				Data []struct {
					ID       string `json:"id"`
					Provider string `json:"providerID"`
					Name     string `json:"name"`
					Enabled  bool   `json:"enabled"`
					Type     string `json:"type"`
					Cost     []struct {
						Input float64 `json:"input"`
					} `json:"cost"`
					Variants []struct {
						ID string `json:"id"`
					} `json:"variants"`
				} `json:"data"`
			}
			if err := s.api(ctx, http.MethodGet, "/api/model?types=chat&types=decision&types=transcription", nil, &got); err != nil {
				return err
			}
			if provider == ownProvider {
				names = s.names(ctx)
			}
			out = out[:0]
			onlyFree := provider == ownProvider
			for _, v := range got.Data {
				speech := v.Type == "transcription"
				// OpenCode passes on when things were said from Whisper models alone.
				if !v.Enabled || !m.brings(provider, v.Provider) || speech && !strings.HasPrefix(v.ID, "whisper-") {
					continue
				}
				for _, c := range v.Cost {
					onlyFree = onlyFree && c.Input <= 0
				}
				if v.Provider != provider {
					onlyFree = false
					v.ID, v.Name = v.Provider+"/"+v.ID, cmp.Or(v.Name, v.ID)+" ("+cmp.Or(names[v.Provider], v.Provider)+")"
				}
				levels := make([]string, 0, len(v.Variants))
				for _, l := range v.Variants {
					levels = append(levels, l.ID)
				}
				out = append(out, Model{ID: v.ID, Name: v.Name, Efforts: efforts(levels), Speech: speech, Decision: v.Type == "decision"})
			}
			if len(out) > 0 && reflect.DeepEqual(out, before) {
				same++
			} else {
				same = 0
			}
			if same >= domain.HarnessListSteady && !onlyFree {
				return nil
			}
			if try >= domain.HarnessListTries && (!onlyFree || try >= domain.HarnessFreeTries) {
				if len(out) > 0 {
					if onlyFree {
						m.logger().Warn("this OpenCode account offers only free models", "models", len(out), "detail", s.trouble(ctx, provider))
					}
					return nil
				}
				return errors.New("opencode listed no models for " + provider)
			}
			before = slices.Clone(out)
			select {
			case <-time.After(domain.HarnessListPause):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	return out, err
}

func (m *Manager) openCodeCall(ctx context.Context, mark, provider string, req Request) (Reply, error) {
	var text strings.Builder
	system := req.System
	if len(system) > maxInstructions {
		text.WriteString(system + "\n\n")
		system = ""
	}
	files := []map[string]any{}
	for _, part := range req.Parts {
		if part.Data == nil {
			text.WriteString(part.Text + "\n")
			continue
		}
		if !strings.HasPrefix(part.MediaType, "image/") && part.MediaType != "application/pdf" {
			return Reply{}, ErrPart
		}
		files = append(files, map[string]any{"name": part.Name, "uri": "data:" + part.MediaType + ";base64," + base64.StdEncoding.EncodeToString(part.Data)})
	}
	var reply Reply
	err := m.openCode(ctx, mark, func(s openCodeAPI) error {
		from, id := m.routed(provider, req.Model)
		model := map[string]any{"providerID": from, "id": id}
		if req.Effort != "" && req.Effort != "auto" {
			model["variant"] = req.Effort
		}
		var session struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := s.api(ctx, http.MethodPost, "/api/session", map[string]any{"title": "Togavsu", "agent": openCodeAgent, "model": model}, &session); err != nil {
			return err
		}
		at := "/api/session/" + url.PathEscape(session.Data.ID)
		defer func() {
			end, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
			defer cancel()
			if ctx.Err() != nil {
				_ = s.api(end, http.MethodPost, at+"/interrupt", nil, nil)
			}
			_ = s.api(end, http.MethodDelete, at, nil, nil)
		}()
		experimental := "/api/experimental/session/" + url.PathEscape(session.Data.ID)
		if system != "" {
			if err := s.api(ctx, http.MethodPut, experimental+"/instructions/entries/togavsu", map[string]any{"value": system}, nil); err != nil {
				return err
			}
		}
		stopWords := func() {}
		if req.Words != nil {
			stopWords = s.words(ctx, session.Data.ID, req.said)
		}
		defer stopWords()
		if err := req.sending(ctx); err != nil {
			return err
		}
		if err := s.api(ctx, http.MethodPost, at+"/prompt", map[string]any{"text": text.String(), "files": files,
			"metadata": map[string]any{"settings": req.Settings.openCodeOptions()}}, nil); err != nil {
			return err
		}
		if err := s.api(ctx, http.MethodPost, experimental+"/wait", nil, nil); err != nil {
			return err
		}
		var messages struct {
			Data []struct {
				Type    string `json:"type"`
				Finish  string `json:"finish"`
				Outcome string `json:"outcome"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Error  *struct{ Message string } `json:"error"`
				Tokens struct {
					Input  int `json:"input"`
					Output int `json:"output"`
					Cache  struct {
						Read  int `json:"read"`
						Write int `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			} `json:"data"`
		}
		if err := s.api(ctx, http.MethodGet, at+"/message", nil, &messages); err != nil {
			return err
		}
		answered := false
		for _, v := range messages.Data {
			if v.Error != nil || v.Type == "idle" && v.Outcome != "succeeded" {
				detail := ""
				if v.Error != nil {
					detail = v.Error.Message
				}
				m.logger().Warn("opencode call failed", "provider", provider, "model", req.Model, "detail", brief(detail))
				return ErrRefused
			}
			if v.Type != "assistant" || answered {
				continue
			}
			answered = true // newest first
			var words strings.Builder
			for _, c := range v.Content {
				if c.Type == "text" {
					words.WriteString(c.Text)
				}
			}
			reply = Reply{Text: words.String(), InputTokens: v.Tokens.Input + v.Tokens.Cache.Read + v.Tokens.Cache.Write, OutputTokens: v.Tokens.Output}
		}
		if !answered {
			return ErrRefused
		}
		return nil
	})
	var refused *apiError
	if errors.As(err, &refused) {
		m.logger().Warn("opencode call failed", "provider", provider, "model", req.Model, "error", err)
		return Reply{}, ErrRefused
	}
	return reply, err
}
