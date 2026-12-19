'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const cla = require('./cla.js');
const run = require('./cla-run.js');

const SENTENCE = cla.SENTENCE;
const CHECKED = `- [x] ${SENTENCE}`;
const UNCHECKED = `- [ ] ${SENTENCE}`;

// =====================================================================
// Pure helpers
// =====================================================================

test('allowlist covers exactly the configured logins', () => {
  for (const login of ['tkhieu', 'dependabot[bot]', 'renovate[bot]', 'github-actions[bot]']) {
    assert.equal(cla.isAllowlisted(login), true, login);
  }
  for (const login of ['someone-else', '', undefined, 'renovate']) assert.equal(cla.isAllowlisted(login), false);
});

test('findSignature matches by numeric id and tolerates string ids', () => {
  const records = [{ login: 'alice', id: 111 }, { login: 'bob', id: 222 }];
  assert.deepEqual(cla.findSignature(records, '222'), { login: 'bob', id: 222 });
  assert.equal(cla.findSignature(records, 3), undefined);
  assert.equal(cla.findSignature(undefined, 1), undefined);
  assert.equal(cla.findSignature([{ login: 'x' }], undefined), undefined);
});

test('isRealSha accepts hex object ids and rejects the all-zero placeholder and junk', () => {
  assert.equal(cla.isRealSha('a'.repeat(40)), true);
  assert.equal(cla.isRealSha('0'.repeat(40)), false);
  assert.equal(cla.isRealSha(''), false);
  assert.equal(cla.isRealSha(undefined), false);
  assert.equal(cla.isRealSha('not-a-sha'), false);
});

test('hasCheckedBox requires a ticked box in front of the exact sentence', () => {
  assert.equal(cla.hasCheckedBox(CHECKED), true);
  assert.equal(cla.hasCheckedBox(`- [X] ${SENTENCE}`), true);
  assert.equal(cla.hasCheckedBox(`intro\n\n${CHECKED}\n\nmore`), true);
  assert.equal(cla.hasCheckedBox(UNCHECKED), false);
  assert.equal(cla.hasCheckedBox(`[x] ${SENTENCE}`), false);
  assert.equal(cla.hasCheckedBox('- [x] I agree to the terms'), false);
  assert.equal(cla.hasCheckedBox(undefined), false);
});

test('isSentenceComment matches only the whole sentence (trimmed, case-insensitive)', () => {
  assert.equal(cla.isSentenceComment(`  ${SENTENCE.toLowerCase()}  `), true);
  assert.equal(cla.isSentenceComment(`${SENTENCE}, thanks!`), false);
  assert.equal(cla.isSentenceComment(`\`${SENTENCE}\``), false);
  assert.equal(cla.isSentenceComment('recheck'), false);
});

test('normalizeActor only treats a User with a numeric id as able to sign', () => {
  assert.deepEqual(cla.normalizeActor({ __typename: 'User', login: 'a', databaseId: 5 }), { login: 'a', id: 5, isUser: true });
  assert.deepEqual(cla.normalizeActor({ type: 'User', login: 'a', id: 5 }), { login: 'a', id: 5, isUser: true });
  assert.equal(cla.normalizeActor({ __typename: 'Bot', login: 'renovate', databaseId: 9 }).isUser, false);
  assert.equal(cla.normalizeActor({ __typename: 'Mannequin', login: 'm' }).isUser, false);
  assert.equal(cla.normalizeActor(null).isUser, false);
});

test('bodyWrittenOnlyByAuthor: unedited body, or full history written only by the author', () => {
  const author = { login: 'bob', id: 2, isUser: true };
  const bob = { __typename: 'User', login: 'bob', databaseId: 2 };
  const maint = { __typename: 'User', login: 'maint', databaseId: 9 };
  const base = { author, lastEditedAt: null, lastEditor: null, bodyEdits: { totalCount: 0, editors: [], complete: true } };
  assert.equal(cla.bodyWrittenOnlyByAuthor(base), true);
  const edited = { ...base, lastEditedAt: 't', lastEditor: bob, bodyEdits: { totalCount: 2, editors: [bob, bob], complete: true } };
  assert.equal(cla.bodyWrittenOnlyByAuthor(edited), true);
  assert.equal(
    cla.bodyWrittenOnlyByAuthor({ ...edited, bodyEdits: { totalCount: 3, editors: [bob, maint, bob], complete: true } }),
    false,
    'a maintainer anywhere in the history disqualifies the body'
  );
  assert.equal(cla.bodyWrittenOnlyByAuthor({ ...edited, lastEditor: maint }), false);
  assert.equal(cla.bodyWrittenOnlyByAuthor({ ...edited, bodyEdits: { ...edited.bodyEdits, complete: false } }), false);
  assert.equal(
    cla.bodyWrittenOnlyByAuthor({ ...edited, bodyEdits: { totalCount: 2, editors: [bob, null], complete: true } }),
    false,
    'a deleted or invisible editor fails closed'
  );
  assert.equal(
    cla.bodyWrittenOnlyByAuthor({ ...edited, bodyEdits: { totalCount: 0, editors: [], complete: true } }),
    false,
    'edited but no visible history fails closed'
  );
  assert.equal(
    cla.bodyWrittenOnlyByAuthor({ ...base, bodyEdits: { totalCount: 1, editors: [bob], complete: true } }),
    false,
    'history without lastEditedAt is inconsistent and fails closed'
  );
});

test('isSigningComment needs the author account, the exact sentence and no edit ever', () => {
  const author = { login: 'bob', id: 2, isUser: true };
  const bob = { __typename: 'User', login: 'bob', databaseId: 2 };
  const ok = { author: bob, body: SENTENCE, lastEditedAt: null };
  assert.equal(cla.isSigningComment(ok, author), true);
  assert.equal(cla.isSigningComment({ ...ok, lastEditedAt: '2026-12-19T00:00:00Z' }, author), false);
  assert.equal(cla.isSigningComment({ ...ok, author: { __typename: 'User', login: 'bob', databaseId: 3 } }, author), false);
  assert.equal(cla.isSigningComment({ ...ok, author: { __typename: 'Bot', login: 'bob', databaseId: 2 } }, author), false);
  assert.equal(cla.isSigningComment({ ...ok, body: `${SENTENCE}!` }, author), false);
});

