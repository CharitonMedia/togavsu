package harness

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Gemini signs in with Google through the unmodified Antigravity program. With piped output
// it prints Google's link and reads one line: the code, or the address of the page Google
// ends on. It opens no browser and needs no open port.

const (
	geminiData     = "antigravity-cli"
	geminiTokenDir = "antigravity-acp"
	geminiToken    = geminiData + "/antigravity-oauth-token"
	geminiRedirect = "https://antigravity.google/oauth-callback"
	// geminiSettings refuses every tool the program has a rule for: files, commands, web
	// pages and connected servers.
	geminiSettings = `{"permissions":{"deny":["*","command(*)","read_file(*)","write_file(*)","read_url(*)","mcp(*)"]}}`
	geminiNoTools  = "Answer from the message alone. You have no tools here: do not search, open files, run commands or start other agents."
)

var geminiCode = regexp.MustCompile(`^[\w./~+=%-]{4,}$`)

// geminiTraces are the places where Antigravity keeps conversations and logs. They never
// leave a run's own folder.
var geminiTraces = map[string]bool{"brain": true, "conversations": true, "annotations": true, "implicit": true, "log": true, "cache": true, "crashes": true, "builtin": true}

const geminiAccounts = "gemini"

func geminiArgs(profile string, extra ...string) []string {
	return append([]string{"acp", "--gemini-dir", profile, "--app-data-dir", geminiData}, extra...)
}

func geminiEnv(profile string) []string {
	return []string{"HOME=" + profile, "ANTIGRAVITY_DISABLE_AUTO_UPDATE=1", "DBUS_SESSION_BUS_ADDRESS=/dev/null"}
}

// geminiLink checks that the first address the program prints is Google's sign-in and that
// it ends on Antigravity's own page.
func geminiLink(line string) (string, string, bool) {
	raw := webAddress.FindString(plain(line))
	link, ok := trusted(raw, "accounts.google.com")
	if !ok {
		return "", "", false
	}
	u, _ := url.Parse(link)
	q := u.Query()
	if u.Hostname() != "accounts.google.com" || q.Get("redirect_uri") != geminiRedirect || q.Get("response_type") != "code" {
		return "", "", false
	}
	// Google offers the account this browser used last; ask it to let the person choose.
	q.Set("prompt", strings.Join(append([]string{"select_account"}, slices.DeleteFunc(strings.Fields(q.Get("prompt")), func(s string) bool { return s == "select_account" || s == "none" })...), " "))
	u.RawQuery = q.Encode()
	return u.String(), q.Get("state"), true
}

// geminiInput checks what the person pasted: the code, or the whole address of the last page.
func geminiInput(pasted, state string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(pasted), "http") {
		if !geminiCode.MatchString(pasted) {
			return "", failure("That does not look like Google's code. Start again, then paste the code the last page shows, or that page's whole address.")
		}
		return pasted, nil
	}
	u, err := url.Parse(pasted)
	want, _ := url.Parse(geminiRedirect)
	if err != nil || u.Scheme != want.Scheme || u.Host != want.Host || u.Path != want.Path {
		return "", failure("That is not the page Google ends on. Start again, then paste the code the last page shows, or that page's whole address.")
	}
	q := u.Query()
	if q.Has("error") || q.Get("code") == "" {
		return "", failure("Google did not approve the sign-in. Start again.")
	}
	if got := q.Get("state"); got != "" && state != "" && got != state {
		return "", failure("That page belongs to an older sign-in. Start again.")
	}
	return pasted, nil
}

func (m *Manager) geminiSignIn(ctx context.Context, f *flow, info Info) error {
	program, err := m.program(ctx, programGemini)
	if err != nil {
		return err
	}
	// Sign in to a new profile, so a failed try leaves the account that works in place.
	profile, err := m.scratch()
	if err != nil {
		return err
	}
	defer os.RemoveAll(profile)
	p, err := m.start(program, geminiArgs(profile, "--login"), profile, []string{profile}, geminiEnv(profile)...)
	if err != nil {
		return err
	}
	defer p.watch(ctx)()
	defer p.stop()
	type page struct{ link, state string }
	found := make(chan page, 1)
	go func() {
		defer close(found)
		sent := false
		for lines := p.lines(); lines.Scan(); {
			if link, state, ok := geminiLink(lines.Text()); ok && !sent {
				sent = true
				found <- page{link, state}
			}
		}
	}()
	var at page
	select {
	case got, ok := <-found:
		if !ok {
			return errors.New("antigravity showed no sign-in link: " + p.failure())
		}
		at = got
		f.waiting(at.link, "", true)
	case <-time.After(codeWait):
		return failure("Antigravity could not reach Google. Check this server's internet connection, then try again.")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case code := <-f.codes:
		line, err := geminiInput(code, at.state)
		if err != nil {
			return err
		}
		if _, err := p.stdin.Write([]byte(line + "\n")); err != nil {
			return err
		}
	case <-p.done:
		return errors.New("antigravity stopped before the code: " + p.failure())
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.done:
	case <-time.After(codeWait):
		return errors.New("antigravity did not finish after the code")
	case <-ctx.Done():
		return ctx.Err()
	}
	if p.err != nil {
		return failure("Google did not accept that sign-in. Start again.")
	}
	_, mark := cut(info.Endpoint)
	home, err := m.newAccount(geminiAccounts + mark)
	if err != nil {
		return err
	}
	f.stage(staged{geminiAccounts + mark, home})
	return copyProfile(profile, home)
}

