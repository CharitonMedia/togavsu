package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The countdown's fixed times. The warning itself is backups.restore_warning_minutes;
// these say how the notice reads around it, as the restore warning spec fixes them.

// restoreStartTimeout bounds a restore the countdown starts. It runs outside any
// request, so nothing else would end a supervisor that never answers. An upload
// streams the whole archive to the supervisor inside this bound.
func restoreStartTimeout() time.Duration { return 2 * time.Hour }

// calledOffFor is how long users see a restore that was called off or didn't start.
func calledOffFor() time.Duration { return 10 * time.Minute }

// finishedFor is how long users see the newest finished restore.
func finishedFor() time.Duration { return 24 * time.Hour }

// noticeCacheFor is how long the notice keeps the supervisor's newest restore.
func noticeCacheFor() time.Duration { return time.Minute }

// restoreSource is what a restore puts back: a stored backup, or an uploaded archive.
type restoreSource struct {
	backup string // a stored backup's id; "" for an upload
	upload string // the upload token
	madeOf string // the backup id the archive was made as, when known
}

// entity is the audit row's entity id, as the immediate restore has always written it.
func (s restoreSource) entity() string {
	if s.backup != "" {
		return s.backup
	}
	return s.upload[:32]
}

func (s restoreSource) desc() string {
	if s.backup != "" {
		return "backup " + s.backup
	}
	return "upload"
}

// backupMadeAt reads when a backup was made from its id's prefix (backupID).
func backupMadeAt(id string) any {
	if len(id) < 16 {
		return nil
	}
	at, err := time.Parse("20060102T150405Z", id[:16])
	if err != nil {
		return nil
	}
	return at.UTC()
}

// pendingRestore is one restore set to start after its countdown.
type pendingRestore struct {
	pinned    string
	src       restoreSource
	formOwned bool // the dashboard's form uploaded src and nothing else can reuse it
	by        domain.Principal
	createdAt time.Time
	startsAt  time.Time
	warning   int
	reason    string
	// reqID is the request id the restore's Idempotency-Key keeps. The countdown
	// sends it when it starts the restore, so a retry after the core restarts finds
	// that restore instead of setting another.
	reqID   string
	unkeyed bool
}

func (p *pendingRestore) json() map[string]any {
	var backup any
	if p.src.backup != "" {
		backup = p.src.backup
	}
	return map[string]any{"status": "scheduled", "starts_at": p.startsAt.UTC(), "warning_minutes": p.warning,
		"reason": p.reason, "backup_id": backup, "interrupts_users": true, "created_at": p.createdAt.UTC(),
		"created_by": string(p.by.UserID)}
}

// secondsLeft rounds up, so a ten-minute countdown reads 600 when it is set.
func secondsLeft(startsAt, now time.Time) int {
	d := startsAt.Sub(now)
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}

type calledOff struct {
	p       *pendingRestore
	outcome string // cancelled or did_not_start
	at      time.Time
}

// restoreSched holds the one restore that may wait on its countdown. It lives in
// this process only: a core restart drops a waiting restore, and a core that
// starts has nothing to resume, so a restart never starts a restore by surprise.
type restoreSched struct {
	b *backups
	// after arms the countdown; tests replace it to fire the restore themselves.
	after func(d time.Duration, f func()) (stop func() bool)

	mu        sync.Mutex
	reserved  *pendingRestore // holds the one slot while its audit row is written; not yet shown or armed
	waiting   *pendingRestore
	held      *pendingRestore // waiting, with its countdown stopped while its call-off is audited
	stop      func() bool
	starting  bool      // a start, scheduled or immediate, is asking the supervisor
	startedAt time.Time // when that start began
	running   *pendingRestore
	runningID string
	// unsure marks a running restore whose start the supervisor may or may not have
	// taken: its answer was lost. The slot stays held until confirm learns which.
	unsure   bool
	off      *calledOff
	closed   bool
	inflight sync.WaitGroup
	// quit ends a countdown's start still asking the supervisor once shutdown's grace
	// runs out; a start cut off mid-answer stays unsure and its key asks again.
	quitOnce sync.Once
	quit     context.Context
	abort    context.CancelFunc

	cacheMu sync.Mutex
	cacheAt time.Time
	latest  *supRestore

	// The running restore's own record, read at most once a minute.
	trackMu sync.Mutex
	trackAt time.Time
	trackID string
	tracked *supRestore
}

