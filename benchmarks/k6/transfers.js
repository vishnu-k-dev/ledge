// Concurrent transfers across a pool of accounts. Random pairs in both directions exercise lock ordering.
import { check } from 'k6';
import { createAccounts, transfer, pickPair, okWrite, sumBalances, assertReconciled } from './lib.js';

const INITIAL = 1000000;

export const options = {
  vus: Number(__ENV.VUS || 100),
  duration: __ENV.DURATION || '60s',
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{name:transfer}': ['p(95)<300'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return { ids: createAccounts(Number(__ENV.ACCOUNTS || 50), INITIAL, 'xfer') };
}

export default function ({ ids }) {
  const [a, b] = pickPair(ids);
  okWrite(transfer(a, b, 1 + Math.floor(Math.random() * 20000)));
}

export function teardown({ ids }) {
  const total = sumBalances(ids);
  check(total, { 'pool total conserved': (t) => t === ids.length * INITIAL });
  assertReconciled();
}
