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

// --- comment signing is state-based: scan all comments by numeric author id ---

test('findSigningComment finds a comment by the author (numeric id) matching the sentence', () => {
  const comments = [
    { user: { id: 99, login: 'someone-else' }, body: 'unrelated' },
    { user: { id: 42, login: 'alice' }, body: 'I have read the CLA Document and I hereby sign the CLA' },
  ];
  assert.equal(cla.findSigningComment(comments, 42), comments[1]);
});

test('findSigningComment compares numeric ids, not logins — a login collision does not match', () => {
  const comments = [{ user: { id: 99, login: 'alice' }, body: 'I have read the CLA Document and I hereby sign the CLA' }];
  assert.equal(cla.findSigningComment(comments, 42), undefined);
});

test('findSigningComment tolerates string ids and trims/case-folds the body', () => {
  const comments = [{ user: { id: '42' }, body: '  i have read the cla document and i hereby sign the cla  ' }];
  assert.equal(cla.findSigningComment(comments, 42), comments[0]);
});

test('findSigningComment returns undefined when no comment matches', () => {
  assert.equal(cla.findSigningComment([], 42), undefined);
  assert.equal(cla.findSigningComment([{ user: { id: 42 }, body: 'not the sentence' }], 42), undefined);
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

test('findMarkerComments returns every bot marker comment, oldest (lowest id) first', () => {
  const comments = [
    { id: 20, user: { login: cla.BOT_LOGIN }, body: `newer\n${cla.COMMENT_MARKER}` },
    { id: 5, user: { login: cla.BOT_LOGIN }, body: `oldest\n${cla.COMMENT_MARKER}` },
    { id: 10, user: { login: 'someone-else' }, body: `not the bot\n${cla.COMMENT_MARKER}` },
  ];
  const result = cla.findMarkerComments(comments);
  assert.deepEqual(result.map((c) => c.id), [5, 20]);
});

test('findMarkerComments returns an empty array when there is no marker comment', () => {
  assert.deepEqual(cla.findMarkerComments([]), []);
});

// --- buildCommentBody: signed but blocked by another open PR sharing the head SHA ---

test('buildCommentBody names the blocking PR when the author is signed but another PR shares the head SHA unsigned', () => {
  const body = cla.buildCommentBody({ signed: true, claUrl: 'https://x/CLA.md', blockingPRs: [50] });
  assert.match(body, /#50/);
  assert.doesNotMatch(body, /tick/i);
  assert.match(body, new RegExp(cla.COMMENT_MARKER.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
});

test('buildCommentBody with no blockingPRs keeps the plain signed confirmation', () => {
  const body = cla.buildCommentBody({ signed: true, claUrl: 'https://x/CLA.md' });
  assert.doesNotMatch(body, /#/);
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

test('appendSignature stops without writing when the same id already exists on the first read (duplicate race)', async () => {
  const calls = { get: 0, put: 0 };
  const sigApi = {
    async getFile() {
      calls.get += 1;
      return { sha: 'sha-1', records: [{ login: 'alice', id: 1 }] };
    },
    async putFile() {
      calls.put += 1;
      throw new Error('must not be called');
    },
  };
  const result = await cla.appendSignature(sigApi, { login: 'alice', id: 1 });
  assert.equal(result.alreadySigned, true);
  assert.equal(calls.get, 1);
  assert.equal(calls.put, 0);
});

test('appendSignature stops without writing when a concurrent writer lands the same id between the 409 and the retry', async () => {
  // Two writers race: this one gets a 409 on its first put, and by the time
  // it re-reads for the retry, the *other* writer's record for the same id
  // is already in the file. The retry must detect that and stop, not append
  // a second record for the same author.
  let getCalls = 0;
  let putCalls = 0;
  const sigApi = {
    async getFile() {
      getCalls += 1;
      if (getCalls === 1) {
        return { sha: 'sha-1', records: [] };
      }
      return { sha: 'sha-2', records: [{ login: 'alice', id: 1 }] };
    },
    async putFile() {
      putCalls += 1;
      const err = new Error('Conflict');
      err.status = 409;
      throw err;
    },
  };
  const result = await cla.appendSignature(sigApi, { login: 'alice', id: 1 });
  assert.equal(result.alreadySigned, true);
  assert.equal(getCalls, 2);
  assert.equal(putCalls, 1);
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
function makeFakeClient({ storeState = {}, openPRs = [] } = {}) {
  const branchReachable = storeState.branchReachable !== false;
  const calls = {
    getContent: 0,
    getBranch: 0,
    createOrUpdateFileContents: 0,
    createCommitStatus: [],
    listComments: 0,
    pullsList: 0,
    createComment: [],
    updateComment: [],
    deleteComment: [],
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
      },
      issues: {
        async listComments({ page = 1, per_page = 100 } = {}) {
          calls.listComments += 1;
          const all = client._comments || [];
          const start = (page - 1) * per_page;
          return { data: all.slice(start, start + per_page) };
        },
        async createComment(args) {
          calls.createComment.push(args);
          const nextId = Math.max(0, ...(client._comments || []).map((c) => c.id)) + 1;
          client._comments = [...(client._comments || []), { id: nextId, user: { login: 'github-actions[bot]' }, body: args.body }];
        },
        async updateComment(args) {
          calls.updateComment.push(args);
          client._comments = (client._comments || []).map((c) =>
            c.id === args.comment_id ? { ...c, body: args.body } : c
          );
        },
        async deleteComment(args) {
          calls.deleteComment.push(args);
          client._comments = (client._comments || []).filter((c) => c.id !== args.comment_id);
        },
      },
      pulls: {
        async get() {
          return { data: client._pr };
        },
        async list({ page = 1, per_page = 100 } = {}) {
          calls.pullsList += 1;
          const all = client._openPRs || openPRs;
          const start = (page - 1) * per_page;
          return { data: all.slice(start, start + per_page) };
        },
      },
    },
    async paginate(fn, params) {
      let page = 1;
      const perPage = (params && params.per_page) || 100;
      let all = [];
      for (;;) {
        const { data } = await fn({ ...params, page, per_page: perPage });
        all = all.concat(data);
        if (data.length < perPage) break;
        page += 1;
      }
      return all;
    },
    _comments: [],
    _pr: undefined,
    _openPRs: openPRs,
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
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 1, state: 'open', user: { login: 'tkhieu', id: 1 }, head: { sha: 'sha-pr-1' } }],
  });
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
    openPRs: [{ number: 2, state: 'open', user: { login: 'alice', id: 42 }, head: { sha: 'sha-pr-2' } }],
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
  const client = makeFakeClient({
    storeState: { content: [] }, // bare-array shape
    openPRs: [{ number: 3, state: 'open', user: { login: 'bob', id: 7 }, head: { sha: 'sha-pr-3' } }],
  });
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
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 4, state: 'open', user: { login: 'carol', id: 8 }, head: { sha: 'sha-pr-4' } }],
  });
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
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 5, state: 'open', user: { login: 'dave', id: 9 }, head: { sha: 'sha-pr-5' } }],
  });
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
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 6, state: 'open', user: { login: 'dave', id: 9 }, head: { sha: 'sha-pr-6' } }],
  });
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
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 7, state: 'open', user: { login: 'erin', id: 10 }, head: { sha: 'sha-pr-7' } }],
  });
  client._pr = {
    number: 7,
    user: { login: 'erin', id: 10 },
    body: 'no checkbox',
    head: { sha: 'sha-pr-7' },
    html_url: 'https://github.com/x/y/pull/7',
  };
  // The state-based comment scan re-lists every comment rather than trusting
  // the event payload, so the signing comment must actually be present here.
  client._comments = [
    {
      id: 1,
      user: { login: 'erin', id: 10 },
      body: 'I have read the CLA Document and I hereby sign the CLA',
      html_url: 'https://github.com/x/y/pull/7#issuecomment-1',
    },
  ];
  const core = makeCore();
  const context = {
    eventName: 'issue_comment',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'created',
      issue: { number: 7, pull_request: { url: 'https://api.github.com/.../pulls/7' } },
      comment: {
        user: { login: 'erin', id: 10 },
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
  const client = makeFakeClient({
    storeState: { content: undefined, branchReachable: true },
    openPRs: [{ number: 8, state: 'open', user: { login: 'frank', id: 11 }, head: { sha: 'sha-pr-8' } }],
  });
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
  // own fresh getFile() before writing. The later fresh post-write read finds
  // content now present, so it does not need to re-probe the branch.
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
    openPRs: [
      { number: 10, state: 'open', user: { login: 'henry', id: 13 }, head: { sha: 'shared-sha' } },
      // not allowlisted, not signed
      { number: 50, state: 'open', user: { login: 'other-author', id: 777 }, head: { sha: 'shared-sha' } },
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
  // The bot comment names the actual blocking PR instead of giving the
  // current (already-signed) author sign instructions.
  assert.equal(client._calls.createComment.length, 1);
  assert.match(client._calls.createComment[0].body, /#50/);
});

test('run: a sibling PR sharing the same head SHA whose author is allowlisted or already signed lets the status succeed', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'other-author', id: 777 }] } },
    openPRs: [
      { number: 11, state: 'open', user: { login: 'iris', id: 14 }, head: { sha: 'shared-sha-2' } },
      { number: 51, state: 'open', user: { login: 'other-author', id: 777 }, head: { sha: 'shared-sha-2' } },
    ],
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