func newRestoreSched(b *backups) *restoreSched {
	return &restoreSched{b: b, after: func(d time.Duration, f func()) func() bool {
		return time.AfterFunc(d, f).Stop
	}}
}

// errShuttingDown refuses a restore asked for while the core closes; the HTTP server
// has stopped taking requests by then, so no user sees it.
var errShuttingDown = domain.Conflict("the core is shutting down")

func (s *restoreSched) conflictAt(at time.Time) error {
	return domain.Conflict("A restore is already set to start at " + s.shown(at) + ". Call it off first.")
}

// shown is at as messages and log lines give it, in the firm's time zone. Callers may hold mu.
func (s *restoreSched) shown(at time.Time) string {
	return s.b.app.inLogZone(at).Format(domain.ShownTime)
}

// busy is the 409 a new restore gets while another waits or is starting. Callers hold mu.
func (s *restoreSched) busy() error {
	switch {
	case s.waiting != nil:
		return s.conflictAt(s.waiting.startsAt)
	case s.reserved != nil:
		return s.conflictAt(s.reserved.startsAt)
	case s.starting:
		return s.conflictAt(s.startedAt)
	case s.running != nil:
		return domain.Conflict("A restore is running now. Set another once it finishes.")
	}
	return nil
}

// activeRestore tells whether a supervisor record is a restore still under way.
func activeRestore(rec *supRestore) bool {
	return rec != nil && (rec.Status == "accepted" || rec.Status == "running") && !leftForRecovery(rec)
}

// leftForRecovery tells whether the supervisor's restore has let go of the record,
// leaving it for recovery to close, as when its journal would not take the ending.
// Nothing runs then: this core answering is the proof, so staff are not held behind
// the maintenance screen, and a new restore goes to the supervisor to decide.
func leftForRecovery(rec *supRestore) bool {
	return rec != nil && rec.Status == "running" && rec.Recovery != ""
}

// supervisorBusy is the 409 a new restore gets while the supervisor is still running
// one this core doesn't track, as after the core restarted mid-restore. It reads the
// supervisor fresh. A failed read lets the request on: the supervisor refuses a
// second restore itself.
func (s *restoreSched) supervisorBusy(ctx context.Context) error {
	s.cacheMu.Lock()
	s.cacheAt = time.Time{}
	s.cacheMu.Unlock()
	if activeRestore(s.newest(ctx)) {
		return domain.Conflict("A restore is running now. Set another once it finishes.")
	}
	return nil
}

// settle clears a running restore the supervisor says has finished, so busy holds
// the slot for exactly as long as the restore runs.
func (s *restoreSched) settle(ctx context.Context) {
	s.mu.Lock()
	id := s.runningID
	running := s.running != nil
	s.mu.Unlock()
	if running && id != "" {
		s.ended(ctx, id)
	}
	s.confirm(ctx)
}

// confirm asks the supervisor what an unsure start did, by its request id. A restore
// it took becomes the running one; a list without it means the restore never
// started. A failed read leaves the slot held and asks again next time.
func (s *restoreSched) confirm(ctx context.Context) {
	s.mu.Lock()
	p := s.running
	ask := p != nil && s.unsure && !s.starting
	s.mu.Unlock()
	if !ask {
		return
	}
	// The notice waits on this read, and saves wait on the notice: bound it as track
	// and newest bound theirs, so a stalled supervisor can't hold a save. A read that
	// runs out leaves the start unsure and asks again next time.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rec, found, err := s.b.lookupSubmission(ctx, p.reqID, p)
	if err != nil {
		return
	}
	s.mu.Lock()
	if s.running != p || !s.unsure {
		s.mu.Unlock()
		return
	}
	s.unsure = false
	if found {
		s.runningID = rec.ID
	} else {
		s.running = nil
		s.off = &calledOff{p: p, outcome: "did_not_start", at: s.b.now()}
	}
	s.mu.Unlock()
	if found {
		if p.src.backup == "" {
			s.b.removeUpload(p.src.upload)
		}
		return
	}
	s.didNotStart(p, errors.New("the supervisor did not take it"))
}

