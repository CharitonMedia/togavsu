// Package portability is the only parser for module.portability.v1.
// pkg/modulekit re-exports these names. The module runtime calls this package
// when it reads a signed package member. A second parser would diverge.
//
// A module that never declares portability keeps working. A declaration names
// the exporter or importer schemas a module can negotiate. It does not authorize
// records or files, and it does not apply matter walls or administrator approval.
//
// Outcomes are internal. Core filters them by the requester's authorized modules
// and categories before a manifest, a warning, or the archive's aggregate
// completeness uses them. This package does not isolate a module runtime. The
// caller authorizes and filters matter IDs before it passes them in.
package portability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	// PortabilityContract is the versioned capability contract this kit implements.
	PortabilityContract = "module.portability.v1"
	// PortabilityFormat is the portable archive format a v1 capability can negotiate.
	PortabilityFormat = "togavsu-portable-data"
	// PortabilityFormatVersion is the archive format version a v1 capability accepts.
	PortabilityFormatVersion = int(0) + 1
	// PortabilityCapabilityVersion is the capability version this kit can mark ready.
	PortabilityCapabilityVersion = PortabilityFormatVersion
	// PortabilitySchemaVersion is the entity schema major version this kit can mark ready.
	PortabilitySchemaVersion = PortabilityFormatVersion

	// PortabilityExporter and PortabilityImporter are the opt-in roles.
	PortabilityExporter = "exporter"
	PortabilityImporter = "importer"

	// PortabilityScopeFirm and PortabilityScopeMatter are the scopes a capability can name.
	PortabilityScopeFirm   = "firm"
	PortabilityScopeMatter = "matter"

	// Installation states come from the caller's trusted inventory.
	// Empty is not enabled. This kit does not discover installation state.
	PortabilityInstalled      = "enabled"
	PortabilityModuleDisabled = "disabled"
	PortabilityModuleRetained = "retained"

	// Outcome codes. Match on these, never on message text.
	PortabilityReady               = "ready"
	PortabilityUnsupported         = "unsupported"
	PortabilityDisabled            = "disabled"
	PortabilityVersionIncompatible = "version_incompatible"
	PortabilityCancelled           = "cancelled"
	PortabilityInvalidDeclaration  = "invalid_declaration"
	PortabilityInvalidRequest      = "invalid_request"
	PortabilityValidationFailed    = "validation_failed"

	// Coverage is an internal negotiation signal. It is never archive completeness.
	PortabilityCoverageCompatible = "compatible"
	PortabilityCoveragePartial    = "partial"
	PortabilityCoverageUnverified = "unverified"

	// Details distinguish outcomes that share a code.
	PortabilityDetailUndeclared         = "undeclared"
	PortabilityDetailScope              = "scope"
	PortabilityDetailLimitation         = "limitation"
	PortabilityDetailSchemaMissing      = "schema_missing"
	PortabilityDetailFormat             = "format"
	PortabilityDetailCapabilityVersion  = "capability_version"
	PortabilityDetailSchemaVersion      = "schema_version"
	PortabilityDetailSchemaPath         = "schema_path"
	PortabilityDetailModuleDisabled     = "module_disabled"
	PortabilityDetailModuleRetained     = "module_retained"
	PortabilityDetailCapabilityDisabled = "capability_disabled"
)

const (
	portabilityMaxDeclaration = 1 << 20
	portabilityMaxSchemas     = 1 << 8
	portabilityMaxLimitations = portabilityMaxSchemas
	// The same ID count the portable archive reader allows in one core stream.
	portabilityMaxMatterIDs   = 1 << 18
	portabilityMaxEntityLen   = 1<<6 - 1
	portabilityMaxVersionLen  = 1 << 6
	portabilityMaxMatterIDLen = 1 << 7
)

var portabilityKnownRoles = []string{PortabilityExporter, PortabilityImporter}

// PortabilityError is a stable parse failure. ValidatePortability does not copy
// Message or the declaration text into the outcome.
type PortabilityError struct {
	Code    string
	Path    string
	Message string
}

