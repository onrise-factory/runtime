'use strict';

const SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const CLA_VERSION = '1.0';
const ALLOWLIST = new Set(['tkhieu', 'dependabot[bot]', 'renovate[bot]', 'github-actions[bot]']);
const COMMENT_MARKER = '<!-- cla-bot:status -->';
const BOT_LOGIN = 'github-actions[bot]';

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

// Comment signing is state-based, not event-based: this scans every comment
// on the PR (not just the one from the triggering event) for one posted by
// the author themselves. Matching by numeric id, not login, also protects
// against a login being reused/renamed between the comment and this check.
//
// Only trust a comment that has never been edited: require created_at ===
// updated_at. Without this, a maintainer with comment-edit rights could
// rewrite an unrelated old comment by the author into the signing sentence
// after the fact, forging a signature the author never made. A comment the
// author posts fresh always has created_at === updated_at at that moment, so
// direct signing from the issue_comment "created" event's own payload is
// unaffected by this rule.
function findSigningComment(comments, authorId) {
  if (!Array.isArray(comments)) return undefined;
  return comments.find(
    (c) =>
      c &&
      c.user &&
      Number(c.user.id) === Number(authorId) &&
      isSentenceComment(c.body) &&
      c.created_at === c.updated_at
  );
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
    'Already signed but this check is still red? Comment `recheck` to force a fresh check without re-signing.',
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

// Publish-then-reconcile: the single helper every status publication in
// cla-run.js goes through (item 1 of the 261219-9 review round). It decides,
// publishes, then immediately recomputes the decision — computeDecision must
// do a fresh signatures-store read and a fresh open-PR enumeration on every
// call, no caching — and republishes if the fresh recompute disagrees with
// what was just published. Bounded to maxIterations total publishes; past
// that it stops looping, but still leaves its latest decision published and
// reports the mismatch through onNonConvergence instead of retrying forever.
//
// computeDecision's return value only needs {state, description, sha,
// unsatisfiedNumbers} for the convergence check below; any other fields
// (e.g. the fresh records/PR list a caller's publish() needs to build a
// comment) are carried through untouched and ignored for comparison.
//
// Proof sketch (why the final published state is never a stale failure):
// signatures are append-only — appendSignature never removes a record — so
// the only wrong final state this could leave behind is a *failure*
// published after some signer's write already made the true state success.
// Split on when that write lands relative to this call's post-publish fresh
// re-read:
//   - before the re-read: the re-read observes the new record, this call's
//     own next iteration recomputes success and republishes it, overwriting
//     its own earlier failure.
//   - after the re-read: the signer's own run, by this same rule, computes
//     its decision from a store read that already includes its own
//     just-written record, and publishes success itself.
// Either way — by this run or by the signer's own run — a success state is
// always the last write; no interleaving leaves a stale failure as the final
// published state.
async function decideThenPublish(computeDecision, publish, { maxIterations = 3, onNonConvergence } = {}) {
  let decision = await computeDecision();
  await publish(decision);
  for (let i = 1; i < maxIterations; i += 1) {
    const next = await computeDecision();
    if (decisionsEqual(next, decision)) return decision;
    decision = next;
    await publish(decision);
  }
  const check = await computeDecision();
  if (!decisionsEqual(check, decision) && typeof onNonConvergence === 'function') {
    onNonConvergence(decision, check);
  }
  return decision;
}

function decisionsEqual(a, b) {
  const key = (d) =>
    JSON.stringify({
      state: d.state,
      description: d.description,
      sha: d.sha,
      unsatisfiedNumbers: d.unsatisfiedNumbers,
    });
  return key(a) === key(b);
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
  evaluateCheckboxSignature,
  findSigningComment,
  buildSignatureRecord,
  buildCommentBody,
  findMarkerComment,
  findMarkerComments,
  loadSignatures,
  appendSignature,
  decideThenPublish,
};
