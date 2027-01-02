package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const Redacted = "[redacted]"

const (
	decisionServiceKey = "doctender.laya_url"
	// Internal upgrade marker, not part of the admin settings catalog.
	legacyDecisionMarker = "doctender._legacy_laya_default"
	// Where a new firm is with the first-time setup page. Only setup writes it, so a firm
	// that was running before the page existed has none. Not part of the catalog either.
	firstSetupMarker = "firm._first_setup"
	// Which load of an old program's records is in this database. It lives in the
	// database so that restoring a backup from before the load takes it away too.
	moveInMarker = "firm._move_in"
)

const (
	KindString   = "string"
	KindInt      = "int"
	KindBool     = "bool"
	KindCents    = "cents"
	KindDuration = "duration"
	KindEnum     = "enum"
	KindJSON     = "json"
)

const (
	TabFirm       = "firm_profile"
	TabSecurity   = "security"
	TabPractice   = "practice"
	TabBilling    = "time_billing"
	TabPayments   = "payments"
	TabMigration  = "migration"
	TabTrust      = "trust"
	TabCalendar   = "calendar"
	TabFiles      = "files_storage"
	TabEditor     = "document_editor"
	TabDocTender  = "doc_tender"
	TabHome       = "home_screen"
	TabSearch     = "lists_search"
	TabMail       = "notifications_mail"
	TabAppearance = "appearance"
	TabAI         = "ai"
	// TabConnections is which outside services Pasu may use. It holds no settings.
	TabConnections = "connections"
	TabModules     = "modules"
	TabUpdates     = "updates"
	TabBackups     = "backups"
	TabAPI         = "agents_api"
)

var (
	ErrUnknown   = errors.New("settings: unknown key")
	ErrInvalid   = errors.New("settings: invalid value")
	ErrReadOnly  = errors.New("settings: read only")
	ErrActor     = errors.New("settings: actor required")
	ErrForbidden = errors.New("settings: admin role required")
)

// Definition is one registry entry: key, plain label, type, default, range, tab, and help.
type Definition struct {
	Key      string
	Label    string
	Kind     string
	Default  string
	Min      int64
	Max      int64
	HasMin   bool
	HasMax   bool
	Allowed  []string
	Tab      string
	Help     string
	Locked   bool
	Secret   bool
	Optional bool
	PRD      bool
	Special  string
	// CentsWhole marks a money setting stored as a whole number of cents ("17500" is
	// $175.00). Other money settings store a decimal amount ("175.00").
	CentsWhole bool
	// Suffix is shown after the field ("%", "days") when the value is a plain number.
	Suffix string
	// More is detail for the admin page's Advanced fold, beyond the one-line Help.
	More string
	// Placeholder is shown in an empty field, such as the format used when it is empty.
	Placeholder string
	// Group heads a set of settings inside a tab on the admin page, such as Connected
	// calendars on the Calendar tab. Empty is the tab's ungrouped settings.
	Group string
}

// Settings groups inside a tab (CORE-46).
const (
	GroupConnectedCalendars = "Connected calendars"
	GroupPasu               = "Pasu"
	GroupPaymentPlans       = "Payment plans and autopay"
	GroupBankReconciliation = "Bank import and reconciliation"
)

// Change is the audit record for one update or reset. Secret values are redacted.
// Role, Source, TokenID, and ModuleID are the caller's provenance, not a fixed system actor.
type Change struct {
	Key      string
	Old      string
	New      string
	Actor    domain.ID
	Role     string
	Source   domain.ActorSource
	TokenID  domain.ID
	ModuleID string
	At       time.Time
	Redacted bool
}

// Entry is a setting plus the value the next request will see.
type Entry struct {
	Definition
	Value      string
	Overridden bool
	SecretSet  bool
}

// Store persists overrides. A missing key means the registry default.
type Store interface {
	Get(ctx context.Context, key string) (value string, ok bool, err error)
	Put(ctx context.Context, key, value string, at time.Time, actor domain.ID) error
	Delete(ctx context.Context, key string) error
	// Transact runs fn atomically. A store mutation is visible only when fn returns nil and ctx is still active.
	Transact(ctx context.Context, fn func(tx Store) error) error
}

// ChangeLogger records a setting change in the same transaction as the value.
type ChangeLogger interface {
	LogChange(ctx context.Context, change Change) error
}

