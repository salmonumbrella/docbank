import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, render, screen, waitFor } from "@testing-library/svelte";
import { tick } from "svelte";
import { compactMapRows, mapPhoto } from "./photo-test-fixtures.js";
const mocks = vi.hoisted(() => {
  const frames = new Map<number, () => void>();
  let serial = 0;
  const util = {
    requestAnimFrame: vi.fn((callback: () => void) => {
      frames.set(++serial, callback);
      return serial;
    }),
    cancelAnimFrame: vi.fn((id: number) => frames.delete(id)),
  };
  // The view's northern edge. Photos at or south of it are in view.
  const bounds = { latitude: 1.5 };
  const map = {
    fitBounds: vi.fn(),
    getBounds: vi.fn(() => ({
      getSouth: () => -90,
      getNorth: () => bounds.latitude,
      getWest: () => -180,
      getEast: () => 180,
    })),
    getZoom: () => 0,
    getCenter: () => ({ lat: 10, lng: 20 }),
    getMaxZoom: () => 0,
    on: vi.fn(),
    invalidateSize: vi.fn(),
    remove: vi.fn(),
    setView: vi.fn(),
    createPane: vi.fn(() => ({ style: {} as Record<string, string> })),
  };
  map.setView.mockReturnValue(map);
  const cluster = {
    addLayers: vi.fn(),
    clearLayers: vi.fn(),
    removeLayers: vi.fn(),
    getBounds: vi.fn(),
    on: vi.fn(),
    addTo: vi.fn(),
    getVisibleParent: vi.fn(),
    refreshClusters: vi.fn(),
    options: undefined as undefined | Record<string, unknown>,
  };
  const marker = vi.fn((coordinates: number[], options?: Record<string, unknown>) => ({
    getLatLng: () => ({
      lat: coordinates[0],
      lng: coordinates[1],
      equals: (value: number[]) => value[0] === coordinates[0] && value[1] === coordinates[1],
    }),
    setLatLng: vi.fn((value: number[]) => {
      coordinates = value;
    }),
    options: { title: "Photo " + coordinates[0] + ".jpg", ...options },
    getElement: () => undefined,
    on: vi.fn(),
  }));
  const outline = { addTo: vi.fn(), addData: vi.fn() };
  outline.addTo.mockReturnValue(outline);
  const geoJSON = vi.fn((..._args: unknown[]) => outline);
  const addBasemap = vi.fn();
  const tile = { addTo: vi.fn(), on: vi.fn() };
  tile.on.mockReturnValue(tile);
  const layer: {
    createTile?: (
      this: { getTileUrl: (coords: unknown) => string },
      coords: unknown,
      done: (error: unknown, tile: HTMLElement) => void,
    ) => HTMLElement;
  } = {};
  const tileLayer = vi.fn(function () {
    return tile;
  });
  return {
    frames,
    util,
    bounds,
    map,
    cluster,
    marker,
    makeMap: vi.fn(() => map),
    tileLayer,
    tile,
    outline,
    geoJSON,
    addBasemap,
    layer,
    extend: vi.fn((methods: typeof layer) => {
      Object.assign(layer, methods);
      return tileLayer;
    }),
  };
});
vi.mock("leaflet", () => ({
  default: {
    Util: mocks.util,
    map: mocks.makeMap,
    marker: mocks.marker,
    TileLayer: { extend: mocks.extend },
    geoJSON: mocks.geoJSON,
    markerClusterGroup: (options: Record<string, unknown>) => {
      mocks.cluster.options = options;
      return mocks.cluster;
    },
    divIcon: vi.fn((options: unknown) => options),
  },
}));
vi.mock("leaflet.markercluster", () => ({}));
vi.mock("./photoMapBasemap.js", () => ({ addBasemap: mocks.addBasemap }));
import type { PhotoMapRow } from "./generated/docbank.js";
import PhotoMap from "./PhotoMap.svelte";
import PhotosWorkspace from "./PhotosWorkspace.svelte";
import { Photos, photoQuery } from "./photos.svelte.js";
import type { PhotoPreviewCache } from "./photoPreviewCache.js";
afterEach(() => {
  cleanup();
  mocks.frames.clear();
  vi.clearAllMocks();
  vi.restoreAllMocks();
  mocks.cluster.addLayers.mockReset();
  mocks.cluster.refreshClusters.mockReset();
  mocks.bounds.latitude = 1.5;
  vi.unstubAllGlobals();
});
function frame() {
  const [id, callback] = mocks.frames.entries().next().value!;
  mocks.frames.delete(id);
  callback();
}

