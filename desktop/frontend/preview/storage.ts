// Runs first: localStorage must be prepared before any src/ module reads it
// at import time (src/state/prefs.ts loads the preferences on evaluation).
// keep=1 keeps localStorage across a reload (restore probes); otherwise every load starts clean.

export const prefsStorageKey = "stead.prefs.v1";

const params = new URLSearchParams(location.search);
if (params.get("keep") !== "1") {
  localStorage.clear();
}
localStorage.setItem(prefsStorageKey, JSON.stringify({ appearance: params.get("theme") ?? "dark", inspectorOpen: params.get("inspector") !== "0" }));
