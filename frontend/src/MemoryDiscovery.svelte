<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import { Button, Checkbox, TextInput } from "@kenn-io/kit-ui";
  import { APIError, NetworkError } from "./api-transport.js";
  import type {
    ListMemoryLinksRequest,
    MemoryCitationLabel,
    MemoryQueryItem,
    QueryMemoryRequest,
  } from "./generated/docbank.js";
  import {
    current,
    type DiscoveryRequest,
    type DiscoveryResult,
    type MemoryClient,
    type Receipt,
  } from "./memoryClient.js";
  import type { Scope, Selection } from "./memoryRoute.js";
  import MemoryOKF from "./MemoryOKF.svelte";

  let {
    discover,
    scope,
    lineage,
    navigate,
    onauthfailure,
  }: {
    discover: NonNullable<MemoryClient["discover"]>;
    scope: Scope;
    lineage?: string;
    navigate: (selection: Selection) => void;
    onauthfailure: (cause: unknown) => void;
  } = $props();

  type Mode = QueryMemoryRequest["mode"] | ListMemoryLinksRequest["direction"] | "inspect" | "find";
  // The workspace keys this view by session client and selection, including lineage.
  let mode = $state<Mode>(untrack(() => (lineage ? "from" : "note")));
  let text = $state("");
  let folder = $state("");
  let path = $state("");
  let by = $state("folder");
  let fuzzy = $state(false);
  let metadata = $state("");
  let okf = $state("");
  let sourceKind = $state<ListMemoryLinksRequest["source_kind"] | "">("");
  let status = $state<ListMemoryLinksRequest["status"] | "">("");
  let resource = $state("");
  let result = $state.raw<DiscoveryResult>();
  let error = $state("");
  let busy = $state(false);
  let request: AbortController | undefined;
  onDestroy(() => request?.abort());

  function clear() {
    request?.abort();
    result = undefined;
    error = "";
    busy = false;
  }

  function occurrences(n: number) {
    return n + (n === 1 ? " occurrence" : " occurrences");
  }

  function filters(value: string) {
    const fields = new Map<string, string>();
    for (const line of value.split("\n")) {
      if (!line.trim()) continue;
      const i = line.indexOf("=");
      const key = line.slice(0, i);
      const literal = line.slice(i + 1);
      if (i < 1 || key.trim() !== key || !literal.trim() || fields.has(key)) return;
      fields.set(key, literal);
    }
    return Object.fromEntries(fields);
  }

  function selector(cursor?: string): DiscoveryRequest | undefined {
    const page = cursor ? { cursor } : {};
    switch (mode) {
      case "inspect":
        if (!lineage) return;
        return { kind: "inspect", params: { lineage_id: lineage } };
      case "find":
        if (!resource.trim()) {
          error = "Enter a nonblank resource.";
          return;
        }
        return { kind: "find", params: { resource, ...page } };
      case "from":
      case "to":
      case "broken":
        if (mode !== "broken" && !lineage) return;
        return {
          kind: "links",
          params: {
            direction: mode,
            ...(mode !== "broken" ? { lineage_id: lineage } : {}),
            ...(sourceKind ? { source_kind: sourceKind } : {}),
            ...(status ? { status } : {}),
            ...page,
          },
        };
      default: {
        const raw = filters(metadata);
        const claims = filters(okf);
        if (!raw || !claims) {
          error = "Use one key=value per line with a different key on each line.";
          return;
        }
        return {
          kind: "query",
          params: {
            mode,
            ...(text ? { text } : {}),
            ...(path ? { path } : {}),
            ...(folder ? { folder } : {}),
            ...(mode === "aggregate" ? { by } : {}),
            ...(mode === "path" && fuzzy ? { fuzzy } : {}),
            ...(Object.keys(raw).length ? { filters: raw } : {}),
            ...(Object.keys(claims).length ? { okf_filters: claims } : {}),
            ...page,
          },
        };
      }
    }
  }

  function failure(cause: unknown) {
    if (cause instanceof NetworkError) return "Docbank is unreachable. Check the connection.";
    if (cause instanceof APIError) {
      if (cause.status === 404 && cause.code !== "memory_unavailable")
        return "This daemon does not support Memory discovery.";
      if (cause.status === 409) return "Results changed. Run discovery again to start over.";
      if (cause.status === 503) return "Source status unknown. Try again after the next scan.";
      if (cause.status === 413 || cause.code === "memory_limit")
        return "Discovery exceeds the size limit.";
      if (cause.status === 422)
        return mode === "inspect"
          ? "Could not inspect this note. Check its frontmatter."
          : "Check the discovery fields and filters.";
      if (cause.code === "memory_integrity") return "Could not verify the discovery response.";
    }
    return "Discovery unavailable";
  }

  async function run(cursor?: string) {
    clear();
    const query = selector(cursor);
    if (!query) return;
    request = new AbortController();
    const { signal } = request;
    busy = true;
    try {
      const page = await discover(scope, query, signal);
      if (!signal.aborted) result = page;
    } catch (cause) {
      if (signal.aborted) return;
      if (cause instanceof APIError && cause.status === 401) onauthfailure(cause);
      else error = failure(cause);
    } finally {
      if (!signal.aborted) {
        request = undefined;
        busy = false;
      }
    }
  }