// didNotStart drops a set restore that will never run and audits why.
func (s *restoreSched) didNotStart(p *pendingRestore, err error) {
	s.b.dropFormUpload(p)
	log.Printf("backups: the restore of %s set for %s did not start: %v", p.src.desc(), s.shown(p.startsAt), err)
	actx, acancel := context.WithTimeout(s.quitCtx(), 30*time.Second)
	defer acancel()
	if aerr := s.b.recordRestore(actx, p.by, p.src.entity(), "did_not_start", err.Error()); aerr != nil {
		log.Printf("backups: the restore that did not start was not audited: %v", aerr)
	}
}

// reserve holds the one restore slot for p while its scheduling is audited. Nobody
// sees p and no timer runs for it until arm; release gives the slot back.
func (s *restoreSched) reserve(p *pendingRestore) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errShuttingDown
	}
	if err := s.busy(); err != nil {
		return err
	}
	s.reserved = p
	return nil
}

// arm shows p to every signed-in user and starts its countdown. The intent
// must be durable before a timer exists; a blocked disk write must not allow
// the restore to start, even if the original deadline passes.
func (s *restoreSched) arm(p *pendingRestore, keep func() error) error {
	s.mu.Lock()
	if s.reserved != p || s.closed {
		if s.reserved == p {
			s.reserved = nil
		}
		s.mu.Unlock()
		return errShuttingDown
	}
	now := s.b.now()
	p.createdAt, p.startsAt = now, now.Add(time.Duration(p.warning)*time.Minute)
	s.mu.Unlock()

	// Leave the slot reserved, not visible or armed, while performing disk I/O.
	// In particular, disarm and notice reads do not wait on this I/O.
	if keep != nil {
		if err := keep(); err != nil {
			s.release(p)
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reserved != p {
		return errShuttingDown
	}
	s.reserved = nil
	if s.closed {
		return errShuttingDown
	}
	// The published response and the timer must agree. Refuse a slow write rather
	// than publish a countdown that has lost a whole second of its warning.
	// The notice rounds up to whole seconds, so sub-second persistence is safe.
	var elapsed time.Duration
	if keep != nil {
		elapsed = s.b.now().Sub(now)
		if elapsed < 0 || elapsed >= time.Second {
			return domain.Conflict("The restore countdown could not be recorded promptly. Set it again.")
		}
	}
	// Install the timer first, but never let it fire or expose the countdown
	// until its committed response is durable. Keep disk I/O outside mu.
	ready := make(chan struct{})
	defer close(ready)
	stop := s.after(p.startsAt.Sub(now)-elapsed, func() { <-ready; s.fire(p) })
	if keep != nil && s.b.keys != nil && p.reqID != "" {
		s.reserved = p
		s.mu.Unlock()
		// Check shutdown and elapsed time after syncing the temporary file,
		// before the rename that commits the response. Keep the scheduling
		// lock through publication so shutdown cannot invalidate a commit.
		locked := false
		err := s.b.keys.commitCountdown(p, func() error {
			s.mu.Lock()
			locked = true
			if s.closed {
				return errShuttingDown
			}
			if elapsed := s.b.now().Sub(now); elapsed < 0 || elapsed >= time.Second {
				return domain.Conflict("The restore countdown could not be recorded promptly. Set it again.")
			}
			return nil
		})
		if !locked {
			s.mu.Lock()
		}
		s.reserved = nil
		if err != nil || s.closed {
			stop()
			if err != nil {
				return err
			}
			return errShuttingDown
		}
	}
	s.waiting, s.off, s.stop = p, nil, stop
	return nil
}

// withdraw takes back a countdown arm just set whose answer could not be written
// down. Nobody has called it off, so users see it go without a called-off notice.
func (s *restoreSched) withdraw(p *pendingRestore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting != p || s.held == p {
		return
	}
	if s.stop != nil {
		s.stop()
	}
	s.waiting, s.stop = nil, nil
}

// vacant tells whether a new restore could take the slot now, so a request that
// can't is refused before its slow checks run.
func (s *restoreSched) vacant() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy()
}

// release gives back a slot reserve held for p.
func (s *restoreSched) release(p *pendingRestore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reserved == p {
		s.reserved = nil
	}
}

// claim reserves an immediate start; started ends the reservation.
func (s *restoreSched) claim() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errShuttingDown
	}
	if err := s.busy(); err != nil {
		return err
	}
	s.starting, s.startedAt = true, s.b.now()
	return nil
}

