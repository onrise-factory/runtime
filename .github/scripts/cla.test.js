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

// A store entry as CLA Assistant Lite v2.6.1 writes it.
const lite = (login, id = USERS[login].id) => ({
  name: login,
  id,
  comment_id: 9000 + id,
  created_at: '2026-01-02T03:04:05Z',
  repoId: 123456,
  pullRequestNo: 1,
});

// =====================================================================
// Pure helpers
// =====================================================================

test('hasCheckedBox requires the exact ticked template line as a real task-list item', () => {
  assert.equal(cla.hasCheckedBox(CHECKED), true);
  assert.equal(cla.hasCheckedBox(`- [X] ${SENTENCE}`), true);
  assert.equal(cla.hasCheckedBox(`intro\n\n${CHECKED}\n\nmore`), true);
  assert.equal(cla.hasCheckedBox(`${CHECKED}\r\n\r\nRead the CLA.`), true, 'CRLF line endings');
  assert.equal(cla.hasCheckedBox(`- [ ] other item\n${CHECKED}\n- [ ] another`), true, 'inside a list of task items');
  assert.equal(cla.hasCheckedBox(UNCHECKED), false);
  assert.equal(cla.hasCheckedBox(`[x] ${SENTENCE}`), false);
  assert.equal(cla.hasCheckedBox(`  ${CHECKED}`), false, 'indented');
  assert.equal(cla.hasCheckedBox(`${CHECKED} `), false, 'trailing space');
  assert.equal(cla.hasCheckedBox(`${CHECKED}.`), false, 'trailing text');
  assert.equal(cla.hasCheckedBox(`- [x]  ${SENTENCE}`), false, 'two spaces');
  assert.equal(cla.hasCheckedBox(`* [x] ${SENTENCE}`), false, 'another bullet');
  assert.equal(cla.hasCheckedBox(`- [x] ${SENTENCE.toLowerCase()}`), false, 'another case');
  assert.equal(cla.hasCheckedBox(`${CHECKED}\nmore words`), false, 'a following line folds into the item');
  assert.equal(cla.hasCheckedBox('- [x] I agree to the terms'), false);
  assert.equal(cla.hasCheckedBox(undefined), false);
  assert.equal(cla.hasCheckedBox(null), false);
});

test('hasCheckedBox ignores ticked lines inside code, HTML comments and raw HTML', () => {
  const hidden = [
    ['a backtick fence', `\`\`\`\n${CHECKED}\n\`\`\``],
    ['a tilde fence', `~~~md\n${CHECKED}\n~~~`],
    ['an unclosed fence', `\`\`\`\n\n${CHECKED}\n`],
    ['a fence closed only by a longer fence', `\`\`\`\`\n\`\`\`\n${CHECKED}\n\`\`\`\``],
    ['a fence whose would-be closer has an info string', `\`\`\`\n\`\`\` x\n${CHECKED}\n\`\`\``],
    ['inline code', `\`${CHECKED}\``],
    ['a multi-line HTML comment', `<!--\n${CHECKED}\n-->`],
    ['an HTML comment opened mid-line', `intro <!-- hidden\n${CHECKED}\n-->`],
    ['an unclosed HTML comment', `<!--\n\n${CHECKED}\n`],
    ['a trailing HTML comment on the line', `${CHECKED}<!-- x -->`],
    ['a leading HTML comment on the line', `<!-- x -->${CHECKED}`],
    ['a <details> HTML block', `<details>\n${CHECKED}\n</details>`],
    ['a <pre> block across blank lines', `<pre>\n\n${CHECKED}\n</pre>`],
    ['a math block', `$$\n${CHECKED}\n$$`],
  ];
  for (const [why, body] of hidden) assert.equal(cla.hasCheckedBox(body), false, why);
  assert.equal(cla.hasCheckedBox(`<!-- note -->\n${CHECKED}`), true, 'after a closed comment line');
  assert.equal(cla.hasCheckedBox(`\`\`\`\ncode\n\`\`\`\n${CHECKED}`), true, 'after a closed fence');
  assert.equal(cla.hasCheckedBox(`<details>\n\n${CHECKED}\n\n</details>`), true, 'markdown inside <details> after a blank line');
});

test('templateLines counts real ticked and unticked template lines', () => {
  assert.deepEqual(cla.templateLines(`${UNCHECKED}\n\nbody`), { ticked: 0, unticked: 1 });
  assert.deepEqual(cla.templateLines(`<!--\n${UNCHECKED}\n-->`), { ticked: 0, unticked: 0 });
  assert.deepEqual(cla.templateLines(`${CHECKED}\n${UNCHECKED}`), { ticked: 1, unticked: 1 });
  assert.deepEqual(cla.templateLines(null), { ticked: 0, unticked: 0 });
});

test('isSentenceComment matches only the exact sentence, with at most one trailing line break', () => {
  assert.equal(cla.isSentenceComment(SENTENCE), true);
  assert.equal(cla.isSentenceComment(`${SENTENCE}\n`), true);
  assert.equal(cla.isSentenceComment(`${SENTENCE}\r\n`), true);
  for (const body of [
    SENTENCE.toLowerCase(),
    SENTENCE.toUpperCase(),
    ` ${SENTENCE}`,
    `\n${SENTENCE}`,
    `${SENTENCE} `,
    `${SENTENCE}\t`,
    `${SENTENCE}\n\n`,
    `${SENTENCE}\r`,
    `${SENTENCE}.`,
    `${SENTENCE}, thanks!`,
    SENTENCE.replace('the CLA Document', 'the CLA  Document'),
    `\`${SENTENCE}\``,
    'recheck',
    undefined,
    null,
  ]) {
    assert.equal(cla.isSentenceComment(body), false, JSON.stringify(body));
  }
});

