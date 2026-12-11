package supervisor

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Carry-over sets and a change of the backup passphrase.
//
// The core writes the Backup passphrase setting to the file the supervisor reads
// (core.PassphraseFile), and the supervisor reads that file again on each use, so
// nothing tells the store that the passphrase changed. The store remembers, in memory,
// the passphrase its sets are sealed with (known). Each read of the passphrase through
// the store (Save, Load, List) and each backup, restore or update that reads it
// (Operations.snapshotPass calls NotePassphrase) compares the two. On a change it seals
// every set again with the new passphrase and only then remembers the new one. Backup
// archives work another way: each keeps the passphrase it was made with, and a restore
// asks for it.
//
// The passphrase can also change while the supervisor is stopped, so the first one a
// restarted supervisor reads may not be the one its sets are sealed with. The key ring
// (keyring.json in the carry-over directory) covers that. It holds, for each passphrase
// sets were sealed with, a check value (a PBKDF2 hash with the ring's salt, as costly to
// guess as a sealed set) and the passphrase itself sealed with the installer field key,
// the way the destination book keeps destination secrets. Each set's header names the
// check value of the passphrase its rows are sealed with (CarryMeta.KeyID). The store
// writes a passphrase to the ring before it seals any set with it. After a restart, or a
// change, it opens each set sealed with an earlier passphrase from the ring and seals it
// again with the current one; Load does the same for a set the pass missed. Once no set
// names an earlier passphrase, the ring drops it. A passphrase is never logged and never
// written except sealed in the ring.
//
// A set that opens with no passphrase the store holds is left as it is, never removed:
// the installer key was missing or changed, the set was saved before the ring was kept,
// or its file is damaged. Load answers it with ErrCarryUnreadable, the admin gets one
// notice through the outbox, and it opens again if the setting goes back to the
// passphrase it was sealed with.

// ErrCarryUnreadable is a set that doesn't open with any backup passphrase the store
// holds. It is also ErrDecrypt. The API answers it with 409 carryover_unreadable.
var ErrCarryUnreadable error = carryUnreadable{}

type carryUnreadable struct{}

func (carryUnreadable) Error() string {
	return "this carry-over list was sealed with an earlier reload passphrase (the Backup passphrase setting in use when it was saved) that the supervisor no longer holds; it opens again if the Backup passphrase setting goes back to that passphrase"
}

func (carryUnreadable) Is(target error) bool { return target == ErrDecrypt }

// errCarryChanged is a set whose rows changed or went away while the store sealed it
// again, so the store left it to whoever got there first.
var errCarryChanged = errors.New("carry-over list changed while it was sealed again")

const (
	// carryRingFile is the key ring's name in the carry-over directory. It matches
	// none of the set suffixes, so the list and the passes over sets skip it.
	carryRingFile = "keyring.json"
	// carrySealPrefix marks a passphrase sealed with the installer field key.
	carrySealPrefix = "carryseal:v1:"
	carryKeyIDBytes = 8
	carryKeyIDLabel = "togavsu carry-over key id"
)

// carryRing is the key ring file.
type carryRing struct {
	Salt       []byte         `json:"salt"`
	Iterations int            `json:"iterations"`
	Keys       []carryRingKey `json:"keys"`
}

// carryRingKey is one passphrase sets were sealed with: its check value and, when the
// store has an installer field key, the passphrase sealed with that key.
type carryRingKey struct {
	ID     string    `json:"id"`
	Sealed string    `json:"sealed,omitempty"`
	Added  time.Time `json:"added"`
}

// keyID is pass's check value in r. A nil ring has none.
func (r *carryRing) keyID(pass string) string {
	if r == nil || pass == "" {
		return ""
	}
	salt := append(append([]byte(nil), r.Salt...), carryKeyIDLabel...)
	return hex.EncodeToString(pbkdf2Key([]byte(pass), salt, r.Iterations, carryKeyIDBytes))
}