function setup(
  items: PhotoMapRow[] = [{ ...mapPhoto(1), latitude: 1, longitude: 1 }],
  onauthfailure?: (cause: unknown) => void,
  tiles: Partial<{ host: string; attribution: string; provider: string }> = {},
  extra: { loading?: boolean } = {},
) {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  const props = {
    items,
    session: "tab",
    tiles: {
      tile_url: "/api/daemon/web-map-tiles/{z}/{x}/{y}",
      host: "tiles.example.org",
      attribution: "Example",
      max_zoom: 0,
      provider: "custom",
      ...tiles,
    },
    cache: {
      get: vi.fn(() => Promise.resolve(new Blob(["jpeg"]))),
    } as unknown as PhotoPreviewCache,
    onopen: vi.fn(),
    onvisible: vi.fn(),
    onauthfailure,
  };
  return { props, view: render(PhotoMap, { ...props, ...extra }) };
}
it("renders located rows and cancels pending batches on replacement and disposal", async () => {
  const first = { ...mapPhoto(1), latitude: 1, longitude: 1 },
    second = { ...mapPhoto(2), latitude: 2, longitude: 2 };
  const { props, view } = setup([
    ...Array.from({ length: 201 }, (_, id) => ({
      ...mapPhoto(id),
      latitude: id % 90,
      longitude: id % 180,
    })),
    { ...mapPhoto(202), latitude: null, longitude: null },
  ]);
  frame();
  expect(mocks.marker).toHaveBeenCalledTimes(200);
  expect(mocks.frames.size).toBe(1);
  vi.clearAllMocks();
  await view.rerender({ ...props, items: [second] });
  expect(mocks.cluster.removeLayers).toHaveBeenLastCalledWith(
    expect.arrayContaining([expect.anything()]),
  );
  expect(mocks.marker).not.toHaveBeenCalled();
  expect(props.onvisible).toHaveBeenLastCalledWith([]);
  await view.rerender({
    ...props,
    items: [first, { ...mapPhoto(3), latitude: null, longitude: null }],
  });
  frame();
  expect(mocks.cluster.addLayers.mock.calls.at(-1)![0]).toHaveLength(1);
  await view.rerender({ ...props, items: [] });
  await view.rerender({
    ...props,
    items: Array.from({ length: 201 }, (_, id) => ({
      ...mapPhoto(id),
      latitude: id % 90,
      longitude: id % 180,
    })),
  });
  frame();
  vi.clearAllMocks();
  view.unmount();
  expect(mocks.frames.size).toBe(0);
  expect(mocks.util.cancelAnimFrame).toHaveBeenCalled();
  expect(mocks.map.remove).toHaveBeenCalledOnce();
});

it("recomputes visible rows when the map moves", () => {
  const second = { ...mapPhoto(2), latitude: 2, longitude: 2 };
  const { props } = setup([second]);
  mocks.bounds.latitude = 2.5;
  const moved = mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1];
  moved();
  expect(props.onvisible).toHaveBeenLastCalledWith([second]);
});
it("restores and reports the map view", () => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  const onview = vi.fn();
  render(PhotoMap, {
    items: [{ ...mapPhoto(1), latitude: 1, longitude: 1 }],
    session: "tab",
    tiles: {
      tile_url: "/api/daemon/web-map-tiles/{z}/{x}/{y}",
      host: "tiles.example.org",
      attribution: "Example",
      max_zoom: 0,
      provider: "custom",
    },
    view: { lat: 5, lng: 6, zoom: 7 },
    cache: { get: vi.fn() } as unknown as PhotoPreviewCache,
    onopen: vi.fn(),
    onvisible: vi.fn(),
    onview,
  });
  expect(mocks.map.setView).toHaveBeenCalledWith([5, 6], 7);
  const moved = mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1];
  moved();
  expect(onview).toHaveBeenCalledWith({ lat: 10, lng: 20, zoom: 0 });
  onview.mockClear();
  cleanup();
  expect(() => moved()).not.toThrow();
  expect(onview).not.toHaveBeenCalled();
});
it("restores focus to a visible parent or the map without moving it", () => {
  const second = { ...mapPhoto(2), latitude: 2, longitude: 2 };
  const { view } = setup([second]);
  frame();
  const child = mocks.marker.mock.results[0]!.value;
  expect(mocks.marker).toHaveBeenCalledWith(
    [2, 2],
    expect.objectContaining({ autoPanOnFocus: false }),
  );
  const focus = vi.fn();
  mocks.cluster.getVisibleParent.mockReturnValue({ getElement: () => ({ focus }) });
  view.component.focus(second.asset_id);
  expect(mocks.cluster.getVisibleParent).toHaveBeenCalledWith(child);
  expect(focus).toHaveBeenCalledWith({ preventScroll: true });
  mocks.cluster.getVisibleParent.mockReturnValue(undefined);
  const container = view.container.querySelector<HTMLElement>(".photo-map")!;
  const fallback = vi.spyOn(container, "focus");
  view.component.focus(second.asset_id);
  expect(fallback).toHaveBeenCalledWith({ preventScroll: true });
  expect(mocks.map.setView).toHaveBeenCalledTimes(1);
  expect(mocks.map.fitBounds).not.toHaveBeenCalled();
});
it("bounds the map and tiles to one world", () => {
  const { props } = setup();
  expect(mocks.makeMap).toHaveBeenCalledWith(
    expect.anything(),
    expect.objectContaining({
      maxBounds: [
        [-90, -180],
        [90, 180],
      ],
      maxBoundsViscosity: 1,
    }),
  );
  expect(mocks.tileLayer).toHaveBeenCalledWith(
    props.tiles.tile_url,
    expect.objectContaining({ maxZoom: 0, noWrap: true }),
  );
});

