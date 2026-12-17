<script lang="ts">
  import { Button, EmptyState, Spinner } from "@kenn-io/kit-ui";
  import { tick } from "svelte";
  import PhotoAlbumCover from "./PhotoAlbumCover.svelte";
  import type { Photos } from "./photos.svelte.js";
  import type { PhotoPreviewCache } from "./photoPreviewCache.js";
  import { monthLabel } from "./photoGrid.js";
  import { timelineCards } from "./photoTimeline.js";

  let { photos, cache }: { photos: Photos; cache: PhotoPreviewCache } = $props();
  // Counts own the cards, so a failed or pending covers request leaves them navigable.
  const years = $derived(photos.timeline ? timelineCards(photos.timeline, photos.covers) : []);
  const missing = $derived(photos.timeline?.missing ?? 0);
  const problem = $derived(
    photos.timelineError ||
      (photos.covers?.available === false ? "Timeline covers are unavailable." : ""),
  );
  let container: HTMLDivElement;

  async function openYear(year: string) {
    photos.setView("months");
    await tick();
    const heading = container?.querySelector<HTMLElement>(`[data-year="${year}"]`);
    if (!heading) return;
    heading.focus({ preventScroll: true });
    // The cards are the nearest scroller. scrollIntoView would also move the page above them
    // and push the search controls out of view on a phone.
    const margin = Number.parseFloat(getComputedStyle(heading).scrollMarginTop) || 0;
    container.scrollTop +=
      heading.getBoundingClientRect().top - container.getBoundingClientRect().top - margin;
  }
</script>

{#snippet card(item: ReturnType<typeof timelineCards>[number]["months"][number])}
  {@const isYear = item.key.length === 4}
  {@const label = isYear ? item.key : monthLabel(item.key)}
  {@const count = `${item.count.toLocaleString()} photo${item.count === 1 ? "" : "s"}`}
  <li>
    <button
      type="button"
      disabled={!photos.canJump}
      aria-label={`${label}, ${count}`}
      onclick={() => (isYear ? void openYear(item.key) : void photos.jumpTo(item.key, false))}
    >
      <PhotoAlbumCover
        {cache}
        assetID={item.cover?.asset_id}
        generationID={item.cover?.generation_id}
        rotation={item.cover?.rotation}
        unavailable={photos.covers ? photos.covers.available === false : !!photos.timelineError}
      />
      <span class="caption"><strong>{label}</strong><span>{count}</span></span>
    </button>
  </li>
{/snippet}

<div class="timeline-cards" bind:this={container}>
  {#if problem}
    <div class="status" role="alert">
      {problem}
      <Button
        size="sm"
        disabled={photos.timelineLoading}
        ariaLabel="Retry timeline"
        onclick={() => void photos.loadTimeline()}>Retry</Button
      >
    </div>
  {/if}
  {#if !photos.timeline && photos.timelineLoading}
    <div class="status" role="status">
      <Spinner size={14} />{photos.view === "years" ? "Loading years…" : "Loading months…"}
    </div>
  {:else if !years.length && photos.timeline}
    <EmptyState title="No dated photos" />
  {:else if photos.view === "years"}
    <ul aria-label="Years">
      {#each years as year (year.key)}{@render card(year)}{/each}
    </ul>
  {:else}
    {#each years as year (year.key)}
      <h2 tabindex="-1" data-year={year.key}>{year.key}</h2>
      <ul aria-label={year.key}>
        {#each year.months as month (month.key)}{@render card(month)}{/each}
      </ul>
    {/each}
  {/if}
  {#if missing && photos.timeline}<p>{missing.toLocaleString()} undated</p>{/if}
</div>

<style>
  .timeline-cards {
    flex: 1;
    min-height: 0;
    overflow: auto;
    padding: var(--space-5);
    color: var(--text-muted);
  }
  .status {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    margin-bottom: var(--space-4);
  }
  h2 {
    margin: 0 0 var(--space-3);
    color: var(--text-primary);
    font-size: var(--font-size-xl);
    scroll-margin-top: var(--space-5);
  }
  ul {
    list-style: none;
    padding: 0;
    margin: 0 0 var(--space-5);
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
    gap: var(--space-4);
  }
  button {
    width: 100%;
    padding: 0;
    overflow: hidden;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    background: transparent;
    text-align: left;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  button:disabled {
    cursor: default;
    opacity: var(--opacity-disabled);
  }
  button:enabled:hover {
    border-color: var(--accent-blue);
  }
  button:focus-visible {
    outline: 3px solid var(--accent-blue);
    outline-offset: 2px;
  }
  .caption {
    display: flex;
    flex-direction: column;
    padding: var(--space-3);
    gap: var(--space-1);
    font-size: var(--font-size-sm);
  }
  strong {
    color: var(--text-primary);
    font-size: var(--font-size-md);
  }
  @media (max-width: 640px) {
    .timeline-cards {
      padding: var(--space-3);
    }
    ul {
      grid-template-columns: repeat(2, minmax(0, 1fr));
      gap: var(--space-3);
    }
  }
</style>
