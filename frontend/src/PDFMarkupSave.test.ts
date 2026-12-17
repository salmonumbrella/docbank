import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import PDFMarkup from "./PDFMarkup.svelte";
import { APIError } from "./api-transport.js";
import type { Node, UploadReceipt } from "./generated/docbank.js";
import type { SelectedSource } from "./selectedSource.js";
import type { UploadTransport } from "./upload.js";

const reader = vi.hoisted(() => ({
  props: undefined as undefined | { onbridge: (b: unknown) => void; onsource: (u: string) => void },
  change: () => {},
  saved: new Uint8Array(),
}));
vi.mock("./OriginalPreview.svelte", () => ({
  default: (_anchor: unknown, props: NonNullable<typeof reader.props>) => {
    reader.props = props;
  },
}));

const original = new TextEncoder().encode("%PDF-1.7 original\n");
const grown = (extra = "update\n") => new TextEncoder().encode("%PDF-1.7 original\n" + extra);
const source = {
  kind: "live",
  key: "k",
  nodeID: 7,
  mutationRevision: 3,
  versionID: "00000000-0000-4000-8000-000000000001",
  blobHash: "a".repeat(64),
  size: original.length,
  name: "Form.pdf",
  path: "/forms/Form.pdf",
  mimeType: "application/pdf",
  modifiedAt: "2026-01-01T00:00:00Z",
} as SelectedSource;
const node = { id: 7, parent_id: 5, name: "Form.pdf", kind: "file", revision: 4 } as Node;

beforeEach(() => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => new Response(original));
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function open(
  upload: () => Promise<UploadReceipt>,
  bytes = grown(),
  settled: () => Promise<void> = async () => {},
) {
  const uploadFile = vi.fn(upload);
  const onsaved = vi.fn();
  const onexit = vi.fn();
  render(PDFMarkup, {
    session: "s",
    source,
    authorizationRevision: 4,
    node,
    channel: { uploadFile } as unknown as UploadTransport,
    onauthfailure: vi.fn(),
    onsaved,
    onexit,
  });
  reader.saved = bytes;
  reader.props!.onbridge({
    onchange: (callback: () => void) => {
      reader.change = callback;
    },
    settled: vi.fn(settled),
    saveIncremental: vi.fn(async () => reader.saved.slice().buffer),
  });
  reader.props!.onsource("blob:original");
  return { uploadFile, onsaved, onexit };
}

const receipt = (name: string, revision = 5) =>
  ({ status: "added", node: { id: 7, name, revision } }) as unknown as UploadReceipt;
const edit = async () => {
  reader.change();
  await screen.findByText("Unsaved changes");
};
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

it("saves a version pinned to the revision it opened, under the original name", async () => {
  const { onsaved, uploadFile } = open(async () => receipt("Form.pdf"));
  await edit();
  await click("Save version");
  await waitFor(() =>
    expect(onsaved).toHaveBeenCalledWith({
      kind: "version",
      node: { id: 7, name: "Form.pdf", revision: 5 },
    }),
  );
  const call = uploadFile.mock.calls[0] as unknown[];
  expect(call[0]).toBe(5);
  expect((call[1] as File).name).toBe("Form.pdf");
  expect(call[7]).toEqual({ nodeID: 7, ifRevision: 4 });
  expect(screen.getByText("Saved. Opening the new version…")).toBeTruthy();
});

it("offers only a new file after the file changed, and never sends the replace again", async () => {
  const { uploadFile } = open(async () => {
    throw new APIError("stale", 412, "stale_revision");
  });
  await edit();
  await click("Save version");
  expect(
    await screen.findByText("This file changed since you opened it. Your edits weren't saved."),
  ).toBeTruthy();
  await fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", { name: "Save as new file" }),
  );
  await waitFor(() => expect(screen.getByRole("textbox", { name: "File name" })).toBeTruthy());
  expect(screen.queryByRole("button", { name: "Save version" })).toBeNull();
  await click("Save new file");
  await waitFor(() => expect(uploadFile).toHaveBeenCalledTimes(2));
  expect((uploadFile.mock.calls[1] as unknown[])[7]).toBeUndefined();
});

