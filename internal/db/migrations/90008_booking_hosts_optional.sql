-- +goose Up
-- Fork migration (wisegrid): a seat records whether its host joined as optional ("joins
-- if free"). A reschedule or move checks only the mandatory seats; an optional host who
-- is busy at the new time keeps the invite instead of blocking everyone else. Recorded
-- on the seat, not read from event_type_hosts, because the roster changes after the
-- booking and staff bookings seat people the roster never named.
ALTER TABLE booking_hosts ADD COLUMN is_optional INTEGER NOT NULL DEFAULT 0;

-- Existing optional seats: the non-primary hosts the roster still lists as optional.
UPDATE booking_hosts SET is_optional = 1
WHERE is_primary = 0 AND EXISTS (
    SELECT 1 FROM bookings b
    JOIN event_type_hosts eth ON eth.event_type_id = b.event_type_id
    WHERE b.id = booking_hosts.booking_id AND eth.user_id = booking_hosts.user_id
      AND eth.role = 'optional');

-- +goose Down
ALTER TABLE booking_hosts DROP COLUMN is_optional;
