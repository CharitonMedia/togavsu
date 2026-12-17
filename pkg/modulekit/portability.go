// Portability is the opt-in module import/export contract (module.portability.v1).
// A module that never declares it keeps working. A declaration names the
// exporter or importer schemas a module can validate. It does not authorize
// records or files, and it does not satisfy matter walls or administrator approval.
package modulekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	// PortabilityContract is the versioned capability contract this kit implements.
	PortabilityContract = "module.portability.v1"
	// PortabilityFormat is the portable archive format a v1 capability can validate.
	PortabilityFormat = "togavsu-portable-data"
	// PortabilityFormatVersion is the archive format version a v1 capability accepts.
	PortabilityFormatVersion = 1
	// PortabilityCapabilityVersion is the capability version this kit can mark ready.
	PortabilityCapabilityVersion = 1
	// PortabilitySchemaVersion is the entity schema major version this kit can mark ready.
	PortabilitySchemaVersion = 1

	// PortabilityExporter and PortabilityImporter are the opt-in roles.
	PortabilityExporter = "exporter"
	PortabilityImporter = "importer"

	// PortabilityScopeFirm and PortabilityScopeMatter are the scopes a capability can name.
	PortabilityScopeFirm   = "firm"
	PortabilityScopeMatter = "matter"

	// Installation states the caller reports. Empty means the module is installed and enabled.
	// This kit does not discover installation state.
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

	// Coverage is how far this call got. It is never "complete".
	PortabilityCoverageCompatible = "compatible"
	PortabilityCoverageValidated  = "validated"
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
	PortabilityDetailValidator          = "validator"
)

const (
	portabilityMaxDeclaration = 1 << 20
	portabilityMaxRecordLine  = 1 << 20
	portabilityMaxSchemas     = 256
	portabilityMaxLimitations = 256
	// The same ID count the portable archive reader allows in one core stream.
	portabilityMaxMatterIDs = 256 << 10
)

// PortabilityError is a stable failure from parsing a declaration or from a validator.
// ValidatePortability does not copy Message into the outcome.
type PortabilityError struct {
	Code    string
	Path    string
	Message string
}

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

// PortabilitySchema is one entity schema a capability can validate.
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

// PortabilityRequest is what the caller asks to validate.
// MatterIDs are opaque. They are shown to the validator and never copied into the outcome.
// This request does not prove the caller may read those matters.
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

// PortabilityOutcome is the deterministic result of one negotiation or validation.
// AuthorizesRecords and AuthorizesFiles are always false.
// RequiresMatterWalls and RequiresAdminApproval are always true.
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
}

// PortabilityValidator validates one ready capability. It must return when ctx ends.
// A nil validator means the caller asked for schema negotiation only.
type PortabilityValidator func(ctx context.Context, doc PortabilityDeclaration, capability PortabilityCapability, req PortabilityRequest) error

type rawDeclaration struct {
	ModuleID      string          `json:"module_id"`
	ModuleVersion string          `json:"module_version"`
	Capabilities  []rawCapability `json:"capabilities"`
}

type rawCapability struct {
	Role              string              `json:"role"`
	CapabilityVersion int                 `json:"capability_version"`
	Enabled           *bool               `json:"enabled"`
	Scopes            []string            `json:"scopes"`
	Schemas           []PortabilitySchema `json:"schemas"`
	Limitations       []string            `json:"limitations"`
}

