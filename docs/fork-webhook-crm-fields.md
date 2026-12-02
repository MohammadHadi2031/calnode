# Webhook fields for the CRM sync (wisegrid fork, 0.11.2-wisegrid.17)

The n8n workflow that turns bookings into Meeting records in the Twenty CRM needs every
host, every attendee, the conference platform and who made the booking. The original
payload carries only the primary host and the organizer, and calnode didn't record the
creator at all. Four fields were added. They are opt-in: in `AllFields`, not in
`defaultFields`, so existing webhooks keep their shape until the fields are ticked.

| Field | Shape | When present |
|---|---|---|
| `location_type` | `"google_meet"`, `"teams"`, `"zoom"`, `"livekit"`, ... | omitted when empty |
| `hosts` | `[{"id","name","email","is_primary":bool,"is_optional":bool}]`, primary first, then by name | always when selected (`[]` if none) |
| `attendees` | `[{"name","email","is_organizer":bool}]`, organizer first | always when selected (`[]` if none) |
| `created_by` | `{"id","name","email"}` | only when `bookings.created_by` is set |

## `bookings.created_by`

Migration `90009_booking_created_by.sql` adds `created_by` (users.id, `ON DELETE SET NULL`).
It is set only by `CreateStaffBooking` (the Schedule page), to the signed-in staff member.
Bookings from the public page, embed, assistant, REST API and MCP leave it NULL: the booker
made them. A staff member who books on the public page with their own email therefore has
`created_by` NULL; the receiver can still recognise them by the organizer email.

Bookings made before 0.11.2-wisegrid.17 have NULL. The CRM backfill took the creator from
the "staff booking created" log lines instead.

Code: `enrich` and `buildData` in `internal/webhook/webhook.go`; `CreateParams.CreatedBy`
in `internal/booking`; the field list on the Webhooks page
(`frontend/src/routes/webhooks/+page.svelte`).

Production: the n8n webhook (`/webhook/calcom`) has all four ticked.
