// Agents of a host root in the Agent sheet and the New agent sheet (spec §4.6,
// §4.7): name, state with Start/Stop/Restart, Slack status with the CLI hints,
// archive with a typed confirmation, and creation with a blank persona seed.
import { useEffect, useState } from "preact/hooks";
import * as lifecycle from "../bridge/profiles";
import type { ApiError, CatalogModel, Profile } from "../bridge/types";
import { loadCatalog } from "../picker/state";
import { newAgentOpen, profileAction, refreshProfiles, slackText, stateOf, stateTone, type Action } from "../shell/agents";
import { switchProfile } from "../shell/data";
import { announce } from "../shell/state";
import { profiles } from "../state/profile";
import { Button } from "../ui/Button";
import { Badge } from "../ui/labels";
import { KeyValue } from "../ui/Row";
import { Sheet } from "../ui/Sheet";

const message = (err: unknown) => (err as ApiError).message ?? String(err);

function Rename({ profile }: { profile: Profile }) {
  const [name, setName] = useState(profile.name);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => setName(profile.name), [profile.id, profile.name]);
  const changed = name.trim() !== "" && name.trim() !== profile.name;
  const submit = async (e: Event) => {
    e.preventDefault();
    if (!changed || busy) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      await lifecycle.RenameProfile(profile.id, name.trim());
      announce(`Renamed to ${name.trim()}`);
      await refreshProfiles();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <form class="as-form agent-rename" onSubmit={submit}>
      <label class="as-label" for="agent-name">
        Name
      </label>
      <span class="form-row">
        <input id="agent-name" class="field-input" value={name} autocomplete="off" spellcheck={false} onInput={(e) => setName((e.target as HTMLInputElement).value)} />
        <Button size="sm" type="submit" disabled={!changed || busy}>
          Rename
        </Button>
      </span>
      {error && <p class="as-note err">{error}</p>}
    </form>
  );
}

function Archive({ profile }: { profile: Profile }) {
  const [typed, setTyped] = useState("");
  const [error, setError] = useState("");
  if (profile.id === "default") {
    return <p class="as-note">The default agent cannot be archived.</p>;
  }
  const running = stateOf(profile) !== "stopped" && stateOf(profile) !== "failed";
  return (
    <>
      <p class="as-note">
        Moves the agent folder to the root's archive/ directory. Stop the agent first. Type <span class="mono">{profile.id}</span> to confirm.
      </p>
      <span class="form-row">
        <input class="field-input mono" aria-label="Agent id to confirm" value={typed} autocomplete="off" spellcheck={false} onInput={(e) => setTyped((e.target as HTMLInputElement).value)} />
        <Button
          variant="danger"
          size="sm"
          disabled={typed !== profile.id || running}
          tip={running ? "Stop the agent first" : undefined}
          onClick={async () => setError(await profileAction(profile.id, "archive"))}
        >
          Archive agent
        </Button>
      </span>
      {error && <p class="as-note err">{error}</p>}
    </>
  );
}

/** AgentLifecycle is the top of the Identity section when the window is attached to a host root. */
export function AgentLifecycle({ profileId }: { profileId: string }) {
  const profile = profiles.value.find((p) => p.id === profileId);
  const [busy, setBusy] = useState<Action | null>(null);
  const [error, setError] = useState("");
  if (!profile) {
    return null;
  }
  const state = stateOf(profile);
  const act = async (action: Action) => {
    setBusy(action);
    setError(await profileAction(profile.id, action));
    setBusy(null);
  };
  const slack = slackText(profile);
  const on = state === "running" || state === "starting";
  return (
    <>
      <section class="as-sec" aria-label="Lifecycle">
        <header class="as-sec-h">
          <h3 class="t1">Agent</h3>
          <Badge tone={stateTone[state] === "run" ? "accent" : (stateTone[state] ?? "neutral")}>{state}</Badge>
        </header>
        <Rename profile={profile} />
        {profile.error && <p class="as-note err">{profile.error}</p>}
        <div class="form-row agent-actions">
          <Button size="sm" disabled={!!busy || on} onClick={() => void act("start")}>
            Start
          </Button>
          <Button size="sm" disabled={!!busy || !on} onClick={() => void act("stop")}>
            Stop
          </Button>
          <Button size="sm" disabled={!!busy || state === "starting"} onClick={() => void act("restart")}>
            Restart
          </Button>
        </div>
        <p class="as-note">Stopping ends this agent's runs and Slack connection; other agents keep running. The state is kept across host restarts.</p>
        {error && <p class="as-note err">{error}</p>}
      </section>
      <section class="as-sec" aria-label="Slack">
        <header class="as-sec-h">
          <h3 class="t1">Slack</h3>
          <Badge tone={!slack ? "neutral" : profile.slack?.connected ? "ok" : "err"}>{slack ? (profile.slack?.connected ? "connected" : "not connected") : "not configured"}</Badge>
        </header>
        <KeyValue
          items={[
            { key: "Status", value: slack || "No Slack app for this agent" },
            ...(profile.slack?.bot_user_id ? [{ key: "Bot user", value: <span class="mono t1">{profile.slack.bot_user_id}</span> }] : []),
          ]}
        />
        <p class="as-note">
          Each agent is its own Slack app. Create it from the manifest, then store its tokens in the Keychain:
        </p>
        <pre class="as-pre">{`stead agent slack ${profile.id} manifest\nstead agent slack ${profile.id} set-tokens`}</pre>
      </section>
      <section class="as-sec" aria-label="Archive">
        <header class="as-sec-h">
          <h3 class="t1">Archive</h3>
        </header>
        <Archive profile={profile} />
      </section>
    </>
  );
}

