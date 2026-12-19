'use strict';

// Exports run({ github, context, core, getOctokit }), invoked from the
// workflow's inline github-script `script:` via a relative require (resolved
// against the job's cwd, which actions/checkout sets to GITHUB_WORKSPACE).
// `github`, `context`, `core` and `getOctokit` are github-script's injected
// globals, passed in explicitly rather than referenced ambiently, so this
// module stays requirable from plain Node (tests) and from the action.
// Loaded only from the base repo's default branch — never from the PR head.

const path = require('node:path');
const cla = require(path.join(__dirname, 'cla.js'));

const SIG_OWNER = 'onrise-factory';
const SIG_REPO = 'cla-signatures';
const SIG_PATH = 'signatures/v1.0/cla.json';
const SIG_BRANCH = 'main';
const STATUS_CONTEXT = 'cla';
const LOCK_REF = 'heads/cla-lock';

// Read fresh on every call (not hoisted to a module-level const) only so
// tests can exercise contention/timeout without waiting the full real
// durations; the workflow never sets these env vars, so production always
// uses the defaults below.
function lockTiming() {
  return {
    staleMs: Number(process.env.CLA_LOCK_STALE_MS) || 120000,
    maxWaitMs: Number(process.env.CLA_LOCK_MAX_WAIT_MS) || 90000,
    retryDelayMs: Number(process.env.CLA_LOCK_RETRY_DELAY_MS) || 3000,
  };
}

function claUrl(owner, repo) {
  return `https://github.com/${owner}/${repo}/blob/main/CLA.md`;
}

// The store has held two shapes in the wild: a bare array (the format a
// different tool, CLA Assistant Lite, wrote before this workflow existed)
// and the documented { signedContributors: [...] } object. Accept both on
// read; always write the documented object shape.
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
  throw new Error('CLA signatures file has an unrecognized shape (expected an array or {signedContributors: []})');
}

function makeSigApi(sigOctokit) {
  return {
    async getFile() {
      let res;
      try {
        res = await sigOctokit.rest.repos.getContent({
          owner: SIG_OWNER,
          repo: SIG_REPO,
          path: SIG_PATH,
          ref: SIG_BRANCH,
        });
      } catch (err) {
        if (err && err.status === 404) {
          // A 404 here means either "the file doesn't exist yet" (fine, start
          // from an empty list) or "the whole store is unreachable" (bad PAT,
          // repo renamed/deleted — must fail closed). Tell them apart by
          // confirming the repo/branch itself is reachable before treating
          // this as file-absent.
          try {
            await sigOctokit.rest.repos.getBranch({ owner: SIG_OWNER, repo: SIG_REPO, branch: SIG_BRANCH });
          } catch (branchErr) {
            const wrapped = new Error('CLA signatures store is unreachable');
            wrapped.status = 502;
            wrapped.cause = branchErr;
            throw wrapped;
          }
          const absent = new Error('CLA signatures file not found');
          absent.status = 404;
          throw absent;
        }
        throw err;
      }
      const content = Buffer.from(res.data.content, res.data.encoding).toString('utf8');
      return { sha: res.data.sha, records: parseSignaturesFile(content) };
    },
    async putFile({ records, sha }) {
      const body = JSON.stringify({ signedContributors: records }, null, 2) + '\n';
      const content = Buffer.from(body, 'utf8').toString('base64');
      return sigOctokit.rest.repos.createOrUpdateFileContents({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        path: SIG_PATH,
        branch: SIG_BRANCH,
        message: `cla: record signature for ${records[records.length - 1].login}`,
        content,
        sha,
      });
    },
  };
}

