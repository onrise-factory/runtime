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
  ghost: { login: 'ghost', id: 10137, type: 'User' },
  'renovate[bot]': { login: 'renovate[bot]', id: 29139614, type: 'Bot' },
  'other[bot]': { login: 'other[bot]', id: 555, type: 'Bot' },
};

const sha = (c) => c.repeat(40);

// =====================================================================
// Pure helpers
// =====================================================================

test('hasCheckedBox requires a ticked box in front of the exact sentence', () => {
  assert.equal(cla.hasCheckedBox(CHECKED), true);
  assert.equal(cla.hasCheckedBox(`- [X] ${SENTENCE}`), true);
  assert.equal(cla.hasCheckedBox(`intro\n\n${CHECKED}\n\nmore`), true);
  assert.equal(cla.hasCheckedBox(UNCHECKED), false);
  assert.equal(cla.hasCheckedBox(`[x] ${SENTENCE}`), false);
  assert.equal(cla.hasCheckedBox('- [x] I agree to the terms'), false);
  assert.equal(cla.hasCheckedBox(undefined), false);
  assert.equal(cla.hasCheckedBox(null), false);
});

test('isSentenceComment matches only the whole sentence (trimmed, case-insensitive)', () => {
  assert.equal(cla.isSentenceComment(`  ${SENTENCE.toLowerCase()}  `), true);
  assert.equal(cla.isSentenceComment(`${SENTENCE}, thanks!`), false);
  assert.equal(cla.isSentenceComment(`\`${SENTENCE}\``), false);
  assert.equal(cla.isSentenceComment('recheck'), false);
});

test('findSignature matches by numeric id and rejects junk ids', () => {
  const records = [{ login: 'alice', id: 111 }, { login: 'bob', id: '222' }];
  assert.deepEqual(cla.findSignature(records, 222), { login: 'bob', id: '222' });
  assert.equal(cla.findSignature(records, 3), undefined);
  assert.equal(cla.findSignature(records, '111'), undefined, 'the looked-up id must be a number');
  assert.equal(cla.findSignature(undefined, 1), undefined);
  assert.equal(cla.findSignature([{ login: 'x' }], undefined), undefined);
});

test('isRealSha accepts full object ids and rejects the all-zero placeholder and junk', () => {
  assert.equal(cla.isRealSha(sha('a')), true);
  assert.equal(cla.isRealSha('a'.repeat(64)), true);
  assert.equal(cla.isRealSha(sha('0')), false);
  assert.equal(cla.isRealSha('abc1234'), false);
  assert.equal(cla.isRealSha(undefined), false);
});

test('normalizeActor: only a live User with every field present can sign; ghost and placeholders cannot', () => {
  assert.deepEqual(cla.normalizeActor({ __typename: 'User', login: 'a', databaseId: 5 }), { login: 'a', id: 5, type: 'User', isUser: true });
  assert.deepEqual(cla.normalizeActor({ type: 'User', login: 'a', id: 5 }), { login: 'a', id: 5, type: 'User', isUser: true });
  assert.equal(cla.normalizeActor({ __typename: 'Bot', login: 'renovate', databaseId: 9 }).login, 'renovate[bot]');
  assert.equal(cla.normalizeActor({ __typename: 'Bot', login: 'renovate', databaseId: 9 }).isUser, false);
  assert.equal(cla.normalizeActor({ __typename: 'Mannequin', login: 'm', databaseId: 3 }).isUser, false);
  assert.equal(cla.normalizeActor({ __typename: 'Organization', login: 'o', databaseId: 3 }).isUser, false);
  assert.equal(cla.normalizeActor({ type: 'User', login: 'ghost', id: 10137 }).isUser, false, 'deleted-account placeholder');
  assert.equal(cla.normalizeActor({ type: 'User', login: 'Ghost', id: 77 }).isUser, false, 'placeholder login, any id');
  assert.equal(cla.normalizeActor({ type: 'User', login: 'someone', id: cla.GHOST_ID }).isUser, false, 'placeholder id, any login');
  assert.equal(cla.normalizeActor({ type: 'User', login: 'a' }).isUser, false, 'missing id');
  assert.equal(cla.normalizeActor({ type: 'User', id: 5 }).isUser, false, 'missing login');
  assert.equal(cla.normalizeActor({ login: 'a', id: 5 }).isUser, false, 'missing type');
  assert.equal(cla.normalizeActor({ type: 'User', login: 'a', id: '5' }).isUser, false, 'string id');
  assert.equal(cla.normalizeActor({ type: 'User', login: 'a', id: 0 }).isUser, false);
  assert.equal(cla.normalizeActor(null).isUser, false);
});

test('isAllowlisted pins each allowlisted login to its account type', () => {
  const n = cla.normalizeActor;
  assert.equal(cla.isAllowlisted(n({ type: 'User', login: 'tkhieu', id: 1 })), true);
  assert.equal(cla.isAllowlisted(n({ type: 'Bot', login: 'renovate[bot]', id: 2 })), true);
  assert.equal(cla.isAllowlisted(n({ __typename: 'Bot', login: 'dependabot', databaseId: 3 })), true);
  assert.equal(cla.isAllowlisted(n({ __typename: 'Bot', login: 'github-actions', databaseId: 4 })), true);
  assert.equal(cla.isAllowlisted(n({ type: 'Bot', login: 'tkhieu', id: 1 })), false, 'right login, wrong type');
  assert.equal(cla.isAllowlisted(n({ type: 'User', login: 'renovate[bot]', id: 2 })), false, 'right login, wrong type');
  assert.equal(cla.isAllowlisted(n({ type: 'Bot', login: 'other[bot]', id: 5 })), false);
  assert.equal(cla.isAllowlisted(n({ type: 'User', login: 'tkhieu' })), false, 'missing id');
  assert.equal(cla.isAllowlisted(undefined), false);
});

// --- event-borne consent -----------------------------------------------------

const live = (login, body = UNCHECKED, number = 7) => ({ number, author: cla.normalizeActor(USERS[login]), body });
const restUser = (user) => ({ login: user.login, id: user.id, type: user.type });

function commentPayload({ commenter = 'bob', sender = commenter, body = SENTENCE, action = 'created', number = 7 } = {}) {
  return {
    action,
    issue: { number, pull_request: { url: 'x' } },
    comment: { id: 55, html_url: `https://github.com/${OWNER}/${REPO}/pull/${number}#issuecomment-55`, body, user: restUser(USERS[commenter]) },
    sender: restUser(USERS[sender]),
  };
}

function prPayload({ action, author = 'bob', sender = author, body = CHECKED, from, number = 7 } = {}) {
  const payload = {
    action,
    number,
    pull_request: { number, html_url: `https://github.com/${OWNER}/${REPO}/pull/${number}`, user: restUser(USERS[author]), body, head: { sha: sha('d') } },
    sender: restUser(USERS[sender]),
  };
  if (from !== undefined) payload.changes = { body: { from } };
  return payload;
}

test('eventConsent: a new sentence comment by the live author, sent by the author, signs', () => {
  const { consent } = cla.eventConsent('issue_comment', commentPayload(), live('bob'));
  assert.equal(consent.method, 'comment');
  assert.equal(consent.author.id, 102);
  assert.equal(consent.evidence.comment_id, 55);
});

test('eventConsent: comments that must never sign', () => {
  const reject = (payload, pr = live('bob'), why) => assert.equal(cla.eventConsent('issue_comment', payload, pr).consent, undefined, why);
  reject(commentPayload({ commenter: 'maint' }), undefined, 'a maintainer');
  reject(commentPayload({ commenter: 'other[bot]' }), undefined, 'a bot');
  reject(commentPayload({ commenter: 'ghost' }), live('ghost'), 'a deleted account, even as the PR author');
  reject(commentPayload({ sender: 'maint' }), undefined, 'sender is not the commenter');
  reject(commentPayload({ action: 'edited' }), undefined, 'an edit');
  reject(commentPayload({ body: `${SENTENCE}!` }), undefined, 'not the exact sentence');
  reject(commentPayload({ number: 8 }), undefined, 'a comment on another PR');
  const noUser = commentPayload();
  delete noUser.comment.user.type;
  reject(noUser, undefined, 'commenter type missing');
  const noId = commentPayload();
  delete noId.comment.id;
  reject(noId, undefined, 'comment id missing');
  const noSender = commentPayload();
  delete noSender.sender;
  reject(noSender, undefined, 'sender missing');
  const notPr = commentPayload();
  delete notPr.issue.pull_request;
  reject(notPr, undefined, 'not a pull request');
  reject(commentPayload(), { number: 7, author: cla.normalizeActor({ type: 'User', login: 'bob' }), body: '' }, 'live author id missing');
});

