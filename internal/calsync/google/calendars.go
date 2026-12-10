package google

import (
	"context"
	"net/http"
	"net/url"
)

// Calendar is an entry in the account's calendar list.
type Calendar struct {
	ID              string `json:"id"`
	Summary         string `json:"summary"`
	SummaryOverride string `json:"summaryOverride,omitempty"`
	Description     string `json:"description,omitempty"`
	TimeZone        string `json:"timeZone,omitempty"`
	AccessRole      string `json:"accessRole"` // freeBusyReader, reader, writer or owner
	Primary         bool   `json:"primary,omitempty"`
}

// Name is the calendar's name as the account sees it.
func (c Calendar) Name() string {
	if c.SummaryOverride != "" {
		return c.SummaryOverride
	}
	return c.Summary
}

// Writable is true when the account can make changes to events.
func (c Calendar) Writable() bool { return c.AccessRole == "writer" || c.AccessRole == "owner" }

// ListCalendars is calendarList.list, every page. A calendar shared with a service account
// shows up here only after AddCalendar; with delegation, the user's own list comes back.
func (c *Client) ListCalendars(ctx context.Context) ([]Calendar, error) {
	var out []Calendar
	q := url.Values{}
	for {
		var page struct {
			Items         []Calendar `json:"items"`
			NextPageToken string     `json:"nextPageToken"`
		}
		if _, err := c.call(ctx, "calendarList.list", http.MethodGet, "/users/me/calendarList", q, nil, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextPageToken == "" {
			return out, nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
}

// AddCalendar is calendarList.insert: it adds a calendar that was shared with the account
// to its list, by id. Google answers ErrNotFound when the calendar isn't shared with it.
func (c *Client) AddCalendar(ctx context.Context, calendarID string) (Calendar, error) {
	var out Calendar
	_, err := c.call(ctx, "calendarList.insert", http.MethodPost, "/users/me/calendarList", nil, nil, map[string]string{"id": calendarID}, &out)
	return out, err
}

// GetCalendar is calendarList.get: the account's entry for one calendar, with its access.
func (c *Client) GetCalendar(ctx context.Context, calendarID string) (Calendar, error) {
	var out Calendar
	_, err := c.call(ctx, "calendarList.get", http.MethodGet, "/users/me/calendarList/"+url.PathEscape(calendarID), nil, nil, nil, &out)
	return out, err
}