func (m *Manager) geminiSignOut(account string) error {
	m.dropAhead()
	m.gemini.Lock()
	defer m.gemini.Unlock()
	return os.RemoveAll(filepath.Join(m.Dir, account))
}

// copyProfile copies the sign-in without the conversations, logs and caches.
func copyProfile(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if geminiTraces[d.Name()] && filepath.Dir(rel) == geminiData {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), "conversation_") || strings.HasSuffix(d.Name(), ".log") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), raw, 0o600)
	})
}

type geminiSession struct {
	SessionID string `json:"sessionId"`
	Config    []struct {
		ID       string `json:"id"`
		Category string `json:"category"`
		Current  string `json:"currentValue"`
		Options  []struct {
			Value string `json:"value"`
			Name  string `json:"name"`
		} `json:"options"`
	} `json:"configOptions"`
}

func (s geminiSession) option(category string) (string, []Model, string) {
	for _, c := range s.Config {
		if c.Category != category {
			continue
		}
		out := make([]Model, 0, len(c.Options))
		for _, o := range c.Options {
			out = append(out, Model{ID: o.Value, Name: o.Name})
		}
		return c.ID, out, c.Current
	}
	return "", nil, ""
}

// geminiOpen starts one conversation in a folder that is removed afterwards. A renewed
// Google token is kept.
func (m *Manager) geminiOpen(ctx context.Context, account, system string) (*rpc, geminiSession, func(), error) {
	var session geminiSession
	program, err := m.program(ctx, programGemini)
	if err != nil {
		return nil, session, nil, err
	}
	home, err := m.account(ctx, account)
	if err != nil {
		return nil, session, nil, err
	}
	profile, err := m.scratch()
	if err != nil {
		return nil, session, nil, err
	}
	m.gemini.RLock()
	err = copyProfile(home, profile)
	m.gemini.RUnlock()
	before := geminiTokens(profile)
	work := filepath.Join(profile, "work")
	if err == nil {
		err = errors.Join(os.MkdirAll(filepath.Join(profile, geminiData), 0o700), os.MkdirAll(work, 0o700))
	}
	settings := geminiSettings
	if len(m.Env) > 0 { // a stand-in Gemini server
		settings = `{"modelProvider":"gemini",` + settings[1:]
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(profile, geminiData, "settings.json"), []byte(settings), 0o600)
	}
	var p *process
	if err == nil {
		p, err = m.start(program, geminiArgs(profile), work, []string{profile}, geminiEnv(profile)...)
	}
	if err != nil {
		_ = os.RemoveAll(profile)
		return nil, session, nil, err
	}
	unwatch := p.watch(ctx)
	done := func() {
		unwatch()
		p.stop()
		m.keepGeminiToken(profile, home, before)
		_ = os.RemoveAll(profile)
	}
	c := &rpc{p: p, lines: p.lines()}
	if err := c.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}, nil); err != nil {
		done()
		return nil, session, nil, err
	}
	err = c.call("session/new", map[string]any{"cwd": work, "mcpServers": []any{},
		"_meta": map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": system}}}}, &session)
	if err != nil {
		done()
		var refused *rpcError
		if errors.As(err, &refused) && strings.Contains(strings.ToLower(refused.Message), "authentication") {
			return nil, session, nil, ErrSignedOut
		}
		return nil, session, nil, err
	}
	return c, session, done, nil
}

// geminiTokens reads the sign-in files of a profile, by their place in it.
func geminiTokens(profile string) map[string]string {
	out := map[string]string{}
	places := []string{filepath.FromSlash(geminiToken)}
	entries, _ := os.ReadDir(filepath.Join(profile, geminiTokenDir))
	for _, e := range entries {
		places = append(places, filepath.Join(geminiTokenDir, e.Name()))
	}
	for _, at := range places {
		info, err := os.Lstat(filepath.Join(profile, at))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(profile, at)); err == nil {
			out[at] = string(raw)
		}
	}
	return out
}

// keepGeminiToken saves a Google token that the program renewed during a run, unless
// another run has already saved a newer one.
func (m *Manager) keepGeminiToken(profile, home string, before map[string]string) {
	m.gemini.Lock()
	defer m.gemini.Unlock()
	saved := geminiTokens(home)
	for name, fresh := range geminiTokens(profile) {
		if fresh == "" || fresh == before[name] || saved[name] != before[name] {
			continue
		}
		at := filepath.Join(home, name)
		if os.WriteFile(at+".new", []byte(fresh), 0o600) == nil {
			_ = os.Rename(at+".new", at)
		}
	}
}

