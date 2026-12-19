'use strict';

// Pure CLA logic: no network I/O. cla-run.js does the GitHub calls and feeds
// the results in here.
//
// Model: every workflow run is a full, idempotent reconcile. It reads the
// signatures store, lists every open pull request live, derives consent only
// from durable evidence on GitHub (never from the triggering event's
// payload), appends newly consenting authors to the store, and then decides
// the `cla` status for every distinct live head SHA from scratch. Runs are
// serialized by a GitHub Actions concurrency group, and because each run
// recomputes everything from live state, a run that GitHub cancels while
// pending loses nothing: the run that replaced it starts later and sees at
// least as much.

const SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const CLA_VERSION = '1.0';
const ALLOWLIST = new Set(['tkhieu', 'dependabot[bot]', 'renovate[bot]', 'github-actions[bot]']);
const COMMENT_MARKER = '<!-- cla-bot:status -->';
// GraphQL reports the Actions bot as login "github-actions"; REST adds "[bot]".
const BOT_LOGINS = new Set(['github-actions', 'github-actions[bot]']);
const STATUS_CONTEXT = 'cla';
const MAX_DESCRIPTION = 140;

const ESCAPED_SENTENCE = SENTENCE.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const CHECKBOX_RE = new RegExp(`^[ \\t]*-[ \\t]*\\[[xX]\\][ \\t]*${ESCAPED_SENTENCE}[ \\t]*$`, 'im');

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
  if (!Array.isArray(records) || userId === undefined || userId === null) return undefined;
  return records.find((r) => r && r.id !== undefined && r.id !== null && Number(r.id) === Number(userId));
}

function isRealSha(sha) {
  return typeof sha === 'string' && /^[0-9a-f]{7,64}$/i.test(sha) && !/^0+$/.test(sha);
}

// --- actors -----------------------------------------------------------------

// Normalizes a GraphQL Actor ({__typename, login, databaseId}) or a REST user
// ({type, login, id}) into { login, id, isUser }. Only a real User account
// can sign; bots, mannequins, deleted ("ghost") accounts and unknown shapes
// never can, and come back with isUser false.
function normalizeActor(actor) {
  if (!actor || typeof actor !== 'object') return { login: undefined, id: undefined, isUser: false };
  const type = actor.__typename || actor.type;
  const rawId = actor.databaseId !== undefined ? actor.databaseId : actor.id;
  const id =
    typeof rawId === 'number' || (typeof rawId === 'string' && /^\d+$/.test(rawId)) ? Number(rawId) : undefined;
  // GraphQL gives a bot's login without the "[bot]" suffix REST uses (and the
  // allowlist is written in); normalize to the REST form.
  let login = actor.login;
  if (type === 'Bot' && typeof login === 'string' && !login.endsWith('[bot]')) login = `${login}[bot]`;
  return { login, id, isUser: type === 'User' && id !== undefined };
}

function sameUser(actor, author) {
  const a = normalizeActor(actor);
  return a.isUser && Boolean(author) && author.isUser && a.id === author.id;
}

function isAuthorSigned(author, records) {
  if (!author) return false;
  return isAllowlisted(author.login) || (author.id !== undefined && Boolean(findSignature(records, author.id)));
}

// --- durable consent evidence -------------------------------------------------

// The pull request body counts as the author's own checkbox signature only if
// the author is the only account that ever wrote it. GitHub keeps the edit
// history of a body (PullRequest.userContentEdits; once a body is edited the
// history also holds the original text, credited to the author), so:
//   - never edited (lastEditedAt null): there must be no history at all;
//   - edited: the full history must have been read, and every entry's
//     editor, and the last editor, must be the author.
// Anything else (a maintainer ever edited it, a deleted editor, a history
// the token cannot see or that was not fully read) does not count.
function bodyWrittenOnlyByAuthor(pr) {
  const author = pr.author;
  if (!author || !author.isUser) return false;
  const edits = pr.bodyEdits;
  if (!edits || !edits.complete || !Array.isArray(edits.editors)) return false;
  if (pr.lastEditedAt === null || pr.lastEditedAt === undefined) {
    return edits.totalCount === 0 && edits.editors.length === 0;
  }
  if (edits.totalCount === 0 || edits.editors.length !== edits.totalCount) return false;
  if (!sameUser(pr.lastEditor, author)) return false;
  return edits.editors.every((editor) => sameUser(editor, author));
}