test('eventConsent: the author ticking the box at open signs', () => {
  const { consent } = cla.eventConsent('pull_request_target', prPayload({ action: 'opened' }), live('bob', CHECKED));
  assert.equal(consent.method, 'checkbox');
  assert.equal(consent.author.id, 102);
});

test('eventConsent: the author\'s own edit from unticked to ticked signs, including after a maintainer edit', () => {
  const afterMaintainerEdit = `${UNCHECKED}\n\nmaintainer fixed the summary`;
  const { consent } = cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from: afterMaintainerEdit, body: CHECKED }), live('bob', CHECKED));
  assert.equal(consent.method, 'checkbox');
  assert.ok(cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from: null, body: CHECKED }), live('bob', CHECKED)).consent, 'empty previous body');
});

test('eventConsent: ticks that must never sign', () => {
  const reject = (payload, pr, why) => assert.equal(cla.eventConsent('pull_request_target', payload, pr).consent, undefined, why);
  reject(prPayload({ action: 'edited', sender: 'maint', from: UNCHECKED }), live('bob', CHECKED), 'a maintainer ticking the box');
  reject(prPayload({ action: 'opened', sender: 'maint' }), live('bob', CHECKED), 'a PR opened by someone else on the author\'s behalf');
  reject(prPayload({ action: 'edited', from: CHECKED }), live('bob', CHECKED), 'the author editing around a box already ticked');
  reject(prPayload({ action: 'edited' }), live('bob', CHECKED), 'an edit without changes.body (title or base edit)');
  reject({ ...prPayload({ action: 'edited' }), changes: { body: {} } }, live('bob', CHECKED), 'changes.body.from missing');
  reject({ ...prPayload({ action: 'edited' }), changes: { body: { from: 3 } } }, live('bob', CHECKED), 'changes.body.from malformed');
  reject(prPayload({ action: 'edited', from: UNCHECKED }), live('bob', UNCHECKED), 'live body no longer ticked');
  reject(prPayload({ action: 'edited', from: UNCHECKED, body: UNCHECKED }), live('bob', CHECKED), 'the event body was not ticked (a later maintainer tick)');
  reject(prPayload({ action: 'opened', author: 'ghost' }), live('ghost', CHECKED), 'a deleted account');
  reject(prPayload({ action: 'opened', author: 'renovate[bot]' }), live('renovate[bot]', CHECKED), 'a bot');
  reject(prPayload({ action: 'synchronize' }), live('bob', CHECKED), 'a push');
  reject(prPayload({ action: 'reopened' }), live('bob', CHECKED), 'a reopen');
  const noType = prPayload({ action: 'opened' });
  delete noType.sender.type;
  reject(noType, live('bob', CHECKED), 'sender type missing');
  const noUrl = prPayload({ action: 'opened' });
  delete noUrl.pull_request.html_url;
  reject(noUrl, live('bob', CHECKED), 'evidence url missing');
});

// --- durable comment fallback -----------------------------------------------

const author = cla.normalizeActor(USERS.bob);
const durable = (over = {}) => ({
  id: 9,
  url: 'https://example.test/c/9',
  body: SENTENCE,
  lastEditedAt: null,
  author: { __typename: 'User', login: 'bob', databaseId: 102 },
  ...over,
});

test('isDurableSigningComment: an unedited sentence comment by the author counts', () => {
  assert.equal(cla.isDurableSigningComment(durable(), author), true);
});

test('isDurableSigningComment: missing fields, edits, ghosts and non-User authors never count', () => {
  const withoutKey = durable();
  delete withoutKey.lastEditedAt;
  assert.equal(cla.isDurableSigningComment(withoutKey, author), false, 'lastEditedAt key missing');
  assert.equal(cla.isDurableSigningComment(durable({ lastEditedAt: undefined }), author), false, 'lastEditedAt undefined');
  assert.equal(cla.isDurableSigningComment(durable({ lastEditedAt: '2026-12-19T00:00:00Z' }), author), false, 'edited');
  assert.equal(cla.isDurableSigningComment(durable({ author: null }), author), false, 'deleted author');
  assert.equal(cla.isDurableSigningComment(durable({ author: { login: 'bob', databaseId: 102 } }), author), false, '__typename missing');
  assert.equal(cla.isDurableSigningComment(durable({ author: { __typename: 'Bot', login: 'bob', databaseId: 102 } }), author), false);
  assert.equal(cla.isDurableSigningComment(durable({ author: { __typename: 'User', login: 'bob' } }), author), false, 'databaseId missing');
  assert.equal(cla.isDurableSigningComment(durable({ author: { __typename: 'User', login: 'maint', databaseId: 900 } }), author), false);
  const ghost = cla.normalizeActor(USERS.ghost);
  assert.equal(cla.isDurableSigningComment(durable({ author: { __typename: 'User', login: 'ghost', databaseId: 10137 } }), ghost), false);
  assert.equal(cla.isDurableSigningComment(durable({ id: undefined }), author), false, 'comment id missing');
  assert.equal(cla.isDurableSigningComment(durable({ url: undefined }), author), false, 'comment url missing');
  assert.equal(cla.isDurableSigningComment(durable({ body: 'lgtm' }), author), false);
});

// --- membership and decisions -----------------------------------------------

test('buildMembership: listing and strong read disagreeing on a head count the PR at both SHAs', () => {
  const alice = cla.normalizeActor(USERS.alice);
  const bob = cla.normalizeActor(USERS.bob);
  const listed = [
    { number: 1, headSha: sha('a'), author: alice },
    { number: 2, headSha: sha('b'), author: bob },
  ];
  const m = cla.buildMembership({ listed, strong: { number: 2, open: true, headSha: sha('a'), author: bob } });
  assert.deepEqual(m.get(sha('a')).map((x) => x.number), [1, 2]);
  assert.deepEqual(m.get(sha('b')).map((x) => x.number), [2]);
  const closed = cla.buildMembership({ listed, strong: { number: 2, open: false, headSha: sha('c'), author: bob } });
  assert.equal(closed.has(sha('c')), false, 'a closed PR adds nothing');
  assert.deepEqual(closed.get(sha('b')).map((x) => x.number), [2], 'but the listing keeps it (stricter)');
});

test('decideStatuses: success only when every PR at the SHA has a signed or allowlisted author', () => {
  const alice = cla.normalizeActor(USERS.alice);
  const bob = cla.normalizeActor(USERS.bob);
  const membership = cla.buildMembership({ listed: [{ number: 1, headSha: sha('a'), author: alice }, { number: 2, headSha: sha('a'), author: bob }] });
  const [d1] = cla.decideStatuses({ membership, records: [{ id: 101 }] });
  assert.equal(d1.state, 'failure');
  assert.deepEqual(d1.unsignedNumbers, [2]);
  assert.match(d1.description, /@bob/);
  assert.equal(cla.decideStatuses({ membership, records: [{ id: 101 }, { id: 102 }] })[0].state, 'success');
  assert.equal(cla.decideStatuses({ membership, records: [{ id: 101 }], unreadableAuthorIds: new Set([102]) })[0].state, 'error');
  assert.equal(cla.decideStatuses({ membership, records: [{ id: 101 }], unrecordedAuthorIds: new Set([102]) })[0].state, 'error');
  const forced = cla.decideStatuses({ membership, records: [{ id: 101 }, { id: 102 }], forceErrorShas: new Map([[sha('a'), 'forced']]) });
  assert.equal(forced[0].state, 'error');
  assert.deepEqual(cla.decideStatuses({ membership, targets: [sha('f')], records: [] }).map((d) => d.sha), [sha('a')], 'a target without members is left alone');
});

