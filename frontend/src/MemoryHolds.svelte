<script lang="ts">
  import { tick } from "svelte";
  import { Button, TextInput } from "@kenn-io/kit-ui";
  import { APIError } from "./api-transport.js";
  import { randomUUID } from "./crypto.js";
  import type { MemoryClient, Receipt, Hold } from "./memoryClient.js";

  interface Props {
    client: MemoryClient;
    receipt: Receipt;
    onauthfailure: (cause: unknown) => void;
  }
  let { client, receipt, onauthfailure }: Props = $props();
  const id = $props.id();
  let signal: AbortSignal;
  let listing = $state.raw<Awaited<ReturnType<MemoryClient["holds"]>>>();
  let busy = $state<"load" | "create" | "release" | null>("load");
  let reason = $state("");
  let retry = $state.raw<{ reason: string; key: string }>();
  let uncertain = $state(false);
  let confirming = $state.raw<Hold>();
  let trigger: HTMLElement | undefined;
  let confirmation = $state<HTMLDivElement>();
  let notice = $state("");
  const trimmed = $derived(reason.trim());
  const matchingRetry = $derived(retry?.reason === trimmed ? retry : undefined);
  const invalid = $derived(
    /[\p{Cc}/\\]/u.test(reason) || new TextEncoder().encode(trimmed).length > 256,
  );
  const active = $derived(listing?.matches.filter((hold) => !hold.released) ?? []);

  $effect(() => {
    const controller = new AbortController();
    signal = controller.signal;
    retry = undefined;
    reason = "";
    notice = "";
    void load(client, receipt, signal);
    return () => controller.abort();
  });

  function denied(cause: unknown) {
    if (!(cause instanceof APIError) || ![401, 403, 404].includes(cause.status)) return false;
    listing = undefined;
    retry = undefined;
    reason = "";
    notice = "";
    if (cause.status === 401) onauthfailure(cause);
    return true;
  }

  async function load(api: MemoryClient, observation: Receipt, request: AbortSignal) {
    busy = "load";
    uncertain = false;
    listing = undefined;
    confirming = undefined;
    trigger = undefined;
    try {
      const result = await api.holds(observation, request);
      if (!request.aborted) listing = result;
    } catch (cause) {
      if (!request.aborted) denied(cause);
    } finally {
      if (!request.aborted) busy = null;
    }
  }

  async function create(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !listing || confirming || invalid || !trimmed) return;
    const request = signal;
    const intent = matchingRetry ?? { reason: trimmed, key: randomUUID() };
    busy = "create";
    notice = "";
    try {
      const hold = await client.hold(receipt, intent.reason, intent.key, request);
      if (request.aborted) return;
      retry = undefined;
      reason = "";
      notice = hold.released ? "This hold was already released." : "Hold placed.";
    } catch (cause) {
      if (request.aborted) return;
      busy = null;
      if (denied(cause)) return;
      if (cause instanceof APIError && cause.code === "memory_receipt_unavailable") {
        notice =
          "A writer checkpoint is required to hold this observation. Open its checkpoint from History.";
      } else if (cause instanceof APIError && cause.code === "memory_hold_conflict") {
        notice =
          "This request conflicts with an existing hold. Review the holds before trying again.";
      } else {
        retry = intent;
        uncertain = true;
        notice = "Hold status is uncertain. Retry with the same reason to check this request.";
        return;
      }
      if (retry === intent) retry = undefined;
    }
    await load(client, receipt, request);
  }

  async function confirm(hold: Hold, event: MouseEvent) {
    trigger = event.currentTarget as HTMLElement;
    confirming = hold;
    notice = "";
    await tick();
    confirmation?.querySelector("button")?.focus();
  }

  async function cancel() {
    confirming = undefined;
    await tick();
    trigger?.focus();
  }

  async function release() {
    if (!confirming || busy) return;
    const request = signal;
    busy = "release";
    try {
      await client.release(receipt, confirming.id, request);
      if (request.aborted) return;
      notice = "Hold released.";
    } catch (cause) {
      if (request.aborted) return;
      if (denied(cause)) {
        busy = null;
        confirming = undefined;
        return;
      }
      notice = "Release could not be confirmed. Check the remaining holds.";
    }
    await load(client, receipt, request);
  }
</script>

<section aria-label="Retention">
  <header>
    <h3>Retention</h3>
    <span role="status">
      {#if busy === "load"}Checking holds…
      {:else if !listing || uncertain}Retention unknown
      {:else if active.length || listing.otherProtection}<strong>Held</strong>
      {:else}No active holds{/if}
    </span>
    {#if !busy && !listing}
      <Button label="Retry" onclick={() => load(client, receipt, signal)} />
    {/if}
  </header>
  {#if listing}
    {#if listing.otherProtection}
      <p>A hold on another observation protects this version.</p>
    {/if}
    {#each active as hold (hold.id)}
      <div class="hold">
        <div class="details">
          <strong>{hold.reason}</strong>
          <span>{hold.owner}</span>
          <code>{hold.id}</code>
        </div>
        <Button
          label="Release hold"
          ariaLabel={`Release hold for ${hold.reason}`}
          disabled={!!busy || !!confirming}
          onclick={(event) => confirm(hold, event)}
        />
      </div>
      {#if confirming?.id === hold.id}
        <div class="confirm" bind:this={confirmation} role="group" aria-label="Confirm release">
          <p>
            Release the hold for <strong>{hold.reason}</strong> (<code>{hold.id}</code>)? This
            removes its protection against pruning.
          </p>
          <Button label="Cancel" disabled={!!busy} onclick={cancel} />
          <Button
            label="Confirm release"
            tone="danger"
            busy={busy === "release"}
            onclick={release}
          />
        </div>
      {/if}
    {/each}
    <form onsubmit={create}>
      <div class="field">
        <label for={id}>Reason</label>
        <TextInput
          {id}
          block
          required
          bind:value={reason}
          {invalid}
          disabled={!!busy || !!confirming}
          ariaDescribedby={invalid ? id + "-error" : undefined}
          oninput={() => {
            notice = "";
          }}
        />
      </div>
      <Button
        label={matchingRetry ? "Retry hold" : "Place hold"}
        type="submit"
        busy={busy === "create"}
        disabled={!!busy || !!confirming || invalid || !trimmed}
      />
    </form>
    {#if invalid}
      <p id={id + "-error"} role="alert">
        Use up to 256 UTF-8 bytes without control characters, slashes or backslashes.
      </p>
    {/if}
  {/if}
  {#if notice}<p role="status">{notice}</p>{/if}
</section>

<style>
  section,
  .field,
  .details {
    display: grid;
    min-width: 0;
    gap: var(--space-1);
  }
  section {
    gap: var(--space-3);
    border-top: 1px solid var(--border-default);
    padding-top: var(--space-4);
    overflow-wrap: anywhere;
  }
  h3,
  p {
    margin: 0;
  }
  h3 {
    font-size: var(--font-size-lg);
  }
  header,
  form,
  .hold,
  .confirm {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    flex-wrap: wrap;
  }
  header span,
  p,
  .details span {
    color: var(--text-secondary);
  }
  header strong {
    color: var(--text-primary);
  }
  form {
    align-items: end;
  }
  .field {
    flex: 1 1 12rem;
  }
  .hold {
    justify-content: space-between;
  }
  .confirm {
    padding: var(--space-3);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    background: var(--bg-inset);
  }
  .confirm p {
    flex-basis: 100%;
  }
</style>