// Error keeps the modulekit prefix. pkg/modulekit is the public caller, and
// tests match that text. Match failures on Code, not on this string.
func (e *PortabilityError) Error() string {
	if e == nil {
		return "modulekit: portability"
	}
	msg := e.Message
	if msg == "" {
		msg = e.Code
	}
	if e.Path != "" {
		msg = e.Path + ": " + msg
	}
	return "modulekit: " + msg
}

// PortabilitySchema is one entity schema a capability can negotiate.
// Path is the canonical archive member. An empty Path is filled from Entity.
type PortabilitySchema struct {
	Entity        string `json:"entity"`
	SchemaVersion int    `json:"schema_version"`
	Path          string `json:"path,omitempty"`
}

// PortabilityCapability is one opt-in exporter or importer.
type PortabilityCapability struct {
	Role              string              `json:"role"`
	CapabilityVersion int                 `json:"capability_version"`
	Enabled           bool                `json:"enabled"`
	Scopes            []string            `json:"scopes"`
	Schemas           []PortabilitySchema `json:"schemas"`
	Limitations       []string            `json:"limitations,omitempty"`
}

// PortabilityDeclaration is a module's opt-in portability block.
// A nil declaration is a module that did not opt in.
type PortabilityDeclaration struct {
	ModuleID      string                  `json:"module_id"`
	ModuleVersion string                  `json:"module_version"`
	Capabilities  []PortabilityCapability `json:"capabilities"`
}

// PortabilityRequest is what the caller asks to negotiate.
// Installation must come from a trusted inventory when a declaration is present.
// MatterIDs are opaque. The caller filters and authorizes them before this call.
// They are shown to the callback and never copied into the outcome.
type PortabilityRequest struct {
	ModuleID          string
	Role              string
	CapabilityVersion int
	Format            string
	FormatVersion     int
	Scope             string
	Schemas           []PortabilitySchema
	Installation      string
	MatterIDs         []string
}

// PortabilityOutcome is an internal negotiation result.
// AuthorizesRecords and AuthorizesFiles are always false.
// RequiresMatterWalls and RequiresAdminApproval are always true.
// Internal is always true: core filters the outcome by authorized module and
// category visibility before it can affect aggregate archive completeness.
type PortabilityOutcome struct {
	Contract              string              `json:"contract"`
	Code                  string              `json:"code"`
	ModuleID              string              `json:"module_id,omitempty"`
	Role                  string              `json:"role,omitempty"`
	Detail                string              `json:"detail,omitempty"`
	Message               string              `json:"message"`
	Coverage              string              `json:"coverage"`
	Installation          string              `json:"installation,omitempty"`
	Schemas               []PortabilitySchema `json:"schemas,omitempty"`
	Gaps                  []string            `json:"gaps,omitempty"`
	AuthorizesRecords     bool                `json:"authorizes_records"`
	AuthorizesFiles       bool                `json:"authorizes_files"`
	RequiresMatterWalls   bool                `json:"requires_matter_walls"`
	RequiresAdminApproval bool                `json:"requires_admin_approval"`
	Internal              bool                `json:"internal"`
}

// PortabilityValidator is an optional callback for a capability that already negotiated ready.
// It runs in the caller's process. It must return when ctx ends. A nil callback means
// negotiation only. The kit does not validate records inside the callback.
type PortabilityValidator func(ctx context.Context, doc PortabilityDeclaration, capability PortabilityCapability, req PortabilityRequest) error

var (
	declarationKeys = []string{"module_id", "module_version", "capabilities"}
	capabilityKeys  = []string{"role", "capability_version", "enabled", "scopes", "schemas", "limitations"}
	schemaKeys      = []string{"entity", "schema_version", "path"}
)

