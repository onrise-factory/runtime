'use strict';

const SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const CLA_VERSION = '1.0';
const ALLOWLIST = new Set(['tkhieu', 'dependabot[bot]', 'renovate[bot]', 'github-actions[bot]']);
const COMMENT_MARKER = '<!-- cla-bot:status -->';
const BOT_LOGIN = 'github-actions[bot]';
const LOCK_MESSAGE_PREFIX = 'cla-lock:';

const CHECKBOX_RE = new RegExp(
  `^[ \\t]*-[ \\t]*\\[[xX]\\][ \\t]*${SENTENCE.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}[ \\t]*$`,
  'im'
);

function isAllowlisted(login) {
  return typeof login === 'string' && ALLOWLIST.has(login);
}

function hasCheckedBox(body) {
  return typeof body === 'string' && CHECKBOX_RE.test(body);
}

function isSentenceComment(body) {
  return typeof body === 'string' && body.trim().toLowerCase() === SENTENCE.toLowerCase();
}

function findSignature(records, userId) {
  if (!Array.isArray(records)) return undefined;
  return records.find((r) => r && Number(r.id) === Number(userId));
}

function isAuthorOk(user, records) {
  return isAllowlisted(user.login) || Boolean(findSignature(records, user.id));
}

function isRealSha(sha) {
  return typeof sha === 'string' && sha.length > 0 && !/^0+$/.test(sha);
}

// Only two event shapes count as a checkbox signature by the PR's own author:
//   - action "opened": the author opened the PR with the box already checked.
//   - action "edited": the author made a real unchecked -> checked transition
//     (changes.body.from did not have the box checked; the new body does).
// Any other action (synchronize, reopened, an edit that didn't touch the body)
// returns false, even if the box happens to be checked right now — otherwise a
// maintainer could tick the box (rejected, since they are not the author) and
// have it silently accepted on the author's next unrelated push or edit.
function evaluateCheckboxSignature({ action, prAuthorId, senderId, prBody, previousBody }) {
  if (prAuthorId === undefined || senderId === undefined) return false;
  if (Number(senderId) !== Number(prAuthorId)) return false;
  if (action === 'opened') return hasCheckedBox(prBody);
  if (action === 'edited') {
    return typeof previousBody === 'string' && !hasCheckedBox(previousBody) && hasCheckedBox(prBody);
  }
  return false;
}

// Comment signing trusts ONLY the authenticated issue_comment "created" event
// payload: the commenter's numeric id must equal the PR's own (live-fetched)
// author id, and the comment body must be an exact (trimmed, case-insensitive)
// match for the signing sentence. There is no scan of other comments on the
// PR — with no concurrency group every event runs its own job, and
// acquireLock/releaseLock serialize all of them against the signatures store,
// so a dropped or superseded run no longer needs a recovery scan to catch up.
// A historical scan was also the forgery surface closed here: a maintainer
// with comment-edit rights could otherwise rewrite an old comment by the
// author into the signing sentence after the fact.
function evaluateCommentSignature({ commentUserId, commentBody, authorId }) {
  if (authorId === undefined || commentUserId === undefined) return false;
  if (Number(commentUserId) !== Number(authorId)) return false;
  return isSentenceComment(commentBody);
}

function buildSignatureRecord({ login, id, method, repo, pullRequest, signedAt, evidence }) {
  return {
    login,
    id,
    method,
    cla_version: CLA_VERSION,
    repo,
    pull_request: pullRequest,
    signed_at: signedAt,
    evidence,
  };
}

function buildCommentBody({ signed, claUrl, blockingPRs = [] }) {
  if (signed && blockingPRs.length > 0) {
    const plural = blockingPRs.length > 1;
    const prList = blockingPRs.map((n) => `#${n}`).join(', ');
    return [
      `Thanks — you've signed the CLA. The \`cla\` check on this commit is still red because ` +
        `${plural ? 'other open pull requests share' : 'another open pull request shares'} ` +
        `this exact commit (${prList}), and ${plural ? 'their authors have' : 'its author has'} not signed yet.`,
      '',
      `That's on ${plural ? 'those pull requests\u2019' : 'that pull request\u2019s'} own author to sign — nothing more is needed here.`,
      '',
      COMMENT_MARKER,
    ].join('\n');
  }
  if (signed) {
    return [
      'Thanks — the CLA is signed for this pull request. ✅',
      '',
      COMMENT_MARKER,
    ].join('\n');
  }
  return [
    'You need to sign the [ONRISE Factory CLA](' + claUrl + ') before this pull request can merge.',
    '',
    'Sign it either way:',
    '1. **Checkbox**: tick `- [ ] I have read the CLA Document and I hereby sign the CLA` in this pull request\'s description (you must be the one who ticks it).',
    '2. **Comment**: post the exact sentence `I have read the CLA Document and I hereby sign the CLA` as a comment on this pull request.',
    '',
    'If the check missed your signature, post the sentence again or comment `recheck` to force a fresh check without re-signing.',
    '',
    COMMENT_MARKER,
  ].join('\n');
}

