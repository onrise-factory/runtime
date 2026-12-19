'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const cla = require('./cla.js');

// --- allowlist ---

test('allowlisted login is signed without checking records', () => {
  assert.equal(cla.isAllowlisted('tkhieu'), true);
  assert.equal(cla.isAllowlisted('dependabot[bot]'), true);
  assert.equal(cla.isAllowlisted('renovate[bot]'), true);
  assert.equal(cla.isAllowlisted('github-actions[bot]'), true);
});

test('non-allowlisted login is not treated as pre-signed', () => {
  assert.equal(cla.isAllowlisted('someone-else'), false);
  assert.equal(cla.isAllowlisted(''), false);
  assert.equal(cla.isAllowlisted(undefined), false);
});

// --- already-signed lookup ---

test('findSignature matches by numeric user id', () => {
  const records = [
    { login: 'alice', id: 111 },
    { login: 'bob', id: 222 },
  ];
  assert.deepEqual(cla.findSignature(records, 222), { login: 'bob', id: 222 });
  assert.deepEqual(cla.findSignature(records, '222'), { login: 'bob', id: 222 });
});

test('findSignature returns undefined when id is absent or records are empty/invalid', () => {
  assert.equal(cla.findSignature([], 1), undefined);
  assert.equal(cla.findSignature([{ login: 'a', id: 1 }], 2), undefined);
  assert.equal(cla.findSignature(undefined, 1), undefined);
  assert.equal(cla.findSignature(null, 1), undefined);
});

// --- checkbox detection in PR body ---

test('hasCheckedBox requires the exact sentence with [x] or [X]', () => {
  assert.equal(
    cla.hasCheckedBox('- [x] I have read the CLA Document and I hereby sign the CLA'),
    true
  );
  assert.equal(
    cla.hasCheckedBox('- [X] I have read the CLA Document and I hereby sign the CLA'),
    true
  );
  assert.equal(
    cla.hasCheckedBox('Some text\n\n- [x] I have read the CLA Document and I hereby sign the CLA\n\nmore'),
    true
  );
});

test('hasCheckedBox matches case-insensitively on the sentence text', () => {
  assert.equal(
    cla.hasCheckedBox('- [x] i have read the cla document and i hereby sign the cla'),
    true
  );
});

test('hasCheckedBox rejects an unchecked box', () => {
  assert.equal(
    cla.hasCheckedBox('- [ ] I have read the CLA Document and I hereby sign the CLA'),
    false
  );
});

test('hasCheckedBox rejects wrong checkbox markers', () => {
  assert.equal(
    cla.hasCheckedBox('- [y] I have read the CLA Document and I hereby sign the CLA'),
    false
  );
  assert.equal(
    cla.hasCheckedBox('[x] I have read the CLA Document and I hereby sign the CLA'),
    false
  );
});

test('hasCheckedBox rejects a checked box with different wording', () => {
  assert.equal(cla.hasCheckedBox('- [x] I agree to the terms'), false);
});

test('hasCheckedBox handles missing/non-string body', () => {
  assert.equal(cla.hasCheckedBox(undefined), false);
  assert.equal(cla.hasCheckedBox(null), false);
  assert.equal(cla.hasCheckedBox(''), false);
});

// --- comment sentence match ---

test('isSentenceComment matches the exact sentence, trimmed, case-insensitive', () => {
  assert.equal(
    cla.isSentenceComment('I have read the CLA Document and I hereby sign the CLA'),
    true
  );
  assert.equal(
    cla.isSentenceComment('  i have read the cla document and i hereby sign the cla  '),
    true
  );
});

test('isSentenceComment rejects partial or extra text', () => {
  assert.equal(
    cla.isSentenceComment('I have read the CLA Document and I hereby sign the CLA, thanks!'),
    false
  );
  assert.equal(cla.isSentenceComment('recheck'), false);
  assert.equal(cla.isSentenceComment(undefined), false);
});

// --- checkbox signing event rule: actor must be the PR author (by numeric id) ---

const CHECKED = '- [x] I have read the CLA Document and I hereby sign the CLA';
const UNCHECKED = '- [ ] I have read the CLA Document and I hereby sign the CLA';

test('evaluateCheckboxSignature: action "opened" succeeds when sender is the author (by id) and box is checked', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'opened', prAuthorId: 42, senderId: 42, prBody: CHECKED }),
    true
  );
});

test('evaluateCheckboxSignature: action "opened" compares numeric ids, not logins, and tolerates string ids', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'opened', prAuthorId: 42, senderId: '42', prBody: CHECKED }),
    true
  );
});

