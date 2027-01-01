package pasuconnect

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The two ways of speaking MCP: every request by itself, or a handshake first. Most servers
// still want the handshake.
const (
	mcpModern = "2026-07-28"
	mcpLegacy = "2025-11-25"
)

// mcpServer speaks to one MCP server for one piece of work.
type mcpServer struct {
	wire    Wire
	url     *url.URL
	private bool
	header  string // where the key goes, and the key as it is sent
	key     string
	legacy  bool
	session string
	version string
	// challenge is what the server said about signing in, when it asked for that.
	challenge string
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *mcpError       `json:"error"`
}

var errNotModern = fmt.Errorf("the server wants a handshake")

// modernErrors are the answers that only a server of the newer kind gives.
func modernErrors() []int { return []int{-32020, -32021, -32022} }

func (m *mcpServer) call(ctx context.Context, wait time.Duration, method string, params map[string]any, extra http.Header) (json.RawMessage, error) {
	if !m.legacy {
		params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": mcpModern,
			"io.modelcontextprotocol/clientInfo":         mcpSelf(),
			"io.modelcontextprotocol/clientCapabilities": map[string]any{}}
	}
	body := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	note := strings.HasPrefix(method, "notifications/")
	if !note {
		body["id"] = "togavsu"
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	h := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
	for k, v := range extra {
		h[k] = v
	}
	if m.key != "" {
		h.Set(m.header, m.key)
	}
	switch {
	case !m.legacy:
		h.Set("MCP-Protocol-Version", mcpModern)
		h.Set("Mcp-Method", method)
	case m.version != "":
		h.Set("MCP-Protocol-Version", m.version)
	}
	if m.session != "" {
		h.Set("Mcp-Session-Id", m.session)
	}
	res, err := m.wire.send(ctx, http.MethodPost, m.url, m.private, wait, h, raw, mcpEvent)
	if err != nil {
		return nil, err
	}
	var reply mcpReply
	understood := json.Unmarshal(res.body, &reply) == nil && (reply.Error != nil || len(reply.Result) > 0)
	switch {
	case res.status == http.StatusUnauthorized || res.status == http.StatusForbidden:
		m.challenge = res.header.Get("WWW-Authenticate")
		if m.key != "" {
			return nil, Problem{ProblemKey, "It refused the key. Check that you copied all of it, and that it still works."}
		}
		return nil, Problem{ProblemSignIn, "It wants a key, or you to sign in."}
	case res.status == http.StatusTooManyRequests:
		return nil, Problem{ProblemAmount, "It has had enough requests for now. Try again later."}
	case !m.legacy && reply.Error != nil && slices.Contains(modernErrors(), reply.Error.Code):
		return nil, Problem{ProblemOther, "It speaks a version of MCP that Togavsu doesn't know."}
	case !m.legacy && (res.status >= http.StatusMultipleChoices || !understood || reply.Error != nil && method == "tools/list"):
		return nil, errNotModern
	case note && res.status < http.StatusMultipleChoices:
		return nil, nil
	case !understood:
		if res.status >= http.StatusInternalServerError {
			return nil, Problem{ProblemAnswer, "It answered with an error of its own. Try again in a moment."}
		}
		return nil, Problem{ProblemOther, "Something answered there, but it isn't an MCP server."}
	case reply.Error != nil:
		return nil, Problem{ProblemAnswer, "It answered: " + cut(plain(reply.Error.Message), domain.ConnectFieldChars)}
	}
	if id := res.header.Get("Mcp-Session-Id"); id != "" {
		m.session = id
	}
	return reply.Result, nil
}

func mcpSelf() map[string]any { return map[string]any{"name": "Togavsu", "version": "1.0.0"} }

