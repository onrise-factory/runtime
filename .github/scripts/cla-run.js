'use strict';

// GitHub I/O for the CLA workflow. Exports three entry points, one per job of
// .github/workflows/cla.yml, each called as fn({ github, context, core,
// getOctokit }) from the workflow's inline github-script `script:` via a
// relative require (resolved against GITHUB_WORKSPACE, where actions/checkout
// put the base repository's default branch, never the PR head). The injected
// globals are passed in explicitly so this module also loads from plain Node
// in tests.
//
//   record    - store the signature the triggering event carries, if any.
//   reconcile - decide the `cla` status of every open pull request head.
//   audit     - after a merge, flag an unsigned author in a `cla-violation`
//               issue.

const path = require('node:path');
const cla = require(path.join(__dirname, 'cla.js'));

const SIG_OWNER = 'onrise-factory';
const SIG_REPO = 'cla-signatures';
const SIG_PATH = 'signatures/v1.0/cla.json';
const SIG_BRANCH = 'main';
const STATUS_CREATOR = 'github-actions[bot]';

const has = (obj, key) => Boolean(obj) && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key);
const message = (err) => (err && err.message) || String(err);

// The status's details link: how to sign, in CONTRIBUTING.md.
function detailsUrl(owner, repo) {
  return `https://github.com/${owner}/${repo}/blob/main/CONTRIBUTING.md#contributor-license-agreement`;
}

// --- signatures store --------------------------------------------------------

// The blob API reads files up to 100 MB; the contents API inlines only files
// up to 1 MB.
const MAX_STORE_BYTES = 100 * 1024 * 1024;

function makeSigApi(sigOctokit) {
  return {
    // Reads the file's metadata through the contents API (the object media
    // type answers for a file of any size, with empty content past 1 MB),
    // then its bytes through the git blob API by the sha the metadata names.
    async getFile() {
      let res;
      try {
        res = await sigOctokit.rest.repos.getContent({
          owner: SIG_OWNER,
          repo: SIG_REPO,
          path: SIG_PATH,
          ref: SIG_BRANCH,
          headers: { accept: 'application/vnd.github.object+json' },
        });
      } catch (err) {
        if (err && err.status === 404) {
          // 404 means either "file not created yet" (an empty store) or "store
          // unreachable" (bad credential, repo moved), which must fail closed.
          // Tell them apart by checking the branch itself is reachable.
          try {
            await sigOctokit.rest.repos.getBranch({ owner: SIG_OWNER, repo: SIG_REPO, branch: SIG_BRANCH });
          } catch (branchErr) {
            const unreachable = new Error('CLA signatures store is unreachable');
            unreachable.status = 502;
            unreachable.cause = branchErr;
            throw unreachable;
          }
          const absent = new Error('CLA signatures file not found');
          absent.status = 404;
          throw absent;
        }
        throw err;
      }
      const meta = res && res.data;
      if (!meta || meta.type !== 'file' || typeof meta.sha !== 'string' || meta.sha === '' || !Number.isSafeInteger(meta.size) || meta.size < 0) {
        throw new Error('CLA signatures file metadata is malformed');
      }
      if (meta.size > MAX_STORE_BYTES) {
        throw new Error(`CLA signatures file is ${meta.size} bytes, over the ${MAX_STORE_BYTES}-byte limit of the blob API`);
      }
      const blobRes = await sigOctokit.rest.git.getBlob({ owner: SIG_OWNER, repo: SIG_REPO, file_sha: meta.sha });
      const blob = blobRes && blobRes.data;
      if (!blob || blob.sha !== meta.sha || blob.encoding !== 'base64' || typeof blob.content !== 'string') {
        throw new Error('CLA signatures blob could not be read as base64 content');
      }
      const bytes = Buffer.from(blob.content, 'base64');
      if (bytes.length !== meta.size) throw new Error('CLA signatures blob does not have the size the file metadata gives');
      let content;
      try {
        content = new TextDecoder('utf-8', { fatal: true }).decode(bytes);
      } catch (err) {
        throw new Error('CLA signatures file is not valid UTF-8');
      }
      return { sha: meta.sha, records: cla.parseSignaturesFile(content) };
    },
    async putFile({ records, sha, added }) {
      const logins = (added || []).map((r) => r.login).join(', ');
      await sigOctokit.rest.repos.createOrUpdateFileContents({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        path: SIG_PATH,
        branch: SIG_BRANCH,
        message: `cla: record signature for ${logins}`,
        content: Buffer.from(cla.serializeSignatures(records), 'utf8').toString('base64'),
        sha,
      });
    },
  };
}