test('findSignature matches a validated record by numeric id', () => {
  const records = [lite('alice'), lite('bob')];
  assert.equal(cla.findSignature(records, 102).name, 'bob');
  assert.equal(cla.findSignature(records, 3), undefined);
  assert.equal(cla.findSignature(records, '102'), undefined, 'the looked-up id must be a number');
  assert.equal(cla.findSignature([{ id: '102' }], 102), undefined, 'a string id never matches');
  assert.equal(cla.findSignature(undefined, 1), undefined);
  assert.equal(cla.findSignature(records, undefined), undefined);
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
  assert.equal(consent.evidence.method, 'comment');
  assert.equal(consent.author.id, 102);
  assert.equal(consent.evidence.comment_id, 55);
  assert.deepEqual(Object.keys(consent.evidence).sort(), ['comment_id', 'method', 'url'], 'no comment text');
  assert.ok(cla.eventConsent('issue_comment', commentPayload({ body: `${SENTENCE}\r\n` }), live('bob')).consent, 'a trailing CRLF');
});

test('eventConsent: comments that must never sign', () => {
  const reject = (payload, pr = live('bob'), why) => assert.equal(cla.eventConsent('issue_comment', payload, pr).consent, undefined, why);
  reject(commentPayload({ commenter: 'maint' }), undefined, 'a maintainer');
  reject(commentPayload({ commenter: 'other[bot]' }), undefined, 'a bot');
  reject(commentPayload({ commenter: 'ghost' }), live('ghost'), 'a deleted account, even as the PR author');
  reject(commentPayload({ sender: 'maint' }), undefined, 'sender is not the commenter');
  reject(commentPayload({ action: 'edited' }), undefined, 'an edit');
  reject(commentPayload({ body: `${SENTENCE}!` }), undefined, 'not the exact sentence');
  reject(commentPayload({ body: SENTENCE.toLowerCase() }), undefined, 'lowercased');
  reject(commentPayload({ body: `  ${SENTENCE}  ` }), undefined, 'padded with spaces');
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
  assert.equal(consent.evidence.method, 'checkbox');
  assert.equal(consent.author.id, 102);
  assert.deepEqual(Object.keys(consent.evidence).sort(), ['event', 'method', 'url'], 'no description text');
});

test('eventConsent: the author\'s own edit from unticked to ticked signs, including after a maintainer edit', () => {
  const afterMaintainerEdit = `${UNCHECKED}\n\nmaintainer fixed the summary`;
  const { consent } = cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from: afterMaintainerEdit, body: CHECKED }), live('bob', CHECKED));
  assert.equal(consent.evidence.method, 'checkbox');
  assert.equal(consent.evidence.event, 'edited');
  const crlf = `${UNCHECKED}\r\n\r\nRead the CLA.`;
  assert.ok(cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from: crlf, body: crlf.replace('[ ]', '[x]') }), live('bob', CHECKED)).consent, 'CRLF bodies');
});

