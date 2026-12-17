import { expect, test } from "vitest";
import type { ContextBudget } from "../src/bridge/capabilities";
import { estimateCaption } from "../src/inspector/context";

const budget = (estimate_basis: ContextBudget["estimate_basis"]): ContextBudget => ({
  context_tokens: 200000,
  reserved_output_tokens: 8192,
  safety_tokens: 4096,
  input_limit: 187712,
  estimated_input_tokens: 1000,
  estimate_basis,
  image_tokens_per_image: 32768,
  image_bytes: 0,
  image_bytes_limit: 10485760,
});

test("context caption names the basis; only reported is exact", () => {
  expect(estimateCaption(budget("reported"))).toBe("Provider-reported input for the last accepted step.");
  expect(estimateCaption(budget("usage"))).toBe("Estimate: last provider-reported prompt plus subsequent changes.");
  expect(estimateCaption(budget("calibrated"))).toBe("Estimate from earlier provider usage; the system prompt or layout has changed since.");
  expect(estimateCaption(budget("bytes"))).toBe("Byte estimate, not a provider count.");
});
