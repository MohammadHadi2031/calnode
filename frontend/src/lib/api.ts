export type User = {
	booking_accent: string;
	handle?: string;
	id: string;
	email: string;
	name: string;
	timezone: string;
	time_format: '12h' | '24h';
	week_start: number; // 0=Sunday, 1=Monday
	date_format: 'dmy' | 'mdy' | 'ymd';
	avatar_url?: string;
	is_admin: boolean;
	is_owner: boolean;
	role: 'owner' | 'admin' | 'member';
	notify_confirmation: boolean;
	notify_cancellation: boolean;
	notify_reschedule: boolean;
	notify_reminder: boolean;
	notify_host_booking: boolean;
	notify_host_cancel: boolean;
	notify_host_reschedule: boolean;
	/** Fork: the host's own reminder of an upcoming meeting (docs/fork-reminders.md). */
	notify_host_reminder?: boolean;
	/** Fork: ids of the hosts this user is a secretary for (absent or empty = none). */
	secretary_for?: string[];
};

export type EventType = {
	/** Lower first on public person/team pages; ties sort by name, then slug. */
	display_order: number;
	allow_phone_call: boolean;
	/** Additional guest emails a booker may add (0..50; 0 = no guest field). */
	max_guests: number;
	/** Derived: the booker is offered a choice of video platform. */
	allow_conference_choice: boolean;
	/** Video platforms offered beside location_type (google_meet | teams | zoom), as stored.
	 *  Only in effect when location_type is itself one of them. */
	conference_options: string[];
	/** Time zone the provider calendar invite is written in. */
	invite_timezone: 'attendee' | 'host' | 'utc';
	id: string;
	slug: string;
	name: string;
	description?: string;
	duration_minutes: number;
	// How often a booking can START, independent of how long it runs. Defaults to the
	// duration on create; editable so a 45-minute meeting can still be offered on the hour.
	slot_interval_minutes: number;
	is_active: boolean;
	is_public: boolean;
	/** Show already-booked times struck through on the booking page instead of hiding
	 *  them. Off by default: the slots endpoint is public, so this makes the host's
	 *  booked hours visible to anyone with the link. */
	show_taken_slots: boolean;
	/** Who sends the booker's calendar invite. 'calendar': each host's connected calendar,
	 *  from the host's own address. 'calnode': Calnode's own invite, from the email sender
	 *  in Settings → Email, so no host's personal address reaches the booker. */
	invite_delivery: 'calendar' | 'calnode';
	/** Whether Calnode can currently send invites (a sender and working email). Only
	 *  returned on the single event type GET. */
	invite_sender_ready?: boolean;
	location_type: string;
	location_value?: string;
	buffer_before_minutes: number;
	buffer_after_minutes: number;
	min_notice_minutes: number;
	max_future_days: number;
	max_active_bookings: number;
	price_cents: number; // 0 = free
	currency: string;    // ISO 4217, lowercase (e.g. "usd")
	created_at: string;
	subj_confirmation?: string;
	subj_cancellation?: string;
	subj_reschedule?: string;
	subj_reminder?: string;
	msg_confirmation?: string;
	msg_cancellation?: string;
	msg_reschedule?: string;
	msg_reminder?: string;
	/** Overrides the conversational assistant's opening chat line; unset = built-in translated default. */
	msg_greeting?: string;
	reminders: number[]; // hours_before values
	routing_mode: 'fixed' | 'round_robin' | 'collective';
	rr_strategy: 'even' | 'soonest' | 'priority';
	/** True when archived — hidden from the default list, is_active forced off. Reversible. */
	archived?: boolean;
	/** True if the current user owns this event type; false if they only host it (read-only). */
	owned?: boolean;
	/** Owner identity, returned only when the viewer is a read-only host. */
	owner_name?: string;
	owner_email?: string;
};

export type EventTypeHost = {
	user_id: string;
	name: string;
	email: string;
	avatar_url?: string;
	role: 'required' | 'rotation' | 'optional';
	priority: number;
	archived: boolean;
};

export type Question = {
	id: string;
	event_type_id: string;
	label: string;
	type: 'text' | 'select' | 'checkbox';
	options?: string[];
	required: boolean;
	position: number;
};