// ParsePortability reads an opt-in declaration.
// Empty input, whitespace, null, and an empty object are a module that did not opt in:
// they return a nil declaration and no error so an old module stays valid.
func ParsePortability(data []byte) (*PortabilityDeclaration, error) {
	if len(data) > portabilityMaxDeclaration {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Message: "declaration exceeds size limit"}
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if !utf8.Valid(trimmed) {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Message: "declaration must be UTF-8"}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var raw rawDeclaration
	if err := dec.Decode(&raw); err != nil {
		msg := "declaration is not valid JSON"
		if strings.Contains(err.Error(), "unknown field") {
			msg = "declaration has an unknown field"
		}
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Message: msg}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Message: "unexpected content after declaration"}
	}
	if raw.ModuleID == "" && raw.ModuleVersion == "" && len(raw.Capabilities) == 0 {
		return nil, nil
	}
	doc := &PortabilityDeclaration{
		ModuleID:      raw.ModuleID,
		ModuleVersion: raw.ModuleVersion,
		Capabilities:  make([]PortabilityCapability, 0, len(raw.Capabilities)),
	}
	for i, cap := range raw.Capabilities {
		path := "capabilities[" + strconv.Itoa(i) + "]"
		if cap.Enabled == nil {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".enabled", Message: "enabled is required"}
		}
		doc.Capabilities = append(doc.Capabilities, PortabilityCapability{
			Role:              cap.Role,
			CapabilityVersion: cap.CapabilityVersion,
			Enabled:           *cap.Enabled,
			Scopes:            cap.Scopes,
			Schemas:           cap.Schemas,
			Limitations:       cap.Limitations,
		})
	}
	normalized, err := normalizeDeclaration(doc)
	if err != nil {
		return nil, err
	}
	return normalized, nil
}

// ValidatePortability negotiates one capability and, when it is ready, calls validate.
// An already cancelled context returns before negotiation and does not call validate.
// The outcome never authorizes records or files.
func ValidatePortability(ctx context.Context, doc *PortabilityDeclaration, req PortabilityRequest, validate PortabilityValidator) PortabilityOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return cancelledOutcome(req)
	}
	outcome, normalized, capability, request := negotiatePortability(doc, req)
	if outcome.Code != PortabilityReady {
		return outcome
	}
	if validate == nil {
		return outcome
	}
	if ctx.Err() != nil {
		return cancelledOutcome(req)
	}
	err := validate(ctx, normalized, capability, request)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return cancelledOutcome(req)
	}
	if err == nil {
		outcome.Coverage = PortabilityCoverageValidated
		outcome.Message = "Validation finished. It does not authorize records or files."
		return outcome
	}
	var pe *PortabilityError
	if errors.As(err, &pe) {
		switch pe.Code {
		case PortabilityUnsupported, PortabilityDisabled, PortabilityVersionIncompatible:
			out := baseOutcome(pe.Code, PortabilityCoveragePartial, outcomeMessage(pe.Code))
			out.ModuleID = request.ModuleID
			out.Role = request.Role
			out.Installation = request.Installation
			out.Detail = PortabilityDetailValidator
			return out
		}
	}
	out := baseOutcome(PortabilityValidationFailed, PortabilityCoverageUnverified, outcomeMessage(PortabilityValidationFailed))
	out.ModuleID = request.ModuleID
	out.Role = request.Role
	out.Installation = request.Installation
	return out
}

// ValidatePortabilityRecord checks one synthetic JSONL record's structure:
// UTF-8, one JSON object, unique top-level keys, and a nonempty string id.
// It does not apply JSON Schema keywords, look for credentials, or authorize the record.
func ValidatePortabilityRecord(ctx context.Context, line []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(line) > portabilityMaxRecordLine {
		return &PortabilityError{Code: PortabilityValidationFailed, Message: "record exceeds size limit"}
	}
	if !utf8.Valid(line) {
		return &PortabilityError{Code: PortabilityValidationFailed, Message: "record must be UTF-8"}
	}
	fields, err := portabilityObject(line)
	if err != nil {
		return err
	}
	raw, ok := fields["id"]
	if !ok {
		return &PortabilityError{Code: PortabilityValidationFailed, Message: "record id must be a nonempty string"}
	}
	var id string
	if err := json.Unmarshal(raw, &id); err != nil || strings.TrimSpace(id) == "" {
		return &PortabilityError{Code: PortabilityValidationFailed, Message: "record id must be a nonempty string"}
	}
	return nil
}

