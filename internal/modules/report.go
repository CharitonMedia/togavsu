package modules

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"strings"
	"unicode/utf8"
)

// Report sends an admin's reason for an installed marketplace module to its source.
func (s *Service) Report(ctx context.Context, p domain.Principal, id, reason string) (map[string]any, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > marketplace.MaxNoteRunes() {
		return nil, invalid("reason", "Enter a short reason for the report.")
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Source != "marketplace" || (r.Status != StatusInstalled && r.Status != StatusDisabled) {
		return nil, domain.Conflict("Only a module installed from the marketplace can be reported.")
	}
	reporter, ok := s.d.Signing.(interface {
		ReportModule(context.Context, domain.Principal, string, string, string) (map[string]any, error)
	})
	if !ok {
		return nil, domain.Conflict("This install has no marketplace connection, so it can't send reports.")
	}
	answer, err := reporter.ReportModule(ctx, p, r.ID, r.Version, reason)
	if err != nil {
		return nil, err
	}
	if err := s.commit(ctx, func(ctx context.Context) error {
		if err := s.audit(ctx, p, id, "report", "", r.Version, reason); err != nil {
			return err
		}
		return s.event(ctx, p, "module.reported", id, "Reported "+r.Name+": "+reason, "")
	}); err != nil {
		return nil, err
	}
	return answer, nil
}
