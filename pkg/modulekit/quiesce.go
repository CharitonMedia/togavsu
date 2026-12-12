package modulekit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// Quiesce actions the core posts to a module's container.quiesce path before and after
// it copies the module's data folder for a backup.
const (
	QuiesceAction = "quiesce"
	ResumeAction  = "resume"
)

// DefaultQuiescePath is the quiesce path Hold lets through when Quiescer.Path is empty.
const DefaultQuiescePath = "/quiesce"

// QuiesceRequest is the body of a quiesce call: the action and the backup it is for.
type QuiesceRequest struct {
	Action string `json:"action"`
	Backup string `json:"backup"`
}

// QuiesceAnswer is the body a module answers a quiesce call with: whether it holds its
// writes, and while it does, the backup it holds them for.
type QuiesceAnswer struct {
	Quiet  bool   `json:"quiet"`
	Backup string `json:"backup,omitempty"`
}

// Quiescer serves the quiesce contract for a module that keeps files in its data folder.
// While quiet, new writes wait; they do not fail. A quiesce call answers only once every
// write already started has finished, so a backup taken after that answer holds a row
// only with its file.
//
// Route Handler at the manifest's container.quiesce path, wrap the module's handler with
// Hold, and wrap background work (workers, timers) in Begin. A request Hold is already
// counting must not call Begin: it would wait on the quiesce that is waiting on it.
// There are no time limits; the core decides how long to wait and cancels the call.
type Quiescer struct {
	// Path is the quiesce path from the manifest. Hold lets requests to it through
	// without holding them. Empty means DefaultQuiescePath.
	Path string
	// Now is the clock used to check signatures; nil means time.Now.
	Now func() time.Time
	// Tolerance is the allowed clock skew on a signature, as VerifyWebhookHeaders takes
	// it: zero means five minutes, and a positive value may only shorten that.
	Tolerance time.Duration

	secret string
	mu     sync.Mutex
	quiet  bool
	// backup is the backup the module is quiet for, when the call named one.
	backup string
	// Completed named backups are never allowed to acquire another hold in this
	// process, including when their resume arrived before the original pause.
	// Only authenticated core requests can add one entry per backup.
	resumed map[string]struct{}
	// A recovery resume without a name also fences earlier signed requests.
	resumeBefore int64
	inflight     int
	changed      chan struct{}
}

// NewQuiescer returns a Quiescer that checks calls with the module's webhook secret,
// the same secret its events address uses.
func NewQuiescer(secret string) *Quiescer {
	return &Quiescer{secret: secret, changed: make(chan struct{})}
}

// Quiet reports whether the module is holding writes for a backup.
func (q *Quiescer) Quiet() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.quiet
}

// broadcast wakes every waiter. Call it with mu held.
func (q *Quiescer) broadcast() {
	close(q.changed)
	q.changed = make(chan struct{})
}

// Begin waits while the module is quiet, then counts the caller as a write in flight
// until done is called. Call done once the write, database row and file both, is
// finished; extra calls do nothing. If ctx ends while waiting, Begin returns ctx.Err()
// and a done that does nothing.
func (q *Quiescer) Begin(ctx context.Context) (done func(), err error) {
	q.mu.Lock()
	for q.quiet {
		ch := q.changed
		q.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return func() {}, ctx.Err()
		}
		q.mu.Lock()
	}
	q.inflight++
	q.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			q.inflight--
			if q.inflight == zero {
				q.broadcast()
			}
			q.mu.Unlock()
		})
	}, nil
}

// Quiesce stops new writes and waits for every write in flight to finish. If ctx ends
// first, the module goes back to normal and Quiesce returns ctx.Err().
func (q *Quiescer) Quiesce(ctx context.Context) error {
	return q.quiesceFor(ctx, "", int64(zero))
}

// quiesceFor is Quiesce for the named backup. A later resume naming another backup
// leaves the module quiet.
func (q *Quiescer) quiesceFor(ctx context.Context, backup string, signedAt int64) error {
	q.mu.Lock()
	if err := ctx.Err(); err != nil {
		q.mu.Unlock()
		return err
	}
	if _, finished := q.resumed[backup]; finished || (signedAt != int64(zero) && signedAt <= q.resumeBefore) {
		q.mu.Unlock()
		return errors.New("backup was already resumed")
	}
	if q.quiet && q.backup != backup {
		q.mu.Unlock()
		return errors.New("another backup is holding writes")
	}
	q.backup = backup
	if !q.quiet {
		q.quiet = true
		q.broadcast()
	}
	for q.inflight != zero {
		ch := q.changed
		q.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			q.resumeFor(backup, int64(zero))
			return ctx.Err()
		}
		q.mu.Lock()
		if !q.quiet || q.backup != backup {
			q.mu.Unlock()
			return errors.New("backup hold ended before writes drained")
		}
	}
	if err := ctx.Err(); err != nil {
		q.mu.Unlock()
		q.resumeFor(backup, int64(zero))
		return err
	}
	q.mu.Unlock()
	return nil
}