function openSigApi(getOctokit) {
  const pat = process.env.CLA_SIGNATURES_PAT;
  if (!pat) throw new Error('CLA_SIGNATURES_PAT is not set');
  return makeSigApi(getOctokit(pat));
}

// --- strong read of one pull request (REST) ----------------------------------

// onHead gets the head SHA as soon as the response shows a real one, even
// when the rest of the response turns out malformed, so a failing run still
// marks that commit `error`.
async function readPull(github, owner, repo, number, onHead = () => {}) {
  const res = await github.rest.pulls.get({ owner, repo, pull_number: number });
  const data = res && res.data;
  const head = data && data.head && data.head.sha;
  if (cla.isRealSha(head)) onHead(head);
  if (!data || data.number !== number || !cla.isRealSha(head) || typeof data.state !== 'string') {
    throw new Error(`unexpected response reading pull request #${number}`);
  }
  return {
    number,
    open: data.state === 'open',
    merged: data.merged === true,
    headSha: head,
    author: cla.normalizeActor(data.user),
    body: data.body,
  };
}

// --- live listing of open pull requests (GraphQL) ----------------------------

// GraphQL rejects a document that defines a fragment it does not use, so
// each query appends only the fragments it needs. Comment ids come from
// fullDatabaseId (a BigInt scalar, sent as a decimal string): databaseId is
// an Int and is null for ids past 2^31.
const ACTOR_FRAGMENT = `
fragment ClaActor on Actor { __typename login ... on User { databaseId } ... on Bot { databaseId } }
`;
const COMMENT_FRAGMENT = `
fragment ClaComment on IssueComment { fullDatabaseId url body lastEditedAt author { ...ClaActor } }
`;

const OPEN_PRS_QUERY = `
query ClaOpenPullRequests($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 50, after: $after, orderBy: { field: CREATED_AT, direction: ASC }) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number
        headRefOid
        author { ...ClaActor }
        comments(first: 100) { pageInfo { hasNextPage endCursor } nodes { ...ClaComment } }
      }
    }
  }
}
${ACTOR_FRAGMENT}${COMMENT_FRAGMENT}`;

const PR_COMMENTS_QUERY = `
query ClaPullRequestComments($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      comments(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { ...ClaComment } }
    }
  }
}
${ACTOR_FRAGMENT}${COMMENT_FRAGMENT}`;

function shapeError(what) {
  return new Error(`unexpected GraphQL response shape: ${what}`);
}

// A GraphQL response that carries errors is a failed read, even when it also
// carries data. octokit's graphql() already throws GraphqlResponseError in
// that case; this also covers a client that returns the raw envelope.
async function gql(github, query, vars) {
  const res = await github.graphql(query, vars);
  if (has(res, 'errors') && res.errors !== null && res.errors !== undefined) {
    const err = new Error('GraphQL response carried errors');
    err.data = res.data || res;
    throw err;
  }
  return res;
}

// The cursor of the next page, or null on the last page. A pageInfo without
// a boolean hasNextPage, or with a next page but no new, non-empty
// endCursor, is a failed read: it is never taken as the end of the list.
function nextCursor(pageInfo, what, previous) {
  if (!pageInfo || typeof pageInfo !== 'object' || typeof pageInfo.hasNextPage !== 'boolean') {
    throw shapeError(`${what}.pageInfo.hasNextPage`);
  }
  if (!pageInfo.hasNextPage) return null;
  const cursor = pageInfo.endCursor;
  if (typeof cursor !== 'string' || cursor === '' || cursor === previous) throw shapeError(`${what}.pageInfo.endCursor`);
  return cursor;
}

