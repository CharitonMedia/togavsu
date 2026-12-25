package practice

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// orderRows is twelve rows whose ids, insert order and creation times all disagree. f and
// j share a creation time, and so do a and d, so the id has to break those ties.
var orderRows = []struct {
	id     domain.ID
	minute int
}{
	{"k", 5}, {"b", 9}, {"h", 1}, {"d", 7}, {"a", 7}, {"j", 3},
	{"c", 11}, {"f", 3}, {"e", 0}, {"g", 8}, {"i", 2}, {"l", 6},
}

// orderWant is orderRows by creation time, then id.
var orderWant = []domain.ID{"e", "h", "i", "f", "j", "k", "l", "a", "d", "g", "b", "c"}

// orderPrimary marks g and c primary. Neither was created first.
var orderPrimary = map[domain.ID]bool{"g": true, "c": true}

// orderWantParties is orderRows with the primary rows first, then creation time, then id.
var orderWantParties = []domain.ID{"g", "c", "e", "h", "i", "f", "j", "k", "l", "a", "d", "b"}

var orderBase = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func orderMeta(prefix string, id domain.ID, minute int) domain.Meta {
	return domain.Meta{ID: domain.ID(prefix) + id, CreatedAt: orderBase.Add(time.Duration(minute) * time.Minute)}
}

func prefixed(prefix string, ids []domain.ID) []domain.ID {
	out := make([]domain.ID, len(ids))
	for i, id := range ids {
		out[i] = domain.ID(prefix) + id
	}
	return out
}