// Only trust the marker on a comment the workflow's own bot identity posted —
// never update or key off a marker-shaped comment from another account.
function findMarkerComments(comments) {
  if (!Array.isArray(comments)) return [];
  return comments
    .filter(
      (c) =>
        c &&
        c.user &&
        c.user.login === BOT_LOGIN &&
        typeof c.body === 'string' &&
        c.body.includes(COMMENT_MARKER)
    )
    .sort((a, b) => Number(a.id) - Number(b.id));
}

function findMarkerComment(comments) {
  return findMarkerComments(comments)[0];
}

async function loadSignatures(sigApi) {
  try {
    const { records } = await sigApi.getFile();
    return records;
  } catch (err) {
    if (err && err.status === 404) return [];
    const wrapped = new Error(`unable to read signatures: ${err && err.message}`);
    wrapped.cause = err;
    throw wrapped;
  }
}

async function appendSignature(sigApi, record, { maxRetries = 3 } = {}) {
  let attempt = 0;
  for (;;) {
    attempt += 1;
    let sha;
    let records;
    try {
      const existing = await sigApi.getFile();
      sha = existing.sha;
      records = existing.records;
    } catch (err) {
      if (err && err.status === 404) {
        sha = undefined;
        records = [];
      } else {
        throw err;
      }
    }
    // Re-checked on every attempt, including each 409 retry: another writer
    // (a concurrent run, or the same author's id landing via a different
    // signing path) may have already appended this id since we last read.
    // Stop without writing rather than appending a duplicate.
    if (findSignature(records, record.id)) {
      return { alreadySigned: true, records };
    }
    const next = [...records, record];
    try {
      return await sigApi.putFile({ records: next, sha });
    } catch (err) {
      const conflict = err && (err.status === 409 || err.status === 422);
      if (!conflict || attempt >= maxRetries) throw err;
    }
  }
}

// Computes the CLA decision for one commit SHA from an already-fetched,
// already-fresh snapshot: the full open-PR list and the signatures records.
// Pure and synchronous — no I/O, no per-call re-reads — because the caller
// (cla-run.js, inside the cla-lock mutex) takes exactly one fresh read of
// each before fanning this out across every target SHA in a single run.
// With the lock serializing every run that writes a signature or decides a
// status, that one read is always complete relative to every other run
// touching this SHA, so there is no reconcile loop here and no window for a
// stale decision to be the last write (reviewer item 6).
//
// Returns undefined when no open PR has this SHA as its own head — the
// caller must publish nothing in that case, not a decision for an empty set.
function decideForSha(sha, openPRs, records) {
  const shaPRs = openPRs.filter((p) => p.head && p.head.sha === sha);
  if (shaPRs.length === 0) return undefined;
  const unsatisfied = shaPRs.filter((p) => !isAuthorOk(p.user, records));
  const shaSigned = unsatisfied.length === 0;
  return {
    sha,
    shaSigned,
    state: shaSigned ? 'success' : 'failure',
    description: shaSigned ? 'CLA signed' : 'CLA not signed — see comment for how to sign',
    unsatisfiedNumbers: unsatisfied.map((p) => p.number).sort((a, b) => a - b),
    prs: shaPRs,
  };
}

// Every open PR's live head SHA for a given signer id — used so that a NEW
// signature republishes every one of the signer's own open PRs, not just the
// one that triggered this run (reviewer item 7: a delayed/out-of-order event
// for one PR must not leave a sibling PR's current head stuck red).
function signerSiblingShas(openPRs, signerId) {
  const shas = new Set();
  for (const p of openPRs) {
    if (p.user && Number(p.user.id) === Number(signerId) && p.head && p.head.sha) {
      shas.add(p.head.sha);
    }
  }
  return shas;
}