// cla-lock: a mutex implemented as a git ref in the signatures repo, created
// via the git refs API — creation fails 422 if the ref already exists, which
// is how contention is detected. The lock ref points at a commit (parented
// on the signatures branch tip, same tree, no file changes) whose message
// carries the acquired-at timestamp and run id, so a held lock's age and
// owner can be read back without a companion file.
function makeLockApi(sigOctokit) {
  return {
    async createLock(message) {
      const { data: branchRef } = await sigOctokit.rest.git.getRef({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        ref: `heads/${SIG_BRANCH}`,
      });
      const branchSha = branchRef.object.sha;
      const { data: branchCommit } = await sigOctokit.rest.git.getCommit({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        commit_sha: branchSha,
      });
      const { data: commit } = await sigOctokit.rest.git.createCommit({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        message,
        tree: branchCommit.tree.sha,
        parents: [branchSha],
      });
      await sigOctokit.rest.git.createRef({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        ref: `refs/${LOCK_REF}`,
        sha: commit.sha,
      });
      return commit.sha;
    },
    async readLock() {
      let ref;
      try {
        ({ data: ref } = await sigOctokit.rest.git.getRef({ owner: SIG_OWNER, repo: SIG_REPO, ref: LOCK_REF }));
      } catch (err) {
        if (err && err.status === 404) return undefined;
        throw err;
      }
      const { data: commit } = await sigOctokit.rest.git.getCommit({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        commit_sha: ref.object.sha,
      });
      const parsed = cla.parseLockMessage(commit.message);
      return { sha: ref.object.sha, acquiredAt: parsed && parsed.acquiredAt, runId: parsed && parsed.runId };
    },
    async deleteLock() {
      await sigOctokit.rest.git.deleteRef({ owner: SIG_OWNER, repo: SIG_REPO, ref: LOCK_REF });
    },
    sleep(ms) {
      return new Promise((resolve) => setTimeout(resolve, ms));
    },
  };
}

async function listAllComments(github, owner, repo, issue_number) {
  return github.paginate(github.rest.issues.listComments, { owner, repo, issue_number, per_page: 100 });
}

async function listOpenPRs(github, owner, repo) {
  return github.paginate(github.rest.pulls.list, { owner, repo, state: 'open', per_page: 100 });
}

// Idempotent and race-safe like appendSignature: if no marker comment exists
// yet, create one, then re-list — a concurrent run may have created its own
// marker comment in the gap between our check and our create. Whatever the
// final count, keep only the oldest (lowest id) and delete every duplicate,
// then update the oldest with the current body.
async function upsertComment(github, owner, repo, issue_number, body) {
  let comments = await listAllComments(github, owner, repo, issue_number);
  let markers = cla.findMarkerComments(comments);
  if (markers.length === 0) {
    await github.rest.issues.createComment({ owner, repo, issue_number, body });
    comments = await listAllComments(github, owner, repo, issue_number);
    markers = cla.findMarkerComments(comments);
  }
  const [oldest, ...duplicates] = markers;
  for (const dup of duplicates) {
    try {
      await github.rest.issues.deleteComment({ owner, repo, comment_id: dup.id });
    } catch (err) {
      // A concurrent run may have deleted this same duplicate in the gap
      // between our listing and this delete. That outcome — the duplicate
      // gone — is exactly what we wanted, so a 404 here is success, not a
      // failure to propagate.
      if (!(err && err.status === 404)) throw err;
    }
  }
  await github.rest.issues.updateComment({ owner, repo, comment_id: oldest.id, body });
}

async function setStatus(github, owner, repo, sha, state, description) {
  await github.rest.repos.createCommitStatus({
    owner,
    repo,
    sha,
    state,
    context: STATUS_CONTEXT,
    description,
    target_url: claUrl(owner, repo),
  });
}

function triggeringPRNumber(context) {
  if (context.eventName === 'pull_request_target') {
    return context.payload.pull_request && context.payload.pull_request.number;
  }
  // issue_comment: only PR comments carry github.event.issue.pull_request.
  if (context.payload.issue && context.payload.issue.pull_request) {
    return context.payload.issue.number;
  }
  return undefined;
}

