import { signal } from "@preact/signals";
import { useEffect, useState } from "preact/hooks";
import { scoped } from "../bridge/wails";
import { generation } from "../bridge/events";
import { Button } from "../ui/Button";

interface Page {
  calls: { id: string; started_at: string; text: string }[];
  next: number;
}

export const archiveRevision = signal(0);

export function VoiceHistory({ profile, conversationID }: { profile: string; conversationID: string }) {
  return <Calls key={`${generation.value}:${profile}:${conversationID}:${archiveRevision.value}`} profile={profile} conversationID={conversationID} />;
}

function Calls({ profile, conversationID }: { profile: string; conversationID: string }) {
  const [page, setPage] = useState<Page>({ calls: [], next: 0 });
  const [status, setStatus] = useState("Loading…");
  async function load() {
    setStatus("Loading…");
    try {
      const more = await scoped<Page>("VoiceHistory", profile, conversationID, page.next);
      setPage({ calls: page.calls.concat(more.calls), next: more.next });
      setStatus("");
    } catch {
      setStatus("Could not load voice history.");
    }
  }
  useEffect(() => { void load(); }, []);
  return <div class="voice-history">
    {page.calls.map(call => <details key={call.id}>
      <summary>Voice · {new Date(call.started_at).toLocaleString()}</summary>
      <div style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere", userSelect: "text" }}>{call.text}</div>
    </details>)}
    {status || (!page.calls.length && "No saved calls.")}
    {!status && page.next > 0 && <Button onClick={load}>Older calls</Button>}
  </div>;
}
