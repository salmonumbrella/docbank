<script lang="ts">
  import ImageIcon from "@lucide/svelte/icons/image";
  import { previewObjectURL, type PhotoPreviewCache } from "./photoPreviewCache.js";
  let {
    assetID,
    generationID,
    rotation = 0,
    cache,
    unavailable = false,
  }: {
    assetID?: string | null | undefined;
    generationID?: string | null | undefined;
    rotation?: number | undefined;
    cache: PhotoPreviewCache;
    unavailable?: boolean;
  } = $props();
  let url = $state("");
  let failed = $state(false);
  $effect(() => {
    url = "";
    failed = false;
    if (!assetID || !generationID) return;
    return previewObjectURL(
      cache,
      assetID,
      generationID,
      (value) => (url = value),
      () => (failed = true),
    );
  });
</script>

<div class="album-cover">
  {#if url}<img
      src={url}
      alt=""
      style:transform={`rotate(${rotation}deg)`}
      onerror={() => {
        url = "";
        failed = true;
      }}
    />
  {:else}<ImageIcon size="28" /><span
      >{failed || unavailable
        ? "Cover unavailable"
        : generationID
          ? "Loading cover…"
          : "No cover yet"}</span
    >{/if}
</div>

<style>
  .album-cover {
    position: relative;
    aspect-ratio: 1;
    background: var(--bg-inset);
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    overflow: hidden;
  }
  img {
    width: 100%;
    height: 100%;
    object-fit: cover;
  }
</style>