test('status descriptions stay within the 140-character limit', () => {
  const listed = Array.from({ length: 30 }, (_, i) => ({
    number: i + 1,
    headSha: sha('c'),
    author: cla.normalizeActor({ type: 'User', login: `contributor-with-a-long-login-${i}`, id: 1000 + i }),
  }));
  const [d] = cla.decideStatuses({ membership: cla.buildMembership({ listed }), records: [] });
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
// Fake GitHub: live pull request state served over REST and GraphQL the
// way the real API shapes it, commit statuses, issues, and a signatures
// store that enforces the contents API's sha precondition. Every world
// mutation returns the webhook context GitHub would deliver for it.
// =====================================================================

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
    this.reads = 0;
    this.failures = {};
    this.beforePut = undefined;
    const store = this;
    this.octokit = {
      rest: {
        repos: {
          async getContent({ owner, repo, path: p, ref }) {
            assert.deepEqual([owner, repo, p, ref], ['onrise-factory', 'cla-signatures', 'signatures/v1.0/cla.json', 'main']);
            store.reads += 1;
            if (store.failures.get) throw store.failures.get;
            if (!store.reachable || !store.exists) throw httpError(404, 'Not Found');
            const value = store.shape === 'array' ? store.records : { signedContributors: store.records };
            return { data: { content: Buffer.from(JSON.stringify(value)).toString('base64'), encoding: 'base64', sha: store.sha } };
          },
          async getBranch() {
            if (!store.reachable) throw httpError(404, 'Not Found');
            return { data: {} };
          },
          async createOrUpdateFileContents({ content, sha: given }) {
            if (store.beforePut) {
              const hook = store.beforePut;
              store.beforePut = undefined;
              hook(store);
            }
            if (store.failures.put) throw store.failures.put;
            if (store.exists && !given) throw httpError(422, 'sha was not supplied');
            if (store.exists && given !== store.sha) throw httpError(409, 'does not match');
            if (!store.exists && given) throw httpError(409, 'file does not exist');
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
    this.omitLastEditedAt = false;
    this.graphqlCalls = [];
    this.restCalls = [];
    this.labels = new Set();
    this.issues = [];
    const gh = this;
    const fail = (name, ...args) => {
      const f = gh.failures[name];
      const err = typeof f === 'function' ? f(...args) : f;
      if (err) throw err;
    };
    this.rest = {
      pulls: {
        async get({ owner, repo, pull_number }) {
          assert.equal(`${owner}/${repo}`, `${OWNER}/${REPO}`);
          gh.restCalls.push('pulls.get');
          fail('pullsGet', pull_number);
          const pr = gh.prs.get(pull_number);
          if (!pr) throw httpError(404);
          return {
            data: {
              number: pr.number,
              state: pr.open ? 'open' : 'closed',
              merged: pr.merged,
              head: { sha: pr.head },
              user: restUser(pr.author),
              body: pr.body,
            },
          };
        },
      },
      repos: {
        async createCommitStatus({ owner, repo, sha: target, state, context, description }) {
          assert.equal(`${owner}/${repo}`, `${OWNER}/${REPO}`);
          fail('createStatus', target, state);
          assert.ok(['success', 'failure', 'error', 'pending'].includes(state));
          assert.ok(description.length <= 140);
          if (!gh.statuses.has(target)) gh.statuses.set(target, []);
          gh.statuses.get(target).unshift({ state, description, context, creator: { login: 'github-actions[bot]' } });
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
        async getLabel({ name }) {
          fail('getLabel');
          if (!gh.labels.has(name)) throw httpError(404);
          return { data: { name } };
        },
        async createLabel({ name }) {
          fail('createLabel');
          if (gh.labels.has(name)) throw httpError(422);
          gh.labels.add(name);
          return { data: { name } };
        },
        async listForRepo({ state, labels, per_page, page }) {
          fail('listIssues');
          const matching = gh.issues.filter((i) => i.state === state && i.labels.includes(labels));
          return { data: matching.slice((page - 1) * per_page, page * per_page).map((i) => ({ ...i })) };
        },
        async create({ title, body, labels }) {
          fail('createIssue');
          for (const l of labels) if (!gh.labels.has(l)) throw httpError(422, 'label does not exist');
          const issue = { number: 5000 + gh.issues.length, title, body, labels, state: 'open' };
          gh.issues.push(issue);
          return { data: { ...issue } };
        },
      },
    };
  }

  tick() {
    this.clock += 1000;
    return new Date(this.clock).toISOString();
  }

  // --- webhook contexts, as GitHub would deliver them ---

  prContext(action, number, { sender, extra = {} } = {}) {
    const pr = this.prs.get(number);
    return {
      eventName: 'pull_request_target',
      repo: { owner: OWNER, repo: REPO },
      payload: {
        action,
        number,
        pull_request: {
          number,
          html_url: `https://github.com/${OWNER}/${REPO}/pull/${number}`,
          head: { sha: pr.head },
          user: restUser(pr.author),
          body: pr.body,
          merged: pr.merged,
        },
        sender: restUser(sender || pr.author),
        ...extra,
      },
    };
  }

  commentContext(action, number, comment, sender) {
    return {
      eventName: 'issue_comment',
      repo: { owner: OWNER, repo: REPO },
      payload: {
        action,
        issue: { number, pull_request: { url: `https://api.github.com/repos/${OWNER}/${REPO}/pulls/${number}` } },
        comment: {
          id: comment.id,
          html_url: `https://github.com/${OWNER}/${REPO}/pull/${number}#issuecomment-${comment.id}`,
          body: comment.body,
          user: restUser(comment.author),
        },
        sender: restUser(sender),
      },
    };
  }

  // --- live-state mutations a test drives; each returns its event ---

  openPR(login, { head = newSha(), body = UNCHECKED } = {}) {
    const number = this.nextNumber++;
    this.prs.set(number, { number, author: USERS[login], head, body, open: true, merged: false, comments: [] });
    return this.prContext('opened', number);
  }

  push(number, head = newSha()) {
    const pr = this.prs.get(number);
    const before = pr.head;
    pr.head = head;
    return this.prContext('synchronize', number, { extra: { before } });
  }

  editBody(number, login, body) {
    const pr = this.prs.get(number);
    const from = pr.body;
    pr.body = body;
    return this.prContext('edited', number, { sender: USERS[login], extra: { changes: { body: { from } } } });
  }

  editTitle(number, login) {
    return this.prContext('edited', number, { sender: USERS[login], extra: { changes: { title: { from: 'old title' } } } });
  }

  comment(number, login, body) {
    const c = { id: this.nextCommentId++, author: USERS[login], body, lastEditedAt: null };
    this.prs.get(number).comments.push(c);
    return this.commentContext('created', number, c, USERS[login]);
  }

  editComment(id, body, login) {
    const c = this.findComment(id);
    c.body = body;
    c.lastEditedAt = this.tick();
    const number = [...this.prs.values()].find((p) => p.comments.includes(c)).number;
    return this.commentContext('edited', number, c, login ? USERS[login] : c.author);
  }

  findComment(id) {
    for (const pr of this.prs.values()) {
      const c = pr.comments.find((x) => x.id === id);
      if (c) return c;
    }
    throw new Error(`no comment ${id}`);
  }

  close(number, { merged = false } = {}) {
    const pr = this.prs.get(number);
    pr.open = false;
    pr.merged = merged;
    return this.prContext('closed', number);
  }

  reopen(number) {
    this.prs.get(number).open = true;
    return this.prContext('reopened', number);
  }

  // --- observations ---

  head(number) {
    return this.prs.get(number).head;
  }

  state(number) {
    const s = this.statusOf(this.head(number));
    return s && s.state;
  }

  statusOf(target) {
    const list = (this.statuses.get(target) || []).filter((s) => s.context === 'cla');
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
    const node = {
      databaseId: c.id,
      url: `https://github.com/${OWNER}/${REPO}/pull/x#issuecomment-${c.id}`,
      body: c.body,
      lastEditedAt: c.lastEditedAt,
      viewerDidAuthor: fromBot,
      author: fromBot ? BOT_ACTOR : toActor(c.author),
    };
    if (this.omitLastEditedAt) delete node.lastEditedAt;
    return node;
  }

  commentsConn(pr, after) {
    const { nodes, pageInfo } = this.page(pr.comments, after);
    return { pageInfo, nodes: nodes.map((c) => this.commentNode(c)) };
  }

  prNode(pr) {
    const lag = this.listingLag.get(pr.number);
    return {
      number: pr.number,
      headRefOid: lag && lag.head ? lag.head : pr.head,
      author: toActor(pr.author),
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
    throw new Error(`unknown operation ${op}`);
  }
}

function makeCore() {
  const failed = [];
  const warnings = [];
  const infos = [];
  return { setFailed: (m) => failed.push(m), warning: (m) => warnings.push(m), info: (m) => infos.push(m), failed, warnings, infos };
}

process.env.CLA_SIGNATURES_PAT = 'test-credential';

const runOptions = (gh) => ({ now: () => gh.clock, append: { sleep: async () => {}, retryDelayMs: 0 } });

async function runRecord(gh, context) {
  const core = makeCore();
  await run.record({ github: gh, context, core, getOctokit: () => gh.store.octokit, options: runOptions(gh) });
  return core;
}

async function runReconcile(gh, context, recordResult = 'success') {
  const core = makeCore();
  await run.reconcile({ github: gh, context, core, getOctokit: () => gh.store.octokit, options: { ...runOptions(gh), recordResult } });
  return core;
}

// One workflow run: record, then reconcile (which `needs: record` and runs
// even when record failed, seeing its result).
async function deliver(gh, context) {
  const record = await runRecord(gh, context);
  const reconcile = await runReconcile(gh, context, record.failed.length > 0 ? 'failure' : 'success');
  return { record, reconcile };
}

async function runAudit(gh, context) {
  const core = makeCore();
  await run.audit({ github: gh, context, core, getOctokit: () => gh.store.octokit });
  return core;
}

const num = (context) => context.payload.number || context.payload.issue.number;
const commentId = (context) => context.payload.comment.id;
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
  return {
    async getFile() {
      if (!store.exists) throw httpError(404);
      return { sha: store.sha, records: store.records.map((r) => ({ ...r })) };
    },
    async putFile({ records, sha: given }) {
      const content = Buffer.from(cla.serializeSignatures(records)).toString('base64');
      await store.octokit.rest.repos.createOrUpdateFileContents({ content, sha: given });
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

test('appendSignatures is idempotent and does not duplicate an id another writer landed meanwhile', async () => {
  const store = new FakeStore({ records: [] });
  store.beforePut = (s) => s.externalAppend(signed('bob'));
  const result = await cla.appendSignatures(sigApiFor(store), [signed('bob'), signed('bob')], noWait);
  assert.deepEqual(store.ids(), [102]);
  assert.deepEqual(result.appended, []);
  assert.equal(store.writes, 0);
  await cla.appendSignatures(sigApiFor(store), [signed('bob')], noWait);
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
// Event filtering
// =====================================================================

test('comments on issues that are not pull requests run neither record nor reconcile', async () => {
  const gh = new FakeGitHub();
  gh.openPR('bob');
  const context = {
    eventName: 'issue_comment',
    repo: { owner: OWNER, repo: REPO },
    payload: {
      action: 'created',
      issue: { number: 1 },
      comment: { id: 1, html_url: 'x', body: SENTENCE, user: restUser(USERS.bob) },
      sender: restUser(USERS.bob),
    },
  };
  const { record, reconcile } = await deliver(gh, context);
  assert.deepEqual([record.failed, reconcile.failed], [[], []]);
  assert.deepEqual(gh.graphqlCalls, []);
  assert.deepEqual(gh.restCalls, []);
  assert.equal(gh.store.reads, 0);
  assert.equal(gh.statuses.size, 0);
  assert.equal(run.isPullRequestEvent(context), false);
});

test('record reads nothing for events that cannot sign', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob');
  const n = num(opened);
  for (const context of [opened, gh.push(n), gh.comment(n, 'bob', 'thanks'), gh.editTitle(n, 'bob'), gh.close(n), gh.reopen(n)]) {
    const core = await runRecord(gh, context);
    assert.deepEqual(core.failed, []);
  }
  assert.deepEqual(gh.restCalls, []);
  assert.equal(gh.store.reads, 0);
});

// =====================================================================
// Signing paths
// =====================================================================

test('checkbox ticked at open by the author records a signature and passes', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob', { body: CHECKED }));
  await deliver(gh, gh.prContext('opened', n));
  assert.equal(gh.state(n), 'success');
  assert.deepEqual(gh.store.ids(), [102]);
  assert.equal(gh.store.records[0].method, 'checkbox');
});

test('checkbox ticked later by the author passes', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob');
  const n = num(opened);
  await deliver(gh, opened);
  assert.equal(gh.state(n), 'failure');
  await deliver(gh, gh.editBody(n, 'bob', CHECKED));
  assert.equal(gh.state(n), 'success');
});

test('a maintainer ticking the box never counts', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  const { record } = await deliver(gh, gh.editBody(n, 'maint', CHECKED));
  assert.equal(gh.state(n), 'failure');
  assert.deepEqual(gh.store.ids(), []);
  assert.deepEqual(record.failed, []);
  // The author later editing around the maintainer's tick is no transition.
  await deliver(gh, gh.editBody(n, 'bob', `${CHECKED}\n\nadded context`));
  assert.equal(gh.state(n), 'failure');
  assert.deepEqual(gh.store.ids(), []);
});

test('the author ticking the box after a maintainer edited the description counts', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  await deliver(gh, gh.editBody(n, 'maint', `${UNCHECKED}\n\nmaintainer rewrote the summary`));
  assert.equal(gh.state(n), 'failure');
  await deliver(gh, gh.editBody(n, 'bob', `${CHECKED}\n\nmaintainer rewrote the summary`));
  assert.equal(gh.state(n), 'success');
  assert.deepEqual(gh.store.ids(), [102]);
});

test('a title-only edit with the box ticked records nothing', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.prs.get(n).body = CHECKED; // ticked by someone, with no event delivered
  await deliver(gh, gh.editTitle(n, 'bob'));
  assert.deepEqual(gh.store.ids(), []);
  assert.equal(gh.state(n), 'failure');
});

test('a recorded checkbox signature is permanent even if the body is later edited by someone else', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob', { body: CHECKED }));
  await deliver(gh, gh.prContext('opened', n));
  await deliver(gh, gh.editBody(n, 'maint', UNCHECKED));
  assert.equal(gh.state(n), 'success');
});

test('a signing comment by the author passes; by anyone else, a bot or a deleted account, it does not', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  for (const who of ['maint', 'carol', 'other[bot]', 'ghost']) await deliver(gh, gh.comment(n, who, SENTENCE));
  assert.equal(gh.state(n), 'failure');
  assert.deepEqual(gh.store.ids(), []);
  await deliver(gh, gh.comment(n, 'bob', SENTENCE));
  assert.equal(gh.state(n), 'success');
  assert.deepEqual(gh.store.ids(), [102]);
  assert.equal(gh.store.records[0].method, 'comment');
});

test('an edited comment never counts: neither the author editing their own, nor a maintainer rewriting it', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  const own = commentId(gh.comment(n, 'bob', 'looks good'));
  await deliver(gh, gh.editComment(own, SENTENCE));
  const rewritten = commentId(gh.comment(n, 'bob', 'thanks for the review'));
  await deliver(gh, gh.editComment(rewritten, SENTENCE, 'maint'));
  assert.equal(gh.state(n), 'failure');
  assert.deepEqual(gh.store.ids(), []);
});

test('a comment signature recorded before the comment was edited stays recorded', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  const signing = gh.comment(n, 'bob', SENTENCE);
  await deliver(gh, signing);
  await deliver(gh, gh.editComment(commentId(signing), 'never mind'));
  assert.equal(gh.state(n), 'success');
});