it.each([
  ["maps.geoapify.com", true],
  ["tiles.example.org", false],
])("links credits only for %s tiles", (host, linked) => {
  setup([], undefined, {
    host,
    attribution: "Powered by Geoapify | © OpenStreetMap contributors <b>bold</b>",
  });
  const [, options] = mocks.tileLayer.mock.calls.at(-1) as unknown as [
    string,
    { attribution: string },
  ];
  const credit = document.createElement("div");
  credit.innerHTML = options.attribution;
  expect(
    [...credit.querySelectorAll("a")].map((link) => [link.textContent, link.href, link.rel]),
  ).toEqual(
    linked
      ? [
          ["Geoapify", "https://www.geoapify.com/", "noreferrer"],
          ["OpenStreetMap", "https://www.openstreetmap.org/copyright", "noreferrer"],
        ]
      : [],
  );
  expect(credit.textContent).toBe("Powered by Geoapify | © OpenStreetMap contributors <b>bold</b>");
});

function tileFlow(fetcher: ReturnType<typeof vi.fn>) {
  const onauthfailure = vi.fn();
  setup(undefined, onauthfailure);
  vi.stubGlobal("fetch", fetcher);
  const created = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:tile");
  vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  const layer = { getTileUrl: () => "/api/daemon/web-map-tiles/2/1/1" };
  const make = (done = vi.fn()) => ({
    done,
    tile: mocks.layer.createTile!.call(layer, { z: 2, x: 1, y: 1 }, done) as HTMLImageElement,
  });
  const event = (name: string, tile: HTMLElement) =>
    mocks.tile.on.mock.calls
      .filter(([n]) => n === name)
      .at(-1)![1]({ tile, coords: { z: 2, x: 1, y: 1 } });
  return { onauthfailure, make, event, created };
}
const png = () =>
  Promise.resolve(new Response("png", { headers: { "Content-Type": "image/png" } }));
it("loads each tile through the session and releases its blob URL", async () => {
  const fetcher = vi.fn((_url: string, _init: RequestInit) => png());
  const { make, created } = tileFlow(fetcher);
  const { done, tile } = make();
  await waitFor(() => expect(tile.src).toBe("blob:tile"));
  const [url, init] = fetcher.mock.calls[0]!;
  expect(url).toBe("/api/daemon/web-map-tiles/2/1/1");
  const headers = new Headers(init.headers);
  expect(headers.get("X-Docbank-Web-Session")).toBe("tab");
  expect(headers.get("Accept")).toBe("image/*");
  tile.dispatchEvent(new Event("load"));
  expect(done).toHaveBeenCalledWith(undefined, tile);
  expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:tile");
  expect(created).toHaveBeenCalledOnce();
});
it("aborts a pending fetch and ignores a late response once Leaflet drops the tile", async () => {
  let finish!: (response: Response) => void;
  const fetcher = vi.fn(
    (_url: string, _init: RequestInit) =>
      new Promise<Response>((resolve) => {
        finish = resolve;
      }),
  );
  const { make, event, created } = tileFlow(fetcher);
  const { done, tile } = make();
  event("tileabort", tile);
  expect(fetcher.mock.calls[0]![1].signal!.aborted).toBe(true);
  finish(new Response("png"));
  await new Promise((resolve) => setTimeout(resolve));
  expect(created).not.toHaveBeenCalled();
  expect(done).not.toHaveBeenCalled();
});
it("revokes a loaded blob when the tile unloads after Leaflet replaces its callbacks", async () => {
  const { make, event, created } = tileFlow(vi.fn(() => png()));
  const { done, tile } = make();
  await waitFor(() => expect(created).toHaveBeenCalledOnce());
  tile.onload = tile.onerror = () => false;
  event("tileunload", tile);
  expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:tile");
  tile.dispatchEvent(new Event("load"));
  expect(done).not.toHaveBeenCalled();
});
it("reports provider failures as tile errors and authentication failures to the session owner", async () => {
  const fetcher = vi.fn(() => Promise.resolve(Response.json({ detail: "down" }, { status: 502 })));
  const { make, onauthfailure } = tileFlow(fetcher);
  const failed = make();
  await waitFor(() => expect(failed.done).toHaveBeenCalledWith(expect.any(Error), failed.tile));
  expect(onauthfailure).not.toHaveBeenCalled();
  fetcher.mockResolvedValueOnce(Response.json({ detail: "expired" }, { status: 401 }));
  const expired = make();
  await waitFor(() => expect(onauthfailure).toHaveBeenCalledOnce());
  expect(expired.done).not.toHaveBeenCalled();
});

