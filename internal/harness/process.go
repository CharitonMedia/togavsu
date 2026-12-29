package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	stopWait     = domain.HarnessStop
	maxLineBytes = 64 << 20
	maxErrBytes  = 8 << 10
)

// process is one running program with its own process group.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	errs   tail
	done   chan struct{}
	err    error
}

// tail keeps the end of what a program wrote to its error output, for the server's log.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxErrBytes {
		t.buf = t.buf[len(t.buf)-maxErrBytes:]
	}
	return len(p), nil
}

// start runs a program that may write only below the folders it is given.
func (m *Manager) start(program string, args []string, dir string, writable []string, env ...string) (*process, error) {
	line := append([]string{program}, args...)
	if len(m.Confine) > 0 {
		wrapped := append([]string{}, m.Confine...)
		for _, w := range writable {
			wrapped = append(wrapped, "--write", w)
		}
		at, err := filepath.EvalSymlinks(program)
		if err != nil {
			return nil, err
		}
		wrapped = append(wrapped, "--read", filepath.Dir(at), "--")
		line = append(wrapped, line...)
	}
	cmd := exec.Command(line[0], line[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "TMPDIR=" + dir, "BROWSER=true", "NO_COLOR=1"}
	cmd.Env = slices.Concat(cmd.Env, m.Network, env, m.Env)
	// Something the program left running must not hold up the end of the call.
	cmd.WaitDelay = stopWait
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &process{cmd: cmd, done: make(chan struct{})}
	cmd.Stderr = &p.errs
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// A pipe of our own: Wait must not close it while its last lines are still being read.
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = w
	p.stdin, p.stdout = in, r
	if err := cmd.Start(); err != nil {
		_, _ = r.Close(), w.Close()
		return nil, err
	}
	_ = w.Close()
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// stop ends the program and everything it started.
func (p *process) stop() {
	_ = p.stdin.Close()
	pid := p.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(stopWait):
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	<-p.done
	_ = p.stdout.Close()
}

// watch stops the program when ctx ends. Call the returned function when it is no longer needed.
func (p *process) watch(ctx context.Context) func() bool {
	return context.AfterFunc(ctx, func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		_ = p.stdout.Close()
	})
}

func (p *process) lines() *bufio.Scanner {
	s := bufio.NewScanner(p.stdout)
	s.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	return s
}

// Events reads a stream of server-sent events and hands over the data of each one.
func Events(r io.Reader, each func(data []byte) error) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	var data []byte
	for lines.Scan() {
		line := lines.Bytes()
		if piece, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(append(data, bytes.TrimPrefix(piece, []byte(" "))...), '\n')
			continue
		}
		if len(line) == 0 && len(data) > 0 {
			if err := each(bytes.TrimSpace(data)); err != nil {
				return err
			}
			data = data[:0]
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if len(data) > 0 {
		return each(bytes.TrimSpace(data))
	}
	return nil
}

// failure is what the server's log says about a program that failed. It never holds a
// question or an answer: programs write those to their normal output only.
func (p *process) failure() string {
	p.errs.mu.Lock()
	defer p.errs.mu.Unlock()
	return strings.TrimSpace(plain(string(p.errs.buf)))
}

var escapes = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// plain drops terminal colors and links.
func plain(s string) string { return escapes.ReplaceAllString(s, "") }

// output runs a program to its end and returns what it printed.
func (m *Manager) output(ctx context.Context, program string, args []string, dir string, writable []string, env ...string) ([]byte, error) {
	p, err := m.start(program, args, dir, writable, env...)
	if err != nil {
		return nil, err
	}
	defer p.watch(ctx)()
	defer p.stop()
	_ = p.stdin.Close()
	out, err := io.ReadAll(io.LimitReader(p.stdout, maxLineBytes))
	if err != nil {
		return nil, err
	}
	<-p.done
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, p.err
}

// rpc speaks JSON-RPC over a program's input and output, one message a line.
type rpc struct {
	p     *process
	lines *bufio.Scanner
	next  int
	// note receives every notification. An error ends the call.
	note func(method string, params json.RawMessage) error
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

func (c *rpc) write(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.p.stdin.Write(append(raw, '\n'))
	return err
}

// call sends one request and waits for its answer. The program gets no tools, so every
// request it makes back is refused.
func (c *rpc) call(method string, params, result any) error {
	c.next++
	id := c.next
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for c.lines.Scan() {
		line := bytes.TrimSpace(c.lines.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			return err
		}
		if msg.Method != "" {
			if len(msg.ID) > 0 {
				if err := c.refuse(msg.ID, msg.Method); err != nil {
					return err
				}
			} else if c.note != nil {
				if err := c.note(msg.Method, msg.Params); err != nil {
					return err
				}
			}
			continue
		}
		var got int
		if json.Unmarshal(msg.ID, &got) != nil || got != id {
			continue
		}
		if msg.Error != nil {
			return msg.Error
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(msg.Result, result)
	}
	if err := c.lines.Err(); err != nil {
		return err
	}
	return errors.New("the program stopped before it answered")
}

func (c *rpc) refuse(id json.RawMessage, method string) error {
	if method == "session/request_permission" {
		return c.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}})
	}
	return c.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcError{Code: -32601, Message: "not available"}})
}
