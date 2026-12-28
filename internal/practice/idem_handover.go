package practice

import (
	"context"
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Operations that keep their saved request under the operation's name and the key, and
// bind it to the calling module. Contacts, matters and addresses came first and keep the
// bare key.
const (
	opCreatePhone    = "create_contact_phone"
	opCreateEmail    = "create_contact_email"
	opCreateParty    = "create_matter_party"
	opCreateNote     = "create_note"
	opCreateConflict = "create_conflict_record"
)

// idemScoped is the stored key of a request whose operation has its own key space, so one
// Idempotency-Key sent to two routes is two saved requests.
func idemScoped(op, key string) string { return op + "/" + key }

// once runs one create under its Idempotency-Key: the same person, module and request
// get the first row back and nothing is written again; a different request conflicts.
// Without a key it only runs fn. The saved request commits with the row.
func once[T any](ctx context.Context, s *Service, p domain.Principal, key, op string, request any, fn func(context.Context) (T, error)) (out T, err error) {
	if key == "" {
		return fn(ctx)
	}
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	var replay T
	hit, hold, err := s.idemBegin(ctx, p, idemScoped(op, key), op, p.ModuleID, request, &replay)
	if err != nil {
		return out, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
	if out, err = fn(ctx); err != nil {
		return out, err
	}
	if err := hold.finish(ctx, out); err != nil {
		return out, err
	}
	return out, nil
}

// AddPhoneOnce is AddPhone for a request with an Idempotency-Key.
func (s *Service) AddPhoneOnce(ctx context.Context, p domain.Principal, key string, contact domain.ID, label, phone, from string, primary bool) (domain.ContactPhone, error) {
	request := struct {
		Contact            domain.ID
		Label, Phone, From string
		Primary            bool
	}{contact, label, phone, from, primary}
	return once(ctx, s, p, key, opCreatePhone, request, func(ctx context.Context) (domain.ContactPhone, error) {
		return s.AddPhone(ctx, p, contact, label, phone, from, primary)
	})
}

// AddEmailOnce is AddEmail for a request with an Idempotency-Key.
func (s *Service) AddEmailOnce(ctx context.Context, p domain.Principal, key string, contact domain.ID, label, email, from string, primary bool) (domain.ContactEmail, error) {
	request := struct {
		Contact            domain.ID
		Label, Email, From string
		Primary            bool
	}{contact, label, email, from, primary}
	return once(ctx, s, p, key, opCreateEmail, request, func(ctx context.Context) (domain.ContactEmail, error) {
		return s.AddEmail(ctx, p, contact, label, email, from, primary)
	})
}

// AddPartyOnce is AddParty for a request with an Idempotency-Key.
func (s *Service) AddPartyOnce(ctx context.Context, p domain.Principal, key string, matter domain.ID, in PartyInput) (domain.MatterParty, error) {
	request := struct {
		Matter domain.ID
		In     PartyInput
	}{matter, in}
	return once(ctx, s, p, key, opCreateParty, request, func(ctx context.Context) (domain.MatterParty, error) {
		return s.AddParty(ctx, p, matter, in)
	})
}

// CreateNoteOnce is CreateNote for a request with an Idempotency-Key.
func (s *Service) CreateNoteOnce(ctx context.Context, p domain.Principal, key string, in NoteInput) (domain.Note, error) {
	return once(ctx, s, p, key, opCreateNote, in, func(ctx context.Context) (domain.Note, error) {
		return s.CreateNote(ctx, p, in)
	})
}

// CreateConflictOnce is CreateConflict for a request with an Idempotency-Key.
func (s *Service) CreateConflictOnce(ctx context.Context, p domain.Principal, key string, in ConflictInput) (domain.ConflictRecord, error) {
	// Preserve the request fingerprints accepted before underscore support.
	switch canonicalRelationship(in.Relationship) {
	case "prior_client":
		in.Relationship = "prior client"
	case "opposing_party":
		in.Relationship = "opposing party"
	case "related_party":
		in.Relationship = "related_party"
	}
	return once(ctx, s, p, key, opCreateConflict, in, func(ctx context.Context) (domain.ConflictRecord, error) {
		return s.CreateConflict(ctx, p, in)
	})
}

// IdemHandover names one saved request to hand from one person to another.
type IdemHandover struct {
	// Key is the stored key and Op the operation that saved it.
	Key, Op string
	// Module is the module the saved request must be bound to. Empty for an operation
	// that binds none (contacts and matters).
	Module string
	// Contact and Matter say what the answer's own ID names.
	Contact, Matter bool
}

// IdemHandoverFor maps a request's method, path and Idempotency-Key to its saved request
// here, for a call from module. ok is false for a route that keeps none.
func IdemHandoverFor(method, path, key, module string) (IdemHandover, bool) {
	if method != "POST" {
		return IdemHandover{}, false
	}
	switch path {
	case "/api/v1/contacts":
		return IdemHandover{Key: key, Op: "create_contact", Contact: true}, true
	case "/api/v1/matters":
		return IdemHandover{Key: key, Op: "create_matter", Matter: true}, true
	case "/api/v1/contact-addresses":
		return IdemHandover{Key: key, Op: "create_contact_address", Module: module}, true
	case "/api/v1/contact-phones":
		return IdemHandover{Key: idemScoped(opCreatePhone, key), Op: opCreatePhone, Module: module}, true
	case "/api/v1/contact-emails":
		return IdemHandover{Key: idemScoped(opCreateEmail, key), Op: opCreateEmail, Module: module}, true
	case "/api/v1/matter-parties":
		return IdemHandover{Key: idemScoped(opCreateParty, key), Op: opCreateParty, Module: module}, true
	case "/api/v1/notes":
		return IdemHandover{Key: idemScoped(opCreateNote, key), Op: opCreateNote, Module: module}, true
	case "/api/v1/conflict-records":
		return IdemHandover{Key: idemScoped(opCreateConflict, key), Op: opCreateConflict, Module: module}, true
	}
	return IdemHandover{}, false
}

// IdemHandoverResult is what became of one saved request.
type IdemHandoverResult struct {
	// Found is false when no request is saved under the key.
	Found bool
	// Moved is true when this call changed the owner; false with Found means the new
	// person already held it.
	Moved bool
	// Contacts and Matters are the records the saved answer names.
	Contacts, Matters []domain.ID
}

// errIdemRunning is the retryable refusal for a request that has not finished.
func errIdemRunning() error {
	return domain.RequestRunning("One of these requests is still running. Nothing was handed over. Try again in a moment.")
}

// errIdemOwner is the refusal for a key that another module or person holds.
func errIdemOwner() error {
	return domain.Forbidden("One of these requests belongs to another module or another person. Nothing was handed over.")
}

// IdemHandoverCheck reports what HandOverIdem would do, and changes nothing. It refuses,
// for the whole list, a key that another person or module holds and a request that is
// still running.
func (s *Service) IdemHandoverCheck(ctx context.Context, from, to domain.ID, items []IdemHandover) ([]IdemHandoverResult, error) {
	return s.db.IdemHandOver(ctx, from, to, items, false)
}

// HandOverIdem moves every saved request in items from one person to another, or none:
// afterward the new person's identical request replays the stored answer and the first
// person's is refused. It changes no contact, matter or other record. It takes the store
// lock every practice write takes, and its rows commit in the caller's transaction when
// there is one (audit.WithTx); the caller then reloads the store if that transaction
// fails (Reload).
func (s *Service) HandOverIdem(ctx context.Context, from, to domain.ID, items []IdemHandover) (_ []IdemHandoverResult, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	return s.db.IdemHandOver(ctx, from, to, items, true)
}

// Reload discards store changes whose rows a caller's transaction rolled back.
func (s *Service) Reload(ctx context.Context) {
	if d, ok := s.db.(*Durable); ok {
		d.Reload(ctx)
	}
}

// IdemHandOver classifies every item under one lock and, with apply, changes the owner of
// each one from holds. Any refusal leaves all of them as they were.
func (m *Memory) IdemHandOver(ctx context.Context, from, to domain.ID, items []IdemHandover, apply bool) ([]IdemHandoverResult, error) {
	if err := ready(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]IdemHandoverResult, len(items))
	for i, item := range items {
		rec, ok := m.idem[item.Key]
		if !ok {
			continue
		}
		if rec.Op != item.Op || (item.Module != "" && rec.Target != item.Module) || (rec.Actor != from && rec.Actor != to) {
			return nil, errIdemOwner()
		}
		if rec.Pending {
			return nil, errIdemRunning()
		}
		out[i] = IdemHandoverResult{Found: true, Moved: rec.Actor == from}
		out[i].Contacts, out[i].Matters = answerRecords(rec.Body, item)
	}
	if apply {
		for i, item := range items {
			if out[i].Moved {
				rec := m.idem[item.Key]
				rec.Actor = to
				m.idem[item.Key] = rec
			}
		}
	}
	return out, nil
}

// IdemHandOver stores each moved request's new owner with the unit it runs in.
func (d *Durable) IdemHandOver(ctx context.Context, from, to domain.ID, items []IdemHandover, apply bool) ([]IdemHandoverResult, error) {
	if !apply {
		return d.Memory.IdemHandOver(ctx, from, to, items, false)
	}
	var out []IdemHandoverResult
	err := d.write(ctx, func() error {
		var err error
		out, err = d.Memory.IdemHandOver(ctx, from, to, items, true)
		return err
	}, func() []record {
		var recs []record
		for i, item := range items {
			if !out[i].Moved {
				continue
			}
			if stored, ok := d.Memory.IdemGet(item.Key); ok {
				recs = append(recs, record{kind: "idem", id: item.Key, body: stored})
			}
		}
		return recs
	}, nil)
	return out, err
}

// answerRecords reads the contact and matter a stored answer names. Stored answers are
// the domain rows, whose fields have no JSON names.
func answerRecords(body []byte, item IdemHandover) (contacts, matters []domain.ID) {
	var row struct {
		ID, ContactID, MatterID domain.ID
	}
	if json.Unmarshal(body, &row) != nil {
		return nil, nil
	}
	if item.Contact && !row.ID.IsZero() {
		contacts = append(contacts, row.ID)
	}
	if item.Matter && !row.ID.IsZero() {
		matters = append(matters, row.ID)
	}
	if !row.ContactID.IsZero() {
		contacts = append(contacts, row.ContactID)
	}
	if !row.MatterID.IsZero() {
		matters = append(matters, row.MatterID)
	}
	return contacts, matters
}