export type Booking = {
	id: string;
	event_type_slug: string;
	start_at: string;
	end_at: string;
	status: 'confirmed' | 'cancelled';
	attendees: { name: string; email: string }[];
	created_at: string;
	host_name?: string; // populated only in the admin "All bookings" view
	location_value?: string;
	/** Payment fields — present only for paid bookings (omitted when free). */
	payment_status?: 'pending' | 'paid' | 'refunded';
	amount_paid_cents?: number;
	amount_paid_currency?: string;
	/** The booker's RSVP to a Calnode-sent invite; absent until an answer arrives. */
	rsvp_status?: 'accepted' | 'declined' | 'tentative';
	/** The booker's confirmation was not delivered (failed after retry, or bounced). */
	confirm_failed?: boolean;
};

/** One logged attempt at a booking email (GET /v1/bookings/{id}/emails). */
export type BookingEmail = {
	id: string;
	kind: 'confirmation' | 'cancellation' | 'reschedule' | 'reminder';
	role: 'attendee' | 'guest' | 'host';
	recipient: string;
	subject: string;
	status: 'queued' | 'sent' | 'failed' | 'bounced';
	error?: string;
	created_at: string;
	updated_at: string;
};

export type APIKey = {
	id: string;
	name: string;
	created_at: string;
	last_used_at?: string;
};

export type OAuthConnection = {
	id: string;
	client_name: string;
	created_at: string;
	last_used_at?: string;
	expires_at: string;
};

export type Webhook = {
	id: string;
	url: string;
	events: string[];
	fields?: string[];
	/** 'own' = bookings its owner hosts; 'all' = every booking (admins only). */
	scope?: 'own' | 'all';
	is_active: boolean;
	created_at: string;
};

export type WebhookDelivery = {
	id: string;
	webhook_id: string;
	event: string;
	status: string;
	booking_id?: string;
	response_status?: number;
	attempt_count: number;
	last_attempted_at?: string;
};

export type CalendarConnection = {
	id: string;
	provider: string;
	account_email: string;
	is_destination: boolean;
	check_conflicts: boolean;
};

export type CalendarPick = {
	id: string;
	name: string;
	primary: boolean;
	writable: boolean; // false for a read-only shared calendar: valid for conflicts, not as a write target
	check_conflicts: boolean;
	is_destination: boolean;
};

export type CalendarStatus = {
	connected: boolean;
	configured?: boolean;
	calendar_id?: string;
	provider?: string;    // destination provider name, when connected
	providers?: string[]; // configured providers available to connect
	connections?: CalendarConnection[]; // all connected calendars (many checked, one destination)
	unconfigured_providers?: string[]; // providers Calnode supports but this instance has no credentials for
	teams_workspace?: string; // the workspace Teams mailbox, when an admin set one: Teams links need no connection
};

export type EmailSettings = {
	smtp_host: string;
	smtp_port: string;
	smtp_user: string;
	smtp_pass_set: boolean; // true when a password is stored; never returned directly
	smtp_tls: boolean;
	smtp_starttls: boolean;
	email_from: string;
	email_from_name: string;
	resend_api_key_set: boolean; // true when a key is stored; never returned directly
	// Which path mail actually goes out over. "SMTP fields are filled in" and "mail is
	// being delivered over SMTP" can differ, so the server reports the live answer.
	transport: 'none' | 'smtp' | 'resend_api';
	enabled: boolean;
	/** RSVP tracking for invites Calnode sends: the Resend inbound address RSVPs are routed
	 *  through (e.g. rsvp@reply.example.com). */
	rsvp_address: string;
	resend_webhook_secret_set: boolean; // never returned directly
	/** True when address, webhook secret and Resend API key are all present. */
	rsvp_tracking: boolean;
	/** Where Resend must deliver email.received: this instance's BASE_URL + the inbound path. */
	rsvp_webhook_url: string;
};

export type GoogleSettings = {
	client_id: string;
	client_secret_set: boolean;
	configured: boolean;
	/** Identity host the server builds OAuth redirect URIs from. */
	base_url: string;
};

