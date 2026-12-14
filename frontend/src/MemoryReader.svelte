<script lang="ts">
  import { tick } from "svelte";
  import { Button, copyToClipboard } from "@kenn-io/kit-ui";
  import Copy from "@lucide/svelte/icons/copy";
  import History from "@lucide/svelte/icons/history";
  import GitCompare from "@lucide/svelte/icons/git-compare";
  import { APIError, NetworkError } from "./api-transport.js";
  import {
    current,
    exact,
    receiptFields,
    type MemoryClient,
    type Reading,
    type Receipt,
  } from "./memoryClient.js";
  import { memoryPath, type Target, type Selection } from "./memoryRoute.js";
  import { webURL } from "./web-path.js";
  import MemoryDifference from "./MemoryDifference.svelte";
  import MemoryHolds from "./MemoryHolds.svelte";
  import MemoryOKF from "./MemoryOKF.svelte";

  interface Props {
    client: MemoryClient;
    selection: Target;
    navigate: (selection: Selection) => void;
    onauthfailure: (cause: unknown) => void;
    onhistory?: (receipt: Receipt) => void;
  }
  let { client, selection, navigate, onauthfailure, onhistory }: Props = $props();
  let fallback = $state<HTMLTextAreaElement>();
  let signal: AbortSignal;
  let note = $state.raw<Reading>();
  let section = $state.raw<Reading>();
  let comparison = $state.raw<{ before: Reading; after: Reading }>();
  let busy = $state<"open" | "section" | "compare" | "current" | null>("open");
  let problem = $state("");
  let copy = $state<"pending" | "done" | "manual" | null>(null);
  const shown = $derived(section ?? note);

  const outline = $derived.by(() => {
    const counts = new Map<string, number>();
    return (
      note?.outline.map((item) => {
        const occurrence = (counts.get(item.label) ?? 0) + 1;
        counts.set(item.label, occurrence);
        const title = (item.label || "Untitled") + (item.truncated ? "…" : "");
        return { ...item, title: occurrence === 1 ? title : `${title} (${occurrence})` };
      }) ?? []
    );
  });

  $effect(() => {
    const controller = new AbortController();
    signal = controller.signal;
    void open(client, selection, signal);
    return () => controller.abort();
  });

  function clear() {
    note = undefined;
    section = undefined;
    comparison = undefined;
    copy = null;
  }

  async function read(
    api: MemoryClient,
    target: Target,
    request: AbortSignal,
    pin?: Receipt,
    start?: number,
  ) {
    const result = await api.read(target, request, start);
    request.throwIfAborted();
    const r = result.receipt;
    if (r.vault_id !== target.v || r.collection_id !== target.c)
      throw new APIError("", 404, "memory_unavailable");
    if (target.kind === "current") {
      if (!result.is_current || r.lineage_id !== target.l)
        throw new APIError("", 409, "memory_stale");
    } else if (
      r.lineage_id !== target.l ||
      r.node_id !== target.n ||
      r.content_version_id !== target.id ||
      (target.at !== undefined && r.observed_at !== target.at) ||
      (pin && (r.path !== pin.path || r.sha256 !== pin.sha256 || r.size !== pin.size))
    ) {
      throw new APIError("", 404, "memory_unavailable");
    }
    return result;
  }

  function failure(cause: unknown, live = false) {
    if (cause instanceof NetworkError)
      return "Docbank is unreachable. Check the connection and try again.";
    if (cause instanceof APIError) {
      if ([401, 403, 404].includes(cause.status)) {
        clear();
        if (cause.status === 401) onauthfailure(cause);
        return busy === "compare" ? "Comparison unavailable" : "Note unavailable";
      }
      if (cause.code === "memory_missing" && cause.status === 410 && live)
        return "The live note is missing.";
      if (cause.code === "memory_pending" && cause.status === 503)
        return "Observation unavailable. Docbank has not verified the source yet.";
      if (cause.code === "memory_stale")
        return busy === "open"
          ? "This observation is stale. Try again after the next scan."
          : "Live note could not be established";
      if (cause.code === "memory_limit") return "This note exceeds the reading limit.";
      if (cause.code === "memory_integrity") return "Note integrity could not be verified.";
    }
    return live ? "Live note could not be established" : "Note unavailable";
  }

  async function open(api: MemoryClient, target: Target, request: AbortSignal) {
    clear();
    busy = "open";
    problem = "";
    try {
      const result = await read(api, target, request);
      if (!request.aborted) note = result;
    } catch (cause) {
      if (!request.aborted) problem = failure(cause, target.kind === "current");
    } finally {
      if (!request.aborted) busy = null;
    }
  }

  async function showSection(r: Receipt, start: number) {
    const request = signal;
    busy = "section";
    comparison = undefined;
    problem = "";
    try {
      const result = await read(client, exact(r), request, r, start);
      if (!request.aborted) section = result;
    } catch (cause) {
      if (!request.aborted) problem = failure(cause);
    } finally {
      if (!request.aborted) busy = null;
    }
  }

  async function checkCurrent(r: Receipt, compare: boolean) {
    const request = signal;
    busy = compare ? "compare" : "current";
    comparison = undefined;
    problem = "";
    let live = false;
    try {
      // Always reauthorize the whole file before comparing, even in section view.
      const before = compare ? await read(client, exact(r), request, r) : undefined;
      if (request.aborted) return;
      live = true;
      const after = await read(client, current(r), request);
      if (request.aborted) return;
      if (before) comparison = { before, after };
      else navigate(current(r));
    } catch (cause) {
      if (request.aborted) return;
      // A confirmed disappearance says nothing about continued archive access.
      if (
        live &&
        !compare &&
        cause instanceof APIError &&
        cause.status === 410 &&
        cause.code === "memory_missing"
      ) {
        try {
          await read(client, exact(r), request, r);
        } catch (archiveError) {
          if (!request.aborted) {
            clear();
            problem = failure(archiveError);
          }
          return;
        }
      }
      if (!request.aborted) problem = failure(cause, live);
    } finally {
      if (!request.aborted) busy = null;
    }
  }

  function reference(r: Receipt) {
    return location.origin + webURL(memoryPath(exact(r))) + "\n" + JSON.stringify(receiptFields(r));
  }

  async function copyReference(r: Receipt) {
    const request = signal;
    copy = "pending";
    const copied = await copyToClipboard(reference(r));
    if (request.aborted || !note) return;
    copy = copied ? "done" : "manual";
    if (!copied) {
      await tick();
      if (request.aborted || !note) return;
      fallback?.focus();
      fallback?.select();
    }
  }