test('eventConsent: ticks that must never sign', () => {
  const reject = (payload, pr, why) => assert.equal(cla.eventConsent('pull_request_target', payload, pr).consent, undefined, why);
  reject(prPayload({ action: 'edited', sender: 'maint', from: UNCHECKED }), live('bob', CHECKED), 'a maintainer ticking the box');
  reject(prPayload({ action: 'opened', sender: 'maint' }), live('bob', CHECKED), 'a PR opened by someone else on the author\'s behalf');
  reject(prPayload({ action: 'edited', from: CHECKED }), live('bob', CHECKED), 'the author editing around a box already ticked');
  reject(prPayload({ action: 'edited', from: null }), live('bob', CHECKED), 'no previous body, so no unticked box to tick');
  reject(prPayload({ action: 'edited', from: 'no template here' }), live('bob', CHECKED), 'the previous body had no unticked box');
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

test('eventConsent: an edit that only reveals a tick someone else wrote never signs', () => {
  const reject = (from, body, why) =>
    assert.equal(cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from, body }), live('bob', body)).consent, undefined, why);
  // A maintainer leaves an already-ticked line followed by an HTML comment;
  // the author removes only the comment.
  reject(`${CHECKED}<!-- todo -->`, CHECKED, 'a trailing comment removed');
  reject(`${CHECKED} <!-- todo -->\n\nnotes`, `${CHECKED}\n\nnotes`, 'a trailing comment removed, with more text');
  reject(`<!--\n${CHECKED}\n-->`, CHECKED, 'a comment around the line removed');
  reject(`\`\`\`\n${CHECKED}\n\`\`\``, CHECKED, 'a code fence around the line removed');
  reject(`<details>\n${CHECKED}\n</details>`, `<details>\n\n${CHECKED}\n\n</details>`, 'a raw HTML block opened up');
  reject(`${CHECKED}\nfolded text`, CHECKED, 'a following line removed');
  // The previous body holds the unticked line and a ticked one: deleting the
  // unticked line ticks nothing.
  reject(`${CHECKED}\n\n${UNCHECKED}`, CHECKED, 'an unticked duplicate deleted');
  // A real unticked line stays, and removing a comment uncovers a ticked
  // one next to it; or the unticked line is deleted as well.
  reject(`<!--\n${CHECKED}\n-->\n\n${UNCHECKED}`, `${CHECKED}\n\n${UNCHECKED}`, 'a hidden tick uncovered beside a real unticked line');
  reject(`<!--\n${CHECKED}\n-->\n\n${UNCHECKED}`, CHECKED, 'a hidden tick uncovered and the unticked line deleted');
  reject(`\`${CHECKED}\`\n\n${UNCHECKED}`, CHECKED, 'inline code unwrapped and the unticked line deleted');
  // An unticked line hidden in a comment is not a box the author could tick.
  reject(`<!--\n${UNCHECKED}\n-->`, CHECKED, 'the unticked line was inside a comment');
  // Ticking a box inside code or a comment shows nothing ticked.
  const fenced = (mark) => `\`\`\`\n- [${mark}] ${SENTENCE}\n\`\`\``;
  assert.equal(cla.eventConsent('pull_request_target', prPayload({ action: 'edited', from: `${UNCHECKED}\n\n${fenced(' ')}`, body: `${UNCHECKED}\n\n${fenced('x')}` }), live('bob', `${UNCHECKED}\n\n${fenced('x')}`)).consent, undefined, 'a tick inside a fence');
  // Opening a pull request with the line ticked only inside a comment.
  assert.equal(cla.eventConsent('pull_request_target', prPayload({ action: 'opened', body: `<!--\n${CHECKED}\n-->` }), live('bob', `<!--\n${CHECKED}\n-->`)).consent, undefined, 'opened, ticked only in a comment');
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
  const [d1] = cla.decideStatuses({ membership, records: [lite('alice')] });
  assert.equal(d1.state, 'failure');
  assert.match(d1.description, /@bob/);
  assert.doesNotMatch(d1.description, /@alice/);
  assert.equal(cla.decideStatuses({ membership, records: [lite('alice'), lite('bob')] })[0].state, 'success');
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
  constructor({ records = [], exists = true, reachable = true } = {}) {
    this.exists = exists;
    this.reachable = reachable;
    this.records = records.map((r) => ({ ...r }));
    this.raw = undefined; // file text served instead of `records`, as if written by hand
    this.version = 1;
    this.writes = 0;
    this.reads = 0;
    this.blobReads = 0;
    this.failures = {};
    this.beforePut = undefined;
    const store = this;
    const assertStore = (owner, repo) => assert.deepEqual([owner, repo], ['onrise-factory', 'cla-signatures']);
    this.octokit = {
      rest: {
        repos: {
          async getContent({ owner, repo, path: p, ref, headers }) {
            assert.deepEqual([owner, repo, p, ref], ['onrise-factory', 'cla-signatures', 'signatures/v1.0/cla.json', 'main']);
            assert.equal(headers && headers.accept, 'application/vnd.github.object+json');
            store.reads += 1;
            if (store.failures.get) throw store.failures.get;
            if (!store.reachable || !store.exists) throw httpError(404, 'Not Found');
            const bytes = store.bytes();
            // Like the real API: content is inlined only up to 1 MB.
            const inline = bytes.length <= 1024 * 1024;
            return {
              data: { type: 'file', sha: store.sha, size: bytes.length, encoding: inline ? 'base64' : 'none', content: inline ? bytes.toString('base64') : '' },
            };
          },
          async getBranch() {
            if (!store.reachable) throw httpError(404, 'Not Found');
            return { data: {} };
          },
          async createOrUpdateFileContents({ owner, repo, content, sha: given }) {
            assertStore(owner, repo);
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
            assert.deepEqual(Object.keys(parsed), ['signedContributors']);
            store.records = parsed.signedContributors;
            store.raw = undefined;
            store.exists = true;
            store.version += 1;
            store.writes += 1;
            return { data: { content: { sha: store.sha } } };
          },
        },
        git: {
          async getBlob({ owner, repo, file_sha }) {
            assertStore(owner, repo);
            store.blobReads += 1;
            if (store.failures.blob) throw store.failures.blob;
            if (file_sha !== store.sha) throw httpError(404, 'blob not found');
            const bytes = store.bytes();
            // The real API wraps base64 content in lines.
            return { data: { sha: store.sha, size: bytes.length, encoding: 'base64', content: bytes.toString('base64').replace(/.{60}/g, '$&\n') } };
          },
        },
      },
    };
  }

  bytes() {
    return Buffer.from(this.raw !== undefined ? this.raw : JSON.stringify({ signedContributors: this.records }, null, 2), 'utf8');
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
    return this.records.map((r) => r.id);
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
    this.failures = {};
    this.listingLag = new Map(); // number -> { head } or { hidden: true }: what a lagging list shows
    this.omitLastEditedAt = false;
    this.nullCommentIds = false;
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
        async createCommitStatus({ owner, repo, sha: target, state, context, description, target_url }) {
          assert.equal(`${owner}/${repo}`, `${OWNER}/${REPO}`);
          fail('createStatus', target, state);
          assert.ok(['success', 'failure', 'error', 'pending'].includes(state));
          assert.ok(description.length <= 140);
          if (!gh.statuses.has(target)) gh.statuses.set(target, []);
          gh.statuses.get(target).unshift({ state, description, context, target_url, creator: { login: 'github-actions[bot]' } });
          gh.statusWrites += 1;
        },
        async listCommitStatusesForRef({ ref }) {
          fail('listStatuses', ref);
          return { data: (gh.statuses.get(ref) || []).slice(0, 100) };
        },
      },
      issues: {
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
      runId: 4242,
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
      runId: 4242,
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

  // --- GraphQL, shaped like the real API ---

  page(list, after) {
    const start = after ? Number(after) : 0;
    const nodes = list.slice(start, start + this.pageSize);
    return { nodes, pageInfo: { hasNextPage: start + nodes.length < list.length, endCursor: String(start + nodes.length) } };
  }

  commentNode(c) {
    const node = {
      fullDatabaseId: this.nullCommentIds ? null : String(c.id),
      url: `https://github.com/${OWNER}/${REPO}/pull/x#issuecomment-${c.id}`,
      body: c.body,
      lastEditedAt: c.lastEditedAt,
      author: toActor(c.author),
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
const signed = (login) => lite(login);

// =====================================================================
// The fake store enforces the sha precondition
// =====================================================================

test('fake store rejects a write against a stale sha (409) and a missing sha (422)', async () => {
  const store = new FakeStore({ records: [signed('alice')] });
  const api = store.octokit.rest.repos;
  const { data } = await api.getContent({ owner: 'onrise-factory', repo: 'cla-signatures', path: 'signatures/v1.0/cla.json', ref: 'main', headers: { accept: 'application/vnd.github.object+json' } });
  store.externalAppend(signed('bob'));
  const content = Buffer.from(JSON.stringify({ signedContributors: [] })).toString('base64');
  const where = { owner: 'onrise-factory', repo: 'cla-signatures' };
  await assert.rejects(api.createOrUpdateFileContents({ ...where, content, sha: data.sha }), (e) => e.status === 409);
  await assert.rejects(api.createOrUpdateFileContents({ ...where, content }), (e) => e.status === 422);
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
      await store.octokit.rest.repos.createOrUpdateFileContents({ owner: 'onrise-factory', repo: 'cla-signatures', content, sha: given });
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
  const conflicting = { getFile: api.getFile, putFile: async (args) => { puts += 1; store.externalAppend(lite('carol', 5000 + puts)); return api.putFile(args); } };
  await assert.rejects(cla.appendSignatures(conflicting, [signed('bob')], { ...noWait, maxAttempts: 4 }), /kept changing/);
  assert.equal(puts, 4);
  assert.ok(!store.ids().includes(102));
});

test('appendSignatures stops retrying at its deadline', async () => {
  const store = new FakeStore({ records: [] });
  const api = sigApiFor(store);
  let t = 0;
  let puts = 0;
  const conflicting = { getFile: api.getFile, putFile: async (args) => { puts += 1; store.externalAppend(lite('carol', 7000 + puts)); return api.putFile(args); } };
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

test('a Lite-format store is read as is; new signatures are appended in the new format, without any text', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [lite('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob', { body: CHECKED }));
  const c = num(gh.openPR('carol'));
  await deliver(gh, gh.prContext('opened', b));
  await deliver(gh, gh.comment(c, 'carol', `${SENTENCE}\n`));
  for (const n of [a, b, c]) assert.equal(gh.state(n), 'success');
  assert.deepEqual(gh.store.ids(), [101, 102, 103]);
  assert.deepEqual(gh.store.records[0], lite('alice'), 'the Lite entry is kept as it was');
  assert.deepEqual(gh.store.records[1], {
    login: 'bob',
    id: 102,
    method: 'checkbox',
    cla_version: '1.0',
    repo: `${OWNER}/${REPO}`,
    pull_request: b,
    signed_at: gh.store.records[1].signed_at,
    event: 'opened',
    url: `https://github.com/${OWNER}/${REPO}/pull/${b}`,
    run_id: 4242,
  });
  const comment = gh.store.records[2];
  assert.deepEqual(Object.keys(comment).sort(), ['cla_version', 'comment_id', 'id', 'login', 'method', 'pull_request', 'repo', 'signed_at', 'url']);
  assert.equal(comment.method, 'comment');
  assert.ok(!gh.store.bytes().toString().includes(SENTENCE), 'neither the description nor the comment text is stored');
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
// Statuses
// =====================================================================

test('an unchanged world produces no new statuses, and reconcile never writes a comment', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  const recheck = gh.comment(b, 'maint', 'recheck');
  await deliver(gh, recheck);
  assert.equal(gh.state(a), 'success');
  assert.equal(gh.state(b), 'failure');
  assert.equal(gh.statusOf(gh.head(b)).target_url, `https://github.com/${OWNER}/${REPO}/blob/main/CONTRIBUTING.md#contributor-license-agreement`);
  const statusWrites = gh.statusWrites;
  const comments = [...gh.prs.values()].map((p) => p.comments.length);
  await deliver(gh, recheck);
  await deliver(gh, recheck);
  assert.equal(gh.statusWrites, statusWrites);
  assert.deepEqual([...gh.prs.values()].map((p) => p.comments.length), comments);
  assert.equal(gh.rest.issues.createComment, undefined, 'the fake offers no comment writes at all');
});

test('a `cla` status another account wrote is overwritten, never trusted', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.statuses.set(gh.head(n), [{ state: 'failure', description: 'CLA not signed by @bob', context: 'cla', target_url: `https://github.com/${OWNER}/${REPO}/blob/main/CONTRIBUTING.md#contributor-license-agreement`, creator: { login: 'maint' } }]);
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.statusOf(gh.head(n)).creator.login, 'github-actions[bot]');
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

// Two open PRs on separate SHAs, both signed: anything short of a fully
// successful run must leave neither green.
function signedPair({ pageSize = 2 } = {}) {
  const gh = new FakeGitHub({ pageSize, store: new FakeStore({ records: [signed('alice'), signed('bob')] }) });
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob'));
  return { gh, a, b };
}

function assertAllError(gh, numbers, core) {
  for (const n of numbers) assert.equal(gh.state(n), 'error', `#${n}`);
  assertNoSuccess(gh);
  assert.equal(core.failed.length, 1);
}

test('fail closed: the strong read failing marks every identified head error, siblings included', async () => {
  const { gh, a, b } = signedPair();
  await deliver(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(a), 'success');
  gh.failures.pullsGet = httpError(502);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assertAllError(gh, [a, b], core);
  assert.match(gh.statusOf(gh.head(a)).description, /triggering pull request/);
});

test('fail closed: a malformed strong read still marks the head it showed', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('bob')] }) });
  const n = num(gh.openPR('bob'));
  gh.listingLag.set(n, { hidden: true });
  const get = gh.rest.pulls.get;
  gh.rest.pulls.get = async (args) => {
    const res = await get(args);
    delete res.data.state;
    return res;
  };
  const core = await runReconcile(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'error', 'the head came only from the malformed strong read');
  assert.equal(core.failed.length, 1);
});