// A canonical positive decimal string that is a safe integer, or undefined:
// a comment without a usable id can never sign.
function parseCommentId(value) {
  if (typeof value !== 'string' || !/^[1-9][0-9]*$/.test(value)) return undefined;
  const id = Number(value);
  return Number.isSafeInteger(id) ? id : undefined;
}

function normalizeComment(node) {
  if (!node || typeof node !== 'object') return undefined;
  const comment = { id: parseCommentId(node.fullDatabaseId), url: node.url, body: node.body, author: node.author };
  // Keep "no lastEditedAt key" distinguishable from "lastEditedAt: null".
  if (has(node, 'lastEditedAt')) comment.lastEditedAt = node.lastEditedAt;
  return comment;
}

function normalizePullRequest(node) {
  if (!node || !Number.isSafeInteger(node.number) || !cla.isRealSha(node.headRefOid)) throw shapeError('pull request node');
  const comments = node.comments;
  if (!comments || !Array.isArray(comments.nodes)) throw shapeError('pull request comments');
  const cursor = nextCursor(comments.pageInfo, 'pullRequest.comments', null);
  return {
    number: node.number,
    headSha: node.headRefOid,
    author: cla.normalizeActor(node.author),
    comments: comments.nodes.map(normalizeComment).filter(Boolean),
    commentsCursor: cursor,
  };
}

function headsIn(data) {
  const nodes = data && data.repository && data.repository.pullRequests && data.repository.pullRequests.nodes;
  return Array.isArray(nodes) ? nodes.map((n) => n && n.headRefOid).filter(cla.isRealSha) : [];
}

// Lists every open pull request. onHead is called with each head SHA as soon
// as a page shows it, before anything else can fail, so a run that fails
// part-way still knows which commits to mark `error`. Heads in the partial
// data of a failed page are reported too.
async function listOpenPullRequests(github, owner, repo, onHead = () => {}) {
  const prs = [];
  let after = null;
  for (;;) {
    let data;
    try {
      data = await gql(github, OPEN_PRS_QUERY, { owner, name: repo, after });
    } catch (err) {
      for (const sha of headsIn(err && err.data)) onHead(sha);
      throw err;
    }
    for (const sha of headsIn(data)) onHead(sha);
    const conn = data && data.repository && data.repository.pullRequests;
    if (!conn || !Array.isArray(conn.nodes)) throw shapeError('repository.pullRequests');
    for (const node of conn.nodes) prs.push(normalizePullRequest(node));
    const next = nextCursor(conn.pageInfo, 'repository.pullRequests', after);
    if (next === null) break;
    after = next;
  }
  return prs;
}

// Reads every remaining comment page of every listed pull request. Any
// failed or malformed page throws: the run then fails closed as a whole.
async function completeComments(github, owner, repo, openPRs) {
  for (const pr of openPRs) {
    let after = pr.commentsCursor;
    while (after !== null) {
      const data = await gql(github, PR_COMMENTS_QUERY, { owner, name: repo, number: pr.number, after });
      const conn = data && data.repository && data.repository.pullRequest && data.repository.pullRequest.comments;
      if (!conn || !Array.isArray(conn.nodes)) throw shapeError('pullRequest.comments');
      pr.comments.push(...conn.nodes.map(normalizeComment).filter(Boolean));
      after = nextCursor(conn.pageInfo, 'pullRequest.comments', after);
    }
    pr.commentsCursor = null;
  }
}

// --- publishing ----------------------------------------------------------------
//
// GitHub keeps at most 1000 statuses per SHA and context. A run skips a
// write when the latest `cla` status it wrote on the SHA already says the
// same thing, so the limit is only reached by a head that flips state very
// many times. Once a SHA is at the limit, every write to it is rejected,
// `error` included: the run then fails, and the pull request's author has to
// push a new commit (a new head SHA starts from zero).

function isStatusLimit(err) {
  if (!err || err.status !== 422) return false;
  const data = err.response && err.response.data;
  const text = `${err.message || ''} ${(data && data.message) || ''}`;
  return /maximum number of statuses/i.test(text);
}