it.each([
  ["geoapify", "maps.geoapify.com", "Check Maps in Settings."],
  ["custom", "maps.geoapify.com", "Check tile_url in config.toml, then restart Docbank."],
])(
  "sends %s tile failures from %s to where the provider is set",
  async (provider, host, advice) => {
    setup([], undefined, { host, provider });
    mocks.tile.on.mock.calls.findLast(([name]) => name === "tileerror")![1]({
      coords: { z: 2, x: 1, y: 1 },
    });
    await tick();
    expect(screen.getByRole("alert").textContent).toBe(
      `Map tiles from ${host} couldn't load. ${advice}`,
    );
  },
);

it("shows one provider notice when tiles fail repeatedly", async () => {
  setup();
  const failed = mocks.tile.on.mock.calls.find(([name]) => name === "tileerror")![1];
  const tile = { coords: { z: 2, x: 1, y: 1 } },
    other = { coords: { z: 2, x: 2, y: 1 } };
  failed(tile);
  failed(tile);
  await tick();
  const notices = screen.getAllByRole("alert");
  expect(notices).toHaveLength(1);
  const loaded = mocks.tile.on.mock.calls.find(([name]) => name === "tileload")![1];
  loaded(other);
  await tick();
  expect(screen.getAllByRole("alert")).toHaveLength(1);
  failed(other);
  loaded(tile);
  await tick();
  expect(screen.getAllByRole("alert")).toHaveLength(1);
  loaded(other);
  await tick();
  expect(screen.queryByRole("alert")).toBeNull();
  failed(tile);
  failed(other);
  await tick();
  const unloaded = mocks.tile.on.mock.calls.find(([name]) => name === "tileunload")![1];
  unloaded(tile);
  await tick();
  expect(screen.getAllByRole("alert")).toHaveLength(1);
  unloaded(other);
  await tick();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("scans only appended rows and recomputes replacements", async () => {
  const first = mapPhoto(1),
    second = { ...mapPhoto(2), latitude: -2 },
    third = mapPhoto(3);
  const { props, view } = setup([first]);
  frame();
  const marker = mocks.marker.mock.results[0]!.value;
  const position = vi.spyOn(marker, "getLatLng");
  // The first row is now out of view, but only appended rows are scanned again.
  mocks.bounds.latitude = -1;
  const appended = [first, second];
  await view.rerender({ items: appended, appendedFrom: props.items });
  expect(position).not.toHaveBeenCalled();
  frame();
  expect(mocks.marker).toHaveBeenCalledTimes(2);
  expect(props.onvisible).toHaveBeenLastCalledWith([first, second]);
  const replacement = { ...first, latitude: 3 };
  await view.rerender({ items: [replacement, third, second], appendedFrom: undefined });
  expect(position).toHaveBeenCalledOnce();
  expect(props.onvisible).toHaveBeenLastCalledWith([second]);
});

it("keeps unfinished marker batches when another page appends", async () => {
  const items = Array.from({ length: 250 }, (_, index) => mapPhoto(index + 1));
  const { view } = setup(items);
  frame();
  expect(mocks.marker).toHaveBeenCalledTimes(200);
  await view.rerender({ items: [...items, mapPhoto(251)], appendedFrom: items });
  frame();
  expect(mocks.marker).toHaveBeenCalledTimes(251);
  expect(mocks.frames.size).toBe(0);
});

it.each(["append", "hide", "trash"])(
  "shows page one before page two resolves and recomputes after %s",
  async (action) => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1000);
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(800);
    const first = mapPhoto(1),
      second = mapPhoto(2),
      third = mapPhoto(3);
    let finish!: (response: Response) => void;
    const fetcher = vi.fn((url: string, init: RequestInit) => {
      if (url.endsWith("/hide") || url.endsWith("/trash"))
        return Promise.resolve(Response.json({ id: first.asset_id, revision: 2 }));
      const body = JSON.parse(String(init.body));
      if (body.facets?.length)
        return Promise.resolve(Response.json({ items: [], total: 0, facets: [] }));
      return body.cursor
        ? new Promise<Response>((resolve) => (finish = resolve))
        : Promise.resolve(
            Response.json({
              map_compact_items: compactMapRows([first, second]),
              total: 3,
              next_cursor: "page-two",
            }),
          );
    });
    vi.stubGlobal("fetch", fetcher);
    const photos = new Photos("scoped", vi.fn(), false, photoQuery, { projection: "map" });
    vi.spyOn(photos, "resume").mockResolvedValue();
    render(PhotosWorkspace, {
      photos,
      mapMode: true,
      tiles: {
        tile_url: "/api/daemon/web-map-tiles/{z}/{x}/{y}",
        host: "tiles.example.org",
        attribution: "Example",
        max_zoom: 19,
        provider: "custom",
      },
      cache: { get: vi.fn() } as unknown as PhotoPreviewCache,
    });
    const loading = photos.loadMore();
    await vi.dynamicImportSettled();
    await screen.findByRole("button", { name: "Open Photo 1.jpg" });
    expect(screen.getByRole("button", { name: "Open Photo 2.jpg" })).toBeTruthy();
    expect(screen.getByText("2 photos", { exact: true })).toBeTruthy();
    expect(screen.getByText("Loading located photos: 2 of 3")).toBeTruthy();
    expect(photos.loading).toBe(true);
    expect(finish).toBeTypeOf("function");
    if (action === "append") {
      finish(Response.json({ map_compact_items: compactMapRows([third]), total: 3 }));
      await loading;
      await screen.findByRole("button", { name: "Open Photo 3.jpg" });
      expect(screen.getByText("3 photos", { exact: true })).toBeTruthy();
    } else {
      if (action === "hide") await photos.setHidden(first.asset_id);
      else {
        photos.selectLoaded([first.asset_id]);
        await photos.trashSelected();
      }
      await waitFor(() =>
        expect(screen.queryByRole("button", { name: "Open Photo 1.jpg" })).toBeNull(),
      );
      expect(screen.getByRole("button", { name: "Open Photo 2.jpg" })).toBeTruthy();
      expect(screen.getByText("1 photo", { exact: true })).toBeTruthy();
      finish(Response.json({ map_compact_items: compactMapRows([third]), total: 3 }));
      await loading;
      expect(photos.items.map((row) => row.asset_id)).toEqual([second.asset_id]);
    }
    photos.dispose();
  },
);