test('durable fallback: an unedited signing comment whose record failed is recorded by a later recheck', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.store.failures.put = httpError(500);
  const signing = gh.comment(n, 'bob', SENTENCE);
  const first = await deliver(gh, signing);
  assert.equal(first.record.failed.length, 1);
  assert.equal(gh.state(n), 'error');
  delete gh.store.failures.put;
  await deliver(gh, gh.comment(n, 'bob', 'recheck'));
  assert.equal(gh.state(n), 'success');
  assert.deepEqual(gh.store.ids(), [102]);
});

test('durable fallback rejects a comment whose lastEditedAt field is missing', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.prs.get(n).comments.push({ id: 4242, author: USERS.bob, body: SENTENCE, lastEditedAt: null }); // no event delivered
  gh.omitLastEditedAt = true;
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'failure');
  gh.omitLastEditedAt = false;
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'success');
});

test('no durable checkbox path: a ticked body whose record failed is not recovered by recheck; ticking again is', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.store.failures.put = httpError(500);
  await deliver(gh, gh.editBody(n, 'bob', CHECKED));
  assert.equal(gh.state(n), 'error');
  delete gh.store.failures.put;
  await deliver(gh, gh.comment(n, 'bob', 'recheck'));
  assert.equal(gh.state(n), 'failure');
  await deliver(gh, gh.editBody(n, 'bob', UNCHECKED));
  await deliver(gh, gh.editBody(n, 'bob', CHECKED));
  assert.equal(gh.state(n), 'success');
});

test('allowlisted authors pass without a store write; other bots fail', async () => {
  const gh = new FakeGitHub();
  const a = num(gh.openPR('tkhieu', { body: CHECKED }));
  const r = num(gh.openPR('renovate[bot]'));
  const o = num(gh.openPR('other[bot]'));
  await deliver(gh, gh.prContext('opened', a));
  assert.equal(gh.state(a), 'success');
  assert.equal(gh.state(r), 'success');
  assert.equal(gh.state(o), 'failure');
  assert.equal(gh.store.writes, 0);
});