// NotePassphrase tells the store the current backup passphrase. The first one it hears
// after a start, and each different one later, is written to the key ring, and every
// set sealed with another passphrase the store holds is sealed again with pass. A
// failure is logged and tried again on the next call; until then new sets are sealed
// with the passphrase before, so every set the store can open shares one passphrase.
func (s *CarryStore) NotePassphrase(pass string) {
	if s == nil || s.Dir == "" || pass == "" {
		return
	}
	s.rot.RLock()
	same := s.known == pass && s.held
	s.rot.RUnlock()
	if same {
		return
	}
	s.rot.Lock()
	defer s.rot.Unlock()
	if s.known == pass && s.held {
		return
	}
	id, held := s.holdLocked(pass)
	if s.known == pass && !held {
		// The sets already share pass; only the ring record is missing.
		return
	}
	old := s.known
	n, refs, err := s.resealLocked(old, pass, id)
	if err != nil {
		slog.Warn("carry-over: some lists are still sealed with an earlier backup passphrase; the store tries again on its next read",
			"sealed_again", n, "error", Scrub(err.Error()))
		if old != "" && old != pass {
			return
		}
	}
	s.known, s.knownID, s.held = pass, id, held
	if err == nil && held {
		s.pruneLocked(id, refs)
	}
	if n > 0 {
		slog.Info("carry-over: lists sealed again with the current backup passphrase", "lists", n)
	}
}

// holdLocked writes pass to the key ring when the ring doesn't hold it yet, and returns
// its check value and whether the ring file records it. The caller holds rot.
func (s *CarryStore) holdLocked(pass string) (string, bool) {
	if s.ring == nil {
		if err := s.loadRingLocked(); err != nil {
			slog.Warn("carry-over: the key ring can't be read; lists sealed with an earlier backup passphrase may not open after a restart",
				"error", Scrub(err.Error()))
			return "", false
		}
	}
	id := s.knownID
	if s.known != pass || id == "" {
		id = s.ring.keyID(pass)
	}
	if err := s.ringPutLocked(id, pass); err != nil {
		slog.Warn("carry-over: the backup passphrase was not written to the key ring; the store tries again on its next read",
			"error", Scrub(err.Error()))
		return id, false
	}
	return id, true
}

// loadRingLocked reads the key ring, or starts an empty one when there is no file. A
// ring that doesn't parse is an error and is never written over. The caller holds rot.
func (s *CarryStore) loadRingLocked() error {
	raw, err := os.ReadFile(filepath.Join(filepath.Clean(s.Dir), carryRingFile))
	if os.IsNotExist(err) {
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		s.ring = &carryRing{Salt: salt, Iterations: kdfIterations}
		return nil
	}
	if err != nil {
		return err
	}
	var r carryRing
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Salt) < 16 || r.Iterations < minKDFIterations || r.Iterations > maxKDFIterations {
		return fmt.Errorf("carry-over key ring: %w", ErrArchive)
	}
	s.ring = &r
	return nil
}

// ringPutLocked records pass under id, sealing it with the installer key when there is
// one. An entry that already holds pass, or that can't hold it without a key, is kept as
// it is. The caller holds rot.
func (s *CarryStore) ringPutLocked(id, pass string) error {
	sealed, err := s.sealRingPass(id, pass)
	if err != nil {
		return err
	}
	next := *s.ring
	next.Keys = append([]carryRingKey(nil), s.ring.Keys...)
	found := false
	for i, k := range next.Keys {
		if k.ID != id {
			continue
		}
		found = true
		if sealed == "" {
			return nil
		}
		if p, ok := s.openRingPass(k); ok && p == pass {
			return nil
		}
		next.Keys[i].Sealed = sealed
	}
	if !found {
		next.Keys = append(next.Keys, carryRingKey{ID: id, Sealed: sealed, Added: time.Now().UTC()})
	}
	if err := s.writeRingLocked(&next); err != nil {
		return err
	}
	s.ring = &next
	return nil
}

// pruneLocked drops every passphrase from the ring but the current one (id) and those a
// set still names (refs). The caller holds rot.
func (s *CarryStore) pruneLocked(id string, refs map[string]bool) {
	if s.ring == nil {
		return
	}
	var keep []carryRingKey
	for _, k := range s.ring.Keys {
		if k.ID == id || refs[k.ID] {
			keep = append(keep, k)
		}
	}
	if len(keep) == len(s.ring.Keys) {
		return
	}
	next := *s.ring
	next.Keys = keep
	if err := s.writeRingLocked(&next); err != nil {
		slog.Warn("carry-over: earlier backup passphrases no list needs were not dropped from the key ring; the store tries again after the next change",
			"error", Scrub(err.Error()))
		return
	}
	s.ring = &next
}

func (s *CarryStore) writeRingLocked(r *carryRing) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(filepath.Clean(s.Dir), carryRingFile), mustJSON(r), 0o600)
}

