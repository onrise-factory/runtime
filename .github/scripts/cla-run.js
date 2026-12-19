'use strict';

// Exports run({ github, context, core, getOctokit }), invoked from the
// workflow's inline github-script `script:` via a relative require (resolved
// against the job's cwd, which actions/checkout sets to GITHUB_WORKSPACE).
// `github`, `context`, `core` and `getOctokit` are github-script's injected
// globals, passed in explicitly so this module also loads from plain Node in
// tests. Loaded only from the base repo's default branch, never the PR head.
//
// Each run is a full reconcile from live state (see cla.js). The triggering
// event never decides consent or success; it can only name extra SHAs to
// look at and SHAs to mark `error` if the run cannot finish.

const path = require('node:path');
const cla = require(path.join(__dirname, 'cla.js'));

const SIG_OWNER = 'onrise-factory';
const SIG_REPO = 'cla-signatures';
const SIG_PATH = 'signatures/v1.0/cla.json';
const SIG_BRANCH = 'main';
const STATUS_CREATOR = 'github-actions[bot]';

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

// --- live pull request state (GraphQL) ---------------------------------------

// GraphQL rejects a document that defines a fragment it does not use, so
// each query appends only the fragments it needs.
const ACTOR_FRAGMENT = `
fragment ClaActor on Actor { __typename login ... on User { databaseId } ... on Bot { databaseId } }
`;
const COMMENT_FRAGMENT = `
fragment ClaComment on IssueComment { databaseId url body lastEditedAt viewerDidAuthor author { ...ClaActor } }
`;