export type ZoomSettings = {
	client_id: string;
	client_secret_set: boolean;
	configured: boolean;
	/** Exact redirect URI to register in the Zoom Marketplace app. */
	redirect_uri: string;
};

export type TeamsSettings = {
	available: boolean; // this server can use a workspace Teams account at all
	reason?: string;    // why not, when !available
	mailbox: string;    // '' = not set
};

export type TeamsCheck = {
	ok: boolean;
	reachable: boolean;
	providers: string[] | null;
	message?: string;
};

export type ZoomStatus = {
	configured: boolean; // a Zoom app is set up for the instance
	connected: boolean;  // the current host has connected their Zoom account
};

export type StripeSettings = {
	publishable_key: string;
	secret_key_set: boolean;
	webhook_secret_set: boolean;
	configured: boolean; // can take a payment AND verify the confirming webhook
	/** The endpoint to register in the Stripe dashboard. */
	webhook_url: string;
};

export type LLMSettings = {
	enabled: boolean;
	endpoint: string;
	model: string;
	api_key_set: boolean;
	configured: boolean;
	/** true when a live client is active (enabled + configured). */
	active: boolean;
	/** admin "additional instructions" appended to the base prompt. */
	extra_instructions: string;
	/** read-only, code-owned base system prompt (not editable). */
	base_prompt: string;
};

export type TeamMember = {
	id: string;
	email: string;
	name: string;
	handle?: string;
	timezone: string;
	is_admin: boolean;
	is_owner: boolean;
	role: 'owner' | 'admin' | 'member';
	email_login: boolean;
	provider?: string;
	avatar_url?: string;
	created_at: string;
	archived: boolean;
	archived_at?: string;
	archived_by?: string;
	archived_by_name?: string;
	teams: { id: string; name: string }[];
};

export type Team = {
	id: string;
	name: string;
	slug: string;
	created_at: string;
	member_count: number;
	members?: TeamMemberRef[];
};

export type TeamMemberRef = {
	id: string;
	name: string;
	email: string;
	avatar_url?: string;
	routing_priority: number;
	archived: boolean;
};

export type UpcomingBooking = {
	id: string;
	start_at: string;
	end_at: string;
	event_type_name: string;
	event_type_slug: string;
	attendee_name: string;
	attendee_email: string;
};

export type Invite = {
	id: string;
	email: string;
	expires_at: string;
	created_by: string;
};

export type AvailabilityRule = {
	id: string;
	event_type_id: string | null;
	day_of_week: number;
	start_time: string;
	end_time: string;
};

export type AvailabilityOverride = {
	id: string;
	date: string;
	is_available: boolean;
	reason: 'day_off' | 'out_of_office' | 'custom_hours';
	start_time: string | null;
	end_time: string | null;
	/** Set on per-date rows that belong to a multi-day out-of-office span. */
	group_id?: string;
};

// --- Fork: staff calendar, unavailable blocks, secretaries (docs/fork-staff-calendar.md) ---

/** An event type as a template for a staff appointment (length, location, platforms). */
export type StaffEventType = {
	id: string;
	slug: string;
	name: string;
	duration_minutes: number;
	location_type: string;
	allow_conference_choice: boolean;
	/** The platforms the booker may pick from, default included; [] = no choice. */
	conference_options: string[];
	routing_mode: string;
	/** Its roster, priority order: what the appointment's host list is pre-filled from. */
	hosts: { id: string; name: string; timezone: string; role: 'required' | 'rotation' | 'optional' }[];
};

/** A host the caller can manage (self, a secretary assignment, or every host for admins). */
export type StaffHost = {
	id: string;
	name: string;
	email: string;
	timezone: string;
	avatar_url?: string;
	/** True for the caller's own row. */
	self: boolean;
	/** The host has a destination calendar that unavailable blocks can sync to. */
	has_calendar: boolean;
};

/** GET /v1/staff/hosts */
export type StaffDirectory = { hosts: StaffHost[]; event_types: StaffEventType[] };

