package egress

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestCallerCacheCountsLookupsAndUsesCurrentPermissions(t *testing.T) {
	mods := []Module{{ID: "clock", Enabled: true}, {ID: "mail", Enabled: true}}
	addresses := map[string]string{"togavsu-mod-clock": "10.1.0.2", "togavsu-mod-mail": "10.1.0.3"}
	lookups := 0
	p := &Proxy{callerNow: func() time.Time { return time.Unix(1, 0) }, Modules: func(context.Context) ([]Module, error) { return mods, nil }, Resolver: resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookups++
		return []net.IPAddr{{IP: net.ParseIP(addresses[host])}}, nil
	})}
	call := func(ip, wantID string) Module {
		t.Helper()
		m, err := p.caller(context.Background(), net.JoinHostPort(ip, "12345"))
		if wantID == "" {
			if err == nil {
				t.Fatal("unknown peer accepted")
			}
		} else if err != nil || m.ID != wantID {
			t.Fatalf("caller=%+v err=%v", m, err)
		}
		return m
	}
	for i := 0; i < 100; i++ {
		call("10.1.0.2", "clock")
		call("::ffff:10.1.0.3", "mail")
	}
	if lookups != 201 {
		t.Fatalf("known peers caused %d lookups", lookups)
	}
	mods[0].Enabled = false
	mods[0].Network = []modules.NetworkEntry{{Host: "new.example.com"}}
	m := call("10.1.0.2", "clock")
	if m.Enabled || len(m.Network) != 1 || m.Network[0].Host != "new.example.com" || lookups != 202 {
		t.Fatalf("stale permissions: %+v lookups=%d", m, lookups)
	}
	for i := 0; i < 100; i++ {
		call("10.1.0.99", "")
	}
	if lookups != 204 {
		t.Fatalf("unknown burst caused %d lookups", lookups)
	}
	addresses["togavsu-mod-clock"] = "10.1.0.4"
	call("10.1.0.4", "clock")
	if lookups != 206 {
		t.Fatalf("new module address caused %d lookups", lookups)
	}
	call("10.1.0.2", "")
	for i := 0; i < 20; i++ {
		call("10.1.0.2", "")
	}
	if lookups != 208 {
		t.Fatalf("retired address burst caused %d lookups", lookups)
	}
	mods = append(mods, Module{ID: "new"})
	addresses["togavsu-mod-new"] = "10.1.0.99"
	call("10.1.0.99", "new") // formerly negative, now installed
	if lookups != 211 {
		t.Fatalf("install caused %d lookups", lookups)
	}
	mods = mods[1:]
	call("10.1.0.4", "") // removed module must lose access
	if lookups != 213 {
		t.Fatalf("uninstall caused %d lookups", lookups)
	}
}

func TestCallerCacheSharesConcurrentUnknownBurst(t *testing.T) {
	var lookups int
	p := &Proxy{callerNow: func() time.Time { return time.Unix(1, 0) }, Modules: func(context.Context) ([]Module, error) { return []Module{{ID: "clock"}, {ID: "mail"}}, nil }, Resolver: resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
		lookups++ // caller refresh holds its mutex
		return []net.IPAddr{{IP: net.ParseIP("10.1.0.2")}}, nil
	})}
	// Both modules resolving to one IP remain ambiguous after caching.
	if _, err := p.caller(context.Background(), "10.1.0.2:12345"); err == nil {
		t.Fatal("ambiguous peer accepted")
	}
	var group sync.WaitGroup
	for i := 0; i < 100; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := p.caller(context.Background(), "10.1.0.99:12345"); err == nil {
				t.Error("unknown peer accepted")
			}
		}()
	}
	group.Wait()
	if lookups != 4 {
		t.Fatalf("concurrent unknown burst caused %d lookups", lookups)
	}
	if _, err := p.caller(context.Background(), "10.1.0.2:12345"); err == nil || lookups != 4 {
		t.Fatalf("ambiguous cache: err=%v lookups=%d", err, lookups)
	}
}

func TestCallerCacheFailsClosedOnLookupAndSnapshotErrors(t *testing.T) {
	lookups := 0
	var snapshotErr error
	p := &Proxy{callerNow: func() time.Time { return time.Unix(1, 0) }, Modules: func(context.Context) ([]Module, error) { return []Module{{ID: "clock"}}, snapshotErr }, Resolver: resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
		lookups++
		return nil, errors.New("DNS unavailable")
	})}
	for i := 0; i < 20; i++ {
		if _, err := p.caller(context.Background(), "10.1.0.2:12345"); err == nil {
			t.Fatal("failed DNS accepted")
		}
	}
	if lookups != 1 {
		t.Fatalf("failed lookup burst caused %d lookups", lookups)
	}
	snapshotErr = errors.New("database unavailable")
	if _, err := p.caller(context.Background(), "10.1.0.2:12345"); !errors.Is(err, snapshotErr) {
		t.Fatal(err)
	}
}
