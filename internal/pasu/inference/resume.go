package inference

import "context"

// PinnedInput identifies an exact native record revision, never a path or
// copied content.
type PinnedInput struct {
	RecordID  string
	VersionID string
}

// Checkpoint is the inference-facing subset of persisted bot stage state.
// The bot service—not the caller or model—must resolve it from storage.
type Checkpoint struct {
	RunID            string
	StageID          string
	ScopeID          string
	ContractRevision string
	Inputs           []PinnedInput
	Previous         Key
}

// ResumeGrant binds a new request to a versioned stage and rechecks the
// persisted checkpoint and current authorization on every dispatch. verify
// belongs to the worker service. It must check the caller's stage/role grants,
// the scope and each pinned input, and whether the requested resume may use
// the proposed model. The gateway independently checks the actual route and
// evidence; this function cannot grant a route.
func ResumeGrant(checkpoint Checkpoint, next Key, class DataClass, verify func(context.Context, Checkpoint, Key, DataClass) error) (Request, func(context.Context, Key, DataClass) error, error) {
	if verify == nil || !opaque(checkpoint.RunID) || !opaque(checkpoint.StageID) || !opaque(checkpoint.ScopeID) ||
		!opaque(checkpoint.ContractRevision) || checkpoint.Previous.Operation != BotStage || next.Operation != BotStage ||
		(class != General && class != Protected) {
		return Request{}, nil, ErrDenied
	}
	checkpoint.Inputs = append([]PinnedInput(nil), checkpoint.Inputs...)
	for _, input := range checkpoint.Inputs {
		if !opaque(input.RecordID) || !opaque(input.VersionID) {
			return Request{}, nil, ErrDenied
		}
	}
	check := func(ctx context.Context, k Key, current DataClass) error {
		if k != next || current != class {
			return ErrDenied
		}
		return verify(ctx, checkpoint, k, current)
	}
	return Request{Primary: next, Class: class}, check, nil
}
