// The saved Python checkpoint of a conversation (GET …/kernel), shown in the
// Agent sheet's Diagnostics. It is the checkpoint, not the live namespace.

import { Freshness, useRefreshOn, useResource } from "../agent/resource";
import type { KernelSummary } from "../bridge/types";
import * as bridge from "../bridge/wails";
import type { ConversationProps } from "../shell/slots";
import { KeyValue } from "../ui/Row";

const liveText: Record<string, string> = { unknown: "unknown — this is the saved checkpoint" };

export function KernelCheckpoint({ store, conversation }: ConversationProps) {
  const [res, refresh] = useResource<KernelSummary>(`${store.generation}/${store.profileId}/${conversation.id}`, () => bridge.Kernel(store.profileId, conversation.id));
  useRefreshOn(store, conversation.id, ["run.finished"], [], refresh);
  const k = res.data;
  return (
    <section class="as-sec" aria-label="Saved Python checkpoint">
      <header class="as-sec-h">
        <h3 class="t1">Saved Python checkpoint</h3>
        <Freshness resource={res} onRefresh={refresh} label="checkpoint" />
      </header>
      {!k && res.error && <p class="as-note err">{res.error}</p>}
      {k && !k.has_checkpoint && <p class="as-note">No saved checkpoint.</p>}
      {k && k.has_checkpoint && (
        <>
          <KeyValue
            items={[
              { key: "Checkpoint", value: `v${k.checkpoint_version ?? "?"}${k.generation !== undefined ? ` · kernel generation ${k.generation}` : ""}` },
              { key: "Live", value: liveText[k.live] ?? k.live },
            ]}
          />
          {k.variables.length ? (
            <div class="as-list">
              {k.variables.map((v) => (
                <div class="row dense as-var" key={v.name}>
                  <span class="lbl mono">{v.name}</span>
                  <span class="as-type t1">{v.type}</span>
                  <span class="trail">{v.bytes.toLocaleString("en-US")} B</span>
                </div>
              ))}
            </div>
          ) : (
            <p class="as-note">No saved variables.</p>
          )}
          {k.omitted.length > 0 && <p class="as-note">Not saved: {k.omitted.join(", ")}</p>}
        </>
      )}
    </section>
  );
}
