import { afterEach, expect, it, vi } from "vite-plus/test";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { APIError } from "./api-transport.js";
import { fixture, staleConcept } from "./memory-test-fixtures.js";
import { current, exact, type Page } from "./memoryClient.js";
import MemoryWorkspace from "./MemoryWorkspace.svelte";

function pendingPage() {
  let resolve!: (page: Page) => void;
  const promise = new Promise<Page>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

const button = (name: string) => screen.getByRole("button", { name });
const click = async (name: string) => fireEvent.click(await screen.findByRole("button", { name }));
afterEach(() => {
  cleanup();
  history.replaceState(null, "", "/");
  vi.restoreAllMocks();
});

it("shows OKF advisories for list and search results and drops them on a scope switch", async () => {
  const { props, client, opsPage, lab, a } = fixture();
  const row = { ...a.receipt, readiness: "pending", okf: staleConcept };
  const search = pendingPage();
  client.page
    .mockResolvedValueOnce({ ...opsPage, rows: [row] })
    .mockReturnValueOnce(search.promise);
  const view = render(MemoryWorkspace, props);
  await screen.findByText("Stale");
  expect(screen.getByText("Curated check failed")).toBeTruthy();
  expect(screen.getByText("Draft")).toBeTruthy();
  expect(screen.getByText("Recorded human review · applicability unknown")).toBeTruthy();
  expect(screen.getByText("Support unchecked")).toBeTruthy();
  expect(screen.getByText("pending")).toBeTruthy();
  await fireEvent.input(screen.getByLabelText("Search notes"), { target: { value: "restore" } });
  await click("Search");
  expect(screen.queryByText("Stale")).toBeNull();
  await act(async () => search.resolve({ ...opsPage, rows: [{ ...row, snippet: "Restore A" }] }));
  await screen.findByText("Stale");
  expect(screen.getByText("Restore A")).toBeTruthy();
  await view.rerender({ ...props, selection: { kind: "list", ...lab } });
  await screen.findByText("sample.md");
  expect(screen.queryByText("Stale")).toBeNull();
  expect(screen.queryByText("Support unchecked")).toBeNull();
  expect(client.read).not.toHaveBeenCalled();
});

it("keeps plain, reserved and unavailable rows readable without concept claims", async () => {
  const { props, client, opsPage, b } = fixture();
  const row = opsPage.rows[0]!;
  client.page.mockResolvedValue({
    ...opsPage,
    total: 3,
    rows: [
      { ...row, okf: { kind: "untyped", profile_state: "ordinary", findings: [] } },
      {
        ...row,
        lineage_id: "two",
        path: "index.md",
        okf: { kind: "index", profile_state: "exempt", findings: [] },
      },
      {
        ...row,
        lineage_id: "three",
        path: "large.md",
        okf: { kind: "unavailable", profile_state: "unknown", findings: ["coverage.budget"] },
      },
    ],
  });
  render(MemoryWorkspace, props);
  await screen.findByText("Plain Markdown");
  expect(screen.getByText("OKF index")).toBeTruthy();
  expect(screen.getByText("OKF unavailable")).toBeTruthy();
  expect(screen.getByText("3 results")).toBeTruthy();
  expect(screen.queryByText(/Stable|Fresh|Recorded|Curated/)).toBeNull();
  await click(b.receipt.path);
  expect(props.navigate).toHaveBeenCalledWith(current(b.receipt));
});

it("drops the previous scope even when abort is ignored", async () => {
  const { props, lab, opsPage, labPage } = fixture();
  const old = pendingPage();
  const page = vi
    .spyOn(props.client, "page")
    .mockReturnValueOnce(old.promise)
    .mockResolvedValue(labPage);
  const view = render(MemoryWorkspace, props);
  await waitFor(() => expect(page).toHaveBeenCalledTimes(1));
  await view.rerender({ ...props, selection: { kind: "list", ...lab } });
  await screen.findByText("sample.md");
  expect(page.mock.calls[0]![3].aborted).toBe(true);
  await act(async () => {
    old.resolve({
      ...opsPage,
      rows: [{ ...opsPage.rows[0]!, okf: staleConcept }],
      total: 77,
      next: "secret",
    });
  });
  expect(screen.queryByText("Stale")).toBeNull();
  expect(screen.queryByText("restore.md")).toBeNull();
  expect(screen.getByText("1 result")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
});

it("renders scoped freshness, escaped snippets and opens only the current lineage", async () => {
  const { props, opsPage, lab, navigate } = fixture();
  const row = opsPage.rows[0]!;
  vi.spyOn(props.client, "page").mockResolvedValue({
    ...opsPage,
    rows: [{ ...row, snippet: "<em>restore</em>" }],
  });
  render(MemoryWorkspace, props);
  await screen.findByText("<em>restore</em>");
  expect(screen.getByText(opsPage.capture_mode)).toBeTruthy();
  expect(document.querySelector(`time[datetime="${opsPage.complete_as_of}"]`)).toBeTruthy();
  expect(screen.getByText(row.readiness)).toBeTruthy();
  await click("restore.md");
  expect(navigate).toHaveBeenCalledWith(current(row));
  await fireEvent.change(screen.getByLabelText("Collection"), { target: { value: lab.c } });
  expect(navigate).toHaveBeenCalledWith({ kind: "list", ...lab });
});

it("aborts the previous search, clears rows and resets paging on a changed query", async () => {
  const { props, opsPage, ops } = fixture();
  const old = pendingPage();
  const page = vi
    .spyOn(props.client, "page")
    .mockResolvedValueOnce({ ...opsPage, next: "more" })
    .mockReturnValueOnce(old.promise)
    .mockResolvedValue({ ...opsPage, rows: [], total: 0 });
  render(MemoryWorkspace, props);
  await click("Load more");
  await fireEvent.input(screen.getByLabelText("Search notes"), { target: { value: "  drill  " } });
  await click("Search");
  await screen.findByText("No matching notes");
  expect(page.mock.calls[1]!.slice(0, 3)).toEqual([ops, "", "more"]);
  expect(page.mock.calls[1]![3].aborted).toBe(true);
  expect(page.mock.calls[2]!.slice(0, 3)).toEqual([ops, "drill", undefined]);
  await act(async () => old.resolve(opsPage));
  expect(screen.queryByText("restore.md")).toBeNull();
});

it("refuses unknown collections and never guesses the first scope", async () => {
  const { props, ops } = fixture();
  const page = vi.spyOn(props.client, "page");
  render(MemoryWorkspace, { ...props, selection: { kind: "list", ...ops, v: "elsewhere" } });
  await screen.findByText("Collection unavailable");
  expect(page).not.toHaveBeenCalled();
});

it("distinguishes no collections from an empty authorized collection", async () => {
  const { props, opsPage, ops } = fixture();
  vi.spyOn(props.client, "collections").mockResolvedValueOnce([]).mockResolvedValue([ops]);
  vi.spyOn(props.client, "page").mockResolvedValue({ ...opsPage, rows: [], total: 0 });
  const view = render(MemoryWorkspace, { ...props, selection: { kind: "home" } });
  await screen.findByText("No collections available");
  await view.rerender(props);
  await screen.findByText("No notes in this collection");
});

it("discards an expired page and retries from the beginning", async () => {
  const { props, opsPage } = fixture();
  const page = vi
    .spyOn(props.client, "page")
    .mockResolvedValueOnce({ ...opsPage, next: "cursor" })
    .mockRejectedValueOnce(new APIError("secret", 409, "stale"))
    .mockResolvedValue(opsPage);
  render(MemoryWorkspace, props);
  await click("Load more");
  await screen.findByRole("alert");
  expect(screen.queryByText("restore.md")).toBeNull();
  expect(screen.queryByText(/secret/)).toBeNull();
  await click("Retry");
  await screen.findByText("restore.md");
  expect(page.mock.calls[2]![2]).toBeUndefined();
});

it.each([401, 403, 503])("forwards only authentication failures (%i)", async (status) => {
  const { props, onauthfailure } = fixture();
  const cause = new APIError("private text", status, "unavailable");
  vi.spyOn(props.client, "page").mockRejectedValue(cause);
  render(MemoryWorkspace, props);
  if (status === 401) await waitFor(() => expect(onauthfailure).toHaveBeenCalledWith(cause));
  else {
    const alert = await screen.findByRole("alert");
    if (status === 503) expect(alert.textContent).toContain("Source status unknown");
    expect(onauthfailure).not.toHaveBeenCalled();
  }
  expect(screen.queryByText(/private text/)).toBeNull();
});

it("recovers an uncited removed note by former path, separately from live results", async () => {
  const { props, client, ops, opsPage, a, b, navigate } = fixture();
  client.page.mockResolvedValue({ ...opsPage, rows: [], total: 0 });
  const checkpoint = "2026-12-08T12:00:01.000000001Z";
  client.history
    .mockResolvedValueOnce({
      rows: [{ observation: a.receipt, checkpoints: [checkpoint] }],
      next: "older",
    })
    .mockResolvedValueOnce({ rows: [{ observation: b.receipt, checkpoints: [] }] });
  render(MemoryWorkspace, props);
  await screen.findByText("No notes in this collection");
  await click("History");
  await fireEvent.input(screen.getByLabelText("Former path"), { target: { value: "restore.md" } });
  await click("Search history");
  await screen.findByText(a.receipt.sha256);
  expect(client.history.mock.calls[0]!.slice(0, 3)).toEqual([
    ops,
    { path: "restore.md" },
    undefined,
  ]);
  expect(screen.queryByText("No notes in this collection")).toBeNull();
  await click("Load more");
  await screen.findByText(b.receipt.sha256);
  expect(client.history.mock.calls[1]![2]).toBe("older");
  expect(screen.getAllByText(/Lineage/)).toHaveLength(1);
  await click("Open checkpoint " + checkpoint);
  expect(navigate).toHaveBeenCalledWith({ ...exact(a.receipt), at: checkpoint });
  await click("Open observation " + a.receipt.observed_at);
  expect(navigate).toHaveBeenLastCalledWith(exact(a.receipt));
});

it("reads exact evidence without discovery and requests history only after a deliberate action", async () => {
  const { reader, a, b, client, ops, navigate } = fixture();
  const candidate = { ...b.receipt, lineage_id: "other" };
  client.history.mockResolvedValue({
    rows: [{ observation: a.receipt, checkpoints: [], same_path_unproven: candidate }],
  });
  render(MemoryWorkspace, reader);
  await screen.findByText("Restore A");
  expect(client.collections).not.toHaveBeenCalled();
  expect(client.page).not.toHaveBeenCalled();
  expect(client.history).not.toHaveBeenCalled();
  await click("History");
  await screen.findByText(a.receipt.sha256);
  expect(client.history.mock.calls[0]!.slice(0, 3)).toEqual([
    ops,
    { lineage_id: "one" },
    undefined,
  ]);
  expect(navigate).not.toHaveBeenCalled();
  await click("Open same path · identity unverified");
  expect(navigate).toHaveBeenCalledWith(current(candidate));
});

it.each([403, 404, 410])(
  "removes old history and candidate on revocation or absence (%i)",
  async (status) => {
    const { reader, a, b, client } = fixture();
    client.history
      .mockResolvedValueOnce({
        rows: [
          {
            observation: a.receipt,
            checkpoints: [],
            same_path_unproven: { ...b.receipt, lineage_id: "other" },
          },
        ],
        next: "older",
      })
      .mockRejectedValue(new APIError("denied", status, "memory_unavailable"));
    render(MemoryWorkspace, reader);
    await click("History");
    await screen.findByText("Open same path · identity unverified");
    await click("Load more");
    await screen.findByRole("alert");
    expect(screen.queryByText("Open same path · identity unverified")).toBeNull();
    expect(screen.queryByText(a.receipt.sha256)).toBeNull();
    expect(screen.queryByText("Restore A")).toBeNull();
  },
);

it("never offers a different path as a successor", async () => {
  const { reader, a, b, client, navigate } = fixture();
  client.history.mockResolvedValueOnce({
    rows: [
      {
        observation: a.receipt,
        checkpoints: [],
        same_path_unproven: { ...b.receipt, path: "other.md", lineage_id: "two" },
      },
    ],
  });
  render(MemoryWorkspace, reader);
  await click("History");
  await screen.findByText(a.receipt.sha256);
  expect(screen.queryByText("Open same path · identity unverified")).toBeNull();
  expect(navigate).not.toHaveBeenCalled();
});

it("resolves an exact node and version and never substitutes a live note on failure", async () => {
  const { props, a, ops, client, navigate } = fixture();
  client.identify.mockRejectedValueOnce(new APIError("secret", 404, "memory_unavailable"));
  render(MemoryWorkspace, props);
  await click("Open exact version");
  await fireEvent.input(screen.getByLabelText("Node ID"), { target: { value: "42" } });
  await fireEvent.input(screen.getByLabelText("Version UUID"), {
    target: { value: a.receipt.content_version_id },
  });
  await click("Open version");
  await screen.findByRole("alert");
  expect(navigate).not.toHaveBeenCalled();
  expect(client.read).not.toHaveBeenCalled();
  await click("Retry");
  await waitFor(() => expect(navigate).toHaveBeenCalledWith(exact(a.receipt)));
  expect(client.identify.mock.calls[0]!.slice(0, 3)).toEqual([
    ops,
    42,
    a.receipt.content_version_id,
  ]);
});

it("returns keyboard focus to the originating result after a fresh list request", async () => {
  const { props, b, client } = fixture();
  const view = render(MemoryWorkspace, props);
  await click("restore.md");
  await view.rerender({ ...props, selection: current(b.receipt) });
  await screen.findByText("Restore B");
  await view.rerender(props);
  await waitFor(() => expect(document.activeElement).toBe(button("restore.md")));
  expect(client.page).toHaveBeenCalledTimes(2);
});

it("keeps a pruned history empty instead of showing a live replacement", async () => {
  const { props, client, navigate } = fixture();
  render(MemoryWorkspace, props);
  await click("History");
  await fireEvent.input(screen.getByLabelText("Former path"), { target: { value: "removed.md" } });
  await click("Search history");
  await screen.findByText("No retained observations");
  expect(screen.queryByText("restore.md")).toBeNull();
  expect(client.read).not.toHaveBeenCalled();
  expect(navigate).not.toHaveBeenCalled();
});

it("keeps distinct paths for the same version and lineage and opens the selected time", async () => {
  const { reader, client, a, b, navigate } = fixture();
  const renamed = { ...a.receipt, path: "renamed.md", observed_at: b.receipt.observed_at };
  client.history.mockResolvedValue({
    rows: [
      { observation: a.receipt, checkpoints: [] },
      { observation: renamed, checkpoints: [] },
    ],
  });
  render(MemoryWorkspace, reader);
  await click("History");
  await screen.findByText("renamed.md");
  expect(screen.getByText("restore.md")).toBeTruthy();
  expect(screen.getAllByText(a.receipt.content_version_id)).toHaveLength(2);
  await click("Open observation " + renamed.observed_at);
  expect(navigate).toHaveBeenCalledWith(exact(renamed));
});

it("rejects ambiguous exact identifiers before reading and a mismatched reply before navigation", async () => {
  const { props, client, a, navigate } = fixture();
  render(MemoryWorkspace, props);
  await click("Open exact version");
  await fireEvent.input(screen.getByLabelText("Node ID"), { target: { value: "042" } });
  await fireEvent.input(screen.getByLabelText("Version UUID"), {
    target: { value: a.receipt.content_version_id },
  });
  await click("Open version");
  await screen.findByRole("alert");
  expect(client.identify).not.toHaveBeenCalled();
  client.identify.mockResolvedValue({ ...exact(a.receipt), c: "other" });
  await fireEvent.input(screen.getByLabelText("Node ID"), { target: { value: "42" } });
  await click("Open version");
  await screen.findByText(/Version unavailable/);
  expect(navigate).not.toHaveBeenCalled();
});

it("moves focus to the exact form and back to its trigger", async () => {
  const { props } = fixture();
  render(MemoryWorkspace, props);
  await click("Open exact version");
  expect(document.activeElement).toBe(screen.getByLabelText("Node ID"));
  await click("Back to results");
  expect(document.activeElement).toBe(button("Open exact version"));
});
