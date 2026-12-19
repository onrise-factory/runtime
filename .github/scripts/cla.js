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
const STATUS_CONTEXT = 'cla';
const MAX_DESCRIPTION = 140;
const VIOLATION_LABEL = 'cla-violation';

const TICKED_LINES = new Set([`- [x] ${SENTENCE}`, `- [X] ${SENTENCE}`]);
const UNTICKED_LINE = `- [ ] ${SENTENCE}`;

const has = (obj, key) => Boolean(obj) && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key);

// --- the exact signing forms ---------------------------------------------------

// A signing comment is the sentence and nothing else: same case, no leading
// or trailing spaces, no punctuation. The one allowance is a single trailing
// line break (LF or CRLF), which some clients append. Nothing is trimmed or
// lowercased.
function isSentenceComment(body) {
  return body === SENTENCE || body === `${SENTENCE}\n` || body === `${SENTENCE}\r\n`;
}

// Where a raw HTML block that starts on a line ends (CommonMark HTML block
// kinds 1 and 3-5), or 'blank' for kinds 6 and 7, which run to the next
// blank line. Any line starting with a tag-like `<` counts, which is
// stricter than the renderer.
function rawHtmlEnd(line) {
  if (/^ {0,3}<(?:script|pre|style|textarea)(?:[\s>]|$)/i.test(line)) return /<\/(?:script|pre|style|textarea)>/i;
  if (/^ {0,3}<\?/.test(line)) return /\?>/;
  if (/^ {0,3}<!\[CDATA\[/.test(line)) return /\]\]>/;
  if (/^ {0,3}<![A-Za-z]/.test(line)) return />/;
  if (/^ {0,3}<\/?[A-Za-z]/.test(line)) return 'blank';
  if (/^ {0,3}\$\$/.test(line)) return /\$\$/;
  return undefined;
}

