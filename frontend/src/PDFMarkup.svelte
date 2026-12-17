<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import { Button, Modal, Spinner, TextInput } from "@kenn-io/kit-ui";
  import OriginalPreview from "./OriginalPreview.svelte";
  import { APIError } from "./api-transport.js";
  import type { Node } from "./generated/docbank.js";
  import type { PDFReviewBridge } from "./pdfReview.js";
  import {
    isAbort,
    markupCopyName,
    markupFailure,
    markupNameError,
    markupSaveProblem,
    type MarkupResult,
  } from "./pdfMarkup.js";
  import type { SelectedSource } from "./selectedSource.js";
  import { hashFile, type UploadTransport } from "./upload.js";

  let {
    session,
    source,
    authorizationRevision,
    node,
    channel,
    onauthfailure,
    onsaved,
    onexit,
  }: {
    session: string;
    source: SelectedSource;
    authorizationRevision: number;
    node: Node;
    channel: UploadTransport;
    onauthfailure: (cause: unknown) => void;
    // A saved result or a changed file the caller should reload.
    onsaved: (result: MarkupResult) => void;
    // Leave editing; `workspace` closes the whole reader.
    onexit: (workspace: boolean) => void;
  } = $props();

  type Phase = "editing" | "saving" | "saved" | "conflict" | "cannot";
  let bridge = $state<PDFReviewBridge>();
  let sourceURL = $state("");
  let dirty = $state(false);
  let phase = $state<Phase>("editing");
  let signed = $state(false);
  // The file moved on since it was opened, so only a copy can be saved.
  let stale = $state(false);
  const copyOnly = $derived(signed || stale);
  let tooLarge = $state(false);
  let dialog = $state<"discard" | "copy" | "stop" | undefined>();
  let copyName = $state("");
  let notice = $state("");
  let failure = $state("");
  let controller: AbortController | undefined;
  // Everything below runs once for this mount: the file is pinned by revision.
  const parentID = untrack(() => node.parent_id ?? 0);
  const folder = untrack(() => source.path.replace(/\/[^/]*$/, "") || "/");
  const nameError = $derived(markupNameError(copyName));
  const saving = $derived(phase === "saving");
  const busy = $derived(phase === "saving" || phase === "saved");
  const ready = $derived(!!bridge && !!sourceURL);

  function bind(value: PDFReviewBridge): void {
    bridge = value;
    value.onchange(() => {
      dirty = true;
      notice = "";
      if (phase === "cannot") phase = "editing";
    });
  }

  // The window's close button and Escape leave the whole reader.
  let leaving = false;
  let gone = false;
  onDestroy(() => (gone = true));
  export async function requestClose(workspace = true): Promise<void> {
    leaving = workspace;
    // A stroke or field change just made may not have reached the document yet.
    if (!saving) await bridge?.settled();
    if (gone) return;
    if (saving) dialog = "stop";
    else if (dirty) dialog = "discard";
    else onexit(workspace);
  }

  function openCopy(): void {
    if (phase === "conflict") phase = "editing";
    copyName = markupCopyName(source.name);
    failure = "";
    dialog = "copy";
  }

  async function save(kind: "version" | "copy"): Promise<void> {
    if (saving || !bridge || !sourceURL) return;
    if (kind === "copy" && nameError) return;
    const fileName = kind === "copy" ? copyName.trim().normalize("NFC") : source.name;
    dialog = undefined;
    phase = "saving";
    failure = "";
    notice = "";
    const run = (controller = new AbortController());
    try {
      const saved = new Uint8Array(await bridge.saveIncremental());
      const original = new Uint8Array(await (await fetch(sourceURL)).arrayBuffer());
      const problem = markupSaveProblem(original, saved);
      if (problem) {
        tooLarge = problem === "too_large";
        phase = "cannot";
        return;
      }
      const file = new File([saved], fileName, { type: "application/pdf" });
      const hash = await hashFile(file, run.signal, () => {});
      const receipt = await channel.uploadFile(
        parentID,
        file,
        hash,
        run.signal,
        () => {},
        false,
        undefined,
        kind === "version"
          ? { nodeID: source.nodeID, ifRevision: authorizationRevision }
          : undefined,
      );
      if (kind === "version") {
        // The caller swaps in the new version; until then keep showing this one.
        dirty = false;
        phase = "saved";
        onsaved({ kind: "version", node: receipt.node });
        return;
      }
      dirty = false;
      phase = "editing";
      notice = `Saved as ${receipt.node.name}`;
      onsaved({ kind: "copy", node: receipt.node });
    } catch (cause) {
      if (isAbort(cause)) return;
      if (cause instanceof APIError && cause.status === 401) {
        onauthfailure(cause);
        return;
      }
      const problem = markupFailure(cause);
      if (problem.kind === "conflict") {
        stale = true;
        phase = "conflict";
      } else if (problem.kind === "cannot") {
        tooLarge = problem.tooLarge;
        phase = "cannot";
      } else {
        phase = "editing";
        if (problem.kind === "signed") {
          signed = true;
        } else failure = problem.message;
      }
    } finally {
      if (controller === run) controller = undefined;
    }
  }

  function stop(): void {
    controller?.abort();
    onexit(leaving);
  }

  function discardConflict(): void {
    onsaved({ kind: "refresh" });
    onexit(true);
  }
