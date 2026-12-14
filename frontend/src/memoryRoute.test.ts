import { afterEach, expect, it } from "vite-plus/test";
import { takeFragmentSession } from "./browser-session.js";
import { memoryPath, parseMemory, type Exact } from "./memoryRoute.js";
import { webPath, webURL } from "./web-path.js";

const id = "11111111-1111-4111-8111-111111111111";
const exact: Exact = { kind: "exact", v: "west", c: "ops", l: "one", n: 42, id };
const base = "#kind=exact&v=west&c=ops&l=one";
const fragment = base + "&n=42&id=" + id;

afterEach(() => {
  history.replaceState(null, "", "/");
  document.querySelector('meta[name="docbank-base-path"]')?.remove();
});

it("round-trips home, scoped lists, lineage selections and exact versions", () => {
  expect(memoryPath({ kind: "home" })).toBe("/memory");
  expect(parseMemory("")).toEqual({ kind: "home" });
  expect(parseMemory("#")).toEqual({ kind: "home" });
  for (const [selection, hash] of [
    [{ kind: "list", v: "west", c: "ops" }, "#kind=list&v=west&c=ops"],
    [{ kind: "current", v: "west", c: "a&b", l: "a+b" }, "#kind=current&v=west&c=a%26b&l=a%2Bb"],
    [exact, fragment],
  ] as const) {
    expect(memoryPath(selection)).toBe("/memory" + hash);
    expect(parseMemory(hash)).toEqual(selection);
  }
});

it("keeps nanoseconds through a mounted launcher without copying credentials or unrelated fields", () => {
  const meta = document.createElement("meta");
  meta.name = "docbank-base-path";
  meta.content = "/tools/archive";
  document.head.append(meta);
  history.replaceState(null, "", "/tools/archive/?q=secret#node=42&version=" + id);
  const pinned = { ...exact, at: "2024-02-29T10:11:12.123456789Z" };
  const selection = { ...pinned, path: "hidden.md", web_session: "secret" };
  const link = webURL(memoryPath(selection));
  expect(link).toBe("/tools/archive/memory" + fragment + "&at=2024-02-29T10%3A11%3A12.123456789Z");
  history.replaceState(null, "", link + "&web_session=synthetic&web_upload_secret=proof");
  expect(parseMemory(location.hash)).toBe("invalid");
  takeFragmentSession();
  expect(webPath()).toBe("/memory");
  expect(parseMemory(location.hash)).toEqual(pinned);
  expect(location.pathname + location.hash).toBe(link);
});

it("rejects incomplete, repeated and mixed evidence links without falling back to current", () => {
  for (const hash of [
    base,
    base + "&n=42",
    base + "&id=" + id,
    base + "&n=42&id=bad",
    fragment + "&node=42",
    fragment + "&path=restore.md",
    fragment + "&version=" + id,
    "#node=42&version=" + id,
    "#v=west&c=ops",
    "#kind=list&v=west",
    "#kind=list&c=ops",
    "#kind=list&v=west&c=ops&l=one",
    "#kind=current&v=west&c=ops",
    "#kind=current&v=west&c=ops&l=one&at=2026-02-01T00:00:00Z",
    "#kind=current&v=west&c=ops&l=one&n=42",
    "#kind=other&v=west&c=ops",
    fragment + "&%6E=7",
    fragment + "&web_session=secret",
    fragment + "&web_upload_secret=proof",
  ]) {
    expect(parseMemory(hash), hash).toBe("invalid");
  }
  const params = new URLSearchParams(fragment.slice(1) + "&at=2026-01-01T00:00:00Z");
  for (const [key, value] of params) {
    expect(parseMemory("#" + params + "&" + key + "=" + value), key).toBe("invalid");
    const empty = new URLSearchParams(params);
    empty.set(key, "");
    expect(parseMemory("#" + empty), key).toBe("invalid");
  }
});

it("requires nonblank identifiers, a positive safe decimal node and a canonical version UUID", () => {
  for (const node of ["0", "-1", "01", "1.5", "2e1", "0xff", "%2B1", "9007199254740992"]) {
    expect(parseMemory(base + "&n=" + node + "&id=" + id), node).toBe("invalid");
  }
  for (const value of [
    id.replaceAll("-", ""),
    id.replace("1", "A"),
    id + "x",
    id.replace("8", "0"),
  ]) {
    expect(parseMemory(base + "&n=42&id=" + value), value).toBe("invalid");
  }
  for (const value of ["%20", "%00", "%ff", "%ZZ"]) {
    expect(parseMemory(fragment.replace("west", value)), value).toBe("invalid");
  }
});

it("only accepts real UTC observation times up to nanosecond precision", () => {
  for (const at of ["2026-01-01T00:00:00Z", "2026-01-01T00:00:00.01Z"]) {
    expect(parseMemory(fragment + "&at=" + at)).toEqual({ ...exact, at });
  }
  for (const at of [
    "2026-02-29T00:00:00Z",
    "2026-02-01T24:00:00Z",
    "2026-02-01T00:00:00.1234567890Z",
    "2026-02-01T00:00:00-08:00",
    "2026-02-01T00:00:00",
    "2026-02-01",
    "yesterday",
  ]) {
    expect(parseMemory(fragment + "&at=" + at), at).toBe("invalid");
  }
});
