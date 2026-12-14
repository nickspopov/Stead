// The data feed of a shown board: one BoardData request at a time; requests made
// while one runs coalesce into one more, and polling asks again pollMs after the
// previous answer, so requests never overlap.
import type { BoardData } from "./api";

export const pollMs = 1000;

export interface DataFeed {
  /** request fetches now, or once more after the running fetch; force asks the sources to refresh. */
  request(force?: boolean): void;
  /** poll turns the periodic fetch on or off. */
  poll(on: boolean): void;
  stop(): void;
}

export function dataFeed(fetch: (force: boolean) => Promise<BoardData>, deliver: (data: BoardData) => void, fail: (err: unknown) => void): DataFeed {
  let running = false;
  let again = false;
  let force = false;
  let polling = false;
  let stopped = false;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const run = async () => {
    running = true;
    do {
      again = false;
      const forced = force;
      force = false;
      try {
        const data = await fetch(forced);
        if (!stopped) deliver(data);
      } catch (err) {
        if (!stopped) fail(err);
      }
    } while (again && !stopped);
    running = false;
    if (polling && !stopped) timer = setTimeout(feed.request, pollMs);
  };

  const feed: DataFeed = {
    request(f = false) {
      if (stopped) return;
      force ||= f;
      clearTimeout(timer);
      timer = undefined;
      if (running) again = true;
      else void run();
    },
    poll(on) {
      if (on === polling) return;
      polling = on;
      clearTimeout(timer);
      timer = on && !running && !stopped ? setTimeout(feed.request, pollMs) : undefined;
    },
    stop() {
      stopped = true;
      clearTimeout(timer);
    },
  };
  return feed;
}
