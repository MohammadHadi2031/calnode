package webhook_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/webhook"
)

const (
	testUserID = "user-test-01"
	otherUser  = "user-test-02"
)

type env struct {
	svc *webhook.Service
	db  *sql.DB
}

func newEnv(t *testing.T) *env {
	t.Helper()
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	ctx := context.Background()
	for _, u := range []struct{ id, email, name string }{
		{testUserID, "test@example.com", "Test User"},
		{otherUser, "other@example.com", "Other User"},
	} {
		database.ExecContext(ctx,
			`INSERT INTO users (id, email, name) VALUES (?, ?, ?)`, u.id, u.email, u.name)
	}

	svc, err := webhook.New(database, "")
	if err != nil {
		t.Fatalf("webhook.New: %v", err)
	}
	return &env{svc: svc, db: database}
}

// ---------------------------------------------------------------------------
// Encryption key validation
// ---------------------------------------------------------------------------

func TestNew_badKeyReturnsError(t *testing.T) {
	database, _ := db.Open("sqlite://:memory:")
	db.Migrate(database)
	defer database.Close()

	if _, err := webhook.New(database, "not-hex"); err == nil {
		t.Error("expected error for non-hex key")
	}
	if _, err := webhook.New(database, "010203"); err == nil {
		t.Error("expected error for key that is too short")
	}
}

