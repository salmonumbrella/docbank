import { createHash } from "node:crypto";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { APIError } from "./api-transport.js";
import { fixture, staleConcept } from "./memory-test-fixtures.js";
import { current, exact, memoryClient, type Reading } from "./memoryClient.js";

const api = vi.hoisted(() => ({
  listMemoryCollections: vi.fn(),
  listMemorySources: vi.fn(),
  auditStatus: vi.fn(),
  listMemoryHistory: vi.fn(),
  readMemory: vi.fn(),
  getMemoryOutline: vi.fn(),
}));
vi.mock("./generated/docbank.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./generated/docbank.js")>()),
  ...api,
}));

const signal = new AbortController().signal;
const session = "test-session";
const options = { session, signal };
const client = memoryClient(session);
const unavailable = { status: 404, code: "memory_unavailable" };
const integrity = { status: 500, code: "memory_integrity" };
afterEach(() => {
  vi.resetAllMocks();
  vi.restoreAllMocks();
});

describe("Memory discovery", () => {
  it("maps only authorized collection IDs and one complete scoped page", async () => {
    const { ops, lab, opsPage } = fixture();
    api.listMemoryCollections.mockResolvedValue({
      items: [
        { vault_id: "west", collection_id: "ops" },
        { vault_id: "west", collection_id: "lab" },
      ],
    });
    expect(await client.collections(signal)).toEqual([ops, lab]);
    expect(api.listMemoryCollections).toHaveBeenCalledWith(options);
    const { rows, ...metadata } = opsPage;
    const hit = { ...rows[0]!, okf: staleConcept, snippet: "<b>restore</b>" };
    api.listMemorySources.mockResolvedValue({ items: [hit], ...metadata, next: "second" });
    expect(await client.page(ops, " restore ", "first", signal)).toEqual({
      rows: [hit],
      ...metadata,
      next: "second",
    });
    expect(api.listMemorySources).toHaveBeenCalledWith(
      "ops",
      { limit: 20, q: "restore", cursor: "first" },
      options,
    );
    await client.page(ops, "   ", undefined, signal);
    expect(api.listMemorySources).toHaveBeenLastCalledWith("ops", { limit: 20 }, options);
  });

  it("rejects a foreign row and never exposes its count or continuation", async () => {
    const { ops, labPage, opsPage } = fixture();
    api.listMemorySources.mockResolvedValue({
      ...opsPage,
      items: [...opsPage.rows, ...labPage.rows],
      total: 77,
      next: "secret",
    });
    await expect(client.page(ops, "", undefined, signal)).rejects.toMatchObject(unavailable);
  });

  it("rejects partial discovery metadata and a stalled cursor", async () => {
    const { ops, opsPage } = fixture();
    for (const change of [
      { complete_as_of: "" },
      { total: 0 },
      { capture_mode: undefined },
      { next: "same" },
    ]) {
      api.listMemorySources.mockResolvedValueOnce({ ...opsPage, items: opsPage.rows, ...change });
      await expect(client.page(ops, "", "same", signal)).rejects.toMatchObject(integrity);
    }
  });

  it.each([409, 503])("preserves discovery errors (%i) for the workspace", async (status) => {
    const failure = new APIError("unavailable", status, "memory_pending");
    api.listMemorySources.mockRejectedValue(failure);
    await expect(client.page(fixture().ops, "", undefined, signal)).rejects.toBe(failure);
  });
});

function reading(text: string): Reading {
  const { a } = fixture();
  return {
    ...a,
    text,
    receipt: {
      ...a.receipt,
      size: Buffer.byteLength(text),
      sha256: createHash("sha256").update(text).digest("hex"),
    },
  };
}

function chunk(
  note: Reading,
  start = 0,
  end = note.receipt.size,
  sectionStart = 0,
  sectionEnd = note.receipt.size,
) {
  const complete = end === sectionEnd;
  return {
    observation: note.receipt,
    selection: "historical",
    is_current: note.is_current,
    indexing: note.indexing,
    section_start: sectionStart,
    section_end: sectionEnd,
    offset: start - sectionStart,
    start,
    end,
    complete,
    next_offset: complete ? undefined : end - sectionStart,
    data_base64: Buffer.from(note.text).subarray(start, end).toString("base64"),
  };
}

function outline(note: Reading) {
  return {
    observation: note.receipt,
    selection: "historical",
    is_current: note.is_current,
    indexing: note.indexing,
    offset: 0,
    complete: true,
    total: 0,
    headings: [],
  };
}

