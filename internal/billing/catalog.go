package billing

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Fee items, activity types and expense types are firm lists the admin keeps (PRD 8.15, 5).
// Reads need settings read (admin, attorney, staff); writes need settings write (admin only).

func (s *Service) settingsRead(ctx context.Context, p domain.Principal) error {
	return s.allow(ctx, p, domain.ResSettings, domain.ActionRead, "")
}

func (s *Service) settingsWrite(ctx context.Context, p domain.Principal) error {
	return s.allow(ctx, p, domain.ResSettings, domain.ActionWrite, "")
}

// FeeItemInput creates or patches a fee item. Nil fields stay as they are on a patch. A
// blank PracticeAreaID clears the area.
type FeeItemInput struct {
	Name               *string
	Description        *string
	DefaultAmountCents *domain.Cents
	PracticeAreaID     *domain.ID
	Active             *bool
}

// FeeItems lists the catalog. active filters when non-nil.
func (s *Service) FeeItems(ctx context.Context, p domain.Principal, active *bool) ([]FeeItem, error) {
	if err := s.settingsRead(ctx, p); err != nil {
		return nil, err
	}
	rows, err := listOf[FeeItem](ctx, s.d.Store, kindFeeItem)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if active == nil || r.Active == *active {
			out = append(out, r)
		}
	}
	return out, nil
}

// FeeItem returns one catalog item.
func (s *Service) FeeItem(ctx context.Context, p domain.Principal, id domain.ID) (FeeItem, error) {
	if err := s.settingsRead(ctx, p); err != nil {
		return FeeItem{}, err
	}
	return s.feeItem(ctx, id)
}

func (s *Service) feeItem(ctx context.Context, id domain.ID) (FeeItem, error) {
	var row FeeItem
	if err := s.d.Store.Get(ctx, kindFeeItem, string(id), &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return FeeItem{}, domain.NotFound("fee_item")
		}
		return FeeItem{}, err
	}
	return row, nil
}