// started marks an immediate restore the supervisor took as running.
func (s *restoreSched) started(p *pendingRestore, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting = false
	if id != "" {
		s.running, s.runningID, s.off = p, id, nil
	}
}

// unsureStart holds the slot for an immediate restore whose answer was lost: it shows
// as running, and confirm asks the supervisor what its request id did.
func (s *restoreSched) unsureStart(p *pendingRestore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting = false
	s.running, s.runningID, s.unsure, s.off = p, "", true, nil
}

// adopt marks rec running when a retry learns the supervisor took it after the run
// that asked lost its answer, so no new restore is set while it runs. A slot some
// other restore holds is left as it is.
func (s *restoreSched) adopt(by domain.Principal, rec supRestore) {
	if rec.Status == "completed" || rec.Status == "failed" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running != nil && s.unsure && rec.Request != "" && s.running.reqID == rec.Request {
		// The start this process held as unsure: now it knows.
		s.runningID, s.unsure = rec.ID, false
		return
	}
	if s.busy() != nil {
		return
	}
	s.running, s.runningID = &pendingRestore{src: restoreSource{backup: rec.BackupID}, by: by, createdAt: rec.Started, startsAt: rec.Started}, rec.ID
}

// hold stops the waiting restore's countdown while its call-off is audited. The
// restore stays shown and keeps its slot; fire skips it while it is held.
func (s *restoreSched) hold(setAt time.Time) (*pendingRestore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.waiting
	if p == nil {
		return nil, domain.NotFound("scheduled restore")
	}
	// A call-off from a page that showed an earlier restore never calls off a newer one.
	if !setAt.IsZero() && !p.createdAt.Equal(setAt) {
		return nil, domain.Conflict("That restore was already called off. Another restore is set now; reload to see it.")
	}
	if s.held == p {
		return nil, domain.Conflict("this restore is already being called off")
	}
	if s.stop != nil {
		s.stop()
	}
	s.stop, s.held = nil, p
	return p, nil
}

// resume gives p its countdown back, for the time it had left, after its call-off
// could not be audited. A countdown that ran out while held starts p now.
func (s *restoreSched) resume(p *pendingRestore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == p {
		s.held = nil
	}
	if s.closed || s.waiting != p {
		return
	}
	d := p.startsAt.Sub(s.b.now())
	if d < 0 {
		d = 0
	}
	s.stop = s.after(d, func() { s.fire(p) })
}

// callOff ends p once its call-off is audited.
func (s *restoreSched) callOff(p *pendingRestore) {
	s.mu.Lock()
	if s.held == p {
		s.held = nil
	}
	if s.waiting == p {
		s.waiting = nil
		s.off = &calledOff{p: p, outcome: "cancelled", at: s.b.now()}
	}
	s.mu.Unlock()
	s.b.releaseSource(p)
	s.b.dropFormUpload(p)
}

func (s *restoreSched) peek() *pendingRestore {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting
}

// fire starts p when its countdown ends, on the same path an immediate restore
// takes, as the admin who set it. It runs outside any request.
func (s *restoreSched) fire(p *pendingRestore) {
	s.mu.Lock()
	if s.closed || s.waiting != p || s.held == p {
		s.mu.Unlock()
		return
	}
	s.waiting, s.stop = nil, nil
	s.starting, s.startedAt = true, p.startsAt
	s.running, s.runningID, s.unsure = p, "", false
	if p.reqID == "" {
		p.reqID = newRequestID()
	}
	s.inflight.Add(1)
	s.mu.Unlock()
	defer s.inflight.Done()
	defer s.b.releaseSourceContext(s.quitCtx(), p)

	ctx, cancel := context.WithTimeout(s.quitCtx(), restoreStartTimeout())
	defer cancel()
	// The admin who set the countdown may have been deactivated, lost the admin
	// role, or had their token revoked since. Check again before restoring.
	err := s.b.stillAllowed(ctx, p.by)
	var rec supRestore
	if err == nil {
		rec, err = s.b.startRestore(withRestoreScheduled(withRestoreRequest(ctx, p.reqID), p.createdAt), p.by, p.src)
	}
	var un errUnsettled
	unsure := errors.As(err, &un)
	s.mu.Lock()
	s.starting = false
	switch {
	case err == nil:
		s.runningID = rec.ID
	case unsure:
		// The supervisor may be restoring: keep the slot and show the restore as
		// running until confirm learns what it did.
		s.unsure = true
	default:
		s.running = nil
		s.off = &calledOff{p: p, outcome: "did_not_start", at: s.b.now()}
	}
	s.mu.Unlock()
	switch {
	case unsure:
		log.Printf("backups: the restore of %s set for %s may have started; asking the supervisor: %v", p.src.desc(), s.shown(p.startsAt), err)
	case err != nil:
		s.didNotStart(p, err)
	}
}