test('fail closed: an unreadable comment page marks every identified head error', async () => {
  const { gh, a, b } = signedPair();
  for (let i = 0; i < 3; i += 1) gh.comment(b, 'maint', `note ${i}`);
  gh.failures.ClaPullRequestComments = httpError(500);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assertAllError(gh, [a, b], core);
  assert.match(gh.statusOf(gh.head(a)).description, /comments/);
});

test('fail closed: a signature write failing marks every identified head error', async () => {
  const { gh, a, b } = signedPair();
  const c = num(gh.openPR('carol'));
  gh.prs.get(c).comments.push({ id: 4545, author: USERS.carol, body: SENTENCE, lastEditedAt: null }); // durable, unrecorded
  gh.store.failures.put = httpError(500);
  const core = await runReconcile(gh, gh.comment(a, 'maint', 'recheck'));
  assertAllError(gh, [a, b, c], core);
});

test('fail closed: a status write failing marks every identified head error, including ones already written green', async () => {
  const { gh, a, b } = signedPair();
  // The second success write fails; the first already landed green.
  let writes = 0;
  gh.failures.createStatus = (target, state) => (state === 'success' && ++writes === 2 ? httpError(500) : undefined);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assertAllError(gh, [a, b], core);
  assert.match(gh.statusOf(gh.head(a)).description, /could not publish every status/);
});