function statusProblem(sha, err) {
  if (isStatusLimit(err)) return `${sha} has reached GitHub's limit of 1000 statuses; its pull request needs a new commit`;
  return `Unable to publish the CLA status for ${sha}: ${message(err)}`;
}

// The latest `cla` status on the SHA if this workflow wrote it, otherwise
// undefined (none in the first page, or another creator's is the latest).
// Throws on a failed or malformed read.
async function currentStatus(github, owner, repo, sha) {
  const res = await github.rest.repos.listCommitStatusesForRef({ owner, repo, ref: sha, per_page: 100 });
  const data = res && res.data;
  if (!Array.isArray(data)) throw new Error(`unexpected response listing the statuses of ${sha}`);
  const latest = data.find((s) => s && s.context === cla.STATUS_CONTEXT);
  return latest && latest.creator && latest.creator.login === STATUS_CREATOR ? latest : undefined;
}

function sameStatus(current, want) {
  return (
    Boolean(current) &&
    current.state === want.state &&
    current.description === want.description &&
    current.target_url === want.target_url
  );
}

async function writeStatus(github, owner, repo, sha, want) {
  await github.rest.repos.createCommitStatus({
    owner,
    repo,
    sha,
    state: want.state,
    context: cla.STATUS_CONTEXT,
    description: want.description,
    target_url: want.target_url,
  });
}

// Publishes `error` on every SHA of `errors` (Map sha -> description). A
// failed status read only means it writes anyway. Returns the problems with
// the writes that failed.
async function publishErrors(github, owner, repo, errors) {
  const problems = [];
  for (const [sha, description] of errors) {
    if (!cla.isRealSha(sha)) continue;
    const want = { state: 'error', description: cla.truncate(description), target_url: detailsUrl(owner, repo) };
    let current;
    try {
      current = await currentStatus(github, owner, repo, sha);
    } catch (err) {
      current = undefined;
    }
    if (sameStatus(current, want)) continue;
    try {
      await writeStatus(github, owner, repo, sha, want);
    } catch (err) {
      problems.push(statusProblem(sha, err));
    }
  }
  return problems;
}

// --- event ---------------------------------------------------------------------

// Only pull request events run record and reconcile: every pull_request_target
// event, and issue_comment events on a pull request (github.event.issue.
// pull_request is set). The workflow filters the same way with `if:`.
function isPullRequestEvent(context) {
  if (context.eventName === 'pull_request_target') return true;
  const p = context.payload || {};
  return context.eventName === 'issue_comment' && Boolean(p.issue && p.issue.pull_request);
}

// What the event identifies: the triggering PR's number (to strong-read),
// the head SHA the event carries, and the SHAs to recompute from live state
// (that head and, for a push, the head before it). All of them are marked
// `error` if the run fails. None of it is membership or consent.
function eventFacts(context) {
  const p = context.payload || {};
  const facts = { number: undefined, eventHead: undefined, recompute: [] };
  if (context.eventName === 'pull_request_target') {
    const pr = p.pull_request || {};
    if (Number.isSafeInteger(pr.number)) facts.number = pr.number;
    const head = pr.head && pr.head.sha;
    if (cla.isRealSha(head)) {
      facts.eventHead = head;
      facts.recompute.push(head);
    }
    if (p.action === 'synchronize' && cla.isRealSha(p.before)) facts.recompute.push(p.before);
  } else if (isPullRequestEvent(context) && Number.isSafeInteger(p.issue.number)) {
    facts.number = p.issue.number;
  }
  return facts;
}

// --- record job ------------------------------------------------------------------

