package practice

import (
	"cmp"
	"slices"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// orderKey is a row's place in a list: by creation time, then id. Memory keeps its rows in
// maps, and a map ranges in a different order every time, so each list it hands out is put
// in this order first. API lists show it, and callers take the first row that fits.
type orderKey struct {
	// late puts a row behind the others whatever its time: a party that is not primary.
	late bool
	at   time.Time
	id   domain.ID
	// i is the row's position before the sort.
	i int
}

func (a orderKey) compare(b orderKey) int {
	if a.late != b.late {
		if b.late {
			return -1
		}
		return 1
	}
	if c := a.at.Compare(b.at); c != 0 {
		return c
	}
	return cmp.Compare(a.id, b.id)
}

func created(m *domain.Meta) orderKey { return orderKey{at: m.CreatedAt, id: m.ID} }

// partyKey lists primary parties first, then by creation time, then id.
func partyKey(r *domain.MatterParty) orderKey {
	return orderKey{late: !r.Primary, at: r.CreatedAt, id: r.ID}
}

// ordered returns the rows keep passes (nil passes every row) in key order, nil when there
// are none. It sorts the keys and then copies each row once: a matter or contact is too
// large to move around in a sort (AC-017).
func ordered[K comparable, T any](rows map[K]T, keep func(*T) bool, key func(*T) orderKey) []T {
	var vals []T
	var keys []orderKey
	if keep == nil {
		vals, keys = make([]T, 0, len(rows)), make([]orderKey, 0, len(rows))
	}
	for _, r := range rows {
		vals = append(vals, r)
		row := &vals[len(vals)-1]
		if keep != nil && !keep(row) {
			vals = vals[:len(vals)-1]
			continue
		}
		k := key(row)
		k.i = len(keys)
		keys = append(keys, k)
	}
	if len(vals) == 0 {
		return nil
	}
	if len(vals) == 1 {
		return vals
	}
	slices.SortFunc(keys, orderKey.compare)
	out := make([]T, len(vals))
	for i, k := range keys {
		out[i] = vals[k.i]
	}
	return out
}

// orderedIDs is the ids of rows in key order, for a list Memory keeps between writes.
func orderedIDs[T any](rows map[domain.ID]T, key func(*T) orderKey) []domain.ID {
	keys := make([]orderKey, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, key(&r))
	}
	slices.SortFunc(keys, orderKey.compare)
	out := make([]domain.ID, len(keys))
	for i, k := range keys {
		out[i] = k.id
	}
	return out
}

// matterOrder is every matter's id in list order, built if a write dropped it. The caller
// holds m.mu.
func (m *Memory) matterOrder() []domain.ID {
	if m.matterIDs == nil {
		m.matterIDs = orderedIDs(m.matters, func(r *domain.Matter) orderKey { return created(&r.Meta) })
	}
	return m.matterIDs
}

// contactOrder is matterOrder for contacts.
func (m *Memory) contactOrder() []domain.ID {
	if m.contactIDs == nil {
		m.contactIDs = orderedIDs(m.contacts, func(r *domain.Contact) orderKey { return created(&r.Meta) })
	}
	return m.contactIDs
}

// inOrder is every row of rows, in the order of ids. It is never nil: these lists are
// serialized as JSON arrays.
func inOrder[T any](rows map[domain.ID]T, ids []domain.ID) []T {
	out := make([]T, 0, len(ids))
	for _, id := range ids {
		if r, ok := rows[id]; ok {
			out = append(out, r)
		}
	}
	return out
}

// sortChildren puts each parent's child ids in key order.
func sortChildren(index map[domain.ID][]domain.ID, key func(domain.ID) orderKey) {
	for _, ids := range index {
		if len(ids) > 1 {
			slices.SortFunc(ids, func(a, b domain.ID) int { return key(a).compare(key(b)) })
		}
	}
}

// childIndex maps a contact or matter to the ids of its child rows, so a screen that
// asks for every contact's phones or every matter's parties does not scan the whole
// collection once per parent (AC-017: 20,000 matters and their contacts). Each parent's
// ids are in list order: by creation time then id, and for parties the primary ones first.
// Memory builds it on first use and drops it on any write to those collections; m.mu
// guards it.
type childIndex struct {
	addresses, emails, phones, tags map[domain.ID][]domain.ID
	partiesByMatter, partiesByCon   map[domain.ID][]domain.ID
}

