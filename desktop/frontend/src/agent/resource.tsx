// Freshness for capability views: a fetched-at time, a stale badge after 10
// minutes, and a failed fetch that keeps the last data with an error badge so
// the view never goes blank.

import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import type { ApiError, ApiEvent, Envelope, EventKind } from "../bridge/types";
import { isStale } from "../bridge/wails";
import { hhmm } from "../shell/time";
import { targets, type ProfileStore } from "../state/profile";
import { IconButton } from "../ui/Button";
import { Badge } from "../ui/labels";
import { Tooltip } from "../ui/Tooltip";

export const staleAfterMs = 10 * 60 * 1000;

export interface Resource<T> {
  data: T | null;
  error: string;
  fetchedAt: number | null;
  loading: boolean;
}

/**
 * useResource loads on mount and whenever key changes; refresh() refetches.
 * A response to an older request or key is dropped. On a key change the old
 * data is cleared, because it belongs to another conversation.
 */
export function useResource<T>(key: string, load: () => Promise<T>): [Resource<T>, () => void] {
  const [state, setState] = useState<Resource<T>>({ data: null, error: "", fetchedAt: null, loading: true });
  const seq = useRef(0);
  const shownKey = useRef(key);
  const loadRef = useRef(load);
  loadRef.current = load;

  const refresh = useCallback(() => {
    const n = ++seq.current;
    setState((s) => ({ ...s, loading: true }));
    loadRef.current().then(
      (data) => n === seq.current && setState({ data, error: "", fetchedAt: Date.now(), loading: false }),
      (err: ApiError) => {
        if (n !== seq.current || isStale(err)) {
          return;
        }
        setState((s) => ({ ...s, error: err?.message ?? String(err), loading: false }));
      },
    );
  }, []);

  useEffect(() => {
    if (shownKey.current !== key) {
      shownKey.current = key;
      setState({ data: null, error: "", fetchedAt: null, loading: true });
    }
    refresh();
  }, [key]);

  return [state, refresh];
}

/** An accepted step commits one assistant row before any tool calls in its batch. */
export const stepAccepted = (event: ApiEvent) => {
  const row = event.payload as { role?: string; tool_call_id?: string } | undefined;
  return event.kind === "message.appended" && row?.role === "assistant" && !row.tool_call_id;
};

/**
 * useRefreshOn calls refresh for events of store's profile that name the
 * conversation (or the whole profile, for memory.committed), or that
 * invalidate one of the given snapshot sections.
 */
export function useRefreshOn(store: ProfileStore, conversationID: string | null, kinds: EventKind[], sections: string[], refresh: () => void, also?: (event: ApiEvent) => boolean) {
  useEffect(
    () =>
      onUpdate((envelope: Envelope) => {
        const event = envelope.event;
        if (!event || !targets(store, envelope)) {
          return;
        }
        const ours = !event.conversation_id || event.conversation_id === conversationID;
        if (event.kind === "snapshot.invalidate") {
          const named = (event.payload as { sections?: string[] } | undefined)?.sections ?? [];
          if (ours && (named.length === 0 || named.some((s) => sections.includes(s)))) {
            refresh();
          }
        } else if (ours && (kinds.includes(event.kind) || also?.(event))) {
          refresh();
        }
      }),
    [store, conversationID, also],
  );
}

/** Freshness is a section's header trail: fetched time, stale and error badges, Refresh. */
export function Freshness({ resource, onRefresh, label }: { resource: Resource<unknown>; onRefresh: () => void; label: string }) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(t);
  }, []);
  const { fetchedAt, error, loading } = resource;
  const stale = fetchedAt !== null && now - fetchedAt >= staleAfterMs;
  return (
    <span class="fresh">
      {fetchedAt !== null ? <span class="fresh-at">fetched {hhmm(fetchedAt)}</span> : loading ? <span class="fresh-at">loading…</span> : null}
      {stale && <Badge tone="warn">stale</Badge>}
      {error && (
        <Tooltip text={error}>
          <span class="fresh-err" role="status" tabIndex={0} aria-label={`Refresh failed: ${error}`}>
            <Badge tone="err">failed</Badge>
          </span>
        </Tooltip>
      )}
      <IconButton icon="refresh" label={`Refresh ${label}`} dense onClick={onRefresh} />
    </span>
  );
}
