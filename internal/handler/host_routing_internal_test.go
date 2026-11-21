package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/slots"
)

// Tests for who a booking seats and whose availability decides it: the one host check
// (hostConflicts) behind every path, staff bookings of any set of hosts, optional seats,
// and reschedules scoped to the booking's own hosts.

// giveMemberHours makes the fixture's member available all day, every day.
func (f *staffFixture) giveMemberHours(t *testing.T) {
	t.Helper()
	for d := 0; d < 7; d++ {
		if _, err := f.h.db.Exec(`INSERT INTO availability_rules (id, user_id, day_of_week, start_time, end_time) VALUES (?, ?, ?, '00:00', '23:59')`,
			fmt.Sprintf("mem-rule-%d", d), f.member.ID, d); err != nil {
			t.Fatal(err)
		}
	}
}

// seats returns a booking's hosts as "id" / "id*" (primary) / "id?" (optional), primary first.
func (f *staffFixture) seats(t *testing.T, bookingID string) []string {
	t.Helper()
	rows, err := f.h.db.Query(`SELECT user_id, is_primary, is_optional FROM booking_hosts
		WHERE booking_id = ? ORDER BY is_primary DESC, user_id`, bookingID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		var primary, optional int
		if err := rows.Scan(&id, &primary, &optional); err != nil {
			t.Fatal(err)
		}
		switch {
		case primary == 1:
			id += "*"
		case optional == 1:
			id += "?"
		}
		out = append(out, id)
	}
	return out
}

func (f *staffFixture) staffBook(t *testing.T, as AuthUser, hostIDs []string, start, end, guests string) *httptest.ResponseRecorder {
	t.Helper()
	ids, _ := json.Marshal(hostIDs)
	endField := ""
	if end != "" {
		endField = fmt.Sprintf(`"end_at":%q,`, end)
	}
	return f.as(t, as, f.h.CreateStaffBooking, "POST", "/v1/staff/bookings", fmt.Sprintf(
		`{"host_ids":%s,"event_type_id":%q,"start_at":%q,%s"name":"Walk In","email":"walk@in.example","guests":[%s]}`,
		ids, f.etID, start, endField, guests), "")
}

func (f *staffFixture) publicBookingID(t *testing.T, start string) string {
	t.Helper()
	if code := f.publicBook(t, start); code != http.StatusCreated {
		t.Fatalf("public booking at %s: %d", start, code)
	}
	var id string
	if err := f.h.db.QueryRow(`SELECT id FROM bookings WHERE start_at = ?`, start).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// The Schedule page books exactly the hosts picked, in order, the first being the primary,
// whether or not the event type's roster names them; the event type is only a template.
func TestStaffBooking_anySetOfHosts_firstPickedIsPrimary(t *testing.T) {
	f := newStaffFixture(t)
	f.giveMemberHours(t) // the member is not on intro's roster

	rec := f.staffBook(t, f.owner, []string{f.member.ID, f.owner.ID, f.member.ID}, f.at("10:00"), "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin books member + owner: %d %s", rec.Code, rec.Body.String())
	}
	id := idOf(t, rec)
	if got := f.seats(t, id); !slices.Equal(got, []string{f.member.ID + "*", f.owner.ID}) {
		t.Errorf("seats = %v; want the member primary (picked first) and the owner, once each", got)
	}
	var primary string
	f.h.db.QueryRow(`SELECT host_id FROM bookings WHERE id = ?`, id).Scan(&primary)
	if primary != f.member.ID {
		t.Errorf("bookings.host_id = %s; want the member", primary)
	}

	// Only the member: the owner, alone on the roster, is not added. A guest who is the
	// picked host is dropped; the owner, a roster host who wasn't picked, may be a guest.
	rec = f.staffBook(t, f.owner, []string{f.member.ID}, f.at("12:00"), "",
		fmt.Sprintf("%q,%q", f.member.Email, inviteHostEmail))
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin books the member alone: %d %s", rec.Code, rec.Body.String())
	}
	id = idOf(t, rec)
	if got := f.seats(t, id); !slices.Equal(got, []string{f.member.ID + "*"}) {
		t.Errorf("seats = %v; want only the member", got)
	}
	var guests []string
	rows, _ := f.h.db.Query(`SELECT email FROM booking_attendees WHERE booking_id = ? AND is_organizer = 0`, id)
	for rows.Next() {
		var e string
		rows.Scan(&e)
		guests = append(guests, e)
	}
	rows.Close()
	if !slices.Equal(guests, []string{inviteHostEmail}) {
		t.Errorf("guests = %v; want only the unpicked owner", guests)
	}
}