function checkboxConsent(pr) {
  return hasCheckedBox(pr.body) && bodyWrittenOnlyByAuthor(pr);
}

// A comment is the author's signature only if the author's own account wrote
// it, its whole body is the sentence, and it has never been edited by anyone
// (IssueComment.lastEditedAt is null). An edited comment never counts, even
// if the author edited it themselves: post a new one instead.
function isSigningComment(comment, author) {
  if (!comment || !author || !author.isUser) return false;
  if (!sameUser(comment.author, author)) return false;
  if (comment.lastEditedAt !== null && comment.lastEditedAt !== undefined) return false;
  return isSentenceComment(comment.body);
}

// Returns { method, evidence } for the first durable signature found on this
// pull request for its own author, or undefined.
function findConsent(pr) {
  if (!pr.author || !pr.author.isUser) return undefined;
  if (checkboxConsent(pr)) {
    return { method: 'checkbox', evidence: { url: pr.url, body: pr.body } };
  }
  const comment = (pr.comments || []).find((c) => isSigningComment(c, pr.author));
  if (comment) {
    return { method: 'comment', evidence: { url: comment.url, comment_id: comment.id, body: comment.body } };
  }
  return undefined;
}

function buildSignatureRecord({ author, method, repo, pullRequest, signedAt, evidence }) {
  return {
    login: author.login,
    id: author.id,
    method,
    cla_version: CLA_VERSION,
    repo,
    pull_request: pullRequest,
    signed_at: signedAt,
    evidence,
  };
}

// Walks every open pull request whose author is not already signed and
// collects one new signature record per author id that has durable consent
// on any of their open pull requests. Also reports author ids whose evidence
// could not be read completely (and who showed no consent elsewhere), so
// their SHAs can fail closed with an error rather than a plain failure.
function collectNewConsents({ openPRs, records, repo, signedAt }) {
  const newRecords = [];
  const consented = new Set();
  const unreadable = new Set();
  for (const pr of openPRs) {
    const author = pr.author;
    if (!author || !author.isUser || isAuthorSigned(author, records)) continue;
    if (consented.has(author.id)) continue;
    // Partially read evidence still proves consent when it contains a
    // signature (a signing comment that was read is real, and checkbox
    // consent already requires a complete edit history); it just cannot
    // prove the absence of one.
    const consent = findConsent(pr);
    if (consent) {
      consented.add(author.id);
      newRecords.push(
        buildSignatureRecord({
          author,
          method: consent.method,
          repo,
          pullRequest: pr.number,
          signedAt,
          evidence: consent.evidence,
        })
      );
    } else if (pr.evidenceError) {
      unreadable.add(author.id);
    }
  }
  for (const id of consented) unreadable.delete(id);
  return { newRecords, unreadableAuthorIds: unreadable };
}

// --- signatures store (compare-and-swap appends) -----------------------------

// The store has held two shapes: a bare array, and the documented
// { signedContributors: [...] } object. Both are accepted on read; writes
// always use the object shape.
function parseSignaturesFile(content) {
  let parsed;
  try {
    parsed = JSON.parse(content);
  } catch (err) {
    const wrapped = new Error('CLA signatures file contains invalid JSON');
    wrapped.cause = err;
    throw wrapped;
  }
  if (Array.isArray(parsed)) return parsed;
  if (parsed && Array.isArray(parsed.signedContributors)) return parsed.signedContributors;
  throw new Error('CLA signatures file has an unrecognized shape');
}

function serializeSignatures(records) {
  return JSON.stringify({ signedContributors: records }, null, 2) + '\n';
}

// sigApi.getFile() -> { sha, records }, or throws; status 404 means the file
// does not exist yet (sigApi has already confirmed the store itself is
// reachable), which reads as an empty store.
async function readStore(sigApi) {
  try {
    return await sigApi.getFile();
  } catch (err) {
    if (err && err.status === 404) return { sha: undefined, records: [] };
    throw err;
  }
}

function isWriteConflict(err) {
  // Contents API: 409 when the supplied sha is not the file's current blob
  // sha; 422 when the file appeared meanwhile and no sha was supplied.
  return Boolean(err) && (err.status === 409 || err.status === 422);
}

function defaultSleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// Appends every record whose id is not yet in the store, using the contents
// API's sha precondition: each attempt re-reads the file, drops records some
// other writer already landed, and writes against the sha it read. A conflict
// means someone wrote in between, so it retries, bounded by an attempt count
// and a wall-clock deadline. Returns the store's records after the write (or
// as read, when nothing was left to add).
async function appendSignatures(sigApi, newRecords, opts = {}) {
  const { maxAttempts = 5, deadlineMs = 30000, retryDelayMs = 1000, sleep = defaultSleep, now = Date.now } = opts;
  const deadline = now() + deadlineMs;
  for (let attempt = 1; ; attempt += 1) {
    const { sha, records } = await readStore(sigApi);
    const seen = new Set();
    const toAdd = [];
    for (const record of newRecords) {
      const key = Number(record.id);
      if (seen.has(key) || findSignature(records, record.id)) continue;
      seen.add(key);
      toAdd.push(record);
    }
    if (toAdd.length === 0) return { records, appended: [] };
    const next = [...records, ...toAdd];
    try {
      await sigApi.putFile({ records: next, sha, added: toAdd });
      return { records: next, appended: toAdd };
    } catch (err) {
      if (!isWriteConflict(err)) throw err;
      if (attempt >= maxAttempts || now() + retryDelayMs > deadline) {
        const exhausted = new Error('CLA signatures store kept changing; gave up recording signatures');
        exhausted.cause = err;
        throw exhausted;
      }
      await sleep(retryDelayMs);
    }
  }
}

// --- statuses ---------------------------------------------------------------

function truncate(text, max = MAX_DESCRIPTION) {
  return text.length <= max ? text : text.slice(0, max - 1) + '\u2026';
}

// Which SHAs this run decides: every live head SHA, always. A
// pull_request_target event can only add SHAs to look at: on synchronize the
// SHA the PR moved off (`before`), on closed the SHA the PR left. Such a SHA
// is decided from the live list like any other; if no open PR is on it any
// more, there is nothing to decide and nothing is published for it.
function targetShas(openPRs, event) {
  const shas = new Set();
  for (const pr of openPRs) if (isRealSha(pr.headSha)) shas.add(pr.headSha);
  for (const sha of (event && event.extraShas) || []) if (isRealSha(sha)) shas.add(sha);
  return [...shas];
}

// Decides the status of every target SHA over ALL open pull requests whose
// live head is that SHA: success only when every such PR's author is signed
// (store or allowlist); error when some author's outcome could not be
// established (evidence unreadable, signature not recorded); otherwise
// failure.
//
// event.member (pull_request_target, not on closed) is the triggering PR as
// the event saw it. If the live list does not show that PR at that head
// (list lag right after a push or open), it is counted on that SHA as well.
// That only adds a constraint: a payload can make a status stricter, never
// turn one into success.
function decideStatuses({ openPRs, records, event, unreadableAuthorIds = new Set(), unrecordedAuthorIds = new Set() }) {
  const bySha = new Map();
  const add = (sha, member) => {
    if (!bySha.has(sha)) bySha.set(sha, []);
    const list = bySha.get(sha);
    if (!list.some((m) => m.number === member.number)) list.push(member);
  };
  for (const pr of openPRs) {
    if (isRealSha(pr.headSha)) add(pr.headSha, { number: pr.number, author: pr.author, live: true });
  }
  const member = event && event.member;
  if (member && isRealSha(member.headSha)) {
    const listed = openPRs.find((p) => p.number === member.number);
    if (!listed || listed.headSha !== member.headSha) {
      add(member.headSha, { number: member.number, author: member.author, live: false });
    }
  }

  const decisions = [];
  for (const sha of targetShas(openPRs, event)) {
    const members = (bySha.get(sha) || []).slice().sort((a, b) => a.number - b.number);
    if (members.length === 0) continue;
    const unsigned = [];
    const unknown = [];
    let unrecorded = false;
    for (const m of members) {
      const author = m.author || { isUser: false };
      if (isAuthorSigned(author, records)) continue;
      if (author.id !== undefined && unrecordedAuthorIds.has(author.id)) {
        unrecorded = true;
        unknown.push(m);
      } else if (author.id !== undefined && unreadableAuthorIds.has(author.id)) {
        unknown.push(m);
      } else {
        unsigned.push(m);
      }
    }
    let state;
    let description;
    if (unknown.length > 0) {
      state = 'error';
      description = unrecorded
        ? 'CLA check error: could not record a signature; comment recheck to retry'
        : 'CLA check error: could not read signing evidence; comment recheck to retry';
    } else if (unsigned.length > 0) {
      state = 'failure';
      const names = [...new Set(unsigned.map((m) => (m.author && m.author.login ? `@${m.author.login}` : 'a deleted account')))];
      description = `CLA not signed by ${names.join(', ')}`;
    } else {
      state = 'success';
      description = 'CLA signed by every pull request author at this commit';
    }
    decisions.push({
      sha,
      state,
      description: truncate(description),
      members,
      unsignedNumbers: unsigned.map((m) => m.number),
    });
  }
  return decisions;
}