test('evaluateCheckboxSignature fails when a maintainer (different id) ticks the box on open', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'opened', prAuthorId: 42, senderId: 99, prBody: CHECKED }),
    false
  );
});

test('evaluateCheckboxSignature: action "opened" fails when the box is unchecked', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'opened', prAuthorId: 42, senderId: 42, prBody: UNCHECKED }),
    false
  );
});

test('evaluateCheckboxSignature: action "edited" succeeds on a real unchecked -> checked transition by the author', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({
      action: 'edited',
      prAuthorId: 42,
      senderId: 42,
      prBody: CHECKED,
      previousBody: UNCHECKED,
    }),
    true
  );
});

test('evaluateCheckboxSignature: action "edited" fails when a maintainer (not the author) makes the transition', () => {
  // The box went from unchecked to checked, but the person who made this edit
  // is not the PR author — e.g. a maintainer ticking it on the author's behalf.
  assert.equal(
    cla.evaluateCheckboxSignature({
      action: 'edited',
      prAuthorId: 42,
      senderId: 99,
      prBody: CHECKED,
      previousBody: UNCHECKED,
    }),
    false
  );
});

test('evaluateCheckboxSignature: action "edited" fails when the body did not change (no changes.body.from)', () => {
  // Covers the case where a maintainer's earlier (rejected) edit already left
  // the box checked in the PR body. A later edit by the author that does not
  // touch the body text must not be read as a fresh signature.
  assert.equal(
    cla.evaluateCheckboxSignature({
      action: 'edited',
      prAuthorId: 42,
      senderId: 42,
      prBody: CHECKED,
      previousBody: undefined,
    }),
    false
  );
});

test('evaluateCheckboxSignature: action "edited" fails when the box was already checked before this edit', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({
      action: 'edited',
      prAuthorId: 42,
      senderId: 42,
      prBody: CHECKED,
      previousBody: CHECKED,
    }),
    false
  );
});

test('evaluateCheckboxSignature rejects actions other than opened/edited (synchronize, reopened), even with the box checked and sender == author', () => {
  // This is the exploit the fix closes: a maintainer ticks the box (rejected,
  // wrong sender), the box stays checked in the PR body, and the real author
  // later pushes a commit or reopens the PR. Neither action may be read as a
  // signature.
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'synchronize', prAuthorId: 42, senderId: 42, prBody: CHECKED }),
    false
  );
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'reopened', prAuthorId: 42, senderId: 42, prBody: CHECKED }),
    false
  );
});

// --- comment signing event rule: comment author must be the PR author ---

test('evaluateCommentSignature succeeds only when the commenter is the PR author and text matches', () => {
  assert.equal(
    cla.evaluateCommentSignature({
      prAuthorLogin: 'alice',
      commentAuthorLogin: 'alice',
      commentBody: 'I have read the CLA Document and I hereby sign the CLA',
    }),
    true
  );
});

test('evaluateCommentSignature fails when someone other than the PR author comments the sentence', () => {
  assert.equal(
    cla.evaluateCommentSignature({
      prAuthorLogin: 'alice',
      commentAuthorLogin: 'bob',
      commentBody: 'I have read the CLA Document and I hereby sign the CLA',
    }),
    false
  );
});

// --- signature record shape ---

test('buildSignatureRecord captures login, id, method, version, repo, PR, timestamp and evidence', () => {
  const record = cla.buildSignatureRecord({
    login: 'alice',
    id: 42,
    method: 'checkbox',
    repo: 'onrise-factory/runtime',
    pullRequest: 7,
    signedAt: '2026-12-19T00:00:00.000Z',
    evidence: { body: '- [x] ...', url: 'https://github.com/x/y/pull/7' },
  });
  assert.deepEqual(record, {
    login: 'alice',
    id: 42,
    method: 'checkbox',
    cla_version: '1.0',
    repo: 'onrise-factory/runtime',
    pull_request: 7,
    signed_at: '2026-12-19T00:00:00.000Z',
    evidence: { body: '- [x] ...', url: 'https://github.com/x/y/pull/7' },
  });
});

test('buildSignatureRecord accepts method "comment"', () => {
  const record = cla.buildSignatureRecord({
    login: 'bob',
    id: 1,
    method: 'comment',
    repo: 'onrise-factory/runtime',
    pullRequest: 3,
    signedAt: '2026-12-19T00:00:00.000Z',
    evidence: { body: 'I have read the CLA Document and I hereby sign the CLA', url: 'u' },
  });
  assert.equal(record.method, 'comment');
});

// --- bot comment body / marker ---