test('a store written as a bare array (older format) is read, and rewritten in the object shape', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [{ name: 'alice', id: 101 }], shape: 'array' }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob', { body: CHECKED }));
  await deliver(gh, gh.prContext('opened', b));
  assert.equal(gh.state(a), 'success');
  assert.equal(gh.state(b), 'success');
  assert.deepEqual(gh.store.ids(), [101, 102]);
  assert.equal(gh.store.shape, 'object');
});

test('pagination: finds PRs and a durable signing comment beyond the first page', async () => {
  const gh = new FakeGitHub({ pageSize: 2 });
  const numbers = ['alice', 'carol', 'dave', 'bob'].map((u) => num(gh.openPR(u)));
  const last = numbers[3];
  for (let i = 0; i < 5; i += 1) gh.comment(last, 'maint', `review note ${i}`);
  gh.prs.get(last).comments.push({ id: 4343, author: USERS.bob, body: SENTENCE, lastEditedAt: null });
  await deliver(gh, gh.comment(last, 'maint', 'recheck'));
  assert.equal(gh.state(last), 'success');
  for (const n of numbers.slice(0, 3)) assert.equal(gh.state(n), 'failure');
  assert.ok(gh.graphqlCalls.includes('ClaPullRequestComments'));
});

// =====================================================================
// Shared head SHAs and stale events
// =====================================================================

test('unsigned B moves onto signed A\'s SHA: that SHA turns red', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  const x = gh.head(a);
  await deliver(gh, gh.prContext('opened', b));
  assert.equal(gh.statusOf(x).state, 'success');
  await deliver(gh, gh.push(b, x));
  assert.equal(gh.statusOf(x).state, 'failure');
  assert.match(gh.statusOf(x).description, /@bob/);
});

test('B leaves shared X and a delayed earlier B event runs last: X ends green for signed A', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const x = gh.head(a);
  const b = num(gh.openPR('bob'));
  const ontoX = gh.push(b, x); // B joins X ...
  const offX = gh.push(b); // ... and leaves it again
  await deliver(gh, offX);
  assert.equal(gh.statusOf(x).state, 'success');
  await deliver(gh, ontoX); // the earlier event, delivered late, runs last
  assert.equal(gh.statusOf(x).state, 'success');
  assert.equal(gh.state(b), 'failure');
  // The same with an event for B's opening arriving last.
  await deliver(gh, gh.prContext('opened', b));
  assert.equal(gh.statusOf(x).state, 'success');
});

test('lagging listing: the list still shows B at Y while it is at X; the strong read counts B at both', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  const x = gh.head(a);
  await deliver(gh, gh.prContext('opened', b));
  const sync = gh.push(b, x);
  gh.listingLag.set(b, { head: sync.payload.before });
  await deliver(gh, sync);
  assert.equal(gh.statusOf(x).state, 'failure');
  assert.equal(gh.statusOf(sync.payload.before).state, 'failure');
  gh.listingLag.clear();
  await deliver(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.statusOf(x).state, 'failure');
});

test('a PR hidden from a lagging list is still counted at its live head through the strong read', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const opened = gh.openPR('bob', { head: gh.head(a) });
  gh.listingLag.set(num(opened), { hidden: true });
  await deliver(gh, opened);
  assert.equal(gh.state(a), 'failure');
});

test('closing the unsigned PR on a shared SHA turns the SHA green for the remaining PR', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const x = gh.head(a);
  const b = num(gh.openPR('bob', { head: x }));
  await deliver(gh, gh.prContext('opened', b));
  assert.equal(gh.statusOf(x).state, 'failure');
  await deliver(gh, gh.close(b));
  assert.equal(gh.statusOf(x).state, 'success');
});

test('one signature turns every PR of that author green, including PRs it was not posted on', async () => {
  const gh = new FakeGitHub();
  const p1 = num(gh.openPR('bob'));
  const p2 = num(gh.openPR('bob'));
  await deliver(gh, gh.prContext('opened', p2));
  await deliver(gh, gh.comment(p1, 'bob', SENTENCE));
  assert.equal(gh.state(p1), 'success');
  assert.equal(gh.state(p2), 'success');
});

// =====================================================================
// Bot comment
// =====================================================================

test('bot comment: explains how to sign, then switches to signed; duplicates and impostor markers are handled', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  await deliver(gh, gh.prContext('opened', n));
  assert.equal(gh.markers(n).length, 1);
  assert.match(gh.markers(n)[0].body, /Sign it in one of two ways/);
  gh.comment(n, 'carol', `fake ${cla.COMMENT_MARKER}`);
  gh.prs.get(n).comments.push({ id: 99999, author: 'bot', body: gh.markers(n)[0].body, lastEditedAt: null }); // a racing duplicate
  await deliver(gh, gh.comment(n, 'bob', SENTENCE));
  const markers = gh.markers(n);
  assert.equal(markers.length, 1);
  assert.match(markers[0].body, /CLA is signed/);
  assert.ok(gh.prs.get(n).comments.some((c) => c.author === USERS.carol), 'never touches a user\'s comment');
});

test('bot comment: a signed author blocked by an unsigned sibling is told which PR blocks them', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob', { head: gh.head(a) }));
  await deliver(gh, gh.prContext('opened', b));
  assert.match(gh.markers(a)[0].body, new RegExp(`#${b}`));
  assert.match(gh.markers(b)[0].body, /Sign it in one of two ways/);
});

test('an unchanged world produces no new statuses and no comment writes', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  gh.openPR('alice');
  const b = num(gh.openPR('bob'));
  const recheck = gh.comment(b, 'maint', 'recheck');
  await deliver(gh, recheck);
  const statusWrites = gh.statusWrites;
  const commentWrites = gh.commentWrites;
  await deliver(gh, recheck);
  await deliver(gh, recheck);
  assert.equal(gh.statusWrites, statusWrites);
  assert.equal(gh.commentWrites, commentWrites);
});

// =====================================================================
// Fail closed
// =====================================================================

function assertNoSuccess(gh) {
  for (const [target, list] of gh.statuses) assert.notEqual(list[0].state, 'success', `${target} must not be success`);
}

test('fail closed: the signatures store failing marks the event SHA and every live head error', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  gh.store.failures.get = httpError(500);
  const { reconcile } = await deliver(gh, gh.push(b));
  assert.equal(gh.state(a), 'error');
  assert.equal(gh.state(b), 'error');
  assert.match(gh.statusOf(gh.head(b)).description, /signatures store/);
  assert.equal(reconcile.failed.length, 1);
});

test('fail closed: an unreachable store (404 on the file and on the branch) is an error, not an empty store', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ reachable: false }) });
  const opened = gh.openPR('bob', { body: CHECKED });
  const { record, reconcile } = await deliver(gh, opened);
  assert.equal(gh.state(num(opened)), 'error');
  assert.equal(record.failed.length, 1);
  assert.equal(reconcile.failed.length, 1);
});

test('a missing store file on a reachable branch reads as an empty store', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ exists: false }) });
  const opened = gh.openPR('bob', { body: CHECKED });
  await deliver(gh, opened);
  assert.equal(gh.state(num(opened)), 'success');
  assert.deepEqual(gh.store.ids(), [102]);
});

test('fail closed: a missing store credential, or a credential client that throws, is an error', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob', { body: CHECKED });
  const saved = process.env.CLA_SIGNATURES_PAT;
  delete process.env.CLA_SIGNATURES_PAT;
  try {
    const { reconcile } = await deliver(gh, opened);
    assert.equal(gh.state(num(opened)), 'error');
    assert.equal(reconcile.failed.length, 1);
  } finally {
    process.env.CLA_SIGNATURES_PAT = saved;
  }
  const gh2 = new FakeGitHub();
  const opened2 = gh2.openPR('bob');
  const core = makeCore();
  await run.reconcile({ github: gh2, context: opened2, core, getOctokit: () => { throw new Error('bad token'); }, options: { recordResult: 'success' } });
  assert.equal(gh2.state(num(opened2)), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: listing failing on a pull_request_target event marks the event head and the live head error', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob');
  const n = num(opened);
  const stale = gh.prContext('opened', n);
  gh.push(n); // the live head moved on since the event
  gh.failures.ClaOpenPullRequests = httpError(502);
  const core = await runReconcile(gh, stale);
  assert.equal(gh.statusOf(stale.payload.pull_request.head.sha).state, 'error');
  assert.equal(gh.state(n), 'error');
  assert.match(gh.statusOf(gh.head(n)).description, /list open pull requests/);
  assert.equal(core.failed.length, 1);
});