// The full set of commit SHAs this run must (re)decide and publish:
//   - the triggering PR's own live head SHA, always;
//   - on a synchronize event, the SHA the PR just moved off (github.event
//     .before), so a sibling PR still sitting on it gets unstuck;
//   - if this run just recorded a NEW signature, every one of that signer's
//     own open PRs' live head SHAs (signerSiblingShas) — covering the case
//     where the signing event fired for one PR but the signer has others.
// All three sources are live data (the current open-PR list), never an event
// snapshot, so a delayed/out-of-order event can never cause a publish to a
// SHA that PR has already moved off.
function buildTargetShas({ headSha, beforeSha, signerId, openPRs }) {
  const shas = new Set([headSha]);
  if (isRealSha(beforeSha) && beforeSha !== headSha) shas.add(beforeSha);
  if (signerId !== undefined) {
    for (const sha of signerSiblingShas(openPRs, signerId)) shas.add(sha);
  }
  return [...shas];
}

// Guarantees the triggering PR itself is present in the open-PR listing used
// for decisions, even if the pulls.list API has not caught up yet (e.g. just
// after "opened"). `pr` here must already be the live-fetched PR, never an
// event snapshot — otherwise this would reinsert a stale head SHA for a PR
// whose head has since moved (the exact bug in reviewer item 7's forcePR).
function ensureInOpenPRs(openPRs, pr) {
  if (openPRs.some((p) => p.number === pr.number)) return openPRs;
  return [...openPRs, pr];
}

// --- cla-lock: a git ref (refs/heads/cla-lock) in the signatures repo used
// as a mutex. `lockApi` is injected I/O (createLock/readLock/deleteLock/
// sleep); this module only orchestrates the acquire/steal/retry decisions,
// so it is testable without any network.

function buildLockMessage({ acquiredAt, runId }) {
  return `${LOCK_MESSAGE_PREFIX} acquired-at=${acquiredAt} run-id=${runId}`;
}

function parseLockMessage(message) {
  if (typeof message !== 'string') return undefined;
  const m = message.match(/^cla-lock:\s*acquired-at=(\S+)\s+run-id=(\S+)/);
  if (!m) return undefined;
  return { acquiredAt: m[1], runId: m[2] };
}

function isLockStale(acquiredAt, now, staleMs = 120000) {
  const t = Date.parse(acquiredAt);
  if (Number.isNaN(t)) return true; // unparseable timestamp: never block forever on it
  return now - t > staleMs;
}

// Acquires the cla-lock ref, retrying with backoff while another run holds
// it, stealing it immediately (no backoff) once it is older than `staleMs`,
// and giving up once `maxWaitMs` has elapsed since this call started. The
// caller must always release the lock (cla.releaseLock) in a finally block,
// including when the locked work throws.
async function acquireLock(lockApi, { runId, staleMs = 120000, maxWaitMs = 90000, retryDelayMs = 3000 } = {}) {
  const deadline = Date.now() + maxWaitMs;
  for (;;) {
    const acquiredAt = new Date().toISOString();
    try {
      const sha = await lockApi.createLock(buildLockMessage({ acquiredAt, runId }));
      return { sha, acquiredAt, runId };
    } catch (err) {
      if (!(err && err.status === 422)) throw err; // anything but "ref exists" is a hard failure
    }

    const existing = await lockApi.readLock();
    if (existing && !isLockStale(existing.acquiredAt, Date.now(), staleMs)) {
      if (Date.now() >= deadline) {
        const timeoutErr = new Error('CLA lock busy: timed out waiting to acquire the signatures lock');
        timeoutErr.code = 'CLA_LOCK_TIMEOUT';
        throw timeoutErr;
      }
      await lockApi.sleep(retryDelayMs);
      continue;
    }
    if (existing) {
      try {
        await lockApi.deleteLock();
      } catch (delErr) {
        // Another run may have already stolen/released it in this same gap.
        if (!(delErr && delErr.status === 404)) throw delErr;
      }
    }
    // Either the lock was stale and we just deleted it, or it had already
    // vanished between our 422 and this read (a race with another run's own
    // release/steal) — retry createLock immediately either way, no sleep.
  }
}

function releaseLock(lockApi) {
  return lockApi.deleteLock().catch((err) => {
    if (err && err.status === 404) return; // already gone: the goal is already met
    throw err;
  });
}

module.exports = {
  SENTENCE,
  CLA_VERSION,
  ALLOWLIST,
  COMMENT_MARKER,
  BOT_LOGIN,
  isAllowlisted,
  hasCheckedBox,
  isSentenceComment,
  findSignature,
  isAuthorOk,
  isRealSha,
  evaluateCheckboxSignature,
  evaluateCommentSignature,
  buildSignatureRecord,
  buildCommentBody,
  findMarkerComment,
  findMarkerComments,
  loadSignatures,
  appendSignature,
  decideForSha,
  signerSiblingShas,
  buildTargetShas,
  ensureInOpenPRs,
  buildLockMessage,
  parseLockMessage,
  isLockStale,
  acquireLock,
  releaseLock,
};
