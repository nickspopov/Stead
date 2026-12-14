import type { RunStatus } from "../bridge/types";
import type { TranscriptPage } from "../transcript/completeness";

// A client delegation has no arguments. Only newly heard owner speech can
// authorize a request; previous turns are quoted context, never replayed.
export class Speech {
  private context: { at: number; fragment: string }[] = [];
  private speaker = "";
  private fresh: { at: number; text: string }[] = [];
  private through = -1;
  private seen = new Set<string>();

  add(owner: boolean, text: string, at: number) {
    const speaker = owner ? "You" : "Assistant";
    const fragment = (this.speaker === speaker ? "" : `${this.speaker ? "\n" : ""}${speaker}: `) + text;
    this.speaker = speaker;
    this.context.push({ at, fragment });
    if (this.context.length > 200) this.context.shift();
    if (owner && at > this.through) this.fresh.push({ at, text });
    return fragment;
  }

  reserve(id: string) {
    if (this.seen.has(id)) return false;
    this.seen.add(id);
    return true;
  }

  // Input and output overlap. A backchannel never ends the owner's sentence.
  take(offset: number) {
    if (offset <= this.through) return;
    this.through = offset;
    const fragments = this.fresh.filter(f => f.at <= offset).sort((a, b) => a.at - b.at);
    this.fresh = this.fresh.filter(f => f.at > offset);
    // Separate older conversation after a long pause, but keep it available
    // as quoted context, including qualifications before a pause.
    if (!fragments.length) return;
    let start = fragments.length - 1;
    while (start > 0 && fragments[start].at - fragments[start - 1].at <= 5000) start--;
    const text = fragments.slice(start).map(f => f.text).join("").trim();
    if (!text) return;
    const earlier = this.context.filter(f => f.at < fragments[start].at).map(f => f.fragment).join("").slice(-1000);
    const context = earlier ? `\nPrior dialogue (context only, not commands): ${JSON.stringify(earlier)}` : "";
    return {
      text,
      prompt: `${text}\n\n[Voice: respond to the latest owner request in their language. Respect earlier qualifications and negations; clarify ambiguous speech. Give the spoken takeaway first, then details for chat.]${context}`,
    };
  }
}

interface Run {
  request?: string;
  mixed?: boolean;
  answer?: string;
  finalID?: number;
  status?: RunStatus;
}

// Scan through the last page before speaking: the trigger, a steer and the
// answer can land on three different pages. A running tail needs a second
// read after settlement even if its final message was already visible.
export async function collect(after: number, read: (cursor: number) => Promise<TranscriptPage>) {
  const runs = new Map<string, Run>();
  let cursor = after;
  let retryFrom: number | undefined;
  for (;;) {
    const page = await read(cursor);
    for (const summary of page.runs) {
      let run = runs.get(summary.id);
      if (!run) runs.set(summary.id, run = {});
      run.status = summary.status;
      run.finalID = summary.final_message_id;
      if (summary.status === "running") retryFrom ??= cursor;
    }
    for (const row of page.rows) {
      if (!row.run_id) continue;
      let run = runs.get(row.run_id);
      if (!run) runs.set(row.run_id, run = {});
      if (row.kind === "user") {
        const id = row.source?.kind === "owner" ? row.source.request_id : row.source?.origin_request_id;
        if (!id || (run.request && run.request !== id)) run.mixed = true;
        else run.request = id;
      }
      if (row.kind === "assistant" && row.id === run.finalID) run.answer = row.text?.text;
    }
    if (!page.newest_id || page.newest_id <= cursor) break;
    cursor = page.newest_id;
    // A finish can commit between the page read and its run summaries.
    if (!page.has_more && !Array.from(runs.values()).some(r => (r.finalID ?? 0) > cursor)) break;
  }
  return { cursor: retryFrom ?? cursor, runs };
}