test('decideStatuses: success only when every PR at the SHA has a signed or allowlisted author', () => {
  const sha = 'a'.repeat(40);
  const alice = { login: 'alice', id: 1, isUser: true };
  const bob = { login: 'bob', id: 2, isUser: true };
  const openPRs = [
    { number: 1, headSha: sha, author: alice },
    { number: 2, headSha: sha, author: bob },
  ];
  const [d1] = cla.decideStatuses({ openPRs, records: [{ id: 1 }] });
  assert.equal(d1.state, 'failure');
  assert.deepEqual(d1.unsignedNumbers, [2]);
  assert.match(d1.description, /@bob/);
  const [d2] = cla.decideStatuses({ openPRs, records: [{ id: 1 }, { id: 2 }] });
  assert.equal(d2.state, 'success');
  const [d3] = cla.decideStatuses({ openPRs, records: [{ id: 1 }], unreadableAuthorIds: new Set([2]) });
  assert.equal(d3.state, 'error');
});

test('decideStatuses: an event can add its PR to a SHA (stricter) but never removes anyone', () => {
  const x = 'a'.repeat(40);
  const y = 'b'.repeat(40);
  const alice = { login: 'alice', id: 1, isUser: true };
  const bob = { login: 'bob', id: 2, isUser: true };
  const openPRs = [
    { number: 1, headSha: x, author: alice },
    { number: 2, headSha: y, author: bob },
  ];
  const event = { member: { number: 2, headSha: x, author: bob }, extraShas: [] };
  const byShaState = Object.fromEntries(cla.decideStatuses({ openPRs, records: [{ id: 1 }], event }).map((d) => [d.sha, d.state]));
  assert.deepEqual(byShaState, { [x]: 'failure', [y]: 'failure' });
});

test('status descriptions stay within the 140-character limit', () => {
  const sha = 'c'.repeat(40);
  const openPRs = Array.from({ length: 30 }, (_, i) => ({
    number: i + 1,
    headSha: sha,
    author: { login: `contributor-with-a-long-login-${i}`, id: 1000 + i, isUser: true },
  }));
  const [d] = cla.decideStatuses({ openPRs, records: [] });
  assert.ok(d.description.length <= 140);
});

