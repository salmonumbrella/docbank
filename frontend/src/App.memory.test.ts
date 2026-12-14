import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import * as api from "./memoryClient.js";
import { fixture } from "./memory-test-fixtures.js";
import App from "./App.svelte";
import { root } from "./version-test-fixtures.js";
import { UploadReconnect } from "./uploadReconnect.js";

const session = "web_session=synthetic&web_upload_secret=proof";
const button = (name: string) => screen.getByRole("button", { name });
const active = (name: string) => {
  expect(button(name).getAttribute("aria-current")).toBe("page");
  expect(document.querySelectorAll('[aria-label="Workspaces"] [aria-current="page"]')).toHaveLength(
    1,
  );
};
beforeEach(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
});
afterEach(() => {
  cleanup();
  history.replaceState(null, "", "/");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function open(hash = "") {
  history.replaceState(null, "", `/memory#${session}${hash}`);
  const { client } = fixture();
  vi.spyOn(api, "memoryClient").mockReturnValue(client);
  const startUploads = vi.spyOn(UploadReconnect.prototype, "start").mockImplementation(() => {});
  const requests: string[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = input instanceof Request ? input.url : String(input);
    requests.push(url);
    if (url === "/api/v1/path?path=%2F") return Response.json(root);
    if (url.includes("/children"))
      return Response.json({ directory: root, items: [], total: 0, limit: 1000, offset: 0 });
    if (url.includes("processing-profiles")) return Response.json([]);
    return Response.json({ items: [], total: 0, limit: 1000, offset: 0 });
  });
  render(App);
  return { client, requests, startUploads };
}

it("opens Memory without Documents discovery, uploads or shortcuts and loads Documents on exit", async () => {
  const { client, requests, startUploads } = open();
  active("Memory");
  await screen.findByText("restore.md");
  expect(client.collections).toHaveBeenCalledOnce();
  expect(document.title).toBe("Memory · Docbank");
  expect(requests).not.toContain("/api/v1/path?path=%2F");
  expect(startUploads).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: "All files" })).toBeNull();
  await fireEvent.keyDown(window, { key: "?", shiftKey: true });
  expect(screen.queryByRole("dialog")).toBeNull();
  await fireEvent.click(button("Documents"));
  expect(location.pathname).toBe("/");
  active("Documents");
  await waitFor(() => expect(requests).toContain("/api/v1/path?path=%2F"));
  expect(startUploads).toHaveBeenCalledOnce();
  await fireEvent.click(button("Memory"));
  active("Memory");
  history.back();
  await waitFor(() => active("Documents"));
  history.forward();
  await waitFor(() => active("Memory"));
});

it("rejects a mixed fragment without opening a version drawer or substituting a list", async () => {
  const { client, requests } = open(
    "&kind=exact&node=42&version=11111111-1111-4111-8111-111111111111&query=bad",
  );
  await screen.findByRole("alert");
  active("Memory");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(client.collections).not.toHaveBeenCalled();
  expect(client.read).not.toHaveBeenCalled();
  expect(requests.some((url) => /memory|nodes|versions|queries/.test(url))).toBe(false);
  await fireEvent.click(button("Back to Memory"));
  expect(location.hash).toBe("");
  await screen.findByText("restore.md");
  expect(client.collections).toHaveBeenCalledOnce();
});

it("drops a Memory selection on leaving for Photos and restores it on Back", async () => {
  open("&kind=list&v=west&c=ops");
  await fireEvent.click(button("Photos"));
  active("Photos");
  expect(location.hash).toBe("");
  history.back();
  await waitFor(() => active("Memory"));
  expect(location.hash).toBe("#kind=list&v=west&c=ops");
  await screen.findByText("restore.md");
  await fireEvent.click(button("Lock web session"));
  expect(screen.queryByText("restore.md")).toBeNull();
  await waitFor(() => expect(screen.queryByRole("button", { name: "Memory" })).toBeNull());
  expect(location.hash).toBe("");
});

it("reopens the same exact observation from History with a fresh authorization", async () => {
  const { client } = open(
    "&kind=exact&v=west&c=ops&l=one&n=42&id=11111111-1111-4111-8111-111111111111&at=2026-12-08T12%3A00%3A00.123456789Z",
  );
  const { a } = fixture();
  client.history.mockResolvedValue({ rows: [{ observation: a.receipt, checkpoints: [] }] });
  await screen.findByText("Restore A");
  await fireEvent.click(button("History"));
  await fireEvent.click(
    await screen.findByRole("button", { name: "Open observation " + a.receipt.observed_at }),
  );
  await screen.findByText("Restore A");
  expect(client.read).toHaveBeenCalledTimes(2);
  expect(client.collections).not.toHaveBeenCalled();
});
