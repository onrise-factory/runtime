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
            // Deliberately not 404: a 404 here (e.g. the repo itself is
            // inaccessible to this PAT) must not be mistaken by
            // cla.loadSignatures for "the signatures file is simply absent".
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

async function listAllComments(github, owner, repo, issue_number) {
  return github.paginate(github.rest.issues.listComments, { owner, repo, issue_number, per_page: 100 });
}

// Idempotent and race-safe like appendSignature: if no marker comment exists
// yet, create one, then re-list — a concurrent run may have created its own
// marker comment in the gap between our check and our create. Whatever the
// final count, keep only the oldest (lowest id) and delete every duplicate,
// then update the oldest with the current body.
async function upsertComment(github, context, body) {
  const { owner, repo } = context.repo;
  const issue_number = context.payload.pull_request
    ? context.payload.pull_request.number
    : context.payload.issue.number;
  let comments = await listAllComments(github, owner, repo, issue_number);
  let markers = cla.findMarkerComments(comments);
  if (markers.length === 0) {
    await github.rest.issues.createComment({ owner, repo, issue_number, body });
    comments = await listAllComments(github, owner, repo, issue_number);
    markers = cla.findMarkerComments(comments);
  }
  const [oldest, ...duplicates] = markers;
  for (const dup of duplicates) {
    await github.rest.issues.deleteComment({ owner, repo, comment_id: dup.id });
  }
  await github.rest.issues.updateComment({ owner, repo, comment_id: oldest.id, body });
}