test('comment bodies carry the marker; only bot-authored marker comments are recognized', () => {
  for (const kind of ['unsigned', 'signed', 'blocked']) {
    assert.ok(cla.buildCommentBody({ kind, claUrl: 'u', blockingPRs: [3] }).includes(cla.COMMENT_MARKER));
  }
  const body = cla.buildCommentBody({ kind: 'signed', claUrl: 'u' });
  assert.equal(cla.isMarkerComment({ body, viewerDidAuthor: true, author: null }), true);
  assert.equal(cla.isMarkerComment({ body, author: { __typename: 'Bot', login: 'github-actions' } }), true);
  assert.equal(cla.isMarkerComment({ body, author: { __typename: 'User', login: 'github-actions' } }), false);
  assert.equal(cla.isMarkerComment({ body: 'hi', viewerDidAuthor: true }), false);
  assert.match(cla.buildCommentBody({ kind: 'blocked', claUrl: 'u', blockingPRs: [3, 4] }), /#3, #4/);
});

// =====================================================================
// Fake GitHub: live pull request state served over GraphQL the way the
// real API shapes it, commit statuses, issue comments, and a signatures
// store that enforces the contents API's sha precondition.
// =====================================================================

const OWNER = 'onrise-factory';
const REPO = 'runtime';
const BOT_ACTOR = { __typename: 'Bot', login: 'github-actions', databaseId: 41898282 };

const USERS = {
  alice: { login: 'alice', id: 101, type: 'User' },
  bob: { login: 'bob', id: 102, type: 'User' },
  carol: { login: 'carol', id: 103, type: 'User' },
  dave: { login: 'dave', id: 104, type: 'User' },
  erin: { login: 'erin', id: 105, type: 'User' },
  frank: { login: 'frank', id: 106, type: 'User' },
  grace: { login: 'grace', id: 107, type: 'User' },
  maint: { login: 'maint', id: 900, type: 'User' },
  tkhieu: { login: 'tkhieu', id: 310085, type: 'User' },
  'renovate[bot]': { login: 'renovate[bot]', id: 29139614, type: 'Bot' },
  'other[bot]': { login: 'other[bot]', id: 555, type: 'Bot' },
};

let shaCounter = 0;
function newSha() {
  shaCounter += 1;
  return shaCounter.toString(16).padStart(40, 'a');
}

function httpError(status, message = `HTTP ${status}`) {
  const err = new Error(message);
  err.status = status;
  return err;
}

function toActor(user) {
  if (!user) return null;
  if (user.type === 'Bot') return { __typename: 'Bot', login: user.login.replace(/\[bot\]$/, ''), databaseId: user.id };
  return { __typename: 'User', login: user.login, databaseId: user.id };
}

class FakeStore {
  constructor({ records = [], exists = true, reachable = true, shape = 'object' } = {}) {
    this.exists = exists;
    this.reachable = reachable;
    this.records = records.map((r) => ({ ...r }));
    this.shape = shape;
    this.version = 1;
    this.writes = 0;
    this.failures = {};
    this.beforePut = undefined;
    const store = this;
    this.octokit = {
      rest: {
        repos: {
          async getContent({ owner, repo, path: p, ref }) {
            assert.deepEqual([owner, repo, p, ref], ['onrise-factory', 'cla-signatures', 'signatures/v1.0/cla.json', 'main']);
            if (store.failures.get) throw store.failures.get;
            if (!store.reachable || !store.exists) throw httpError(404, 'Not Found');
            const value = store.shape === 'array' ? store.records : { signedContributors: store.records };
            return { data: { content: Buffer.from(JSON.stringify(value)).toString('base64'), encoding: 'base64', sha: store.sha } };
          },
          async getBranch() {
            if (!store.reachable) throw httpError(404, 'Not Found');
            return { data: {} };
          },
          async createOrUpdateFileContents({ content, sha }) {
            if (store.beforePut) {
              const hook = store.beforePut;
              store.beforePut = undefined;
              hook(store);
            }
            if (store.failures.put) throw store.failures.put;
            if (store.exists && !sha) throw httpError(422, 'sha was not supplied');
            if (store.exists && sha !== store.sha) throw httpError(409, 'does not match');
            if (!store.exists && sha) throw httpError(409, 'file does not exist');
            const parsed = JSON.parse(Buffer.from(content, 'base64').toString('utf8'));
            store.records = parsed.signedContributors;
            store.exists = true;
            store.shape = 'object';
            store.version += 1;
            store.writes += 1;
            return { data: { content: { sha: store.sha } } };
          },
        },
      },
    };
  }

  get sha() {
    return `blob-${this.version}`;
  }

  // Another writer (another repository's CLA run) landing a record.
  externalAppend(record) {
    this.records = [...this.records, record];
    this.exists = true;
    this.version += 1;
  }

  ids() {
    return this.records.map((r) => Number(r.id));
  }
}

class FakeGitHub {
  constructor({ pageSize = 2, store = new FakeStore() } = {}) {
    this.pageSize = pageSize;
    this.store = store;
    this.prs = new Map();
    this.nextNumber = 1;
    this.nextCommentId = 1000;
    this.clock = Date.parse('2026-12-19T00:00:00Z');
    this.statuses = new Map();
    this.statusWrites = 0;
    this.commentWrites = 0;
    this.failures = {};
    this.listingLag = new Map(); // number -> { head } or { hidden: true }: what a lagging list shows
    this.graphqlCalls = [];
    const gh = this;
    this.rest = {
      repos: {
        async createCommitStatus({ owner, repo, sha, state, context, description }) {
          assert.equal(`${owner}/${repo}`, `${OWNER}/${REPO}`);
          if (gh.failures.createStatus) {
            const e = gh.failures.createStatus(sha, state);
            if (e) throw e;
          }
          assert.ok(['success', 'failure', 'error', 'pending'].includes(state));
          assert.ok(description.length <= 140);
          if (!gh.statuses.has(sha)) gh.statuses.set(sha, []);
          gh.statuses.get(sha).unshift({ state, description, context, creator: { login: 'github-actions[bot]' } });
          gh.statusWrites += 1;
        },
        async listCommitStatusesForRef({ ref }) {
          return { data: (gh.statuses.get(ref) || []).slice(0, 100) };
        },
      },
      issues: {
        async createComment({ issue_number, body }) {
          gh.commentWrites += 1;
          gh.prs.get(issue_number).comments.push({ id: gh.nextCommentId++, author: 'bot', body, lastEditedAt: null });
        },
        async updateComment({ comment_id, body }) {
          gh.commentWrites += 1;
          const c = gh.findComment(comment_id);
          c.body = body;
          c.lastEditedAt = gh.tick();
        },
        async deleteComment({ comment_id }) {
          gh.commentWrites += 1;
          for (const pr of gh.prs.values()) pr.comments = pr.comments.filter((c) => c.id !== comment_id);
        },
      },
    };
  }

  tick() {
    this.clock += 1000;
    return new Date(this.clock).toISOString();
  }

  // --- live-state mutations a test drives ---

  openPR(login, { head = newSha(), body = UNCHECKED } = {}) {
    const number = this.nextNumber++;
    this.prs.set(number, {
      number,
      author: USERS[login],
      head,
      body,
      open: true,
      edits: [],
      lastEditedAt: null,
      lastEditor: null,
      comments: [],
    });
    return number;
  }

  push(number, head = newSha()) {
    const pr = this.prs.get(number);
    const before = pr.head;
    pr.head = head;
    return before;
  }

  editBody(number, login, body) {
    const pr = this.prs.get(number);
    if (pr.edits.length === 0) pr.edits.push({ editor: pr.author }); // the original text, credited to the author
    pr.edits.push({ editor: USERS[login] });
    pr.body = body;
    pr.lastEditedAt = this.tick();
    pr.lastEditor = USERS[login];
  }

  comment(number, login, body) {
    const id = this.nextCommentId++;
    this.prs.get(number).comments.push({ id, author: USERS[login], body, lastEditedAt: null });
    return id;
  }

  editComment(id, body) {
    const c = this.findComment(id);
    c.body = body;
    c.lastEditedAt = this.tick();
  }

  findComment(id) {
    for (const pr of this.prs.values()) {
      const c = pr.comments.find((x) => x.id === id);
      if (c) return c;
    }
    throw new Error(`no comment ${id}`);
  }

  close(number) {
    this.prs.get(number).open = false;
  }

  reopen(number) {
    this.prs.get(number).open = true;
  }

  // --- observations ---

  statusOf(sha) {
    const list = (this.statuses.get(sha) || []).filter((s) => s.context === 'cla');
    return list[0];
  }

  openPRs() {
    return [...this.prs.values()].filter((p) => p.open).sort((a, b) => a.number - b.number);
  }

  markers(number) {
    return this.prs.get(number).comments.filter((c) => c.author === 'bot' && c.body.includes(cla.COMMENT_MARKER));
  }

  // --- GraphQL, shaped like the real API ---

  page(list, after) {
    const start = after ? Number(after) : 0;
    const nodes = list.slice(start, start + this.pageSize);
    return { nodes, pageInfo: { hasNextPage: start + nodes.length < list.length, endCursor: String(start + nodes.length) } };
  }

  commentNode(c) {
    const fromBot = c.author === 'bot';
    return {
      databaseId: c.id,
      url: `https://github.com/${OWNER}/${REPO}/pull/x#issuecomment-${c.id}`,
      body: c.body,
      lastEditedAt: c.lastEditedAt,
      viewerDidAuthor: fromBot,
      author: fromBot ? BOT_ACTOR : toActor(c.author),
    };
  }

  commentsConn(pr, after) {
    const { nodes, pageInfo } = this.page(pr.comments, after);
    return { pageInfo, nodes: nodes.map((c) => this.commentNode(c)) };
  }

  editsConn(pr, after) {
    const newestFirst = pr.edits.slice().reverse();
    const { nodes, pageInfo } = this.page(newestFirst, after);
    return { totalCount: newestFirst.length, pageInfo, nodes: nodes.map((e) => ({ editor: toActor(e.editor) })) };
  }

  prNode(pr) {
    const lag = this.listingLag.get(pr.number);
    return {
      number: pr.number,
      url: `https://github.com/${OWNER}/${REPO}/pull/${pr.number}`,
      headRefOid: lag && lag.head ? lag.head : pr.head,
      body: pr.body,
      lastEditedAt: pr.lastEditedAt,
      author: toActor(pr.author),
      editor: toActor(pr.lastEditor),
      userContentEdits: this.editsConn(pr, null),
      comments: this.commentsConn(pr, null),
    };
  }

  async graphql(query, vars) {
    const op = /query\s+(\w+)/.exec(query)[1];
    this.graphqlCalls.push(op);
    const failure = this.failures[op];
    if (failure) {
      const err = typeof failure === 'function' ? failure(vars) : failure;
      if (err) throw err;
    }
    assert.equal(vars.owner, OWNER);
    assert.equal(vars.name, REPO);
    if (op === 'ClaOpenPullRequests') {
      const listed = this.openPRs().filter((p) => !(this.listingLag.get(p.number) || {}).hidden);
      const { nodes, pageInfo } = this.page(listed, vars.after);
      return { repository: { pullRequests: { pageInfo, nodes: nodes.map((p) => this.prNode(p)) } } };
    }
    const pr = this.prs.get(vars.number);
    if (op === 'ClaPullRequestComments') return { repository: { pullRequest: { comments: this.commentsConn(pr, vars.after) } } };
    if (op === 'ClaPullRequestEdits') return { repository: { pullRequest: { userContentEdits: this.editsConn(pr, vars.after) } } };
    throw new Error(`unknown operation ${op}`);
  }
}

// --- event contexts, built from the world as the webhook would carry them ---

function restUser(user) {
  return { login: user.login, id: user.id, type: user.type };
}

function prEvent(gh, action, number, extra = {}) {
  const pr = gh.prs.get(number);
  return {
    eventName: 'pull_request_target',
    repo: { owner: OWNER, repo: REPO },
    payload: {
      action,
      number,
      pull_request: { number, head: { sha: extra.head || pr.head }, user: restUser(pr.author), body: pr.body },
      before: extra.before,
    },
  };
}

function commentEvent(number, action = 'created') {
  return {
    eventName: 'issue_comment',
    repo: { owner: OWNER, repo: REPO },
    payload: { action, issue: { number, pull_request: {} }, comment: { body: 'recheck' } },
  };
}

function makeCore() {
  const failed = [];
  const warnings = [];
  return { setFailed: (m) => failed.push(m), warning: (m) => warnings.push(m), failed, warnings };
}

process.env.CLA_SIGNATURES_PAT = 'test-credential';

async function reconcile(gh, context = commentEvent(1)) {
  const core = makeCore();
  await run({
    github: gh,
    context,
    core,
    getOctokit: () => gh.store.octokit,
    options: { now: () => gh.clock, append: { sleep: async () => {}, retryDelayMs: 0 } },
  });
  return core;
}

const signed = (login) => ({ login, id: USERS[login].id });

// =====================================================================
// The fake store enforces the sha precondition
// =====================================================================

test('fake store rejects a write against a stale sha (409) and a missing sha (422)', async () => {
  const store = new FakeStore({ records: [signed('alice')] });
  const api = store.octokit.rest.repos;
  const { data } = await api.getContent({ owner: 'onrise-factory', repo: 'cla-signatures', path: 'signatures/v1.0/cla.json', ref: 'main' });
  store.externalAppend(signed('bob'));
  const content = Buffer.from(JSON.stringify({ signedContributors: [] })).toString('base64');
  await assert.rejects(api.createOrUpdateFileContents({ content, sha: data.sha }), (e) => e.status === 409);
  await assert.rejects(api.createOrUpdateFileContents({ content }), (e) => e.status === 422);
  assert.deepEqual(store.ids(), [101, 102]);
});

// =====================================================================
// Compare-and-swap appends
// =====================================================================

function sigApiFor(store) {
  // The same contents API calls cla-run.js makes, minus the GitHub plumbing.
  return {
    async getFile() {
      if (!store.exists) throw httpError(404);
      return { sha: store.sha, records: store.records.map((r) => ({ ...r })) };
    },
    async putFile({ records, sha }) {
      const content = Buffer.from(cla.serializeSignatures(records)).toString('base64');
      await store.octokit.rest.repos.createOrUpdateFileContents({ content, sha });
    },
  };
}

const noWait = { sleep: async () => {}, retryDelayMs: 0 };

test('appendSignatures retries after a conflicting write and keeps both writers\' records', async () => {
  const store = new FakeStore({ records: [signed('alice')] });
  store.beforePut = (s) => s.externalAppend(signed('carol'));
  const result = await cla.appendSignatures(sigApiFor(store), [signed('bob')], noWait);
  assert.deepEqual(store.ids(), [101, 103, 102]);
  assert.deepEqual(result.records.map((r) => r.id), [101, 103, 102]);
  assert.equal(store.writes, 1);
});

test('appendSignatures does not duplicate an id another writer landed meanwhile', async () => {
  const store = new FakeStore({ records: [] });
  store.beforePut = (s) => s.externalAppend(signed('bob'));
  const result = await cla.appendSignatures(sigApiFor(store), [signed('bob'), signed('bob')], noWait);
  assert.deepEqual(store.ids(), [102]);
  assert.deepEqual(result.appended, []);
  assert.equal(store.writes, 0);
});

test('appendSignatures creates the file when it does not exist yet', async () => {
  const store = new FakeStore({ exists: false, records: [] });
  await cla.appendSignatures(sigApiFor(store), [signed('bob')], noWait);
  assert.deepEqual(store.ids(), [102]);
});

test('appendSignatures gives up after a bounded number of conflicts', async () => {
  const store = new FakeStore({ records: [] });
  const api = sigApiFor(store);
  let puts = 0;
  const conflicting = { getFile: api.getFile, putFile: async (args) => { puts += 1; store.externalAppend({ login: `x${puts}`, id: 5000 + puts }); return api.putFile(args); } };
  await assert.rejects(cla.appendSignatures(conflicting, [signed('bob')], { ...noWait, maxAttempts: 4 }), /kept changing/);
  assert.equal(puts, 4);
  assert.ok(!store.ids().includes(102));
});

test('appendSignatures stops retrying at its deadline', async () => {
  const store = new FakeStore({ records: [] });
  const api = sigApiFor(store);
  let t = 0;
  let puts = 0;
  const conflicting = { getFile: api.getFile, putFile: async (args) => { puts += 1; store.externalAppend({ login: 'x', id: 7000 + puts }); return api.putFile(args); } };
  await assert.rejects(
    cla.appendSignatures(conflicting, [signed('bob')], { maxAttempts: 100, deadlineMs: 5000, retryDelayMs: 1000, now: () => t, sleep: async (ms) => { t += ms; } }),
    /kept changing/
  );
  assert.ok(puts <= 6, `stopped after ${puts} attempts`);
});

test('appendSignatures propagates a non-conflict write error without retrying', async () => {
  const store = new FakeStore({ records: [] });
  store.failures.put = httpError(500);
  await assert.rejects(cla.appendSignatures(sigApiFor(store), [signed('bob')], noWait), (e) => e.status === 500);
});

// =====================================================================
// Reconcile against the fake: signing paths
// =====================================================================

test('checkbox ticked at open by the author records a signature and passes', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
  assert.deepEqual(gh.store.ids(), [102]);
  assert.equal(gh.store.records[0].method, 'checkbox');
});

