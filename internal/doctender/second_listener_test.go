package doctender

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// deadListener is the live router with a second listener whose key no longer works.
type deadListener struct {
	Models
	// up makes its health check pass, so the failure shows only when it is asked.
	up     bool
	asked  int
	checks int
}

const deadProvider = "connection:gone"

func (d *deadListener) Route(ctx context.Context, task string, check bool) (Route, error) {
	if check && task == TaskTranscription {
		return Route{Provider: deadProvider, Model: "second-ear"}, nil
	}
	return d.Models.Route(ctx, task, check)
}

func (d *deadListener) Health(ctx context.Context, provider string) error {
	if provider != deadProvider {
		return d.Models.Health(ctx, provider)
	}
	d.checks++
	if d.up {
		return nil
	}
	return errors.New("the key was refused")
}

func (d *deadListener) Call(ctx context.Context, req Request) (Response, error) {
	if req.Check && req.Task == TaskTranscription {
		d.asked++
		return Response{}, &ProviderDown{Provider: deadProvider, Err: errors.New("the key was refused")}
	}
	return d.Models.Call(ctx, req)
}

// A recording that the first listener can hear never waits for a second one that is down.
func TestARecordingDoesNotWaitForADeadSecondListener(t *testing.T) {
	e := newEnv(t)
	dead := &deadListener{Models: e.svc.d.Models}
	e.svc.d.Models = dead
	f := e.upload(e.staff, e.open, "call.wav", "audio/wav", toneWAV(onFor(3)))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("job %s %s %+v", j.Status, j.LastError, e.openExceptions(f.ID))
	}
	if _, md := e.markdown(e.attorney, f.ID); !strings.Contains(md, "Said: Speaker 1: steady tone") {
		t.Fatalf("transcript:\n%s", md)
	}
	if dead.checks == 0 || dead.asked != 0 {
		t.Fatalf("health checks %d, calls %d", dead.checks, dead.asked)
	}
}

// When the first transcript has a gap and the second listener can't answer, the first one
// hears the recording once more and the file goes to review. It doesn't wait.
func TestAGapWithADeadSecondListenerGoesToReview(t *testing.T) {
	for name, up := range map[string]bool{"known to be down": false, "fails when asked": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.set("doctender.retry_schedule", `["0s","0s","0s","0s","0s","0s"]`)
			dead := &deadListener{Models: e.svc.d.Models, up: up}
			e.svc.d.Models = dead
			pattern := onFor(100)
			for s := 30; s < 70; s++ {
				pattern[s] = false
			}
			f := e.upload(e.staff, e.open, "gap.wav", "audio/wav", toneWAV(pattern))
			e.drain()
			j := e.jobFor(f.ID)
			if j.Status != StatusException {
				t.Fatalf("job %s %s", j.Status, j.LastError)
			}
			u := e.unitsFor(j.ID)[0]
			if u.Status != unitFailed || !strings.Contains(u.LastError, "unexplained gap 00:00:30 to 00:01:10") {
				t.Fatalf("unit %s %q", u.Status, u.LastError)
			}
			if dead.asked != 1 {
				t.Fatalf("the second listener was asked %d times", dead.asked)
			}
			if ex := e.openExceptions(f.ID); len(ex) != 1 || ex[0].Kind != "extraction_failed" {
				t.Fatalf("exceptions %+v", ex)
			}
		})
	}
}