// Who a staff booking may seat: active users the caller manages or who host the event
// type, at least one of them managed, at most maxStaffHosts.
func TestStaffBooking_hostValidation(t *testing.T) {
	f := newStaffFixture(t)
	f.giveMemberHours(t)
	f.as(t, f.owner, f.h.SetSecretaryHosts, "PUT", "/v1/users/sec-1/secretary-hosts", `{"host_ids":["`+f.owner.ID+`"]}`, f.secretary.ID)
	if _, err := f.h.db.Exec(`INSERT INTO users (id, email, name, iana_timezone, archived_at) VALUES ('gone-1', 'gone@team.example', 'Gone', 'UTC', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	many := make([]string, maxStaffHosts+1)
	for i := range many {
		many[i] = fmt.Sprintf("u-%d", i)
	}
	for _, tc := range []struct {
		name  string
		as    AuthUser
		hosts []string
		want  int
	}{
		{"no hosts", f.owner, []string{" "}, http.StatusBadRequest},
		{"too many", f.owner, many, http.StatusBadRequest},
		{"archived host", f.owner, []string{f.owner.ID, "gone-1"}, http.StatusBadRequest},
		{"unknown host", f.owner, []string{"nobody"}, http.StatusBadRequest},
		// The member is neither managed by the secretary nor on intro's roster.
		{"secretary adds a stranger", f.secretary, []string{f.owner.ID, f.member.ID}, http.StatusForbidden},
		// The owner is on the roster, but the member manages nobody in the list.
		{"member books the owner", f.member, []string{f.owner.ID}, http.StatusForbidden},
		{"secretary books her host", f.secretary, []string{f.owner.ID}, http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := f.staffBook(t, tc.as, tc.hosts, f.at("15:00"), "", ""); rec.Code != tc.want {
				t.Fatalf("%d %s; want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

// makeOptionalMember puts the member on intro as an optional host beside the owner.
func (f *staffFixture) makeOptionalMember(t *testing.T) {
	t.Helper()
	f.makeCollective(t)
	if _, err := f.h.db.Exec(`UPDATE event_type_hosts SET role = 'optional' WHERE user_id = ?`, f.member.ID); err != nil {
		t.Fatal(err)
	}
}

// An optional host joins a public booking only when free in every sense the required
// hosts are checked for: working hours used to be skipped for them, so an optional host
// was seated on meetings outside their working day.
func TestPublicBooking_optionalHostJoinsOnlyWithinHours(t *testing.T) {
	f := newStaffFixture(t)
	f.makeOptionalMember(t)

	id := f.publicBookingID(t, f.at("10:00")) // the member has no working hours yet
	if got := f.seats(t, id); !slices.Equal(got, []string{f.owner.ID + "*"}) {
		t.Fatalf("seats = %v; want the owner alone (the member is off duty)", got)
	}
	f.giveMemberHours(t)
	id = f.publicBookingID(t, f.at("12:00"))
	if got := f.seats(t, id); !slices.Equal(got, []string{f.owner.ID + "*", f.member.ID + "?"}) {
		t.Fatalf("seats = %v; want the owner, and the member as an optional seat", got)
	}
}

// busyCalendar reports busy (or an error) for every host it is asked about.
type busyCalendar struct {
	*inviteProvider
	busy []slots.Interval
	err  error
}

func (p *busyCalendar) FreeBusy(context.Context, string, time.Time, time.Time) ([]slots.Interval, error) {
	return p.busy, p.err
}

// A reschedule checks the booking's mandatory hosts the way a booking is checked -
// external calendars included, which it used to skip - while an optional host who is
// busy at the new time no longer blocks it.
func TestReschedule_checksCalendarsAndSkipsOptionalSeats(t *testing.T) {
	f := newStaffFixture(t)
	f.makeOptionalMember(t)
	f.giveMemberHours(t)
	id := f.publicBookingID(t, f.at("10:00"))
	f.waitFor(t, inviteBookerEmail, 1)
	// The optional member is busy at 14:00 with an appointment of their own.
	if rec := f.staffBook(t, f.owner, []string{f.member.ID}, f.at("14:00"), "", ""); rec.Code != http.StatusCreated {
		t.Fatalf("member's own appointment: %d %s", rec.Code, rec.Body.String())
	}
	reschedule := func(start string) *httptest.ResponseRecorder {
		return f.as(t, f.owner, f.h.RescheduleBooking, "PATCH", "/v1/bookings/"+id+"/reschedule", `{"start_at":"`+start+`"}`, id)
	}
	if rec := reschedule(f.at("14:00")); rec.Code != http.StatusOK {
		t.Fatalf("reschedule over the optional seat's appointment: %d %s; want 200", rec.Code, rec.Body.String())
	}
	if got := f.seats(t, id); !slices.Contains(got, f.member.ID+"?") {
		t.Errorf("seats = %v; the optional member keeps the invite", got)
	}

	// The owner's calendar is busy 16:00-17:00, then unreadable.
	cal := &busyCalendar{inviteProvider: f.cal, busy: []slots.Interval{{Start: f.day.Add(16 * time.Hour), End: f.day.Add(17 * time.Hour)}}}
	svc := calendar.NewService(f.h.db)
	svc.Register(cal)
	f.h.SetCalendar(svc)
	if rec := reschedule(f.at("16:00")); rec.Code != http.StatusConflict {
		t.Errorf("reschedule onto calendar busy: %d %s; want 409", rec.Code, rec.Body.String())
	}
	cal.err = errors.New("provider down")
	if rec := reschedule(f.at("18:00")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("reschedule with the calendar unreadable: %d %s; want 503", rec.Code, rec.Body.String())
	}

	// A staff move skips the optional seat too: dragging the booking onto 14:30, where the
	// member's appointment still runs, needs no force.
	cal.err, cal.busy = nil, nil
	move := f.as(t, f.owner, f.h.MoveStaffBooking, "PATCH", "/v1/staff/bookings/"+id, `{"start_at":"`+f.at("14:30")+`"}`, id)
	if move.Code != http.StatusOK {
		t.Errorf("staff move over the optional seat: %d %s; want 200", move.Code, move.Body.String())
	}
}

// The manage page and the admin Reschedule panel offer the times the booking's own hosts
// are free, at the booking's own length, not the event type's current roster: here a
// required co-host added after the booking (with no working hours) empties the public
// slots, but the booking can still move. The booking itself doesn't count as busy.
func TestBookingSlots_followTheBookingsOwnHosts(t *testing.T) {
	f := newStaffFixture(t)
	rec := f.staffBook(t, f.owner, []string{f.owner.ID}, f.at("10:00"), f.at("11:00"), "") // 60 min on a 30-min type
	if rec.Code != http.StatusCreated {
		t.Fatalf("staff booking: %d %s", rec.Code, rec.Body.String())
	}
	id := idOf(t, rec)
	f.makeCollective(t) // the member joins intro as a required host, with no hours

	day := f.day.Format("2006-01-02")
	query := "?from=" + day + "&to=" + day + "&tz=UTC"
	starts := func(rec *httptest.ResponseRecorder) map[string]time.Duration {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("slots: %d %s", rec.Code, rec.Body.String())
		}
		var body struct {
			Slots []struct{ Start, End time.Time } `json:"slots"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Duration{}
		for _, s := range body.Slots {
			out[s.Start.UTC().Format("15:04")] = s.End.Sub(s.Start)
		}
		return out
	}

	pub := httptest.NewRequest(http.MethodGet, "/v1/event-types/intro/slots"+query, nil)
	pub.SetPathValue("slug", "intro")
	pubRec := httptest.NewRecorder()
	f.h.GetSlots(pubRec, pub)
	if got := starts(pubRec); len(got) != 0 {
		t.Fatalf("public slots = %v; want none (the new co-host has no hours)", got)
	}

	admin := starts(f.as(t, f.owner, f.h.BookingSlots, "GET", "/v1/bookings/"+id+"/slots"+query, "", id))
	if admin["10:30"] != time.Hour || admin["10:00"] != time.Hour {
		t.Fatalf("booking slots = %v; want 10:00 and 10:30 offered, 60 minutes long", admin)
	}
	if rec := f.as(t, f.member, f.h.BookingSlots, "GET", "/v1/bookings/"+id+"/slots"+query, "", id); rec.Code != http.StatusNotFound {
		t.Errorf("member without a seat: %d; want 404", rec.Code)
	}

	token, err := f.h.bookingSvc.IssueManageToken(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/manage/"+token+"/slots"+query, nil)
	req.SetPathValue("token", token)
	manageRec := httptest.NewRecorder()
	f.h.ManageSlots(manageRec, req)
	if got := starts(manageRec); len(got) != len(admin) {
		t.Errorf("manage slots = %v; want the same as the admin's %v", got, admin)
	}

	// And the reschedule accepts what was offered, keeping the length.
	rec = f.as(t, f.owner, f.h.RescheduleBooking, "PATCH", "/v1/bookings/"+id+"/reschedule", `{"start_at":"`+f.at("10:30")+`"}`, id)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), f.at("11:30")) {
		t.Errorf("reschedule to an offered time: %d %s; want 200 ending 11:30", rec.Code, rec.Body.String())
	}
}