test('checkbox ticked later by the author (body edited only by them) passes', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  gh.editBody(n, 'bob', CHECKED);
  await reconcile(gh, prEvent(gh, 'edited', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
});

test('a maintainer ticking the box is rejected', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  gh.editBody(n, 'maint', CHECKED);
  const core = await reconcile(gh, prEvent(gh, 'edited', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  assert.deepEqual(gh.store.ids(), []);
  assert.deepEqual(core.failed, []);
});

test('a body the author ticked stops counting once a maintainer has edited it, unless already recorded', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  gh.editBody(n, 'maint', `${CHECKED}\n\nfixed a typo`); // the run for "opened" never happened
  await reconcile(gh, prEvent(gh, 'edited', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  assert.deepEqual(gh.store.ids(), []);

  gh.comment(n, 'bob', SENTENCE); // the author can still sign by comment
  await reconcile(gh, commentEvent(n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
});

test('a recorded checkbox signature is permanent even if the body is later edited by someone else', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  await reconcile(gh, prEvent(gh, 'opened', n));
  gh.editBody(n, 'maint', UNCHECKED);
  await reconcile(gh, prEvent(gh, 'edited', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
});

test('a signing comment by the author passes; by anyone else, or by a bot, it does not', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  gh.comment(n, 'maint', SENTENCE);
  gh.comment(n, 'carol', SENTENCE);
  gh.comment(n, 'other[bot]', SENTENCE);
  await reconcile(gh, commentEvent(n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  gh.comment(n, 'bob', SENTENCE);
  await reconcile(gh, commentEvent(n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
  assert.deepEqual(gh.store.ids(), [102]);
  assert.equal(gh.store.records[0].method, 'comment');
});

test('an edited comment never counts: neither the author editing their own, nor a maintainer rewriting it', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  const own = gh.comment(n, 'bob', 'looks good');
  gh.editComment(own, SENTENCE);
  const rewritten = gh.comment(n, 'bob', 'thanks for the review');
  gh.editComment(rewritten, SENTENCE); // a maintainer with edit rights forging consent
  const sentenceThenEdited = gh.comment(n, 'bob', SENTENCE);
  gh.editComment(sentenceThenEdited, SENTENCE); // edited, even if to the same text, before any run saw it
  await reconcile(gh, commentEvent(n, 'edited'));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  assert.deepEqual(gh.store.ids(), []);
});

test('a comment signature recorded before the comment was edited stays recorded', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  const id = gh.comment(n, 'bob', SENTENCE);
  await reconcile(gh, commentEvent(n));
  gh.editComment(id, 'never mind');
  await reconcile(gh, commentEvent(n, 'edited'));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
});

test('allowlisted authors pass without a store write; other bots fail', async () => {
  const gh = new FakeGitHub();
  const a = gh.openPR('tkhieu');
  const r = gh.openPR('renovate[bot]');
  const o = gh.openPR('other[bot]');
  await reconcile(gh);
  assert.equal(gh.statusOf(gh.prs.get(a).head).state, 'success');
  assert.equal(gh.statusOf(gh.prs.get(r).head).state, 'success');
  assert.equal(gh.statusOf(gh.prs.get(o).head).state, 'failure');
  assert.equal(gh.store.writes, 0);
});

test('a store written as a bare array (older format) is read, and rewritten in the object shape', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [{ name: 'alice', id: 101 }], shape: 'array' }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob', { body: CHECKED });
  await reconcile(gh);
  assert.equal(gh.statusOf(gh.prs.get(a).head).state, 'success');
  assert.equal(gh.statusOf(gh.prs.get(b).head).state, 'success');
  assert.deepEqual(gh.store.ids(), [101, 102]);
});

test('pagination: finds a signing comment and PRs beyond the first page', async () => {
  const gh = new FakeGitHub({ pageSize: 2 });
  const numbers = ['alice', 'carol', 'dave', 'bob'].map((u) => gh.openPR(u));
  const last = numbers[3];
  for (let i = 0; i < 5; i += 1) gh.comment(last, 'maint', `review note ${i}`);
  gh.editBody(last, 'bob', 'description v2');
  gh.editBody(last, 'bob', 'description v3');
  gh.comment(last, 'bob', SENTENCE);
  await reconcile(gh);
  assert.equal(gh.statusOf(gh.prs.get(last).head).state, 'success');
  for (const n of numbers.slice(0, 3)) assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
  assert.ok(gh.graphqlCalls.includes('ClaPullRequestComments'));
});

test('pagination: a maintainer edit deep in a long description history still disqualifies the checkbox', async () => {
  const gh = new FakeGitHub({ pageSize: 2 });
  const n = gh.openPR('bob');
  gh.editBody(n, 'maint', 'v2');
  for (let i = 0; i < 4; i += 1) gh.editBody(n, 'bob', `v${3 + i}`);
  gh.editBody(n, 'bob', CHECKED);
  await reconcile(gh);
  assert.ok(gh.graphqlCalls.includes('ClaPullRequestEdits'));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'failure');
});

// =====================================================================
// Shared head SHAs
// =====================================================================

test('reviewer case: unsigned B moves onto signed A\'s SHA; that SHA turns red', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob');
  const x = gh.prs.get(a).head;
  await reconcile(gh, prEvent(gh, 'opened', b));
  assert.equal(gh.statusOf(x).state, 'success');
  const y = gh.push(b, x);
  await reconcile(gh, prEvent(gh, 'synchronize', b, { before: y }));
  assert.equal(gh.statusOf(x).state, 'failure');
  assert.match(gh.statusOf(x).description, /@bob/);
});

test('reviewer case with a lagging list: the list still shows B at Y, the event says X; X still turns red', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob');
  const x = gh.prs.get(a).head;
  await reconcile(gh);
  const y = gh.push(b, x);
  gh.listingLag.set(b, { head: y });
  await reconcile(gh, prEvent(gh, 'synchronize', b, { before: y }));
  assert.equal(gh.statusOf(x).state, 'failure');
});

test('a sibling missing from a lagging list cannot turn the event PR\'s SHA green', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob', { head: gh.prs.get(a).head });
  gh.listingLag.set(b, { hidden: true });
  await reconcile(gh, prEvent(gh, 'opened', b));
  assert.equal(gh.statusOf(gh.prs.get(a).head).state, 'failure');
});

test('when B leaves the shared SHA, the SHA it moved off turns green again', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const x = gh.prs.get(a).head;
  const b = gh.openPR('bob', { head: x });
  await reconcile(gh, prEvent(gh, 'opened', b));
  assert.equal(gh.statusOf(x).state, 'failure');
  gh.push(b);
  await reconcile(gh, prEvent(gh, 'synchronize', b, { before: x }));
  assert.equal(gh.statusOf(x).state, 'success');
  assert.equal(gh.statusOf(gh.prs.get(b).head).state, 'failure');
});