// Auditor records old and new values. Implementations must not expect secrets in the clear.
type Auditor interface {
	SettingChanged(ctx context.Context, change Change) error
}

// Registry reads and writes settings. Get always reads the store, so a change applies on the next request.
type Registry struct {
	store                    Store
	audit                    Auditor
	now                      func() time.Time
	byKey                    map[string]Definition
	ValidatePaymentProcessor func(context.Context, string) error
	OnChange                 func(context.Context, Change)
}

// New builds a registry. audit and store are required.
func New(store Store, audit Auditor) (*Registry, error) {
	return NewWithClock(store, audit, time.Now)
}

// NewWithClock is New with an injectable clock.
func NewWithClock(store Store, audit Auditor, now func() time.Time) (*Registry, error) {
	if store == nil || audit == nil || now == nil {
		return nil, errors.New("settings: store, auditor, and clock are required")
	}
	if err := ValidateCatalog(); err != nil {
		return nil, err
	}
	by := make(map[string]Definition, len(definitions))
	for _, def := range definitions {
		by[def.Key] = def
	}
	return &Registry{store: store, audit: audit, now: now, byKey: by}, nil
}

// Definitions returns a copy of the catalog.
func Definitions() []Definition {
	out := make([]Definition, len(definitions))
	copy(out, definitions)
	return out
}

// ValidateCatalog checks keys, labels, help, and that every default is a legal value.
func ValidateCatalog() error {
	seen := map[string]bool{}
	for _, def := range definitions {
		if def.Key == "" || seen[def.Key] {
			return fmt.Errorf("%w: duplicate or empty key %q", ErrInvalid, def.Key)
		}
		seen[def.Key] = true
		if def.Label == "" {
			return fmt.Errorf("%w: %s missing label", ErrInvalid, def.Key)
		}
		if def.Tab == "" || def.Help == "" || def.Kind == "" {
			return fmt.Errorf("%w: %s missing kind, tab, or help", ErrInvalid, def.Key)
		}
		if err := validate(def, def.Default); err != nil {
			return fmt.Errorf("%s default: %w", def.Key, err)
		}
	}
	return nil
}

// LabelOf returns the plain label for a setting key, or the key when unknown.
func LabelOf(key string) string {
	for _, def := range definitions {
		if def.Key == key {
			return def.Label
		}
	}
	return key
}

// MessageLabel names a setting in a message such as an error or a save notice. A
// label that reads only in its group on the admin page ("Read a note" under the
// module call limits) takes that group with it, so the message still says which
// setting it means.
func MessageLabel(key string) string {
	label := LabelOf(key)
	if strings.HasPrefix(key, serviceCallLimitPrefix) {
		return "per-minute limit for " + label
	}
	return label
}

// serviceCallLimitPrefix starts the key of each module call limit.
const serviceCallLimitPrefix = "modules.service_call_limit."

