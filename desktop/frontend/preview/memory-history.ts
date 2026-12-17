// Memory file history for the preview: a deterministic Git-like log per file
// whose newest version is the file the fixture serves. shop-project.md has a
// long history (pages, a deletion and a manual edit); a file without
// recorded edits has its single "added" version.

import type { MemoryEntry, MemoryHistory, MemoryVersion, MemoryVersionPair } from "../src/bridge/types";
import { bt } from "./fixture";

interface Version extends MemoryVersion {
  /** undefined where the version deletes the file. */
  text?: string;
}

const hex = (n: number) => (n * 2654435761 + 0x9e3779b9).toString(16).padStart(8, "0").slice(-8).repeat(5);
const hour = 3600;

function build(path: string, current: string, seed: number, newest: number): Version[] {
  const texts: { text?: string; message: string; author?: string }[] = [];
  if (path === "shop-project.md") {
    const items = (n: number) => ["Order page redesign.", "Faster product search.", "Refund flow copy.", "Checkout timeout alerts."].slice(0, n).map((t, i) => `${i + 1}. ${t}`).join("\n");
    const base = current.slice(0, current.indexOf("## Open items"));
    texts.push({ text: current, message: "Shop handover: trim open items to the two active ones" });
    texts.push({ text: `${base}## Open items\n\n${items(4)}\n`, message: "Shop handover: add checkout timeout alerts\n\nRaised in the release review; owner wants alerts before the next sale." });
    texts.push({ text: `${base}## Open items\n\n${items(3)}\n`, message: "Fix typo in open items", author: "Sam" });
    texts.push({ text: `${base}## Open items\n\n${items(3).replace("Refund", "Refnud")}\n`, message: "Shop handover: refund flow copy is open again" });
    texts.push({ text: undefined, message: "Remove shop handover while the project is paused" });
    for (let i = 0; i < 115; i++) {
      const release = 140 - i;
      texts.push({
        text: `${base}## Releases\n\nLast release: v1.${release}. Rollback with the previous tag.\n\n## Open items\n\n${items(2 + (i % 2))}\n`,
        message: i % 9 === 4 ? "reflection: keep release facts, drop resolved items" : `Shop handover: release v1.${release}`,
      });
    }
  } else if (path === "MEMORY.md") {
    texts.push({ text: current, message: "Index: add deferred/ for parked ideas" });
    texts.push({ text: current.replace("- deferred/ — parked ideas\n", ""), message: "Index: link the shop handover" });
    texts.push({ text: "# Memory index\n\n- owner.md — who the owner is\n", message: "Initialize memory" });
  } else {
    texts.push({ text: current, message: "Initialize memory" });
  }
  const versions: Version[] = texts.map((t, i) => ({
    commit: hex(seed * 1000 + i),
    time: newest - i * 7 * hour,
    author: t.author ?? "Stead",
    message: t.message,
    change: "modified",
    text: t.text,
  }));
  versions.forEach((v, i) => {
    const older = versions[i + 1];
    v.parent = older?.commit ?? hex(seed * 1000 + 999);
    v.change = v.text === undefined ? "deleted" : !older || older.text === undefined ? "added" : "modified";
  });
  return versions;
}

export interface MemoryFixture {
  entries: MemoryEntry[];
  files: Record<string, string>;
}

const logs = new Map<string, Version[]>();

/** log builds a file's versions once; the newest has the listing's last_edited time. */
function log(memory: MemoryFixture, path: string): Version[] {
  let versions = logs.get(path);
  if (!versions) {
    const text = memory.files[path] ?? `# ${path}\n`;
    const newest = memory.entries.find((e) => e.path === path)?.last_edited ?? Math.floor(Date.now() / 1000) - 300;
    versions = build(path, text, logs.size + 1, newest);
    logs.set(path, versions);
  }
  return versions;
}

const strip = ({ text: _text, ...v }: Version): MemoryVersion => v;

export function memoryHistory(memory: MemoryFixture, revision: string, path: string, cursor: string, limit: number): MemoryHistory {
  const offset = Number(cursor || 0);
  const size = limit || 50;
  const all = log(memory, path);
  const page = all.slice(offset, offset + size).map(strip);
  return { revision, path, versions: page, ...(offset + size < all.length ? { next_cursor: String(offset + size) } : {}) };
}

export function memoryVersion(memory: MemoryFixture, revision: string, commit: string, path: string): MemoryVersionPair {
  const all = log(memory, path);
  const i = all.findIndex((v) => v.commit === commit);
  if (i < 0) throw JSON.stringify({ code: "not_found", message: "memory file not found", retryable: false });
  const v = all[i];
  const older = all[i + 1];
  return {
    revision,
    path,
    current: { commit, ...(v.text !== undefined ? { content: bt(v.text) } : {}) },
    previous: { commit: v.parent!, ...(older?.text !== undefined ? { content: bt(older.text) } : {}) },
  };
}
