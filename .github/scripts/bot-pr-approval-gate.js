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

const fs = require('fs');

const DEFAULT_BOT_AUTHORS = 'xmc-grain[bot]';
const DEFAULT_REQUIRED_APPROVALS = 2;

/**
 * Pure function: Parses a flat OWNERS file (one GitHub username per line, `#` comments).
 * @param {string} content
 * @returns {Set<string>} Lowercased owner usernames (without leading `@`).
 */
function parseOwners(content) {
  const owners = new Set();
  for (const rawLine of String(content || '').split(/\r?\n/)) {
    const cleaned = rawLine.split('#')[0].trim().replace(/^@/, '').toLowerCase();
    if (cleaned) {
      owners.add(cleaned);
    }
  }
  return owners;
}

/**
 * Pure function: Parses comma/newline-separated bot PR author logins.
 * @param {string|undefined} raw
 * @returns {Set<string>}
 */
function parseBotAuthors(raw) {
  const source = raw === undefined || raw === null || String(raw).trim() === ''
    ? DEFAULT_BOT_AUTHORS
    : String(raw);
  const bots = new Set();
  for (const entry of source.split(/[\r\n,]+/)) {
    const cleaned = entry.trim().toLowerCase();
    if (cleaned) {
      bots.add(cleaned);
    }
  }
  return bots;
}

/**
 * Pure function: Parses a positive integer required-approval count (fail-closed on invalid input).
 * @param {string|number|undefined} raw
 * @returns {number}
 */
function parseRequiredApprovals(raw) {
  if (raw === undefined || raw === null || String(raw).trim() === '') {
    return DEFAULT_REQUIRED_APPROVALS;
  }
  const text = String(raw).trim();
  if (!/^[1-9]\d*$/.test(text)) {
    throw new Error(`Invalid REQUIRED_APPROVALS value "${raw}": expected a positive integer.`);
  }
  return parseInt(text, 10);
}

/**
 * Pure function: Returns true when a GitHub user object represents a bot account.
 * @param {Object|null|undefined} user
 * @returns {boolean}
 */
function isBotUser(user) {
  if (!user) {
    return true;
  }
  const type = String(user.type || '').toLowerCase();
  const login = String(user.login || '').toLowerCase();
  return type === 'bot' || login.endsWith('[bot]');
}

/**
 * Pure function: Sorts reviews chronologically (oldest first) for deterministic state replay.
 * @param {Array<Object>} reviews
 * @returns {Array<Object>}
 */
function sortReviewsChronologically(reviews) {
  return [...(reviews || [])].sort((a, b) => {
    const timeA = a && a.submitted_at ? Date.parse(a.submitted_at) || 0 : 0;
    const timeB = b && b.submitted_at ? Date.parse(b.submitted_at) || 0 : 0;
    if (timeA !== timeB) {
      return timeA - timeB;
    }
    return (Number(a && a.id) || 0) - (Number(b && b.id) || 0);
  });
}

/**
 * Pure function: Returns the lowercased reviewer login if eligible, or null otherwise.
 * @param {Object|null|undefined} review
 * @param {Set<string>} owners
 * @param {string} authorLower
 * @returns {string|null}
 */
function eligibleReviewerLogin(review, owners, authorLower) {
  if (!review || isBotUser(review.user)) {
    return null;
  }
  const login = String(review.user.login || '').toLowerCase();
  if (!login || login === authorLower || !owners.has(login)) {
    return null;
  }
  return login;
}

/**
 * Pure function: Applies one chronological review transition for an eligible owner.
 * @param {string} login
 * @param {Object} review
 * @param {string} headSha
 * @param {Set<string>} approved
 * @param {Set<string>} changesRequested
 */
function applyReviewState(login, review, headSha, approved, changesRequested) {
  const state = String(review.state || '').toUpperCase();
  if (state === 'APPROVED' && headSha && review.commit_id === headSha) {
    approved.add(login);
    changesRequested.delete(login);
  } else if (state === 'CHANGES_REQUESTED') {
    approved.delete(login);
    changesRequested.add(login);
  } else if (state === 'DISMISSED') {
    approved.delete(login);
    changesRequested.delete(login);
  }
}

/**
 * Pure function: Collects distinct human OWNERS approvals on `headSha` and unresolved change requests.
 * @param {Array<Object>} reviews
 * @param {Set<string>} owners
 * @param {string} headSha
 * @param {string} authorLogin
 * @returns {{approvedBy: string[], changesRequestedBy: string[]}}
 */