describe("Memory selection and history", () => {
  it("pages by former path or lineage and preserves checkpoint precision", async () => {
    const { ops, a, b } = fixture();
    const times = [a.receipt.observed_at, "2026-12-09T00:00:00.000000001Z"];
    const candidate = { ...b.receipt, lineage_id: "two" };
    api.listMemoryHistory
      .mockResolvedValueOnce({
        items: [{ observation: a.receipt, checkpoint_times: times, same_path_unproven: candidate }],
        next_cursor: "more",
      })
      .mockResolvedValue({ items: [] });
    expect(await client.history(ops, { path: "restore.md" }, undefined, signal)).toEqual({
      rows: [{ observation: a.receipt, checkpoints: times, same_path_unproven: candidate }],
      next: "more",
    });
    expect(api.listMemoryHistory).toHaveBeenCalledWith(
      { collection_id: "ops", path: "restore.md", limit: 20 },
      options,
    );
    await client.history(ops, { lineage_id: "one" }, "cursor", signal);
    expect(api.listMemoryHistory).toHaveBeenLastCalledWith(
      { collection_id: "ops", lineage_id: "one", limit: 20, cursor: "cursor" },
      options,
    );
  });

  it("refuses foreign history and filters false candidates", async () => {
    const { ops, a, b, labPage } = fixture();
    const item = { observation: a.receipt, checkpoint_times: [] };
    api.listMemoryHistory.mockResolvedValueOnce({
      items: [{ ...item, observation: labPage.rows[0] }],
    });
    await expect(
      client.history(ops, { lineage_id: "one" }, undefined, signal),
    ).rejects.toMatchObject(unavailable);
    for (const candidate of [
      b.receipt,
      { ...b.receipt, path: "elsewhere.md", lineage_id: "two" },
      labPage.rows[0],
    ]) {
      api.listMemoryHistory.mockResolvedValueOnce({
        items: [{ ...item, same_path_unproven: candidate }],
      });
      expect(
        (await client.history(ops, { path: "restore.md" }, undefined, signal)).rows[0]
          ?.same_path_unproven,
      ).toBeUndefined();
    }
    api.listMemoryHistory.mockResolvedValueOnce({ items: [item] });
    await expect(
      client.history(ops, { path: "wrong.md" }, undefined, signal),
    ).rejects.toMatchObject(unavailable);
  });

  it("identifies by a single UUID page and checks node, scope and version", async () => {
    const { ops, a, b } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: ops.v });
    api.readMemory.mockResolvedValue(chunk(a, 0, 2));
    const identify = (node = 42, id = a.receipt.content_version_id) =>
      client.identify(ops, node, id, signal);
    expect(await identify()).toEqual(exact(a.receipt));
    expect(api.readMemory).toHaveBeenCalledExactlyOnceWith(
      {
        collection_id: ops.c,
        content_version_id: a.receipt.content_version_id,
        offset: 0,
        max_bytes: 65536,
      },
      options,
    );
    expect(api.getMemoryOutline).not.toHaveBeenCalled();
    await expect(identify(99)).rejects.toMatchObject(unavailable);
    await expect(identify(42, b.receipt.content_version_id)).rejects.toMatchObject(unavailable);
    api.readMemory.mockResolvedValue({
      ...chunk(a),
      observation: { ...a.receipt, collection_id: "lab" },
    });
    await expect(identify()).rejects.toMatchObject(unavailable);
  });

  it("checks the vault before exact reads, never falls back to discovery or current", async () => {
    const { a } = fixture();
    api.auditStatus
      .mockResolvedValueOnce({ vault_id: "east" })
      .mockResolvedValue({ vault_id: "west" });
    await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject(unavailable);
    expect(api.auditStatus).toHaveBeenCalledWith({}, options);
    expect(api.readMemory).not.toHaveBeenCalled();
    const pruned = new APIError("pruned", 404, "memory_unavailable");
    api.readMemory.mockRejectedValue(pruned);
    await expect(client.read(exact(a.receipt), signal)).rejects.toBe(pruned);
    expect(api.readMemory).toHaveBeenCalledTimes(1);
    expect(api.listMemoryCollections).not.toHaveBeenCalled();
    expect(api.listMemorySources).not.toHaveBeenCalled();
  });

  it.each([
    "vault_id",
    "collection_id",
    "lineage_id",
    "node_id",
    "content_version_id",
    "observed_at",
  ] as const)("checks exact %s independently of digest", async (field) => {
    const { a } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory.mockResolvedValue({
      ...chunk(a),
      observation: { ...a.receipt, [field]: field === "node_id" ? 43 : "other" },
    });
    await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject(unavailable);
    expect(api.getMemoryOutline).not.toHaveBeenCalled();
  });

  it("distinguishes a new occupant from denied access", async () => {
    const { b } = fixture();
    api.readMemory.mockResolvedValue({
      ...chunk(b),
      selection: "current",
      observation: { ...b.receipt, lineage_id: "two" },
    });
    await expect(client.read(current(b.receipt), signal)).rejects.toMatchObject({
      status: 409,
      code: "memory_stale",
    });
    expect(api.getMemoryOutline).not.toHaveBeenCalled();
  });
});

