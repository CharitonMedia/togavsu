package modulekit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestParsePortabilityAbsentIsAnOldModule(t *testing.T) {
	for _, in := range [][]byte{nil, {}, []byte(" \n"), []byte("null"), []byte("{}"), []byte(" { } ")} {
		doc, err := modulekit.ParsePortability(in)
		if err != nil || doc != nil {
			t.Fatalf("%q: %v %+v", in, err, doc)
		}
	}
}

func TestParsePortabilityRejectsDuplicateKeys(t *testing.T) {
	cases := []struct {
		name string
		json string
		hide string
	}{
		{
			name: "module id",
			json: `{"module_id":"matter-clock","module_id":"email","module_version":"1.0.0","capabilities":[` + exporterCapability("matter-clock.targets") + `]}`,
			hide: "email",
		},
		{
			name: "enabled",
			json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":false,"enabled":true,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`,
			hide: "true",
		},
		{
			name: "schema version",
			json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":true,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1,"schema_version":2}]}]}`,
			hide: "schema_version\":2",
		},
		{
			name: "enabled case alias",
			json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"Enabled":true,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`,
			hide: "Enabled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := modulekit.ParsePortability([]byte(tc.json))
			var pe *modulekit.PortabilityError
			if doc != nil || !errors.As(err, &pe) || pe.Code != modulekit.PortabilityInvalidDeclaration || strings.Contains(pe.Error(), tc.hide) {
				t.Fatalf("doc %+v error %v", doc, err)
			}
			req := firmRequest()
			calls := 0
			out := modulekit.ValidatePortability(context.Background(), doc, req, func(context.Context, modulekit.PortabilityDeclaration, modulekit.PortabilityCapability, modulekit.PortabilityRequest) error {
				calls++
				return nil
			})
			if calls != 0 || out.Code == modulekit.PortabilityReady {
				t.Fatalf("duplicate declaration negotiated: calls %d %+v", calls, out)
			}
		})
	}
}

func TestParsePortabilityRejectsABadDeclaration(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{name: "unknown field", json: `{"module_id":"matter-clock","module_version":"1.0.0","token":"synthetic","capabilities":[]}`, want: "unknown field"},
		{name: "enabled required", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`, want: "enabled is required"},
		{name: "core entity", json: exporterJSON("matters"), want: "belong to this module"},
		{name: "other module", json: exporterJSON("other-mod.rows"), want: "belong to this module"},
		{name: "duplicate role", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[` + exporterCapability("matter-clock.targets") + `,` + exporterCapability("matter-clock.notes") + `]}`, want: "duplicate role"},
		{name: "capabilities true", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":true}`, want: "capabilities must be an array"},
		{name: "capabilities object", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":{}}`, want: "capabilities must be an array"},
		{name: "capabilities null", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":null}`, want: "capabilities must be an array"},
		{name: "enabled null", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":null,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`, want: "enabled must be true or false"},
		{name: "schemas true", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":true,"scopes":["firm"],"schemas":true}]}`, want: "schemas must be an array"},
		{name: "schemas object", json: `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":true,"scopes":["firm"],"schemas":{}}]}`, want: "schemas must be an array"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := modulekit.ParsePortability([]byte(tc.json))
			var pe *modulekit.PortabilityError
			if doc != nil || !errors.As(err, &pe) || pe.Code != modulekit.PortabilityInvalidDeclaration || !strings.Contains(pe.Error(), tc.want) {
				t.Fatalf("doc %+v error %v", doc, err)
			}
		})
	}
	over := bytes.Repeat([]byte(" "), 1<<20+1)
	if _, err := modulekit.ParsePortability(over); err == nil {
		t.Fatal("oversized declaration was accepted")
	}
}

func TestNonArrayCapabilitiesDoNotNegotiate(t *testing.T) {
	for _, raw := range []string{
		`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":true}`,
		`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":{}}`,
		`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":null}`,
		`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":null,"scopes":["firm"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`,
	} {
		doc, err := modulekit.ParsePortability([]byte(raw))
		var pe *modulekit.PortabilityError
		calls := 0
		if doc != nil {
			out := modulekit.ValidatePortability(context.Background(), doc, firmRequest(), func(context.Context, modulekit.PortabilityDeclaration, modulekit.PortabilityCapability, modulekit.PortabilityRequest) error {
				calls++
				return nil
			})
			if calls != 0 || out.Code == modulekit.PortabilityReady {
				t.Fatalf("%s negotiated: calls %d %+v", raw, calls, out)
			}
		}
		if doc != nil || !errors.As(err, &pe) || pe.Code != modulekit.PortabilityInvalidDeclaration || calls != 0 {
			t.Fatalf("%s: doc %+v error %v calls %d", raw, doc, err, calls)
		}
	}
	doc, err := modulekit.ParsePortability([]byte("{}"))
	if err != nil || doc != nil {
		t.Fatalf("absent declaration: %+v %v", doc, err)
	}
}

func TestParsePortabilityCanonicalizesADeclaration(t *testing.T) {
	raw := `{"module_version":"1.0.0","module_id":"matter-clock","capabilities":[{"limitations":["matter-clock.drafts"],"enabled":true,"role":"importer","capability_version":1,"scopes":["matter","firm"],"schemas":[{"schema_version":1,"entity":"matter-clock.notes"},{"schema_version":1,"entity":"matter-clock.targets","path":"modules/matter-clock/schemas/targets.schema.json"}]},{"enabled":true,"role":"exporter","capability_version":1,"scopes":["firm"],"schemas":[{"schema_version":1,"entity":"matter-clock.targets"}]}]}`
	first, err := modulekit.ParsePortability([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	second, err := modulekit.ParsePortability([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("parse was not deterministic: %#v vs %#v", first, second)
	}
	if first.Capabilities[0].Role != modulekit.PortabilityExporter || first.Capabilities[1].Role != modulekit.PortabilityImporter {
		t.Fatalf("roles: %+v", first.Capabilities)
	}
	if first.Capabilities[1].Schemas[0].Entity != "matter-clock.notes" || first.Capabilities[1].Schemas[0].Path != "modules/matter-clock/schemas/notes.schema.json" {
		t.Fatalf("schema path: %+v", first.Capabilities[1].Schemas)
	}
	if first.Capabilities[1].Scopes[0] != modulekit.PortabilityScopeFirm {
		t.Fatalf("scopes: %v", first.Capabilities[1].Scopes)
	}
}

func TestExistingModuleStaysCompatibleWithoutPortability(t *testing.T) {
	files, err := modulekit.ReadDir("../../examples/matter-clock/package")
	if err != nil {
		t.Fatal(err)
	}
	if refs := modulekit.CheckAll(files); len(refs) != 0 {
		t.Fatalf("sample module: %v", refs)
	}
	manifest := append([]byte(nil), files[modulekit.ManifestFile]...)
	files[modulekit.ManifestFile] = append(manifest, []byte("\nportability: {}\n")...)
	found := false
	for _, ref := range modulekit.CheckAll(files) {
		if ref.Code == modulekit.RefuseUnknownField && ref.Value == "portability" {
			found = true
		}
	}
	if !found {
		t.Fatal("manifest parser accepted a portability field")
	}
}

func TestValidatePortabilityReadyDoesNotAuthorize(t *testing.T) {
	doc := declaration(t)
	req := firmRequest()
	var saw []string
	out := modulekit.ValidatePortability(context.Background(), doc, req, func(_ context.Context, got modulekit.PortabilityDeclaration, capability modulekit.PortabilityCapability, request modulekit.PortabilityRequest) error {
		saw = append([]string(nil), request.MatterIDs...)
		if capability.Role != modulekit.PortabilityExporter || got.ModuleID != "matter-clock" {
			t.Fatalf("validator saw %+v %+v", got, capability)
		}
		if request.Schemas[0].Path != "modules/matter-clock/schemas/targets.schema.json" {
			t.Fatalf("path: %+v", request.Schemas)
		}
		return nil
	})
	assertClosed(t, out)
	if out.Code != modulekit.PortabilityReady || out.Coverage != modulekit.PortabilityCoverageCompatible || out.Detail != "" {
		t.Fatalf("outcome: %+v", out)
	}
	if len(saw) != 0 {
		t.Fatalf("firm request carried matter ids: %v", saw)
	}
	if len(out.Schemas) != 1 || out.Schemas[0].Entity != "matter-clock.targets" {
		t.Fatalf("schemas: %+v", out.Schemas)
	}
	encoded, _ := json.Marshal(out)
	if bytes.Contains(encoded, []byte("matter-clock.notes")) {
		t.Fatalf("outcome copied record or undeclared schema data: %s", encoded)
	}
}

func TestValidatePortabilityNegotiatesWithoutAValidator(t *testing.T) {
	out := modulekit.ValidatePortability(nil, declaration(t), firmRequest(), nil)
	assertClosed(t, out)
	if out.Code != modulekit.PortabilityReady || out.Coverage != modulekit.PortabilityCoverageCompatible {
		t.Fatalf("outcome: %+v", out)
	}
}

func TestValidatePortabilityFailureOutcomes(t *testing.T) {
	doc := declaration(t)
	cases := []struct {
		name   string
		doc    *modulekit.PortabilityDeclaration
		edit   func(*modulekit.PortabilityRequest)
		code   string
		detail string
		gaps   []string
	}{
		{name: "old module", doc: nil, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailUndeclared},
		{name: "old module without installation", doc: nil, edit: func(r *modulekit.PortabilityRequest) { r.Installation = "" }, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailUndeclared},
		{name: "missing installation", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Installation = "" }, code: modulekit.PortabilityInvalidRequest},
		{name: "unknown installation", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Installation = "unverified" }, code: modulekit.PortabilityInvalidRequest},
		{name: "missing installation does not negotiate a version", doc: versionTwo(doc), edit: func(r *modulekit.PortabilityRequest) { r.Installation = "" }, code: modulekit.PortabilityInvalidRequest},
		{name: "other role", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Role = modulekit.PortabilityImporter }, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailUndeclared},
		{name: "capability off", doc: disabledCapability(doc), code: modulekit.PortabilityDisabled, detail: modulekit.PortabilityDetailCapabilityDisabled},
		{name: "module disabled", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Installation = modulekit.PortabilityModuleDisabled }, code: modulekit.PortabilityDisabled, detail: modulekit.PortabilityDetailModuleDisabled},
		{name: "retained without a declaration", doc: nil, edit: func(r *modulekit.PortabilityRequest) { r.Installation = modulekit.PortabilityModuleRetained }, code: modulekit.PortabilityDisabled, detail: modulekit.PortabilityDetailModuleRetained},
		{name: "retained beats a version mismatch", doc: versionTwo(doc), edit: func(r *modulekit.PortabilityRequest) { r.Installation = modulekit.PortabilityModuleRetained }, code: modulekit.PortabilityDisabled, detail: modulekit.PortabilityDetailModuleRetained},
		{name: "disabled capability beats a version mismatch", doc: disabledVersionTwo(doc), code: modulekit.PortabilityDisabled, detail: modulekit.PortabilityDetailCapabilityDisabled},
		{name: "format", doc: doc, edit: func(r *modulekit.PortabilityRequest) {
			r.Format = "other-archive"
			r.CapabilityVersion = 2
		}, code: modulekit.PortabilityVersionIncompatible, detail: modulekit.PortabilityDetailFormat},
		{name: "capability version", doc: versionTwo(doc), code: modulekit.PortabilityVersionIncompatible, detail: modulekit.PortabilityDetailCapabilityVersion},
		{name: "scope beats schema version", doc: doc, edit: func(r *modulekit.PortabilityRequest) {
			r.Scope = modulekit.PortabilityScopeMatter
			r.MatterIDs = []string{"matter-synthetic-1"}
			r.Schemas[0].SchemaVersion = 2
		}, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailScope},
		{name: "schema version", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Schemas[0].SchemaVersion = 2 }, code: modulekit.PortabilityVersionIncompatible, detail: modulekit.PortabilityDetailSchemaVersion, gaps: []string{"matter-clock.targets"}},
		{name: "schema path", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Schemas[0].Path = "schemas/targets.schema.json" }, code: modulekit.PortabilityVersionIncompatible, detail: modulekit.PortabilityDetailSchemaPath, gaps: []string{"matter-clock.targets"}},
		{name: "limitation", doc: doc, edit: func(r *modulekit.PortabilityRequest) {
			r.Schemas = []modulekit.PortabilitySchema{{Entity: "matter-clock.drafts", SchemaVersion: 1}, {Entity: "matter-clock.missing", SchemaVersion: 1}}
		}, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailLimitation, gaps: []string{"matter-clock.drafts", "matter-clock.missing"}},
		{name: "missing schema", doc: doc, edit: func(r *modulekit.PortabilityRequest) {
			r.Schemas = []modulekit.PortabilitySchema{{Entity: "matter-clock.missing", SchemaVersion: 1}}
		}, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailSchemaMissing, gaps: []string{"matter-clock.missing"}},
		{name: "core entity is not covered", doc: doc, edit: func(r *modulekit.PortabilityRequest) {
			r.Schemas = []modulekit.PortabilitySchema{{Entity: "matters", SchemaVersion: 1}}
		}, code: modulekit.PortabilityUnsupported, detail: modulekit.PortabilityDetailSchemaMissing, gaps: []string{"matters"}},
		{name: "firm request with matter ids", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.MatterIDs = []string{"matter-synthetic-1"} }, code: modulekit.PortabilityInvalidRequest},
		{name: "matter request without ids", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.Scope = modulekit.PortabilityScopeMatter }, code: modulekit.PortabilityInvalidRequest},
		{name: "wrong module document", doc: doc, edit: func(r *modulekit.PortabilityRequest) { r.ModuleID = "email" }, code: modulekit.PortabilityInvalidRequest},
		{name: "invalid declaration", doc: &modulekit.PortabilityDeclaration{
			ModuleID: "matter-clock", ModuleVersion: "1.0.0",
			Capabilities: []modulekit.PortabilityCapability{{
				Role: modulekit.PortabilityExporter, CapabilityVersion: 1, Enabled: true,
				Scopes: []string{modulekit.PortabilityScopeFirm},
			}},
		}, edit: func(r *modulekit.PortabilityRequest) {
			r.Installation = modulekit.PortabilityModuleRetained
		}, code: modulekit.PortabilityInvalidDeclaration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := firmRequest()
			if tc.edit != nil {
				tc.edit(&req)
			}
			calls := 0
			out := modulekit.ValidatePortability(context.Background(), tc.doc, req, func(context.Context, modulekit.PortabilityDeclaration, modulekit.PortabilityCapability, modulekit.PortabilityRequest) error {
				calls++
				return nil
			})
			assertClosed(t, out)
			if calls != 0 {
				t.Fatalf("validator was called for %s", tc.name)
			}
			if out.Code != tc.code || out.Detail != tc.detail || !reflect.DeepEqual(out.Gaps, tc.gaps) {
				t.Fatalf("outcome: %+v", out)
			}
			if tc.code == modulekit.PortabilityUnsupported || tc.code == modulekit.PortabilityDisabled || tc.code == modulekit.PortabilityVersionIncompatible {
				if out.Coverage != modulekit.PortabilityCoveragePartial {
					t.Fatalf("coverage: %+v", out)
				}
			}
			encoded, _ := json.Marshal(out)
			if bytes.Contains(encoded, []byte("matter-synthetic-1")) {
				t.Fatalf("outcome contains a matter id: %s", encoded)
			}
		})
	}
}

