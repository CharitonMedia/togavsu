package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func fixture() (Registry, Key, Key, time.Time) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	a, b := Key{"alpha", 1, "draft-1", Chat}, Key{"beta", 1, "draft-1", Chat}
	r := Registry{
		Revision: 1,
		Connections: []Connection{
			{ID: "alpha", Revision: 1, Provider: Compatible, EndpointID: "endpoint-a", BaseURL: "https://a.example.test/v1", AccountID: "firm-a", CredentialRef: "secret-a", Mode: "api_key", Enabled: true},
			{ID: "beta", Revision: 1, Provider: Compatible, EndpointID: "endpoint-b", BaseURL: "https://b.example.test/v1", AccountID: "firm-b", CredentialRef: "secret-b", Mode: "api_key", Enabled: true},
		},
	}
	for i, k := range []Key{a, b} {
		c := r.Connections[i]
		r.Approvals = append(r.Approvals, Approval{Route: k, Revision: 1, Approved: true, AllowGeneral: true, AllowProtected: true, Evidence: &Evidence{
			Route: k, EndpointID: c.EndpointID, AccountID: c.AccountID, Revision: 1, Source: "admin",
			Verifier: domain.ID("verifier"), ReferenceID: "contract-record", CheckedAt: now.Add(-time.Hour),
			EffectiveAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(time.Hour),
			Conditions: Conditions{Training: "not_allowed", Retention: "zero"},
		}})
	}
	return r, a, b, now
}

func TestRouteEvidenceIsExactAndCurrent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     func(*Registry, Key, Key, time.Time)
		approved Marker
	}{
		{"verified", func(*Registry, Key, Key, time.Time) {}, ZDR},
		{"working endpoint is not evidence", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence = nil }, Unknown},
		{"different named account", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.AccountID = "firm-b" }, Unknown},
		{"same model from different connection", func(r *Registry, _, b Key, _ time.Time) { r.Approvals[0].Evidence.Route = b }, Unknown},
		{"wrong operation", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Route.Operation = BotStage }, Unknown},
		{"wrong endpoint", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.EndpointID = "endpoint-b" }, Unknown},
		{"expired", func(r *Registry, _, _ Key, now time.Time) { r.Approvals[0].Evidence.ExpiresAt = now }, Unknown},
		{"pending", func(r *Registry, _, _ Key, now time.Time) { r.Approvals[0].Evidence.EffectiveAt = now.Add(time.Minute) }, Unknown},
		{"verification in future", func(r *Registry, _, _ Key, now time.Time) { r.Approvals[0].Evidence.CheckedAt = now.Add(time.Minute) }, Unknown},
		{"operation excluded", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Conditions.Exclusion = true }, Unknown},
		{"training contradicts zero retention", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Conditions.Training = "allowed" }, Unknown},
		{"no training not ZDR", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Conditions.Retention = "applies" }, NoTraining},
		{"no training with unknown retention", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Conditions.Retention = "unknown" }, OtherTerms},
		{"unknown retention is not zero", func(r *Registry, _, _ Key, _ time.Time) { r.Approvals[0].Evidence.Conditions.Retention = "unknown" }, NoTraining},
		{"vendor relabeled as compatible is not private", func(r *Registry, _, _ Key, _ time.Time) {
			r.Connections[0].BaseURL = "https://api.openai.com/v1"
			r.Approvals[0].Evidence.Conditions = Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}
		}, Unknown},
		{"local approval isn't a zero-retention claim", func(r *Registry, _, _ Key, _ time.Time) {
			r.Connections[0].Provider = Local
			r.Connections[0].Mode = "local"
			r.Connections[0].BaseURL = "https://127.0.0.1/v1"
			r.Approvals[0].Evidence.Conditions = Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}
		}, Private},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, a, b, now := fixture()
			tc.edit(&r, a, b, now)
			_, gen, err := r.Evaluate(a, General, now)
			if err != nil || gen.Marker != tc.approved {
				t.Fatalf("general marker = %q, %v; want %q", gen.Marker, err, tc.approved)
			}
			_, _, err = r.Evaluate(a, Protected, now)
			if allowed := tc.approved == ZDR || tc.approved == Private; (err == nil) != allowed {
				t.Fatalf("protected error = %v; want allowed %t", err, allowed)
			}
			if tc.approved == Unknown && (gen.EvidenceRef != "" || gen.EvidenceRevision != 0) {
				t.Fatalf("unverified provenance surfaced as attestation: %#v", gen)
			}
		})
	}
}

