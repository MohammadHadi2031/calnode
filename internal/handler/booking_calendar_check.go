package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/slots"
)

var errCalendarUnavailable = errors.New("calendar availability could not be checked; please try again shortly")

// calendarCheckTimeout bounds the whole booking-time free/busy check. Each host is
// checked concurrently, so this is roughly one provider round-trip (plus a token
// refresh), not one per host — the check used to run host by host under this same
// budget, which a collective with a few slow (often Microsoft Graph) calendars could
// exhaust, failing the booking with errCalendarUnavailable for no fault of any host.
var calendarCheckTimeout = 15 * time.Second

// hostConflicts is the one availability check for a booking's hosts at [start, end),
// shared by every way a booking is made or moved: the public surfaces (via
// seatPublicBooking), staff booking and moves on the Schedule page, and reschedules.
// For each host it reports what is in the way: outside working hours for eventTypeID,
// an unavailable block, another Calnode booking (excludeBookingID: the one being moved),
// or busy on their external calendars - or that the calendar could not be read
// (calendar_unchecked). The calendar window is widened by the event type's buffers the
// same way the slots page widens it. Callers decide what a conflict means: staff see
// them as warnings, a public booking as "this slot is gone".
func (h *Handler) hostConflicts(ctx context.Context, eventTypeID string, hostIDs []string, start, end time.Time, excludeBookingID string) ([]staffConflict, error) {
	var bufBefore, bufAfter int
	err := h.db.QueryRowContext(ctx, `SELECT buffer_before_minutes, buffer_after_minutes FROM event_types WHERE id = ?`, eventTypeID).
		Scan(&bufBefore, &bufAfter)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load buffers: %w", err)
	}
	var out []staffConflict
	names := map[string]string{}
	for _, id := range hostIDs {
		names[id] = h.userName(ctx, id)
		within, err := h.hostWithinHours(ctx, id, eventTypeID, start, end)
		if err != nil {
			return nil, err
		}
		if !within {
			out = append(out, staffConflict{HostID: id, HostName: names[id], Kind: "outside_hours", Detail: "outside working hours"})
		}
		blocked, err := h.hostBlocked(ctx, id, start, end)
		if err != nil {
			return nil, err
		}
		if blocked {
			out = append(out, staffConflict{HostID: id, HostName: names[id], Kind: "unavailable", Detail: "during an unavailable block"})
		}
		overlaps, err := h.bookingOverlapConflicts(ctx, id, names[id], start, end, excludeBookingID)
		if err != nil {
			return nil, err
		}
		out = append(out, overlaps...)
	}

	gc := h.getCal()
	if gc == nil || !gc.Any() {
		return out, nil
	}
	cctx, cancel := context.WithTimeout(ctx, calendarCheckTimeout)
	defer cancel()
	window := slots.Interval{
		Start: start.Add(-time.Duration(bufAfter) * time.Minute),
		End:   end.Add(time.Duration(bufBefore) * time.Minute),
	}
	type verdict struct {
		free bool
		err  error
	}
	verdicts := make([]verdict, len(hostIDs))
	var wg sync.WaitGroup
	for i, id := range hostIDs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			free, err := h.calendarFreeAt(cctx, gc, id, window)
			verdicts[i] = verdict{free, err}
		}()
	}
	wg.Wait()
	for i, id := range hostIDs {
		switch v := verdicts[i]; {
		case v.err != nil:
			h.logger.WarnContext(ctx, "host check: free/busy", "host", id, "error", v.err)
			// Say which of the two it is: one needs the host to act, the other only a retry.
			detail := "their calendar couldn't be reached; try again in a moment"
			if calendar.IsReauthErr(v.err) {
				detail = "their calendar connection has expired; they need to reconnect it in Calnode"
			}
			out = append(out, staffConflict{HostID: id, HostName: names[id], Kind: "calendar_unchecked", Detail: detail})
		case !v.free:
			out = append(out, staffConflict{HostID: id, HostName: names[id], Kind: "calendar", Detail: "busy on their calendar"})
		}
	}
	return out, nil
}

// clearHosts splits ids by hostConflicts' verdict: the hosts nothing is in the way of,
// whether any of the rest is truly busy, and whether any only had an unreadable calendar.
func clearHosts(ids []string, conflicts []staffConflict) (clear []string, busy, unchecked bool) {
	why := map[string]string{} // host → "busy" | "unchecked"; busy wins
	for _, c := range conflicts {
		if c.Kind != "calendar_unchecked" {
			why[c.HostID] = "busy"
		} else if why[c.HostID] == "" {
			why[c.HostID] = "unchecked"
		}
	}
	for _, id := range ids {
		switch why[id] {
		case "":
			clear = append(clear, id)
		case "busy":
			busy = true
		default:
			unchecked = true
		}
	}
	return clear, busy, unchecked
}