it("replaces an interior marker when its coordinates or name change", async () => {
  const first = { ...mapPhoto(1), latitude: 1, longitude: 1 },
    second = { ...mapPhoto(2), latitude: 2, longitude: 2 };
  const { view } = setup([first, second]);
  frame();
  await view.rerender({ items: [{ ...first, latitude: 4, name: "Moved photo.jpg" }, second] });
  frame();
  expect(mocks.marker).toHaveBeenLastCalledWith(
    [4, 1],
    expect.objectContaining({ title: "Moved photo.jpg" }),
  );
  expect(mocks.cluster.removeLayers.mock.calls.at(-1)![0]).toHaveLength(1);
});

it("updates visible rows when a reloaded interior row moves out of and into view", async () => {
  const first = { ...mapPhoto(1), latitude: 1 },
    second = { ...mapPhoto(2), latitude: 3 };
  const { props, view } = setup([first, second]);
  expect(props.onvisible).toHaveBeenLastCalledWith([first]);
  const outside = { ...first, latitude: 4 };
  await view.rerender({ items: [outside, second] });
  expect(props.onvisible).toHaveBeenLastCalledWith([]);
  const inside = { ...outside, latitude: 0 };
  await view.rerender({ items: [inside, second] });
  expect(props.onvisible).toHaveBeenLastCalledWith([inside]);
});

type Icon = { className: string; html: string; iconSize: number[] };
const iconOf = () => mocks.cluster.options!.iconCreateFunction as (group: unknown) => Icon;
const child = (assetId: string, generation: string, rank: number) => ({
  options: { assetId, generation, rank, rotation: 0 },
});
const group = (children: ReturnType<typeof child>[], count = children.length) => ({
  getChildCount: () => count,
  getAllChildMarkers: () => children,
});

it("covers a cluster with its first ready photo in Map order, recomputed on every build", () => {
  setup([]);
  const create = iconOf();
  const cover = create(
    group([child("late", "g2", 5), child("first", "g1", 1), child("none", "", 0)]),
  );
  expect(cover).toMatchObject({ iconSize: [52, 52] });
  expect(cover.className).toBe("photo-map-cluster photo-map-cluster-cover");
  expect(cover.html).toContain('data-cover-asset="first" data-cover-generation="g1"');
  expect(cover.html).toContain('<span class="photo-map-count">3</span>');
  // The same number of children with other members has another cover: nothing is cached.
  const moved = create(group([child("none", "", 0), child("other", "g9", 3), child("x", "g8", 4)]));
  expect(moved.html).toContain('data-cover-asset="other"');
  expect(create(group([child("a", "", 0), child("b", "", 1)]))).toEqual({
    className: "photo-map-cluster",
    html: "2",
    iconSize: [36, 36],
  });
  expect(create(group([child("a", "g", 0)], 1234)).html).toContain(">1.2K<");
});

/** A cluster whose child walks can be counted. */
function crowd(ready = true) {
  const children = [child("none", "", 0), child("first", ready ? "g1" : "", 1)];
  return { ...group(children, children.length), getAllChildMarkers: vi.fn(() => children) };
}
const located = (count: number) =>
  Array.from({ length: count }, (_, index) => ({
    ...mapPhoto(index + 1),
    latitude: index % 80,
    longitude: index % 170,
  }));

