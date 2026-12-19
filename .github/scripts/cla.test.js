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

// --- isAuthorOk: allowlist or signed record, nothing else ---

test('isAuthorOk is true for an allowlisted login even with no records', () => {
  assert.equal(cla.isAuthorOk({ login: 'tkhieu', id: 1 }, []), true);
});

test('isAuthorOk is true for a non-allowlisted user with a matching signature record', () => {
  assert.equal(cla.isAuthorOk({ login: 'alice', id: 42 }, [{ login: 'alice', id: 42 }]), true);
});

test('isAuthorOk is false for a non-allowlisted, unsigned user', () => {
  assert.equal(cla.isAuthorOk({ login: 'bob', id: 43 }, []), false);
});

// --- isRealSha ---

test('isRealSha rejects the all-zero placeholder SHA and accepts a real one', () => {
  assert.equal(cla.isRealSha('0000000000000000000000000000000000000000'), false);
  assert.equal(cla.isRealSha(''), false);
  assert.equal(cla.isRealSha(undefined), false);
  assert.equal(cla.isRealSha('abc123'), true);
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
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'synchronize', prAuthorId: 42, senderId: 42, prBody: CHECKED }),
    false
  );
  assert.equal(
    cla.evaluateCheckboxSignature({ action: 'reopened', prAuthorId: 42, senderId: 42, prBody: CHECKED }),
    false
  );
});

// --- comment signing: trusts ONLY the authenticated issue_comment payload ---

test('evaluateCommentSignature succeeds when the commenter id matches the author id and the body is the exact sentence', () => {
  assert.equal(
    cla.evaluateCommentSignature({ commentUserId: 42, commentBody: cla.SENTENCE, authorId: 42 }),
    true
  );
});

test('evaluateCommentSignature tolerates string ids and trims/case-folds the body', () => {
  assert.equal(
    cla.evaluateCommentSignature({ commentUserId: '42', commentBody: `  ${cla.SENTENCE.toLowerCase()}  `, authorId: 42 }),
    true
  );
});

test('evaluateCommentSignature fails when the commenter is not the PR author, even with the exact sentence', () => {
  assert.equal(
    cla.evaluateCommentSignature({ commentUserId: 99, commentBody: cla.SENTENCE, authorId: 42 }),
    false
  );
});

