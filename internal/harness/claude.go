package harness

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Claude signs in through the unmodified Claude Code program: it prints Anthropic's own
// sign-in link and reads the code that page shows. Togavsu never handles the account's token.

var (
	claudeHosts = []string{"claude.ai", "claude.com", "anthropic.com"}
	claudeCode  = regexp.MustCompile(`^[A-Za-z0-9_\-#.:]{8,}$`)
	shortCode   = regexp.MustCompile(`^[0-9]{1,8}$`)
	webAddress  = regexp.MustCompile(`https://\S+`)
)

const claudeAccounts = "claude"

func claudeEnv(home string) []string {
	return []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + home, "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
}

func (m *Manager) claudeSignedIn(ctx context.Context, program, home string) bool {
	out, _ := m.output(ctx, program, []string{"auth", "status", "--json"}, home, []string{home}, claudeEnv(home)...)
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	return json.Unmarshal(out, &status) == nil && status.LoggedIn
}

func (m *Manager) claudeSignIn(ctx context.Context, f *flow, info Info) error {
	program, err := m.program(ctx, programClaude)
	if err != nil {
		return err
	}
	_, mark := cut(info.Endpoint)
	home, err := m.newAccount(claudeAccounts + mark)
	if err != nil {
		return err
	}
	f.stage(staged{claudeAccounts + mark, home})
	p, err := m.start(program, []string{"auth", "login", "--claudeai"}, home, []string{home}, claudeEnv(home)...)
	if err != nil {
		return err
	}
	defer p.watch(ctx)()
	defer p.stop()
	link := make(chan string, 1)
	go func() {
		defer close(link)
		for lines := p.lines(); lines.Scan(); {
			if found, ok := trusted(strings.TrimRight(webAddress.FindString(plain(lines.Text())), "),.;"), claudeHosts...); ok {
				select {
				case link <- found:
				default:
				}
			}
		}
	}()
	select {
	case page, ok := <-link:
		if !ok {
			return errors.New("claude code showed no sign-in link: " + p.failure())
		}
		f.waiting(page, "", true)
	case <-time.After(codeWait):
		return errors.New("claude code showed no sign-in link in time")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case code := <-f.codes:
		if !claudeCode.MatchString(code) || shortCode.MatchString(code) {
			return failure("That is not the code from Claude's page. If Claude emailed you a short code, enter it on Claude's page first, then paste the longer code it shows here. Start again.")
		}
		if _, err := p.stdin.Write([]byte(code + "\n")); err != nil {
			return err
		}
	case <-p.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.done:
	case <-time.After(codeWait):
		return errors.New("claude code did not finish after the code")
	case <-ctx.Done():
		return ctx.Err()
	}
	if p.err != nil || !m.claudeSignedIn(ctx, program, home) {
		return failure("Claude did not accept that sign-in. Start again.")
	}
	return nil
}

func (m *Manager) claudeSignOut(ctx context.Context, account string) error {
	// Ask the program first, so the provider ends the session too, then remove what is left.
	if home, err := m.account(ctx, account); err == nil {
		if program, err := m.program(ctx, programClaude); err == nil {
			_, _ = m.output(ctx, program, []string{"auth", "logout"}, home, []string{home}, claudeEnv(home)...)
		}
	}
	return os.RemoveAll(filepath.Join(m.Dir, account))
}

const claudeSystem = "Answer the message."

// claudeArgs turns off tools, plugins, settings files and saved sessions.
var claudeArgs = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--tools", "",
	"--strict-mcp-config", "--setting-sources", "", "--disable-slash-commands", "--no-session-persistence"}