func TestGatewayRechecksFallbackAndResume(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     func(*Registry)
		expected []string
		want     error
	}{
		{"approved fallback", func(*Registry) {}, []string{"alpha", "beta"}, nil},
		{"fallback revoked after primary receives", func(r *Registry) { r.Approvals[1].Approved = false }, []string{"alpha"}, ErrDenied},
		{"fallback evidence missing after primary receives", func(r *Registry) { r.Approvals[1].Evidence = nil }, []string{"alpha"}, ErrDenied},
		{"fallback cannot honor class after primary receives", func(r *Registry) { r.Approvals[1].AllowProtected = false }, []string{"alpha"}, ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, a, b, now := fixture()
			var sends, grants []string
			g := Gateway{Current: func(context.Context) (Registry, error) { return r, nil }, Now: func() time.Time { return now },
				CheckGrant: func(_ context.Context, k Key, c DataClass) error {
					grants = append(grants, k.ConnectionID)
					if c != Protected {
						return ErrDenied
					}
					return nil
				},
				Send: func(_ context.Context, d Dispatch) ([]byte, error) {
					sends = append(sends, d.Connection.ID)
					if d.Connection.ID == "alpha" {
						tc.edit(&r)
						return nil, fmt.Errorf("%w: raw synthetic reply or secret must not surface", ErrRetryableProvider)
					}
					return []byte("synthetic response"), nil
				}}
			got, err := g.Call(context.Background(), Request{Primary: a, Fallback: &b, Class: Protected})
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(sends, tc.expected) || !reflect.DeepEqual(grants, []string{"alpha", "beta"}) {
				t.Fatalf("dispatch=%v grants=%v err=%v", sends, grants, err)
			}
			if len(got.Attempts) != len(sends) || got.Attempts[0].Succeeded {
				t.Fatalf("bad attempt evidence: %#v", got.Attempts)
			}
			if tc.want == nil {
				last := got.Attempts[1]
				if !last.Succeeded || !last.Receipt.FellBack || last.Receipt.AccountID != "firm-b" || last.Receipt.EndpointID != "endpoint-b" || last.Receipt.Marker != ZDR {
					t.Fatalf("actual route mismatch: %#v", last)
				}
			}
			data, _ := json.Marshal(got.Attempts)
			if strings.Contains(string(data), "secret-") || strings.Contains(string(data), "example.test") || strings.Contains(string(data), "raw synthetic") {
				t.Fatalf("attempt metadata leaks protected values: %s", data)
			}
			grants = nil
			sends = nil
			g.CheckGrant = func(context.Context, Key, DataClass) error { return ErrDenied }
			_, err = g.Call(context.Background(), Request{Primary: b, Class: Protected})
			if len(sends) != 0 || !errors.Is(err, ErrDenied) {
				t.Fatalf("revoked resume sent %v, error %v", sends, err)
			}
		})
	}
}

func TestGatewayNeverFallsBackOnPreflightOrCancellation(t *testing.T) {
	r, a, b, now := fixture()
	g := Gateway{Current: func(context.Context) (Registry, error) { return r, nil }, Now: func() time.Time { return now },
		CheckGrant: func(context.Context, Key, DataClass) error { return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	req := Request{Primary: a, Fallback: &b, Class: Protected}
	count := 0
	g.Send = func(context.Context, Dispatch) ([]byte, error) { count++; cancel(); return nil, ErrRetryableProvider }
	_, err := g.Call(ctx, req)
	if count != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("after cancellation sends=%d err=%v", count, err)
	}
	_, err = g.Call(ctx, req)
	if count != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled sent more requests: %d err=%v", count, err)
	}
	r.Approvals[0].AllowProtected = false
	_, err = g.Call(context.Background(), req)
	if count != 1 || !errors.Is(err, ErrDenied) {
		t.Fatalf("denied primary fell back: %d err=%v", count, err)
	}
}

func TestPasuRegistryCannotSkipOrExhaustRevisions(t *testing.T) {
	admin := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}}
	for _, edit := range []func(*Registry){
		func(r *Registry) { r.Revision = maxClientRevision },
		func(r *Registry) { r.Revision = ^uint64(0) },
		func(r *Registry) { r.Approvals[0].Revision += 2 },
		func(r *Registry) { r.Approvals[0].Revision++; r.Approvals[0].Evidence.Revision += 2 },
		func(r *Registry) { r.Connections[0].Revision += 2; r.Approvals = r.Approvals[1:] },
	} {
		old, _, _, _ := fixture()
		next, _, _, _ := fixture()
		next.Revision++
		edit(&next)
		if err := ValidateChange(admin, old, next); !errors.Is(err, ErrConfig) {
			t.Fatal("configuration advanced over the next revocation-capable revision")
		}
	}
}

func TestRegistryRejectsUnauthenticatedEditsAndUnboundReplacement(t *testing.T) {
	old, _, _, _ := fixture()
	next, _, _, _ := fixture()
	admin := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}}
	staff := domain.Principal{UserID: domain.ID("synthetic-staff"), Roles: []domain.Role{domain.RoleStaff}}
	next.Revision++
	if err := ValidateChange(staff, old, next); !errors.Is(err, ErrDenied) {
		t.Fatalf("staff change: %v", err)
	}
	if err := ValidateChange(admin, old, next); err != nil {
		t.Fatalf("admin change: %v", err)
	}
	next.Connections[0].BaseURL = "https://replacement.example.test/v1"
	if err := ValidateChange(admin, old, next); !errors.Is(err, ErrConfig) {
		t.Fatalf("same revision endpoint replacement: %v", err)
	}
	next.Connections[0].Revision++
	if err := ValidateChange(admin, old, next); !errors.Is(err, ErrConfig) {
		t.Fatalf("inherited approval: %v", err)
	}
	next.Approvals = next.Approvals[1:]
	if err := ValidateChange(admin, old, next); err != nil {
		t.Fatalf("safe endpoint reconfiguration: %v", err)
	}
	next.Connections[0].Mode = "oauth"
	if err := ValidateChange(admin, old, next); !errors.Is(err, ErrConfig) {
		t.Fatalf("unverified login mode: %v", err)
	}
}

