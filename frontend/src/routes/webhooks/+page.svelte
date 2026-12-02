<script lang="ts">
	import { onMount } from 'svelte';
	import { api, type Webhook, type WebhookDelivery } from '$lib/api';
	import { Button, buttonVariants } from '$lib/components/ui/button';
	import { ConfirmDialog } from '$lib/components/ui/confirm-dialog';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Checkbox } from '$lib/components/ui/checkbox';
	import { Switch } from '$lib/components/ui/switch';
	import * as Tooltip from '$lib/components/ui/tooltip';
	import { toast } from 'svelte-sonner';
	import { currentUser } from '$lib/stores';

	// Only an admin may send a webhook for every booking (the server enforces it too).
	const isAdmin = $derived(($currentUser?.is_admin || $currentUser?.is_owner) ?? false);

	let items: Webhook[] = $state([]);
	let loading = $state(true);
	let error = $state('');
	let showCreate = $state(false);

	const allEvents = [
		'booking.created',
		'booking.cancelled',
		'booking.rescheduled',
		'booking.rsvp',
		'booking.email_failed',
		'recording.completed',
		'transcript.ready',
		'notes.ready'
	];

	// Payload field catalog (keys must match the backend's webhook field keys).
	// `pii` flags personal data so the operator chooses consciously what leaves the system.
	type FieldDef = { key: string; label: string; pii?: boolean };
	const fieldGroups: { group: string; pii?: boolean; fields: FieldDef[] }[] = [
		{ group: 'Booking', fields: [
			{ key: 'id', label: 'Booking reference' },
			{ key: 'status', label: 'Status' },
			{ key: 'start_at', label: 'Start time' },
			{ key: 'end_at', label: 'End time' },
			{ key: 'created_at', label: 'Created at' },
			{ key: 'location_value', label: 'Location' },
			{ key: 'cancellation_reason', label: 'Cancellation reason' },
			{ key: 'previous_start_at', label: 'Previous start (reschedule)' },
			{ key: 'previous_end_at', label: 'Previous end (reschedule)' },
			{ key: 'rsvp_status', label: 'RSVP answer (booking.rsvp)' },
			{ key: 'location_type', label: 'Conference platform' },
			{ key: 'created_by', label: 'Created by (staff member)', pii: true },
		] },
		{ group: 'Payment', fields: [
			{ key: 'payment_status', label: 'Payment status' },
			{ key: 'amount_paid_cents', label: 'Amount paid (cents)' },
			{ key: 'amount_paid_currency', label: 'Currency' },
		] },
		{ group: 'Event type', fields: [
			{ key: 'event_type_slug', label: 'Event type slug' },
			{ key: 'event_type_name', label: 'Event type name' },
		] },
		{ group: 'Host', fields: [
			{ key: 'host_id', label: 'Host ID' },
			{ key: 'host_name', label: 'Host name' },
			{ key: 'host_email', label: 'Host email', pii: true },
			{ key: 'hosts', label: 'All hosts (list)', pii: true },
		] },
		{ group: 'Attendee', pii: true, fields: [
			{ key: 'attendee_name', label: 'Attendee name', pii: true },
			{ key: 'attendee_email', label: 'Attendee email', pii: true },
			{ key: 'attendee_timezone', label: 'Attendee timezone', pii: true },
			{ key: 'attendees', label: 'All attendees (list)', pii: true },
		] },
		{ group: 'Intake', pii: true, fields: [
			{ key: 'answers', label: 'Intake answers', pii: true },
		] },
		{ group: 'Undelivered email (booking.email_failed)', fields: [
			{ key: 'email_kind', label: 'Email type' },
			{ key: 'email_status', label: 'Delivery status' },
			{ key: 'email_error', label: 'Error' },
			{ key: 'email_recipient', label: 'Recipient address', pii: true },
		] },
	];
	const allFieldKeys = fieldGroups.flatMap((g) => g.fields.map((f) => f.key));

	let form = $state<{ url: string; events: string[]; fields: string[]; allBookings: boolean }>({
		url: '', events: ['booking.created', 'booking.cancelled'], fields: [...allFieldKeys], allBookings: false
	});

	// Delivery log (lazy-loaded per webhook).
	let openDeliveries = $state<string | null>(null);
	let deliveries = $state<WebhookDelivery[]>([]);
	let deliveriesLoading = $state(false);
	let creating = $state(false);
	let createError = $state('');
	let deleteOpen = $state(false);
	let deleteId = $state('');

	async function load() {
		try {
			const res = await api.get<{ items: Webhook[] }>('/v1/webhooks');
			items = res.items;
		} catch (e: any) {
			error = e.message;
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function create() {
		createError = '';
		if (!form.url) { createError = 'URL is required.'; return; }
		if (!form.url.startsWith('https://')) { createError = 'URL must start with https://'; return; }
		if (form.events.length === 0) { createError = 'Select at least one event.'; return; }
		creating = true;
		try {
			await api.post('/v1/webhooks', {
				url: form.url,
				events: form.events,
				fields: form.fields,
				scope: form.allBookings ? 'all' : 'own'
			});
			form = { url: '', events: ['booking.created', 'booking.cancelled'], fields: [...allFieldKeys], allBookings: false };
			showCreate = false;
			await load();
		} catch (e: any) {
			createError = e.message;
		} finally {
			creating = false;
		}
	}

	function del(id: string) {
		deleteId = id;
		deleteOpen = true;
	}

	async function doDelete() {
		try {
			await api.del(`/v1/webhooks/${deleteId}`);
			await load();
		} catch (e: any) {
			error = e.message;
		}
	}

	// Pause or resume a webhook. Paused, it is sent nothing — including deliveries still
	// waiting to retry — and events from the paused period are not sent on resume.
	let toggling: Record<string, boolean> = $state({});
	async function setActive(wh: Webhook, on: boolean) {
		toggling[wh.id] = true;
		const before = wh.is_active;
		wh.is_active = on; // show the new state at once; reverted below if the save fails
		try {
			await api.patch(`/v1/webhooks/${wh.id}`, { is_active: on });
			toast.success(on ? 'Webhook enabled' : 'Webhook disabled — nothing is sent until you enable it');
		} catch (e: any) {
			wh.is_active = before;
			toast.error(e?.message || 'Could not update the webhook');
		} finally {
			toggling[wh.id] = false;
		}
	}

	// Widen a webhook to every booking, or narrow it back to its owner's (admins only).
	let scoping: Record<string, boolean> = $state({});
	async function setAllBookings(wh: Webhook, on: boolean) {
		scoping[wh.id] = true;
		const before = wh.scope;
		wh.scope = on ? 'all' : 'own';
		try {
			await api.patch(`/v1/webhooks/${wh.id}`, { scope: wh.scope });
			toast.success(on ? 'Webhook now sends every booking, whoever hosts it' : 'Webhook now sends only your own bookings');
		} catch (e: any) {
			wh.scope = before;
			toast.error(e?.message || 'Could not update the webhook');
		} finally {
			scoping[wh.id] = false;
		}
	}

	function fmtDate(iso: string) {
		return new Date(iso).toLocaleDateString(undefined, { dateStyle: 'medium' });
	}

	function toggleEvent(ev: string) {
		if (form.events.includes(ev)) {
			form.events = form.events.filter((e) => e !== ev);
		} else {
			form.events = [...form.events, ev];
		}
	}

	function toggleField(key: string) {
		form.fields = form.fields.includes(key)
			? form.fields.filter((f) => f !== key)
			: [...form.fields, key];
	}

	async function toggleDeliveries(id: string) {
		if (openDeliveries === id) { openDeliveries = null; return; }
		openDeliveries = id;
		deliveries = [];
		deliveriesLoading = true;
		try {
			const res = await api.get<{ items: WebhookDelivery[] }>(`/v1/webhooks/${id}/deliveries`);
			deliveries = res.items ?? [];
		} catch (e: any) {
			error = e.message;
		} finally {
			deliveriesLoading = false;
		}
	}
</script>

<ConfirmDialog
	bind:open={deleteOpen}
	title="Delete webhook?"
	description="The endpoint will stop receiving events immediately."
	confirmText="Delete"
	destructive
	onConfirm={doDelete}
/>

<svelte:head><title>Webhooks — Calnode</title></svelte:head>

<div class="mb-8 flex items-center justify-between">
	<div>
		<h1 class="text-2xl font-semibold tracking-tight">Webhooks</h1>
		<p class="mt-1 text-sm text-muted-foreground">Receive real-time notifications for booking events.</p>
	</div>
	<Button onclick={() => { showCreate = !showCreate; createError = ''; }}>
		{showCreate ? 'Cancel' : 'New webhook'}
	</Button>
</div>

{#if showCreate}
	<div class="mb-6 rounded-lg border bg-card p-6">
		<h2 class="mb-4 text-sm font-semibold">New webhook</h2>
		{#if createError}<p class="mb-3 rounded-md bg-destructive/10 px-3 py-2 text-sm text-destructive">{createError}</p>{/if}

		<div class="mb-4 space-y-1.5">
			<Label for="wh-url">Endpoint URL</Label>
			<Input
				id="wh-url"
				type="url"
				bind:value={form.url}
				placeholder="https://your-server.com/hooks/calnode"
			/>
		</div>

		{#if isAdmin}
			<div class="mb-4 flex items-start gap-3">
				<Switch id="wh-all" bind:checked={form.allBookings} class="mt-0.5" />
				<div>
					<Label for="wh-all">Send every booking, whoever hosts it</Label>
					<p class="mt-0.5 text-xs text-muted-foreground">
						Off: only bookings you host. On: all hosts' bookings, e.g. for a CRM sync. Admins only.
					</p>
				</div>
			</div>
		{/if}

		<div class="mb-4 space-y-2">
			<p class="text-sm font-medium">Events to send</p>
			{#each allEvents as ev}
				<label class="flex cursor-pointer items-center gap-2 font-mono text-sm">
					<Checkbox
						checked={form.events.includes(ev)}
						onCheckedChange={() => toggleEvent(ev)}
					/>
					<span>{ev}</span>
				</label>
			{/each}
		</div>

		<div class="mb-4 space-y-3">
			<p class="text-sm font-medium">Data to send <span class="font-normal text-muted-foreground">— untick anything you don't want delivered</span></p>
			{#each fieldGroups as grp}
				<div class="space-y-1.5">
					<p class="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
						{grp.group}{#if grp.pii}<span class="ml-1.5 font-normal normal-case text-amber-600">· personal data</span>{/if}
					</p>
					<div class="grid grid-cols-2 gap-x-4 gap-y-1">
						{#each grp.fields as f}
							<label class="flex cursor-pointer items-center gap-2 font-mono text-sm">
								<Checkbox checked={form.fields.includes(f.key)} onCheckedChange={() => toggleField(f.key)} />
								<span>{f.label}{#if f.pii}<span class="ml-1 text-[10px] font-medium uppercase text-amber-600">PII</span>{/if}</span>
							</label>
						{/each}
					</div>
				</div>
			{/each}
		</div>

		<Button onclick={create} disabled={creating}>
			{creating ? 'Creating…' : 'Create webhook'}
		</Button>
	</div>
{/if}

{#if error}<p class="mb-4 rounded-md bg-destructive/10 px-3 py-2 text-sm text-destructive">{error}</p>{/if}

{#if loading}
	<p class="py-8 text-sm text-muted-foreground">Loading…</p>
{:else if items.length === 0}
	<div class="rounded-lg border border-dashed bg-card p-12 text-center">
		<p class="text-sm font-medium">No webhooks</p>
		<p class="mt-1 text-sm text-muted-foreground">Add a webhook to receive real-time notifications for booking events.</p>
	</div>
{:else}
	<div class="rounded-lg border bg-card overflow-hidden">
		<table class="w-full text-sm">
			<thead>
				<tr class="border-b">
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">URL</th>
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">Bookings</th>
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">Events</th>
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">Fields</th>
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">Status</th>
					<th class="px-4 pb-3 pt-3 text-left text-xs font-medium text-muted-foreground">Created</th>
					<th class="px-4 pb-3 pt-3"></th>
				</tr>
			</thead>
			<tbody class="divide-y">
				<Tooltip.Provider>
					{#each items as wh}
						<tr class="transition-colors hover:bg-muted/30">
							<td class="max-w-xs overflow-hidden text-ellipsis whitespace-nowrap px-4 py-3 font-mono text-xs {wh.is_active ? '' : 'text-muted-foreground'}" title={wh.url}>{wh.url}</td>
							<td class="px-4 py-3">
								{#if isAdmin}
									<Tooltip.Root>
										<Tooltip.Trigger>
											{#snippet child({ props })}
												<label {...props} class="flex w-28 cursor-pointer items-center gap-2 text-xs">
													<Switch
														checked={wh.scope === 'all'}
														disabled={scoping[wh.id]}
														onCheckedChange={(v) => setAllBookings(wh, v)}
														aria-label="Send every booking to {wh.url}"
													/>
													<span class={wh.scope === 'all' ? 'font-medium' : 'text-muted-foreground'}>{wh.scope === 'all' ? 'All hosts' : 'Mine'}</span>
												</label>
											{/snippet}
										</Tooltip.Trigger>
										<Tooltip.Content>
											{wh.scope === 'all'
												? 'Sends every booking, whoever hosts it. Turn off to send only bookings you host.'
												: 'Sends only bookings you host. Turn on to send every host\'s bookings.'}
										</Tooltip.Content>
									</Tooltip.Root>
								{:else}
									<span class="text-xs text-muted-foreground">{wh.scope === 'all' ? 'All hosts' : 'Mine'}</span>
								{/if}
							</td>
							<td class="px-4 py-3 text-xs text-muted-foreground">{(wh.events ?? []).join(', ')}</td>
							<td class="whitespace-nowrap px-4 py-3 text-xs text-muted-foreground">{(wh.fields ?? []).length} fields</td>
							<td class="px-4 py-3">
								<Tooltip.Root>
									<Tooltip.Trigger>
										{#snippet child({ props })}
											<label {...props} class="flex w-24 cursor-pointer items-center gap-2 text-xs">
												<Switch
													checked={wh.is_active}
													disabled={toggling[wh.id]}
													onCheckedChange={(v) => setActive(wh, v)}
													aria-label="{wh.is_active ? 'Disable' : 'Enable'} webhook {wh.url}"
												/>
												<span class={wh.is_active ? 'font-medium text-green-700' : 'text-muted-foreground'}>{wh.is_active ? 'Enabled' : 'Disabled'}</span>
											</label>
										{/snippet}
									</Tooltip.Trigger>
									<Tooltip.Content>
										{wh.is_active
											? 'Turn off to stop sending to this endpoint. Events that happen while it is off are not sent later.'
											: 'Off: nothing is sent. Turn on to start sending new events again.'}
									</Tooltip.Content>
								</Tooltip.Root>
							</td>
							<td class="whitespace-nowrap px-4 py-3 text-muted-foreground">{fmtDate(wh.created_at)}</td>
							<td class="px-4 py-3 text-right whitespace-nowrap">
								<Tooltip.Root>
									<Tooltip.Trigger class={buttonVariants({ variant: 'ghost', size: 'icon' })} onclick={() => toggleDeliveries(wh.id)}>
										<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><line x1="8" y1="6" x2="21" y2="6"/><line x1="8" y1="12" x2="21" y2="12"/><line x1="8" y1="18" x2="21" y2="18"/><line x1="3" y1="6" x2="3.01" y2="6"/><line x1="3" y1="12" x2="3.01" y2="12"/><line x1="3" y1="18" x2="3.01" y2="18"/></svg>
									</Tooltip.Trigger>
									<Tooltip.Content>{openDeliveries === wh.id ? 'Hide deliveries' : 'Recent deliveries'}</Tooltip.Content>
								</Tooltip.Root>
								<Tooltip.Root>
									<Tooltip.Trigger class={buttonVariants({ variant: 'ghost', size: 'icon' })} onclick={() => del(wh.id)}>
										<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4h6v2"/></svg>
									</Tooltip.Trigger>
									<Tooltip.Content>Delete webhook</Tooltip.Content>
								</Tooltip.Root>
							</td>
						</tr>
						{#if openDeliveries === wh.id}
							<tr class="bg-muted/20">
								<td colspan="7" class="px-4 py-3">
									{#if deliveriesLoading}
										<p class="text-xs text-muted-foreground">Loading deliveries…</p>
									{:else if deliveries.length === 0}
										<p class="text-xs text-muted-foreground">No deliveries yet for this webhook.</p>
									{:else}
										<table class="w-full text-xs">
											<thead>
												<tr class="text-left text-muted-foreground">
													<th class="py-1 pr-4 font-medium">Event</th>
													<th class="py-1 pr-4 font-medium">Status</th>
													<th class="py-1 pr-4 font-medium">HTTP</th>
													<th class="py-1 pr-4 font-medium">Attempts</th>
													<th class="py-1 font-medium">Last attempt</th>
												</tr>
											</thead>
											<tbody class="divide-y divide-border/50">
												{#each deliveries as d}
													<tr>
														<td class="py-1 pr-4 font-mono">{d.event}</td>
														<td class="py-1 pr-4">
															<span class={d.status === 'success' || d.status === 'delivered' ? 'text-green-700' : d.status === 'failed' ? 'text-destructive' : 'text-muted-foreground'}>{d.status}</span>
														</td>
														<td class="py-1 pr-4">{d.response_status ?? '—'}</td>
														<td class="py-1 pr-4">{d.attempt_count}</td>
														<td class="py-1 text-muted-foreground">{d.last_attempted_at ? new Date(d.last_attempted_at).toLocaleString() : '—'}</td>
													</tr>
												{/each}
											</tbody>
										</table>
									{/if}
								</td>
							</tr>
						{/if}
					{/each}
				</Tooltip.Provider>
			</tbody>
		</table>
	</div>
{/if}
