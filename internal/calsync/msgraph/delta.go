package msgraph

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Window is the stretch of time a calendar's delta sync covers. PRD 6.5 sets
// it from calendar.sync_window_days; the caller reads that setting.
type Window struct {
	Start, End time.Time
}

// WindowAround returns the window from daysBack before now to daysAhead after.
func WindowAround(now time.Time, daysBack, daysAhead int) Window {
	return Window{Start: now.AddDate(0, 0, -daysBack).UTC(), End: now.AddDate(0, 0, daysAhead).UTC()}
}

// DeltaOptions tune a delta sync.
type DeltaOptions struct {
	// PageSize asks Graph for at most this many events per page through
	// Prefer: odata.maxpagesize. Zero leaves it to Graph.
	PageSize int
	// ResolveTogavsuIDs reads each changed event again with $expand to fill
	// in TogavsuID, since delta replies don't carry extended properties.
	// Callers that keep their own map of outside ids can leave it off.
	ResolveTogavsuIDs bool
}

// DeltaPage is one page of calendarView/delta. Exactly one of NextLink and
// DeltaLink is set: NextLink means more pages follow now, DeltaLink is what
// to store for the next sync.
type DeltaPage struct {
	Events    []Event
	NextLink  string
	DeltaLink string
}

// DeltaResult is a whole sync round.
type DeltaResult struct {
	// Events holds new and changed instances and Removed entries, in the
	// order Graph sent them. A recurring series comes as its occurrences
	// and exceptions inside the window, as calendarView expands it.
	Events []Event
	// DeltaLink is the link to store in calendar_links for the next round.
	DeltaLink string
}

// Delta fetches one page. With link empty it starts a full sync of the
// window; otherwise it follows a stored @odata.nextLink or @odata.deltaLink
// and the window is ignored, because the link carries it. When Microsoft
// says the stored link is no longer good, the error matches ErrResyncRequired
// and the caller should drop the link and start again with an empty one.
//
// The window is fixed into the links when the full sync starts. As days pass
// it no longer matches calendar.sync_window_days, so the caller should store
// when the full sync started and start a new one (link empty) once the
// window has moved by a day.
func (c *Client) Delta(ctx context.Context, userID, calendarID string, w Window, link string, opt DeltaOptions) (DeltaPage, error) {
	target := link
	if target == "" {
		p, err := calendarPath(userID, calendarID)
		if err != nil {
			return DeltaPage{}, err
		}
		if !w.End.After(w.Start) {
			return DeltaPage{}, &Error{Kind: KindConfig, Plain: "The sync window ends before it starts. Check calendar.sync_window_days."}
		}
		q := url.Values{
			"startDateTime": {w.Start.UTC().Format(time.RFC3339)},
			"endDateTime":   {w.End.UTC().Format(time.RFC3339)},
		}
		target = p + "/calendarView/delta?" + q.Encode()
	}
	h := readHeader()
	if opt.PageSize > 0 {
		h.Add("Prefer", "odata.maxpagesize="+strconv.Itoa(opt.PageSize))
	}
	var page struct {
		Value     []eventRead `json:"value"`
		NextLink  string      `json:"@odata.nextLink"`
		DeltaLink string      `json:"@odata.deltaLink"`
	}
	if _, err := c.do(ctx, http.MethodGet, target, h, nil, &page); err != nil {
		return DeltaPage{}, err
	}
	if (page.NextLink == "") == (page.DeltaLink == "") {
		return DeltaPage{}, &Error{Kind: KindProvider, Plain: "Microsoft sent a sync page with no link to continue from. Togavsu will start this calendar's sync again."}
	}
	for _, l := range []string{page.NextLink, page.DeltaLink} {
		if l != "" {
			if _, err := c.resolve(l); err != nil {
				return DeltaPage{}, err
			}
		}
	}
	out := DeltaPage{NextLink: page.NextLink, DeltaLink: page.DeltaLink}
	for _, r := range page.Value {
		e, err := r.event()
		if err != nil {
			return DeltaPage{}, err
		}
		if opt.ResolveTogavsuIDs && !e.Removed {
			full, err := c.GetEvent(ctx, userID, calendarID, e.ID)
			switch {
			case errors.Is(err, ErrNotFound):
				e = Event{ID: e.ID, Removed: true}
			case err != nil:
				return DeltaPage{}, err
			default:
				e.TogavsuID = full.TogavsuID
			}
		}
		out.Events = append(out.Events, e)
	}
	return out, nil
}

// SyncDelta runs a whole round: from deltaLink, or a full sync of w when
// deltaLink is empty, through every @odata.nextLink to the new deltaLink.
// Store the returned DeltaLink only after the events are saved.
func (c *Client) SyncDelta(ctx context.Context, userID, calendarID string, w Window, deltaLink string, opt DeltaOptions) (DeltaResult, error) {
	var res DeltaResult
	link := deltaLink
	for {
		page, err := c.Delta(ctx, userID, calendarID, w, link, opt)
		if err != nil {
			return DeltaResult{}, err
		}
		res.Events = append(res.Events, page.Events...)
		if page.DeltaLink != "" {
			res.DeltaLink = page.DeltaLink
			return res, nil
		}
		link = page.NextLink
	}
}
