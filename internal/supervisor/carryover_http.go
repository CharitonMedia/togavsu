package supervisor

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Carry-over routes. The core calls them for the Backups tab; see
// docs/platform/interfaces.md for the wire format.

// carryIgnored holds the fields an older core sent with a bring-back or a leave-out:
// the matters and wall versions it checked matter walls on. Carry-over is admin-only and
// an admin is never walled off from a matter, so the supervisor accepts them, since the
// decoder refuses unknown fields, and reads neither.
type carryIgnored struct {
	Expect      json.RawMessage `json:"expect,omitempty"`
	ExpectWalls json.RawMessage `json:"expect_walls,omitempty"`
}

func (h *handlers) carryover() (*Carryover, bool) {
	if h.ops == nil || h.ops.Carryover == nil || h.ops.Carryover.Store == nil {
		return nil, false
	}
	return h.ops.Carryover, true
}

// writeCarryErr answers a CarryRefusal with 422 and the items it names, and any other
// error the way every route does.
func writeCarryErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errCarryKeyConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "idempotency_conflict", "message": err.Error()})
		return
	}
	var refusal *CarryRefusal
	if errors.As(err, &refusal) {
		body := map[string]any{"error": "carryover_not_ready", "message": refusal.Message}
		if len(refusal.Items) > 0 {
			body["items"] = refusal.Items
		}
		writeJSON(w, http.StatusUnprocessableEntity, body)
		return
	}
	writeErr(w, err)
}

// carryoverWriteStatus uses Supervisor's durable job state, which module SQL
// sessions cannot supply. It takes no operation gate: Core reads it at startup.
func (h *handlers) carryoverWriteStatus(w http.ResponseWriter, _ *http.Request) {
	active := false
	if c, ok := h.carryover(); ok {
		entries, err := c.Store.List()
		if err != nil {
			writeErr(w, err)
			return
		}
		for _, entry := range entries {
			for _, job := range entry.State.Jobs {
				active = active || (job.Status == "running" && (job.Write != nil ||
					job.Unconfirmed || len(job.Stopped) > 0 || len(job.LockedRoles) > 0))
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"active": active})
}

func (h *handlers) listCarryovers(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"carryovers": []CarrySummary{}})
		return
	}
	list, err := c.List(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"carryovers": list})
}

func (h *handlers) getCarryover(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	d, err := c.Detail(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *handlers) postCarryBringBack(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var body struct {
		Items []string `json:"items"`
		Skip  []string `json:"skip"`
		All   bool     `json:"all"`
		Force bool     `json:"force"`
		By    string   `json:"by"`
		carryIgnored
	}
	if err := decodeAll(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	id := r.PathValue("id")
	if _, err := c.Store.Meta(id); err != nil {
		writeErr(w, err)
		return
	}
	if h.ops.shutting.Load() {
		writeErr(w, ErrShuttingDown)
		return
	}
	// A restore that is still open may be keeping the core stopped on purpose; a
	// bring-back would start it.
	if err := h.ops.blockUnresolved(); err != nil {
		writeErr(w, err)
		return
	}
	job, err := c.bringBackKeyed(r.Context(), id, body.Items, body.Skip, body.All, body.Force, body.By, r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeCarryErr(w, err)
		return
	}
	job.Request, job.RequestBody = "", ""
	writeJSON(w, http.StatusAccepted, job)
}

func (h *handlers) getCarryJob(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	job, err := c.Job(r.PathValue("id"), r.PathValue("job_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	job.Request, job.RequestBody = "", ""
	writeJSON(w, http.StatusOK, job)
}

func (h *handlers) postCarryLeaveOut(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var body struct {
		Items []string `json:"items"`
		Skip  []string `json:"skip"`
		All   bool     `json:"all"`
		Undo  bool     `json:"undo"`
		By    string   `json:"by"`
		carryIgnored
	}
	if err := decodeAll(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	d, err := c.LeaveOut(r.Context(), r.PathValue("id"), body.Items, body.Skip, body.All, body.Undo, body.By)
	if err != nil {
		writeCarryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *handlers) deleteCarryover(w http.ResponseWriter, r *http.Request) {
	c, ok := h.carryover()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	// A delete takes no body; one an older core still sends is not read.
	if err := c.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeCarryErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
