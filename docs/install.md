# Installing, updating and removing Stead on a Mac

The [README](../README.md#install) has the install command and the first steps. This page has the details.

For the sign-in the command prints a web address: open it in a browser. If Apple's Command Line Tools are missing, it says how to get them. If the installation is interrupted, run the command again.

## What is installed where

| What | Where |
|---|---|
| App | `~/Applications/Stead.app` |
| Agents, memory, history, logins | `~/.stead` |
| A [paired iPhone](interfaces.md#iphone-on-the-local-network), if there is one | `~/.stead.phone` |
| Releases, and `current`, a link to the active one | `~/.local/share/stead` |
| `stead` command | `~/.local/bin/stead` |
| Service, starts at login | `~/Library/LaunchAgents/dev.stead.<hash>.plist` |

## Sign-in, status and pausing

If a message ends with **Run failed**, the line below it says why if Stead knows, for example that you have to sign in again; the app then has a button for it. **Settings**, **Model accounts** changes the account. All agents on the Mac share these sign-ins, and you can sign in only in the app on the Mac or with `stead auth login` in a terminal, not from the web page. `stead status` shows whether Stead runs, `stead logs` what the service wrote. If your terminal does not find `stead`, use `~/.local/bin/stead`.

To pause Stead, run `stead host stop`: it stays off, also after a login, until `stead host start`. Closing the app does not stop the agent.

## The web page

The installer turns on the [web gateway](interfaces.md#web-gateway) for this Mac only, on the first free port from 8787, and prints its address. To sign in there, create a device token with `stead web token create my-browser` and paste it into the page. Every browser gets its own token with its own name. A phone cannot reach this address; see [Web gateway](interfaces.md#web-gateway) for that.

Options for scripts: `--no-web`, `--no-login`, `--no-open`, `--version TAG`; with the piped command they follow `bash -s --`.

## From a file, or for another user of the same Mac

Get `stead-macos-arm64.tar.gz`, its `.sha256` file and `install.sh` from a release, or [build them](building.md#build-the-release-archive). The checksum shows that the archive arrived undamaged. It is not a signature: the file comes from the same place as the archive, so it does not protect against someone who can replace both. Get them only from a source you trust. The programs are not notarized by Apple. An archive downloaded with a browser carries a quarantine mark, with which macOS would refuse to start them; the installer verifies the checksum and installs without the mark. Start `install.sh` with `bash` as below, not with a double click.

Every user has a separate Stead. Other users cannot read your home folder, so put the three files in a shared one. Then log in to macOS as the other user (fast user switching works; `su` in a Terminal does not, because the service needs a desktop session) and run:

```sh
bash /Users/Shared/stead/install.sh --from /Users/Shared/stead/stead-macos-arm64.tar.gz
```

## Update

Run the install command again. If there is a newer release, it backs up `~/.stead` to `~/.stead/backups`, switches, checks that no message, run or memory commit is missing and that the agents that were running run again, and returns to the old release if anything fails. Without a newer release it only repairs what is missing. Your configuration and the web address stay as they are; if another program has taken the address since, change `web.listen` in `~/.stead/host.json` and run `stead host restart`. Quit and reopen the app afterwards. Backups are kept until you delete them. So are old releases, about 240 MB each: after an update the installer lists the ones older than the previous release for which it finds no use, with the command to delete them. It does not delete them itself, because it cannot see everything, for example an agent home without a service or a project environment made with the Python of an old release.

## Uninstall

If the installer said that it left an app or a `stead` command of yours unchanged, leave that one out of the second line.

```sh
~/.local/share/stead/current/bin/stead host uninstall    # stops the service and removes it from login
rm -rf ~/Applications/Stead.app ~/.local/bin/stead ~/.local/share/stead
```

Your agents with their memory, history and logins stay in `~/.stead`, and a later installation finds them again. A paired iPhone would have access again then: run `stead phone revoke` before you uninstall, or delete `~/.stead.phone`. Slack tokens and the voice key, if you set them, stay in the login Keychain. Delete them yourself if you want them gone.