test('evaluateCommentSignature fails when the body does not match', () => {
  assert.equal(cla.evaluateCommentSignature({ commentUserId: 42, commentBody: 'recheck', authorId: 42 }), false);
  assert.equal(cla.evaluateCommentSignature({ commentUserId: 42, commentBody: undefined, authorId: 42 }), false);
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
  assert.match(body, /recheck/i);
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

// --- decideForSha: pure, from an already-fresh snapshot ---

test('decideForSha returns undefined when no open PR has this SHA as its own head', () => {
  assert.equal(cla.decideForSha('missing-sha', [{ number: 1, user: { login: 'a' }, head: { sha: 'other' } }], []), undefined);
  assert.equal(cla.decideForSha('missing-sha', [], []), undefined);
});

test('decideForSha succeeds when every PR sharing the SHA is allowlisted or signed', () => {
  const openPRs = [
    { number: 1, user: { login: 'alice', id: 1 }, head: { sha: 's' } },
    { number: 2, user: { login: 'tkhieu', id: 2 }, head: { sha: 's' } },
  ];
  const decision = cla.decideForSha('s', openPRs, [{ login: 'alice', id: 1 }]);
  assert.equal(decision.state, 'success');
  assert.equal(decision.shaSigned, true);
  assert.deepEqual(decision.unsatisfiedNumbers, []);
});

test('decideForSha fails and names every unsatisfied PR, sorted by number', () => {
  const openPRs = [
    { number: 9, user: { login: 'bob', id: 2 }, head: { sha: 's' } },
    { number: 3, user: { login: 'carol', id: 3 }, head: { sha: 's' } },
  ];
  const decision = cla.decideForSha('s', openPRs, []);
  assert.equal(decision.state, 'failure');
  assert.deepEqual(decision.unsatisfiedNumbers, [3, 9]);
});

test('decideForSha ignores a PR that merely descends from this commit but has a different current head', () => {
  const openPRs = [
    { number: 1, user: { login: 'alice', id: 1 }, head: { sha: 's' } },
    { number: 2, user: { login: 'unsigned', id: 999 }, head: { sha: 'descendant-sha' } },
  ];
  const decision = cla.decideForSha('s', openPRs, [{ login: 'alice', id: 1 }]);
  assert.equal(decision.state, 'success');
});

// --- signerSiblingShas / buildTargetShas ---

test('signerSiblingShas collects every live head SHA for open PRs authored by the given signer id', () => {
  const openPRs = [
    { number: 1, user: { id: 7 }, head: { sha: 'sha-a' } },
    { number: 2, user: { id: 7 }, head: { sha: 'sha-b' } },
    { number: 3, user: { id: 8 }, head: { sha: 'sha-c' } },
  ];
  assert.deepEqual([...cla.signerSiblingShas(openPRs, 7)].sort(), ['sha-a', 'sha-b']);
});

test('buildTargetShas always includes the head SHA and dedupes against before/signer SHAs', () => {
  const openPRs = [{ number: 1, user: { id: 7 }, head: { sha: 'head-sha' } }];
  assert.deepEqual(cla.buildTargetShas({ headSha: 'head-sha', openPRs }), ['head-sha']);
});

test('buildTargetShas adds a real, different "before" SHA (synchronize reconcile)', () => {
  const result = cla.buildTargetShas({ headSha: 'new-sha', beforeSha: 'old-sha', openPRs: [] });
  assert.deepEqual(result.sort(), ['new-sha', 'old-sha']);
});

test('buildTargetShas ignores the all-zero placeholder "before" SHA and a before equal to head', () => {
  assert.deepEqual(
    cla.buildTargetShas({ headSha: 'h', beforeSha: '0000000000000000000000000000000000000000', openPRs: [] }),
    ['h']
  );
  assert.deepEqual(cla.buildTargetShas({ headSha: 'h', beforeSha: 'h', openPRs: [] }), ['h']);
});

test('buildTargetShas adds every live head SHA of the signer\'s own open PRs when a signerId is given', () => {
  const openPRs = [
    { number: 1, user: { id: 7 }, head: { sha: 'triggering-sha' } },
    { number: 2, user: { id: 7 }, head: { sha: 'sibling-sha' } },
    { number: 3, user: { id: 8 }, head: { sha: 'other-sha' } },
  ];
  const result = cla.buildTargetShas({ headSha: 'triggering-sha', signerId: 7, openPRs });
  assert.deepEqual(result.sort(), ['sibling-sha', 'triggering-sha']);
});

// --- ensureInOpenPRs ---

test('ensureInOpenPRs leaves the list unchanged when the PR is already present', () => {
  const openPRs = [{ number: 1 }];
  const result = cla.ensureInOpenPRs(openPRs, { number: 1 });
  assert.equal(result, openPRs);
});

test('ensureInOpenPRs appends the live PR when the listing has not caught up yet', () => {
  const pr = { number: 2, head: { sha: 's' } };
  const result = cla.ensureInOpenPRs([{ number: 1 }], pr);
  assert.deepEqual(result, [{ number: 1 }, pr]);
});

// --- cla-lock: buildLockMessage / parseLockMessage / isLockStale ---

test('buildLockMessage / parseLockMessage round-trip acquired-at and run-id', () => {
  const msg = cla.buildLockMessage({ acquiredAt: '2026-12-19T00:00:00.000Z', runId: 'abc-1' });
  assert.deepEqual(cla.parseLockMessage(msg), { acquiredAt: '2026-12-19T00:00:00.000Z', runId: 'abc-1' });
});

test('parseLockMessage returns undefined for a message that is not a lock message', () => {
  assert.equal(cla.parseLockMessage('unrelated commit message'), undefined);
  assert.equal(cla.parseLockMessage(undefined), undefined);
});

test('isLockStale is false just under the staleness window and true just over it', () => {
  const fresh = new Date(Date.now() - 119000).toISOString();
  assert.equal(cla.isLockStale(fresh, Date.now(), 120000), false);
  const stale = new Date(Date.now() - 121000).toISOString();
  assert.equal(cla.isLockStale(stale, Date.now(), 120000), true);
});

test('isLockStale treats an unparseable timestamp as stale, so a malformed lock can never block forever', () => {
  assert.equal(cla.isLockStale('not-a-date', Date.now(), 120000), true);
});

// --- cla-lock: acquireLock / releaseLock orchestration (I/O injected) ---

test('acquireLock acquires immediately when no lock is held', async () => {
  let created = 0;
  const lockApi = {
    async createLock() {
      created += 1;
      return 'commit-sha-1';
    },
    async readLock() {
      throw new Error('must not be called');
    },
    async deleteLock() {
      throw new Error('must not be called');
    },
    async sleep() {
      throw new Error('must not be called');
    },
  };
  const result = await cla.acquireLock(lockApi, { runId: 'run-1' });
  assert.equal(created, 1);
  assert.equal(result.sha, 'commit-sha-1');
  assert.equal(result.runId, 'run-1');
});

test('acquireLock retries with backoff while the lock is held and fresh, then succeeds once it is released', async () => {
  let attempts = 0;
  let sleeps = 0;
  const fresh = { acquiredAt: new Date().toISOString(), runId: 'other-run', sha: 'held-sha' };
  const lockApi = {
    async createLock() {
      attempts += 1;
      if (attempts < 3) {
        const err = new Error('Reference already exists');
        err.status = 422;
        throw err;
      }
      return 'commit-sha-ok';
    },
    async readLock() {
      return fresh;
    },
    async deleteLock() {
      throw new Error('must not delete a non-stale lock');
    },
    async sleep() {
      sleeps += 1;
    },
  };
  const result = await cla.acquireLock(lockApi, { runId: 'run-2', maxWaitMs: 90000, retryDelayMs: 1000 });
  assert.equal(attempts, 3);
  assert.equal(sleeps, 2);
  assert.equal(result.sha, 'commit-sha-ok');
});

test('acquireLock steals a stale lock (older than the staleness window) immediately, without sleeping', async () => {
  const stale = { acquiredAt: new Date(Date.now() - 200000).toISOString(), runId: 'dead-run', sha: 'stale-sha' };
  let attempts = 0;
  let deletes = 0;
  let sleeps = 0;
  const lockApi = {
    async createLock() {
      attempts += 1;
      if (attempts === 1) {
        const err = new Error('exists');
        err.status = 422;
        throw err;
      }
      return 'commit-sha-stolen';
    },
    async readLock() {
      return stale;
    },
    async deleteLock() {
      deletes += 1;
    },
    async sleep() {
      sleeps += 1;
    },
  };
  const result = await cla.acquireLock(lockApi, { runId: 'run-3', staleMs: 120000 });
  assert.equal(attempts, 2);
  assert.equal(deletes, 1);
  assert.equal(sleeps, 0);
  assert.equal(result.sha, 'commit-sha-stolen');
});

test('acquireLock retries immediately (no sleep) when the held lock vanishes between the 422 and the read', async () => {
  let attempts = 0;
  const lockApi = {
    async createLock() {
      attempts += 1;
      if (attempts === 1) {
        const err = new Error('exists');
        err.status = 422;
        throw err;
      }
      return 'commit-sha-after-race';
    },
    async readLock() {
      return undefined; // raced away: another run already released/stole it
    },
    async deleteLock() {
      throw new Error('must not be called when there is nothing to delete');
    },
    async sleep() {
      throw new Error('must not sleep on this path');
    },
  };
  const result = await cla.acquireLock(lockApi, { runId: 'run-3b' });
  assert.equal(attempts, 2);
  assert.equal(result.sha, 'commit-sha-after-race');
});

test('acquireLock gives up after maxWaitMs of contention and throws', async () => {
  const fresh = { acquiredAt: new Date().toISOString(), runId: 'other-run', sha: 'held-sha' };
  const lockApi = {
    async createLock() {
      const err = new Error('exists');
      err.status = 422;
      throw err;
    },
    async readLock() {
      return fresh;
    },
    async deleteLock() {
      throw new Error('must not be called');
    },
    async sleep(ms) {
      return new Promise((resolve) => setTimeout(resolve, ms));
    },
  };
  await assert.rejects(() => cla.acquireLock(lockApi, { runId: 'run-4', maxWaitMs: 30, retryDelayMs: 10 }), /lock/i);
});

test('acquireLock propagates a non-422 error from createLock immediately, with no retry (fail closed)', async () => {
  let attempts = 0;
  const lockApi = {
    async createLock() {
      attempts += 1;
      const err = new Error('Service Unavailable');
      err.status = 503;
      throw err;
    },
    async readLock() {
      throw new Error('must not be called');
    },
    async deleteLock() {
      throw new Error('must not be called');
    },
    async sleep() {
      throw new Error('must not be called');
    },
  };
  await assert.rejects(() => cla.acquireLock(lockApi, { runId: 'run-5' }), /Service Unavailable/);
  assert.equal(attempts, 1);
});

test('releaseLock deletes the lock ref and tolerates it already being gone (404)', async () => {
  let deletes = 0;
  const lockApi = {
    async deleteLock() {
      deletes += 1;
      const err = new Error('gone');
      err.status = 404;
      throw err;
    },
  };
  await cla.releaseLock(lockApi); // must not throw
  assert.equal(deletes, 1);
});

test('releaseLock propagates an unexpected delete error', async () => {
  const lockApi = {
    async deleteLock() {
      const err = new Error('boom');
      err.status = 500;
      throw err;
    },
  };
  await assert.rejects(() => cla.releaseLock(lockApi), /boom/);
});

// =====================================================================
// Integration tests for cla-run.js: run({ github, context, core, getOctokit })
// against a fake github/context/core/getOctokit, no network. The fake client
// also models the cla-signatures repo's git refs (for the cla-lock mutex)
// and models "live" state (pulls.get / pulls.list) separately from whatever
// event payload a test constructs, so tests can exercise a live head that
// has moved on from the triggering event's own snapshot.
// =====================================================================

const run = require('./cla-run.js');

const OWNER = 'onrise-factory';
const REPO = 'runtime';
const LOCK_REF = 'heads/cla-lock';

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
    pullsGet: 0,
    pullsList: 0,
    createComment: [],
    updateComment: [],
    deleteComment: [],
    gitGetRef: 0,
    gitGetCommit: 0,
    gitCreateCommit: 0,
    gitCreateRef: 0,
    gitDeleteRef: 0,
  };
  let sha = storeState.sha || 'sha-0';
  let commitCounter = 0;
  const pendingCommits = {};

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
          calls.pullsGet += 1;
          return { data: client._pr };
        },
        async list({ page = 1, per_page = 100 } = {}) {
          calls.pullsList += 1;
          const all = client._openPRs || openPRs;
          const start = (page - 1) * per_page;
          return { data: all.slice(start, start + per_page) };
        },
      },
      git: {
        async getRef({ ref }) {
          calls.gitGetRef += 1;
          if (ref === `heads/main`) return { data: { object: { sha: 'main-sha' } } };
          if (ref === LOCK_REF) {
            if (!client._lock) {
              const err = new Error('Not Found');
              err.status = 404;
              throw err;
            }
            return { data: { object: { sha: client._lock.sha } } };
          }
          const err = new Error('Not Found');
          err.status = 404;
          throw err;
        },
        async getCommit({ commit_sha }) {
          calls.gitGetCommit += 1;
          if (commit_sha === 'main-sha') return { data: { tree: { sha: 'main-tree-sha' } } };
          if (client._lock && commit_sha === client._lock.sha) {
            return { data: { message: client._lock.message } };
          }
          const err = new Error('Not Found');
          err.status = 404;
          throw err;
        },
        async createCommit({ message }) {
          calls.gitCreateCommit += 1;
          commitCounter += 1;
          const commitSha = `lock-commit-${commitCounter}`;
          pendingCommits[commitSha] = message;
          return { data: { sha: commitSha } };
        },
        async createRef({ ref, sha: refSha }) {
          calls.gitCreateRef += 1;
          if (ref !== `refs/${LOCK_REF}`) throw new Error(`unexpected ref ${ref}`);
          if (client._lock) {
            const err = new Error('Reference already exists');
            err.status = 422;
            throw err;
          }
          client._lock = { sha: refSha, message: pendingCommits[refSha] };
          return { data: { ref, object: { sha: refSha } } };
        },
        async deleteRef({ ref }) {
          calls.gitDeleteRef += 1;
          if (ref !== LOCK_REF) throw new Error(`unexpected ref ${ref}`);
          if (!client._lock) {
            const err = new Error('Not Found');
            err.status = 404;
            throw err;
          }
          client._lock = undefined;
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
    _lock: undefined,
    _calls: calls,
    _storeState: storeState,
  };
  return client;
}