export type StaffBooking = {
	id: string;
	event_type_id: string;
	event_type_name: string;
	primary_host_id: string;
	host_ids: string[];
	start_at: string;
	end_at: string;
	status: string;
	location_type: string;
	location_value?: string;
	attendee_name: string;
	attendee_email: string;
	/** The booker's zone: the booking's emails to the booker and guests use it. */
	attendee_timezone?: string;
	guests?: string[];
	guest_list?: { name: string; email: string }[];
	can_manage: boolean;
};

export type UnavailableBlock = {
	id: string;
	host_id: string;
	start_at: string;
	end_at: string;
	title: string;
	sync_to_calendar: boolean;
	/** True once the busy event exists on the host's calendar. */
	synced: boolean;
	/** Set when the calendar write failed; the block is saved in Calnode regardless. */
	sync_error?: string;
};

/** External calendar busy time (Calnode's own events and blocks already removed). */
export type ExternalBusy = { host_id: string; start_at: string; end_at: string };

export type BusyError = { host_id: string; error: string };

export type StaffCalendar = {
	bookings: StaffBooking[];
	unavailable: UnavailableBlock[];
	busy: ExternalBusy[];
	busy_errors: BusyError[];
};

export type ConflictKind =
	| 'past'
	| 'same_start'
	| 'outside_hours'
	| 'booking'
	| 'unavailable'
	| 'calendar'
	| 'calendar_unchecked';

export type Conflict = {
	host_id: string;
	host_name: string;
	kind: ConflictKind | string;
	detail?: string;
	/** Start of the conflicting appointment (RFC3339 UTC), for the client to show in its zone. */
	at?: string;
	/** Force won't override it: the caller doesn't manage that host (a co-host). */
	blocking?: boolean;
};

/** Body of a 409 from the staff booking / unavailable-block endpoints. */
export type ConflictResponse = { error: 'conflicts'; conflicts: Conflict[] };

export type SecretaryAssignment = { secretary_id: string; host_id: string };

/** Error thrown by the api client. `status` and `body` are set for HTTP errors. */
export type ApiError = Error & { status?: number; body?: unknown };

/** The conflict list of a 409 `{error:"conflicts"}` error, or null for any other error. */
export function conflictsOf(e: unknown): Conflict[] | null {
	const err = e as ApiError | null;
	if (!err || err.status !== 409) return null;
	const body = err.body as Partial<ConflictResponse> | undefined;
	if (!body || body.error !== 'conflicts' || !Array.isArray(body.conflicts)) return null;
	return body.conflicts;
}

async function apiFetch<T>(path: string, opts: RequestInit = {}): Promise<T> {
	const res = await fetch(path, {
		credentials: 'same-origin',
		headers: {
			...(opts.body && typeof opts.body === 'string'
				? { 'Content-Type': 'application/json' }
				: {}),
			...((opts.headers as Record<string, string>) ?? {})
		},
		...opts
	});

	if (res.status === 401) {
		window.location.href = '/admin/login';
		throw new Error('unauthenticated');
	}

	if (res.status === 204) return null as T;

	const data = await res.json().catch(() => ({ error: res.statusText }));
	if (!res.ok) {
		const err = new Error(data.error ?? `HTTP ${res.status}`) as ApiError;
		err.status = res.status;
		// The parsed JSON body, for callers that need more than the message (e.g. a 409
		// conflict list). Additive: existing callers only read message and status.
		err.body = data;
		throw err;
	}
	return data as T;
}

export const api = {
	get: <T>(path: string) => apiFetch<T>(path),

	post: <T>(path: string, body?: unknown) =>
		apiFetch<T>(path, { method: 'POST', body: body ? JSON.stringify(body) : undefined }),

	postForm: <T>(path: string, data: FormData) =>
		apiFetch<T>(path, { method: 'POST', body: data }),

	patch: <T>(path: string, body?: unknown) =>
		apiFetch<T>(path, { method: 'PATCH', body: body ? JSON.stringify(body) : undefined }),

	put: <T>(path: string, body?: unknown) =>
		apiFetch<T>(path, { method: 'PUT', body: body ? JSON.stringify(body) : undefined }),

	del: <T = null>(path: string) => apiFetch<T>(path, { method: 'DELETE' })
};
