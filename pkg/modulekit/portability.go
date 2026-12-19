// Portability names are the module kit's public face of internal/modules/portability.
// That package is the only parser. These wrappers do not read a declaration again.
package modulekit

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/modules/portability"
)

const (
	// PortabilityContract is the versioned capability contract this kit implements.
	PortabilityContract = portability.PortabilityContract
	// PortabilityFormat is the portable archive format a v1 capability can negotiate.
	PortabilityFormat = portability.PortabilityFormat
	// PortabilityFormatVersion is the archive format version a v1 capability accepts.
	PortabilityFormatVersion = portability.PortabilityFormatVersion
	// PortabilityCapabilityVersion is the capability version this kit can mark ready.
	PortabilityCapabilityVersion = portability.PortabilityCapabilityVersion
	// PortabilitySchemaVersion is the entity schema major version this kit can mark ready.
	PortabilitySchemaVersion = portability.PortabilitySchemaVersion

	// PortabilityExporter and PortabilityImporter are the opt-in roles.
	PortabilityExporter = portability.PortabilityExporter
	PortabilityImporter = portability.PortabilityImporter

	// PortabilityScopeFirm and PortabilityScopeMatter are the scopes a capability can name.
	PortabilityScopeFirm   = portability.PortabilityScopeFirm
	PortabilityScopeMatter = portability.PortabilityScopeMatter

	// Installation states come from the caller's trusted inventory.
	// Empty is not enabled. This kit does not discover installation state.
	PortabilityInstalled      = portability.PortabilityInstalled
	PortabilityModuleDisabled = portability.PortabilityModuleDisabled
	PortabilityModuleRetained = portability.PortabilityModuleRetained

	// Outcome codes. Match on these, never on message text.
	PortabilityReady               = portability.PortabilityReady
	PortabilityUnsupported         = portability.PortabilityUnsupported
	PortabilityDisabled            = portability.PortabilityDisabled
	PortabilityVersionIncompatible = portability.PortabilityVersionIncompatible
	PortabilityCancelled           = portability.PortabilityCancelled
	PortabilityInvalidDeclaration  = portability.PortabilityInvalidDeclaration
	PortabilityInvalidRequest      = portability.PortabilityInvalidRequest
	PortabilityValidationFailed    = portability.PortabilityValidationFailed

	// Coverage is an internal negotiation signal. It is never archive completeness.
	PortabilityCoverageCompatible = portability.PortabilityCoverageCompatible
	PortabilityCoveragePartial    = portability.PortabilityCoveragePartial
	PortabilityCoverageUnverified = portability.PortabilityCoverageUnverified

	// Details distinguish outcomes that share a code.
	PortabilityDetailUndeclared         = portability.PortabilityDetailUndeclared
	PortabilityDetailScope              = portability.PortabilityDetailScope
	PortabilityDetailLimitation         = portability.PortabilityDetailLimitation
	PortabilityDetailSchemaMissing      = portability.PortabilityDetailSchemaMissing
	PortabilityDetailFormat             = portability.PortabilityDetailFormat
	PortabilityDetailCapabilityVersion  = portability.PortabilityDetailCapabilityVersion
	PortabilityDetailSchemaVersion      = portability.PortabilityDetailSchemaVersion
	PortabilityDetailSchemaPath         = portability.PortabilityDetailSchemaPath
	PortabilityDetailModuleDisabled     = portability.PortabilityDetailModuleDisabled
	PortabilityDetailModuleRetained     = portability.PortabilityDetailModuleRetained
	PortabilityDetailCapabilityDisabled = portability.PortabilityDetailCapabilityDisabled
)

type (
	// PortabilityError is a stable parse failure.
	PortabilityError = portability.PortabilityError
	// PortabilitySchema is one entity schema a capability can negotiate.
	PortabilitySchema = portability.PortabilitySchema
	// PortabilityCapability is one opt-in exporter or importer.
	PortabilityCapability = portability.PortabilityCapability
	// PortabilityDeclaration is a module's opt-in portability block.
	PortabilityDeclaration = portability.PortabilityDeclaration
	// PortabilityRequest is what the caller asks to negotiate.
	PortabilityRequest = portability.PortabilityRequest
	// PortabilityOutcome is an internal negotiation result.
	PortabilityOutcome = portability.PortabilityOutcome
	// PortabilityValidator is an optional callback for a capability that already negotiated ready.
	PortabilityValidator = portability.PortabilityValidator
)

// ParsePortability reads an opt-in declaration.
// Empty input, whitespace, null, and an empty object are a module that did not opt in.
func ParsePortability(data []byte) (*PortabilityDeclaration, error) {
	return portability.ParsePortability(data)
}

// ValidatePortability negotiates one capability. It calls validate only when the
// outcome would be ready. A nil callback is negotiation only.
func ValidatePortability(ctx context.Context, doc *PortabilityDeclaration, req PortabilityRequest, validate PortabilityValidator) PortabilityOutcome {
	return portability.ValidatePortability(ctx, doc, req, validate)
}
