# Headless Linux (Raspberry Pi)

Stead runs without a desktop on 64-bit Linux, for example Raspberry Pi OS (Debian 12) on a Raspberry Pi 5. Use `stead tui` over SSH or the web gateway as the interface.

## Requirements on the device

Git; Python 3.13 (Debian 12 ships 3.11): `uv python install 3.13`, then `uv python find 3.13` prints its path; Node 22.19 or newer from the nodejs.org `linux-arm64` tarball (Debian 12 apt has Node 18). Go is needed only to build on the device.

## Build

Stead is pure Go, so cross-build on another machine or build on the device:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/ ./cmd/stead ./cmd/stead-tui
```

## Install a release directory

Copy the checkout's tracked files (`git archive`) plus `bin/` to `~/.local/share/stead/releases/<revision>` on the device, then install the bridge dependencies there:

```sh
REL=~/.local/share/stead/releases/<revision>
(cd "$REL/provider" && npm ci --ignore-scripts)
```

Create the root and its agents. A release directory made this way has no `runtime/`, so `host.json` needs absolute interpreter paths:

```sh
PY=$(uv python find 3.13); NODE=$(command -v node)
mkdir -p ~/.stead/agents
printf '{"python":"%s","node":"%s","repository":"%s"}\n' "$PY" "$NODE" "$REL" > ~/.stead/host.json
"$REL/bin/stead" init --home ~/.stead/agents/default \
  --provider anthropic --model claude-opus-5-6
"$REL/bin/stead" agent create Coder --model anthropic/claude-opus-5-6
```

## Credentials

Put API keys (`ANTHROPIC_API_KEY`, `KIMI_API_KEY`, and `SLACK_BOT_TOKEN`/`SLACK_APP_TOKEN` for the default profile) as `KEY=value` lines in `~/.stead/service/env` with mode 0600; the service reads it. Or log in over SSH: `stead auth login --provider anthropic` prints a URL and accepts the pasted redirect URL or code; `stead auth login` (Codex) uses a device code. When copying a home or its `auth/` files from another machine, keep their modes (`rsync -a`): the auth store refuses a directory that is not 0700 or a file that is not 0600, owned by the user. `stead mcp login` prints the authorization URL only in an interactive terminal when no display is available (its callback goes to 127.0.0.1 on the device: forward the port with `ssh -L`); `--device` avoids the callback.

## Service

`scripts/stead-service` writes a systemd user unit on Linux, enables it and controls it through `systemctl --user`:

```sh
"$PY" "$REL/scripts/stead-service" install --root ~/.stead --binary "$REL/bin/stead"
"$PY" "$REL/scripts/stead-service" start --root ~/.stead       # also: status, stop, restart
sudo loginctl enable-linger "$USER"                           # start at boot without a login
```

The unit (`~/.config/systemd/user/dev.stead.<hash>.service`, the name is printed) runs `stead host`, restarts it 10 seconds after a crash, logs to `~/.stead/service/stdout.log` and `stderr.log` (`stead logs`), and honours an intentional stop across reboots. The unit caps memory at `MemoryHigh=3G` and `MemoryMax=4G`, sized for an 8 GB device shared with other programs. Stead itself is small (about 30 MB for the host plus about 30 MB per live Python kernel; each child agent adds a kernel), so the real load is the builds and tests the agent runs. Change the limits with `systemctl --user edit <unit>`; they take effect only where the memory cgroup controller is delegated to user services. Check with `cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers`; if `memory` is missing, add `cgroup_enable=memory` to the kernel command line (on Raspberry Pi OS, `/boot/firmware/cmdline.txt`) and reboot. With `OOMPolicy=continue` an out-of-memory kill ends only the offending process. Stop and restart signal only the host (`KillMode=process`): it ends its ordinary shells itself, and persistent shells keep running across a restart. Paths with `"`, `\`, `$` or control characters are refused by `install`; it warns when `service/env` is readable by group or others.

The unit's `PATH` is systemd's minimal default, so `claude` in `~/.local/bin` is not found (`claude_cli_missing`): set an absolute `claudeCommand` in `~/.stead/host.json`. `stead restart` restarts an agent inside the running host and does not reread `host.json` or `service/env`; after changing either, run `stead host restart`.

## Update and rollback

Install the new release directory as above, then stop the service, set `repository` in `host.json` to it, rerun `install` with the new release's `stead-service` and `bin/stead`, and `start`. Rolling back is the same with the previous directory. Optionally point a `~/.local/share/stead/current` symlink at the active release for your shell; `stead status` shows the release name. `stead-service switch`, which automates this with backups on macOS, is not available on Linux.