// Stores the signature the triggering event carries, if the event is the PR
// author's own act of signing (cla.eventConsent). It has no concurrency group,
// so GitHub never cancels it while pending, and it is idempotent: a signature
// already in the store is not written again. If it cannot finish, it marks
// the PR's commits `error` and fails.
async function record({ github, context, core, getOctokit, options = {} }) {
  if (!isPullRequestEvent(context)) {
    core.info('Not a pull request event; nothing to record.');
    return;
  }
  if (!cla.mightSign(context.eventName, context.payload)) {
    core.info('This event cannot sign the CLA; nothing to record.');
    return;
  }
  const { owner, repo } = context.repo;
  const now = options.now || Date.now;
  const facts = eventFacts(context);
  const errorShas = new Set(facts.recompute);
  const fail = async (why) => {
    const description = 'CLA check error: could not record a signature; sign again';
    const problems = await publishErrors(github, owner, repo, new Map([...errorShas].map((sha) => [sha, description])));
    for (const p of problems) core.warning(p);
    const marked = errorShas.size > 0 ? why : `${why} (no commit could be identified to mark)`;
    core.setFailed(problems.length > 0 ? `${marked}; ${problems.join('; ')}` : marked);
  };

  let live;
  try {
    if (facts.number === undefined) throw new Error('the event names no pull request');
    live = await readPull(github, owner, repo, facts.number, (sha) => errorShas.add(sha));
  } catch (err) {
    await fail(`Unable to read the pull request: ${message(err)}`);
    return;
  }

  const { consent, reason } = cla.eventConsent(context.eventName, context.payload, live);
  if (!consent) {
    core.info(`No signature recorded: ${reason}.`);
    return;
  }
  if (cla.isAllowlisted(consent.author)) {
    core.info(`@${consent.author.login} is allowlisted; nothing to record.`);
    return;
  }

  try {
    const entry = cla.buildSignatureRecord({
      author: consent.author,
      repo: `${owner}/${repo}`,
      pullRequest: consent.pullRequest,
      signedAt: new Date(now()).toISOString(),
      evidence: consent.evidence,
      runId: context.runId,
    });
    const sigApi = openSigApi(getOctokit);
    const { appended } = await cla.appendSignatures(sigApi, [entry], { now, ...(options.append || {}) });
    core.info(appended.length > 0 ? `Recorded the CLA signature of @${entry.login}.` : `@${entry.login} was already recorded.`);
  } catch (err) {
    await fail(`Unable to record the CLA signature: ${message(err)}`);
  }
}

// --- reconcile job ---------------------------------------------------------------

