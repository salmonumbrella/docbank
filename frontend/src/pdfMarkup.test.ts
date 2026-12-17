import { expect, it } from "vite-plus/test";
import { APIError } from "./api-transport.js";
import { pdfMarkupAction } from "./documentReader.js";
import {
  markupCopyName,
  markupFailure,
  markupNameError,
  markupSaveProblem,
  maxMarkupResultBytes,
  maxMarkupSourceBytes,
} from "./pdfMarkup.js";
import type { Node } from "./generated/docbank.js";
import type { SelectedSource } from "./selectedSource.js";

const bytes = (text: string) => new TextEncoder().encode(text);

it("accepts only a result that grows from the exact original bytes", () => {
  const original = bytes("%PDF-1.7\nbody\n");
  expect(markupSaveProblem(original, bytes("%PDF-1.7\nbody\nupdate"))).toBe("");
  expect(markupSaveProblem(original, original)).toBe("not_incremental");
  expect(markupSaveProblem(original, bytes("%PDF-1.7\nbody"))).toBe("not_incremental");
  // Same length plus more, but one earlier byte differs.
  expect(markupSaveProblem(original, bytes("%PDF-1.7\nbodY\nupdate"))).toBe("not_incremental");
});

it("refuses a result the reader could not open again", () => {
  const original = bytes("%PDF");
  const big = { length: maxMarkupResultBytes + 1 } as Uint8Array;
  expect(markupSaveProblem(original, big)).toBe("too_large");
  expect(maxMarkupSourceBytes).toBeLessThan(maxMarkupResultBytes);
});

it("names copies and rejects unusable names", () => {
  expect(markupCopyName("Form.pdf")).toBe("Form (filled).pdf");
  expect(markupCopyName("form.PDF")).toBe("form (filled).pdf");
  expect(markupCopyName("notes")).toBe("notes (filled).pdf");
  expect(markupNameError("Form (filled).pdf")).toBe("");
  expect(markupNameError("  ")).not.toBe("");
  expect(markupNameError("a/b.pdf")).not.toBe("");
  expect(markupNameError("a/b.pdf")).toBe("A file name cannot contain slashes.");
  expect(markupNameError("a\\b.pdf")).toBe("A file name cannot contain slashes.");
  // Neither contains a slash, so the message must not claim one.
  expect(markupNameError(".")).toBe("A file name cannot be . or ..");
  expect(markupNameError(" .. ")).toBe("A file name cannot be . or ..");
  expect(markupNameError("a\0b.pdf")).toBe("A file name cannot contain a null character.");
  expect(markupNameError("é".repeat(200))).not.toBe("");
});

it("maps save failures to what the person can do next", () => {
  expect(markupFailure(new APIError("x", 412, "stale_revision"))).toEqual({ kind: "conflict" });
  expect(markupFailure(new APIError("x", 409, "signature_fields"))).toEqual({ kind: "signed" });
  expect(markupFailure(new APIError("x", 422, "not_incremental"))).toEqual({
    kind: "cannot",
    tooLarge: false,
  });
  expect(markupFailure(new APIError("x", 422, "too_large"))).toEqual({
    kind: "cannot",
    tooLarge: true,
  });
  expect(markupFailure(new APIError("busy", 409, "other"))).toEqual({
    kind: "error",
    message: "busy",
  });
});

const source = {
  kind: "live",
  nodeID: 7,
  mimeType: "application/pdf",
  size: 1000,
} as SelectedSource;
const file = { id: 7, kind: "file" } as Node;

it("offers markup only for a live, loaded PDF within the size reserve", () => {
  expect(pdfMarkupAction(source, file, false, "")).toEqual({ disabledReason: "" });
  expect(pdfMarkupAction(source, file, true, "")?.disabledReason).toBe("Refresh this view first");
  expect(pdfMarkupAction(source, file, false, "Connecting upload channel")?.disabledReason).toBe(
    "Connecting upload channel",
  );
  expect(
    pdfMarkupAction({ ...source, size: maxMarkupSourceBytes + 1 }, file, false, "")?.disabledReason,
  ).toBe("PDF editing supports files up to 56 MiB");
  expect(pdfMarkupAction({ ...source, size: 0 }, file, false, "")?.disabledReason).toBe(
    "An empty PDF cannot be edited",
  );
  expect(pdfMarkupAction({ ...source, kind: "snapshot" } as SelectedSource, file, false, "")).toBe(
    undefined,
  );
  expect(pdfMarkupAction(source, { ...file, trashed_at: "2026-01-01T00:00:00Z" }, false, "")).toBe(
    undefined,
  );
  expect(pdfMarkupAction(source, undefined, false, "")).toBeUndefined();
});
