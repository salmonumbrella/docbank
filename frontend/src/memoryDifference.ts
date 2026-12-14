import type { Reading } from "./memoryClient.js";

export type Change = { kind: "removed" | "added"; line: number; text: string };

const maxBytes = 256 * 1024;
const maxCells = 250_000;

function oversized(text: string) {
  return text.length > maxBytes || new TextEncoder().encode(text).length > maxBytes;
}

// Count before splitting so a file of blank lines cannot allocate a large table.
function lineCount(text: string) {
  let lines = 0;
  for (let i = 0; i < text.length; i++) {
    if (text[i] === "\r") {
      if (text[i + 1] === "\n") i++;
      lines++;
    } else if (text[i] === "\n") lines++;
  }
  return lines + (text && !/[\r\n]$/.test(text) ? 1 : 0);
}

function lines(text: string): string[] {
  return text.match(/[^\r\n]*(?:\r\n?|\n)|[^\r\n]+$/g) ?? [];
}

export function difference(before: Reading, after: Reading): Change[] | "incomplete" | "limit" {
  if (!before.complete || !after.complete) return "incomplete";
  if (oversized(before.text) || oversized(after.text)) return "limit";
  const rows = lineCount(before.text) + 1;
  const cols = lineCount(after.text) + 1;
  if (rows * cols > maxCells) return "limit";

  const a = lines(before.text);
  const b = lines(after.text);
  // LCS length for each pair of suffixes, including the empty borders.
  const lengths = new Uint32Array(rows * cols);
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      const k = i * cols + j;
      lengths[k] =
        a[i] === b[j] ? lengths[k + cols + 1]! + 1 : Math.max(lengths[k + cols]!, lengths[k + 1]!);
    }
  }
  const changes: Change[] = [];
  let i = 0,
    j = 0;
  while (i < a.length || j < b.length) {
    const k = i * cols + j;
    if (a[i] === b[j]) {
      i++;
      j++;
    } else if (j === b.length || (i < a.length && lengths[k + cols]! >= lengths[k + 1]!)) {
      changes.push({ kind: "removed", line: i + 1, text: a[i]! });
      i++;
    } else {
      changes.push({ kind: "added", line: j + 1, text: b[j]! });
      j++;
    }
  }
  return changes;
}