// Decides the `cla` status of every open pull request head from live state:
// the store, the GraphQL listing, and a strong read of the triggering PR.
// Event SHAs are only recomputed from that live state. Signing comments
// still on GitHub (durable, unedited, by the author) are recorded here too,
// which is what `recheck` relies on.
//
// All or nothing: if any read or write fails (the store, the listing, the
// strong read, a comment page, a signature write, a status read or a status
// write), or the record job did not succeed, the run publishes `error` on
// every SHA it identified and fails. No head is left green by a run that
// could not finish.
async function reconcile({ github, context, core, getOctokit, options = {} }) {
  if (!isPullRequestEvent(context)) {
    core.info('Not a pull request event; nothing to reconcile.');
    return;
  }
  const { owner, repo } = context.repo;
  const now = options.now || Date.now;
  const facts = eventFacts(context);
  const recordResult = options.recordResult !== undefined ? options.recordResult : process.env.CLA_RECORD_RESULT;

  // Every SHA identified so far: the event head (and the head before a push),
  // every head the listing showed, and the strong read's head. The
  // triggering PR's own heads get a more specific error description.
  const known = new Set(facts.recompute);
  const triggerShas = new Set(facts.eventHead ? [facts.eventHead] : []);
  const addKnown = (sha) => {
    if (cla.isRealSha(sha)) known.add(sha);
  };
  const failAll = async (why, description, triggerDescription = description) => {
    const errors = new Map();
    for (const sha of known) errors.set(sha, triggerShas.has(sha) ? triggerDescription : description);
    const problems = await publishErrors(github, owner, repo, errors);
    for (const p of problems) core.warning(p);
    const marked = known.size > 0 ? why : `${why} (no commit could be identified to mark)`;
    core.setFailed(problems.length > 0 ? `${marked}; ${problems.join('; ')}` : marked);
  };

  try {
    let sigApi;
    let store;
    let storeError;
    try {
      sigApi = openSigApi(getOctokit);
      store = await cla.readStore(sigApi);
    } catch (err) {
      storeError = err;
    }

    let listed;
    let listError;
    try {
      listed = await listOpenPullRequests(github, owner, repo, addKnown);
    } catch (err) {
      listError = err;
    }

    // The strong read comes after the listing, so it is at least as fresh.
    let strong;
    let strongError;
    try {
      if (facts.number === undefined) throw new Error('the event names no pull request');
      strong = await readPull(github, owner, repo, facts.number, (sha) => {
        addKnown(sha);
        triggerShas.add(sha);
      });
    } catch (err) {
      strongError = err;
    }
    const listedTrigger = listed && listed.find((p) => p.number === facts.number);
    if (listedTrigger) triggerShas.add(listedTrigger.headSha);

    if (listError) {
      await failAll(`Unable to list open pull requests: ${message(listError)}`, 'CLA check error: could not list open pull requests; comment recheck to retry');
      return;
    }
    if (storeError) {
      await failAll(`Unable to read the CLA signatures store: ${message(storeError)}`, 'CLA check error: could not read the signatures store; comment recheck to retry');
      return;
    }
    if (strongError) {
      await failAll(`Unable to read the triggering pull request: ${message(strongError)}`, 'CLA check error: could not read the triggering pull request; comment recheck to retry');
      return;
    }

    try {
      await completeComments(github, owner, repo, listed);
    } catch (err) {
      await failAll(`Unable to read every pull request comment: ${message(err)}`, 'CLA check error: could not read pull request comments; comment recheck to retry');
      return;
    }

    let records = store.records;
    const newRecords = cla.collectDurableConsents({
      openPRs: listed,
      records,
      repo: `${owner}/${repo}`,
      signedAt: new Date(now()).toISOString(),
    });
    if (newRecords.length > 0) {
      try {
        ({ records } = await cla.appendSignatures(sigApi, newRecords, { now, ...(options.append || {}) }));
      } catch (err) {
        await failAll(`Unable to record CLA signatures: ${message(err)}`, 'CLA check error: could not record a signature; comment recheck to retry');
        return;
      }
    }

    // Anything but an explicit success (including a missing value) means the
    // record job may have dropped a signature this event carried.
    if (recordResult !== 'success') {
      await failAll(
        `The record job did not succeed (${recordResult || 'no result'}); a signature from this event may be missing`,
        'CLA check error: this run could not finish; comment recheck to retry',
        'CLA check error: could not record a signature; sign again'
      );
      return;
    }

    const membership = cla.buildMembership({ listed, strong });
    const targets = [...facts.recompute, strong.headSha];
    const targetUrl = detailsUrl(owner, repo);
    const decisions = cla.decideStatuses({ membership, targets, records }).map((d) => ({
      sha: d.sha,
      want: { state: d.state, description: d.description, target_url: targetUrl },
    }));

    // Every status read happens before any write.
    const current = new Map();
    try {
      for (const d of decisions) current.set(d.sha, await currentStatus(github, owner, repo, d.sha));
    } catch (err) {
      await failAll(`Unable to read commit statuses: ${message(err)}`, 'CLA check error: could not read commit statuses; comment recheck to retry');
      return;
    }
    for (const d of decisions) {
      if (sameStatus(current.get(d.sha), d.want)) continue;
      try {
        await writeStatus(github, owner, repo, d.sha, d.want);
      } catch (err) {
        await failAll(statusProblem(d.sha, err), 'CLA check error: could not publish every status; comment recheck to retry');
        return;
      }
    }
  } catch (err) {
    await failAll(`CLA reconcile failed: ${err && err.stack ? err.stack : err}`, 'CLA check error: unexpected failure; comment recheck to retry');
  }
}

// --- audit job ---------------------------------------------------------------------

async function ensureViolationLabel(github, owner, repo) {
  try {
    await github.rest.issues.getLabel({ owner, repo, name: cla.VIOLATION_LABEL });
    return;
  } catch (err) {
    if (!(err && err.status === 404)) throw err;
  }
  try {
    await github.rest.issues.createLabel({
      owner,
      repo,
      name: cla.VIOLATION_LABEL,
      color: 'b60205',
      description: 'A pull request was merged without a recorded CLA signature',
    });
  } catch (err) {
    // 422: another run created it in the meantime.
    if (!(err && err.status === 422)) throw err;
  }
}

