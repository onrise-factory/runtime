#!/bin/sh
set -eu

ui_dir=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ui_dir"
browser=$(node -p 'require("@playwright/test").chromium.executablePath()')
case "$browser" in
  /ms-playwright/chromium-*/chrome-linux64/chrome) ;;
  *) echo "visual browser is not the Playwright image's bundled Chromium: $browser" >&2; exit 1 ;;
esac
if [ ! -x "$browser" ]; then echo "visual browser is missing: $browser" >&2; exit 1; fi
case "$("$browser" --version)" in
  *161.0.8219.4*) ;;
  *) echo 'visual browser version mismatch' >&2; exit 1 ;;
esac

export FONTCONFIG_FILE="$ui_dir/tests/visual/fonts.conf"
export FONTCONFIG_PATH="$ui_dir/tests/visual"
case "${1:-}" in
  test) shift; exec xvfb-run -a node node_modules/@playwright/test/cli.js test --config playwright.visual.config.ts "$@" ;;
  update) exec xvfb-run -a node scripts/refresh-visual.mjs ;;
  capture) exec xvfb-run -a node scripts/capture-visual-evidence.mjs ;;
  *) echo 'usage: visual-browser.sh test|update|capture' >&2; exit 2 ;;
esac
