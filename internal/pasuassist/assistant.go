package pasuassist

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func (s *Service) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.Pool) }

func formatTime(us int64) string { return domain.FormatUTC(time.UnixMicro(us)) }

// clean trims and reports whether the value fits the bound without control
// characters, matching the native Pasu task text rules.
func clean(raw string, max int) (string, bool) {
	value := strings.TrimSpace(raw)
	if utf8.RuneCountInString(value) > max {
		return "", false
	}
	if !utf8.ValidString(value) || strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return "", false
	}
	return value, true
}

func idFor(field string, raw domain.ID) (domain.ID, error) {
	id, err := domain.ParseID(string(raw))
	if err != nil {
		return "", domain.Invalid(field, "expected a UUIDv7")
	}
	return id, nil
}

func (s *Service) record(ctx context.Context, p domain.Principal, entity string, id domain.ID, field, old, new string) error {
	_, err := s.Audit.Record(ctx, p, audit.Change{Entity: entity, EntityID: id, Field: field, Old: old, New: new})
	return err
}

// allowMatter applies the shared matter visibility rule; an office plan
// without a matter is visible to every staff caller, as native tasks are.
func (s *Service) allowMatter(ctx context.Context, p domain.Principal, id *domain.ID) error {
	if id == nil {
		return nil
	}
	return s.Access.VisibleMatter(ctx, p, *id)
}

func sameID(a, b *domain.ID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// dataClass classifies a plan for the inference registry: matter material is
// protected data; an office plan with no matter is general.
func dataClass(matter *domain.ID) inference.DataClass {
	if matter == nil {
		return inference.General
	}
	return inference.Protected
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimRight(string([]rune(s)[:max]), " \t\n")
}
