package practice

import (
	"bytes"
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
	// Lookup is the matter lookup address that searches the same matters as this list,
	// for the search box web/static/matter-pick.js adds. PickerMatters sets it; an empty
	// Lookup draws the plain field with no search.
	Lookup string
}

// The matter lookup addresses behind the pickers' search box: every readable matter, or
// only the pickable ones.
const (
	LookupReadable = "/api/v1/matters/lookup"
	LookupPickable = "/api/v1/matters/lookup?pickable=true"
)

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
// list capped at api.max_page_size. Client scope is read once for every matter, the way
// CountMatters reads it. A matter past the cap is found by LookupMatters, which the
// picker's search box calls as the user types.
func (s *Service) PickerMatters(ctx context.Context, p domain.Principal) (MatterLists, error) {
	ctx = withSettingsMemo(ctx)
	if err := s.gateMatterList(ctx, p); err != nil {
		return MatterLists{}, err
	}
	max := s.intSetting(ctx, "api.max_page_size", domain.APIMaxPageSize)
	out := MatterLists{Readable: MatterList{Cap: max, Lookup: LookupReadable}, Pickable: MatterList{Cap: max, Lookup: LookupPickable}}
	add := func(l *MatterList, m *domain.Matter) {
		if len(l.Choices) == l.Cap {
			l.Full = true
			return
		}
		l.Choices = append(l.Choices, MatterChoice{ID: m.ID, Label: matterLabel(*m)})
	}
	err := s.eachPickerMatter(ctx, p, nil, nil, func(m *domain.Matter) bool {
		add(&out.Readable, m)
		if pickableMatter(*m) {
			add(&out.Pickable, m)
		}
		return !out.Readable.Full || !out.Pickable.Full
	})
	if err != nil {
		return MatterLists{}, err
	}
	return out, nil
}

// eachPickerMatter calls yield with each matter p can read that keep passes (nil keeps
// every one), in PickerMatters' list order, until yield returns false. The matters lead
// passes (nil leads none) come ahead of the rest, each group in list order, so a caller
// that stops early keeps them. keep runs before the access check, so a cheap text test
// spares the check on matters that don't match.
func (s *Service) eachPickerMatter(ctx context.Context, p domain.Principal, keep, lead func(*domain.Matter) bool, yield func(*domain.Matter) bool) error {
	views, policy, err := s.committedClientMatterViews(ctx, p, "")
	if err != nil {
		return err
	}
	var all []domain.Matter
	if policy != nil {
		for _, view := range views {
			all = append(all, view.Matter)
		}
	} else {
		all = s.db.Matters()
	}
	idx := make([]int, 0, len(all))
	for i := range all {
		if keep == nil || keep(&all[i]) {
			idx = append(idx, i)
		}
	}
	order := matterOrder
	if clientMatterOnly(p) {
		order = clientMatterOrder
	}
	sort.Slice(idx, func(i, j int) bool {
		a, b := &all[idx[i]], &all[idx[j]]
		if lead != nil {
			if la, lb := lead(a), lead(b); la != lb {
				return la
			}
		}
		return order(a, b)
	})
	visible := func(id domain.ID) bool { return s.visibleMatter(ctx, p, id) }
	if policy != nil {
		visible = func(id domain.ID) bool { return s.visibleIn(ctx, policy, p, id) }
	} else if b, ok := s.batchViewFor(ctx, p); ok {
		visible = func(id domain.ID) bool { return s.visibleIn(ctx, b, p, id) }
	}
	for _, i := range idx {
		m := &all[i]
		if visible(m.ID) && !yield(m) {
			break
		}
	}
	return nil
}

// MatterHit is one matter a matter lookup found, with what the picker shows for it.
type MatterHit struct {
	ID     domain.ID `json:"matter_id"`
	Number string    `json:"number"`
	Name   string    `json:"name"`
	// Client is the matter's primary client, or, when none is primary, the client added
	// first.
	Client string `json:"client"`
	Status string `json:"status"`
	// Label is the picker's label for the matter: its number and name.
	Label string `json:"label"`
}

// MatterLookup is a matter lookup's answer. More is true when matches past the cap
// (api.max_page_size) were left out.
type MatterLookup struct {
	Hits []MatterHit `json:"data"`
	More bool        `json:"more"`
}