// Classifies every line of a pull request description: true when the line
// is plain top-level markdown, false when any part of it lies inside a
// fenced code block, an HTML comment, a raw HTML block or a `$$` math block.
// Wherever it cannot be sure, it says false: it may reject a line GitHub
// would render as a checkbox, never the other way round.
function scanLines(body) {
  const lines = body.split(/\r\n|\n|\r/);
  const plain = [];
  let fence; // { char, length } of the open code fence
  let raw; // end pattern of the open raw HTML block, or 'blank'
  let inComment = false;
  for (const line of lines) {
    if (fence) {
      const close = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(line);
      if (close && close[1][0] === fence.char && close[1].length >= fence.length) fence = undefined;
      plain.push(false);
      continue;
    }
    if (raw === 'blank') {
      if (line.trim() === '') raw = undefined;
      plain.push(false);
      continue;
    }
    if (raw) {
      if (raw.test(line)) raw = undefined;
      plain.push(false);
      continue;
    }
    let rest = line;
    let touched = inComment;
    if (inComment) {
      const end = rest.indexOf('-->');
      if (end < 0) {
        plain.push(false);
        continue;
      }
      inComment = false;
      rest = rest.slice(end + 3);
    } else {
      const open = /^ {0,3}(`{3,}|~{3,})/.exec(line);
      if (open) {
        fence = { char: open[1][0], length: open[1].length };
        plain.push(false);
        continue;
      }
      if (!/^ {0,3}<!--/.test(line)) {
        const end = rawHtmlEnd(line);
        if (end) {
          // The block may close on its own first line.
          if (end !== 'blank' && end.test(line.replace(/^ {0,3}\S{2}/, ''))) raw = undefined;
          else raw = end;
          plain.push(false);
          continue;
        }
      }
    }
    // Strip HTML comments, which may open and close anywhere on the line.
    for (;;) {
      const start = rest.indexOf('<!--');
      if (start < 0) break;
      touched = true;
      const end = rest.indexOf('-->', start + 4);
      if (end < 0) {
        inComment = true;
        break;
      }
      rest = rest.slice(end + 3);
    }
    plain.push(!touched);
  }
  return { lines, plain };
}

// Counts the template line in both forms where it is a real task-list item:
// the whole line is exactly `- [ ] <sentence>` or `- [x] <sentence>` (x or
// X), at the start of the line with nothing after it, outside code, HTML
// comments and raw HTML, and followed by a blank line, another top-level
// bullet item or the end of the description (so no following text folds
// into the item).
function templateLines(body) {
  const counts = { ticked: 0, unticked: 0 };
  if (typeof body !== 'string') return counts;
  const { lines, plain } = scanLines(body);
  for (let i = 0; i < lines.length; i += 1) {
    if (!plain[i]) continue;
    const ticked = TICKED_LINES.has(lines[i]);
    if (!ticked && lines[i] !== UNTICKED_LINE) continue;
    const next = i + 1 < lines.length ? lines[i + 1] : '';
    if (next.trim() !== '' && !/^[-*+](?:[ \t]|$)/.test(next)) continue;
    if (ticked) counts.ticked += 1;
    else counts.unticked += 1;
  }
  return counts;
}

function hasCheckedBox(body) {
  return templateLines(body).ticked > 0;
}

// How many times the ticked sentence appears anywhere in the body, hidden
// or not. An edit that only uncovers a tick (by deleting a comment, a fence
// or anything else around it) leaves this count unchanged; only adding a
// tick raises it.
function tickedMentions(body) {
  if (typeof body !== 'string') return 0;
  return body.split(`[x] ${SENTENCE}`).length - 1 + body.split(`[X] ${SENTENCE}`).length - 1;
}

function isPositiveId(value) {
  return Number.isSafeInteger(value) && value > 0;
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
// { author, pullRequest, evidence } and evidence is the minimal pointer to
// the act ({ method: 'comment', comment_id, url } or
// { method: 'checkbox', event, url }), never the text itself.
//
// Comment: an issue_comment `created` event on a pull request whose comment
// is exactly the sentence (isSentenceComment), written by a User whose
// numeric id is both the event sender's and the live pull request author's.
//
// Checkbox: a pull_request_target `opened` or `edited` event sent by the live
// author, where the body the event carries and the live body both hold the
// ticked template line as a real task-list item (templateLines). For
// `edited`, the body before the edit (changes.body.from) must hold the same
// template line unticked, as a real task-list item, and no ticked one, and
// the edit must add a tick (tickedMentions rises): the author's own edit is
// what turned it from unticked to ticked. A tick that someone else left, or
// one that only became visible because the edit removed a comment or a code
// fence around it, is no transition.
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
    if (!isSentenceComment(comment.body)) return no('the comment is not exactly the signing sentence');
    return {
      consent: { author, pullRequest: live.number, evidence: { method: 'comment', comment_id: comment.id, url: comment.html_url } },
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
      const from = templateLines(changes.body.from);
      if (from.ticked > 0) return no('the box was already ticked before this edit');
      if (from.unticked === 0) return no('the description before this edit had no unticked box');
      if (tickedMentions(pr.body) <= tickedMentions(changes.body.from)) return no('the edit uncovered a tick instead of adding one');
    }
    return {
      consent: { author, pullRequest: live.number, evidence: { method: 'checkbox', event: payload.action, url: pr.html_url } },
    };
  }

  return no(`a ${eventName} event cannot sign`);
}

// --- durable consent (reconcile job) ------------------------------------------

// A comment still on GitHub is the author's signature only if every field is
// there and says so: the author's own User account wrote it (GraphQL
// __typename "User", numeric databaseId equal to the PR author's id, not the
// deleted-account placeholder), its whole body is exactly the sentence, and
// it has never been edited (the lastEditedAt key is present and null; a
// missing key fails). An edited comment never counts, whoever edited it.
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

// One new record per unsigned author with a durable signing comment on one
// of their own open pull requests.
function collectDurableConsents({ openPRs, records, repo, signedAt }) {
  const newRecords = [];
  const consented = new Set();
  for (const pr of openPRs) {
    const author = pr.author;
    if (!author || !author.isUser || isAuthorSigned(author, records) || consented.has(author.id)) continue;
    const comment = (pr.comments || []).find((c) => isDurableSigningComment(c, author));
    if (!comment) continue;
    consented.add(author.id);
    newRecords.push(
      buildSignatureRecord({
        author,
        repo,
        pullRequest: pr.number,
        signedAt,
        evidence: { method: 'comment', comment_id: comment.id, url: comment.url },
      })
    );
  }
  return newRecords;
}

// --- signatures store -----------------------------------------------------------
//
// The file is { "signedContributors": [entry, ...] } and nothing else. Two
// entry formats are accepted, each with exactly its own keys:
//
//   CLA Assistant Lite v2.6.1 (what it writes on a comment signature):
//     { name, id, comment_id, created_at, repoId, pullRequestNo }
//   this workflow, comment:
//     { login, id, method: "comment", cla_version, repo, pull_request,
//       signed_at, comment_id, url }
//   this workflow, checkbox:
//     { login, id, method: "checkbox", cla_version, repo, pull_request,
//       signed_at, event: "opened"|"edited", url, run_id }
//
// Every number anywhere in the file must be written as a plain positive
// decimal integer (no sign, fraction, exponent or leading zero) that is a
// safe integer. Ids are JSON numbers; a string id is invalid. Entries hold
// pointers to the evidence (comment id and URL, or the pull request URL and
// workflow run id), never description or comment text, so each entry stays
// small. One invalid entry makes the whole store untrusted: reading it
// throws, and every caller fails closed.

const LOGIN_RE = /^[A-Za-z0-9-]{1,39}(?:\[bot\])?$/;
const TIMESTAMP_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/;
const REPO_RE = /^[A-Za-z0-9-]{1,39}\/[A-Za-z0-9._-]{1,100}$/;
const URL_RE = /^https:\/\/github\.com\/[\x21-\x7e]{1,300}$/;
const ENTRY_KEYS = {
  lite: ['comment_id', 'created_at', 'id', 'name', 'pullRequestNo', 'repoId'],
  comment: ['cla_version', 'comment_id', 'id', 'login', 'method', 'pull_request', 'repo', 'signed_at', 'url'],
  checkbox: ['cla_version', 'event', 'id', 'login', 'method', 'pull_request', 'repo', 'run_id', 'signed_at', 'url'],
};

function entryError(index, why) {
  return new Error(`CLA signatures file entry ${index} is invalid: ${why}`);
}

// Throws unless `entry` is a valid entry in one of the two formats.
function validateEntry(entry, index = 0) {
  if (!entry || typeof entry !== 'object' || Array.isArray(entry)) throw entryError(index, 'not an object');
  let kind = 'lite';
  if (has(entry, 'method')) {
    if (entry.method !== 'comment' && entry.method !== 'checkbox') throw entryError(index, 'unknown method');
    kind = entry.method;
  }
  const keys = Object.keys(entry).sort();
  const want = ENTRY_KEYS[kind];
  if (keys.length !== want.length || keys.some((k, i) => k !== want[i])) {
    throw entryError(index, `${kind} entries have exactly the keys ${want.join(', ')}`);
  }
  const check = (ok, why) => {
    if (!ok) throw entryError(index, why);
  };
  check(isPositiveId(entry.id), 'id is not a positive integer');
  check(isPositiveId(kind === 'lite' ? entry.pullRequestNo : entry.pull_request), 'pull request number is not a positive integer');
  if (kind === 'lite') {
    check(typeof entry.name === 'string' && LOGIN_RE.test(entry.name), 'name is not a GitHub login');
    check(isPositiveId(entry.comment_id), 'comment_id is not a positive integer');
    check(typeof entry.created_at === 'string' && TIMESTAMP_RE.test(entry.created_at), 'created_at is not a UTC timestamp');
    check(isPositiveId(entry.repoId), 'repoId is not a positive integer');
    return;
  }
  check(typeof entry.login === 'string' && LOGIN_RE.test(entry.login), 'login is not a GitHub login');
  check(entry.cla_version === CLA_VERSION, 'cla_version is not the current CLA version');
  check(typeof entry.repo === 'string' && REPO_RE.test(entry.repo), 'repo is not owner/name');
  check(typeof entry.signed_at === 'string' && TIMESTAMP_RE.test(entry.signed_at), 'signed_at is not a UTC timestamp');
  check(typeof entry.url === 'string' && URL_RE.test(entry.url), 'url is not a GitHub URL');
  if (kind === 'comment') {
    check(isPositiveId(entry.comment_id), 'comment_id is not a positive integer');
  } else {
    check(entry.event === 'opened' || entry.event === 'edited', 'event is not opened or edited');
    check(isPositiveId(entry.run_id), 'run_id is not a positive integer');
  }
}

// Every JSON number in the file must be written as a canonical positive
// integer. JSON.parse would turn "1.02e2" or "102.0" into 102, so this reads
// each number's source text (JSON.parse source access, Node 21+) and refuses
// to guess when the runtime does not provide it.
function canonicalNumbers(key, value, context) {
  if (typeof value === 'number') {
    if (!context || typeof context.source !== 'string') throw new Error('this runtime cannot check how numbers are written');
    if (!/^[1-9][0-9]*$/.test(context.source) || !Number.isSafeInteger(value)) {
      throw new Error(`the number ${context.source} is not a canonical positive integer`);
    }
  }
  return value;
}

function parseSignaturesFile(content) {
  let parsed;
  try {
    parsed = JSON.parse(content, canonicalNumbers);
  } catch (err) {
    const wrapped = new Error(`CLA signatures file is not valid: ${err && err.message}`);
    wrapped.cause = err;
    throw wrapped;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('CLA signatures file is not an object');
  const keys = Object.keys(parsed);
  if (keys.length !== 1 || keys[0] !== 'signedContributors' || !Array.isArray(parsed.signedContributors)) {
    throw new Error('CLA signatures file must hold exactly a signedContributors array');
  }
  parsed.signedContributors.forEach((entry, i) => validateEntry(entry, i));
  return parsed.signedContributors;
}

// Records are validated before they are written: the store never takes an
// entry it would reject on the next read.
function serializeSignatures(records) {
  records.forEach((entry, i) => validateEntry(entry, i));
  return JSON.stringify({ signedContributors: records }, null, 2) + '\n';
}

function findSignature(records, userId) {
  if (!Array.isArray(records) || !isPositiveId(userId)) return undefined;
  return records.find((r) => r && r.id === userId);
}

function buildSignatureRecord({ author, repo, pullRequest, signedAt, evidence, runId }) {
  const base = {
    login: author.login,
    id: author.id,
    method: evidence.method,
    cla_version: CLA_VERSION,
    repo,
    pull_request: pullRequest,
    signed_at: signedAt,
  };
  if (evidence.method === 'comment') return { ...base, comment_id: evidence.comment_id, url: evidence.url };
  return { ...base, event: evidence.event, url: evidence.url, run_id: runId };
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
  newRecords.forEach((entry, i) => validateEntry(entry, i));
  const deadline = now() + deadlineMs;
  for (let attempt = 1; ; attempt += 1) {
    const { sha, records } = await readStore(sigApi);
    const seen = new Set();
    const toAdd = [];
    for (const record of newRecords) {
      if (seen.has(record.id) || findSignature(records, record.id)) continue;
      seen.add(record.id);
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
// Returns Map sha -> [{ number, author }].
function buildMembership({ listed = [], strong } = {}) {
  const bySha = new Map();
  const add = (sha, number, author) => {
    if (!isRealSha(sha)) return;
    if (!bySha.has(sha)) bySha.set(sha, []);
    const list = bySha.get(sha);
    if (!list.some((m) => m.number === number)) list.push({ number, author });
  };
  for (const pr of listed) add(pr.headSha, pr.number, pr.author);
  if (strong && strong.open) add(strong.headSha, strong.number, strong.author);
  for (const list of bySha.values()) list.sort((a, b) => a.number - b.number);
  return bySha;
}

// Decides the status of every SHA that has members. `targets` are extra SHAs
// to look at (event SHAs to recompute); a target without members is left
// alone. Per SHA: failure when some member author is neither signed nor
// allowlisted, otherwise success. Errors are not decided here: a run that
// could not read or write everything publishes `error` on every SHA it
// identified instead of any decision.
function decideStatuses({ membership, targets = [], records }) {
  const shas = new Set(membership.keys());
  for (const sha of targets) if (isRealSha(sha)) shas.add(sha);
  const decisions = [];
  for (const sha of shas) {
    const members = membership.get(sha) || [];
    if (members.length === 0) continue;
    const unsigned = members.filter((m) => !isAuthorSigned(m.author || {}, records));
    let state;
    let description;
    if (unsigned.length > 0) {
      state = 'failure';
      const names = [...new Set(unsigned.map((m) => (m.author && m.author.login ? `@${m.author.login}` : 'a deleted account')))];
      description = `CLA not signed by ${names.join(', ')}`;
    } else {
      state = 'success';
      description = 'CLA signed by every pull request author at this commit';
    }
    decisions.push({ sha, state, description: truncate(description) });
  }
  return decisions;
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
  STATUS_CONTEXT,
  VIOLATION_LABEL,
  isSentenceComment,
  templateLines,
  hasCheckedBox,
  tickedMentions,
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
  validateEntry,
  parseSignaturesFile,
  serializeSignatures,
  readStore,
  appendSignatures,
  buildMembership,
  decideStatuses,
  truncate,
  violationTitle,
  violationMarker,
};
