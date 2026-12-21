import { Fragment } from 'react'

export interface TranscriptTailProps { lines: readonly string[] }

export function TranscriptTail({ lines }: TranscriptTailProps) {
  return <div className="transcript-tail" role="log" aria-label="Transcript">
    {lines.map((line, index) => {
      const timestamp = line.match(/^(\d{2}:\d{2}:\d{2}Z)(.*)$/)
      return <Fragment key={index}><span className="transcript-line" data-testid="transcript-line">
        <span data-testid={`transcript-line-${index}`}>{timestamp ? <><span className="ts">{timestamp[1]}</span>{timestamp[2]}</> : line}</span>
      </span>{index < lines.length - 1 ? '\n' : null}</Fragment>
    })}
  </div>
}
