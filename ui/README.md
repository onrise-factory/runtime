# ONRISE UI

A Vite + React + TypeScript project with Tailwind v4 and shadcn/ui.
It imports no runtime Go package and builds no Go binary.

The production bundle is committed to `../internal/web/static/`
(generated — do not edit it by hand; it is overwritten by `npm run
build`). Nothing in the Go program serves or embeds it yet.

## Toolchain

Node and npm are pinned: the version in `../.nvmrc` (also in
`package.json`'s `engines` and `packageManager` fields), with
`.npmrc`'s `engine-strict=true` so `npm ci` fails outright on a
mismatched toolchain instead of only warning.

## Commands

```sh
npm ci
npm run lint
npm run typecheck
npm test
npm run build
npm run check:drift
npm run test:security
npx playwright install --with-deps chromium   # once, to add test:browser
npm run test:browser
npm run test:visual  # inside the pinned image below
```

See each script's entry in `package.json` and its implementation under
`scripts/` for what it actually does.

## Build drift

`npm run check:drift` (`scripts/check-drift.mjs`) rebuilds into a
temp directory and compares it, file by file, against the committed
`internal/web/static/`. If it reports drift, run `npm run build` and
commit the result.

## Gallery

`gallery.html` is a dev-only page listing design tokens and reusable component variants. Run
`npm run dev` and open it, or build and serve `internal/web/static/
gallery.html` to see the production version.

## Visual references

`tests/visual/approved-png/` retains the eight unmodified, owner-approved
1440 × 900 page screenshots from
`plans/261219-1304-runtime-ui-mockup/mockup/screenshots/`.
`tests/visual/source/` contains the separately approved mockup HTML, CSS, JS,
icons and vendor assets. Fourteen active references under
`tests/visual/reference/` are direct crops of the approved PNGs: the visible
sidebar, Cancelled badge, density control, run tabs, transcript, approval gate
and settings controls in both themes. The other six come from the approved
HTML: the owner-adjusted table, open reject dialog and stress transcript, also
in both themes. No reference comes from a gallery screenshot.
`stress-run.html` adds the fixed 500 × 2,000 transcript
fixture to the approved run HTML. `css/owner-table-overrides.css` applies the
approved README's 40px table header and neutral `succeeded` badge; those
owner decisions supersede the original index screenshot.

The [PNG provenance audit](tests/visual/approved-png/README.md) records crop
geometry and pixel differences. The matching PNG crops are active expectations
at the unchanged 0.001 threshold. The original Running icon has an animated
capture phase, so the badge check uses the static Cancelled state from the same
approved index PNG. The table requires the owner override, while the dialog
and stress state are absent from the original PNGs.

The 20 region checks map index shell, table, badge and density, run tabs,
transcript and stress transcript, approval gate and dialog, and settings
controls in light and dark modes. They use a 1440 × 900 viewport, device scale
1 and `maxDiffPixelRatio: 0.001`. The pinned base image is
`mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199`.
`scripts/visual-browser.sh` uses the image's bundled Chromium
161.0.8219.4 for tests, reference refresh and evidence capture. It checks the
executable path and version before launching headful under Xvfb. No browser is
downloaded or extracted at runtime. The [two pinned fonts](tests/visual/fonts/README.md)
and `tests/visual/fonts.conf` isolate rendering from host and user font paths;
the gate checks the actual Chromium platform fonts used for sidebar and table
text.
Failed checks leave actual, expected and diff PNGs under `test-results/`; CI
uploads that directory. A deliberate tab-background change failed with a 0.69
differing-pixel ratio before it was reverted, with its three images retained in
`tests/visual/evidence/drift/`.

Run the visual gate from the repository root in the pinned image:

```sh
docker run --rm --init --ipc=host --network none --user "$(id -u):$(id -g)" --tmpfs /work/ui/.visual-browser:rw,exec,mode=1777 -v "$PWD:/work" -w /work/ui mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199 npm run test:visual
```

To refresh the six HTML-derived references only (index table, reject dialog
and stress transcript in both themes), run this command from the repository
root after reviewing approved mockup changes. The fourteen direct PNG crops
are immutable under this command; retain them from the approved screenshots.

```sh
docker run --rm --init --ipc=host --network none --user "$(id -u):$(id -g)" --tmpfs /work/ui/.visual-browser:rw,exec,mode=1777 -v "$PWD:/work" -w /work/ui mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199 npm run test:visual:update
```

The [paired review screenshots](tests/visual/evidence/README.md) show each
gallery region beside the independent reference in both themes, plus the
200-character title stress capture. Run `npm run capture:visual` inside the
same pinned image with `--network none` to refresh actual review images only.

Node 24.21.0 and npm 11.19.0 are build-time tools. P5-10 still needs to wire
the same build into the GoReleaser release flow.

## Theme

Mode (`light`/`dark`) follows the OS preference by default; a valid
`localStorage['onrise-ui-mode']` overrides it. Density
(`comfortable`/`compact`) is independent, via
`localStorage['onrise-ui-density']`. Both are applied to
`<html data-mode>`/`<html data-density>` before first paint by
`src/theme/bootstrap.entry.ts` — see `src/theme/applyTheme.ts`.

## Out of scope

Serving or embedding this bundle from Go, `onrise up`/`onrise ui`, and
wiring the build into GoReleaser (P5-10) are not part of this yet.
