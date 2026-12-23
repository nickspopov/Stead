// The host's sign-in for the preview: no provider, no browser. A started login
// waits until __preview.signIn(outcome) ends it; ?signin= sets where it begins.

import type { SignInState } from "../src/bridge/signin";

export interface SignInFixture {
  /** Providers with a stored login. */
  stored: string[];
  start(provider: string): SignInState;
  /** finish ends the running login: "done" or a failure reason. */
  finish(outcome: string): void;
  bindings: Record<string, (...args: any[]) => unknown>;
}

const models: Record<string, string> = { anthropic: "claude-opus-5-5", "openai-codex": "gpt-6-astra" };

export function signInFixture(stored: string[], setModel: (profile: string, model: string) => void): SignInFixture {
  let login: Omit<SignInState, "providers"> = { state: "idle" };
  let count = 0;
  const view = (): SignInState => ({
    ...login,
    providers: Object.entries(models).map(([provider, model]) => ({ provider, model, stored: fixture.stored.includes(provider), usable: fixture.stored.includes(provider) })),
  });
  const fixture: SignInFixture = {
    stored,
    start(provider) {
      login = { id: `login-${++count}`, provider, state: "waiting", ...(provider === "openai-codex" ? { code: "WXYZ-4821" } : {}) };
      return view();
    },
    finish(outcome) {
      login = { id: login.id, provider: login.provider, state: outcome === "done" ? "done" : "failed", reason: outcome === "done" ? undefined : outcome, finished_at: new Date().toISOString() };
      if (outcome === "done") {
        fixture.stored = [...new Set([...fixture.stored, login.provider!])];
      }
    },
    bindings: {
      SignIn: view,
      StartSignIn: (provider: string) => fixture.start(provider),
      CancelSignIn: () => (fixture.finish("cancelled"), view()),
      OpenSignIn: view,
      SetDefaultModel: (profile: string, requestID: string, provider: string, model: string) => {
        setModel(profile, `${provider}/${model}`);
        return { request_id: requestID, command_id: "cmd", type: "model.set_default", status: "settled" };
      },
    },
  };
  return fixture;
}
