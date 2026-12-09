package practice

import (
	"context"
	"html/template"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// MatterList is a matter picker's choices in list order. Full is true when the list
// stopped at Cap (api.max_page_size) and more matters were left out.
type MatterList struct {
	Choices []MatterChoice
	Full    bool
	Cap     int
	// Form, when set, ties the field to the form with that id, for a field that sits
	// outside its form, such as a table row's inline edit.
	Form string
	// NoBlank leaves the blank choice off the select, for a picker that can't be cleared,
	// such as a timer card that already has a matter.
	NoBlank bool
}

// MatterLabel is a matter's picker label: its number and name.
func MatterLabel(m domain.Matter) string { return matterLabel(m) }

// PickableMatter reports whether m may be picked on a form that creates or assigns:
// not closed, archived or no-go.
func PickableMatter(m domain.Matter) bool { return pickableMatter(m) }

// MatterLists are the two lists a page's matter pickers draw from. Readable is every
// matter p can read, for "All matters" filters. Pickable leaves out closed, archived and
// no-go matters, for forms that create or assign.
type MatterLists struct {
	Readable, Pickable MatterList
}

// PickerMatters lists the matters p can read for matter pickers, in list order, each
// list capped at api.max_page_size. Walls are read once for every matter, the way
// CountMatters reads them.
// ponytail: ceiling: a matter past the cap isn't listed; the form takes its typed id.
// Upgrade path: a search-as-you-type matter lookup behind the pickers. Trigger: a firm
// reports a matter it can't find in a picker.
func (s *Service) PickerMatters(ctx context.Context, p domain.Principal) (MatterLists, error) {
	ctx = withSettingsMemo(ctx)
	if err := s.gateMatterList(ctx, p); err != nil {
		return MatterLists{}, err
	}
	max := s.intSetting(ctx, "api.max_page_size", domain.APIMaxPageSize)
	out := MatterLists{Readable: MatterList{Cap: max}, Pickable: MatterList{Cap: max}}
	all := s.db.Matters()
	idx := make([]int, len(all))
	for i := range idx {
		idx[i] = i
	}
	order := matterOrder
	if ClientOnly(p) {
		order = clientMatterOrder
	}
	sort.Slice(idx, func(i, j int) bool { return order(&all[idx[i]], &all[idx[j]]) })
	visible := func(id domain.ID) bool { return s.visibleMatter(ctx, p, id) }
	if b, ok := s.batchWallsFor(ctx, p); ok {
		visible = func(id domain.ID) bool { return s.visibleIn(ctx, b, p, id) }
	}
	add := func(l *MatterList, m *domain.Matter) {
		if len(l.Choices) == l.Cap {
			l.Full = true
			return
		}
		l.Choices = append(l.Choices, MatterChoice{ID: m.ID, Label: matterLabel(*m)})
	}
	for _, i := range idx {
		if out.Readable.Full && out.Pickable.Full {
			break
		}
		m := &all[i]
		if !visible(m.ID) {
			continue
		}
		add(&out.Readable, m)
		if pickableMatter(*m) {
			add(&out.Pickable, m)
		}
	}
	return out, nil
}

// Field renders the picker for a form field named name, with id as its element id when
// set. empty labels the blank choice, and selected is the matter id already chosen; a
// selected id that isn't in the list stays selected as its own choice. A full or empty
// list renders as a matter id box with the list as suggestions, so a matter past the cap
// can still be typed in; the posted value is a matter id either way.
func (l MatterList) Field(name, id, empty string, required bool, selected string) template.HTML {
	esc := template.HTMLEscapeString
	var b strings.Builder
	b.Grow(len(l.Choices)*96 + 256)
	attrs := func() {
		if id != "" {
			b.WriteString(` id="` + esc(id) + `"`)
		}
		b.WriteString(` name="` + esc(name) + `"`)
		if l.Form != "" {
			b.WriteString(` form="` + esc(l.Form) + `"`)
		}
		if required {
			b.WriteString(` required`)
		}
	}
	if !l.Full && len(l.Choices) > 0 {
		b.WriteString(`<select`)
		attrs()
		b.WriteString(`>`)
		if !l.NoBlank {
			b.WriteString(`<option value="">` + esc(empty) + `</option>`)
		}
		listed := selected == ""
		for _, c := range l.Choices {
			if string(c.ID) == selected {
				listed = true
			}
		}
		if !listed {
			b.WriteString(`<option value="` + esc(selected) + `" selected>Matter ` + esc(selected) + `</option>`)
		}
		for _, c := range l.Choices {
			b.WriteString(`<option value="` + esc(string(c.ID)) + `"`)
			if string(c.ID) == selected {
				b.WriteString(` selected`)
			}
			b.WriteString(`>` + esc(c.Label) + `</option>`)
		}
		b.WriteString(`</select>`)
		return template.HTML(b.String())
	}
	list := id
	if list == "" {
		list = name
	}
	list += "-choices"
	b.WriteString(`<input`)
	attrs()
	b.WriteString(` list="` + esc(list) + `" value="` + esc(selected) + `" placeholder="` + esc(empty) + `" autocomplete="off" size="38">`)
	b.WriteString(`<datalist id="` + esc(list) + `">`)
	for _, c := range l.Choices {
		b.WriteString(`<option value="` + esc(string(c.ID)) + `">` + esc(c.Label) + `</option>`)
	}
	b.WriteString(`</datalist> <span class="muted">`)
	if l.Full {
		b.WriteString(`The list stops at the API maximum page size, ` + strconv.Itoa(l.Cap) + `. `)
	}
	b.WriteString(`For a matter that isn't listed, type its id: the last part of its page address.</span>`)
	return template.HTML(b.String())
}