// One query returns, per open PR, its live head SHA together with its author,
// body, body edit history and first page of comments, so a PR's head and the
// evidence read with it always come from the same response.
const OPEN_PRS_QUERY = `
query ClaOpenPullRequests($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 50, after: $after, orderBy: { field: CREATED_AT, direction: ASC }) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number
        url
        headRefOid
        body
        lastEditedAt
        author { ...ClaActor }
        editor { ...ClaActor }
        userContentEdits(first: 100) { totalCount pageInfo { hasNextPage endCursor } nodes { editor { ...ClaActor } } }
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

const PR_EDITS_QUERY = `
query ClaPullRequestEdits($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      userContentEdits(first: 100, after: $after) { totalCount pageInfo { hasNextPage endCursor } nodes { editor { ...ClaActor } } }
    }
  }
}
${ACTOR_FRAGMENT}`;

function shapeError(what) {
  return new Error(`unexpected GraphQL response shape: ${what}`);
}

function normalizeComment(node) {
  if (!node) return undefined;
  return {
    id: node.databaseId,
    url: node.url,
    body: node.body,
    lastEditedAt: node.lastEditedAt,
    viewerDidAuthor: node.viewerDidAuthor,
    author: node.author,
  };
}

function normalizePullRequest(node) {
  if (!node || typeof node.number !== 'number' || typeof node.headRefOid !== 'string') {
    throw shapeError('pull request node');
  }
  const edits = node.userContentEdits;
  const comments = node.comments;
  if (!edits || !edits.pageInfo || !Array.isArray(edits.nodes) || !comments || !comments.pageInfo || !Array.isArray(comments.nodes)) {
    throw shapeError('pull request connections');
  }
  return {
    number: node.number,
    url: node.url,
    headSha: node.headRefOid,
    body: node.body,
    lastEditedAt: node.lastEditedAt,
    author: cla.normalizeActor(node.author),
    lastEditor: node.editor,
    bodyEdits: {
      totalCount: edits.totalCount,
      editors: edits.nodes.map((n) => (n ? n.editor : null)),
      complete: !edits.pageInfo.hasNextPage,
      cursor: edits.pageInfo.endCursor,
    },
    comments: comments.nodes.map(normalizeComment).filter(Boolean),
    commentsComplete: !comments.pageInfo.hasNextPage,
    commentsCursor: comments.pageInfo.endCursor,
    commentsError: false,
    evidenceError: false,
  };
}

async function listOpenPullRequests(github, owner, repo) {
  const prs = [];
  let after = null;
  for (;;) {
    const data = await github.graphql(OPEN_PRS_QUERY, { owner, name: repo, after });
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
    const data = await github.graphql(PR_COMMENTS_QUERY, { owner, name: repo, number: pr.number, after });
    const conn = data && data.repository && data.repository.pullRequest && data.repository.pullRequest.comments;
    if (!conn || !conn.pageInfo || !Array.isArray(conn.nodes)) throw shapeError('pullRequest.comments');
    pr.comments.push(...conn.nodes.map(normalizeComment).filter(Boolean));
    pr.commentsComplete = !conn.pageInfo.hasNextPage;
    after = conn.pageInfo.endCursor;
  }
}

async function fetchRemainingEdits(github, owner, repo, pr) {
  let after = pr.bodyEdits.cursor;
  const editors = pr.bodyEdits.editors.slice();
  for (;;) {
    const data = await github.graphql(PR_EDITS_QUERY, { owner, name: repo, number: pr.number, after });
    const conn = data && data.repository && data.repository.pullRequest && data.repository.pullRequest.userContentEdits;
    if (!conn || !conn.pageInfo || !Array.isArray(conn.nodes)) throw shapeError('pullRequest.userContentEdits');
    editors.push(...conn.nodes.map((n) => (n ? n.editor : null)));
    if (!conn.pageInfo.hasNextPage) {
      pr.bodyEdits = { totalCount: conn.totalCount, editors, complete: true, cursor: conn.pageInfo.endCursor };
      return;
    }
    after = conn.pageInfo.endCursor;
  }
}

// Reads whatever the first listing page did not include: every remaining
// comment page (signing comments, and the bot's own marker comment), and for
// authors who still need evidence, the rest of the body edit history. A
// failed read marks that PR's evidence as unreadable, which fails its SHA
// closed with an error.
async function completeEvidence(github, owner, repo, openPRs, records, core) {
  for (const pr of openPRs) {
    const needsEvidence = pr.author.isUser && !cla.isAuthorSigned(pr.author, records);
    if (!pr.commentsComplete) {
      try {
        await fetchRemainingComments(github, owner, repo, pr);
      } catch (err) {
        pr.commentsError = true;
        if (needsEvidence) pr.evidenceError = true;
        core.warning(`Unable to read all comments of #${pr.number}: ${err && err.message}`);
      }
    }
    if (needsEvidence && !pr.bodyEdits.complete) {
      try {
        await fetchRemainingEdits(github, owner, repo, pr);
      } catch (err) {
        pr.evidenceError = true;
        core.warning(`Unable to read the description history of #${pr.number}: ${err && err.message}`);
      }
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
    try {
      await publishStatus(github, owner, repo, sha, 'error', description);
    } catch (err) {
      core.warning(`Unable to publish error status for ${sha}: ${err && err.message}`);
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

// What the triggering event may contribute. Never consent and never success:
//   errorShas: SHAs to mark `error` if the run cannot finish (the event's head);
//   extraShas: SHAs to re-decide besides the live heads (before / left SHA);
//   member:    the PR at the event's head, counted there if the live list
//              does not show it yet (can only make that SHA stricter).
function eventInfo(context) {
  const none = { errorShas: [], extraShas: [], member: undefined };
  if (context.eventName !== 'pull_request_target') return none;
  const payload = context.payload || {};
  const pr = payload.pull_request;
  const head = pr && pr.head && pr.head.sha;
  if (!pr || !cla.isRealSha(head)) return none;
  const extraShas = [];
  if (payload.action === 'synchronize' && cla.isRealSha(payload.before)) extraShas.push(payload.before);
  if (payload.action === 'closed') extraShas.push(head);
  const member =
    payload.action === 'closed' ? undefined : { number: pr.number, headSha: head, author: cla.normalizeActor(pr.user) };
  return { errorShas: [head], extraShas, member };
}

// --- run -----------------------------------------------------------------------

async function run({ github, context, core, getOctokit, options = {} }) {
  const { owner, repo } = context.repo;
  const now = options.now || Date.now;
  const event = eventInfo(context);
  const knownShas = new Set(event.errorShas);
  const failClosed = async (description, message) => {
    await publishErrors(github, owner, repo, [...knownShas], description, core);
    core.setFailed(message);
  };

  try {
    let sigApi;
    let store;
    let storeError;
    try {
      const pat = process.env.CLA_SIGNATURES_PAT;
      if (!pat) throw new Error('CLA_SIGNATURES_PAT is not set');
      sigApi = makeSigApi(getOctokit(pat));
      store = await cla.readStore(sigApi);
    } catch (err) {
      storeError = err;
    }

    let openPRs;
    try {
      openPRs = await listOpenPullRequests(github, owner, repo);
    } catch (err) {
      await failClosed(
        'CLA check error: could not list open pull requests; comment recheck to retry',
        `Unable to list open pull requests: ${err && err.message}`
      );
      return;
    }
    for (const pr of openPRs) if (cla.isRealSha(pr.headSha)) knownShas.add(pr.headSha);

    if (storeError) {
      await failClosed(
        'CLA check error: could not read the signatures store; comment recheck to retry',
        `Unable to read the CLA signatures store: ${storeError && storeError.message}`
      );
      return;
    }

    let records = store.records;
    await completeEvidence(github, owner, repo, openPRs, records, core);

    let jobFailed = false;
    const { newRecords, unreadableAuthorIds } = cla.collectNewConsents({
      openPRs,
      records,
      repo: `${owner}/${repo}`,
      signedAt: new Date(now()).toISOString(),
    });
    const unrecordedAuthorIds = new Set();
    if (newRecords.length > 0) {
      try {
        ({ records } = await cla.appendSignatures(sigApi, newRecords, { now, ...(options.append || {}) }));
      } catch (err) {
        for (const r of newRecords) unrecordedAuthorIds.add(r.id);
        core.warning(`Unable to record CLA signatures: ${err && err.message}`);
        jobFailed = true;
      }
    }
    if (unreadableAuthorIds.size > 0) jobFailed = true;

    const decisions = cla.decideStatuses({ openPRs, records, event, unreadableAuthorIds, unrecordedAuthorIds });
    for (const decision of decisions) {
      try {
        await publishStatus(github, owner, repo, decision.sha, decision.state, decision.description);
      } catch (err) {
        jobFailed = true;
        core.warning(`Unable to publish CLA status for ${decision.sha}: ${err && err.message}`);
        if (decision.state !== 'error') {
          await publishErrors(github, owner, repo, [decision.sha], 'CLA check error: could not publish this status', core);
        }
      }
    }

    // The bot comment is advice only; the status above is what gates merging.
    const byNumber = new Map(openPRs.map((p) => [p.number, p]));
    for (const decision of decisions) {
      for (const member of decision.members) {
        const pr = member.live ? byNumber.get(member.number) : undefined;
        if (!pr || pr.commentsError || pr.headSha !== decision.sha) continue;
        const want = cla.desiredComment(pr, decision, records, claUrl(owner, repo));
        if (!want) continue;
        try {
          await syncComment(github, owner, repo, pr, want);
        } catch (err) {
          core.warning(`Unable to update the CLA comment on #${pr.number}: ${err && err.message}`);
        }
      }
    }

    if (jobFailed) core.setFailed('The CLA reconcile could not establish every status; see the warnings above');
  } catch (err) {
    await failClosed(
      'CLA check error: unexpected failure; comment recheck to retry',
      `CLA reconcile failed: ${err && err.stack ? err.stack : err}`
    );
  }
}

module.exports = run;
module.exports.eventInfo = eventInfo;