it.each(["loading ends first", "batches end first"])(
  "walks a huge cluster's children once after loading, not per batch (%s)",
  async (order) => {
    const huge = crowd();
    const icons: Icon[] = [];
    mocks.cluster.addLayers.mockImplementation(() => icons.push(iconOf()(huge)));
    mocks.cluster.refreshClusters.mockImplementation(() => icons.push(iconOf()(huge)));
    const { view } = setup(located(200), undefined, {}, { loading: true });
    while (mocks.frames.size) frame();
    // A later page appends while the owner still loads.
    await view.rerender({ items: located(401) });
    while (mocks.cluster.addLayers.mock.calls.length < 2) frame();
    const lastBatch = () => {
      while (mocks.cluster.addLayers.mock.calls.length < 3) frame();
      while (mocks.frames.size) frame();
    };
    if (order === "loading ends first") {
      await view.rerender({ loading: false });
      expect(mocks.cluster.refreshClusters).not.toHaveBeenCalled();
      lastBatch();
    } else {
      lastBatch();
      expect(mocks.cluster.refreshClusters).not.toHaveBeenCalled();
      await view.rerender({ loading: false });
    }
    expect(mocks.cluster.addLayers).toHaveBeenCalledTimes(3);
    expect(icons).toHaveLength(4);
    expect(icons.slice(0, 3).every((icon) => icon.html === "2")).toBe(true);
    expect(mocks.cluster.refreshClusters).toHaveBeenCalledOnce();
    expect(huge.getAllChildMarkers).toHaveBeenCalledOnce();
    expect(icons[3]!.html).toContain('data-cover-asset="first"');
  },
);

it("keeps a cluster's built cover while loading unless its marker is replaced", async () => {
  const ready = (row: PhotoMapRow) => ({
    ...row,
    previews: { grid: { state: "ready" as const, generation_id: "g" + row.asset_id } },
  });
  const rows = located(10).map((row, index) => (index === 3 ? ready(row) : row));
  const { view } = setup(rows);
  frame();
  const markers = () => mocks.marker.mock.results.map(({ value }) => value);
  const crowded = { ...group(markers(), 10), getAllChildMarkers: vi.fn(() => markers()) };
  expect(iconOf()(crowded).html).toContain(`data-cover-asset="${rows[3]!.asset_id}"`);
  expect(crowded.getAllChildMarkers).toHaveBeenCalledOnce();
  // While a load runs, the same cluster keeps its cover without another walk.
  await view.rerender({ loading: true });
  expect(iconOf()(crowded).html).toContain(`data-cover-asset="${rows[3]!.asset_id}"`);
  expect(crowded.getAllChildMarkers).toHaveBeenCalledOnce();
  // A replaced marker is never kept: the cluster shows its count until the load ends.
  await view.rerender({ items: [...rows.slice(0, 3), { ...rows[3]!, name: "Renamed.jpg" }] });
  while (mocks.frames.size) frame();
  expect(iconOf()(crowded).html).toBe("10");
  expect(crowded.getAllChildMarkers).toHaveBeenCalledOnce();
  // A load that ends by abort or failure leaves rows as they are and still refreshes once.
  await view.rerender({ loading: false });
  expect(mocks.cluster.refreshClusters).toHaveBeenCalledOnce();
});

function coverElement(view: ReturnType<typeof setup>["view"], asset: string, generation: string) {
  const element = document.createElement("span");
  Object.assign(element.dataset, {
    coverAsset: asset,
    coverGeneration: generation,
  });
  element.dataset.coverRotation = "90";
  view.container.querySelector(".photo-map")!.append(element);
  return element;
}

it("loads thumbnails only for markers on the page, and releases them as they leave", async () => {
  vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:cover");
  const revoked = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  const { props, view } = setup([]);
  const get = props.cache.get as ReturnType<typeof vi.fn>;
  const moved = mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1];
  const sweep = () => {
    moved();
    frame();
  };
  const element = coverElement(view, "asset-1", "g1");
  sweep();
  await waitFor(() => expect(element.querySelector("img")?.getAttribute("src")).toBe("blob:cover"));
  expect(get).toHaveBeenCalledWith("asset-1", "g1", expect.anything(), false, undefined);
  expect(element.classList.contains("photo-map-covered")).toBe(true);
  expect(element.querySelector("img")!.style.transform).toBe("rotate(90deg)");
  sweep();
  expect(get).toHaveBeenCalledTimes(1);
  element.dataset.coverGeneration = "g2";
  sweep();
  expect(revoked).toHaveBeenCalledTimes(1);
  expect(element.classList.contains("photo-map-covered")).toBe(false);
  await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(element.querySelector("img")).not.toBeNull());
  element.remove();
  sweep();
  expect(revoked).toHaveBeenCalledTimes(2);
  const other = coverElement(view, "asset-2", "g3");
  sweep();
  await waitFor(() => expect(other.querySelector("img")).not.toBeNull());
  view.unmount();
  expect(revoked).toHaveBeenCalledTimes(3);
});