test('closing the unsigned PR on a shared SHA turns the SHA green for the remaining PR', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const x = gh.prs.get(a).head;
  const b = gh.openPR('bob', { head: x });
  await reconcile(gh);
  assert.equal(gh.statusOf(x).state, 'failure');
  gh.close(b);
  await reconcile(gh, prEvent(gh, 'closed', b));
  assert.equal(gh.statusOf(x).state, 'success');
});

test('one signature turns every PR of that author green, including PRs it was not posted on', async () => {
  const gh = new FakeGitHub();
  const p1 = gh.openPR('bob');
  const p2 = gh.openPR('bob');
  await reconcile(gh);
  gh.comment(p1, 'bob', SENTENCE);
  await reconcile(gh, commentEvent(p1));
  assert.equal(gh.statusOf(gh.prs.get(p1).head).state, 'success');
  assert.equal(gh.statusOf(gh.prs.get(p2).head).state, 'success');
});

// =====================================================================
// Bot comment
// =====================================================================

test('bot comment: explains how to sign, then switches to signed; duplicates and impostor markers are handled', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob');
  await reconcile(gh);
  assert.equal(gh.markers(n).length, 1);
  assert.match(gh.markers(n)[0].body, /Sign it in one of two ways/);
  gh.comment(n, 'carol', `fake ${cla.COMMENT_MARKER}`);
  gh.prs.get(n).comments.push({ id: 99999, author: 'bot', body: gh.markers(n)[0].body, lastEditedAt: null }); // a racing duplicate
  gh.comment(n, 'bob', SENTENCE);
  await reconcile(gh, commentEvent(n));
  const markers = gh.markers(n);
  assert.equal(markers.length, 1);
  assert.match(markers[0].body, /CLA is signed/);
  assert.ok(gh.prs.get(n).comments.some((c) => c.author === USERS.carol), 'never touches a user\'s comment');
});