function makeCore() {
  const failed = [];
  const warnings = [];
  return { setFailed: (msg) => failed.push(msg), warning: (msg) => warnings.push(msg), _failed: failed, _warnings: warnings };
}

const BASE_REPO_CTX = { owner: OWNER, repo: REPO };

// Builds a pull_request_target context. `pr` is the event's own snapshot
// (what the webhook carried); the fake client's `client._pr` is the separate
// "live" PR that pulls.get returns, and defaults to the same object unless a
// test sets it differently (to model a live head that has since moved).
function prTargetContext({ action, pr, sender, changes, before }) {
  return {
    eventName: 'pull_request_target',
    repo: BASE_REPO_CTX,
    payload: { action, pull_request: pr, sender, changes, before },
  };
}

function issueCommentContext({ prNumber, comment }) {
  return {
    eventName: 'issue_comment',
    repo: BASE_REPO_CTX,
    payload: {
      action: 'created',
      issue: { number: prNumber, pull_request: { url: `https://api.github.com/.../pulls/${prNumber}` } },
      comment,
    },
  };
}

test('run: allowlisted author sets success without touching the store write path', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 1, state: 'open', user: { login: 'tkhieu', id: 1 }, head: { sha: 'sha-pr-1' } }],
  });
  client._pr = { number: 1, user: { login: 'tkhieu', id: 1 }, body: 'no checkbox here', head: { sha: 'sha-pr-1' }, html_url: 'https://github.com/x/y/pull/1' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'tkhieu', id: 1 } });
  process.env.CLA_SIGNATURES_PAT = 'test-pat';
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.deepEqual(core._failed, []);
  assert.equal(client._lock, undefined); // released
});