it("keeps the numbered circle or dot when a thumbnail cannot load", async () => {
  const { props, view } = setup([]);
  (props.cache.get as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("gone"));
  const element = coverElement(view, "asset-1", "g1");
  mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1]();
  frame();
  await waitFor(() => expect(props.cache.get).toHaveBeenCalled());
  await tick();
  expect(element.querySelector("img")).toBeNull();
  expect(element.classList.contains("photo-map-covered")).toBe(false);
});

it("refreshes cluster covers when a replacement changes a preview", async () => {
  const first = mapPhoto(1),
    second = mapPhoto(2);
  const { view } = setup([first, second]);
  frame();
  expect(mocks.cluster.refreshClusters).not.toHaveBeenCalled();
  const ready = {
    ...first,
    previews: { grid: { state: "ready" as const, generation_id: "new" } },
  };
  mocks.cluster.removeLayers.mockClear();
  await view.rerender({ items: [ready, second] });
  frame();
  expect(mocks.cluster.removeLayers.mock.calls.at(-1)![0]).toHaveLength(1);
  expect(mocks.marker).toHaveBeenLastCalledWith(
    [0, 12],
    expect.objectContaining({ generation: "new", rank: 0 }),
  );
});

it("keeps cluster icons when rows shift together and refreshes only when kept rows swap", async () => {
  const [first, second, third] = [mapPhoto(1), mapPhoto(2), mapPhoto(3)];
  const { view } = setup([first, second]);
  frame();
  // An import at the top, then a trash in the middle, move later rows without reordering them.
  await view.rerender({ items: [third, first, second] });
  frame();
  await view.rerender({ items: [third, second] });
  expect(mocks.cluster.refreshClusters).not.toHaveBeenCalled();
  await view.rerender({ items: [second, third] });
  expect(mocks.cluster.refreshClusters).toHaveBeenCalledOnce();
});

it("gives markers one icon and one set of handlers", () => {
  const rows = Array.from({ length: 3 }, (_, index) => ({
    ...mapPhoto(index + 1),
    latitude: (index % 170) - 85,
    longitude: (index % 360) - 180,
  }));
  setup(rows);
  while (mocks.frames.size) frame();
  expect(mocks.marker).toHaveBeenCalledTimes(3);
  expect(new Set(mocks.marker.mock.calls.map(([, options]) => options!.icon)).size).toBe(1);
  const handlers = new Map<string, Set<unknown>>();
  for (const { value } of mocks.marker.mock.results)
    for (const [name, handler] of value.on.mock.calls)
      handlers.set(name, (handlers.get(name) ?? new Set()).add(handler));
  expect([...handlers.keys()].sort()).toEqual(["add", "click", "keypress"]);
  expect([...handlers.values()].map((set) => set.size)).toEqual([1, 1, 1]);
});

it("opens a photo from its marker's own options", () => {
  const { props } = setup([
    { ...mapPhoto(1), previews: { grid: { state: "ready", generation_id: "g1" } } },
  ]);
  frame();
  const marker = mocks.marker.mock.results[0]!.value;
  const element = document.createElement("div");
  marker.getElement = () => element;
  const event = {
    target: marker,
    originalEvent: { key: " ", preventDefault: vi.fn() },
  };
  const handler = (name: string) => marker.on.mock.calls.find(([n]: string[]) => n === name)[1];
  handler("keypress")(event);
  handler("click")(event);
  expect(props.onopen).toHaveBeenCalledTimes(2);
  expect(props.onopen).toHaveBeenCalledWith("photo-1", element);
  handler("add")(event);
  expect(element.dataset.mapAsset).toBe("photo-1");
  expect(element.dataset.coverAsset).toBe("photo-1");
  handler("keypress")({
    ...event,
    originalEvent: { key: "a", preventDefault: vi.fn() },
  });
  expect(props.onopen).toHaveBeenCalledTimes(2);
});

it("returns the in-view rows in list order, counting polar photos at the map's edge", () => {
  const rows = [
    { ...mapPhoto(1), latitude: 90 },
    { ...mapPhoto(2), latitude: 0 },
    { ...mapPhoto(3), latitude: -2 },
    { ...mapPhoto(4), latitude: null, longitude: null },
  ];
  const { props } = setup(rows);
  mocks.bounds.latitude = 89;
  mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1]();
  expect(props.onvisible).toHaveBeenLastCalledWith(rows.slice(0, 3));
  mocks.bounds.latitude = 80;
  mocks.map.on.mock.calls.find(([name]) => name === "moveend")![1]();
  expect(props.onvisible).toHaveBeenLastCalledWith(rows.slice(1, 3));
});

