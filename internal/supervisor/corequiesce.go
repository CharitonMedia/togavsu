package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// CoreQuiescePath is the core's internal route that asks modules to finish their
// in-flight work before a backup copies their data folders, and to resume after
// (core ModuleQuiescePath). It takes the supervisor token as a bearer.
const CoreQuiescePath = "/internal/v1/module-quiesce"

// Quiesce actions and the states a module answers with.
const (
	quiesceAction = "quiesce"
	resumeAction  = "resume"
	quiesceQuiet  = "quiet"
	quiesceSkip   = "skipped"
)

// QuiesceResult is one module's answer, as the core reports it.
type QuiesceResult struct {
	Module string `json:"module"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

// ModuleQuiesce asks the core to quiesce or resume the named modules. Resume with no
// modules resumes every module that declares a quiesce path.
type ModuleQuiesce interface {
	Quiesce(ctx context.Context, action, backup string, modules []string) ([]QuiesceResult, error)
}

// CoreQuiesce is the supervisor's client for the core's quiesce route.
type CoreQuiesce struct {
	// Upstream returns the core's host:port. Empty uses core:8080.
	Upstream func() string
	Token    string
	HTTP     *http.Client
}

// Quiesce posts one quiesce or resume call to the core and returns each module's
// answer. A module finishing its work may take as long as that work takes, so the
// call has no time limit; the backup's context ends it.
func (c CoreQuiesce) Quiesce(ctx context.Context, action, backup string, modules []string) ([]QuiesceResult, error) {
	if c.Token == "" {
		return nil, errors.New("module quiesce: no supervisor token")
	}
	up := "core:8080"
	if c.Upstream != nil {
		up = c.Upstream()
	}
	if !strings.Contains(up, "://") {
		up = "http://" + up
	}
	if modules == nil {
		modules = []string{}
	}
	body, err := json.Marshal(map[string]any{"action": action, "backup": backup, "modules": modules})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(up, "/")+CoreQuiescePath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.Timeout = 0
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("module quiesce: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, coreStatus(res)
	}
	var out struct {
		Modules []QuiesceResult `json:"modules"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("module quiesce: %w", err)
	}
	return out.Modules, nil
}

// quiesceGate names the backups between their quiesce and their resume, so the
// startup resume leaves their modules to them. The
// fallback startup resume, sent when the quiesce record can't be read, names no
// backup, so a module takes it whatever it is quiet for; it only goes out while the
// count is zero, and the gate is held while it is in flight. rec guards the quiesce
// record.
type quiesceGate struct {
	mu   sync.Mutex
	open map[string]bool
	rec  sync.Mutex
	// firstWait, when set by tests, replaces the one second before the first retry.
	firstWait time.Duration
}

// opened marks backup as between its quiesce and its resume.
func (g *quiesceGate) opened(backup string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.open == nil {
		g.open = map[string]bool{}
	}
	g.open[backup] = true
}

// closed marks backup's resume as sent.
func (g *quiesceGate) closed(backup string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.open, backup)
}

// resumeMailAfter is how many tries to wake a module fail before the admins are
// told it is still holding its writes. The supervisor keeps trying after that.
const resumeMailAfter = 5

// pauseLimit is how long a backup waits for one module to finish its work and hold
// its writes. Patrick set it on Dec 11, 2026 (docs/decisions/2026-12-11-module-backup-pause-limit.md):
// past it, the backup copies the module's data as it is, marks that copy not quiet
// and mails the admins. A healthy module answers in seconds.
const pauseLimit = 3 * time.Minute

// pauseLimitText says pauseLimit in words for the admins' mail and the backup record.
const pauseLimitText = "3 minutes"

// pauseWaits are the pause asks backups are still waiting on, so a restore, a module
// change or another backup can call them off instead of waiting behind them.
type pauseWaits struct {
	mu    sync.Mutex
	waits map[string]context.CancelCauseFunc
}

// pauseCalledOff is why a pause ask ended before the module answered: limit is set
// when the module didn't answer within pauseLimit, and clear when a restore, a module
// change, another backup or an update called the ask off.
type pauseCalledOff struct {
	reason string
	limit  bool
}

