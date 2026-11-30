// The agent tile's state sentence (spec §4.2): a pure function of what the
// agent is doing, unit-tested as a table.

export interface AgentActivity {
  online: boolean;
  /** Titles of the profile's running conversations. */
  running: string[];
  subagents: number;
  needYou: number;
}

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/** stateSentence returns the state word ("Working" is shown in accent) and the rest of the line. */
export function stateSentence(a: AgentActivity): { word: string; rest: string } {
  if (!a.online) {
    return { word: "Offline", rest: "" };
  }
  if (a.running.length === 0) {
    return { word: "Idle", rest: a.needYou > 0 ? ` · ${a.needYou} need you` : "" };
  }
  const where = a.running.length === 1 ? ` in ${a.running[0]}` : ` in ${plural(a.running.length, "conversation", "conversations")}`;
  const kids = a.subagents > 0 ? ` · ${plural(a.subagents, "subagent", "subagents")}` : "";
  return { word: "Working", rest: where + kids };
}