// ParsePortability reads an opt-in declaration.
// Empty input, whitespace, null, and an empty object are a module that did not opt in:
// they return a nil declaration and no error so an old module stays valid.
// Duplicate keys and case-only aliases of a known field are refused at the declaration,
// capability, and schema objects, so a second value cannot change the capability.
func ParsePortability(data []byte) (*PortabilityDeclaration, error) {
	if len(data) > portabilityMaxDeclaration {
		return nil, declarationErr("", "declaration exceeds size limit")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	fields, err := jsonObject(trimmed)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, nil
	}
	if err := exactKeys(fields, declarationKeys); err != nil {
		return nil, err
	}
	doc := &PortabilityDeclaration{}
	if raw, ok := fields["module_id"]; ok {
		if err := json.Unmarshal(raw, &doc.ModuleID); err != nil {
			return nil, declarationErr("module_id", "module id must be a string")
		}
	}
	if raw, ok := fields["module_version"]; ok {
		if err := json.Unmarshal(raw, &doc.ModuleVersion); err != nil {
			return nil, declarationErr("module_version", "module version must be a string")
		}
	}
	if raw, ok := fields["capabilities"]; ok {
		items, err := jsonArray(raw)
		if err != nil {
			return nil, declarationErr("capabilities", "capabilities must be an array")
		}
		for i, item := range items {
			capability, err := decodeCapability(item, "capabilities["+strconv.Itoa(i)+"]")
			if err != nil {
				return nil, err
			}
			doc.Capabilities = append(doc.Capabilities, capability)
		}
	}
	if doc.ModuleID == "" && doc.ModuleVersion == "" && len(doc.Capabilities) == 0 {
		return nil, nil
	}
	normalized, normErr := normalizeDeclaration(doc)
	if normErr != nil {
		return nil, normErr
	}
	return normalized, nil
}

// ValidatePortability negotiates one capability. It calls validate only when the
// capability is ready and the context is still active. An opted-in declaration with
// a missing or unknown installation does not become enabled and does not call validate.
// Cancellation returns before negotiation, and again if the context ends during validate.
// The outcome never authorizes records or files.
func ValidatePortability(ctx context.Context, doc *PortabilityDeclaration, req PortabilityRequest, validate PortabilityValidator) PortabilityOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return cancelledOutcome(req)
	}
	outcome, normalized, capability, request := negotiatePortability(doc, req)
	if outcome.Code != PortabilityReady || validate == nil {
		return outcome
	}
	if ctx.Err() != nil {
		return cancelledOutcome(req)
	}
	err := validate(ctx, normalized, capability, request)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return cancelledOutcome(req)
	}
	if err != nil {
		out := baseOutcome(PortabilityValidationFailed, PortabilityCoverageUnverified, outcomeMessage(PortabilityValidationFailed))
		out.ModuleID = request.ModuleID
		out.Role = request.Role
		out.Installation = request.Installation
		return out
	}
	return outcome
}

