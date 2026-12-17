import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, render, waitFor } from "@testing-library/svelte";
import PhotoAlbumCover from "./PhotoAlbumCover.svelte";
import type { PhotoPreviewCache } from "./photoPreviewCache.js";
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
it("updates the cover rotation", async () => {
  Object.defineProperty(URL, "createObjectURL", {
    configurable: true,
    value: vi.fn(() => "blob:cover"),
  });
  Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: vi.fn() });
  const get = vi.fn(async (_asset: string, _generation: string) => new Blob(["synthetic JPEG"]));
  const cache = { get } as unknown as PhotoPreviewCache;
  const props = { assetID: "asset", generationID: "generation", cache };
  const view = render(PhotoAlbumCover, props);
  await waitFor(() => expect(view.container.querySelector("img")?.src).toBe("blob:cover"));
  await view.rerender({ ...props, rotation: 90 });
  expect(view.container.querySelector("img")?.style.transform).toBe("rotate(90deg)");
});