// Always the live PR (pulls.get), never the event's own snapshot — the
// snapshot is used only as signing evidence (resolveSignatureFromEvent
// below). Publishing against a live fetch is what keeps a delayed or
// out-of-order event from ever targeting a SHA the PR has since moved off
// (reviewer item 7).
async function resolvePullRequest(github, context) {
  const { owner, repo } = context.repo;
  const number = triggeringPRNumber(context);
  if (number === undefined) return undefined;
  const { data: pr } = await github.rest.pulls.get({ owner, repo, pull_number: number });
  return pr;
}

// Checkbox signing stays event-based: only a real "opened with the box
// already checked" or "edited unchecked -> checked" transition made by the
// PR's own author counts. A state check of the box's current position alone
// cannot prove who ticked it. The PR body/previous body come from the
// event's own snapshot (that transition is exactly what the event payload
// records); the author id comes from the live-fetched PR.
function checkboxSignatureFromEvent(context, pr, owner, repo) {
  if (context.eventName !== 'pull_request_target') return undefined;
  const sender = context.payload.sender;
  const changes = context.payload.changes;
  const action = context.payload.action;
  const eventPr = context.payload.pull_request;
  const prBody = eventPr && eventPr.body;
  const previousBody =
    changes && changes.body && typeof changes.body.from === 'string' ? changes.body.from : undefined;

  if (
    !sender ||
    !cla.evaluateCheckboxSignature({ action, prAuthorId: pr.user.id, senderId: sender.id, prBody, previousBody })
  ) {
    return undefined;
  }
  return cla.buildSignatureRecord({
    login: pr.user.login,
    id: pr.user.id,
    method: 'checkbox',
    repo: `${owner}/${repo}`,
    pullRequest: pr.number,
    signedAt: new Date().toISOString(),
    evidence:
      action === 'edited'
        ? { body: prBody, url: pr.html_url, previous_body: previousBody }
        : { body: prBody, url: pr.html_url },
  });
}

// Comment signing trusts only this event's own authenticated payload — see
// cla.evaluateCommentSignature for why the historical-comment scan was
// removed entirely.
function commentSignatureFromEvent(context, pr, owner, repo) {
  if (context.eventName !== 'issue_comment' || context.payload.action !== 'created') return undefined;
  const comment = context.payload.comment;
  if (!comment) return undefined;
  if (
    !cla.evaluateCommentSignature({
      commentUserId: comment.user && comment.user.id,
      commentBody: comment.body,
      authorId: pr.user.id,
    })
  ) {
    return undefined;
  }
  return cla.buildSignatureRecord({
    login: pr.user.login,
    id: pr.user.id,
    method: 'comment',
    repo: `${owner}/${repo}`,
    pullRequest: pr.number,
    signedAt: new Date().toISOString(),
    evidence: { body: comment.body, url: comment.html_url },
  });
}

// Applies one decision's bot-comment rule to a single PR: if the SHA is not
// fully signed, explain (to this PR's author) either how to sign or, if
// they already have, which other PR is still blocking; if it is signed,
// update an existing marker comment to the plain confirmation (never create
// one just to say "signed" to a PR nobody has asked about).
async function publishCommentForPR(github, owner, repo, pr, decision, records) {
  if (!decision.shaSigned) {
    const authorSigned = cla.isAuthorOk(pr.user, records);
    const blockingPRs = decision.unsatisfiedNumbers.filter((n) => n !== pr.number);
    await upsertComment(
      github,
      owner,
      repo,
      pr.number,
      authorSigned
        ? cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo), blockingPRs })
        : cla.buildCommentBody({ signed: false, claUrl: claUrl(owner, repo) })
    );
    return;
  }
  const comments = await listAllComments(github, owner, repo, pr.number);
  if (cla.findMarkerComment(comments)) {
    await upsertComment(github, owner, repo, pr.number, cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo) }));
  }
}

async function publishDecision(github, owner, repo, decision, commentPRs, records) {
  await setStatus(github, owner, repo, decision.sha, decision.state, decision.description);
  for (const pr of commentPRs) {
    await publishCommentForPR(github, owner, repo, pr, decision, records);
  }
}

