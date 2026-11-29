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

export function loadPins(storage: StorageRead, vaultID: string): string[] {
  if (!isTagHotkeyVaultID(vaultID)) return [];
  try {
    const raw: unknown = JSON.parse(storage.getItem(savedSearchPinsKey(vaultID)) ?? "null");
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

  constructor(private onauthfailure: (cause: unknown) => void) {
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
    const kept: string[] = [];
    const items: SavedQuery[] = [];
    for (const result of results) {
      if (result.saved?.kind === "query") {
        kept.push(result.id);
        items.push(result.saved);
      } else if (result.saved || (result.cause instanceof APIError && result.cause.status === 404))
        continue;
      else {
        kept.push(result.id);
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
    if (kept.length !== ids.length && (!storage || !savePins(storage, vaultID, kept))) {
      this.error = "Shortcuts unavailable";
      this.ids = ids;
    } else this.ids = kept;
    this.items = items;
  }

  toggle(saved: SavedQuery): boolean {
    if (!this.vaultID || saved.kind !== "query") return false;
    const pinned = this.ids.includes(saved.id);
    const ids = pinned ? this.ids.filter((id) => id !== saved.id) : [...this.ids, saved.id];
    const storage = localPreferenceStorage();
    if (!storage || !savePins(storage, this.vaultID, ids)) return false;
    ++this.generation;
    this.ids = ids;
    this.items = pinned
      ? this.items.filter((item) => item.id !== saved.id)
      : [...this.items, saved];
    void this.load(this.session, this.vaultID);
    return true;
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
    const ids = this.ids.filter((value) => value !== id);
    const storage = localPreferenceStorage();
    if (storage && savePins(storage, this.vaultID, ids)) {
      ++this.generation;
      this.ids = ids;
      this.items = this.items.filter((item) => item.id !== id);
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
  }
}
