// The sentence under "Run failed": from the daemon's closed set of labels.
import { expect, test } from "vitest";
import { failureText } from "../src/transcript/failure";

test.each([
  ["anthropic/claude-opus-5-6", "Claude", "stead auth login --provider anthropic"],
  ["openai-codex/gpt-6.3-astra", "ChatGPT", "stead auth login --provider codex"],
  ["claude-cli/opus", "claude CLI", "claude auth login"],
])("a refused sign-in of %s names the account and the command", (model, account, command) => {
  const text = failureText("model/sign-in", model);
  expect(text).toContain(account);
  expect(text).toContain(`terminal: ${command}`);
});

test("only the claude CLI's advice selects the agent's config directory, before the command", () => {
  const text = failureText("model/sign-in", "claude-cli/opus");
  expect(text).toMatch(/If claudeConfigDir is set .* first set CLAUDE_CONFIG_DIR .*terminal: claude auth login\./);
  expect(failureText("model/sign-in", "anthropic/claude-opus-5-6")).not.toContain("CLAUDE_CONFIG_DIR");
});

test("with a button to sign in below, the sentence names no command", () => {
  const text = failureText("model/sign-in", "anthropic/claude-opus-5-6", true);
  expect(text).toContain("Sign in again, then send your message again.");
  expect(text).not.toContain("stead auth");
});

test("other labels: a sentence when there is one, nothing for an unknown label", () => {
  expect(failureText("model/sign-in", "kimi-coding/k3")).toContain("kimi-coding");
  expect(failureText("model/sign-in")).toContain("The provider did not accept");
  expect(failureText("model/limit")).toContain("usage limit");
  expect(failureText("host/internal")).toBe("");
  expect(failureText(undefined)).toBe("");
});