func (m *Manager) geminiModels(ctx context.Context, account string) ([]Model, error) {
	c, session, done, err := m.geminiOpen(ctx, account, geminiNoTools)
	if err != nil {
		return nil, err
	}
	defer done()
	id, models, _ := session.option("model")
	if len(models) == 0 {
		return nil, errors.New("antigravity listed no models")
	}
	// The thinking levels belong to the selected model, so each model is selected once.
	for i := range models {
		var next geminiSession
		if c.call("session/set_config_option", map[string]any{"sessionId": session.SessionID, "configId": id, "value": models[i].ID}, &next) != nil {
			continue
		}
		_, levels, _ := next.option("thought_level")
		raw := make([]string, 0, len(levels))
		for _, l := range levels {
			raw = append(raw, l.ID)
		}
		models[i].Efforts = efforts(raw)
	}
	return models, nil
}

// geminiStep reads one note of a running answer: its words, or an error when the model
// reaches for a tool. Searches and extra agents have no rule that refuses them, so this is
// what stops them: any note about a tool, and any note that can't be read, ends the call.
func geminiStep(raw json.RawMessage) (string, error) {
	var note struct {
		Update struct {
			Kind    string          `json:"sessionUpdate"`
			Name    string          `json:"name"`
			Title   string          `json:"title"`
			Content json.RawMessage `json:"content"`
		} `json:"update"`
	}
	if err := json.Unmarshal(raw, &note); err != nil {
		return "", errTool
	}
	switch kind := note.Update.Kind; {
	case strings.HasPrefix(kind, "tool"):
		return "", fmt.Errorf("%w: %s", errTool, brief(cmp.Or(note.Update.Name, note.Update.Title, kind)))
	case kind != "agent_message_chunk":
		return "", nil
	}
	var content struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(note.Update.Content, &content); err != nil {
		return "", errTool
	}
	if content.Type != "text" {
		return "", nil
	}
	return content.Text, nil
}

var errTool = errors.New("the model tried to use a tool")

func geminiSystem(system string) string { return strings.TrimSpace(geminiNoTools + "\n\n" + system) }

func (m *Manager) geminiCall(ctx context.Context, account string, req Request) (Reply, error) {
	// The first block is never the person's text: the program reads a leading "/word" there
	// as one of its own commands.
	blocks := []map[string]any{{"type": "text", "text": "Answer the message below."}}
	for _, part := range req.Parts {
		switch {
		case part.Data == nil:
			blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
		case strings.HasPrefix(part.MediaType, "image/"):
			blocks = append(blocks, map[string]any{"type": "image", "mimeType": part.MediaType, "data": base64.StdEncoding.EncodeToString(part.Data)})
		default:
			return Reply{}, ErrPart
		}
	}
	system := geminiSystem(req.System)
	c, session, done, err := m.geminiTake(ctx, account, system)
	if err != nil {
		return Reply{}, err
	}
	defer done()
	set := func(category, value string) error {
		id, _, current := session.option(category)
		if id == "" || value == "" || value == current {
			return nil
		}
		return c.call("session/set_config_option", map[string]any{"sessionId": session.SessionID, "configId": id, "value": value}, &session)
	}
	sid := session.SessionID
	if err := set("model", req.Model); err != nil {
		return Reply{}, ErrRefused
	}
	session.SessionID = sid
	if req.Effort != "auto" {
		if err := set("thought_level", req.Effort); err != nil {
			return Reply{}, ErrRefused
		}
		session.SessionID = sid
	}
	if err := req.sending(ctx); err != nil {
		return Reply{}, err
	}
	var text strings.Builder
	c.note = func(method string, params json.RawMessage) error {
		if method != "session/update" {
			return nil
		}
		words, err := geminiStep(params)
		text.WriteString(words)
		if err == nil {
			req.said(words)
		}
		return err
	}
	var result struct {
		Stop  string `json:"stopReason"`
		Usage struct {
			Input  int `json:"inputTokens"`
			Output int `json:"outputTokens"`
		} `json:"usage"`
	}
	if err := c.call("session/prompt", map[string]any{"sessionId": sid, "prompt": blocks}, &result); err != nil {
		if ctx.Err() != nil {
			return Reply{}, ctx.Err()
		}
		m.logger().Warn("antigravity refused a call", "model", req.Model, "detail", brief(err.Error()))
		return Reply{}, ErrRefused
	}
	if result.Stop != "end_turn" {
		return Reply{}, ErrRefused
	}
	return Reply{Text: text.String(), InputTokens: result.Usage.Input, OutputTokens: result.Usage.Output}, nil
}
