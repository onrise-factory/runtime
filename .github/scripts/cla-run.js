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

function claUrl(owner, repo) {
  return `https://github.com/${owner}/${repo}/blob/main/CLA.md`;
}

// --- signatures store --------------------------------------------------------

function makeSigApi(sigOctokit) {
  return {
    async getFile() {
      let res;
      try {
        res = await sigOctokit.rest.repos.getContent({ owner: SIG_OWNER, repo: SIG_REPO, path: SIG_PATH, ref: SIG_BRANCH });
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
      const data = res && res.data;
      if (!data || typeof data.content !== 'string' || data.encoding !== 'base64' || !data.sha) {
        throw new Error('CLA signatures file could not be read as base64 content');
      }
      const content = Buffer.from(data.content, 'base64').toString('utf8');
      return { sha: data.sha, records: cla.parseSignaturesFile(content) };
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

async function readPull(github, owner, repo, number) {
  const { data } = await github.rest.pulls.get({ owner, repo, pull_number: number });
  if (!data || data.number !== number || !data.head || !cla.isRealSha(data.head.sha) || typeof data.state !== 'string') {
    throw new Error(`unexpected response reading pull request #${number}`);
  }
  return {
    number,
    open: data.state === 'open',
    merged: data.merged === true,
    headSha: data.head.sha,
    author: cla.normalizeActor(data.user),
    body: data.body,
  };
}

// --- live listing of open pull requests (GraphQL) ----------------------------

// GraphQL rejects a document that defines a fragment it does not use, so
// each query appends only the fragments it needs.
const ACTOR_FRAGMENT = `
fragment ClaActor on Actor { __typename login ... on User { databaseId } ... on Bot { databaseId } }
`;
const COMMENT_FRAGMENT = `
fragment ClaComment on IssueComment { databaseId url body lastEditedAt viewerDidAuthor author { ...ClaActor } }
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

function normalizeComment(node) {
  if (!node || typeof node !== 'object') return undefined;
  const comment = { id: node.databaseId, url: node.url, body: node.body, viewerDidAuthor: node.viewerDidAuthor, author: node.author };
  // Keep "no lastEditedAt key" distinguishable from "lastEditedAt: null".
  if (has(node, 'lastEditedAt')) comment.lastEditedAt = node.lastEditedAt;
  return comment;
}

function normalizePullRequest(node) {
  if (!node || !Number.isSafeInteger(node.number) || !cla.isRealSha(node.headRefOid)) throw shapeError('pull request node');
  const comments = node.comments;
  if (!comments || !comments.pageInfo || !Array.isArray(comments.nodes)) throw shapeError('pull request comments');
  return {
    number: node.number,
    headSha: node.headRefOid,
    author: cla.normalizeActor(node.author),
    comments: comments.nodes.map(normalizeComment).filter(Boolean),
    commentsComplete: !comments.pageInfo.hasNextPage,
    commentsCursor: comments.pageInfo.endCursor,
    commentsError: false,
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
    if (!conn || !conn.pageInfo || !Array.isArray(conn.nodes)) throw shapeError('repository.pullRequests');
    for (const node of conn.nodes) prs.push(normalizePullRequest(node));
    if (!conn.pageInfo.hasNextPage) break;
    after = conn.pageInfo.endCursor;
  }
  return prs;
}

async function fetchRemainingComments(github, owner, repo, pr) {
  let after = pr.commentsCursor;
  while (!pr.commentsComplete) {
    const data = await gql(github, PR_COMMENTS_QUERY, { owner, name: repo, number: pr.number, after });
    const conn = data && data.repository && data.repository.pullRequest && data.repository.pullRequest.comments;
    if (!conn || !conn.pageInfo || !Array.isArray(conn.nodes)) throw shapeError('pullRequest.comments');
    pr.comments.push(...conn.nodes.map(normalizeComment).filter(Boolean));
    pr.commentsComplete = !conn.pageInfo.hasNextPage;
    after = conn.pageInfo.endCursor;
  }
}

// Reads every remaining comment page (signing comments, and the bot's own
// marker comment). A failed read marks that PR's comments as unreadable,
// which fails its unsigned author's SHAs closed with an error.
async function completeComments(github, owner, repo, openPRs, core) {
  for (const pr of openPRs) {
    if (pr.commentsComplete) continue;
    try {
      await fetchRemainingComments(github, owner, repo, pr);
    } catch (err) {
      pr.commentsError = true;
      core.warning(`Unable to read all comments of #${pr.number}: ${message(err)}`);
    }
  }
}

// --- publishing ----------------------------------------------------------------

// Skips the write when the latest `cla` status on the SHA already says the
// same thing (GitHub caps a SHA at 1000 statuses per context, and every run
// revisits every open head). A failed read only means it writes anyway.
async function publishStatus(github, owner, repo, sha, state, description) {
  let current;
  try {
    const { data } = await github.rest.repos.listCommitStatusesForRef({ owner, repo, ref: sha, per_page: 100 });
    current = Array.isArray(data) ? data.find((s) => s && s.context === cla.STATUS_CONTEXT) : undefined;
  } catch (err) {
    current = undefined;
  }
  if (
    current &&
    current.state === state &&
    current.description === description &&
    current.creator &&
    current.creator.login === STATUS_CREATOR
  ) {
    return false;
  }
  await github.rest.repos.createCommitStatus({
    owner,
    repo,
    sha,
    state,
    context: cla.STATUS_CONTEXT,
    description,
    target_url: claUrl(owner, repo),
  });
  return true;
}

async function publishErrors(github, owner, repo, shas, description, core) {
  for (const sha of shas) {
    if (!cla.isRealSha(sha)) continue;
    try {
      await publishStatus(github, owner, repo, sha, 'error', description);
    } catch (err) {
      core.warning(`Unable to publish error status for ${sha}: ${message(err)}`);
    }
  }
}

async function syncComment(github, owner, repo, pr, want) {
  const [oldest, ...duplicates] = cla.findMarkerComments(pr.comments);
  if (!oldest) {
    if (want.create) await github.rest.issues.createComment({ owner, repo, issue_number: pr.number, body: want.body });
    return;
  }
  for (const dup of duplicates) {
    try {
      await github.rest.issues.deleteComment({ owner, repo, comment_id: dup.id });
    } catch (err) {
      if (!(err && err.status === 404)) throw err;
    }
  }
  if (oldest.body !== want.body) {
    await github.rest.issues.updateComment({ owner, repo, comment_id: oldest.id, body: want.body });
  }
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
// the head SHA the event carries (to mark `error` if the run fails), and
// SHAs to recompute from live state. None of it is membership or consent.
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
  const errorShas = new Set(facts.eventHead ? [facts.eventHead] : []);
  const fail = async (description, why) => {
    await publishErrors(github, owner, repo, [...errorShas], description, core);
    core.setFailed(errorShas.size > 0 ? why : `${why} (no commit could be identified to mark)`);
  };

  let live;
  try {
    if (facts.number === undefined) throw new Error('the event names no pull request');
    live = await readPull(github, owner, repo, facts.number);
    errorShas.add(live.headSha);
  } catch (err) {
    await fail('CLA check error: could not record a signature; sign again', `Unable to read the pull request: ${message(err)}`);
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

  const entry = cla.buildSignatureRecord({
    author: consent.author,
    method: consent.method,
    repo: `${owner}/${repo}`,
    pullRequest: consent.pullRequest,
    signedAt: new Date(now()).toISOString(),
    evidence: consent.evidence,
  });
  try {
    const sigApi = openSigApi(getOctokit);
    const { appended } = await cla.appendSignatures(sigApi, [entry], { now, ...(options.append || {}) });
    core.info(appended.length > 0 ? `Recorded the CLA signature of @${entry.login}.` : `@${entry.login} was already recorded.`);
  } catch (err) {
    await fail('CLA check error: could not record a signature; sign again', `Unable to record the CLA signature: ${message(err)}`);
  }
}

// --- reconcile job ---------------------------------------------------------------

// Decides the `cla` status of every open pull request head from live state:
// the store, the GraphQL listing, and a strong read of the triggering PR.
// Event SHAs are only recomputed from that live state. Signing comments
// still on GitHub (durable, unedited, by the author) are recorded here too,
// which is what `recheck` relies on.
async function reconcile({ github, context, core, getOctokit, options = {} }) {
  if (!isPullRequestEvent(context)) {
    core.info('Not a pull request event; nothing to reconcile.');
    return;
  }
  const { owner, repo } = context.repo;
  const now = options.now || Date.now;
  const facts = eventFacts(context);
  const recordResult = options.recordResult !== undefined ? options.recordResult : process.env.CLA_RECORD_RESULT;
  // Anything but an explicit success (including a missing value) means the
  // record job may have dropped a signature this event carried.
  const recordFailed = recordResult !== 'success';
  const known = new Set(facts.eventHead ? [facts.eventHead] : []);
  const failClosed = async (description, why) => {
    await publishErrors(github, owner, repo, [...known], description, core);
    core.setFailed(known.size > 0 ? why : `${why} (no commit could be identified to mark)`);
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
      listed = await listOpenPullRequests(github, owner, repo, (sha) => known.add(sha));
    } catch (err) {
      listError = err;
    }

    // The strong read comes after the listing, so it is at least as fresh.
    let strong;
    let strongError;
    try {
      if (facts.number === undefined) throw new Error('the event names no pull request');
      strong = await readPull(github, owner, repo, facts.number);
      known.add(strong.headSha);
    } catch (err) {
      strongError = err;
    }

    if (listError) {
      await failClosed(
        'CLA check error: could not list open pull requests; comment recheck to retry',
        `Unable to list open pull requests: ${message(listError)}`
      );
      return;
    }
    if (storeError) {
      await failClosed(
        'CLA check error: could not read the signatures store; comment recheck to retry',
        `Unable to read the CLA signatures store: ${message(storeError)}`
      );
      return;
    }

    let jobFailed = false;
    let records = store.records;
    await completeComments(github, owner, repo, listed, core);

    const { newRecords, unreadableAuthorIds } = cla.collectDurableConsents({
      openPRs: listed,
      records,
      repo: `${owner}/${repo}`,
      signedAt: new Date(now()).toISOString(),
    });
    if (unreadableAuthorIds.size > 0) jobFailed = true;
    const unrecordedAuthorIds = new Set();
    if (newRecords.length > 0) {
      try {
        ({ records } = await cla.appendSignatures(sigApi, newRecords, { now, ...(options.append || {}) }));
      } catch (err) {
        for (const r of newRecords) unrecordedAuthorIds.add(r.id);
        core.warning(`Unable to record CLA signatures: ${message(err)}`);
        jobFailed = true;
      }
    }

    // Commits of the triggering PR that must read `error` this run.
    const listedTrigger = listed.find((p) => p.number === facts.number);
    const triggerShas = [facts.eventHead, listedTrigger && listedTrigger.headSha, strong && strong.headSha].filter(cla.isRealSha);
    const forceErrorShas = new Map();
    if (strongError) {
      core.warning(`Unable to read the triggering pull request: ${message(strongError)}`);
      for (const sha of triggerShas) forceErrorShas.set(sha, 'CLA check error: could not read this pull request; comment recheck to retry');
      jobFailed = true;
    }
    if (recordFailed) {
      core.warning(`The record job did not succeed (${recordResult || 'no result'}); a signature from this event may be missing.`);
      for (const sha of triggerShas) forceErrorShas.set(sha, 'CLA check error: could not record a signature; sign again');
      if (strong && strong.author.isUser) unrecordedAuthorIds.add(strong.author.id);
      jobFailed = true;
    }

    const membership = cla.buildMembership({ listed, strong });
    const targets = [...facts.recompute, ...(strong ? [strong.headSha] : [])];
    const decisions = cla.decideStatuses({ membership, targets, records, unreadableAuthorIds, unrecordedAuthorIds, forceErrorShas });
    for (const decision of decisions) {
      try {
        await publishStatus(github, owner, repo, decision.sha, decision.state, decision.description);
      } catch (err) {
        jobFailed = true;
        core.warning(`Unable to publish CLA status for ${decision.sha}: ${message(err)}`);
        if (decision.state !== 'error') {
          await publishErrors(github, owner, repo, [decision.sha], 'CLA check error: could not publish this status; comment recheck to retry', core);
        }
      }
    }

    // The bot comment is advice only; the status above is what gates merging.
    const byNumber = new Map(listed.map((p) => [p.number, p]));
    for (const decision of decisions) {
      for (const member of decision.members) {
        const pr = member.listed ? byNumber.get(member.number) : undefined;
        if (!pr || pr.commentsError || pr.headSha !== decision.sha) continue;
        const want = cla.desiredComment(pr, decision, records, claUrl(owner, repo));
        if (!want) continue;
        try {
          await syncComment(github, owner, repo, pr, want);
        } catch (err) {
          core.warning(`Unable to update the CLA comment on #${pr.number}: ${message(err)}`);
        }
      }
    }

    if (jobFailed) core.setFailed('The CLA reconcile could not establish every status; see the warnings above');
  } catch (err) {
    await failClosed('CLA check error: unexpected failure; comment recheck to retry', `CLA reconcile failed: ${err && err.stack ? err.stack : err}`);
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
// signed or allowlisted. If not, or if that cannot be established, opens (or
// reuses) a `cla-violation` issue for the PR and fails the job. This is the
// backstop for races the `cla` status cannot rule out.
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

module.exports = { record, reconcile, audit, eventFacts, isPullRequestEvent, listOpenPullRequests };
