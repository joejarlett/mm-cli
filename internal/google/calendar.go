package google

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"mm-cli/internal/wire"
)

const calendarBase = "https://www.googleapis.com/calendar/v3/calendars/primary"

type eventTime struct {
	DateTime string `json:"dateTime,omitempty"`
	Date     string `json:"date,omitempty"`
}

func (t eventTime) String() string {
	if t.DateTime != "" {
		return t.DateTime
	}
	return t.Date
}

type event struct {
	ID          string     `json:"id"`
	Summary     string     `json:"summary"`
	Description *string    `json:"description"`
	Location    *string    `json:"location"`
	HTMLLink    *string    `json:"htmlLink"`
	Start       eventTime  `json:"start"`
	End         eventTime  `json:"end"`
	Attendees   []struct{} `json:"attendees"`
}

func (e *event) wire() wire.HubCalendarEvent {
	title := e.Summary
	if title == "" {
		title = "(no title)"
	}
	return wire.HubCalendarEvent{ID: e.ID, Summary: title, Start: e.Start.String(), End: e.End.String(), Location: e.Location,
		HTMLLink: e.HTMLLink, Attendees: len(e.Attendees), AllDay: e.Start.DateTime == ""}
}

func (c *Client) Events(ctx context.Context, q string, days int) (*wire.HubCalendarListResp, error) {
	if days <= 0 {
		days = 7
	}
	days = min(days, 90)
	now := time.Now()
	v := url.Values{"timeMin": {now.UTC().Format(time.RFC3339)}, "timeMax": {now.AddDate(0, 0, days).UTC().Format(time.RFC3339)},
		"maxResults": {"100"}, "singleEvents": {"true"}, "orderBy": {"startTime"}}
	if q != "" {
		v.Set("q", q)
	}
	var r struct {
		Items []event `json:"items"`
	}
	if err := c.get(ctx, calendarBase+"/events", v, &r); err != nil {
		return nil, err
	}
	out := &wire.HubCalendarListResp{Events: make([]wire.HubCalendarEvent, len(r.Items)), RangeDays: days, AccountSlug: &c.email}
	for i := range r.Items {
		out.Events[i] = r.Items[i].wire()
	}
	return out, nil
}

func (c *Client) Event(ctx context.Context, id string) (*wire.HubCalendarGetResp, error) {
	var e event
	if err := c.get(ctx, calendarBase+"/events/"+url.PathEscape(id), nil, &e); err != nil {
		return nil, err
	}
	w := e.wire()
	w.Description = e.Description
	return &wire.HubCalendarGetResp{Event: w, AccountSlug: &c.email}, nil
}

// NewEvent has no attendees on purpose: Google emails them. See the package comment.
type NewEvent struct {
	Title, Start, End, Location, Description string
}

// clock reads a time with an offset, or a wall-clock time on this machine.
func clock(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	if err != nil {
		return t, fmt.Errorf("couldn't read %q as a date and time", s)
	}
	return t, nil
}

func (c *Client) CreateEvent(ctx context.Context, n NewEvent) (*wire.HubCalendarCreateResp, error) {
	start, err := clock(n.Start)
	if err != nil {
		return nil, err
	}
	end := start.Add(time.Hour)
	if n.End != "" {
		if end, err = clock(n.End); err != nil {
			return nil, err
		}
	}
	body := map[string]any{"summary": n.Title,
		"start": eventTime{DateTime: start.Format(time.RFC3339)}, "end": eventTime{DateTime: end.Format(time.RFC3339)}}
	if n.Location != "" {
		body["location"] = n.Location
	}
	if n.Description != "" {
		body["description"] = n.Description
	}
	var e event
	if err := c.call(ctx, http.MethodPost, calendarBase+"/events?sendUpdates=none", body, &e); err != nil {
		return nil, err
	}
	return &wire.HubCalendarCreateResp{ID: e.ID, HTMLLink: e.HTMLLink, Summary: e.Summary, Start: e.Start.String(), End: e.End.String()}, nil
}
