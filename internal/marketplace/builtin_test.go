package marketplace

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// SetBuiltInKeyForTest substitutes only public bytes on one service. It is compiled
// only into marketplace tests, including the external module-install test.
func SetBuiltInKeyForTest(t testing.TB, s *Service, pub ed25519.PublicKey) {
	t.Helper()
	old := s.builtIn
	s.builtIn = TrustedKey{KeyID: KeyID(pub), Public: append(ed25519.PublicKey(nil), pub...), Source: "builtin", Author: builtInKeyName}
	t.Cleanup(func() { s.builtIn = old })
}

func TestBuiltInKeyMatchesRelease(t *testing.T) {
	release, err := os.ReadFile("../../deploy/release/module-key.pub")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(release, []byte(builtInKeyPEM)) {
		t.Fatal("embedded module public key differs from deploy/release/module-key.pub")
	}
	const contract = "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAVEzBWazZWszsIz4WFs/uZ1sGWowNv3Q9cbdj6ZRR+iA=\n-----END PUBLIC KEY-----\n"
	if string(release) != contract {
		t.Fatal("release module public key differs from contract C8")
	}
	k := releaseKey()
	sum := sha256.Sum256(k.Public)
	if want := "ed25519-" + hex.EncodeToString(sum[:16]); k.KeyID != want {
		t.Fatalf("fingerprint %q, want %q", k.KeyID, want)
	}
}

type builtInSettings string

func (s builtInSettings) Get(context.Context, string) (string, error) { return string(s), nil }

type builtInTransport func(*http.Request) (*http.Response, error)

func (f builtInTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuiltInPackageWithoutDatabaseRows(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pkg := testPackage(t, "matter-clock", "1.0.0", "matters:read")
	sp := SignedPackage{ListingID: "matter-clock", Version: "1.0.0", PackageBase64: base64.StdEncoding.EncodeToString(pkg), Digest: Digest(pkg), Signature: Sign(priv, pkg), KeyID: KeyID(pub)}
	file, err := json.Marshal(sp)
	if err != nil {
		t.Fatal(err)
	}
	p := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}}
	releaseService := &Service{builtIn: releaseKey()}
	if _, err := releaseService.verify(context.Background(), pkg, sp.Digest, sp.Signature, releaseService.builtIn.KeyID); !errors.Is(err, ErrSignatureInvalid) {
		t.Fatalf("release root accepted a signature from the throwaway key: %v", err)
	}
	for _, address := range []string{"", "https://market.example.test", "http://127.0.0.1:8090", "http://togavsu-marketplace:8090"} {
		t.Run(address, func(t *testing.T) {
			client := &Client{Address: func(context.Context) string { return address }, HTTP: &http.Client{Transport: builtInTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				switch r.URL.Path {
				case "/v1/listings/matter-clock":
					_ = json.NewEncoder(w).Encode(Listing{ID: "matter-clock", Version: "1.0.0"})
				case "/v1/listings/matter-clock/versions/1.0.0/package":
					_ = json.NewEncoder(w).Encode(sp)
				default:
					t.Errorf("unexpected marketplace request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
				return w.Result(), nil
			})}}
			// A nil database proves that verification never queries any trust table.
			s := &Service{d: Deps{Settings: builtInSettings(address), Client: client}, builtIn: releaseKey()}
			SetBuiltInKeyForTest(t, s, pub)
			v, err := s.VerifyLocalFile(context.Background(), p, file)
			if err != nil || v.ModuleID != "matter-clock" || v.Signer.Source != "builtin" || v.Signer.Author != builtInKeyName {
				t.Fatalf("built-in file package: %+v %v", v, err)
			}
			if address != "" {
				v, err = s.FetchForInstall(context.Background(), p, "matter-clock", "1.0.0")
				if err != nil || v.Signer.KeyID != KeyID(pub) || v.Signer.Source != "builtin" {
					t.Fatalf("built-in marketplace package: %+v %v", v, err)
				}
			}
			bad := bytes.Clone(pkg)
			bad[len(bad)/2] ^= 1
			if _, err := s.verify(context.Background(), bad, "", sp.Signature, sp.KeyID); !errors.Is(err, ErrSignatureInvalid) {
				t.Fatalf("tampered built-in package: %v", err)
			}
			if _, err := s.verify(context.Background(), pkg, Digest(bad), sp.Signature, sp.KeyID); !errors.Is(err, ErrDigestMismatch) {
				t.Fatalf("wrong digest: %v", err)
			}
		})
	}
}

