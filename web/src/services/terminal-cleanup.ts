import { api } from "./api";
import { openDatabase } from "./browser-migration";
import type { Snapshot } from "../types";

const validID = /^[0-9a-f]{48}$/;
function scope(
  key: unknown,
  account: string,
  legacy = false,
): string | undefined {
  if (typeof key !== "string") return;
  try {
    const parts = JSON.parse(key.replace(/^(?:editor:|tabs:)/, ""));
    if (!Array.isArray(parts) || (!legacy && parts[0] !== account)) return;
    const id = parts[legacy ? 0 : 2];
    if (typeof id === "string" && validID.test(id)) return id;
  } catch {
    /* An unrelated storage key. */
  }
}

type StoredKey = { store: string; key: IDBValidKey; workspace: string };
async function storedKeys(
  db: IDBDatabase,
  account: string,
): Promise<StoredKey[]> {
  return new Promise((resolve, reject) => {
    const keys: StoredKey[] = [];
    const tx = db.transaction(Array.from(db.objectStoreNames));
    for (const name of db.objectStoreNames) {
      const store = tx.objectStore(name);
      const source = store.indexNames.contains("scope")
        ? store.index("scope")
        : store;
      const request = source.openKeyCursor();
      request.onsuccess = () => {
        const cursor = request.result;
        if (!cursor) return;
        const workspace = scope(cursor.key, account, name === "records");
        if (workspace)
          keys.push({ store: name, key: cursor.primaryKey, workspace });
        cursor.continue();
      };
    }
    tx.oncomplete = () => resolve(keys);
    tx.onabort = () => reject(tx.error);
  });
}

export async function cleanTerminalStorage(
  account: string,
  signal: AbortSignal,
) {
  const groups: { db: IDBDatabase; keys: StoredKey[] }[] = [];
  const browserKeys: {
    storage: Storage;
    key: string;
    id: string;
    workspace: boolean;
  }[] = [];
  try {
    for (const storage of [localStorage, sessionStorage]) {
      for (const key of Object.keys(storage)) {
        const match =
          /^(?:workdeck-notified-(?:event-)?|workdeck-rtc-diagnostic-v1:)([0-9a-f]{48})$/.exec(
            key,
          );
        const workspace =
          key.startsWith("workdeck-view:") && scope(key.slice(14), account);
        if (workspace || match)
          browserKeys.push({
            storage,
            key,
            id: workspace || match![1],
            workspace: !!workspace,
          });
      }
    }
    for (const name of [
      "workdeck-workspace-drafts",
      "workdeck-workspace-views",
      "workdeck-pending-cancels",
    ]) {
      const db = await openDatabase(name);
      groups.push({ db, keys: [] });
      groups[groups.length - 1].keys = await storedKeys(db, account);
    }
    if (!browserKeys.length && groups.every((g) => !g.keys.length)) return;
    // Collect keys first. Another browser can create a workspace while this
    // tab is cleaning up, and a previous dashboard snapshot could predate it.
    const current = await api<Snapshot>("/state", { signal });
    if (!current.terminal_purge || signal.aborted) return;
    const terminals = new Set(current.terminals.map((t) => t.id));
    const workspaces = new Set(current.terminals.map((t) => t.workspace_id));
    for (const item of browserKeys)
      if (!(item.workspace ? workspaces : terminals).has(item.id))
        item.storage.removeItem(item.key);
    for (const { db, keys } of groups) {
      const stale = keys.filter((k) => !workspaces.has(k.workspace));
      if (!stale.length || signal.aborted) continue;
      await new Promise<void>((resolve, reject) => {
        const tx = db.transaction(
          [...new Set(stale.map((k) => k.store))],
          "readwrite",
        );
        for (const item of stale) tx.objectStore(item.store).delete(item.key);
        tx.oncomplete = () => resolve();
        tx.onabort = () => reject(tx.error);
      });
    }
  } finally {
    for (const group of groups) group.db.close();
  }
}