</script>

{#snippet observation(r: Receipt, readiness: string, reason?: string)}
  <div class="observation">
    <Button size="sm" onclick={() => navigate(current(r))}><bdi>{r.path}</bdi></Button>
    <span>Observed <time datetime={r.observed_at}>{r.observed_at}</time></span>
    <span>Indexing {readiness}</span>
    {#if reason && reason !== readiness}<span>{reason}</span>{/if}
  </div>
{/snippet}

{#snippet matches(items: MemoryQueryItem[])}
  <ul>
    {#each items as item}
      <li>
        {@render observation(item, item.readiness)}
        {#if item.excerpt}<p><bdi>{item.excerpt}</bdi></p>{/if}
        <MemoryOKF okf={item.okf} />
      </li>
    {/each}
  </ul>
{/snippet}

{#snippet citation(label: MemoryCitationLabel)}
  <div class="citation">
    <code>[^{label.label}]</code>
    <strong>{label.status}</strong>
    {#if label.resource}<bdi>{label.resource}</bdi>{/if}
    {#if label.source_indices.length}<span>Source indices {label.source_indices.join(", ")}</span
      >{/if}
    <span>{occurrences(label.count)} · bytes</span>
    {#each label.spans as span}<code>[{span.start}, {span.end})</code>{/each}
  </div>
{/snippet}

<section aria-label="Memory discovery">
  <p>
    Collection <bdi>{scope.c}</bdi>{#if lineage}
      · Current lineage <bdi>{lineage}</bdi>{/if}
  </p>
  <form
    aria-label="Discovery options"
    autocomplete="off"
    oninput={clear}
    onchange={clear}
    onsubmit={(event) => {
      event.preventDefault();
      void run();
    }}
  >
    <div class="fields">
      <label>
        Discover
        <select bind:value={mode} onchange={() => (status = "")}>
          <optgroup label="Indexed notes">
            <option value="note">Notes</option>
            <option value="metadata">Metadata</option>
            <option value="body">Body</option>
            <option value="path">Paths</option>
            <option value="count">Count notes</option>
            <option value="aggregate">Group notes</option>
          </optgroup>
          <optgroup label="Authored links">
            {#if lineage}
              <option value="from">Links from this note</option>
              <option value="to">Backlinks to this note</option>
            {/if}
            <option value="broken">Broken links in collection</option>
          </optgroup>
          <optgroup label="Citations">
            {#if lineage}<option value="inspect">Inspect this note</option>{/if}
            <option value="find">Find citing notes</option>
          </optgroup>
        </select>
      </label>
      {#if mode === "from" || mode === "to" || mode === "broken"}
        <label>
          Source kind
          <select bind:value={sourceKind}>
            <option value="">All sources</option>
            <option value="note">Notes</option>
            <option value="index">Indexes</option>
            <option value="log">Editorial logs</option>
          </select>
        </label>
        {#if mode !== "to"}
          <label>
            Link status
            <select bind:value={status}>
              <option value="">All statuses</option>
              {#if mode === "from"}<option value="resolved">Resolved</option>{/if}
              <option value="ambiguous">Ambiguous</option>
              <option value="unresolved">Unresolved</option>
            </select>
          </label>
        {/if}
      {:else if mode === "find"}
        <label>Exact resource<TextInput block bind:value={resource} required /></label>
      {:else if mode !== "inspect"}
        <label
          >Text<TextInput
            block
            bind:value={text}
            placeholder={mode === "path" ? "Filename or path" : "Literal text"}
          /></label
        >
        <label>Folder<TextInput block bind:value={folder} placeholder="ops/" /></label>
        <label>Exact path<TextInput block bind:value={path} placeholder="ops/restore.md" /></label>
        {#if mode === "aggregate"}
          <label
            >Group by<TextInput
              block
              bind:value={by}
              required
              placeholder="folder or field name"
            /></label
          >
        {:else if mode === "path"}
          <Checkbox bind:checked={fuzzy} label="Suggest similar filenames" />
        {/if}
      {/if}
    </div>
    {#if mode === "find"}
      <p>Matches the resource exactly, including spaces. Includes notes skipped by search.</p>
    {:else if mode === "inspect"}
      <p>Check how the current note’s footnotes match its declared sources.</p>
    {:else if mode === "from" || mode === "to" || mode === "broken"}
      <p>
        Links resolve against current indexed notes. A dated mention cannot establish a past
        destination.
      </p>
    {:else}
      <div class="fields">
        <label
          >Metadata filters<textarea rows="2" bind:value={metadata} placeholder="type=Procedure"
          ></textarea></label
        >
        <label
          >OKF filters<textarea rows="2" bind:value={okf} placeholder="expiry=stale"
          ></textarea></label
        >
      </div>
      <p>
        All filters must match. Enter one key=value per line. Leave blank to include all indexed
        notes.
      </p>
    {/if}
    <Button type="submit" tone="info" surface="solid" {busy}>Run discovery</Button>
  </form>
  {#if !lineage}
    <p>Open a current note to inspect its citations, links and backlinks.</p>
  {/if}
  {#if busy}<p role="status">Loading discovery…</p>{/if}
  {#if error}<p role="alert">{error}</p>{/if}

  {#if result?.kind === "query"}
    {@const r = result.report}
    <p role="status">
      <strong>{r.total} indexed {r.total === 1 ? "note" : "notes"}</strong>
      · {r.concepts}
      {r.concepts === 1 ? "concept" : "concepts"}
      {#if r.mode === "path"}
        · {r.exact_total} exact {r.exact_total === 1 ? "match" : "matches"}{/if}
      {#if r.mode === "aggregate"}
        · {r.missing} missing the field{/if}
      · Assessed <time datetime={r.as_of}>{r.as_of}</time>
    </p>
    {#if r.buckets.length}
      <ul aria-label="Groups">
        {#each r.buckets as bucket}
          <li><bdi>{bucket.key}</bdi> · <strong>{bucket.count}</strong></li>
        {/each}
      </ul>
    {/if}
    {@render matches(r.items)}
    {#if r.suggestions.length}
      <h2>Suggestions · excluded from totals</h2>
      {@render matches(r.suggestions)}
    {/if}
  {:else if result?.kind === "links"}
    {@const r = result.report}
    <p role="status">
      <strong>Indexed links · {occurrences(r.occurrences)}</strong>
      · {r.referring_lineages} referring {r.referring_lineages === 1 ? "lineage" : "lineages"}
      · {r.referring_notes} referring {r.referring_notes === 1 ? "note" : "notes"}
    </p>
    <div class="summary">
      {#each r.by_source_kind as group}
        <span
          >{group.source_kind} · {group.referring_lineages}
          {group.referring_lineages === 1 ? "source" : "sources"} · {occurrences(
            group.occurrences,
          )}</span
        >
      {/each}
    </div>
    <ul>
      {#each r.items as link}
        <li>
          {@render observation(link.source, link.source_readiness)}
          <p>
            {link.source_kind} · OKF {link.okf_kind}{#if link.editorial_date}
              · Editorial date {link.editorial_date}{/if}
          </p>
          <p>
            <bdi>{link.destination}{link.fragment ? "#" + link.fragment : ""}</bdi>
            · {link.kind} · bytes [{link.start}, {link.end}) · <strong>{link.status}</strong>
            {#if link.okf_edge}
              · OKF edge
            {:else if link.kind === "wikilink" || (link.resolution && link.resolution !== "exact")}
              · Docbank link{/if}
            {#if link.resolution}
              · {link.resolution}{/if}
          </p>
          {#if link.target}
            <div class="target">
              Target {@render observation(link.target, link.target_readiness ?? "")}
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if result?.kind === "inspect"}
    {@const r = result.report}
    {@const o = r.observation}
    <strong role="status">{r.support}</strong>
    <p>{r.syntax}</p>
    {@render observation(o, r.readiness)}
    <p>
      Vault {o.vault_id} · Node {o.node_id} · {o.size} bytes · Version
      <code>{o.content_version_id}</code>
    </p>
    <p>SHA-256 <code>{o.sha256}</code></p>
    <h2>Footnotes</h2>
    {#each r.labels as label}
      {@render citation(label)}
    {:else}
      <p>No literal footnotes found</p>
    {/each}
    <h2>Declared sources</h2>
    {#if r.unkeyed_indices.length}<p>Unkeyed indices {r.unkeyed_indices.join(", ")}</p>{/if}
    {#if r.shape_errors.length}<p>Malformed indices {r.shape_errors.join(", ")}</p>{/if}
    {#if r.duplicate_ids.length}<p>Duplicate IDs {r.duplicate_ids.join(", ")}</p>{/if}
    <ul>
      {#each r.sources as source, i}
        <li>
          <code>[{i}]</code> <bdi>{source.id ?? "Unkeyed"}</bdi> ·
          <bdi>{source.resource || "Missing resource"}</bdi>
          {#if source.title}
            · <bdi>{source.title}</bdi>{/if}
          {#if source.author}
            · <bdi>{source.author}</bdi>{/if}
          {#if source.last_modified}
            · {source.last_modified}{/if}
        </li>
      {:else}
        <li>No sources declared</li>
      {/each}
    </ul>
  {:else if result?.kind === "find"}
    {@const r = result.report}
    {#if r.complete}
      <strong role="status">{r.total} citing {r.total === 1 ? "note" : "notes"}</strong>
    {:else}
      <p role="alert">Partial results · {r.reasons.join(", ")}. The exact total is unknown.</p>
    {/if}
    <p>{r.support}</p>
    <ul>
      {#each r.items as item}
        <li>
          {@render observation(item, item.readiness, item.reason)}
          {#if item.title}<bdi>{item.title}</bdi>{/if}
          · {occurrences(item.count)}
          {#each item.labels as label}{@render citation(label)}{/each}
        </li>
      {/each}
    </ul>
    {#if r.diagnostics.length}
      <h2>Diagnostics</h2>
      <p>These footnotes do not establish a citation.</p>
      <ul>
        {#each r.diagnostics as item}
          <li>
            {@render observation(item, item.readiness, item.reason)}
            {@render citation(item)}
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
  {#if result && result.kind !== "inspect" && result.report.next_cursor}
    {@const next = result.report.next_cursor}
    <Button onclick={() => run(next)}>Next page</Button>
  {/if}
</section>

<style>
  section,
  form,
  label {
    display: grid;
    gap: var(--space-3);
    min-width: 0;
  }
  section {
    max-width: 72rem;
    grid-template-columns: minmax(0, 1fr);
    font-size: var(--font-size-sm);
    overflow-wrap: anywhere;
  }
  form,
  label {
    gap: var(--space-2);
  }
  form {
    padding-block: var(--space-4);
    border-block: 1px solid var(--border-muted);
  }
  .fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr));
    align-items: end;
    gap: var(--space-3);
  }
  label,
  h2,
  strong {
    font-weight: var(--font-weight-semibold);
    color: var(--text-primary);
  }
  select,
  textarea {
    min-width: 0;
    font: inherit;
    font-weight: normal;
    padding-inline: var(--space-3);
    background: var(--bg-surface);
    color: var(--text-primary);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
  }
  select {
    height: var(--kit-control-height, var(--control-height));
  }
  textarea {
    padding-block: var(--space-2);
    resize: vertical;
  }
  select:focus-visible,
  textarea:focus-visible {
    outline: var(--focus-ring);
  }
  form :global(button),
  section > :global(button) {
    justify-self: start;
  }
  p,
  h2,
  ul {
    margin: 0;
  }
  p {
    line-height: 1.5;
  }
  h2 {
    margin-top: var(--space-4);
    font-size: var(--font-size-md);
  }
  ul {
    list-style: none;
    padding: 0;
  }
  li {
    padding-block: var(--space-3);
    border-top: 1px solid var(--border-muted);
  }
  li p,
  .citation,
  .target {
    margin-block: var(--space-2);
  }
  bdi,
  code {
    white-space: pre-wrap;
  }
  .observation,
  .citation,
  .summary,
  .target {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2) var(--space-4);
    font-variant-numeric: tabular-nums;
  }
  .observation :global(button) {
    max-width: 100%;
  }
</style>