func TestNew_emptyKeyUsesEphemeral(t *testing.T) {
	database, _ := db.Open("sqlite://:memory:")
	db.Migrate(database)
	defer database.Close()

	svc, err := webhook.New(database, "")
	if err != nil || svc == nil {
		t.Fatalf("unexpected error with empty key: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Create / List / Delete
// ---------------------------------------------------------------------------

func TestCreate_returnsWebhookAndSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, secret, err := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if wh.ID == "" {
		t.Error("expected non-empty ID")
	}
	if wh.URL != "https://example.com/hook" {
		t.Errorf("URL = %q", wh.URL)
	}
	if len(wh.Events) != 1 || wh.Events[0] != "booking.created" {
		t.Errorf("Events = %v", wh.Events)
	}
	if !wh.IsActive {
		t.Error("expected IsActive = true")
	}
	if len(secret) != 64 {
		t.Errorf("secret length = %d; want 64 hex chars", len(secret))
	}
}

func TestCreate_secretIsDecodableHex(t *testing.T) {
	e := newEnv(t)
	_, secret, err := e.svc.Create(context.Background(), testUserID, "https://example.com/hook",
		[]string{"booking.created"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	b, err := hex.DecodeString(secret)
	if err != nil {
		t.Fatalf("secret is not valid hex: %v", err)
	}
	if len(b) != 32 {
		t.Errorf("decoded secret = %d bytes; want 32", len(b))
	}
}

func TestList_returnsCreatedWebhooks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	items, _ := e.svc.List(ctx, testUserID)
	if len(items) != 0 {
		t.Errorf("initial list len = %d; want 0", len(items))
	}

	e.svc.Create(ctx, testUserID, "https://a.example.com/hook", []string{"booking.created"})
	e.svc.Create(ctx, testUserID, "https://b.example.com/hook", []string{"booking.cancelled"})
	e.svc.Create(ctx, otherUser, "https://c.example.com/hook", []string{"booking.created"})

	items, err := e.svc.List(ctx, testUserID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 2 {
		t.Errorf("list len = %d; want 2", len(items))
	}
}

func TestDelete_removesOwnWebhook(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})
	if err := e.svc.Delete(ctx, testUserID, wh.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	items, _ := e.svc.List(ctx, testUserID)
	if len(items) != 0 {
		t.Error("webhook should be gone after delete")
	}
}

func TestDelete_cannotDeleteOtherUsersWebhook(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})

	if err := e.svc.Delete(ctx, otherUser, wh.ID); err == nil {
		t.Fatal("expected error deleting another user's webhook")
	}
}

func TestDelete_unknownIDReturnsNotFound(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.Delete(context.Background(), testUserID, "no-such-id"); err == nil {
		t.Fatal("expected ErrNotFound for unknown webhook")
	}
}

// A paused webhook gets nothing queued; resumed, it gets new events again, but
// nothing from the paused period. Another user cannot pause it.
func TestUpdate_pauseAndResume(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})
	p := webhook.BookingPayload{HostID: testUserID, Status: "confirmed"}
	off, on := false, true
	count := func() int {
		var n int
		e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE webhook_id = ?`, wh.ID).Scan(&n)
		return n
	}

	if err := e.svc.Update(ctx, "someone-else", wh.ID, nil, nil, &off); err != webhook.ErrNotFound {
		t.Fatalf("pause by another user: %v; want ErrNotFound", err)
	}
	if err := e.svc.Update(ctx, testUserID, wh.ID, nil, nil, &off); err != nil {
		t.Fatalf("pause: %v", err)
	}
	list, _ := e.svc.List(ctx, testUserID)
	if len(list) != 1 || list[0].IsActive {
		t.Fatalf("after pause List = %+v; want one inactive webhook", list)
	}
	e.svc.Enqueue(ctx, "booking.created", p)
	if n := count(); n != 0 {
		t.Errorf("deliveries while paused = %d; want 0", n)
	}

	if err := e.svc.Update(ctx, testUserID, wh.ID, nil, nil, &on); err != nil {
		t.Fatalf("resume: %v", err)
	}
	e.svc.Enqueue(ctx, "booking.created", p)
	if n := count(); n != 1 {
		t.Errorf("deliveries after resume = %d; want 1 (the new event only)", n)
	}
}

// ---------------------------------------------------------------------------
// Enqueue
// ---------------------------------------------------------------------------

func TestEnqueue_createsDeliveryAndJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})

	p := webhook.BookingPayload{
		EventTypeSlug: "30-min",
		HostID:        testUserID,
		StartAt:       "2026-06-15T09:00:00Z",
		EndAt:         "2026-06-15T09:30:00Z",
		Status:        "confirmed",
		CreatedAt:     "2026-06-14T15:00:00Z",
	}
	if err := e.svc.Enqueue(ctx, "booking.created", p); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var deliveryCount int
	e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM webhook_deliveries WHERE webhook_id = ?`, wh.ID).
		Scan(&deliveryCount)
	if deliveryCount != 1 {
		t.Errorf("delivery count = %d; want 1", deliveryCount)
	}

	var jobCount int
	e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE type = 'webhook.deliver' AND status = 'pending'`).
		Scan(&jobCount)
	if jobCount != 1 {
		t.Errorf("job count = %d; want 1", jobCount)
	}
}

func TestEnqueue_doesNotFireForNonSubscribedEvent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})

	p := webhook.BookingPayload{
		HostID: testUserID,
		Status: "cancelled",
	}
	if err := e.svc.Enqueue(ctx, "booking.cancelled", p); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var count int
	e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries`).Scan(&count)
	if count != 0 {
		t.Errorf("delivery count = %d; want 0 (wrong event subscribed)", count)
	}
}

func TestEnqueue_doesNotFireForDifferentHost(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})

	p := webhook.BookingPayload{
		HostID: otherUser, // booking belongs to a different host
		Status: "confirmed",
	}
	if err := e.svc.Enqueue(ctx, "booking.created", p); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var count int
	e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries`).Scan(&count)
	if count != 0 {
		t.Errorf("delivery count = %d; want 0 (wrong host)", count)
	}
}

func TestEnqueue_firesAllMatchingWebhooks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	e.svc.Create(ctx, testUserID, "https://a.example.com/hook", []string{"booking.created"})
	e.svc.Create(ctx, testUserID, "https://b.example.com/hook", []string{"booking.created", "booking.cancelled"})

	p := webhook.BookingPayload{
		HostID: testUserID,
		Status: "confirmed",
	}
	if err := e.svc.Enqueue(ctx, "booking.created", p); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var count int
	e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries`).Scan(&count)
	if count != 2 {
		t.Errorf("delivery count = %d; want 2 (both webhooks match)", count)
	}
}