test('bot comment: a signed author blocked by an unsigned sibling is told which PR blocks them', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob', { head: gh.prs.get(a).head });
  await reconcile(gh);
  assert.match(gh.markers(a)[0].body, new RegExp(`#${b}`));
  assert.match(gh.markers(b)[0].body, /Sign it in one of two ways/);
});

test('an unchanged world produces no new statuses and no comment writes', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  gh.openPR('alice');
  gh.openPR('bob');
  await reconcile(gh);
  const statusWrites = gh.statusWrites;
  const commentWrites = gh.commentWrites;
  await reconcile(gh);
  await reconcile(gh);
  assert.equal(gh.statusWrites, statusWrites);
  assert.equal(gh.commentWrites, commentWrites);
});

// =====================================================================
// Fail closed
// =====================================================================

function assertNoSuccess(gh) {
  for (const [sha, list] of gh.statuses) {
    assert.notEqual(list[0].state, 'success', `${sha} must not be success`);
  }
}

test('fail closed: the very first read (signatures store) failing marks the event SHA and every live head error', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob');
  gh.store.failures.get = httpError(500);
  const core = await reconcile(gh, prEvent(gh, 'synchronize', b));
  assert.equal(gh.statusOf(gh.prs.get(a).head).state, 'error');
  assert.equal(gh.statusOf(gh.prs.get(b).head).state, 'error');
  assert.match(gh.statusOf(gh.prs.get(b).head).description, /signatures store/);
  assert.equal(core.failed.length, 1);
});

test('fail closed: an unreachable store (404 on the file and on the branch) is an error, not an empty store', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ reachable: false }) });
  const n = gh.openPR('bob', { body: CHECKED });
  const core = await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.equal(core.failed.length, 1);
});

test('a missing store file on a reachable branch reads as an empty store', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ exists: false }) });
  const n = gh.openPR('bob', { body: CHECKED });
  await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
  assert.deepEqual(gh.store.ids(), [102]);
});