test('run: already-signed author (object-shape store) sets success without a new append', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'alice', id: 42, method: 'comment' }] } },
    openPRs: [{ number: 2, state: 'open', user: { login: 'alice', id: 42 }, head: { sha: 'sha-pr-2' } }],
  });
  client._pr = { number: 2, user: { login: 'alice', id: 42 }, body: 'irrelevant', head: { sha: 'sha-pr-2' }, html_url: 'https://github.com/x/y/pull/2' };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'alice', id: 42 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: checkbox signature on "opened" appends a record and sets success', async () => {
  const client = makeFakeClient({
    storeState: { content: [] }, // bare-array shape
    openPRs: [{ number: 3, state: 'open', user: { login: 'bob', id: 7 }, head: { sha: 'sha-pr-3' } }],
  });
  client._pr = { number: 3, user: { login: 'bob', id: 7 }, body: CHECKED, head: { sha: 'sha-pr-3' }, html_url: 'https://github.com/x/y/pull/3' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'bob', id: 7 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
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
  client._pr = { number: 4, user: { login: 'carol', id: 8 }, body: CHECKED, head: { sha: 'sha-pr-4' }, html_url: 'https://github.com/x/y/pull/4' };
  const core = makeCore();
  const context = prTargetContext({
    action: 'edited',
    pr: client._pr,
    sender: { login: 'carol', id: 8 },
    changes: { body: { from: UNCHECKED } },
  });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: a maintainer ticking the box is rejected — failure status, no signature written', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 5, state: 'open', user: { login: 'dave', id: 9 }, head: { sha: 'sha-pr-5' } }],
  });
  client._pr = { number: 5, user: { login: 'dave', id: 9 }, body: CHECKED, head: { sha: 'sha-pr-5' }, html_url: 'https://github.com/x/y/pull/5' };
  const core = makeCore();
  const context = prTargetContext({
    action: 'edited',
    pr: client._pr,
    sender: { login: 'maintainer', id: 999 }, // not the PR author
    changes: { body: { from: UNCHECKED } },
  });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
  assert.equal(client._calls.createComment.length, 1);
  assert.match(client._calls.createComment[0].body, /checkbox/i);
});

test('run: a later unrelated event by the real author does not retroactively accept a maintainer-set checkbox', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 6, state: 'open', user: { login: 'dave', id: 9 }, head: { sha: 'sha-pr-6' } }],
  });
  client._pr = { number: 6, user: { login: 'dave', id: 9 }, body: CHECKED, head: { sha: 'sha-pr-6' }, html_url: 'https://github.com/x/y/pull/6' };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'dave', id: 9 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

test('run: comment signature from the PR author (authenticated event payload) appends a record and sets success', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 7, state: 'open', user: { login: 'erin', id: 10 }, head: { sha: 'sha-pr-7' } }],
  });
  client._pr = { number: 7, user: { login: 'erin', id: 10 }, body: 'no checkbox', head: { sha: 'sha-pr-7' }, html_url: 'https://github.com/x/y/pull/7' };
  const core = makeCore();
  const context = issueCommentContext({
    prNumber: 7,
    comment: { user: { login: 'erin', id: 10 }, body: cla.SENTENCE, html_url: 'https://github.com/x/y/pull/7#issuecomment-1' },
  });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