func (p pauseCalledOff) Error() string { return p.reason }

// add registers the ask to module for backup and returns its context, which a stop
// cancels, and the func that drops it once the ask has its answer.
func (p *pauseWaits) add(ctx context.Context, backup, module string) (context.Context, func()) {
	wctx, cancel := context.WithCancelCause(ctx)
	key := backup + "\x00" + module
	p.mu.Lock()
	if p.waits == nil {
		p.waits = map[string]context.CancelCauseFunc{}
	}
	p.waits[key] = cancel
	p.mu.Unlock()
	return wctx, func() {
		p.mu.Lock()
		delete(p.waits, key)
		p.mu.Unlock()
		cancel(nil)
	}
}

// stop calls off every ask still waiting and reports how many there were.
func (p *pauseWaits) stop(reason string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cancel := range p.waits {
		cancel(pauseCalledOff{reason: reason})
	}
	return len(p.waits)
}

// StopPauseWaits calls off every pause ask a backup is still waiting on, so the
// caller (a restore, a module change, another backup or an update) doesn't wait
// behind a module that hasn't finished its work. The backup goes on at once: it
// copies each module whose ask was called off as it is, marks the copy not quiet and
// tells the admins. reason says what called the asks off.
func (s *Store) StopPauseWaits(reason string) {
	if s == nil {
		return
	}
	if n := s.pauseWaits.stop(reason); n > 0 {
		slog.Warn("backup: stopped waiting for modules to finish their work", "modules", n, "reason", reason)
	}
}

// pauseAnswer is one module's answer to its pause ask.
type pauseAnswer struct {
	module string
	hold   string
	// quiet is set when the module confirms it holds its writes.
	quiet bool
	why   string
	// calledOff is set when the limit or a stop ended the ask before the module
	// answered.
	calledOff bool
}

// waitLimit is the pause limit, or the one a test set.
func (s *Store) waitLimit() time.Duration {
	if s.pauseLimit > 0 {
		return s.pauseLimit
	}
	return pauseLimit
}

// askPause asks the core to quiesce one module and reads its answer. It waits up to
// the pause limit; a stop can end the wait sooner.
func (s *Store) askPause(ctx context.Context, backup, module string) pauseAnswer {
	a := pauseAnswer{module: module, hold: backup}
	lctx, cancel := context.WithTimeoutCause(ctx, s.waitLimit(), pauseCalledOff{reason: "it didn't finish within " + pauseLimitText, limit: true})
	defer cancel()
	var results []QuiesceResult
	err := lctx.Err()
	if err == nil {
		results, err = s.Quiesce.Quiesce(lctx, quiesceAction, backup, []string{module})
	}
	if err == nil {
		err = lctx.Err()
	}
	if err != nil {
		var off pauseCalledOff
		if errors.As(context.Cause(lctx), &off) {
			a.calledOff = true
			if off.limit {
				a.why = off.reason
			} else {
				a.why = "the backup stopped waiting for it to finish its work because " + off.reason
			}
			return a
		}
		a.why = Scrub(err.Error())
		return a
	}
	for _, r := range results {
		if r.Module != module {
			continue
		}
		switch r.State {
		case quiesceQuiet:
			a.quiet = true
		case quiesceSkip:
			a.why = "the core skipped a module with a running container"
		default:
			a.why = Scrub(r.Error)
			if a.why == "" {
				a.why = "the module answered " + r.State
			}
		}
		return a
	}
	a.why = "the core gave no answer for it"
	return a
}

