import { createHash } from "node:crypto";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { savePins, savedSearchPinsKey, SavedSearchPins } from "./savedSearchPins.svelte.js";

const vault = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const id = "11111111-1111-4111-8111-111111111111";
const id2 = "22222222-2222-4222-8222-222222222222";
const canonical =
  '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
const record = (queryID = id, name = "Test", revision = 1) => ({
  id: queryID,
  name,
  description: "",
  kind: "query",
  payload: JSON.parse(canonical),
  revision,
  fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
});
const receipt = (queryID = id, name = "Test", revision = 1) =>
  new Response(JSON.stringify(record(queryID, name, revision)), {
    headers: { ETag: `"${revision}"` },
  });
const problems = {
  401: ["Unauthorized", "unauthorized"],
  404: ["Not Found", "not_found"],
  500: ["Internal Server Error", "internal"],
} as const;
// The daemon's error shape (internal/api/errors.go): problem+json with title, status and code.
const problem = (status: keyof typeof problems) =>
  Response.json(
    { title: problems[status][0], status, detail: problems[status][0], code: problems[status][1] },
    { status, headers: { "Content-Type": "application/problem+json" } },
  );
function held() {
  let finish!: (response: Response) => void;
  const response = new Promise<Response>((resolve) => {
    finish = resolve;
  });
  return { response: () => response, finish };
}
const stored = (vaultID = vault): string[] =>
  JSON.parse(localStorage.getItem(savedSearchPinsKey(vaultID)) ?? '{"ids":[]}').ids;
const tenIDs = Array.from(
  { length: 10 },
  (_, i) => `${String(i).repeat(8)}-1111-4111-8111-111111111111`,
);
const created: SavedSearchPins[] = [];
function tracked(onauthfailure: (cause: unknown) => void = vi.fn()) {
  const pins = new SavedSearchPins(onauthfailure);
  created.push(pins);
  return pins;
}

// Dispose every instance even when a test fails, so a leaked subscriber cannot
// consume a later test's queued responses.
afterEach(() => {
  for (const pins of created.splice(0)) pins.dispose();
  localStorage.clear();
  vi.restoreAllMocks();
});

it("stores only ordered, unique IDs under each vault and reports blocked writes", () => {
  expect(savePins(localStorage, vault, [id, id2, id])).toBe(true);
  expect(JSON.parse(localStorage.getItem(savedSearchPinsKey(vault))!)).toEqual({
    version: 1,
    ids: [id, id2],
  });
  expect(stored(other)).toEqual([]);
  expect(
    savePins(
      {
        setItem() {
          throw new Error("blocked");
        },
      },
      vault,
      [id],
    ),
  ).toBe(false);
});

it("resolves pins by ID, removes deleted definitions, and keeps transient failures", async () => {
  savePins(localStorage, vault, [id, id2]);
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url) =>
    String(url).includes(id) ? problem(404) : problem(500),
  );
  const pins = tracked();
  await pins.load("session", vault);
  expect(pins.ids).toEqual([id2]);
  expect(stored()).toEqual([id2]);
  expect(pins.error).toBeTruthy();
});

it("drops a load that finishes after the vault changes", async () => {
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(
    () =>
      new Promise((resolve) => {
        finish = resolve;
      }),
  );
  const failure = vi.fn();
  const pins = tracked(failure);
  const oldLoad = pins.load("old", vault);
  await pins.load("new", other);
  finish(problem(401));
  await oldLoad;
  expect(pins.ids).toEqual([]);
  expect(pins.error).toBe("");
  expect(failure).not.toHaveBeenCalled();
  expect(stored()).toEqual([id]);
});

it("reports current authentication failures and keeps the stored pins", async () => {
  const failure = vi.fn();
  savePins(localStorage, vault, tenIDs);
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => problem(401));
  const pins = tracked(failure);
  await pins.load("session", vault);
  expect(failure).toHaveBeenCalled();
  expect(pins.ids).toEqual(tenIDs);
  expect(stored()).toEqual(tenIDs);
});

// "another tab" bumps no generation, so it checks that a load publishes against
// the latest stored IDs rather than the IDs it started with.
it.each(["this tab's open", "another tab"])(
  "does not restore a pin deleted by %s when an older load finishes",
  async (deletion) => {
    savePins(localStorage, vault, [id]);
    const pending = held();
    vi.spyOn(globalThis, "fetch")
      .mockImplementationOnce(pending.response)
      .mockImplementationOnce(async () => problem(404));
    const pins = tracked();
    const loading = pins.load("session", vault);
    if (deletion === "another tab") savePins(localStorage, vault, []);
    else await pins.open(id);
    pending.finish(receipt());
    await loading;
    expect(pins.ids).toEqual([]);
    expect(pins.items).toEqual([]);
    expect(stored()).toEqual([]);
  },
);

