import { fixedTempDir, screenshot, expect, test } from "./fixed-inputs";
import type { Page } from "@playwright/test";
import { execFile } from "node:child_process";
import { mkdir, writeFile, rm } from "node:fs/promises";
import { startTileProvider } from "./map-tile-provider";
import path from "node:path";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";
const exec = promisify(execFile);
const repository = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const binary =
  process.env.DOCBANK_SCREENSHOT_BINARY ??
  path.join(repository, "bin", process.platform === "win32" ? "docbank.exe" : "docbank");
const output = process.env.DOCBANK_MAP_PROOF_DIR;
// One more than the 20,000 the Map used to stop at, and then some: 12 photos from an old trip come last.
const located = Number(process.env.DOCBANK_MAP_LARGE_COUNT ?? 20_500);
test.skip(!output, "DOCBANK_MAP_PROOF_DIR enables synthetic map proof");

type MapWindow = typeof window & { photoMap: import("leaflet").Map };
const view = (page: Page, lat: number, lng: number, zoom: number) =>
  page.evaluate(
    ([a, b, z]) => (window as MapWindow).photoMap.setView([a!, b!], z, { animate: false }),
    [lat, lng, zoom],
  );
// Markers, clusters and their zoom animations all settle within a couple of frames.
const settled = async (page: Page) => {
  await expect(page.locator(".leaflet-zoom-anim, .leaflet-cluster-anim")).toHaveCount(0);
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );
};
// Leaflet fades each basemap tile in, so a capture taken too early differs from run to run.
const waitForMapTiles = (page: Page) =>
  page.waitForFunction(() => {
    const tiles = Array.from(document.querySelectorAll(".leaflet-tile"));
    return (
      tiles.length > 0 &&
      tiles.every(
        (tile) =>
          tile.classList.contains("leaflet-tile-loaded") && getComputedStyle(tile).opacity === "1",
      )
    );
  });
// Every cover on screen has loaded its photo, rather than showing the empty frame.
const coversLoaded = (page: Page) =>
  page.waitForFunction(() => {
    const covers = Array.from(document.querySelectorAll(".photo-map-covered"));
    return (
      covers.length > 0 &&
      covers.every((cover) => {
        const image = cover.querySelector("img");
        return image && image.complete && image.naturalWidth > 0;
      }) &&
      document.querySelectorAll("[data-cover-generation]").length === covers.length
    );
  });
// What the map draws: each cluster's count and each lone photo.
const drawn = (page: Page) =>
  page.evaluate(() =>
    [
      ...Array.from(document.querySelectorAll(".photo-map-cluster"), (cluster) => {
        const marker = cluster as HTMLElement;
        return `cluster ${marker.textContent} ${marker.classList.contains("photo-map-cluster-cover")}`;
      }),
      ...Array.from(
        document.querySelectorAll(".photo-map-dot"),
        (dot) => `photo ${dot.getAttribute("title")}`,
      ),
    ].sort(),
  );