func negotiatePortability(doc *PortabilityDeclaration, req PortabilityRequest) (PortabilityOutcome, PortabilityDeclaration, PortabilityCapability, PortabilityRequest) {
	installation, ok := normalizeInstallation(req.Installation)
	if !ok || !validRequest(req) {
		out := baseOutcome(PortabilityInvalidRequest, PortabilityCoverageUnverified, outcomeMessage(PortabilityInvalidRequest))
		if domain.ValidModuleID(req.ModuleID) {
			out.ModuleID = req.ModuleID
		}
		if req.Role == PortabilityExporter || req.Role == PortabilityImporter {
			out.Role = req.Role
		}
		return out, PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
	}
	req.Installation = installation
	request := cloneRequest(req)
	var normalized PortabilityDeclaration
	if doc != nil {
		var err *PortabilityError
		checked, err := normalizeDeclaration(doc)
		if err != nil {
			out := baseOutcome(PortabilityInvalidDeclaration, PortabilityCoverageUnverified, outcomeMessage(PortabilityInvalidDeclaration))
			out.ModuleID = request.ModuleID
			out.Role = request.Role
			return out, PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
		}
		if checked.ModuleID != request.ModuleID {
			out := baseOutcome(PortabilityInvalidRequest, PortabilityCoverageUnverified, outcomeMessage(PortabilityInvalidRequest))
			out.ModuleID = request.ModuleID
			out.Role = request.Role
			return out, PortabilityDeclaration{}, PortabilityCapability{}, PortabilityRequest{}
		}
		normalized = *checked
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
	out := baseOutcome(PortabilityReady, PortabilityCoverageCompatible, "The capability matches this archive version. Records were not validated. A match does not authorize records or files.")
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
	case len(version) > 0:
		return PortabilityVersionIncompatible, PortabilityDetailSchemaVersion, sortedCopy(version)
	case len(path) > 0:
		return PortabilityVersionIncompatible, PortabilityDetailSchemaPath, sortedCopy(path)
	case len(blocked) > 0:
		return PortabilityUnsupported, PortabilityDetailLimitation, sortedCopy(append(blocked, missing...))
	case len(missing) > 0:
		return PortabilityUnsupported, PortabilityDetailSchemaMissing, sortedCopy(missing)
	default:
		return "", "", nil
	}
}

func normalizeDeclaration(doc *PortabilityDeclaration) (*PortabilityDeclaration, *PortabilityError) {
	if doc == nil {
		return nil, nil
	}
	if !domain.ValidModuleID(doc.ModuleID) {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: "module_id", Message: "module id must be a lower-case slug"}
	}
	if !validModuleVersion(doc.ModuleVersion) {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: "module_version", Message: "module version is not valid"}
	}
	if len(doc.Capabilities) > 2 {
		return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: "capabilities", Message: "a module declares at most one exporter and one importer"}
	}
	out := *doc
	out.Capabilities = slices.Clone(doc.Capabilities)
	for i := range out.Capabilities {
		cap := out.Capabilities[i]
		path := "capabilities[" + strconv.Itoa(i) + "]"
		if cap.Role != PortabilityExporter && cap.Role != PortabilityImporter {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".role", Message: "role must be exporter or importer"}
		}
		if cap.CapabilityVersion < 1 {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".capability_version", Message: "capability version must be at least 1"}
		}
		if len(cap.Scopes) == 0 || len(cap.Scopes) > 2 {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".scopes", Message: "scopes must list firm, matter, or both"}
		}
		cap.Scopes = sortedCopy(cap.Scopes)
		if duplicated(cap.Scopes) || !validScopes(cap.Scopes) {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".scopes", Message: "scopes must list firm, matter, or both"}
		}
		if len(cap.Schemas) == 0 || len(cap.Schemas) > portabilityMaxSchemas {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".schemas", Message: "schemas must name at least one entity"}
		}
		if len(cap.Limitations) > portabilityMaxLimitations {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".limitations", Message: "limitations exceed the declaration limit"}
		}
		cap.Schemas = slices.Clone(cap.Schemas)
		slices.SortFunc(cap.Schemas, func(a, b PortabilitySchema) int { return strings.Compare(a.Entity, b.Entity) })
		seen := map[string]bool{}
		for j := range cap.Schemas {
			schema := cap.Schemas[j]
			spath := path + ".schemas[" + strconv.Itoa(j) + "]"
			if schema.SchemaVersion < 1 {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: spath + ".schema_version", Message: "schema version must be at least 1"}
			}
			canonical, err := canonicalSchemaPathFor(doc.ModuleID, schema.Entity, true)
			if err != nil {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: spath + ".entity", Message: err.Error()}
			}
			if schema.Path != "" && schema.Path != canonical {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: spath + ".path", Message: "path must be the canonical schema member"}
			}
			schema.Path = canonical
			if seen[schema.Entity] {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: spath + ".entity", Message: "duplicate schema entity"}
			}
			seen[schema.Entity] = true
			cap.Schemas[j] = schema
		}
		cap.Limitations = sortedCopy(cap.Limitations)
		if duplicated(cap.Limitations) {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".limitations", Message: "duplicate limitation"}
		}
		for _, entity := range cap.Limitations {
			if _, err := canonicalSchemaPathFor(doc.ModuleID, entity, true); err != nil {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".limitations", Message: "limitation must name this module's entity"}
			}
			if seen[entity] {
				return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: path + ".limitations", Message: "limitation repeats a declared schema"}
			}
		}
		out.Capabilities[i] = cap
	}
	slices.SortFunc(out.Capabilities, func(a, b PortabilityCapability) int { return strings.Compare(a.Role, b.Role) })
	for i := 1; i < len(out.Capabilities); i++ {
		if out.Capabilities[i].Role == out.Capabilities[i-1].Role {
			return nil, &PortabilityError{Code: PortabilityInvalidDeclaration, Path: "capabilities", Message: "duplicate role"}
		}
	}
	return &out, nil
}