test('fail closed: a missing store credential, or a credential client that throws, is an error on the event SHA', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  const saved = process.env.CLA_SIGNATURES_PAT;
  delete process.env.CLA_SIGNATURES_PAT;
  try {
    const core = await reconcile(gh, prEvent(gh, 'opened', n));
    assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
    assert.equal(core.failed.length, 1);
  } finally {
    process.env.CLA_SIGNATURES_PAT = saved;
  }
  const gh2 = new FakeGitHub();
  const m = gh2.openPR('bob', { body: CHECKED });
  const core2 = makeCore();
  await run({ github: gh2, context: prEvent(gh2, 'opened', m), core: core2, getOctokit: () => { throw new Error('bad token'); } });
  assert.equal(gh2.statusOf(gh2.prs.get(m).head).state, 'error');
});

test('fail closed: listing open PRs failing marks the pull_request_target event SHA error', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  gh.failures.ClaOpenPullRequests = httpError(502);
  const core = await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.match(gh.statusOf(gh.prs.get(n).head).description, /list open pull requests/);
  assert.equal(core.failed.length, 1);
});

test('fail closed: listing failing on a comment event (no trustworthy SHA) publishes nothing and fails the job', async () => {
  const gh = new FakeGitHub();
  gh.openPR('bob', { body: CHECKED });
  gh.failures.ClaOpenPullRequests = new Error('GraphQL: something went wrong');
  const core = await reconcile(gh, commentEvent(1));
  assert.equal(gh.statuses.size, 0);
  assert.equal(core.failed.length, 1);
});

test('fail closed: a malformed GraphQL response is an error, not an empty list', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  gh.graphql = async () => ({ repository: null });
  const core = await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: unreadable comment pages for an unsigned author make only that author\'s SHA error', async () => {
  const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: [signed('alice')] }) });
  const a = gh.openPR('alice');
  const b = gh.openPR('bob');
  for (let i = 0; i < 3; i += 1) gh.comment(b, 'maint', `note ${i}`);
  gh.failures.ClaPullRequestComments = (vars) => (vars.number === b ? httpError(500) : undefined);
  const core = await reconcile(gh, commentEvent(b));
  assert.equal(gh.statusOf(gh.prs.get(b).head).state, 'error');
  assert.equal(gh.statusOf(gh.prs.get(a).head).state, 'success');
  assert.equal(core.failed.length, 1);
});

