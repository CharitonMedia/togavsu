package supervisor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

type demoLabels struct {
	cores []ContainerInfo
	err   error
}

func (r demoLabels) ListAllCores(context.Context) ([]ContainerInfo, error) { return r.cores, r.err }

func TestPublicDemoSupervisorImageMarker(t *testing.T) {
	ctx := context.Background()
	on, err := PublicDemoCore(ctx, demoLabels{cores: []ContainerInfo{{Labels: map[string]string{"togavsu.demo": "true"}, Running: false}}})
	if err != nil || !on {
		t.Fatal("stopped demo was not recognized", on, err)
	}
	if !demo.Enabled {
		for _, label := range []string{"false", ""} {
			on, err := PublicDemoCore(ctx, demoLabels{cores: []ContainerInfo{{Labels: map[string]string{"togavsu.demo": label}}}})
			if err != nil || on {
				t.Fatal("normal image was treated as demo", on, err)
			}
		}
	}
}
func TestPublicDemoSupervisorNoScheduledEgress(t *testing.T) {
	ctx := context.Background()
	check := func(context.Context) (bool, error) { return true, nil }
	// Nil storage, registry, runtime and journals ensure refusal precedes every
	// remote call and every backup write, for manual and scheduled operations.
	ops := &Operations{PublicDemo: check}
	if _, err := ops.CreateBackup(ctx, "nightly"); !errors.Is(err, ErrPublicDemo) {
		t.Fatal(err)
	}
	if err := ops.Prune(ctx, 0); !errors.Is(err, ErrPublicDemo) {
		t.Fatal(err)
	}
	for _, force := range []bool{true, false} {
		if _, err := (&Updater{PublicDemo: check}).Apply(ctx, force); !errors.Is(err, ErrPublicDemo) {
			t.Fatal(force, err)
		}
	}
	if err := (&Scheduler{Ops: ops}).Tick(ctx, time.Now()); err != nil {
		t.Fatal("disabled scheduler should be idle", err)
	}
	denied := errors.New("cannot determine core image")
	check = func(context.Context) (bool, error) { return false, denied }
	if demo.Enabled {
		return
	}
	// A firm install's backups and schedule go ahead when the label can't be read.
	shutting := &Operations{PublicDemo: check}
	shutting.shutting.Store(true)
	if _, err := shutting.CreateBackup(ctx, "nightly"); !errors.Is(err, ErrShuttingDown) {
		t.Fatal("backup stopped at the demo check", err)
	}
	if err := (&Operations{PublicDemo: check}).Prune(ctx, 0); err != nil {
		t.Fatal("prune stopped at the demo check", err)
	}
	if err := (&Scheduler{Ops: &Operations{PublicDemo: check}}).Tick(ctx, time.Now()); err == nil || errors.Is(err, denied) {
		t.Fatal("tick stopped at the demo check", err)
	}
	// An update still waits for a clear answer.
	if _, err := (&Updater{PublicDemo: check}).Apply(ctx, true); !errors.Is(err, denied) {
		t.Fatal("update went ahead without reading the label", err)
	}
}

func TestPublicDemoSupervisorCompiledMode(t *testing.T) {
	if !demo.Enabled {
		return
	}
	ctx := context.Background()
	if _, err := (&Operations{}).CreateBackup(ctx, "nightly"); !errors.Is(err, ErrPublicDemo) {
		t.Fatal(err)
	}
	if _, err := (&Updater{}).Apply(ctx, true); !errors.Is(err, ErrPublicDemo) {
		t.Fatal(err)
	}
}
