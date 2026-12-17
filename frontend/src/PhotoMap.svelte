<script lang="ts">
  import { onMount, untrack } from "svelte";
  import L from "leaflet";
  import "leaflet/dist/leaflet.css";
  import "leaflet.markercluster";
  import "leaflet.markercluster/dist/MarkerCluster.css";
  import {
    clusterCover,
    compactCount,
    mapOutlineURL,
    maxMapLatitude,
    type MapTiles,
    type PhotoMarkerOptions,
  } from "./photoMap.js";
  import { APIError, sessionResponse } from "./api-transport.js";
  import type { PhotoMapRow } from "./generated/docbank.js";
  import type { MapView, PhotoRow } from "./photos.svelte.js";
  import { previewObjectURL, type PhotoPreviewCache } from "./photoPreviewCache.js";
  type PhotoMarker = L.Marker & { options: L.MarkerOptions & PhotoMarkerOptions };
  let {
    items,
    appendedFrom,
    tiles,
    cache,
    session,
    onauthfailure,
    view,
    loading = false,
    onopen,
    onvisible,
    onview,
  }: {
    items: PhotoMapRow[];
    appendedFrom?: PhotoRow[];
    tiles: MapTiles;
    cache: PhotoPreviewCache;
    session: string;
    onauthfailure?: (cause: unknown) => void;
    view?: MapView;
    /** True while the owner still loads or refreshes rows, so covers wait for the rows to settle. */
    loading?: boolean;
    onopen: (id: string, element: HTMLElement) => void;
    onvisible: (rows: PhotoMapRow[]) => void;
    onview?: (view: MapView) => void;
  } = $props();
  let container: HTMLDivElement;
  let map: L.Map | undefined;
  let cluster: L.MarkerClusterGroup | undefined;
  let frame: number | undefined;
  let coverFrame: number | undefined;
  let tileError = $state(false);
  // Set when the outline or the local basemap fails; the markers stay usable on what drew.
  let mapError = $state("");
  const failedTiles = new Set<string>();
  let scanned: PhotoMapRow[] = [];
  let inView: PhotoMapRow[] = [];
  const markers = new Map<string, PhotoMarker>();
  let built: PhotoMapRow[] = [];
  let pending: { row: PhotoMapRow; rank: number }[] = [];
  let offset = 0;
  let reranked = false;
  // Icons made while rows still arrive skip the cover walk, and one refresh restores them.
  let building = false;
  let coversStale = false;
  const builtCover = new WeakMap<L.MarkerCluster, PhotoMarker>();
  // Every marker shares one icon and these handlers, which read the photo from the marker.
  let singleIcon: L.DivIcon | undefined;
  const covers = new Map<HTMLElement, { key: string; release: () => void }>();
  const readyGeneration = (row: PhotoMapRow) =>
    row.previews.grid.state === "ready" ? (row.previews.grid.generation_id ?? "") : "";
  function openMarker(event: L.LeafletEvent) {
    const marker = event.target as PhotoMarker;
    const element = marker.getElement();
    if (element) onopen(marker.options.assetId, element);
  }
  function keyMarker(event: L.LeafletKeyboardEvent) {
    if (event.originalEvent.key === "Enter" || event.originalEvent.key === " ") {
      event.originalEvent.preventDefault();
      openMarker(event);
    }
  }
  function addMarker(event: L.LeafletEvent) {
    const marker = event.target as PhotoMarker;
    const element = marker.getElement();
    if (!element) return;
    const { assetId, generation, rotation } = marker.options;
    element.dataset.mapAsset = assetId;
    if (generation) {
      element.dataset.coverAsset = assetId;
      element.dataset.coverGeneration = generation;
      element.dataset.coverRotation = String(rotation);
    }
    syncCoversSoon();
  }
  /** Loads each on-screen marker's thumbnail, and releases those whose element left the page. */
  function syncCovers() {
    coverFrame = undefined;
    if (!map) return;
    const live = new Set<HTMLElement>();
    for (const element of container.querySelectorAll<HTMLElement>("[data-cover-generation]")) {
      live.add(element);
      const { coverAsset: asset, coverGeneration: generation } = element.dataset;
      const rotation = Number(element.dataset.coverRotation ?? 0);
      const key = `${asset}:${generation}:${rotation}`;
      const current = covers.get(element);
      if (current?.key === key) continue;
      current?.release();
      const release = previewObjectURL(
        cache,
        asset!,
        generation!,
        (url) => {
          element.querySelector(":scope > img")?.remove();
          const image = document.createElement("img");
          image.alt = "";
          image.draggable = false;
          if (rotation) image.style.transform = `rotate(${rotation}deg)`;
          image.src = url;
          element.append(image);
          element.classList.add("photo-map-covered");
        },
        // The numbered circle or dot stays when a preview cannot load.
        () => {},
      );
      covers.set(element, {
        key,
        release: () => {
          release();
          element.querySelector(":scope > img")?.remove();
          element.classList.remove("photo-map-covered");
        },
      });
    }
    for (const [element, cover] of covers)
      if (!live.has(element)) {
        cover.release();
        covers.delete(element);
      }
  }
  function syncCoversSoon() {
    coverFrame ??= L.Util.requestAnimFrame(syncCovers);
  }
  function clusterIcon(group: L.MarkerCluster) {
    const count = compactCount(group.getChildCount());
    let cover: PhotoMarker | undefined;
    if (loading || building) {
      // Rows are still arriving: keep a cover already chosen if its marker is still on the map.
      const kept = builtCover.get(group);
      if (kept && markers.get(kept.options.assetId) === kept) cover = kept;
      coversStale = true;
    } else {
      cover = clusterCover(group.getAllChildMarkers() as PhotoMarker[]);
      if (cover) builtCover.set(group, cover);
      else builtCover.delete(group);
    }
    syncCoversSoon();
    if (!cover)
      return L.divIcon({ className: "photo-map-cluster", html: count, iconSize: [36, 36] });
    const { assetId, generation, rotation } = cover.options;
    return L.divIcon({
      className: "photo-map-cluster photo-map-cluster-cover",
      html: `<span class="photo-map-cover" data-cover-asset="${assetId}" data-cover-generation="${generation}" data-cover-rotation="${rotation}"></span><span class="photo-map-count">${count}</span>`,
      iconSize: [52, 52],
    });
  }
  // Geoapify's terms ask for links to it and OpenStreetMap in the credit line.
  const creditLinks: Record<string, string> = {
    Geoapify: "https://www.geoapify.com/",
    OpenStreetMap: "https://www.openstreetmap.org/copyright",
  };
  /** Links the provider names in an already-escaped credit line. */
  function linkedCredit(escaped: string): string {
    return escaped.replace(
      /\b(Geoapify|OpenStreetMap)\b/g,
      (name) => `<a href="${creditLinks[name]}" target="_blank" rel="noreferrer">${name}</a>`,
    );
  }
  function cancelBuild() {
    if (frame !== undefined) L.Util.cancelAnimFrame(frame);
    frame = undefined;
  }
  function cancelCovers() {
    if (coverFrame !== undefined) L.Util.cancelAnimFrame(coverFrame);
    coverFrame = undefined;
    for (const cover of covers.values()) cover.release();
    covers.clear();
  }
  function visible(incremental = false) {
    if (!map) return;
    const bounds = map.getBounds();
    const [south, north, west, east] = [
      bounds.getSouth(),
      bounds.getNorth(),
      bounds.getWest(),
      bounds.getEast(),
    ];
    const append = incremental && appendedFrom === scanned;
    const hits = (append ? items.slice(scanned.length) : items).filter((row) => {
      if (row.latitude == null || row.longitude == null) return false;
      // Photos at a pole sit on the map's edge, as they are drawn.
      const latitude = Math.max(-maxMapLatitude, Math.min(maxMapLatitude, row.latitude));
      return (
        latitude >= south && latitude <= north && row.longitude >= west && row.longitude <= east
      );
    });
    inView = append ? [...inView, ...hits] : hits;
    scanned = items;
    onvisible(inView);
  }
  /** Rebuilds cluster icons once, when neither the owner nor a build still adds rows. */
  function refreshCovers() {
    if (loading || building || !cluster || !(coversStale || reranked)) return;
    coversStale = reranked = false;
    cluster.refreshClusters();
  }
  function build(photos = items) {
    if (!cluster || !map) return;
    cancelBuild();
    building = true;
    const append = appendedFrom === built;
    const removed: L.Marker[] = [];
    if (!append) {
      pending = [];
      offset = 0;
      const ids = new Set(photos.map((row) => row.asset_id));
      for (const [id, marker] of markers)
        if (!ids.has(id)) {
          removed.push(marker);
          markers.delete(id);
        }
    }
    // Covers compare ranks only to each other, so only kept markers that swap order need new icons.
    let previous = -1;
    for (let rank = append ? built.length : 0; rank < photos.length; rank++) {
      const row = photos[rank]!;
      const marker = markers.get(row.asset_id);
      const position = marker?.getLatLng();
      if (
        !marker ||
        row.latitude == null ||
        row.longitude == null ||
        position?.lat !== row.latitude ||
        position?.lng !== row.longitude ||
        marker.options.title !== row.name ||
        marker.options.generation !== readyGeneration(row) ||
        marker.options.rotation !== row.rotation
      ) {
        if (marker) {
          removed.push(marker);
          markers.delete(row.asset_id);
        }
        pending.push({ row, rank });
      } else {
        const before = marker.options.rank;
        if (before < previous) reranked = true;
        previous = before;
        marker.options.rank = rank;
      }
    }
    built = photos;
    cluster.removeLayers(removed);
    const target = cluster;
    function batch() {
      frame = undefined;
      const layers: L.Marker[] = [],
        end = Math.min(offset + 200, pending.length);
      for (; offset < end; offset++) {
        const { row: photo, rank } = pending[offset]!;
        if (photo.latitude == null || photo.longitude == null) continue;
        const options: L.MarkerOptions & PhotoMarkerOptions = {
          title: photo.name,
          alt: photo.name,
          autoPanOnFocus: false,
          icon: (singleIcon ??= L.divIcon({ className: "photo-map-dot", iconSize: [16, 16] })),
          assetId: photo.asset_id,
          generation: readyGeneration(photo),
          rotation: photo.rotation,
          rank,
        };
        const marker = L.marker([photo.latitude, photo.longitude], options) as PhotoMarker;
        marker.on("keypress", keyMarker);
        marker.on("click", openMarker);
        marker.on("add", addMarker);
        markers.set(photo.asset_id, marker);
        layers.push(marker);
      }
      target.addLayers(layers);
      if (offset < pending.length) frame = L.Util.requestAnimFrame(batch);
      else {
        pending = [];
        offset = 0;
        settle();
      }
    }
    // Covers follow Map order, so clusters rebuild their icons once the order has settled.
    function settle() {
      building = false;
      refreshCovers();
    }
    if (offset < pending.length) frame = L.Util.requestAnimFrame(batch);
    else settle();
    visible(true);
  }
  $effect(() => {
    void items;
    untrack(build);
    return cancelBuild;
  });
  // A load that ends by success, abort or failure all end with loading off, and refresh once.
  $effect(() => {
    if (!loading) untrack(refreshCovers);
  });
  export function focus(id: string) {
    const marker = markers.get(id);
    const element = marker ? cluster?.getVisibleParent(marker)?.getElement() : undefined;
    (element ?? container).focus({ preventScroll: true });
  }
  onMount(() => {
    const bounds: L.LatLngBoundsExpression = [
      [-90, -180],
      [90, 180],
    ];
    map = L.map(container, {
      maxZoom: tiles.max_zoom,
      maxBounds: bounds,
      maxBoundsViscosity: 1,
    }).setView(view ? [view.lat, view.lng] : [20, 0], view?.zoom ?? 2);
    const attribution = document.createElement("span");
    attribution.textContent = tiles.attribution;
    const tileKey = ({ coords }: L.TileEvent) => `${coords.z}/${coords.x}/${coords.y}`;
    const clearTile = (event: L.TileEvent) => {
      failedTiles.delete(tileKey(event));
      tileError = failedTiles.size > 0;
    };
    // Tiles load through the daemon with the browser session, so the provider key stays server-side.
    const disposers = new Map<HTMLElement, () => void>();
    const SessionTiles = L.TileLayer.extend({
      createTile(this: L.TileLayer, coords: L.Coords, done: L.DoneCallback) {
        const tile = document.createElement("img"),
          controller = new AbortController();
        let blobURL = "",
          disposed = false;
        const release = () => {
          if (blobURL) URL.revokeObjectURL(blobURL);
          blobURL = "";
        };
        disposers.set(tile, () => {
          disposed = true;
          controller.abort();
          release();
        });
        // Leaflet overwrites onload/onerror when it abandons a tile, so listen instead.
        tile.alt = "";
        tile.addEventListener("load", () => {
          if (!disposed) {
            release();
            done(undefined, tile);
          }
        });
        tile.addEventListener("error", () => {
          if (!disposed) {
            release();
            done(new Error("tile image failed"), tile);
          }
        });
        sessionResponse(this.getTileUrl(coords), {
          session,
          signal: controller.signal,
          headers: { Accept: "image/*" },
        })
          .then((response) => response.blob())
          .then((blob) => {
            if (!disposed) {
              blobURL = URL.createObjectURL(blob);
              tile.src = blobURL;
            }
          })
          .catch((cause) => {
            if (disposed) return;
            if (cause instanceof APIError && (cause.status === 401 || cause.status === 403))
              onauthfailure?.(cause);
            else done(cause as Error, tile);
          });
        return tile;
      },
    }) as new (url: string, options: L.TileLayerOptions) => L.TileLayer;
    const dispose = (event: L.TileEvent) => {
      disposers.get(event.tile)?.();
      disposers.delete(event.tile);
    };
    const loads = new AbortController();
    let removeBasemap: (() => void) | undefined;
    if (tiles.tile_url)
      new SessionTiles(tiles.tile_url, {
        attribution:
          tiles.host === "maps.geoapify.com"
            ? linkedCredit(attribution.innerHTML)
            : attribution.innerHTML,
        maxZoom: tiles.max_zoom,
        noWrap: true,
        bounds,
      })
        .on("tileerror", (event) => {
          failedTiles.add(tileKey(event));
          tileError = true;
        })
        .on("tileload", clearTile)
        .on("tileabort", dispose)
        .on("tileunload", (event) => {
          dispose(event);
          clearTile(event);
        })
        .addTo(map);
    else {
      // Without a raster provider the world outline is the base, under any local basemap.
      const leaflet = map;
      leaflet.createPane("photo-map-outline").style.zIndex = "150";
      // Leaflet hands className to each path, though its GeoJSON typings omit it.
      const outlineOptions: L.GeoJSONOptions & { className: string } = {
        pane: "photo-map-outline",
        interactive: false,
        className: "photo-map-land",
        attribution: [
          tiles.pmtiles_url ? linkedCredit(attribution.innerHTML) : attribution.innerHTML,
          'Made with <a href="https://www.naturalearthdata.com/" target="_blank" rel="noreferrer">Natural Earth</a>',
        ]
          .filter(Boolean)
          .join(" | "),
      };
      const outline = L.geoJSON(undefined, outlineOptions).addTo(leaflet);
      const failed = (cause: unknown) => {
        if (loads.signal.aborted) return;
        if (cause instanceof APIError && (cause.status === 401 || cause.status === 403))
          onauthfailure?.(cause);
        else mapError = "The world outline couldn't load. Reload this page to try again.";
      };
      sessionResponse(mapOutlineURL, {
        session,
        signal: loads.signal,
        headers: { Accept: "application/geo+json, application/json" },
      })
        .then((response) => response.json())
        .then((outlineData) => {
          if (!loads.signal.aborted) outline.addData(outlineData);
        })
        .catch(failed);
      if (tiles.pmtiles_url) {
        const basemapFailed = () => {
          if (!loads.signal.aborted)
            mapError =
              "Map basemap couldn't load. Check pmtiles_path in config.toml, then restart Docbank.";
        };
        // The vector renderer is large, so it loads only for an owner who set a local basemap.
        import("./photoMapBasemap.js")
          .then(({ addBasemap }) =>
            addBasemap(
              leaflet,
              tiles.pmtiles_url!,
              session,
              onauthfailure,
              basemapFailed,
              loads.signal,
            ),
          )
          .then((remove) => (removeBasemap = remove))
          .catch((cause) => {
            if (cause instanceof APIError && (cause.status === 401 || cause.status === 403)) return;
            basemapFailed();
          });
      }
    }
    cluster = L.markerClusterGroup({
      showCoverageOnHover: false,
      iconCreateFunction: (group) => clusterIcon(group),
    });
    cluster.on("animationend", syncCoversSoon);
    cluster.on("clusterkeypress", (event) => {
      if (
        "originalEvent" in event &&
        event.originalEvent instanceof KeyboardEvent &&
        event.originalEvent.key === " "
      ) {
        event.originalEvent.preventDefault();
        cluster?.fire("click", event);
      }
    });
    cluster.addTo(map);
    build();
    map.on("moveend", () => {
      if (!map) return;
      visible();
      syncCoversSoon();
      const center = map.getCenter();
      onview?.({ lat: center.lat, lng: center.lng, zoom: map.getZoom() });
    });
    const observer = new ResizeObserver(() => {
      if (container.clientWidth && container.clientHeight) map?.invalidateSize();
    });
    observer.observe(container);
    return () => {
      loads.abort();
      removeBasemap?.();
      cancelBuild();
      cancelCovers();
      observer.disconnect();
      map?.remove();
      map = undefined;
      cluster = undefined;
      markers.clear();
    };
  });
