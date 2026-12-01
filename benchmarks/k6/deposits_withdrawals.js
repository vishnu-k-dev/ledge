// Concurrent deposits + withdrawals hammering a few hot accounts (row-lock contention).
import { check } from 'k6';
import { createAccounts, deposit, withdraw, pick, okWrite, assertReconciled } from './lib.js';

const DURATION = __ENV.DURATION || '30s';

export const options = {
  scenarios: {
    deposits: { executor: 'constant-vus', vus: 50, duration: DURATION, exec: 'dep' },
    withdrawals: { executor: 'constant-vus', vus: 50, duration: DURATION, exec: 'wd' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{name:deposit}': ['p(95)<500'],
    'http_req_duration{name:withdraw}': ['p(95)<500'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return { ids: createAccounts(Number(__ENV.ACCOUNTS || 5), 100000, 'hot') };
}

const amt = () => 1 + Math.floor(Math.random() * 1000);

export function dep({ ids }) {
  okWrite(deposit(pick(ids), amt()));
}

// Withdrawals may legitimately get 422 INSUFFICIENT_FUNDS; the DB CHECK keeps balances >= 0.
export function wd({ ids }) {
  const r = withdraw(pick(ids), amt());
  okWrite(r);
  if (r.status === 422) check(r, { '422 is INSUFFICIENT_FUNDS': (x) => x.json('error.code') === 'INSUFFICIENT_FUNDS' });
}

export function teardown() {
  assertReconciled();
}