test('fail closed: a status list failing is a failed run, never "no status yet, write success"', async () => {
  const { gh, a, b } = signedPair();
  gh.failures.listStatuses = (ref) => (ref === gh.head(b) ? httpError(502) : undefined);
  const core = await runReconcile(gh, gh.comment(a, 'maint', 'recheck'));
  assertAllError(gh, [a, b], core);
  assert.match(core.failed[0], /commit statuses/);
});

test('fail closed: a SHA at the 1000-status limit fails the job and marks every other head error', async () => {
  const { gh, a, b } = signedPair();
  const limit = () => {
    const err = httpError(422, 'Validation Failed');
    err.response = { data: { message: 'This SHA and context has reached the maximum number of statuses.' } };
    return err;
  };
  gh.failures.createStatus = (target) => (target === gh.head(b) ? limit() : undefined);
  const core = await runReconcile(gh, gh.comment(b, 'maint', 'recheck'));
  assert.equal(gh.state(a), 'error');
  assert.equal(gh.statusOf(gh.head(b)), undefined, 'nothing can be written there');
  assert.equal(core.failed.length, 1);
  assert.match(core.failed[0], /limit of 1000 statuses; its pull request needs a new commit/);
  assertNoSuccess(gh);
});

test('fail closed: a failed run marks the head before a push and the head of a closed PR', async () => {
  const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
  const a = num(gh.openPR('alice'));
  const sync = gh.push(a);
  gh.failures.ClaOpenPullRequests = httpError(502);
  await runReconcile(gh, sync);
  assert.equal(gh.statusOf(sync.payload.before).state, 'error', 'synchronize.before');
  assert.equal(gh.state(a), 'error');
  const closed = gh.close(a);
  gh.failures.pullsGet = httpError(502);
  const core = await runReconcile(gh, closed);
  assert.equal(gh.statusOf(closed.payload.pull_request.head.sha).state, 'error', 'the closed PR head');
  assert.equal(core.failed.length, 1);
});

test('fail closed: missing or malformed pageInfo is a failed listing, never the end of the list', async () => {
  const mutations = [
    ['pageInfo missing', (conn) => delete conn.pageInfo],
    ['hasNextPage missing', (conn) => delete conn.pageInfo.hasNextPage],
    ['hasNextPage not a boolean', (conn) => { conn.pageInfo.hasNextPage = 'false'; }],
    ['endCursor missing on a page with more', (conn) => { conn.pageInfo.hasNextPage = true; delete conn.pageInfo.endCursor; }],
    ['endCursor empty on a page with more', (conn) => { conn.pageInfo.hasNextPage = true; conn.pageInfo.endCursor = ''; }],
  ];
  for (const [why, mutate] of mutations) {
    for (const where of ['pullRequests', 'comments', 'commentPage']) {
      const gh = new FakeGitHub({ pageSize: 2, store: new FakeStore({ records: [signed('alice'), signed('bob'), signed('carol')] }) });
      const a = num(gh.openPR('alice'));
      const b = num(gh.openPR('bob'));
      const c = num(gh.openPR('carol'));
      for (let i = 0; i < 4; i += 1) gh.comment(a, 'maint', `note ${i}`);
      const real = gh.graphql.bind(gh);
      gh.graphql = async (query, vars) => {
        const data = await real(query, vars);
        if (where === 'pullRequests' && data.repository.pullRequests && !vars.after) mutate(data.repository.pullRequests);
        if (where === 'comments' && data.repository.pullRequests && !vars.after) mutate(data.repository.pullRequests.nodes[0].comments);
        if (where === 'commentPage' && data.repository.pullRequest) mutate(data.repository.pullRequest.comments);
        return data;
      };
      const core = await runReconcile(gh, gh.comment(c, 'maint', 'recheck'));
      for (const n of [a, b, c]) assert.equal(gh.state(n), 'error', `${why} (${where}): #${n}`);
      assert.equal(core.failed.length, 1, `${why} (${where})`);
    }
  }
});

test('fail closed: a listing whose endCursor does not advance is a failure, not a loop', async () => {
  const { gh, a, b } = signedPair({ pageSize: 1 });
  const real = gh.graphql.bind(gh);
  gh.graphql = async (query, vars) => {
    const data = await real(query, { ...vars, after: null });
    if (data.repository.pullRequests) data.repository.pullRequests.pageInfo = { hasNextPage: true, endCursor: 'same' };
    return data;
  };
  const core = await runReconcile(gh, gh.comment(a, 'maint', 'recheck'));
  assertAllError(gh, [a], core);
  assert.equal(gh.state(b), undefined, 'never listed, never seen');
});

