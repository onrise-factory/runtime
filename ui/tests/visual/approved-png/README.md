# Approved screenshot provenance

The eight PNGs here are byte-for-byte copies of
`plans/261219-1304-runtime-ui-mockup/mockup/screenshots/`, approved on
19 December 2026. Each is 1440 × 900 and none comes from the gallery.

The visual harness uses a digest-pinned Playwright image, SHA-pinned Chrome
159.0.8154.112 and committed Noto/Liberation fonts with a fontconfig snapshot.
It renders at 1440 × 900, device scale 1. In this environment, the following
full control crops match the approved HTML exactly in both light and dark
modes. These ten PNG crops are the active visual references.

| Region | Original page PNG | Crop x,y,w,h | Pixel difference to approved HTML |
|---|---|---:|---:|
| Visible sidebar | `index-{mode}.png` | 0,0,216,900 | 0 |
| Density control | `index-{mode}.png` | 1249,113,156,29 | 0 |
| Run tabs | `run-{mode}.png` | 552,197,350,33 | 0 |
| Approval gate | `approval-{mode}.png` | 236,197,1184,306 | 0 |
| Settings controls | `settings-{mode}.png` | 236,696,640,138 | 0 |

The sidebar extends below the original 900px viewport; its active crop covers
the full visible portion. The remaining ten references use the approved HTML:

| Region | Reason the original PNG is not an active reference |
|---|---|
| Index table | The owner-approved 40px header and neutral `succeeded` badge differ from the original PNG; the bottom of the table is outside its viewport. The HTML receives only those owner overrides. |
| Running badge | Its animated icon differs by 32 pixels in the original capture (0.018 of the 77 × 23 crop). The approved HTML supplies a stable animation-disabled render. |
| Run transcript | The original full crop differs by 1,332 pixels (0.0036 of 840 × 441) under the reproduced browser and fonts. The approved HTML supplies the reference. |
| Reject dialog | No open dialog appears in the original PNG. The approved HTML opens the same dialog with `showModal()`. |
| Stress transcript | The original PNG has no 500 × 2,000 state. `stress-run.html` fixes that state in the approved HTML. |

The 0.001 visual limit is unchanged. The badge and transcript are the two
present-state limits to direct PNG coverage; neither is claimed pixel-equivalent.
`npm run test:visual:update` refreshes only HTML-derived references. The ten
approved PNG crops are immutable unless the owner changes the source PNGs.

For a source-only provenance audit, run from the repository root in the pinned
image. Set `ONRISE_VISUAL_INCLUDE_APPROVED_PNG=1` and
`ONRISE_VISUAL_REFERENCE_DIR` to a directory inside this repository when using
`scripts/refresh-visual.mjs`; this renders the approved HTML without touching
active PNG crops. A 350 × 33 crop at 552,197 from `run-light.png`, for example,
has zero differing pixels against the resulting run-tabs render.
