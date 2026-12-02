-- +goose Up
-- Fork migration (wisegrid): which signed-in staff member created a booking (Schedule page).
-- NULL = the booker made it themselves (public page, embed, API, assistant). Sent in the
-- webhook payload so a CRM can credit the staff member who booked it.
ALTER TABLE bookings ADD COLUMN created_by TEXT REFERENCES users(id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE bookings DROP COLUMN created_by;
