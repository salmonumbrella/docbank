import { afterEach, expect, it, vi } from "vite-plus/test";
import { mapTiles, sessionSource } from "./photoMap.js";

afterEach(() => {
  document.querySelectorAll('meta[name="docbank-map-tiles"]').forEach((meta) => meta.remove());
  vi.unstubAllGlobals();
});

const embed = (content: unknown) => {
  const meta = document.createElement("meta");
  meta.name = "docbank-map-tiles";
  meta.content = JSON.stringify(content);
  document.head.append(meta);
};
const providerTiles = {
  tile_url: "/api/daemon/web-map-tiles/{z}/{x}/{y}",
  host: "tiles.example.org",
  attribution: "Example provider",
  max_zoom: 17,
  provider: "custom",
};
const archiveTiles = {
  tile_url: "",
  pmtiles_url: "/api/daemon/web-map-pmtiles",
  host: "",
  attribution: "© OpenStreetMap contributors",
  max_zoom: 19,
  provider: "custom",
};

it.each([
  ["the same-origin tile template, provider host, attribution and max zoom", providerTiles],
  ["a local archive route", archiveTiles],
])("reads %s", (_, tiles) => {
  embed(tiles);
  expect(mapTiles()).toEqual(tiles);
});

it("reports the offline outline when no provider is embedded", () => {
  expect(mapTiles()).toEqual({
    tile_url: "",
    host: "",
    attribution: "",
    max_zoom: 19,
    provider: "off",
  });
});

it("rejects a malformed local archive route", () => {
  embed({ ...archiveTiles, pmtiles_url: 7 });
  expect(() => mapTiles()).toThrow("invalid");
});

const archive = "/api/daemon/web-map-pmtiles";
const partial = (body: string) => new Response(body, { status: 206 });

it("reads an archive range with one Range header and the session, nowhere else", async () => {
  const fetcher = vi.fn((_url: string, _init: RequestInit) => Promise.resolve(partial("abcd")));
  vi.stubGlobal("fetch", fetcher);
  const source = sessionSource(archive, "tab");
  expect(source.getKey()).toBe(archive);
  const { data } = await source.getBytes(10, 4);
  expect(new TextDecoder().decode(data)).toBe("abcd");
  const [url, init] = fetcher.mock.calls[0]!;
  expect(url).toBe(archive);
  const headers = new Headers(init.headers);
  expect(headers.get("Range")).toBe("bytes=10-13");
  expect(headers.get("X-Docbank-Web-Session")).toBe("tab");
  expect(init.credentials).toBe("same-origin");
});

it("refuses a whole-file or oversized answer to a range", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(new Response("whole", { status: 200 })));
  await expect(sessionSource(archive, "tab").getBytes(0, 5)).rejects.toThrow("byte range");
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(partial("too long")));
  await expect(sessionSource(archive, "tab").getBytes(0, 3)).rejects.toThrow("too many bytes");
});

it.each([
  [401, true],
  [403, true],
  [502, false],
])("reports a %i archive read as an authentication failure: %s", async (status, reported) => {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockResolvedValueOnce(Response.json({ detail: "refused" }, { status })),
  );
  const onauthfailure = vi.fn();
  await expect(sessionSource(archive, "tab", onauthfailure).getBytes(0, 5)).rejects.toMatchObject({
    status,
  });
  expect(onauthfailure).toHaveBeenCalledTimes(reported ? 1 : 0);
});
