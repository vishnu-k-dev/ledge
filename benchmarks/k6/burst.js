// Concurrent bursts: 500 VUs, then 1,000 VUs, each VU firing transfers back-to-back at the same moment.
import { check } from 'k6';
import { createAccounts, transfer, pickPair, okWrite, sumBalances, assertReconciled } from './lib.js';

const INITIAL = 10000000;

export const options = {
  setupTimeout: '120s',
  scenarios: {
    burst_500: { executor: 'per-vu-iterations', vus: 500, iterations: 5, maxDuration: '2m' },
    burst_1000: { executor: 'per-vu-iterations', vus: 1000, iterations: 5, maxDuration: '3m', startTime: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{scenario:burst_500}': ['p(95)<1000'],
    'http_req_duration{scenario:burst_1000}': ['p(95)<2000'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return { ids: createAccounts(Number(__ENV.ACCOUNTS || 100), INITIAL, 'burst') };
}

export default function ({ ids }) {
  const [a, b] = pickPair(ids);
  okWrite(transfer(a, b, 1 + Math.floor(Math.random() * 10000)));
}

export function teardown({ ids }) {
  // Transfers only move money inside the pool, so the pool total is conserved.
  const total = sumBalances(ids);
  check(total, { 'pool total conserved': (t) => t === ids.length * INITIAL });
  assertReconciled();
}