// mcpEvent reads a stream of events up to the one that answers the request.
func mcpEvent(r io.Reader) ([]byte, error) {
	lines := bufio.NewReader(r)
	var data []byte
	for {
		line, err := lines.ReadBytes('\n')
		text := bytes.TrimRight(line, "\r\n")
		if part, ok := bytes.CutPrefix(text, []byte("data:")); ok {
			data = append(append(data, bytes.TrimPrefix(part, []byte(" "))...), '\n')
		}
		if len(text) == 0 || err != nil {
			var reply mcpReply
			if json.Unmarshal(data, &reply) == nil && (reply.Error != nil || len(reply.Result) > 0) {
				return data, nil
			}
			data = nil
		}
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		if err != nil {
			return nil, err
		}
	}
}

// hello finds out which way the server speaks, and shakes hands when it wants that.
func (m *mcpServer) hello(ctx context.Context) error {
	if !m.legacy {
		return nil
	}
	raw, err := m.call(ctx, domain.ConnectHelloWait, "initialize", map[string]any{"protocolVersion": mcpLegacy, "capabilities": map[string]any{}, "clientInfo": mcpSelf()}, nil)
	if err != nil {
		return err
	}
	var in struct {
		Version string `json:"protocolVersion"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Version == "" {
		return Problem{ProblemOther, "Something answered there, but it isn't an MCP server."}
	}
	m.version = in.Version
	_, err = m.call(ctx, domain.ConnectHelloWait, "notifications/initialized", map[string]any{}, nil)
	return err
}

// bye ends a session. A server that keeps none doesn't mind.
func (m *mcpServer) bye(ctx context.Context) {
	if m.session == "" {
		return
	}
	h := http.Header{}
	h.Set("Mcp-Session-Id", m.session)
	h.Set("MCP-Protocol-Version", m.version)
	if m.key != "" {
		h.Set(m.header, m.key)
	}
	_, _ = m.wire.send(ctx, http.MethodDelete, m.url, m.private, domain.ConnectHelloWait, h, nil, nil)
}

// tools lists what the server can do. It learns on the way whether it wants a handshake.
func (m *mcpServer) tools(ctx context.Context) ([]Tool, error) {
	out, err := m.list(ctx)
	if err == errNotModern {
		m.legacy = true
		out, err = m.list(ctx)
	}
	return out, err
}

func (m *mcpServer) list(ctx context.Context) ([]Tool, error) {
	if err := m.hello(ctx); err != nil {
		return nil, err
	}
	defer m.bye(context.WithoutCancel(ctx))
	out := []Tool{}
	cursor := ""
	for page := 0; page < domain.ConnectPagesMax; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := m.call(ctx, domain.ConnectHelloWait, "tools/list", params, nil)
		if err != nil {
			return nil, err
		}
		var in struct {
			Tools []struct {
				Name        string          `json:"name"`
				Title       string          `json:"title"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
				Annotations struct {
					Title       string `json:"title"`
					ReadOnly    bool   `json:"readOnlyHint"`
					Destructive *bool  `json:"destructiveHint"`
				} `json:"annotations"`
			} `json:"tools"`
			Next string `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, Problem{ProblemOther, "Its list of tools makes no sense to Togavsu."}
		}
		for _, t := range in.Tools {
			if t.Name == "" || len(out) == domain.ConnectToolsMax {
				continue
			}
			if _, err := mcpHeaders(t.InputSchema, nil); err != nil {
				continue // the protocol says to leave such a tool out
			}
			out = append(out, Tool{Name: t.Name, Title: cut(plain(cmp.Or(t.Title, t.Annotations.Title)), domain.ConnectNameChars),
				About: cut(plain(t.Description), domain.ConnectAboutChars), Schema: t.InputSchema,
				SaysReads: t.Annotations.ReadOnly && (t.Annotations.Destructive == nil || !*t.Annotations.Destructive)})
		}
		if cursor = in.Next; cursor == "" {
			break
		}
	}
	return out, nil
}

// Back is what came back from one use of a tool.
type Back struct {
	Text string
	// Cents is what the service billed for it, and Billed says that it told.
	Cents  int64
	Billed bool
}

func (m *mcpServer) use(ctx context.Context, t Tool, with map[string]any) (Back, error) {
	if err := m.hello(ctx); err != nil {
		return Back{}, err
	}
	defer m.bye(context.WithoutCancel(ctx))
	h := http.Header{}
	if !m.legacy {
		h.Set("Mcp-Name", mcpValue(t.Name))
		own, err := mcpHeaders(t.Schema, with)
		if err != nil {
			return Back{}, err
		}
		for k, v := range own {
			h[k] = v
		}
	}
	raw, err := m.call(ctx, domain.ConnectWait, "tools/call", map[string]any{"name": t.Name, "arguments": with}, h)
	if err == errNotModern {
		return Back{}, Problem{ProblemAnswer, "It didn't take that request. Ask an administrator to press Look again at this connection."}
	}
	if err != nil {
		return Back{}, err
	}
	var in struct {
		Type    string `json:"resultType"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Name     string `json:"name"`
			URI      string `json:"uri"`
			Resource struct {
				Text string `json:"text"`
				URI  string `json:"uri"`
			} `json:"resource"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return Back{}, Problem{ProblemAnswer, "Its answer makes no sense to Togavsu."}
	}
	if in.Type == "input_required" {
		return Back{}, Problem{ProblemAnswer, "It asked for something more that Togavsu can't give."}
	}
	var parts []string
	for _, c := range in.Content {
		switch {
		case c.Type == "text":
			parts = append(parts, c.Text)
		case c.Type == "resource" && c.Resource.Text != "":
			parts = append(parts, c.Resource.Text)
		case c.Type == "resource_link":
			parts = append(parts, strings.TrimSpace(c.Name+" "+c.URI))
		default:
			parts = append(parts, "[something that isn't text, left out]")
		}
	}
	if len(parts) == 0 && len(in.Structured) > 0 {
		parts = append(parts, string(in.Structured))
	}
	text := strings.Join(parts, "\n\n")
	if in.IsError {
		return Back{}, Problem{ProblemAnswer, "It answered: " + cut(plain(text), domain.ConnectFieldChars)}
	}
	return Back{Text: text}, nil
}

// mcpHeaders are the values of a call that the server wants in headers as well. With no values
// it only checks that the tool asks for them in a proper way.
func mcpHeaders(schema json.RawMessage, with map[string]any) (http.Header, error) {
	out := http.Header{}
	wrong := Problem{ProblemOther, "The tool describes itself wrongly."}
	seen := map[string]bool{}
	var walk func(raw json.RawMessage, at map[string]any) error
	walk = func(raw json.RawMessage, at map[string]any) error {
		var s struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		for name, prop := range s.Properties {
			var p struct {
				Type   any     `json:"type"`
				Header *string `json:"x-mcp-header"`
			}
			if json.Unmarshal(prop, &p) != nil {
				continue
			}
			inner, _ := at[name].(map[string]any)
			if err := walk(prop, inner); err != nil {
				return err
			}
			if p.Header == nil {
				continue
			}
			key := http.CanonicalHeaderKey("Mcp-Param-" + *p.Header)
			kind, _ := p.Type.(string)
			if *p.Header == "" || !headerName(*p.Header) || seen[key] || !slices.Contains([]string{"string", "integer", "boolean"}, kind) {
				return wrong
			}
			seen[key] = true
			if v := at[name]; v != nil {
				out.Set(key, mcpValue(fmt.Sprint(v)))
			}
		}
		return nil
	}
	return out, walk(schema, with)
}

// headerName reports whether a name can be the name of a header.
func headerName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r))
	})
}

// mcpValue writes a value the way that the protocol puts one in a header.
func mcpValue(v string) string {
	fits := v == strings.TrimSpace(v) && !strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r > '~' }) && !strings.HasPrefix(v, "=?base64?")
	if fits {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// plain puts a text from outside on one line.
func plain(text string) string { return strings.Join(strings.Fields(text), " ") }
