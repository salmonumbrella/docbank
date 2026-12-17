import type { PluginRegistry } from "@embedpdf/svelte-pdf-viewer";
import { expect, it, vi } from "vite-plus/test";
import { PDFReviewBridge } from "./pdfReview.js";

function editor() {
  const host = document.createElement("div");
  const bridge = new PDFReviewBridge(host, vi.fn(), vi.fn());
  const doc = { id: "source" };
  const changed = vi.fn();
  const commit = vi.fn(async () => true);
  const save = vi.fn(async () => new ArrayBuffer(8));
  const saveAsCopy = vi.fn(() => ({ toPromise: save }));
  const listeners = new Map<string, (event: object) => void>();
  const hook = (name: string) => (listener: (event: object) => void) => {
    listeners.set(name, listener);
    return () => listeners.delete(name);
  };
  const passive = () => () => {};
  const scope = {
    isMarqueeRedactActive: () => false,
    endRedact: vi.fn(),
    getCurrentPage: () => 1,
    commit: () => ({ toPromise: commit }),
    getState: () => ({ hasPendingChanges: false }),
  };
  const registry = {
    getEngine: () => ({ saveAsCopy }),
    getPlugin: () => ({
      provides: () => ({
        forDocument: () => scope,
        getActiveDocument: () => doc,
        onAnnotationEvent: hook("annotation"),
        onFieldValueChange: hook("form"),
        onSelectionChange: passive,
        onBeginSelection: passive,
        onEndSelection: passive,
        onStateChange: passive,
        onPendingChange: passive,
        onPageChange: passive,
        onDocumentOpened: passive,
        onZoomChange: passive,
        onRotateChange: passive,
        onScrollChange: passive,
        onViewportResize: passive,
        enableCategory: vi.fn(),
      }),
    }),
  };
  bridge.onchange(changed);
  bridge.ready(registry as unknown as PluginRegistry);
  return { bridge, host, changed, doc, listeners, commit, saveAsCopy };
}

it("observes edits to the active PDF without treating load or commit as edits", () => {
  const { bridge, changed, listeners } = editor();
  const annotation = listeners.get("annotation")!;
  annotation({ documentId: "source", type: "loaded" });
  annotation({ documentId: "source", type: "create", committed: true });
  listeners.get("form")!({ documentId: "other" });
  expect(changed).not.toHaveBeenCalled();
  annotation({ documentId: "source", type: "create", committed: false });
  listeners.get("form")!({ documentId: "source" });
  expect(changed).toHaveBeenCalledTimes(2);
  bridge.dispose();
  expect(listeners.size).toBe(0);
});

it("commits changes before opting just this save into incremental output", async () => {
  const { bridge, doc, commit, saveAsCopy } = editor();
  const bytes = await bridge.saveIncremental();
  expect(bytes.byteLength).toBe(8);
  expect(commit).toHaveBeenCalledBefore(saveAsCopy);
  expect(saveAsCopy).toHaveBeenCalledWith({ id: doc.id, docbankIncremental: true });
  expect(doc).not.toHaveProperty("docbankIncremental");
  bridge.dispose();
});

it("waits for a just-drawn ink stroke to become an annotation before committing", async () => {
  vi.useFakeTimers();
  try {
    const { bridge, host, commit, saveAsCopy } = editor();
    host.dispatchEvent(new Event("pointerup"));
    const saving = bridge.saveIncremental();
    await vi.advanceTimersByTimeAsync(800);
    expect(commit).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(200);
    await saving;
    expect(commit).toHaveBeenCalledBefore(saveAsCopy);
    bridge.dispose();
  } finally {
    vi.useRealTimers();
  }
});

it("does not export a failed annotation commit", async () => {
  const { bridge, commit, saveAsCopy } = editor();
  commit.mockResolvedValueOnce(false);
  await expect(bridge.saveIncremental()).rejects.toThrow();
  expect(saveAsCopy).not.toHaveBeenCalled();
  bridge.dispose();
});