// UIError returns a short user-facing message for a settings mutation failure,
// naming the setting by its plain label. API handlers keep the registry error
// wording (which still names the key) so contract bodies stay unchanged.
func UIError(key string, err error) string {
	label := MessageLabel(key)
	switch {
	case errors.Is(err, ErrReadOnly):
		return label + " is read only"
	case errors.Is(err, ErrInvalid):
		if strings.Contains(err.Error(), consultFeeMessage) {
			return consultFeeMessage
		}
		reason := strings.TrimSpace(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
		if reason == "" || reason == key {
			return "That value is not allowed for " + label + "."
		}
		if strings.HasPrefix(reason, key) {
			rest := strings.TrimSpace(strings.TrimPrefix(reason, key))
			if rest == "" {
				return "That value is not allowed for " + label + "."
			}
			return "invalid value: " + label + " " + rest
		}
		// Domain specials (naming_pattern, model_prices, …) wrap reasons without the
		// key; keep that hint so the admin still sees what to fix.
		return "That value is not allowed for " + label + ": " + reason + "."
	default:
		return err.Error()
	}
}

// Get returns the stored value or the default.
func (r *Registry) Get(ctx context.Context, key string) (string, error) {
	def, err := r.definition(key)
	if err != nil {
		return "", err
	}
	return r.current(ctx, def)
}

// FirstSetup is the first-time setup page's record, "" for a firm that never had one.
func (r *Registry) FirstSetup(ctx context.Context) (string, error) {
	value, _, err := r.store.Get(ctx, firstSetupMarker)
	return value, err
}

// PutFirstSetup stores the first-time setup page's record. It says what the page has
// shown and what an admin took off its list, never firm data, so it isn't audited.
func (r *Registry) PutFirstSetup(ctx context.Context, value string, who domain.Principal) error {
	if !who.HasRole(domain.RoleAdmin) {
		return ErrForbidden
	}
	return r.store.Put(ctx, firstSetupMarker, value, r.now().UTC(), who.UserID)
}

// MoveIn is the record of the load that is in this database, "" when there is none.
func (r *Registry) MoveIn(ctx context.Context) (string, error) {
	value, _, err := r.store.Get(ctx, moveInMarker)
	return value, err
}

// PutMoveIn stores that record. It holds ids and times, never firm data, so it isn't
// audited; the records the load makes are.
func (r *Registry) PutMoveIn(ctx context.Context, value string, who domain.Principal) error {
	if !who.HasRole(domain.RoleAdmin) {
		return ErrForbidden
	}
	return r.store.Put(ctx, moveInMarker, value, r.now().UTC(), who.UserID)
}

// List returns every setting. Secret values are redacted.
func (r *Registry) List(ctx context.Context) ([]Entry, error) {
	out := make([]Entry, 0, len(definitions))
	for _, def := range definitions {
		value, err := r.current(ctx, def)
		if err != nil {
			return nil, err
		}
		over, ok, err := r.store.Get(ctx, def.Key)
		if err != nil {
			return nil, err
		}
		if demo.LockedSetting(def.Key) {
			def.Locked = true
		}
		entry := Entry{Definition: def, Value: value, Overridden: ok}
		if def.Key == decisionServiceKey {
			entry.Overridden = value != def.Default
		}
		if def.Secret {
			if value != "" {
				entry.SecretSet = true
			}
			entry.Value = redactedIfSecret(def, value)
			_ = over
		}
		out = append(out, entry)
	}
	return out, nil
}

// Set validates and stores a value, then audits the old and new values.
// who supplies the actor id, roles, and source written to the audit log.
// Only an admin may write. Any other principal returns before the store or the audit log changes.
// Saving practice.case_number_examples also derives and stores practice.case_number_patterns
// in the same transaction (one audit entry each).
func (r *Registry) Set(ctx context.Context, key, value string, who domain.Principal) (Change, error) {
	def, err := r.definition(key)
	if err != nil {
		return Change{}, err
	}
	if demo.LockedSetting(key) && !demo.IsSetup(ctx) {
		return Change{}, domain.Forbidden(demo.Locked)
	}
	if who.UserID.IsZero() {
		return Change{}, ErrActor
	}
	if !who.HasRole(domain.RoleAdmin) {
		return Change{}, ErrForbidden
	}
	value = normalize(def, value)
	if err := r.checkValue(ctx, def, value); err != nil {
		return Change{}, err
	}
	if key == keyCaseExamples {
		return r.setCaseExamples(ctx, def, value, who)
	}
	ch, err := r.persist(ctx, def, value, who)
	if err != nil {
		return Change{}, err
	}
	if r.OnChange != nil {
		r.OnChange(ctx, ch)
	}
	return ch, nil
}

// checkValue runs every check a new value must pass before it is written.
func (r *Registry) checkValue(ctx context.Context, def Definition, value string) error {
	if def.Locked && value != def.Default {
		return fmt.Errorf("%w: %s", ErrReadOnly, def.Key)
	}
	if err := validate(def, value); err != nil {
		return err
	}
	// A required setting is setup's completion mark (identity Ready); clearing it, by a
	// PATCH or a reset to its empty default, would send a finished install back to setup.
	if def.Special == "required" && strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalid, def.Key)
	}
	if def.Key == "payments.processor" && r.ValidatePaymentProcessor != nil {
		if err := r.ValidatePaymentProcessor(ctx, value); err != nil {
			return err
		}
	}
	return nil
}

// Update is one setting and the stored value SetMany writes to it.
type Update struct {
	Key   string
	Value string
}

// FieldErrors holds why each refused value in a SetMany call was refused, by key.
type FieldErrors map[string]error