// --- item C: comment signing uses ONLY the authenticated payload, never a scan ---

test('run: a signing-shaped comment left on the PR by someone else is never picked up for the real author', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 30, state: 'open', user: { login: 'victor', id: 40 }, head: { sha: 'sha-pr-30' } }],
  });
  client._pr = { number: 30, user: { login: 'victor', id: 40 }, body: 'no checkbox', head: { sha: 'sha-pr-30' }, html_url: 'https://github.com/x/y/pull/30' };
  // An impostor's comment matches the sentence, but is not the authenticated
  // commenter on this event, and must never be scanned for.
  client._comments = [{ id: 1, user: { login: 'impostor', id: 41 }, body: cla.SENTENCE }];
  const core = makeCore();
  const context = issueCommentContext({
    prNumber: 30,
    comment: { user: { login: 'victor', id: 40 }, body: 'recheck', html_url: 'https://github.com/x/y/pull/30#issuecomment-2' },
  });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

test('run: an edited (no longer fresh) comment by the real author is never scanned — only this event\'s own payload counts', async () => {
  // No scan exists anymore, so a synchronize push must not pick up an old
  // comment sitting on the PR, edited or not. The run that actually signs is
  // the issue_comment "created" event itself, not any later event.
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 31, state: 'open', user: { login: 'wendy', id: 42 }, head: { sha: 'sha-pr-31' } }],
  });
  client._pr = { number: 31, user: { login: 'wendy', id: 42 }, body: 'no checkbox', head: { sha: 'sha-pr-31' }, html_url: 'https://github.com/x/y/pull/31' };
  client._comments = [
    { id: 1, user: { login: 'wendy', id: 42 }, body: cla.SENTENCE, created_at: 't0', updated_at: 't1' },
  ];
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'wendy', id: 42 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

test('run: store file absent (404 + reachable branch) is treated as empty, not an error', async () => {
  const client = makeFakeClient({
    storeState: { content: undefined, branchReachable: true },
    openPRs: [{ number: 8, state: 'open', user: { login: 'frank', id: 11 }, head: { sha: 'sha-pr-8' } }],
  });
  client._pr = { number: 8, user: { login: 'frank', id: 11 }, body: CHECKED, head: { sha: 'sha-pr-8' }, html_url: 'https://github.com/x/y/pull/8' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'frank', id: 11 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.getBranch, 2);
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.deepEqual(core._failed, []);
});

test('run: store unreachable (404 + unreachable branch) fails closed with an error status', async () => {
  const client = makeFakeClient({ storeState: { content: undefined, branchReachable: false } });
  client._pr = { number: 9, user: { login: 'grace', id: 12 }, body: CHECKED, head: { sha: 'sha-pr-9' }, html_url: 'https://github.com/x/y/pull/9' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'grace', id: 12 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'error');
  assert.equal(core._failed.length, 1);
  assert.equal(client._lock, undefined); // still released despite the failure
});

test('run: an unsigned sibling PR sharing the same head SHA fails the status even when this PR is signed', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [
      { number: 10, state: 'open', user: { login: 'henry', id: 13 }, head: { sha: 'shared-sha' } },
      { number: 50, state: 'open', user: { login: 'other-author', id: 777 }, head: { sha: 'shared-sha' } },
    ],
  });
  client._pr = { number: 10, user: { login: 'henry', id: 13 }, body: CHECKED, head: { sha: 'shared-sha' }, html_url: 'https://github.com/x/y/pull/10' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'henry', id: 13 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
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
  client._pr = { number: 11, user: { login: 'iris', id: 14 }, body: CHECKED, head: { sha: 'shared-sha-2' }, html_url: 'https://github.com/x/y/pull/11' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'iris', id: 14 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: an ancestor PR that merely descends from this commit, but does not have it as its own head, is ignored', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [
      { number: 12, state: 'open', user: { login: 'jan', id: 15 }, head: { sha: 'shared-sha-3' } },
      { number: 52, state: 'open', user: { login: 'other-author', id: 778 }, head: { sha: 'descendant-sha' } },
    ],
  });
  client._pr = { number: 12, user: { login: 'jan', id: 15 }, body: CHECKED, head: { sha: 'shared-sha-3' }, html_url: 'https://github.com/x/y/pull/12' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'jan', id: 15 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
});

test('run: paginates through more than 100 open PRs to find every one sharing the head SHA', async () => {
  const openPRs = [];
  for (let i = 1; i <= 101; i += 1) {
    openPRs.push({ number: i, state: 'open', user: { login: `user${i}`, id: 1000 + i }, head: { sha: `sha-${i}` } });
  }
  openPRs.push({ number: 13, state: 'open', user: { login: 'kay', id: 16 }, head: { sha: 'shared-sha-4' } });
  openPRs.push({ number: 200, state: 'open', user: { login: 'other-author', id: 779 }, head: { sha: 'shared-sha-4' } });

  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } }, openPRs });
  client._pr = { number: 13, user: { login: 'kay', id: 16 }, body: CHECKED, head: { sha: 'shared-sha-4' }, html_url: 'https://github.com/x/y/pull/13' };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'kay', id: 16 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.ok(client._calls.pullsList > 1, 'expected pulls.list to be paginated across multiple pages');
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
  assert.match(client._calls.createComment[0].body, /#200/);
});

