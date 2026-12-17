// Owner replies to an agent message: of the Resident Chat, or agent prose of an
// ordinary conversation's transcript. A row asks the conversation's composer to
// quote a message (replyRequest, consumed like the picker request); the composer
// keeps the quote with the draft (receipts.ts) and sends its key as the input's
// reply link.

import { signal } from "@preact/signals";
import type { ChatAudience } from "../bridge/types";

/** ReplyTo is the agent message an input replies to: its key (Chat f:… or a:…, or m:<message id> in an ordinary conversation) and what the quote shows. */
export interface ReplyTo {
  readonly key: string;
  /** Single-line excerpt of the message. */
  readonly text: string;
  /** A Slack message: the reply stays local. */
  readonly audience: ChatAudience;
}

export const replyRequest = signal<{ profileId: string; conversationId: string; reply: ReplyTo } | null>(null);

/**
 * excerpt is the single-line start of a message as a quote shows it: the rule of the route's ChatQuote.text
 * (store.Excerpt with QuoteRunes), for the agent message the composer quotes before any route returns it.
 */
export function excerpt(text: string): string {
  // Go's unicode.IsSpace, which splits strings.Fields.
  const line = text.split(/[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+/).filter(Boolean).join(" ");
  const runes = [...line];
  return runes.length > 200 ? runes.slice(0, 200).join("") + "…" : line;
}
