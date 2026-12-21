import { RunTabs } from '../../components/run-tabs'
import { TranscriptTail } from '../../components/transcript-tail'

const normalLines = [
  '15:40:00Z[implement] attempt 2 — applying patch to internal/executor/sandbox_linux.go',
  '15:41:01Z[implement] go build ./... — ok (3.2s)',
  '15:42:02Z[checks] running lint — ok (4.1s)',
  '15:43:03Z[checks] running go test ./... (attempt 1/3)',
  '15:44:04Z    --- FAIL: TestSandboxLevel1_BlocksOutboundDNS (0.41s)',
  '15:45:05Z        sandbox_test.go:118: dial udp 1.1.1.1:53: expected blocked, got allowed',
  '15:40:06Z[checks] attempt 1 failed, exit 1 — retrying after backoffSeconds=5',
  '15:41:07Z[checks] running go test ./... (attempt 2/3)',
  '15:42:08Z        sandbox_test.go:118: dial udp 1.1.1.1:53: expected blocked, got allowed',
  '15:43:00Z[checks] attempt 2 failed, exit 1 — retrying after backoffSeconds=5',
  '15:44:01Z[checks] running go test ./... (attempt 3/3)',
  '15:45:02Z        sandbox_test.go:118: dial udp 1.1.1.1:53: expected blocked, got allowed',
  '15:40:03Z[checks] attempt 3 failed, exit 1 — retries exhausted, onFailure: block',
  "15:41:04Z[pipeline] run moved to blocked: check gate 'unit tests' out of retries",
]
const stressLines = Array.from({ length: 500 }, (_, index) => `${String(index).padStart(3, '0')} ${'x'.repeat(1996)}`)

export function RunDetailPage() {
  return <div className="component-gallery">
    <h2>RunTabs</h2>
    <RunTabs tabs={[{ id: 'transcript', label: 'Transcript', icon: 'terminal', content: <TranscriptTail lines={normalLines} /> }, { id: 'checks', label: 'Checks', icon: 'list-checks', content: 'Checks' }, { id: 'evidence', label: 'Evidence', icon: 'shield-check', content: 'Evidence' }, { id: 'files', label: 'Files changed', icon: 'file-diff', content: 'Files changed' }]} />
    <h2>TranscriptTail — stress</h2><TranscriptTail lines={stressLines} />
  </div>
}