func TestValidatePortabilityIsDeterministic(t *testing.T) {
	doc := declaration(t)
	firstReq := firmRequest()
	firstReq.Schemas = []modulekit.PortabilitySchema{
		{Entity: "matter-clock.notes", SchemaVersion: 2},
		{Entity: "matter-clock.targets", SchemaVersion: 2},
	}
	secondReq := firmRequest()
	secondReq.Schemas = []modulekit.PortabilitySchema{
		{Entity: "matter-clock.targets", SchemaVersion: 2},
		{Entity: "matter-clock.notes", SchemaVersion: 2},
	}
	original := append([]modulekit.PortabilitySchema(nil), firstReq.Schemas...)
	first := modulekit.ValidatePortability(context.Background(), doc, firstReq, nil)
	again := modulekit.ValidatePortability(context.Background(), doc, firstReq, nil)
	second := modulekit.ValidatePortability(context.Background(), doc, secondReq, nil)
	if !reflect.DeepEqual(first, again) || !reflect.DeepEqual(first, second) {
		t.Fatalf("outcomes differ: %+v %+v", first, second)
	}
	if !reflect.DeepEqual(firstReq.Schemas, original) {
		t.Fatalf("request was mutated: %+v", firstReq.Schemas)
	}
	if !reflect.DeepEqual(first.Gaps, []string{"matter-clock.notes", "matter-clock.targets"}) {
		t.Fatalf("gaps: %v", first.Gaps)
	}
}

