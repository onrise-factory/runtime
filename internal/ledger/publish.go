package ledger

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/onrise-factory/runtime/internal/github"
)

// evidenceTrailerKey is the commit trailer key HeadTrailerCommit and
// CommitFile use to mark the evidence commit Publish makes, and the
// idempotency marker Publish checks for before making it again.
const evidenceTrailerKey = "Onrise-Evidence"

// publishStepName is the fixed "step" PostComment's own marker uses for
// every Publish call, scoping its idempotency to one run and one
// attempt (the evidence sequence number) rather than to a step name
// that would vary per caller.
const publishStepName = "publish-evidence"

// PublishInput is everything Publish needs to commit, push and comment
// one run's already-signed evidence record.
type PublishInput struct {
	RunID        string
	Seq          int
	Envelope     Envelope
	WorktreeDir  string
	Branch       string // "onrise/<run>", passed through to github.Client.Push unchanged
	ChangeCommit string // 40-hex; the commit this call's evidence sits on top of
	Owner, Repo  string
	PRNumber     int
	Summary      PublishSummary
	// VerifyCommand is the exact "onrise verify ..." line included in
	// the posted comment.
	VerifyCommand string
}

// PublishSummary is the cost and outcome summary Publish renders into
// its posted comment.
type PublishSummary struct {
	Gates                              []GateOutcome // name + outcome, in run order
	InputTokens, OutputTokens, Retries int64
	USDEstimate                        *float64
	KeyID                              string
}

// GateOutcome is one check or gate's name and its outcome, as rendered
// in the published comment's summary table.
type GateOutcome struct {
	Name, Outcome string
}

// PublishResult reports which of Publish's four effects actually ran on
// this call, as opposed to being found already done.
type PublishResult struct {
	LocalFileWritten bool // false when Writer.Write returned ErrExists
	CommitSHA        string
	CommitCreated    bool // false when HeadTrailerCommit already found the trailer
	CommentPosted    bool // false when PostComment found the existing marked comment
}

// Publish commits in.Envelope to evidence/<run>/<seq>.dsse.json on top
// of in.ChangeCommit, pushes that commit, and posts one marked summary
// comment on the pull request — each of the four effects (local file,
// evidence commit, push, comment) independently idempotent (spec
// Assumption 2, owner decision 3A), so calling Publish again for the
// same run/seq after a crash anywhere in this sequence converges on
// exactly one of each rather than repeating any of them.
func Publish(ctx context.Context, w *Writer, gh *github.Client, in PublishInput) (PublishResult, error) {
	var result PublishResult

	if err := checkSubjectMatchesChangeCommit(in.Envelope, in.ChangeCommit); err != nil {
		return result, err
	}

	envelopeData, err := json.Marshal(in.Envelope)
	if err != nil {
		return result, fmt.Errorf("ledger: publish: marshal envelope: %w", err)
	}

	written, err := writeLocalEvidence(w, in.RunID, in.Seq, in.Envelope, envelopeData)
	if err != nil {
		return result, err
	}
	result.LocalFileWritten = written

	relPath := fmt.Sprintf("evidence/%s/%d.dsse.json", in.RunID, in.Seq)
	trailerValue := fmt.Sprintf("%s/%d", in.RunID, in.Seq)

	commitSHA, created, err := commitEvidence(in.WorktreeDir, relPath, envelopeData, trailerValue, in.ChangeCommit, in.Seq)
	if err != nil {
		return result, err
	}
	result.CommitSHA = commitSHA
	result.CommitCreated = created

	if err := pushEvidence(ctx, gh, in.WorktreeDir, in.Branch, in.ChangeCommit, commitSHA); err != nil {
		return result, err
	}

	body := buildPublishComment(in)
	_, created, err = gh.PostComment(ctx, in.Owner, in.Repo, in.PRNumber, in.RunID, publishStepName, strconv.Itoa(in.Seq), body)
	if err != nil {
		return result, fmt.Errorf("ledger: publish: post comment: %w", err)
	}
	result.CommentPosted = created

	return result, nil
}