async function setStatus(github, context, sha, state, description) {
  const { owner, repo } = context.repo;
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

async function resolvePullRequest(github, context) {
  const { owner, repo } = context.repo;
  if (context.eventName === 'pull_request_target') {
    return context.payload.pull_request;
  }
  // issue_comment: only PR comments carry github.event.issue.pull_request.
  if (!context.payload.issue || !context.payload.issue.pull_request) return undefined;
  const { data: pr } = await github.rest.pulls.get({
    owner,
    repo,
    pull_number: context.payload.issue.number,
  });
  return pr;
}

function isAuthorOk(user, records) {
  return cla.isAllowlisted(user.login) || Boolean(cla.findSignature(records, user.id));
}

// The `cla` status context sits on a commit SHA, and more than one open PR
// can share a SHA exactly (e.g. two branches pointing at the same commit).
// Enumerate every open PR in the repo and keep only those whose head.sha is
// exactly this SHA — not "associated with" it by ancestry, which would also
// catch PRs that merely descend from or include this commit.
async function openPRsSharingSha(github, owner, repo, sha) {
  const prs = await github.paginate(github.rest.pulls.list, { owner, repo, state: 'open', per_page: 100 });
  return prs.filter((p) => p.head && p.head.sha === sha);
}

async function run({ github, context, core, getOctokit }) {
  const pat = process.env.CLA_SIGNATURES_PAT;
  const { owner, repo } = context.repo;

  const pr = await resolvePullRequest(github, context);
  if (!pr) return; // not a PR comment; nothing to do

  if (!pat) {
    await setStatus(github, context, pr.head.sha, 'error', 'CLA check misconfigured: signatures credential missing');
    core.setFailed('CLA_SIGNATURES_PAT is not set');
    return;
  }

  const sigOctokit = getOctokit(pat);
  const sigApi = makeSigApi(sigOctokit);

  let records;
  try {
    records = await cla.loadSignatures(sigApi);
  } catch (err) {
    await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not reach the signatures store');
    core.setFailed('Unable to read CLA signatures store');
    return;
  }

  let authorSigned = cla.isAllowlisted(pr.user.login) || Boolean(cla.findSignature(records, pr.user.id));
  let writeFailed = false;

  // Checkbox signing stays event-based: only a real "opened with the box
  // already checked" or "edited unchecked -> checked" transition made by the
  // PR's own author counts. A state check of the box's current position alone
  // cannot prove who ticked it, so this cannot be folded into the fresh-state
  // checks below.
  if (!authorSigned && context.eventName === 'pull_request_target') {
    const sender = context.payload.sender;
    const changes = context.payload.changes;
    const action = context.payload.action;
    const previousBody =
      changes && changes.body && typeof changes.body.from === 'string' ? changes.body.from : undefined;

    if (
      sender &&
      cla.evaluateCheckboxSignature({
        action,
        prAuthorId: pr.user.id,
        senderId: sender.id,
        prBody: pr.body,
        previousBody,
      })
    ) {
      const newRecord = cla.buildSignatureRecord({
        login: pr.user.login,
        id: pr.user.id,
        method: 'checkbox',
        repo: `${owner}/${repo}`,
        pullRequest: pr.number,
        signedAt: new Date().toISOString(),
        evidence:
          action === 'edited'
            ? { body: pr.body, url: pr.html_url, previous_body: previousBody }
            : { body: pr.body, url: pr.html_url },
      });
      try {
        await cla.appendSignature(sigApi, newRecord);
        authorSigned = true;
      } catch (err) {
        writeFailed = true;
      }
    }
  }

  // Comment signing is state-based: on every run, if the author is still not
  // signed, rescan every comment on the PR (not just the one from this
  // event) for one the author themselves posted matching the sentence. This
  // recovers a signature whose own triggering run was dropped or raced away
  // — e.g. GitHub discarding a queued run in favor of a newer one — instead
  // of depending on that one run having actually executed.
  if (!authorSigned && !writeFailed) {
    let comments = [];
    try {
      comments = await listAllComments(github, owner, repo, pr.number);
    } catch (err) {
      comments = [];
    }
    const signingComment = cla.findSigningComment(comments, pr.user.id);
    if (signingComment) {
      const newRecord = cla.buildSignatureRecord({
        login: pr.user.login,
        id: pr.user.id,
        method: 'comment',
        repo: `${owner}/${repo}`,
        pullRequest: pr.number,
        signedAt: new Date().toISOString(),
        evidence: { body: signingComment.body, url: signingComment.html_url },
      });
      try {
        await cla.appendSignature(sigApi, newRecord);
        authorSigned = true;
      } catch (err) {
        writeFailed = true;
      }
    }
  }

  if (writeFailed) {
    await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not record the signature');
    core.setFailed('Unable to write CLA signature');
    return;
  }

  // The status this run publishes always comes from a fresh read of the
  // store, taken after any write just above. That way a run that started
  // earlier but finishes later than another still reports the true current
  // state instead of overwriting it with what it saw when it started.
  let freshRecords;
  try {
    freshRecords = await cla.loadSignatures(sigApi);
  } catch (err) {
    await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not reach the signatures store');
    core.setFailed('Unable to read CLA signatures store');
    return;
  }
  authorSigned = cla.isAllowlisted(pr.user.login) || Boolean(cla.findSignature(freshRecords, pr.user.id));

  let shaPRs;
  try {
    shaPRs = await openPRsSharingSha(github, owner, repo, pr.head.sha);
  } catch (err) {
    await setStatus(
      github,
      context,
      pr.head.sha,
      'error',
      'CLA check could not list pull requests for this commit'
    );
    core.setFailed('Unable to list pull requests sharing this commit');
    return;
  }

  const unsatisfied = shaPRs.filter((p) => !isAuthorOk(p.user, freshRecords));
  const shaSigned = unsatisfied.length === 0;
  const otherBlockingNumbers = unsatisfied.filter((p) => p.number !== pr.number).map((p) => p.number);

  await setStatus(
    github,
    context,
    pr.head.sha,
    shaSigned ? 'success' : 'failure',
    shaSigned ? 'CLA signed' : 'CLA not signed — see comment for how to sign'
  );

  if (!shaSigned) {
    await upsertComment(
      github,
      context,
      authorSigned
        ? cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo), blockingPRs: otherBlockingNumbers })
        : cla.buildCommentBody({ signed: false, claUrl: claUrl(owner, repo) })
    );
  } else {
    const comments = await listAllComments(github, owner, repo, pr.number);
    if (cla.findMarkerComment(comments)) {
      await upsertComment(github, context, cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo) }));
    }
  }
}

module.exports = run;
