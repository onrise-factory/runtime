'use strict';

const SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const CLA_VERSION = '1.0';
const ALLOWLIST = new Set(['tkhieu', 'dependabot[bot]', 'renovate[bot]', 'github-actions[bot]']);
const COMMENT_MARKER = '<!-- cla-bot:status -->';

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

function evaluateCheckboxSignature({ prAuthorLogin, senderLogin, prBody }) {
  if (senderLogin !== prAuthorLogin) return false;
  return hasCheckedBox(prBody);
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

function findMarkerComment(comments) {
  if (!Array.isArray(comments)) return undefined;
  return comments.find((c) => c && typeof c.body === 'string' && c.body.includes(COMMENT_MARKER));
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
