package supervisor

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// switchPass is a backup passphrase setting a test can change, as the core changes the
// file the supervisor reads.
type switchPass struct {
	mu   sync.Mutex
	pass string
}

func (p *switchPass) get() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pass, nil
}

func (p *switchPass) set(pass string) {
	p.mu.Lock()
	p.pass = pass
	p.mu.Unlock()
}

func carrySealedWith(t *testing.T, s *CarryStore, id, pass string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.Dir, id+".tgco"))
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	return Decrypt(&plain, bytes.NewReader(raw), pass) == nil
}

func TestCarryPassphraseChangeKeepsSetsReadable(t *testing.T) {
	pass := &switchPass{pass: "passphrase-A"}
	s := &CarryStore{Dir: CarryDir(t.TempDir()), Passphrase: pass.get}
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	one := testCarrySet("carry-20261211T010203Z-00000000000000a1", at)
	two := testCarrySet("carry-20261211T010204Z-00000000000000a2", at.Add(time.Second))
	for _, set := range []CarrySet{one, two} {
		if err := s.Save(set); err != nil {
			t.Fatal(err)
		}
	}
	pass.set("passphrase-B")
	got, _, err := s.Load(one.ID)
	if err != nil || got.ID != one.ID || got.Items[0].Saved[2] != one.Items[0].Saved[2] {
		t.Fatalf("set saved under A after the change to B: %+v %v", got, err)
	}
	for _, set := range []CarrySet{one, two} {
		if !carrySealedWith(t, s, set.ID, "passphrase-B") || carrySealedWith(t, s, set.ID, "passphrase-A") {
			t.Fatalf("%s is not sealed with the new passphrase alone", set.ID)
		}
	}
	// A supervisor that starts after the change knows only B and still opens both.
	fresh := &CarryStore{Dir: s.Dir, Passphrase: pass.get}
	for _, set := range []CarrySet{one, two} {
		if _, _, err := fresh.Load(set.ID); err != nil {
			t.Fatalf("%s after a restart: %v", set.ID, err)
		}
	}
	// A set saved after the change is sealed with B.
	three := testCarrySet("carry-20261211T010205Z-00000000000000a3", at.Add(2*time.Second))
	if err := s.Save(three); err != nil {
		t.Fatal(err)
	}
	if !carrySealedWith(t, s, three.ID, "passphrase-B") {
		t.Fatal("new set is not sealed with the current passphrase")
	}
	for _, name := range []string{one.ID + ".meta.json", one.ID + ".state.json"} {
		raw, err := os.ReadFile(filepath.Join(s.Dir, name))
		if err == nil && (strings.Contains(string(raw), "passphrase-A") || strings.Contains(string(raw), "passphrase-B")) {
			t.Fatalf("%s holds a passphrase", name)
		}
	}
}

// A backup or restore reads the passphrase through Operations; that read seals the sets
// again too, before any carry-over request comes.
func TestCarryPassphraseChangeSeenByOperations(t *testing.T) {
	pass := &switchPass{pass: "passphrase-A"}
	s := &CarryStore{Dir: CarryDir(t.TempDir()), Passphrase: pass.get}
	set := testCarrySet("carry-20261211T010203Z-00000000000000b1", time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC))
	if err := s.Save(set); err != nil {
		t.Fatal(err)
	}
	pass.set("passphrase-B")
	ops := &Operations{Passphrase: pass.get, Carryover: &Carryover{Store: s}}
	if _, err := ops.snapshotPass(); err != nil {
		t.Fatal(err)
	}
	if !carrySealedWith(t, s, set.ID, "passphrase-B") {
		t.Fatal("snapshotPass did not seal the set again with the new passphrase")
	}
}

// A set sealed with a passphrase the store never held stays unreadable, answers a stable
// code, and doesn't keep the list or the other sets from answering.
func TestCarryPassphraseUnreadableSet(t *testing.T) {
	dir := CarryDir(t.TempDir())
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	old := testCarrySet("carry-20261211T010203Z-00000000000000c1", at)
	if err := (&CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-gone", nil }}).Save(old); err != nil {
		t.Fatal(err)
	}
	s := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-now", nil }}
	newer := testCarrySet("carry-20261211T010204Z-00000000000000c2", at.Add(time.Second))
	if err := s.Save(newer); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Load(old.ID)
	if !errors.Is(err, ErrCarryUnreadable) || !errors.Is(err, ErrDecrypt) {
		t.Fatalf("unreadable set: %v", err)
	}
	if code, status := PublicCode(err); code != "carryover_unreadable" || status != http.StatusConflict {
		t.Fatalf("code %s %d", code, status)
	}
	if code, _ := PublicCode(ErrDecrypt); code != "decrypt_failed" {
		t.Fatalf("ErrDecrypt now maps to %s", code)
	}
	if _, _, err := s.Load(newer.ID); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	if !carrySealedWith(t, s, old.ID, "passphrase-gone") {
		t.Fatal("the unreadable set was changed")
	}

	c := &Carryover{Store: s, Gate: &Gate{}}
	srv := httptest.NewServer(NewMux("local-token", &Operations{Gate: c.Gate, Carryover: c}, nil))
	defer srv.Close()
	res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers/"+old.ID, "")
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"error":"carryover_unreadable"`) || strings.Contains(string(body), "passphrase-") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodGet, "/v1/carryovers", "")
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), old.ID) || !strings.Contains(string(body), newer.ID) {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}