// ringAEAD is the cipher for passphrases in the ring, from the installer field key.
func (s *CarryStore) ringAEAD() (cipher.AEAD, bool) {
	if len(s.Key) != 32 {
		return nil, false
	}
	block, err := aes.NewCipher(s.Key)
	if err != nil {
		return nil, false
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, false
	}
	return aead, true
}

// sealRingPass seals pass for the ring entry id. Without an installer key it is "".
func (s *CarryStore) sealRingPass(id, pass string) (string, error) {
	aead, ok := s.ringAEAD()
	if !ok {
		return "", nil
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(pass), []byte(carrySealPrefix+id))
	return carrySealPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// openRingPass is the passphrase a ring entry holds, when the installer key opens it.
func (s *CarryStore) openRingPass(k carryRingKey) (string, bool) {
	aead, ok := s.ringAEAD()
	if !ok || !strings.HasPrefix(k.Sealed, carrySealPrefix) {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(k.Sealed, carrySealPrefix))
	ns := aead.NonceSize()
	if err != nil || len(raw) < ns {
		return "", false
	}
	plain, err := aead.Open(nil, raw[:ns], raw[ns:], []byte(carrySealPrefix+k.ID))
	if err != nil || len(plain) == 0 {
		return "", false
	}
	return string(plain), true
}

// sealKey is the passphrase to seal and open sets with once pass, the passphrase just
// read, has been noted: the one the store's sets share. The caller holds rot for reading.
func (s *CarryStore) sealKey(pass string) string {
	if s.known != "" {
		return s.known
	}
	return pass
}

// sealID is the check value of sealKey(pass), or "" when the ring can't be read. The
// caller holds rot for reading.
func (s *CarryStore) sealID(pass string) string {
	if s.known != "" {
		return s.knownID
	}
	return s.ring.keyID(pass)
}

// openWith opens a set's sealed rows. It tries the passphrase the header names (hint),
// then each of first, then every other passphrase in the ring, newest first. It returns
// the rows and the passphrase that opened them. A set no passphrase opens is
// ErrCarryUnreadable; a file whose form is damaged returns Decrypt's error. The caller
// holds rot.
func (s *CarryStore) openWith(raw []byte, hint string, first ...string) ([]byte, string, error) {
	var cands []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			cands = append(cands, p)
		}
	}
	var ring []carryRingKey
	if s.ring != nil {
		ring = s.ring.Keys
	}
	if hint != "" {
		if hint == s.knownID && s.known != "" {
			add(s.known)
		}
		for _, k := range ring {
			if k.ID == hint {
				if p, ok := s.openRingPass(k); ok {
					add(p)
				}
			}
		}
	}
	for _, p := range first {
		add(p)
	}
	for i := len(ring) - 1; i >= 0; i-- {
		if p, ok := s.openRingPass(ring[i]); ok {
			add(p)
		}
	}
	for _, p := range cands {
		var plain bytes.Buffer
		err := Decrypt(&plain, bytes.NewReader(raw), p)
		if err == nil {
			return plain.Bytes(), p, nil
		}
		if !errors.Is(err, ErrDecrypt) {
			return nil, "", err
		}
	}
	return nil, "", ErrCarryUnreadable
}

