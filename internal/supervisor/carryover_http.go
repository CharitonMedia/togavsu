package supervisor

import (
	"errors"
	"net/http"
)

// Carry-over routes. The core calls them for the Backups tab; see
// docs/platform/interfaces.md for the wire format.

func (h *handlers) carryover() (*Carryover, bool) {
	if h.ops == nil || h.ops.Carryover == nil || h.ops.Carryover.Store == nil {
		return nil, false
	}
	return h.ops.Carryover, true
}

// writeCarryErr answers a CarryRefusal with 422 and the items it names, and any other
// error the way every route does.
func writeCarryErr(w http.ResponseWriter, err error) {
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
		// Expect is the matters_now, by key and joined by commas, of the list the caller
		// checked walls on (the matter_now alone when there is one).
		Expect map[string]string `json:"expect"`
		// ExpectWalls is that list's wall_versions. Absent, the job checks the walls
		// against the versions it reads when choosing.
		ExpectWalls map[string]string `json:"expect_walls"`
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
	job, err := c.BringBackGuarded(r.Context(), id, body.Items, body.Skip, body.All, body.Force, body.By, body.Expect, body.ExpectWalls)
	if err != nil {
		writeCarryErr(w, err)
		return
	}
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
		// Expect and ExpectWalls are what the core checked walls on, as with a
		// bring-back. Both are required: a request without them is refused.
		Expect      map[string]string `json:"expect"`
		ExpectWalls map[string]string `json:"expect_walls"`
	}
	if err := decodeAll(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	d, err := c.LeaveOutGuarded(r.Context(), r.PathValue("id"), body.Items, body.Skip, body.All, body.Undo, body.By, body.Expect, body.ExpectWalls)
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
	// The body carries what the core checked walls on, as a bring-back does. Both
	// fields are required: a request without them is refused.
	var body struct {
		Expect      map[string]string `json:"expect"`
		ExpectWalls map[string]string `json:"expect_walls"`
	}
	if err := decodeAll(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if err := c.DeleteGuarded(r.Context(), r.PathValue("id"), body.Expect, body.ExpectWalls); err != nil {
		writeCarryErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