// listsInOrder lists 80 times and requires want every time. A map ranges in a new order
// on each range, so twelve unsorted rows cannot come back the same 80 times running. It
// reports the first wrong listing and goes on to the next list.
func listsInOrder[T any](t *testing.T, name string, want []domain.ID, list func() []T, id func(T) domain.ID) {
	t.Helper()
	for n := 0; n < 80; n++ {
		rows := list()
		got := make([]domain.ID, len(rows))
		for i, row := range rows {
			got[i] = id(row)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, listing %d:\n got %v\nwant %v", name, n+1, got, want)
			return
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPartiesListPrimaryFirstThenCreatedThenID(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	// One matter with twelve parties, and one contact who became a party on twelve other
	// matters 100 minutes later.
	for _, r := range orderRows {
		must(t, m.InsertParty(ctx, domain.MatterParty{
			Meta: orderMeta("m-", r.id, r.minute), MatterID: "matter-1", ContactID: "contact-" + r.id,
			Role: "client", Primary: orderPrimary[r.id],
		}))
		must(t, m.InsertParty(ctx, domain.MatterParty{
			Meta: orderMeta("c-", r.id, r.minute+100), MatterID: "matter-of-" + r.id, ContactID: "contact-x",
			Role: "client", Primary: orderPrimary[r.id],
		}))
	}
	id := func(row domain.MatterParty) domain.ID { return row.ID }
	listsInOrder(t, "a matter's parties", prefixed("m-", orderWantParties),
		func() []domain.MatterParty { return m.Parties("matter-1", "") }, id)
	listsInOrder(t, "a contact's parties", prefixed("c-", orderWantParties),
		func() []domain.MatterParty { return m.Parties("", "contact-x") }, id)

	// Every party: all four primary ones first, the matter's before the contact's later ones.
	all := slices.Concat(prefixed("m-", orderWantParties[:2]), prefixed("c-", orderWantParties[:2]),
		prefixed("m-", orderWantParties[2:]), prefixed("c-", orderWantParties[2:]))
	listsInOrder(t, "every party", all, func() []domain.MatterParty { return m.Parties("", "") }, id)

	// A party made primary later moves to the front, ahead of an older row.
	row, err := m.Party(ctx, "m-l")
	must(t, err)
	row.Primary = true
	must(t, m.UpdateParty(ctx, row))
	listsInOrder(t, "after l is made primary", prefixed("m-", []domain.ID{"l", "g", "c", "e", "h", "i", "f", "j", "k", "a", "d", "b"}),
		func() []domain.MatterParty { return m.Parties("matter-1", "") }, id)

	// Both ids given: the one party that is on that matter for that contact.
	listsInOrder(t, "a matter and a contact", []domain.ID{"m-a"},
		func() []domain.MatterParty { return m.Parties("matter-1", "contact-a") }, id)
}

func TestContactChildListsInCreatedThenIDOrder(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	// Each kind has twelve rows on contact-1, and twelve on contact-2 made 100 minutes later.
	for _, r := range orderRows {
		for i, c := range []string{"1", "2"} {
			contact, meta := domain.ID("contact-"+c), orderMeta(c+"-", r.id, r.minute+100*i)
			must(t, m.InsertAddress(ctx, domain.ContactAddress{Meta: meta, ContactID: contact}))
			must(t, m.InsertEmail(ctx, domain.ContactEmail{Meta: meta, ContactID: contact}))
			must(t, m.InsertPhone(ctx, domain.ContactPhone{Meta: meta, ContactID: contact}))
			must(t, m.InsertTag(ctx, domain.ContactTag{Meta: meta, ContactID: contact}))
		}
	}
	one := prefixed("1-", orderWant)
	both := slices.Concat(one, prefixed("2-", orderWant))
	for _, c := range []struct {
		name    string
		contact domain.ID
		want    []domain.ID
	}{{"one contact's", "contact-1", one}, {"every contact's", "", both}} {
		listsInOrder(t, c.name+" addresses", c.want, func() []domain.ContactAddress { return m.Addresses(c.contact) },
			func(row domain.ContactAddress) domain.ID { return row.ID })
		listsInOrder(t, c.name+" emails", c.want, func() []domain.ContactEmail { return m.Emails(c.contact) },
			func(row domain.ContactEmail) domain.ID { return row.ID })
		listsInOrder(t, c.name+" phones", c.want, func() []domain.ContactPhone { return m.Phones(c.contact) },
			func(row domain.ContactPhone) domain.ID { return row.ID })
		listsInOrder(t, c.name+" tags", c.want, func() []domain.ContactTag { return m.Tags(c.contact) },
			func(row domain.ContactTag) domain.ID { return row.ID })
	}
}

func TestStoreListsInCreatedThenIDOrder(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	for _, r := range orderRows {
		meta := orderMeta("", r.id, r.minute)
		at := meta.CreatedAt
		must(t, m.InsertContact(ctx, domain.Contact{Meta: meta, FullName: "Contact " + string(r.id)}))
		_, err := m.InsertMatter(ctx, domain.Matter{Meta: meta, Number: "N-" + string(r.id), Name: "Matter " + string(r.id)}, nil)
		must(t, err)
		must(t, m.InsertArea(ctx, domain.PracticeArea{Meta: meta}))
		must(t, m.InsertCounty(ctx, domain.County{Meta: meta}))
		must(t, m.InsertReferral(ctx, domain.ReferralSource{Meta: meta}))
		must(t, m.InsertConflict(ctx, domain.ConflictRecord{Meta: meta}))
		must(t, m.PutInvoice(ctx, domain.Invoice{Meta: meta, Number: "INV-" + string(r.id)}))
		must(t, m.PutTrust(ctx, domain.TrustBalance{Meta: meta}))
		must(t, m.PutField(ctx, FieldDef{ID: r.id, CreatedAt: at, Key: "key-" + string(r.id)}))
		// Note 2's tags and matter 2's markers were made 100 minutes after the first's.
		for i, parent := range []string{"1", "2"} {
			child := orderMeta(parent+"-", r.id, r.minute+100*i)
			must(t, m.InsertNoteTag(ctx, domain.NoteTag{Meta: child, NoteID: domain.ID("note-" + parent)}))
			must(t, m.PutMatterMarker(ctx, MatterMarker{ID: child.ID, MatterID: domain.ID("matter-" + parent), MarkerID: r.id, CreatedAt: child.CreatedAt}))
			// A value has no creation time or id of its own: its field's id orders it.
			must(t, m.PutValue(ctx, FieldValue{DefinitionID: r.id, RecordID: domain.ID("record-" + parent), Key: "key-" + string(r.id)}))
		}
	}
	one := prefixed("1-", orderWant)
	both := slices.Concat(one, prefixed("2-", orderWant))
	byID := slices.Sorted(slices.Values(orderWant))

	listsInOrder(t, "contacts", orderWant, m.Contacts, func(row domain.Contact) domain.ID { return row.ID })
	listsInOrder(t, "matters", orderWant, m.Matters, func(row domain.Matter) domain.ID { return row.ID })
	listsInOrder(t, "practice areas", orderWant, m.Areas, func(row domain.PracticeArea) domain.ID { return row.ID })
	listsInOrder(t, "counties", orderWant, m.Counties, func(row domain.County) domain.ID { return row.ID })
	listsInOrder(t, "referral sources", orderWant, m.Referrals, func(row domain.ReferralSource) domain.ID { return row.ID })
	listsInOrder(t, "conflict records", orderWant, m.ConflictRecords, func(row domain.ConflictRecord) domain.ID { return row.ID })
	listsInOrder(t, "invoices", orderWant, m.Invoices, func(row domain.Invoice) domain.ID { return row.ID })
	listsInOrder(t, "trust balances", orderWant, m.TrustBalances, func(row domain.TrustBalance) domain.ID { return row.ID })
	listsInOrder(t, "custom fields", orderWant, m.Fields, func(row FieldDef) domain.ID { return row.ID })

	noteTag := func(row domain.NoteTag) domain.ID { return row.ID }
	listsInOrder(t, "one note's tags", one, func() []domain.NoteTag { return m.NoteTags("note-1") }, noteTag)
	listsInOrder(t, "every note's tags", both, func() []domain.NoteTag { return m.NoteTags("") }, noteTag)
	marker := func(row MatterMarker) domain.ID { return row.ID }
	listsInOrder(t, "one matter's markers", one, func() []MatterMarker { return m.MatterMarkers("matter-1") }, marker)
	listsInOrder(t, "every matter's markers", both, func() []MatterMarker { return m.MatterMarkers("") }, marker)
	listsInOrder(t, "one record's custom values", byID, func() []FieldValue { return m.Values("record-1") },
		func(row FieldValue) domain.ID { return row.DefinitionID })

	// Search matches come from the search index, which is built from the same maps.
	all := func([]byte) bool { return true }
	same := func(id domain.ID) domain.ID { return id }
	listsInOrder(t, "matters matching", orderWant, func() []domain.ID { return m.MattersMatching(all) }, same)
	listsInOrder(t, "contacts matching", orderWant, func() []domain.ID { return m.ContactsMatching(all) }, same)
	listsInOrder(t, "invoices matching", orderWant, func() []domain.Invoice { return m.InvoicesMatching(all) },
		func(row domain.Invoice) domain.ID { return row.ID })
}

// An empty list that was a JSON array before the lists were ordered is still one.
func TestEmptyStoreListsStayNonNil(t *testing.T) {
	m := NewMemory()
	if m.Contacts() == nil || m.Matters() == nil || m.Areas() == nil || m.Counties() == nil || m.Referrals() == nil ||
		m.ConflictRecords() == nil || m.Invoices() == nil || m.TrustBalances() == nil || m.Fields() == nil {
		t.Fatal("an empty list is nil")
	}
}

// Matters and Contacts keep their order between writes, so a write must drop it: a row
// added after a listing shows up in the next one, in its place.
func TestMatterAndContactListsFollowWrites(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	add := func(id domain.ID, minute int) {
		t.Helper()
		meta := orderMeta("", id, minute)
		must(t, m.InsertContact(ctx, domain.Contact{Meta: meta}))
		_, err := m.InsertMatter(ctx, domain.Matter{Meta: meta, Number: "N-" + string(id)}, nil)
		must(t, err)
	}
	contact := func(row domain.Contact) domain.ID { return row.ID }
	matter := func(row domain.Matter) domain.ID { return row.ID }
	for _, r := range orderRows {
		add(r.id, r.minute)
	}
	listsInOrder(t, "contacts", orderWant, m.Contacts, contact)
	listsInOrder(t, "matters", orderWant, m.Matters, matter)

	// z is the newest id and the oldest row, so it lists first.
	add("z", -1)
	want := append([]domain.ID{"z"}, orderWant...)
	listsInOrder(t, "contacts after an insert", want, m.Contacts, contact)
	listsInOrder(t, "matters after an insert", want, m.Matters, matter)

	// An update keeps every row, and the lists carry the new values.
	c, err := m.Contact(ctx, "e")
	must(t, err)
	c.FullName = "Renamed"
	must(t, m.UpdateContact(ctx, c))
	mt, err := m.Matter(ctx, "e")
	must(t, err)
	mt.Name = "Renamed"
	must(t, m.UpdateMatter(ctx, mt))
	listsInOrder(t, "contacts after an update", want, m.Contacts, contact)
	listsInOrder(t, "matters after an update", want, m.Matters, matter)
	if got := m.Contacts()[1].FullName; got != "Renamed" {
		t.Errorf("listed contact e is named %q after the update", got)
	}
	if got := m.Matters()[1].Name; got != "Renamed" {
		t.Errorf("listed matter e is named %q after the update", got)
	}
}

// A reload (Durable.load adopting a fresh Memory) replaces every matter and contact, so
// an order kept from before it must not be served after it.
func TestMatterAndContactListsFollowReload(t *testing.T) {
	ctx := context.Background()
	m, fresh := NewMemory(), NewMemory()
	for i, store := range []*Memory{m, fresh} {
		for _, r := range orderRows[i*6 : i*6+6] {
			meta := orderMeta("", r.id, r.minute)
			must(t, store.InsertContact(ctx, domain.Contact{Meta: meta}))
			_, err := store.InsertMatter(ctx, domain.Matter{Meta: meta, Number: "N-" + string(r.id)}, nil)
			must(t, err)
		}
	}
	contact := func(row domain.Contact) domain.ID { return row.ID }
	matter := func(row domain.Matter) domain.ID { return row.ID }
	before := []domain.ID{"h", "j", "k", "a", "d", "b"}
	listsInOrder(t, "contacts before the reload", before, m.Contacts, contact)
	listsInOrder(t, "matters before the reload", before, m.Matters, matter)
	m.adopt(fresh)
	after := []domain.ID{"e", "i", "f", "l", "g", "c"}
	listsInOrder(t, "contacts after the reload", after, m.Contacts, contact)
	listsInOrder(t, "matters after the reload", after, m.Matters, matter)
}
