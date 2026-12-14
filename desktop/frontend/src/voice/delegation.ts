import type { RunStatus } from "../bridge/types";
import type { TranscriptPage } from "../transcript/completeness";

// A client delegation has no arguments. Only newly heard owner speech can
// authorize a request; previous turns are quoted context, never replayed.
export class Speech {
  private context: { owner: boolean; at: number; text: string }[] = [];
  private fresh: { at: number; text: string }[] = [];
  private through = -1;
  private seen = new Set<string>();

  add(owner: boolean, text: string, at: number) {
    if (at <= this.through) return;
    this.context.push({ at, text, owner });
    if (this.context.length > 200) this.context.shift();
    if (owner) this.fresh.push({ at, text });
  }

  // Consuming speech prevents duplicate commands. Only an admission receipt
  // lets us discard the dialogue the agent has actually received.
  accepted(offset: number) {
    this.context = this.context.filter(f => f.at > offset);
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
    if (!fragments.length) return;
    let start = fragments.length - 1;
    while (start > 0) {
      const previous = fragments[start - 1].at;
      const next = fragments[start].at;
      if (next - previous > 5000 && this.context.some(f => !f.owner && previous < f.at && f.at < next)) break;
      start--;
    }
    const text = fragments.slice(start).map((f, i, group) => {
      const previous = group[i - 1];
      if (previous && f.at - previous.at > 2000 && !/\s$/.test(previous.text) && !/^\s/.test(f.text)) return " " + f.text;
      return f.text;
    }).join("").trim();
    if (!text) return;
    const earlier = this.context.filter(f => f.at < fragments[start].at).sort((a, b) => a.at - b.at);
    let prior = "";
    for (const [i, f] of earlier.entries()) {
      if (earlier[i - 1]?.owner !== f.owner) prior += `\n${f.owner ? "Owner" : "Assistant"}: `;
      else if (f.at - earlier[i - 1].at > 2000) prior += "\n";
      prior += f.text;
    }
    return { text, prior: Array.from(prior.trim()).slice(-1000).join(""), offset };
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