test('run: an ancestor PR that merely descends from this commit, but does not have it as its own head, is ignored', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [
      { number: 12, state: 'open', user: { login: 'jan', id: 15 }, head: { sha: 'shared-sha-3' } },
      // Shares an ancestor commit but its own head is a later, different sha —
      // must not be treated as "sharing" this SHA.
      { number: 52, state: 'open', user: { login: 'other-author', id: 778 }, head: { sha: 'descendant-sha' } },
    ],
  });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 12,
        user: { login: 'jan', id: 15 },
        body: CHECKED,
        head: { sha: 'shared-sha-3' },
        html_url: 'https://github.com/x/y/pull/12',
      },
      sender: { login: 'jan', id: 15 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: paginates through more than 100 open PRs to find every one sharing the head SHA', async () => {
  // openPRsSharingSha requests per_page: 100, so this must exceed that to
  // force github.paginate to make more than one real round trip.
  const openPRs = [];
  for (let i = 1; i <= 101; i += 1) {
    openPRs.push({ number: i, state: 'open', user: { login: `user${i}`, id: 1000 + i }, head: { sha: `sha-${i}` } });
  }
  openPRs.push({ number: 13, state: 'open', user: { login: 'kay', id: 16 }, head: { sha: 'shared-sha-4' } });
  // An unsigned PR past the first page, sharing the same head SHA.
  openPRs.push({ number: 200, state: 'open', user: { login: 'other-author', id: 779 }, head: { sha: 'shared-sha-4' } });

  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs,
  });
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'opened',
      pull_request: {
        number: 13,
        user: { login: 'kay', id: 16 },
        body: CHECKED,
        head: { sha: 'shared-sha-4' },
        html_url: 'https://github.com/x/y/pull/13',
      },
      sender: { login: 'kay', id: 16 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.ok(client._calls.pullsList > 1, 'expected pulls.list to be paginated across multiple pages');
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
  assert.match(client._calls.createComment[0].body, /#200/);
});