func TestValidatePortabilityCancellation(t *testing.T) {
	doc := declaration(t)
	req := firmRequest()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	out := modulekit.ValidatePortability(ctx, doc, req, func(context.Context, modulekit.PortabilityDeclaration, modulekit.PortabilityCapability, modulekit.PortabilityRequest) error {
		calls++
		return nil
	})
	assertClosed(t, out)
	if calls != 0 || out.Code != modulekit.PortabilityCancelled || out.Coverage != modulekit.PortabilityCoverageUnverified {
		t.Fatalf("cancelled early: calls %d %+v", calls, out)
	}

	started := make(chan struct{})
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	out = modulekit.ValidatePortability(ctx, doc, req, func(ctx context.Context, _ modulekit.PortabilityDeclaration, _ modulekit.PortabilityCapability, _ modulekit.PortabilityRequest) error {
		close(started)
		<-ctx.Done()
		return &modulekit.PortabilityError{Code: modulekit.PortabilityUnsupported, Message: "synthetic-secret-value"}
	})
	assertClosed(t, out)
	encoded, _ := json.Marshal(out)
	if out.Code != modulekit.PortabilityCancelled || bytes.Contains(encoded, []byte("synthetic-secret-value")) {
		t.Fatalf("cancellation lost: %s", encoded)
	}
}

