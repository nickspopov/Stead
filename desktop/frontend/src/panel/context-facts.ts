// Plain-language facts about a conversation's context budget (spec §3.2),
// taken only from what the context route reports. The route does not report
// where compaction runs, so the panel shows no thresholds and no room before a
// summary. A provider-managed context (unbounded) has no enforced input limit:
// its use is measured against the model window.
import type { ContextBudget, ContextState } from "../bridge/capabilities";
import { formatTokens } from "../ui/format";

export interface BudgetFacts {
  window: number;
  limit: number;
  reserve: number;
  safety: number;
  /** The reported figure: tokens, or bytes for an ordinary conversation on the bytes basis. */
  used: number;
  unit: "tokens" | "bytes";
  /** used / limit, or used / window when the provider manages the context. */
  share: number;
  /** The provider keeps and compacts the context itself; Stead enforces no input limit and does not compact it. */
  managed: boolean;
  state: "ok" | "over" | "managed";
}

/** budgetFacts reads a budget. The Resident reports its accepted input in tokens on every basis. */
export function budgetFacts(b: ContextBudget, resident: boolean): BudgetFacts {
  const managed = b.unbounded === true;
  const base = managed ? b.context_tokens : b.input_limit;
  return {
    window: b.context_tokens,
    limit: b.input_limit,
    reserve: b.reserved_output_tokens,
    safety: b.safety_tokens,
    used: b.estimated_input_tokens,
    unit: b.estimate_basis === "bytes" && !resident ? "bytes" : "tokens",
    share: base > 0 ? b.estimated_input_tokens / base : 0,
    managed,
    state: managed ? "managed" : b.estimated_input_tokens > b.input_limit ? "over" : "ok",
  };
}

/** headline is the one sentence under the big number. */
export function headline(f: BudgetFacts, resident: boolean): string {
  if (f.managed) {
    return "The provider keeps and compacts this context itself; Stead does not summarize it.";
  }
  if (resident) {
    return "The Resident folds older history into summaries at its own budget, set in Resident settings.";
  }
  return f.state === "over" ? `Above the ${formatTokens(f.limit)} input limit.` : `${formatTokens(f.limit - f.used)} ${f.unit} below the input limit.`;
}

export interface Basis {
  /** Short label of the measurement source. */
  label: string;
  /** True only for a provider's own count. */
  exact: boolean;
  detail: string;
}

const bases: Record<ContextBudget["estimate_basis"], Basis> = {
  reported: { label: "Provider count", exact: true, detail: "Input tokens the provider reported for the last accepted step." },
  usage: { label: "Provider count + estimate", exact: false, detail: "The prompt size the provider last reported, plus an estimate of what was added since." },
  calibrated: { label: "Calibrated estimate", exact: false, detail: "Priced from earlier provider usage; the system prompt or layout changed since, so no provider has counted it yet." },
  bytes: { label: "Byte count", exact: false, detail: "No provider usage yet: the figure counts bytes, an upper bound on tokens." },
};

const residentBytes: Basis = { label: "Text-size estimate", exact: false, detail: "The provider has not counted this layout: tokens estimated from its text size." };

export function basisOf(b: ContextBudget, resident = false): Basis {
  if (b.estimate_basis === "bytes" && resident) {
    return residentBytes;
  }
  return bases[b.estimate_basis] ?? { label: "Unknown", exact: false, detail: `The daemon reported the basis “${b.estimate_basis || "none"}”.` };
}

export type SummaryFact = { kind: "none" } | { kind: "summary"; through: number } | { kind: "folds"; count: number; newest: number };

/** summaryOf names what replaces older history: nothing yet, a rolling summary, or the Resident's folds. */
export function summaryOf(m: ContextState["current_manifest"]): SummaryFact {
  if ((m.fold_count ?? 0) > 0) {
    return { kind: "folds", count: m.fold_count, newest: m.summary_through };
  }
  return m.summary_through > 0 ? { kind: "summary", through: m.summary_through } : { kind: "none" };
}
