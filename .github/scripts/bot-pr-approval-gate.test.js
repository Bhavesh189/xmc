// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  parseOwners,
  parseBotAuthors,
  parseRequiredApprovals,
  evaluateBotPrApproval,
  run,
} = require('./bot-pr-approval-gate');

const HEAD = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const OLD = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';
const OWNERS = parseOwners('# comment\nAlice\n@Bob # inline\nCarol\n');
const BOTS = parseBotAuthors('xmc-grain[bot]');

function makePr(login = 'xmc-grain[bot]', sha = HEAD) {
  return { number: 42, user: { login }, head: { sha } };
}

function makeReview(id, login, state, { commitId = HEAD, type = 'User', submittedAt } = {}) {
  return {
    id,
    user: { login, type },
    state,
    commit_id: commitId,
    submitted_at: submittedAt || `2026-12-29T00:00:${String(id).padStart(2, '0')}Z`,
  };
}

test('parseOwners strips comments, whitespace, and leading @ and lowercases', () => {
  assert.deepEqual([...OWNERS].sort(), ['alice', 'bob', 'carol']);
});

test('parseRequiredApprovals defaults to 2 and rejects invalid values', () => {
  assert.equal(parseRequiredApprovals(undefined), 2);
  assert.equal(parseRequiredApprovals(''), 2);
  assert.equal(parseRequiredApprovals('3'), 3);
  assert.throws(() => parseRequiredApprovals('0'));
  assert.throws(() => parseRequiredApprovals('-1'));
  assert.throws(() => parseRequiredApprovals('abc'));
});

test('non-bot PR passes without owner approvals', () => {
  const res = evaluateBotPrApproval({
    pr: makePr('alice'),
    reviews: [],
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.required, false);
  assert.equal(res.passed, true);
});

test('bot PR fails with fewer than 2 distinct human OWNERS approvals on HEAD', () => {
  const reviews = [
    makeReview(1, 'Alice', 'APPROVED'),
    makeReview(2, 'alice', 'APPROVED'),
    makeReview(3, 'Bob', 'APPROVED', { commitId: OLD }),
    makeReview(4, 'outsider', 'APPROVED'),
    makeReview(5, 'github-actions[bot]', 'APPROVED', { type: 'Bot' }),
    makeReview(6, 'Carol', 'COMMENTED'),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.required, true);
  assert.equal(res.passed, false);
  assert.deepEqual(res.approvedBy, ['alice']);
});

test('bot accounts are ignored even if listed in OWNERS', () => {
  const ownersWithBot = parseOwners('Alice\ngithub-actions[bot]\nbot-user\n');
  const reviews = [
    makeReview(1, 'Alice', 'APPROVED'),
    makeReview(2, 'github-actions[bot]', 'APPROVED', { type: 'User' }),
    makeReview(3, 'bot-user', 'APPROVED', { type: 'Bot' }),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: ownersWithBot,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.passed, false);
  assert.deepEqual(res.approvedBy, ['alice']);
});

test('bot PR passes with 2 distinct human OWNERS approvals on HEAD', () => {
  const reviews = [
    makeReview(1, 'Alice', 'APPROVED'),
    makeReview(2, 'Bob', 'APPROVED'),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.passed, true);
  assert.deepEqual(res.approvedBy, ['alice', 'bob']);
});

test('dismissed review clears prior approval', () => {
  const reviews = [
    makeReview(1, 'Alice', 'APPROVED'),
    makeReview(2, 'Bob', 'APPROVED'),
    makeReview(3, 'Bob', 'DISMISSED'),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.passed, false);
  assert.deepEqual(res.approvedBy, ['alice']);
});

test('unresolved CHANGES_REQUESTED from an owner blocks even with 2 approvals', () => {
  const reviews = [
    makeReview(1, 'Alice', 'APPROVED'),
    makeReview(2, 'Bob', 'APPROVED'),
    makeReview(3, 'Carol', 'CHANGES_REQUESTED', { commitId: OLD }),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.passed, false);
  assert.deepEqual(res.changesRequestedBy, ['carol']);
});

test('subsequent APPROVED on HEAD clears prior CHANGES_REQUESTED', () => {
  const reviews = [
    makeReview(2, 'Alice', 'APPROVED'),
    makeReview(1, 'Alice', 'CHANGES_REQUESTED', { commitId: OLD }),
    makeReview(3, 'Bob', 'APPROVED'),
  ];
  const res = evaluateBotPrApproval({
    pr: makePr(),
    reviews,
    owners: OWNERS,
    botAuthors: BOTS,
    requiredApprovals: 2,
  });
  assert.equal(res.passed, true);
  assert.deepEqual(res.approvedBy, ['alice', 'bob']);
});

test('run skips cleanly on merge_group events', async () => {
  const infos = [];
  const failures = [];
  await run({
    github: {},
    context: { eventName: 'merge_group', repo: { owner: 'google', repo: 'xmc' }, payload: {} },
    core: { info: m => infos.push(m), setFailed: m => failures.push(m) },
  });
  assert.equal(failures.length, 0);
  assert.equal(infos.length, 1);
});