function collectHeadOwnerApprovals(reviews, owners, headSha, authorLogin) {
  const authorLower = String(authorLogin || '').toLowerCase();
  const approved = new Set();
  const changesRequested = new Set();

  for (const review of sortReviewsChronologically(reviews)) {
    const login = eligibleReviewerLogin(review, owners, authorLower);
    if (login) {
      applyReviewState(login, review, headSha, approved, changesRequested);
    }
  }

  return {
    approvedBy: [...approved].sort(),
    changesRequestedBy: [...changesRequested].sort(),
  };
}

/**
 * Pure function: Evaluates whether a PR satisfies the bot-PR human OWNERS approval gate.
 * @param {Object} params
 * @param {Object} params.pr
 * @param {Array<Object>} params.reviews
 * @param {Set<string>} params.owners
 * @param {Set<string>} params.botAuthors
 * @param {number} params.requiredApprovals
 * @returns {{required: boolean, passed: boolean, approvedBy: string[], changesRequestedBy: string[], message: string}}
 */
function evaluateBotPrApproval({ pr, reviews, owners, botAuthors, requiredApprovals }) {
  const author = String(pr?.user?.login || '');
  if (!botAuthors.has(author.toLowerCase())) {
    return {
      required: false,
      passed: true,
      approvedBy: [],
      changesRequestedBy: [],
      message: `PR author @${author || 'unknown'} is not in the gated bot list; check passes.`,
    };
  }

  const headSha = String(pr?.head?.sha || '');
  const { approvedBy, changesRequestedBy } = collectHeadOwnerApprovals(
    reviews,
    owners,
    headSha,
    author
  );
  const shortSha = headSha ? headSha.slice(0, 12) : 'unknown';

  if (changesRequestedBy.length > 0) {
    return {
      required: true,
      passed: false,
      approvedBy,
      changesRequestedBy,
      message: `Bot PR by @${author} at ${shortSha} has unresolved changes requested by OWNERS: ${changesRequestedBy.join(', ')}.`,
    };
  }
  if (approvedBy.length < requiredApprovals) {
    const list = approvedBy.length > 0 ? approvedBy.join(', ') : 'none';
    return {
      required: true,
      passed: false,
      approvedBy,
      changesRequestedBy,
      message: `Bot PR by @${author} at ${shortSha} requires ${requiredApprovals} distinct human OWNERS approvals on HEAD (found ${approvedBy.length}: ${list}).`,
    };
  }

  return {
    required: true,
    passed: true,
    approvedBy,
    changesRequestedBy,
    message: `Bot PR by @${author} at ${shortSha} has ${approvedBy.length}/${requiredApprovals} required human OWNERS approvals (${approvedBy.join(', ')}).`,
  };
}

/**
 * Orchestrator invoked by actions/github-script.
 * @param {{github: Object, context: Object, core: Object, ownersPath?: string, env?: Object}} params
 */
async function run({ github, context, core, ownersPath = 'OWNERS', env = process.env }) {
  if (context.eventName === 'merge_group') {
    core.info('Merge queue event; bot PR approvals are verified on the pull request prior to enqueue.');
    return;
  }

  const payloadPr = context.payload && context.payload.pull_request;
  if (!payloadPr || !payloadPr.number) {
    core.setFailed(`Unsupported event "${context.eventName}": missing pull_request payload.`);
    return;
  }

  const owners = parseOwners(fs.readFileSync(ownersPath, 'utf8'));
  if (owners.size === 0) {
    core.setFailed(`No active owners found in ${ownersPath}; failing closed.`);
    return;
  }

  const botAuthors = parseBotAuthors(env.BOT_AUTHORS);
  const requiredApprovals = parseRequiredApprovals(env.REQUIRED_APPROVALS);
  const { owner, repo } = context.repo;
  const pullNumber = payloadPr.number;

  const { data: pr } = await github.rest.pulls.get({ owner, repo, pull_number: pullNumber });
  const reviews = await github.paginate(github.rest.pulls.listReviews, {
    owner,
    repo,
    pull_number: pullNumber,
    per_page: 100,
  });

  const result = evaluateBotPrApproval({ pr, reviews, owners, botAuthors, requiredApprovals });
  if (result.passed) {
    core.info(result.message);
  } else {
    core.setFailed(result.message);
  }
}

module.exports = {
  DEFAULT_BOT_AUTHORS,
  DEFAULT_REQUIRED_APPROVALS,
  parseOwners,
  parseBotAuthors,
  parseRequiredApprovals,
  isBotUser,
  collectHeadOwnerApprovals,
  evaluateBotPrApproval,
  run,
};