// quitCtx is the context every countdown start runs under.
func (s *restoreSched) quitCtx() context.Context {
	s.quitOnce.Do(func() { s.quit, s.abort = context.WithCancel(context.Background()) })
	return s.quit
}

// close drops a waiting restore and ends a start still asking the supervisor, then
// waits for it to stop. The core gives that start shutdown's grace first, through
// wait, so close never holds the process past the shutdown deadline.
func (s *restoreSched) close() {
	if s == nil {
		return
	}
	if done := s.disarm(); done != nil {
		// Direct Close without StopRestores still gives cleanup its short timeout.
		<-done
	}
	s.quitCtx()
	s.abort()
	s.inflight.Wait()
}

// disarm drops a waiting restore and refuses new ones, without waiting for a start
// already asking the supervisor.
func (s *restoreSched) disarm() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	p := s.waiting
	if p != nil {
		if s.stop != nil {
			s.stop()
		}
		s.waiting, s.stop = nil, nil
		s.b.dropFormUpload(p)
		log.Printf("backups: shutting down drops the restore of %s set for %s; it will not start", p.src.desc(), s.shown(p.startsAt))
	}
	if p == nil || p.pinned == "" {
		s.mu.Unlock()
		return nil
	}
	// StopRestores must return before HTTP draining. The shutdown context
	// cancels this best-effort release if the remaining grace runs out.
	done := make(chan struct{})
	s.inflight.Go(func() {
		defer close(done)
		s.b.releaseSourceContext(s.quitCtx(), p)
	})
	s.mu.Unlock()
	return done
}

// wait waits for a start already asking the supervisor, until ctx ends. A start cut
// off here leaves its Idempotency-Key pending, and a retry asks what it did.
func (s *restoreSched) wait(ctx context.Context) {
	if s == nil {
		return
	}
	done := make(chan struct{})
	go func() { s.inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		log.Printf("backups: shutting down before a countdown's restore start had its answer")
		s.quitCtx()
		s.abort()
		<-done
	}
}

// newest is the supervisor's newest restore, read at most once a minute. A failed
// read keeps the last answer.
func (s *restoreSched) newest(ctx context.Context) *supRestore {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	now := s.b.now()
	if age := now.Sub(s.cacheAt); !s.cacheAt.IsZero() && age >= 0 && age < noticeCacheFor() {
		return s.latest
	}
	s.cacheAt = now
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var got struct {
		Restores []supRestore `json:"restores"`
	}
	if err := s.b.call(ctx, http.MethodGet, "/v1/restores", "", nil, &got); err != nil {
		return s.latest
	}
	s.latest = nil
	if len(got.Restores) > 0 {
		rec := got.Restores[0]
		s.latest = &rec
	}
	return s.latest
}

// track is the supervisor's record of restore id, read at most once a minute. A failed
// read keeps the last answer for that id.
func (s *restoreSched) track(ctx context.Context, id string) *supRestore {
	s.trackMu.Lock()
	defer s.trackMu.Unlock()
	now := s.b.now()
	if s.trackID == id {
		if age := now.Sub(s.trackAt); !s.trackAt.IsZero() && age >= 0 && age < noticeCacheFor() {
			return s.tracked
		}
	} else {
		s.trackID, s.tracked = id, nil
	}
	s.trackAt = now
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rec supRestore
	if err := s.b.call(ctx, http.MethodGet, "/v1/restores/"+id, "", nil, &rec); err != nil {
		return s.tracked
	}
	s.tracked = &rec
	return s.tracked
}

