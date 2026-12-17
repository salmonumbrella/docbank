import { expect, it } from "vite-plus/test";
import { photoMapRows } from "./photoRows.js";

const photo = {
  asset_id: "asset",
  display_file_id: "file",
  revision: 3,
  name: "coast.jpg",
  latitude: 0,
  longitude: 12,
};

it("restores the grid preview and keeps map order, edit targets and display facts", () => {
  const generation = "a".repeat(64);
  const dated = {
    ...photo,
    rotation: 90 as const,
    capture_time: "2025-01-01",
    width_px: 800,
    height_px: 600,
  };
  const rows = photoMapRows({
    map_compact_items: [
      { ...dated, grid_generation_id: generation, grid_width: 400, grid_height: 300 },
      {
        ...photo,
        asset_id: "next",
        file_modified_time: "2024-01-02T00:00:00Z",
        grid_state: "missing",
      },
    ],
  });
  expect(rows[0]).toEqual({
    ...dated,
    file_modified_time: null,
    previews: { grid: { state: "ready", generation_id: generation, width: 400, height: 300 } },
  });
  expect(rows[1]).toMatchObject({ asset_id: "next", file_modified_time: "2024-01-02T00:00:00Z" });
  expect(photoMapRows({})).toEqual([]);
});

it.each(["missing", "failed", "unsupported"] as const)(
  "preserves %s grids and redacted coordinates",
  (state) => {
    const hidden = { ...photo, latitude: null, longitude: null };
    expect(photoMapRows({ map_compact_items: [{ ...hidden, grid_state: state }] })).toEqual([
      {
        ...hidden,
        rotation: 0,
        capture_time: null,
        file_modified_time: null,
        width_px: null,
        height_px: null,
        previews: { grid: { state } },
      },
    ]);
  },
);
