import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, render, screen, within } from "@testing-library/svelte";
import { difference } from "./memoryDifference.js";
import MemoryDifference from "./MemoryDifference.svelte";
import { fixture } from "./memory-test-fixtures.js";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("shows removed then added lines using original line numbers", () => {
  const { a, b } = fixture();
  expect(difference(a, b)).toEqual([
    { kind: "removed", line: 1, text: "Restore A" },
    { kind: "added", line: 1, text: "Restore B" },
  ]);
  expect(difference(a, { ...b, complete: false })).toBe("incomplete");
  expect(difference({ ...a, complete: false }, b)).toBe("incomplete");
});

it("deletes first on a repeated-line tie and preserves the exact terminators", () => {
  const { a, b } = fixture();
  expect(difference({ ...a, text: "A\nB\nA\n" }, { ...b, text: "B\nA\nB\n" })).toEqual([
    { kind: "removed", line: 1, text: "A\n" },
    { kind: "added", line: 3, text: "B\n" },
  ]);
  expect(difference({ ...a, text: "keep\n\r\nend\n" }, { ...b, text: "keep\n\nend" })).toEqual([
    { kind: "removed", line: 2, text: "\r\n" },
    { kind: "removed", line: 3, text: "end\n" },
    { kind: "added", line: 2, text: "\n" },
    { kind: "added", line: 3, text: "end" },
  ]);
  expect(difference({ ...a, text: "" }, { ...b, text: "\n" })).toEqual([
    { kind: "added", line: 1, text: "\n" },
  ]);
});

it("bounds UTF-8 bytes per side and includes the border in the cell budget", () => {
  const { a, b } = fixture();
  const full = "😀".repeat(65536);
  expect(difference({ ...a, text: full }, { ...b, text: full })).toEqual([]);
  expect(difference({ ...a, text: full + "x" }, b)).toBe("limit");
  expect(difference(a, { ...b, text: full + "x" })).toBe("limit");
  const lines = "x\n".repeat(499);
  expect(difference({ ...a, text: lines }, { ...b, text: lines })).toEqual([]);
  expect(difference({ ...a, text: lines }, { ...b, text: lines + "\n" })).toBe("limit");
});

it("shows both frozen identities on identical bytes", () => {
  const { a, b } = fixture();
  const after = {
    ...b,
    text: a.text,
    receipt: { ...b.receipt, path: "later.md", sha256: a.receipt.sha256 },
  };
  render(MemoryDifference, { before: a, after });
  const region = within(screen.getByRole("region", { name: "Differences" }));
  expect(region.getByText("No byte changes")).toBeTruthy();
  for (const { receipt } of [a, after]) {
    expect(region.getByText(receipt.content_version_id)).toBeTruthy();
    expect(region.getByText(receipt.path)).toBeTruthy();
    expect(region.getByText(receipt.observed_at)).toBeTruthy();
  }
});

it("prints labels and invisible changes without interpreting Markdown as HTML", () => {
  const { a, b } = fixture();
  render(MemoryDifference, { before: { ...a, text: "<img>\r\n" }, after: { ...b, text: "<img>" } });
  expect(screen.getAllByText("<img>")).toHaveLength(2);
  expect(document.querySelector("img")).toBeNull();
  for (const label of ["Removed", "Added", "CRLF", "No final newline"])
    expect(screen.getByText(label)).toBeTruthy();
});

it("explains partial and oversized comparisons without displaying a misleading diff", async () => {
  const { a, b } = fixture();
  const view = render(MemoryDifference, { before: a, after: { ...b, complete: false } });
  expect(screen.getByText(/incomplete/i)).toBeTruthy();
  await view.rerender({ before: a, after: { ...b, text: "x".repeat(262145) } });
  expect(screen.getByText(/256 KiB/)).toBeTruthy();
  expect(screen.queryByText("Removed")).toBeNull();
});