test('fail closed: an unreadable description history never yields checkbox consent', async () => {
  const gh = new FakeGitHub({ pageSize: 2 });
  const n = gh.openPR('bob');
  for (let i = 0; i < 3; i += 1) gh.editBody(n, 'bob', `v${i}`);
  gh.editBody(n, 'bob', CHECKED);
  gh.failures.ClaPullRequestEdits = httpError(500);
  await reconcile(gh, prEvent(gh, 'edited', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.deepEqual(gh.store.ids(), []);
});

test('fail closed: a signature that cannot be recorded is an error, never success', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  gh.store.failures.put = httpError(500);
  const core = await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.match(gh.statusOf(gh.prs.get(n).head).description, /record a signature/);
  assert.equal(core.failed.length, 1);
  delete gh.store.failures.put;
  await reconcile(gh, commentEvent(n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'success');
});

test('fail closed: a status write failing is followed by an error status attempt and a failed job', async () => {
  const gh = new FakeGitHub();
  const n = gh.openPR('bob', { body: CHECKED });
  gh.failures.createStatus = (sha, state) => (state === 'success' ? httpError(500) : undefined);
  const core = await reconcile(gh, prEvent(gh, 'opened', n));
  assert.equal(gh.statusOf(gh.prs.get(n).head).state, 'error');
  assert.equal(core.failed.length, 1);
  assertNoSuccess(gh);
});

test('eventInfo: the payload only names SHAs and a stricter membership, never consent', () => {
  const head = 'd'.repeat(40);
  const before = 'e'.repeat(40);
  const base = { eventName: 'pull_request_target', payload: { pull_request: { number: 4, head: { sha: head }, user: { login: 'bob', id: 102, type: 'User' } } } };
  const sync = run.eventInfo({ ...base, payload: { ...base.payload, action: 'synchronize', before } });
  assert.deepEqual(sync.errorShas, [head]);
  assert.deepEqual(sync.extraShas, [before]);
  assert.deepEqual(sync.member, { number: 4, headSha: head, author: { login: 'bob', id: 102, isUser: true } });
  const closed = run.eventInfo({ ...base, payload: { ...base.payload, action: 'closed' } });
  assert.deepEqual(closed.extraShas, [head]);
  assert.equal(closed.member, undefined);
  assert.deepEqual(run.eventInfo({ eventName: 'issue_comment', payload: {} }), { errorShas: [], extraShas: [], member: undefined });
  assert.deepEqual(Object.keys(sync).sort(), ['errorShas', 'extraShas', 'member']);
});

// =====================================================================
// Convergence: random live-state histories with runs dropped arbitrarily.
// After the final run, every live head's status must match an oracle
// computed straight from the live state and the store.
// =====================================================================

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// Independent statement of the consent rules, over the fake's own model.
function liveEvidence(gh) {
  const ids = new Set();
  for (const pr of gh.openPRs()) {
    const author = pr.author;
    if (author.type !== 'User' || cla.isAllowlisted(author.login)) continue; // allowlisted authors are never recorded
    const bodyOk =
      /^\s*-\s*\[[xX]\]\s*I have read the CLA Document and I hereby sign the CLA\s*$/im.test(pr.body) &&
      pr.edits.every((e) => e.editor === author);
    const commentOk = pr.comments.some(
      (c) => c.author === author && c.lastEditedAt === null && c.body.trim().toLowerCase() === SENTENCE.toLowerCase()
    );
    if (bodyOk || commentOk) ids.add(author.id);
  }
  return ids;
}

function oracle(gh) {
  const storeIds = new Set(gh.store.ids());
  const bySha = new Map();
  for (const pr of gh.openPRs()) {
    if (!bySha.has(pr.head)) bySha.set(pr.head, []);
    bySha.get(pr.head).push(pr);
  }
  const expected = new Map();
  for (const [sha, prs] of bySha) {
    const ok = prs.every((p) => cla.isAllowlisted(p.author.login) || storeIds.has(p.author.id));
    expected.set(sha, ok ? 'success' : 'failure');
  }
  return expected;
}

const AUTHORS = ['alice', 'bob', 'carol', 'dave', 'erin', 'frank', 'grace', 'tkhieu', 'renovate[bot]'];

function randomStep(gh, rnd) {
  const pick = (list) => list[Math.floor(rnd() * list.length)];
  const open = gh.openPRs();
  const all = [...gh.prs.values()];
  const kind = open.length === 0 ? 'open' : pick(['open', 'open', 'push', 'push-shared', 'sign', 'chatter', 'chatter', 'impostor', 'edit-comment', 'edit-comment', 'edit-comment', 'tick', 'maint-edit', 'untick', 'close', 'reopen', 'recheck']);
  if (kind === 'open') {
    const head = open.length > 0 && rnd() < 0.4 ? pick(open).head : newSha();
    const n = gh.openPR(pick(AUTHORS), { head, body: rnd() < 0.2 ? CHECKED : UNCHECKED });
    return prEvent(gh, 'opened', n);
  }
  const pr = pick(open);
  switch (kind) {
    case 'push':
    case 'push-shared': {
      const target = kind === 'push-shared' ? pick(open).head : newSha();
      const before = gh.push(pr.number, target);
      return prEvent(gh, 'synchronize', pr.number, { before });
    }
    case 'sign':
      gh.comment(pr.number, pr.author.login, SENTENCE);
      return commentEvent(pr.number);
    case 'chatter':
      gh.comment(pr.number, rnd() < 0.7 ? pr.author.login : 'maint', 'thanks, will update');
      return commentEvent(pr.number);
    case 'impostor':
      gh.comment(pr.number, 'maint', SENTENCE);
      return commentEvent(pr.number);
    case 'edit-comment': {
      const c = pick(pr.comments.filter((x) => x.author !== 'bot').concat([undefined]));
      if (!c) return commentEvent(pr.number);
      gh.editComment(c.id, rnd() < 0.5 ? SENTENCE : 'changed my mind');
      return commentEvent(pr.number, 'edited');
    }
    case 'tick':
      gh.editBody(pr.number, pr.author.login, CHECKED);
      return prEvent(gh, 'edited', pr.number);
    case 'maint-edit':
      gh.editBody(pr.number, 'maint', rnd() < 0.5 ? CHECKED : `${pr.body}\n\nedited by a maintainer`);
      return prEvent(gh, 'edited', pr.number);
    case 'untick':
      gh.editBody(pr.number, pr.author.login, UNCHECKED);
      return prEvent(gh, 'edited', pr.number);
    case 'close':
      gh.close(pr.number);
      return prEvent(gh, 'closed', pr.number);
    case 'reopen': {
      const closed = all.filter((p) => !p.open);
      if (closed.length === 0) return commentEvent(pr.number);
      const r = pick(closed);
      gh.reopen(r.number);
      return prEvent(gh, 'reopened', r.number);
    }
    default:
      gh.comment(pr.number, pick(['maint', 'carol']), 'recheck');
      return commentEvent(pr.number);
  }
}

test('convergence: after random histories with dropped and failing runs, the final run matches the oracle', async () => {
  let comparedStatuses = 0;
  for (let seed = 1; seed <= 200; seed += 1) {
    const rnd = mulberry32(seed);
    const initial = rnd() < 0.5 ? [signed('alice')] : [];
    const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: initial }) });
    // Exactly the authors that some run which got as far as reading evidence
    // saw with live durable consent: those, and only those, must be recorded.
    const observed = new Set(initial.map((r) => r.id));
    const observe = () => {
      for (const id of liveEvidence(gh)) observed.add(id);
    };
    let lastEvent = commentEvent(1);
    const steps = 5 + Math.floor(rnd() * 25);
    for (let i = 0; i < steps; i += 1) {
      lastEvent = randomStep(gh, rnd);
      const roll = rnd();
      if (roll < 0.35) {
        observe(); // this run happens
        await reconcile(gh, lastEvent);
      } else if (roll < 0.45) {
        gh.failures.ClaOpenPullRequests = httpError(502); // this run happens but fails before reading evidence
        await reconcile(gh, lastEvent);
        delete gh.failures.ClaOpenPullRequests;
      } else if (roll < 0.5) {
        observe(); // this run races another repository's writer on the store
        gh.store.beforePut = (s) => s.externalAppend({ login: 'elsewhere', id: 8000 + i });
        await reconcile(gh, lastEvent);
        gh.store.beforePut = undefined;
      } // otherwise: the run was cancelled while pending
    }
    observe(); // the run that survives in the concurrency group
    await reconcile(gh, lastEvent);

    const ctx = `seed ${seed}`;
    const recorded = gh.store.ids().filter((id) => id < 8000);
    assert.equal(new Set(gh.store.ids()).size, gh.store.ids().length, `${ctx}: no duplicate signatures`);
    assert.deepEqual(new Set(recorded), observed, `${ctx}: recorded signatures are exactly the observed consents`);
    for (const [sha, state] of oracle(gh)) {
      const status = gh.statusOf(sha);
      assert.ok(status, `${ctx}: ${sha} has a status`);
      assert.equal(status.state, state, `${ctx}: ${sha}`);
      comparedStatuses += 1;
    }
  }
  assert.ok(comparedStatuses > 300, `compared ${comparedStatuses} statuses`);
});

// =====================================================================
// Workflow wiring
// =====================================================================

test('workflow: serialized by one concurrency group, job name differs from the status context', () => {
  const yml = fs.readFileSync(path.join(__dirname, '..', 'workflows', 'cla.yml'), 'utf8');
  assert.match(yml, /concurrency:\s*\n\s+group: cla-\$\{\{ github\.repository \}\}\s*\n\s+cancel-in-progress: false/);
  assert.match(yml, /\n {2}reconcile:\n/);
  assert.doesNotMatch(yml, /\n {2}cla:\n/);
  assert.match(yml, /types: \[opened, reopened, synchronize, edited, closed\]/);
  assert.match(yml, /issue_comment:\s*\n\s+types: \[created, edited\]/);
  assert.doesNotMatch(yml, /\n\s+if:/, 'no job filter: every run in the group must be a full reconcile');
  const runner = fs.readFileSync(path.join(__dirname, 'cla-run.js'), 'utf8') + fs.readFileSync(path.join(__dirname, 'cla.js'), 'utf8');
  assert.doesNotMatch(runner, /cla-lock|acquireLock|releaseLock|createRef|deleteRef/);
});