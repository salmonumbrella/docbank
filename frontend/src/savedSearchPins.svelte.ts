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

function readPins(storage: StorageRead, vaultID: string): string[] | null | undefined {
  if (!isTagHotkeyVaultID(vaultID)) return;
  let value: string | null;
  try {
    value = storage.getItem(savedSearchPinsKey(vaultID));
  } catch {
    return;
  }
  if (value === null) return [];
  try {
    const raw: unknown = JSON.parse(value);
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
    const envelope = raw as Record<string, unknown>;
    if (
      envelope.version !== 1 ||
      Object.keys(envelope).some((key) => key !== "version" && key !== "ids")
    )
      return null;
    return normalized(envelope.ids) ?? null;
  } catch {
    return null;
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
  private lifecycle = 0;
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

  private publish(saved: SavedQuery, ids: string[]): void {
    const byID = new Map(this.items.map((item) => [item.id, item]));
    const shown = byID.get(saved.id);
    if (ids.includes(saved.id) && (!shown || shown.revision <= saved.revision))
      byID.set(saved.id, saved);
    this.ids = ids;
    this.items = ids.flatMap((id) => (byID.has(id) ? [byID.get(id)!] : []));
  }

  async load(session: string, vaultID: string): Promise<void> {
    const request = ++this.generation;
    if (this.session !== session || this.vaultID !== vaultID) {
      ++this.lifecycle;
      this.items = [];
      this.ids = [];
    }
    this.session = session;
    this.vaultID = vaultID;
    const storage = localPreferenceStorage();
    const ids = storage && readPins(storage, vaultID);
    if (!storage || !ids) {
      this.error =
        ids === null
          ? "Saved shortcuts are incompatible with this version."
          : this.ids.length
            ? "Shortcuts unavailable"
            : "";
      return;
    }
    this.ids = ids;
    this.items = this.items.filter((item) => this.ids.includes(item.id));
    this.error = "";
    await Promise.all(
      ids.map(async (id) => {
        let saved: SavedQuery | undefined;
        let cause: unknown;
        try {
          saved = await getSavedQuery(session, id);
        } catch (error) {
          cause = error;
        }
        if (request !== this.generation) return;
        if (cause instanceof APIError && cause.status === 401) {
          this.onauthfailure(cause);
          return;
        }
        const latest = readPins(storage, vaultID);
        if (!latest) {
          if (latest === null) this.error = "Saved shortcuts are incompatible with this version.";
          else if (this.ids.length) this.error = "Shortcuts unavailable";
          return;
        }
        if (saved?.kind === "query") {
          this.publish(saved, latest);
        } else if (saved || (cause instanceof APIError && cause.status === 404)) {
          const kept = latest.filter((key) => key !== id);
          if (kept.length !== latest.length && !savePins(storage, vaultID, kept)) {
            this.error = "Shortcuts unavailable";
            return;
          }
          this.ids = kept;
          this.items = this.items.filter((item) => kept.includes(item.id));
        } else this.error = "Shortcuts unavailable";
      }),
    );
    if (request !== this.generation) return;
    const latest = readPins(storage, vaultID);
    if (latest?.some((id) => !ids.includes(id))) void this.load(session, vaultID);
  }

  toggle(saved: SavedQuery, pin: boolean): "ok" | "full" | "blocked" | "incompatible" {
    if (!this.vaultID || saved.kind !== "query") return "blocked";
    const storage = localPreferenceStorage();
    const latest = storage && readPins(storage, this.vaultID);
    if (latest === null) return "incompatible";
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
    const session = this.session;
    const vaultID = this.vaultID;
    const lifecycle = this.lifecycle;
    const storage = localPreferenceStorage();
    const current = () => {
      if (this.lifecycle !== lifecycle || this.session !== session || this.vaultID !== vaultID)
        return false;
      const ids = storage && readPins(storage, vaultID);
      if (ids === null) this.error = "Saved shortcuts are incompatible with this version.";
      else if (!ids && this.ids.length) this.error = "Shortcuts unavailable";
      return !!ids?.includes(id);
    };
    if (!current()) return null;
    for (let attempt = 0; attempt < 3; attempt++) {
      const request = this.generation;
      let saved: SavedQuery | undefined;
      let cause: unknown;
      try {
        saved = await getSavedQuery(session, id);
      } catch (error) {
        cause = error;
      }
      if (!current()) return null;
      if (request !== this.generation) continue;
      const visible = this.items.find((item) => item.id === id);
      if (saved && visible && visible.revision > saved.revision) continue;
      if (saved?.kind === "query") {
        this.publish(saved, this.ids);
        return saved;
      }
      if (!saved && !(cause instanceof APIError && cause.status === 404)) throw cause;
      const latest = readPins(storage!, vaultID);
      if (!latest?.includes(id)) return null;
      const ids = latest.filter((value) => value !== id);
      if (!savePins(storage!, vaultID, ids)) {
        this.error = "Shortcuts unavailable";
        throw new Error("This browser blocked saving sidebar shortcuts.");
      }
      ++this.generation;
      this.ids = ids;
      this.items = this.items.filter((item) => ids.includes(item.id));
      void this.load(session, vaultID);
      return undefined;
    }
    throw new Error("The saved search changed while opening. Try again.");
  }

  clear(): void {
    ++this.generation;
    ++this.lifecycle;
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
