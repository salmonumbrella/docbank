<script lang="ts">
  import { tick, untrack } from "svelte";
  import { Button, SearchInput, TextInput, overlayScrollbars } from "@kenn-io/kit-ui";
  import ArrowLeft from "@lucide/svelte/icons/arrow-left";
  import History from "@lucide/svelte/icons/history";
  import { APIError } from "./api-transport.js";
  import { formatDate } from "./format.js";
  import { uuidV4Pattern } from "./query.js";
  import {
    current,
    exact,
    type HistoryFilter,
    type HistoryPage,
    type HistoryRow,
    type MemoryClient,
    type Page,
    type Receipt,
  } from "./memoryClient.js";
  import { memoryPath, type Scope, type Selection } from "./memoryRoute.js";
  import MemoryDiscovery from "./MemoryDiscovery.svelte";
  import MemoryOKF from "./MemoryOKF.svelte";
  import MemoryReader from "./MemoryReader.svelte";

  let {
    client,
    selection,
    navigate,
    onauthfailure,
  }: {
    client: MemoryClient;
    selection: Selection | "invalid";
    navigate: (selection: Selection) => void;
    onauthfailure: (cause: unknown) => void;
  } = $props();

  let collections = $state.raw<Scope[]>([]);
  let scope = $state.raw<Scope>();
  let page = $state.raw<Page>();
  let historyPage = $state.raw<HistoryPage>();
  let historyFilter = $state.raw<HistoryFilter>();
  let mode = $state<"notes" | "history" | "identify" | "discovery">("notes");
  let search = $state("");
  let query = $state("");
  let path = $state("");
  let node = $state("");
  let version = $state("");
  let loading = $state(false);
  let error = $state("");
  let retry = $state<() => void>();
  let request: AbortController | undefined;
  let origin: { scope: Scope; lineage: string; query: string; count: number } | undefined;
  let main: HTMLElement;
  const target = $derived(
    selection !== "invalid" && (selection.kind === "current" || selection.kind === "exact")
      ? selection
      : undefined,
  );
  const groups = $derived.by(() => {
    const byLineage = new Map<string, HistoryRow[]>();
    for (const row of historyPage?.rows ?? []) {
      const id = row.observation.lineage_id;
      const group = byLineage.get(id) ?? [];
      group.push(row);
      byLineage.set(id, group);
    }
    return byLineage;
  });

  // A request owns its entire result, including counts, continuations and failures.
  // Check its signal after every await even when the transport ignores cancellation.
  function clearResults() {
    request?.abort();
    loading = false;
    page = historyPage = undefined;
    error = "";
    retry = undefined;
  }

  async function load(
    work: (signal: AbortSignal) => Promise<void>,
    restart: () => void,
    append = false,
  ) {
    if (!append) clearResults();
    else request?.abort();
    request = new AbortController();
    const { signal } = request;
    loading = true;
    try {
      await work(signal);
    } catch (cause) {
      if (signal.aborted) return;
      page = historyPage = undefined;
      const status = cause instanceof APIError ? cause.status : undefined;
      if (status === 401) {
        onauthfailure(cause);
        return;
      }
      error =
        status === 503
          ? "Source status unknown"
          : status === 409
            ? "Results changed. Retry to start from the beginning."
            : mode === "identify"
              ? "Version unavailable. Check the node and version or use a complete Memory reference."
              : mode === "history"
                ? "History unavailable"
                : "Could not load Memory";
      retry = restart;
    } finally {
      if (!signal.aborted) loading = false;
    }
  }

  function discover() {
    const selected = selection;
    if (selected === "invalid" || target) return;
    void load(async (signal) => {
      const available = await client.collections(signal);
      if (signal.aborted) return;
      collections = available;
      scope =
        selected.kind === "home"
          ? available[0]
          : available.find((s) => s.c === selected.c && s.v === selected.v);
      if (!scope) {
        if (selected.kind !== "home") error = "Collection unavailable";
        return;
      }
      const from = origin;
      origin = undefined;
      if (from && from.scope.v === scope.v && from.scope.c === scope.c) {
        search = query = from.query;
        notes(scope, undefined, from);
      } else notes(scope);
    }, discover);
  }

  $effect(() => {
    const selected = selection;
    void client;
    untrack(() => {
      clearResults();
      collections = [];
      scope = undefined;
      mode = "notes";
      historyFilter = undefined;
      search = query = path = node = version = "";
      if (selected !== "invalid" && !target) discover();
    });
    return () => request?.abort();
  });

  function notes(s: Scope, previous?: Page, from?: typeof origin) {
    const text = query;
    void load(
      async (signal) => {
        let rows = previous?.rows ?? [];
        let cursor = previous?.next;
        // Reauthorize returned results, including any pages needed to restore keyboard focus.
        while (true) {
          const result = await client.page(s, text, cursor, signal);
          if (signal.aborted) return;
          rows = [...rows, ...result.rows];
          cursor = result.next;
          if (
            !from ||
            rows.some((row) => row.lineage_id === from.lineage) ||
            !cursor ||
            !result.rows.length ||
            rows.length >= from.count
          ) {
            page = { ...result, rows };
            break;
          }
        }
        if (from) {
          await tick();
          if (signal.aborted) return;
          const buttons = main.querySelectorAll<HTMLButtonElement>("[data-lineage]");
          Array.from(buttons)
            .find((button) => button.dataset.lineage === from.lineage)
            ?.focus();
        }
      },
      () => notes(s),
      !!previous,
    );
  }

  function searchNotes() {
    query = search.trim();
    if (scope) notes(scope);
  }

  function changeMode(next: typeof mode) {
    const previous = mode;
    clearResults();
    mode = next;
    historyFilter = undefined;
    if (target && next === "notes") return; // The reader focuses the authorized note.
    const selector =
      next === "notes" ? ".open-" + previous : target || next === "discovery" ? "h1" : "form input";
    void tick().then(() => main?.querySelector<HTMLElement>(selector)?.focus());
  }

  function showDiscovery() {
    if (target?.kind === "current") scope = { v: target.v, c: target.c };
    changeMode("discovery");
  }

  function showHistory(r?: Receipt) {
    changeMode("history");
    path = "";
    if (r) {
      scope = { v: r.vault_id, c: r.collection_id };
      readHistory(scope, { lineage_id: r.lineage_id });
    }
  }

  function readHistory(s: Scope, filter: HistoryFilter, previous?: HistoryPage) {
    historyFilter = filter;
    void load(
      async (signal) => {
        const result = await client.history(s, filter, previous?.next, signal);
        if (signal.aborted) return;
        historyPage = { ...result, rows: [...(previous?.rows ?? []), ...result.rows] };
      },
      () => readHistory(s, filter),
      !!previous,
    );
  }

  function identify(s: Scope) {
    const n = Number(node);
    const id = version.trim();
    if (!/^[1-9]\d*$/.test(node) || !Number.isSafeInteger(n) || !uuidV4Pattern.test(id)) {
      clearResults();
      error = "Enter a positive node ID and a version UUID.";
      return;
    }
    void load(
      async (signal) => {
        const result = await client.identify(s, n, id, signal);
        if (signal.aborted) return;
        if (result.n !== n || result.id !== id || result.v !== s.v || result.c !== s.c || !result.l)
          throw new Error();
        navigate(result);
      },
      () => identify(s),
    );
  }

  function back() {
    changeMode("notes");
    if (!target && scope) notes(scope);
  }
