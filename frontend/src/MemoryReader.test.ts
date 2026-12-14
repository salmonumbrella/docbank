import { afterEach, expect, it, vi } from "vite-plus/test";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { APIError, NetworkError } from "./api-transport.js";
import MemoryReader from "./MemoryReader.svelte";
import { current, exact, type Reading } from "./memoryClient.js";
import { fixture, staleConcept } from "./memory-test-fixtures.js";
import { memoryPath } from "./memoryRoute.js";

const button = (name: string) => screen.findByRole("button", { name });
const click = async (name: string) => fireEvent.click(await button(name));
const originalURL = location.href;

function pendingRead() {
  let resolve!: (result: Reading) => void;
  const promise = new Promise<Reading>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

afterEach(() => {
  cleanup();
  history.replaceState(null, "", originalURL);
  document.querySelector('meta[name="docbank-base-path"]')?.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("clears exact OKF claims while opening an unmarked version on the same lineage", async () => {
  const { reader, a, b, client } = fixture();
  const next = pendingRead();
  client.read.mockResolvedValueOnce({ ...a, okf: staleConcept }).mockReturnValueOnce(next.promise);
  const view = render(MemoryReader, reader);
  await screen.findByText("Stale");
  expect(screen.getByText("Recorded human review · applicability unknown")).toBeTruthy();
  expect(screen.getByText("Curated check failed")).toBeTruthy();
  expect(screen.getByText("Draft")).toBeTruthy();
  expect(screen.getByText("Support unchecked")).toBeTruthy();
  await view.rerender({ ...reader, selection: exact(b.receipt) });
  expect(screen.queryByText("Stale")).toBeNull();
  await act(async () => next.resolve(b));
  await screen.findByText("Restore B");
  expect(screen.queryByText("Stale")).toBeNull();
  expect(screen.queryByText("Support unchecked")).toBeNull();
});

it("keeps OKF labels with each reauthorized side of a comparison", async () => {
  const { reader, a, b, client } = fixture();
  client.read
    .mockResolvedValueOnce({ ...a, okf: staleConcept })
    .mockResolvedValueOnce(a)
    .mockResolvedValueOnce({
      ...b,
      okf: {
        ...staleConcept,
        profile_state: "pass",
        status: "deprecated",
        expiry: "malformed",
        recorded_tier: "machine-confirmed",
        findings: ["base.invalid_expiry", "<img src=x>"],
      },
    });
  render(MemoryReader, reader);
  await screen.findByText("Stale");
  await click("Compare with current");
  const changes = within(await screen.findByRole("region", { name: "Differences" }));
  const before = within(changes.getByRole("group", { name: "Exact version" }));
  const after = within(changes.getByRole("group", { name: "Current · observed" }));
  expect(screen.queryByText("Stale")).toBeNull();
  expect(before.queryByRole("group", { name: "OKF advisories" })).toBeNull();
  expect(after.getByText("Curated")).toBeTruthy();
  expect(after.getByText("Deprecated")).toBeTruthy();
  expect(after.getByText("Malformed expiry")).toBeTruthy();
  expect(after.getByText("Recorded machine confirmation · applicability unknown")).toBeTruthy();
  expect(after.queryByText("Fresh")).toBeNull();
  expect(after.getByText(/<img src=x>/)).toBeTruthy();
  expect(document.querySelector("img")).toBeNull();

  const pending = pendingRead();
  client.read.mockReturnValueOnce(pending.promise).mockResolvedValueOnce(b);
  await click("Compare with current");
  expect(screen.queryByText("Stale")).toBeNull();
  expect(screen.queryByText("Deprecated")).toBeNull();
  await act(async () => pending.resolve(a));
  await screen.findByRole("region", { name: "Differences" });
  expect(screen.queryByText("Support unchecked")).toBeNull();
});

it("uses the section's own assessment and distinguishes base concepts from plain notes", async () => {
  const { reader, b, client } = fixture();
  client.read
    .mockResolvedValueOnce({
      ...b,
      okf: staleConcept,
      outline: [{ label: "Restore", start: 0, end: b.receipt.size }],
    })
    .mockResolvedValueOnce({
      ...b,
      okf: {
        kind: "concept",
        profile_state: "ordinary",
        status: "unknown",
        expiry: "missing",
        recorded_tier: "unverified",
        review_applicability: "unknown",
        findings: [],
      },
    });
  render(MemoryReader, { ...reader, selection: current(b.receipt) });
  await screen.findByText("Stale");
  await click("Restore");
  await screen.findByText("Status unknown");
  expect(screen.getByText("No expiry")).toBeTruthy();
  expect(screen.getByText("Unverified")).toBeTruthy();
  expect(screen.queryByText(/Plain Markdown|Stable|Fresh|Stale|Recorded/)).toBeNull();
  await click("Show whole note");
  await screen.findByText("Stale");
  expect(screen.queryByText("Status unknown")).toBeNull();
});

it("opens Current by lineage once and pins the observed version for History and Exact", async () => {
  const { reader, b } = fixture();
  const read = vi.spyOn(reader.client, "read").mockResolvedValue(b);
  const history = vi.fn();
  render(MemoryReader, { ...reader, selection: current(b.receipt), onhistory: history });
  await screen.findByText("Current · observed");
  expect(document.activeElement).toBe(screen.getByRole("heading", { name: b.receipt.path }));
  expect(read.mock.calls.map((call) => call[0])).toEqual([current(b.receipt)]);
  await click("History");
  expect(history).toHaveBeenCalledWith(b.receipt);
  await click("View exact version");
  expect(reader.navigate).toHaveBeenCalledWith(exact(b.receipt));
});

it("keeps evidence when the same node has a new occupant", async () => {
  const { reader, a } = fixture();
  vi.spyOn(reader.client, "read")
    .mockResolvedValueOnce(a)
    .mockResolvedValue({ ...a, is_current: true, receipt: { ...a.receipt, lineage_id: "two" } });
  render(MemoryReader, reader);
  await click("Show current");
  await screen.findByText("Live note could not be established");
  expect(screen.getByText("Restore A")).toBeTruthy();
  expect(reader.navigate).not.toHaveBeenCalled();
});

it("follows a proven rename only after a successful preflight", async () => {
  const { reader, a, b } = fixture();
  vi.spyOn(reader.client, "read")
    .mockResolvedValueOnce(a)
    .mockResolvedValue({ ...b, receipt: { ...b.receipt, path: "renamed.md" } });
  render(MemoryReader, reader);
  await click("Show current");
  await waitFor(() => expect(reader.navigate).toHaveBeenCalledWith(current(a.receipt)));
});

it.each([
  "vault_id",
  "collection_id",
  "lineage_id",
  "node_id",
  "content_version_id",
  "observed_at",
] as const)("rejects a substituted %s without fallback", async (field) => {
  const { reader, a } = fixture();
  const read = vi.spyOn(reader.client, "read").mockResolvedValue({
    ...a,
    receipt: { ...a.receipt, [field]: field === "node_id" ? 77 : "other" },
  });
  render(MemoryReader, { ...reader, selection: exact(a.receipt) });
  await screen.findByRole("alert");
  expect(screen.queryByText("Restore A")).toBeNull();
  expect(read).toHaveBeenCalledTimes(1);
});

it("does not follow an unavailable exact version or reveal server details", async () => {
  const { reader } = fixture();
  const read = vi
    .spyOn(reader.client, "read")
    .mockRejectedValue(new APIError("private/path", 404, "memory_unavailable"));
  render(MemoryReader, reader);
  await screen.findByRole("alert");
  expect(document.body.textContent).not.toMatch(/private|missing/i);
  expect(read).toHaveBeenCalledTimes(1);
  expect(reader.navigate).not.toHaveBeenCalled();
});

it.each([
  [503, "memory_pending", /observation unavailable/i],
  [409, "memory_stale", /stale/i],
  [422, "memory_limit", /limit/i],
  [500, "memory_integrity", /integrity/i],
  [410, "memory_missing", /missing/i],
] as const)("reports %s safely", async (status, code, message) => {
  const { reader, b } = fixture();
  vi.spyOn(reader.client, "read").mockRejectedValue(new APIError("private", status, code));
  render(MemoryReader, { ...reader, selection: current(b.receipt) });
  expect((await screen.findByRole("alert")).textContent).toMatch(message);
  expect(document.body.textContent).not.toContain("private");
});

it("retries an unreachable origin and distinguishes pending indexing from missing evidence", async () => {
  const { reader, b } = fixture();
  vi.spyOn(reader.client, "read")
    .mockRejectedValueOnce(new NetworkError("offline"))
    .mockResolvedValue({ ...b, indexing: { lexical: "pending" } });
  render(MemoryReader, { ...reader, selection: current(b.receipt) });
  await screen.findByText(/unreachable/i);
  await click("Retry");
  await screen.findByText(/indexing/i);
  expect(screen.getByText("Restore B")).toBeTruthy();
});

it("preserves the requested UUID across A → B → A and ignores late answers", async () => {
  const { reader, a, b } = fixture();
  const old = pendingRead();
  const read = vi
    .spyOn(reader.client, "read")
    .mockReturnValueOnce(old.promise)
    .mockResolvedValueOnce({ ...b, is_current: false })
    .mockResolvedValue(a);
  const view = render(MemoryReader, reader);
  await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
  await view.rerender({ ...reader, selection: exact(b.receipt) });
  await screen.findByText("Restore B");
  await view.rerender({ ...reader, selection: exact(a.receipt) });
  await screen.findByText("Restore A");
  await act(async () => old.resolve({ ...a, okf: staleConcept, text: "discarded" }));
  expect(screen.queryByText("Stale")).toBeNull();
  expect(read.mock.calls[0]![1].aborted).toBe(true);
  expect(screen.queryByText("discarded")).toBeNull();
  expect(read.mock.calls.map((call) => call[0])).toEqual([
    reader.selection,
    exact(b.receipt),
    exact(a.receipt),
  ]);
});

it("renders escaped original bytes, selects duplicate headings by byte offset and compares whole files", async () => {
  const { reader, a, b } = fixture();
  const note = {
    ...a,
    text: "😀\n# A\n# A\n<script>bad()</script>",
    outline: [
      { label: "A", start: 5, end: 9 },
      { label: "A", start: 9, end: 36 },
    ],
  };
  const read = vi
    .spyOn(reader.client, "read")
    .mockResolvedValueOnce(note)
    .mockResolvedValueOnce({ ...note, text: "second section", outline: [] })
    .mockResolvedValueOnce(note)
    .mockResolvedValue(b);
  render(MemoryReader, reader);
  expect((await screen.findByText(/bad\(\)/)).textContent).toBe(note.text);
  expect(document.body.querySelector("script")).toBeNull();
  await fireEvent.click(screen.getByRole("button", { name: /A.*2/ }));
  await screen.findByText("second section");
  expect(read.mock.calls[1]![0]).toEqual(exact(a.receipt));
  expect(read.mock.calls[1]![2]).toBe(9);
  await click("Compare with current");
  await screen.findByRole("region", { name: "Differences" });
  expect(read.mock.calls.slice(2).map(([target, , start]) => [target, start])).toEqual([
    [exact(a.receipt), undefined],
    [current(a.receipt), undefined],
  ]);
});

it("copies only the mounted exact link and receipt without making a hold", async () => {
  const { reader, a } = fixture();
  const meta = document.createElement("meta");
  meta.name = "docbank-base-path";
  meta.content = "/tools/archive";
  document.head.append(meta);
  history.replaceState(null, "", "/tools/archive/memory?secret=token#session=key");
  const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const hold = vi.spyOn(reader.client, "hold");
  const release = vi.spyOn(reader.client, "release");
  const pinned = { ...a.receipt, observed_at: "2026-01-01T12:00:00.123456789Z" };
  vi.spyOn(reader.client, "read").mockResolvedValue({ ...a, receipt: pinned });
  render(MemoryReader, { ...reader, selection: exact(pinned) });
  await click("Copy reference");
  const [url, receipt] = writeText.mock.calls[0]![0].split("\n");
  expect(url).toBe(location.origin + "/tools/archive" + memoryPath(exact(pinned)));
  expect(JSON.parse(receipt!)).toEqual(pinned);
  expect(hold).not.toHaveBeenCalled();
  expect(release).not.toHaveBeenCalled();
});

it("offers selectable evidence when clipboard access fails", async () => {
  const { reader, a } = fixture();
  vi.stubGlobal("navigator", {
    clipboard: { writeText: vi.fn().mockRejectedValue(new Error("denied")) },
  });
  render(MemoryReader, reader);
  await click("Copy reference");
  const field = (await screen.findByRole("textbox", {
    name: "Exact reference",
  })) as HTMLTextAreaElement;
  expect(field.value).toContain(a.receipt.content_version_id);
  expect(field.readOnly).toBe(true);
});

it.each([403, 404])(
  "clears both snapshots, actions and holds after %s on a repeat comparison",
  async (status) => {
    const { reader, a, b, held } = fixture();
    vi.spyOn(reader.client, "holds").mockResolvedValue({ matches: [held], otherProtection: false });
    vi.spyOn(reader.client, "read")
      .mockResolvedValueOnce(a)
      .mockResolvedValueOnce(a)
      .mockResolvedValueOnce(b)
      .mockResolvedValueOnce(a)
      .mockRejectedValue(new APIError("denied", status, "memory_unavailable"));
    render(MemoryReader, reader);
    await screen.findByText(held.reason);
    await click("Compare with current");
    const changes = within(await screen.findByRole("region", { name: "Differences" }));
    expect(changes.getByText("Restore B")).toBeTruthy();
    await click("Compare with current");
    await screen.findByText("Comparison unavailable");
    expect(screen.queryByText("Restore A")).toBeNull();
    expect(screen.queryByRole("region", { name: "Differences" })).toBeNull();
    expect(screen.queryByText(held.reason)).toBeNull();
    expect(screen.queryByRole("button", { name: "Copy reference" })).toBeNull();
  },
);

it("keeps separately authorized evidence on confirmed absence", async () => {
  const { reader, a } = fixture();
  vi.spyOn(reader.client, "read")
    .mockResolvedValueOnce(a)
    .mockResolvedValueOnce(a)
    .mockRejectedValue(new APIError("absent", 410, "memory_missing"));
  render(MemoryReader, reader);
  await click("Compare with current");
  await screen.findByText(/missing/i);
  expect(screen.getByText("Restore A")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Differences" })).toBeNull();
});

it("cancels a comparison before requesting current on a different target", async () => {
  const { reader, a, b } = fixture();
  const pending = pendingRead();
  const read = vi
    .spyOn(reader.client, "read")
    .mockResolvedValueOnce(a)
    .mockReturnValueOnce(pending.promise)
    .mockResolvedValue({ ...b, is_current: false });
  const view = render(MemoryReader, reader);
  await click("Compare with current");
  await view.rerender({ ...reader, selection: exact(b.receipt) });
  await screen.findByText("Restore B");
  await act(async () => pending.resolve(a));
  expect(read.mock.calls[1]![1].aborted).toBe(true);
  expect(read).toHaveBeenCalledTimes(3);
  expect(screen.queryByRole("region", { name: "Differences" })).toBeNull();
});

it("never copies extra transport fields returned alongside a receipt", async () => {
  const { reader, a, client } = fixture();
  const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const receipt = { ...a.receipt, transport_token: "private" };
  client.read.mockResolvedValue({ ...a, receipt });
  render(MemoryReader, reader);
  await click("Copy reference");
  expect(writeText.mock.calls[0]![0]).not.toContain("private");
});

it("refuses a same-path replacement in a comparison and retains only authorized evidence", async () => {
  const { reader, a, b, client } = fixture();
  client.read
    .mockResolvedValueOnce(a)
    .mockResolvedValueOnce(a)
    .mockResolvedValue({ ...b, receipt: { ...b.receipt, lineage_id: "other" } });
  render(MemoryReader, reader);
  await click("Compare with current");
  await screen.findByText("Live note could not be established");
  expect(screen.getByText("Restore A")).toBeTruthy();
  expect(screen.queryByText("Restore B")).toBeNull();
  expect(screen.queryByRole("region", { name: "Differences" })).toBeNull();
});

it("reauthorizes evidence on confirmed absence and removes it when denied", async () => {
  const { reader, a, client } = fixture();
  client.read
    .mockResolvedValueOnce(a)
    .mockRejectedValueOnce(new APIError("absent", 410, "memory_missing"))
    .mockRejectedValueOnce(new APIError("denied", 404, "memory_unavailable"));
  render(MemoryReader, reader);
  await click("Show current");
  await screen.findByRole("alert");
  expect(client.read.mock.calls.map((call) => call[0])).toEqual([
    reader.selection,
    current(a.receipt),
    exact(a.receipt),
  ]);
  expect(screen.queryByText("Restore A")).toBeNull();
  expect(document.body.textContent).not.toMatch(/missing/i);
});

it("forwards only session failures, and never asks for current on failed reauthorization", async () => {
  const { reader, a, client, onauthfailure } = fixture();
  const denial = new APIError("denied", 401, "expired");
  client.read.mockResolvedValueOnce(a).mockRejectedValue(denial);
  render(MemoryReader, reader);
  await click("Compare with current");
  await screen.findByText("Comparison unavailable");
  expect(client.read).toHaveBeenCalledTimes(2);
  expect(onauthfailure).toHaveBeenCalledWith(denial);
});