func TestValidatePortabilityValidatorFailures(t *testing.T) {
	doc := declaration(t)
	doc.Capabilities[0].Scopes = []string{modulekit.PortabilityScopeFirm, modulekit.PortabilityScopeMatter}
	req := matterRequest()
	out := modulekit.ValidatePortability(context.Background(), doc, req, func(ctx context.Context, _ modulekit.PortabilityDeclaration, _ modulekit.PortabilityCapability, request modulekit.PortabilityRequest) error {
		if !reflect.DeepEqual(request.MatterIDs, []string{"matter-synthetic-1", "matter-synthetic-2"}) {
			t.Fatalf("matter ids: %v", request.MatterIDs)
		}
		return errors.New("synthetic-secret-value")
	})
	assertClosed(t, out)
	encoded, _ := json.Marshal(out)
	if out.Code != modulekit.PortabilityValidationFailed || out.Coverage != modulekit.PortabilityCoverageUnverified || bytes.Contains(encoded, []byte("matter-synthetic-1")) {
		t.Fatalf("outcome: %s", encoded)
	}

	out = modulekit.ValidatePortability(context.Background(), doc, req, func(context.Context, modulekit.PortabilityDeclaration, modulekit.PortabilityCapability, modulekit.PortabilityRequest) error {
		return errors.New("synthetic-secret-value")
	})
	assertClosed(t, out)
	encoded, _ = json.Marshal(out)
	if out.Code != modulekit.PortabilityValidationFailed || out.Coverage != modulekit.PortabilityCoverageUnverified || bytes.Contains(encoded, []byte("synthetic-secret-value")) {
		t.Fatalf("callback outcome: %s", encoded)
	}
}

