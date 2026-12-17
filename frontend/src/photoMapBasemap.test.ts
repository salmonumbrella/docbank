import { afterEach, expect, it, vi } from "vite-plus/test";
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
    header: { minZoom: 0, maxZoom: 0 },
    getMetadata: vi.fn(() => Promise.resolve({})),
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
  PMTiles: class {
    getHeader = () => Promise.resolve(mocks.header);
    getMetadata = mocks.getMetadata;
    getZxy = mocks.getZxy;
  },
}));
import { APIError } from "./api-transport.js";
import { addBasemap } from "./photoMapBasemap.js";

const map = { removeLayer: vi.fn() } as unknown as Parameters<typeof addBasemap>[0];
const add = (onerror = vi.fn(), signal = new AbortController().signal) =>
  addBasemap(map, "/api/daemon/web-map-pmtiles", "tab", undefined, onerror, signal);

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
  // Labels need fonts, and an opaque background would hide the outline where tiles are absent.
  expect(
    options.style.layers.every((layer) => layer.type !== "symbol" && layer.type !== "background"),
  ).toBe(true);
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

it("rejects an archive that declares layers but none of the Protomaps ones", async () => {
  mocks.getMetadata.mockResolvedValueOnce({
    vector_layers: [{ id: "transportation" }, { id: "poi" }, { id: "other" }],
  });
  await expect(add()).rejects.toThrow("Protomaps");
  expect(mocks.addProtocol).not.toHaveBeenCalled();
  expect(mocks.maplibreGL).not.toHaveBeenCalled();
});

it.each([
  ["a Protomaps archive declaring only earth", { vector_layers: [{ id: "earth" }] }],
  ["an archive without declared layers", { name: "region" }],
  ["an archive with malformed layer metadata", { vector_layers: "earth" }],
  ["an archive with no metadata object", null],
])("still draws %s", async (_, metadata) => {
  mocks.getMetadata.mockResolvedValueOnce(metadata);
  await add();
  expect(mocks.addProtocol).toHaveBeenCalledOnce();
});

it("still draws an archive whose metadata cannot be read", async () => {
  mocks.getMetadata.mockRejectedValueOnce(new SyntaxError("Unexpected end of JSON input"));
  await add();
  expect(mocks.addProtocol).toHaveBeenCalledOnce();
});

it("reports a rejected session while reading the metadata", async () => {
  const denied = new APIError("denied", 401, "unauthorized");
  mocks.getMetadata.mockRejectedValueOnce(denied);
  await expect(add()).rejects.toBe(denied);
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

const rendererError = async (onerror = vi.fn()) => {
  const remove = await add(onerror);
  const [, report] = mocks.glMap.on.mock.calls[0]! as [string, (e: { error: unknown }) => void];
  return { remove, report, onerror };
};

it("drops the detail layer once on a renderer error so the outline remains", async () => {
  const { remove, report, onerror } = await rendererError();
  const [scheme] = mocks.addProtocol.mock.calls[0]! as [string];
  report({ error: new Error("bad tile") });
  report({ error: new Error("another bad tile") });
  expect(onerror).toHaveBeenCalledOnce();
  expect(map.removeLayer).toHaveBeenCalledOnce();
  expect(map.removeLayer).toHaveBeenCalledWith(mocks.layer);
  expect(mocks.removeProtocol).toHaveBeenCalledOnce();
  expect(mocks.removeProtocol).toHaveBeenCalledWith(scheme);
  remove();
  expect(map.removeLayer).toHaveBeenCalledOnce();
  expect(mocks.removeProtocol).toHaveBeenCalledOnce();
});

it("keeps the basemap on an aborted tile or an authentication failure", async () => {
  const { report, onerror } = await rendererError();
  report({ error: new DOMException("aborted", "AbortError") });
  report({ error: new APIError("signed out", 401, "unauthorized") });
  report({ error: new APIError("forbidden", 403, "forbidden") });
  expect(onerror).not.toHaveBeenCalled();
  expect(map.removeLayer).not.toHaveBeenCalled();
  expect(mocks.removeProtocol).not.toHaveBeenCalled();
});
