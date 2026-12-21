import type { Source } from "pmtiles";
import { APIError, sessionResponse } from "./api-transport.js";

export interface MapTiles {
  tile_url: string;
  /** The daemon's byte-range route for a local PMTiles basemap, present only when one is set. */
  pmtiles_url?: string;
  host: string;
  attribution: string;
  max_zoom: number;
  /** Settings' provider id: geoapify, usgs, custom (config.toml), or off. */
  provider: string;
}
function isMapTiles(value: unknown): value is MapTiles {
  const kinds = {
    tile_url: "string",
    host: "string",
    attribution: "string",
    max_zoom: "number",
    provider: "string",
  };
  return (
    typeof value === "object" &&
    value !== null &&
    Object.entries(kinds).every(([key, kind]) => typeof Reflect.get(value, key) === kind) &&
    ["undefined", "string"].includes(typeof Reflect.get(value, "pmtiles_url"))
  );
}

/** The world outline every non-raster Map draws, fetched with the browser session. */
export const mapOutlineURL = "/api/daemon/web-map-outline";

/**
 * Reads a local PMTiles archive one byte range at a time through the daemon, so the session
 * credential only ever reaches the daemon's own fixed path. Both a ranged-read refusal and a
 * body the daemon did not slice are errors: a 200 would mean the whole archive.
 */
export function sessionSource(
  url: string,
  session: string,
  onauthfailure?: (cause: unknown) => void,
): Source {
  return {
    getKey: () => url,
    async getBytes(offset, length, signal) {
      let response: Response;
      try {
        response = await sessionResponse(url, {
          session,
          signal,
          headers: {
            Accept: "application/octet-stream",
            Range: `bytes=${offset}-${offset + length - 1}`,
          },
        });
      } catch (cause) {
        if (cause instanceof APIError && (cause.status === 401 || cause.status === 403))
          onauthfailure?.(cause);
        throw cause;
      }
      if (response.status !== 206) {
        await response.body?.cancel();
        throw new Error("The basemap archive did not answer a byte range.");
      }
      const data = await response.arrayBuffer();
      if (data.byteLength > length) throw new Error("The basemap archive sent too many bytes.");
      return { data };
    },
  };
}
export function mapTiles(): MapTiles {
  const value = document.querySelector<HTMLMetaElement>('meta[name="docbank-map-tiles"]')?.content;
  if (!value) return { tile_url: "", host: "", attribution: "", max_zoom: 19, provider: "off" };
  const tiles: unknown = JSON.parse(value);
  if (!isMapTiles(tiles)) throw new Error("The embedded map tile settings are invalid.");
  return tiles;
}

/** What a Map marker remembers about its photo, so one set of handlers serves every marker. */
export interface PhotoMarkerOptions {
  assetId: string;
  /** The ready grid preview's generation, or "" while there is none. */
  generation: string;
  rotation: number;
  /** The row's place in Map order. */
  rank: number;
}

/**
 * A cluster's cover is its first child in Map order that has a ready grid preview. It is
 * recomputed whenever a cluster builds its icon, so it never goes stale.
 */
export function clusterCover<
  T extends { options: Pick<PhotoMarkerOptions, "generation" | "rank"> },
>(children: T[]): T | undefined {
  let cover: T | undefined;
  for (const child of children)
    if (child.options.generation && (!cover || child.options.rank < cover.options.rank))
      cover = child;
  return cover;
}

const countFormat = new Intl.NumberFormat("en", { notation: "compact" });
/** A cluster's count as its badge shows it, such as 2 or 1.2K. */
export const compactCount = (count: number) => countFormat.format(count);

/** Web Mercator stops here, so photos at the poles are drawn, and counted in view, at this edge. */
export const maxMapLatitude = 85.0511287798;
