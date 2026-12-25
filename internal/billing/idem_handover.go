package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// idemID is the id a write's saved request is kept under: the person, the token, the
// route and the Idempotency-Key. A module gets a new token when it is updated or enabled
// again, so for a caller acting through a module the module's id takes the token's place,
// and its repeat after either still finds the saved request.
func idemID(user, token domain.ID, module, method, path, key string) string {
	who := string(token)
	if module != "" {
		who = "module:" + module
	}
	sum := sha256.Sum256([]byte(string(user) + "|" + who + "|" + method + "|" + path + "|" + key))
	return hex.EncodeToString(sum[:])
}

// IdemID is the id of the saved request for this caller, route and Idempotency-Key.
func IdemID(user, token domain.ID, module, method, path, key string) string {
	return idemID(user, token, module, method, path, key)
}

// idemHandedOver is the fingerprint of a saved request that was handed to another
// person. No body has it, so a repeat under the old id is an idempotency_conflict.
const idemHandedOver = "handed-over"

// IdemSaved is one saved request: found is false when none is kept, and handed over is
// true for the mark left where a request used to be.
type IdemSaved struct {
	Found      bool
	HandedOver bool
	// Answer is the stored response body.
	Answer json.RawMessage
	rec    idemRecord
}

// IdemTake reads the saved request under id for a handover, inside the caller's
// transaction (audit.WithTx on the billing pool). On Postgres it first inserts the id's
// row when none is there, the way a write claims its key (bindKey): that waits for a
// request still committing under the id, and holds the id until the transaction ends.
// The caller then stores a request or a mark with IdemMove or IdemMark, or removes the
// row with IdemClear.
func (s *Service) IdemTake(ctx context.Context, id string) (IdemSaved, error) {
	if pg, ok := s.d.Store.(*Postgres); ok {
		if _, err := audit.Conn(ctx, pg.pool).ExecContext(ctx, `INSERT INTO billing_records (kind, id, body) VALUES ($1, $2, '{}') ON CONFLICT (kind, id) DO NOTHING`, kindIdem, id); err != nil {
			return IdemSaved{}, err
		}
	}
	var rec idemRecord
	err := s.d.Store.Get(ctx, kindIdem, id, &rec)
	if errors.Is(err, ErrNotFound) {
		return IdemSaved{}, nil
	}
	if err != nil {
		return IdemSaved{}, err
	}
	switch {
	case rec.Fingerprint == idemHandedOver:
		return IdemSaved{HandedOver: true}, nil
	case rec.Fingerprint == "":
		// The row IdemTake just inserted, or a claim that never stored its answer.
		return IdemSaved{}, nil
	}
	return IdemSaved{Found: true, Answer: rec.Body, rec: rec}, nil
}

// IdemMove stores saved, read by IdemTake, under id.
func (s *Service) IdemMove(ctx context.Context, id string, saved IdemSaved) error {
	return s.d.Store.Put(ctx, kindIdem, id, saved.rec)
}

// IdemMark leaves the handed-over mark under id.
func (s *Service) IdemMark(ctx context.Context, id string) error {
	return s.d.Store.Put(ctx, kindIdem, id, idemRecord{Fingerprint: idemHandedOver, Status: http.StatusConflict, Body: json.RawMessage("null")})
}

// IdemClear removes whatever is under id.
func (s *Service) IdemClear(ctx context.Context, id string) error {
	return s.d.Store.Delete(ctx, kindIdem, id)
}