describe("Memory byte and outline streams", () => {
  it("keeps the opening OKF assessment separate from the receipt and historical continuations", async () => {
    const { b } = fixture();
    api.readMemory
      .mockResolvedValueOnce({ ...chunk(b, 0, 4), selection: "current", okf: staleConcept })
      .mockResolvedValueOnce({
        ...chunk(b, 4),
        okf: { ...staleConcept, profile_state: "unknown" },
      });
    api.getMemoryOutline.mockResolvedValue(outline(b));
    expect(await client.read(current(b.receipt), signal)).toEqual({ ...b, okf: staleConcept });
  });

  it("pins an initially untimed exact selection to only the nine evidence fields", async () => {
    const { a } = fixture();
    const target = exact(a.receipt);
    delete target.at;
    api.auditStatus.mockResolvedValue({ vault_id: target.v });
    api.readMemory.mockResolvedValue({
      ...chunk(a),
      observation: { ...a.receipt, transport_token: "private" },
    });
    api.getMemoryOutline.mockResolvedValue(outline(a));
    expect(await client.read(target, signal)).toEqual(a);
    expect(api.readMemory.mock.calls[0]![0]).not.toHaveProperty("observed_at");
    expect(api.getMemoryOutline.mock.calls[0]![0]).toMatchObject({
      observed_at: a.receipt.observed_at,
    });
  });

  it("accepts an empty note and rejects absent readiness", async () => {
    const empty = reading("");
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory
      .mockResolvedValueOnce(chunk(empty))
      .mockResolvedValueOnce({ ...chunk(empty), indexing: undefined });
    api.getMemoryOutline.mockResolvedValue(outline(empty));
    expect(await client.read(exact(empty.receipt), signal)).toEqual(empty);
    await expect(client.read(exact(empty.receipt), signal)).rejects.toMatchObject(integrity);
  });
  it("opens current once, pins all later requests and streams a split emoji including BOM and CRLF", async () => {
    const note = {
      ...reading("\uFEFF" + "x".repeat(65531) + "🙂\r\n<em>test</em>"),
      is_current: true,
      indexing: { lexical: "pending" },
    };
    api.readMemory
      .mockResolvedValueOnce({ ...chunk(note, 0, 65536), selection: "current" })
      .mockResolvedValueOnce(chunk(note, 65536));
    api.getMemoryOutline.mockResolvedValue(outline(note));
    expect(await client.read(current(note.receipt), signal)).toEqual(note);
    const pin = {
      collection_id: "ops",
      lineage_id: "one",
      content_version_id: note.receipt.content_version_id,
      observed_at: note.receipt.observed_at,
    };
    expect(api.readMemory.mock.calls).toEqual([
      [{ collection_id: "ops", lineage_id: "one", offset: 0, max_bytes: 65536 }, options],
      [{ ...pin, offset: 65536, max_bytes: 65536 }, options],
    ]);
    expect(api.getMemoryOutline).toHaveBeenCalledExactlyOnceWith({ ...pin, offset: 0 }, options);
    expect(api.auditStatus).not.toHaveBeenCalled();
    expect(api.listMemorySources).not.toHaveBeenCalled();
  });

  it("uses section-relative offsets, absolute byte spans and outline indices for duplicate headings", async () => {
    const note = reading("🙂\n# A\n# A\n");
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory
      .mockResolvedValueOnce(chunk(note, 9, 11, 9))
      .mockResolvedValueOnce(chunk(note, 11, 13, 9));
    const base = { ...outline(note), total: 2 };
    const heading = { title_markdown: "A", title_truncated: false, start: 5, end: 9, level: 1 };
    api.getMemoryOutline
      .mockResolvedValueOnce({ ...base, complete: false, next_offset: 1, headings: [heading] })
      .mockResolvedValueOnce({
        ...base,
        offset: 1,
        headings: [{ ...heading, start: 9, end: 13, title_truncated: true }],
      });
    const got = await client.read(exact(note.receipt), signal, 9);
    expect(got.text).toBe("# A\n");
    expect(got.outline).toEqual([
      { label: "A", start: 5, end: 9 },
      { label: "A", start: 9, end: 13, truncated: true },
    ]);
    const pin = {
      collection_id: "ops",
      lineage_id: "one",
      content_version_id: note.receipt.content_version_id,
      observed_at: note.receipt.observed_at,
    };
    expect(api.readMemory.mock.calls).toEqual(
      [0, 2].map((offset) => [{ ...pin, heading_start: 9, offset, max_bytes: 65536 }, options]),
    );
    expect(api.getMemoryOutline.mock.calls).toEqual(
      [0, 1].map((offset) => [{ ...pin, offset }, options]),
    );
  });

  it.each([
    { offset: 1 },
    { start: 1 },
    { end: 10 },
    { section_end: 8 },
    { section_start: 1 },
    { next_offset: 0 },
    { complete: false },
    { data_base64: "" },
    { data_base64: "%%%" },
    { data_base64: "////////////" },
    { data_base64: "UmVzdG9yZSBC" },
  ])("rejects malformed or corrupt data %j", async (change) => {
    const { a } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory.mockResolvedValueOnce({ ...chunk(a), ...change });
    await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject(integrity);
    expect(api.readMemory).toHaveBeenCalledOnce();
  });

  it("rejects a stall, a swapped UUID and a changed section across pages", async () => {
    const { a, b } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    for (const bad of [{ ...chunk(a, 0, 4), next_offset: 0 }, chunk(a, 0, 0)]) {
      api.readMemory.mockResolvedValueOnce(bad);
      await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject(integrity);
    }
    for (const bad of [
      chunk(b, 4),
      chunk(a, 4, 8, 0, 8),
      { ...chunk(a, 4), observation: { ...a.receipt, path: "other.md" } },
    ]) {
      api.readMemory.mockResolvedValueOnce(chunk(a, 0, 4)).mockResolvedValueOnce(bad);
      await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject(integrity);
    }
  });

  it("bounds reads at 4 MiB before following a continuation", async () => {
    const { a } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    const size = 4194305;
    api.readMemory.mockResolvedValue({
      ...chunk(a, 0, 1),
      observation: { ...a.receipt, size },
      section_end: size,
    });
    await expect(client.read(exact(a.receipt), signal)).rejects.toMatchObject({
      status: 422,
      code: "memory_limit",
    });
    expect(api.readMemory).toHaveBeenCalledOnce();
  });

  it("keeps raw text when outline fails or stalls, but discards it on revoked access", async () => {
    const { a } = fixture();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory.mockResolvedValue(chunk(a));
    api.getMemoryOutline
      .mockRejectedValueOnce(new APIError("limit", 422, "memory_limit"))
      .mockResolvedValueOnce({ ...outline(a), total: 1, next_offset: 0, complete: false });
    for (let i = 0; i < 2; i++) expect(await client.read(exact(a.receipt), signal)).toEqual(a);
    expect(api.getMemoryOutline).toHaveBeenCalledTimes(2);
    for (const status of [401, 403, 404]) {
      const denied = new APIError("denied", status, "memory_unavailable");
      api.getMemoryOutline.mockRejectedValueOnce(denied);
      await expect(client.read(exact(a.receipt), signal)).rejects.toBe(denied);
    }
  });

  it("does not follow a late page after cancellation", async () => {
    const { a } = fixture();
    const controller = new AbortController();
    api.auditStatus.mockResolvedValue({ vault_id: "west" });
    api.readMemory.mockImplementationOnce(async () => {
      controller.abort();
      return chunk(a, 0, 1);
    });
    await expect(client.read(exact(a.receipt), controller.signal)).rejects.toMatchObject({
      name: "AbortError",
    });
    expect(api.readMemory).toHaveBeenCalledOnce();
  });
});