test('run: a duplicate marker comment from a race is cleaned up, keeping and updating only the oldest', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 14, state: 'open', user: { login: 'leo', id: 17 }, head: { sha: 'sha-pr-14' } }],
  });
  client._pr = { number: 14, user: { login: 'leo', id: 17 }, body: 'no checkbox', head: { sha: 'sha-pr-14' }, html_url: 'https://github.com/x/y/pull/14' };
  client._comments = [
    { id: 100, user: { login: 'github-actions[bot]' }, body: `old\n${cla.COMMENT_MARKER}` },
    { id: 101, user: { login: 'github-actions[bot]' }, body: `newer\n${cla.COMMENT_MARKER}` },
  ];
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'leo', id: 17 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.deepEqual(client._calls.deleteComment, [{ owner: OWNER, repo: REPO, comment_id: 101 }]);
  assert.equal(client._calls.updateComment.length, 1);
  assert.equal(client._calls.updateComment[0].comment_id, 100);
  assert.equal(client._comments.length, 1);
  assert.equal(client._comments[0].id, 100);
});

// --- live-list catch-up: the triggering PR is always in the decision ---

test('run: an empty open-PR listing never defaults an unsigned author to success (ensureInOpenPRs catches it up)', async () => {
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } }, openPRs: [] });
  client._pr = { number: 20, user: { login: 'olive', id: 21 }, body: 'no checkbox', head: { sha: 'sha-pr-20' }, html_url: 'https://github.com/x/y/pull/20' };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'olive', id: 21 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus[0].state, 'failure');
});

// --- item 2c equivalent: synchronize also reconciles the previous head SHA ---

test('run: synchronize also publishes for the previous head SHA, unsticking a signed sibling left behind', async () => {
  const client = makeFakeClient({
    storeState: {
      content: {
        signedContributors: [
          { login: 'quinn', id: 23, method: 'comment' },
          { login: 'river', id: 24, method: 'comment' },
        ],
      },
    },
    openPRs: [
      { number: 22, state: 'open', user: { login: 'river', id: 24 }, head: { sha: 'new-head-sha' } },
      { number: 61, state: 'open', user: { login: 'quinn', id: 23 }, head: { sha: 'old-shared-sha' } },
    ],
  });
  client._pr = { number: 22, user: { login: 'river', id: 24 }, body: 'no checkbox', head: { sha: 'new-head-sha' }, html_url: 'https://github.com/x/y/pull/22' };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'river', id: 24 }, before: 'old-shared-sha' });
  await run({ github: client, context, core, getOctokit: () => client });
  const oldShaStatus = client._calls.createCommitStatus.find((c) => c.sha === 'old-shared-sha');
  assert.ok(oldShaStatus, 'expected a status publication for the previous head SHA');
  assert.equal(oldShaStatus.state, 'success');
});

test('run: synchronize with a null-ish "before" SHA does not attempt to reconcile a previous head', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'sam', id: 25, method: 'comment' }] } },
    openPRs: [{ number: 23, state: 'open', user: { login: 'sam', id: 25 }, head: { sha: 'sha-pr-23' } }],
  });
  client._pr = { number: 23, user: { login: 'sam', id: 25 }, body: 'no checkbox', head: { sha: 'sha-pr-23' }, html_url: 'https://github.com/x/y/pull/23' };
  const core = makeCore();
  const context = prTargetContext({
    action: 'synchronize',
    pr: client._pr,
    sender: { login: 'sam', id: 25 },
    before: '0000000000000000000000000000000000000000',
  });
  await run({ github: client, context, core, getOctokit: () => client });
  const shas = new Set(client._calls.createCommitStatus.map((c) => c.sha));
  assert.deepEqual([...shas], ['sha-pr-23']);
});

test('run: a 404 deleting a duplicate marker comment (already removed by a concurrent run) is not an error', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 24, state: 'open', user: { login: 'tina', id: 26 }, head: { sha: 'sha-pr-24' } }],
  });
  client._pr = { number: 24, user: { login: 'tina', id: 26 }, body: 'no checkbox', head: { sha: 'sha-pr-24' }, html_url: 'https://github.com/x/y/pull/24' };
  client._comments = [
    { id: 200, user: { login: 'github-actions[bot]' }, body: `old\n${cla.COMMENT_MARKER}` },
    { id: 201, user: { login: 'github-actions[bot]' }, body: `newer\n${cla.COMMENT_MARKER}` },
  ];
  client.rest.issues.deleteComment = async (args) => {
    client._calls.deleteComment.push(args);
    const err = new Error('Not Found');
    err.status = 404;
    throw err;
  };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'tina', id: 26 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.deleteComment.length, 1);
  assert.equal(core._failed.length, 0);
  assert.equal(client._calls.createCommitStatus[client._calls.createCommitStatus.length - 1].state, 'failure');
});

test('run: a failure listing open pull requests fails closed, not open', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 25, state: 'open', user: { login: 'uma', id: 27 }, head: { sha: 'sha-pr-25' } }],
  });
  client._pr = { number: 25, user: { login: 'uma', id: 27 }, body: 'no checkbox', head: { sha: 'sha-pr-25' }, html_url: 'https://github.com/x/y/pull/25' };
  client.rest.pulls.list = async () => {
    const err = new Error('Service Unavailable');
    err.status = 503;
    throw err;
  };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'uma', id: 27 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'error');
  assert.equal(core._failed.length, 1);
  assert.equal(client._lock, undefined); // released even on this failure
});

