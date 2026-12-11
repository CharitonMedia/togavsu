package supervisor

import (
	"bytes"
	"encoding/json"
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

// testRingKey is a fixed installer field key for the key ring tests.
func testRingKey() []byte {
	return bytes.Repeat([]byte{0x5a}, 32)
}

func readRing(t *testing.T, s *CarryStore) (carryRing, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.Dir, carryRingFile))
	if err != nil {
		t.Fatal(err)
	}
	var r carryRing
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r, string(raw)
}

func outboxNotices(t *testing.T, o *Outbox) []Notice {
	t.Helper()
	list, err := o.List()
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return list
}

// The passphrase changes while the supervisor is stopped. The restarted supervisor reads
// only the new one, opens the list with the earlier one from the key ring, seals it
// again with the new one, and drops the earlier one from the ring.
func TestCarryPassphraseRotatedWhileStopped(t *testing.T) {
	dir := CarryDir(t.TempDir())
	outbox := OpenOutbox(filepath.Join(t.TempDir(), "outbox.jsonl"))
	pass := &switchPass{pass: "passphrase-A"}
	before := &CarryStore{Dir: dir, Passphrase: pass.get, Key: testRingKey(), Outbox: outbox}
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	one := testCarrySet("carry-20261211T010203Z-00000000000000d1", at)
	two := testCarrySet("carry-20261211T010204Z-00000000000000d2", at.Add(time.Second))
	for _, set := range []CarrySet{one, two} {
		if err := before.Save(set); err != nil {
			t.Fatal(err)
		}
	}
	ring, text := readRing(t, before)
	if len(ring.Keys) != 1 || ring.Keys[0].Sealed == "" || strings.Contains(text, "passphrase-A") {
		t.Fatalf("ring after the first save: %s", text)
	}
	idA := ring.Keys[0].ID
	if m, err := before.Meta(one.ID); err != nil || m.KeyID != idA {
		t.Fatalf("header names %q, want %q (%v)", m.KeyID, idA, err)
	}

	// Stopped: the core writes passphrase B. Nothing in this process sees the change.
	pass.set("passphrase-B")
	after := &CarryStore{Dir: dir, Passphrase: pass.get, Key: testRingKey(), Outbox: outbox}
	list, err := after.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("list after the restart: %d %v", len(list), err)
	}
	got, _, err := after.Load(one.ID)
	if err != nil || got.ID != one.ID || got.Items[0].Saved[2] != one.Items[0].Saved[2] {
		t.Fatalf("list sealed with A after a restart with B: %+v %v", got, err)
	}
	ring, text = readRing(t, after)
	if len(ring.Keys) != 1 || ring.Keys[0].ID == idA || strings.Contains(text, "passphrase-") {
		t.Fatalf("ring after the restart still keeps A or holds plaintext: %s", text)
	}
	for _, set := range []CarrySet{one, two} {
		if !carrySealedWith(t, after, set.ID, "passphrase-B") || carrySealedWith(t, after, set.ID, "passphrase-A") {
			t.Fatalf("%s is not sealed with the new passphrase alone", set.ID)
		}
		if m, err := after.Meta(set.ID); err != nil || m.KeyID != ring.Keys[0].ID {
			t.Fatalf("%s header names %q, want %q (%v)", set.ID, m.KeyID, ring.Keys[0].ID, err)
		}
	}
	if n := outboxNotices(t, outbox); len(n) != 0 {
		t.Fatalf("a recovered list sent notices: %+v", n)
	}
}

// Load seals again a list the pass over all lists missed: it opens with the earlier
// passphrase the header names and is sealed with the current one.
func TestCarryPassphraseLoadSealsAgain(t *testing.T) {
	dir := CarryDir(t.TempDir())
	before := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-A", nil }, Key: testRingKey()}
	set := testCarrySet("carry-20261211T010203Z-00000000000000e1", time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC))
	if err := before.Save(set); err != nil {
		t.Fatal(err)
	}
	after := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-B", nil }, Key: testRingKey()}
	// Note B without the pass over all lists, as if the pass had stopped short.
	after.rot.Lock()
	id, held := after.holdLocked("passphrase-B")
	after.known, after.knownID, after.held = "passphrase-B", id, held
	after.rot.Unlock()
	if !held || !carrySealedWith(t, after, set.ID, "passphrase-A") {
		t.Fatal("setup: the list should still be sealed with A")
	}
	if _, _, err := after.Load(set.ID); err != nil {
		t.Fatal(err)
	}
	if !carrySealedWith(t, after, set.ID, "passphrase-B") || carrySealedWith(t, after, set.ID, "passphrase-A") {
		t.Fatal("Load did not seal the list again with the current passphrase")
	}
	if m, err := after.Meta(set.ID); err != nil || m.KeyID != id {
		t.Fatalf("header names %q, want %q (%v)", m.KeyID, id, err)
	}
}