describe("Memory version holds", () => {
  const { held, a, b } = fixture();
  const r = a.receipt;
  const hold = {
    hold_id: held.id,
    owner: held.owner,
    reason: held.reason,
    observation: r,
    idempotency_key: "drill-1",
    created_at: "2026-12-09T12:00:00.000000000Z",
  };
  const released = { ...hold, released_at: "2026-12-10T12:00:00.000000000Z" };
  const path = "/api/v1/memory/collections/ops/holds";
  const first = Array.from({ length: 100 }, (_, i) => ({
    ...hold,
    observation: b.receipt,
    hold_id: "00000000-0000-4000-8000-" + String(i).padStart(12, "0"),
  }));
  const cursor = first[99]!.hold_id;

  it("finds the only exact active match on the second page and hides other provenance", async () => {
    const items = first.slice();
    items[0] = { ...released, hold_id: items[0]!.hold_id };
    items[1] = {
      ...items[1]!,
      observation: { ...r, observed_at: "2026-12-08T12:00:00.123456788Z" },
      reason: "another checkpoint",
    };
    const fetch = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(Response.json({ items, next_after: cursor }))
      .mockResolvedValueOnce(Response.json({ items: [hold], next_after: "" }));
    expect(await client.holds(r, signal)).toEqual({ matches: [held], otherProtection: true });
    expect(fetch).toHaveBeenCalledTimes(2);
    const [url, init] = fetch.mock.calls[1]!;
    const next = new URL(url instanceof Request ? url.url : url, location.origin);
    expect(next.pathname).toBe(path);
    expect(Object.fromEntries(next.searchParams)).toEqual({ limit: "100", after: cursor });
    expect(init?.signal).toBe(signal);
    expect(new Headers(init?.headers).get("X-Docbank-Web-Session")).toBe(session);
  });

  it("never infers protection from a released hold or a different version", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      Response.json({ items: [first[0], released], next_after: "" }),
    );
    expect(await client.holds(r, signal)).toEqual({ matches: [], otherProtection: false });
  });

  it("rejects incomplete, nonadvancing or cross-scope listings without partial results", async () => {
    const fetch = vi.spyOn(globalThis, "fetch");
    for (const page of [
      { items: first, next_after: "" },
      { items: [hold], next_after: cursor },
      { items: [hold] },
      { items: [{ ...hold, observation: { ...r, vault_id: "east" } }], next_after: "" },
    ]) {
      fetch.mockResolvedValueOnce(Response.json(page));
      await expect(client.holds(r, signal)).rejects.toMatchObject(integrity);
    }
    fetch
      .mockResolvedValueOnce(Response.json({ items: first, next_after: cursor }))
      .mockResolvedValueOnce(Response.json({ items: first, next_after: cursor }));
    await expect(client.holds(r, signal)).rejects.toMatchObject(integrity);
    expect(fetch).toHaveBeenCalledTimes(6);
  });

  it("creates and releases by exact observation and preserves a released replay", async () => {
    const fetch = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(Response.json(hold))
      .mockResolvedValueOnce(Response.json(released))
      .mockResolvedValueOnce(Response.json(released));
    const row = { ...r, readiness: "ready", snippet: "private" };
    const create = () => client.hold(row, held.reason, hold.idempotency_key, signal);
    expect(await create()).toEqual(held);
    await client.release(r, held.id, signal);
    expect(await create()).toEqual({ ...held, released: true });
    expect(fetch.mock.calls.map(([url, init]) => [url, init?.method, init?.signal])).toEqual([
      [path, "POST", signal],
      [path + "/" + held.id + "/release", "POST", signal],
      [path, "POST", signal],
    ]);
    for (const index of [0, 2]) {
      const body = fetch.mock.calls[index]![1]?.body;
      if (typeof body !== "string") throw new Error("Expected a JSON string for hold creation");
      expect(JSON.parse(body)).toEqual({
        observation: r,
        reason: held.reason,
        idempotency_key: hold.idempotency_key,
      });
    }
  });

  it("refuses substituted acknowledgements and unconfirmed releases", async () => {
    const fetch = vi.spyOn(globalThis, "fetch");
    for (const change of [
      { idempotency_key: "different" },
      { reason: "different" },
      { observation: { ...r, path: "other.md" } },
      { released_at: "" },
      { hold_id: "" },
    ]) {
      fetch.mockResolvedValueOnce(Response.json({ ...hold, ...change }));
      await expect(client.hold(r, held.reason, hold.idempotency_key, signal)).rejects.toMatchObject(
        integrity,
      );
    }
    for (const reply of [
      hold,
      { ...released, hold_id: cursor },
      { ...released, observation: b.receipt },
    ]) {
      fetch.mockResolvedValueOnce(Response.json(reply));
      await expect(client.release(r, held.id, signal)).rejects.toMatchObject(integrity);
    }
  });

  it("passes through checkpoint refusal without retrying a privileged endpoint", async () => {
    const fetch = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        Response.json({ code: "memory_receipt_unavailable" }, { status: 409 }),
      );
    await expect(client.hold(r, held.reason, hold.idempotency_key, signal)).rejects.toMatchObject({
      status: 409,
      code: "memory_receipt_unavailable",
    });
    expect(fetch).toHaveBeenCalledOnce();
  });
});
