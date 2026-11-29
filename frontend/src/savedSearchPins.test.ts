import { afterEach, expect, it, vi } from "vite-plus/test";
import {
  loadPins,
  savePins,
  savedSearchPinsKey,
  SavedSearchPins,
} from "./savedSearchPins.svelte.js";

const vault = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const id = "11111111-1111-4111-8111-111111111111";
const id2 = "22222222-2222-4222-8222-222222222222";

afterEach(() => {
  localStorage.clear();
  vi.restoreAllMocks();
});

it("stores only ordered, unique IDs under each vault and rejects malformed envelopes", () => {
  expect(savePins(localStorage, vault, [id, id2, id])).toBe(true);
  expect(JSON.parse(localStorage.getItem(savedSearchPinsKey(vault))!)).toEqual({
    version: 1,
    ids: [id, id2],
  });
  expect(loadPins(localStorage, other)).toEqual([]);
  localStorage.setItem(
    savedSearchPinsKey(vault),
    JSON.stringify({ version: 1, ids: [id], extra: true }),
  );
  expect(loadPins(localStorage, vault)).toEqual([]);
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
    String(url).includes(id)
      ? new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 })
      : new Response("error", { status: 500 }),
  );
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  expect(pins.ids).toEqual([id2]);
  expect(loadPins(localStorage, vault)).toEqual([id2]);
  expect(pins.error).toBeTruthy();
  pins.dispose();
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
  const pins = new SavedSearchPins(failure);
  const oldLoad = pins.load("old", vault);
  await pins.load("new", other);
  finish(
    new Response(JSON.stringify({ code: "unauthorized", detail: "expired" }), { status: 401 }),
  );
  await oldLoad;
  expect(pins.ids).toEqual([]);
  expect(pins.error).toBe("");
  expect(failure).not.toHaveBeenCalled();
  expect(loadPins(localStorage, vault)).toEqual([id]);
  pins.dispose();
});

it("limits pins without modifying storage and reports current authentication failures", async () => {
  const failure = vi.fn();
  const ids = Array.from(
    { length: 10 },
    (_, i) => `${String(i).repeat(8)}-1111-4111-8111-111111111111`,
  );
  savePins(localStorage, vault, ids);
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(JSON.stringify({ code: "unauthorized", detail: "expired" }), { status: 401 }),
  );
  const guarded = new SavedSearchPins(failure);
  await guarded.load("session", vault);
  expect(failure).toHaveBeenCalled();
  expect(guarded.ids).toEqual(ids);
  expect(guarded.toggle({ id: id2, kind: "query" } as never, true)).toBe("full");
  expect(loadPins(localStorage, vault)).toEqual(ids);
  guarded.dispose();
});

it("does not restore a deleted pin when an older load finishes", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch")
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    )
    .mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 }),
    );
  const pins = new SavedSearchPins(vi.fn());
  const loading = pins.load("session", vault);
  await pins.open(id);
  finish(new Response(JSON.stringify(saved), { headers: { ETag: '"1"' } }));
  await loading;
  expect(pins.ids).toEqual([]);
  expect(pins.items).toEqual([]);
  expect(loadPins(localStorage, vault)).toEqual([]);
  pins.dispose();
});

it("merges pin and unpin actions from two tabs with the latest stored IDs", async () => {
  vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("error", { status: 500 }));
  const first = new SavedSearchPins(vi.fn());
  const second = new SavedSearchPins(vi.fn());
  await first.load("session", vault);
  await second.load("session", vault);
  first.toggle({ id, kind: "query" } as never, true);
  second.toggle({ id: id2, kind: "query" } as never, true);
  expect(loadPins(localStorage, vault)).toEqual([id, id2]);
  first.toggle({ id, kind: "query" } as never, false);
  expect(loadPins(localStorage, vault)).toEqual([id2]);
  first.dispose();
  second.dispose();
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
        : Promise.resolve(new Response("error", { status: 500 })),
    );
    const pins = new SavedSearchPins(vi.fn());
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
    finish(new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 }));
    await pending;
    expect(loadPins(localStorage, vault)).toEqual([added]);
    pins.dispose();
  },
);

it("honors the displayed action when another tab already made the same change", async () => {
  vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("error", { status: 500 }));
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  savePins(localStorage, vault, [id]);
  expect(pins.toggle({ id, kind: "query" } as never, true)).toBe("ok");
  expect(loadPins(localStorage, vault)).toEqual([id]);
  savePins(localStorage, vault, []);
  expect(pins.toggle({ id, kind: "query" } as never, false)).toBe("ok");
  expect(loadPins(localStorage, vault)).toEqual([]);
  pins.dispose();
});