func negotiatePortability(doc *PortabilityDeclaration, req PortabilityRequest) (PortabilityOutcome, PortabilityDeclaration, PortabilityCapability, PortabilityRequest) {
	if !validRequest(req) {
		return invalidRequest(req), PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
	}
	installation, known := knownInstallation(req.Installation)
	if req.Installation != "" && !known {
		return invalidRequest(req), PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
	}
	request := cloneRequest(req)
	var normalized PortabilityDeclaration
	if doc != nil {
		checked, err := normalizeDeclaration(doc)
		if err != nil {
			out := baseOutcome(PortabilityInvalidDeclaration, PortabilityCoverageUnverified, outcomeMessage(PortabilityInvalidDeclaration))
			out.ModuleID = request.ModuleID
			out.Role = request.Role
			return out, PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
		}
		if checked.ModuleID != request.ModuleID {
			return invalidRequest(req), PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
		}
		if !known {
			return invalidRequest(req), PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
		}
		normalized = *checked
	}
	if known {
		request.Installation = installation
	}
	if request.Installation == PortabilityModuleDisabled || request.Installation == PortabilityModuleRetained {
		return partialOutcome(request, PortabilityDisabled, installationDetail(request.Installation), nil), normalized, PortabilityCapability{}, request
	}
	capability, found := findCapability(normalized.Capabilities, request.Role)
	if !found {
		return partialOutcome(request, PortabilityUnsupported, PortabilityDetailUndeclared, nil), normalized, PortabilityCapability{}, request
	}
	if !capability.Enabled {
		return partialOutcome(request, PortabilityDisabled, PortabilityDetailCapabilityDisabled, nil), normalized, capability, request
	}
	if request.Format != PortabilityFormat || request.FormatVersion != PortabilityFormatVersion {
		return partialOutcome(request, PortabilityVersionIncompatible, PortabilityDetailFormat, nil), normalized, capability, request
	}
	if request.CapabilityVersion != PortabilityCapabilityVersion || capability.CapabilityVersion != PortabilityCapabilityVersion {
		return partialOutcome(request, PortabilityVersionIncompatible, PortabilityDetailCapabilityVersion, nil), normalized, capability, request
	}
	if !slices.Contains(capability.Scopes, request.Scope) {
		return partialOutcome(request, PortabilityUnsupported, PortabilityDetailScope, nil), normalized, capability, request
	}
	if code, detail, gaps := schemaGaps(capability, request.Schemas); code != "" {
		return partialOutcome(request, code, detail, gaps), normalized, capability, request
	}
	for i := range request.Schemas {
		if request.Schemas[i].Path == "" {
			request.Schemas[i].Path, _ = canonicalSchemaPath(request.Schemas[i].Entity)
		}
	}
	out := baseOutcome(PortabilityReady, PortabilityCoverageCompatible, "The capability matches this archive version. A match does not authorize records or files.")
	out.ModuleID = request.ModuleID
	out.Role = request.Role
	out.Installation = request.Installation
	out.Schemas = slices.Clone(request.Schemas)
	return out, normalized, capability, request
}

func schemaGaps(capability PortabilityCapability, requested []PortabilitySchema) (code, detail string, gaps []string) {
	declared := map[string]PortabilitySchema{}
	for _, schema := range capability.Schemas {
		declared[schema.Entity] = schema
	}
	limited := map[string]bool{}
	for _, entity := range capability.Limitations {
		limited[entity] = true
	}
	var version, path, missing, blocked []string
	for _, schema := range requested {
		have, ok := declared[schema.Entity]
		if !ok {
			if limited[schema.Entity] {
				blocked = append(blocked, schema.Entity)
			} else {
				missing = append(missing, schema.Entity)
			}
			continue
		}
		if have.SchemaVersion != schema.SchemaVersion || have.SchemaVersion != PortabilitySchemaVersion {
			version = append(version, schema.Entity)
			continue
		}
		if schema.Path != "" && schema.Path != have.Path {
			path = append(path, schema.Entity)
		}
	}
	switch {
	case len(version) > int(0):
		return PortabilityVersionIncompatible, PortabilityDetailSchemaVersion, sortedCopy(version)
	case len(path) > int(0):
		return PortabilityVersionIncompatible, PortabilityDetailSchemaPath, sortedCopy(path)
	case len(blocked) > int(0):
		return PortabilityUnsupported, PortabilityDetailLimitation, sortedCopy(append(blocked, missing...))
	case len(missing) > int(0):
		return PortabilityUnsupported, PortabilityDetailSchemaMissing, sortedCopy(missing)
	default:
		return "", "", nil
	}
}

