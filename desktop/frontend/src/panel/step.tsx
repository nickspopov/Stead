// Step panel (spec §3.2): one committed step of the transcript with its code,
// outputs, images and artifacts (the transcript's step card) and its facts.
import { hhmm } from "../shell/time";
import { transcript } from "../state/transcript";
import { stepLabel } from "../transcript/labels";
import { StatusIcon, StepRow } from "../transcript/step";
import { formatDuration } from "../ui/format";
import { KeyValue, type KV } from "../ui/Row";
import { Frame, viewProps } from "./frame";

const statusText: Record<string, string> = { ok: "Succeeded", error: "Failed", interrupted: "Effects unknown", cancelled: "Cancelled", running: "Running" };

export function StepView({ conversationId, messageId }: { conversationId: string; messageId: number }) {
  const { store } = viewProps(conversationId);
  const t = transcript(store.profileId, conversationId);
  const item = t.items.value.find((i) => i.kind === "row" && i.row.id === messageId);
  const row = item?.kind === "row" ? item.row : undefined;
  const step = row?.step as Parameters<typeof StepRow>[0]["step"] | undefined;
  if (!row || !step) {
    return (
      <Frame heading="Step">
        <p class="pnote">This step is not loaded in the transcript.</p>
      </Frame>
    );
  }
  const label = stepLabel(step.code.text);
  const ms = step.duration_ms ?? t.durations.value.get(step.call_id);
  const facts: KV[] = [
    { key: "Status", value: statusText[step.status] ?? step.status },
    { key: "Tool", value: <span class="t1 mono">{step.tool_name}</span> },
    ...(ms !== undefined ? [{ key: "Duration", value: <span class="num">{formatDuration(ms)}</span> }] : []),
    ...(row.created_at ? [{ key: "At", value: <span class="num">{hhmm(Date.parse(row.created_at))}</span> }] : []),
  ];
  return (
    <Frame lead={<StatusIcon status={step.status} />} heading={`${label.verb} · ${label.object}`}>
      <section class="sec">
        <KeyValue items={facts} />
      </section>
      <section class="sec">
        <StepRow key={messageId} open callId={messageId} step={step} profileId={store.profileId} conversationId={conversationId} previewDuration={ms} />
      </section>
    </Frame>
  );
}