it("applies pin and unpin actions to the latest IDs stored by other tabs", async () => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => problem(500));
  const first = tracked();
  const second = tracked();
  await first.load("session", vault);
  await second.load("session", vault);
  first.toggle({ id, kind: "query" } as never, true);
  second.toggle({ id: id2, kind: "query" } as never, true);
  expect(stored()).toEqual([id, id2]);
  first.toggle({ id, kind: "query" } as never, false);
  expect(stored()).toEqual([id2]);
  // Another tab already made the change this tab shows as pending.
  savePins(localStorage, vault, [id2, id]);
  expect(first.toggle({ id, kind: "query" } as never, true)).toBe("ok");
  expect(stored()).toEqual([id2, id]);
  savePins(localStorage, vault, [id2]);
  expect(first.toggle({ id, kind: "query" } as never, false)).toBe("ok");
  expect(stored()).toEqual([id2]);
});

it.each(["load", "open"])(
  "prunes only confirmed invalid IDs from latest storage on %s",
  async (operation) => {
    savePins(localStorage, vault, [id, id2]);
    let finish!: (response: Response) => void;
    vi.spyOn(globalThis, "fetch").mockImplementation((url) =>
      String(url).includes(id)
        ? new Promise((resolve) => {
            finish = resolve;
          })
        : Promise.resolve(problem(500)),
    );
    const pins = tracked();
    let pending: Promise<unknown>;
    if (operation === "load") pending = pins.load("session", vault);
    else {
      savePins(localStorage, vault, []);
      await pins.load("session", vault);
      savePins(localStorage, vault, [id, id2]);
      pending = pins.open(id);
    }
    const added = "33333333-3333-4333-8333-333333333333";
    savePins(localStorage, vault, [id, added]);
    finish(problem(404));
    await pending;
    expect(stored()).toEqual([added]);
  },
);

it("refreshes another tab after a storage event and checks the latest cap", async () => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => problem(500));
  const pins = tracked();
  await pins.load("session", vault);
  savePins(localStorage, vault, tenIDs);
  expect(pins.toggle({ id: id2, kind: "query" } as never, true)).toBe("full");
  expect(stored()).toEqual(tenIDs);
  savePins(localStorage, vault, [id]);
  window.dispatchEvent(new StorageEvent("storage", { key: savedSearchPinsKey(vault) }));
  expect(pins.ids).toEqual([id]);
});

it("silently starts without shortcuts when browser preference reads are blocked", async () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  const pins = tracked();
  await pins.load("session", vault);
  expect(pins.ids).toEqual([]);
  expect(pins.items).toEqual([]);
  expect(pins.error).toBe("");
  expect(pins.toggle({ id, kind: "query" } as never, true)).toBe("blocked");
});

it("does not fetch or open an ID that is not currently pinned", async () => {
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async () => problem(500));
  const pins = tracked();
  await pins.load("session", vault);
  expect(await pins.open(id)).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});

it.each(["unpin", "vault", "session"])(
  "cancels an in-flight open after %s changes",
  async (change) => {
    savePins(localStorage, vault, [id]);
    const pending = held();
    vi.spyOn(globalThis, "fetch")
      .mockImplementationOnce(async () => problem(500))
      .mockImplementationOnce(pending.response)
      .mockImplementation(async () => receipt());
    const pins = tracked();
    await pins.load("session", vault);
    const opening = pins.open(id);
    if (change === "unpin") savePins(localStorage, vault, []);
    else if (change === "vault") await pins.load("session", other);
    else await pins.load("new-session", vault);
    // A valid definition, so only the post-read currency check can refuse it.
    pending.finish(receipt());
    expect(await opening).toBeNull();
  },
);

it("shows and opens a resolved pin while another definition is still pending", async () => {
  savePins(localStorage, vault, [id2, id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url) =>
    String(url).includes(id2)
      ? new Promise((resolve) => {
          finish = resolve;
        })
      : receipt(),
  );
  const pins = tracked();
  const loading = pins.load("session", vault);
  await vi.waitFor(() => expect(pins.items.map((item) => item.id)).toEqual([id]));
  expect(await pins.open(id)).toMatchObject({ id });
  finish(problem(500));
  await loading;
});

it("rechecks an opening definition after a refresh observes a newer revision", async () => {
  savePins(localStorage, vault, [id]);
  const pending = held();
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementationOnce(async () => receipt(id, "Test", 1))
    .mockImplementationOnce(pending.response)
    .mockImplementation(async () => receipt(id, "Updated", 2));
  const pins = tracked();
  await pins.load("session", vault);
  const opening = pins.open(id);
  await pins.load("session", vault);
  pending.finish(receipt(id, "Test", 1));
  expect(await opening).toMatchObject({ revision: 2, name: "Updated" });
  // load, refresh, the stale open read, and one bounded re-read.
  expect(fetch).toHaveBeenCalledTimes(4);
});