func decodeCapability(raw json.RawMessage, path string) (PortabilityCapability, error) {
	fields, err := jsonObject(raw)
	if err != nil {
		return PortabilityCapability{}, err
	}
	if err := exactKeys(fields, capabilityKeys); err != nil {
		var pe *PortabilityError
		if errors.As(err, &pe) {
			pe.Path = path
		}
		return PortabilityCapability{}, err
	}
	var capability PortabilityCapability
	if raw, ok := fields["role"]; ok {
		if err := json.Unmarshal(raw, &capability.Role); err != nil {
			return PortabilityCapability{}, declarationErr(path+".role", "role must be a string")
		}
	}
	if raw, ok := fields["capability_version"]; ok {
		if err := json.Unmarshal(raw, &capability.CapabilityVersion); err != nil {
			return PortabilityCapability{}, declarationErr(path+".capability_version", "capability version must be an integer")
		}
	}
	enabled, ok := fields["enabled"]
	if !ok {
		return PortabilityCapability{}, declarationErr(path+".enabled", "enabled is required")
	}
	var enabledValue *bool
	if err := json.Unmarshal(enabled, &enabledValue); err != nil || enabledValue == nil {
		return PortabilityCapability{}, declarationErr(path+".enabled", "enabled must be true or false")
	}
	capability.Enabled = *enabledValue
	if raw, ok := fields["scopes"]; ok {
		if err := json.Unmarshal(raw, &capability.Scopes); err != nil {
			return PortabilityCapability{}, declarationErr(path+".scopes", "scopes must be an array of strings")
		}
	}
	if raw, ok := fields["limitations"]; ok {
		if err := json.Unmarshal(raw, &capability.Limitations); err != nil {
			return PortabilityCapability{}, declarationErr(path+".limitations", "limitations must be an array of strings")
		}
	}
	if raw, ok := fields["schemas"]; ok {
		items, err := jsonArray(raw)
		if err != nil {
			return PortabilityCapability{}, declarationErr(path+".schemas", "schemas must be an array")
		}
		for i, item := range items {
			schema, err := decodeSchema(item, path+".schemas["+strconv.Itoa(i)+"]")
			if err != nil {
				return PortabilityCapability{}, err
			}
			capability.Schemas = append(capability.Schemas, schema)
		}
	}
	return capability, nil
}

func decodeSchema(raw json.RawMessage, path string) (PortabilitySchema, error) {
	fields, err := jsonObject(raw)
	if err != nil {
		return PortabilitySchema{}, err
	}
	if err := exactKeys(fields, schemaKeys); err != nil {
		var pe *PortabilityError
		if errors.As(err, &pe) {
			pe.Path = path
		}
		return PortabilitySchema{}, err
	}
	var schema PortabilitySchema
	entity, ok := fields["entity"]
	if !ok {
		return PortabilitySchema{}, declarationErr(path+".entity", "entity is required")
	}
	if err := json.Unmarshal(entity, &schema.Entity); err != nil {
		return PortabilitySchema{}, declarationErr(path+".entity", "entity must be a string")
	}
	version, ok := fields["schema_version"]
	if !ok {
		return PortabilitySchema{}, declarationErr(path+".schema_version", "schema version is required")
	}
	if err := json.Unmarshal(version, &schema.SchemaVersion); err != nil {
		return PortabilitySchema{}, declarationErr(path+".schema_version", "schema version must be an integer")
	}
	if raw, ok := fields["path"]; ok {
		if err := json.Unmarshal(raw, &schema.Path); err != nil {
			return PortabilitySchema{}, declarationErr(path+".path", "path must be a string")
		}
	}
	return schema, nil
}

