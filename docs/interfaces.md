# Web, phone, voice and Slack

## Web gateway

The installer sets this up. Otherwise add a listen address to the home's `config.json` (for a host root, to `host.json`) and create a device token:

```json
"web": { "listen": "127.0.0.1:8787" }
```

```sh
stead web token create laptop    # prints the token once
```

Restart the daemon (`stead host restart` for the installed service) and open `http://127.0.0.1:8787`. If another program uses the address, `stead host` runs without the gateway, says so in `stead status` and in its log, and tries again every 15 seconds. To reach the gateway from another device, listen on another address, for example the Mac's Tailscale address. A non-loopback address outside the Tailscale range prints a warning: tokens travel over plain HTTP.

To drive an agent from a script or another program, see [Driving an agent from another program](agent-api.md).

## Voice calls

Set one OpenAI API key per host in desktop **Settings → Voice** or from a terminal on the host:

```sh
stead voice set-key     # hidden prompt; run again to replace
stead voice status      # configured or not, never the key
stead voice remove-key
```

Use `--root PATH` for a specific host or `--home PATH` for a standalone home. On macOS Stead uses the login Keychain. On Linux the key is a private file (`auth/openai-voice-key`, mode `0600`) under the root or home. Protect backups too. These interfaces never display a stored key; they do not isolate it from other processes running as your user. The web gateway cannot set or remove the key.

Choose a voice in **Agent → Voice** for each profile. Preview starts a billed OpenAI session without the microphone or chat history. Changes apply to the next call. In a writable local conversation, select **Voice** next to Send. Browser microphone access requires HTTPS or localhost. Calls and previews use GPT-Live; voice usage is billed separately from agent work.

During a call OpenAI receives audio, recent conversation context and delegated replies. Speech is treated as owner input, with the same authority as typing. Mute stops microphone input; End stops the call, not work already submitted. The clock button opens saved transcripts for this conversation. Stead stores text and timing, not audio. Older calls remain readable as plain text.

## Slack

Stead connects to Slack in Socket Mode, one Slack app per agent. Under a host root:

1. `./bin/stead agent slack default manifest` prints the app manifest; create the app from it at api.slack.com and install it to your workspace.
2. `./bin/stead agent slack default set-tokens` reads the bot and app tokens and stores them in the macOS Keychain.
3. Set `ownerUserId` and `workspaceId` (your Slack user and team IDs) in the agent's `config.json`.
4. Run `./bin/stead host`.

The agent answers the owner's DMs and mentions, follows threads, and accepts `/stead help | status | stop | new | model | resident`. A single home without a host can run `stead slack` with `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` in the environment. `scripts/stead-service` installs that as a launchd agent or, on Linux, a systemd user unit (`install --home … --binary …`, then `stead start`).