// A secretary of any host seated on a booking manages it, not only the primary host's.
func TestSecretaryOfACoHost_managesTheSharedBooking(t *testing.T) {
	f := newStaffFixture(t)
	f.giveMemberHours(t)
	f.as(t, f.owner, f.h.SetSecretaryHosts, "PUT", "/v1/users/sec-1/secretary-hosts", `{"host_ids":["`+f.member.ID+`"]}`, f.secretary.ID)
	rec := f.staffBook(t, f.owner, []string{f.owner.ID, f.member.ID}, f.at("10:00"), "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("staff booking: %d %s", rec.Code, rec.Body.String())
	}
	id := idOf(t, rec)
	if ok, err := f.h.mayManageBooking(context.Background(), f.secretary, id); err != nil || !ok {
		t.Errorf("mayManageBooking = %v, %v; want true for the co-host's secretary", ok, err)
	}
	rec = f.as(t, f.secretary, f.h.ListBookings, "GET", "/v1/bookings?scope=managed", "", "")
	if !strings.Contains(rec.Body.String(), id) {
		t.Errorf("managed list = %s; want the shared booking", rec.Body.String())
	}
	calURL := "/v1/staff/calendar?from=" + f.at("00:00") + "&to=" + f.day.Add(24*time.Hour).Format(time.RFC3339) + "&host_ids=" + f.member.ID
	rec = f.as(t, f.secretary, f.h.GetStaffCalendar, "GET", calURL, "", "")
	if !strings.Contains(rec.Body.String(), `"can_manage":true`) {
		t.Errorf("calendar = %s; want can_manage on the shared booking", rec.Body.String())
	}
	if rec := f.as(t, f.member, f.h.ListBookings, "GET", "/v1/bookings?scope=managed", "", ""); strings.Contains(rec.Body.String(), id) {
		t.Errorf("a member who is nobody's secretary sees it under managed: %s", rec.Body.String())
	}
}

// The slot engine and booking know three routing modes; create refuses others, as PATCH did.
func TestCreateEventType_refusesUnknownRoutingMode(t *testing.T) {
	f := newStaffFixture(t)
	rec := f.do(t, f.h.CreateEventType, http.MethodPost, "/v1/event-types",
		`{"slug":"ranked","name":"Ranked","duration_minutes":30,"location_type":"phone","location_value":"+31 20 000 0000","routing_mode":"priority"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("routing_mode priority: %d %s; want 400", rec.Code, rec.Body.String())
	}
}
