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

function evaluateCommentSignature({ prAuthorLogin, commentAuthorLogin, commentBody }) {
  if (commentAuthorLogin !== prAuthorLogin) return false;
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

function buildCommentBody({ signed, claUrl }) {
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
    COMMENT_MARKER,
  ].join('\n');
}

// Only trust the marker on a comment the workflow's own bot identity posted —
// never update or key off a marker-shaped comment from another account.
function findMarkerComment(comments) {
  if (!Array.isArray(comments)) return undefined;
  return comments.find(
    (c) =>
      c &&
      c.user &&
      c.user.login === BOT_LOGIN &&
      typeof c.body === 'string' &&
      c.body.includes(COMMENT_MARKER)
  );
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
    const next = [...records, record];
    try {
      return await sigApi.putFile({ records: next, sha });
    } catch (err) {
      const conflict = err && (err.status === 409 || err.status === 422);
      if (!conflict || attempt >= maxRetries) throw err;
    }
  }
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
  evaluateCommentSignature,
  buildSignatureRecord,
  buildCommentBody,
  findMarkerComment,
  loadSignatures,
  appendSignature,
};
