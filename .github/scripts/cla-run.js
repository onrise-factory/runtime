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

// Computes the CLA decision for one commit SHA: whether every open PR whose
// head is exactly this SHA has a signed (or allowlisted) author. Always does
// a fresh signatures-store read and a fresh open-PR enumeration — this is
// what makes it safe to use as the computeDecision callback for
// cla.decideThenPublish's reconcile loop, and what lets a later call in that
// loop pick up a sibling PR opened after an earlier call's enumeration.
//
// forcePR, when given, is folded into the enumerated PR list by number if
// the listing does not (yet) include it — e.g. right after "opened", the
// pulls.list API may not be consistent yet. Without this, an empty or
// incomplete listing could make an unsigned author's own PR look signed by
// default just because the listing omitted it.
async function decideForSha(github, sigApi, owner, repo, sha, forcePR) {
  const freshRecords = await cla.loadSignatures(sigApi);
  let shaPRs = await openPRsSharingSha(github, owner, repo, sha);
  if (forcePR && !shaPRs.some((p) => p.number === forcePR.number)) {
    shaPRs = [...shaPRs, { number: forcePR.number, user: forcePR.user, head: forcePR.head }];
  }
  const unsatisfied = shaPRs.filter((p) => !isAuthorOk(p.user, freshRecords));
  const shaSigned = unsatisfied.length === 0;
  return {
    sha,
    shaSigned,
    state: shaSigned ? 'success' : 'failure',
    description: shaSigned ? 'CLA signed' : 'CLA not signed — see comment for how to sign',
    unsatisfiedNumbers: unsatisfied.map((p) => p.number).sort((a, b) => a - b),
    prs: shaPRs,
    freshRecords,
  };
}

// Applies one decision's bot-comment rule to a single PR: if the SHA is not
// fully signed, explain (to this PR's author) either how to sign or, if
// they already have, which other PR is still blocking; if it is signed,
// update an existing marker comment to the plain confirmation (never create
// one just to say "signed" to a PR nobody has asked about).
async function publishCommentForPR(github, owner, repo, pr, decision) {
  if (!decision.shaSigned) {
    const authorSigned = isAuthorOk(pr.user, decision.freshRecords);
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

// The single publish step every decision (the main PR's own head SHA, or a
// previous head SHA being reconciled) goes through: set the commit status,
// then apply the comment rule to every PR the caller wants commented on.
async function publishDecision(github, owner, repo, decision, commentPRs) {
  await setStatus(github, owner, repo, decision.sha, decision.state, decision.description);
  for (const pr of commentPRs) {
    await publishCommentForPR(github, owner, repo, pr, decision);
  }
}

function isRealSha(sha) {
  return typeof sha === 'string' && sha.length > 0 && !/^0+$/.test(sha);
}

async function run({ github, context, core, getOctokit }) {
  const pat = process.env.CLA_SIGNATURES_PAT;
  const { owner, repo } = context.repo;

  const pr = await resolvePullRequest(github, context);
  if (!pr) return; // not a PR comment; nothing to do

  if (!pat) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check misconfigured: signatures credential missing');
    core.setFailed('CLA_SIGNATURES_PAT is not set');
    return;
  }

  const sigOctokit = getOctokit(pat);
  const sigApi = makeSigApi(sigOctokit);

  let records;
  try {
    records = await cla.loadSignatures(sigApi);
  } catch (err) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not reach the signatures store');
    core.setFailed('Unable to read CLA signatures store');
    return;
  }

  let authorSigned = isAuthorOk(pr.user, records);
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
    let comments;
    try {
      comments = await listAllComments(github, owner, repo, pr.number);
    } catch (err) {
      // Unlike the status-publication reads below, this failure is not
      // retried by a reconcile loop — it happens before any decision is
      // published. Treating it as "no comments" would risk publishing a
      // failure status for an author who in fact already signed by comment.
      // Fail closed instead.
      await setStatus(github, owner, repo, pr.head.sha, 'error', "CLA check could not list this pull request's comments");
      core.setFailed('Unable to list pull request comments for the CLA signature scan');
      return;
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
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not record the signature');
    core.setFailed('Unable to write CLA signature');
    return;
  }

  // Decide, publish and reconcile for this PR's current head SHA. Every
  // publication from here on goes through cla.decideThenPublish, so a run
  // that computed its first decision from a since-superseded snapshot
  // republishes once its own post-publish fresh re-read catches up (see the
  // proof sketch on decideThenPublish itself).
  try {
    await cla.decideThenPublish(
      () => decideForSha(github, sigApi, owner, repo, pr.head.sha, pr),
      (decision) => publishDecision(github, owner, repo, decision, [pr]),
      {
        onNonConvergence: () => {
          core.warning(
            `CLA status for ${owner}/${repo}#${pr.number} (${pr.head.sha}) did not converge after retries; published the latest decision`
          );
        },
      }
    );
  } catch (err) {
    await setStatus(github, owner, repo, pr.head.sha, 'error', 'CLA check could not finish evaluating this pull request');
    core.setFailed(`Unable to decide CLA status: ${err && err.message}`);
    return;
  }

  // On a synchronize push, the PR's head SHA moves on, but the SHA it just
  // left behind may still be shared by sibling PRs that haven't pushed of
  // their own accord. No event of theirs ever re-decides that old SHA, so a
  // signer whose own PR already moved off it could otherwise be stuck red
  // forever. Redo the decision for the previous head SHA too, for whichever
  // open PRs still have it as their own head.
  if (context.eventName === 'pull_request_target' && context.payload.action === 'synchronize') {
    const before = context.payload.before;
    if (isRealSha(before) && before !== pr.head.sha) {
      try {
        await cla.decideThenPublish(
          () => decideForSha(github, sigApi, owner, repo, before),
          (decision) => publishDecision(github, owner, repo, decision, decision.prs),
          {
            onNonConvergence: () => {
              core.warning(
                `CLA status for ${owner}/${repo} previous head ${before} did not converge after retries; published the latest decision`
              );
            },
          }
        );
      } catch (err) {
        // The main decision for the PR's current head already published
        // successfully above; this secondary reconcile for a SHA the
        // triggering PR no longer even points at is best-effort.
        core.warning(`Unable to reconcile CLA status for previous head ${before}: ${err && err.message}`);
      }
    }
  }
}

module.exports = run;
