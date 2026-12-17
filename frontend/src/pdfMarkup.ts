import { APIError } from "./api-transport.js";
import type { Node } from "./generated/docbank.js";
import { maxPageSourceBytes } from "./pages.js";

// A saved edit grows the file, and the reader opens at most 64 MiB. Leaving
// room means the result of a save can always be opened and edited again.
export const maxMarkupSourceBytes = 56 * 1024 * 1024;
export const maxMarkupResultBytes = maxPageSourceBytes;
const maxNameBytes = 255;

export type MarkupProblem = "not_incremental" | "too_large";

// Every save, a copy included, must append to the exact bytes the reader showed.
export function markupSaveProblem(original: Uint8Array, saved: Uint8Array): MarkupProblem | "" {
  if (saved.length > maxMarkupResultBytes) return "too_large";
  if (saved.length <= original.length) return "not_incremental";
  for (let index = 0; index < original.length; index++)
    if (saved[index] !== original[index]) return "not_incremental";
  return "";
}

export function markupCopyName(name: string): string {
  const stem = name.replace(/\.pdf$/i, "") || "Document";
  return `${Array.from(stem).slice(0, 200).join("")} (filled).pdf`;
}

export function markupNameError(name: string): string {
  const trimmed = name.trim();
  if (!trimmed) return "Enter a file name.";
  if (trimmed === "." || trimmed === "..") return "A file name cannot be . or ..";
  if (/[/\\]/.test(trimmed)) return "A file name cannot contain slashes.";
  if (trimmed.includes("\0")) return "A file name cannot contain a null character.";
  if (new TextEncoder().encode(trimmed.normalize("NFC")).length > maxNameBytes)
    return "That file name is too long.";
  return "";
}

export type MarkupFailure =
  | { kind: "conflict" }
  | { kind: "signed" }
  | { kind: "cannot"; tooLarge: boolean }
  | { kind: "error"; message: string };

export function markupFailure(cause: unknown): MarkupFailure {
  if (cause instanceof APIError) {
    if (cause.status === 412 && cause.code === "stale_revision") return { kind: "conflict" };
    if (cause.status === 409 && cause.code === "signature_fields") return { kind: "signed" };
    if (cause.status === 422 && (cause.code === "not_incremental" || cause.code === "too_large"))
      return { kind: "cannot", tooLarge: cause.code === "too_large" };
  }
  return { kind: "error", message: cause instanceof Error ? cause.message : String(cause) };
}

export function isAbort(cause: unknown): boolean {
  return cause instanceof DOMException && cause.name === "AbortError";
}

// What a saved edit tells the app to reload.
export type MarkupResult =
  | { kind: "version"; node: Node }
  | { kind: "copy"; node: Node }
  | { kind: "refresh" };