it.each(
  ['{"version":2,"ids":["future"]}', '{"version":1,"ids":[],"extra":true}', "not-json"].flatMap(
    (raw) => [
      ["load", raw],
      ["open", raw],
    ],
  ),
)("preserves unreadable preference data that appears during %s: %s", async (operation, raw) => {
  savePins(localStorage, vault, [id]);
  const fetch = vi.spyOn(globalThis, "fetch");
  const pins = tracked();
  if (operation === "open") {
    fetch.mockImplementationOnce(async () => problem(500));
    await pins.load("session", vault);
  }
  const pending = held();
  fetch.mockImplementation(pending.response);
  const running = operation === "load" ? pins.load("session", vault) : pins.open(id);
  localStorage.setItem(savedSearchPinsKey(vault), raw);
  if (operation === "load")
    expect(pins.toggle({ id: id2, kind: "query" } as never, true)).toBe("incompatible");
  pending.finish(problem(404));
  const opened = await running;
  if (operation === "open") expect(opened).toBeNull();
  expect(localStorage.getItem(savedSearchPinsKey(vault))).toBe(raw);
});

it("keeps known pins and offers retry when a same-vault preference read fails, then recovers", async () => {
  savePins(localStorage, vault, [id]);
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => receipt());
  const pins = tracked();
  await pins.load("session", vault);
  const read = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  await pins.load("session", vault);
  expect(pins.ids).toEqual([id]);
  expect(pins.items.map((item) => item.id)).toEqual([id]);
  expect(pins.error).toBeTruthy();
  read.mockRestore();
  await pins.load("session", vault);
  expect(pins.items.map((item) => item.id)).toEqual([id]);
  expect(pins.error).toBe("");
});

it("bounds freshness retries and fails instead of opening an older definition", async () => {
  savePins(localStorage, vault, [id]);
  let reads = 0;
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => {
    if (++reads > 5) throw new Error("unbounded retries");
    return receipt(id, "Test", reads === 1 ? 2 : 1);
  });
  const pins = tracked();
  await pins.load("session", vault);
  await expect(pins.open(id)).rejects.toThrow(/changed while opening/);
  expect(reads).toBeLessThanOrEqual(5);
});

it("updates the visible label from a newly opened definition", async () => {
  savePins(localStorage, vault, [id]);
  vi.spyOn(globalThis, "fetch")
    .mockImplementationOnce(async () => receipt(id, "Before", 1))
    .mockImplementationOnce(async () => receipt(id, "After", 2));
  const pins = tracked();
  await pins.load("session", vault);
  expect((await pins.open(id))?.name).toBe("After");
  expect(pins.items.map((item) => item.name)).toEqual(["After"]);
});

it.each(['{"version":2,"ids":[]}', `{"version":1,"ids":["${id}"],"extra":true}`])(
  "reports an incompatible envelope on startup and shows no pins: %s",
  async (raw) => {
    localStorage.setItem(savedSearchPinsKey(vault), raw);
    const pins = tracked();
    await pins.load("session", vault);
    expect(pins.error).toMatch(/incompatible/i);
    expect(pins.ids).toEqual([]);
  },
);

it("keeps a newer opened revision when an older refresh arrives and publishes other pins", async () => {
  savePins(localStorage, vault, [id, id2]);
  let firstReads = 0,
    secondReads = 0;
  let finishFirst!: (response: Response) => void;
  let finishSecond!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url) => {
    if (String(url).endsWith(id)) {
      if (++firstReads === 2)
        return new Promise((resolve) => {
          finishFirst = resolve;
        });
      return firstReads === 1 ? receipt(id, "Old", 1) : receipt(id, "New", 2);
    }
    if (++secondReads === 2)
      return new Promise((resolve) => {
        finishSecond = resolve;
      });
    return receipt(id2, "Other", 1);
  });
  const pins = tracked();
  await pins.load("session", vault);
  const refreshing = pins.load("session", vault);
  expect(await pins.open(id)).toMatchObject({ name: "New", revision: 2 });
  expect(pins.items[0]).toMatchObject({ name: "New", revision: 2 });
  finishFirst(receipt(id, "Old", 1));
  finishSecond(receipt(id2, "Other updated", 2));
  await refreshing;
  expect(pins.ids).toEqual([id, id2]);
  expect(pins.items).toMatchObject([
    { name: "New", revision: 2 },
    { name: "Other updated", revision: 2 },
  ]);
});

it("lets the definition coordinator finish while shortcut refresh continues independently", async () => {
  const { refreshDefinitionViews } = await import("./savedQueries.js");
  savePins(localStorage, vault, [id]);
  const pending = held();
  vi.spyOn(globalThis, "fetch")
    .mockImplementationOnce(async () => receipt(id, "Before"))
    .mockImplementationOnce(pending.response);
  const pins = tracked();
  await pins.load("session", vault);
  let complete = false;
  const refresh = refreshDefinitionViews("session").then(() => {
    complete = true;
  });
  try {
    await vi.waitFor(() => expect(complete).toBe(true), { timeout: 250 });
  } finally {
    pending.finish(receipt(id, "Refreshed"));
  }
  await refresh;
  await vi.waitFor(() => expect(pins.items[0]?.name).toBe("Refreshed"));
});
