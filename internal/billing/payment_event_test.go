package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type paymentEventErrorStore struct {
	Store
	err error
}

func (s paymentEventErrorStore) Get(context.Context, string, string, any) error { return s.err }

func TestCoreUpdate2GPaymentEventMissingOrForbidden(t *testing.T) {
	failure := errors.New("synthetic storage failure")
	for _, recordType := range []string{"payment", "payment_refund", "processor_initialization"} {
		for _, err := range []error{ErrNotFound, domain.NotFound("record"), domain.Forbidden("record"), failure} {
			t.Run(recordType+"/"+err.Error(), func(t *testing.T) {
				s := &Service{d: Deps{Store: paymentEventErrorStore{Store: NewMemory(), err: err}}}
				visible, got := s.PaymentEventReadable(context.Background(), domain.Principal{}, domain.Event{RecordType: recordType, RecordID: "missing"})
				if visible || (err == failure && !errors.Is(got, failure)) || (err != failure && got != nil) {
					t.Fatalf("visible=%v error=%v for lookup error %v", visible, got, err)
				}
			})
		}
	}
}

// Every billing record type whose event summaries carry amounts is a payment event, and a
// bearer caller without payments:read reads none of them, before any lookup.
func TestMoneyRecordTypesArePaymentEvents(t *testing.T) {
	s := &Service{d: Deps{Store: paymentEventErrorStore{Store: NewMemory(), err: errors.New("no lookup expected")}}}
	bearer := domain.Principal{Source: domain.SourceService, ModuleID: "synthetic", Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"events:read"}}
	for _, recordType := range []string{"payment", "payment_refund", "processor_initialization", RecordPlan, RecordPlanOccurrence} {
		ev := domain.Event{RecordType: recordType, RecordID: "synthetic"}
		if !ev.PaymentEvent() {
			t.Fatalf("%s is not a payment event", recordType)
		}
		if visible, err := s.PaymentEventReadable(context.Background(), bearer, ev); visible || err != nil {
			t.Fatalf("%s: visible=%v error=%v without payments:read", recordType, visible, err)
		}
	}
}
