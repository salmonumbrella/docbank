export interface MapTiles {
  tile_url: string;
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
    Object.entries(kinds).every(([key, kind]) => typeof Reflect.get(value, key) === kind)
  );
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
