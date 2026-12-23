#!/bin/bash
# Install or update Stead for the current user of an Apple silicon Mac.
#
#   curl -fsSL https://raw.githubusercontent.com/nickspopov/stead/main/install.sh | bash
#   bash install.sh --from stead-macos-arm64.tar.gz      (its .sha256 file beside it, or --sha256 HEX)
#
# This script checks the system, gets and verifies the archive and unpacks it. The rest is scripts/stead-setup
# in the archive, run by the archive's own Python.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: install.sh [--from FILE [--sha256 HEX]] [--version TAG] [--web | --no-web] [--no-login] [--no-open]

Installs Stead for the current macOS user, or updates it. Safe to run again at any time.
  --from FILE     use a local archive; its checksum is read from FILE.sha256 or --sha256
  --version TAG   download this release instead of the latest
  --web, --no-web serve the web gateway on this Mac (on for a new installation)
  --no-login      do not ask for the provider sign-in
  --no-open       do not open the app
EOF
}

fail() {
  printf '\nStead installer: %s\n' "$*" >&2
  exit 1
}

check_system() {
  [ "$(uname -s)" = Darwin ] || fail "this installer is for macOS. For Linux see docs/linux.md in the repository."
  # uname reports x86_64 on Apple silicon in a Rosetta terminal; this does not.
  [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = 1 ] || fail "Stead needs a Mac with Apple silicon; this one has an Intel processor."
  local major
  major=$(sw_vers -productVersion | cut -d. -f1)
  [ "$major" -ge 13 ] || fail "Stead needs macOS 13 or newer; this is $(sw_vers -productVersion)."
  [ "$(id -u)" != 0 ] || fail "run this as the user who will use Stead, without sudo."
  [ -d "$HOME" ] && [ -O "$HOME" ] && [ -w "$HOME" ] || fail "HOME is $HOME, which is not a writable home folder of $(id -un). In a su shell use: su - $(id -un)"
  # The service has no Homebrew in its PATH, so it needs Apple's Git. Without the tools /usr/bin/git opens a dialog.
  xcode-select -p >/dev/null 2>&1 || fail "Git is missing. Install Apple's Command Line Tools with: xcode-select --install
When that has finished, run this command again."
  local git
  git=$(/usr/bin/git --version 2>&1) || fail "Apple's Git does not work: $git"
  launchctl print "gui/$(id -u)" >/dev/null 2>&1 || fail "$(id -un) has no desktop session, which the background service needs.
Log in to this Mac as $(id -un) (fast user switching works) and run this command in a Terminal there."
}

# The download folder of the newest release that has the archive. GitHub's "latest" link skips prereleases,
# and its links spell the repository as it was created, not as this script does.
latest_release() {
  local list url
  list=$(curl -fsSL --proto '=https' --retry 3 "https://api.github.com/repos/nickspopov/stead/releases?per_page=100") ||
    fail "cannot read the list of releases from api.github.com. Check the internet connection, try again later, or name a release with --version TAG."
  url=$(printf '%s\n' "$list" | grep -ioE "\"browser_download_url\": *\"${1//./\\.}/v[0-9][^\"/]*/${2//./\\.}\"" | cut -d'"' -f4 | sort -V | tail -n 1) ||
    fail "no published release has $2 yet."
  printf '%s\n' "${url%/*}"
}

main() {
  local from="" sum="" version="" options=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --from | --sha256 | --version)
        [ $# -gt 1 ] || fail "$1 needs a value."
        case "$1" in --from) from=$2 ;; --sha256) sum=$2 ;; --version) version=$2 ;; esac
        shift
        ;;
      --web | --no-web | --no-login | --no-open) options+=("$1") ;;
      -h | --help) usage && exit 0 ;;
      *) usage >&2 && fail "unknown option $1" ;;
    esac
    shift
  done
  check_system

  local releases="$HOME/.local/share/stead/releases" name=stead-macos-arm64.tar.gz
  mkdir -p "$releases" 2>/dev/null && [ -w "$releases" ] || fail "cannot write to $releases. Check who owns the folders on this path: ls -ld ~/.local ~/.local/share"
  local free
  free=$(df -Pk "$releases" | awk 'NR == 2 { print $4 }')
  [ "$free" -ge 1500000 ] || fail "not enough free disk space: 1.5 GB needed, $((free / 1000)) MB free."
  # An installation killed before its cleanup leaves this directory behind.
  find "$releases" -maxdepth 1 -type d -name '.install-??????' -mtime +1 -exec rm -rf {} + 2>/dev/null || true
  staging=$(mktemp -d "$releases/.install-XXXXXX")
  trap 'rm -rf "$staging"' EXIT
  trap 'exit 130' INT TERM HUP

  # A local archive is copied first: what is verified is what gets unpacked.
  if [ -n "$from" ]; then
    [ -r "$from" ] && [ -f "$from" ] || fail "cannot read $from. Another user's files are private; put the archive in /Users/Shared."
    if [ -z "$sum" ]; then
      [ -r "$from.sha256" ] || fail "no checksum: put $(basename "$from").sha256 beside the archive or give --sha256."
      sum=$(cut -d' ' -f1 <"$from.sha256")
    fi
    # Not cp: it copies the quarantine mark of a browser download, and tar would put that on every program.
    # They are not notarized, so macOS would refuse them, though the user chose to run this installer.
    cat <"$from" >"$staging/$name"
  else
    local base=https://github.com/nickspopov/stead/releases/download
    if [ -n "$version" ]; then base="$base/$version"; else base=$(latest_release "$base" "$name"); fi
    echo "Downloading Stead ${base##*/}..."
    [ -n "$sum" ] || sum=$(curl -fsSL --proto '=https' --retry 3 "$base/$name.sha256" | cut -d' ' -f1) ||
      fail "cannot download $base/$name.sha256. Check the internet connection; if it works, this release has no archive for macOS."
    curl -fL --proto '=https' --retry 3 --progress-bar -o "$staging/$name" "$base/$name" || fail "the download of $base/$name failed. Run the same command again."
  fi
  sum=$(printf %s "$sum" | tr 'A-F' 'a-f')
  [[ "$sum" =~ ^[0-9a-f]{64}$ ]] || fail "the checksum is not a SHA-256 value: $sum"
  [ "$(shasum -a 256 <"$staging/$name" | cut -d' ' -f1)" = "$sum" ] || fail "the archive does not match its checksum. It is damaged or not the published one; nothing was installed."
  echo "Checksum verified. Unpacking..."
  mkdir "$staging/unpacked"
  tar -xzf "$staging/$name" -C "$staging/unpacked" || fail "cannot unpack the archive."
  rm "$staging/$name"
  local release="$staging/unpacked/stead"
  [ -x "$release/runtime/python/bin/python3.13" ] && [ -f "$release/scripts/stead-setup" ] || fail "this archive is not a Stead release for macOS."
  "$release/runtime/python/bin/python3.13" "$release/scripts/stead-setup" --staged "$release" ${options[@]+"${options[@]}"}
}

# The last line: a partly received script does nothing.
main "$@"