// CreateFeeItem adds a catalog item. Admin only.
func (s *Service) CreateFeeItem(ctx context.Context, p domain.Principal, in FeeItemInput) (FeeItem, error) {
	if err := s.settingsWrite(ctx, p); err != nil {
		return FeeItem{}, err
	}
	row := FeeItem{Active: true}
	if in.Name == nil || in.DefaultAmountCents == nil {
		return FeeItem{}, domain.Invalid("name", "name and default_amount_cents are required")
	}
	if err := s.applyFeeItem(&row, in); err != nil {
		return FeeItem{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return FeeItem{}, err
	}
	row.Meta = meta
	err = s.write(ctx, p, func(t *txn) error {
		if err := t.put(kindFeeItem, row.ID, row); err != nil {
			return err
		}
		if err := t.created("fee_item", row.ID, row, ""); err != nil {
			return err
		}
		return t.event("setting.updated", "fee_item", row.ID, "", "Fee item "+row.Name+" added", false)
	})
	return row, err
}

// UpdateFeeItem patches a catalog item. A deactivated item stays on past invoices.
func (s *Service) UpdateFeeItem(ctx context.Context, p domain.Principal, id domain.ID, in FeeItemInput) (FeeItem, error) {
	out, err := s.UpdateFeeItems(ctx, p, []FeeItemEdit{{ID: id, In: in}})
	if err != nil {
		return FeeItem{}, err
	}
	return out[0], nil
}

// FeeItemEdit is one fee item's patch in an UpdateFeeItems call.
type FeeItemEdit struct {
	ID domain.ID
	In FeeItemInput
}

// UpdateFeeItems patches several catalog items in one write: every item changes, or, when
// any patch fails, none does.
func (s *Service) UpdateFeeItems(ctx context.Context, p domain.Principal, edits []FeeItemEdit) ([]FeeItem, error) {
	if err := s.settingsWrite(ctx, p); err != nil {
		return nil, err
	}
	var out []FeeItem
	err := s.write(ctx, p, func(t *txn) error {
		out = out[:0]
		for _, e := range edits {
			after, err := s.updateFeeItem(t, e.ID, e.In)
			if err != nil {
				return err
			}
			out = append(out, after)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) updateFeeItem(t *txn, id domain.ID, in FeeItemInput) (FeeItem, error) {
	before, err := s.feeItem(t.ctx, id)
	if err != nil {
		return FeeItem{}, err
	}
	after := before
	if err := s.applyFeeItem(&after, in); err != nil {
		return FeeItem{}, err
	}
	after.UpdatedAt = s.now()
	if err := t.put(kindFeeItem, id, after); err != nil {
		return FeeItem{}, err
	}
	if err := t.diff("fee_item", id, before, after, ""); err != nil {
		return FeeItem{}, err
	}
	if err := t.event("setting.updated", "fee_item", id, "", "Fee item "+after.Name+" updated", false); err != nil {
		return FeeItem{}, err
	}
	return after, nil
}

func (s *Service) applyFeeItem(row *FeeItem, in FeeItemInput) error {
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return domain.Invalid("name", "is required")
		}
		row.Name = name
	}
	if in.Description != nil {
		row.Description = *in.Description
	}
	if in.DefaultAmountCents != nil {
		if negative(int64(*in.DefaultAmountCents)) {
			return domain.Invalid("default_amount_cents", "must be zero or greater")
		}
		row.DefaultAmountCents = *in.DefaultAmountCents
	}
	if in.PracticeAreaID != nil {
		if err := s.feeArea(*in.PracticeAreaID); err != nil {
			return err
		}
		row.PracticeAreaID = *in.PracticeAreaID
	}
	if in.Active != nil {
		row.Active = *in.Active
	}
	return nil
}

// TypeInput creates or patches an activity or expense type. SetMarkup applies
// MarkupPercent, an expense type's own default markup; a nil MarkupPercent clears it.
type TypeInput struct {
	Name          *string
	Active        *bool
	SetMarkup     bool
	MarkupPercent *int
}

// typeMarkup applies in.MarkupPercent to an expense type. Activity types carry no markup.
func typeMarkup(expense bool, row *NamedType, in TypeInput) error {
	if !in.SetMarkup {
		return nil
	}
	if !expense {
		return domain.Invalid("markup_percent", "applies to expense types only")
	}
	if in.MarkupPercent != nil {
		if err := checkMarkup(*in.MarkupPercent); err != nil {
			return err
		}
		n := *in.MarkupPercent
		row.MarkupPercent = &n
		return nil
	}
	row.MarkupPercent = nil
	return nil
}

func typeKind(expense bool) (string, string) {
	if expense {
		return kindExpenseType, "expense_type"
	}
	return kindActivity, "activity_type"
}

// Types lists activity types, or expense types when expense is true.
func (s *Service) Types(ctx context.Context, p domain.Principal, expense bool, active *bool) ([]NamedType, error) {
	if err := s.settingsRead(ctx, p); err != nil {
		return nil, err
	}
	kind, _ := typeKind(expense)
	rows, err := listOf[NamedType](ctx, s.d.Store, kind)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if active == nil || r.Active == *active {
			out = append(out, r)
		}
	}
	return out, nil
}

// Type returns one activity or expense type.
func (s *Service) Type(ctx context.Context, p domain.Principal, expense bool, id domain.ID) (NamedType, error) {
	if err := s.settingsRead(ctx, p); err != nil {
		return NamedType{}, err
	}
	return s.namedType(ctx, expense, id)
}

func (s *Service) namedType(ctx context.Context, expense bool, id domain.ID) (NamedType, error) {
	kind, entity := typeKind(expense)
	var row NamedType
	if err := s.d.Store.Get(ctx, kind, string(id), &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return NamedType{}, domain.NotFound(entity)
		}
		return NamedType{}, err
	}
	return row, nil
}