test('buildCommentBody for unsigned explains both signing methods and carries the hidden marker', () => {
  const body = cla.buildCommentBody({ signed: false, claUrl: 'https://x/CLA.md' });
  assert.match(body, new RegExp(cla.COMMENT_MARKER.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
  assert.match(body, /checkbox/i);
  assert.match(body, /comment/i);
  assert.match(body, /https:\/\/x\/CLA\.md/);
});

test('buildCommentBody for signed is a short confirmation and carries the same marker', () => {
  const body = cla.buildCommentBody({ signed: true, claUrl: 'https://x/CLA.md' });
  assert.match(body, new RegExp(cla.COMMENT_MARKER.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
  assert.match(body, /signed/i);
});

test('findMarkerComment finds the bot comment by hidden marker, authored by the bot identity', () => {
  const comments = [
    { id: 1, user: { login: 'someone-else' }, body: 'unrelated comment' },
    { id: 2, user: { login: cla.BOT_LOGIN }, body: `hello\n${cla.COMMENT_MARKER}\nmore text` },
  ];
  assert.equal(cla.findMarkerComment(comments), comments[1]);
});

test('findMarkerComment returns undefined when no comment carries the marker', () => {
  assert.equal(cla.findMarkerComment([{ id: 1, user: { login: cla.BOT_LOGIN }, body: 'nothing here' }]), undefined);
  assert.equal(cla.findMarkerComment([]), undefined);
});

test('findMarkerComment ignores a marker-shaped comment from a user who is not the bot identity', () => {
  // A user could paste the hidden marker into their own comment; it must never
  // be mistaken for, or let a later update overwrite, the bot's own comment.
  const comments = [{ id: 1, user: { login: 'someone-else' }, body: `spoofed\n${cla.COMMENT_MARKER}` }];
  assert.equal(cla.findMarkerComment(comments), undefined);
});

// --- append-signature retry/create logic (I/O injected, no network) ---

test('appendSignature creates the file when it does not yet exist (404)', async () => {
  const calls = { get: 0, put: 0 };
  const sigApi = {
    async getFile() {
      calls.get += 1;
      const err = new Error('Not Found');
      err.status = 404;
      throw err;
    },
    async putFile({ records }) {
      calls.put += 1;
      assert.deepEqual(records, [{ login: 'alice', id: 1 }]);
      return { success: true };
    },
  };
  const result = await cla.appendSignature(sigApi, { login: 'alice', id: 1 });
  assert.equal(result.success, true);
  assert.equal(calls.get, 1);
  assert.equal(calls.put, 1);
});

test('appendSignature appends to existing records and retries once on a sha conflict (409)', async () => {
  let getCalls = 0;
  let putCalls = 0;
  const sigApi = {
    async getFile() {
      getCalls += 1;
      return { sha: `sha-${getCalls}`, records: [{ login: 'existing', id: 9 }] };
    },
    async putFile({ records, sha }) {
      putCalls += 1;
      if (putCalls === 1) {
        assert.equal(sha, 'sha-1');
        const err = new Error('Conflict');
        err.status = 409;
        throw err;
      }
      assert.equal(sha, 'sha-2');
      assert.deepEqual(records, [
        { login: 'existing', id: 9 },
        { login: 'alice', id: 1 },
      ]);
      return { success: true };
    },
  };
  const result = await cla.appendSignature(sigApi, { login: 'alice', id: 1 });
  assert.equal(result.success, true);
  assert.equal(getCalls, 2);
  assert.equal(putCalls, 2);
});

test('appendSignature gives up after exhausting retries on repeated conflicts', async () => {
  const sigApi = {
    async getFile() {
      return { sha: 'sha', records: [] };
    },
    async putFile() {
      const err = new Error('Conflict');
      err.status = 409;
      throw err;
    },
  };
  await assert.rejects(() => cla.appendSignature(sigApi, { login: 'alice', id: 1 }, { maxRetries: 2 }));
});

// --- fail-closed on unreachable/invalid signatures store ---

test('loadSignatures maps an auth failure to a fail-closed error', async () => {
  const sigApi = {
    async getFile() {
      const err = new Error('Bad credentials');
      err.status = 401;
      throw err;
    },
  };
  await assert.rejects(() => cla.loadSignatures(sigApi), /signatures/i);
});

test('loadSignatures returns an empty list when the file does not exist yet', async () => {
  const sigApi = {
    async getFile() {
      const err = new Error('Not Found');
      err.status = 404;
      throw err;
    },
  };
  const records = await cla.loadSignatures(sigApi);
  assert.deepEqual(records, []);
});

test('loadSignatures returns the parsed records when the file exists', async () => {
  const sigApi = {
    async getFile() {
      return { sha: 'sha', records: [{ login: 'alice', id: 1 }] };
    },
  };
  const records = await cla.loadSignatures(sigApi);
  assert.deepEqual(records, [{ login: 'alice', id: 1 }]);
});

// =====================================================================
// Integration tests for cla-run.js: run({ github, context, core, getOctokit })
// against a fake github/context/core/getOctokit, no network.
// =====================================================================

const run = require('./cla-run.js');

const OWNER = 'onrise-factory';
const REPO = 'runtime';

function encodeStoreContent(value) {
  return Buffer.from(JSON.stringify(value), 'utf8').toString('base64');
}

// `storeState.content` is the signatures-store file payload (object or bare
// array, per the shape under test), or undefined to mean "file does not
// exist". `storeState.branchReachable` (default true) controls whether the
// sig repo's branch GET succeeds, which is how cla-run.js tells a merely
// absent file apart from a wholly unreachable store.
function makeFakeClient({ storeState = {}, siblingPRs = [] } = {}) {
  const branchReachable = storeState.branchReachable !== false;
  const calls = {
    getContent: 0,
    getBranch: 0,
    createOrUpdateFileContents: 0,
    createCommitStatus: [],
    listComments: 0,
    createComment: [],
    updateComment: [],
  };
  let sha = storeState.sha || 'sha-0';

  const client = {
    rest: {
      repos: {
        async getContent() {
          calls.getContent += 1;
          if (storeState.content === undefined) {
            const err = new Error('Not Found');
            err.status = 404;
            throw err;
          }
          return { data: { content: encodeStoreContent(storeState.content), encoding: 'base64', sha } };
        },
        async getBranch() {
          calls.getBranch += 1;
          if (!branchReachable) {
            const err = new Error('Not Found');
            err.status = 404;
            throw err;
          }
          return { data: {} };
        },
        async createOrUpdateFileContents({ content, sha: baseSha }) {
          calls.createOrUpdateFileContents += 1;
          const decoded = JSON.parse(Buffer.from(content, 'base64').toString('utf8'));
          storeState.content = decoded;
          sha = `sha-${calls.createOrUpdateFileContents}`;
          return { data: { content: { sha } } };
        },
        async createCommitStatus(args) {
          calls.createCommitStatus.push(args);
        },
        async listPullRequestsAssociatedWithCommit() {
          return { data: siblingPRs };
        },
      },
      issues: {
        async listComments() {
          calls.listComments += 1;
          return { data: client._comments || [] };
        },
        async createComment(args) {
          calls.createComment.push(args);
        },
        async updateComment(args) {
          calls.updateComment.push(args);
        },
      },
      pulls: {
        async get() {
          return { data: client._pr };
        },
      },
    },
    async paginate(fn, params) {
      const { data } = await fn(params);
      return data;
    },
    _comments: [],
    _pr: undefined,
    _calls: calls,
    _storeState: storeState,
  };
  return client;
}

function makeCore() {
  const failed = [];
  return { setFailed: (msg) => failed.push(msg), _failed: failed };
}

const BASE_REPO_CTX = { owner: OWNER, repo: REPO };

test('run: allowlisted author sets success without touching the store write path', async () => {
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 1,
        user: { login: 'tkhieu', id: 1 },
        body: 'no checkbox here',
        head: { sha: 'sha-pr-1' },
        html_url: 'https://github.com/x/y/pull/1',
      },
      sender: { login: 'tkhieu', id: 1 },
    },
  };
  process.env.CLA_SIGNATURES_PAT = 'test-pat';
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.deepEqual(core._failed, []);
});

test('run: already-signed author (object-shape store) sets success without a new append', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'alice', id: 42, method: 'comment' }] } },
  });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'synchronize',
      pull_request: {
        number: 2,
        user: { login: 'alice', id: 42 },
        body: 'irrelevant',
        head: { sha: 'sha-pr-2' },
        html_url: 'https://github.com/x/y/pull/2',
      },
      sender: { login: 'alice', id: 42 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: checkbox signature on "opened" appends a record and sets success', async () => {
  const client = makeFakeClient({ storeState: { content: [] } }); // bare-array shape
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 3,
        user: { login: 'bob', id: 7 },
        body: CHECKED,
        head: { sha: 'sha-pr-3' },
        html_url: 'https://github.com/x/y/pull/3',
      },
      sender: { login: 'bob', id: 7 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  // Store is always rewritten in the documented {signedContributors: [...]} shape,
  // even though it was read here as a bare array.
  assert.ok(Array.isArray(client._storeState.content.signedContributors));
  assert.equal(client._storeState.content.signedContributors.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.equal(core._failed.length, 0);
});

