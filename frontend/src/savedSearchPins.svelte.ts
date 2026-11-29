import { APIError } from "./api-transport.js";
import { localPreferenceStorage } from "./browser-storage.js";
import { getSavedQuery, subscribeSavedQueries, uuid, type SavedQuery } from "./savedQueries.js";
import { isTagHotkeyVaultID } from "./tag-hotkeys.js";

export const PIN_LIMIT = 10;
type StorageRead = Pick<Storage, "getItem">;
type StorageWrite = Pick<Storage, "setItem">;
export const savedSearchPinsKey = (vaultID: string) => `docbank:saved-search-pins:v1:${vaultID}`;

function normalized(value: unknown): string[] | undefined {
  if (!Array.isArray(value) || value.some((id) => typeof id !== "string" || !uuid.test(id))) return;
  const ids = [...new Set(value)] as string[];
  return ids.length <= PIN_LIMIT ? ids : undefined;
}

function readPins(storage: StorageRead, vaultID: string): string[] | undefined {
  if (!isTagHotkeyVaultID(vaultID)) return;
  let value: string | null;
  try {
    value = storage.getItem(savedSearchPinsKey(vaultID));
  } catch {
    return;
  }
  try {
    const raw: unknown = JSON.parse(value ?? "null");
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return [];
    const envelope = raw as Record<string, unknown>;
    if (
      envelope.version !== 1 ||
      Object.keys(envelope).some((key) => key !== "version" && key !== "ids")
    )
      return [];
    return normalized(envelope.ids) ?? [];
  } catch {
    return [];
  }
}

export function loadPins(storage: StorageRead, vaultID: string): string[] {
  return readPins(storage, vaultID) ?? [];
}

export function savePins(storage: StorageWrite, vaultID: string, ids: string[]): boolean {
  const value = normalized(ids);
  if (!isTagHotkeyVaultID(vaultID) || !value) return false;
  try {
    storage.setItem(savedSearchPinsKey(vaultID), JSON.stringify({ version: 1, ids: value }));
    return true;
  } catch {
    return false;
  }
}

export class SavedSearchPins {
  items = $state<SavedQuery[]>([]);
  ids = $state<string[]>([]);
  error = $state("");
  vaultID = $state("");
  private session = "";
  private generation = 0;
  private unsubscribe: () => void;
  private storageChanged = (event: StorageEvent) => {
    if (this.vaultID && (event.key === savedSearchPinsKey(this.vaultID) || event.key === null))
      void this.load(this.session, this.vaultID);
  };

  constructor(private onauthfailure: (cause: unknown) => void) {
    globalThis.addEventListener("storage", this.storageChanged);
    this.unsubscribe = subscribeSavedQueries((session) => {
      if (session === this.session && this.vaultID) return this.load(session, this.vaultID);
    });
  }

  async load(session: string, vaultID: string): Promise<void> {
    const request = ++this.generation;
    if (this.session !== session || this.vaultID !== vaultID) this.items = [];
    this.session = session;
    this.vaultID = vaultID;
    const previous = new Map(this.items.map((item) => [item.id, item]));
    const storage = localPreferenceStorage();
    const ids = storage ? loadPins(storage, vaultID) : [];
    this.ids = ids;
    this.error = "";
    const results = await Promise.all(
      ids.map(async (id) => {
        try {
          return { id, saved: await getSavedQuery(session, id) };
        } catch (cause) {
          return { id, cause };
        }
      }),
    );
    if (request !== this.generation) return;
    const invalid = new Set<string>();
    const items: SavedQuery[] = [];
    for (const result of results) {
      if (result.saved?.kind === "query") {
        items.push(result.saved);
      } else if (result.saved || (result.cause instanceof APIError && result.cause.status === 404))
        invalid.add(result.id);
      else {
        const existing = previous.get(result.id);
        if (existing) items.push(existing);
        if (result.cause instanceof APIError && result.cause.status === 401) {
          this.onauthfailure(result.cause);
          return;
        }
        this.error = "Shortcuts unavailable";
      }
    }
    if (request !== this.generation) return;
    const latest = storage && readPins(storage, vaultID);
    if (!latest) {
      this.error = "Shortcuts unavailable";
      return;
    }
    const kept = latest.filter((id) => !invalid.has(id));
    if (kept.length !== latest.length && !savePins(storage, vaultID, kept)) {
      this.error = "Shortcuts unavailable";
      return;
    }
    this.ids = kept;
    this.items = items.filter((item) => kept.includes(item.id));
    if (kept.some((id) => !ids.includes(id))) void this.load(session, vaultID);
  }

  toggle(saved: SavedQuery, pin: boolean): "ok" | "full" | "blocked" {
    if (!this.vaultID || saved.kind !== "query") return "blocked";
    const storage = localPreferenceStorage();
    const latest = storage && readPins(storage, this.vaultID);
    if (!latest) return "blocked";
    const present = latest.includes(saved.id);
    if (pin && !present && latest.length >= PIN_LIMIT) {
      void this.load(this.session, this.vaultID);
      return "full";
    }
    const ids = pin
      ? present
        ? latest
        : [...latest, saved.id]
      : latest.filter((id) => id !== saved.id);
    if (!savePins(storage, this.vaultID, ids)) return "blocked";
    ++this.generation;
    this.ids = ids;
    this.items = pin
      ? [...this.items.filter((item) => item.id !== saved.id), saved]
      : this.items.filter((item) => item.id !== saved.id);
    void this.load(this.session, this.vaultID);
    return "ok";
  }

  async open(id: string): Promise<SavedQuery | undefined | null> {
    const request = this.generation;
    const session = this.session;
    try {
      const saved = await getSavedQuery(session, id);
      if (request !== this.generation || !this.ids.includes(id)) return null;
      if (saved.kind === "query") return saved;
    } catch (cause) {
      if (request !== this.generation) return null;
      if (!(cause instanceof APIError && cause.status === 404)) throw cause;
    }
    if (request !== this.generation) return null;
    const storage = localPreferenceStorage();
    const latest = storage && readPins(storage, this.vaultID);
    const ids = latest?.filter((value) => value !== id);
    if (storage && ids && savePins(storage, this.vaultID, ids)) {
      ++this.generation;
      this.ids = ids;
      this.items = this.items.filter((item) => ids.includes(item.id));
      void this.load(this.session, this.vaultID);
    } else {
      this.error = "Shortcuts unavailable";
      throw new Error("This browser blocked saving sidebar shortcuts.");
    }
  }

  clear(): void {
    ++this.generation;
    this.session = "";
    this.vaultID = "";
    this.ids = [];
    this.items = [];
    this.error = "";
  }
  dispose(): void {
    this.clear();
    this.unsubscribe();
    globalThis.removeEventListener("storage", this.storageChanged);
  }
}
