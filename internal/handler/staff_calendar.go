package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/i18n"
	"github.com/calnode/calnode/internal/slots"
)

// Fork (wisegrid): the staff Schedule page's API - a calendar of the hosts the caller
// manages, and appointments created, moved and cancelled from it by the host, an admin
// or the host's secretary. Conflicts are warnings the caller confirms with force.
// See docs/fork-staff-calendar.md.

const maxCalendarRange = 62 * 24 * time.Hour

const (
	bookingSeatsQuery pairQuery = `SELECT booking_id, user_id FROM booking_hosts
		WHERE booking_id IN (%s) ORDER BY is_primary DESC, user_id`
	bookingGuestEmailsQuery pairQuery = `SELECT booking_id, email FROM booking_attendees
		WHERE booking_id IN (%s) AND is_organizer = 0 ORDER BY email`
	// Name and email joined by a unit separator, which neither can contain.
	bookingGuestDetailsQuery pairQuery = `SELECT booking_id, COALESCE(name, '') || char(31) || email FROM booking_attendees
		WHERE booking_id IN (%s) AND is_organizer = 0 ORDER BY email`
)

// staffConflict is one reason a staff action's time does not work for a host.
type staffConflict struct {
	HostID   string `json:"host_id"`
	HostName string `json:"host_name"`
	// Kind: past | same_start (never overridable) | outside_hours | booking | unavailable |
	// calendar | calendar_unchecked.
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	// At is the start of the conflicting appointment (RFC3339, UTC), when there is one.
	// Detail never contains a time: the client shows At in the zone the viewer is
	// looking at, which the server does not know.
	At string `json:"at,omitempty"`
	// Blocking: force will not override this one, because the caller does not manage
	// the host it belongs to (a co-host on a collective event, say). Clients treat it
	// like past and same_start.
	Blocking bool `json:"blocking,omitempty"`
}

// checkStaffConflicts lists the conflicts for hostIDs that stand in the way of a staff
// booking or move by actor. Force overrides a conflict only for a host the actor
// manages: a secretary may book her host onto a busy slot, but not a co-host she has
// no say over. So with force, only unmanaged hosts are checked; without it, every host
// is, and the unmanaged ones come back marked Blocking so the client offers no
// "save anyway".
func (h *Handler) checkStaffConflicts(ctx context.Context, actor AuthUser, eventTypeID string, hostIDs []string, start, end time.Time, excludeBookingID string, force bool) ([]staffConflict, error) {
	unmanaged := map[string]bool{}
	var check []string
	for _, id := range hostIDs {
		ok, err := h.canManageHost(ctx, actor, id)
		if err != nil {
			return nil, err
		}
		unmanaged[id] = !ok
		if !force || !ok {
			check = append(check, id)
		}
	}
	if len(check) == 0 {
		return nil, nil
	}
	conflicts, err := h.hostConflicts(ctx, eventTypeID, check, start, end, excludeBookingID)
	if err != nil {
		return nil, err
	}
	for i := range conflicts {
		if unmanaged[conflicts[i].HostID] {
			conflicts[i].Blocking = true
			conflicts[i].Detail += " (you don't manage this host's calendar, so this can't be overridden)"
		}
	}
	return conflicts, nil
}

func (h *Handler) writeConflicts(w http.ResponseWriter, conflicts []staffConflict) {
	h.writeJSON(w, http.StatusConflict, map[string]any{"error": "conflicts", "conflicts": conflicts})
}

func (h *Handler) userName(ctx context.Context, userID string) string {
	var name, email string
	if err := h.db.QueryRowContext(ctx, `SELECT name, email FROM users WHERE id = ?`, userID).Scan(&name, &email); err != nil {
		return ""
	}
	if strings.TrimSpace(name) == "" {
		return email
	}
	return name
}

// pastConflict is the one check force cannot skip.
func pastConflict(start time.Time) []staffConflict {
	if start.Before(time.Now().Add(-time.Minute)) {
		return []staffConflict{{Kind: "past", Detail: "the time is in the past"}}
	}
	return nil
}

