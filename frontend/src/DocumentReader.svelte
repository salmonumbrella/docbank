<script lang="ts">
  import { tick, untrack } from "svelte";
  import { Button, Modal, overlayScrollbars } from "@kenn-io/kit-ui";
  import AppTooltip from "./AppTooltip.svelte";
  import DownloadButton from "./DownloadButton.svelte";
  import OriginalPreview from "./OriginalPreview.svelte";
  import PDFMarkup from "./PDFMarkup.svelte";
  import RedactionReview from "./RedactionReview.svelte";
  import { pdfMarkupAction, pdfRedactionAction } from "./documentReader.js";
  import type { MarkupResult } from "./pdfMarkup.js";
  import type { UploadTransport } from "./upload.js";
  import type { APIError } from "./api-transport.js";
  import type { HostedVaultTarget } from "./hostedVault.js";
  import type { Node } from "./generated/docbank.js";
  import type { SelectedSource } from "./selectedSource.js";
  let {
    session,
    hosted,
    source,
    authorizationRevision,
    node,
    actionsDisabled = false,
    onauthfailure,
    onhostederror,
    onclose,
    startReview = false,
    onpublished,
    onproductions,
    redactionAvailable = false,
    uploadChannel = null,
    uploadChannelError = "",
    onsaved,
  }: {
    session: string;
    hosted?: HostedVaultTarget;
    source: SelectedSource;
    authorizationRevision: number;
    node?: Node;
    actionsDisabled?: boolean;
    onauthfailure: (cause: unknown) => void;
    onhostederror?: (cause: APIError) => void;
    onclose: () => void;
    startReview?: boolean;
    redactionAvailable?: boolean;
    onpublished?: () => void;
    onproductions?: () => void;
    uploadChannel?: UploadTransport | null;
    uploadChannelError?: string;
    onsaved?: (result: MarkupResult) => void;
  } = $props();
  let redacting = $state(untrack(() => (hosted ? false : startReview)));
  let review = $state<ReturnType<typeof RedactionReview>>();
  let reviewTrigger = $state<HTMLElement>();
  // The file and revision are pinned when editing starts, so a refresh of the
  // surrounding view cannot discard unsaved edits.
  let editing = $state<{ node: Node; channel: UploadTransport; key: string }>();
  // A saved version replaces the source; only then does reading resume.
  $effect(() => {
    if (editing && source.key !== editing.key) editing = undefined;
  });
  let markup = $state<ReturnType<typeof PDFMarkup>>();
  const markupAction = $derived(
    hosted
      ? null
      : pdfMarkupAction(
          source,
          node,
          actionsDisabled,
          uploadChannelError || (!uploadChannel ? "Connecting upload channel" : ""),
        ),
  );
  const markupDisabled = $derived(markupAction?.disabledReason ?? "");
  const redactionAction = $derived(
    hosted ? null : pdfRedactionAction(source, node, actionsDisabled, redactionAvailable),
  );
  const redactionDisabled = $derived(redactionAction?.disabledReason ?? "");
  const pdf = $derived(source.mimeType.split(";")[0]?.trim().toLowerCase() === "application/pdf");
</script>

<div class="reader-shell">
  <Modal
    title={editing ? `Edit ${source.name}` : redacting ? `Redact ${source.name}` : source.name}
    ariaLabel={`${editing ? "Edit" : redacting ? "Redact" : "Read"} ${source.name}`}
    width="calc(100vw - 32px)"
    maxWidth="none"
    maxHeight="calc(100svh - 32px)"
    footer={redacting || editing ? undefined : readingActions}
    closable
    onclose={() => {
      if (editing) markup?.requestClose();
      else if (redacting) review?.requestClose(true);
      else onclose();
    }}
  >
    <div class="reader-content" class:pdf {@attach overlayScrollbars({ axis: "both" })}>
      {#if editing}
        <PDFMarkup
          bind:this={markup}
          {session}
          {source}
          {authorizationRevision}
          node={editing.node}
          channel={editing.channel}
          {onauthfailure}
          onsaved={(result) => onsaved?.(result)}
          onexit={(workspace) => {
            editing = undefined;
            if (workspace) onclose();
          }}
        />
      {:else if pdf && !hosted}
        <RedactionReview
          bind:this={review}
          active={redacting}
          {session}
          {source}
          bind:authorizationRevision
          {onauthfailure}
          {onpublished}
          {onproductions}
          onworkspaceclose={onclose}
          onclose={() => {
            redacting = false;
            void tick().then(() => reviewTrigger?.querySelector("button")?.focus());
          }}
        />
      {:else}<OriginalPreview
          {session}
          {hosted}
          {source}
          {authorizationRevision}
          {onauthfailure}
          {onhostederror}
          expanded
        />{/if}
    </div>
  </Modal>
</div>

{#snippet readingActions()}
  <div class="reading-actions">
    <DownloadButton
      {session}
      {hosted}
      {source}
      {authorizationRevision}
      {onauthfailure}
      {onhostederror}
    />
    {#if markupAction}
      <AppTooltip text={markupDisabled}>
        <Button
          disabled={!!markupDisabled}
          onclick={() => {
            if (node && uploadChannel) editing = { node, channel: uploadChannel, key: source.key };
          }}>Fill or mark up</Button
        >
      </AppTooltip>
    {/if}
    {#if redactionAction}
      <span bind:this={reviewTrigger}>
        <AppTooltip text={redactionDisabled}>
          <Button disabled={!!redactionDisabled} onclick={() => (redacting = true)}
            >Redact PDF</Button
          >
        </AppTooltip>
      </span>
    {/if}
  </div>
{/snippet}

<style>
  .reading-actions {
    display: flex;
    gap: var(--space-2);
  }
  .reader-shell > :global(.kit-modal-overlay > .kit-modal-panel) {
    height: calc(100svh - 32px);
  }
  .reader-shell > :global(.kit-modal-overlay > .kit-modal-panel > .kit-modal-body) {
    display: flex;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }
  .reader-content {
    flex: 1;
    min-width: 0;
    min-height: 0;
    overflow: auto;
  }
  .reader-content.pdf {
    overflow: hidden;
  }
</style>
