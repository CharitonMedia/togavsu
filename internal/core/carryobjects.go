package core

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// carryObjectsPath is the supervisor's route for the stored bytes of file versions and
// renditions a carry-over writes back (supervisor.CoreCarryObjectsPath). Like
// fileBytesPath it is not a product API: only the supervisor token opens it.
const carryObjectsPath = "/internal/v1/carry-objects"

// carryObjectHeader carries the object a PUT writes, as JSON (files.CarryObject).
const carryObjectHeader = "X-Togavsu-Carry-Object"

// maxCarryCheck bounds a check request's body.
const maxCarryCheck = 16 << 20

// checkCarryObjects answers whether each named object's bytes are in storage
// (files.CheckCarryObjects): body {"full":false,"objects":[...]}, answer
// {"objects":[{"object_id","state","error"}]}.
func (b *backups) checkCarryObjects(w http.ResponseWriter, r *http.Request) {
	if !b.supervisor(r) {
		writeErr(w, domain.Unauthenticated("the supervisor token is required"))
		return
	}
	var req struct {
		Full    bool                `json:"full"`
		Objects []files.CarryObject `json:"objects"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCarryCheck)).Decode(&req); err != nil {
		writeErr(w, domain.Invalid("objects", "the request is not a list of objects"))
		return
	}
	states, err := b.app.Files.CheckCarryObjects(r.Context(), domain.SystemPrincipal(), req.Objects, req.Full)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"objects": states})
}

// putCarryObject writes one object's bytes, the body, where its row will point and
// checks them there (files.PutCarryObject). The object is the JSON in
// X-Togavsu-Carry-Object; its id must be the path's.
func (b *backups) putCarryObject(w http.ResponseWriter, r *http.Request) {
	if !b.supervisor(r) {
		writeErr(w, domain.Unauthenticated("the supervisor token is required"))
		return
	}
	var o files.CarryObject
	if err := json.Unmarshal([]byte(r.Header.Get(carryObjectHeader)), &o); err != nil || string(o.ObjectID) != r.PathValue("object_id") {
		writeErr(w, domain.Invalid("object_id", "the object header is missing or names another object"))
		return
	}
	err := b.app.Files.PutCarryObject(r.Context(), domain.SystemPrincipal(), o, r.Body)
	var api *domain.APIError
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &api):
		writeErr(w, err)
	default:
		problem(w, http.StatusUnprocessableEntity, "files_not_restored", err.Error())
	}
}