func validRequest(req PortabilityRequest) bool {
	if !domain.ValidModuleID(req.ModuleID) || (req.Role != PortabilityExporter && req.Role != PortabilityImporter) {
		return false
	}
	if req.CapabilityVersion < 1 || req.Format == "" || req.FormatVersion < 1 {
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
		if schema.SchemaVersion < 1 || seen[schema.Entity] {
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

func normalizeInstallation(installation string) (string, bool) {
	if installation == "" {
		return PortabilityInstalled, true
	}
	switch installation {
	case PortabilityInstalled, PortabilityModuleDisabled, PortabilityModuleRetained:
		return installation, true
	default:
		return "", false
	}
}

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
	if len(name) < 1 || len(name) > 63 {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && ((r >= '0' && r <= '9') || r == '_'):
		default:
			return false
		}
	}
	return true
}

func validModuleVersion(version string) bool {
	if len(version) < 1 || len(version) > 64 {
		return false
	}
	for i, r := range version {
		switch {
		case r >= '0' && r <= '9', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case i > 0 && (r == '.' || r == '_' || r == '+' || r == '-'):
		default:
			return false
		}
	}
	return true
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
	if id == "" || len(id) > 128 || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func duplicated(sorted []string) bool {
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return true
		}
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

// portabilityObject reads one JSON object with unique top-level keys, the same
// structural rule the portable archive reader uses for a record line.
func portabilityObject(line []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "record must be a JSON object"}
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "record must be a JSON object"}
		}
		name, ok := token.(string)
		if !ok {
			return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "record must be a JSON object"}
		}
		if _, exists := fields[name]; exists {
			return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "duplicate record field"}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "record field is not valid JSON"}
		}
		fields[name] = value
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "record must be a JSON object"}
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, &PortabilityError{Code: PortabilityValidationFailed, Message: "unexpected content after record"}
	}
	return fields, nil
}

func installationDetail(installation string) string {
	if installation == PortabilityModuleRetained {
		return PortabilityDetailModuleRetained
	}
	return PortabilityDetailModuleDisabled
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
	}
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
		return "Validation was cancelled before it finished."
	case PortabilityInvalidDeclaration:
		return "The portability declaration is not valid."
	case PortabilityInvalidRequest:
		return "The portability request is not valid."
	case PortabilityValidationFailed:
		return "Validation failed."
	default:
		return "The portability call did not finish."
	}
}
