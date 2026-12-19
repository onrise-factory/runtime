'use strict';

// Pure CLA logic: no network I/O. cla-run.js does the GitHub calls and feeds
// the results in here.
//
// Model (see .github/workflows/cla.yml):
//   record    - runs for every pull request event, is never cancelled while
//               pending, and stores a signature only when the triggering
//               event itself is the pull request author's own act of signing.
//   reconcile - runs after record under one concurrency group and decides the
//               `cla` status of every open pull request head from live state.
//   audit     - on merge, re-checks the merged pull request's author against
//               the store and opens a `cla-violation` issue if unsigned.

const SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const CLA_VERSION = '1.0';
// Allowlisted accounts, each pinned to the account type it must have.
const ALLOWLIST = new Map([
  ['tkhieu', 'User'],
  ['dependabot[bot]', 'Bot'],
  ['renovate[bot]', 'Bot'],
  ['github-actions[bot]', 'Bot'],
]);
// GitHub shows content of deleted accounts as this placeholder user.
const GHOST_LOGIN = 'ghost';
const GHOST_ID = 10137;
const COMMENT_MARKER = '<!-- cla-bot:status -->';
// GraphQL reports the Actions bot as login "github-actions"; REST adds "[bot]".
const BOT_LOGINS = new Set(['github-actions', 'github-actions[bot]']);
const STATUS_CONTEXT = 'cla';
const MAX_DESCRIPTION = 140;
const VIOLATION_LABEL = 'cla-violation';

const ESCAPED_SENTENCE = SENTENCE.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const CHECKBOX_RE = new RegExp(`^[ \\t]*-[ \\t]*\\[[xX]\\][ \\t]*${ESCAPED_SENTENCE}[ \\t]*$`, 'im');

const has = (obj, key) => Boolean(obj) && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key);

function hasCheckedBox(body) {
  return typeof body === 'string' && CHECKBOX_RE.test(body);
}

function isSentenceComment(body) {
  return typeof body === 'string' && body.trim().toLowerCase() === SENTENCE.toLowerCase();
}

function isPositiveId(value) {
  return Number.isSafeInteger(value) && value > 0;
}

function findSignature(records, userId) {
  if (!Array.isArray(records) || !isPositiveId(userId)) return undefined;
  return records.find((r) => r && (typeof r.id === 'number' || typeof r.id === 'string') && Number(r.id) === userId);
}

function isRealSha(sha) {
  return typeof sha === 'string' && /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/i.test(sha) && !/^0+$/.test(sha);
}

// --- actors -----------------------------------------------------------------

// Normalizes a GraphQL Actor ({__typename, login, databaseId}) or a REST user
// ({type, login, id}) into { login, id, type, isUser }. isUser is true only
// for a real, live User account with every field present: bots, mannequins,
// organizations, the deleted-account placeholder ("ghost"), a null actor and
// any shape with a missing or malformed field come back with isUser false.
function normalizeActor(actor) {
  const none = { login: undefined, id: undefined, type: undefined, isUser: false };
  if (!actor || typeof actor !== 'object') return none;
  const type = has(actor, '__typename') ? actor.__typename : actor.type;
  const rawId = has(actor, 'databaseId') ? actor.databaseId : actor.id;
  const id = isPositiveId(rawId) ? rawId : undefined;
  let login = typeof actor.login === 'string' && actor.login.length > 0 ? actor.login : undefined;
  // GraphQL gives a bot's login without the "[bot]" suffix REST uses (and the
  // allowlist is written in); normalize to the REST form.
  if (type === 'Bot' && login && !login.endsWith('[bot]')) login = `${login}[bot]`;
  const ghost = id === GHOST_ID || (login !== undefined && login.toLowerCase() === GHOST_LOGIN);
  const isUser = type === 'User' && id !== undefined && login !== undefined && !ghost;
  return { login, id, type: typeof type === 'string' ? type : undefined, isUser };
}

// An allowlisted login only counts with the account type it is listed with,
// so a User can never pass as one of the allowlisted bots or vice versa.
function isAllowlisted(actor) {
  if (!actor || typeof actor.login !== 'string') return false;
  const type = ALLOWLIST.get(actor.login);
  return type !== undefined && actor.type === type && (type !== 'User' || actor.isUser === true);
}

function isAuthorSigned(author, records) {
  if (!author) return false;
  if (isAllowlisted(author)) return true;
  return author.isUser === true && Boolean(findSignature(records, author.id));
}

// --- consent carried by the triggering event (record job) --------------------

// Cheap pre-check on the payload alone, so the record job only reads GitHub
// for events that could possibly sign.
function mightSign(eventName, payload) {
  if (!payload) return false;
  if (eventName === 'issue_comment') {
    return (
      payload.action === 'created' &&
      Boolean(payload.issue && payload.issue.pull_request) &&
      isSentenceComment(payload.comment && payload.comment.body)
    );
  }
  if (eventName === 'pull_request_target') {
    return (
      (payload.action === 'opened' || payload.action === 'edited') &&
      hasCheckedBox(payload.pull_request && payload.pull_request.body)
    );
  }
  return false;
}

