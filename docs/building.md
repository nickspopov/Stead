# Building from source

This is for development and for Linux; to use Stead on a Mac, see [Install](../README.md#install).

Requirements:

- macOS (developed on Apple Silicon), or Linux for headless use
- Go (version in `go.mod`), Python 3.13, Node 22.19 or newer, Git
- Credentials for at least one provider
- Optional: Wails CLI v2.17.1 to build the desktop app; a Slack workspace where you can install an app

```sh
git clone https://github.com/nickspopov/stead.git
cd stead
export GOTOOLCHAIN=local

go build -o bin/ ./cmd/stead ./cmd/stead-tui      # stead-tui must sit next to stead
(cd provider && npm ci --ignore-scripts)          # provider bridge dependencies

# Create the agent home (~/.stead/agents/default). Run this from the checkout:
# the home records it as "repository" and loads the kernel and bridge from it.
./bin/stead init --provider anthropic --model claude-opus-5-6 \
  --python "$(command -v python3.13)" --node "$(command -v node)"
```

Give the provider credentials (see below), then start the daemon in the foreground and attach a client from a second terminal:

```sh
./bin/stead daemon     # terminal 1; Ctrl-C stops it
./bin/stead tui        # terminal 2
./bin/stead status     # service, daemon and model state
```

`./bin/stead chat` is a console chat that runs the agent itself, for when no daemon is running. `./bin/stead help` lists every command; each command takes `--help`.

## Desktop app

```sh
cd desktop && wails build -skipbindings -clean && rm -rf frontend/wailsjs
cp -R build/bin/Stead.app ~/Applications/
cd .. && ./bin/stead desktop       # opens Stead.app for the current agent home
```

The app is a thin window: it attaches to the running daemon and never starts one.

## Build the release archive

`scripts/build-release` makes the archive that `install.sh` installs, with its checksum and a copy of `install.sh`, from the current commit of a clean checkout on an Apple silicon Mac:

```sh
(cd provider && npm ci --ignore-scripts)
python3.13 scripts/build-release --out /Users/Shared/stead
```

It downloads the official Node and python-build-standalone archives that `scripts/runtimes.json` pins by version, URL and SHA-256, and keeps them in `~/Library/Caches/stead-build`. The archive is about 80 MB, unpacked about 240 MB, of which Node and Python are 170. It holds only what a running Stead needs: no Go sources, tests or npm packages of providers that Stead does not offer.
