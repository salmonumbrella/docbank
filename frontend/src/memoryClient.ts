import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { APIError } from "./api-transport.js";
import { timestampComparable } from "./format.js";
import { uuidV4Pattern } from "./query.js";
import * as generated from "./generated/docbank.js";
import type { Scope, Current, Exact, Target } from "./memoryRoute.js";

export type Receipt = generated.MemoryObservation;
type ReadPage = Awaited<ReturnType<typeof generated.readMemory>>;
export interface Page {
  rows: (Receipt & { readiness: string; snippet?: string; okf?: ReadPage["okf"] })[];
  total: number;
  next?: string;
  complete_as_of: string;
  capture_mode: string;
}
export type HistoryFilter = { path: string } | { lineage_id: string };
export interface HistoryRow {
  observation: Receipt;
  checkpoints: string[];
  same_path_unproven?: Receipt;
}
export interface HistoryPage {
  rows: HistoryRow[];
  next?: string;
}
export interface Heading {
  label: string;
  start: number;
  end: number;
  truncated?: boolean;
}
export interface Reading {
  receipt: Receipt;
  okf?: ReadPage["okf"];
  text: string;
  complete: boolean;
  outline: Heading[];
  indexing: { lexical: string };
  is_current: boolean;
}
export interface Hold {
  id: string;
  owner: string;
  reason: string;
  released?: boolean;
}

export interface MemoryClient {
  collections(signal: AbortSignal): Promise<Scope[]>;
  page(scope: Scope, q: string, cursor: string | undefined, signal: AbortSignal): Promise<Page>;
  history(
    scope: Scope,
    filter: HistoryFilter,
    cursor: string | undefined,
    signal: AbortSignal,
  ): Promise<HistoryPage>;
  read(target: Target, signal: AbortSignal, headingStart?: number): Promise<Reading>;
  identify(scope: Scope, node: number, id: string, signal: AbortSignal): Promise<Exact>;
  holds(r: Receipt, signal: AbortSignal): Promise<{ matches: Hold[]; otherProtection: boolean }>;
  hold(r: Receipt, reason: string, key: string, signal: AbortSignal): Promise<Hold>;
  release(r: Receipt, id: string, signal: AbortSignal): Promise<void>;
}

function scopeOf(r: Pick<Receipt, "vault_id" | "collection_id">): Scope {
  return { v: r.vault_id, c: r.collection_id };
}

// A source row may also carry snippets or other transport fields. A reference
// and a strict hold request must contain only the accepted observation.
export function receiptFields(r: Receipt): Receipt {
  return {
    vault_id: r.vault_id,
    collection_id: r.collection_id,
    lineage_id: r.lineage_id,
    path: r.path,
    node_id: r.node_id,
    content_version_id: r.content_version_id,
    sha256: r.sha256,
    size: r.size,
    observed_at: r.observed_at,
  };
}

export function current(r: Receipt): Current {
  return { kind: "current", ...scopeOf(r), l: r.lineage_id };
}

export function exact(r: Receipt): Exact {
  return {
    kind: "exact",
    ...scopeOf(r),
    l: r.lineage_id,
    n: r.node_id,
    id: r.content_version_id,
    at: r.observed_at,
  };
}

function requireBinding(valid: boolean): asserts valid {
  if (!valid) throw new APIError("Memory observation unavailable", 404, "memory_unavailable");
}

function check(valid: boolean): asserts valid {
  if (!valid) throw new APIError("Invalid Memory response", 500, "memory_integrity");
}

function checkScope(scope: Scope, r: Receipt) {
  requireBinding(r.vault_id === scope.v && r.collection_id === scope.c);
}

function sameReceipt(a: Receipt, b: Receipt) {
  return (
    a.vault_id === b.vault_id &&
    a.collection_id === b.collection_id &&
    a.lineage_id === b.lineage_id &&
    a.path === b.path &&
    a.node_id === b.node_id &&
    a.content_version_id === b.content_version_id &&
    a.observed_at === b.observed_at &&
    a.sha256 === b.sha256 &&
    a.size === b.size
  );
}

function validTime(s: string) {
  return (
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(s) && Number.isFinite(Date.parse(s))
  );
}

function validReceipt(r: Receipt) {
  return (
    !!r.lineage_id?.trim() &&
    !!r.path?.trim() &&
    uuidV4Pattern.test(r.content_version_id) &&
    Number.isSafeInteger(r.node_id) &&
    r.node_id > 0 &&
    validTime(r.observed_at) &&
    Number.isSafeInteger(r.size) &&
    r.size >= 0 &&
    /^[a-f0-9]{64}$/.test(r.sha256)
  );
}

function selection(t: Target) {
  const live = { collection_id: t.c, lineage_id: t.l };
  return t.kind === "current"
    ? live
    : {
        ...live,
        content_version_id: t.id,
        ...(t.at === undefined ? {} : { observed_at: t.at }),
      };
}

async function verifyVault(scope: Scope, session: string, signal: AbortSignal) {
  const { vault_id } = await generated.auditStatus({}, { session, signal });
  signal.throwIfAborted();
  requireBinding(vault_id === scope.v);
}

