package modules

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestDropBooksEvent(t *testing.T) {
	matter := domain.ID("any-matter")
	s := &Service{d: Deps{
		BooksContactOK: func(_ context.Context, moduleID string, id domain.ID) (bool, error) {
			if moduleID == "" {
				t.Fatal("BooksContactOK needs the module id for an authenticated books reader")
			}
			return id != "hidden-contact", nil
		},
	}}
	cases := []struct {
		ev   domain.Event
		drop bool
	}{
		// Money events on any matter reach a books:read module.
		{domain.Event{Action: "invoice.sent", MatterID: matter}, false},
		{domain.Event{Action: "payment.completed", MatterID: matter}, false},
		{domain.Event{Action: "expense.created", MatterID: matter}, false},
		{domain.Event{Action: "trust.entry_posted", MatterID: matter}, false},
		{domain.Event{Action: "contact.updated", RecordID: "hidden-contact"}, true},
		{domain.Event{Action: "contact.updated", RecordID: "visible-contact"}, false},
		{domain.Event{Action: "matter.updated", MatterID: matter}, false},
	}
	for _, c := range cases {
		got, err := s.dropBooksEvent(context.Background(), "quickbooks", c.ev)
		if err != nil || got != c.drop {
			t.Fatalf("%s matter=%s record=%s: drop=%v err=%v want %v", c.ev.Action, c.ev.MatterID, c.ev.RecordID, got, err, c.drop)
		}
	}
}
