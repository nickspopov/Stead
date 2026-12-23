// Signing in to Claude or ChatGPT from the desktop app: the first screen of an
// agent without a login, a line on the start screen, the button under a run that
// failed for its sign-in, and Settings. The web page never installs this.

import "../ui/signin.css";
import { useState } from "preact/hooks";
import type { SignInProvider } from "../bridge/signin";
import type { RunState } from "../bridge/types";
import { slots } from "../shell/slots";
import { announce, mutationBlock } from "../shell/state";
import { Button, Icon, Mark, Spinner } from "../ui";
import { accountName, adoptProvider, calling, cancel, canSignIn, neededProvider, openAgain, problem, refresh, running, signIn, start, watchSignIn } from "./state";

const plans: Record<string, string> = { anthropic: "Pro or Max subscription", "openai-codex": "Plus, Pro or a work plan" };

/** Running is the login on its way, whichever window or button started it. */
function Running() {
  const s = signIn.value!;
  const account = accountName(s.provider ?? "");
  const code = s.code;
  return (
    <div class="signin-running" role="status">
      <p class="signin-stage">
        <Spinner />
        {s.state === "starting" ? "Opening your browser…" : s.state === "saving" ? "Saving the sign-in…" : `Finish signing in to ${account} in your browser.`}
      </p>
      {code && (
        <div class="signin-code">
          <span>Enter this code there:</span>
          <code>{code}</code>
          <Button size="sm" onClick={() => void navigator.clipboard?.writeText(code).then(() => announce("Code copied"))}>
            Copy
          </Button>
        </div>
      )}
      {s.state !== "saving" && (
        <div class="signin-acts">
          {s.state === "waiting" && (
            <Button variant="ghost" disabled={calling.value} onClick={() => void openAgain()}>
              Open the page again
            </Button>
          )}
          <Button disabled={calling.value} onClick={() => void cancel()}>
            Cancel
          </Button>
        </div>
      )}
    </div>
  );
}

/**
 * SignIn offers the providers: a login, the question before a stored one is
 * replaced, or, with adopt, the choice of a provider that is signed in already.
 */
export function SignIn({ providers, large, adopt }: { providers: string[]; large?: boolean; adopt?: boolean }) {
  const [asking, setAsking] = useState("");
  const s = signIn.value;
  if (!s) {
    return null;
  }
  if (running(s)) {
    return <Running />;
  }
  const failed = problem.value && providers.includes(problem.value.provider) ? problem.value : null;
  // The host found a login that this page did not know of.
  const question = asking || (failed?.reason === "exists" ? failed.provider : "");
  if (question) {
    const account = accountName(question);
    const close = () => {
      setAsking("");
      problem.value = null;
    };
    return (
      <div class="signin-ask" role="group" aria-label={`Replace the ${account} sign-in`}>
        <p>{`A ${account} sign-in is already stored on this Mac. If you finish a new one, it replaces the stored one for every agent here.`}</p>
        <div class="signin-acts">
          <Button onClick={close}>Keep it</Button>
          <Button variant="primary" onClick={() => (close(), void start(question, true))}>
            Sign in again
          </Button>
        </div>
      </div>
    );
  }
  const block = mutationBlock.value;
  const option = (provider: string, index: number) => {
    const known: SignInProvider | undefined = s.providers.find((p) => p.provider === provider);
    const account = accountName(provider);
    const use = adopt && known?.usable;
    const label = use ? `Use ${account}` : known?.stored ? `Sign in to ${account} again` : `Sign in with ${account}`;
    const press = () => (use ? void adoptProvider(provider) : known?.stored ? setAsking(provider) : void start(provider, false));
    const primary = large && index === 0;
    return large ? (
      <Button key={provider} variant={primary ? "primary" : "default"} class="signin-option" disabled={calling.value || !!block} onClick={press}>
        <b>{label}</b>
        <small>{use ? "Already signed in on this Mac" : plans[provider]}</small>
      </Button>
    ) : (
      <Button key={provider} disabled={calling.value || !!block} tip={block || undefined} onClick={press}>
        {label}
      </Button>
    );
  };
  return (
    <div class={large ? "signin large" : "signin"}>
      {failed?.text && (
        <p class="signin-problem" role="alert">
          {failed.text}
        </p>
      )}
      {providers.map(option)}
    </div>
  );
}

/** Connect is the first screen of an agent whose model has no sign-in. */
function Connect() {
  const needed = neededProvider();
  const others = (signIn.value?.providers ?? []).map((p) => p.provider).filter((p) => p !== needed);
  // A provider that is signed in already is the shorter way.
  const usable = (p: string) => !!signIn.value?.providers.find((x) => x.provider === p)?.usable;
  const order = [...others.filter(usable), ...(needed ? [needed] : []), ...others.filter((p) => !usable(p))];
  return (
    <div class="start connect">
      <Mark size={48} state="idle" />
      <h2>Connect a model</h2>
      <p class="start-line">Your agent runs on your own subscription. You sign in once, in your browser.</p>
      <SignIn providers={order} large adopt />
      <p class="signin-note">What you work on is sent to that provider. The sign-in, memory and history stay on this Mac. Every agent here uses the same sign-in.</p>
    </div>
  );
}

/** SignedIn: a login ended after since, so what failed then can be tried again. That is the owner's to do. */
function SignedIn({ provider }: { provider: string }) {
  return (
    <p class="signin-done">
      <Icon name="check" size={14} /> {`You are signed in to ${accountName(provider)}. Send your message again.`}
    </p>
  );
}

const signedInAfter = (provider: string, since = "") => {
  const s = signIn.value;
  return s?.state === "done" && s.provider === provider && Date.parse(s.finished_at ?? "") > Date.parse(since);
};

/** Line is the sign-in on the start screen: the agent's model has none, or a creation was refused for it at since. */
function Line({ provider, since }: { provider: string; since?: string }) {
  if (signedInAfter(provider, since)) {
    return <SignedIn provider={provider} />;
  }
  return (
    <div class="signin-line">
      <p>{`Your agent needs a sign-in to ${accountName(provider)} before it can answer.`}</p>
      <SignIn providers={[provider]} />
    </div>
  );
}

/** AfterRun is what a run that failed for its sign-in offers. */
function AfterRun({ provider, run }: { provider: string; run: RunState }) {
  return signedInAfter(provider, run.finished_at) ? <SignedIn provider={provider} /> : <SignIn providers={[provider]} />;
}

/** Accounts are the stored sign-ins in Settings, where another account can take their place. */
function Accounts() {
  const s = signIn.value;
  if (!s) {
    return null;
  }
  return (
    <>
      <h3 class="t-caption muted">Model accounts</h3>
      {running(s) ? (
        <Running />
      ) : (
        <>
          {s.providers.map((p) => (
            <div class="form-row signin-account" key={p.provider}>
              <span class="form-label">
                {accountName(p.provider)}
                <small>{p.stored ? "Signed in" : p.usable ? "Uses an API key" : "Not signed in"}</small>
              </span>
              <SignIn providers={[p.provider]} />
            </div>
          ))}
          <p class="muted">Every agent on this Mac uses these sign-ins.</p>
        </>
      )}
    </>
  );
}

/** installSignIn fills the sign-in slots of the desktop app; returns the disposer. */
export function installSignIn(): () => void {
  slots.signIn = { needed: neededProvider, refresh: () => void refresh(), can: canSignIn, Connect, Line, AfterRun, Accounts };
  const stop = watchSignIn();
  return () => {
    stop();
    slots.signIn = undefined;
  };
}