const maxBytes = 65536;

function verifyFirstPage(page: ReadPage, t: Target) {
  const r: Receipt = page.observation;
  checkScope(t, r);
  if (t.kind === "exact") {
    requireBinding(
      page.selection === "historical" &&
        r.node_id === t.n &&
        r.content_version_id === t.id &&
        r.lineage_id === t.l &&
        (t.at === undefined || r.observed_at === t.at),
    );
  } else if (page.selection !== "current" || !page.is_current || r.lineage_id !== t.l) {
    throw new APIError("Live note could not be established", 409, "memory_stale");
  }
  check(validReceipt(r) && typeof page.is_current === "boolean" && !!page.indexing?.lexical);
  if (r.size > 4 * 1024 * 1024)
    throw new APIError("Memory source exceeds the read limit", 422, "memory_limit");
  return receiptFields(r);
}

// A section offset counts bytes from section_start. start and end are absolute.
function pageBytes(p: ReadPage, offset: number, sectionStart: number, sectionEnd: number) {
  check(
    p.section_start === sectionStart &&
      p.section_end === sectionEnd &&
      Number.isSafeInteger(sectionEnd) &&
      sectionEnd <= p.observation.size &&
      p.offset === offset &&
      p.start === sectionStart + offset &&
      Number.isSafeInteger(p.end) &&
      p.end >= p.start &&
      p.end <= sectionEnd &&
      p.end - p.start <= maxBytes,
  );
  check(
    p.complete === (p.end === sectionEnd) &&
      (p.complete
        ? p.next_offset === undefined
        : p.end > p.start && p.next_offset === p.end - sectionStart),
  );
  const length = p.end - p.start;
  check(typeof p.data_base64 === "string" && p.data_base64.length === 4 * Math.ceil(length / 3));
  let raw: string;
  try {
    raw = atob(p.data_base64);
  } catch {
    throw new APIError("Invalid Memory encoding", 500, "memory_integrity");
  }
  check(raw.length === length && btoa(raw) === p.data_base64);
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

async function readOutline(r: Receipt, session: string, signal: AbortSignal): Promise<Heading[]> {
  const result: Heading[] = [];
  let total = 0;
  try {
    for (;;) {
      const offset = result.length;
      const page = await generated.getMemoryOutline(
        { ...selection(exact(r)), offset },
        { session, signal },
      );
      signal.throwIfAborted();
      if (offset === 0) total = page.total;
      check(
        page.selection === "historical" &&
          sameReceipt(page.observation, r) &&
          page.offset === offset &&
          total === page.total &&
          Number.isSafeInteger(total) &&
          total <= 4096 &&
          page.headings.length <= 50,
      );
      for (const h of page.headings) {
        check(
          Number.isSafeInteger(h.start) &&
            Number.isSafeInteger(h.end) &&
            h.start > (result.at(-1)?.start ?? -1) &&
            h.start < h.end &&
            h.end <= r.size &&
            typeof h.title_markdown === "string",
        );
        result.push({
          label: h.title_markdown,
          start: h.start,
          end: h.end,
          ...(h.title_truncated ? { truncated: true } : {}),
        });
      }
      if (page.complete) {
        check(result.length === total && page.next_offset === undefined);
        return result;
      }
      check(result.length > offset && result.length < total && page.next_offset === result.length);
    }
  } catch (cause) {
    // Navigation is optional. Never retain the text across a denial or cancellation.
    signal.throwIfAborted();
    if (cause instanceof APIError && [401, 403, 404].includes(cause.status)) throw cause;
    return [];
  }
}

async function readNote(
  session: string,
  t: Target,
  signal: AbortSignal,
  headingStart?: number,
): Promise<Reading> {
  if (t.kind === "exact") await verifyVault(t, session, signal);
  const request = (target: Target, offset: number) =>
    generated.readMemory(
      {
        ...selection(target),
        offset,
        max_bytes: maxBytes,
        ...(headingStart === undefined ? {} : { heading_start: headingStart }),
      },
      { session, signal },
    );
  const first = await request(t, 0);
  signal.throwIfAborted();
  const receipt = verifyFirstPage(first, t);
  const start = headingStart ?? 0;
  const end = headingStart === undefined ? receipt.size : first.section_end;
  check(Number.isSafeInteger(start) && start >= 0 && (headingStart === undefined || end > start));
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  const digest = headingStart === undefined ? sha256.create() : undefined;
  let text = "";
  let page = first;
  let offset = 0;
  for (;;) {
    const bytes = pageBytes(page, offset, start, end);
    digest?.update(bytes);
    try {
      text += decoder.decode(bytes, { stream: !page.complete });
    } catch {
      throw new APIError("Invalid Memory text", 500, "memory_integrity");
    }
    if (page.complete) break;
    offset = page.end - start;
    page = await request(exact(receipt), offset);
    signal.throwIfAborted();
    check(page.selection === "historical" && sameReceipt(receipt, page.observation));
  }
  if (digest) check(bytesToHex(digest.digest()) === receipt.sha256);
  const outline = await readOutline(receipt, session, signal);
  return {
    receipt,
    text,
    complete: true,
    outline,
    // Continuations are historical even when the opening assessment was live.
    okf: first.okf,
    indexing: first.indexing,
    is_current: first.is_current,
  };
}

function checkHold(h: generated.MemoryHold, r: Receipt) {
  const o = h.observation;
  check(
    o.vault_id === r.vault_id &&
      o.collection_id === r.collection_id &&
      validReceipt(o) &&
      uuidV4Pattern.test(h.hold_id) &&
      !!h.owner &&
      !!h.reason &&
      !!h.idempotency_key &&
      validTime(h.created_at) &&
      (h.released_at === undefined ||
        (validTime(h.released_at) &&
          timestampComparable(h.released_at) >= timestampComparable(h.created_at))),
  );
}

function holdDetails(h: generated.MemoryHold): Hold {
  return {
    id: h.hold_id,
    owner: h.owner,
    reason: h.reason,
    ...(h.released_at ? { released: true } : {}),
  };
}

export function memoryClient(session: string): MemoryClient {
  return {
    async collections(signal) {
      const { items } = await generated.listMemoryCollections({ session, signal });
      return items.map(scopeOf);
    },
    async page(scope, q, cursor, signal) {
      const query = {
        limit: 20,
        ...(q.trim() ? { q: q.trim() } : {}),
        ...(cursor ? { cursor } : {}),
      };
      const { items, total, next, complete_as_of, capture_mode } =
        await generated.listMemorySources(scope.c, query, { session, signal });
      for (const row of items) {
        checkScope(scope, row);
        check(validReceipt(row));
      }
      check(
        Number.isSafeInteger(total) &&
          total >= items.length &&
          validTime(complete_as_of) &&
          !!capture_mode &&
          (!next || next !== cursor),
      );
      return { rows: items, total, next, complete_as_of, capture_mode };
    },
    async history(scope, filter, cursor, signal) {
      const { items, next_cursor } = await generated.listMemoryHistory(
        {
          collection_id: scope.c,
          ...filter,
          limit: 20,
          ...(cursor ? { cursor } : {}),
        },
        { session, signal },
      );
      check(!next_cursor || next_cursor !== cursor);
      const rows: HistoryRow[] = [];
      for (const { observation, checkpoint_times, same_path_unproven: candidate } of items) {
        checkScope(scope, observation);
        requireBinding(
          "path" in filter
            ? observation.path === filter.path
            : observation.lineage_id === filter.lineage_id,
        );
        const checkpoints = checkpoint_times ?? [];
        check(validReceipt(observation) && checkpoints.every(validTime));
        const row: HistoryRow = { observation: receiptFields(observation), checkpoints };
        if (
          candidate &&
          candidate.vault_id === scope.v &&
          candidate.collection_id === scope.c &&
          candidate.path === observation.path &&
          candidate.lineage_id !== observation.lineage_id &&
          validReceipt(candidate)
        ) {
          row.same_path_unproven = receiptFields(candidate);
        }
        rows.push(row);
      }
      return { rows, next: next_cursor };
    },
    read(target, signal, headingStart) {
      return readNote(session, target, signal, headingStart);
    },
    async identify(scope, node, id, signal) {
      await verifyVault(scope, session, signal);
      const first = await generated.readMemory(
        { collection_id: scope.c, content_version_id: id, offset: 0, max_bytes: maxBytes },
        { session, signal },
      );
      signal.throwIfAborted();
      const receipt = verifyFirstPage(first, {
        kind: "exact",
        v: scope.v,
        c: scope.c,
        l: first.observation.lineage_id,
        n: node,
        id,
      });
      pageBytes(first, 0, 0, receipt.size);
      return exact(receipt);
    },
    async holds(r, signal) {
      const matches: Hold[] = [];
      let otherProtection = false;
      let after = "";
      const limit = 100;
      for (;;) {
        const { items, next_after } = await generated.listMemoryHolds(
          r.collection_id,
          { limit, ...(after ? { after } : {}) },
          { session, signal },
        );
        signal.throwIfAborted();
        check(Array.isArray(items) && items.length <= limit);
        for (const h of items) {
          checkHold(h, r);
          check(h.hold_id > after);
          after = h.hold_id;
          if (h.released_at || h.observation.content_version_id !== r.content_version_id) continue;
          if (sameReceipt(h.observation, r)) matches.push(holdDetails(h));
          else otherProtection = true;
        }
        // P02 returns the last ID on every full page, even the final one.
        check(next_after === (items.length === limit ? after : ""));
        if (!next_after) return { matches, otherProtection };
      }
    },
    async hold(r, reason, key, signal) {
      const h = await generated.createMemoryHold(
        r.collection_id,
        { observation: receiptFields(r), reason, idempotency_key: key },
        { session, signal },
      );
      checkHold(h, r);
      check(h.idempotency_key === key && h.reason === reason && sameReceipt(h.observation, r));
      return holdDetails(h);
    },
    async release(r, id, signal) {
      const h = await generated.releaseMemoryHold(r.collection_id, id, { session, signal });
      checkHold(h, r);
      check(h.hold_id === id && h.released_at !== undefined && sameReceipt(h.observation, r));
    },
  };
}