// seatPublicBooking decides who a public booking (booking page, widget, assistant, MCP)
// seats at [start, end): the routing's pools (resolveBookingHostPool), narrowed by one
// hostConflicts pass over every host involved. Every mandatory host - round-robin's
// fixed hosts, or every host of any other mode - must be clear; a round-robin keeps the
// clear rotation hosts for booking.Create to pick from; optional hosts are kept only
// when clear. Errors: errNoHostAvailable, errSlotUnavailable, errCalendarUnavailable (a
// calendar that decides the booking could not be read), or a wrapped internal error.
//
// Fail-closed only where attendance is mandatory: an unreadable calendar on a rotation
// or optional host just takes that host out of consideration, so one revoked token
// doesn't block every booking on a team.
func (h *Handler) seatPublicBooking(ctx context.Context, et *bookableEventType, start, end time.Time) (candidates, required, optional []string, err error) {
	hosts, err := h.resolveEventTypeHosts(ctx, et.ID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("resolve event-type hosts: %w", err)
	}
	candidates, required, optional = resolveBookingHostPool(hosts, et.RoutingMode)
	if len(candidates) == 0 {
		return nil, nil, nil, errNoHostAvailable
	}
	if !withinBookingWindow(et, start) {
		return nil, nil, nil, errSlotUnavailable
	}
	var everyone []string
	for _, id := range slices.Concat(required, candidates, optional) {
		if !slices.Contains(everyone, id) {
			everyone = append(everyone, id)
		}
	}
	conflicts, err := h.hostConflicts(ctx, et.ID, everyone, start, end, "")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("check hosts: %w", err)
	}

	mandatory := required
	if et.RoutingMode != "round_robin" {
		mandatory = candidates // resolveBookingHostPool leaves required empty here
	}
	if _, busy, unchecked := clearHosts(mandatory, conflicts); busy {
		return nil, nil, nil, errSlotUnavailable
	} else if unchecked {
		return nil, nil, nil, errCalendarUnavailable
	}
	if et.RoutingMode == "round_robin" {
		var unchecked bool
		if candidates, _, unchecked = clearHosts(candidates, conflicts); len(candidates) == 0 {
			if unchecked {
				return nil, nil, nil, errCalendarUnavailable // nobody verified free, someone unknown
			}
			return nil, nil, nil, errSlotUnavailable
		}
	}
	optional, _, _ = clearHosts(optional, conflicts)
	return candidates, required, optional, nil
}

// calendarFreeAt reports whether userID's external calendars are free for the whole
// window, ignoring Calnode's own events (the DB is the source of truth for those).
func (h *Handler) calendarFreeAt(ctx context.Context, gc calendarFreeBusy, userID string, window slots.Interval) (bool, error) {
	ownEvents, err := h.ownCalendarEvents(ctx, userID, window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
	if err != nil {
		if ctx.Err() != nil { // the check's deadline, not a DB fault: same "try again" as a slow provider
			return false, fmt.Errorf("%w: load own calendar events: %w", errCalendarUnavailable, err)
		}
		return false, fmt.Errorf("load own calendar events: %w", err)
	}
	busy, err := h.freeBusyRetried(ctx, gc, userID, window.Start, window.End)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errCalendarUnavailable, err)
	}
	busy = slots.SubtractIntervals(busy, ownEvents)
	remaining := slots.SubtractIntervals([]slots.Interval{window}, busy)
	return len(remaining) == 1 && remaining[0] == window, nil
}

// freeBusyRetried is gc.FreeBusy with one retry, so a single stalled request to the
// provider does not refuse a booking. In production a Google token refresh hung until the
// whole check's deadline, blocking a staff booking on a co-host's calendar that was fine
// a moment later.
//
// The first try gets half of ctx's remaining time, leaving the retry the rest, so the
// worst case is still the caller's deadline. A revoked or expired grant is not retried:
// the remedy is reconnecting the account, and asking again gets the same answer.
//
// The retry runs on its own connection pool, passed the way golang.org/x/oauth2 reads it
// (the oauth2.HTTPClient context value, which the Google and Microsoft providers' token
// refresh and API calls both use). A cancelled HTTP/2 request leaves its connection in
// the shared pool, so without this the retry could be sent down the connection that
// just stalled.
func (h *Handler) freeBusyRetried(ctx context.Context, gc calendarFreeBusy, userID string, from, to time.Time) ([]slots.Interval, error) {
	first, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		first, cancel = context.WithDeadline(ctx, time.Now().Add(time.Until(deadline)/2))
	}
	busy, err := gc.FreeBusy(first, userID, from, to)
	cancel()
	if err == nil || ctx.Err() != nil || calendar.IsReauthErr(err) {
		return busy, err
	}
	h.logger.WarnContext(ctx, "calendar check: retrying free/busy", "host", userID, "error", err)
	retry := ctx
	if ctx.Value(oauth2.HTTPClient) == nil {
		var t *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			t = base.Clone()
		} else {
			t = &http.Transport{Proxy: http.ProxyFromEnvironment}
		}
		defer t.CloseIdleConnections()
		retry = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: t})
	}
	return gc.FreeBusy(retry, userID, from, to)
}

// calendarFreeBusy is the slice of *calendar.Service the booking-time check uses.
type calendarFreeBusy interface {
	FreeBusy(ctx context.Context, userID string, from, to time.Time) ([]slots.Interval, error)
}
