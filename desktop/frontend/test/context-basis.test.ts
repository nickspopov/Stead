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

test("context caption names the estimate basis", () => {
  expect(estimateCaption(budget("usage"))).toBe("last provider-reported prompt + byte estimate of later messages");
  expect(estimateCaption(budget("bytes"))).toBe("byte estimate, not a provider count");
  expect(estimateCaption(undefined)).toBe("byte estimate, not a provider count");
});