func declaration(t *testing.T) *modulekit.PortabilityDeclaration {
	t.Helper()
	doc, err := modulekit.ParsePortability([]byte(`{
		"module_id":"matter-clock",
		"module_version":"1.0.0",
		"capabilities":[{
			"role":"exporter",
			"capability_version":1,
			"enabled":true,
			"scopes":["firm"],
			"schemas":[
				{"entity":"matter-clock.targets","schema_version":1},
				{"entity":"matter-clock.notes","schema_version":1}
			],
			"limitations":["matter-clock.drafts"]
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func firmRequest() modulekit.PortabilityRequest {
	return modulekit.PortabilityRequest{
		ModuleID:          "matter-clock",
		Role:              modulekit.PortabilityExporter,
		CapabilityVersion: 1,
		Format:            modulekit.PortabilityFormat,
		FormatVersion:     modulekit.PortabilityFormatVersion,
		Scope:             modulekit.PortabilityScopeFirm,
		Installation:      modulekit.PortabilityInstalled,
		Schemas: []modulekit.PortabilitySchema{{
			Entity:        "matter-clock.targets",
			SchemaVersion: 1,
		}},
	}
}

func matterRequest() modulekit.PortabilityRequest {
	req := firmRequest()
	req.Scope = modulekit.PortabilityScopeMatter
	req.MatterIDs = []string{"matter-synthetic-2", "matter-synthetic-1"}
	return req
}

func disabledCapability(doc *modulekit.PortabilityDeclaration) *modulekit.PortabilityDeclaration {
	copyDoc := *doc
	copyDoc.Capabilities = append([]modulekit.PortabilityCapability(nil), doc.Capabilities...)
	copyDoc.Capabilities[0].Enabled = false
	return &copyDoc
}

func versionTwo(doc *modulekit.PortabilityDeclaration) *modulekit.PortabilityDeclaration {
	copyDoc := *doc
	copyDoc.Capabilities = append([]modulekit.PortabilityCapability(nil), doc.Capabilities...)
	copyDoc.Capabilities[0].CapabilityVersion = 2
	return &copyDoc
}

func disabledVersionTwo(doc *modulekit.PortabilityDeclaration) *modulekit.PortabilityDeclaration {
	copyDoc := *versionTwo(doc)
	copyDoc.Capabilities[0].Enabled = false
	return &copyDoc
}

func exporterJSON(entity string) string {
	return `{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[` + exporterCapability(entity) + `]}`
}

func exporterCapability(entity string) string {
	return `{"role":"exporter","capability_version":1,"enabled":true,"scopes":["firm"],"schemas":[{"entity":"` + entity + `","schema_version":1}]}`
}

func assertClosed(t *testing.T, out modulekit.PortabilityOutcome) {
	t.Helper()
	if out.Contract != modulekit.PortabilityContract || !out.Internal || out.AuthorizesRecords || out.AuthorizesFiles || !out.RequiresMatterWalls || !out.RequiresAdminApproval {
		t.Fatalf("authorization flags: %+v", out)
	}
}
