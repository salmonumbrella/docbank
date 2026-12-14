import { uuidV4Pattern } from "./query.js";

export type Scope = { v: string; c: string };
export type Current = Scope & { kind: "current"; l: string };
export type Exact = Scope & { kind: "exact"; l: string; n: number; id: string; at?: string };
export type Target = Current | Exact;
export type Selection = { kind: "home" } | ({ kind: "list" } & Scope) | Target;

function validIdentifier(value: string | null): value is string {
  return !!value?.trim() && !/\p{Cc}/u.test(value);
}

function validObservation(value: string): boolean {
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.\d{1,9})?Z$/.exec(value);
  if (!match) return false;
  // Check calendar rollover at whole seconds. Keep the receipt's original fraction.
  const date = new Date(match[1] + "Z");
  return Number.isFinite(date.getTime()) && date.toISOString() === match[1] + ".000Z";
}

export function parseMemory(hash: string): Selection | "invalid" {
  const raw = hash.replace(/^#/, "");
  if (!raw) return { kind: "home" };
  // URLSearchParams accepts malformed escapes and replaces invalid UTF-8.
  // Neither should change the identity we ask the daemon to resolve.
  try {
    decodeURIComponent(raw);
  } catch {
    return "invalid";
  }
  const params = new URLSearchParams(raw);
  const kind = params.get("kind");
  const v = params.get("v");
  const c = params.get("c");
  const l = params.get("l");
  if (!validIdentifier(v) || !validIdentifier(c)) return "invalid";
  // Each required field must be present. Counting entries also rules out
  // duplicate selectors and unrelated fragments, including Documents links.
  if (kind === "list" && params.size === 3) return { kind, v, c };
  if (!validIdentifier(l)) return "invalid";
  if (kind === "current" && params.size === 4) return { kind, v, c, l };
  const node = params.get("n") ?? "";
  const n = Number(node);
  const id = params.get("id");
  const at = params.get("at");
  if (
    kind !== "exact" ||
    params.size !== (at === null ? 6 : 7) ||
    !/^[1-9]\d*$/.test(node) ||
    !Number.isSafeInteger(n) ||
    !id ||
    !uuidV4Pattern.test(id) ||
    (at !== null && !validObservation(at))
  )
    return "invalid";
  return { kind, v, c, l, n, id, ...(at === null ? {} : { at }) };
}

// Return an app-relative path. Navigation and copied links apply webURL once.
export function memoryPath(selection: Selection): string {
  if (selection.kind === "home") return "/memory";
  const params = new URLSearchParams({ kind: selection.kind, v: selection.v, c: selection.c });
  if (selection.kind !== "list") params.set("l", selection.l);
  if (selection.kind === "exact") {
    params.set("n", String(selection.n));
    params.set("id", selection.id);
    if (selection.at !== undefined) params.set("at", selection.at);
  }
  return `/memory#${params}`;
}