const outlineTiles = { tile_url: "", host: "", attribution: "", provider: "off" };
const credit = (html: string) => {
  const element = document.createElement("div");
  element.innerHTML = html;
  return element;
};
const outlineOptions = () =>
  mocks.geoJSON.mock.calls.at(-1)![1] as { pane: string; attribution: string; interactive: false };

it("draws the world outline under the markers when no tiles are configured", async () => {
  const fetcher = vi.fn((_url: string, _init: RequestInit) =>
    Promise.resolve(Response.json({ type: "FeatureCollection", features: [] })),
  );
  vi.stubGlobal("fetch", fetcher);
  setup([{ ...mapPhoto(1), latitude: 1, longitude: 1 }], undefined, outlineTiles);
  expect(mocks.tileLayer).not.toHaveBeenCalled();
  expect(mocks.addBasemap).not.toHaveBeenCalled();
  expect(mocks.cluster.addTo).toHaveBeenCalledOnce();
  expect(mocks.map.createPane).toHaveBeenCalledWith("photo-map-outline");
  expect(outlineOptions()).toMatchObject({ pane: "photo-map-outline", interactive: false });
  const link = credit(outlineOptions().attribution).querySelector("a")!;
  expect([link.textContent, link.href, link.rel]).toEqual([
    "Natural Earth",
    "https://www.naturalearthdata.com/",
    "noreferrer",
  ]);
  await waitFor(() => expect(mocks.outline.addData).toHaveBeenCalledOnce());
  const [url, init] = fetcher.mock.calls[0]!;
  expect(url).toBe("/api/daemon/web-map-outline");
  expect(new Headers(init.headers).get("X-Docbank-Web-Session")).toBe("tab");
  expect(screen.queryByRole("alert")).toBeNull();
});

it("keeps markers and tells the owner when the outline cannot load or the session expired", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({}, { status: 500 })));
  setup([{ ...mapPhoto(1), latitude: 1, longitude: 1 }], undefined, outlineTiles);
  await waitFor(() =>
    expect(screen.getByRole("alert").textContent).toBe(
      "The world outline couldn't load. Reload this page to try again.",
    ),
  );
  expect(mocks.cluster.addTo).toHaveBeenCalledOnce();
  cleanup();
  const onauthfailure = vi.fn();
  vi.stubGlobal(
    "fetch",
    vi.fn().mockResolvedValue(Response.json({ detail: "expired" }, { status: 401 })),
  );
  setup([], onauthfailure, outlineTiles);
  await waitFor(() => expect(onauthfailure).toHaveBeenCalledOnce());
  expect(screen.queryByRole("alert")).toBeNull();
});

const localTiles = {
  ...outlineTiles,
  pmtiles_url: "/api/daemon/web-map-pmtiles",
  provider: "custom",
  attribution: "© OpenStreetMap contributors | Example data",
};

it("adds the local basemap over the outline with both credits, and removes it with the map", async () => {
  const remove = vi.fn();
  mocks.addBasemap.mockResolvedValue(remove);
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({})));
  const { view } = setup([], undefined, localTiles);
  await waitFor(() => expect(mocks.addBasemap).toHaveBeenCalledOnce());
  const [map, url, session, , , signal] = mocks.addBasemap.mock.calls[0]!;
  expect([map, url, session]).toEqual([mocks.map, "/api/daemon/web-map-pmtiles", "tab"]);
  const links = [...credit(outlineOptions().attribution).querySelectorAll("a")];
  expect(links.map((link) => [link.textContent, link.href])).toEqual([
    ["OpenStreetMap", "https://www.openstreetmap.org/copyright"],
    ["Natural Earth", "https://www.naturalearthdata.com/"],
  ]);
  expect(credit(outlineOptions().attribution).textContent).toContain("Example data");
  await tick();
  expect(signal.aborted).toBe(false);
  view.unmount();
  expect(remove).toHaveBeenCalledOnce();
  expect(signal.aborted).toBe(true);
});

it("keeps the outline and markers when the basemap archive cannot load", async () => {
  mocks.addBasemap.mockRejectedValue(new Error("bad archive"));
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({})));
  setup([{ ...mapPhoto(1), latitude: 1, longitude: 1 }], undefined, localTiles);
  await waitFor(() =>
    expect(screen.getByRole("alert").textContent).toBe(
      "Map basemap couldn't load. Check pmtiles_path in config.toml, then restart Docbank.",
    ),
  );
  expect(mocks.cluster.addTo).toHaveBeenCalledOnce();
  expect(mocks.outline.addData).toHaveBeenCalled();
});

it("reports a rendering error after the basemap was added", async () => {
  mocks.addBasemap.mockImplementation(async (...args: unknown[]) => {
    (args[4] as () => void)();
    return vi.fn();
  });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({})));
  setup([], undefined, localTiles);
  await waitFor(() => expect(screen.getByRole("alert").textContent).toMatch(/pmtiles_path/));
});