// openRows opens a set's rows for Load. A set opened with another passphrase than the
// one the store seals with is sealed again with it, and a header that names another
// passphrase is corrected; a failure there is logged, and the rows are still returned.
// The caller holds rot for reading.
func (s *CarryStore) openRows(id string, raw []byte, pass string) ([]byte, error) {
	meta, merr := s.Meta(id)
	target := s.sealKey(pass)
	plain, used, err := s.openWith(raw, meta.KeyID, target, pass)
	if errors.Is(err, ErrCarryUnreadable) {
		s.reportSealedEarlier(id, meta)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	s.notified.Delete(id)
	tid := s.sealID(pass)
	if used != target || (merr == nil && tid != "" && meta.KeyID != tid) {
		rows, _ := s.path(id, ".tgco")
		err := s.resealSet(rows, raw, plain, used, target, tid, meta, merr == nil)
		switch {
		case err == nil:
			if used != target {
				slog.Info("carry-over: a list was sealed again with the current backup passphrase", "list", id)
			}
		case errors.Is(err, errCarryChanged):
			// Another reader sealed it again first, or it was removed.
		default:
			slog.Warn("carry-over: a list that opened with an earlier backup passphrase was not sealed again with the current one; the store tries again when it is next opened",
				"list", id, "error", Scrub(err.Error()))
		}
	}
	return plain, nil
}

// resealSet writes a set's rows (raw, opened as plain with used) sealed with pass, and
// its header naming id. Each file is written only while the rows still hold raw, so a
// Delete or another reader that got there first wins, and the answer is then
// errCarryChanged. The caller holds rot.
func (s *CarryStore) resealSet(rows string, raw, plain []byte, used, pass, id string, meta CarryMeta, metaOK bool) error {
	var sealed bytes.Buffer
	if used != pass {
		if err := Encrypt(&sealed, bytes.NewReader(plain), pass); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := os.ReadFile(rows)
	if os.IsNotExist(err) {
		return errCarryChanged
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(cur, raw) {
		return errCarryChanged
	}
	if used != pass {
		if err := writeFileAtomic(rows, sealed.Bytes(), 0o600); err != nil {
			return err
		}
	}
	if !metaOK || id == "" || meta.KeyID == id {
		return nil
	}
	head, _ := s.path(meta.ID, ".meta.json")
	if _, err := os.Stat(head); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	meta.KeyID = id
	return writeFileAtomic(head, mustJSON(meta), 0o600)
}

// resealLocked seals every set not sealed with pass again with pass, opening each with
// the passphrase its header names, old, or another passphrase in the ring. It returns
// how many it sealed again and the check values sets it couldn't open still name. A set
// no passphrase opens is left alone and reported once. The caller holds rot, so no Save
// or Load runs meanwhile; a Delete may, so each file is written only while it still
// holds the bytes read.
func (s *CarryStore) resealLocked(old, pass, id string) (int, map[string]bool, error) {
	refs := map[string]bool{}
	ents, err := os.ReadDir(s.Dir)
	if os.IsNotExist(err) {
		return 0, refs, nil
	}
	if err != nil {
		return 0, refs, err
	}
	n := 0
	var errs []error
	for _, ent := range ents {
		setID, ok := strings.CutSuffix(ent.Name(), ".tgco")
		if !ok || !ValidCarryID(setID) || !ent.Type().IsRegular() {
			continue
		}
		meta, merr := s.Meta(setID)
		if merr != nil {
			meta = CarryMeta{ID: setID}
		}
		if id != "" && meta.KeyID == id {
			continue
		}
		path := filepath.Join(filepath.Clean(s.Dir), ent.Name())
		s.mu.Lock()
		raw, err := os.ReadFile(path)
		s.mu.Unlock()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		plain, used, err := s.openWith(raw, meta.KeyID, pass, old)
		if err != nil {
			// No passphrase the store holds opens it, or its file is damaged.
			if errors.Is(err, ErrCarryUnreadable) {
				s.reportSealedEarlier(setID, meta)
			}
			if meta.KeyID != "" {
				refs[meta.KeyID] = true
			}
			continue
		}
		s.notified.Delete(setID)
		if err := s.resealSet(path, raw, plain, used, pass, id, meta, merr == nil); err != nil {
			if !errors.Is(err, errCarryChanged) {
				errs = append(errs, err)
			}
			if meta.KeyID != "" {
				refs[meta.KeyID] = true
			}
			continue
		}
		if used != pass {
			n++
		}
	}
	return n, refs, errors.Join(errs...)
}

// reportSealedEarlier logs a set no passphrase the store holds opens and tells the
// admin through the outbox, once for each set while the supervisor runs. The set is
// kept as it is.
func (s *CarryStore) reportSealedEarlier(id string, meta CarryMeta) {
	if _, dup := s.notified.LoadOrStore(id, true); dup {
		return
	}
	slog.Warn("carry-over: a list was sealed with an earlier backup passphrase the supervisor no longer holds; it is kept as it is", "list", id)
	if s.Outbox == nil {
		return
	}
	body := "Togavsu can't open carry-over list " + id + ", work saved after a restore. It was sealed with an earlier reload passphrase, the Backup passphrase setting in use when the list was saved, and the supervisor no longer holds that passphrase. The list is kept as it is; nothing was deleted. It opens again if the Backup passphrase setting goes back to that passphrase."
	if meta.SafetyID != "" {
		body += " The same work is also in safety backup " + meta.SafetyID + "."
	}
	if err := s.Outbox.Notify(context.Background(), "A list of work saved after a restore can't be opened", body); err != nil {
		s.notified.Delete(id)
		slog.Warn("carry-over: the notice about a list sealed with an earlier backup passphrase was not queued; the store tries again when the list is next read",
			"list", id, "error", Scrub(err.Error()))
	}
}
