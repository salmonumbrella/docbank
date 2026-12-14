<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import type { Reading } from "./memoryClient.js";
  import MemoryOKF from "./MemoryOKF.svelte";
  import { difference } from "./memoryDifference.js";

  let { before, after }: { before: Reading; after: Reading } = $props();
  const changes = $derived(difference(before, after));
  let visible = $state(200);

  function ending(line: string) {
    if (line.endsWith("\r\n")) return "CRLF";
    if (line.endsWith("\n")) return "LF";
    if (line.endsWith("\r")) return "CR";
    return "No final newline";
  }
</script>

{#snippet identity(label: string, reading: Reading)}
  {@const receipt = reading.receipt}
  <div role="group" aria-label={label}>
    <h4>{label}</h4>
    <bdi>{receipt.path}</bdi>
    <code>{receipt.content_version_id}</code>
    <time datetime={receipt.observed_at}>{receipt.observed_at}</time>
    <MemoryOKF okf={reading.okf} />
  </div>
{/snippet}

<section aria-label="Differences">
  <h3>Differences</h3>
  <div class="identities">
    {@render identity("Exact version", before)}
    {@render identity("Current · observed", after)}
  </div>
  {#if changes === "incomplete"}
    <p>At least one reading is incomplete. A full comparison needs both files.</p>
  {:else if changes === "limit"}
    <p>
      These notes exceed the comparison limit of 256 KiB per file or 250,000 line pairs including
      borders.
    </p>
  {:else if !changes.length}
    <p>No byte changes</p>
  {:else}
    <ol aria-label="Changed lines">
      {#each changes.slice(0, visible) as change (change.kind + change.line)}
        <li class:removed={change.kind === "removed"}>
          <span class="number"
            ><strong>{change.kind === "removed" ? "Removed" : "Added"}</strong> {change.line}</span
          >
          <code>{change.text.replace(/(?:\r\n?|\n)$/, "")}</code>
          <span class="ending">{ending(change.text)}</span>
        </li>
      {/each}
    </ol>
    {#if changes.length > visible}
      <Button label="Show more changes" onclick={() => (visible += 200)} />
    {/if}
  {/if}
</section>

<style>
  section {
    display: grid;
    gap: var(--space-3);
    min-width: 0;
    overflow-wrap: anywhere;
  }
  h3,
  h4,
  p,
  ol {
    margin: 0;
  }
  h3 {
    font-size: var(--font-size-lg);
  }
  .identities {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 18rem), 1fr));
    gap: var(--space-3);
    font-size: var(--font-size-sm);
  }
  .identities div {
    display: grid;
    gap: var(--space-1);
  }
  time,
  .ending {
    color: var(--text-secondary);
    font-variant-numeric: tabular-nums;
  }
  ol {
    list-style: none;
    padding: 0;
  }
  li {
    --change: var(--accent-green);
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: var(--space-2) var(--space-4);
    padding: var(--space-3);
    background: color-mix(in srgb, var(--change) 9%, var(--bg-surface));
  }
  li.removed {
    --change: var(--accent-red);
  }
  li code {
    white-space: pre-wrap;
    flex: 1 1 12rem;
    min-width: 0;
  }
  .number {
    min-width: 7rem;
    font-variant-numeric: tabular-nums;
  }
  .ending {
    font-size: var(--font-size-sm);
  }
</style>
