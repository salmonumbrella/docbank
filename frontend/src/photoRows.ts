import type {
  PhotoBrowsePage,
  PhotoBrowseRow as WirePhotoBrowseRow,
  PhotoMapRow,
  PhotoStack,
  PhotoAuthoredReceipt,
} from "./generated/docbank.js";

import type { PhotoAuthoredEditor } from "./photoAuthored.svelte.js";

const confirmedFlag = 2;

export type { PhotoStack };
export type PhotoBrowseRow = WirePhotoBrowseRow & { stack?: PhotoStack };

/** Restore map row defaults and the grid slot used by the preview cache. */
export function photoMapRows(page: Pick<PhotoBrowsePage, "map_compact_items">): PhotoMapRow[] {
  return (page.map_compact_items ?? []).map((row) => ({
    asset_id: row.asset_id,
    display_file_id: row.display_file_id,
    revision: row.revision,
    name: row.name,
    latitude: row.latitude,
    longitude: row.longitude,
    capture_time: row.capture_time ?? null,
    file_modified_time: row.file_modified_time ?? null,
    width_px: row.width_px ?? null,
    height_px: row.height_px ?? null,
    rotation: row.rotation ?? 0,
    previews: {
      grid: row.grid_generation_id
        ? {
            state: "ready",
            generation_id: row.grid_generation_id,
            width: row.grid_width,
            height: row.grid_height,
          }
        : { state: row.grid_state ?? "missing" },
    },
  }));
}

/** Attach each server-described burst to its member rows; other rows stay single. */
export function photoRows(page: {
  items: WirePhotoBrowseRow[];
  stacks?: PhotoStack[];
}): PhotoBrowseRow[] {
  const stacks = new Map<string, PhotoStack>();
  for (const stack of page.stacks ?? []) for (const id of stack.asset_ids) stacks.set(id, stack);
  return page.items.map((row) => ({ ...row, stack: stacks.get(row.asset_id) }));
}

/** Patch file values and authoritative asset revisions from an accepted receipt. */
export function patchPhotoRows<T extends PhotoBrowseRow | PhotoMapRow>(
  rows: T[],
  receipt: Pick<PhotoAuthoredReceipt, "after" | "representatives">,
): T[] {
  const files = new Map(receipt.after.map((file) => [file.file_id, file.values]));
  const choices = new Map(
    (receipt.representatives ?? []).map((change) => [change.asset_id, change]),
  );
  return rows.map((row) => {
    const values = files.get(row.display_file_id),
      choice = choices.get(row.asset_id);
    if (!values && !choice) return row;
    return {
      ...row,
      ...(values && { flag: values.flag, rating: values.rating, rotation: values.rotation }),
      ...(choice && { revision: choice.after_revision }),
    };
  });
}

/** A changed companion's flag can change a loaded stack's representative. */
export function photoStacksChanged(
  rows: PhotoBrowseRow[],
  receipt: PhotoAuthoredReceipt,
  ...editors: (Pick<PhotoAuthoredEditor, "prepared"> | undefined)[]
): boolean {
  const assets = new Map(rows.map((row) => [row.display_file_id, row.asset_id]));
  for (const editor of editors)
    for (const file of editor?.prepared ?? []) assets.set(file.file_id, file.asset_id);
  const before = new Map(receipt.before.map((file) => [file.file_id, file.values]));
  const affected = new Set([
    ...(receipt.representatives ?? []).map((change) => change.asset_id),
    ...receipt.after
      .filter(
        (file) =>
          before.get(file.file_id)?.flag !== file.values.flag ||
          ((before.get(file.file_id)?.confirmed_fields ?? 0) & confirmedFlag) !==
            ((file.values.confirmed_fields ?? 0) & confirmedFlag),
      )
      .map((file) => assets.get(file.file_id)),
  ]);
  // A receipt can mention a companion outside the current preparation, especially on Undo.
  return rows.some((row) => row.stack && (affected.has(row.asset_id) || affected.has(undefined)));
}