func (f FieldErrors) Error() string {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ": " + f[k].Error()
	}
	return "settings: " + strings.Join(parts, "; ")
}

// pending is one checked update ready to write, with the patterns derived from
// case-number examples.
type pending struct {
	def      Definition
	value    string
	patterns *string
}

// prepare runs every check on a batch without writing: the checked updates, and why
// each refused one was refused.
func (r *Registry) prepare(ctx context.Context, updates []Update) ([]pending, FieldErrors, error) {
	errs := FieldErrors{}
	var todo []pending
	for _, u := range updates {
		def, err := r.definition(u.Key)
		if err != nil {
			errs[u.Key] = err
			continue
		}
		if demo.LockedSetting(u.Key) && !demo.IsSetup(ctx) {
			errs[u.Key] = domain.Forbidden(demo.Locked)
			continue
		}
		u.Value = normalize(def, u.Value)
		if err := r.checkValue(ctx, def, u.Value); err != nil {
			errs[u.Key] = err
			continue
		}
		p := pending{def: def, value: u.Value}
		if u.Key == keyCaseExamples {
			derived, err := DeriveCasePatterns(u.Value)
			if err != nil {
				errs[u.Key] = err
				continue
			}
			text := jsonText(derived)
			patDef, err := r.definition(keyCasePatterns)
			if err != nil {
				return nil, nil, err
			}
			if err := validate(patDef, text); err != nil {
				errs[u.Key] = err
				continue
			}
			p.patterns = &text
		}
		todo = append(todo, p)
	}
	return todo, errs, nil
}

