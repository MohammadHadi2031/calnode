package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/calnode/calnode/internal/booking"
)

// RescheduleBooking handles PATCH /v1/bookings/{id}/reschedule (admin — host only).
// Body: {"start_at":"<RFC3339>"}
// The booking keeps its own length.
func (h *Handler) RescheduleBooking(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	id := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)

	var req struct {
		StartAt string `json:"start_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.StartAt == "" {
		h.writeError(w, http.StatusBadRequest, "start_at is required")
		return
	}
	newStart, err := time.Parse(time.RFC3339, req.StartAt)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "start_at must be RFC3339 (e.g. 2026-06-15T09:00:00Z)")
		return
	}
	if newStart.Before(time.Now()) {
		h.writeError(w, http.StatusBadRequest, "start_at cannot be in the past")
		return
	}

	b, err := h.bookingSvc.Get(r.Context(), id)
	if errors.Is(err, booking.ErrNotFound) {
		h.writeError(w, http.StatusNotFound, "booking not found")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "reschedule booking: load", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Who may reschedule: any host with a seat on the booking (co-hosts included), an
	// admin, or a secretary of one of its hosts (mayManageBooking), the same people the
	// Bookings page shows the booking to. Return 404 for unauthorized access to avoid
	// leaking booking IDs.
	if ok, err := h.mayManageBooking(r.Context(), user, id); err != nil {
		h.logger.ErrorContext(r.Context(), "reschedule booking: access", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	} else if !ok {
		h.writeError(w, http.StatusNotFound, "booking not found")
		return
	}
	if b.Status == "cancelled" {
		h.writeError(w, http.StatusConflict, "this booking has been cancelled")
		return
	}

	// Keep the booking's own length. A staff appointment can be longer or shorter than
	// the event type (dragged or resized on the Schedule page).
	previousStart, previousEnd := b.StartAt, b.EndAt
	newEnd := newStart.Add(previousEnd.Sub(previousStart))

	if !h.rescheduleTimeOK(r.Context(), w, b, newStart, newEnd, "reschedule booking") {
		return
	}

	updated, err := h.bookingSvc.Reschedule(r.Context(), id, newStart, newEnd)
	if errors.Is(err, booking.ErrDoubleBooked) {
		h.writeError(w, http.StatusConflict, "that time slot is no longer available")
		return
	}
	if errors.Is(err, booking.ErrAlreadyCancelled) {
		h.writeError(w, http.StatusConflict, "this booking has been cancelled")
		return
	}
	if errors.Is(err, booking.ErrNotFound) {
		h.writeError(w, http.StatusNotFound, "booking not found")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "reschedule booking: update", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	h.writeJSON(w, http.StatusOK, toBookingJSON(updated))

	// Side effects (calendar move, Zoom update, emails, webhook, reminders) are shared
	// with the manage-token reschedule flow — see rescheduleSideEffects in
	// manage_handler.go.
	go h.rescheduleSideEffects(*updated, b.EventTypeID, previousStart, previousEnd) // #nosec G118 -- deliberately its own context.Background(); see rescheduleSideEffects' doc comment
}

// rescheduleTimeOK runs validateRescheduleTime and writes the refusal: 409 when the time
// doesn't work for a host who must attend, 503 when a host's calendar couldn't be read
// (a retry may succeed), 500 otherwise. Shared by the admin and manage-link reschedules.
func (h *Handler) rescheduleTimeOK(ctx context.Context, w http.ResponseWriter, b *booking.Booking, newStart, newEnd time.Time, logTag string) bool {
	err := h.validateRescheduleTime(ctx, b, newStart, newEnd)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errSlotUnavailable):
		h.writeError(w, http.StatusConflict, "that time slot is no longer available")
	case errors.Is(err, errCalendarUnavailable):
		h.writeError(w, http.StatusServiceUnavailable, errCalendarUnavailable.Error())
	default:
		h.logger.ErrorContext(ctx, logTag+": validate time", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}
	return false
}
