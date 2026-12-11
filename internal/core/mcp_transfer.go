package core

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
)

const mcpBinaryLimit = 16 << 20

var errResponseTooLarge = errors.New("mcp: response is over the binary limit")

func (t tool) takesRange() bool { return slices.Contains(t.Transfer.Headers, "Range") }

// toolRecorder keeps the bytes sent back to the caller. For an ordinary file
// range, the files service sends only the range once it has checked that
// stored object whole on this core. Otherwise the recorder consumes the full
// verified stream and keeps only the requested bytes. A ZIP range also counts
// and hashes the complete generated ZIP.
type toolRecorder struct {
	*httptest.ResponseRecorder
	data         []byte
	binaryResult func(string) bool
	limit        int
	over         bool
	requested    *byteRange
	declaredSize int64
	written      int64
	digest       hash.Hash
}

func newToolRecorder(t tool) *toolRecorder {
	return &toolRecorder{
		ResponseRecorder: &httptest.ResponseRecorder{},
		binaryResult:     t.binaryResult,
		limit:            mcpBinaryLimit,
		declaredSize:     -1,
	}
}

func (c *toolRecorder) WriteHeader(status int) {
	if c.Code == 0 {
		if status >= http.StatusBadRequest || !c.binaryResult(c.Header().Get("Content-Type")) {
			c.limit = int(^uint(0) >> 1)
		}
		if n, err := strconv.ParseInt(c.Header().Get("Content-Length"), 10, 64); err == nil && n >= 0 {
			c.declaredSize = n
		}
		if c.requested != nil && status == http.StatusPartialContent {
			// The handler sent only the range asked for, so nothing is left
			// to pick out of the stream.
			if part, _, ok := parseContentRange(c.Header().Get("Content-Range")); ok && part.first == c.requested.first {
				c.requested = nil
			}
		}
	}
	c.ResponseRecorder.WriteHeader(status)
}

func (c *toolRecorder) Write(p []byte) (int, error) {
	if c.Code == 0 {
		if c.Header().Get("Content-Type") == "" && c.Header().Get("Transfer-Encoding") == "" && len(p) > 0 {
			c.Header().Set("Content-Type", http.DetectContentType(p))
		}
		c.WriteHeader(http.StatusOK)
	}
	n := len(p)
	selected := p
	if c.Code < http.StatusBadRequest {
		if c.requested != nil {
			lo := max(c.requested.first-c.written, 0)
			hi := int64(n)
			if c.requested.last >= 0 && c.requested.last-c.written < hi-1 {
				hi = c.requested.last - c.written + 1
			}
			if lo >= hi {
				selected = nil
			} else {
				selected = p[lo:hi]
			}
		} else if c.declaredSize > int64(c.limit) {
			c.over = true
		}
		if c.digest != nil {
			_, _ = c.digest.Write(p)
		}
	}
	if c.over || len(selected) > c.limit-len(c.data) {
		c.over = true
		return 0, errResponseTooLarge
	}
	c.written += int64(n)
	if size := len(c.data) + len(selected); size > cap(c.data) {
		// Bound the allocation as well as the length.
		buf := make([]byte, len(c.data), max(size, min(cap(c.data)*2, c.limit)))
		copy(buf, c.data)
		c.data = buf
	}
	c.data = append(c.data, selected...)
	return n, nil
}

func (c *toolRecorder) WriteString(s string) (int, error) { return c.Write([]byte(s)) }

func (c *toolRecorder) incomplete() bool {
	return c.declaredSize >= 0 && c.written != c.declaredSize
}

// REST download handlers abort when a stream breaks. The recorder can discard
// the partial answer and send a JSON-RPC error instead.
func serveCapped(h http.Handler, rec *toolRecorder, r *http.Request) (aborted bool) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				aborted = true
				return
			}
			panic(v)
		}
	}()
	h.ServeHTTP(rec, r)
	return false
}

// Write the two MCP copies directly to the response without keeping base64
// strings or a second marshaled copy of the file in memory.
func rpcBinaryReply(w http.ResponseWriter, id json.RawMessage, data []byte, meta map[string]any) {
	encodedID, _ := json.Marshal(id)
	fields, _ := json.Marshal(meta)
	w.Header().Set("Content-Type", "application/json")
	if _, err := io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(encodedID)+`,"result":{"isError":false,"content":[{"type":"text","text":"`); err != nil {
		return
	}
	for _, next := range []string{`"}],"structuredContent":{"body_base64":"`, `",` + string(fields[1:]) + "}}\n"} {
		enc := base64.NewEncoder(base64.StdEncoding, w)
		if _, err := enc.Write(data); err != nil {
			return
		}
		if err := enc.Close(); err != nil {
			return
		}
		if _, err := io.WriteString(w, next); err != nil {
			return
		}
	}
}