// ---------------------------------------------------------------------------
// ListDeliveries
// ---------------------------------------------------------------------------

func TestListDeliveries_requiresOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})

	if _, err := e.svc.ListDeliveries(ctx, otherUser, wh.ID); err == nil {
		t.Error("expected error listing deliveries as non-owner")
	}
}

func TestListDeliveries_returnsEmptyInitially(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})

	deliveries, err := e.svc.ListDeliveries(ctx, testUserID, wh.ID)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 0 {
		t.Errorf("len = %d; want 0", len(deliveries))
	}
}

func TestListDeliveries_showsPendingAfterEnqueue(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})
	e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{
		HostID: testUserID, Status: "confirmed",
	})

	deliveries, err := e.svc.ListDeliveries(ctx, testUserID, wh.ID)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("len = %d; want 1", len(deliveries))
	}
	if deliveries[0].Status != "pending" {
		t.Errorf("status = %q; want pending", deliveries[0].Status)
	}
	if deliveries[0].Event != "booking.created" {
		t.Errorf("event = %q; want booking.created", deliveries[0].Event)
	}
}

// ---------------------------------------------------------------------------
// Signing
// ---------------------------------------------------------------------------

func TestSign_matchesManualHMAC(t *testing.T) {
	secret := []byte("test-secret-for-unit-test-only")
	payload := []byte(`{"event":"booking.created"}`)

	got := webhook.Sign(secret, payload)

	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if got != want {
		t.Errorf("Sign = %q; want %q", got, want)
	}
}

// ---------------------------------------------------------------------------
// DecryptSecret round-trip
// ---------------------------------------------------------------------------

func TestDecryptSecret_roundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	wh, plainSecret, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook",
		[]string{"booking.created"})

	var encSecret string
	e.db.QueryRowContext(ctx,
		`SELECT secret_enc FROM webhooks WHERE id = ?`, wh.ID).Scan(&encSecret)

	decrypted, err := e.svc.DecryptSecret(encSecret)
	if err != nil {
		t.Fatalf("DecryptSecret: %v", err)
	}
	if hex.EncodeToString(decrypted) != plainSecret {
		t.Error("decrypted secret does not match the plain secret shown at creation")
	}
}

// ---------------------------------------------------------------------------
// Scope (wisegrid fork): "all" fires for every host's bookings while the owner is
// an active admin, and each webhook fires at most once per event.
// ---------------------------------------------------------------------------

func deliveryCount(t *testing.T, e *env) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func allScopeWebhook(t *testing.T, e *env, owner string) string {
	t.Helper()
	ctx := context.Background()
	wh, _, err := e.svc.Create(ctx, owner, "https://example.com/all", []string{"booking.created"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := e.svc.SetScope(ctx, owner, wh.ID, webhook.ScopeAll); err != nil {
		t.Fatalf("SetScope: %v", err)
	}
	return wh.ID
}

func TestScope_defaultIsOwn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})
	got, err := e.svc.Scope(ctx, testUserID, wh.ID)
	if err != nil || got != webhook.ScopeOwn {
		t.Fatalf("Scope = %q, %v; want own", got, err)
	}
	list, _ := e.svc.List(ctx, testUserID)
	if len(list) != 1 || list[0].Scope != webhook.ScopeOwn {
		t.Fatalf("List scope = %+v; want own", list)
	}
}

func TestSetScope_rejectsUnknownAndOthersWebhook(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})
	if err := e.svc.SetScope(ctx, testUserID, wh.ID, "everyone"); err == nil {
		t.Error("SetScope accepted an unknown scope")
	}
	if err := e.svc.SetScope(ctx, otherUser, wh.ID, webhook.ScopeAll); err != webhook.ErrNotFound {
		t.Errorf("SetScope on another user's webhook = %v; want ErrNotFound", err)
	}
}