// A list sealed with a passphrase the store no longer holds (no installer key kept it,
// or the key changed) answers the plain error, is kept as it is, and notifies the admin
// once.
func TestCarryPassphraseGoneNotifies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []byte
	}{
		{"no installer key", nil, nil},
		{"installer key changed", testRingKey(), bytes.Repeat([]byte{0x33}, 32)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := CarryDir(t.TempDir())
			outbox := OpenOutbox(filepath.Join(t.TempDir(), "outbox.jsonl"))
			before := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-A", nil }, Key: tc.before}
			set := testCarrySet("carry-20261211T010203Z-00000000000000f1", time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC))
			if err := before.Save(set); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, set.ID+".tgco"))
			if err != nil {
				t.Fatal(err)
			}
			after := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-B", nil }, Key: tc.after, Outbox: outbox}
			if list, err := after.List(); err != nil || len(list) != 1 {
				t.Fatalf("list: %d %v", len(list), err)
			}
			for range 3 {
				_, _, err := after.Load(set.ID)
				if !errors.Is(err, ErrCarryUnreadable) || !errors.Is(err, ErrDecrypt) || !strings.Contains(err.Error(), "earlier reload passphrase") {
					t.Fatalf("load: %v", err)
				}
				if code, status := PublicCode(err); code != "carryover_unreadable" || status != http.StatusConflict {
					t.Fatalf("code %s %d", code, status)
				}
			}
			cur, err := os.ReadFile(filepath.Join(dir, set.ID+".tgco"))
			if err != nil || !bytes.Equal(cur, raw) {
				t.Fatalf("the list was changed or removed: %v", err)
			}
			if _, err := after.Meta(set.ID); err != nil {
				t.Fatalf("the header was removed: %v", err)
			}
			notices := outboxNotices(t, outbox)
			if len(notices) != 1 || !strings.Contains(notices[0].Body, set.ID) || !strings.Contains(notices[0].Body, "earlier reload passphrase") ||
				!strings.Contains(notices[0].Body, "nothing was deleted") || strings.Contains(notices[0].Body, "passphrase-") {
				t.Fatalf("notices: %+v", notices)
			}
			// The ring keeps the check value the list names, so the list opens again once
			// the setting goes back to A.
			back := &CarryStore{Dir: dir, Passphrase: func() (string, error) { return "passphrase-A", nil }, Key: tc.after}
			if _, _, err := back.Load(set.ID); err != nil {
				t.Fatalf("after the setting went back: %v", err)
			}
		})
	}
}

// With no change of passphrase the store seals with it, names it in each header, keeps
// one ring entry, rewrites nothing after a restart, and sends no notice.
func TestCarryPassphraseUnchangedAcrossRestart(t *testing.T) {
	dir := CarryDir(t.TempDir())
	outbox := OpenOutbox(filepath.Join(t.TempDir(), "outbox.jsonl"))
	get := func() (string, error) { return "passphrase-A", nil }
	s := &CarryStore{Dir: dir, Passphrase: get, Key: testRingKey(), Outbox: outbox}
	set := testCarrySet("carry-20261211T010203Z-0000000000000101", time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC))
	if err := s.Save(set); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, set.ID+".tgco"))
	if err != nil {
		t.Fatal(err)
	}
	ring, _ := readRing(t, s)
	again := &CarryStore{Dir: dir, Passphrase: get, Key: testRingKey(), Outbox: outbox}
	if _, err := again.List(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := again.Load(set.ID); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(filepath.Join(dir, set.ID+".tgco"))
	ring2, _ := readRing(t, again)
	if !bytes.Equal(cur, raw) || len(ring2.Keys) != 1 || ring2.Keys[0] != ring.Keys[0] {
		t.Fatalf("a restart with the same passphrase rewrote the list or the ring: %+v %+v", ring, ring2)
	}
	if m, _ := again.Meta(set.ID); m.KeyID != ring.Keys[0].ID {
		t.Fatalf("header names %q", m.KeyID)
	}
	if n := outboxNotices(t, outbox); len(n) != 0 {
		t.Fatalf("notices: %+v", n)
	}
}
