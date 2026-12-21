package portablerecon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Completeness values are explicit. Any other text, including an empty one,
// is unknown coverage and cannot reconcile.
const (
	CompletenessComplete = "complete"
	CompletenessPartial  = "partial"
	CompletenessUnknown  = "unknown"
)

// Control kinds. A movement total is the signed sum of effects in the period.
// A closing total is an ending balance and needs an explicit opening balance.
const (
	ControlMovement = "movement"
	ControlClosing  = "closing"
)

// Link proofs. Only verified proof lets a billing effect and a trust effect
// count as one amount.
const (
	ProofVerified   = "verified"
	ProofUnverified = "unverified"
	ProofConflict   = "conflict"
)

// Run statuses. Reconciled means every bucket matched and the run has no blocker.
const (
	StatusReconciled = "reconciled"
	StatusBlocked    = "blocked"
	StatusCancelled  = "cancelled"
)

// Streams distinguish trust effects from billing effects in the date list.
const (
	StreamTrust   = "trust"
	StreamBilling = "billing"
)

// Blocker codes are the only explanation the result carries. They are stable
// tokens, not sentences about a person or a firm.
const (
	CodeUnknownCompleteness = "unknown_completeness"
	CodePartialCompleteness = "partial_completeness"
	CodeBalanceMismatch     = "balance_mismatch"
	CodeMissingSourceLink   = "missing_source_link"
	CodeConflictingLink     = "conflicting_source_link"
	CodeUnverifiedLinkage   = "unverified_linkage"
	CodeUnverifiedOriginal  = "unverified_original"
	CodeAmountConflict      = "amount_conflict"
	CodeDuplicate           = "duplicate"
	CodeReplay              = "replay"
	CodeCurrencyMismatch    = "currency_mismatch"
	CodeInvalidCurrency     = "invalid_currency"
	CodeDateMismatch        = "date_mismatch"
	CodeCancelled           = "cancelled"
	CodeMissingOpening      = "missing_opening_balance"
	CodeMissingCurrency     = "missing_currency"
	CodeMissingRelationship = "missing_relationship"
	CodeMissingProvenance   = "missing_provenance"
	CodeMissingSourceID     = "missing_source_id"
	CodeInvalidSourceID     = "invalid_source_id"
	CodeOverflow            = "overflow"
	CodeInvalidAmount       = "invalid_amount"
	CodeBoundExceeded       = "bound_exceeded"
	CodeUnknownKind         = "unknown_kind"
	CodeSignMismatch        = "sign_mismatch"
	CodeMissingControl      = "missing_control"
	CodeInvalidControl      = "invalid_control"
	CodeMissingImportTime   = "missing_import_time"
	CodeUnmatchedEffect     = "unmatched_effect"
)

// Request is the normalized input. Every amount is already a signed base-10
// integer string of minor units. Limit is the caller's maximum count of trust
// effects, billing effects, statements, controls, and links together. This
// package has no firm default for it.
type Request struct {
	ImportAt     time.Time       `json:"import_at"`
	Limit        int             `json:"limit"`
	Cancelled    bool            `json:"cancelled"`
	Completeness string          `json:"completeness"`
	Effects      []TrustEffect   `json:"effects"`
	Billing      []BillingEffect `json:"billing"`
	Links        []Link          `json:"links"`
	Statements   []Statement     `json:"statements"`
	Controls     []Control       `json:"controls"`
}

// TrustEffect is one staged trust movement. EffectiveOn is the source
// effective date. Description and names are not accepted.
type TrustEffect struct {
	SourceSystem         string `json:"source_system"`
	Dataset              string `json:"dataset"`
	SourceID             string `json:"source_id"`
	Kind                 string `json:"kind"`
	AmountMinor          string `json:"amount_minor"`
	Currency             string `json:"currency"`
	AccountID            string `json:"account_id"`
	ClientID             string `json:"client_id"`
	MatterID             string `json:"matter_id"`
	EffectiveOn          string `json:"effective_on"`
	ReversesSourceSystem string `json:"reverses_source_system,omitempty"`
	ReversesDataset      string `json:"reverses_dataset,omitempty"`
	ReversesSourceID     string `json:"reverses_source_id,omitempty"`
	Replay               bool   `json:"replay,omitempty"`
}

// BillingEffect is a staged billing movement that may pair with a trust effect.
// Kind is payment for a trust deposit, trust_application or flat_fee_credit for
// a transfer to operating, refund, or reversal. Amounts use the trust direction.
// For a refund or reversal, the adapter resolves the original's trust identity
// from independent source evidence. The paired trust row must name that same
// original. Other kinds leave these references empty.
type BillingEffect struct {
	SourceSystem         string `json:"source_system"`
	Dataset              string `json:"dataset"`
	SourceID             string `json:"source_id"`
	Kind                 string `json:"kind"`
	AmountMinor          string `json:"amount_minor"`
	Currency             string `json:"currency"`
	AccountID            string `json:"account_id"`
	ClientID             string `json:"client_id"`
	MatterID             string `json:"matter_id"`
	EffectiveOn          string `json:"effective_on"`
	ReversesSourceSystem string `json:"reverses_source_system,omitempty"`
	ReversesDataset      string `json:"reverses_dataset,omitempty"`
	ReversesSourceID     string `json:"reverses_source_id,omitempty"`
	Replay               bool   `json:"replay,omitempty"`
}