// LookupMatters finds the matters p can read whose number, name or client's name holds
// text, or whose number or id is text, case aside, for the matter pickers' search box.
// It runs the same checks as PickerMatters: the matter list gate, each matter's role and
// client scope check, and, when pickable is set, the pickable filter that leaves out closed, archived
// and no-go matters. A matter whose number or id is the whole text comes first, then the
// rest in PickerMatters' list order, and hits stop at api.max_page_size; so a newer
// matter that names an older one's number never pushes the older one past the cap, and
// the picker, which has no id box while search works, can still reach any matter by its
// number or id. Empty text matches
// every matter, so it gives the picker's own starting list. A client-only principal is
// refused: the pickers are staff screens, and, as with search (PRD 8.10), a client gets
// no lookup, nor a client name beyond the MatterClient fields.
func (s *Service) LookupMatters(ctx context.Context, p domain.Principal, text string, pickable bool) (MatterLookup, error) {
	ctx = withSettingsMemo(ctx)
	if clientMatterOnly(p) {
		return MatterLookup{}, domain.Forbidden(domain.ReasonRole)
	}
	if err := s.gateMatterList(ctx, p); err != nil {
		return MatterLookup{}, err
	}
	max := s.intSetting(ctx, "api.max_page_size", domain.APIMaxPageSize)
	raw := strings.TrimSpace(text)
	q := appendLower(nil, raw)
	clients := s.clientNameMatters(q)
	// exact is a matter whose number or id is the whole text. Empty text names none, so
	// the starting list keeps its order.
	exact := func(m *domain.Matter) bool {
		return raw != "" && (strings.EqualFold(m.Number, raw) || strings.EqualFold(string(m.ID), raw))
	}
	var hay []byte
	keep := func(m *domain.Matter) bool {
		if pickable && !pickableMatter(*m) {
			return false
		}
		if len(q) == 0 || clients[m.ID] || exact(m) {
			return true
		}
		hay = appendLower(hay[:0], m.Number)
		hay = appendLower(append(hay, ' '), m.Name)
		return bytes.Contains(hay, q)
	}
	out := MatterLookup{Hits: []MatterHit{}}
	err := s.eachPickerMatter(ctx, p, keep, exact, func(m *domain.Matter) bool {
		if len(out.Hits) == max {
			out.More = true
			return false
		}
		out.Hits = append(out.Hits, MatterHit{ID: m.ID, Number: m.Number, Name: m.Name, Client: s.clientName(ctx, m.ID),
			Status: m.Status, Label: matterLabel(*m)})
		return true
	})
	if err != nil {
		return MatterLookup{}, err
	}
	return out, nil
}

// clientNameMatters is every matter with a client party whose name holds q (lowercase).
// Empty q matches none.
func (s *Service) clientNameMatters(q []byte) map[domain.ID]bool {
	out := map[domain.ID]bool{}
	if len(q) == 0 {
		return out
	}
	var hay []byte
	for _, c := range s.db.Contacts() {
		if hay = appendLower(hay[:0], c.FullName); !bytes.Contains(hay, q) {
			continue
		}
		for _, party := range s.db.Parties(domain.ID(""), c.ID) {
			if party.Role == "client" {
				out[party.MatterID] = true
			}
		}
	}
	return out
}

// clientName is the name of the matter's client that clientBefore puts first: its primary
// client, or, when none is primary, the client added first. Empty when it has no client.
// The store gives parties in no set order, so the choice must not hang on that order, or
// the client a picker shows could change from one search to the next.
func (s *Service) clientName(ctx context.Context, matter domain.ID) string {
	parties := s.db.Parties(matter, domain.ID(""))
	var pick *domain.MatterParty
	for i := range parties {
		if parties[i].Role == "client" && (pick == nil || clientBefore(&parties[i], pick)) {
			pick = &parties[i]
		}
	}
	if pick == nil {
		return ""
	}
	c, err := s.db.Contact(ctx, pick.ContactID)
	if err != nil {
		return ""
	}
	return c.FullName
}

// clientBefore orders a matter's client parties for the one a matter lookup shows: a
// primary client first, then the one added first, then by id.
func clientBefore(a, b *domain.MatterParty) bool {
	if a.Primary != b.Primary {
		return a.Primary
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// Field renders the picker for a form field named name, with id as its element id when
// set. empty labels the blank choice, and selected is the matter id already chosen; a
// selected id that isn't in the list stays selected as its own choice. A full or empty
// list renders as a matter id box with the list as suggestions, so a matter past the cap
// can still be typed in; the posted value is a matter id either way. With Lookup set, the
// field sits in a span that names the lookup, and web/static/matter-pick.js adds a search
// box that finds any matter the list stands for, past the cap too; if a search fails, the
// script puts the matter id box back. Without JavaScript the field works as before.
func (l MatterList) Field(name, id, empty string, required bool, selected string) template.HTML {
	if l.Lookup == "" {
		return l.field(name, id, empty, required, selected)
	}
	esc := template.HTMLEscapeString
	return template.HTML(`<span class="matter-pick" data-matter-lookup="` + esc(l.Lookup) + `">` +
		string(l.field(name, id, empty, required, selected)) + `</span>`)
}

func (l MatterList) field(name, id, empty string, required bool, selected string) template.HTML {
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