it("refreshes another tab after a storage event and checks the latest cap", async () => {
  vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("error", { status: 500 }));
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  const ids = Array.from(
    { length: 10 },
    (_, i) => `${String(i).repeat(8)}-1111-4111-8111-111111111111`,
  );
  savePins(localStorage, vault, ids);
  expect(pins.toggle({ id: id2, kind: "query" } as never, true)).toBe("full");
  expect(loadPins(localStorage, vault)).toEqual(ids);
  savePins(localStorage, vault, [id]);
  window.dispatchEvent(new StorageEvent("storage", { key: savedSearchPinsKey(vault) }));
  expect(pins.ids).toEqual([id]);
  pins.dispose();
});

it("opens a pin after an unrelated list refresh completes", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const receipt = () => new Response(JSON.stringify(saved), { headers: { ETag: '"1"' } });
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(receipt())
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    )
    .mockImplementation(async () => receipt());
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  const opening = pins.open(id);
  await pins.load("session", vault);
  finish(receipt());
  expect(await opening).toMatchObject({ id, payload: saved.payload });
  pins.dispose();
});

it("silently starts without shortcuts when browser preference reads are blocked", async () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  expect(pins.ids).toEqual([]);
  expect(pins.items).toEqual([]);
  expect(pins.error).toBe("");
  expect(pins.toggle({ id, kind: "query" } as never, true)).toBe("blocked");
  pins.dispose();
});

it("does not fetch or open an ID that is not currently pinned", async () => {
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValue(new Response("error", { status: 500 }));
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  expect(await pins.open(id)).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
  pins.dispose();
});

it.each(["unpin", "vault", "session"])(
  "cancels an in-flight open after %s changes",
  async (change) => {
    savePins(localStorage, vault, [id]);
    let finish!: (response: Response) => void;
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response("error", { status: 500 }))
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finish = resolve;
          }),
      );
    const pins = new SavedSearchPins(vi.fn());
    await pins.load("session", vault);
    const opening = pins.open(id);
    if (change === "unpin") savePins(localStorage, vault, []);
    else if (change === "vault") await pins.load("session", other);
    else {
      savePins(localStorage, vault, []);
      await pins.load("new-session", vault);
    }
    finish(new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 }));
    expect(await opening).toBeNull();
    pins.dispose();
  },
);

it("shows and opens a resolved pin while another definition is still pending", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  savePins(localStorage, vault, [id2, id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url) =>
    String(url).includes(id2)
      ? new Promise((resolve) => {
          finish = resolve;
        })
      : new Response(JSON.stringify(saved), { headers: { ETag: '"1"' } }),
  );
  const pins = new SavedSearchPins(vi.fn());
  const loading = pins.load("session", vault);
  await vi.waitFor(() => expect(pins.items.map((item) => item.id)).toEqual([id]));
  expect(await pins.open(id)).toMatchObject({ id });
  finish(new Response("error", { status: 500 }));
  await loading;
  pins.dispose();
});

it("rechecks an opening definition after a refresh observes a newer revision", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const receipt = (revision: number) =>
    new Response(
      JSON.stringify({ ...saved, name: revision === 2 ? "Updated" : "Test", revision }),
      { headers: { ETag: `"${revision}"` } },
    );
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(receipt(1))
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    )
    .mockImplementation(async () => receipt(2));
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  const opening = pins.open(id);
  await pins.load("session", vault);
  finish(receipt(1));
  expect(await opening).toMatchObject({ revision: 2, name: "Updated" });
  pins.dispose();
});

it.each(['{"version":2,"ids":["future"]}', '{"version":1,"ids":[],"extra":true}', "not-json"])(
  "preserves unreadable preference data when pinning or pruning: %s",
  async (raw) => {
    savePins(localStorage, vault, [id]);
    let finish!: (response: Response) => void;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
    const pins = new SavedSearchPins(vi.fn());
    const loading = pins.load("session", vault);
    localStorage.setItem(savedSearchPinsKey(vault), raw);
    expect(pins.toggle({ id: id2, kind: "query" } as never, true)).toBe("incompatible");
    finish(new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 }));
    await loading;
    expect(localStorage.getItem(savedSearchPinsKey(vault))).toBe(raw);
    pins.dispose();
  },
);

it("keeps known pins and offers retry when a same-vault preference read fails, then recovers", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  savePins(localStorage, vault, [id]);
  vi.spyOn(globalThis, "fetch").mockImplementation(
    async () => new Response(JSON.stringify(saved), { headers: { ETag: '"1"' } }),
  );
  const pins = new SavedSearchPins(vi.fn());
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
  pins.dispose();
});

