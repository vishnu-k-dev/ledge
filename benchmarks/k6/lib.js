// Shared helpers for Ledge k6 scripts. BASE_URL defaults to the compose app on the host.
import http from 'k6/http';
import { check, fail } from 'k6';

export const ROOT = __ENV.BASE_URL || 'http://localhost:8080';
export const BASE = `${ROOT}/api/v1`;
const JSON_HDR = { 'Content-Type': 'application/json' };

// 422 (INSUFFICIENT_FUNDS) is an expected business outcome under contention, not a failure.
http.setResponseCallback(http.expectedStatuses(200, 201, 422));

export function key() {
  return `k6-${__VU}-${__ITER}-${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

export function createAccounts(n, initialPaise, prefix = 'bench') {
  const ids = [];
  for (let i = 0; i < n; i++) {
    const body = { name: `${prefix}-${i}` };
    if (initialPaise > 0) body.initial_balance_paise = initialPaise;
    const r = http.post(`${BASE}/accounts`, JSON.stringify(body), { headers: JSON_HDR, tags: { name: 'setup' } });
    if (r.status !== 201) fail(`setup: create account -> ${r.status} ${r.body}`);
    ids.push(r.json('data.id'));
  }
  return ids;
}

function post(path, body, idemKey, tag) {
  return http.post(`${BASE}${path}`, JSON.stringify(body), {
    headers: Object.assign({ 'Idempotency-Key': idemKey || key() }, JSON_HDR),
    tags: { name: tag },
  });
}

export const deposit = (id, amt, k) => post('/transactions/deposit', { account_id: id, amount_paise: amt }, k, 'deposit');
export const withdraw = (id, amt, k) => post('/transactions/withdraw', { account_id: id, amount_paise: amt }, k, 'withdraw');
export const transfer = (from, to, amt, k) =>
  post('/transactions/transfer', { from_account_id: from, to_account_id: to, amount_paise: amt }, k, 'transfer');

export const balance = (id) => http.get(`${BASE}/accounts/${id}/balance`, { tags: { name: 'balance' } });

export function pick(arr) {
  return arr[Math.floor(Math.random() * arr.length)];
}

export function pickPair(arr) {
  const a = Math.floor(Math.random() * arr.length);
  let b = Math.floor(Math.random() * (arr.length - 1));
  if (b >= a) b++;
  return [arr[a], arr[b]];
}

export function okWrite(r) {
  return check(r, { 'write 201 or 422': (x) => x.status === 201 || x.status === 422 });
}

export function sumBalances(ids) {
  return ids.reduce((s, id) => s + balance(id).json('data.balance_paise'), 0);
}

// Run after every load test: the ledger must still reconcile.
export function assertReconciled() {
  const r = http.get(`${BASE}/ledger/reconciliation`, { tags: { name: 'reconciliation' }, timeout: '120s' });
  check(r, { 'reconciliation OK': (x) => x.status === 200 && x.json('data.status') === 'OK' });
}
