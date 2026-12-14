import { afterEach, expect, it, vi } from "vite-plus/test";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { mutationsInFlight, sessionResponse } from "./api-transport.js";
import { fixture, staleConcept } from "./memory-test-fixtures.js";
import { current, exact, memoryClient } from "./memoryClient.js";
import MemoryWorkspace from "./MemoryWorkspace.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const click = async (name: string) => fireEvent.click(await screen.findByRole("button", { name }));
const input = (label: string, value: string) =>
  fireEvent.input(screen.getByLabelText(label), { target: { value } });
const choose = (value: string, label = "Discover") =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const run = () => click("Run discovery");
const more = { next_cursor: "page-two", truncated: true };
const support = "Support unchecked";
const resource = " R/ ";
const selected = fixture().b.receipt;
const note = { ...selected, path: "guide.md", lineage_id: "other", size: 250 };
const item = { ...note, readiness: "ready", okf: staleConcept };
const query = {
  collection_id: selected.collection_id,
  mode: "note",
  coverage: "indexed",
  total: 1,
  concepts: 1,
  missing: 0,
  exact_total: 0,
  as_of: "2026-12-14T00:00:00Z",
  items: [{ ...item, excerpt: "<img src=x>" }],
  buckets: [],
  suggestions: [],
  truncated: false,
};
const edge = {
  source: selected,
  source_kind: "note",
  source_readiness: "ready",
  okf_kind: "concept",
  kind: "wikilink",
  destination: "Guide",
  fragment: "Intro",
  start: 0,
  end: 8,
  status: "resolved",
  resolution: "title",
  okf_edge: false,
  target: note,
  target_readiness: "ready",
};
const links = {
  collection_id: selected.collection_id,
  direction: "from",
  lineage_id: selected.lineage_id,
  population: "indexed",
  referring_lineages: 1,
  referring_notes: 1,
  occurrences: 1,
  by_source_kind: [
    { source_kind: "note", referring_lineages: 1, occurrences: 1 },
    { source_kind: "index", referring_lineages: 0, occurrences: 0 },
    { source_kind: "log", referring_lineages: 0, occurrences: 0 },
  ],
  items: [edge],
  truncated: false,
};
const label = {
  label: "é",
  status: "matched",
  resource,
  source_indices: [0],
  count: 2,
  spans: [
    { start: 82, end: 87 },
    { start: 90, end: 95 },
  ],
};
const diagnostic = {
  label: "b",
  status: "ambiguous",
  source_indices: [2, 3],
  count: 1,
  spans: [{ start: 96, end: 100 }],
};
const inspect = {
  collection_id: selected.collection_id,
  lineage_id: selected.lineage_id,
  observation: { ...selected, size: 250 },
  readiness: "not_indexed",
  syntax: "Literal prose only",
  support,
  labels: [label, diagnostic],
  unkeyed_indices: [1],
  shape_errors: [1],
  duplicate_ids: ["b"],
  sources: [{ id: "é", resource }, { resource: "" }, { id: "b", resource }, { id: "b", resource }],
};
const find = {
  collection_id: selected.collection_id,
  resource,
  support,
  complete: true,
  total: 1,
  reasons: [],
  items: [
    {
      ...note,
      title: "Other guide",
      readiness: "not_indexed",
      reason: "not_indexed",
      count: 2,
      labels: [label],
    },
  ],
  diagnostics: [{ ...note, readiness: "not_indexed", reason: "not_indexed", ...diagnostic }],
  truncated: false,
};

function discoveryFor(session: string) {
  const client = memoryClient(session);
  return client.discover?.bind(client);
}

// Exercise the generated operations and session transport. Only the P05 reader and list are fakes.
function workspace() {
  const f = fixture();
  const client = { ...f.client, discover: discoveryFor("synthetic-session") };
  const post = vi.fn<(path: string, init: RequestInit) => Promise<Response>>();
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (url, init) => {
    if (url === "/api/v1/audit/status") return Response.json({ vault_id: f.ops.v });
    if (typeof url !== "string" || !init)
      throw new Error("Expected a discovery path and request options");
    return post(url, init);
  });
  return { ...f, props: { ...f.props, client }, post, fetch };
}