test('run: checkbox signature on a real "edited" transition appends a record and sets success', async () => {
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'edited',
      pull_request: {
        number: 4,
        user: { login: 'carol', id: 8 },
        body: CHECKED,
        head: { sha: 'sha-pr-4' },
        html_url: 'https://github.com/x/y/pull/4',
      },
      sender: { login: 'carol', id: 8 },
      changes: { body: { from: UNCHECKED } },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: a maintainer ticking the box is rejected — failure status, no signature written', async () => {
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'edited',
      pull_request: {
        number: 5,
        user: { login: 'dave', id: 9 },
        body: CHECKED,
        head: { sha: 'sha-pr-5' },
        html_url: 'https://github.com/x/y/pull/5',
      },
      sender: { login: 'maintainer', id: 999 }, // not the PR author
      changes: { body: { from: UNCHECKED } },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
  assert.equal(client._calls.createComment.length, 1);
  assert.match(client._calls.createComment[0].body, /checkbox/i);
});

test('run: a later unrelated event by the real author does not retroactively accept a maintainer-set checkbox', async () => {
  // Box is checked in pr.body (left there by the maintainer's edit above),
  // but this "synchronize" event (e.g. the author pushing a commit) must not
  // read the already-checked box as a fresh signature.
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'synchronize',
      pull_request: {
        number: 6,
        user: { login: 'dave', id: 9 },
        body: CHECKED,
        head: { sha: 'sha-pr-6' },
        html_url: 'https://github.com/x/y/pull/6',
      },
      sender: { login: 'dave', id: 9 }, // the real author, this time
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

test('run: comment signature from the PR author appends a record and sets success', async () => {
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } } });
  client._pr = {
    number: 7,
    user: { login: 'erin', id: 10 },
    body: 'no checkbox',
    head: { sha: 'sha-pr-7' },
    html_url: 'https://github.com/x/y/pull/7',
  };
  const core = makeCore();
  const context = {
    eventName: 'issue_comment',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'created',
      issue: { number: 7, pull_request: { url: 'https://api.github.com/.../pulls/7' } },
      comment: {
        user: { login: 'erin' },
        body: 'I have read the CLA Document and I hereby sign the CLA',
        html_url: 'https://github.com/x/y/pull/7#issuecomment-1',
      },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: store file absent (404 + reachable branch) is treated as empty, not an error', async () => {
  const client = makeFakeClient({ storeState: { content: undefined, branchReachable: true } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 8,
        user: { login: 'frank', id: 11 },
        body: CHECKED,
        head: { sha: 'sha-pr-8' },
        html_url: 'https://github.com/x/y/pull/8',
      },
      sender: { login: 'frank', id: 11 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  // Called once by the initial loadSignatures and again by appendSignature's
  // own fresh getFile() before writing.
  assert.equal(client._calls.getBranch, 2);
  assert.equal(client._calls.createOrUpdateFileContents, 1); // signed from an empty store
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.deepEqual(core._failed, []);
});

test('run: store unreachable (404 + unreachable branch) fails closed with an error status', async () => {
  const client = makeFakeClient({ storeState: { content: undefined, branchReachable: false } });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 9,
        user: { login: 'grace', id: 12 },
        body: CHECKED,
        head: { sha: 'sha-pr-9' },
        html_url: 'https://github.com/x/y/pull/9',
      },
      sender: { login: 'grace', id: 12 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'error');
  assert.equal(core._failed.length, 1);
});

test('run: an unsigned sibling PR sharing the same head SHA fails the status even when this PR is signed', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    siblingPRs: [
      { number: 50, state: 'open', user: { login: 'other-author', id: 777 } }, // not allowlisted, not signed
    ],
  });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 10,
        user: { login: 'henry', id: 13 },
        body: CHECKED,
        head: { sha: 'shared-sha' },
        html_url: 'https://github.com/x/y/pull/10',
      },
      sender: { login: 'henry', id: 13 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  // This PR's own author did sign, so the signature is still recorded...
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  // ...but the shared-SHA status fails because the sibling PR's author has not.
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

test('run: a sibling PR sharing the same head SHA whose author is allowlisted or already signed lets the status succeed', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'other-author', id: 777 }] } },
    siblingPRs: [{ number: 51, state: 'open', user: { login: 'other-author', id: 777 } }],
  });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 11,
        user: { login: 'iris', id: 14 },
        body: CHECKED,
        head: { sha: 'shared-sha-2' },
        html_url: 'https://github.com/x/y/pull/11',
      },
      sender: { login: 'iris', id: 14 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});
