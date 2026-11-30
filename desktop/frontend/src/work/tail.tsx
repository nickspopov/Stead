// Tail of one shell (spec §3.6). A running shell is polled every second while
// the tail is on screen and the window is visible; shell.changed fires only on
// completion, so polling is the only live source. A finished shell is read once.

import { useEffect, useState } from "preact/hooks";
import type { Shell, ShellTail } from "../bridge/types";
import * as bridge from "../bridge/wails";

export const tailIntervalMs = 1000;
const tailLines = 40;

export function ShellTailView({ profileId, shell }: { profileId: string; shell: Shell }) {
  const [tail, setTail] = useState<ShellTail | null>(null);
  const [error, setError] = useState("");
  const [polling, setPolling] = useState(false);

  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | undefined;
    let live = shell.running;
    let disposed = false;
    const fetchTail = async () => {
      try {
        const t = await bridge.ShellTail(profileId, shell.conversation_id, shell.id, tailLines);
        if (disposed) {
          return;
        }
        setTail(t);
        setError("");
        if (!t.shell.running) {
          live = false;
          sync();
        }
      } catch (err) {
        if (!disposed && !bridge.isStale(err)) {
          setError((err as { message?: string }).message ?? String(err));
        }
      }
    };
    const stop = () => {
      clearInterval(timer);
      timer = undefined;
    };
    function sync() {
      const want = live && document.visibilityState === "visible";
      if (want && timer === undefined) {
        timer = setInterval(fetchTail, tailIntervalMs);
      } else if (!want) {
        stop();
      }
      setPolling(want);
    }
    const onVisibility = () => {
      if (live && document.visibilityState === "visible") {
        void fetchTail();
      }
      sync();
    };
    void fetchTail();
    sync();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      disposed = true;
      stop();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [profileId, shell.id, shell.conversation_id, shell.running]);

  return (
    <div class="work-tail">
      <div class="t-caption muted">
        {polling ? "live · polling" : tail ? (tail.shell.running ? "paused while hidden" : "final output") : "loading…"}
        {tail?.output.truncated && ` · last ${tail.lines} lines of ${tail.output.bytes} bytes`}
      </div>
      {error && <p class="error">{error}</p>}
      {tail && <pre class="mono work-tail-text">{tail.output.text}</pre>}
    </div>
  );
}