// Everything that reads the signatures store, decides, and publishes runs
// here, inside the cla-lock mutex (see run() below). Because the lock
// serializes every run that could write a signature or publish a status,
// the single fresh reads taken here (signatures store, then open-PR list)
// are always complete relative to every other run touching the same SHA —
// there is no reconcile loop, and no window for a stale decision to be the
// last write (reviewer item 6).
async function runLocked({ github, context, core, owner, repo, pr, sigApi }) {
  let records;
  try {
    records = await cla.loadSignatures(sigApi);
  } catch (err) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not reach the signatures store');
    core.setFailed('Unable to read CLA signatures store');
    return;
  }

  let signerId;
  if (!cla.isAuthorOk(pr.user, records)) {
    const newRecord =
      checkboxSignatureFromEvent(context, pr, owner, repo) || commentSignatureFromEvent(context, pr, owner, repo);
    if (newRecord) {
      try {
        await cla.appendSignature(sigApi, newRecord);
        records = [...records, newRecord];
        signerId = newRecord.id;
      } catch (err) {
        await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not record the signature');
        core.setFailed('Unable to write CLA signature');
        return;
      }
    }
  }

  let openPRs;
  try {
    openPRs = await listOpenPRs(github, owner, repo);
  } catch (err) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not list open pull requests');
    core.setFailed(`Unable to list open pull requests: ${err && err.message}`);
    return;
  }
  openPRs = cla.ensureInOpenPRs(openPRs, pr);

  const before =
    context.eventName === 'pull_request_target' && context.payload.action === 'synchronize'
      ? context.payload.before
      : undefined;

  const targets = cla.buildTargetShas({ headSha: pr.head.sha, beforeSha: before, signerId, openPRs });

  let publishFailed = false;
  for (const sha of targets) {
    const decision = cla.decideForSha(sha, openPRs, records);
    if (!decision) continue; // no open PR has this SHA as its own head: publish nothing
    try {
      await publishDecision(github, owner, repo, decision, decision.prs, records);
    } catch (err) {
      publishFailed = true;
      core.warning(`Unable to publish CLA status for ${sha}: ${err && err.message}`);
      try {
        await setStatus(github, owner, repo, sha, 'error', 'CLA check could not finish publishing this status');
      } catch (statusErr) {
        core.warning(`Unable to publish error status for ${sha}: ${statusErr && statusErr.message}`);
      }
    }
  }
  if (publishFailed) {
    core.setFailed('Unable to publish one or more CLA statuses');
  }
}

async function run({ github, context, core, getOctokit }) {
  const pat = process.env.CLA_SIGNATURES_PAT;
  const { owner, repo } = context.repo;

  const pr = await resolvePullRequest(github, context);
  if (!pr) return; // not a PR event; nothing to do

  if (!pat) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check misconfigured: signatures credential missing');
    core.setFailed('CLA_SIGNATURES_PAT is not set');
    return;
  }

  const sigOctokit = getOctokit(pat);
  const sigApi = makeSigApi(sigOctokit);
  const lockApi = makeLockApi(sigOctokit);
  const runId = `${process.env.GITHUB_RUN_ID || 'local'}-${process.env.GITHUB_RUN_ATTEMPT || '1'}`;

  let lock;
  try {
    lock = await cla.acquireLock(lockApi, { runId, ...lockTiming() });
  } catch (err) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check busy, comment recheck');
    core.setFailed(`Unable to acquire CLA lock: ${err && err.message}`);
    return;
  }

  try {
    await runLocked({ github, context, core, owner, repo, pr, sigApi });
  } finally {
    try {
      await cla.releaseLock(lockApi);
    } catch (err) {
      core.warning(`Unable to release CLA lock (run id ${lock.runId}): ${err && err.message}`);
    }
  }
}

module.exports = run;
