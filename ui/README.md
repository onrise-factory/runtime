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
