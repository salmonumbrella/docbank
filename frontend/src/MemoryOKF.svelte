<script lang="ts">
  import { Chip } from "@kenn-io/kit-ui";
  import type { Reading } from "./memoryClient.js";

  let { okf }: { okf: Reading["okf"] } = $props();

  const kinds = {
    index: "OKF index",
    log: "OKF log",
    malformed: "OKF malformed",
    unavailable: "OKF unavailable",
  };
  const statuses = {
    draft: "Draft",
    stable: "Stable",
    deprecated: "Deprecated",
  };
  const expiries = {
    fresh: "Fresh",
    stale: "Stale",
    missing: "No expiry",
    malformed: "Malformed expiry",
  };
  const reviews = {
    "human-reviewed": "Recorded human review · applicability unknown",
    "machine-confirmed": "Recorded machine confirmation · applicability unknown",
    unverified: "Unverified",
  };

  function lookup(labels: Record<string, string>, value: unknown) {
    return typeof value === "string" && Object.hasOwn(labels, value) ? labels[value] : undefined;
  }
</script>

{#snippet badge(label: string, warning = false)}
  <Chip size="xs" uppercase={false} tone={warning ? "warning" : "neutral"}>{label}</Chip>
{/snippet}

{#if okf}
  <div class="advisories" role="group" aria-label="OKF advisories">
    {#if okf.profile_state === "ordinary" && okf.kind === "untyped"}
      {@render badge("Plain Markdown")}
    {:else if okf.profile_state === "pass"}
      {@render badge("Curated")}
    {:else if okf.profile_state === "fail"}
      {@render badge("Curated check failed", true)}
    {:else if okf.profile_state !== "ordinary" && okf.profile_state !== "exempt"}
      {@render badge("Profile unknown", true)}
    {/if}
    {#if okf.kind === "concept"}
      {#if okf.status !== undefined}
        {@const status = lookup(statuses, okf.status)}
        {@render badge(status ?? "Status unknown", !status || okf.status === "deprecated")}
      {/if}
      {#if okf.expiry !== undefined}
        {@const expiry = lookup(expiries, okf.expiry)}
        {@render badge(
          expiry ?? "Expiry unknown",
          !expiry || okf.expiry === "stale" || okf.expiry === "malformed",
        )}
      {/if}
      {#if okf.recorded_tier !== undefined}
        {@const review = lookup(reviews, okf.recorded_tier)}
        {#if review}<span>{review}</span>{:else}{@render badge("Review unknown", true)}{/if}
      {/if}
    {:else if okf.kind !== "untyped"}
      {@const kind = lookup(kinds, okf.kind)}
      {@render badge(kind ?? "OKF kind unknown", !kind || okf.kind === "malformed")}
    {/if}
    <span>Support unchecked</span>
    {#if Array.isArray(okf.findings) && okf.findings.length}
      <bdi>{okf.findings.filter((code) => typeof code === "string").join(", ")}</bdi>
    {/if}
  </div>
{/if}

<style>
  .advisories {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-1) var(--space-2);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    overflow-wrap: anywhere;
  }
</style>