func TestValidatedCheckpointResumesOnExplicitAlternateModel(t *testing.T) {
	r, a, b, now := fixture()
	a.Operation, b.Operation = BotStage, BotStage
	b.Model = "alternate-synthetic-model"
	for i, key := range []Key{a, b} {
		r.Approvals[i].Route = key
		r.Approvals[i].Evidence.Route = key
	}
	cp := Checkpoint{RunID: "run-fixture", StageID: "draft", ScopeID: "matter-one", ContractRevision: "contract-v2",
		Inputs: []PinnedInput{{RecordID: "source-one", VersionID: "record-v4"}}, Previous: a}
	version, scope := "record-v4", "matter-one"
	verify := func(_ context.Context, actual Checkpoint, route Key, class DataClass) error {
		if actual.RunID != cp.RunID || actual.StageID != cp.StageID || actual.ContractRevision != cp.ContractRevision ||
			actual.ScopeID != scope || len(actual.Inputs) != 1 || actual.Inputs[0].RecordID != "source-one" ||
			actual.Inputs[0].VersionID != version || route != b || class != Protected {
			return ErrDenied
		}
		return nil
	}
	req, check, err := ResumeGrant(cp, b, Protected, verify)
	if err != nil {
		t.Fatal(err)
	}
	sends := 0
	g := Gateway{Current: func(context.Context) (Registry, error) { return r, nil }, Now: func() time.Time { return now }, CheckGrant: check,
		Send: func(_ context.Context, d Dispatch) ([]byte, error) {
			sends++
			if d.Connection.ID != b.ConnectionID || d.Model != b.Model {
				t.Fatal("resumed on the wrong model")
			}
			return []byte("synthetic resumed stage"), nil
		}}
	got, err := g.Call(context.Background(), req)
	if err != nil || sends != 1 || len(got.Attempts) != 1 || got.Attempts[0].Receipt.Model != b.Model {
		t.Fatalf("valid resume failed: %v %d %v", err, sends, got.Attempts)
	}
	version = "record-v5"
	_, err = g.Call(context.Background(), req)
	if !errors.Is(err, ErrDenied) || sends != 1 {
		t.Fatalf("changed pin sent request: %v %d", err, sends)
	}
	version = "record-v4"
	scope = "matter-two"
	_, err = g.Call(context.Background(), req)
	if !errors.Is(err, ErrDenied) || sends != 1 {
		t.Fatalf("changed scope sent request: %v %d", err, sends)
	}
	scope = "matter-one"
	r.Approvals[1].Approved = false
	_, err = g.Call(context.Background(), req)
	if !errors.Is(err, ErrDenied) || sends != 1 {
		t.Fatalf("revoked route resumed: %v %d", err, sends)
	}
}

func TestEvidenceJSONRequiresExplicitNonNullPolicyConditions(t *testing.T) {
	for _, raw := range []string{
		`{"private_processing":false,"training":"not_allowed","retention":"zero","retention_days":0}`,
		`{"private_processing":false,"training":"not_allowed","retention":"zero","retention_days":0,"exclusion":null}`,
		`{"training":"not_allowed","retention":"zero","retention_days":0,"exclusion":false}`,
		`{"private_processing":false,"training":"not_allowed","retention":"zero","exclusion":false}`,
		`null`,
	} {
		var c Conditions
		if err := json.Unmarshal([]byte(raw), &c); !errors.Is(err, ErrConfig) {
			t.Fatalf("incomplete conditions accepted: %s", raw)
		}
	}
	var c Conditions
	if err := json.Unmarshal([]byte(`{"private_processing":false,"training":"not_allowed","retention":"zero","retention_days":0,"exclusion":false}`), &c); err != nil {
		t.Fatalf("explicit false exclusion should be accepted: %v", err)
	}
}

func TestEvidenceEqualityUsesInstants(t *testing.T) {
	r, _, _, _ := fixture()
	old := r.Approvals[0].Evidence
	other := *old
	zone := time.FixedZone("offset", 5*60*60+30*60)
	other.CheckedAt, other.EffectiveAt, other.ExpiresAt = old.CheckedAt.In(zone), old.EffectiveAt.In(zone), old.ExpiresAt.In(zone)
	if !old.Equal(&other) {
		t.Fatal("time zone representation changed the same evidence")
	}
	other.ExpiresAt = other.ExpiresAt.Add(time.Second)
	if old.Equal(&other) {
		t.Fatal("different expiry instant was treated as unchanged")
	}
}