it("bounds freshness retries and fails instead of opening an older definition", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Test",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const receipt = (revision: number) =>
    new Response(JSON.stringify({ ...saved, revision }), { headers: { ETag: `"${revision}"` } });
  savePins(localStorage, vault, [id]);
  let reads = 0;
  vi.spyOn(globalThis, "fetch").mockImplementation(async () => {
    if (++reads > 5) throw new Error("unbounded retries");
    return receipt(reads === 1 ? 2 : 1);
  });
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  await expect(pins.open(id)).rejects.not.toThrow("unbounded retries");
  expect(reads).toBeLessThanOrEqual(5);
  pins.dispose();
});

it("does not prune an unsupported envelope that appears while opening a pin", async () => {
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(new Response("error", { status: 500 }))
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  const opening = pins.open(id);
  const raw = JSON.stringify({ version: 2, ids: [id] });
  localStorage.setItem(savedSearchPinsKey(vault), raw);
  finish(new Response(JSON.stringify({ code: "not_found", detail: "missing" }), { status: 404 }));
  expect(await opening).toBeNull();
  expect(localStorage.getItem(savedSearchPinsKey(vault))).toBe(raw);
  pins.dispose();
});

it("updates the visible label from a newly opened definition", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Before",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const receipt = (name: string, revision: number) =>
    new Response(JSON.stringify({ ...saved, name, revision }), {
      headers: { ETag: `"${revision}"` },
    });
  savePins(localStorage, vault, [id]);
  vi.spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(receipt("Before", 1))
    .mockResolvedValueOnce(receipt("After", 2));
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  expect((await pins.open(id))?.name).toBe("After");
  expect(pins.items.map((item) => item.name)).toEqual(["After"]);
  pins.dispose();
});

it("reports an incompatible envelope on startup and does not overwrite it", async () => {
  const raw = '{"version":2,"ids":[]}';
  localStorage.setItem(savedSearchPinsKey(vault), raw);
  const pins = new SavedSearchPins(vi.fn());
  await pins.load("session", vault);
  expect(pins.error).toMatch(/incompatible/i);
  expect(pins.toggle({ id, kind: "query" } as never, true)).toBe("incompatible");
  expect(localStorage.getItem(savedSearchPinsKey(vault))).toBe(raw);
  pins.dispose();
});

it("keeps a newer opened revision when an older refresh arrives and publishes other pins", async () => {
  const { createHash } = await import("node:crypto");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const record = (queryID: string, name: string, revision: number) => ({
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
  const receipt = (queryID: string, name: string, revision: number) =>
    new Response(JSON.stringify(record(queryID, name, revision)), {
      headers: { ETag: `"${revision}"` },
    });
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
  const pins = new SavedSearchPins(vi.fn());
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
  pins.dispose();
});

it("lets the definition coordinator finish while shortcut refresh continues independently", async () => {
  const { createHash } = await import("node:crypto");
  const { refreshDefinitionViews } = await import("./savedQueries.js");
  const canonical =
    '{"filters":{"extensions":["pdf"],"no_tags":true},"mode":"hybrid","sort":{"direction":"desc","field":"size"},"syntax":"advanced","text":"alpha OR beta","v":1}';
  const saved = {
    id,
    name: "Refreshed",
    description: "",
    kind: "query",
    payload: JSON.parse(canonical),
    revision: 1,
    fingerprint: `sha256:${createHash("sha256").update(canonical).digest("hex")}`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const receipt = (name = "Refreshed") =>
    new Response(JSON.stringify({ ...saved, name }), { headers: { ETag: '"1"' } });
  savePins(localStorage, vault, [id]);
  let finish!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(receipt("Before"))
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    )
    .mockResolvedValueOnce(new Response("error", { status: 500 }))
    .mockImplementation(async () => receipt());
  const pins = new SavedSearchPins(vi.fn());
  try {
    await pins.load("session", vault);
    let complete = false;
    const refresh = refreshDefinitionViews("session").then(() => {
      complete = true;
    });
    try {
      await vi.waitFor(() => expect(complete).toBe(true), { timeout: 250 });
    } finally {
      finish(receipt());
    }
    await refresh;
    await vi.waitFor(() => expect(pins.items[0]?.name).toBe("Refreshed"));
    await refreshDefinitionViews("session");
    await vi.waitFor(() => expect(pins.error).toBe("Shortcuts unavailable"));
    await pins.load("session", vault);
    expect(pins.error).toBe("");
    expect(pins.items[0]?.name).toBe("Refreshed");
  } finally {
    pins.dispose();
  }
});