func jsonObject(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, declarationErr("", "declaration must be UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil {
		return nil, declarationErr("", "declaration must be a JSON object")
	}
	if start != json.Delim('{') {
		return nil, declarationErr("", "declaration must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, declarationErr("", "declaration must be a JSON object")
		}
		name, ok := token.(string)
		if !ok {
			return nil, declarationErr("", "declaration must be a JSON object")
		}
		if _, exists := fields[name]; exists {
			return nil, declarationErr("", "duplicate field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, declarationErr("", "declaration field is not valid JSON")
		}
		fields[name] = value
	}
	end, err := dec.Token()
	if err != nil {
		return nil, declarationErr("", "declaration must be a JSON object")
	}
	if end != json.Delim('}') {
		return nil, declarationErr("", "declaration must be a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, declarationErr("", "unexpected content after declaration")
	}
	return fields, nil
}

func jsonArray(raw json.RawMessage) ([]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('[') {
		return nil, errors.New("json array required")
	}
	var items []json.RawMessage
	for dec.More() {
		var item json.RawMessage
		if err := dec.Decode(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	end, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if end != json.Delim(']') {
		return nil, errors.New("json array required")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, err
	}
	return items, nil
}

func exactKeys(fields map[string]json.RawMessage, allowed []string) error {
	known := map[string]bool{}
	for _, name := range allowed {
		known[name] = true
	}
	for key := range fields {
		if known[key] {
			continue
		}
		for _, name := range allowed {
			if strings.EqualFold(key, name) {
				return declarationErr("", "field name must match exactly")
			}
		}
		return declarationErr("", "declaration has an unknown field")
	}
	return nil
}

func normalizeDeclaration(doc *PortabilityDeclaration) (*PortabilityDeclaration, *PortabilityError) {
	if doc == nil {
		return nil, nil
	}
	if !domain.ValidModuleID(doc.ModuleID) {
		return nil, declarationErr("module_id", "module id must be a lower-case slug")
	}
	if !validModuleVersion(doc.ModuleVersion) {
		return nil, declarationErr("module_version", "module version is not valid")
	}
	if len(doc.Capabilities) > len(portabilityKnownRoles) {
		return nil, declarationErr("capabilities", "a module declares at most one exporter and one importer")
	}
	out := *doc
	out.Capabilities = slices.Clone(doc.Capabilities)
	for i := range out.Capabilities {
		cap := out.Capabilities[i]
		path := "capabilities[" + strconv.Itoa(i) + "]"
		if cap.Role != PortabilityExporter && cap.Role != PortabilityImporter {
			return nil, declarationErr(path+".role", "role must be exporter or importer")
		}
		if !positive(cap.CapabilityVersion) {
			return nil, declarationErr(path+".capability_version", "capability version must be at least 1")
		}
		if len(cap.Scopes) == 0 || len(cap.Scopes) > len(portabilityKnownRoles) {
			return nil, declarationErr(path+".scopes", "scopes must list firm, matter, or both")
		}
		cap.Scopes = sortedCopy(cap.Scopes)
		if duplicated(cap.Scopes) || !validScopes(cap.Scopes) {
			return nil, declarationErr(path+".scopes", "scopes must list firm, matter, or both")
		}
		if len(cap.Schemas) == 0 || len(cap.Schemas) > portabilityMaxSchemas {
			return nil, declarationErr(path+".schemas", "schemas must name at least one entity")
		}
		if len(cap.Limitations) > portabilityMaxLimitations {
			return nil, declarationErr(path+".limitations", "limitations exceed the declaration limit")
		}
		cap.Schemas = slices.Clone(cap.Schemas)
		slices.SortFunc(cap.Schemas, func(a, b PortabilitySchema) int { return strings.Compare(a.Entity, b.Entity) })
		seen := map[string]bool{}
		for j := range cap.Schemas {
			schema := cap.Schemas[j]
			spath := path + ".schemas[" + strconv.Itoa(j) + "]"
			if !positive(schema.SchemaVersion) {
				return nil, declarationErr(spath+".schema_version", "schema version must be at least 1")
			}
			canonical, err := canonicalSchemaPathFor(doc.ModuleID, schema.Entity, true)
			if err != nil {
				return nil, declarationErr(spath+".entity", err.Error())
			}
			if schema.Path != "" && schema.Path != canonical {
				return nil, declarationErr(spath+".path", "path must be the canonical schema member")
			}
			schema.Path = canonical
			if seen[schema.Entity] {
				return nil, declarationErr(spath+".entity", "duplicate schema entity")
			}
			seen[schema.Entity] = true
			cap.Schemas[j] = schema
		}
		cap.Limitations = sortedCopy(cap.Limitations)
		if duplicated(cap.Limitations) {
			return nil, declarationErr(path+".limitations", "duplicate limitation")
		}
		for _, entity := range cap.Limitations {
			if _, err := canonicalSchemaPathFor(doc.ModuleID, entity, true); err != nil {
				return nil, declarationErr(path+".limitations", "limitation must name this module's entity")
			}
			if seen[entity] {
				return nil, declarationErr(path+".limitations", "limitation repeats a declared schema")
			}
		}
		out.Capabilities[i] = cap
	}
	slices.SortFunc(out.Capabilities, func(a, b PortabilityCapability) int { return strings.Compare(a.Role, b.Role) })
	var previous string
	var sawRole bool
	for _, capability := range out.Capabilities {
		if sawRole && capability.Role == previous {
			return nil, declarationErr("capabilities", "duplicate role")
		}
		previous = capability.Role
		sawRole = true
	}
	return &out, nil
}

func validRequest(req PortabilityRequest) bool {
	if !domain.ValidModuleID(req.ModuleID) || (req.Role != PortabilityExporter && req.Role != PortabilityImporter) {
		return false
	}
	if !positive(req.CapabilityVersion) || req.Format == "" || !positive(req.FormatVersion) {
		return false
	}
	if req.Scope != PortabilityScopeFirm && req.Scope != PortabilityScopeMatter {
		return false
	}
	if len(req.Schemas) == 0 || len(req.Schemas) > portabilityMaxSchemas {
		return false
	}
	seen := map[string]bool{}
	for _, schema := range req.Schemas {
		if !positive(schema.SchemaVersion) || seen[schema.Entity] {
			return false
		}
		if _, err := canonicalSchemaPathFor(req.ModuleID, schema.Entity, false); err != nil {
			return false
		}
		seen[schema.Entity] = true
	}
	if req.Scope == PortabilityScopeFirm && len(req.MatterIDs) != 0 {
		return false
	}
	if req.Scope == PortabilityScopeMatter && (len(req.MatterIDs) == 0 || len(req.MatterIDs) > portabilityMaxMatterIDs) {
		return false
	}
	seenID := map[string]bool{}
	for _, id := range req.MatterIDs {
		if !validMatterID(id) || seenID[id] {
			return false
		}
		seenID[id] = true
	}
	return true
}

func knownInstallation(installation string) (string, bool) {
	switch installation {
	case PortabilityInstalled, PortabilityModuleDisabled, PortabilityModuleRetained:
		return installation, true
	default:
		return "", false
	}
}

func positive(n int) bool { return n > int(0) }

func cloneRequest(req PortabilityRequest) PortabilityRequest {
	out := req
	out.Schemas = slices.Clone(req.Schemas)
	slices.SortFunc(out.Schemas, func(a, b PortabilitySchema) int { return strings.Compare(a.Entity, b.Entity) })
	out.MatterIDs = sortedCopy(req.MatterIDs)
	return out
}

func findCapability(capabilities []PortabilityCapability, role string) (PortabilityCapability, bool) {
	for _, capability := range capabilities {
		if capability.Role == role {
			return capability, true
		}
	}
	return PortabilityCapability{}, false
}

func canonicalSchemaPath(entity string) (string, error) {
	return canonicalSchemaPathFor("", entity, false)
}

func canonicalSchemaPathFor(owner, entity string, ownerOnly bool) (string, error) {
	modulePart, name, scoped := splitEntity(entity)
	if name == "" || !validEntityName(name) {
		return "", errors.New("entity must be a lower-case name")
	}
	if !scoped {
		if ownerOnly {
			return "", errors.New("entity must belong to this module")
		}
		return "schemas/" + name + ".schema.json", nil
	}
	if !domain.ValidModuleID(modulePart) || strings.Contains(entity[len(modulePart)+1:], ".") {
		return "", errors.New("entity must be a lower-case name")
	}
	if ownerOnly && modulePart != owner {
		return "", errors.New("entity must belong to this module")
	}
	return "modules/" + modulePart + "/schemas/" + name + ".schema.json", nil
}

func splitEntity(entity string) (modulePart, name string, scoped bool) {
	modulePart, name, scoped = strings.Cut(entity, ".")
	if !scoped {
		return "", entity, false
	}
	return modulePart, name, true
}

func validEntityName(name string) bool {
	if name == "" || len(name) > portabilityMaxEntityLen {
		return false
	}
	first, size := utf8.DecodeRuneInString(name)
	if first < 'a' || first > 'z' {
		return false
	}
	for _, r := range name[size:] {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func validModuleVersion(version string) bool {
	if version == "" || len(version) > portabilityMaxVersionLen {
		return false
	}
	first, size := utf8.DecodeRuneInString(version)
	if !versionRune(first, true) {
		return false
	}
	for _, r := range version[size:] {
		if !versionRune(r, false) {
			return false
		}
	}
	return true
}

func versionRune(r rune, first bool) bool {
	if r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
		return true
	}
	if first {
		return false
	}
	return r == '.' || r == '_' || r == '+' || r == '-'
}

func validScopes(scopes []string) bool {
	for _, scope := range scopes {
		if scope != PortabilityScopeFirm && scope != PortabilityScopeMatter {
			return false
		}
	}
	return true
}

func validMatterID(id string) bool {
	if id == "" || len(id) > portabilityMaxMatterIDLen || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func duplicated(sorted []string) bool {
	var previous string
	var saw bool
	for _, value := range sorted {
		if saw && value == previous {
			return true
		}
		previous = value
		saw = true
	}
	return false
}

func sortedCopy(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func installationDetail(installation string) string {
	if installation == PortabilityModuleRetained {
		return PortabilityDetailModuleRetained
	}
	return PortabilityDetailModuleDisabled
}

func invalidRequest(req PortabilityRequest) PortabilityOutcome {
	out := baseOutcome(PortabilityInvalidRequest, PortabilityCoverageUnverified, outcomeMessage(PortabilityInvalidRequest))
	if domain.ValidModuleID(req.ModuleID) {
		out.ModuleID = req.ModuleID
	}
	if req.Role == PortabilityExporter || req.Role == PortabilityImporter {
		out.Role = req.Role
	}
	return out
}

func partialOutcome(req PortabilityRequest, code, detail string, gaps []string) PortabilityOutcome {
	out := baseOutcome(code, PortabilityCoveragePartial, outcomeMessage(code))
	out.ModuleID = req.ModuleID
	out.Role = req.Role
	out.Installation = req.Installation
	out.Detail = detail
	out.Gaps = gaps
	return out
}

func cancelledOutcome(req PortabilityRequest) PortabilityOutcome {
	out := baseOutcome(PortabilityCancelled, PortabilityCoverageUnverified, outcomeMessage(PortabilityCancelled))
	if domain.ValidModuleID(req.ModuleID) {
		out.ModuleID = req.ModuleID
	}
	if req.Role == PortabilityExporter || req.Role == PortabilityImporter {
		out.Role = req.Role
	}
	return out
}

func baseOutcome(code, coverage, message string) PortabilityOutcome {
	return PortabilityOutcome{
		Contract:              PortabilityContract,
		Code:                  code,
		Message:               message,
		Coverage:              coverage,
		AuthorizesRecords:     false,
		AuthorizesFiles:       false,
		RequiresMatterWalls:   true,
		RequiresAdminApproval: true,
		Internal:              true,
	}
}

func declarationErr(path, message string) *PortabilityError {
	return &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path, Message: message}
}

func outcomeMessage(code string) string {
	switch code {
	case PortabilityUnsupported:
		return "The module has no usable capability for the requested data."
	case PortabilityDisabled:
		return "The module or its capability is disabled, so it was not called."
	case PortabilityVersionIncompatible:
		return "The capability or schema version does not match this archive."
	case PortabilityCancelled:
		return "Negotiation was cancelled before it finished."
	case PortabilityInvalidDeclaration:
		return "The portability declaration is not valid."
	case PortabilityInvalidRequest:
		return "The portability request is not valid."
	case PortabilityValidationFailed:
		return "The capability call did not finish."
	default:
		return "The portability call did not finish."
	}
}