const emptyDraft = { name: "", id: "", idEdited: false, role: "", model: "", copyHuman: true };
/** The unsent form survives closing the sheet (a phone Back closes it); a created agent clears it. */
let draft = emptyDraft;

/** NewAgentSheet creates a profile under the root and switches to it. */
export function NewAgentSheet() {
  const [name, setName] = useState(draft.name);
  const [id, setID] = useState(draft.id);
  const [idEdited, setIDEdited] = useState(draft.idEdited);
  const [role, setRole] = useState(draft.role);
  const [model, setModel] = useState(draft.model);
  const [copyHuman, setCopyHuman] = useState(draft.copyHuman);
  draft = { name, id, idEdited, role, model, copyHuman };
  const [models, setModels] = useState<CatalogModel[]>([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    loadCatalog().then(setModels, () => setModels([]));
  }, []);
  const slug = idEdited ? id : lifecycle.slugify(name);
  const taken = profiles.value.some((p) => p.id === slug);
  const problem = !name.trim() ? "" : !lifecycle.validID(slug) ? "The id must be 1–32 lowercase letters, digits or dashes, starting with a letter or digit." : taken ? `An agent with id ${slug} exists.` : "";
  const ready = !!name.trim() && !problem && !busy;
  const close = () => (newAgentOpen.value = false);
  const submit = async (e: Event) => {
    e.preventDefault();
    if (!ready) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      const created = await lifecycle.CreateProfile(slug, name.trim(), role.trim(), model, copyHuman);
      await refreshProfiles();
      draft = emptyDraft;
      close();
      announce(`Created ${name.trim()}`);
      switchProfile(created.id);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Sheet title="New agent" onClose={close} class="create new-agent">
      <form onSubmit={submit}>
        <label class="field">
          <span class="form-label">Name</span>
          <input value={name} placeholder="Kira" autocomplete="off" spellcheck={false} onInput={(e) => setName((e.target as HTMLInputElement).value)} />
        </label>
        <label class="field">
          <span class="form-label">Id</span>
          <input
            class="mono"
            value={slug}
            autocomplete="off"
            spellcheck={false}
            onInput={(e) => {
              setIDEdited(true);
              setID((e.target as HTMLInputElement).value);
            }}
          />
        </label>
        <p class="muted">The id names the folder, the CLI --agent value and the Slack command /{slug || "id"}. It cannot change later; the name can.</p>
        <label class="field">
          <span class="form-label">Role</span>
          <input value={role} placeholder="One line: what this agent is for" autocomplete="off" onInput={(e) => setRole((e.target as HTMLInputElement).value)} />
        </label>
        <label class="field">
          <span class="form-label">Model</span>
          <select value={model} onChange={(e) => setModel((e.target as HTMLSelectElement).value)}>
            <option value="">Same as the default agent</option>
            {models.map((m) => (
              <option key={`${m.provider}/${m.id}`} value={`${m.provider}/${m.id}`}>
                {`${m.name} · ${m.provider}`}
              </option>
            ))}
          </select>
        </label>
        <label class="form-row check-row">
          <input type="checkbox" checked={copyHuman} onChange={(e) => setCopyHuman((e.target as HTMLInputElement).checked)} />
          <span>Copy facts about you (human.md) from the default agent</span>
        </label>
        <p class="muted">The new agent starts with a blank persona from its name and role. History, jobs, Slack and roles are not copied.</p>
        {(error || problem) && <p class="error">{error || problem}</p>}
        <div class="sheet-actions">
          <Button onClick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={!ready}>
            Create
          </Button>
        </div>
      </form>
    </Sheet>
  );
}

/** NewAgentOverlay mounts the sheet while it is open (slots.overlays). */
export function NewAgentOverlay() {
  return newAgentOpen.value ? <NewAgentSheet /> : null;
}
