// Duplicate-idempotency-key storm: every VU sends the SAME key + payload at roughly the same moment.
// Exactly one deposit per key may take effect; every other request must replay the original 201.
import { check } from 'k6';
import { Counter } from 'k6/metrics';
import { createAccounts, deposit, balance, assertReconciled } from './lib.js';

const KEYS = Number(__ENV.KEYS || 20);
const AMOUNT = 100;
const replays = new Counter('idempotent_replays');

export const options = {
  scenarios: {
    storm: { executor: 'per-vu-iterations', vus: Number(__ENV.VUS || 200), iterations: KEYS, maxDuration: '2m' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{name:deposit}': ['p(95)<1000'],
    checks: ['rate>0.999'],
  },
};

export function setup() {
  return { id: createAccounts(1, 0, 'storm')[0], run: `${Date.now()}` };
}

export default function ({ id, run }) {
  // __ITER is shared across VUs, so all VUs collide on key N during iteration N.
  const r = deposit(id, AMOUNT, `storm-${run}-${__ITER}`);
  check(r, { 'storm 201': (x) => x.status === 201 });
  if (r.headers['Idempotent-Replayed'] === 'true') replays.add(1);
}

export function teardown({ id }) {
  const b = balance(id).json('data.balance_paise');
  check(b, { 'exactly one effect per key': (v) => v === KEYS * AMOUNT });
  assertReconciled();
}