// quiesceModules asks the core to quiesce the modules whose volumes this backup
// copies, one call per module, and returns why each one that didn't answer quiet
// isn't, keyed by module, and the modules it asked (the ones to resume after).
//
// No module waits on another: while any module is still finishing its work, each
// one that has answered is let go to write again, and asked again once none is
// still out, so only the module the backup waits on holds its writes. Each ask waits
// up to the pause limit. A module that doesn't answer in time, or whose ask a
// restore, a module change, another backup or an update calls off
// (StopPauseWaits), is copied as it is, its copy is marked not quiet, and the admins
// get one mail for it. Every backup asks every module again and waits the same
// limit; none is skipped because an earlier backup's ask ran out.
//
// Before it asks, it records the modules in the quiesce record, so a supervisor that
// stops before the resume wakes them on its next start; if the record can't be
// written, it doesn't ask. A skipped or failed call leaves a running module not
// quiet; the backup still pauses it and goes on.
func (s *Store) quiesceModules(ctx context.Context, backup string, mods []string) (map[string]string, map[string][]string) {
	notQuiet := map[string]string{}
	if s.Quiesce == nil || len(mods) == 0 {
		return notQuiet, nil
	}
	ask := append([]string(nil), mods...)
	// Register before writing the recovery record so competing operations can
	// cancel the waits even while that write is in progress.
	wctx, done := s.pauseWaits.add(ctx, backup, "")
	defer done()
	s.quiesceGate.opened(backup)
	if err := s.markQuiesced(backup, ask); err != nil {
		s.quiesceGate.closed(backup)
		reason := "the supervisor couldn't record that it was asking the module to finish its work, so it didn't ask: " + Scrub(err.Error())
		for _, m := range ask {
			notQuiet[m] = reason
		}
		slog.Warn("backup: modules not asked to finish their work; they are paused as they are", "backup", backup, "err", err)
		return notQuiet, nil
	}
	// One cancellation registration covers both waves and the interim resumes.
	// A resumed ID cannot be used again, so the copy wave gets its own ID.
	copyHold := backup + copyHoldSuffix
	holds := map[string][]string{}
	answers := make(chan pauseAnswer, len(ask))
	for _, m := range ask {
		go func() { answers <- s.askPause(wctx, backup, m) }()
	}
	record := func(a pauseAnswer) {
		if a.hold != "" {
			holds[a.hold] = append(holds[a.hold], a.module)
		}
		if !a.quiet {
			notQuiet[a.module] = a.why
			slog.Warn("backup: module didn't hold its writes through the copy", "backup", backup, "module", a.module, "err", a.why)
			if a.calledOff {
				s.mailPauseUnanswered(ctx, a.hold, a.module, a.why)
			}
		}
	}
	released := make(chan pauseAnswer, len(ask))
	release := func(ctx context.Context, a pauseAnswer) {
		left, why, _ := s.tryResume(ctx, a.hold, []string{a.module})
		if len(left) != 0 {
			a.quiet = false
			a.why = "interim resume not confirmed: " + why[a.module]
		}
		released <- a
	}

	again := 0
	for remaining := len(ask); remaining > 0; remaining-- {
		a := <-answers
		if a.quiet && (remaining > 1 || again > 0) {
			again++
			go release(wctx, a)
		} else {
			record(a)
		}
	}
	if again > 0 {
		s.quiesceGate.opened(copyHold)
	}
	// Finish the first releases before asking anyone to hold again. In
	// particular the last first-wave responder can write during the copy wave.
	var ready []string
	for range again {
		a := <-released
		if !a.quiet {
			record(a)
			continue
		}
		if wctx.Err() != nil {
			record(s.askPause(wctx, backup, a.module))
			continue
		}
		if err := s.moveQuiesce(backup, copyHold, a.module); err != nil {
			record(pauseAnswer{module: a.module, hold: backup, why: "couldn't record the second pause: " + Scrub(err.Error())})
			continue
		}
		ready = append(ready, a.module)
	}
	for _, m := range ready {
		go func() { answers <- s.askPause(wctx, copyHold, m) }()
	}

	// Allow replies that arrive together to form a quiet point. If the copy
	// wave stalls, release early responders while it is still waiting. There
	// is no third wave, so every released module has an unconfirmed copy.
	var together []pauseAnswer
	var grace <-chan time.Time
	var timer *time.Timer
	releasing := false
	again = 0
	gracePeriod := min(time.Second, s.waitLimit()/4)
	releaseForCopy := func(a pauseAnswer) {
		again++
		go func() {
			ctx, cancel := context.WithTimeout(wctx, gracePeriod)
			defer cancel()
			release(ctx, a)
		}()
	}
	for remaining := len(ready); remaining > 0; {
		select {
		case <-grace:
			grace = nil
			releasing = true
			for _, a := range together {
				releaseForCopy(a)
			}
			together = nil
		case a := <-answers:
			remaining--
			switch {
			case !a.quiet || remaining == 0:
				record(a)
			case releasing:
				releaseForCopy(a)
			default:
				together = append(together, a)
				if timer == nil {
					timer = time.NewTimer(gracePeriod)
					defer timer.Stop()
					grace = timer.C
				}
			}
		}
	}
	for _, a := range together {
		record(a)
	}
	for range again {
		a := <-released
		if a.quiet {
			a.quiet = false
			a.why = "the module was released while another module was still finishing its work"
		}
		// Keep the durable intent until post-copy cleanup, even when the
		// interim resume succeeded. The resume is fenced to this hold ID.
		record(a)
	}
	for _, hold := range []string{backup, copyHold} {
		if len(holds[hold]) == 0 {
			s.quiesceGate.closed(hold)
		}
	}
	return notQuiet, holds
}

