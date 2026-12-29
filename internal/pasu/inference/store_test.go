package inference

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

type auditableFixture struct {
	settings.Store
	log func(settings.Change) error
}

func (a auditableFixture) LogChange(_ context.Context, c settings.Change) error { return a.log(c) }
func (a auditableFixture) Transact(ctx context.Context, run func(settings.Store) error) error {
	return a.Store.Transact(ctx, func(tx settings.Store) error {
		return run(auditableFixture{Store: tx, log: a.log})
	})
}

func TestStorePrivateRowsAndRollback(t *testing.T) {
	ctx := context.Background()
	r, a, b, now := fixture()
	actor := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	raw := settings.NewMemory()
	var log []settings.Change
	rejectAudit := false
	s, err := NewStore(auditableFixture{Store: raw, log: func(c settings.Change) error {
		if rejectAudit {
			return errors.New("simulated audit failure")
		}
		log = append(log, c)
		return nil
	}}, make([]byte, 32), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	base, err := s.Current(ctx)
	if err != nil || base.Revision != 1 || len(base.Connections) != 0 {
		t.Fatalf("initial state: %#v %v", base, err)
	}
	r.Revision = 2
	secrets := map[string]string{}
	for i := range r.Connections {
		c := &r.Connections[i]
		c.CredentialRef = credentialRef(*c)
		secrets[c.CredentialRef] = "synthetic-provider-key-" + c.ID
	}
	if err := s.Change(ctx, actor, base.Revision, r, secrets); err != nil {
		t.Fatal(err)
	}
	if len(log) != 1 || log[0].Actor != actor.UserID ||
		!strings.Contains(log[0].Old, `"revision":1`) ||
		!strings.Contains(log[0].New, `"allow_protected":true`) ||
		strings.Contains(log[0].New, "example.test") || strings.Contains(log[0].New, "firm-a") ||
		strings.Contains(log[0].New, "contract-record") || strings.Contains(log[0].New, "synthetic-provider-key") {
		t.Fatalf("unexpected audit: %#v", log)
	}
	v, ok, err := raw.Get(ctx, registryRow)
	if err != nil || !ok || !strings.HasPrefix(v, sealedPrefix) || strings.Contains(v, "example.test") {
		t.Fatal("registry was not sealed")
	}
	for ref, k := range secrets {
		v, ok, err := raw.Get(ctx, credentialPrefix+ref)
		if err != nil || !ok || !strings.HasPrefix(v, sealedPrefix) || strings.Contains(v, k) {
			t.Fatal("credential was not sealed")
		}
	}
	c, rec, err := r.Evaluate(a, Protected, now)
	if err != nil {
		t.Fatal(err)
	}
	d := Dispatch{Connection: c, Model: a.Model, Operation: a.Operation, Class: Protected, Receipt: rec}
	if err := s.WithCredential(ctx, d, func(key string) error {
		if key != secrets[c.CredentialRef] {
			t.Fatal("selected another account's credentials")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beforeCheck := now
	if err := s.WithCredential(ctx, d, func(string) error {
		now = r.Approvals[0].Evidence.ExpiresAt
		return nil
	}); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired evidence was still accepted at dispatch preparation: %v", err)
	}
	now = beforeCheck
	if err := s.Change(ctx, actor, 1, r, nil); !errors.Is(err, ErrStale) {
		t.Fatalf("stale edit was not rejected: %v", err)
	}

	updated, err := s.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	updated.Revision++
	updated.Connections[0].Enabled = false
	updated.Connections[0].Revision++
	updated.Connections[0].CredentialRef = ""
	updated.Approvals = updated.Approvals[1:]
	rejectAudit = true
	if err := s.Change(ctx, actor, 2, updated, nil); err == nil {
		t.Fatal("audit failure did not roll back")
	}
	check, err := s.Current(ctx)
	if err != nil || check.Revision != 2 || !reflect.DeepEqual(check.Connections, r.Connections) {
		t.Fatalf("rollback changed registry: %v %v", check, err)
	}
	if _, ok, err := raw.Get(ctx, credentialPrefix+c.CredentialRef); err != nil || !ok {
		t.Fatal("rollback lost secret")
	}
	rejectAudit = false
	if err := s.Change(ctx, actor, 2, updated, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := raw.Get(ctx, credentialPrefix+c.CredentialRef); err != nil || ok {
		t.Fatal("disconnect left old credential")
	}
	if err := s.WithCredential(ctx, d, func(string) error { t.Fatal("revoked credential reached transport"); return nil }); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked credential access: %v", err)
	}
	_, _, err = updated.Evaluate(b, Protected, now)
	if err != nil {
		t.Fatalf("disconnect changed unrelated connection: %v", err)
	}
}

func TestStoreRefusesPlaintextAndChecksCurrentRouteAtCredentialOpen(t *testing.T) {
	ctx := context.Background()
	r, a, _, now := fixture()
	actor := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}}
	raw := settings.NewMemory()
	s, err := NewStore(raw, make([]byte, 32), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Put(ctx, registryRow, "plaintext-config", now, actor.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx); !errors.Is(err, ErrConfig) {
		t.Fatalf("unsealed registry read: %v", err)
	}
	if err := raw.Delete(ctx, registryRow); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{}
	for i := range r.Connections {
		c := &r.Connections[i]
		c.CredentialRef = credentialRef(*c)
		secrets[c.CredentialRef] = "synthetic-" + c.ID
	}
	r.Revision = 2
	if err := s.Change(ctx, actor, 1, r, secrets); err != nil {
		t.Fatal(err)
	}
	c, rec, err := r.Evaluate(a, Protected, now)
	if err != nil {
		t.Fatal(err)
	}
	r.Revision = 3
	r.Approvals[0].Revision++
	r.Approvals[0].Approved = false
	if err := s.Change(ctx, actor, 2, r, nil); err != nil {
		t.Fatal(err)
	}
	d := Dispatch{Connection: c, Model: a.Model, Operation: a.Operation, Class: Protected, Receipt: rec}
	if err := s.WithCredential(ctx, d, func(string) error { t.Fatal("revoked route reached secret"); return nil }); !errors.Is(err, ErrDenied) {
		t.Fatalf("old approval opened credential: %v", err)
	}
}

func TestStoreRememberCatalogMetadataBindsEffortsToExactRevision(t *testing.T) {
	ctx := context.Background()
	_, _, _, now := fixture()
	actor := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	raw := settings.NewMemory()
	s, err := NewStore(auditableFixture{Store: raw, log: func(settings.Change) error { return nil }}, make([]byte, 32), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	c1 := Connection{ID: "conn-a", Revision: 1}
	changed, err := s.RememberCatalogMetadata(ctx, actor, c1, Listing{IDs: []string{"m1", "m2"}, Efforts: map[string][]string{"m1": {"low", "high"}}, Complete: true})
	if err != nil || !changed {
		t.Fatalf("RememberCatalogMetadata rev 1 = %v, %v", changed, err)
	}
	k1 := Key{ConnectionID: "conn-a", ConnectionRevision: 1, Model: "m1", Operation: Chat}
	k2 := Key{ConnectionID: "conn-a", ConnectionRevision: 1, Model: "m2", Operation: Chat}
	kRev2 := Key{ConnectionID: "conn-a", ConnectionRevision: 2, Model: "m1", Operation: Chat}
	meta, err := s.CatalogMetadata(ctx, []Key{k1, k2, kRev2})
	if err != nil {
		t.Fatal(err)
	}
	if meta[k1].Availability != ModelAvailable || !reflect.DeepEqual(meta[k1].Efforts, []string{"low", "high"}) {
		t.Fatalf("rev 1 m1 metadata = %+v", meta[k1])
	}
	if meta[k2].Availability != ModelAvailable || len(meta[k2].Efforts) != 0 {
		t.Fatalf("rev 1 m2 metadata = %+v", meta[k2])
	}
	if meta[kRev2].Availability != ModelUnknown || len(meta[kRev2].Efforts) != 0 {
		t.Fatalf("rev 2 m1 should not inherit rev 1 efforts: %+v", meta[kRev2])
	}
	// Updating to revision 2 replaces revision 1 efforts cleanly.
	c2 := Connection{ID: "conn-a", Revision: 2}
	changed, err = s.RememberCatalogMetadata(ctx, actor, c2, Listing{IDs: []string{"m1"}, Efforts: map[string][]string{"m1": {"auto", "medium"}}, Complete: true})
	if err != nil || !changed {
		t.Fatalf("RememberCatalogMetadata rev 2 = %v, %v", changed, err)
	}
	meta, err = s.CatalogMetadata(ctx, []Key{k1, kRev2})
	if err != nil {
		t.Fatal(err)
	}
	if meta[k1].Availability != ModelUnknown || len(meta[k1].Efforts) != 0 {
		t.Fatalf("stale rev 1 retained metadata: %+v", meta[k1])
	}
	if meta[kRev2].Availability != ModelAvailable || !reflect.DeepEqual(meta[kRev2].Efforts, []string{"auto", "medium"}) {
		t.Fatalf("rev 2 m1 metadata = %+v", meta[kRev2])
	}
}

func TestStoreRememberCatalogMetadataPartialRefreshClearsWithdrawnEfforts(t *testing.T) {
	ctx := context.Background()
	_, _, _, now := fixture()
	actor := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	raw := settings.NewMemory()
	s, err := NewStore(auditableFixture{Store: raw, log: func(settings.Change) error { return nil }}, make([]byte, 32), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	c := Connection{ID: "conn-partial", Revision: 1}
	if _, err := s.RememberCatalogMetadata(ctx, actor, c, Listing{IDs: []string{"m1", "m2"}, Efforts: map[string][]string{
		"m1": {"low", "high"},
		"m2": {"medium"},
	}, Complete: true}); err != nil {
		t.Fatal(err)
	}
	// A partial refresh returning m1 with empty efforts clears m1's withdrawn
	// efforts while preserving unseen m2's cached efforts.
	changed, err := s.RememberCatalogMetadata(ctx, actor, c, Listing{IDs: []string{"m1"}, Efforts: map[string][]string{
		"m1": {},
	}, Complete: false})
	if err != nil || !changed {
		t.Fatalf("partial RememberCatalogMetadata = %v, %v", changed, err)
	}
	k1 := Key{ConnectionID: c.ID, ConnectionRevision: 1, Model: "m1", Operation: Chat}
	k2 := Key{ConnectionID: c.ID, ConnectionRevision: 1, Model: "m2", Operation: Chat}
	meta, err := s.CatalogMetadata(ctx, []Key{k1, k2})
	if err != nil {
		t.Fatal(err)
	}
	if meta[k1].Availability != ModelAvailable || len(meta[k1].Efforts) != 0 {
		t.Fatalf("m1 kept withdrawn efforts after partial refresh: %+v", meta[k1])
	}
	if meta[k2].Availability != ModelAvailable || !reflect.DeepEqual(meta[k2].Efforts, []string{"medium"}) {
		t.Fatalf("unseen m2 lost efforts on partial refresh: %+v", meta[k2])
	}
}