// Check runs SetMany's checks on a batch and writes nothing. It returns FieldErrors
// naming each refused key, or nil when every value would be accepted.
func (r *Registry) Check(ctx context.Context, updates []Update) error {
	_, errs, err := r.prepare(ctx, updates)
	if err != nil {
		return err
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// SetMany checks every update first and writes none of them unless all pass; a refusal
// returns FieldErrors naming each refused key. The writes then commit in one transaction,
// and each changed value is audited with its old and new value, as Set does.
func (r *Registry) SetMany(ctx context.Context, updates []Update, who domain.Principal) ([]Change, error) {
	if who.UserID.IsZero() {
		return nil, ErrActor
	}
	if !who.HasRole(domain.RoleAdmin) {
		return nil, ErrForbidden
	}
	todo, errs, err := r.prepare(ctx, updates)
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, errs
	}
	var changes []Change
	err = r.store.Transact(ctx, func(tx Store) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		changes = changes[:0]
		for _, p := range todo {
			ch, changed, err := r.write(ctx, tx, p.def, p.value, who)
			if err != nil {
				return err
			}
			if changed {
				changes = append(changes, ch)
			}
			if p.patterns != nil {
				patDef, err := r.definition(keyCasePatterns)
				if err != nil {
					return err
				}
				pc, pChanged, err := r.write(ctx, tx, patDef, *p.patterns, who)
				if err != nil {
					return err
				}
				if pChanged {
					changes = append(changes, pc)
				}
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	// As with case-number examples, audit events follow the commit, so a failed batch
	// never leaves an audit event for a value that was never stored.
	for _, c := range changes {
		if err := r.audit.SettingChanged(ctx, c); err != nil {
			return nil, err
		}
	}
	if r.OnChange != nil {
		for _, c := range changes {
			r.OnChange(ctx, c)
		}
	}
	return changes, nil
}

// SameValue reports whether two stored values of a setting mean the same thing, so a
// form that sends a value back unchanged in another spelling ("12h" for "12h0m0s",
// "150" for "150.00", reordered JSON) is not saved as a change.
func SameValue(def Definition, a, b string) bool {
	if a == b {
		return true
	}
	switch def.Kind {
	case KindInt:
		x, errA := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
		y, errB := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
		return errA == nil && errB == nil && x == y
	case KindCents:
		x, okA := centsOf(def, a)
		y, okB := centsOf(def, b)
		return okA && okB && x == y
	case KindDuration:
		x, errA := time.ParseDuration(a)
		y, errB := time.ParseDuration(b)
		return errA == nil && errB == nil && x == y
	case KindJSON:
		var x, y any
		if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
			return false
		}
		return reflect.DeepEqual(x, y)
	}
	return false
}

// centsOf reads a stored money value as cents.
// normalize turns a value into the form the setting stores. A money setting kept in
// whole cents also takes a dollar amount with a decimal point, as it did before it was
// marked CentsWhole: "175.00" is stored as "17500". A whole number stays cents.
func normalize(def Definition, value string) string {
	v := strings.TrimSpace(value)
	if def.Special == "phone" {
		if phone, ok := domain.NormalizePhone(v); ok {
			return phone
		}
		return value
	}
	if def.Kind != KindCents || !def.CentsWhole || !strings.Contains(v, ".") {
		return value
	}
	c, err := domain.ParseCents(v)
	if err != nil {
		return value
	}
	return fmt.Sprint(int64(c))
}

func centsOf(def Definition, value string) (domain.Cents, bool) {
	value = strings.TrimSpace(value)
	if def.CentsWhole {
		n, err := strconv.ParseInt(value, 10, 64)
		return domain.Cents(n), err == nil
	}
	c, err := domain.ParseCents(value)
	return c, err == nil
}

// Reset restores the default and audits the change.
// Resetting practice.case_number_examples also restores the derived default patterns.
func (r *Registry) Reset(ctx context.Context, key string, who domain.Principal) (Change, error) {
	def, err := r.definition(key)
	if err != nil {
		return Change{}, err
	}
	return r.Set(ctx, key, def.Default, who)
}

func (r *Registry) setCaseExamples(ctx context.Context, def Definition, value string, who domain.Principal) (Change, error) {
	patterns, err := DeriveCasePatterns(value)
	if err != nil {
		return Change{}, err
	}
	patDef, err := r.definition(keyCasePatterns)
	if err != nil {
		return Change{}, err
	}
	patValue := jsonText(patterns)
	if err := validate(patDef, patValue); err != nil {
		return Change{}, err
	}
	// The two writes commit together. The external audit events are recorded only
	// after that commit, so a failed pair never leaves an audit event for a value
	// that was never stored.
	var change Change
	var audits []Change
	err = r.store.Transact(ctx, func(tx Store) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		audits = audits[:0]
		exChange, exChanged, err := r.write(ctx, tx, def, value, who)
		if err != nil {
			return err
		}
		patChange, patChanged, err := r.write(ctx, tx, patDef, patValue, who)
		if err != nil {
			return err
		}
		if exChanged {
			audits = append(audits, exChange)
		}
		if patChanged {
			audits = append(audits, patChange)
		}
		change = exChange
		return ctx.Err()
	})
	if err != nil {
		return Change{}, err
	}
	// The pair is committed. SQL stores have already recorded both durable audit
	// rows through ChangeLogger in that transaction. These external notifications
	// are best effort: try each one, log a failure, but never report committed
	// values as failed.
	for _, c := range audits {
		if err := r.audit.SettingChanged(ctx, c); err != nil {
			log.Printf("settings: audit notification for %s failed after the save committed: %v", c.Key, err)
		}
	}
	return change, nil
}

// writeOne applies one setting mutation inside an open store transaction and audits it.
func (r *Registry) writeOne(ctx context.Context, tx Store, def Definition, value string, who domain.Principal) (Change, error) {
	change, changed, err := r.write(ctx, tx, def, value, who)
	if err != nil || !changed {
		return change, err
	}
	if err := r.audit.SettingChanged(ctx, change); err != nil {
		return Change{}, err
	}
	return change, nil
}

// write applies one setting mutation inside an open store transaction and logs it
// to the transaction. It reports whether the value changed; it does not record the
// external audit event.
func (r *Registry) write(ctx context.Context, tx Store, def Definition, value string, who domain.Principal) (Change, bool, error) {
	current, err := currentValue(ctx, tx, def)
	if err != nil {
		return Change{}, false, err
	}
	at := r.now().UTC()
	change := Change{
		Key: def.Key, Actor: who.UserID, Role: formatRoles(who.Roles), Source: who.Source,
		TokenID: who.TokenID, ModuleID: who.ModuleID, At: at, Redacted: def.Secret,
	}
	change.Old = display(def, current)
	change.New = display(def, value)
	if value == current {
		return change, false, nil
	}
	// For the decision service, keep an explicit off value until every existing
	// install is beyond the older core that used Laya when the row was missing.
	if value == def.Default && def.Key != decisionServiceKey {
		if err := tx.Delete(ctx, def.Key); err != nil {
			return Change{}, false, err
		}
	} else if err := tx.Put(ctx, def.Key, value, at, who.UserID); err != nil {
		return Change{}, false, err
	}
	if logger, ok := tx.(ChangeLogger); ok {
		if err := logger.LogChange(ctx, change); err != nil {
			return Change{}, false, err
		}
	}
	return change, true, nil
}

func (r *Registry) definition(key string) (Definition, error) {
	def, ok := r.byKey[key]
	if !ok {
		return Definition{}, fmt.Errorf("%w: %s", ErrUnknown, key)
	}
	return def, nil
}

func (r *Registry) current(ctx context.Context, def Definition) (string, error) {
	if value, ok := demo.SettingValue(def.Key); ok {
		return value, nil
	}
	return currentValue(ctx, r.store, def)
}

func currentValue(ctx context.Context, store Store, def Definition) (string, error) {
	value, ok, err := store.Get(ctx, def.Key)
	if err != nil || ok {
		return value, err
	}
	if def.Key == decisionServiceKey {
		legacy, marked, err := store.Get(ctx, legacyDecisionMarker)
		if err != nil {
			return "", err
		}
		if marked && legacy == "true" {
			return "http://laya:8000", nil
		}
	}
	return def.Default, nil
}

func (r *Registry) persist(ctx context.Context, def Definition, value string, who domain.Principal) (Change, error) {
	var change Change
	err := r.store.Transact(ctx, func(tx Store) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ch, err := r.writeOne(ctx, tx, def, value, who)
		if err != nil {
			return err
		}
		change = ch
		return ctx.Err()
	})
	if err != nil {
		return Change{}, err
	}
	return change, nil
}

func formatRoles(roles []domain.Role) string {
	if len(roles) == 0 {
		return ""
	}
	parts := make([]string, len(roles))
	for i, role := range roles {
		parts[i] = string(role)
	}
	return strings.Join(parts, ",")
}

func display(def Definition, value string) string {
	if def.Secret {
		return Redacted
	}
	return value
}

func redactedIfSecret(def Definition, value string) string {
	if def.Secret && value != "" {
		return Redacted
	}
	return value
}

const consultFeeMessage = "Enter a fee in whole dollars of at least $1. To stop charging, turn off consultation fees."

func validate(def Definition, value string) error {
	if def.Special == "whole_dollars" {
		return validateSpecial(def, value)
	}
	if def.Optional && value == "" && def.Kind != KindBool {
		return nil
	}
	switch def.Kind {
	case KindBool:
		if value != "true" && value != "false" {
			return fmt.Errorf("%w: %s needs true or false", ErrInvalid, def.Key)
		}
	case KindInt:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		if def.HasMin && n < def.Min || def.HasMax && n > def.Max {
			return fmt.Errorf("%w: %s is outside the range this setting allows; try a value closer to the default", ErrInvalid, def.Key)
		}
	case KindCents:
		if def.Optional && value == "" {
			return nil
		}
		n, ok := centsOf(def, value)
		if !ok {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		if def.HasMin && int64(n) < def.Min || def.HasMax && int64(n) > def.Max {
			return fmt.Errorf("%w: %s is outside the range this setting allows; try a value closer to the default", ErrInvalid, def.Key)
		}
	case KindDuration:
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		if def.HasMin && int64(d) < def.Min || def.HasMax && int64(d) > def.Max {
			return fmt.Errorf("%w: %s is outside the range this setting allows; try a value closer to the default", ErrInvalid, def.Key)
		}
	case KindEnum:
		if !contains(def.Allowed, value) {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case KindJSON:
		if !json.Valid([]byte(value)) {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case KindString:
		if len(def.Allowed) > 0 && value != "" && !contains(def.Allowed, value) {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		if len(def.Allowed) > 0 && value == "" && !def.Optional {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	default:
		return fmt.Errorf("%w: %s kind", ErrInvalid, def.Key)
	}
	return validateSpecial(def, value)
}

func validateSpecial(def Definition, value string) error {
	if def.Optional && value == "" {
		return nil
	}
	switch def.Special {
	case "":
		return nil
	case "whole_dollars":
		n, ok := centsOf(def, value)
		if value == "" || !ok || n%100 != 0 || (def.HasMin && int64(n) < def.Min) || (def.HasMax && int64(n) > def.Max) {
			return fmt.Errorf("%w: %s", ErrInvalid, consultFeeMessage)
		}
	case "https_url":
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("%w: %s needs an address that starts with https://", ErrInvalid, def.Key)
		}
	case "required":
		// Empty until first-run setup stores it; Set refuses to clear it afterwards.
	case "registry_host":
		if !domain.ValidRegistryHost(value) {
			return fmt.Errorf("%w: %s needs a host and optional port, such as ghcr.io or registry.example.com:5000, with no https://, path, or login", ErrInvalid, def.Key)
		}
	case "internal_url":
		if !InternalAddress(value) {
			return fmt.Errorf("%w: %s must be a service inside this install, such as http://laya:8000, or an https address on the firm's network", ErrInvalid, def.Key)
		}
	case "naming_pattern":
		if err := domain.ValidateNamingPattern(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
	case "time_of_day":
		if !timeOfDay.MatchString(value) {
			return fmt.Errorf("%w: %s needs a 24-hour time, such as 07:00", ErrInvalid, def.Key)
		}
	case "event_kinds":
		for _, part := range strings.Split(value, ",") {
			switch strings.TrimSpace(part) {
			case "", "court_date", "client_meeting", "deadline", "block", "other":
			default:
				return fmt.Errorf("%w: %s takes court_date, client_meeting, deadline, block or other, separated by commas", ErrInvalid, def.Key)
			}
		}
	case "day_list":
		parts := strings.Split(value, ",")
		if len(parts) == 0 {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		for _, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || n > 365 {
				return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
			}
		}
	case "role_list":
		if _, err := RoleList(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
	case "case_examples":
		if _, err := DeriveCasePatterns(value); err != nil {
			return err
		}
	case "regexp_list":
		var patterns []string
		if err := json.Unmarshal([]byte(value), &patterns); err != nil || len(patterns) == 0 {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
		for _, pattern := range patterns {
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
			}
		}
	case "confidence":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 1 {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case "backup_scope":
		if value == "all" {
			return nil
		}
		var ids []string
		if err := json.Unmarshal([]byte(value), &ids); err != nil || len(ids) == 0 {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case "matter_number_format":
		// The same parser that numbers new matters; the year here is only a sample.
		if _, _, err := domain.MatterNumberParts(value, time.Now().Year()); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
	case "model_prices":
		if _, err := domain.ParseModelPrices(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
	case "zone":
		if _, err := domain.LoadZone(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case "file_id":
		if _, err := domain.ParseID(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case "email":
		if !strings.Contains(value, "@") || strings.Contains(value, " ") {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	case "phone":
		if _, err := domain.ParseE164(value); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, def.Key)
		}
	default:
		return fmt.Errorf("%w: unknown special %s", ErrInvalid, def.Special)
	}
	return nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

var timeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// InternalAddress reports whether value is an http(s) address of a service inside the
// install: the category model's compose service name, localhost, a loopback IP, or a
// private IP reached over https. Document text is sent there, so a public host is
// refused, and a machine elsewhere on the firm's network needs https so the text does
// not cross it in the clear.
func InternalAddress(value string) bool {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" ||
		u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return false
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || (ip.IsPrivate() && u.Scheme == "https")
	}
	// A bare service name must be the category model's own (laya, laya-gpu and so on),
	// so document text can't be pointed at another service such as the database.
	return host == "localhost" || (strings.HasPrefix(host, "laya") && !strings.ContainsAny(host, ".:"))
}

// RoleList reads a role_list setting such as trust.recon_signoff_roles: staff roles with
// commas and no spaces, at least one, each once. Clients can't be listed.
func RoleList(value string) ([]domain.Role, error) {
	var out []domain.Role
	seen := map[domain.Role]bool{}
	for _, part := range strings.Split(value, ",") {
		r := domain.Role(part)
		switch r {
		case domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant:
		default:
			return nil, fmt.Errorf("type one or more of admin, attorney, staff and accountant, with commas and no spaces")
		}
		if seen[r] {
			return nil, fmt.Errorf("%s is listed twice", part)
		}
		seen[r] = true
		out = append(out, r)
	}
	return out, nil
}