it("hides Save version once the server reports signature fields", async () => {
  const { onsaved } = open(async () => {
    throw new APIError("signatures", 409, "signature_fields");
  });
  await edit();
  await click("Save version");
  expect(await screen.findByText(/This PDF has, or may have, signature fields\./)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save version" })).toBeNull();
  expect(screen.getByRole("button", { name: "Save as new file" })).toBeTruthy();
  expect(onsaved).not.toHaveBeenCalled();
});

it.each(["prefix", "client size", "server size"])(
  "rejects an invalid saved result (%s)",
  async (reason) => {
    const bytes =
      reason === "prefix"
        ? new TextEncoder().encode("%PDF-1.7 rewritten, longer\n")
        : reason === "client size"
          ? new Uint8Array(64 * 1024 * 1024 + 1)
          : grown();
    const { uploadFile } = open(async () => {
      throw new APIError("too large", 422, "too_large");
    }, bytes);
    await edit();
    await click("Save version");
    const message =
      reason === "prefix"
        ? "These edits can't be added to the original. Nothing was saved."
        : "The edited file would be too large to reopen (limit 64 MiB). Nothing was saved.";
    expect(await screen.findByText(message)).toBeTruthy();
    expect(uploadFile).toHaveBeenCalledTimes(reason === "server size" ? 1 : 0);
    expect(screen.queryByRole("button", { name: "Save as new file" })).toBeNull();
    expect(screen.getByRole("button", { name: "Discard edits" })).toBeTruthy();
    if (reason === "prefix")
      expect(screen.getByRole("button", { name: "Keep editing" })).toBeTruthy();
  },
);

it("saves a copy under the typed name, freezing the reader until it completes", async () => {
  let finish: (value: UploadReceipt) => void = () => {};
  const { onsaved, uploadFile } = open(
    () => new Promise<UploadReceipt>((resolve) => (finish = resolve)),
  );
  const frozen = () => (document.querySelector(".markup-reader") as HTMLElement).inert;
  await edit();
  expect(frozen()).toBe(false);
  await click("Save as new file");
  const name = screen.getByRole("textbox", { name: "File name" }) as HTMLInputElement;
  expect(name.value).toBe("Form (filled).pdf");
  expect(screen.getByText(/Saves in \/forms\./)).toBeTruthy();
  await fireEvent.input(name, { target: { value: "Kayaks.pdf" } });
  await click("Save new file");
  await waitFor(() => expect(uploadFile).toHaveBeenCalledOnce());
  expect(frozen()).toBe(true);
  finish(receipt("Kayaks 2.pdf"));
  await waitFor(() => expect(screen.getByText("Saved as Kayaks 2.pdf")).toBeTruthy());
  expect(frozen()).toBe(false);
  const call = uploadFile.mock.calls[0] as unknown[];
  expect((call[1] as File).name).toBe("Kayaks.pdf");
  expect(call[7]).toBeUndefined();
  expect(onsaved).toHaveBeenCalledWith({
    kind: "copy",
    node: { id: 7, name: "Kayaks 2.pdf", revision: 5 },
  });
});

it.each(["already edited", "edit during settle", "clean"])(
  "settles before closing (%s)",
  async (state) => {
    let settle: () => void = () => {};
    const { onexit } = open(
      async () => receipt("x"),
      grown(),
      () => new Promise<void>((resolve) => (settle = resolve)),
    );
    if (state === "already edited") await edit();
    await click("Done");
    expect(onexit).not.toHaveBeenCalled();
    expect(screen.queryByText("Discard edits?")).toBeNull();
    if (state === "edit during settle") reader.change();
    settle();
    if (state !== "clean") {
      expect(await screen.findByText("Discard edits?")).toBeTruthy();
      expect(onexit).not.toHaveBeenCalled();
      await click("Keep editing");
      await click("Done");
      settle();
      expect(await screen.findByText("Discard edits?")).toBeTruthy();
      await click("Discard edits");
      expect(onexit).toHaveBeenCalledWith(false);
    } else {
      await waitFor(() => expect(onexit).toHaveBeenCalledWith(false));
    }
  },
);