// =====================================================================
// Reviewer-sequence tests (261219-9 round 4): blockers 6, 7 and 8.
// =====================================================================

// --- blocker 6: X signs, Y signs, Z opens unsigned on the same shared SHA —
// final status must be failure, never a stale success left by an earlier,
// now-incomplete run's publish ("last writer wins" on a mutable PR set).

test('run: reviewer sequence — X signs, then Y signs, then Z opens unsigned on the same shared SHA — final status is failure', async () => {
  const sharedSha = 'shared-sha-xyz';
  const client = makeFakeClient({ storeState: { content: { signedContributors: [] } }, openPRs: [] });

  // X signs by comment on PR #100 (only PR on this SHA at this point).
  client._openPRs = [{ number: 100, state: 'open', user: { login: 'x', id: 201 }, head: { sha: sharedSha } }];
  client._pr = { number: 100, user: { login: 'x', id: 201 }, body: 'none', head: { sha: sharedSha }, html_url: 'https://g/100' };
  await run({
    github: client,
    context: issueCommentContext({ prNumber: 100, comment: { user: { login: 'x', id: 201 }, body: cla.SENTENCE, html_url: 'https://g/100#c1' } }),
    core: makeCore(),
    getOctokit: () => client,
  });
  assert.equal(client._calls.createCommitStatus.slice(-1)[0].state, 'success');

  // Y signs by comment on PR #101, which shares the SAME head SHA as X's PR.
  client._openPRs = [
    { number: 100, state: 'open', user: { login: 'x', id: 201 }, head: { sha: sharedSha } },
    { number: 101, state: 'open', user: { login: 'y', id: 202 }, head: { sha: sharedSha } },
  ];
  client._pr = { number: 101, user: { login: 'y', id: 202 }, body: 'none', head: { sha: sharedSha }, html_url: 'https://g/101' };
  await run({
    github: client,
    context: issueCommentContext({ prNumber: 101, comment: { user: { login: 'y', id: 202 }, body: cla.SENTENCE, html_url: 'https://g/101#c1' } }),
    core: makeCore(),
    getOctokit: () => client,
  });
  assert.equal(client._calls.createCommitStatus.slice(-1)[0].state, 'success'); // X and Y both signed now

  // Z opens PR #102 on the same shared SHA, unsigned. This run's own fresh
  // (lock-held) read of the open-PR list includes Z, so the status for the
  // shared SHA must flip to failure — not be left at the prior success.
  client._openPRs = [
    { number: 100, state: 'open', user: { login: 'x', id: 201 }, head: { sha: sharedSha } },
    { number: 101, state: 'open', user: { login: 'y', id: 202 }, head: { sha: sharedSha } },
    { number: 102, state: 'open', user: { login: 'z', id: 203 }, head: { sha: sharedSha } },
  ];
  client._pr = { number: 102, user: { login: 'z', id: 203 }, body: 'no checkbox', head: { sha: sharedSha }, html_url: 'https://g/102' };
  const core = makeCore();
  await run({
    github: client,
    context: prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'z', id: 203 } }),
    core,
    getOctokit: () => client,
  });
  const finalStatus = client._calls.createCommitStatus.filter((c) => c.sha === sharedSha).slice(-1)[0];
  assert.equal(finalStatus.state, 'failure');
  assert.deepEqual(finalStatus.description.includes('not signed'), true);
});

// --- blocker 7: a delayed/out-of-order event for one PR must publish to the
// live head, and a new signature must republish every sibling PR of the
// signer, including one whose head has moved since the triggering event.

test('run: reviewer sequence — a stale pull_request_target event still publishes to the PR\'s current live head, not the event\'s own snapshot SHA', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'alice', id: 50, method: 'comment' }] } },
    openPRs: [{ number: 200, state: 'open', user: { login: 'alice', id: 50 }, head: { sha: 'current-head-sha' } }],
  });
  // The live PR has already moved to current-head-sha by the time this
  // delayed event is processed, but the event's own snapshot still carries
  // the old head SHA it was queued with.
  client._pr = { number: 200, user: { login: 'alice', id: 50 }, body: 'no checkbox', head: { sha: 'current-head-sha' }, html_url: 'https://g/200' };
  const staleEventSnapshot = { number: 200, user: { login: 'alice', id: 50 }, body: 'no checkbox', head: { sha: 'stale-event-sha' }, html_url: 'https://g/200' };
  const core = makeCore();
  await run({
    github: client,
    context: prTargetContext({ action: 'synchronize', pr: staleEventSnapshot, sender: { login: 'alice', id: 50 } }),
    core,
    getOctokit: () => client,
  });
  const statusShas = client._calls.createCommitStatus.map((c) => c.sha);
  assert.ok(statusShas.includes('current-head-sha'));
  assert.ok(!statusShas.includes('stale-event-sha'));
  assert.equal(client._calls.createCommitStatus.find((c) => c.sha === 'current-head-sha').state, 'success');
});