// This driver supplies an empty trusted_signing_keys table without Postgres. All
// mutations and transactions fail, so the virtual key cannot silently become a row.
type emptyKeysDriver struct{}
type emptyKeysConn struct{}
type emptyKeysRows struct{}

func init() { sql.Register("marketplace-empty-keys", emptyKeysDriver{}) }

func (emptyKeysDriver) Open(string) (driver.Conn, error) { return emptyKeysConn{}, nil }
func (emptyKeysConn) Close() error                       { return nil }
func (emptyKeysConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected SQL prepare")
}
func (emptyKeysConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected SQL transaction") }
func (emptyKeysConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.HasPrefix(q, "SELECT id, created_at, updated_at, created_by, name, key_id, public_key_pem FROM trusted_signing_keys") {
		return nil, errors.New("unexpected SQL query: " + q)
	}
	return emptyKeysRows{}, nil
}
func (emptyKeysRows) Columns() []string {
	return []string{"id", "created_at", "updated_at", "created_by", "name", "key_id", "public_key_pem"}
}
func (emptyKeysRows) Close() error              { return nil }
func (emptyKeysRows) Next([]driver.Value) error { return io.EOF }

func TestBuiltInKeyManagement(t *testing.T) {
	db, err := sql.Open("marketplace-empty-keys", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Service{d: Deps{DB: db, Settings: builtInSettings("50")}, builtIn: releaseKey()}
	ctx := context.Background()
	p := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}}
	keys, err := s.Keys(ctx, p)
	if err != nil || len(keys) != 1 || keys[0].Name != builtInKeyName || keys[0].PublicKeyPEM != builtInKeyPEM {
		t.Fatalf("keys with no database rows: %+v %v", keys, err)
	}
	k := keys[0]
	if _, err := domain.ParseID(string(k.ID)); err != nil {
		t.Fatalf("built-in key cannot be addressed by the API: %v", err)
	}
	got, err := s.Key(ctx, p, k.ID)
	if err != nil || got != k {
		t.Fatalf("get built-in key: %+v %v", got, err)
	}
	name := "Admin-supplied alias"
	for i := 0; i < 2; i++ {
		got, err := s.CreateKey(ctx, p, KeyInput{Name: &name, PublicKeyPEM: &k.PublicKeyPEM})
		if err != nil || got != k {
			t.Fatalf("adding the same key must be harmless: %+v %v", got, err)
		}
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	replacement := PublicKeyPEM(pub)
	for _, in := range []KeyInput{{Name: &name}, {PublicKeyPEM: &replacement}, {}} {
		if _, err := s.UpdateKey(ctx, p, k.ID, in); err == nil || !strings.Contains(err.Error(), "cannot be changed or deleted") {
			t.Fatalf("update built-in key: %v", err)
		}
	}
	if err := s.DeleteKey(ctx, p, k.ID); err == nil || !strings.Contains(err.Error(), "cannot be changed or deleted") {
		t.Fatalf("delete built-in key: %v", err)
	}
	h := (&Handler{Svc: s, Principal: func(*http.Request) (domain.Principal, error) { return p, nil }}).Routes()
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/api/v1/trusted-signing-keys", "", http.StatusOK},
		{http.MethodGet, "/api/v1/trusted-signing-keys/" + string(k.ID), "", http.StatusOK},
		{http.MethodPost, "/api/v1/trusted-signing-keys", `{"name":"Alias","public_key_pem":` + quoted(t, k.PublicKeyPEM) + `}`, http.StatusCreated},
		{http.MethodDelete, "/api/v1/trusted-signing-keys/" + string(k.ID), "", http.StatusForbidden},
		{http.MethodPatch, "/api/v1/trusted-signing-keys/" + string(k.ID), `{"public_key_pem":` + quoted(t, replacement) + `}`, http.StatusForbidden},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), builtInKeyName) {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	p.Roles = []domain.Role{domain.RoleStaff}
	if _, err := s.CreateKey(ctx, p, KeyInput{Name: &name, PublicKeyPEM: &k.PublicKeyPEM}); err == nil {
		t.Fatal("non-admin added the built-in key")
	}
}

func quoted(t *testing.T, value string) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
