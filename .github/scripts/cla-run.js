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
  return github.paginate(github.rest.issues.listComments, { owner, repo, issue_number });
}

async function upsertComment(github, context, body) {
  const { owner, repo } = context.repo;
  const issue_number = context.payload.pull_request
    ? context.payload.pull_request.number
    : context.payload.issue.number;
  const comments = await listAllComments(github, owner, repo, issue_number);
  const existing = cla.findMarkerComment(comments);
  if (existing) {
    await github.rest.issues.updateComment({ owner, repo, comment_id: existing.id, body });
  } else {
    await github.rest.issues.createComment({ owner, repo, issue_number, body });
  }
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
// can share a SHA (e.g. two branches pointing at the same commit). Only the
// PRs this repo still has open on that SHA matter.
async function openPRsSharingSha(github, owner, repo, sha, currentPrNumber) {
  const { data } = await github.rest.repos.listPullRequestsAssociatedWithCommit({
    owner,
    repo,
    commit_sha: sha,
  });
  return data.filter((p) => p.state === 'open' && p.number !== currentPrNumber);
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
  let newRecord;

  if (!authorSigned) {
    if (context.eventName === 'pull_request_target') {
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
        newRecord = cla.buildSignatureRecord({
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
      }
    } else if (context.eventName === 'issue_comment') {
      const comment = context.payload.comment;
      if (
        cla.evaluateCommentSignature({
          prAuthorLogin: pr.user.login,
          commentAuthorLogin: comment.user.login,
          commentBody: comment.body,
        })
      ) {
        newRecord = cla.buildSignatureRecord({
          login: pr.user.login,
          id: pr.user.id,
          method: 'comment',
          repo: `${owner}/${repo}`,
          pullRequest: pr.number,
          signedAt: new Date().toISOString(),
          evidence: { body: comment.body, url: comment.html_url },
        });
      }
    }

    if (newRecord) {
      try {
        await cla.appendSignature(sigApi, newRecord);
        records = [...records, newRecord];
        authorSigned = true;
      } catch (err) {
        await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not record the signature');
        core.setFailed('Unable to write CLA signature');
        return;
      }
    }
  }

  let shaSigned = authorSigned;
  if (shaSigned) {
    let siblings;
    try {
      siblings = await openPRsSharingSha(github, owner, repo, pr.head.sha, pr.number);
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
    shaSigned = siblings.every((p) => isAuthorOk(p.user, records));
  }

  await setStatus(
    github,
    context,
    pr.head.sha,
    shaSigned ? 'success' : 'failure',
    shaSigned ? 'CLA signed' : 'CLA not signed — see comment for how to sign'
  );

  if (!authorSigned) {
    await upsertComment(github, context, cla.buildCommentBody({ signed: false, claUrl: claUrl(owner, repo) }));
  } else {
    const comments = await listAllComments(github, owner, repo, pr.number);
    if (cla.findMarkerComment(comments)) {
      await upsertComment(github, context, cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo) }));
    }
  }
}

module.exports = run;