test('run: reviewer sequence — a delayed checkbox signing event also republishes the signer\'s other open PR at its live head', async () => {
  // Alice has two open PRs. A delayed "edited" (checkbox) event for PR #300
  // fires after the fact; by now she also has PR #301 open on a different
  // SHA that has never been decided for her signature. The new signature
  // must republish both PRs' live heads, not just the triggering one.
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [
      { number: 300, state: 'open', user: { login: 'alice', id: 60 }, head: { sha: 'alice-pr-300-sha' } },
      { number: 301, state: 'open', user: { login: 'alice', id: 60 }, head: { sha: 'alice-pr-301-sha' } },
    ],
  });
  client._pr = { number: 300, user: { login: 'alice', id: 60 }, body: CHECKED, head: { sha: 'alice-pr-300-sha' }, html_url: 'https://g/300' };
  const core = makeCore();
  await run({
    github: client,
    context: prTargetContext({
      action: 'edited',
      pr: client._pr,
      sender: { login: 'alice', id: 60 },
      changes: { body: { from: UNCHECKED } },
    }),
    core,
    getOctokit: () => client,
  });
  const statuses = Object.fromEntries(client._calls.createCommitStatus.map((c) => [c.sha, c.state]));
  assert.equal(statuses['alice-pr-300-sha'], 'success');
  assert.equal(statuses['alice-pr-301-sha'], 'success');
});

// --- empty PR set publishes nothing (e.g. a "before" SHA no open PR has as its head) ---

test('run: a target SHA with no open PR sharing it as its own head gets no status published', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [{ login: 'nina', id: 70, method: 'comment' }] } },
    openPRs: [{ number: 400, state: 'open', user: { login: 'nina', id: 70 }, head: { sha: 'new-head' } }],
  });
  client._pr = { number: 400, user: { login: 'nina', id: 70 }, body: 'no checkbox', head: { sha: 'new-head' }, html_url: 'https://g/400' };
  const core = makeCore();
  // The "before" SHA no longer belongs to any open PR (e.g. it was the sole
  // PR on that commit and it has since moved on) — nothing to publish there.
  await run({
    github: client,
    context: prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'nina', id: 70 }, before: 'orphaned-sha' }),
    core,
    getOctokit: () => client,
  });
  const shas = client._calls.createCommitStatus.map((c) => c.sha);
  assert.deepEqual(shas, ['new-head']);
});

// =====================================================================
// cla-lock integration: contention, busy error, and release-on-throw.
// =====================================================================

test('run: a lock already held by another run (not stale) is treated as busy — error status, job fails, no store write', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 500, state: 'open', user: { login: 'oscar', id: 80 }, head: { sha: 'sha-pr-500' } }],
  });
  client._pr = { number: 500, user: { login: 'oscar', id: 80 }, body: CHECKED, head: { sha: 'sha-pr-500' }, html_url: 'https://g/500' };
  // Simulate another run already holding a fresh lock.
  client._lock = { sha: 'other-commit-sha', message: cla.buildLockMessage({ acquiredAt: new Date().toISOString(), runId: 'other-run' }) };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'oscar', id: 80 } });
  // Keep this test fast: a short max wait so it gives up quickly, without
  // ever touching production timing (the workflow never sets these vars).
  process.env.CLA_LOCK_MAX_WAIT_MS = '30';
  process.env.CLA_LOCK_RETRY_DELAY_MS = '10';
  try {
    await run({ github: client, context, core, getOctokit: () => client });
  } finally {
    delete process.env.CLA_LOCK_MAX_WAIT_MS;
    delete process.env.CLA_LOCK_RETRY_DELAY_MS;
  }
  assert.equal(client._calls.createOrUpdateFileContents, 0);
  assert.equal(client._calls.createCommitStatus.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'error');
  assert.match(client._calls.createCommitStatus[0].description, /busy/i);
  assert.equal(core._failed.length, 1);
});

test('run: a stale lock from a crashed run is stolen and the run proceeds normally', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 501, state: 'open', user: { login: 'paula', id: 81 }, head: { sha: 'sha-pr-501' } }],
  });
  client._pr = { number: 501, user: { login: 'paula', id: 81 }, body: CHECKED, head: { sha: 'sha-pr-501' }, html_url: 'https://g/501' };
  client._lock = {
    sha: 'dead-commit-sha',
    message: cla.buildLockMessage({ acquiredAt: new Date(Date.now() - 200000).toISOString(), runId: 'crashed-run' }),
  };
  const core = makeCore();
  const context = prTargetContext({ action: 'opened', pr: client._pr, sender: { login: 'paula', id: 81 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._calls.gitDeleteRef >= 1, true); // stolen, then released
  assert.equal(client._calls.createOrUpdateFileContents, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'success');
  assert.equal(client._lock, undefined);
});

test('run: the lock is still released when the locked work throws unexpectedly', async () => {
  const client = makeFakeClient({
    storeState: { content: { signedContributors: [] } },
    openPRs: [{ number: 502, state: 'open', user: { login: 'quincy', id: 82 }, head: { sha: 'sha-pr-502' } }],
  });
  client._pr = { number: 502, user: { login: 'quincy', id: 82 }, body: 'no checkbox', head: { sha: 'sha-pr-502' }, html_url: 'https://g/502' };
  client.rest.pulls.list = async () => {
    throw new Error('unexpected failure inside the lock');
  };
  const core = makeCore();
  const context = prTargetContext({ action: 'synchronize', pr: client._pr, sender: { login: 'quincy', id: 82 } });
  await run({ github: client, context, core, getOctokit: () => client });
  assert.equal(client._lock, undefined); // released despite the thrown error
  assert.equal(core._failed.length, 1);
  assert.equal(client._calls.createCommitStatus[0].state, 'error');
});
