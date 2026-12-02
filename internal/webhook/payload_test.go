package webhook

import "testing"

func TestBuildData_defaultSetMatchesOriginalShape(t *testing.T) {
	bd := enrichedBooking{
		core: BookingPayload{
			ID: "b1", EventTypeSlug: "call", HostID: "h1",
			StartAt: "2026-06-15T09:00:00Z", EndAt: "2026-06-15T09:30:00Z",
			Status: "confirmed", CreatedAt: "2026-06-14T00:00:00Z",
			// optional fields empty → omitted
		},
		// enrichment present but must NOT leak via the default set
		attendeeEmail: "bob@example.com",
		hostEmail:     "host@example.com",
		answers:       []map[string]string{{"question": "Topic", "answer": "Demo"}},
	}
	d := buildData(bd, defaultFields)
	for _, k := range []string{"id", "event_type_slug", "host_id", "start_at", "end_at", "status", "created_at"} {
		if _, ok := d[k]; !ok {
			t.Errorf("default payload missing %q", k)
		}
	}
	for _, k := range []string{"location_value", "cancellation_reason", "previous_start_at", "previous_end_at"} {
		if _, ok := d[k]; ok {
			t.Errorf("default payload should omit empty optional %q", k)
		}
	}
	for _, k := range []string{"attendee_email", "attendee_name", "answers", "host_email", "event_type_name"} {
		if _, ok := d[k]; ok {
			t.Errorf("default payload must not include %q (backwards-compat)", k)
		}
	}
}

func TestBuildData_includesOnlySelected(t *testing.T) {
	bd := enrichedBooking{
		core:          BookingPayload{ID: "b1", Status: "confirmed"},
		attendeeEmail: "bob@example.com",
		answers:       []map[string]string{{"question": "Topic", "answer": "Demo"}},
	}
	d := buildData(bd, []string{FieldAttendeeEmail, FieldAnswers})
	if len(d) != 2 {
		t.Fatalf("expected exactly 2 fields, got %d: %v", len(d), d)
	}
	if d[FieldAttendeeEmail] != "bob@example.com" {
		t.Errorf("attendee_email = %v", d[FieldAttendeeEmail])
	}
	if _, ok := d[FieldID]; ok {
		t.Error("id must not be present when not selected")
	}
	ans, ok := d[FieldAnswers].([]map[string]string)
	if !ok || len(ans) != 1 || ans[0]["answer"] != "Demo" {
		t.Errorf("answers not carried correctly: %v", d[FieldAnswers])
	}
}

func TestBuildData_omitsEmptyOptionalEvenWhenSelected(t *testing.T) {
	bd := enrichedBooking{core: BookingPayload{ID: "b1"}}
	d := buildData(bd, []string{FieldID, FieldCancelReason, FieldLocation})
	if _, ok := d[FieldCancelReason]; ok {
		t.Error("empty cancellation_reason should be omitted")
	}
	if _, ok := d[FieldID]; !ok {
		t.Error("id should be present")
	}
}

func TestValidFields_dropsUnknown(t *testing.T) {
	got := ValidFields([]string{"id", "bogus", "attendee_email", ""})
	if len(got) != 2 || got[0] != "id" || got[1] != "attendee_email" {
		t.Errorf("ValidFields = %v; want [id attendee_email]", got)
	}
}

func TestBuildData_newFieldsAreOptInAndShaped(t *testing.T) {
	for _, f := range []string{FieldLocationType, FieldHosts, FieldAttendees, FieldCreatedBy} {
		if !validField[f] {
			t.Errorf("%q must be selectable", f)
		}
		for _, d := range defaultFields {
			if d == f {
				t.Errorf("%q must not be in defaultFields", f)
			}
		}
	}
	bd := enrichedBooking{
		core:         BookingPayload{ID: "b1"},
		locationType: "google_meet",
		hosts:        []map[string]any{{"id": "h1", "name": "A", "email": "a@x", "is_primary": true, "is_optional": false}},
		attendees:    []map[string]any{{"name": "Bob", "email": "bob@x", "is_organizer": true}},
		createdBy:    map[string]string{"id": "u1", "name": "Staff", "email": "s@x"},
	}
	all := []string{FieldLocationType, FieldHosts, FieldAttendees, FieldCreatedBy}
	d := buildData(bd, all)
	if len(d) != 4 || d[FieldLocationType] != "google_meet" || d[FieldCreatedBy].(map[string]string)["id"] != "u1" {
		t.Errorf("selected fields = %v", d)
	}
	if got := d[FieldHosts].([]map[string]any); len(got) != 1 || got[0]["is_primary"] != true {
		t.Errorf("hosts = %v", got)
	}
	// Not selected: absent. NULL created_by / empty location_type: omitted; lists stay [].
	if d := buildData(bd, []string{FieldID}); len(d) != 1 {
		t.Errorf("unselected new fields leaked: %v", d)
	}
	d = buildData(enrichedBooking{core: BookingPayload{ID: "b1"}, hosts: []map[string]any{}, attendees: []map[string]any{}}, all)
	if _, ok := d[FieldCreatedBy]; ok {
		t.Error("created_by must be omitted when NULL")
	}
	if _, ok := d[FieldLocationType]; ok {
		t.Error("empty location_type must be omitted")
	}
	if h, ok := d[FieldHosts].([]map[string]any); !ok || len(h) != 0 {
		t.Errorf("hosts must be present and empty, got %v", d[FieldHosts])
	}
	if a, ok := d[FieldAttendees].([]map[string]any); !ok || len(a) != 0 {
		t.Errorf("attendees must be present and empty, got %v", d[FieldAttendees])
	}
}