// CreateType adds an activity or expense type. Admin only.
func (s *Service) CreateType(ctx context.Context, p domain.Principal, expense bool, in TypeInput) (NamedType, error) {
	if err := s.settingsWrite(ctx, p); err != nil {
		return NamedType{}, err
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		return NamedType{}, domain.Invalid("name", "is required")
	}
	meta, err := s.meta(p)
	if err != nil {
		return NamedType{}, err
	}
	row := NamedType{Meta: meta, Name: strings.TrimSpace(*in.Name), Active: in.Active == nil || *in.Active}
	if err := typeMarkup(expense, &row, in); err != nil {
		return NamedType{}, err
	}
	kind, entity := typeKind(expense)
	err = s.write(ctx, p, func(t *txn) error {
		if err := t.put(kind, row.ID, row); err != nil {
			return err
		}
		if err := t.created(entity, row.ID, row, ""); err != nil {
			return err
		}
		return t.event("setting.updated", entity, row.ID, "", entity+" "+row.Name+" added", false)
	})
	return row, err
}

// UpdateType patches an activity or expense type.
func (s *Service) UpdateType(ctx context.Context, p domain.Principal, expense bool, id domain.ID, in TypeInput) (NamedType, error) {
	out, err := s.UpdateTypes(ctx, p, expense, []TypeEdit{{ID: id, In: in}})
	if err != nil {
		return NamedType{}, err
	}
	return out[0], nil
}

// TypeEdit is one type's patch in an UpdateTypes call.
type TypeEdit struct {
	ID domain.ID
	In TypeInput
}

