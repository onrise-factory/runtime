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
npm run test:visual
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

`tests/visual/source/` contains the owner-approved
`plans/261219-1304-runtime-ui-mockup/mockup/` HTML, CSS, JS, icons and vendor
assets. The existing matching PNG regions are retained from that source.
`stress-run.html` fixes the missing 500 × 2,000 transcript state in a copy of
the approved run HTML. `css/owner-table-overrides.css` applies the approved
README's 40px table header and neutral `succeeded` badge to the index fixture;
the README wins where its rules differ from the original CSS. References are
rendered from those HTML fixtures, never from gallery screenshots.

The 20 region checks map index shell, table, badge and density, run tabs,
transcript and stress transcript, approval gate and dialog, and settings
controls in light and dark modes. They use a 1440 × 900 viewport, device scale
1 and `maxDiffPixelRatio: 0.001`. The pinned browser image is
`mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199`.
Failed checks leave actual, expected and diff PNGs under `test-results/`; CI
uploads that directory. A deliberate tab-background change failed at 0.70
differing pixels before it was reverted, with its three images retained in
`tests/visual/evidence/drift/`.

To refresh references, run this single command from the repository root after
reviewing any approved mockup changes:

```sh
docker run --rm --init --ipc=host --network host --user "$(id -u):$(id -g)" -v "$PWD:/work" -w /work/ui mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199 npm run test:visual:update
```

The [paired review screenshots](tests/visual/evidence/README.md) show each
gallery region beside the independent reference in both themes, plus the
200-character title stress capture. Run `node scripts/capture-visual-evidence.mjs`
inside the same pinned image to refresh actual review images only.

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