function expectRequest(path: string, init: RequestInit, endpoint: string, body: object) {
  expect(path).toBe("/api/v1/memory/" + endpoint);
  expect(init).toMatchObject({ method: "POST", cache: "no-store", redirect: "error" });
  expect(init.signal?.aborted).toBe(false);
  expect(new Headers(init.headers).get("X-Docbank-Web-Session")).toBe("synthetic-session");
  if (typeof init.body !== "string") throw new Error("Expected a JSON request body");
  expect(JSON.parse(init.body) as unknown).toEqual({
    collection_id: selected.collection_id,
    ...body,
  });
}

it("limits the read exemption to the four exact query-free POSTs", async () => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({}));
  for (const endpoint of ["query", "links", "citations/inspect", "citations/find"]) {
    const url = "/api/v1/memory/" + endpoint;
    for (const [suffix, method, expected] of [
      ["", "POST", 0],
      ["?extra=1", "POST", 1],
      ["?", "POST", 1],
      ["/", "POST", 1],
      ["", "DELETE", 1],
    ] as const) {
      const pending = sessionResponse(url + suffix, { method });
      expect(mutationsInFlight()).toBe(expected);
      await pending;
    }
  }
});

it("combines exact filters, preserves advisories and replaces a page on stale or denied results", async () => {
  const { props, post } = workspace();
  post
    .mockResolvedValueOnce(Response.json({ ...query, ...more }))
    .mockResolvedValueOnce(Response.json({ detail: "private" }, { status: 409 }))
    .mockResolvedValueOnce(Response.json({ ...query, ...more }))
    .mockResolvedValueOnce(Response.json({ detail: "private" }, { status: 403 }));
  render(MemoryWorkspace, props);
  await click("Discovery");
  await input("Text", "restore");
  await input("Folder", "ops/");
  await input("Metadata filters", "tags=ops\ntitle=a=b");
  await input("OKF filters", "expiry=expired\nreviewer=human:a");
  await run();
  // The response must satisfy the requested folder.
  await screen.findByRole("alert");
  expect(screen.queryByText("guide.md")).toBeNull();
  await input("Folder", "");
  await run();
  await screen.findByText(/Results changed/);
  await run();
  await screen.findByText("<img src=x>");
  expect(document.querySelector("img")).toBeNull();
  expect(screen.getByText("Stale")).toBeTruthy();
  expect(screen.getByText("Recorded human review · applicability unknown")).toBeTruthy();
  expect(screen.getByText(/1 indexed note/)).toBeTruthy();
  const filters = {
    mode: "note",
    text: "restore",
    filters: { tags: "ops", title: "a=b" },
    okf_filters: { expiry: "expired", reviewer: "human:a" },
  };
  expectRequest(...post.mock.calls[2]!, "query", filters);
  await click("Next page");
  await screen.findByRole("alert");
  expectRequest(...post.mock.calls[3]!, "query", { ...filters, cursor: more.next_cursor });
  expect(screen.queryByText(/guide.md|private|Stale|\d+ indexed note/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Next page" })).toBeNull();
});

it("rejects duplicate keys locally and separates aggregates, counts and approximate paths", async () => {
  const { props, post, navigate } = workspace();
  post
    .mockResolvedValueOnce(
      Response.json({
        ...query,
        mode: "aggregate",
        items: [],
        buckets: [{ key: "ops", count: 1 }],
      }),
    )
    .mockResolvedValueOnce(Response.json({ ...query, mode: "count", items: [] }))
    .mockResolvedValueOnce(
      Response.json({
        ...query,
        mode: "path",
        items: [],
        suggestions: [item],
        total: 0,
        concepts: 0,
      }),
    );
  render(MemoryWorkspace, props);
  await click("Discovery");
  await input("OKF filters", "status=draft\nstatus=stable");
  await run();
  await screen.findByRole("alert");
  expect(post).not.toHaveBeenCalled();
  await input("OKF filters", "");
  await choose("aggregate");
  await input("Group by", "tags");
  await run();
  await screen.findByText("ops", { selector: "li bdi" });
  expectRequest(...post.mock.calls[0]!, "query", { mode: "aggregate", by: "tags" });
  await choose("count");
  await run();
  await screen.findByText(/1 indexed note/);
  expectRequest(...post.mock.calls[1]!, "query", { mode: "count" });
  await choose("path");
  await input("Text", "gide.md");
  await fireEvent.click(screen.getByLabelText("Suggest similar filenames"));
  await run();
  await screen.findByText(/0 exact/);
  expect(screen.getByText(/Suggestions/)).toBeTruthy();
  expectRequest(...post.mock.calls[2]!, "query", { mode: "path", text: "gide.md", fuzzy: true });
  await click("guide.md");
  expect(navigate).toHaveBeenCalledWith(current(note));
  await fireEvent.click(screen.getByLabelText("Suggest similar filenames"));
  expect(screen.queryByText(/Suggestions/)).toBeNull();
  expect(screen.queryByText(/0 exact/)).toBeNull();
});

it("keeps destinations inert, follows only scoped receipts and separates editorial backlinks", async () => {
  const { props, post, navigate } = workspace();
  post.mockResolvedValueOnce(Response.json(links)).mockResolvedValueOnce(
    Response.json({
      ...links,
      direction: "to",
      source_kind: "log",
      referring_notes: 0,
      by_source_kind: links.by_source_kind.map((c) => ({
        ...c,
        occurrences: Number(c.source_kind === "log"),
        referring_lineages: Number(c.source_kind === "log"),
      })),
      items: [
        {
          ...edge,
          source_kind: "log",
          okf_kind: "log",
          editorial_date: "2026-12-13",
          source: { ...note, path: "log.md" },
          target: selected,
        },
      ],
    }),
  );
  render(MemoryWorkspace, { ...props, selection: current(selected) });
  await click("Discovery");
  await choose("from");
  await run();
  await screen.findByText("Guide#Intro");
  expect(document.querySelector("a")).toBeNull();
  expectRequest(...post.mock.calls[0]!, "links", {
    direction: "from",
    lineage_id: selected.lineage_id,
  });
  await click("guide.md");
  expect(navigate).toHaveBeenCalledWith(current(note));
  await choose("to");
  await choose("log", "Source kind");
  await run();
  await screen.findByText(/2026-12-13/);
  expect(screen.getByText(/0 referring notes/)).toBeTruthy();
  expectRequest(...post.mock.calls[1]!, "links", {
    direction: "to",
    lineage_id: selected.lineage_id,
    source_kind: "log",
  });
  await click("log.md");
  expect(navigate).toHaveBeenLastCalledWith(current(note));
});

it("lists broken occurrences across the collection with no guessed target", async () => {
  const { props, post } = workspace();
  post.mockResolvedValue(
    Response.json({
      ...links,
      direction: "broken",
      lineage_id: undefined,
      status: "ambiguous",
      items: [
        {
          ...edge,
          status: "ambiguous",
          target: undefined,
          resolution: undefined,
          target_readiness: undefined,
          destination: "<b>Plan</b>",
        },
      ],
    }),
  );
  render(MemoryWorkspace, props);
  await click("Discovery");
  await choose("broken");
  await choose("ambiguous", "Link status");
  await run();
  await screen.findByText("<b>Plan</b>#Intro");
  expectRequest(...post.mock.calls[0]!, "links", { direction: "broken", status: "ambiguous" });
  expect(screen.queryByRole("button", { name: "guide.md" })).toBeNull();
});

it("shows literal citation slots, duplicate IDs, original byte offsets and the inspected receipt", async () => {
  const { props, post } = workspace();
  post.mockResolvedValue(Response.json(inspect));
  render(MemoryWorkspace, { ...props, selection: current(selected) });
  await click("Discovery");
  await choose("inspect");
  await run();
  await screen.findByText(support);
  expectRequest(...post.mock.calls[0]!, "citations/inspect", { lineage_id: selected.lineage_id });
  for (const text of [
    selected.sha256,
    inspect.syntax,
    "[^é]",
    "ambiguous",
    "[82, 87)",
    "[90, 95)",
  ]) {
    expect(screen.getByText(text)).toBeTruthy();
  }
  expect(screen.getByText(/Duplicate IDs.*b/)).toBeTruthy();
  expect(screen.getByText(/Unkeyed.*1/)).toBeTruthy();
  expect(screen.getByText(/Malformed.*1/)).toBeTruthy();
  expect(document.querySelector("a")).toBeNull();
});

it("keeps literal resources, unindexed matches and diagnostics separate from incomplete coverage", async () => {
  const { props, post } = workspace();
  post.mockResolvedValueOnce(Response.json({ ...find, ...more })).mockResolvedValueOnce(
    Response.json({
      ...find,
      complete: false,
      total: undefined,
      reasons: ["unavailable"],
      items: [],
      diagnostics: [],
    }),
  );
  render(MemoryWorkspace, props);
  await click("Discovery");
  await choose("find");
  await input("Exact resource", "   ");
  await run();
  expect(post).not.toHaveBeenCalled();
  await input("Exact resource", resource);
  await run();
  await screen.findByText("Other guide");
  expect(screen.getByText(/1 citing note/)).toBeTruthy();
  expect(screen.getByText("Diagnostics")).toBeTruthy();
  expect(screen.getByText("ambiguous")).toBeTruthy();
  expect(screen.getAllByText(/not_indexed/).length).toBeGreaterThan(0);
  await click("Next page");
  await screen.findByText(/Partial results/);
  expectRequest(...post.mock.calls[1]!, "citations/find", { resource, cursor: more.next_cursor });
  expect(screen.queryByText(/\d+ citing note|guide.md|ambiguous/)).toBeNull();
  expect(screen.getByText(/unavailable/)).toBeTruthy();
});

const foreign = { ...note, collection_id: "lab" };
it.each([
  ["note", { ...query, collection_id: "lab" }],
  ["note", { ...query, items: [{ ...item, vault_id: "east" }] }],
  ["path", { ...query, mode: "path", items: [], suggestions: [{ ...item, ...foreign }] }],
  ["from", { ...links, collection_id: "lab" }],
  ["from", { ...links, items: [{ ...edge, target: foreign }] }],
  ["from", { ...links, items: [{ ...edge, source: note }] }],
  ["from", { ...links, items: [{ ...edge, status: "ambiguous" }] }],
  ["from", { ...links, items: [{ ...edge, okf_edge: true }] }],
  ["to", { ...links, direction: "to" }],
  ["inspect", { ...inspect, collection_id: "lab" }],
  ["inspect", { ...inspect, observation: note }],
  ["inspect", { ...inspect, labels: [{ ...label, source_indices: [2] }] }],
  ["inspect", { ...inspect, labels: [{ ...label, count: 1, spans: [{ start: 82, end: 86 }] }] }],
  ["find", { ...find, collection_id: "lab" }],
  ["find", { ...find, resource: resource.trim() }],
  ["find", { ...find, diagnostics: [{ ...find.diagnostics[0], ...foreign }] }],
  ["find", { ...find, items: [{ ...find.items[0], ...foreign }] }],
  ["find", { ...find, items: [{ ...find.items[0], labels: [{ ...label, resource: "R" }] }] }],
  ["find", { ...find, complete: false, reasons: ["limit"] }],
] as const)(
  "discards the entire %s report on mismatched scope, selector or coverage",
  async (mode, report) => {
    const { props, post } = workspace();
    post.mockResolvedValue(Response.json(report));
    render(MemoryWorkspace, { ...props, selection: current(selected) });
    await click("Discovery");
    await choose(mode);
    if (mode === "find") await input("Exact resource", resource);
    if (mode === "path") await fireEvent.click(screen.getByLabelText("Suggest similar filenames"));
    await run();
    await screen.findByRole("alert");
    expect(post).toHaveBeenCalledOnce();
    expect(
      screen.queryByText(/guide.md|\d+ indexed note|Support unchecked|Guide#Intro|Diagnostics/),
    ).toBeNull();
  },
);

it.each(["note", "from", "inspect", "find"])(
  "clears %s results on revocation, without fallback",
  async (mode) => {
    const { props, post, onauthfailure } = workspace();
    post
      .mockResolvedValueOnce(
        Response.json(
          mode === "note" ? query : mode === "from" ? links : mode === "inspect" ? inspect : find,
        ),
      )
      .mockResolvedValueOnce(Response.json({ detail: "private" }, { status: 401 }));
    render(MemoryWorkspace, { ...props, selection: current(selected) });
    await click("Discovery");
    await choose(mode);
    if (mode === "find") await input("Exact resource", resource);
    await run();
    await screen.findByText(
      mode === "note" ? "<img src=x>" : mode === "from" ? "Guide#Intro" : support,
    );
    await run();
    await waitFor(() => expect(onauthfailure).toHaveBeenCalledOnce());
    expect(
      screen.queryByText(
        /private|guide.md|Support unchecked|Guide#Intro|Diagnostics|\d+ indexed note/,
      ),
    ).toBeNull();
    expect(post).toHaveBeenCalledTimes(2);
  },
);

it.each(["collection", "lineage", "session", "retained"] as const)(
  "aborts discovery and clears all state on a %s switch even if a late call ignores abort",
  async (change) => {
    const { props, lab, post, onauthfailure } = workspace();
    let finish!: (result: Response) => void;
    post.mockResolvedValueOnce(Response.json({ ...query, ...more })).mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          finish = resolve;
        }),
    );
    const selection = current(selected);
    const view = render(MemoryWorkspace, { ...props, selection });
    await click("Discovery");
    await choose("note");
    await input("Text", "old selector");
    await run();
    await screen.findByText("Stale");
    await click("Next page");
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    const signal = post.mock.calls[1]![1].signal;
    const next =
      change === "collection"
        ? { kind: "list" as const, ...lab }
        : change === "lineage"
          ? current(note)
          : change === "retained"
            ? exact(selected)
            : selection;
    const client =
      change === "session"
        ? { ...props.client, discover: discoveryFor("replacement") }
        : props.client;
    await view.rerender({ ...props, client, selection: next });
    expect(signal?.aborted).toBe(true);
    await act(async () =>
      finish(
        change === "session"
          ? Response.json({}, { status: 401 })
          : Response.json({ ...query, ...more }),
      ),
    );
    expect(onauthfailure).not.toHaveBeenCalled();
    if (change === "retained") {
      expect(screen.queryByRole("button", { name: "Discovery" })).toBeNull();
    } else {
      await click("Discovery");
    }
    expect(screen.queryByDisplayValue("old selector")).toBeNull();
    expect(screen.queryByText(/guide.md|Stale|\d+ indexed note/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Next page" })).toBeNull();
    expect(post).toHaveBeenCalledTimes(2);
  },
);

it("removes an already displayed report when a different collection is selected", async () => {
  const { props, lab, post } = workspace();
  post.mockResolvedValue(Response.json({ ...find, ...more }));
  const view = render(MemoryWorkspace, props);
  await click("Discovery");
  await choose("find");
  await input("Exact resource", resource);
  await run();
  await screen.findByText("Other guide");
  await view.rerender({ ...props, selection: { kind: "list", ...lab } });
  await screen.findByText("sample.md");
  await click("Discovery");
  expect(
    screen.queryByText(/Other guide|Diagnostics|ambiguous|Support unchecked|\d+ citing note/),
  ).toBeNull();
  expect(screen.queryByRole("button", { name: "Next page" })).toBeNull();
  await choose("find");
  expect(screen.getByLabelText<HTMLInputElement>("Exact resource").value).toBe("");
});

it("distinguishes offline, pending and unsupported discovery without sending another request", async () => {
  const { props, post, fetch } = workspace();
  post
    .mockRejectedValueOnce(new TypeError("private"))
    .mockResolvedValueOnce(Response.json({ code: "memory_pending" }, { status: 503 }))
    .mockResolvedValueOnce(Response.json({}, { status: 404 }));
  render(MemoryWorkspace, props);
  await click("Discovery");
  for (const text of [/unreachable/, /Source status unknown/, /does not support/]) {
    await run();
    await screen.findByText(text);
  }
  expect(screen.queryByText(/private/)).toBeNull();
  expect(post).toHaveBeenCalledTimes(3);
  expect(
    fetch.mock.calls.every(
      ([url]) => url === "/api/v1/memory/query" || url === "/api/v1/audit/status",
    ),
  ).toBe(true);
});

it.each(["metadata", "body"])(
  "binds %s search to the exact path and clears paging on edits",
  async (mode) => {
    const { props, post } = workspace();
    post.mockResolvedValue(
      Response.json({
        ...query,
        mode,
        items: [{ ...item, excerpt: mode === "body" ? "body excerpt" : undefined }],
        ...more,
      }),
    );
    render(MemoryWorkspace, props);
    await click("Discovery");
    await choose(mode);
    await input("Exact path", note.path);
    await run();
    await screen.findByText("Stale");
    expectRequest(...post.mock.calls[0]!, "query", { mode, path: note.path });
    expect(!!screen.queryByText("body excerpt")).toBe(mode === "body");
    await input("Text", "changed");
    expect(screen.queryByText("Stale")).toBeNull();
    expect(screen.queryByRole("button", { name: "Next page" })).toBeNull();
  },
);

it("refuses a different vault before sending even a count selector", async () => {
  const { props, post, fetch } = workspace();
  fetch.mockResolvedValueOnce(Response.json({ vault_id: "east" }));
  render(MemoryWorkspace, props);
  await click("Discovery");
  await choose("count");
  await run();
  await screen.findByText("Discovery unavailable");
  expect(post).not.toHaveBeenCalled();
});

it("keeps the seeded read-only workspace usable without a discovery client", async () => {
  const { props } = fixture();
  render(MemoryWorkspace, props);
  await screen.findByText(selected.path);
  expect(screen.queryByRole("button", { name: "Discovery" })).toBeNull();
});
