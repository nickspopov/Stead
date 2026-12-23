// localStorage that never throws: without storage (disabled, full, sandboxed)
// callers keep their state in memory for the session.

/** readLocal is the entry for key, "" when absent or when storage is unavailable. */
export function readLocal(key: string): string {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

/** writeLocal returns false when storage is unavailable or full. */
export function writeLocal(key: string, value: string): boolean {
  try {
    localStorage.setItem(key, value);
    return true;
  } catch {
    return false;
  }
}

export function removeLocal(key: string): void {
  try {
    localStorage.removeItem(key);
  } catch {
    // Storage unavailable.
  }
}
