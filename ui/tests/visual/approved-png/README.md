# Approved screenshot provenance

The eight PNGs here are byte-for-byte copies of
`plans/261219-1304-runtime-ui-mockup/mockup/screenshots/`, approved on
19 December 2026. Each is 1440 × 900 and none comes from the gallery.

The visual harness uses a digest-pinned Playwright image, SHA-pinned headful
Chrome 159.0.8154.112 under Xvfb, and committed Noto/Liberation fonts with a fontconfig snapshot.
It renders at 1440 × 900, device scale 1. In this environment, the following
full control crops match the gallery in both light and dark modes. These
fourteen PNG crops are active visual references.

| Region | Original page PNG | Crop x,y,w,h | Reference-to-PNG AE |
|---|---|---:|---:|
| Visible sidebar | `index-{mode}.png` | 0,0,216,900 | 0 |
| Cancelled badge | `index-{mode}.png` | 933,578,84,23 | 0 |
| Density control | `index-{mode}.png` | 1249,113,156,29 | 0 |
| Run tabs | `run-{mode}.png` | 552,197,350,33 | 0 |
| Run transcript | `run-{mode}.png` | 566,283,840,441 | 0 |
| Approval gate | `approval-{mode}.png` | 236,197,1184,306 | 0 |
| Settings controls | `settings-{mode}.png` | 236,696,640,138 | 0 |

The sidebar extends below the original 900px viewport; its active crop covers
the full visible portion. The remaining six references use the approved HTML:

| Region | Reason the original PNG is not an active reference |
|---|---|
| Index table | The owner-approved 40px header and neutral `succeeded` badge differ from the original PNG; the bottom of the table is outside its viewport. The HTML receives only those owner overrides. |
| Reject dialog | No open dialog appears in the original PNG. The approved HTML opens the same dialog with `showModal()`. |
| Stress transcript | The original PNG has no 500 × 2,000 state. `stress-run.html` fixes that state in the approved HTML. |

The 0.001 visual limit is unchanged. The original Running badge icon was
captured during animation; the static Cancelled badge provides a complete
matching state from the approved PNG. Headless Chrome omitted the transcript
scrollbar and differed by 1,332 pixels; headful Chrome under Xvfb reproduces
its full original crop. `npm run test:visual:update` refreshes only HTML-derived
references. The fourteen approved PNG crops are immutable unless the owner
changes the source PNGs.

For a source-only provenance audit, run from the repository root in the pinned
image. Set `ONRISE_VISUAL_INCLUDE_APPROVED_PNG=1` and
`ONRISE_VISUAL_REFERENCE_DIR` to a directory inside this repository when using
`scripts/refresh-visual.mjs`; this renders the approved HTML without touching
active PNG crops. A 350 × 33 crop at 552,197 from `run-light.png`, for example,
has zero differing pixels against the resulting run-tabs render.
