import type { PluginRegistry } from "@embedpdf/svelte-pdf-viewer";
import { expect, it, vi } from "vite-plus/test";
import { PDFReviewBridge } from "./pdfReview.js";

// An engine task that finishes only when the test says so, like a worker call.
function engineTask() {
  let finished = false;
  const waiting: (() => void)[] = [];
  return {
    wait(done: () => void) {
      if (finished) done();
      else waiting.push(done);
    },
    finish() {
      finished = true;
      waiting.splice(0).forEach((done) => done());
    },
  };
}

function editor(observe = true) {
  const host = document.createElement("div");
  const bridge = new PDFReviewBridge(host, vi.fn(), vi.fn());
  const open: ReturnType<typeof engineTask>[] = [];
  const call = () => {
    const task = engineTask();
    open.push(task);
    return task;
  };
  const setFormFieldState = vi.fn(call);
  const getPageAnnoWidgets = vi.fn(call);
  const engine = { saveAsCopy: undefined as unknown, setFormFieldState, getPageAnnoWidgets };
  const doc = { id: "source" };
  const changed = vi.fn();
  const commit = vi.fn(async () => true);
  const save = vi.fn(async () => new ArrayBuffer(8));
  const saveAsCopy = vi.fn(() => ({ toPromise: save }));
  engine.saveAsCopy = saveAsCopy;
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
    getEngine: () => engine,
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
  if (observe) bridge.onchange(changed);
  bridge.ready(registry as unknown as PluginRegistry);
  // What the form plugin does for one field change: read the widgets, set the
  // state, read them back, and only then report the new value.
  const fieldChange = async () => {
    const wait = (task: { wait(done: () => void): void }) =>
      new Promise<void>((resolve) => task.wait(resolve));
    await wait(engine.getPageAnnoWidgets());
    await wait(engine.setFormFieldState());
    await wait(engine.getPageAnnoWidgets());
    listeners.get("form")!({ documentId: "source" });
  };
  // Finish the oldest unfinished engine call and let what it unblocks run.
  const release = async () => {
    open.shift()!.finish();
    await vi.advanceTimersByTimeAsync(0);
  };
  return {
    bridge,
    host,
    changed,
    doc,
    listeners,
    commit,
    saveAsCopy,
    engine,
    setFormFieldState,
    fieldChange,
    release,
    open,
  };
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

it("flags a field edit when it starts and holds the save until it has been applied", async () => {
  vi.useFakeTimers();
  try {
    const { bridge, changed, commit, saveAsCopy, fieldChange, release, open } = editor();
    void fieldChange();
    // The edit is only in flight: the form plugin has reported nothing yet.
    await vi.advanceTimersByTimeAsync(0);
    expect(open).toHaveLength(1);
    await release();
    expect(changed).toHaveBeenCalledOnce();
    const saving = bridge.saveIncremental();
    let saved = false;
    void saving.then(() => (saved = true));
    // Between engine calls nothing is pending, yet the edit is still unfinished.
    await vi.advanceTimersByTimeAsync(50);
    expect(open).toHaveLength(1);
    expect(commit).not.toHaveBeenCalled();
    await release();
    expect(commit).not.toHaveBeenCalled();
    await release();
    await saving;
    expect(saved).toBe(true);
    expect(commit).toHaveBeenCalledBefore(saveAsCopy);
    bridge.dispose();
  } finally {
    vi.useRealTimers();
  }
});

it("settles a closing editor only after a stroke or field edit has been reported", async () => {
  vi.useFakeTimers();
  try {
    const { bridge, host, listeners, changed, fieldChange, release } = editor();
    host.dispatchEvent(new Event("pointerup"));
    let settled = false;
    void bridge.settled().then(() => (settled = true));
    await vi.advanceTimersByTimeAsync(800);
    // The viewer creates the stroke about 800 ms after the pen lifts.
    listeners.get("annotation")!({ documentId: "source", type: "create", committed: false });
    expect(changed).toHaveBeenCalledOnce();
    expect(settled).toBe(false);
    void fieldChange();
    await vi.advanceTimersByTimeAsync(200);
    expect(settled).toBe(false);
    await release();
    await release();
    await release();
    expect(settled).toBe(true);
    expect(changed).toHaveBeenCalledTimes(3);
    bridge.dispose();
  } finally {
    vi.useRealTimers();
  }
});

it("follows form calls only in the editor and puts the engine back on dispose", () => {
  const plain = editor(false);
  expect(Object.hasOwn(plain.engine, "setFormFieldState")).toBe(true);
  const original = plain.setFormFieldState;
  expect(plain.engine.setFormFieldState).toBe(original);
  const { bridge, engine, setFormFieldState } = editor();
  expect(engine.setFormFieldState).not.toBe(setFormFieldState);
  bridge.dispose();
  expect(engine.setFormFieldState).toBe(setFormFieldState);
});
