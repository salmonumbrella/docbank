import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import App from "./App.svelte";
import { root } from "./version-test-fixtures.js";

afterEach(() => {
  cleanup();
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

it("opens a pinned search using its current full definition", async () => {
  const { createHash } = await import("node:crypto");
  const { snapshotEnvelope } = await import("./snapshot-test-fixtures.js");
  const vault = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
  const id = "11111111-1111-4111-8111-111111111111";
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const query = JSON.parse(canonical);
  const record = {
    id,
    name: "Review PDFs",
    description: "",
    kind: "query",
    payload: query,
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  localStorage.setItem(
    `docbank:saved-search-pins:v1:${vault}`,
    JSON.stringify({ version: 1, ids: [id] }),
  );
  history.replaceState(null, "", "/#web_session=secret&web_upload_secret=proof");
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
  let gets = 0;
  let finish!: (response: Response) => void;
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = String(input);
    if (url === "/api/v1/audit/status") return Response.json({ vault_id: vault });
    if (url === `/api/v1/saved-queries/${id}`) {
      gets++;
      if (gets === 3)
        return new Promise<Response>((resolve) => {
          finish = resolve;
        });
      const latest = gets === 1 ? record : { ...record, name: "Renamed PDFs", revision: 2 };
      return new Response(JSON.stringify(latest), { headers: { ETag: `"${latest.revision}"` } });
    }
    if (url === "/api/v1/workspace/queries")
      return Response.json(await snapshotEnvelope(query, []));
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
  render(App);
  await fireEvent.click(
    await screen.findByRole("button", { name: "Run saved search Review PDFs" }),
  );
  await waitFor(() =>
    expect(
      fetch.mock.calls.some(
        ([url, init]) =>
          String(url) === "/api/v1/workspace/queries" &&
          JSON.stringify(JSON.parse(String(init?.body)).query) === JSON.stringify(query),
      ),
    ).toBe(true),
  );
  await fireEvent.click(screen.getByRole("button", { name: "Run saved search Renamed PDFs" }));
  await fireEvent.click(screen.getByRole("button", { name: "Imports" }));
  finish(new Response(JSON.stringify(record), { headers: { ETag: '"1"' } }));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(
    fetch.mock.calls.filter(([url]) => String(url) === "/api/v1/workspace/queries"),
  ).toHaveLength(1);
  localStorage.clear();
});

it("retries vault identity after a transient failure and enables pinning", async () => {
  history.replaceState(null, "", "/#web_session=secret&web_upload_secret=proof");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  let attempts = 0;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url === "/api/v1/audit/status") {
      if (++attempts === 1) return Response.json({ detail: "Temporary failure" }, { status: 500 });
      return Response.json({ vault_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" });
    }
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
  render(App);
  const retry = await screen.findByRole("button", { name: "Retry shortcuts" });
  expect(screen.queryByText("Temporary failure")).toBeNull();
  await fireEvent.click(retry);
  await waitFor(() => expect(attempts).toBe(2));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry shortcuts" })).toBeNull());
});

it("reports audit status failures from Photos through the shared error handler", async () => {
  history.replaceState(null, "", "/photos#web_session=secret&web_upload_secret=proof");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url === "/api/v1/audit/status")
      return Response.json({ detail: "Photos audit unavailable" }, { status: 500 });
    if (url.includes("/path?")) return Response.json(root);
    if (url.includes("/children?"))
      return Response.json({ directory: root, items: [], total: 0, limit: 1000, offset: 0 });
    return Response.json({ items: [], total: 0, limit: 1000, offset: 0 });
  });
  render(App);
  await waitFor(() =>
    expect(fetch.mock.calls.some(([url]) => String(url) === "/api/v1/audit/status")).toBe(true),
  );
  await fireEvent.click(screen.getByRole("button", { name: "Documents" }));
  expect(await screen.findByText("Photos audit unavailable")).toBeTruthy();
});

it("offers retry for a present incompatible shortcut preference", async () => {
  const vault = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
  const key = `docbank:saved-search-pins:v1:${vault}`;
  const raw = '{"version":2,"ids":[]}';
  localStorage.setItem(key, raw);
  history.replaceState(null, "", "/#web_session=secret&web_upload_secret=proof");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url === "/api/v1/audit/status") return Response.json({ vault_id: vault });
    if (url.includes("/path?")) return Response.json(root);
    if (url.includes("/children?"))
      return Response.json({ directory: root, items: [], total: 0, limit: 1000, offset: 0 });
    return Response.json({ items: [], total: 0, limit: 1000, offset: 0 });
  });
  render(App);
  expect(await screen.findByText(/shortcuts are incompatible/i)).toBeTruthy();
  expect(localStorage.getItem(key)).toBe(raw);
  localStorage.removeItem(key);
  await fireEvent.click(screen.getByRole("button", { name: "Retry shortcuts" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry shortcuts" })).toBeNull());
});
