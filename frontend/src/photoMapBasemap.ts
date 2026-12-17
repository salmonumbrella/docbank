// The local vector basemap. PhotoMap loads this file on demand, so a Map without a PMTiles
// archive never downloads maplibre-gl.
import L from "leaflet";
import { addProtocol, removeProtocol, setWorkerUrl, type StyleSpecification } from "maplibre-gl";
import workerUrl from "maplibre-gl/dist/maplibre-gl-worker.mjs?url&no-inline";
import "maplibre-gl/dist/maplibre-gl.css";
import { maplibreGL } from "@maplibre/maplibre-gl-leaflet";
import { layers, namedFlavor } from "@protomaps/basemaps";
import { PMTiles, TileType } from "pmtiles";
import { sessionSource } from "./photoMap.js";

let serial = 0;

/**
 * Draws the archive under the map's markers and returns a function that removes it. It throws
 * before anything is added when the archive or WebGL is unusable, so the caller keeps its
 * outline. The tile loader is registered under a scheme made for this one map and carries the
 * browser session only to the daemon's fixed archive path, never to a URL the archive names.
 */
export async function addBasemap(
  map: L.Map,
  archiveURL: string,
  session: string,
  onauthfailure: ((cause: unknown) => void) | undefined,
  onerror: () => void,
  signal: AbortSignal,
): Promise<() => void> {
  signal.throwIfAborted();
  const archive = new PMTiles(sessionSource(archiveURL, session, onauthfailure));
  const header = await archive.getHeader();
  signal.throwIfAborted();
  if (header.tileType !== TileType.Mvt) throw new Error("The basemap archive is not vector tiles.");
  const probe = document.createElement("canvas").getContext("webgl2");
  if (!probe) throw new Error("This browser cannot draw the basemap without WebGL.");
  probe.getExtension("WEBGL_lose_context")?.loseContext();
  const scheme = `docbank-pmtiles-${++serial}`;
  const tile = /\/(\d+)\/(\d+)\/(\d+)$/;
  addProtocol(scheme, async ({ url }, controller) => {
    const [, z, x, y] = tile.exec(url) ?? [];
    if (!y) throw new Error("Invalid basemap tile request.");
    const found = await archive.getZxy(+z, +x, +y, controller.signal);
    // A tile the archive leaves out is empty sea or land, not a failure.
    return { data: found ? new Uint8Array(found.data) : new Uint8Array() };
  });
  setWorkerUrl(workerUrl);
  const style: StyleSpecification = {
    version: 8,
    sources: {
      protomaps: {
        type: "vector",
        tiles: [`${scheme}://tile/{z}/{x}/{y}`],
        minzoom: header.minZoom,
        maxzoom: header.maxZoom,
      },
    },
    // No sprite or glyph URL exists, so label layers, which need fonts, are left out.
    layers: layers("protomaps", namedFlavor("light")).filter(
      (layer) => layer.type !== "symbol",
    ) as StyleSpecification["layers"],
  };
  const layer = maplibreGL({ style, interactive: false, attributionControl: false });
  try {
    layer.addTo(map);
  } catch (cause) {
    // The layer never got a GL map, so removing it must only drop its container.
    layer.onRemove = () => {
      layer.getContainer()?.remove();
      return layer;
    };
    map.removeLayer(layer);
    removeProtocol(scheme);
    throw cause;
  }
  layer.getMaplibreMap().on("error", ({ error }) => {
    if (!(error instanceof DOMException && error.name === "AbortError")) onerror();
  });
  return () => {
    map.removeLayer(layer);
    removeProtocol(scheme);
  };
}