test('fail closed: listing failing on a comment event strong-reads the PR and marks its live head error', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob', { body: CHECKED }));
  gh.failures.ClaOpenPullRequests = new Error('GraphQL: something went wrong');
  const core = await runReconcile(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: heads listed before the listing failed still get error', async () => {
  const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: [signed('alice'), signed('carol')] }) });
  const a = num(gh.openPR('alice'));
  const c = num(gh.openPR('carol'));
  const b = num(gh.openPR('bob'));
  gh.failures.ClaOpenPullRequests = (vars) => (vars.after ? httpError(502) : undefined);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(a), 'error');
  assert.equal(gh.state(c), 'error');
  assert.equal(gh.state(b), 'error', 'from the strong read');
  assert.equal(core.failed.length, 1);
  assertNoSuccess(gh);
});

test('fail closed: a GraphQL response with both data and errors is a failure', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  const listing = gh.graphql.bind(gh);
  gh.graphql = async (query, vars) => ({ ...(await listing(query, vars)), errors: [{ message: 'partial' }] });
  const core = await runReconcile(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: heads in the partial data of a thrown GraphQL error get error', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  const listing = gh.graphql.bind(gh);
  gh.graphql = async (query, vars) => {
    const data = await listing(query, vars);
    const err = new Error('Request failed due to following response errors');
    err.errors = [{ message: 'timeout' }];
    err.data = data;
    throw err;
  };
  gh.failures.pullsGet = httpError(502);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(a), 'error');
  assert.equal(gh.state(b), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: listing and strong read both failing on a comment event fails the job with nothing to mark', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.failures.ClaOpenPullRequests = httpError(502);
  gh.failures.pullsGet = httpError(502);
  const core = await runReconcile(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.statuses.size, 0);
  assert.equal(core.failed.length, 1);
  assert.match(core.failed[0], /no commit could be identified/);
});

test('fail closed: a malformed GraphQL response is an error, not an empty list', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob');
  gh.graphql = async () => ({ repository: null });
  const core = await runReconcile(gh, opened);
  assert.equal(gh.state(num(opened)), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: the strong read failing marks the triggering PR error and decides the rest', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  gh.failures.pullsGet = httpError(502);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(b), 'error');
  assert.equal(gh.state(a), 'success');
  assert.equal(core.failed.length, 1);
});

test('fail closed: unreadable comment pages for an unsigned author make only that author\'s SHA error', async () => {
  const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  for (let i = 0; i < 3; i += 1) gh.comment(b, 'maint', `note ${i}`);
  gh.failures.ClaPullRequestComments = (vars) => (vars.number === b ? httpError(500) : undefined);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(b), 'error');
  assert.equal(gh.state(a), 'success');
  assert.equal(core.failed.length, 1);
});

test('fail closed: a record job that cannot read the PR marks the event head error and fails', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob', { body: CHECKED });
  gh.failures.pullsGet = httpError(502);
  const { record, reconcile } = await deliver(gh, opened);
  assert.equal(record.failed.length, 1);
  assert.equal(reconcile.failed.length, 1);
  assert.equal(gh.state(num(opened)), 'error');
  assert.deepEqual(gh.store.ids(), []);
});

test('fail closed: a record job that cannot write the store marks the PR error, and so does its reconcile', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob', { body: CHECKED });
  gh.store.failures.put = httpError(500);
  const record = await runRecord(gh, opened);
  assert.equal(record.failed.length, 1);
  assert.equal(gh.state(num(opened)), 'error');
  assert.match(gh.statusOf(gh.head(num(opened))).description, /record a signature/);
  const reconcile = await runReconcile(gh, opened, 'failure');
  assert.equal(gh.state(num(opened)), 'error');
  assert.equal(reconcile.failed.length, 1);
});

test('fail closed: a reconcile that is not told the record job succeeded marks the triggering PR error', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('bob')] }) });
  const opened = gh.openPR('bob');
  const core = makeCore();
  const saved = process.env.CLA_RECORD_RESULT;
  delete process.env.CLA_RECORD_RESULT;
  try {
    await run.reconcile({ github: gh, context: opened, core, getOctokit: () => gh.store.octokit });
  } finally {
    if (saved !== undefined) process.env.CLA_RECORD_RESULT = saved;
  }
  assert.equal(gh.state(num(opened)), 'error');
  assert.equal(core.failed.length, 1);
});

test('fail closed: a durable signature that cannot be recorded is an error, never success', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.prs.get(n).comments.push({ id: 4444, author: USERS.bob, body: SENTENCE, lastEditedAt: null });
  gh.store.failures.put = httpError(500);
  const core = await runReconcile(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'error');
  assert.equal(core.failed.length, 1);
  delete gh.store.failures.put;
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'success');
});

test('fail closed: a status write failing is followed by an error status attempt and a failed job', async () => {
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob', { body: CHECKED });
  gh.failures.createStatus = (target, state) => (state === 'success' ? httpError(500) : undefined);
  const { reconcile } = await deliver(gh, opened);
  assert.equal(gh.state(num(opened)), 'error');
  assert.equal(reconcile.failed.length, 1);
  assertNoSuccess(gh);
});

test('eventFacts: the payload only names a PR to strong-read and SHAs to recompute', () => {
  const head = sha('d');
  const before = sha('e');
  const base = { eventName: 'pull_request_target', payload: { pull_request: { number: 4, head: { sha: head }, user: restUser(USERS.bob) } } };
  assert.deepEqual(run.eventFacts({ ...base, payload: { ...base.payload, action: 'synchronize', before } }), { number: 4, eventHead: head, recompute: [head, before] });
  assert.deepEqual(run.eventFacts({ ...base, payload: { ...base.payload, action: 'closed' } }), { number: 4, eventHead: head, recompute: [head] });
  assert.deepEqual(run.eventFacts({ eventName: 'issue_comment', payload: { issue: { number: 9, pull_request: {} } } }), { number: 9, eventHead: undefined, recompute: [] });
  assert.deepEqual(run.eventFacts({ eventName: 'issue_comment', payload: { issue: { number: 9 } } }), { number: undefined, eventHead: undefined, recompute: [] });
});

// =====================================================================
// Post-merge audit
// =====================================================================

test('audit: a merge by a signed or allowlisted author opens nothing', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const r = num(gh.openPR('renovate[bot]'));
  assert.deepEqual((await runAudit(gh, gh.close(a, { merged: true }))).failed, []);
  assert.deepEqual((await runAudit(gh, gh.close(r, { merged: true }))).failed, []);
  assert.equal(gh.issues.length, 0);
});

test('audit: a closed, unmerged pull request is not audited', async () => {
  const gh = new FakeGitHub();
  const b = num(gh.openPR('bob'));
  const core = await runAudit(gh, gh.close(b));
  assert.deepEqual(core.failed, []);
  assert.equal(gh.restCalls.length, 0);
});

test('audit: a merge by an unsigned author creates the label, opens one issue, reuses it, and fails', async () => {
  const gh = new FakeGitHub();
  const b = num(gh.openPR('bob'));
  const merged = gh.close(b, { merged: true });
  const first = await runAudit(gh, merged);
  assert.equal(first.failed.length, 1);
  assert.match(first.failed[0], new RegExp(`CLA violation: PR #${b} by @bob`));
  assert.ok(gh.labels.has('cla-violation'));
  assert.equal(gh.issues.length, 1);
  assert.equal(gh.issues[0].title, `CLA violation: PR #${b} by @bob`);
  assert.deepEqual(gh.issues[0].labels, ['cla-violation']);
  const again = await runAudit(gh, merged);
  assert.equal(again.failed.length, 1);
  assert.equal(gh.issues.length, 1, 'reused, not duplicated');
  gh.issues[0].state = 'closed';
  await runAudit(gh, merged);
  assert.equal(gh.issues.length, 2, 'a closed issue is not reused');
});

test('audit: an existing label is reused and another PR\'s issue is not mistaken for this one', async () => {
  const gh = new FakeGitHub();
  gh.labels.add('cla-violation');
  gh.failures.createLabel = httpError(500); // must not be called
  gh.issues.push({ number: 1, title: 'CLA violation: PR #10 by @x', body: cla.violationMarker(10), labels: ['cla-violation'], state: 'open' });
  const one = num(gh.openPR('carol'));
  assert.equal(one, 1);
  const core = await runAudit(gh, gh.close(one, { merged: true }));
  assert.equal(core.failed.length, 1);
  assert.doesNotMatch(core.failed[0], /could not be opened/);
  assert.equal(gh.issues.length, 2, 'the issue for #10 is not reused for #1');
  assert.equal(gh.issues[1].title, 'CLA violation: PR #1 by @carol');
});

