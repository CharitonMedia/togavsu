package calendar

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// calendarDraftRequest is the refused New event post as a calendar GET, so the page
// keeps the view, date and matter filter the form was opened with.
func calendarDraftRequest(r *http.Request, draft eventForm) *http.Request {
	out := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/calendar"
	q := url.Values{}
	for _, k := range []string{"view", "date", "user_id", "matter_id", "kind", "origin"} {
		if v := strings.TrimSpace(r.FormValue("cal_" + k)); v != "" {
			q.Set(k, v)
		}
	}
	if q.Get("matter_id") == "" && draft.MatterID != "" && strings.TrimSpace(r.FormValue("cal_matter_id")) == "" && r.FormValue("cal_view") == "" {
		// A create opened from a matter still names that matter when the hidden
		// calendar fields were left off, as older forms did.
		q.Set("matter_id", draft.MatterID)
	}
	u.RawQuery = q.Encode()
	out.URL = &u
	out.Method = http.MethodGet
	return out
}

// createRefusal is a refused New event save: status, plain guidance, and the field
// to focus. Unexpected errors stay with pageErr.
func createRefusal(err error) (int, string, string, bool) {
	var api *domain.APIError
	if !errors.As(err, &api) {
		return 0, "", "", false
	}
	if unavailableMatter(api) {
		return http.StatusBadRequest, "Choose an available matter or leave Matter blank.", "matter_id", true
	}
	return api.HTTPStatus(), plainEventProblem(api), api.Field, true
}

// unavailableMatter is a selected matter the caller cannot use: a field refusal, or
// the not_found the matter gate returns for a missing or unreadable matter.
func unavailableMatter(api *domain.APIError) bool {
	if api.Field == "matter_id" {
		return true
	}
	return api.Code == domain.CodeNotFound && api.Message == "matter not found"
}

// plainEventProblem is the New event form's guidance for a validation refusal.
func plainEventProblem(api *domain.APIError) string {
	switch api.Field + ":" + api.Message {
	case "ends_at:end is before start":
		return "Ends must be after Starts."
	case "starts_at:required", "starts_at:start is required":
		return "Enter a start date and time."
	case "ends_at:required", "ends_at:end is required":
		return "Enter an end date and time."
	case "starts_at:must be a date and time", "starts_at:must be a date":
		return "Enter a valid start date and time."
	case "ends_at:must be a date and time", "ends_at:must be a date":
		return "Enter a valid end date and time."
	case "title:title is required":
		return "Enter a title."
	case "kind:kind must be court_date, client_meeting, deadline, block, or other":
		return "Pick a kind."
	}
	if api.Field == "matter_id" {
		return "Choose an available matter or leave Matter blank."
	}
	if api.Field == "attendee_user_ids" {
		return "Pick attendees who are active firm users."
	}
	if api.Message != "" {
		return api.Message
	}
	return "This event could not be saved. Check the highlighted field and try again."
}