// --- bot comment --------------------------------------------------------------

function buildCommentBody({ kind, claUrl, blockingPRs = [] }) {
  if (kind === 'blocked') {
    const plural = blockingPRs.length > 1;
    const prList = blockingPRs.map((n) => `#${n}`).join(', ');
    return [
      'Thanks, you have signed the CLA. The `cla` check on this commit is still red because ' +
        `${plural ? 'other open pull requests point' : 'another open pull request points'} at this exact commit (${prList}) ` +
        `and ${plural ? 'their authors have' : 'its author has'} not signed yet.`,
      '',
      `Only the author of ${plural ? 'those pull requests' : 'that pull request'} can fix this, by signing there. Nothing more is needed from you.`,
      '',
      COMMENT_MARKER,
    ].join('\n');
  }
  if (kind === 'signed') {
    return ['Thanks, the CLA is signed for this pull request. \u2705', '', COMMENT_MARKER].join('\n');
  }
  return [
    `You need to sign the [ONRISE Factory CLA](${claUrl}) before this pull request can merge. Sign it in one of two ways:`,
    '',
    `1. **Checkbox**: tick \`- [ ] ${SENTENCE}\` in this pull request's description. This only counts while nobody but you has ever edited the description.`,
    `2. **Comment**: post a new comment on this pull request that is exactly \`${SENTENCE}\`. Do not edit it afterwards: an edited comment does not count.`,
    '',
    'The check updates by itself after either one. Comment `recheck` to make it re-evaluate without signing again.',
    '',
    COMMENT_MARKER,
  ].join('\n');
}

// Only a comment this workflow's own bot identity wrote counts as the marker
// comment; a marker-shaped comment from anyone else is ignored.
function isMarkerComment(comment) {
  if (!comment || typeof comment.body !== 'string' || !comment.body.includes(COMMENT_MARKER)) return false;
  if (comment.viewerDidAuthor === true) return true;
  const a = comment.author;
  return Boolean(a) && (a.__typename === 'Bot' || a.type === 'Bot') && BOT_LOGINS.has(a.login);
}

function findMarkerComments(comments) {
  if (!Array.isArray(comments)) return [];
  return comments.filter(isMarkerComment).sort((a, b) => Number(a.id) - Number(b.id));
}

// What the bot comment on one live PR should say, given its SHA's decision.
// Returns { body, create } or undefined (leave the comment alone):
//   - failure, this PR's author unsigned: how to sign (create if missing);
//   - failure, this PR's author signed: name the blocking PRs (create);
//   - success: switch an existing comment to "signed", never create one;
//   - error: leave whatever is there.
function desiredComment(pr, decision, records, claUrl) {
  if (decision.state === 'success') return { body: buildCommentBody({ kind: 'signed', claUrl }), create: false };
  if (decision.state !== 'failure') return undefined;
  if (decision.unsignedNumbers.includes(pr.number)) {
    return { body: buildCommentBody({ kind: 'unsigned', claUrl }), create: true };
  }
  const blockingPRs = decision.unsignedNumbers.filter((n) => n !== pr.number);
  if (isAuthorSigned(pr.author, records) && blockingPRs.length > 0) {
    return { body: buildCommentBody({ kind: 'blocked', claUrl, blockingPRs }), create: true };
  }
  return undefined;
}

module.exports = {
  SENTENCE,
  CLA_VERSION,
  ALLOWLIST,
  COMMENT_MARKER,
  STATUS_CONTEXT,
  isAllowlisted,
  hasCheckedBox,
  isSentenceComment,
  findSignature,
  isRealSha,
  normalizeActor,
  isAuthorSigned,
  bodyWrittenOnlyByAuthor,
  checkboxConsent,
  isSigningComment,
  findConsent,
  buildSignatureRecord,
  collectNewConsents,
  parseSignaturesFile,
  serializeSignatures,
  readStore,
  appendSignatures,
  targetShas,
  decideStatuses,
  buildCommentBody,
  isMarkerComment,
  findMarkerComments,
  desiredComment,
};
