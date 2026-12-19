package portablerecon

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// decimalBase is the base-10 width of a minor-unit integer. oneCount is the
// single-row count. Neither is a firm setting.
const (
	decimalBase = len("0123456789")
	oneCount    = len("*")
)

func parseMinor(raw string) (domain.Cents, error) {
	if raw == "" || padded(raw) {
		return 0, domain.ErrMoney
	}
	if raw == strconv.FormatInt(math.MinInt64, decimalBase) {
		return domain.Cents(math.MinInt64), nil
	}
	neg := false
	digits := raw
	switch {
	case strings.HasPrefix(digits, "-"):
		neg = true
		digits = strings.TrimPrefix(digits, "-")
	case strings.HasPrefix(digits, "+"):
		digits = strings.TrimPrefix(digits, "+")
	}
	if digits == "" {
		return 0, domain.ErrMoney
	}
	var n int64
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, domain.ErrMoney
		}
		d := int64(r - '0')
		if n > (math.MaxInt64-d)/int64(decimalBase) {
			return 0, domain.ErrOverflow
		}
		n = n*int64(decimalBase) + d
	}
	if neg {
		n = -n
	}
	return domain.Cents(n), nil
}

func formatMinor(c domain.Cents) string {
	return strconv.FormatInt(int64(c), decimalBase)
}

func negate(c domain.Cents) (domain.Cents, error) {
	var zero domain.Cents
	return zero.Sub(c)
}

func magnitude(c domain.Cents) (domain.Cents, error) {
	var zero domain.Cents
	if c < zero {
		return zero.Sub(c)
	}
	return c, nil
}

func canonicalCurrency(s string) bool {
	if len(s) != isoCurrencyLetters {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

const isoCurrencyLetters = len("USD")

func canonicalDate(s string) bool {
	parsed, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return false
	}
	return parsed.Format(time.DateOnly) == s
}

// kindSignOK applies the trust ledger sign rules. Deposits are credits.
// Withdrawals, transfers to operating, and refunds are debits. Adjustments
// and reversals are nonzero signed amounts. The caller checks a reversal
// against its original separately.
func kindSignOK(kind string, amount domain.Cents) bool {
	var zero domain.Cents
	switch kind {
	case trust.TypeDeposit:
		return amount > zero
	case trust.TypeWithdrawal, trust.TypeTransfer, trust.TypeRefund:
		return amount < zero
	case trust.TypeAdjustment, trust.TypeReversal:
		return amount != zero
	default:
		return false
	}
}

func billingTrustKind(kind string) string {
	switch kind {
	case "payment":
		return trust.TypeDeposit
	case "trust_application", "flat_fee_credit":
		return trust.TypeTransfer
	case "refund":
		return trust.TypeRefund
	case "reversal":
		return trust.TypeReversal
	default:
		return ""
	}
}

func knownTrustKind(kind string) bool {
	switch kind {
	case trust.TypeDeposit, trust.TypeWithdrawal, trust.TypeTransfer, trust.TypeRefund, trust.TypeAdjustment, trust.TypeReversal:
		return true
	default:
		return false
	}
}

func credit(amount domain.Cents) bool {
	var zero domain.Cents
	return amount > zero
}