// checkSubjectMatchesChangeCommit decodes env's payload and requires
// its subject[0].digest.gitCommit to name changeCommit (case-insensitive,
// matching Build's own lowercasing and Verify's own commit check): a
// caller must never be able to publish an envelope as evidence for a
// change commit it does not actually name. It runs before any of
// Publish's four effects, so a mismatch leaves no file, no commit, no
// push and no comment.
func checkSubjectMatchesChangeCommit(env Envelope, changeCommit string) error {
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return fmt.Errorf("ledger: publish: decode envelope payload: %w", err)
	}
	var stmt Statement
	if err := json.Unmarshal(payload, &stmt); err != nil {
		return fmt.Errorf("ledger: publish: unmarshal statement: %w", err)
	}
	if len(stmt.Subject) == 0 || !strings.EqualFold(stmt.Subject[0].Digest.GitCommit, changeCommit) {
		got := ""
		if len(stmt.Subject) > 0 {
			got = stmt.Subject[0].Digest.GitCommit
		}
		return fmt.Errorf("ledger: publish: envelope subject gitCommit %q does not match the change commit %q", got, changeCommit)
	}
	return nil
}

// writeLocalEvidence writes env to the local evidence store, treating
// ErrExists as "already done" only once the existing file's bytes are
// confirmed to equal envelopeData — a different-bytes existing file is
// never silently accepted (design.md "Data flow" 2a).
func writeLocalEvidence(w *Writer, runID string, seq int, env Envelope, envelopeData []byte) (written bool, err error) {
	_, err = w.Write(runID, seq, env)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrExists):
		existing, rerr := w.readExisting(runID, seq)
		if rerr != nil {
			return false, fmt.Errorf("ledger: publish: read existing evidence file for %s/%d: %w", runID, seq, rerr)
		}
		if !bytes.Equal(existing, envelopeData) {
			return false, fmt.Errorf("ledger: publish: existing local evidence file for %s/%d has different bytes than this call's envelope", runID, seq)
		}
		return false, nil
	default:
		return false, fmt.Errorf("ledger: publish: write local evidence file: %w", err)
	}
}

// commitEvidence makes (or reuses) the evidence commit on top of
// changeCommit. If HEAD already carries the Onrise-Evidence trailer for
// trailerValue, that commit is reused only after its parent and
// evidence-file blob are confirmed to match; otherwise HEAD must be
// exactly changeCommit (never an unknown commit on top) before a new
// commit is made.
func commitEvidence(worktreeDir, relPath string, envelopeData []byte, trailerValue, changeCommit string, seq int) (sha string, created bool, err error) {
	existingSHA, found, err := github.HeadTrailerCommit(worktreeDir, evidenceTrailerKey, trailerValue)
	if err != nil {
		return "", false, fmt.Errorf("ledger: publish: check existing evidence commit: %w", err)
	}
	if found {
		ok, err := existingEvidenceCommitMatches(worktreeDir, existingSHA, relPath, envelopeData, changeCommit)
		if err != nil {
			return "", false, fmt.Errorf("ledger: publish: verify existing evidence commit %s: %w", existingSHA, err)
		}
		if !ok {
			return "", false, fmt.Errorf("ledger: publish: existing evidence commit %s for %s does not match the expected parent or file bytes", existingSHA, trailerValue)
		}
		return existingSHA, false, nil
	}

	head, err := gitRevParse(worktreeDir, "HEAD")
	if err != nil {
		return "", false, fmt.Errorf("ledger: publish: read worktree HEAD: %w", err)
	}
	if head != changeCommit {
		return "", false, fmt.Errorf("ledger: publish: worktree HEAD %s is neither the expected change commit %s nor an existing evidence commit, refusing to commit on top of it", head, changeCommit)
	}

	subject := fmt.Sprintf("chore(evidence): publish %s seq %d", trailerValue[:strings.LastIndex(trailerValue, "/")], seq)
	newSHA, err := github.CommitFile(worktreeDir, relPath, envelopeData, subject, evidenceTrailerKey, trailerValue)
	if err != nil {
		return "", false, fmt.Errorf("ledger: publish: commit evidence file: %w", err)
	}
	return newSHA, true, nil
}

