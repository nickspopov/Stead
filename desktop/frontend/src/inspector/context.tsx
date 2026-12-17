// Context pieces shared by the composer gauge and the Agent sheet: the
// estimate basis caption and the context policy explainer.

import type * as cap from "../bridge/capabilities";

export const explainer =
  "The model sees committed memory, a rolling summary and the most recent history. At 75% of the context window the model is warned once; at 80%, or when a request would exceed the input limit, older history is replaced by a tool-free summary at the next safe model-request boundary; Compact now does it at once, or when the active run ends. SQLite history is never deleted. A failed compaction leaves the previous projection intact.";

const basisCaptions: Record<cap.ContextBudget["estimate_basis"], string> = {
  reported: "Provider-reported input for the last accepted step.",
  usage: "Estimate: last provider-reported prompt plus subsequent changes.",
  calibrated: "Estimate from earlier provider usage; the system prompt or layout has changed since.",
  bytes: "Byte estimate, not a provider count.",
};

export const estimateCaption = (b: cap.ContextBudget) => basisCaptions[b.estimate_basis];