</script>

<div class="markup">
  <!-- Frozen while saving so an edit can't land after the bytes were captured. -->
  <div class="markup-reader" inert={busy}>
    <OriginalPreview
      {session}
      {source}
      {authorizationRevision}
      {onauthfailure}
      expanded
      editing
      onbridge={bind}
      onsource={(url) => (sourceURL = url)}
    />
  </div>
  <div class="markup-footer">
    <p class="status" role="status" aria-live="polite">
      {#if saving}<Spinner size={14} /> Saving…
      {:else if phase === "saved"}<Spinner size={14} /> Saved. Opening the new version…
      {:else if phase === "cannot"}
        <span class="problem"
          >{tooLarge
            ? "The edited file would be too large to reopen (limit 64 MiB). Nothing was saved."
            : "These edits can't be added to the original. Nothing was saved."}</span
        >
      {:else if failure}<span class="problem">{failure}</span>
      {:else if notice}{notice}
      {:else if signed}<span
          >This PDF has, or may have, signature fields. Adding to it could break a signature, so
          changes save as a new file.</span
        >
      {:else if stale}<span
          >This file changed since you opened it, so your edits can only be saved as a new file.</span
        >
      {:else if dirty}Unsaved changes
      {:else}No changes{/if}
    </p>
    <div class="actions">
      {#if phase === "cannot"}
        <Button onclick={() => (phase = "editing")}>Keep editing</Button>
        <Button tone="danger" onclick={() => onexit(false)}>Discard edits</Button>
      {:else}
        <Button disabled={busy} onclick={() => requestClose(false)}>Done</Button>
        <Button
          tone={copyOnly ? "info" : undefined}
          surface={copyOnly ? "solid" : undefined}
          disabled={busy || !dirty || !ready}
          onclick={openCopy}>Save as new file</Button
        >
        {#if !copyOnly}
          <Button
            tone="info"
            surface="solid"
            disabled={busy || !dirty || !ready}
            onclick={() => void save("version")}>Save version</Button
          >
        {/if}
      {/if}
    </div>
  </div>
</div>

{#if phase === "conflict"}
  <Modal title="This file changed" onclose={() => {}} closable={false}
    ><p>This file changed since you opened it. Your edits weren't saved.</p>
    {#snippet footer()}
      <Button onclick={discardConflict}>Discard edits</Button>
      <Button tone="info" surface="solid" onclick={openCopy}>Save as new file</Button>
    {/snippet}</Modal
  >
{/if}
{#if dialog === "discard"}
  <Modal title="Discard edits?" onclose={() => (dialog = undefined)}
    ><p>Your changes haven't been saved. The original is unchanged.</p>
    {#snippet footer()}
      <Button onclick={() => (dialog = undefined)}>Keep editing</Button>
      <Button tone="danger" onclick={() => onexit(leaving)}>Discard edits</Button>
    {/snippet}</Modal
  >
{:else if dialog === "stop"}
  <Modal title="Stop saving?" onclose={() => (dialog = undefined)}
    ><p>Stopping now discards your edits unless the save has already finished.</p>
    {#snippet footer()}
      <Button onclick={() => (dialog = undefined)}>Keep saving</Button>
      <Button tone="danger" onclick={stop}>Stop and close</Button>
    {/snippet}</Modal
  >
{:else if dialog === "copy"}
  <Modal title="Save as new file" onclose={() => (dialog = undefined)}
    ><form
      class="copy"
      onsubmit={(event) => {
        event.preventDefault();
        void save("copy");
      }}
    >
      <label for="markup-copy-name">File name</label>
      <TextInput id="markup-copy-name" bind:value={copyName} block autofocus />
      <p class="hint">Saves in {folder}. The original stays as it is.</p>
      {#if nameError}<p class="problem" role="alert">{nameError}</p>{/if}
    </form>
    {#snippet footer()}
      <Button onclick={() => (dialog = undefined)}>Cancel</Button>
      <Button tone="info" surface="solid" disabled={!!nameError} onclick={() => void save("copy")}
        >Save new file</Button
      >
    {/snippet}</Modal
  >
{/if}

<style>
  .markup {
    display: grid;
    grid-template-rows: minmax(0, 1fr) auto;
    height: 100%;
    min-width: 0;
    min-height: 0;
  }
  .markup-reader {
    min-width: 0;
    min-height: 0;
  }
  .markup-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: var(--space-3);
    padding: var(--space-4) var(--space-6);
    border-top: 1px solid var(--border-default);
  }
  .status {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    margin: 0;
    min-width: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .problem {
    color: var(--status-error-text);
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2);
    margin-left: auto;
  }
  .copy {
    display: grid;
    gap: var(--space-2);
    min-width: min(360px, 100%);
  }
  .copy .hint,
  .copy .problem {
    margin: 0;
    font-size: var(--font-size-sm);
  }
  .copy .hint {
    color: var(--text-muted);
  }
  @media (max-width: 760px) {
    .markup-footer {
      position: sticky;
      bottom: 0;
      z-index: 1;
      padding: var(--space-3);
      background: var(--bg-surface);
    }
    .status {
      flex-basis: 100%;
    }
    .actions {
      flex: 1 1 100%;
      margin-left: 0;
    }
    .actions :global(.kit-button:last-child) {
      flex: 1 1 100%;
    }
  }
</style>
