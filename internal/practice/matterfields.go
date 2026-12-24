package practice

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The matter fields kept outside the matter's own row: the pro bono, zero fee and also
// asked about markers, and the evergreen minimum trust owns. A matter write changes them
// in the matter's own unit of work, so they commit or roll back with it.

// EvergreenStore keeps each matter's own evergreen minimum. Trust is the one owner of the
// value: the matter API, the trust page and the replenishment check all read its row.
type EvergreenStore interface {
	// MatterEvergreens returns the minimums set on these matters. A matter that has none
	// of its own, and so follows the firm default, is left out.
	MatterEvergreens(ctx context.Context, matters []domain.ID) (map[domain.ID]domain.Cents, error)
	// SaveMatterEvergreen sets the matter's minimum, or clears it when cents is nil. It
	// joins the transaction in ctx and checks that p may change it.
	SaveMatterEvergreen(ctx context.Context, p domain.Principal, matter domain.ID, cents *domain.Cents) error
}

// SetEvergreenStore connects trust's evergreen minimums. Until it is set a matter write
// that names one is refused.
func (s *Service) SetEvergreenStore(store EvergreenStore) { s.evergreen = store }

// stateCaseNumber checks a state case number: one line of at most
// domain.StateCaseNumberMax characters, without surrounding spaces.
func stateCaseNumber(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if utf8.RuneCountInString(v) > domain.StateCaseNumberMax {
		return "", domain.Invalid("state_case_number", "state case number can be at most "+strconv.Itoa(domain.StateCaseNumberMax)+" characters")
	}
	if strings.ContainsFunc(v, unicode.IsControl) {
		return "", domain.Invalid("state_case_number", "state case number must be one line of plain text")
	}
	return v, nil
}

// checkLinkedFields validates the linked fields in before anything is written.
func (s *Service) checkLinkedFields(ctx context.Context, in MatterInput) error {
	if area := in.AlsoAskedAboutAreaID; area != nil && *area != nil && !(*area).IsZero() {
		if _, err := s.db.Area(ctx, **area); err != nil {
			return domain.Invalid("also_asked_about_practice_area_id", "unknown practice area")
		}
	}
	if in.EvergreenMinimumCents == nil {
		return nil
	}
	if s.evergreen == nil {
		return domain.Invalid("evergreen_minimum_cents", "trust accounting is not set up, so an evergreen minimum can't be saved")
	}
	if cents := *in.EvergreenMinimumCents; cents != nil && *cents < domain.Cents(none) {
		return domain.Invalid("evergreen_minimum_cents", "the evergreen minimum can't be negative; use 0 for none")
	}
	return nil
}

// saveLinkedFields writes the linked fields the caller sent and leaves the rest.
func (s *Service) saveLinkedFields(ctx context.Context, p domain.Principal, matter domain.ID, in MatterInput) error {
	if err := s.setFlagMarker(ctx, p, matter, "pro_bono", MarkerProBono, in.ProBono); err != nil {
		return err
	}
	if err := s.setFlagMarker(ctx, p, matter, "zero_fee", MarkerZeroFee, in.ZeroFee); err != nil {
		return err
	}
	if in.AlsoAskedAboutAreaID != nil {
		var area domain.ID
		if want := *in.AlsoAskedAboutAreaID; want != nil {
			area = *want
		}
		if err := s.setAlsoAsked(ctx, p, matter, area); err != nil {
			return err
		}
	}
	if in.EvergreenMinimumCents != nil {
		return s.saveEvergreen(ctx, p, matter, *in.EvergreenMinimumCents)
	}
	return nil
}

// setFlagMarker pins or removes the core marker a true or false matter field stands for.
func (s *Service) setFlagMarker(ctx context.Context, p domain.Principal, matter domain.ID, field, label string, want *bool) error {
	if want == nil {
		return nil
	}
	pins := pinsLabeled(s.db.MatterMarkers(matter), label)
	if *want {
		if len(pins) > 0 {
			return nil
		}
		return s.pinCore(ctx, p, matter, field, label, "")
	}
	for _, pin := range pins {
		if err := s.unpin(ctx, p, pin); err != nil {
			return err
		}
	}
	return nil
}

// setAlsoAsked makes area the matter's also asked about practice area; a zero area clears
// it. The markers API can pin several areas and the field reads the newest, so a new area
// replaces only that pin. An area already pinned becomes the newest by taking off the
// pins made after it.
func (s *Service) setAlsoAsked(ctx context.Context, p domain.Principal, matter, area domain.ID) error {
	pins := pinsLabeled(s.db.MatterMarkers(matter), MarkerAlsoAsked)
	pinned := slices.ContainsFunc(pins, func(pin MatterMarker) bool { return pin.PracticeAreaID == area })
	for _, pin := range pins {
		if pin.PracticeAreaID == area {
			return nil
		}
		if err := s.unpin(ctx, p, pin); err != nil {
			return err
		}
		if !pinned && !area.IsZero() {
			break
		}
	}
	if area.IsZero() {
		return nil
	}
	return s.pinCore(ctx, p, matter, "also_asked_about_practice_area_id", MarkerAlsoAsked, area)
}