test('run: recovers a signing comment whose own triggering run never happened (e.g. a dropped/superseded queued run)', async () => {
  // No issue_comment event ever ran for this comment — this run is a later,
  // unrelated pull_request_target event (a push) — but the comment is on the
  // PR, so the state-based scan must still pick it up.
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 15, state: 'open', user: { login: 'mia', id: 18 }, head: { sha: 'sha-pr-15' } }],
  });
  client._comments = [
    {
      id: 1,
      user: { login: 'mia', id: 18 },
      body: 'I have read the CLA Document and I hereby sign the CLA',
      html_url: 'https://github.com/x/y/pull/15#issuecomment-99',
    },
  ];
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'synchronize',
      pull_request: {
        number: 15,
        user: { login: 'mia', id: 18 },
        body: 'no checkbox',
        head: { sha: 'sha-pr-15' },
        html_url: 'https://github.com/x/y/pull/15',
      },
      sender: { login: 'mia', id: 18 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._storeState.content.signedContributors[0].method, 'comment');
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: an older run finishing after a newer one still reports success once the fresh store shows the author signed', async () => {
  // Simulates the ordering hazard directly: by the time *this* run reads the
  // store for its final decision, some other, newer run has already written
  // the author's signature (e.g. the comment-scan recovery above, or a
  // checkbox run that finished first). This run's own initial snapshot saw
  // the author as unsigned, but its decision must come from the fresh read.
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 16, state: 'open', user: { login: 'noah', id: 19 }, head: { sha: 'sha-pr-16' } }],
  });
  const originalGetContent = client.rest.repos.getContent;
  let getContentCalls = 0;
  client.rest.repos.getContent = async (args) => {
    getContentCalls += 1;
    if (getContentCalls === 1) {
      // This run's own first read: author not yet signed.
      return originalGetContent(args);
    }
    // Every read after that: a different, newer run already recorded it.
    client._storeState.content = { signedContributors: [{ login: 'noah', id: 19, method: 'checkbox' }] };
    return originalGetContent(args);
  };
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'synchronize', // no signing event of its own in this run
      pull_request: {
        number: 16,
        user: { login: 'noah', id: 19 },
        body: 'no checkbox',
        head: { sha: 'sha-pr-16' },
        html_url: 'https://github.com/x/y/pull/16',
      },
      sender: { login: 'noah', id: 19 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  // This run never wrote anything itself...
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  // ...but still reports success, because its decision used the fresh read.
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: a duplicate marker comment from a race is cleaned up, keeping and updating only the oldest', async () => {
  // Simulates two runs racing to post the initial bot comment: by the time
  // this run's upsertComment looks, a second marker comment already exists.
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 14, state: 'open', user: { login: 'leo', id: 17 }, head: { sha: 'sha-pr-14' } }],
  });
  client._comments = [
    { id: 100, user: { login: 'github-actions[bot]' }, body: `old\n${require('./cla.js').COMMENT_MARKER}` },
    { id: 101, user: { login: 'github-actions[bot]' }, body: `newer\n${require('./cla.js').COMMENT_MARKER}` },
  ];
  const core = makeCore();
  const context = {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'synchronize',
      pull_request: {
        number: 14,
        user: { login: 'leo', id: 17 },
        body: 'no checkbox',
        head: { sha: 'sha-pr-14' },
        html_url: 'https://github.com/x/y/pull/14',
      },
      sender: { login: 'leo', id: 17 },
    },
  };
  await run({ github: client, context, core, getOctokit: () => client });
  assert.deepEqual(client._calls.deleteComment, [{ owner: OWNER, repo: REPO, comment_id: 101 }]);
  assert.equal(client._calls.updateComment.length, 1);
  assert.equal(client._calls.updateComment[0].comment_id, 100);
  assert.equal(client._comments.length, 1);
  assert.equal(client._comments[0].id, 100);
});
