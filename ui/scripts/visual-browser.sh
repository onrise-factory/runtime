#!/bin/sh
set -eu

ui_dir=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ui_dir"
browser_dir="$ui_dir/.visual-browser"
archive="$browser_dir/chrome.deb"
browser="$browser_dir/opt/google/chrome/chrome"
expected_sha=41145cd1d7b45a1e6138cb5dd57af3ceadd500693c011638c9befc8be8cede84
url=https://dl.google.com/linux/chrome/deb/pool/main/g/google-chrome-stable/google-chrome-stable_159.0.8154.112-1_amd64.deb

mkdir -p "$browser_dir"
if ! printf '%s  %s\n' "$expected_sha" "$archive" | sha256sum --check --status; then
  curl --fail --location --silent --show-error --retry 3 "$url" -o "$archive.partial"
  mv "$archive.partial" "$archive"
fi
printf '%s  %s\n' "$expected_sha" "$archive" | sha256sum --check
if [ ! -x "$browser" ]; then dpkg-deb -x "$archive" "$browser_dir"; fi
case "$("$browser" --version)" in
  *159.0.8154.112*) ;;
  *) echo 'visual browser version mismatch' >&2; exit 1 ;;
esac

export ONRISE_CHROME_EXECUTABLE="$browser"
export FONTCONFIG_FILE="$ui_dir/tests/visual/host-fontconfig-flat/fonts.conf"
export FONTCONFIG_PATH="$ui_dir/tests/visual/host-fontconfig-flat"
case "${1:-}" in
  test) shift; exec xvfb-run -a node node_modules/@playwright/test/cli.js test --config playwright.visual.config.ts "$@" ;;
  update) exec xvfb-run -a node scripts/refresh-visual.mjs ;;
  capture) exec xvfb-run -a node scripts/capture-visual-evidence.mjs ;;
  *) echo 'usage: visual-browser.sh test|update|capture' >&2; exit 2 ;;
esac
