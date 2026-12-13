package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// repack decrypts archive, lets edit change its entries, and encrypts it again.
func repack(t *testing.T, archive []byte, pass string, edit func(map[string][]byte)) []byte {
	t.Helper()
	var plain bytes.Buffer
	if err := Decrypt(&plain, bytes.NewReader(archive), pass); err != nil {
		t.Fatal(err)
	}
	entries := map[string][]byte{}
	var order []string
	tr := tar.NewReader(&plain)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		body, _ := io.ReadAll(tr)
		entries[hdr.Name] = body
		order = append(order, hdr.Name)
	}
	edit(entries)
	var out, packed bytes.Buffer
	tw := tar.NewWriter(&packed)
	for _, name := range order {
		body, ok := entries[name]
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Encrypt(&out, &packed, pass); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// appendEntries copies archive's entries as they are and adds extra after them; a
// regular extra holds one byte.
func appendEntries(t *testing.T, archive []byte, pass string, extra ...tar.Header) []byte {
	t.Helper()
	var plain bytes.Buffer
	if err := Decrypt(&plain, bytes.NewReader(archive), pass); err != nil {
		t.Fatal(err)
	}
	var out, packed bytes.Buffer
	tw := tar.NewWriter(&packed)
	tr := tar.NewReader(&plain)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(tw, tr); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range extra {
		h.Mode = 0o700
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte("x"))
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Encrypt(&out, &packed, pass); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// CheckArchive refuses exactly what a restore refuses, without writing anything.
func TestCheckArchiveMatchesTheRestoreChecks(t *testing.T) {
	id, archive, _ := sourceArchive(t)
	const pass = "synthetic-passphrase"
	editManifest := func(change func(*Manifest)) func(map[string][]byte) {
		return func(e map[string][]byte) {
			var m Manifest
			if err := json.Unmarshal(e["manifest.json"], &m); err != nil {
				t.Fatal(err)
			}
			change(&m)
			e["manifest.json"], _ = json.Marshal(m)
		}
	}
	cases := map[string]struct {
		body []byte
		pass string
		want error
	}{
		"good":             {archive, pass, nil},
		"wrong passphrase": {archive, "another installation's", ErrDecrypt},
		"dump changed":     {repack(t, archive, pass, func(e map[string][]byte) { e["db/dump.sql"] = []byte("-- other") }), pass, ErrChecksum},
		"dump missing":     {repack(t, archive, pass, func(e map[string][]byte) { delete(e, "db/dump.sql") }), pass, ErrChecksum},
		"no dump sum":      {repack(t, archive, pass, editManifest(func(m *Manifest) { m.DumpSHA256 = "" })), pass, ErrChecksum},
		"other format":     {repack(t, archive, pass, editManifest(func(m *Manifest) { m.Format = "something-else" })), pass, ErrArchive},
		"other backup":     {repack(t, archive, pass, editManifest(func(m *Manifest) { m.ID = "20250101T000000Z-0123456789abcdef" })), pass, ErrArchive},
		"no manifest":      {repack(t, archive, pass, func(e map[string][]byte) { delete(e, "manifest.json") }), pass, ErrArchive},
		"manifest too large": {repack(t, archive, pass, func(e map[string][]byte) {
			e["manifest.json"] = append(e["manifest.json"], bytes.Repeat([]byte(" "), maxManifestBytes)...)
		}), pass, ErrArchive},
		"a file where a folder is": {appendEntries(t, archive, pass, tar.Header{Name: "db", Typeflag: tar.TypeReg}), pass, ErrArchive},
		"a folder where a file is": {appendEntries(t, archive, pass, tar.Header{Name: "manifest.json", Typeflag: tar.TypeDir}), pass, ErrArchive},
		"a folder under a file":    {appendEntries(t, archive, pass, tar.Header{Name: "manifest.json/x", Typeflag: tar.TypeDir}), pass, ErrArchive},
		"the same file twice":      {appendEntries(t, archive, pass, tar.Header{Name: "db/dump.sql", Typeflag: tar.TypeReg}), pass, ErrArchive},
		"a folder named twice":     {appendEntries(t, archive, pass, tar.Header{Name: "db", Typeflag: tar.TypeDir}), pass, nil},
		"stored file lost": {repack(t, archive, pass, editManifest(func(m *Manifest) {
			m.Files = append(m.Files, ManifestFile{Name: "a.txt", SHA256: "0000000000000000000000000000000000000000000000000000000000000000"})
		})), pass, ErrChecksum},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, got := CheckArchive(bytes.NewReader(c.body), id, c.pass)
			if (c.want == nil) != (got == nil) || (c.want != nil && !errors.Is(got, c.want)) {
				t.Fatalf("CheckArchive = %v, want %v", got, c.want)
			}
			s := testStore(t)
			_, cleanup, restoreErr := s.decryptLocked(bytes.NewReader(c.body), id, c.pass)
			cleanup()
			if (restoreErr == nil) != (got == nil) {
				t.Fatalf("a restore says %v but the check says %v", restoreErr, got)
			}
		})
	}
}

// The archive download tells a damaged file (422) from a missing one (404), so the
// core can name the backup that can't be restored before it warns anyone.
func TestArchiveDownloadNamesADamagedOrMissingFile(t *testing.T) {
	store := testStore(t)
	ops := &Operations{Store: store, Gate: &Gate{}, Ledger: OpenLedger(filepath.Join(store.Dir, "ledger.jsonl")),
		Passphrase: func() (string, error) { return "synthetic-passphrase", nil }}
	srv := httptest.NewServer(NewMux("local-token", ops, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	get := func(id string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/backups/"+id+"/archive", nil)
		req.Header.Set("Authorization", "Bearer local-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if code := get(meta.ID); code != http.StatusOK {
		t.Fatalf("a good archive: %d", code)
	}
	path := filepath.Join(store.Dir, meta.ID+".tgbk")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := get(meta.ID); code != http.StatusUnprocessableEntity {
		t.Fatalf("a damaged archive: %d", code)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if code := get(meta.ID); code != http.StatusNotFound {
		t.Fatalf("a missing archive with its record: %d", code)
	}
}

// The core's preflight and the supervisor's admission refuse the same archives.
func TestAdmitManifestRefusesWhatARestoreRefuses(t *testing.T) {
	export := &ManifestFileBytes{Name: fileBytesName}
	for _, tc := range []struct {
		name  string
		man   Manifest
		files bool
		want  error
	}{
		{"database only", Manifest{}, false, nil},
		{"files listed one by one", Manifest{Files: []ManifestFile{{Name: "a", SHA256: "b"}}}, true, ErrFileRestoreUnsupported},
		{"file export with a restorer", Manifest{FileBytes: export}, true, nil},
		{"file export without one", Manifest{FileBytes: export}, false, ErrFileRestoreUnsupported},
	} {
		if err := AdmitManifest(tc.man, tc.files); !errors.Is(err, tc.want) && err != tc.want {
			t.Fatalf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}
