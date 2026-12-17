import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
const mocks = vi.hoisted(() => {
  const glMap = { on: vi.fn() };
  const layer = {
    addTo: vi.fn(),
    getMaplibreMap: () => glMap,
    getContainer: () => undefined,
    onRemove: undefined as unknown,
  };
  return {
    glMap,
    layer,
    addProtocol: vi.fn(),
    removeProtocol: vi.fn(),
    setWorkerUrl: vi.fn(),
    maplibreGL: vi.fn(() => layer),
    header: { tileType: 1, minZoom: 0, maxZoom: 0 },
    getZxy: vi.fn(),
  };
});
vi.mock("maplibre-gl", () => ({
  addProtocol: mocks.addProtocol,
  removeProtocol: mocks.removeProtocol,
  setWorkerUrl: mocks.setWorkerUrl,
}));
vi.mock("@maplibre/maplibre-gl-leaflet", () => ({ maplibreGL: mocks.maplibreGL }));
vi.mock("pmtiles", () => ({
  TileType: { Mvt: 1 },
  PMTiles: class {
    getHeader = () => Promise.resolve(mocks.header);
    getZxy = mocks.getZxy;
  },
}));
import { addBasemap } from "./photoMapBasemap.js";

const map = { removeLayer: vi.fn() } as unknown as Parameters<typeof addBasemap>[0];
const add = (onerror = vi.fn(), signal = new AbortController().signal) =>
  addBasemap(map, "/api/daemon/web-map-pmtiles", "tab", undefined, onerror, signal);

beforeEach(() => {
  mocks.header.tileType = 1;
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    () => ({ getExtension: () => null }) as unknown as WebGL2RenderingContext,
  );
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
  mocks.layer.onRemove = undefined;
});

it("draws a label-free Protomaps style whose tiles come only from this map's own scheme", async () => {
  const remove = await add();
  const [scheme] = mocks.addProtocol.mock.calls[0]! as [string];
  const [options] = mocks.maplibreGL.mock.calls[0]! as unknown as [
    {
      style: { sources: Record<string, { tiles: string[] }>; layers: { type: string }[] };
      interactive: boolean;
      attributionControl: boolean;
    },
  ];
  expect(options.style.sources.protomaps!.tiles).toEqual([`${scheme}://tile/{z}/{x}/{y}`]);
  expect(options.style).not.toHaveProperty("glyphs");
  expect(options.style).not.toHaveProperty("sprite");
  expect(options.style.layers.length).toBeGreaterThan(0);
  expect(options.style.layers.every((layer) => layer.type !== "symbol")).toBe(true);
  expect([options.interactive, options.attributionControl]).toEqual([false, false]);
  expect(mocks.layer.addTo).toHaveBeenCalledWith(map);
  remove();
  expect(map.removeLayer).toHaveBeenCalledWith(mocks.layer);
  expect(mocks.removeProtocol).toHaveBeenCalledWith(scheme);
});

it("gives each map its own tile scheme and serves a missing tile as empty", async () => {
  await add();
  await add();
  const [[first, load], [second]] = mocks.addProtocol.mock.calls as unknown as [
    [string, (p: { url: string }, c: AbortController) => Promise<{ data: Uint8Array }>],
    [string],
  ];
  expect(first).not.toBe(second);
  const controller = new AbortController();
  mocks.getZxy.mockResolvedValueOnce(undefined);
  expect((await load({ url: `${first}://tile/3/4/5` }, controller)).data.byteLength).toBe(0);
  expect(mocks.getZxy).toHaveBeenCalledWith(3, 4, 5, controller.signal);
  mocks.getZxy.mockResolvedValueOnce({ data: new Uint8Array([1, 2]).buffer });
  expect((await load({ url: `${first}://tile/0/0/0` }, controller)).data).toEqual(
    new Uint8Array([1, 2]),
  );
  await expect(load({ url: "https://example.org/tile" }, controller)).rejects.toThrow("Invalid");
});

it("rejects a non-vector archive and a browser without WebGL before adding anything", async () => {
  mocks.header.tileType = 2;
  await expect(add()).rejects.toThrow("not vector tiles");
  mocks.header.tileType = 1;
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
  await expect(add()).rejects.toThrow("WebGL");
  expect(mocks.addProtocol).not.toHaveBeenCalled();
  expect(mocks.layer.addTo).not.toHaveBeenCalled();
});

it("stops before reading when its map is already gone", async () => {
  const controller = new AbortController();
  controller.abort();
  await expect(add(vi.fn(), controller.signal)).rejects.toBeDefined();
  expect(mocks.addProtocol).not.toHaveBeenCalled();
});

it("removes its tile scheme when the renderer cannot start", async () => {
  mocks.layer.addTo.mockImplementationOnce(() => {
    throw new Error("no context");
  });
  await expect(add()).rejects.toThrow("no context");
  expect(mocks.removeProtocol).toHaveBeenCalledOnce();
  expect(map.removeLayer).toHaveBeenCalledWith(mocks.layer);
});

it("reports renderer errors except an aborted tile", async () => {
  const onerror = vi.fn();
  await add(onerror);
  const [, report] = mocks.glMap.on.mock.calls[0]! as [string, (e: { error: unknown }) => void];
  report({ error: new DOMException("aborted", "AbortError") });
  expect(onerror).not.toHaveBeenCalled();
  report({ error: new Error("bad tile") });
  expect(onerror).toHaveBeenCalledOnce();
});