test("photo map plots every located photo past 20,000, with covers and steady clusters", async ({
  page,
  browser,
}) => {
  test.setTimeout(1_800_000);
  await mkdir(output!, { recursive: true });
  const workspace = await fixedTempDir(path.join(output!, "map-large-"));
  const vault = path.join(workspace, "vault");
  const env = {
    ...process.env,
    DOCBANK_HOME: vault,
    DOCBANK_LOCK_DIR: path.join(workspace, "locks"),
    DOCBANK_TELEMETRY_ENABLED: "0",
    DOCBANK_MAP_TILE_TEST_CA: path.join(workspace, "tls", "ca.pem"),
    GOCACHE: process.env.GOCACHE,
  };
  const run = async (...args: string[]) =>
    (await exec(binary, args, { cwd: repository, env, timeout: 120_000 })).stdout.trim();
  const timings: Record<string, number> = {};
  const clock = performance.now();
  const step = (name: string) =>
    console.log(`[${Math.round((performance.now() - clock) / 1000)}s] ${name}`);
  const errors: string[] = [];
  const queries: { projection?: string; bytes: number }[] = [];
  let tileRequests = 0;
  const watch = (target: Page) => {
    target.on("pageerror", (error) => {
      errors.push(error.message);
      console.error(error.stack);
    });
    target.on("response", async (response) => {
      const request = response.request();
      if (request.url().endsWith("/photos/assets/query") && request.postDataJSON()?.projection)
        queries.push({
          projection: request.postDataJSON().projection,
          bytes: (await response.body().catch(() => Buffer.alloc(0))).length,
        });
      if (new URL(request.url()).pathname.startsWith("/api/daemon/web-map-tiles/")) tileRequests++;
    });
  };
  const hook = () => {
    Object.defineProperty(window, "L", {
      configurable: true,
      set(leaflet: typeof import("leaflet")) {
        Object.defineProperty(window, "L", { value: leaflet, writable: true, configurable: true });
        leaflet.Map.addInitHook(function (this: import("leaflet").Map) {
          (window as MapWindow).photoMap = this;
        });
      },
    });
  };
  watch(page);
  await page.addInitScript(hook);
  let provider: Awaited<ReturnType<typeof startTileProvider>> | undefined;
  try {
    provider = await startTileProvider(workspace, env);
    let started = performance.now();
    await exec(
      "go",
      [
        "run",
        "-tags",
        "fts5 screenshots",
        "./frontend/screenshots/photos-fixture.go",
        "-map-large",
        vault,
        String(located),
      ],
      { cwd: repository, env, timeout: 1_500_000 },
    );
    step("seeded");
    timings.seedMilliseconds = Math.round(performance.now() - started);
    await writeFile(
      path.join(vault, "config.toml"),
      '[web.map_tiles]\ntile_url = "https://' +
        provider.host +
        '/{z}/{x}/{y}.png?key=synthetic-provider-key"\nattribution = "Example map provider"\nmax_zoom = 19\n',
    );
    const url = new URL(await run("web", "--no-browser"));
    url.pathname = "/photos/map";

    // Open the Map and wait for every page of every located photo.
    started = performance.now();
    await page.goto(url.href);
    await expect(
      page.getByText(`${located.toLocaleString("en")} located photos`, { exact: true }),
    ).toBeVisible({ timeout: 120_000 });
    step("first page");
    timings.firstPageMilliseconds = Math.round(performance.now() - started);
    await expect(page.getByText(/^Loading located photos/)).toHaveCount(0, { timeout: 600_000 });
    step("every page");
    timings.everyPageMilliseconds = Math.round(performance.now() - started);
    expect(queries.length).toBeGreaterThanOrEqual(Math.ceil(located / 1000));
    expect(queries.every((query) => query.projection === "map_compact")).toBe(true);
    timings.compactResponseBytes = queries.reduce((sum, query) => sum + query.bytes, 0);

    // Every located photo is in the list, so the world view counts all of them.
    await view(page, 0, 0, 0);
    await expect(
      page.getByText(`${located.toLocaleString("en")} photos`, { exact: true }),
    ).toBeVisible({ timeout: 120_000 });
    timings.worldGridMilliseconds = Math.round(performance.now() - started);
    await settled(page);
    step("world view");
    timings.worldDomNodes = await page.evaluate(() => document.getElementsByTagName("*").length);

    // The old trip is beyond the newest 20,000, yet it is on the Map, with a cover.
    await view(page, 64.1566, -21.9426, 9);
    await settled(page);
    await expect(page.getByText("12 photos", { exact: true })).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Open Synthetic-trip-01.jpg", exact: true }),
    ).toBeAttached();
    await expect(page.locator(".photo-map-cluster-cover").filter({ hasText: /^12$/ })).toHaveCount(
      1,
    );
    await coversLoaded(page);
    await waitForMapTiles(page);
    step("old trip on the map");
    const tripCover = page.locator(".photo-map-cluster-cover .photo-map-cover img");
    await expect(tripCover).toHaveCount(1);
    expect(
      await tripCover.evaluate((image: HTMLImageElement) => image.naturalWidth),
    ).toBeGreaterThan(0);
    await screenshot(page.locator("main.photos-workspace"), {
      path: path.join(output!, "photo-map-old-trip-1440-dark.png"),
      animations: "disabled",
    });

    // The same clusters appear after zooming in and back out, and every cluster has a cover.
    await view(page, 30, 10, 5);
    await settled(page);
    await coversLoaded(page);
    step("zoom 5");
    const before = await drawn(page);
    expect(before.some((marker) => marker.startsWith("cluster"))).toBe(true);
    await view(page, 30, 10, 6);
    await settled(page);
    expect(await drawn(page)).not.toEqual(before);
    await view(page, 30, 10, 5);
    await settled(page);
    await coversLoaded(page);
    expect(await drawn(page)).toEqual(before);
    // The zoom buttons animate, and Leaflet starts that a frame after the click.
    const zoom = () => page.evaluate(() => (window as MapWindow).photoMap.getZoom());
    await page.locator(".leaflet-control-zoom-in").click();
    await expect.poll(zoom).toBe(6);
    await settled(page);
    await page.locator(".leaflet-control-zoom-out").click();
    await expect.poll(zoom).toBe(5);
    await settled(page);
    await coversLoaded(page);
    expect(await drawn(page)).toEqual(before);
    expect(before.every((marker) => !marker.endsWith("false"))).toBe(true);
    await view(page, 35, 5, 4);
    await settled(page);
    await coversLoaded(page);
    await waitForMapTiles(page);
    await screenshot(page.locator("main.photos-workspace"), {
      path: path.join(output!, "photo-map-covers-1440-dark.png"),
      animations: "disabled",
    });
    await page.emulateMedia({ colorScheme: "light" });
    await waitForMapTiles(page);
    await screenshot(page.locator("main.photos-workspace"), {
      path: path.join(output!, "photo-map-covers-1440-light.png"),
      animations: "disabled",
    });
    await page.emulateMedia({ colorScheme: "dark" });

    step("zoom steady");
    // A cluster of several places zooms in on click, and one place's photos spread on Space.
    // Some clusters sit under the page header, so use one that nothing covers.
    const uncovered = (minimum: number, maximum: number) =>
      page.evaluateHandle(
        ([low, high]) =>
          Array.from(document.querySelectorAll<HTMLElement>(".photo-map-cluster-cover"))
            .filter((marker) => {
              const count = Number(marker.textContent);
              const box = marker.getBoundingClientRect();
              // Stay well inside the map, so focusing the cluster cannot scroll it.
              const map = document.querySelector(".photo-map")!.getBoundingClientRect();
              const inside =
                box.x > map.x + 60 &&
                box.right < map.right - 60 &&
                box.y > map.y + 60 &&
                box.bottom < map.bottom - 60;
              return (
                inside &&
                count >= low! &&
                count <= high! &&
                marker.contains(
                  document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2),
                )
              );
            })
            // The one nearest the middle of the map comes first.
            .sort((a, b) => {
              const map = document.querySelector(".photo-map")!.getBoundingClientRect();
              const away = (marker: HTMLElement) => {
                const box = marker.getBoundingClientRect();
                return Math.hypot(
                  box.x + box.width / 2 - (map.x + map.width / 2),
                  box.y + box.height / 2 - (map.y + map.height / 2),
                );
              };
              return away(a) - away(b);
            })[0],
        [minimum, maximum],
      );
    await view(page, 20, 10, 3);
    await settled(page);
    await coversLoaded(page);
    const crowd = (await uncovered(30, 999)).asElement()!;
    await crowd.click();
    await expect.poll(zoom).toBeGreaterThan(3);
    await settled(page);
    await view(page, 30, 10, 5);
    await settled(page);
    await coversLoaded(page);
    // Centre one place's cluster, so its spread photos fit in the map.
    await (await uncovered(20, 21)).asElement()!.evaluate((marker) => {
      const box = marker.getBoundingClientRect();
      const map = document.querySelector(".photo-map")!.getBoundingClientRect();
      (window as MapWindow).photoMap.panBy(
        [
          box.x + box.width / 2 - (map.x + map.width / 2),
          box.y + box.height / 2 - (map.y + map.height / 2),
        ],
        { animate: false },
      );
    });
    await settled(page);
    await coversLoaded(page);
    const place = (await uncovered(20, 21)).asElement()!;
    const spread = Number(await place.textContent());
    const spot = (await place.boundingBox())!;
    await place.click();
    await expect(page.locator(".photo-map-dot")).toHaveCount(spread);
    await settled(page);
    await expect(page.locator(".photo-map-dot").first()).toHaveCSS("opacity", "1");
    // Each spread photo sits beside the cluster it came from.
    for (const dot of await page.locator(".photo-map-dot").all()) {
      const box = (await dot.boundingBox())!;
      expect(
        Math.hypot(
          box.x + box.width / 2 - spot.x - spot.width / 2,
          box.y + box.height / 2 - spot.y - spot.height / 2,
        ),
      ).toBeLessThan(250);
    }
    await coversLoaded(page);
    await waitForMapTiles(page);
    await screenshot(page.locator("main.photos-workspace"), {
      path: path.join(output!, "photo-map-spread-1440-dark.png"),
      animations: "disabled",
    });

    step("click and Space");
    // Panning stays responsive with every photo loaded.
    await view(page, 30, 10, 5);
    await settled(page);
    const pans = await page.evaluate(async () => {
      const map = (window as MapWindow).photoMap;
      const frames = () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
        );
      const lasts: number[] = [];
      for (let index = 0; index < 8; index++) {
        const begun = performance.now();
        map.panBy([index % 2 ? -240 : 240, 0], { animate: false });
        await frames();
        lasts.push(Math.round(performance.now() - begun));
      }
      return lasts;
    });
    step("panned");
    timings.panMedianMilliseconds = [...pans].sort((a, b) => a - b)[pans.length >> 1]!;
    timings.panWorstMilliseconds = Math.max(...pans);
    timings.heapMegabytes = await page.evaluate(
      () =>
        Math.round(
          ((performance as unknown as { memory: { usedJSHeapSize: number } }).memory
            .usedJSHeapSize /
            1024 /
            1024) *
            10,
        ) / 10,
    );
    timings.dotsAndClustersOnScreen = await page.locator(".leaflet-marker-icon").count();
    timings.tileRequests = tileRequests;

    // A phone-width touch screen shows the Map tab with the same covers.
    step("desktop done");
    const phone = await browser.newContext({
      viewport: { width: 400, height: 860 },
      deviceScaleFactor: Number(process.env.DOCBANK_SCREENSHOT_SCALE ?? 1),
      hasTouch: true,
      isMobile: true,
      colorScheme: "dark",
      reducedMotion: "reduce",
      timezoneId: "UTC",
    });
    try {
      const narrow = await phone.newPage();
      watch(narrow);
      // From the located-photo count down: the map is the changed region.
      const shoot = async (name: string) => {
        const top = (await narrow.locator(".map-controls").boundingBox())!.y - 8;
        await screenshot(narrow, {
          path: path.join(output!, name),
          clip: { x: 0, y: top, width: 400, height: 860 - top },
          animations: "disabled",
        });
      };
      await narrow.addInitScript(hook);
      // Each browser needs its own sign-in link.
      const phoneURL = new URL(await run("web", "--no-browser"));
      phoneURL.pathname = "/photos/map";
      await narrow.goto(phoneURL.href);
      await expect(
        narrow.getByText(`${located.toLocaleString("en")} located photos`, { exact: true }),
      ).toBeVisible({ timeout: 120_000 });
      await expect(narrow.getByText(/^Loading located photos/)).toHaveCount(0, {
        timeout: 600_000,
      });
      step("phone loaded");
      await narrow.locator(".map-tabs").getByRole("button", { name: "Map", exact: true }).click();
      await view(narrow, 64.1566, -21.9426, 9);
      await settled(narrow);
      await coversLoaded(narrow);
      await waitForMapTiles(narrow);
      await shoot("photo-map-old-trip-400-dark.png");
      await view(narrow, 30, 10, 5);
      await settled(narrow);
      await coversLoaded(narrow);
      await waitForMapTiles(narrow);
      await shoot("photo-map-covers-400-dark.png");
      await narrow.emulateMedia({ colorScheme: "light" });
      await waitForMapTiles(narrow);
      await shoot("photo-map-covers-400-light.png");
    } finally {
      await phone.close();
    }
    expect(errors).toEqual([]);
    await writeFile(
      path.join(output!, "large-map-timings.json"),
      JSON.stringify({ located, ...timings }, null, 2),
    );
    console.log(JSON.stringify({ located, ...timings }));
  } finally {
    provider?.server.close();
    await run("daemon", "stop").catch(() => "");
    await rm(workspace, { recursive: true, force: true });
  }
});