func sameStartConflict(hostID, hostName string) []staffConflict {
	return []staffConflict{{HostID: hostID, HostName: hostName, Kind: "same_start",
		Detail: "another appointment for this host starts at exactly this time"}}
}

// --- GET /v1/staff/hosts --------------------------------------------------------------

type staffEventType struct {
	ID                    string `json:"id"`
	Slug                  string `json:"slug"`
	Name                  string `json:"name"`
	DurationMinutes       int    `json:"duration_minutes"`
	LocationType          string `json:"location_type"`
	AllowConferenceChoice bool   `json:"allow_conference_choice"` // len(ConferenceOptions) > 0
	// ConferenceOptions are the platforms the booker may pick from, default included;
	// empty when there is no choice (see effectiveConferenceOptions).
	ConferenceOptions []string `json:"conference_options"`
	RoutingMode       string   `json:"routing_mode"`
	// Hosts is the event type's roster (active users, priority order). The Schedule
	// dialog pre-fills an appointment's hosts from it; staff may then book any set.
	Hosts []staffRosterHost `json:"hosts"`
}

type staffRosterHost struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
	Role     string `json:"role"` // required | rotation | optional
}

// ListStaffHosts handles GET /v1/staff/hosts: the hosts the caller manages, and every
// active event type with its roster. An event type is a template for a staff booking
// (length, location, platforms); who attends is chosen separately (CreateStaffBooking).
func (h *Handler) ListStaffHosts(w http.ResponseWriter, r *http.Request) {
	actor, _ := userFromContext(r.Context())
	ctx := r.Context()
	fail := func(what string, err error) {
		h.logger.ErrorContext(ctx, "staff hosts: "+what, "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}
	hosts, err := h.managedHosts(ctx, actor)
	if err != nil {
		fail("managed", err)
		return
	}
	type hostOut struct {
		managedHost
		HasCalendar bool `json:"has_calendar"`
	}
	out := make([]hostOut, 0, len(hosts))
	gc := h.getCal()
	for _, m := range hosts {
		ho := hostOut{managedHost: m}
		if gc != nil {
			ho.HasCalendar, _ = gc.HasDestination(ctx, m.ID)
		}
		out = append(out, ho)
	}

	types := []staffEventType{}
	index := map[string]int{}
	rows, err := h.db.QueryContext(ctx, `
		SELECT id, slug, name, duration_minutes, location_type, conference_options, routing_mode
		FROM event_types WHERE is_active = 1 AND archived_at IS NULL
		ORDER BY display_order, name COLLATE NOCASE`)
	if err != nil {
		fail("event types", err)
		return
	}
	for rows.Next() {
		e := staffEventType{Hosts: []staffRosterHost{}}
		var confOpts string
		if err := rows.Scan(&e.ID, &e.Slug, &e.Name, &e.DurationMinutes, &e.LocationType, &confOpts, &e.RoutingMode); err != nil {
			rows.Close() // #nosec G104 -- already returning the scan error
			fail("scan event type", err)
			return
		}
		e.ConferenceOptions = effectiveConferenceOptions(confOpts, e.LocationType)
		if e.ConferenceOptions == nil {
			e.ConferenceOptions = []string{}
		}
		e.AllowConferenceChoice = len(e.ConferenceOptions) > 0
		index[e.ID] = len(types)
		types = append(types, e)
	}
	rows.Close() // #nosec G104 -- fully consumed
	if err := rows.Err(); err != nil {
		fail("event types", err)
		return
	}

	// Rosters in one query, after the cursor above is closed (single-connection pool).
	rows, err = h.db.QueryContext(ctx, `
		SELECT eth.event_type_id, u.id, u.name, u.iana_timezone, eth.role
		FROM event_type_hosts eth JOIN users u ON u.id = eth.user_id
		WHERE u.archived_at IS NULL ORDER BY eth.event_type_id, eth.priority, u.name`)
	if err != nil {
		fail("rosters", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var etID string
		var rh staffRosterHost
		if err := rows.Scan(&etID, &rh.ID, &rh.Name, &rh.Timezone, &rh.Role); err != nil {
			fail("scan roster", err)
			return
		}
		if i, ok := index[etID]; ok {
			types[i].Hosts = append(types[i].Hosts, rh)
		}
	}
	if err := rows.Err(); err != nil {
		fail("rosters", err)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"hosts": out, "event_types": types})
}

// --- GET /v1/staff/calendar -----------------------------------------------------------

type staffCalendarBooking struct {
	ID            string    `json:"id"`
	EventTypeID   string    `json:"event_type_id"`
	EventTypeName string    `json:"event_type_name"`
	PrimaryHostID string    `json:"primary_host_id"`
	HostIDs       []string  `json:"host_ids"`
	StartAt       time.Time `json:"start_at"`
	EndAt         time.Time `json:"end_at"`
	Status        string    `json:"status"`
	LocationType  string    `json:"location_type"`
	LocationValue string    `json:"location_value"`
	AttendeeName  string    `json:"attendee_name"`
	AttendeeEmail string    `json:"attendee_email"`
	// AttendeeTimezone is the booker's zone: the zone the booking's emails to the booker
	// and guests are written in.
	AttendeeTimezone string      `json:"attendee_timezone"`
	Guests           []string    `json:"guests"`
	GuestList        []guestJSON `json:"guest_list"`
	CanManage        bool        `json:"can_manage"`
}

type staffBusy struct {
	HostID  string    `json:"host_id"`
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
}

// GetStaffCalendar handles GET /v1/staff/calendar?from&to&host_ids&external.
func (h *Handler) GetStaffCalendar(w http.ResponseWriter, r *http.Request) {
	actor, _ := userFromContext(r.Context())
	ctx := r.Context()
	q := r.URL.Query()
	from, err1 := time.Parse(time.RFC3339, q.Get("from"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to"))
	if err1 != nil || err2 != nil || !to.After(from) {
		h.writeError(w, http.StatusBadRequest, "from and to must be RFC3339 with to after from")
		return
	}
	if to.Sub(from) > maxCalendarRange {
		h.writeError(w, http.StatusBadRequest, "the range can be at most 62 days")
		return
	}
	from, to = from.UTC(), to.UTC()

	managed, err := h.managedHosts(ctx, actor)
	if err != nil {
		h.logger.ErrorContext(ctx, "staff calendar: hosts", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	manageable := map[string]bool{}
	var hostIDs []string
	for _, m := range managed {
		manageable[m.ID] = true
		hostIDs = append(hostIDs, m.ID)
	}
	if raw := strings.TrimSpace(q.Get("host_ids")); raw != "" {
		hostIDs = nil
		for _, id := range strings.Split(raw, ",") {
			id = strings.TrimSpace(id)
			if id == "" || slices.Contains(hostIDs, id) {
				continue
			}
			if !manageable[id] {
				h.writeError(w, http.StatusForbidden, "you cannot view this host's calendar")
				return
			}
			hostIDs = append(hostIDs, id)
		}
	}

	bookings, err := h.staffCalendarBookings(ctx, hostIDs, from, to, manageable)
	if err != nil {
		h.logger.ErrorContext(ctx, "staff calendar: bookings", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	blocks := []unavailableBlock{}
	for _, id := range hostIDs {
		bs, err := h.blocksBetween(ctx, id, from, to)
		if err != nil {
			h.logger.ErrorContext(ctx, "staff calendar: blocks", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		blocks = append(blocks, bs...)
	}

	busy := []staffBusy{}
	type busyErr struct {
		HostID string `json:"host_id"`
		Error  string `json:"error"`
	}
	busyErrors := []busyErr{}
	if gc := h.getCal(); q.Get("external") == "1" && gc != nil && gc.Any() {
		own := make([][]slots.Interval, len(hostIDs))
		for i, id := range hostIDs { // DB reads before the provider fan-out (single connection)
			if own[i], err = h.ownCalendarEvents(ctx, id, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)); err != nil {
				h.logger.ErrorContext(ctx, "staff calendar: own events", "error", err)
				h.writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		cctx, cancel := context.WithTimeout(ctx, calendarCheckTimeout)
		defer cancel()
		results := make([][]slots.Interval, len(hostIDs))
		errs := make([]error, len(hostIDs))
		var wg sync.WaitGroup
		for i, id := range hostIDs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], errs[i] = gc.FreeBusy(cctx, id, from, to)
			}()
		}
		wg.Wait()
		for i, id := range hostIDs {
			if errs[i] != nil {
				h.logger.WarnContext(ctx, "staff calendar: free/busy", "host", id, "error", errs[i])
				busyErrors = append(busyErrors, busyErr{HostID: id, Error: calendar.UserMessage(errs[i])})
				continue
			}
			for _, iv := range slots.SubtractIntervals(results[i], own[i]) {
				busy = append(busy, staffBusy{HostID: id, StartAt: iv.Start, EndAt: iv.End})
			}
		}
	}

	h.writeJSON(w, http.StatusOK, map[string]any{
		"bookings": bookings, "unavailable": blocks, "busy": busy, "busy_errors": busyErrors,
	})
}

func (h *Handler) staffCalendarBookings(ctx context.Context, hostIDs []string, from, to time.Time, manageable map[string]bool) ([]staffCalendarBooking, error) {
	out := []staffCalendarBooking{}
	if len(hostIDs) == 0 {
		return out, nil
	}
	args := []any{}
	for _, id := range hostIDs {
		args = append(args, id)
	}
	args = append(args, to.Format(time.RFC3339Nano), from.Format(time.RFC3339Nano))
	rows, err := h.db.QueryContext(ctx, `
		SELECT DISTINCT b.id, b.event_type_id, COALESCE(et.name, ''), b.host_id, b.start_at, b.end_at, b.status,
		       COALESCE(b.location_type, ''), COALESCE(b.location_value, ''),
		       COALESCE(a.name, ''), COALESCE(a.email, ''), COALESCE(a.iana_timezone, '')
		FROM bookings b
		JOIN booking_hosts bh ON bh.booking_id = b.id
		LEFT JOIN event_types et ON et.id = b.event_type_id
		LEFT JOIN booking_attendees a ON a.booking_id = b.id AND a.is_organizer = 1
		WHERE bh.user_id IN (`+placeholders(len(hostIDs))+`) AND b.status != 'cancelled'
		  AND b.start_at < ? AND b.end_at > ?
		ORDER BY b.start_at LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for rows.Next() {
		var c staffCalendarBooking
		var s, e string
		if err := rows.Scan(&c.ID, &c.EventTypeID, &c.EventTypeName, &c.PrimaryHostID, &s, &e, &c.Status,
			&c.LocationType, &c.LocationValue, &c.AttendeeName, &c.AttendeeEmail, &c.AttendeeTimezone); err != nil {
			rows.Close() // #nosec G104 -- already returning the scan error
			return nil, err
		}
		c.StartAt, _ = time.Parse(time.RFC3339Nano, s)
		c.EndAt, _ = time.Parse(time.RFC3339Nano, e)
		c.HostIDs, c.Guests, c.GuestList = []string{}, []string{}, []guestJSON{}
		index[c.ID] = len(out)
		out = append(out, c)
	}
	rows.Close() // #nosec G104 -- fully consumed
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	ids := make([]any, 0, len(out))
	for _, c := range out {
		ids = append(ids, c.ID)
	}
	if err := h.scanPairs(ctx, bookingSeatsQuery, ids,
		func(id, v string) { out[index[id]].HostIDs = append(out[index[id]].HostIDs, v) }); err != nil {
		return nil, err
	}
	// The same rule as mayManageBooking: the caller manages a booking when they manage
	// any host seated on it (themselves included). Primary for a legacy seatless row.
	for i := range out {
		out[i].CanManage = manageable[out[i].PrimaryHostID] ||
			slices.ContainsFunc(out[i].HostIDs, func(id string) bool { return manageable[id] })
	}
	if err := h.scanPairs(ctx, bookingGuestEmailsQuery, ids,
		func(id, v string) { out[index[id]].Guests = append(out[index[id]].Guests, v) }); err != nil {
		return nil, err
	}
	if err := h.scanPairs(ctx, bookingGuestDetailsQuery, ids, func(id, v string) {
		name, email, _ := strings.Cut(v, "")
		out[index[id]].GuestList = append(out[index[id]].GuestList, guestJSON{Name: name, Email: email})
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// --- POST /v1/staff/bookings ----------------------------------------------------------

// loadStaffEventType is loadBookableEventType by id without the is_public gate: staff
// book unlisted event types too. Inactive and archived ones stay unbookable.
func (h *Handler) loadStaffEventType(ctx context.Context, id string) (*bookableEventType, string, error) {
	var slug string
	if err := h.db.QueryRowContext(ctx,
		`SELECT slug FROM event_types WHERE id = ? AND is_active = 1 AND archived_at IS NULL`, id).Scan(&slug); err != nil {
		return nil, "", errEventTypeNotFound
	}
	var et bookableEventType
	err := h.db.QueryRowContext(ctx, `
		SELECT id, user_id, name, duration_minutes, location_type, location_value, routing_mode, rr_strategy,
		       invite_delivery, max_guests, conference_options
		FROM event_types WHERE id = ?`, id).
		Scan(&et.ID, &et.UserID, &et.Name, &et.DurationMinutes, &et.LocationType, &et.LocationValue,
			&et.RoutingMode, &et.RRStrategy, &et.InviteDelivery, &et.MaxGuests, &et.ConferenceOptions)
	if err != nil {
		return nil, "", errEventTypeNotFound
	}
	return &et, slug, nil
}

// staffGuest is one guest in a staff booking request: an email string, or {name, email}.
type staffGuest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (g *staffGuest) UnmarshalJSON(b []byte) error {
	var email string
	if err := json.Unmarshal(b, &email); err == nil {
		*g = staffGuest{Email: email}
		return nil
	}
	type plain staffGuest
	return json.Unmarshal(b, (*plain)(g))
}

// nameGuests copies the names given in the request onto the normalized guests, matching
// by email. Names are capped at 200 characters, the same as a guest a host adds later.
func nameGuests(guests []booking.Attendee, given []staffGuest) {
	for i := range guests {
		for _, g := range given {
			if strings.EqualFold(strings.TrimSpace(g.Email), guests[i].Email) {
				name := []rune(strings.TrimSpace(g.Name))
				if len(name) > 200 {
					name = name[:200]
				}
				guests[i].Name = string(name)
				break
			}
		}
	}
}

// maxStaffHosts caps how many hosts one staff appointment seats.
const maxStaffHosts = 20

// staffBookingHosts validates the hosts a staff booking asks for and returns them
// deduplicated, in the order given (the first is the primary). Each must be an active
// user whom the actor manages or who is on the event type's roster, and the actor must
// manage at least one of them: a secretary can't book people she has nothing to do with.
// A refusal comes back as a status and message; err is an internal failure.
func (h *Handler) staffBookingHosts(ctx context.Context, actor AuthUser, eventTypeID string, given []string) (ids []string, status int, msg string, err error) {
	for _, id := range given {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 0:
		return nil, http.StatusBadRequest, "pick at least one host", nil
	case len(ids) > maxStaffHosts:
		return nil, http.StatusBadRequest, "an appointment can have at most 20 hosts", nil
	}
	roster, err := h.resolveEventTypeHosts(ctx, eventTypeID) // active users only
	if err != nil {
		return nil, 0, "", err
	}
	managesOne := false
	for _, id := range ids {
		var active int
		if err := h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE id = ? AND archived_at IS NULL`, id).Scan(&active); err != nil {
			return nil, 0, "", err
		}
		if active == 0 {
			return nil, http.StatusBadRequest, "one of the hosts doesn't exist or has been archived", nil
		}
		manages, err := h.canManageHost(ctx, actor, id)
		if err != nil {
			return nil, 0, "", err
		}
		managesOne = managesOne || manages
		if !manages && !slices.ContainsFunc(roster, func(e EventHost) bool { return e.UserID == id }) {
			return nil, http.StatusForbidden, h.userName(ctx, id) + " isn't a host you manage or a host of this event type", nil
		}
	}
	if !managesOne {
		return nil, http.StatusForbidden, "you don't manage any of these hosts' calendars", nil
	}
	return ids, 0, "", nil
}

// CreateStaffBooking handles POST /v1/staff/bookings.
func (h *Handler) CreateStaffBooking(w http.ResponseWriter, r *http.Request) {
	actor, _ := userFromContext(r.Context())
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req struct {
		HostIDs     []string     `json:"host_ids"`
		EventTypeID string       `json:"event_type_id"`
		StartAt     string       `json:"start_at"`
		EndAt       string       `json:"end_at"`
		Name        string       `json:"name"`
		Email       string       `json:"email"`
		Timezone    string       `json:"timezone"`
		Language    string       `json:"language"`
		Guests      []staffGuest `json:"guests"`
		Conference  string       `json:"conference"`
		Force       bool         `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if len(req.HostIDs) == 0 || req.EventTypeID == "" || req.StartAt == "" || req.Name == "" || req.Email == "" {
		h.writeError(w, http.StatusBadRequest, "host_ids, event_type_id, start_at, name and email are required")
		return
	}
	email, err := normalizeBookerEmail(req.Email)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	et, slug, err := h.loadStaffEventType(ctx, req.EventTypeID)
	if err != nil {
		h.writeError(w, http.StatusNotFound, "event type not found")
		return
	}
	hostIDs, status, msg, err := h.staffBookingHosts(ctx, actor, et.ID, req.HostIDs)
	if err != nil {
		h.logger.ErrorContext(ctx, "staff booking: hosts", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if status != 0 {
		h.writeError(w, status, msg)
		return
	}
	start, err := time.Parse(time.RFC3339, req.StartAt)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "start_at must be RFC3339 (e.g. 2026-06-15T09:00:00Z)")
		return
	}
	start = start.UTC()
	end := start.Add(time.Duration(et.DurationMinutes) * time.Minute)
	if req.EndAt != "" {
		if end, err = time.Parse(time.RFC3339, req.EndAt); err != nil {
			h.writeError(w, http.StatusBadRequest, "end_at must be RFC3339")
			return
		}
		end = end.UTC()
	}
	if !end.After(start) || end.Sub(start) > 24*time.Hour {
		h.writeError(w, http.StatusBadRequest, "end_at must be after start_at and at most 24 hours later")
		return
	}
	if req.Timezone == "" {
		req.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(req.Timezone); err != nil {
		h.writeError(w, http.StatusBadRequest, "timezone must be an IANA zone (e.g. Europe/Berlin)")
		return
	}
	loc := i18n.Resolve("", req.Language)
	guestEmails := make([]string, len(req.Guests))
	for i, g := range req.Guests {
		guestEmails[i] = g.Email
	}
	guests, err := normalizeGuests(guestEmails, email, maxGuestsCeiling, loc)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if guests, err = h.dropGuestsWhoAreHosts(ctx, hostIDs, guests); err != nil {
		h.logger.ErrorContext(ctx, "staff booking: host guests", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	nameGuests(guests, req.Guests)
	locValue := ""
	if et.LocationValue != nil {
		locValue = *et.LocationValue
	}
	if !applyConferenceChoice(et, strings.TrimSpace(req.Conference), &locValue) {
		h.writeError(w, http.StatusBadRequest, "conference must be google_meet or teams, and offered by this event type")
		return
	}

	if c := pastConflict(start); c != nil {
		h.writeConflicts(w, c)
		return
	}
	if conflicts, err := h.checkStaffConflicts(ctx, actor, et.ID, hostIDs, start, end, "", req.Force); err != nil {
		h.logger.ErrorContext(ctx, "staff booking: conflicts", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	} else if len(conflicts) > 0 {
		h.writeConflicts(w, conflicts)
		return
	}

	// Exactly the chosen hosts attend, all of them required; the first is the primary,
	// whose calendar holds the meeting and mints its link (pickMeetingHost).
	b, err := h.bookingSvc.Create(ctx, booking.CreateParams{
		EventTypeID:   et.ID,
		HostIDs:       hostIDs,
		RoutingMode:   "collective",
		StartAt:       start,
		EndAt:         end,
		LocationValue: locValue,
		LocationType:  et.LocationType,
		Organizer: booking.Attendee{
			Name: req.Name, Email: email, IANATimezone: req.Timezone, Locale: loc.Code,
		},
		Guests:         guests,
		InviteDelivery: et.InviteDelivery,
		AllowOverlap:   req.Force,
		CreatedBy:      actor.ID,
	})
	if err != nil {
		switch {
		case errors.Is(err, booking.ErrDoubleBooked) && req.Force:
			h.writeConflicts(w, sameStartConflict(hostIDs[0], h.userName(ctx, hostIDs[0])))
		case errors.Is(err, booking.ErrDoubleBooked):
			// Lost a race with another booking after the check above; Create doesn't say whose.
			h.writeConflicts(w, []staffConflict{{Kind: "booking", Detail: "overlaps another appointment that was just booked"}})
		default:
			h.logger.ErrorContext(ctx, "staff booking: create", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
		}
		return
	}
	h.logger.InfoContext(ctx, "staff booking created", "booking_id", b.ID, "by", actor.ID, "hosts", hostIDs, "forced", req.Force)

	bj := toBookingJSON(b)
	for _, hd := range h.displayHostsForBooking(ctx, b.ID) {
		bj.Hosts = append(bj.Hosts, hostBrief{ID: hd.ID, Name: hd.Name, AvatarURL: hd.AvatarURL})
	}
	h.writeJSON(w, http.StatusCreated, bj)

	go h.dispatchBookingConfirmation(b, bookingConfirmationInput{ // #nosec G118 -- its own context, as for CreateBooking
		EventTypeName:     et.Name,
		EventTypeSlug:     slug,
		LocationType:      et.LocationType,
		OrganizerName:     req.Name,
		OrganizerEmail:    email,
		OrganizerTimezone: req.Timezone,
		OrganizerLocale:   loc.Code,
	})
}

// loadManagedBooking loads booking id for a staff action and checks the actor may manage
// it (mayManageBooking: admin, a host with a seat on it, or its primary host's
// secretary). Writes the response and returns nil on failure (404 when not visible).
func (h *Handler) loadManagedBooking(w http.ResponseWriter, r *http.Request, actor AuthUser) *booking.Booking {
	b, err := h.bookingSvc.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, booking.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		h.writeError(w, http.StatusNotFound, "booking not found")
		return nil
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "staff booking: load", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return nil
	}
	ok, err := h.mayManageBooking(r.Context(), actor, b.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "staff booking: access", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return nil
	}
	if !ok {
		h.writeError(w, http.StatusNotFound, "booking not found")
		return nil
	}
	return b
}

// MoveStaffBooking handles PATCH /v1/staff/bookings/{id}: a drag or resize on the
// Schedule page. end_at defaults to start_at plus the booking's current length.
func (h *Handler) MoveStaffBooking(w http.ResponseWriter, r *http.Request) {
	actor, _ := userFromContext(r.Context())
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		StartAt string `json:"start_at"`
		EndAt   string `json:"end_at"`
		Force   bool   `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.StartAt == "" {
		h.writeError(w, http.StatusBadRequest, "start_at is required")
		return
	}
	b := h.loadManagedBooking(w, r, actor)
	if b == nil {
		return
	}
	if b.Status == "cancelled" {
		h.writeError(w, http.StatusConflict, "this booking has been cancelled")
		return
	}
	// A meeting that has already happened stays where it happened: dragging it into the
	// future would re-send invites for a meeting that is over.
	if !b.EndAt.After(time.Now()) {
		h.writeError(w, http.StatusConflict, "this appointment has already ended and can't be moved")
		return
	}
	start, err := time.Parse(time.RFC3339, req.StartAt)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "start_at must be RFC3339")
		return
	}
	start = start.UTC()
	end := start.Add(b.EndAt.Sub(b.StartAt))
	if req.EndAt != "" {
		if end, err = time.Parse(time.RFC3339, req.EndAt); err != nil {
			h.writeError(w, http.StatusBadRequest, "end_at must be RFC3339")
			return
		}
		end = end.UTC()
	}
	if !end.After(start) || end.Sub(start) > 24*time.Hour {
		h.writeError(w, http.StatusBadRequest, "end_at must be after start_at and at most 24 hours later")
		return
	}
	if start.Equal(b.StartAt) && end.Equal(b.EndAt) {
		h.writeJSON(w, http.StatusOK, toBookingJSON(b))
		return
	}
	if c := pastConflict(start); c != nil {
		h.writeConflicts(w, c)
		return
	}
	// An optional host never blocks a move; they keep the invite (booking.MandatorySeats).
	hostIDs, err := h.bookingSvc.MandatorySeats(ctx, b)
	if err != nil {
		h.logger.ErrorContext(ctx, "staff move: hosts", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if conflicts, err := h.checkStaffConflicts(ctx, actor, b.EventTypeID, hostIDs, start, end, b.ID, req.Force); err != nil {
		h.logger.ErrorContext(ctx, "staff move: conflicts", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	} else if len(conflicts) > 0 {
		h.writeConflicts(w, conflicts)
		return
	}

	previousStart, previousEnd := b.StartAt, b.EndAt
	move := h.bookingSvc.Reschedule
	if req.Force {
		move = h.bookingSvc.RescheduleAllowOverlap
	}
	updated, err := move(ctx, b.ID, start, end)
	switch {
	case errors.Is(err, booking.ErrDoubleBooked) && req.Force:
		h.writeConflicts(w, sameStartConflict(b.HostID, h.userName(ctx, b.HostID)))
		return
	case errors.Is(err, booking.ErrDoubleBooked):
		h.writeConflicts(w, []staffConflict{{HostID: b.HostID, HostName: h.userName(ctx, b.HostID), Kind: "booking", Detail: "overlaps another appointment"}})
		return
	case errors.Is(err, booking.ErrAlreadyCancelled):
		h.writeError(w, http.StatusConflict, "this booking has been cancelled")
		return
	case err != nil:
		h.logger.ErrorContext(ctx, "staff move: reschedule", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.logger.InfoContext(ctx, "staff booking moved", "booking_id", b.ID, "by", actor.ID, "forced", req.Force)
	h.writeJSON(w, http.StatusOK, toBookingJSON(updated))
	go h.rescheduleSideEffects(*updated, updated.EventTypeID, previousStart, previousEnd) // #nosec G118 -- its own context, as for RescheduleBooking
}

// CancelStaffBooking handles POST /v1/staff/bookings/{id}/cancel.
func (h *Handler) CancelStaffBooking(w http.ResponseWriter, r *http.Request) {
	actor, _ := userFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	b := h.loadManagedBooking(w, r, actor)
	if b == nil {
		return
	}
	who := strings.TrimSpace(actor.Name)
	if who == "" {
		who = actor.Email
	}
	if err := h.bookingSvc.CancelByID(r.Context(), b.ID, "Cancelled by "+who); err != nil {
		switch {
		case errors.Is(err, booking.ErrAlreadyCancelled):
			h.writeError(w, http.StatusConflict, "booking already cancelled")
		case errors.Is(err, booking.ErrNotFound):
			h.writeError(w, http.StatusNotFound, "booking not found")
		default:
			h.logger.ErrorContext(r.Context(), "staff cancel", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
		}
		return
	}
	cancelled, err := h.bookingSvc.Get(r.Context(), b.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "staff cancel: reload", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.logger.InfoContext(r.Context(), "staff booking cancelled", "booking_id", b.ID, "by", actor.ID)
	h.writeJSON(w, http.StatusOK, toBookingJSON(cancelled))
	go h.cancelSideEffects(*cancelled) // #nosec G118 -- its own context, as for CancelBooking
}