// Decides whether the triggering event is, by itself, the pull request
// author's own act of signing. `live` is a strong read (pulls.get) of the
// pull request the event belongs to: { number, author (normalized), body }.
// Returns { consent } or { reason }; consent is
// { author, method, pullRequest, evidence }.
//
// Comment: an issue_comment `created` event on a pull request whose comment
// is exactly the sentence, written by a User whose numeric id is both the
// event sender's and the live pull request author's.
//
// Checkbox: a pull_request_target `opened` or `edited` event sent by the live
// author, where the body the event carries and the live body are ticked and,
// for `edited`, the body before the edit (changes.body.from) was not. Only
// the author's own tick counts: a maintainer's tick has another sender, and an
// author edit that leaves someone else's tick in place is no transition.
function eventConsent(eventName, payload, live) {
  const no = (reason) => ({ reason });
  if (!payload || typeof payload !== 'object') return no('no event payload');
  if (!live || !Number.isSafeInteger(live.number)) return no('no live pull request');
  const author = live.author;
  if (!author || !author.isUser) return no('the pull request author is not a live User account');
  const sender = normalizeActor(payload.sender);
  if (!sender.isUser || sender.id !== author.id) return no('the event was not sent by the pull request author');

  if (eventName === 'issue_comment') {
    if (payload.action !== 'created') return no('only a newly created comment can sign');
    const issue = payload.issue;
    if (!issue || !issue.pull_request || issue.number !== live.number) return no('the comment is not on this pull request');
    const comment = payload.comment;
    if (!comment || !isPositiveId(comment.id) || typeof comment.html_url !== 'string') return no('the comment is incomplete');
    const commenter = normalizeActor(comment.user);
    if (!commenter.isUser || commenter.id !== author.id) return no('the comment was not written by the pull request author');
    if (!isSentenceComment(comment.body)) return no('the comment is not the signing sentence');
    return {
      consent: {
        author,
        method: 'comment',
        pullRequest: live.number,
        evidence: { url: comment.html_url, comment_id: comment.id, body: comment.body },
      },
    };
  }

  if (eventName === 'pull_request_target') {
    if (payload.action !== 'opened' && payload.action !== 'edited') return no('only opened or edited can tick the box');
    const pr = payload.pull_request;
    if (!pr || pr.number !== live.number || typeof pr.html_url !== 'string') return no('the event pull request is incomplete');
    const payloadAuthor = normalizeActor(pr.user);
    if (!payloadAuthor.isUser || payloadAuthor.id !== author.id) return no('the event pull request author does not match');
    if (!hasCheckedBox(pr.body)) return no('the box is not ticked in the event');
    if (!hasCheckedBox(live.body)) return no('the box is not ticked in the live description');
    if (payload.action === 'edited') {
      const changes = payload.changes;
      if (!has(changes, 'body') || !has(changes.body, 'from')) return no('the edit did not change the description');
      const from = changes.body.from;
      if (from !== null && typeof from !== 'string') return no('the previous description is malformed');
      if (hasCheckedBox(from)) return no('the box was already ticked before this edit');
    }
    return {
      consent: {
        author,
        method: 'checkbox',
        pullRequest: live.number,
        evidence: { url: pr.html_url, event: payload.action, body: pr.body },
      },
    };
  }

  return no(`a ${eventName} event cannot sign`);
}

// --- durable consent (reconcile job) ------------------------------------------