const copyHoldSuffix = ":copy"

// mailPauseUnanswered tells the admins, once for module and backup, that the backup
// copied the module as it was because it didn't answer the pause.
func (s *Store) mailPauseUnanswered(ctx context.Context, backup, module, why string) {
	if s.Outbox == nil {
		return
	}
	body := fmt.Sprintf("Backup %s asked the %s module to finish its work and hold its writes. The module didn't answer, and the backup went on without it: %s.", strings.TrimSuffix(backup, copyHoldSuffix), module, why)
	body += " The backup copied the module's data folder as it was and marked that copy not quiet. The other modules were backed up as usual."
	body += " A not-quiet copy can be restored, but it is never used to clear the module's data when the module is uninstalled."
	body += "\n\nThe next backup asks the module again. If this keeps happening, disable the module and enable it again to restart it."
	if err := s.notifyQuiesce(ctx, backup, module, "Module didn't finish its work for a backup: "+module, body, false); err != nil {
		slog.Warn("admins not told a module didn't finish its work for a backup", "module", module, "err", err)
	}
}

// resumeModules tells the core, in the background, to let the modules write again,
// and tries until each module answers, since a module left quiet holds every write.
// The backup doesn't wait on it and holds no lock for it. The resume names the
// backup, and a module ignores a resume for a backup other than the one it is quiet
// for, so a late resume never lets writes run during a later backup's copy.
func (s *Store) resumeModules(ctx context.Context, backup string, mods []string) {
	if s.Quiesce == nil || len(mods) == 0 {
		return
	}
	s.quiesceGate.closed(backup)
	go s.resumeUntilDone(context.WithoutCancel(ctx), backup, mods)
}

// ResumeModules wakes every module the quiesce record says a backup left holding its
// writes, so a module a stopped supervisor left quiet writes again. Each resume names
// the backup that quieted the module, and it is tried until every module answers or
// ctx ends; a module still holding its writes after a few tries is mailed to the
// admins and tried again. A module that isn't running when the core asks has
// restarted, and a restarted module isn't quiet. If the record can't be read, it
// resumes every module that declares a quiesce path instead, once no backup has
// modules quiet.
func (s *Store) ResumeModules(ctx context.Context) {
	if s.Quiesce == nil {
		return
	}
	// A backup that started in this run resumes the modules it quieted; the record's other
	// entries are left from before the start.
	s.quiesceGate.mu.Lock()
	s.quiesceGate.rec.Lock()
	entries, err := s.readQuiesceRecord()
	s.quiesceGate.rec.Unlock()
	open := map[string]bool{}
	for b := range s.quiesceGate.open {
		open[b] = true
	}
	s.quiesceGate.mu.Unlock()
	if err != nil {
		slog.Warn("can't read which modules a backup left holding their writes; asking every module to write again", "err", err)
		s.resumeUntilDone(ctx, "", nil)
		return
	}
	byBackup := map[string][]string{}
	for _, e := range entries {
		if !open[e.Backup] {
			byBackup[e.Backup] = append(byBackup[e.Backup], e.Module)
		}
	}
	var wg sync.WaitGroup
	for backup, mods := range byBackup {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.resumeUntilDone(ctx, backup, mods)
		}()
	}
	wg.Wait()
}

