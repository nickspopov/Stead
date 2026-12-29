// What a failed run says to its owner. The daemon records only a closed set of
// labels ("<stage>/<class>"), never the provider's text.

/** Terminal commands that sign in again, by provider. */
const signIn: Record<string, { account: string; command: string; withConfigDir?: string }> = {
  anthropic: { account: "Claude", command: "stead auth login --provider anthropic" },
  "openai-codex": { account: "ChatGPT", command: "stead auth login --provider codex" },
  "claude-cli": {
    account: "the claude CLI",
    command: "claude auth login",
    withConfigDir: 'CLAUDE_CONFIG_DIR="/path/from/claudeConfigDir" claude auth login',
  },
  agy: { account: "the agy CLI", command: "agy (it asks you to sign in)" },
};

function signInText(provider: string, here: boolean): string {
  const known = signIn[provider];
  if (!known) {
    return `The provider${provider && ` ${provider}`} did not accept Stead's sign-in or API key. Check it, then send your message again.`;
  }
  const what = `Stead could not use the sign-in to ${known.account}: it is missing, expired or revoked, or there was no connection to renew it.`;
  if (here) {
    return `${what} Sign in again, then send your message again.`;
  }
  const where = known.command.startsWith("stead ") ? " (if the command is not found: ~/.local/bin/stead)" : "";
  const run = known.withConfigDir
    ? `run one of these there in a terminal. If this agent's config.json has no claudeConfigDir: ${known.command}. If it has one, with its path in the quotes: ${known.withConfigDir}`
    : `run this there in a terminal: ${known.command}${where}`;
  return `${what} If the computer is online, ${run}. Then send your message again.`;
}

/** failureText is the sentence of a Failure label, "" for a label that has none. model is provider/model; signInHere: a button to sign in is below. */
export function failureText(label: string | undefined, model = "", signInHere = false): string {
  switch (label) {
    case "model/sign-in":
      return signInText(model.split("/")[0], signInHere);
    case "model/limit":
      return "The provider refused the request: too many requests, or the usage limit of your plan is reached. Try again later or choose another model.";
    case "model/provider":
      return "The model provider returned an error. Send your message again; if it keeps failing, choose another model.";
    case "model/refusal":
      return "The model provider declined this request.";
    case "model/first-output-timeout":
      return "Timed out waiting for the first model output. Stead did not retry the timed-out request.";
    case "context/media-size":
      return "The images and audio of your message and of the latest tool result are too large together for one request. Send another message to continue; the older ones are then left out.";
    case "tool/kernel-start":
      return "The Python process of this conversation did not start.";
    case "host/instructions":
      return "The agent's Instructions record is damaged and could not be read. Open the Agent window, section Instructions, and replace it.";
  }
  return "";
}
