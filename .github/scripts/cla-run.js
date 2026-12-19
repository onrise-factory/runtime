'use strict';

// Invoked by actions/github-script via script-path. `github`, `context` and `core`
// are ambient in this scope (injected by github-script), not parameters.
// Loaded only from the base repo's default branch — never from the PR head.

const path = require('node:path');
const cla = require(path.join(process.env.GITHUB_WORKSPACE, '.github', 'scripts', 'cla.js'));

const SIG_OWNER = 'onrise-factory';
const SIG_REPO = 'cla-signatures';
const SIG_PATH = 'signatures/v1.0/cla.json';
const SIG_BRANCH = 'main';
const STATUS_CONTEXT = 'cla';

function claUrl(owner, repo) {
  return `https://github.com/${owner}/${repo}/blob/main/CLA.md`;
}

function makeSigApi(sigOctokit) {
  return {
    async getFile() {
      const res = await sigOctokit.rest.repos.getContent({
        owner: SIG_OWNER,
        repo: SIG_REPO,
        path: SIG_PATH,
        ref: SIG_BRANCH,
      });
      const content = Buffer.from(res.data.content, res.data.encoding).toString('utf8');
      return { sha: res.data.sha, records: JSON.parse(content) };
    },
    async putFile({ records, sha }) {
      const content = Buffer.from(JSON.stringify(records, null, 2) + '\n', 'utf8').toString('base64');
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

async function upsertComment(github, context, body) {
  const { owner, repo } = context.repo;
  const issue_number = context.payload.pull_request
    ? context.payload.pull_request.number
    : context.payload.issue.number;
  const { data: comments } = await github.rest.issues.listComments({ owner, repo, issue_number });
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

async function run(github, context, core) {
  const pat = process.env.CLA_SIGNATURES_PAT;
  const { owner, repo } = context.repo;

  const pr = await resolvePullRequest(github, context);
  if (!pr) return; // not a PR comment; nothing to do

  if (!pat) {
    await setStatus(github, context, pr.head.sha, 'error', 'CLA check misconfigured: signatures credential missing');
    core.setFailed('CLA_SIGNATURES_PAT is not set');
    return;
  }

  const { getOctokit } = require('@actions/github');
  const sigOctokit = getOctokit(pat);
  const sigApi = makeSigApi(sigOctokit);

  let signed = false;
  let newRecord;

  if (cla.isAllowlisted(pr.user.login)) {
    signed = true;
  } else {
    let records;
    try {
      records = await cla.loadSignatures(sigApi);
    } catch (err) {
      await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not reach the signatures store');
      core.setFailed('Unable to read CLA signatures store');
      return;
    }

    if (cla.findSignature(records, pr.user.id)) {
      signed = true;
    } else if (context.eventName === 'pull_request_target') {
      const sender = context.payload.sender ? context.payload.sender.login : undefined;
      if (cla.evaluateCheckboxSignature({ prAuthorLogin: pr.user.login, senderLogin: sender, prBody: pr.body })) {
        newRecord = cla.buildSignatureRecord({
          login: pr.user.login,
          id: pr.user.id,
          method: 'checkbox',
          repo: `${owner}/${repo}`,
          pullRequest: pr.number,
          signedAt: new Date().toISOString(),
          evidence: { body: pr.body, url: pr.html_url },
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
        signed = true;
      } catch (err) {
        await setStatus(github, context, pr.head.sha, 'error', 'CLA check could not record the signature');
        core.setFailed('Unable to write CLA signature');
        return;
      }
    }
  }

  await setStatus(
    github,
    context,
    pr.head.sha,
    signed ? 'success' : 'failure',
    signed ? 'CLA signed' : 'CLA not signed — see comment for how to sign'
  );

  if (!signed) {
    await upsertComment(github, context, cla.buildCommentBody({ signed: false, claUrl: claUrl(owner, repo) }));
  } else {
    const { data: comments } = await github.rest.issues.listComments({
      owner,
      repo,
      issue_number: pr.number,
    });
    if (cla.findMarkerComment(comments)) {
      await upsertComment(github, context, cla.buildCommentBody({ signed: true, claUrl: claUrl(owner, repo) }));
    }
  }
}

return run(github, context, core);
