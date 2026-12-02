# Staff calendar, unavailable blocks and secretaries (wisegrid fork)

The admin **Schedule** page is a week/day calendar. On it you can:
- drag over a time range to create an appointment or an unavailable block;
- drag or resize an appointment to move it;
- cancel an appointment.

Who can use it:
- **Hosts** see and manage their own calendar.
- **Secretaries** manage the hosts an admin assigned to them.
- **Admins** manage every host.

Fork migration: `90002_staff_calendar.sql`.

## Who can manage whom

`canManageHost(actor, host)` is true when any of these holds:
- `actor == host`;
- `actor.is_admin`;
- `secretary_hosts(actor, host)` exists.

A secretary is any user with at least one `secretary_hosts` row. Admins edit these rows from the Members page. A secretary can still be a normal host.

## Unavailable blocks

- `unavailable_blocks(id, user_id, start_at, end_at, title, sync_to_calendar, external_*)` stores time ranges in UTC.
- A block removes the host's slots from the public booking page. `hostAvailableAt` treats a block as being outside working hours, and slot generation counts it as busy.
- With `sync_to_calendar`, Calnode also writes a busy event with no attendees to the host's destination calendar. It moves that event when the block changes and deletes it when the block is deleted.
- Turning the switch off removes the external event.

## API

All endpoints need auth. Times are RFC3339; the server returns UTC.