// claudeRun starts one conversation. The system text goes in a private file: a command line is
// open to every program on the machine, and this text can name clients.
func (m *Manager) claudeRun(ctx context.Context, account, system string, args ...string) (*process, func(), error) {
	program, err := m.program(ctx, programClaude)
	if err != nil {
		return nil, nil, err
	}
	home, err := m.account(ctx, account)
	if err != nil {
		return nil, nil, err
	}
	dir, err := m.scratch()
	if err != nil {
		return nil, nil, err
	}
	file := filepath.Join(dir, "system.txt")
	var p *process
	if err = os.WriteFile(file, []byte(system), 0o600); err == nil {
		p, err = m.start(program, slices.Concat(claudeArgs, []string{"--system-prompt-file", file}, args), dir, []string{home, dir}, claudeEnv(home)...)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	unwatch := p.watch(ctx)
	return p, func() {
		unwatch()
		p.stop()
		_ = os.RemoveAll(dir)
	}, nil
}

func (m *Manager) claudeModels(ctx context.Context, account string) ([]Model, error) {
	program, err := m.program(ctx, programClaude)
	if err != nil {
		return nil, err
	}
	home, err := m.account(ctx, account)
	if err != nil {
		return nil, err
	}
	if len(m.Env) == 0 && !m.claudeSignedIn(ctx, program, home) {
		return nil, ErrSignedOut
	}
	p, done, err := m.claudeRun(ctx, account, claudeSystem)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err := p.stdin.Write([]byte(`{"type":"control_request","request_id":"1","request":{"subtype":"initialize"}}` + "\n")); err != nil {
		return nil, err
	}
	for lines := p.lines(); lines.Scan(); {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				Response struct {
					Models []struct {
						Value    string   `json:"value"`
						Resolved string   `json:"resolvedModel"`
						Name     string   `json:"displayName"`
						Efforts  []string `json:"supportedEffortLevels"`
					} `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(lines.Bytes(), &msg) != nil || msg.Type != "control_response" {
			continue
		}
		out := make([]Model, 0, len(msg.Response.Response.Models))
		for _, v := range msg.Response.Response.Models {
			if v.Value == "default" {
				continue
			}
			name := v.Name
			if name != "" && !strings.HasPrefix(name, "Claude") {
				name = "Claude " + name
			}
			out = append(out, Model{ID: v.Value, Name: name, Efforts: efforts(v.Efforts)})
		}
		return out, nil
	}
	return nil, errors.New("claude code listed no models: " + p.failure())
}

func (m *Manager) claudeCall(ctx context.Context, account string, req Request) (Reply, error) {
	content := make([]map[string]any, 0, len(req.Parts))
	for _, part := range req.Parts {
		source := map[string]any{"type": "base64", "media_type": part.MediaType, "data": base64.StdEncoding.EncodeToString(part.Data)}
		switch {
		case part.Data == nil:
			content = append(content, map[string]any{"type": "text", "text": part.Text})
		case strings.HasPrefix(part.MediaType, "image/"):
			content = append(content, map[string]any{"type": "image", "source": source})
		case part.MediaType == "application/pdf":
			content = append(content, map[string]any{"type": "document", "source": source})
		default:
			return Reply{}, ErrPart
		}
	}
	question, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	if err != nil {
		return Reply{}, err
	}
	args := []string{"--model", req.Model}
	if req.Words != nil {
		args = append(args, "--include-partial-messages")
	}
	if req.Effort != "" && req.Effort != "auto" {
		args = append(args, "--effort", req.Effort)
	}
	p, done, err := m.claudeRun(ctx, account, cmp.Or(req.System, claudeSystem), args...)
	if err != nil {
		return Reply{}, err
	}
	defer done()
	if err := req.sending(ctx); err != nil {
		return Reply{}, err
	}
	// Reading and writing run side by side: a large file fills the pipe before the program
	// has read all of it.
	go func() {
		_, _ = p.stdin.Write(append(question, '\n'))
		_ = p.stdin.Close()
	}()
	for lines := p.lines(); lines.Scan(); {
		var msg struct {
			Type    string `json:"type"`
			Result  string `json:"result"`
			IsError bool   `json:"is_error"`
			Usage   struct {
				Input  int `json:"input_tokens"`
				Create int `json:"cache_creation_input_tokens"`
				Read   int `json:"cache_read_input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"usage"`
			Event struct {
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			} `json:"event"`
		}
		if json.Unmarshal(lines.Bytes(), &msg) != nil {
			continue
		}
		if msg.Type == "stream_event" && msg.Event.Delta.Type == "text_delta" {
			req.said(msg.Event.Delta.Text)
		}
		if msg.Type != "result" {
			continue
		}
		if msg.IsError {
			if strings.Contains(strings.ToLower(msg.Result), "/login") {
				return Reply{}, ErrSignedOut
			}
			m.logger().Warn("claude code refused a call", "model", req.Model, "detail", brief(msg.Result))
			return Reply{}, ErrRefused
		}
		return Reply{Text: msg.Result, InputTokens: msg.Usage.Input + msg.Usage.Create + msg.Usage.Read, OutputTokens: msg.Usage.Output}, nil
	}
	if ctx.Err() != nil {
		return Reply{}, ctx.Err()
	}
	m.logger().Warn("claude code stopped", "detail", p.failure())
	return Reply{}, ErrRefused
}

// brief shortens a provider's error for the log.
func brief(s string) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "…"
	}
	return s
}
