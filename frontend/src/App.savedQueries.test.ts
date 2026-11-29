import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import App from "./App.svelte";
import { root } from "./version-test-fixtures.js";

afterEach(() => {
  cleanup();
  localStorage.clear();
  history.replaceState(null, "", "/");
  Reflect.deleteProperty(Element.prototype, "scrollIntoView");
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("restores a full query beside sign-in without running it as empty-text folder browsing", async () => {
  const query = {
    v: 1,
    text: "",
    syntax: "advanced",
    mode: "hybrid",
    filters: { extensions: ["pdf"], no_tags: true },
    sort: { field: "size", direction: "desc" },
  };
  history.replaceState(
    null,
    "",
    `/#web_session=secret&web_upload_secret=proof&query=${encodeURIComponent(JSON.stringify(query))}`,
  );
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  Object.defineProperty(Element.prototype, "scrollIntoView", {
    configurable: true,
    value: vi.fn(),
  });
  const tag = {
    id: "11111111-1111-4111-8111-111111111111",
    name: "review",
    revision: 1,
    assignment_count: 0,
  };
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    const value = url.includes("/path?")
      ? root
      : url.includes("/children?")
        ? { directory: root, items: [], total: 0, limit: 1000, offset: 0 }
        : url === "/api/v1/tags?limit=1000&offset=0"
          ? { items: [tag], total: 1, limit: 1000, offset: 0 }
          : url.includes("/nodes?")
            ? { items: [], total: 0, limit: 1000, offset: 0, omitted_trashed: 0 }
            : { items: [], total: 0, limit: url.includes("saved-queries") ? 100 : 1000, offset: 0 };
    return new Response(JSON.stringify(value));
  });
  render(App);
  await screen.findByRole("dialog", { name: "Filters and sort" });
  expect(JSON.parse(new URLSearchParams(location.hash.slice(1)).get("query")!)).toEqual(query);
  expect(
    fetch.mock.calls.some(
      ([url]) =>
        String(url) === "/api/v1/search" ||
        String(url).startsWith("/api/v1/search?") ||
        String(url) === "/api/v1/workspace/queries",
    ),
  ).toBe(false);
  await fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
  await fireEvent.click(screen.getByRole("button", { name: "Searches" }));
  await screen.findByRole("main", { name: "Searches" });
  await screen.findByText(/No searches/);
  await fireEvent.click(screen.getByRole("button", { name: "All files" }));
  expect(JSON.parse(new URLSearchParams(location.hash.slice(1)).get("query")!)).toEqual(query);
  expect(
    fetch.mock.calls.some(
      ([url]) =>
        String(url) === "/api/v1/search" ||
        String(url).startsWith("/api/v1/search?") ||
        String(url) === "/api/v1/workspace/queries",
    ),
  ).toBe(false);

  await fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
  await fireEvent.click(screen.getByRole("button", { name: "Save…" }));
  await fireEvent.click(screen.getByText("Edit as JSON"));
  expect(
    JSON.parse((screen.getByLabelText("Complete query JSON") as HTMLTextAreaElement).value),
  ).toEqual(query);
  const kept = { ...query, text: "new draft" };
  await fireEvent.input(screen.getByLabelText("Complete query JSON"), {
    target: { value: JSON.stringify(kept) },
  });
  await fireEvent.click(screen.getByRole("button", { name: "Keep query draft" }));
  await fireEvent.click(screen.getByRole("button", { name: "Close" }));
  expect(
    (screen.getByRole("searchbox", { name: "Search documents" }) as HTMLInputElement).value,
  ).toBe(kept.text);
  await fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
  await fireEvent.click(screen.getByRole("button", { name: "Save…" }));
  await fireEvent.click(screen.getByText("Edit as JSON"));
  expect(
    JSON.parse((screen.getByLabelText("Complete query JSON") as HTMLTextAreaElement).value),
  ).toEqual(kept);
  await fireEvent.input(screen.getByLabelText("Complete query JSON"), {
    target: { value: JSON.stringify({ ...kept, text: "x".repeat(8193) }) },
  });
  await fireEvent.click(screen.getByRole("button", { name: "Keep query draft" }));
  expect((await screen.findByRole("alert")).textContent).toContain("8192");
  expect(
    fetch.mock.calls.some(
      ([url]) =>
        String(url) === "/api/v1/search" ||
        String(url).startsWith("/api/v1/search?") ||
        String(url) === "/api/v1/workspace/queries",
    ),
  ).toBe(false);
  await fireEvent.click(screen.getByRole("button", { name: "New highlight list" }));
  expect(screen.getByLabelText("Term 1")).toBeTruthy();
  await fireEvent.click(screen.getByRole("button", { name: "Close" }));
  await fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
  await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  await fireEvent.click(
    screen.getByRole("combobox", { name: "Browse or filter by tag: All tags" }),
  );
  await fireEvent.click(screen.getByRole("option", { name: "review (0)" }));
  await screen.findByText("Documents tagged");
  await fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
  await fireEvent.click(screen.getByRole("button", { name: "Save…" }));
  await fireEvent.click(screen.getByText("Edit as JSON"));
  expect(
    JSON.parse((screen.getByLabelText("Complete query JSON") as HTMLTextAreaElement).value).sort,
  ).toEqual({ field: "name", direction: "asc" });
  expect(
    fetch.mock.calls.some(
      ([url]) =>
        String(url) === "/api/v1/search" ||
        String(url).startsWith("/api/v1/search?") ||
        String(url) === "/api/v1/workspace/queries",
    ),
  ).toBe(false);
  await fireEvent.click(screen.getByRole("button", { name: "Close" }));
  await fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
  await fireEvent.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() =>
    expect(
      fetch.mock.calls.filter(
        ([url, init]) => String(url) === "/api/v1/workspace/queries" && init?.method === "POST",
      ),
    ).toHaveLength(1),
  );
});