| Method & path | Who | Body / query | Result |
|---|---|---|---|
| `GET /v1/users/me` | any | | adds `secretary_for: [host_id]` |
| `GET /v1/staff/hosts` | any | | `{hosts:[{id,name,email,timezone,avatar_url,self,has_calendar}], event_types:[{id,slug,name,duration_minutes,location_type,allow_conference_choice,conference_options,routing_mode,hosts:[{id,name,timezone,role}]}]}`: the hosts the caller can manage, and every active event type with its roster |
| `GET /v1/staff/calendar` | any | `from`, `to` (RFC3339, at most 62 days apart), `host_ids` (comma list; default: every manageable host), `external=1` to include calendar busy | `{bookings:[…], unavailable:[…], busy:[…], busy_errors:[…]}`, see below |
| `POST /v1/staff/bookings` | manager of at least one of `host_ids` | `{host_ids:[…],event_type_id,start_at,end_at?,name,email,timezone?,guests?:[email \| {name,email}],conference?,force?}` | `201` booking JSON; `409 {error:"conflicts",conflicts:[…]}` unless `force` |
| `PATCH /v1/staff/bookings/{id}` | manager of the booking's primary host | `{start_at,end_at?,force?}` (`end_at` defaults to start + the current length) | `200` booking JSON; `409` conflicts unless `force` |
| `POST /v1/staff/bookings/{id}/cancel` | manager of the primary host | `{reason?}` | `200` booking JSON |
| `POST /v1/unavailable-blocks` | manager of `host_id` | `{host_id,start_at,end_at,title?,sync_to_calendar?:true,force?}` | `201` block; `409` conflicts (an overlapping booking) unless `force` |
| `PATCH /v1/unavailable-blocks/{id}` | manager | `{start_at?,end_at?,title?,sync_to_calendar?,force?}` | `200` block |
| `DELETE /v1/unavailable-blocks/{id}` | manager | | `204` |
| `GET /v1/secretaries` | admin | | `{assignments:[{secretary_id,host_id}]}` |
| `PUT /v1/users/{id}/secretary-hosts` | admin | `{host_ids:[…]}` (replaces the set; drops the user's own id) | `{host_ids:[…]}` |

Calendar items:

```
booking:     {id, event_type_id, event_type_name, primary_host_id, host_ids:[…], start_at, end_at,
              status, location_type, location_value, attendee_name, attendee_email,
              attendee_timezone, guests:[email], guest_list:[{name,email}], can_manage}
unavailable: {id, host_id, start_at, end_at, title, sync_to_calendar, synced}
busy:        {host_id, start_at, end_at}      // external calendar busy, minus Calnode's own events and blocks
busy_errors: {host_id, error}   // error says why: no mailbox, consent needed, network…
```

Conflicts (`409`):

```
{error:"conflicts", conflicts:[{host_id, host_name,
  kind: "past" | "outside_hours" | "booking" | "unavailable" | "calendar" | "calendar_unchecked",
  detail}]}
```

`past` and `same_start` can't be overridden. Staff can't book or move into the past, and the `idx_bookings_no_double` index refuses a second live booking with the same primary host and the same start, even with `force`. The client shows any other conflict as a warning and resends the request with `force: true`.

## Who a staff appointment seats (0.11.2-wisegrid.16)

Staff book **any set of hosts**: exactly the `host_ids` sent attend, all as required hosts,
and the **first is the primary** (the organizer: their calendar holds the meeting and
mints its Meet/Teams link). The event type is a template - length, location, platforms,
invite - and its roster only pre-fills the dialog: required hosts, plus for a rotation the
host being viewed (or its first person). Optional roster hosts are offered under
**Add host**. Editing the list by hand stops a later event-type change from re-filling it.

Each host must be an active user the caller manages **or** on the event type's roster,
and the caller must manage at least one of them (403 otherwise); at most 20. A guest
whose address is one of the picked hosts is dropped; a roster host who was not picked may
be invited as a guest.

Otherwise:
- Min-notice, max-future, the per-email limits and intake questions are skipped.
- `force` also skips the double-booking check.

Confirmations, invites, Meet/Teams links and reminders work the same as for a public booking.

## Time zones on the page

- The calendar is drawn in the viewer's profile zone. The picker in the header switches the view to any IANA zone for this browser; "Use my zone" switches back. The header sentence and the grid's top-left corner always name the zone in use.
- The new-appointment dialog has its own **time zone**, which starts as the view's zone. Start and end are entered in it, and it is sent as the booking's `timezone`, so the attendees' emails and invites use it. Changing it keeps the selected instant and re-expresses the times. Below the times, one line per distinct zone shows the attendees', the viewer's and the host's local time. Offsets are taken on the appointment's date, so DST is right.
- The appointment popup shows the same lines from `attendee_timezone` and each host's zone.

## Attendees

The dialog has one **Attendees** list with **Add attendee**. The first person is the main contact: they are the booking's organizer and get the confirmation with the reschedule and cancel link. Everyone after them is sent as a guest with their name. The popup lists everyone the same way and offers **Add attendee** on upcoming confirmed appointments the viewer manages. That button calls `POST /v1/bookings/{id}/guests` (docs/fork-host-guests.md), which a secretary of the booking's primary host may now use as well.

## Rules added after review (0.11.2-wisegrid.9)

- **Force only covers hosts you manage.** On an event type with several required hosts,
  booking or moving with `force` still refuses a conflict that belongs to a co-host the
  caller does not manage (a secretary for host A cannot push host B outside their hours).
  Such a conflict carries `"blocking": true` in the 409 and the client offers no
  "save anyway". Admins manage everyone, so nothing changes for them.
- **An appointment that has already ended can't be moved** (409).
- **Hosts aren't guests.** A guest address that belongs to a host of the event type is
  dropped on the public booking page (the host is on the meeting anyway); on the Schedule
  page, one that belongs to a picked host (superseded in wisegrid.16, below).
- The new-appointment dialog defaults to an event type the host runs alone, and shows
  every picked host's local time. (wisegrid.9 sent `co_hosts`; wisegrid.16 replaced it
  with each event type's full roster.)
- Dragging or resizing an **appointment** asks first ("Move this appointment?"), because
  the move emails everyone. Blocks still move straight away.
- **Bookings page for secretaries:** "Hosts I manage" (`GET /v1/bookings?scope=managed`)
  lists the bookings of the hosts they are secretary for. The host, an admin or the
  host's secretary may open, reschedule and cancel a booking there; reschedule keeps
  the booking's own length instead of resetting it to the event type's duration.
- **Slot grid for several hosts:** slot starts follow the event type owner's clock
  (`slots.Request.AlignTZ`), not the first host in priority order, so reordering hosts
  no longer moves every slot. A lone host keeps their own clock.

## Secretaries of any seated host (0.11.2-wisegrid.16)

A secretary manages a booking when they are the secretary of **any** host seated on it,
not only of its primary host: `mayManageBooking`, the Schedule's `can_manage` and the
Bookings page's "Hosts I manage" list all use that rule. `force` still only overrides
conflicts of hosts the caller manages.

## Co-hosts manage their shared bookings (0.11.2-wisegrid.11)

- A host with a seat on a booking (`booking_hosts`), primary or co-host, may reschedule
  and cancel it on the Bookings page and move or cancel it on the Schedule page, where
  it now comes back with `can_manage: true`. Before, only the primary host, an admin or
  the primary host's secretary could, and a co-host's buttons answered
  "booking not found".
- One rule covers every per-booking action: `mayManageBooking` (`staff_access.go`) —
  admin, any seat holder, or the primary host's secretary. The email log, resends and
  adding guests already used it (`canManageBooking`); cancel, reschedule and the
  Schedule's move/cancel now do too. Someone with no seat still gets 404.
- `force` is unchanged: a co-host moving a shared meeting can't push it over a conflict
  of a host they don't manage (the primary host, say); that conflict stays blocking.
- MCP tools keep their own scope (members act on bookings where they are the primary
  host).

## Who made the appointment (0.11.2-wisegrid.17)

`CreateStaffBooking` stores the signed-in staff member in `bookings.created_by`. Webhooks can
send it as `created_by`; see [fork-webhook-crm-fields.md](fork-webhook-crm-fields.md).