// children returns the index, building it if a write dropped it. The caller holds m.mu.
func (m *Memory) children() *childIndex {
	if m.idx != nil {
		return m.idx
	}
	x := &childIndex{
		addresses: map[domain.ID][]domain.ID{}, emails: map[domain.ID][]domain.ID{}, phones: map[domain.ID][]domain.ID{},
		tags: map[domain.ID][]domain.ID{}, partiesByMatter: map[domain.ID][]domain.ID{}, partiesByCon: map[domain.ID][]domain.ID{},
	}
	for id, r := range m.addresses {
		x.addresses[r.ContactID] = append(x.addresses[r.ContactID], id)
	}
	for id, r := range m.emails {
		x.emails[r.ContactID] = append(x.emails[r.ContactID], id)
	}
	for id, r := range m.phones {
		x.phones[r.ContactID] = append(x.phones[r.ContactID], id)
	}
	for id, r := range m.tags {
		x.tags[r.ContactID] = append(x.tags[r.ContactID], id)
	}
	for id, r := range m.parties {
		x.partiesByMatter[r.MatterID] = append(x.partiesByMatter[r.MatterID], id)
		x.partiesByCon[r.ContactID] = append(x.partiesByCon[r.ContactID], id)
	}
	// The maps above range in a different order on every build, so the ids are sorted
	// here, once, and every list read through the index comes out the same.
	sortChildren(x.addresses, func(id domain.ID) orderKey { r := m.addresses[id]; return created(&r.Meta) })
	sortChildren(x.emails, func(id domain.ID) orderKey { r := m.emails[id]; return created(&r.Meta) })
	sortChildren(x.phones, func(id domain.ID) orderKey { r := m.phones[id]; return created(&r.Meta) })
	sortChildren(x.tags, func(id domain.ID) orderKey { r := m.tags[id]; return created(&r.Meta) })
	party := func(id domain.ID) orderKey { r := m.parties[id]; return partyKey(&r) }
	sortChildren(x.partiesByMatter, party)
	sortChildren(x.partiesByCon, party)
	m.idx = x
	return x
}

// pick returns the rows of src named by ids, in the order of ids.
func pick[T any](src map[domain.ID]T, ids []domain.ID) []T {
	var out []T
	for _, id := range ids {
		if r, ok := src[id]; ok {
			out = append(out, r)
		}
	}
	return out
}

// glanceIndex holds the per-matter figures a matter row shows (invoice count, trust
// balance), so listing 20,000 matters does not scan every invoice and balance once per
// matter. Memory drops it on any invoice or trust write.
type glanceIndex struct {
	invoices map[domain.ID]int
	trust    map[domain.ID][]domain.Cents
}

// MatterGlance returns the matter's invoice count and trust balances.
func (m *Memory) MatterGlance(matter domain.ID) (invoices int, trust []domain.Cents) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gidx == nil {
		g := &glanceIndex{invoices: map[domain.ID]int{}, trust: map[domain.ID][]domain.Cents{}}
		for _, r := range m.invoices {
			g.invoices[r.MatterID]++
		}
		for _, r := range m.trust {
			g.trust[r.MatterID] = append(g.trust[r.MatterID], r.BalanceCents)
		}
		m.gidx = g
	}
	return m.gidx.invoices[matter], m.gidx.trust[matter]
}

// searchIndex holds each matter's, contact's and invoice's searched text, lowercased
// once, so a search over 20,000 matters and contacts (AC-017) compares bytes instead of
// lowercasing every name, email and phone on every request. It holds text only: every
// hit is still checked for role and client scope by the caller on every request. Memory builds
// it on first search and drops it on any contact, email, phone, matter or invoice write.
// Each list is by creation time then id, so the same search gives its matches in the same
// order: the callers sort them on fields that tie, then keep only the first few.
type searchIndex struct {
	matters, contacts, invoices []searchRow
}

type searchRow struct {
	id  domain.ID
	hay []byte
}

// search returns the index, building it if a write dropped it. The caller holds m.mu.
func (m *Memory) search() *searchIndex {
	if m.sidx != nil {
		return m.sidx
	}
	x := &searchIndex{
		matters:  make([]searchRow, 0, len(m.matters)),
		contacts: make([]searchRow, 0, len(m.contacts)),
		invoices: make([]searchRow, 0, len(m.invoices)),
	}
	for _, id := range m.matterOrder() {
		row := m.matters[id]
		hay := appendLower(nil, row.Name)
		hay = appendLower(append(hay, ' '), row.Number)
		hay = appendLower(append(hay, ' '), row.CaseNumber)
		x.matters = append(x.matters, searchRow{id: id, hay: hay})
	}
	c := m.children()
	for _, id := range m.contactOrder() {
		row := m.contacts[id]
		hay := appendLower(nil, row.FullName)
		for _, f := range []string{row.GivenName, row.FamilyName, row.PreferredName, row.AlsoKnownAs} {
			hay = appendLower(append(hay, ' '), f)
		}
		for _, e := range c.emails[id] {
			if r, ok := m.emails[e]; ok {
				hay = appendLower(append(hay, ' '), r.Email)
			}
		}
		for _, ph := range c.phones[id] {
			if r, ok := m.phones[ph]; ok {
				hay = appendLower(append(hay, ' '), r.PhoneE164)
			}
		}
		x.contacts = append(x.contacts, searchRow{id: id, hay: hay})
	}
	for _, id := range orderedIDs(m.invoices, func(r *domain.Invoice) orderKey { return created(&r.Meta) }) {
		x.invoices = append(x.invoices, searchRow{id: id, hay: appendLower(nil, m.invoices[id].Number)})
	}
	m.sidx = x
	return x
}

// matching is the ids of rows whose text match accepts.
func matching(rows []searchRow, match func([]byte) bool) []domain.ID {
	var out []domain.ID
	for _, r := range rows {
		if match(r.hay) {
			out = append(out, r.id)
		}
	}
	return out
}
