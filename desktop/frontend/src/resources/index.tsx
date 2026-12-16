// Host resources block (spec §6.3): CPU sparkline, memory meter and process
// count at the bottom of the sidebar; click opens the Host processes popover.
import { Fragment, type JSX } from "preact";
import { signal } from "@preact/signals";
import { useEffect, useRef } from "preact/hooks";
import { conversationTitle, selectConversation, switchProfile } from "../shell/data";
import { activeProfileId, profileStore } from "../state/profile";
import "../ui/resources.css";
import { Dot, formatBytes, formatPercent, Meter, Popover, Sparkline, Tooltip } from "../ui";
import { openShell } from "../work/open";
import { ago, alertLine, currentView, elevation, groups, history, latest, now, startPolling, type Links } from "./state";
import { rssScale } from "./thresholds";

const links: Links = {
  title(profileId, conversationId) {
    const owner = profileId || activeProfileId.value;
    const c = profileStore(owner).conversations.value.find((x) => x.id === conversationId);
    return c ? conversationTitle(c, owner) : undefined;
  },
  openConversation(profileId, conversationId) {
    if (profileId) {
      switchProfile(profileId);
    }
    selectConversation(conversationId);
  },
  openShell(profileId, conversationId, shellId) {
    if (profileId) {
      switchProfile(profileId);
    }
    openShell(profileStore(activeProfileId.value), conversationId, shellId);
  },
};

function HostProcesses({ anchor, onClose }: { anchor: HTMLElement | null; onClose: () => void }) {
  const v = currentView();
  const s = history.value[history.value.length - 1] ?? (latest.value?.status === "unavailable" ? undefined : latest.value ?? undefined);
  const alert = v.phase === "elevated" ? alertLine(elevation.value) : "";
  const head = !s ? "" : v.phase === "offline" ? v.foot.replace("Reconnecting… ", "") : `sampled ${ago(now.value - Date.parse(s.sampled_at))} ago`;
  const go = (open: () => void) => () => {
    onClose();
    open();
  };
  return (
    <Popover label="Host processes" class="hostpop" anchor={anchor} side="top" align="start" onClose={onClose}>
      <div class="ph">
        <b>Host processes</b>
        <span class="ago">{head}</span>
      </div>
      {alert && <div class="alert t1">{alert}</div>}
      {s ? (
        <>
          <div class="ptab h">
            <span>Process</span>
            <span class="n">CPU</span>
            <span class="n">Memory</span>
          </div>
          {groups(s, links).map((g) => (
            <Fragment key={g.label}>
              <div class={g.sub ? "pg sub t1" : "pg"}>{g.label}</div>
              {g.rows.map((r) => {
                const cells = (
                  <>
                    <span>{r.label}</span>
                    <span class="n">{formatPercent(r.cpu)}</span>
                    <span class="n">{formatBytes(r.rss)}</span>
                  </>
                );
                return r.open ? (
                  <button key={r.key} type="button" class="ptab" onClick={go(r.open)}>
                    {cells}
                  </button>
                ) : (
                  <div key={r.key} class="ptab">
                    {cells}
                  </div>
                );
              })}
            </Fragment>
          ))}
          <div class="ptab tot">
            <span>Total · {s.processes} processes</span>
            <span class={v.cpuWarn ? "n warn" : "n"}>{formatPercent(s.cpu_percent)}</span>
            <span class={v.memWarn ? "n warn" : "n"}>{formatBytes(s.rss_bytes)}</span>
          </div>
        </>
      ) : (
        <div class="note">{v.reason ?? (v.phase === "offline" ? "The daemon is not answering." : "No sample yet.")}</div>
      )}
      <div class="note">
        {s?.truncated ? `Showing the ${s.rows.length} largest of ${s.processes} processes. ` : ""}Sampled every 5 s · CPU 100% = one core · Memory may count shared pages
        twice · The app window (WebKit) is not measured.
      </div>
    </Popover>
  );
}

/** Whether the Host processes popover is open; the ⌘K command sets it. */
export const hostOpen = signal(false);

export function HostResources(): JSX.Element {
  const button = useRef<HTMLButtonElement>(null);
  const open = hostOpen.value;
  const setOpen = (v: boolean) => (hostOpen.value = v);
  useEffect(() => startPolling(), []);
  const v = currentView();
  const block = (
    <button
      ref={button}
      type="button"
      class={["res", v.dim && "dim", open && "open"].filter(Boolean).join(" ")}
      data-phase={v.phase}
      aria-label={`Host resources: CPU ${v.cpu}, memory ${v.mem}, ${v.foot}`}
      aria-expanded={open}
      onClick={() => setOpen(!open)}
    >
      <span class="res-row">
        <span>CPU</span>
        <Sparkline values={v.spark} max={Math.max(100, ...v.spark)} tone={v.cpuWarn ? "warn" : undefined} dim={v.dim} />
        <b class={v.cpuWarn ? "warn" : undefined}>{v.cpu}</b>
      </span>
      <span class="res-row">
        <span>Mem</span>
        <Meter value={v.rss / rssScale} tone={v.memWarn ? "warn" : undefined} label="Memory" />
        <b class={v.memWarn ? "warn" : undefined}>{v.mem}</b>
      </span>
      <span class="res-foot">
        <Dot tone={v.dot} />
        <span class="t1">{v.foot}</span>
      </span>
    </button>
  );
  return (
    <>
      {v.reason ? <Tooltip text={v.reason} side="right">{block}</Tooltip> : block}
      {open && <HostProcesses anchor={button.current} onClose={() => setOpen(false)} />}
    </>
  );
}
