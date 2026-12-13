package billing

import (
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A processor module id follows the manifest module-id rule before anything else runs.
func TestInitiateProcessorPaymentRefusesBadModuleID(t *testing.T) {
	f := newFx(t)
	for _, id := range []string{"9pay", "pay-", "p", "Pay", "a" + strings.Repeat("b", 42)} {
		_, err := f.svc.InitiateProcessorPayment(f.ctx, f.staff, ProcessorInput{ProcessorModuleID: id, AmountCents: 1000})
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeValidation || api.Field != "processor_module_id" {
			t.Errorf("%q: %v", id, err)
		}
	}
}