func TestEnqueue_scopeAllFiresForOtherHostsWhenOwnerIsAdmin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.db.Exec(`UPDATE users SET is_admin = 1 WHERE id = ?`, testUserID)
	allScopeWebhook(t, e, testUserID)

	if err := e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{HostID: otherUser}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if n := deliveryCount(t, e); n != 1 {
		t.Errorf("deliveries = %d; want 1 (admin's all-scope webhook hears other hosts)", n)
	}
}

func TestEnqueue_scopeAllStillSubscriptionFiltered(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.db.Exec(`UPDATE users SET is_admin = 1 WHERE id = ?`, testUserID)
	allScopeWebhook(t, e, testUserID) // booking.created only

	e.svc.Enqueue(ctx, "booking.cancelled", webhook.BookingPayload{HostID: otherUser})
	if n := deliveryCount(t, e); n != 0 {
		t.Errorf("deliveries = %d; want 0 (not subscribed to booking.cancelled)", n)
	}
}

func TestEnqueue_scopeAllIgnoredUnlessOwnerIsActiveAdmin(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]string{
		"member":         `UPDATE users SET is_admin = 0, is_owner = 0 WHERE id = ?`,
		"archived admin": `UPDATE users SET is_admin = 1, archived_at = '2026-01-01T00:00:00Z' WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			allScopeWebhook(t, e, testUserID)
			if _, err := e.db.Exec(setup, testUserID); err != nil {
				t.Fatalf("setup: %v", err)
			}
			e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{HostID: otherUser})
			if n := deliveryCount(t, e); n != 0 {
				t.Errorf("deliveries = %d; want 0", n)
			}
			// Its own bookings still reach it, as for any webhook.
			e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{HostID: testUserID})
			if n := deliveryCount(t, e); n != 1 {
				t.Errorf("deliveries for own booking = %d; want 1", n)
			}
		})
	}
}

func TestEnqueue_ownerIsOwnerCountsAsAdmin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.db.Exec(`UPDATE users SET is_owner = 1, is_admin = 0 WHERE id = ?`, testUserID)
	allScopeWebhook(t, e, testUserID)
	e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{HostID: otherUser})
	if n := deliveryCount(t, e); n != 1 {
		t.Errorf("deliveries = %d; want 1", n)
	}
}

// The admin hosts the booking AND is passed as an extra recipient AND the webhook is
// workspace-wide: still one delivery.
func TestEnqueue_firesOncePerWebhookWhateverMatches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.db.Exec(`UPDATE users SET is_admin = 1 WHERE id = ?`, testUserID)
	allScopeWebhook(t, e, testUserID)

	e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{HostID: testUserID}, testUserID, testUserID)
	if n := deliveryCount(t, e); n != 1 {
		t.Errorf("deliveries = %d; want 1", n)
	}
}

// Extra recipients (the owners on booking.email_failed) get their own-scope webhooks.
func TestEnqueue_alsoUserIDsReachTheirOwnWebhooks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.Create(ctx, otherUser, "https://example.com/owner", []string{"booking.email_failed"})

	e.svc.Enqueue(ctx, "booking.email_failed", webhook.BookingPayload{HostID: testUserID}, otherUser)
	if n := deliveryCount(t, e); n != 1 {
		t.Errorf("deliveries = %d; want 1", n)
	}
}

// The new opt-in fields, loaded from real rows: hosts primary-first then by name,
// organizer first, created_by joined to users, and an unconfigured webhook unchanged.
func TestEnqueue_hostsAttendeesCreatedByLocationType(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO users (id, email, name) VALUES ('h-zed', 'zed@example.com', 'Zed')`,
		`INSERT INTO users (id, email, name) VALUES ('h-amy', 'amy@example.com', 'Amy')`,
		`INSERT INTO event_types (id, user_id, slug, name, duration_minutes) VALUES ('et1', 'user-test-01', 'call', 'Call', 30)`,
		`INSERT INTO bookings (id, event_type_id, host_id, start_at, end_at, status, location_type, created_by)
		 VALUES ('b1', 'et1', 'h-zed', '2026-06-15T09:00:00Z', '2026-06-15T09:30:00Z', 'confirmed', 'google_meet', 'user-test-02')`,
		`INSERT INTO bookings (id, event_type_id, host_id, start_at, end_at, status, location_type)
		 VALUES ('b2', 'et1', 'h-zed', '2026-06-16T09:00:00Z', '2026-06-16T09:30:00Z', 'confirmed', 'link')`,
		`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary, is_optional) VALUES ('bh1', 'b1', 'user-test-01', 0, 1)`,
		`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary, is_optional) VALUES ('bh2', 'b1', 'h-zed', 1, 0)`,
		`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary, is_optional) VALUES ('bh3', 'b1', 'h-amy', 0, 0)`,
		`INSERT INTO booking_attendees (id, booking_id, name, email, is_organizer) VALUES ('a1', 'b1', 'Guest', 'guest@example.com', 0)`,
		`INSERT INTO booking_attendees (id, booking_id, name, email, is_organizer) VALUES ('a2', 'b1', 'Bob', 'bob@example.com', 1)`,
	} {
		if _, err := e.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	wh, _, _ := e.svc.Create(ctx, testUserID, "https://example.com/hook", []string{"booking.created"})
	all := []string{"id", "location_type", "hosts", "attendees", "created_by"}
	if err := e.svc.Update(ctx, testUserID, wh.ID, nil, &all, nil); err != nil {
		t.Fatal(err)
	}
	allScopeWebhook(t, e, testUserID) // a second webhook with no field config (default set)

	data := func(bookingID, webhookID string) map[string]any {
		t.Helper()
		if err := e.svc.Enqueue(ctx, "booking.created", webhook.BookingPayload{ID: bookingID, HostID: testUserID}); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := e.db.QueryRowContext(ctx, `SELECT payload FROM webhook_deliveries
			WHERE webhook_id = ? AND booking_id = ? ORDER BY rowid DESC LIMIT 1`, webhookID, bookingID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var env struct{ Data map[string]any }
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatal(err)
		}
		return env.Data
	}

	d := data("b1", wh.ID)
	if d["location_type"] != "google_meet" {
		t.Errorf("location_type = %v", d["location_type"])
	}
	var ids []string
	for _, h := range d["hosts"].([]any) {
		ids = append(ids, h.(map[string]any)["id"].(string))
	}
	if strings.Join(ids, ",") != "h-zed,h-amy,user-test-01" { // primary first, then by name (Amy, Test User)
		t.Errorf("hosts order = %v", ids)
	}
	first := d["hosts"].([]any)[0].(map[string]any)
	if first["is_primary"] != true || first["is_optional"] != false || first["email"] != "zed@example.com" || first["name"] != "Zed" {
		t.Errorf("primary host = %v", first)
	}
	if last := d["hosts"].([]any)[2].(map[string]any); last["is_optional"] != true {
		t.Errorf("optional host = %v", last)
	}
	at := d["attendees"].([]any)
	if len(at) != 2 || at[0].(map[string]any)["email"] != "bob@example.com" || at[0].(map[string]any)["is_organizer"] != true ||
		at[1].(map[string]any)["is_organizer"] != false {
		t.Errorf("attendees = %v", at)
	}
	cb, _ := d["created_by"].(map[string]any)
	if cb["id"] != "user-test-02" || cb["name"] != "Other User" || cb["email"] != "other@example.com" {
		t.Errorf("created_by = %v", d["created_by"])
	}

	d = data("b2", wh.ID) // booker-made: NULL created_by, no seats rows
	if _, ok := d["created_by"]; ok {
		t.Errorf("created_by must be omitted for a booker-made booking: %v", d)
	}
	if h, ok := d["hosts"].([]any); !ok || len(h) != 0 {
		t.Errorf("hosts = %v; want []", d["hosts"])
	}

	// The unconfigured webhook keeps the historical shape.
	var other string
	e.db.QueryRowContext(ctx, `SELECT id FROM webhooks WHERE id != ?`, wh.ID).Scan(&other)
	for _, k := range []string{"hosts", "attendees", "created_by", "location_type"} {
		if _, ok := data("b1", other)[k]; ok {
			t.Errorf("default-field webhook must not carry %q", k)
		}
	}
}
