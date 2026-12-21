# Gallery and approved mockup pairs

Captured at 1440 × 900, device scale 1, with bundled Chromium 161.0.8219.4 in the digest-pinned Playwright image, headful under Xvfb and using two isolated committed fonts. The reference column uses matching approved PNG crops for the sidebar, Cancelled badge, density, tabs, transcript, gate and settings; table, dialog and stress regions come from approved mockup HTML with the documented owner overrides or fixed missing-state fixtures. Actual gallery screenshots are review evidence; tests never use them as expectations.

| Gallery page | Theme | Actual gallery region | Approved mockup region |
|---|---|---|---|
| Components — index-sidebar | light | ![actual index-sidebar light](actual/index-sidebar-light.png) | ![reference index-sidebar light](../reference/index-sidebar-light.png) |
| Components — index-sidebar | dark | ![actual index-sidebar dark](actual/index-sidebar-dark.png) | ![reference index-sidebar dark](../reference/index-sidebar-dark.png) |
| Components — index-table | light | ![actual index-table light](actual/index-table-light.png) | ![reference index-table light](../reference/index-table-light.png) |
| Components — index-table | dark | ![actual index-table dark](actual/index-table-dark.png) | ![reference index-table dark](../reference/index-table-dark.png) |
| Components — index-badge | light | ![actual index-badge light](actual/index-badge-light.png) | ![reference index-badge light](../reference/index-badge-light.png) |
| Components — index-badge | dark | ![actual index-badge dark](actual/index-badge-dark.png) | ![reference index-badge dark](../reference/index-badge-dark.png) |
| Components — index-density | light | ![actual index-density light](actual/index-density-light.png) | ![reference index-density light](../reference/index-density-light.png) |
| Components — index-density | dark | ![actual index-density dark](actual/index-density-dark.png) | ![reference index-density dark](../reference/index-density-dark.png) |
| Run detail — run-tabs | light | ![actual run-tabs light](actual/run-tabs-light.png) | ![reference run-tabs light](../reference/run-tabs-light.png) |
| Run detail — run-tabs | dark | ![actual run-tabs dark](actual/run-tabs-dark.png) | ![reference run-tabs dark](../reference/run-tabs-dark.png) |
| Run detail — run-transcript | light | ![actual run-transcript light](actual/run-transcript-light.png) | ![reference run-transcript light](../reference/run-transcript-light.png) |
| Run detail — run-transcript | dark | ![actual run-transcript dark](actual/run-transcript-dark.png) | ![reference run-transcript dark](../reference/run-transcript-dark.png) |
| Run detail — run-stress | light | ![actual run-stress light](actual/run-stress-light.png) | ![reference run-stress light](../reference/run-stress-light.png) |
| Run detail — run-stress | dark | ![actual run-stress dark](actual/run-stress-dark.png) | ![reference run-stress dark](../reference/run-stress-dark.png) |
| Approval — approval-gate | light | ![actual approval-gate light](actual/approval-gate-light.png) | ![reference approval-gate light](../reference/approval-gate-light.png) |
| Approval — approval-gate | dark | ![actual approval-gate dark](actual/approval-gate-dark.png) | ![reference approval-gate dark](../reference/approval-gate-dark.png) |
| Approval — approval-dialog | light | ![actual approval-dialog light](actual/approval-dialog-light.png) | ![reference approval-dialog light](../reference/approval-dialog-light.png) |
| Approval — approval-dialog | dark | ![actual approval-dialog dark](actual/approval-dialog-dark.png) | ![reference approval-dialog dark](../reference/approval-dialog-dark.png) |
| Tokens & theme — settings-controls | light | ![actual settings-controls light](actual/settings-controls-light.png) | ![reference settings-controls light](../reference/settings-controls-light.png) |
| Tokens & theme — settings-controls | dark | ![actual settings-controls dark](actual/settings-controls-dark.png) | ![reference settings-controls dark](../reference/settings-controls-dark.png) |

The long-title row has separate [light](actual/long-title-light.png) and [dark](actual/long-title-dark.png) gallery captures. Browser layout tests assert its height against a normal row in both densities and themes. The 500 × 2,000 transcript also has paired region captures above.

## Deliberate drift check

Changing the run tab background from `oklch(97% 0 0)` to `oklch(70% 0 0)` changed 7,962 pixels (0.69 of the region), above the unchanged 0.001 threshold. The failed test produced [actual](drift/run-tabs-light-actual.png), [expected](drift/run-tabs-light-expected.png) and [diff](drift/run-tabs-light-diff.png). The change was then reverted and the visual suite rerun.

Before switching the pinned browser to headful Xvfb, the direct approved transcript PNG failed in headless mode because its native scrollbar was absent: [headless actual](red-transcript/run-transcript-light-actual.png), [approved expected](../reference/run-transcript-light.png), [diff](red-transcript/run-transcript-light-diff.png). Headful Chrome reproduced the full light and dark PNG crops at the unchanged threshold.