// notice is what every signed-in user sees about a restore.
func (s *restoreSched) notice(ctx context.Context) map[string]any {
	out := map[string]any{"state": "none", "starts_at": nil, "seconds_left": nil, "reason": "",
		"backup_made_at": nil, "outcome": nil, "at": nil, "restore_id": nil}
	if demo.Enabled || s.b.secret == "" {
		return out
	}
	s.confirm(ctx)
	now := s.b.now()
	fill := func(p *pendingRestore) {
		out["starts_at"] = p.startsAt.UTC()
		out["reason"] = p.reason
		out["backup_made_at"] = backupMadeAt(p.src.madeOf)
	}
	s.mu.Lock()
	waiting, running, runningID, off := s.waiting, s.running, s.runningID, s.off
	unsure := s.unsure && !s.starting
	s.mu.Unlock()
	switch {
	case waiting != nil:
		fill(waiting)
		out["state"] = "scheduled"
		out["seconds_left"] = secondsLeft(waiting.startsAt, now)
		return out
	case running != nil && unsure:
		// A start whose answer was lost keeps the slot (busy refuses a second restore)
		// but blocks nobody's work on its own: only the supervisor's word that a
		// restore is running, read below, puts staff behind the maintenance screen.
	case running != nil:
		// A restore the supervisor ended without stopping this core is not running.
		if runningID == "" || !s.ended(ctx, runningID) {
			fill(running)
			out["state"] = "running"
			if runningID != "" {
				out["restore_id"] = runningID
			}
			return out
		}
	case off != nil && now.Sub(off.at) < calledOffFor():
		fill(off.p)
		out["state"] = "called_off"
		out["outcome"] = off.outcome
		out["at"] = off.at.UTC()
		return out
	}
	rec := s.newest(ctx)
	if activeRestore(rec) {
		// A restore the supervisor runs that this core doesn't track, as after the core
		// restarted mid-restore: users see it running.
		out["state"] = "running"
		out["backup_made_at"] = backupMadeAt(rec.BackupID)
		out["restore_id"] = rec.ID
		return out
	}
	if leftForRecovery(rec) {
		out["state"] = "recovery_pending"
		out["restore_id"] = rec.ID
		out["backup_made_at"] = backupMadeAt(rec.BackupID)
		return out
	}
	if rec == nil || (rec.Status != "completed" && rec.Status != "failed") || rec.Finished.IsZero() || now.Sub(rec.Finished) >= finishedFor() {
		return out
	}
	out["state"] = "finished"
	out["outcome"] = rec.Status
	out["at"] = rec.Finished.UTC()
	out["backup_made_at"] = backupMadeAt(rec.BackupID)
	out["restore_id"] = rec.ID
	return out
}

// ended reports whether the supervisor's record of restore id says it finished. It
// reads that restore by its id, so a newer restore can't hide how this one ended.
func (s *restoreSched) ended(ctx context.Context, id string) bool {
	rec := s.track(ctx, id)
	if rec == nil || rec.ID != id || (rec.Status != "completed" && rec.Status != "failed" && !leftForRecovery(rec)) {
		return false
	}
	s.mu.Lock()
	if s.runningID == id {
		s.running, s.runningID = nil, ""
	}
	s.mu.Unlock()
	return true
}

// --- handlers ---

func (b *backups) getScheduled(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	p := b.sched.peek()
	if p == nil {
		writeErr(w, domain.NotFound("scheduled restore"))
		return
	}
	out := p.json()
	out["seconds_left"] = secondsLeft(p.startsAt, b.now())
	writeJSON(w, http.StatusOK, out)
}