</script>

<article aria-label="Memory reader">
  {#if busy === "open"}
    <p role="status">Loading note…</p>
  {:else if note && shown}
    {@const r = note.receipt}
    <header>
      <h2 tabindex="-1" {@attach (node) => node.focus()}><bdi>{r.path}</bdi></h2>
      <div class="summary">
        <strong>{selection.kind === "exact" ? "Exact version" : "Current · observed"}</strong>
        <time datetime={r.observed_at}>{r.observed_at}</time>
        {#if note.indexing.lexical === "pending"}<span>Search indexing in progress</span>{/if}
      </div>
      {#if !comparison && busy !== "compare"}<MemoryOKF okf={shown.okf} />{/if}
      <dl>
        <dt>Version</dt>
        <dd><code>{r.content_version_id}</code></dd>
        <dt>Node</dt>
        <dd>{r.node_id} · {r.size} {r.size === 1 ? "byte" : "bytes"}</dd>
        <dt>SHA-256</dt>
        <dd><code>{r.sha256}</code></dd>
      </dl>
    </header>
    <div class="actions">
      {#if selection.kind === "exact"}
        <Button
          label="Compare with current"
          tone="info"
          busy={busy === "compare"}
          disabled={!!busy}
          onclick={() => checkCurrent(r, true)}
        >
          <GitCompare size={15} />
        </Button>
        <Button
          label="Show current"
          busy={busy === "current"}
          disabled={!!busy}
          onclick={() => checkCurrent(r, false)}
        />
      {:else}
        <Button label="View exact version" disabled={!!busy} onclick={() => navigate(exact(r))} />
      {/if}
      {#if onhistory}
        <Button label="History" disabled={!!busy} onclick={() => onhistory?.(r)}
          ><History size={15} /></Button
        >
      {/if}
      <Button
        label="Copy reference"
        disabled={!!busy}
        busy={copy === "pending"}
        onclick={() => copyReference(r)}><Copy size={15} /></Button
      >
    </div>
    <p class="hint" role="status">
      {copy === "done"
        ? "Reference copied. "
        : copy === "manual"
          ? "Select and copy the reference below. "
          : ""}Copying a reference creates no hold.
    </p>
    {#if copy === "manual"}
      <textarea
        bind:this={fallback}
        aria-label="Exact reference"
        rows="5"
        readonly
        value={reference(r)}></textarea>
    {/if}
    {#if busy === "compare"}<p role="status">Checking both versions…</p>{/if}
    {#if problem}<p role="alert">{problem}</p>{/if}
    {#if comparison}
      <MemoryDifference {...comparison} />
    {/if}
    {#if outline.length}
      <nav aria-label="Outline">
        {#each outline as item (item.start)}
          <Button
            label={item.title}
            title={item.title}
            disabled={!!busy}
            size="sm"
            onclick={() => showSection(r, item.start)}
          />
        {/each}
      </nav>
    {/if}
    {#if section}
      <div class="actions">
        <strong>Selected section</strong>
        <Button label="Show whole note" disabled={!!busy} onclick={() => (section = undefined)} />
      </div>
    {/if}
    {#if busy === "section"}<p role="status">Loading section…</p>
    {:else if !shown.complete}<p role="status">Partial reading. Some text is unavailable.</p>{/if}
    <pre aria-label="Markdown source">{shown.text}</pre>
    <MemoryHolds {client} receipt={r} {onauthfailure} />
  {:else}
    <p role="alert">{problem}</p>
    <div><Button label="Retry" onclick={() => open(client, selection, signal)} /></div>
  {/if}
</article>

<style>
  article {
    display: grid;
    gap: var(--space-4);
    margin-top: var(--space-5);
    color: var(--text-primary);
    max-width: 68rem;
    min-width: 0;
    grid-template-columns: minmax(0, 1fr);
    overflow-wrap: anywhere;
  }
  header {
    display: grid;
    gap: var(--space-2);
    min-width: 0;
  }
  h2,
  dl,
  dd,
  p,
  pre {
    margin: 0;
  }
  h2 {
    font-size: var(--font-size-xl);
    line-height: 1.3;
  }
  dl {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-1) var(--space-3);
    font-size: var(--font-size-sm);
  }
  dt,
  time,
  .hint {
    color: var(--text-secondary);
  }
  time,
  dd {
    font-variant-numeric: tabular-nums;
  }
  .actions,
  .summary,
  nav {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2);
  }
  .hint {
    margin-top: calc(-1 * var(--space-2));
    font-size: var(--font-size-sm);
  }
  nav :global(.kit-button) {
    max-width: 100%;
  }
  pre,
  textarea {
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    background: var(--bg-inset);
    color: var(--text-primary);
    padding: var(--space-4);
    font-family: var(--font-mono);
    font-size: var(--font-size-md);
    line-height: 1.6;
    white-space: pre-wrap;
    tab-size: 4;
    min-width: 0;
  }
  textarea {
    width: 100%;
    resize: vertical;
  }
</style>
