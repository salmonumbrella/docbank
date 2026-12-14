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

// The active scope supplies the collection, never a form field or a previous page.
export type DiscoveryRequest =
  | { kind: "query"; params: Omit<generated.QueryMemoryRequest, "collection_id"> }
  | { kind: "links"; params: Omit<generated.ListMemoryLinksRequest, "collection_id"> }
  | { kind: "inspect"; params: Omit<generated.InspectMemoryCitationsRequest, "collection_id"> }
  | { kind: "find"; params: Omit<generated.FindMemoryCitationsRequest, "collection_id"> };

export type DiscoveryResult =
  | { kind: "query"; report: generated.QueryMemoryReport }
  | { kind: "links"; report: generated.ListMemoryLinksReport }
  | { kind: "inspect"; report: generated.InspectMemoryCitationsReport }
  | { kind: "find"; report: generated.FindMemoryCitationsReport };

export interface MemoryClient {
  discover?(scope: Scope, request: DiscoveryRequest, signal: AbortSignal): Promise<DiscoveryResult>;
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
    discover(scope, request, signal) {
      return readDiscovery(session, scope, request, signal);
    },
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

function checkDiscoveryReceipt(scope: Scope, receipt: Receipt, lineage?: string) {
  checkScope(scope, receipt);
  if (lineage !== undefined) requireBinding(receipt.lineage_id === lineage);
  check(validReceipt(receipt));
}

function count(value: number) {
  return Number.isSafeInteger(value) && value >= 0;
}

function indexed(readiness: string | undefined) {
  return readiness === "ready" || readiness === "partial" || readiness === "pending";
}

function checkDiscoveryPage(
  scope: Scope,
  request: { cursor?: string; limit?: number },
  page: { collection_id: string; truncated: boolean; next_cursor?: string },
  rows: number,
) {
  requireBinding(page.collection_id === scope.c);
  check(
    rows <= (request.limit ?? 20) &&
      page.truncated === !!page.next_cursor &&
      (!page.next_cursor || (rows > 0 && page.next_cursor !== request.cursor)),
  );
}

function checkQuery(scope: Scope, q: generated.QueryMemoryRequest, r: generated.QueryMemoryReport) {
  const rows = r.items.length + r.suggestions.length + r.buckets.length;
  checkDiscoveryPage(scope, q, r, rows);
  requireBinding(r.mode === q.mode);
  check(
    r.coverage === "indexed" &&
      validTime(r.as_of) &&
      count(r.total) &&
      r.total >= r.items.length &&
      count(r.concepts) &&
      r.concepts <= r.total &&
      count(r.exact_total) &&
      r.exact_total <= r.total &&
      count(r.missing) &&
      r.missing <= r.total &&
      (q.mode === "path" || r.exact_total === 0) &&
      (q.fuzzy || !r.suggestions.length) &&
      (q.mode === "aggregate" ? !r.items.length : !r.buckets.length && !r.missing) &&
      (q.mode !== "count" || rows === 0),
  );
  for (const b of r.buckets) check(count(b.count) && b.count > 0 && b.count <= r.total);
  const folder = q.folder ? q.folder.replace(/\/$/, "") + "/" : "";
  const seen = new Set<string>();
  for (const item of [...r.items, ...r.suggestions]) {
    checkDiscoveryReceipt(scope, item);
    requireBinding((!q.path || item.path === q.path) && item.path.startsWith(folder));
    check(
      !seen.has(item.lineage_id) &&
        indexed(item.readiness) &&
        (!item.excerpt ||
          ((q.mode === "note" || q.mode === "body") &&
            typeof item.excerpt === "string" &&
            Array.from(item.excerpt).length <= 256)),
    );
    seen.add(item.lineage_id);
  }
}

function checkLinks(
  scope: Scope,
  q: generated.ListMemoryLinksRequest,
  r: generated.ListMemoryLinksReport,
) {
  checkDiscoveryPage(scope, q, r, r.items.length);
  requireBinding(
    r.direction === q.direction &&
      r.lineage_id === q.lineage_id &&
      r.status === q.status &&
      r.source_kind === q.source_kind,
  );
  check(r.population === "indexed" && count(r.occurrences) && r.occurrences >= r.items.length);
  const remaining = new Map<string, number>();
  let occurrences = 0;
  let lineages = 0;
  for (const group of r.by_source_kind) {
    check(
      ["note", "index", "log"].includes(group.source_kind) &&
        !remaining.has(group.source_kind) &&
        count(group.referring_lineages) &&
        count(group.occurrences) &&
        group.occurrences >= group.referring_lineages &&
        (group.occurrences === 0) === (group.referring_lineages === 0) &&
        (!q.source_kind || group.source_kind === q.source_kind || !group.occurrences) &&
        (group.source_kind !== "note" || group.referring_lineages === r.referring_notes),
    );
    remaining.set(group.source_kind, group.occurrences);
    occurrences += group.occurrences;
    lineages += group.referring_lineages;
  }
  check(remaining.size === 3 && occurrences === r.occurrences && lineages === r.referring_lineages);
  for (const link of r.items) {
    checkDiscoveryReceipt(scope, link.source, q.direction === "from" ? q.lineage_id : undefined);
    const available = remaining.get(link.source_kind) ?? 0;
    check(available > 0 && indexed(link.source_readiness));
    remaining.set(link.source_kind, available - 1);
    requireBinding(
      (!q.status || q.status === link.status) &&
        (!q.source_kind || q.source_kind === link.source_kind),
    );
    check(
      count(link.start) &&
        count(link.end) &&
        link.start < link.end &&
        link.end <= link.source.size &&
        (!link.editorial_date || link.source_kind === "log"),
    );
    if (link.status === "resolved") {
      check(
        q.direction !== "broken" &&
          !!link.target &&
          !!link.resolution &&
          indexed(link.target_readiness),
      );
      checkDiscoveryReceipt(scope, link.target, q.direction === "to" ? q.lineage_id : undefined);
      check(
        !link.okf_edge ||
          (link.kind !== "wikilink" && link.resolution === "exact" && link.okf_kind === "concept"),
      );
    } else {
      check(
        (link.status === "ambiguous" || link.status === "unresolved") &&
          q.direction !== "to" &&
          !link.target &&
          !link.target_readiness &&
          !link.resolution &&
          !link.okf_edge,
      );
    }
  }
}

function checkLabel(label: generated.MemoryCitationLabel, size: number) {
  check(!!label.label && label.count > 0 && label.count === label.spans.length);
  const length = new TextEncoder().encode(label.label).length + 3;
  let end = 0;
  for (const span of label.spans) {
    check(
      count(span.start) &&
        span.start >= end &&
        span.end - span.start === length &&
        span.end <= size,
    );
    end = span.end;
  }
  const slots = label.source_indices;
  check(slots.every((slot, i) => count(slot) && slot < 4096 && (!i || slot > slots[i - 1]!)));
  if (label.status === "matched") check(slots.length === 1 && !!label.resource?.trim());
  else
    check(
      !label.resource &&
        ((label.status === "ambiguous" && slots.length > 1) ||
          (label.status === "unmatched" && !slots.length) ||
          (label.status === "invalid_resource" && slots.length === 1)),
    );
}

function checkInspection(scope: Scope, lineage: string, r: generated.InspectMemoryCitationsReport) {
  requireBinding(r.collection_id === scope.c && r.lineage_id === lineage);
  checkDiscoveryReceipt(scope, r.observation, lineage);
  check(r.support === "Support unchecked" && !!r.syntax);
  check(
    indexed(r.readiness) || r.readiness === "not_indexed" || r.readiness === "retrieval_excluded",
  );
  const indices = new Map<string, number[]>();
  for (const [index, source] of r.sources.entries()) {
    if (!source.id) continue;
    const slots = indices.get(source.id) ?? [];
    slots.push(index);
    indices.set(source.id, slots);
  }
  for (const index of [...r.shape_errors, ...r.unkeyed_indices])
    check(count(index) && index < r.sources.length);
  for (const label of r.labels) {
    checkLabel(label, r.observation.size);
    const slots = indices.get(label.label) ?? [];
    check(
      slots.length === label.source_indices.length &&
        slots.every((slot, i) => slot === label.source_indices[i]),
    );
    if (slots.length === 1) check((label.resource ?? "") === r.sources[slots[0]!]!.resource);
  }
}

function checkCiting(
  scope: Scope,
  q: generated.FindMemoryCitationsRequest,
  r: generated.FindMemoryCitationsReport,
) {
  checkDiscoveryPage(scope, q, r, r.items.length + r.diagnostics.length);
  requireBinding(r.resource === q.resource);
  check(
    r.support === "Support unchecked" &&
      r.complete === (r.reasons.length === 0) &&
      r.reasons.every((reason) =>
        ["unavailable", "limit", "malformed_frontmatter"].includes(reason),
      ) &&
      (r.complete
        ? r.total != null && count(r.total) && r.total >= r.items.length
        : r.total === undefined),
  );
  for (const row of [...r.items, ...r.diagnostics]) {
    checkDiscoveryReceipt(scope, row);
    check(!/(^|\/)(index|log)\.md$/.test(row.path));
    check(
      indexed(row.readiness)
        ? !row.reason
        : (row.readiness === "not_indexed" || row.readiness === "retrieval_excluded") &&
            row.reason === row.readiness,
    );
  }
  const seen = new Set<string>();
  for (const item of r.items) {
    check(!seen.has(item.lineage_id));
    seen.add(item.lineage_id);
    let occurrences = 0;
    for (const label of item.labels) {
      checkLabel(label, item.size);
      requireBinding(label.status === "matched" && label.resource === q.resource);
      occurrences += label.count;
    }
    check(occurrences > 0 && item.count === occurrences);
  }
  for (const diagnostic of r.diagnostics) {
    check(diagnostic.status !== "matched");
    checkLabel(diagnostic, diagnostic.size);
  }
}

async function readDiscovery(
  session: string,
  scope: Scope,
  request: DiscoveryRequest,
  signal: AbortSignal,
): Promise<DiscoveryResult> {
  const body = { ...request.params, collection_id: scope.c };
  if (new TextEncoder().encode(JSON.stringify(body)).length > 16 << 10)
    throw new APIError("Discovery request too large", 413, "memory_limit");
  // Empty pages and totals carry no observation from which to check the vault.
  await verifyVault(scope, session, signal);
  const options = { session, signal, cache: "no-store", responseLimit: 1 << 20 } as const;
  const { kind, params } = request;
  switch (kind) {
    case "query": {
      const q = { ...params, collection_id: scope.c };
      const report = await generated.queryMemory(q, options);
      signal.throwIfAborted();
      checkQuery(scope, q, report);
      return { kind, report };
    }
    case "links": {
      const q = { ...params, collection_id: scope.c };
      const report = await generated.listMemoryLinks(q, options);
      signal.throwIfAborted();
      checkLinks(scope, q, report);
      return { kind, report };
    }
    case "inspect": {
      const q = { ...params, collection_id: scope.c };
      const report = await generated.inspectMemoryCitations(q, options);
      signal.throwIfAborted();
      checkInspection(scope, q.lineage_id, report);
      return { kind, report };
    }
    case "find": {
      const q = { ...params, collection_id: scope.c };
      const report = await generated.findMemoryCitations(q, options);
      signal.throwIfAborted();
      checkCiting(scope, q, report);
      return { kind, report };
    }
  }
}
