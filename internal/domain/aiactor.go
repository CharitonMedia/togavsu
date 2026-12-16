package domain

import "context"

type aiActorKey struct{}

// WithAIActor records who asked for a model call. The AI log reads it back.
func WithAIActor(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, aiActorKey{}, p)
}

// AIActor is the principal WithAIActor stored, when this request has one.
func AIActor(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(aiActorKey{}).(Principal)
	return p, ok
}

// ModuleInference reports a module or service caller. Core PRD 8.7 requires
// ai:use before that caller may run a model.
func ModuleInference(p Principal) bool {
	return p.ModuleID != "" || p.Source == SourceService || p.Source == SourceModule
}

// AllowsAI reports whether this caller may run a model. A staff session may.
// A module or service caller needs ai:use.
func AllowsAI(p Principal) bool {
	if !ModuleInference(p) {
		return true
	}
	for _, scope := range p.Scopes {
		if scope == "ai:use" {
			return true
		}
	}
	return false
}