</script>

<div class="photo-map-frame">
  {#if mapError}<div class="photo-error" role="alert">{mapError}</div>{:else if tileError}<div
      class="photo-error"
      role="alert"
    >
      Map tiles from {tiles.host} couldn't load. {tiles.provider !== "custom"
        ? "Check Maps in Settings."
        : "Check tile_url in config.toml, then restart Docbank."}
    </div>{/if}
  <div bind:this={container} class="photo-map" aria-label="Photo map"></div>
</div>

<style>
  .photo-map-frame {
    position: relative;
    height: 100%;
    width: 100%;
  }
  .photo-error {
    position: absolute;
    left: 60px;
    right: var(--space-3);
    z-index: 1;
    padding: var(--space-3) var(--space-5);
    color: var(--text-primary);
    background: var(--bg-inset);
  }
  .photo-map {
    height: 100%;
    width: 100%;
    z-index: 0;
    /* The sea behind the world outline. */
    background: var(--bg-surface);
  }
  :global(.photo-map-land) {
    fill: var(--bg-inset);
    fill-opacity: 1;
    stroke: var(--text-muted);
    stroke-width: 0.5px;
  }
  :global(.photo-map-dot) {
    background: var(--accent-blue);
    border: 2px solid white;
    border-radius: 50%;
  }
  :global(.photo-map-cluster) {
    display: flex;
    align-items: center;
    justify-content: center;
    border-radius: 50%;
    color: var(--text-primary);
    background: var(--bg-surface);
    border: 2px solid var(--accent-blue);
    font-weight: 600;
  }
  /* A photo with a ready preview shows it, and a cluster shows its first ready photo. */
  :global(.photo-map-dot.photo-map-covered) {
    box-sizing: border-box;
    width: 44px !important;
    height: 44px !important;
    margin: -22px 0 0 -22px !important;
    overflow: hidden;
    background: var(--bg-inset);
    border-radius: 8px;
    box-shadow: 0 2px 6px rgb(0 0 0 / 40%);
  }
  :global(.photo-map-cluster.photo-map-cluster-cover) {
    display: block;
    background: none;
    border: 0;
    border-radius: 0;
  }
  :global(.photo-map-cover) {
    position: absolute;
    inset: 0;
    box-sizing: border-box;
    overflow: hidden;
    background: var(--bg-inset);
    border: 2px solid white;
    border-radius: 10px;
    box-shadow: 0 2px 6px rgb(0 0 0 / 40%);
  }
  :global(.photo-map-covered > img) {
    display: block;
    width: 100%;
    height: 100%;
    object-fit: cover;
  }
  :global(.photo-map-count) {
    position: absolute;
    top: -6px;
    right: -6px;
    box-sizing: border-box;
    min-width: 22px;
    height: 22px;
    padding: 0 5px;
    color: var(--text-primary);
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
    text-align: center;
    background: var(--bg-surface);
    border: 2px solid var(--accent-blue);
    border-radius: 11px;
  }
</style>
