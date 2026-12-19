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

// --- checkbox signing event rule: actor must be the PR author ---

test('evaluateCheckboxSignature succeeds only when sender is the PR author and box is checked', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({
      prAuthorLogin: 'alice',
      senderLogin: 'alice',
      prBody: '- [x] I have read the CLA Document and I hereby sign the CLA',
    }),
    true
  );
});

test('evaluateCheckboxSignature fails when a maintainer (not the author) ticks the box', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({
      prAuthorLogin: 'alice',
      senderLogin: 'maintainer',
      prBody: '- [x] I have read the CLA Document and I hereby sign the CLA',
    }),
    false
  );
});

test('evaluateCheckboxSignature fails when the box is unchecked even if the author edited it', () => {
  assert.equal(
    cla.evaluateCheckboxSignature({
      prAuthorLogin: 'alice',
      senderLogin: 'alice',
      prBody: '- [ ] I have read the CLA Document and I hereby sign the CLA',
    }),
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

test('findMarkerComment finds the bot comment by hidden marker among other comments', () => {
  const comments = [
    { id: 1, body: 'unrelated comment' },
    { id: 2, body: `hello\n${cla.COMMENT_MARKER}\nmore text` },
  ];
  assert.equal(cla.findMarkerComment(comments), comments[1]);
});

test('findMarkerComment returns undefined when no comment carries the marker', () => {
  assert.equal(cla.findMarkerComment([{ id: 1, body: 'nothing here' }]), undefined);
  assert.equal(cla.findMarkerComment([]), undefined);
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
