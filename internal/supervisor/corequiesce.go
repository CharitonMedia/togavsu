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

// quiesceModules asks the core to quiesce the modules whose volumes this backup
// copies and returns why each one that didn't answer quiet isn't, keyed by module,
// and whether the ask went out. Before it asks, it records the modules in the quiesce
// record, so a supervisor that stops before the resume wakes them on its next start;
// if the record can't be written, it doesn't ask. A module the core skipped (not
// running) has nothing in flight. A failed call leaves every module not quiet; the
// backup still pauses them and goes on.
func (s *Store) quiesceModules(ctx context.Context, backup string, mods []string) (map[string]string, bool) {
	notQuiet := map[string]string{}
	if s.Quiesce == nil || len(mods) == 0 {
		return notQuiet, false
	}
	s.quiesceGate.opened(backup)
	if err := s.markQuiesced(backup, mods); err != nil {
		s.quiesceGate.closed(backup)
		reason := "the supervisor couldn't record that it was asking the module to finish its work, so it didn't ask: " + Scrub(err.Error())
		for _, m := range mods {
			notQuiet[m] = reason
		}
		slog.Warn("backup: modules not asked to finish their work; they are paused as they are", "backup", backup, "err", err)
		return notQuiet, false
	}
	results, err := s.Quiesce.Quiesce(ctx, quiesceAction, backup, mods)
	if err != nil {
		for _, m := range mods {
			notQuiet[m] = Scrub(err.Error())
		}
		slog.Warn("backup: modules not asked to finish their work; they are paused as they are", "backup", backup, "err", err)
		return notQuiet, true
	}
	answered := map[string]bool{}
	for _, r := range results {
		answered[r.Module] = true
		if r.State != quiesceQuiet && r.State != quiesceSkip {
			reason := Scrub(r.Error)
			if reason == "" {
				reason = "the module answered " + r.State
			}
			notQuiet[r.Module] = reason
			slog.Warn("backup: module didn't finish its work before the copy", "backup", backup, "module", r.Module, "err", reason)
		}
	}
	for _, m := range mods {
		if !answered[m] {
			notQuiet[m] = "the core gave no answer for it"
		}
	}
	return notQuiet, true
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
				_, _, answered := s.tryResume(ctx, backup, mods)
				s.quiesceGate.mu.Unlock()
				if answered {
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
	results, err := s.Quiesce.Quiesce(ctx, resumeAction, backup, mods)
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
	already, err := s.markMailed(backup, module)
	if err != nil {
		slog.Warn("quiesce record not updated before mailing the admins", "module", module, "err", err)
	}
	if already {
		return
	}
	since := s.quiescedEntries(backup)[module].Since
	body := fmt.Sprintf("Backup %s asked the %s module to finish its work and hold its writes", backup, module)
	if !since.IsZero() {
		body += " at " + since.Format(time.RFC1123)
	}
	body += ". The module hasn't answered that it writes again, so it can't save anything yet. The supervisor keeps asking it. Restarting the module also lets it write again."
	if why != "" {
		body += "\n\nLast answer: " + why
	}
	if err := s.Outbox.Notify(ctx, "Module paused after a backup: "+module, body); err != nil {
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
