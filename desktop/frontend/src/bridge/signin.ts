// Typed calls of the host's subscription login (desktop/bindings_signin.go),
// in the desktop app only: the web gateway refuses them.

import type { Receipt } from "./types";
import { daemon, scoped } from "./wails";

export interface SignInProvider {
  /** Model provider: anthropic or openai-codex. */
  provider: string;
  /** A subscription login is stored; it may have expired. */
  stored: boolean;
  /** Stored, or the host has an API key. */
  usable: boolean;
  /** The model to start with. */
  model: string;
}

/** SignInState is the host's one login, running or last, and what is stored for every agent. */
export interface SignInState {
  id?: string;
  provider?: string;
  state: "idle" | "starting" | "waiting" | "saving" | "done" | "failed";
  reason?: string;
  /** What the owner enters in the browser (ChatGPT). */
  code?: string;
  finished_at?: string;
  /** Empty when the host cannot read the login storage. */
  providers: SignInProvider[];
}

export const SignIn = () => daemon<SignInState>("SignIn");
/** StartSignIn begins a login; replace only after the owner agreed to replace the stored one. */
export const StartSignIn = (provider: string, replace: boolean) => daemon<SignInState>("StartSignIn", provider, replace);
export const CancelSignIn = (id: string) => daemon<SignInState>("CancelSignIn", id);
export const OpenSignIn = (id: string) => daemon<SignInState>("OpenSignIn", id);
/** SetDefaultModel changes the model an agent uses for new conversations. */
export const SetDefaultModel = (profile: string, requestID: string, provider: string, model: string) =>
  scoped<Receipt>("SetDefaultModel", profile, requestID, provider, model);