test('a comment without a usable id (null fullDatabaseId) never signs', async () => {
  const gh = new FakeGitHub();
  const n = num(gh.openPR('bob'));
  gh.prs.get(n).comments.push({ id: 4646, author: USERS.bob, body: SENTENCE, lastEditedAt: null }); // no event delivered
  gh.nullCommentIds = true;
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'failure');
  assert.deepEqual(gh.store.ids(), []);
  gh.nullCommentIds = false;
  await deliver(gh, gh.comment(n, 'maint', 'recheck'));
  assert.equal(gh.state(n), 'success');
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

// =====================================================================
// Store validation and size
// =====================================================================

const newComment = (login, over = {}) => ({
  login,
  id: USERS[login].id,
  method: 'comment',
  cla_version: '1.0',
  repo: `${OWNER}/${REPO}`,
  pull_request: 3,
  signed_at: '2026-12-19T00:00:00.000Z',
  comment_id: 77,
  url: `https://github.com/${OWNER}/${REPO}/pull/3#issuecomment-77`,
  ...over,
});
const newCheckbox = (login, over = {}) => ({
  login,
  id: USERS[login].id,
  method: 'checkbox',
  cla_version: '1.0',
  repo: `${OWNER}/${REPO}`,
  pull_request: 3,
  signed_at: '2026-12-19T00:00:00.000Z',
  event: 'opened',
  url: `https://github.com/${OWNER}/${REPO}/pull/3`,
  run_id: 99,
  ...over,
});
const without = (obj, key) => {
  const copy = { ...obj };
  delete copy[key];
  return copy;
};
const fileOf = (entries) => JSON.stringify({ signedContributors: entries }, null, 2);
// A valid file for alice, with carol's entry written as `carolJson`.
const withCarol = (carolJson) => `{"signedContributors": [${JSON.stringify(lite('alice'))}, ${carolJson}]}`;

const INVALID_STORES = [
  ['a string id', fileOf([lite('alice'), { ...lite('carol'), id: '103' }])],
  ['an exponent string id', fileOf([lite('alice'), { ...lite('carol'), id: '1.02e2' }])],
  ['an exponent number id', withCarol('{"name":"carol","id":1.03e2,"comment_id":1,"created_at":"2026-01-02T03:04:05Z","repoId":1,"pullRequestNo":1}')],
  ['a fractional-form id', withCarol('{"name":"carol","id":103.0,"comment_id":1,"created_at":"2026-01-02T03:04:05Z","repoId":1,"pullRequestNo":1}')],
  ['a leading-zero number', withCarol('{"name":"carol","id":103,"comment_id":01,"created_at":"2026-01-02T03:04:05Z","repoId":1,"pullRequestNo":1}')],
  ['an unsafe integer id', withCarol('{"name":"carol","id":9007199254740993,"comment_id":1,"created_at":"2026-01-02T03:04:05Z","repoId":1,"pullRequestNo":1}')],
  ['a zero id', fileOf([lite('alice'), { ...lite('carol'), id: 0 }])],
  ['a negative id', fileOf([lite('alice'), { ...lite('carol'), id: -103 }])],
  ['a missing id', fileOf([lite('alice'), without(lite('carol'), 'id')])],
  ['a Lite entry without its login', fileOf([lite('alice'), without(lite('carol'), 'name')])],
  ['a Lite entry without its comment id', fileOf([lite('alice'), without(lite('carol'), 'comment_id')])],
  ['a Lite entry with an extra key', fileOf([lite('alice'), { ...lite('carol'), body: SENTENCE }])],
  ['a new entry without its login', fileOf([lite('alice'), without(newComment('carol'), 'login')])],
  ['a new entry storing text', fileOf([lite('alice'), { ...newComment('carol'), body: SENTENCE }])],
  ['a comment entry without its comment id', fileOf([lite('alice'), without(newComment('carol'), 'comment_id')])],
  ['a checkbox entry without its run id', fileOf([lite('alice'), without(newCheckbox('carol'), 'run_id')])],
  ['a checkbox entry with an unknown event', fileOf([lite('alice'), newCheckbox('carol', { event: 'synchronize' })])],
  ['an unknown method', fileOf([lite('alice'), newComment('carol', { method: 'email' })])],
  ['another CLA version', fileOf([lite('alice'), newComment('carol', { cla_version: '2.0' })])],
  ['a non-GitHub evidence URL', fileOf([lite('alice'), newComment('carol', { url: 'https://evil.example/x' })])],
  ['a null entry', fileOf([lite('alice'), null])],
  ['a bare array', JSON.stringify([lite('alice')])],
  ['an extra top-level key', JSON.stringify({ signedContributors: [lite('alice')], note: 'x' })],
  ['invalid JSON', '{"signedContributors": ['],
];

test('validateEntry accepts the Lite format and both new-format methods', () => {
  for (const entry of [lite('alice'), newComment('alice'), newCheckbox('alice', { event: 'edited' })]) cla.validateEntry(entry);
  assert.deepEqual(cla.parseSignaturesFile(fileOf([lite('alice'), newComment('bob'), newCheckbox('carol')])).map((r) => r.id), [101, 102, 103]);
  assert.deepEqual(cla.parseSignaturesFile('{"signedContributors": []}'), []);
});

test('store validation: every invalid store is rejected as a whole', () => {
  for (const [why, raw] of INVALID_STORES) assert.throws(() => cla.parseSignaturesFile(raw), /CLA signatures file/, why);
});

test('store validation: one invalid entry makes the store untrusted; reconcile marks every head error, even a signed author\'s', async () => {
  for (const [why, raw] of INVALID_STORES) {
    const gh = new FakeGitHub();
    const a = num(gh.openPR('alice'));
    const c = num(gh.openPR('carol'));
    gh.store.raw = raw;
    const core = await runReconcile(gh, gh.comment(a, 'maint', 'recheck'));
    assert.equal(gh.state(a), 'error', `${why}: alice is not trusted from a store that is not trusted`);
    assert.equal(gh.state(c), 'error', why);
    assert.match(gh.statusOf(gh.head(a)).description, /signatures store/, why);
    assert.equal(core.failed.length, 1, why);
    assertNoSuccess(gh);
  }
});

test('store validation: record refuses to append to an invalid store, and the audit opens an issue', async () => {
  for (const [why, raw] of INVALID_STORES) {
    const gh = new FakeGitHub();
    const b = num(gh.openPR('bob', { body: CHECKED }));
    gh.store.raw = raw;
    const record = await runRecord(gh, gh.prContext('opened', b));
    assert.equal(record.failed.length, 1, why);
    assert.equal(gh.store.writes, 0, why);
    assert.equal(gh.state(b), 'error', why);
    const a = num(gh.openPR('alice'));
    const core = await runAudit(gh, gh.close(a, { merged: true }));
    assert.equal(core.failed.length, 1, why);
    assert.match(core.failed[0], /could not be checked/, why);
    assert.equal(gh.issues.length, 1, why);
  }
});

test('a record that would not validate is never written', async () => {
  const store = new FakeStore({ records: [] });
  await assert.rejects(cla.appendSignatures(sigApiFor(store), [{ ...newComment('bob'), body: SENTENCE }], noWait), /invalid/);
  assert.equal(store.writes, 0);
  // A checkbox signature needs the workflow run id as its evidence.
  const gh = new FakeGitHub();
  const opened = gh.openPR('bob', { body: CHECKED });
  delete opened.runId;
  const core = await runRecord(gh, opened);
  assert.equal(core.failed.length, 1);
  assert.equal(gh.store.writes, 0);
});

test('a store over 1 MB is read through the blob API and appended to', async () => {
  const records = Array.from({ length: 7000 }, (_, i) => lite('alice', 20000 + i));
  records.push(lite('alice'));
  const gh = new FakeGitHub({ store: new FakeStore({ records }) });
  assert.ok(gh.store.bytes().length > 1024 * 1024, `${gh.store.bytes().length} bytes`);
  const a = num(gh.openPR('alice'));
  const b = num(gh.openPR('bob', { body: CHECKED }));
  const { record, reconcile } = await deliver(gh, gh.prContext('opened', b));
  assert.deepEqual([record.failed, reconcile.failed], [[], []]);
  assert.equal(gh.state(a), 'success');
  assert.equal(gh.state(b), 'success');
  assert.equal(gh.store.records.length, 7002);
  assert.ok(gh.store.blobReads > 0);
});

test('fail closed: a store the blob API cannot serve is an error', async () => {
  const cases = [
    ['the blob read fails', (store) => { store.failures.blob = httpError(500); }],
    ['the file is over 100 MB', (store) => {
      const get = store.octokit.rest.repos.getContent;
      store.octokit.rest.repos.getContent = async (args) => {
        const res = await get(args);
        res.data.size = 101 * 1024 * 1024;
        return res;
      };
    }],
    ['the blob size disagrees with the metadata', (store) => {
      const get = store.octokit.rest.repos.getContent;
      store.octokit.rest.repos.getContent = async (args) => {
        const res = await get(args);
        res.data.size += 1;
        return res;
      };
    }],
    ['the path is a directory', (store) => {
      store.octokit.rest.repos.getContent = async () => ({ data: [] });
    }],
  ];
  for (const [why, breakStore] of cases) {
    const gh = new FakeGitHub({ store: new FakeStore({ records: [signed('alice')] }) });
    const a = num(gh.openPR('alice'));
    breakStore(gh.store);
    const core = await runReconcile(gh, gh.comment(a, 'maint', 'recheck'));
    assert.equal(gh.state(a), 'error', why);
    assert.equal(core.failed.length, 1, why);
  }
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
const ORACLE_SENTENCE = 'I have read the CLA Document and I hereby sign the CLA';
const oracleSigningComment = (body) => [ORACLE_SENTENCE, `${ORACLE_SENTENCE}\n`, `${ORACLE_SENTENCE}\r\n`].includes(body);
// The generator hides template lines only behind fences and comments written
// on lines of their own, or behind a comment on the same line, so the oracle
// models exactly that: a box counts on its own line, outside those, followed
// by a blank line or the end.
function oracleBoxes(body) {
  const boxes = { ticked: 0, unticked: 0, tickedText: 0 };
  const lines = body.split('\n');
  let fence = false;
  let comment = false;
  lines.forEach((line, i) => {
    boxes.tickedText += line.split(`[x] ${ORACLE_SENTENCE}`).length - 1;
    if (!comment && line === '```') fence = !fence;
    else if (!fence && line === '<!--') comment = true;
    else if (comment && line === '-->') comment = false;
    else if (!fence && !comment && (lines[i + 1] === undefined || lines[i + 1] === '')) {
      if (line === `- [x] ${ORACLE_SENTENCE}`) boxes.ticked += 1;
      if (line === `- [ ] ${ORACLE_SENTENCE}`) boxes.unticked += 1;
    }
  });
  return boxes;
}
const oracleAllowlisted = (user) => ORACLE_ALLOWLIST.some(([login, type]) => user.login === login && user.type === type);
const oracleCanSign = (user) => user.type === 'User' && user.login !== 'ghost' && user.id !== 10137 && !oracleAllowlisted(user);

// The author id a record job, running now, must store for this event.
function oracleEventConsent(gh, context) {
  const p = context.payload;
  if (context.eventName === 'issue_comment') {
    if (p.action !== 'created' || !p.issue.pull_request) return undefined;
    const pr = gh.prs.get(p.issue.number);
    const ok = oracleCanSign(pr.author) && p.sender.id === pr.author.id && p.comment.user.id === pr.author.id && oracleSigningComment(p.comment.body);
    return ok ? pr.author.id : undefined;
  }
  if (p.action !== 'opened' && p.action !== 'edited') return undefined;
  const pr = gh.prs.get(p.number);
  if (!oracleCanSign(pr.author) || p.sender.id !== pr.author.id) return undefined;
  if (oracleBoxes(p.pull_request.body).ticked === 0 || oracleBoxes(pr.body).ticked === 0) return undefined;
  if (p.action === 'edited') {
    if (!(p.changes && p.changes.body)) return undefined;
    const before = oracleBoxes(p.changes.body.from);
    if (before.ticked > 0 || before.unticked === 0 || oracleBoxes(p.pull_request.body).tickedText <= before.tickedText) return undefined;
  }
  return pr.author.id;
}

// Author ids a reconcile, running now, must store from comments still on
// GitHub (only for PRs the listing shows).
function oracleDurableConsents(gh) {
  const ids = new Set();
  for (const pr of gh.openPRs()) {
    if ((gh.listingLag.get(pr.number) || {}).hidden || !oracleCanSign(pr.author)) continue;
    if (pr.comments.some((c) => c.author === pr.author && c.lastEditedAt === null && oracleSigningComment(c.body))) ids.add(pr.author.id);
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

let lastStepKind;

function randomStep(gh, rnd) {
  const pick = (list) => list[Math.floor(rnd() * list.length)];
  const open = gh.openPRs();
  const all = [...gh.prs.values()];
  const kind =
    open.length === 0
      ? 'open'
      : pick(['open', 'open', 'push', 'push-shared', 'leave-shared', 'sign', 'sign-variant', 'chatter', 'impostor', 'edit-comment', 'edit-comment', 'tick', 'tick', 'maint-edit', 'maint-tick', 'hide-tick', 'reveal', 'untick', 'title', 'close', 'reopen', 'recheck']);
  lastStepKind = kind;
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
    case 'sign-variant':
      return gh.comment(pr.number, pr.author.login, pick([`${SENTENCE}\n`, `${SENTENCE}\r\n`, ` ${SENTENCE}`, `${SENTENCE} `, `${SENTENCE}\n\n`, SENTENCE.toLowerCase(), `${SENTENCE}.`]));
    case 'hide-tick': {
      const hidden = pick([`<!--\n${CHECKED}\n-->`, `\`\`\`\n${CHECKED}\n\`\`\``, `${CHECKED}<!-- note -->`, `${CHECKED}\nfolded`]);
      return gh.editBody(pr.number, rnd() < 0.7 ? 'maint' : pr.author.login, rnd() < 0.5 ? hidden : `${hidden}\n\n${UNCHECKED}`);
    }
    case 'reveal': {
      const revealed = pr.body.split('\n').filter((l) => !['<!--', '-->', '```', 'folded'].includes(l)).join('\n').replace('<!-- note -->', '');
      return gh.editBody(pr.number, pr.author.login, rnd() < 0.5 ? revealed : revealed.replace(`\n\n${UNCHECKED}`, ''));
    }
    case 'chatter':
      return gh.comment(pr.number, rnd() < 0.7 ? pr.author.login : 'maint', 'thanks, will update');
    case 'impostor':
      return gh.comment(pr.number, pick(['maint', 'ghost', 'other[bot]']), SENTENCE);
    case 'edit-comment': {
      const c = pick(pr.comments.concat([undefined]));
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
  let uncoveredTicks = 0;
  let acceptedVariants = 0;
  let rejectedVariants = 0;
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
        const p = context.payload;
        if (p.action === 'edited' && p.changes && p.changes.body && p.sender.id === gh.prs.get(p.number).author.id) {
          const before = oracleBoxes(p.changes.body.from);
          const after = oracleBoxes(p.pull_request.body);
          if (after.ticked > 0 && before.ticked === 0 && after.tickedText === before.tickedText) uncoveredTicks += 1;
        }
        if (context.eventName === 'issue_comment' && p.action === 'created' && p.comment.body !== SENTENCE && p.comment.body.includes(SENTENCE)) {
          if (id !== undefined) acceptedVariants += 1;
          else rejectedVariants += 1;
        }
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
      if (rnd() < 0.1) gh.store.beforePut = (s) => s.externalAppend(lite('carol', 8000 + s.version));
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
  assert.ok(uncoveredTicks > 5, `${uncoveredTicks} author edits only uncovered a tick`);
  assert.ok(acceptedVariants > 5 && rejectedVariants > 10, `${acceptedVariants} accepted and ${rejectedVariants} rejected sentence variants`);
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
  assert.match(reconcile, /pull-requests: read/);
  assert.doesNotMatch(reconcile, /pull-requests: write/, 'reconcile writes statuses only, never comments');

  const audit = jobBlock(yml, 'audit');
  assert.ok(audit.includes("if: github.event_name == 'pull_request_target' && github.event.action == 'closed' && github.event.pull_request.merged"));
  assert.match(audit, /issues: write/);
  assert.doesNotMatch(audit, /concurrency:/);

  const actions = yml.match(/^\s*- uses: \S+/gm);
  assert.equal(actions.length, 6);
  for (const uses of actions) assert.match(uses, /@[0-9a-f]{40}$/, `${uses} is pinned to a commit`);
});