// Link is an explicit relationship between one trust effect and one billing
// effect. Matching amounts do not create a link.
type Link struct {
	TrustSourceID   string `json:"trust_source_id"`
	BillingSourceID string `json:"billing_source_id"`
	Proof           string `json:"proof"`
}

// Statement is a source statement balance for one currency, account, client,
// matter, and effective period. OpeningMinor empty means the opening balance
// was not provided.
type Statement struct {
	SourceID     string `json:"source_id"`
	Currency     string `json:"currency"`
	AccountID    string `json:"account_id"`
	ClientID     string `json:"client_id"`
	MatterID     string `json:"matter_id"`
	PeriodStart  string `json:"period_start"`
	PeriodEnd    string `json:"period_end"`
	StatementOn  string `json:"statement_on"`
	BalanceMinor string `json:"balance_minor"`
	OpeningMinor string `json:"opening_minor,omitempty"`
}

// Control is an independently provided total for the same bucket key as a statement.
type Control struct {
	SourceID     string `json:"source_id"`
	Currency     string `json:"currency"`
	AccountID    string `json:"account_id"`
	ClientID     string `json:"client_id"`
	MatterID     string `json:"matter_id"`
	PeriodStart  string `json:"period_start"`
	PeriodEnd    string `json:"period_end"`
	Kind         string `json:"kind"`
	AmountMinor  string `json:"amount_minor"`
	OpeningMinor string `json:"opening_minor,omitempty"`
}

// Result is the deterministic preview. It lists blocker codes and ids, not narrative text.
type Result struct {
	Status   string    `json:"status"`
	ImportAt time.Time `json:"import_at"`
	Buckets  []Bucket  `json:"buckets"`
	Blockers []Blocker `json:"blockers"`
	Dates    []Dated   `json:"dates"`
}

// Bucket is one currency, account, client, matter, and effective period.
type Bucket struct {
	Currency                 string   `json:"currency"`
	AccountID                string   `json:"account_id"`
	ClientID                 string   `json:"client_id"`
	MatterID                 string   `json:"matter_id"`
	PeriodStart              string   `json:"period_start"`
	PeriodEnd                string   `json:"period_end"`
	CountedMinor             string   `json:"counted_minor,omitempty"`
	OpeningMinor             string   `json:"opening_minor,omitempty"`
	StatementID              string   `json:"statement_id,omitempty"`
	StatementMinor           string   `json:"statement_minor,omitempty"`
	StatementDifferenceMinor string   `json:"statement_difference_minor,omitempty"`
	MovementControlID        string   `json:"movement_control_id,omitempty"`
	MovementMinor            string   `json:"movement_minor,omitempty"`
	MovementDifferenceMinor  string   `json:"movement_difference_minor,omitempty"`
	ClosingControlID         string   `json:"closing_control_id,omitempty"`
	ClosingMinor             string   `json:"closing_minor,omitempty"`
	ClosingDifferenceMinor   string   `json:"closing_difference_minor,omitempty"`
	CountedTrustIDs          []string `json:"counted_trust_ids"`
	StagedTrustIDs           []string `json:"staged_trust_ids"`
	StagedBillingIDs         []string `json:"staged_billing_ids"`
	PairedBillingIDs         []string `json:"paired_billing_ids"`
	Reconciled               bool     `json:"reconciled"`
}

// Blocker attributes a code to source ids from the input.
type Blocker struct {
	Code      string   `json:"code"`
	SourceIDs []string `json:"source_ids"`
}

// Dated keeps a source effective date beside the import timestamp.
type Dated struct {
	Stream      string    `json:"stream"`
	SourceID    string    `json:"source_id"`
	EffectiveOn string    `json:"effective_on"`
	ImportAt    time.Time `json:"import_at"`
}

// DecodeRequest reads one JSON object into a Request. Duplicate keys, trailing
// values, and fields the contract does not define are refused.
func DecodeRequest(r io.Reader) (Request, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return Request{}, err
	}
	if err := oneJSONValue(body); err != nil {
		return Request{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	return req, nil
}

func oneJSONValue(body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return errors.New("empty JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := consume(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

func consume(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return consumeObject(dec)
	case '[':
		return consumeArray(dec)
	default:
		return errors.New("invalid JSON delimiter")
	}
}

func consumeObject(dec *json.Decoder) error {
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("invalid JSON field name")
		}
		// Request fields use lowercase ASCII. Check the spelling before Go's
		// decoder can match a noncanonical name to a struct field.
		if !canonicalFieldName(key) {
			return fmt.Errorf("invalid JSON field name %q", key)
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON field %s", key)
		}
		seen[key] = true
		if err := consume(dec); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('}') {
		return errors.New("JSON object did not close")
	}
	return nil
}

func canonicalFieldName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' {
			return false
		}
	}
	return true
}

func consumeArray(dec *json.Decoder) error {
	for dec.More() {
		if err := consume(dec); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim(']') {
		return errors.New("JSON array did not close")
	}
	return nil
}

func blank(s string) bool { return s == "" }

func padded(s string) bool { return strings.TrimSpace(s) != s }