// A comment still on GitHub is the author's signature only if every field is
// there and says so: the author's own User account wrote it (GraphQL
// __typename "User", numeric databaseId equal to the PR author's id, not the
// deleted-account placeholder), its whole body is the sentence, and it has
// never been edited (the lastEditedAt key is present and null; a missing key
// fails). An edited comment never counts, whoever edited it.
function isDurableSigningComment(comment, author) {
  if (!comment || !author || !author.isUser) return false;
  if (!has(comment, 'lastEditedAt') || comment.lastEditedAt !== null) return false;
  if (!isPositiveId(comment.id) || typeof comment.url !== 'string') return false;
  const raw = comment.author;
  if (!raw || raw.__typename !== 'User') return false;
  const writer = normalizeActor(raw);
  if (!writer.isUser || writer.id !== author.id) return false;
  return isSentenceComment(comment.body);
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

// One new record per unsigned author with a durable signing comment on one
// of their own open pull requests. Authors whose comments could not all be
// read (and who showed no signature) are reported, so their SHAs fail closed.
function collectDurableConsents({ openPRs, records, repo, signedAt }) {
  const newRecords = [];
  const consented = new Set();
  const unreadable = new Set();
  for (const pr of openPRs) {
    const author = pr.author;
    if (!author || !author.isUser || isAuthorSigned(author, records) || consented.has(author.id)) continue;
    const comment = (pr.comments || []).find((c) => isDurableSigningComment(c, author));
    if (comment) {
      consented.add(author.id);
      newRecords.push(
        buildSignatureRecord({
          author,
          method: 'comment',
          repo,
          pullRequest: pr.number,
          signedAt,
          evidence: { url: comment.url, comment_id: comment.id, body: comment.body },
        })
      );
    } else if (pr.commentsError) {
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
// and a wall-clock deadline. Idempotent: records already stored are never
// written again. Returns the store's records after the write (or as read,
// when nothing was left to add).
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

// --- membership and statuses ---------------------------------------------------

function truncate(text, max = MAX_DESCRIPTION) {
  return text.length <= max ? text : text.slice(0, max - 1) + '\u2026';
}

// Which open pull requests point at which SHA, from live reads only: the
// GraphQL listing, plus a strong read (pulls.get) of the triggering pull
// request. Where the two disagree on that PR's head, it is counted at both
// SHAs (stricter). Nothing from an event payload ever adds a member.
// Returns Map sha -> [{ number, author, listed }].
function buildMembership({ listed = [], strong } = {}) {
  const bySha = new Map();
  const add = (sha, number, author, isListed) => {
    if (!isRealSha(sha)) return;
    if (!bySha.has(sha)) bySha.set(sha, []);
    const list = bySha.get(sha);
    const existing = list.find((m) => m.number === number);
    if (existing) {
      existing.listed = existing.listed || isListed;
      return;
    }
    list.push({ number, author, listed: isListed });
  };
  for (const pr of listed) add(pr.headSha, pr.number, pr.author, true);
  if (strong && strong.open) add(strong.headSha, strong.number, strong.author, false);
  for (const list of bySha.values()) list.sort((a, b) => a.number - b.number);
  return bySha;
}

// Decides the status of every SHA that has members, plus every SHA in
// forceErrorShas (Map sha -> description). `targets` are extra SHAs to look
// at (event SHAs to recompute); a target without members is left alone. Per
// SHA: error when forced, or when some member author's outcome could not be
// established; otherwise failure when some member author is neither signed
// nor allowlisted; otherwise success.
function decideStatuses({
  membership,
  targets = [],
  records,
  unreadableAuthorIds = new Set(),
  unrecordedAuthorIds = new Set(),
  forceErrorShas = new Map(),
}) {
  const shas = new Set(membership.keys());
  for (const sha of targets) if (isRealSha(sha)) shas.add(sha);
  for (const sha of forceErrorShas.keys()) if (isRealSha(sha)) shas.add(sha);

  const decisions = [];
  for (const sha of shas) {
    const members = membership.get(sha) || [];
    const forced = forceErrorShas.get(sha);
    if (members.length === 0 && !forced) continue;
    const unsigned = [];
    let unknown;
    for (const m of members) {
      const author = m.author || {};
      if (isAuthorSigned(author, records)) continue;
      if (author.isUser && unrecordedAuthorIds.has(author.id)) {
        unknown = unknown || 'CLA check error: could not record a signature; sign again';
      } else if (author.isUser && unreadableAuthorIds.has(author.id)) {
        unknown = unknown || 'CLA check error: could not read signing comments; comment recheck to retry';
      } else {
        unsigned.push(m);
      }
    }
    let state;
    let description;
    if (forced || unknown) {
      state = 'error';
      description = forced || unknown;
    } else if (unsigned.length > 0) {
      state = 'failure';
      const names = [...new Set(unsigned.map((m) => (m.author && m.author.login ? `@${m.author.login}` : 'a deleted account')))];
      description = `CLA not signed by ${names.join(', ')}`;
    } else {
      state = 'success';
      description = 'CLA signed by every pull request author at this commit';
    }
    decisions.push({ sha, state, description: truncate(description), members, unsignedNumbers: unsigned.map((m) => m.number) });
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
    `1. **Checkbox**: edit this pull request's description yourself and tick \`- [ ] ${SENTENCE}\`. Only your own edit that turns an unticked box into a ticked one counts.`,
    `2. **Comment**: post a new comment on this pull request whose whole text is \`${SENTENCE}\`.`,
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

// What the bot comment on one listed PR should say, given its SHA's decision.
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

// --- post-merge audit -----------------------------------------------------------

function violationTitle(number, login) {
  return `CLA violation: PR #${number} by @${login || 'unknown'}`;
}

function violationMarker(number) {
  return `<!-- cla-violation:pr=${number} -->`;
}

module.exports = {
  SENTENCE,
  CLA_VERSION,
  ALLOWLIST,
  GHOST_ID,
  COMMENT_MARKER,
  STATUS_CONTEXT,
  VIOLATION_LABEL,
  hasCheckedBox,
  isSentenceComment,
  findSignature,
  isRealSha,
  normalizeActor,
  isAllowlisted,
  isAuthorSigned,
  mightSign,
  eventConsent,
  isDurableSigningComment,
  buildSignatureRecord,
  collectDurableConsents,
  parseSignaturesFile,
  serializeSignatures,
  readStore,
  appendSignatures,
  buildMembership,
  decideStatuses,
  buildCommentBody,
  isMarkerComment,
  findMarkerComments,
  desiredComment,
  violationTitle,
  violationMarker,
};