// existingEvidenceCommitMatches reports whether sha's parent is
// changeCommit and the blob it holds at relPath equals envelopeData
// exactly.
func existingEvidenceCommitMatches(worktreeDir, sha, relPath string, envelopeData []byte, changeCommit string) (bool, error) {
	parent, err := gitRevParse(worktreeDir, sha+"^")
	if err != nil {
		return false, fmt.Errorf("read parent of %s: %w", sha, err)
	}
	if parent != changeCommit {
		return false, nil
	}

	blob, err := gitShowBlob(worktreeDir, sha, relPath)
	if err != nil {
		return false, fmt.Errorf("read %s at %s: %w", relPath, sha, err)
	}
	return bytes.Equal(blob, envelopeData), nil
}

// pushEvidence reads the branch's current remote tip and decides
// whether to push: a tip already equal to the evidence commit means the
// push already happened (skip); a tip equal to changeCommit means the
// push has not happened yet (push, with the lease pinned to
// changeCommit, never to a fresh remote read); any other tip means
// something else moved the branch, and Publish must not push or
// comment over it (design.md "Data flow" 2c, the Gate-2 lease fix).
func pushEvidence(ctx context.Context, gh *github.Client, worktreeDir, branch, changeCommit, evidenceSHA string) error {
	remoteTip, err := github.RemoteBranchHead(ctx, worktreeDir, branch)
	if err != nil {
		return fmt.Errorf("ledger: publish: read remote branch head: %w", err)
	}

	switch remoteTip {
	case evidenceSHA:
		return nil
	case changeCommit:
		if err := gh.Push(ctx, worktreeDir, branch, changeCommit); err != nil {
			return fmt.Errorf("ledger: publish: push evidence commit: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("ledger: publish: remote tip %q for %s is neither the evidence commit %q nor the change commit %q, refusing to push", remoteTip, branch, evidenceSHA, changeCommit)
	}
}

// buildPublishComment renders in's gate outcomes, cost and key ID as a
// summary table, followed by the exact verify command, for the comment
// PostComment posts (AC2).
func buildPublishComment(in PublishInput) string {
	var b strings.Builder
	b.WriteString("## Evidence published\n\n")
	b.WriteString("| Gate | Outcome |\n")
	b.WriteString("|---|---|\n")
	for _, g := range in.Summary.Gates {
		fmt.Fprintf(&b, "| %s | %s |\n", g.Name, g.Outcome)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- Input tokens: %d\n", in.Summary.InputTokens)
	fmt.Fprintf(&b, "- Output tokens: %d\n", in.Summary.OutputTokens)
	fmt.Fprintf(&b, "- Retries: %d\n", in.Summary.Retries)
	if in.Summary.USDEstimate != nil {
		fmt.Fprintf(&b, "- Cost estimate: $%.4f\n", *in.Summary.USDEstimate)
	}
	fmt.Fprintf(&b, "- Key ID: `%s`\n\n", in.Summary.KeyID)
	fmt.Fprintf(&b, "Verify offline:\n\n```\n%s\n```\n", in.VerifyCommand)
	return b.String()
}

// gitRevParse runs "git rev-parse <rev>" in worktreeDir and returns its
// trimmed output.
func gitRevParse(worktreeDir, rev string) (string, error) {
	out, err := exec.Command("git", "-C", worktreeDir, "rev-parse", rev).Output() //nolint:gosec // worktreeDir/rev are caller-controlled values, never shell-interpreted
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitShowBlob runs "git show <sha>:<relPath>" in worktreeDir and
// returns its raw output bytes.
func gitShowBlob(worktreeDir, sha, relPath string) ([]byte, error) {
	out, err := exec.Command("git", "-C", worktreeDir, "show", sha+":"+relPath).Output() //nolint:gosec // worktreeDir/sha/relPath are caller-controlled values, never shell-interpreted
	if err != nil {
		return nil, err
	}
	return out, nil
}
