// The host's subscription login as the desktop page sees it. The host runs one
// login at a time for every agent and window; while one runs, the page reads its
// stage once a second. It is not an event, because events are kept for replay.

import { computed, effect, signal } from "@preact/signals";
import { generation } from "../bridge/events";
import * as api from "../bridge/signin";
import type { SignInProvider, SignInState } from "../bridge/signin";
import type { ApiError } from "../bridge/types";
import { isStale, requestID } from "../bridge/wails";
import { loadHome } from "../shell/data";
import { stateOf } from "../shell/agents";
import { announce } from "../shell/state";
import { activeProfileId, connection, profiles } from "../state/profile";

const names: Record<string, string> = { anthropic: "Claude", "openai-codex": "ChatGPT" };
export const accountName = (provider: string) => names[provider] ?? provider;
/** canSignIn: the provider has a subscription login that the host can run. */
export const canSignIn = (provider: string) => provider in names;

const logins: Record<string, string> = { anthropic: "anthropic", "openai-codex": "codex" };
const command = (provider: string) => `stead auth login --provider ${logins[provider]}`;

const pollMs = 1000;
const latest = signal<{ generation: number; state: SignInState } | null>(null);

/** signIn is the host's state, null before the first answer of this connection. */
export const signIn = computed(() => (latest.value?.generation === generation.value ? latest.value.state : null));
/** Why the login this page watched did not succeed, or why a step after it failed. */
export const problem = signal<{ provider: string; reason: string; text: string } | null>(null);
/** A call is on its way. */
export const calling = signal(false);

export const running = (s: SignInState | null) => !!s && ["starting", "waiting", "saving"].includes(s.state);

/** The id of the login this page saw running; an older outcome of the host is not news. */
let watched = "";
let timer: ReturnType<typeof setTimeout> | undefined;

const reasons: Record<string, (provider: string) => string> = {
  timeout: () => "The sign-in was not finished within 10 minutes, so it was stopped. Try again.",
  busy: () => "Another Stead program is using the stored sign-ins. Try again in a moment.",
  browser: (p) => `Stead could not open a browser. Run this in a terminal: ${command(p)}`,
  storage: () => "Stead cannot use the folder with the stored sign-ins. To see why, run this in a terminal: stead auth status",
  interrupted: () => "Stead restarted during the sign-in, so nothing was saved. Try again.",
  failed: (p) => `The sign-in to ${accountName(p)} did not finish and nothing was saved. Check the internet connection and try again.`,
};

function fail(provider: string, reason: string): void {
  // A cancel is the owner's own; "exists" is asked, not reported.
  problem.value = reason === "cancelled" ? null : { provider, reason, text: (reasons[reason] ?? (() => ""))(provider) };
}

function apply(next: SignInState): void {
  const before = signIn.peek();
  latest.value = { generation: generation.value, state: next };
  clearTimeout(timer);
  if (running(next)) {
    watched = next.id ?? "";
    timer = setTimeout(() => void refresh(), pollMs);
    return;
  }
  if (!watched) {
    return;
  }
  const mine = watched;
  watched = "";
  if (next.id !== mine) {
    fail(before?.provider ?? "", "interrupted");
  } else if (next.state === "failed") {
    fail(next.provider!, next.reason ?? "failed");
  } else {
    problem.value = null;
    announce(`Signed in to ${accountName(next.provider!)}`);
    void adoptProvider(next.provider!);
  }
}

/** refresh reads the host's state; a host that does not answer is asked again while a login runs. */
export async function refresh(): Promise<void> {
  try {
    apply(await api.SignIn());
  } catch (err) {
    if (isStale(err)) {
      return;
    }
    if (watched) {
      clearTimeout(timer);
      timer = setTimeout(() => void refresh(), pollMs);
    } else {
      // Without an answer nothing is known to be missing.
      latest.value = { generation: generation.value, state: { state: "idle", providers: [] } };
    }
  }
}

async function call(provider: string, run: () => Promise<SignInState>): Promise<void> {
  if (calling.value) {
    return;
  }
  calling.value = true;
  try {
    apply(await run());
  } catch (err) {
    const e = err as ApiError;
    if (e.code === "conflict" || e.code === "not_found") {
      await refresh(); // another window started or ended a login: show that one
    } else if (!isStale(err)) {
      problem.value = { provider, reason: "error", text: e.message ?? String(err) };
    }
  } finally {
    calling.value = false;
  }
}

/** start begins a login; replace is the owner's yes to replacing the stored one. */
export function start(provider: string, replace: boolean): Promise<void> {
  problem.value = null;
  return call(provider, async () => {
    const next = await api.StartSignIn(provider, replace);
    watched = next.id ?? ""; // it may have ended already
    return next;
  });
}

export const cancel = () => call(signIn.value?.provider ?? "", () => api.CancelSignIn(signIn.value?.id ?? ""));
export const openAgain = () => call(signIn.value?.provider ?? "", () => api.OpenSignIn(signIn.value?.id ?? ""));

const providerOf = (provider: string): SignInProvider | undefined => signIn.value?.providers.find((p) => p.provider === provider);

/**
 * neededProvider is the provider of the active agent's model when it has no
 * usable sign-in, "" when nothing is known to be missing, undefined before the
 * host has answered.
 */
export function neededProvider(): string | undefined {
  if (!signIn.value) {
    return undefined;
  }
  const provider = profiles.value.find((p) => p.id === activeProfileId.value)?.model?.split("/")[0] ?? "";
  const known = providerOf(provider);
  return known && !known.usable ? provider : "";
}

/**
 * adoptProvider gives the active agent a model of provider when the one it has
 * cannot be used, as the installer does after a login. A model that works stays.
 */
export async function adoptProvider(provider: string): Promise<void> {
  const profile = profiles.value.find((p) => p.id === activeProfileId.value);
  const model = providerOf(provider)?.model;
  if (!profile || stateOf(profile) !== "running" || !model || !neededProvider()) {
    return;
  }
  problem.value = null;
  calling.value = true;
  try {
    await api.SetDefaultModel(profile.id, requestID(), provider, model);
    await loadHome();
  } catch (err) {
    if (!isStale(err)) {
      problem.value = { provider, reason: "model", text: `You are signed in to ${accountName(provider)}, but its model could not be selected: ${(err as ApiError).message ?? err}` };
    }
  } finally {
    calling.value = false;
  }
}

/** watchSignIn reads the state at every connection; returns the disposer. */
export function watchSignIn(): () => void {
  const dispose = effect(() => {
    generation.value;
    if (connection.value === "connected") {
      void refresh();
    }
  });
  return () => {
    dispose();
    clearTimeout(timer);
    watched = "";
    latest.value = null;
    problem.value = null;
  };
}