test('audit: when the signature cannot be checked, it opens the issue and fails', async () => {
  const gh = new FakeGitHub();
  const b = num(gh.openPR('bob'));
  const merged = gh.close(b, { merged: true });
  gh.store.failures.get = httpError(500);
  const core = await runAudit(gh, merged);
  assert.equal(core.failed.length, 1);
  assert.match(core.failed[0], /could not be checked/);
  assert.equal(gh.issues.length, 1);
  const gh2 = new FakeGitHub({ store: new FakeStore({ records: [signed('bob')] }) });
  const b2 = num(gh2.openPR('bob'));
  const merged2 = gh2.close(b2, { merged: true });
  gh2.failures.pullsGet = httpError(502);
  const core2 = await runAudit(gh2, merged2);
  assert.equal(core2.failed.length, 1);
  assert.equal(gh2.issues[0].title, `CLA violation: PR #${b2} by @bob`);
});

test('audit: a merged PR whose author is a deleted account is a violation', async () => {
  const gh = new FakeGitHub();
  const g = num(gh.openPR('ghost'));
  const core = await runAudit(gh, gh.close(g, { merged: true }));
  assert.equal(core.failed.length, 1);
  assert.equal(gh.issues.length, 1);
});

test('audit: the job still fails when the issue cannot be opened', async () => {
  const gh = new FakeGitHub();
  const b = num(gh.openPR('bob'));
  gh.failures.createIssue = httpError(500);
  const core = await runAudit(gh, gh.close(b, { merged: true }));
  assert.equal(core.failed.length, 1);
  assert.match(core.failed[0], /could not be opened/);
});

// =====================================================================
// Record is never cancelled: a model of GitHub's concurrency semantics
// =====================================================================

// GitHub's documented behaviour for a concurrency group with
// cancel-in-progress false and the default queue: at most one running and
// one pending job; a newly queued job cancels the pending one. Jobs outside
// any group (record) start as soon as their run does.
class ConcurrencyGroup {
  constructor() {
    this.running = undefined;
    this.pending = undefined;
    this.cancelled = [];
    this.started = [];
  }

  queue(job) {
    if (!this.running) {
      this.running = job;
      this.started.push(job);
      return;
    }
    if (this.pending) this.cancelled.push(this.pending);
    this.pending = job;
  }

  finishRunning() {
    this.running = this.pending;
    this.pending = undefined;
    if (this.running) this.started.push(this.running);
  }
}

test('record job: consent from every event is stored even when most reconcile jobs are cancelled while pending', async () => {
  const gh = new FakeGitHub();
  const group = new ConcurrencyGroup();
  const signers = ['alice', 'bob', 'carol', 'dave', 'erin', 'frank'];
  const numbers = {};
  for (const login of signers) numbers[login] = num(gh.openPR(login));
  // A reconcile is already running (for some earlier event) and holds the group.
  group.queue({ context: gh.comment(numbers.alice, 'maint', 'hello') });
  for (const login of signers) {
    const context = login === 'carol' ? gh.editBody(numbers[login], login, CHECKED) : gh.comment(numbers[login], login, SENTENCE);
    const recordCore = await runRecord(gh, context); // no group: runs at once
    assert.deepEqual(recordCore.failed, []);
    group.queue({ context, recordResult: 'success' });
  }
  assert.equal(group.cancelled.length, signers.length - 1, 'every pending reconcile but the newest was cancelled');
  await runReconcile(gh, group.running.context);
  group.finishRunning();
  const last = group.running;
  await runReconcile(gh, last.context, last.recordResult);
  group.finishRunning();
  assert.equal(group.running, undefined);
  assert.deepEqual(gh.store.ids().sort(), signers.map((l) => USERS[l].id).sort());
  for (const login of signers) assert.equal(gh.state(numbers[login]), 'success', login);
});

// =====================================================================
// Convergence: random histories with cancelled, delayed, failing and
// stale runs and a lagging listing. After the last run, the store holds
// exactly the consents an independent oracle derives, and every open
// head's status matches the oracle.
//
// The oracle states the rules over the fake's own model of the world and
// deliberately imports nothing from cla.js: not the allowlist, not the
// consent rules, not the decision.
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

const ORACLE_ALLOWLIST = [
  ['tkhieu', 'User'],
  ['dependabot[bot]', 'Bot'],
  ['renovate[bot]', 'Bot'],
  ['github-actions[bot]', 'Bot'],
];
const ORACLE_SENTENCE = 'i have read the cla document and i hereby sign the cla';
const oracleTicked = (body) => typeof body === 'string' && body.split('\n').some((line) => /^[ \t]*-[ \t]*\[[xX]\][ \t]*I have read the CLA Document and I hereby sign the CLA[ \t]*$/.test(line));
const oracleAllowlisted = (user) => ORACLE_ALLOWLIST.some(([login, type]) => user.login === login && user.type === type);
const oracleCanSign = (user) => user.type === 'User' && user.login !== 'ghost' && user.id !== 10137 && !oracleAllowlisted(user);

// The author id a record job, running now, must store for this event.
function oracleEventConsent(gh, context) {
  const p = context.payload;
  if (context.eventName === 'issue_comment') {
    if (p.action !== 'created' || !p.issue.pull_request) return undefined;
    const pr = gh.prs.get(p.issue.number);
    const ok = oracleCanSign(pr.author) && p.sender.id === pr.author.id && p.comment.user.id === pr.author.id && p.comment.body.trim().toLowerCase() === ORACLE_SENTENCE;
    return ok ? pr.author.id : undefined;
  }
  if (p.action !== 'opened' && p.action !== 'edited') return undefined;
  const pr = gh.prs.get(p.number);
  if (!oracleCanSign(pr.author) || p.sender.id !== pr.author.id) return undefined;
  if (!oracleTicked(p.pull_request.body) || !oracleTicked(pr.body)) return undefined;
  if (p.action === 'edited' && !(p.changes && p.changes.body && !oracleTicked(p.changes.body.from))) return undefined;
  return pr.author.id;
}

// Author ids a reconcile, running now, must store from comments still on
// GitHub (only for PRs the listing shows).
function oracleDurableConsents(gh) {
  const ids = new Set();
  for (const pr of gh.openPRs()) {
    if ((gh.listingLag.get(pr.number) || {}).hidden || !oracleCanSign(pr.author)) continue;
    if (pr.comments.some((c) => c.author === pr.author && c.lastEditedAt === null && c.body.trim().toLowerCase() === ORACLE_SENTENCE)) ids.add(pr.author.id);
  }
  return ids;
}

function oracleStatuses(gh, storedIds) {
  const bySha = new Map();
  for (const pr of gh.openPRs()) {
    if (!bySha.has(pr.head)) bySha.set(pr.head, []);
    bySha.get(pr.head).push(pr);
  }
  const expected = new Map();
  for (const [target, prs] of bySha) {
    const ok = prs.every((p) => oracleAllowlisted(p.author) || (oracleCanSign(p.author) && storedIds.has(p.author.id)));
    expected.set(target, ok ? 'success' : 'failure');
  }
  return expected;
}

const AUTHORS = ['alice', 'bob', 'carol', 'dave', 'erin', 'frank', 'grace', 'tkhieu', 'ghost', 'renovate[bot]'];

function randomStep(gh, rnd) {
  const pick = (list) => list[Math.floor(rnd() * list.length)];
  const open = gh.openPRs();
  const all = [...gh.prs.values()];
  const kind =
    open.length === 0
      ? 'open'
      : pick(['open', 'open', 'push', 'push-shared', 'leave-shared', 'sign', 'chatter', 'impostor', 'edit-comment', 'edit-comment', 'tick', 'tick', 'maint-edit', 'maint-tick', 'untick', 'title', 'close', 'reopen', 'recheck']);
  if (kind === 'open') {
    const head = open.length > 0 && rnd() < 0.4 ? pick(open).head : newSha();
    return gh.openPR(pick(AUTHORS), { head, body: rnd() < 0.25 ? CHECKED : UNCHECKED });
  }
  const pr = pick(open);
  switch (kind) {
    case 'push':
      return gh.push(pr.number);
    case 'push-shared':
      return gh.push(pr.number, pick(open).head);
    case 'leave-shared': {
      const shared = open.filter((p) => open.some((q) => q !== p && q.head === p.head));
      return gh.push((shared.length > 0 ? pick(shared) : pr).number);
    }
    case 'sign':
      return gh.comment(pr.number, pr.author.login, SENTENCE);
    case 'chatter':
      return gh.comment(pr.number, rnd() < 0.7 ? pr.author.login : 'maint', 'thanks, will update');
    case 'impostor':
      return gh.comment(pr.number, pick(['maint', 'ghost', 'other[bot]']), SENTENCE);
    case 'edit-comment': {
      const c = pick(pr.comments.filter((x) => x.author !== 'bot').concat([undefined]));
      if (!c) return gh.comment(pr.number, 'maint', 'recheck');
      return gh.editComment(c.id, rnd() < 0.5 ? SENTENCE : 'changed my mind', rnd() < 0.5 ? undefined : 'maint');
    }
    case 'tick':
      return gh.editBody(pr.number, pr.author.login, rnd() < 0.5 ? CHECKED : `${CHECKED}\n\n${pr.body.length} more words`);
    case 'maint-edit':
      return gh.editBody(pr.number, 'maint', `${pr.body}\n\nedited by a maintainer`);
    case 'maint-tick':
      return gh.editBody(pr.number, 'maint', CHECKED);
    case 'untick':
      return gh.editBody(pr.number, pr.author.login, UNCHECKED);
    case 'title':
      return gh.editTitle(pr.number, rnd() < 0.5 ? pr.author.login : 'maint');
    case 'close':
      return gh.close(pr.number, { merged: rnd() < 0.5 });
    case 'reopen': {
      const closed = all.filter((p) => !p.open && !p.merged);
      if (closed.length === 0) return gh.comment(pr.number, 'maint', 'recheck');
      return gh.reopen(pick(closed).number);
    }
    default:
      return gh.comment(pr.number, pick(['maint', 'carol']), 'recheck');
  }
}

