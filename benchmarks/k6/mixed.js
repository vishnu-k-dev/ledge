// 100 VUs, mixed workload: 30% deposit, 20% withdraw, 35% transfer, 15% balance read.
import { check } from 'k6';
import { createAccounts, deposit, withdraw, transfer, balance, pick, pickPair, okWrite, assertReconciled } from './lib.js';

export const options = {
  setupTimeout: '120s',
  vus: Number(__ENV.VUS || 100),
  duration: __ENV.DURATION || '60s',
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{name:deposit}': ['p(95)<250'],
    'http_req_duration{name:withdraw}': ['p(95)<250'],
    'http_req_duration{name:transfer}': ['p(95)<300'],
    'http_req_duration{name:balance}': ['p(95)<100'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return { ids: createAccounts(Number(__ENV.ACCOUNTS || 200), 1000000, 'mixed') };
}

export default function ({ ids }) {
  const amt = 1 + Math.floor(Math.random() * 5000);
  const roll = Math.random();
  if (roll < 0.3) okWrite(deposit(pick(ids), amt));
  else if (roll < 0.5) okWrite(withdraw(pick(ids), amt));
  else if (roll < 0.85) {
    const [a, b] = pickPair(ids);
    okWrite(transfer(a, b, amt));
  } else check(balance(pick(ids)), { 'balance 200': (r) => r.status === 200 });
}

export function teardown() {
  assertReconciled();
}