// Resume lets held and new writes run again. Resuming when not quiet does nothing.
func (q *Quiescer) Resume() {
	q.resumeFor("", int64(zero))
}

// resumeFor resumes the module unless it is quiet for a backup other than the one
// named, so a late resume from an earlier backup can't let writes run while a later
// backup copies the module's files. An empty name resumes whatever the module is
// quiet for. It reports whether the module is quiet after the call, and for which
// backup.
func (q *Quiescer) resumeFor(backup string, signedAt int64) (bool, string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	// Remember the named resume even when no hold was acquired yet. A delayed
	// pause for that backup must fail rather than freeze a module indefinitely.
	if backup != "" {
		if q.resumed == nil {
			q.resumed = make(map[string]struct{})
		}
		q.resumed[backup] = struct{}{}
	} else {
		if signedAt > q.resumeBefore {
			q.resumeBefore = signedAt
		}
		if q.backup != "" {
			if q.resumed == nil {
				q.resumed = make(map[string]struct{})
			}
			q.resumed[q.backup] = struct{}{}
		}
	}
	if q.quiet && backup != "" && q.backup != "" && backup != q.backup {
		return true, q.backup
	}
	if q.quiet {
		q.quiet = false
		q.backup = ""
		q.broadcast()
	}
	return false, ""
}

// Handler serves the quiesce path: it checks the core's signature (401 if bad), reads
// the action (400 if unknown or the body is not JSON), and answers 200 with
// {"quiet":true,"backup":...} once quiet or {"quiet":false} after a resume. A resume
// naming a backup other than the one the module is quiet for leaves it quiet and
// answers {"quiet":true} with the backup it is quiet for; a resume naming no backup
// always resumes. A quiesce call whose
// context ends first returns the module to normal and answers 503.
func (q *Quiescer) Handler() http.Handler {
	return http.HandlerFunc(q.serve)
}

func (q *Quiescer) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "quiesce takes POST", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(one)<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	now := time.Now
	if q.Now != nil {
		now = q.Now
	}
	sender, err := VerifyWebhookSender(q.secret, r.Header, body, now(), q.Tolerance)
	if err != nil || sender != marketplace.CoreSenderID {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var req QuiesceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad quiesce request", http.StatusBadRequest)
		return
	}
	// VerifyWebhookSender above authenticated the canonical timestamp in the
	// signature; use that timestamp, not an unsigned body field.
	stamp, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get(modules.SignatureHeader), "t="), ",v1=")
	signedAt, err := strconv.Atoi(stamp)
	if err != nil || signedAt <= zero {
		http.Error(w, "bad signature timestamp", http.StatusUnauthorized)
		return
	}
	switch req.Action {
	case QuiesceAction:
		if err := q.quiesceFor(r.Context(), req.Backup, int64(signedAt)); err != nil {
			answer(w, http.StatusServiceUnavailable, false, "")
			return
		}
		answer(w, http.StatusOK, true, req.Backup)
	case ResumeAction:
		quiet, backup := q.resumeFor(req.Backup, int64(signedAt))
		answer(w, http.StatusOK, quiet, backup)
	default:
		http.Error(w, "unknown quiesce action", http.StatusBadRequest)
	}
}

func answer(w http.ResponseWriter, status int, quiet bool, backup string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(QuiesceAnswer{Quiet: quiet, Backup: backup})
}

// Hold wraps the module's handler. A request whose method is not GET, HEAD or OPTIONS
// waits while the module is quiet, then counts as a write in flight until it returns.
// Requests to the quiesce path pass through unheld. A held request whose client goes
// away while it waits gets 503 and never reaches next. Work a request starts in another
// goroutine that outlives the request must call Begin itself.
func (q *Quiescer) Hold(next http.Handler) http.Handler {
	path := q.Path
	if path == "" {
		path = DefaultQuiescePath
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet, r.Method == http.MethodHead, r.Method == http.MethodOptions, r.URL.Path == path:
			next.ServeHTTP(w, r)
			return
		}
		done, err := q.Begin(r.Context())
		if err != nil {
			http.Error(w, "paused for a backup", http.StatusServiceUnavailable)
			return
		}
		defer done()
		next.ServeHTTP(w, r)
	})
}