func (s *Store) resumeUntilDone(ctx context.Context, backup string, mods []string) {
	all := len(mods) == 0
	wait := time.Second
	if s.quiesceGate.firstWait > 0 {
		wait = s.quiesceGate.firstWait
	}
	tries := map[string]int{}
	for ctx.Err() == nil {
		if all {
			s.quiesceGate.mu.Lock()
			if len(s.quiesceGate.open) == 0 {
				left, _, answered := s.tryResume(ctx, backup, mods)
				s.quiesceGate.mu.Unlock()
				if answered && len(left) == 0 {
					return
				}
			} else {
				s.quiesceGate.mu.Unlock()
			}
		} else {
			left, why, _ := s.tryResume(ctx, backup, mods)
			woke := minus(mods, left)
			if len(woke) > 0 {
				if err := s.markResumed(backup, woke); err != nil {
					slog.Warn("modules write again, but the quiesce record wasn't updated", "backup", backup, "err", err)
				}
			}
			if len(left) == 0 {
				return
			}
			for _, m := range left {
				tries[m]++
				if tries[m] == resumeMailAfter {
					s.mailStillQuiet(ctx, backup, m, why[m])
				}
			}
			mods = left
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}

// tryResume makes one resume call and returns the modules still to resume, why each
// didn't, and whether the core answered at all. A module the core leaves out of its
// answer is still to resume.
func (s *Store) tryResume(ctx context.Context, backup string, mods []string) ([]string, map[string]string, bool) {
	why := map[string]string{}
	resumeCtx, cancel := context.WithTimeout(ctx, s.waitLimit())
	defer cancel()
	results, err := s.Quiesce.Quiesce(resumeCtx, resumeAction, backup, mods)
	if err != nil {
		slog.Warn("modules not resumed yet; trying again", "backup", backup, "err", err)
		for _, m := range mods {
			why[m] = Scrub(err.Error())
		}
		return mods, why, false
	}
	var left []string
	answered := map[string]bool{}
	for _, r := range results {
		answered[r.Module] = true
		if r.State != "resumed" && r.State != quiesceSkip {
			reason := Scrub(r.Error)
			if reason == "" {
				reason = "the module answered " + r.State
			}
			slog.Warn("module not resumed yet; trying again", "backup", backup, "module", r.Module, "err", reason)
			why[r.Module] = reason
			left = append(left, r.Module)
		}
	}
	for _, m := range mods {
		if !answered[m] {
			why[m] = "the core gave no answer for it"
			left = append(left, m)
		}
	}
	return left, why, true
}

// mailStillQuiet tells the admins, once per module and backup, that a module is still
// holding its writes after a backup, so it can't save until it wakes.
func (s *Store) mailStillQuiet(ctx context.Context, backup, module, why string) {
	if s.Outbox == nil {
		return
	}
	since := s.quiescedEntries(backup)[module].Since
	body := fmt.Sprintf("Backup %s asked the %s module to finish its work and hold its writes", strings.TrimSuffix(backup, copyHoldSuffix), module)
	if !since.IsZero() {
		body += " at " + since.Format(time.RFC1123)
	}
	body += ". The module hasn't answered that it writes again, so it can't save anything yet. The supervisor keeps asking it. Restarting the module also lets it write again."
	if why != "" {
		body += "\n\nLast answer: " + why
	}
	err := s.notifyQuiesce(ctx, backup, module, "Module paused after a backup: "+module, body, true)
	if err != nil {
		slog.Warn("admins not told a module is still holding its writes", "module", module, "err", err)
	}
}

// minus returns the names in all that aren't in drop.
func minus(all, drop []string) []string {
	skip := map[string]bool{}
	for _, d := range drop {
		skip[d] = true
	}
	var out []string
	for _, a := range all {
		if !skip[a] {
			out = append(out, a)
		}
	}
	return out
}