</script>

<main
  class="memory"
  aria-label="Memory"
  bind:this={main}
  {@attach overlayScrollbars({ axis: "y" })}
>
  {#if selection === "invalid"}
    <h1>Memory</h1>
    <p role="alert">Invalid Memory link. Check the complete reference.</p>
    <Button onclick={() => navigate({ kind: "home" })}>Back to Memory</Button>
  {:else if target && mode === "notes"}
    <div class="actions">
      <Button onclick={() => navigate({ kind: "list", v: target.v, c: target.c })}
        ><ArrowLeft size={16} aria-hidden="true" />Back to results</Button
      >
      {#if client.discover && target.kind === "current"}
        <Button onclick={showDiscovery}>Discovery</Button>
      {/if}
    </div>
    <div class="reading">
      {#key memoryPath(target)}
        <MemoryReader
          {client}
          selection={target}
          {navigate}
          {onauthfailure}
          onhistory={showHistory}
        />
      {/key}
    </div>
  {:else}
    <header>
      <h1 tabindex="-1">
        {mode === "history"
          ? "History"
          : mode === "identify"
            ? "Open exact version"
            : mode === "discovery"
              ? "Discovery"
              : "Memory"}
      </h1>
      <div class="actions">
        {#if mode !== "notes"}
          <Button onclick={back}
            ><ArrowLeft size={16} aria-hidden="true" />{target
              ? "Back to note"
              : "Back to results"}</Button
          >
        {:else if scope}
          {#if client.discover}
            <Button class="open-discovery" onclick={showDiscovery}>Discovery</Button>
          {/if}
          <Button class="open-history" label="History" onclick={() => showHistory()}>
            <History size={16} aria-hidden="true" />
          </Button>
          <Button
            class="open-identify"
            label="Open exact version"
            onclick={() => changeMode("identify")}
          />
        {/if}
      </div>
    </header>

    {#if scope}
      {@const selected = scope}
      {#if mode === "notes"}
        <div class="controls">
          <label
            >Collection
            <select
              value={scope.c}
              onchange={(event) => {
                const next = collections.find((s) => s.c === event.currentTarget.value);
                if (next) navigate({ kind: "list", ...next });
              }}
            >
              {#each collections as item (item.c)}
                <option value={item.c}>{item.c}</option>
              {/each}
            </select>
          </label>
          <form
            aria-label="Search collection"
            onsubmit={(event) => {
              event.preventDefault();
              searchNotes();
            }}
          >
            <SearchInput
              ariaLabel="Search notes"
              placeholder="Search notes"
              bind:value={search}
              block
              onclear={searchNotes}
            />
            <Button type="submit" tone="info" surface="solid">Search</Button>
          </form>
        </div>
        {#if page}
          <div class="summary">
            <strong role="status">{page.total} {page.total === 1 ? "result" : "results"}</strong>
            <span
              >Last complete scan <time datetime={page.complete_as_of} title={page.complete_as_of}
                >{formatDate(page.complete_as_of)}</time
              ></span
            >
            <span>Capture <strong>{page.capture_mode}</strong></span>
          </div>
          <ul aria-label="Observed notes">
            {#each page.rows as row (row.lineage_id)}
              <li class="result">
                <div>
                  <button
                    type="button"
                    class="path"
                    data-lineage={row.lineage_id}
                    onclick={() => {
                      origin = {
                        scope: selected,
                        lineage: row.lineage_id,
                        query,
                        count: page!.rows.length,
                      };
                      navigate(current(row));
                    }}>{row.path}</button
                  >
                  {#if row.snippet}<p>{row.snippet}</p>{/if}
                  <MemoryOKF okf={row.okf} />
                </div>
                <div class="metadata">
                  <span
                    >Observed <time datetime={row.observed_at} title={row.observed_at}
                      >{formatDate(row.observed_at)}</time
                    ></span
                  >
                  <span>Indexing <strong>{row.readiness}</strong></span>
                </div>
              </li>
            {:else}
              <li>{query ? "No matching notes" : "No notes in this collection"}</li>
            {/each}
          </ul>
          {#if page.next}<Button busy={loading} onclick={() => notes(selected, page)}
              >Load more</Button
            >{/if}
        {/if}
      {:else if mode === "discovery"}
        {#if client.discover && target?.kind !== "exact"}
          {#key client}
            {#key memoryPath(selection)}
              <MemoryDiscovery
                discover={client.discover}
                scope={selected}
                lineage={target?.l}
                {navigate}
                {onauthfailure}
              />
            {/key}
          {/key}
        {/if}
      {:else if mode === "identify"}
        <form
          aria-label="Open exact version"
          onsubmit={(event) => {
            event.preventDefault();
            identify(selected);
          }}
        >
          <label
            >Node ID<TextInput
              bind:value={node}
              block
              inputmode="numeric"
              required
              disabled={loading}
            /></label
          >
          <label
            >Version UUID<TextInput block bind:value={version} required disabled={loading} /></label
          >
          <Button type="submit" busy={loading}>Open version</Button>
        </form>
      {:else}
        {#if !target}
          <form
            aria-label="Find a former path"
            onsubmit={(event) => {
              event.preventDefault();
              if (path) readHistory(selected, { path });
            }}
          >
            <label
              >Former path<TextInput
                block
                bind:value={path}
                placeholder="runbooks/restore.md"
                required
              /></label
            >
            <Button type="submit">Search history</Button>
          </form>
        {/if}
        {#if historyPage}
          {#each groups as [lineage, rows] (lineage)}
            <h2>Lineage {lineage}</h2>
            <ul>
              {#each rows as row}
                {@const r = row.observation}
                {@const candidate = row.same_path_unproven}
                <li>
                  <strong>{r.path}</strong>
                  <div>Version <code>{r.content_version_id}</code></div>
                  <div>SHA-256 <code>{r.sha256}</code></div>
                  <div class="actions">
                    <Button
                      size="sm"
                      label="Open observation"
                      ariaLabel={"Open observation " + r.observed_at}
                      onclick={() => navigate(exact(r))}
                    />
                    <time datetime={r.observed_at}>{r.observed_at}</time>
                  </div>
                  {#each row.checkpoints as at}
                    <div class="actions">
                      <Button
                        size="sm"
                        label="Open checkpoint"
                        ariaLabel={"Open checkpoint " + at}
                        onclick={() => navigate({ ...exact(r), at })}
                      />
                      <time datetime={at}>{at}</time>
                    </div>
                  {/each}
                  {#if candidate && candidate.path === r.path && candidate.collection_id === selected.c && candidate.vault_id === selected.v && candidate.lineage_id !== lineage}
                    <div class="actions">
                      <Button size="sm" onclick={() => navigate(current(candidate))}
                        >Open same path · identity unverified</Button
                      >
                    </div>
                  {/if}
                </li>
              {/each}
            </ul>
          {:else}
            <p>No retained observations</p>
          {/each}
          {#if historyPage.next && historyFilter}
            {@const filter = historyFilter}
            <Button busy={loading} onclick={() => readHistory(selected, filter, historyPage)}
              >Load more</Button
            >
          {/if}
        {/if}
      {/if}
    {:else if !loading && !error}
      <p>No collections available</p>
    {/if}
    {#if loading}<p role="status" aria-live="polite">Loading…</p>{/if}
    {#if error}
      <p role="alert">{error}</p>
      {#if retry}<Button onclick={retry}>Retry</Button>
      {:else if !scope}<Button onclick={() => navigate({ kind: "home" })}>Back to Memory</Button
        >{/if}
    {/if}
  {/if}
</main>

<style>
  .memory {
    flex: 1;
    min-height: 0;
    overflow: auto;
    overflow-wrap: anywhere;
    padding: var(--space-6);
    color: var(--text-secondary);
  }
  .reading {
    margin-top: var(--space-5);
    color: var(--text-primary);
  }
  header,
  .actions,
  .summary,
  form,
  .metadata {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-3);
  }
  header {
    justify-content: space-between;
    margin-bottom: var(--space-6);
  }
  h1,
  h2,
  strong {
    color: var(--text-primary);
    font-weight: var(--font-weight-semibold);
  }
  h1 {
    margin: 0;
    font-size: var(--font-size-xl);
  }
  h2 {
    margin-top: var(--space-6);
    font-size: var(--font-size-md);
  }
  .controls,
  .result {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 2fr);
    align-items: end;
    gap: var(--space-5);
  }
  form {
    align-items: end;
    flex-wrap: nowrap;
  }
  form > :global(:first-child),
  label {
    flex: 1;
    min-width: 0;
  }
  label {
    display: grid;
    gap: var(--space-2);
    font-weight: var(--font-weight-medium);
  }
  select {
    min-width: 0;
    width: 100%;
    height: var(--kit-control-height, var(--control-height));
    padding-inline: var(--space-3);
    background: var(--bg-surface);
    color: var(--text-primary);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
  }
  select:focus-visible {
    outline: var(--focus-ring);
  }
  .summary {
    margin-block: var(--space-6) var(--space-3);
    gap: var(--space-5);
  }
  .summary,
  .metadata {
    font-size: var(--font-size-sm);
    font-variant-numeric: tabular-nums;
  }
  ul {
    list-style: none;
    margin: 0 0 var(--space-4);
    padding: 0;
  }
  li {
    padding-block: var(--space-5);
    border-top: 1px solid var(--border-muted);
  }
  li .actions {
    margin-top: var(--space-3);
  }
  .result {
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: center;
  }
  .metadata {
    align-items: end;
    flex-direction: column;
    gap: var(--space-1);
  }
  .path {
    color: var(--text-primary);
    font-weight: var(--font-weight-semibold);
    background: none;
    padding: var(--space-2) 0;
    border: 0;
    text-align: left;
    cursor: pointer;
  }
  .path:hover,
  .path:focus-visible {
    text-decoration: underline;
    text-underline-offset: 0.2em;
  }
  .result p {
    margin: var(--space-1) 0;
    max-width: 74ch;
  }
  @media (max-width: 760px) {
    .memory {
      padding: var(--space-4);
    }
    .result,
    .controls,
    form {
      display: grid;
      grid-template-columns: minmax(0, 1fr);
      gap: var(--space-3);
    }
    .metadata {
      align-items: start;
    }
    .summary {
      align-items: start;
      flex-direction: column;
      gap: var(--space-1);
    }
    .actions :global(button) {
      max-width: 100%;
    }
  }
</style>