// cancelScheduled calls off the waiting restore. A repeated Idempotency-Key gets the
// first 204 and calls off nothing, so a retry never calls off a restore set after it.
func (b *backups) cancelScheduled(w http.ResponseWriter, r *http.Request) {
	who, ok := b.admin(w, r)
	if !ok {
		return
	}
	var setAt time.Time
	if v := r.URL.Query().Get("created_at"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeErr(w, domain.Invalid("created_at", "created_at must be the waiting restore's created_at, as getScheduledRestore gives it"))
			return
		}
		setAt = t
	}
	status, _, err := b.keys.do(r.Context(), b, who, "cancelScheduledRestore", r.Header.Get("Idempotency-Key"), []byte(r.URL.RawQuery), func(string) (int, any, error) {
		p, err := b.sched.hold(setAt)
		if err != nil {
			return 0, nil, err
		}
		// The call-off takes effect only once the audit log records it: a call-off the
		// log can't record leaves the restore waiting, with the time it had left.
		// The record gets the time the countdown had left: one it can't make by then
		// gives the countdown back, and a countdown that ran out starts the restore.
		actx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), p.startsAt.Sub(b.now()))
		err = b.recordRestore(actx, who, p.src.entity(), "cancelled", p.src.desc())
		cancel()
		if err != nil {
			b.sched.resume(p)
			return 0, nil, err
		}
		b.sched.callOff(p)
		return http.StatusNoContent, nil, nil
	}, func(string) (int, any, bool, error) {
		// Only a durable completed answer proves the call-off won the race with the timer.
		// Never apply an interrupted cancellation to a later countdown.
		return 0, nil, false, domain.Conflict("The cancellation could not be confirmed. Check the restore history and current schedule.")
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(status)
}

// restoreNotice answers any signed-in user. Its read is passive (authenticate):
// the shell polls it, and polling must not keep an idle session signed in.
func (b *backups) restoreNotice(w http.ResponseWriter, r *http.Request) {
	c, err := b.app.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if c.Principal.UserID.IsZero() {
		writeErr(w, domain.Unauthenticated("sign in is required"))
		return
	}
	if err := c.RequireScopes("profile:read"); err != nil {
		writeErr(w, shared(err))
		return
	}
	n := b.sched.notice(r.Context())
	// Times show in the firm's zone, so staff working elsewhere see the firm's restore window.
	n["time_zone"] = b.firmZone(r.Context())
	// The admin writes the reason for the firm's people; clients see only the countdown.
	if !firmSide(c.Principal) {
		n["reason"] = ""
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, n)
}

// firmZone is the firm's time zone setting when it names a zone Go knows, else "".
func (b *backups) firmZone(ctx context.Context) string {
	if b.app.Settings == nil {
		return ""
	}
	zone, err := b.app.Settings.Get(ctx, "firm.time_zone")
	if err != nil || zone == "" {
		return ""
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return ""
	}
	return zone
}

// firmSide reports whether p works at the firm: any role but client.
func firmSide(p domain.Principal) bool {
	for _, r := range p.Roles {
		if r != domain.RoleClient {
			return true
		}
	}
	return false
}

// passiveRead marks the requests that authenticate without sliding a session's idle time:
// the notice read, and an MCP call of it (passiveMCP marked it before any gate ran).
func passiveRead(r *http.Request) bool {
	if on, _ := r.Context().Value(passiveCallKey{}).(bool); on {
		return true
	}
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && passivePath(r.URL.Path)
}

func passivePath(path string) bool { return path == "/api/v1/restore-notice" }

// passiveCallKey marks a POST /mcp whose one call is a passive read.
type passiveCallKey struct{}

// passiveMCP marks a POST /mcp that only calls getRestoreNotice, so the gates' and the
// endpoint's own sign-in check of /mcp don't slide the session either. It reads the body
// once, as mcp's own limit allows, and puts it back whole.
func (a *App) passiveMCP(r *http.Request) *http.Request {
	if r.Method != http.MethodPost || r.URL.Path != "/mcp" || r.Body == nil || r.Body == http.NoBody {
		return r
	}
	orig := r.Body
	head, err := io.ReadAll(io.LimitReader(orig, mcpBodyMax+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), orig), orig}
	if err != nil || len(head) > mcpBodyMax {
		return r
	}
	var call struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(head, &call) != nil || call.JSONRPC != "2.0" || call.Method != "tools/call" {
		return r
	}
	for _, t := range a.tools {
		if t.Name == call.Params.Name && (t.Method == http.MethodGet || t.Method == http.MethodHead) && passivePath(t.Path) {
			return r.WithContext(context.WithValue(r.Context(), passiveCallKey{}, true))
		}
	}
	return r
}

// stillAllowed checks at start time that whoever set a waiting restore may still
// start one.
func (b *backups) stillAllowed(ctx context.Context, by domain.Principal) error {
	if b.app == nil || b.app.Identity == nil {
		return errors.New("identity service unavailable")
	}
	return b.app.Identity.StillHolds(ctx, by, domain.RoleAdmin, "backups:admin")
}
