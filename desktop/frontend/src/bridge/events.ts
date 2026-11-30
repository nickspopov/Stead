// The "stead:update" event stream and the connection generation filter.
// Go bumps the generation on every attach (desktop/app.go). The page adopts a
// newer generation from an envelope or Home(), and drops anything older.

import { signal } from "@preact/signals";
import type { Envelope } from "./types";

export const updateEvent = "stead:update";

/** The newest connection generation the page has seen; 0 before Home(). */
export const generation = signal(0);

/** adopt accepts g when it is current or newer; a newer g becomes current. */
export function adopt(g: number): boolean {
  if (g < generation.value) {
    return false;
  }
  generation.value = g;
  return true;
}

/** onUpdate subscribes to envelopes of the current or a newer generation. */
export function onUpdate(listener: (envelope: Envelope) => void): () => void {
  return window.runtime.EventsOn(updateEvent, (envelope: Envelope) => {
    if (adopt(envelope.generation)) {
      listener(envelope);
    }
  });
}
