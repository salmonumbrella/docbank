import { parseMediaType } from "./query.js";
import type { Node } from "./generated/docbank.js";
import { maxPageSourceBytes } from "./pages.js";
import { maxMarkupSourceBytes } from "./pdfMarkup.js";
import type { SelectedSource } from "./selectedSource.js";

export function isMarkdown(source: Pick<SelectedSource, "mimeType" | "name">): boolean {
  const mime = parseMediaType(source.mimeType);
  return (
    mime === "text/markdown" ||
    mime === "text/x-markdown" ||
    (mime === "text/plain" && /\.(md|markdown)$/i.test(source.name))
  );
}

export function hasDocumentReader(source: Pick<SelectedSource, "mimeType" | "name">): boolean {
  return parseMediaType(source.mimeType) === "application/pdf" || isMarkdown(source);
}

// Both entry points require loaded live details before offering a mutation.
export function pdfRedactionAction(
  source: SelectedSource | undefined,
  node: Node | undefined,
  needsRefresh: boolean,
  available: boolean,
): { disabledReason: string } | undefined {
  if (
    !available ||
    !source ||
    source.kind !== "live" ||
    parseMediaType(source.mimeType) !== "application/pdf" ||
    !node ||
    node.id !== source.nodeID ||
    node.kind !== "file" ||
    node.trashed_at
  )
    return;
  return {
    disabledReason: needsRefresh
      ? "Refresh this view first"
      : source.size === 0
        ? "An empty PDF cannot be redacted"
        : source.size > maxPageSourceBytes
          ? "PDF redaction supports files up to 64 MiB"
          : "",
  };
}

// Fill and markup add a version to a live file, so they share redaction's
// preconditions, but reserve room for the appended update.
export function pdfMarkupAction(
  source: SelectedSource | undefined,
  node: Node | undefined,
  needsRefresh: boolean,
  channelReason: string,
): { disabledReason: string } | undefined {
  if (!pdfRedactionAction(source, node, needsRefresh, true) || !source) return;
  return {
    disabledReason: needsRefresh
      ? "Refresh this view first"
      : source.size === 0
        ? "An empty PDF cannot be edited"
        : source.size > maxMarkupSourceBytes
          ? "PDF editing supports files up to 56 MiB"
          : channelReason,
  };
}