// pinCore pins one of the core's own markers for a matter field. A firm can turn a marker
// off; the write is then refused on that field, not saved without it.
func (s *Service) pinCore(ctx context.Context, p domain.Principal, matter domain.ID, field, label string, area domain.ID) error {
	if err := s.ensureMarkers(ctx); err != nil {
		return err
	}
	def, ok := s.db.MarkerByLabel(label)
	if !ok || def.Inactive {
		return domain.Invalid(field, "the "+label+" marker is turned off")
	}
	_, err := s.pinDef(ctx, p, matter, def, area)
	return err
}

// unpin takes one pinned marker off a matter the caller may write.
func (s *Service) unpin(ctx context.Context, p domain.Principal, pin MatterMarker) error {
	row, err := s.db.TakeMatterMarker(ctx, pin.ID)
	if err != nil {
		return missing(err, "marker")
	}
	return s.record(ctx, p, []change{{
		MatterID: row.MatterID, Entity: "matter", EntityID: row.MatterID, Field: "marker",
		Old: row.Label, Kind: "delete", Action: "matter.marker_removed", Summary: "Removed marker " + row.Label,
	}})
}

// pinsLabeled is the pins with label, newest first.
func pinsLabeled(rows []MatterMarker, label string) []MatterMarker {
	var out []MatterMarker
	for _, row := range rows {
		if row.Label == label {
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// alsoAskedArea is the practice area the matter's also asked about field reads.
func alsoAskedArea(rows []MatterMarker) domain.ID {
	if pins := pinsLabeled(rows, MarkerAlsoAsked); len(pins) > 0 {
		return pins[0].PracticeAreaID
	}
	return ""
}

func (s *Service) saveEvergreen(ctx context.Context, p domain.Principal, matter domain.ID, cents *domain.Cents) error {
	write := func(ctx context.Context) error { return s.evergreen.SaveMatterEvergreen(ctx, p, matter, cents) }
	d, ok := s.db.(*Durable)
	if !ok {
		return write(ctx)
	}
	if u := d.unitOf(ctx); u != nil {
		if u.evergreen == nil {
			u.evergreen = map[domain.ID]*domain.Cents{}
		}
		u.evergreen[matter] = cents
	}
	return d.InTx(ctx, write)
}

// fillEvergreen puts each matter's own evergreen minimum on its view, read in one query.
func (s *Service) fillEvergreen(ctx context.Context, views []MatterView) error {
	if s.evergreen == nil || len(views) == 0 {
		return nil
	}
	ids := make([]domain.ID, 0, len(views))
	for i := range views {
		ids = append(ids, views[i].Matter.ID)
	}
	stored, err := s.evergreen.MatterEvergreens(ctx, ids)
	if err != nil {
		return err
	}
	var pending map[domain.ID]*domain.Cents
	if d, ok := s.db.(*Durable); ok {
		if u := d.unitOf(ctx); u != nil {
			pending = u.evergreen
		}
	}
	for i := range views {
		if cents, ok := pending[ids[i]]; ok {
			views[i].EvergreenMinimumCents = cents
		} else if cents, ok := stored[ids[i]]; ok {
			views[i].EvergreenMinimumCents = &cents
		}
	}
	return nil
}

// customInputsFrom reads the custom_fields a matter or contact write sent. Each entry sets exactly
// one value; the service then checks it against the field's type.
func customInputsFrom(rows []customFieldWrite) ([]CustomInput, error) {
	var out []CustomInput
	for _, row := range rows {
		var value *string
		many := false
		set := func(v string) {
			many = many || value != nil
			value = &v
		}
		for _, v := range []*string{row.Text, row.LongText, row.Date, row.Pick} {
			if v != nil {
				set(*v)
			}
		}
		if row.Number != nil {
			set(strconvTrim(*row.Number))
		}
		if row.MoneyCents != nil {
			set(jsonNumber(*row.MoneyCents))
		}
		if row.Boolean != nil {
			set(strconv.FormatBool(*row.Boolean))
		}
		if row.ContactID != nil {
			set(string(*row.ContactID))
		}
		if value == nil || many {
			return nil, domain.Invalid("custom_fields", "set exactly one value")
		}
		in := CustomInput{Value: *value}
		if row.DefinitionID != nil {
			in.DefinitionID = *row.DefinitionID
		}
		if row.Key != nil {
			in.Key = *row.Key
		}
		out = append(out, in)
	}
	return out, nil
}