it("shows malformed query fragments on the sign-in screen", async () => {
  history.replaceState(null, "", "/#query=%7Bbad");
  render(App);
  expect((await screen.findByRole("alert")).textContent).toContain("Query URL");
});

const vault = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const pinsKey = `docbank:saved-search-pins:v1:${vault}`;
// The daemon's audit status shape: every required field, audit disabled.
const auditStatus = () =>
  Response.json({
    enabled: false,
    scopes: [],
    allocation_entry_count: 0,
    operation_sequence_high_water: 0,
    vault_id: vault,
  });
const vaultIdentity = () => Response.json({ vault_id: vault });
const problem = (detail: string) =>
  Response.json(
    { title: "Internal Server Error", status: 500, detail, code: "internal" },
    { status: 500, headers: { "Content-Type": "application/problem+json" } },
  );

// Signs in at `path` and answers the shell's reads; `route` handles the rest.
function signIn(
  route: (url: string, init?: RequestInit) => Promise<Response | undefined> | Response | undefined,
  path = "/",
) {
  history.replaceState(null, "", `${path}#web_session=secret&web_upload_secret=proof`);
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  return vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = String(input);
    const routed = await route(url, init);
    if (routed) return routed;
    if (url.includes("/path?")) return Response.json(root);
    if (url.includes("/children?"))
      return Response.json({ directory: root, items: [], total: 0, limit: 1000, offset: 0 });
    return Response.json({
      items: [],
      total: 0,
      limit: url.includes("saved-queries") ? 100 : 1000,
      offset: 0,
    });
  });
}

it("opens a pinned search using its current full definition", async () => {
  const { createHash } = await import("node:crypto");
  const { snapshotEnvelope } = await import("./snapshot-test-fixtures.js");
  const id = "11111111-1111-4111-8111-111111111111";
  const definition = (text: string, name: string, revision: number) => {
    const canonical = `{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"${text}","v":1}`;
    return {
      id,
      name,
      description: "",
      kind: "query",
      payload: JSON.parse(canonical),
      revision,
      fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:00Z",
    };
  };
  const original = definition("alpha OR beta", "Review PDFs", 1);
  // Revision 2 runs a different query, so the run must come from a fresh read.
  const edited = definition("gamma", "Renamed PDFs", 2);
  localStorage.setItem(pinsKey, JSON.stringify({ version: 1, ids: [id] }));
  Object.defineProperty(Element.prototype, "scrollIntoView", {
    configurable: true,
    value: vi.fn(),
  });
  let gets = 0;
  let finish!: (response: Response) => void;
  const fetch = signIn(async (url, init) => {
    if (url === "/api/v1/audit/status") return auditStatus();
    if (url === `/api/v1/saved-queries/${id}`) {
      gets++;
      if (gets === 3)
        return new Promise<Response>((resolve) => {
          finish = resolve;
        });
      const latest = gets === 1 ? original : edited;
      return new Response(JSON.stringify(latest), { headers: { ETag: `"${latest.revision}"` } });
    }
    if (url === "/api/v1/workspace/queries")
      return Response.json(await snapshotEnvelope(JSON.parse(String(init?.body)).query, []));
  });
  render(App);
  await fireEvent.click(
    await screen.findByRole("button", { name: "Run saved search Review PDFs" }),
  );
  const runs = () =>
    fetch.mock.calls
      .filter(([url]) => String(url) === "/api/v1/workspace/queries")
      .map(([, init]) => JSON.parse(String(init?.body)).query);
  await waitFor(() => expect(runs()).toEqual([edited.payload]));
  // A newer click supersedes an activation whose read is still pending.
  await fireEvent.click(screen.getByRole("button", { name: "Run saved search Renamed PDFs" }));
  await fireEvent.click(screen.getByRole("button", { name: "Imports" }));
  finish(new Response(JSON.stringify(edited), { headers: { ETag: '"2"' } }));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(runs()).toHaveLength(1);
});

it("retries a transient vault identity failure from the sidebar", async () => {
  let attempts = 0;
  const calls: string[] = [];
  signIn((url) => {
    calls.push(url);
    if (url !== "/api/v1/vault") return;
    return ++attempts === 1 ? problem("Temporary failure") : vaultIdentity();
  });
  render(App);
  const retry = await screen.findByRole("button", { name: "Retry shortcuts" });
  expect(screen.queryByText("Temporary failure")).toBeNull();
  await fireEvent.click(retry);
  await waitFor(() => expect(attempts).toBe(2));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry shortcuts" })).toBeNull());
  expect(calls.filter((url) => url === "/api/v1/vault")).toHaveLength(2);
});

it("reports audit status failures from Photos through the shared error handler", async () => {
  const fetch = signIn(
    (url) => (url === "/api/v1/audit/status" ? problem("Photos audit unavailable") : undefined),
    "/photos",
  );
  render(App);
  await waitFor(() =>
    expect(fetch.mock.calls.some(([url]) => String(url) === "/api/v1/audit/status")).toBe(true),
  );
  await fireEvent.click(screen.getByRole("button", { name: "Documents" }));
  expect(await screen.findByText("Photos audit unavailable")).toBeTruthy();
});

it("offers retry for a present incompatible shortcut preference", async () => {
  localStorage.setItem(pinsKey, '{"version":2,"ids":[]}');
  signIn((url) => (url === "/api/v1/vault" ? vaultIdentity() : undefined));
  render(App);
  expect(await screen.findByText(/shortcuts are incompatible/i)).toBeTruthy();
  localStorage.removeItem(pinsKey);
  await fireEvent.click(screen.getByRole("button", { name: "Retry shortcuts" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry shortcuts" })).toBeNull());
});