async function findViolationIssue(github, owner, repo, number) {
  const marker = cla.violationMarker(number);
  const titlePrefix = `CLA violation: PR #${number} `;
  for (let page = 1; ; page += 1) {
    const { data } = await github.rest.issues.listForRepo({ owner, repo, state: 'open', labels: cla.VIOLATION_LABEL, per_page: 100, page });
    if (!Array.isArray(data)) throw new Error('unexpected response listing issues');
    const hit = data.find(
      (i) => i && !i.pull_request && ((typeof i.body === 'string' && i.body.includes(marker)) || (typeof i.title === 'string' && i.title.startsWith(titlePrefix)))
    );
    if (hit) return hit;
    if (data.length < 100) return undefined;
  }
}

// After a merge, checks from live state that the merged PR's author is
// signed or allowlisted. If not, or if that cannot be established (including
// a signatures store with any invalid entry), opens (or reuses) a
// `cla-violation` issue for the PR and fails the job. This is the backstop
// for races the `cla` status cannot rule out.
//
// Two audits of the same merge running at the same moment can each find no
// open issue and both open one. That duplicate is accepted residual risk
// (T3): it only adds a second issue for the same violation.
async function audit({ github, context, core, getOctokit }) {
  const p = context.payload || {};
  const pr = p.pull_request;
  if (context.eventName !== 'pull_request_target' || p.action !== 'closed' || !pr || pr.merged !== true) {
    core.info('Not a merged pull request; nothing to audit.');
    return;
  }
  const { owner, repo } = context.repo;
  const number = pr.number;
  let login = pr.user && typeof pr.user.login === 'string' ? pr.user.login : undefined;
  let verdict;
  let reason;
  try {
    if (!Number.isSafeInteger(number)) throw new Error('the event names no pull request');
    const live = await readPull(github, owner, repo, number);
    if (live.author.login) login = live.author.login;
    if (!live.merged) {
      verdict = 'unknown';
      reason = 'GitHub does not report the pull request as merged';
    } else if (cla.isAllowlisted(live.author)) {
      verdict = 'signed';
    } else if (!live.author.isUser) {
      verdict = 'unsigned';
      reason = 'the author is not a User account that can sign';
    } else {
      const { records } = await cla.readStore(openSigApi(getOctokit));
      verdict = cla.findSignature(records, live.author.id) ? 'signed' : 'unsigned';
      reason = verdict === 'unsigned' ? 'the author has no recorded CLA signature' : undefined;
    }
  } catch (err) {
    verdict = 'unknown';
    reason = `the signature could not be checked: ${message(err)}`;
  }

  if (verdict === 'signed') {
    core.info(`PR #${number} by @${login} was merged with a recorded or allowlisted CLA signature.`);
    return;
  }

  const title = cla.violationTitle(number, login);
  try {
    await ensureViolationLabel(github, owner, repo);
    const existing = await findViolationIssue(github, owner, repo, number);
    if (existing) {
      core.info(`Reusing open issue #${existing.number} for PR #${number}.`);
    } else {
      const body = [
        `Pull request #${number} by @${login || 'unknown'} was merged, but ${reason}.`,
        '',
        'Get the author to sign the CLA and confirm the signature is recorded, or revert the merge. Close this issue once that is done.',
        '',
        cla.violationMarker(number),
      ].join('\n');
      const { data } = await github.rest.issues.create({ owner, repo, title, body, labels: [cla.VIOLATION_LABEL] });
      core.info(`Opened issue #${data && data.number} for PR #${number}.`);
    }
  } catch (err) {
    core.setFailed(`${title}: ${reason}; the cla-violation issue could not be opened: ${message(err)}`);
    return;
  }
  core.setFailed(`${title}: ${reason}`);
}

module.exports = { record, reconcile, audit, eventFacts, isPullRequestEvent, listOpenPullRequests, makeSigApi };
