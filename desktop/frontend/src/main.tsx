// Entry of the desktop page: the shell with the views of other items mounted
// through its slots (spec §10.1 contracts: SidePanel, HostResources, NowPage).

import { installAgent } from "./agent";
import { installBoard } from "./board";
import { onUpdate } from "./bridge/events";
import * as bridge from "./bridge/wails";
import { registerCommands } from "./commands/registry";
import { installJobs } from "./jobs";
import { installMemory } from "./memory";
import { installPalette } from "./palette/palette";
import { installMermaid } from "./markdown/mermaid";
import { AttachButton, AttachTray, hasReady, installMedia, readyIDs, submitWithAttachments } from "./media";
import { addDraft, Composer, ModelControls, sendFirst } from "./composer/composer";
import * as receipts from "./composer/receipts";
import { NowPage } from "./now";
import { SidePanel } from "./panel";
import { HostResources } from "./resources";
import { start } from "./shell/app";
import { info } from "./shell/data";
import { running } from "./shell/state";
import { slots, workingIn, type ConversationProps } from "./shell/slots";
import { prefs } from "./state/prefs";
import { installResident } from "./resident";
import { ResidentChat } from "./transcript/resident";
import { Transcript } from "./transcript/rows";
import { installWork } from "./work";
import { WorkSheets } from "./work/sheets";
import { runningSubagents, workingRootsOf } from "./work/state";
import { activeStore } from "./state/profile";
import { readLocal } from "./state/storage";
import { configureTranscriptAPI, transcriptEnvelope } from "./state/transcript";
import type { TranscriptPage, TranscriptSnapshot } from "./transcript/completeness";

const composers = new Map<string, receipts.Composer>();
function composerFor(profileId: string): receipts.Composer {
  let c = composers.get(profileId);
  if (!c) {
    c = receipts.create(bridge.requestID, undefined, { storage: { getItem: readLocal, setItem: (key, value) => localStorage.setItem(key, value), removeItem: (key) => localStorage.removeItem(key) }, profileId, attachments: (conversationID) => readyIDs(profileId, conversationID) });
    composers.set(profileId, c);
  }
  return c;
}

const submitters = new Map<string, receipts.SubmitFn>();
function submitterFor(profileId: string): receipts.SubmitFn {
  let s = submitters.get(profileId);
  if (!s) {
    s = submitWithAttachments(profileId);
    submitters.set(profileId, s);
  }
  return s;
}

const noModel = { provider: "", model: "" };

function ComposerSlot({ store, conversation }: ConversationProps) {
  const capabilities = info.value?.capabilities ?? [];
  return (
    <Composer
      profileId={store.profileId}
      conversation={conversation}
      composer={composerFor(store.profileId)}
      capabilities={capabilities}
      showHints={prefs.value.keyHints}
      actions={slots.voice && <slots.voice.controls store={store} conversation={conversation} />}
      submit={submitterFor(store.profileId)}
      allowEmpty={hasReady(store.profileId, conversation.id)}
      attachments={<AttachTray profileId={store.profileId} conversationId={conversation.id} />}
      footer={
        <>
          <AttachButton profileId={store.profileId} conversationId={conversation.id} />
          <ModelControls store={store} conversation={conversation} profileDefault={info.value?.default_model ?? noModel} capabilities={capabilities} />
        </>
      }
    />
  );
}

/** boot fills the slots, registers the commands and mounts the shell; returns the disposer. */
export function boot(root: HTMLElement): () => void {
  slots.composer = ComposerSlot;
  slots.transcript = (props) => (props.conversation.resident ? <ResidentChat {...props} /> : <Transcript {...props} />);
  slots.sendFirst = (profileId, id, text, attachments) => sendFirst(composerFor(profileId), profileId, id, text, attachments, submitterFor(profileId));
  slots.addDraft = (profileId, id, text) => addDraft(composerFor(profileId), id, text);
  slots.panel = SidePanel;
  slots.resources = HostResources;
  slots.sections.now = () => <NowPage />;
  slots.overlays = slots.voice ? [WorkSheets, slots.voice.panel] : [WorkSheets];
  slots.counts = {
    subagents: () => runningSubagents(activeStore.value),
    // Conversations that run, have running subagents or shells, or have queued input (spec §3.3 Running + Waiting).
    now: () => {
      const store = activeStore.value;
      const ids = new Set(running.value[store.profileId] ?? []);
      const working = workingIn(store);
      store.conversations.value.forEach((c) => ((c.queued ?? 0) > 0 || working.has(c.id)) && ids.add(c.id));
      return ids.size;
    },
  };
  slots.working = workingRootsOf;
  configureTranscriptAPI((p, c) => ({
    snapshot: (limit) => bridge.Snapshot(p, c, limit) as Promise<TranscriptSnapshot>,
    before: (id, limit) => bridge.History(p, c, id, limit) as Promise<TranscriptPage>,
    after: (id, limit) => bridge.HistoryAfter(p, c, id, limit) as Promise<TranscriptPage>,
  }));
  const unsubscribeTranscript = onUpdate(transcriptEnvelope);
  const unregister = registerCommands();
  const uninstallAgent = installAgent();
  const uninstallJobs = installJobs();
  const uninstallMemory = installMemory();
  const uninstallWork = installWork();
  const uninstallPalette = installPalette();
  const uninstallMermaid = installMermaid(root);
  const uninstallMedia = installMedia();
  const uninstallBoard = installBoard();
  const uninstallResident = installResident();
  const dispose = start(root);
  return () => {
    dispose();
    uninstallResident();
    uninstallBoard();
    uninstallMedia();
    uninstallMermaid();
    uninstallPalette();
    uninstallWork();
    uninstallMemory();
    uninstallJobs();
    unsubscribeTranscript();
    uninstallAgent();
    unregister();
  };
}