// UpdateTypes patches several activity or expense types in one write: every type changes,
// or, when any patch fails, none does.
func (s *Service) UpdateTypes(ctx context.Context, p domain.Principal, expense bool, edits []TypeEdit) ([]NamedType, error) {
	if err := s.settingsWrite(ctx, p); err != nil {
		return nil, err
	}
	kind, entity := typeKind(expense)
	var out []NamedType
	err := s.write(ctx, p, func(t *txn) error {
		out = out[:0]
		for _, e := range edits {
			after, err := s.updateType(t, kind, entity, expense, e.ID, e.In)
			if err != nil {
				return err
			}
			out = append(out, after)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) updateType(t *txn, kind, entity string, expense bool, id domain.ID, in TypeInput) (NamedType, error) {
	before, err := s.namedType(t.ctx, expense, id)
	if err != nil {
		return NamedType{}, err
	}
	after := before
	if in.Name != nil {
		if strings.TrimSpace(*in.Name) == "" {
			return NamedType{}, domain.Invalid("name", "is required")
		}
		after.Name = strings.TrimSpace(*in.Name)
	}
	if in.Active != nil {
		after.Active = *in.Active
	}
	if err := typeMarkup(expense, &after, in); err != nil {
		return NamedType{}, err
	}
	after.UpdatedAt = s.now()
	if err := t.put(kind, id, after); err != nil {
		return NamedType{}, err
	}
	if err := t.diff(entity, id, before, after, ""); err != nil {
		return NamedType{}, err
	}
	if err := t.event("setting.updated", entity, id, "", entity+" "+after.Name+" updated", false); err != nil {
		return NamedType{}, err
	}
	return after, nil
}

// DeleteType removes an activity or expense type that no time entry, open timer or expense
// uses. A type in use stays; the admin unticks Active to take it off the forms.
func (s *Service) DeleteType(ctx context.Context, p domain.Principal, expense bool, id domain.ID) error {
	if err := s.settingsWrite(ctx, p); err != nil {
		return err
	}
	kind, entity := typeKind(expense)
	return s.write(ctx, p, func(t *txn) error {
		before, err := s.namedType(t.ctx, expense, id)
		if err != nil {
			return err
		}
		uses, err := s.typeUses(t.ctx, expense, id)
		if err != nil {
			return err
		}
		if uses != "" {
			return domain.Conflict(before.Name + " is on " + uses + ", so it can't be deleted. Untick Active to take it off the forms.")
		}
		if err := s.d.Store.Delete(t.ctx, kind, string(id)); err != nil {
			return err
		}
		if err := t.deleted(entity, id, before, ""); err != nil {
			return err
		}
		return t.event("setting.updated", entity, id, "", entity+" "+before.Name+" deleted", false)
	})
}

// typeUses names what holds the type, like "3 time entries and 1 timer", or "" when
// nothing does.
func (s *Service) typeUses(ctx context.Context, expense bool, id domain.ID) (string, error) {
	var parts []string
	add := func(n int, one, many string) {
		switch {
		case onlyOne(n):
			parts = append(parts, "1 "+one)
		case positive(int64(n)):
			parts = append(parts, strconv.Itoa(n)+" "+many)
		}
	}
	if expense {
		rows, err := listOf[Expense](ctx, s.d.Store, kindExpense)
		if err != nil {
			return "", err
		}
		var n int
		for _, r := range rows {
			if r.ExpenseType == string(id) {
				n++
			}
		}
		add(n, "expense", "expenses")
		return strings.Join(parts, " and "), nil
	}
	entries, err := listOf[TimeEntry](ctx, s.d.Store, kindTime)
	if err != nil {
		return "", err
	}
	timers, err := listOf[Timer](ctx, s.d.Store, kindTimer)
	if err != nil {
		return "", err
	}
	var e, tm int
	for _, r := range entries {
		if r.ActivityType == string(id) {
			e++
		}
	}
	// A stopped timer is done with its type; its time entry, if any, counts instead.
	for _, r := range timers {
		if r.StoppedAt == nil && r.ActivityType == string(id) {
			tm++
		}
	}
	add(e, "time entry", "time entries")
	add(tm, "timer", "timers")
	return strings.Join(parts, " and "), nil
}

// activeType checks that a time entry or expense names an active type.
func (s *Service) activeType(ctx context.Context, expense bool, id domain.ID, field string) error {
	if id.IsZero() {
		return domain.Invalid(field, "Pick a type.")
	}
	row, err := s.namedType(ctx, expense, id)
	if err != nil {
		return domain.Invalid(field, "That type doesn't exist.")
	}
	if !row.Active {
		return domain.Invalid(field, "That type isn't active. Pick another one.")
	}
	return nil
}

// Starter lists a new install gets, so time and expenses can be entered on day one. The
// firm can rename, add or remove any of them on the Activity, expense, and fee types screen.
var (
	starterActivities = []string{"Call", "Meeting", "Research", "Drafting", "Court appearance", "Travel"}
	starterExpenses   = []string{"Filing fee", "Copies", "Postage", "Mileage", "Service of process"}
)

// kindStarter holds the one marker row that says the starter lists were offered.
const kindStarter = "starter_types"

// SeedStarterTypes adds the starter activity and expense types once per install. A list
// that already has any type, active or not, is left alone, and the marker keeps a later
// start from adding them back after the firm changes them.
func (s *Service) SeedStarterTypes(ctx context.Context) error {
	var marker struct {
		SeededAt string `json:"seeded_at"`
	}
	if err := s.d.Store.Get(ctx, kindStarter, "types", &marker); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	p := domain.SystemPrincipal()
	return s.write(ctx, p, func(t *txn) error {
		for _, expense := range []bool{false, true} {
			kind, entity := typeKind(expense)
			have, err := t.s.d.Store.List(t.ctx, kind)
			if err != nil {
				return err
			}
			if len(have) > 0 {
				continue
			}
			names := starterActivities
			if expense {
				names = starterExpenses
			}
			for _, name := range names {
				meta, err := s.meta(p)
				if err != nil {
					return err
				}
				row := NamedType{Meta: meta, Name: name, Active: true}
				if err := t.put(kind, row.ID, row); err != nil {
					return err
				}
				if err := t.created(entity, row.ID, row, "Starter list"); err != nil {
					return err
				}
			}
		}
		marker.SeededAt = s.now().Format(time.RFC3339)
		return t.s.d.Store.Put(t.ctx, kindStarter, "types", marker)
	})
}