test('convergence: after cancelled, delayed, failing and stale runs with a lagging listing, the last run matches the oracle', async () => {
  let comparedStatuses = 0;
  let staleFinals = 0;
  let laggedRuns = 0;
  for (let seed = 1; seed <= 250; seed += 1) {
    const rnd = mulberry32(seed);
    const pick = (list) => list[Math.floor(rnd() * list.length)];
    const initial = rnd() < 0.5 ? [signed('alice')] : [];
    const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: initial }) });
    const expectedIds = new Set(initial.map((r) => r.id));
    const history = [];
    const delayed = [];

    // A record job runs now; its consent is what the oracle derives now.
    const record = async (context, { failWrite = false } = {}) => {
      if (failWrite) gh.store.failures.put = httpError(500);
      const core = await runRecord(gh, context);
      delete gh.store.failures.put;
      if (core.failed.length === 0) {
        const id = oracleEventConsent(gh, context);
        if (id !== undefined) expectedIds.add(id);
      }
      return core.failed.length > 0 ? 'failure' : 'success';
    };

    // A reconcile job runs now, possibly against a lagging listing.
    const reconcileNow = async (context, recordResult, { lag = false, listingFails = false } = {}) => {
      if (lag && gh.openPRs().length > 0) {
        const lagged = pick(gh.openPRs());
        gh.listingLag.set(lagged.number, rnd() < 0.5 ? { hidden: true } : { head: newSha() });
        laggedRuns += 1;
      }
      if (listingFails) gh.failures.ClaOpenPullRequests = httpError(502);
      else for (const id of oracleDurableConsents(gh)) expectedIds.add(id);
      if (rnd() < 0.1) gh.store.beforePut = (s) => s.externalAppend({ login: 'elsewhere', id: 8000 + s.version });
      await runReconcile(gh, context, recordResult);
      gh.store.beforePut = undefined;
      delete gh.failures.ClaOpenPullRequests;
      gh.listingLag.clear();
    };

    const steps = 5 + Math.floor(rnd() * 25);
    for (let i = 0; i < steps; i += 1) {
      const context = randomStep(gh, rnd);
      history.push(context);
      const fate = rnd();
      if (fate < 0.3) {
        const result = await record(context, { failWrite: rnd() < 0.1 });
        await reconcileNow(context, result, { lag: rnd() < 0.4, listingFails: rnd() < 0.1 });
      } else if (fate < 0.6) {
        await record(context); // its reconcile is cancelled while pending
      } else {
        delayed.push(context); // the whole run is delivered late
      }
      if (delayed.length > 0 && rnd() < 0.2) {
        const late = delayed.splice(Math.floor(rnd() * delayed.length), 1)[0];
        const result = await record(late);
        if (rnd() < 0.5) await reconcileNow(late, result, { lag: rnd() < 0.5 });
      }
    }

    // Every remaining delayed run's record job finishes before the last
    // reconcile starts (the last reconcile to start is queued after every
    // record that precedes it). The last reconcile itself is for a stale
    // event: a delayed one, or an old one redelivered.
    let final;
    while (delayed.length > 0) {
      const late = delayed.splice(Math.floor(rnd() * delayed.length), 1)[0];
      const result = await record(late);
      final = { context: late, result };
      if (delayed.length > 0 && rnd() < 0.3) await reconcileNow(late, result, { lag: true });
    }
    if (!final || rnd() < 0.3) final = { context: pick(history), result: 'success' };
    if (final.context !== history[history.length - 1]) staleFinals += 1;
    for (const id of oracleDurableConsents(gh)) expectedIds.add(id);
    await runReconcile(gh, final.context, final.result);

    const ctx = `seed ${seed}`;
    const stored = gh.store.ids().filter((id) => id < 8000);
    assert.equal(new Set(gh.store.ids()).size, gh.store.ids().length, `${ctx}: no duplicate signatures`);
    assert.deepEqual(new Set(stored), expectedIds, `${ctx}: stored signatures are exactly the oracle's consents`);
    for (const [target, state] of oracleStatuses(gh, expectedIds)) {
      const status = gh.statusOf(target);
      assert.ok(status, `${ctx}: ${target} has a status`);
      assert.equal(status.state, state, `${ctx}: ${target}`);
      comparedStatuses += 1;
    }
  }
  assert.ok(comparedStatuses > 300, `compared ${comparedStatuses} statuses`);
  assert.ok(staleFinals > 150, `${staleFinals} histories ended with a stale run`);
  assert.ok(laggedRuns > 100, `${laggedRuns} runs saw a lagging listing`);
});

// =====================================================================
// Workflow wiring
// =====================================================================

function jobBlock(yml, name) {
  const match = new RegExp(`\\n  ${name}:\\n([\\s\\S]*?)(?=\\n  [a-z][a-z-]*:\\n|$)`).exec(yml);
  assert.ok(match, `job ${name} exists`);
  return match[1];
}

test('workflow: record is never cancelled; reconcile is serialized; non-PR comments are filtered', () => {
  const yml = fs.readFileSync(path.join(__dirname, '..', 'workflows', 'cla.yml'), 'utf8');
  assert.match(yml, /pull_request_target:\s*\n\s+types: \[opened, reopened, synchronize, edited, closed\]/);
  assert.match(yml, /issue_comment:\s*\n\s+types: \[created, edited\]/);
  assert.match(yml, /\npermissions: \{\}\n/);
  assert.doesNotMatch(yml, /\nconcurrency:/, 'no workflow-level concurrency group');
  assert.doesNotMatch(yml, /\n {2}cla:\n/, 'no job is named after the status context');

  const prOnly = "github.event_name == 'pull_request_target' || github.event.issue.pull_request";
  const record = jobBlock(yml, 'record');
  assert.ok(record.includes(`if: ${prOnly}`));
  assert.doesNotMatch(record, /concurrency:/, 'record has no concurrency group, so it is never cancelled while pending');
  assert.match(record, /require\('\.\/\.github\/scripts\/cla-run\.js'\)/);
  assert.doesNotMatch(record, /issues: write/);

  const reconcile = jobBlock(yml, 'reconcile');
  assert.match(reconcile, /needs: record/);
  assert.ok(reconcile.includes(`if: \${{ !cancelled() && (${prOnly}) }}`));
  assert.ok(
    reconcile.includes(`group: \${{ (${prOnly}) && format('cla-reconcile-{0}', github.repository) || format('cla-unused-{0}', github.run_id) }}`),
    'non-PR events fall back to a per-run group'
  );
  assert.match(reconcile, /cancel-in-progress: false/);
  assert.match(reconcile, /CLA_RECORD_RESULT: \$\{\{ needs\.record\.result \}\}/);
  assert.doesNotMatch(reconcile, /issues: write/);

  const audit = jobBlock(yml, 'audit');
  assert.ok(audit.includes("if: github.event_name == 'pull_request_target' && github.event.action == 'closed' && github.event.pull_request.merged"));
  assert.match(audit, /issues: write/);
  assert.doesNotMatch(audit, /concurrency:/);

  const actions = yml.match(/^\s*- uses: \S+/gm);
  assert.equal(actions.length, 6);
  for (const uses of actions) assert.match(uses, /@[0-9a-f]{40}$/, `${uses} is pinned to a commit`);
});
