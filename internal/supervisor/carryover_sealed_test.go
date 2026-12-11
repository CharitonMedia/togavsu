package supervisor

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"testing"
)

// carrySealWith seals v the way internal/settings does: AES-256-GCM, nonce first,
// base64 after "enc:v1:".
func carrySealWith(t *testing.T, key []byte, v string) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	return "enc:v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(v), nil))
}

// A secret staff sealed with the key in use before the restore doesn't open with the
// archive's key the restore brought back, so it is refused, not written as ciphertext
// the core can't open. Plain settings and secrets that open still come back.
func TestCarrySealedSecretsRefusedUnderAnotherKey(t *testing.T) {
	before, now := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	setting := func(key, value string) CarryItem {
		return CarryItem{Key: key, Table: "core.settings", RecordID: key, Op: CarryAdded, KeyColumns: []string{"key"},
			SavedColumns: []string{"key", "value"}, Saved: []string{key, value}}
	}
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items,
			setting("old-key", carrySealWith(t, before, "s3cret")),
			setting("new-key", carrySealWith(t, now, "s3cret")),
			setting("plain", "hello"),
			CarryItem{Key: "client", Table: "core.practice_records", Kind: "contact", RecordID: "c1", Op: CarryAdded, KeyColumns: []string{"kind", "id"},
				SavedColumns: carryPR, Saved: []string{"contact", "c1", `{"SSN":"` + carrySealWith(t, before, "1") + `"}`, CarryNull}},
		)
		db.schema["core.settings"] = CarryLiveTable{Columns: []string{"key", "value"}, Key: []string{"key"}}
	})
	c.FieldKey = func(context.Context) ([]byte, error) { return now, nil }
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	for key, want := range map[string]string{"old-key": CarryRefused, "client": CarryRefused, "new-key": CarryPending, "plain": CarryPending} {
		if st[key].Status != want {
			t.Errorf("%s: %s %q, want %s", key, st[key].Status, st[key].Reason, want)
		}
	}
	if st["old-key"].Reason == "" {
		t.Fatal("no reason for the refusal")
	}
}
