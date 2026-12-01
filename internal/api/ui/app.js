'use strict';
// Ledge console: hash-routed vanilla JS over the /api/v1 contract. No build step, no dependencies.

const API = '/api/v1';
const CLEARING = '00000000-0000-0000-0000-000000000001';
const PAGE = 25;

// ---------- utils ----------
const $ = (sel, el = document) => el.querySelector(sel);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const inr = new Intl.NumberFormat('en-IN', { style: 'currency', currency: 'INR', minimumFractionDigits: 2 });
const money = (p) => inr.format(p / 100);
const dateTime = new Intl.DateTimeFormat('en-IN', { day: 'numeric', month: 'short', year: 'numeric', hour: 'numeric', minute: '2-digit' });
const dateOnly = new Intl.DateTimeFormat('en-IN', { day: 'numeric', month: 'short', year: 'numeric' });
const timeOnly = new Intl.DateTimeFormat('en-IN', { hour: 'numeric', minute: '2-digit', second: '2-digit' });
const fmtDate = (s) => dateTime.format(new Date(s));
const shortId = (id) => String(id).slice(0, 8);
const TYPE = { DEPOSIT: 'Deposit', WITHDRAWAL: 'Withdrawal', TRANSFER: 'Transfer' };

// Rupee text -> integer paise with no floating point. null when malformed.
function toPaise(s) {
  s = String(s ?? '').trim().replace(/,/g, '');
  if (!/^\d+(\.\d{1,2})?$/.test(s)) return null;
  const [r, p = ''] = s.split('.');
  return Number(r) * 100 + Number(p.padEnd(2, '0'));
}

// Large amount with de-emphasised decimals: ₹79,500 .00
function bigMoney(p) {
  const s = money(p), i = s.lastIndexOf('.');
  return `${esc(s.slice(0, i))}<span class="dec">${esc(s.slice(i))}</span>`;
}

const ICONS = {
  plus: '<path d="M8 3.5v9M3.5 8h9"/>',
  deposit: '<path d="M8 2.5v8M4.5 7 8 10.5 11.5 7M3 13.5h10"/>',
  withdraw: '<path d="M8 13.5v-8M4.5 9 8 5.5 11.5 9M3 2.5h10"/>',
  transfer: '<path d="M2.5 5.5h10M10 3l2.5 2.5L10 8M13.5 10.5h-10M6 8l-2.5 2.5L6 13"/>',
  check: '<path d="M3.5 8.5l3 3 6-7"/>',
  alert: '<path d="M8 5v3.5M8 11h.01"/><circle cx="8" cy="8" r="6"/>',
  x: '<path d="M4 4l8 8M12 4l-8 8"/>',
  copy: '<rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/><path d="M10.5 5.5v-2a1 1 0 0 0-1-1h-6a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h2"/>',
  refresh: '<path d="M13 8a5 5 0 1 1-1.46-3.54M13 2.5v3h-3"/>',
  chevron: '<path d="M6 3.5 10.5 8 6 12.5"/>',
};
const icon = (n) => `<svg class="i" viewBox="0 0 16 16" aria-hidden="true">${ICONS[n]}</svg>`;
const spinner = '<span class="spinner" aria-hidden="true"></span>';

// ---------- API client ----------
class ApiError extends Error {
  constructor(code, message, status) { super(message); this.code = code; this.status = status; }
}

async function request(method, path, body, idemKey) {
  const headers = { Accept: 'application/json' };
  if (body) headers['Content-Type'] = 'application/json';
  if (idemKey) headers['Idempotency-Key'] = idemKey;
  let res;
  try {
    res = await fetch(API + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  } catch {
    throw new ApiError('NETWORK', 'Could not reach the server. Check that Ledge is running.', 0);
  }
  const json = await res.json().catch(() => null);
  if (!res.ok || !json || !json.success) {
    throw new ApiError(json?.error?.code ?? `HTTP_${res.status}`, json?.error?.message ?? `Request failed (${res.status}).`, res.status);
  }
  return json.data;
}

const api = {
  accounts: () => request('GET', '/accounts?limit=200').then((d) => d.items),
  account: (id) => request('GET', `/accounts/${encodeURIComponent(id)}`),
  createAccount: (body) => request('POST', '/accounts', body),
  setStatus: (id, status) => request('PATCH', `/accounts/${encodeURIComponent(id)}/status`, { status }),
  accountLedger: (id, q) => request('GET', `/accounts/${encodeURIComponent(id)}/ledger?${q}`).then((d) => d.items),
  transactions: (q) => request('GET', `/transactions?${q}`).then((d) => d.items),
  transaction: (id) => request('GET', `/transactions/${encodeURIComponent(id)}`),
  move: (kind, body, key) => request('POST', `/transactions/${kind}`, body, key),
  reconcile: () => request('GET', '/ledger/reconciliation'),
};

// Account cache: names for transaction rows and balances for forms.
let accountsCache = null;
async function getAccounts(force = false) {
  if (!accountsCache || force) accountsCache = await api.accounts();
  return accountsCache;
}
const accountById = (id) => accountsCache?.find((a) => a.id === id);
const accountName = (id) => (id === CLEARING ? 'External' : accountById(id)?.name ?? shortId(id));

// ---------- shared components ----------
const statusOf = (a) => (a.status === 'ACTIVE'
  ? '<span class="status status-ok">Active</span>'
  : '<span class="status status-off">Inactive</span>');

function skeletonRows(cols, rows = 5) {
  const widths = [72, 120, 90, 140, 64, 100];
  return Array.from({ length: rows }, () => `<tr>${Array.from({ length: cols }, (_, i) =>
    `<td class="${i === cols - 1 ? 'r' : ''}"><span class="sk" style="width:${widths[i % widths.length]}px"></span></td>`).join('')}</tr>`).join('');
}

function emptyState(title, body, action = '') {
  return `<div class="state"><h3>${esc(title)}</h3><p>${esc(body)}</p>${action}</div>`;
}

function errorState(err, retry = 'retry') {
  return `<div class="state state-error" role="alert"><h3>Couldn't load this</h3><p>${esc(err.message)}</p>
    <button class="btn btn-secondary" data-action="${retry}">Try again</button></div>`;
}

// Direction relative to an account (perspective) or, globally, deposits in / withdrawals out.
function signedAmount(t, perspective) {
  let sign = '';
  if (perspective) sign = t.to_account_id === perspective ? '+' : '−';
  else if (t.type === 'DEPOSIT') sign = '+';
  else if (t.type === 'WITHDRAWAL') sign = '−';
  return `<span class="amount ${sign === '+' ? 'amount-pos' : ''}">${sign}${esc(money(t.amount_paise))}</span>`;
}

function counterparty(t, perspective) {
  if (perspective) {
    if (t.type === 'DEPOSIT') return 'External deposit';
    if (t.type === 'WITHDRAWAL') return 'External withdrawal';
    return t.from_account_id === perspective ? `To ${esc(accountName(t.to_account_id))}` : `From ${esc(accountName(t.from_account_id))}`;
  }
  if (t.type === 'DEPOSIT') return esc(accountName(t.to_account_id));
  if (t.type === 'WITHDRAWAL') return esc(accountName(t.from_account_id));
  return `${esc(accountName(t.from_account_id))} <span class="faint">→</span> ${esc(accountName(t.to_account_id))}`;
}

function txnRows(items, { perspective, compact } = {}) {
  return items.map((t) => `
    <tr class="row-link" data-action="open-txn" data-id="${t.id}">
      <td class="nowrap"><div class="cell-title">${esc(dateOnly.format(new Date(t.created_at)))}</div>
        <div class="cell-sub">${esc(timeOnly.format(new Date(t.created_at)))}</div></td>
      ${compact ? '' : `<td class="hide-sm"><button class="ref-btn" data-action="open-txn" data-id="${t.id}">${esc(t.reference)}</button></td>`}
      <td><div class="cell-title">${counterparty(t, perspective)}</div>
        <div class="cell-sub">${esc(TYPE[t.type])}${t.description ? ` · ${esc(t.description)}` : ''}</div></td>
      ${compact ? '' : '<td class="hide-md"><span class="status status-ok">Completed</span></td>'}
      <td class="r">${signedAmount(t, perspective)}</td>
    </tr>`).join('');
}

function txnTable(bodyHTML, { compact } = {}) {
  return `<div class="table-wrap"><table class="table">
    <thead><tr><th>Date</th>${compact ? '' : '<th class="hide-sm">Reference</th>'}<th>Details</th>
      ${compact ? '' : '<th class="hide-md">Status</th>'}<th class="r">Amount</th></tr></thead>
    <tbody>${bodyHTML}</tbody></table></div>`;
}

function pager(offset, count, hasMore, action) {
  if (!offset && !hasMore) return ''; // everything fits on one page
  return `<div class="panel-foot"><span>${count ? `Showing ${offset + 1}–${offset + count}` : 'No more results'}</span>
    <div class="pager">
      <button class="btn btn-secondary btn-sm" data-action="${action}" data-offset="${Math.max(0, offset - PAGE)}" ${offset === 0 ? 'disabled' : ''}>Previous</button>
      <button class="btn btn-secondary btn-sm" data-action="${action}" data-offset="${offset + PAGE}" ${hasMore ? '' : 'disabled'}>Next</button>
    </div></div>`;
}

function moveButtons(accountId = '', disabled = false) {
  const d = disabled ? 'disabled' : '';
  const a = accountId ? `data-account="${accountId}"` : '';
  return `<div class="actions">
    <button class="btn btn-secondary" data-action="move" data-kind="deposit" ${a} ${d}>${icon('deposit')}Deposit</button>
    <button class="btn btn-secondary" data-action="move" data-kind="withdraw" ${a} ${d}>${icon('withdraw')}Withdraw</button>
    <button class="btn btn-primary" data-action="move" data-kind="transfer" ${a} ${d}>${icon('transfer')}Transfer</button>
  </div>`;
}

function toast(msg) {
  const el = document.createElement('div');
  el.className = 'toast';
  el.textContent = msg;
  $('#toasts').append(el);
  setTimeout(() => el.remove(), 3200);
}

// ---------- overlays (modal / drawer) ----------
let lastFocus = null;
function openOverlay(html, { drawer = false, label = 'Dialog' } = {}) {
  lastFocus = document.activeElement;
  $('#overlay-root').innerHTML = `<div class="overlay ${drawer ? 'overlay-drawer' : ''}" data-overlay>
    <div class="${drawer ? 'drawer' : 'modal'}" role="dialog" aria-modal="true" aria-label="${esc(label)}">${html}</div></div>`;
  document.body.style.overflow = 'hidden';
  const first = $('#overlay-root [autofocus]') || $('#overlay-root input, #overlay-root select, #overlay-root button.btn');
  first?.focus();
  return $('#overlay-root [role="dialog"]');
}
function closeOverlay() {
  $('#overlay-root').innerHTML = '';
  document.body.style.overflow = '';
  lastFocus?.focus?.();
}
const isOverlayOpen = () => !!$('#overlay-root [role="dialog"]');
const overlayHead = (title) => `<header class="modal-head"><h2>${esc(title)}</h2>
  <button class="icon-btn" data-action="close" aria-label="Close">${icon('x')}</button></header>`;

// ---------- router ----------
let renderSeq = 0;
function parseRoute() {
  const raw = location.hash.replace(/^#/, '') || '/';
  const [path, qs = ''] = raw.split('?');
  return { parts: path.split('/').filter(Boolean), q: new URLSearchParams(qs) };
}

async function render() {
  const seq = ++renderSeq;
  const alive = () => seq === renderSeq;
  const { parts, q } = parseRoute();
  const main = $('#main');
  const section = parts[0] || 'overview';
  document.querySelectorAll('[data-nav]').forEach((a) => {
    if (a.dataset.nav === section) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  });
  $('#nav').classList.remove('open');
  $('.menu-btn').setAttribute('aria-expanded', 'false');

  if (section === 'overview') return viewOverview(main, alive);
  if (section === 'accounts' && parts[1]) return viewAccount(main, alive, parts[1], q);
  if (section === 'accounts') return viewAccounts(main, alive);
  if (section === 'transactions') return viewTransactions(main, alive, q);
  if (section === 'reconciliation') return viewReconciliation(main, alive);
  main.innerHTML = emptyState('Page not found', 'That page does not exist.', '<a class="btn btn-secondary" href="#/">Go to overview</a>');
}

// ---------- Overview ----------
async function viewOverview(main, alive) {
  document.title = 'Overview · Ledge';
  main.innerHTML = `
    <div class="page-head"><h1>Overview</h1></div>
    <section class="hero" aria-label="Total balance">
      <div>
        <div class="hero-label">Total balance</div>
        <div class="hero-amount" id="ov-total"><span class="sk" style="width:260px;height:36px"></span></div>
        <div class="hero-meta" id="ov-meta"><span class="sk" style="width:240px"></span></div>
      </div>
      ${moveButtons()}
    </section>
    <div class="grid-overview">
      <section class="panel">
        <header class="panel-head"><h2>Accounts</h2><a class="link" href="#/accounts">View all</a></header>
        <div id="ov-accounts"><table class="table"><tbody>${skeletonRows(2, 4)}</tbody></table></div>
      </section>
      <section class="panel">
        <header class="panel-head"><h2>Recent transactions</h2><a class="link" href="#/transactions">View all</a></header>
        <div id="ov-txns">${txnTable(skeletonRows(3, 6), { compact: true })}</div>
      </section>
    </div>`;

  const accountsP = getAccounts(true);
  const txnsP = api.transactions(new URLSearchParams({ limit: 8 }));
  const reconP = api.reconcile();

  try {
    const accounts = await accountsP;
    if (!alive()) return;
    const total = accounts.reduce((s, a) => s + a.balance_paise, 0);
    const active = accounts.filter((a) => a.status === 'ACTIVE').length;
    $('#ov-total').innerHTML = bigMoney(total);
    $('#ov-meta').innerHTML = `<span>${accounts.length} account${accounts.length === 1 ? '' : 's'}${active !== accounts.length ? ` · ${active} active` : ''}</span><span id="ov-recon"></span>`;
    $('#ov-accounts').innerHTML = accounts.length
      ? `<ul class="acct-list">${accounts.slice(0, 6).map((a) => `
          <li><a href="#/accounts/${a.id}">
            <div><div class="cell-title">${esc(a.name)}</div><div class="cell-sub"><span class="mono">•••• ${esc(a.id.slice(-4))}</span>${a.status === 'ACTIVE' ? '' : ' · Inactive'}</div></div>
            <span class="amount ${a.status === 'ACTIVE' ? '' : 'faint'}">${esc(money(a.balance_paise))}</span>
          </a></li>`).join('')}</ul>
         ${accounts.length > 6 ? `<div class="panel-foot"><span>${accounts.length - 6} more</span><a class="link" href="#/accounts">View all accounts</a></div>` : ''}`
      : emptyState('No accounts yet', 'Open an account to start moving money.', `<button class="btn btn-primary" data-action="new-account">${icon('plus')}New account</button>`);
  } catch (err) {
    if (!alive()) return;
    $('#ov-total').textContent = '—';
    $('#ov-meta').textContent = '';
    $('#ov-accounts').innerHTML = errorState(err);
  }

  try {
    const txns = await txnsP;
    if (!alive()) return;
    $('#ov-txns').innerHTML = txns.length
      ? txnTable(txnRows(txns, { compact: true }), { compact: true })
      : emptyState('No transactions yet', 'Deposits, withdrawals and transfers will appear here.');
  } catch (err) {
    if (alive()) $('#ov-txns').innerHTML = errorState(err);
  }

  try {
    const r = await reconP;
    if (!alive() || !$('#ov-recon')) return;
    $('#ov-recon').innerHTML = `<span class="sep">·</span> <a class="link" href="#/reconciliation" style="color:inherit;font-weight:400">${r.status === 'OK'
      ? `<span class="status status-ok">Ledger reconciled at ${esc(timeOnly.format(new Date(r.checked_at)))}</span>`
      : '<span class="status status-bad">Reconciliation found discrepancies</span>'}</a>`;
  } catch { /* the balance is still valid; reconciliation page shows the error */ }
}

// ---------- Accounts ----------
async function viewAccounts(main, alive) {
  document.title = 'Accounts · Ledge';
  main.innerHTML = `
    <div class="page-head"><div><h1>Accounts</h1></div>
      <div class="actions"><button class="btn btn-primary" data-action="new-account">${icon('plus')}New account</button></div></div>
    <section class="panel" id="acct-panel">
      <div class="table-wrap"><table class="table">
        <thead><tr><th>Account</th><th class="hide-sm">Account ID</th><th class="hide-xs">Currency</th><th>Status</th><th class="r">Available balance</th></tr></thead>
        <tbody>${skeletonRows(5, 4)}</tbody></table></div>
    </section>`;
  try {
    const accounts = await getAccounts(true);
    if (!alive()) return;
    if (!accounts.length) {
      $('#acct-panel').innerHTML = emptyState('No accounts yet', 'Accounts hold customer balances in INR. Open one to get started.',
        `<button class="btn btn-primary" data-action="new-account">${icon('plus')}New account</button>`);
      return;
    }
    const total = accounts.reduce((s, a) => s + a.balance_paise, 0);
    $('#acct-panel').innerHTML = `<div class="table-wrap"><table class="table">
      <thead><tr><th>Account</th><th class="hide-sm">Account ID</th><th class="hide-xs">Currency</th><th>Status</th><th class="r">Available balance</th></tr></thead>
      <tbody>${accounts.map((a) => `
        <tr class="row-link" data-action="open-account" data-id="${a.id}">
          <td><a class="cell-title" href="#/accounts/${a.id}">${esc(a.name)}</a><div class="cell-sub">Opened ${esc(dateOnly.format(new Date(a.created_at)))}</div></td>
          <td class="hide-sm"><span class="mono muted">${esc(a.id)}</span></td>
          <td class="hide-xs muted">${esc(a.currency)}</td>
          <td>${statusOf(a)}</td>
          <td class="r"><span class="amount">${esc(money(a.balance_paise))}</span></td>
        </tr>`).join('')}</tbody></table></div>
      <div class="panel-foot"><span>${accounts.length} account${accounts.length === 1 ? '' : 's'}</span><span>Total <strong class="amount" style="color:var(--ink)">${esc(money(total))}</strong></span></div>`;
  } catch (err) {
    if (alive()) $('#acct-panel').innerHTML = errorState(err);
  }
}

async function viewAccount(main, alive, id, q) {
  const tab = q.get('tab') === 'ledger' ? 'ledger' : 'transactions';
  const offset = Math.max(0, Number(q.get('offset')) || 0);
  main.innerHTML = `<div class="breadcrumb"><a href="#/accounts">Accounts</a>${icon('chevron')}<span id="crumb"><span class="sk" style="width:90px"></span></span></div>
    <div id="acct-detail"><div class="page-head"><span class="sk" style="width:220px;height:22px"></span></div></div>`;
  let a;
  try {
    [a] = await Promise.all([api.account(id), getAccounts()]);
  } catch (err) {
    if (!alive()) return;
    $('#crumb').textContent = 'Not found';
    $('#acct-detail').innerHTML = `<section class="panel">${err.code === 'ACCOUNT_NOT_FOUND'
      ? emptyState('Account not found', 'It may have been removed, or the link is wrong.', '<a class="btn btn-secondary" href="#/accounts">Back to accounts</a>')
      : errorState(err)}</section>`;
    return;
  }
  if (!alive()) return;
  document.title = `${a.name} · Ledge`;
  const inactive = a.status !== 'ACTIVE';
  $('#crumb').textContent = a.name;
  $('#acct-detail').innerHTML = `
    <div class="page-head">
      <div><h1>${esc(a.name)}</h1><div class="sub">${statusOf(a)}</div></div>
      ${moveButtons(a.id, inactive)}
    </div>
    ${inactive ? `<div class="banner banner-warn" role="status"><span>This account is inactive. Deposits, withdrawals and transfers are rejected until it is activated.</span>
      <button class="btn btn-secondary btn-sm" data-action="set-status" data-id="${a.id}" data-status="ACTIVE">Activate account</button></div>` : ''}
    <div class="grid-detail">
      <section class="panel">
        <div class="balance-block"><div class="hero-label">Available balance</div><div class="hero-amount">${bigMoney(a.balance_paise)}</div></div>
        <div class="tabs" role="tablist">
          <a class="tab" role="tab" href="#/accounts/${a.id}" aria-selected="${tab === 'transactions'}" style="display:flex;align-items:center">Transactions</a>
          <a class="tab" role="tab" href="#/accounts/${a.id}?tab=ledger" aria-selected="${tab === 'ledger'}" style="display:flex;align-items:center">Ledger entries</a>
        </div>
        <div id="acct-history">${txnTable(skeletonRows(5, 5))}</div>
      </section>
      <aside class="panel">
        <header class="panel-head"><h2>Account details</h2></header>
        <div class="panel-body">
          <dl class="dl">
            <dt>Account ID</dt><dd><span class="mono">${esc(a.id)}</span>
              <button class="icon-btn" data-action="copy" data-value="${a.id}" aria-label="Copy account ID" title="Copy">${icon('copy')}</button></dd>
            <dt>Currency</dt><dd>${esc(a.currency)} · Indian Rupee</dd>
            <dt>Status</dt><dd>${statusOf(a)}</dd>
            <dt>Ledger type</dt><dd>Customer liability · credit-normal</dd>
            <dt>Opened</dt><dd>${esc(fmtDate(a.created_at))}</dd>
            <dt>Last activity</dt><dd>${esc(fmtDate(a.updated_at))}</dd>
          </dl>
        </div>
        <div class="panel-foot">
          <span>${inactive ? 'Account is inactive' : 'Stop all money movement'}</span>
          <button class="btn btn-secondary btn-sm" data-action="set-status" data-id="${a.id}" data-status="${inactive ? 'ACTIVE' : 'INACTIVE'}">${inactive ? 'Activate' : 'Deactivate'}</button>
        </div>
      </aside>
    </div>`;

  const hist = $('#acct-history');
  const params = new URLSearchParams({ limit: PAGE + 1, offset });
  try {
    if (tab === 'ledger') {
      const entries = await api.accountLedger(a.id, params);
      if (!alive()) return;
      const page = entries.slice(0, PAGE);
      hist.innerHTML = page.length ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>Date</th><th class="hide-xs">Transaction</th><th class="r">Debit</th><th class="r">Credit</th></tr></thead>
          <tbody>${page.map((e) => `<tr class="row-link" data-action="open-txn" data-id="${e.transaction_id}">
            <td class="nowrap"><div class="cell-title">${esc(dateOnly.format(new Date(e.created_at)))}</div><div class="cell-sub">${esc(timeOnly.format(new Date(e.created_at)))}</div></td>
            <td class="hide-xs"><button class="ref-btn" data-action="open-txn" data-id="${e.transaction_id}">${esc(shortId(e.transaction_id))}</button></td>
            <td class="r">${e.entry_type === 'DEBIT' ? `<span class="amount">${esc(money(e.amount_paise))}</span>` : '<span class="faint">—</span>'}</td>
            <td class="r">${e.entry_type === 'CREDIT' ? `<span class="amount">${esc(money(e.amount_paise))}</span>` : '<span class="faint">—</span>'}</td>
          </tr>`).join('')}</tbody></table></div>
          ${pager(offset, page.length, entries.length > PAGE, 'acct-page')}`
        : emptyState('No ledger entries', 'Every transaction posts a debit and a credit. None have touched this account yet.');
    } else {
      params.set('account_id', a.id);
      const txns = await api.transactions(params);
      if (!alive()) return;
      const page = txns.slice(0, PAGE);
      hist.innerHTML = page.length
        ? txnTable(txnRows(page, { perspective: a.id })) + pager(offset, page.length, txns.length > PAGE, 'acct-page')
        : emptyState('No transactions yet', inactive ? 'Activate the account to move money.' : 'Deposit money or receive a transfer to get started.');
    }
  } catch (err) {
    if (alive()) hist.innerHTML = errorState(err);
  }
}

// ---------- Transactions ----------
function localDayToISO(d, endOfDay) {
  const [y, m, day] = d.split('-').map(Number);
  return (endOfDay ? new Date(y, m - 1, day, 23, 59, 59, 999) : new Date(y, m - 1, day)).toISOString();
}

async function viewTransactions(main, alive, q) {
  document.title = 'Transactions · Ledge';
  const f = { type: q.get('type') || '', account: q.get('account') || '', from: q.get('from') || '', to: q.get('to') || '' };
  const offset = Math.max(0, Number(q.get('offset')) || 0);
  const anyFilter = f.type || f.account || f.from || f.to;
  const rangeBad = f.from && f.to && f.from > f.to;

  main.innerHTML = `
    <div class="page-head"><h1>Transactions</h1>${moveButtons()}</div>
    <section class="panel">
      <form class="filters" id="filters" aria-label="Filter transactions">
        <div class="field"><label class="label" for="f-type">Type</label>
          <select class="select" id="f-type" name="type">
            <option value="">All types</option>
            ${Object.entries(TYPE).map(([k, v]) => `<option value="${k}" ${f.type === k ? 'selected' : ''}>${v}</option>`).join('')}
          </select></div>
        <div class="field"><label class="label" for="f-account">Account</label>
          <select class="select" id="f-account" name="account"><option value="">All accounts</option></select></div>
        <div class="field"><label class="label" for="f-from">From</label>
          <input class="input" type="date" id="f-from" name="from" value="${esc(f.from)}" ${rangeBad ? 'aria-invalid="true"' : ''}></div>
        <div class="field"><label class="label" for="f-to">To</label>
          <input class="input" type="date" id="f-to" name="to" value="${esc(f.to)}" ${rangeBad ? 'aria-invalid="true"' : ''}></div>
        ${anyFilter ? '<button type="button" class="btn btn-ghost btn-sm" data-action="clear-filters" style="height:32px">Clear filters</button>' : ''}
      </form>
      <div id="txn-body">${txnTable(skeletonRows(5, 8))}</div>
    </section>`;

  getAccounts().then((accounts) => {
    if (!alive()) return;
    $('#f-account').insertAdjacentHTML('beforeend', accounts.map((a) =>
      `<option value="${a.id}" ${f.account === a.id ? 'selected' : ''}>${esc(a.name)}</option>`).join(''));
  }).catch(() => {});

  const body = $('#txn-body');
  if (rangeBad) {
    body.innerHTML = emptyState('Invalid date range', 'The “From” date must be on or before the “To” date.');
    return;
  }
  const params = new URLSearchParams({ limit: PAGE + 1, offset });
  if (f.type) params.set('type', f.type);
  if (f.account) params.set('account_id', f.account);
  if (f.from) params.set('from', localDayToISO(f.from, false));
  if (f.to) params.set('to', localDayToISO(f.to, true));
  try {
    const [txns] = await Promise.all([api.transactions(params), getAccounts().catch(() => [])]);
    if (!alive()) return;
    const page = txns.slice(0, PAGE);
    body.innerHTML = page.length
      ? txnTable(txnRows(page)) + pager(offset, page.length, txns.length > PAGE, 'txn-page')
      : anyFilter
        ? emptyState('No matching transactions', 'Try a different type, account or date range.', '<button class="btn btn-secondary" data-action="clear-filters">Clear filters</button>')
        : emptyState('No transactions yet', 'Deposits, withdrawals and transfers will appear here.');
  } catch (err) {
    if (alive()) body.innerHTML = errorState(err);
  }
}

function setQuery(updates) {
  const { parts, q } = parseRoute();
  for (const [k, v] of Object.entries(updates)) if (v) q.set(k, v); else q.delete(k);
  const qs = q.toString();
  location.hash = `#/${parts.join('/')}${qs ? `?${qs}` : ''}`;
}

// ---------- Reconciliation ----------
async function viewReconciliation(main, alive) {
  document.title = 'Reconciliation · Ledge';
  main.innerHTML = `
    <div class="page-head">
      <div><h1>Reconciliation</h1>
        <div class="sub">Recomputes every balance from ledger entries in one read-only snapshot and compares it with stored balances. Nothing is modified.</div></div>
      <div class="actions"><button class="btn btn-secondary" data-action="run-recon" id="recon-run">${icon('refresh')}Run check</button></div>
    </div>
    <div id="recon-body" class="stack">
      <section class="panel"><div class="panel-body"><span class="sk" style="width:260px;height:18px"></span></div>
        <div class="stats">${'<div class="stat"><div class="stat-label"><span class="sk" style="width:80px"></span></div><div class="stat-value"><span class="sk" style="width:110px;height:14px"></span></div></div>'.repeat(4)}</div></section>
      <section class="panel"><div class="table-wrap"><table class="table"><tbody>${skeletonRows(5, 4)}</tbody></table></div></section>
    </div>`;
  await loadReconciliation(alive);
}

async function loadReconciliation(alive) {
  const btn = $('#recon-run');
  btn.disabled = true;
  btn.innerHTML = `${spinner}Checking…`;
  try {
    const r = await api.reconcile();
    if (!alive()) return;
    const ok = r.status === 'OK';
    const issues = [
      ['Unbalanced transactions', 'Every transaction’s debits equal its credits', r.unbalanced_transactions],
      ['Transactions without entries', 'Every transaction has ledger entries', r.transactions_without_entries],
      ['Amount mismatches', 'Entries sum to the transaction amount', r.amount_mismatches],
      ['Duplicate entries', 'No entry is posted twice to the same account', r.duplicate_entries],
    ];
    const badAccounts = r.accounts.filter((a) => a.status !== 'MATCH');
    const issueCount = badAccounts.length + issues.reduce((s, [, , ids]) => s + ids.length, 0) + (r.total_debits_paise !== r.total_credits_paise ? 1 : 0);
    const rows = [...r.accounts].sort((x, y) => (x.status === 'MATCH') - (y.status === 'MATCH'));
    $('#recon-body').innerHTML = `
      <section class="panel">
        <div class="panel-body">
          <div class="recon-status ${ok ? '' : 'bad'}">
            <span class="confirm-icon">${icon(ok ? 'check' : 'alert')}</span>
            <div><h2 style="font-size:var(--fs-md)">${ok ? 'All balances reconcile with the ledger' : `${issueCount} discrepanc${issueCount === 1 ? 'y' : 'ies'} found`}</h2>
              <div class="small muted">Checked ${esc(dateOnly.format(new Date(r.checked_at)))} at ${esc(timeOnly.format(new Date(r.checked_at)))}</div></div>
          </div>
        </div>
        <div class="stats">
          <div class="stat"><div class="stat-label">Total debits</div><div class="stat-value">${esc(money(r.total_debits_paise))}</div></div>
          <div class="stat"><div class="stat-label">Total credits</div><div class="stat-value ${r.total_debits_paise === r.total_credits_paise ? '' : 'bad'}">${esc(money(r.total_credits_paise))}</div></div>
          <div class="stat"><div class="stat-label">Accounts checked</div><div class="stat-value">${r.accounts.length}</div></div>
          <div class="stat"><div class="stat-label">Discrepancies</div><div class="stat-value ${issueCount ? 'bad' : ''}">${issueCount}</div></div>
        </div>
      </section>

      <section class="panel">
        <header class="panel-head"><h2>Account balances</h2>
          <span class="small muted">${badAccounts.length ? `${badAccounts.length} mismatched` : 'All match'}</span></header>
        <div class="table-wrap"><table class="table">
          <thead><tr><th>Account</th><th class="r hide-xs">Stored balance</th><th class="r hide-xs">Ledger balance</th><th class="r">Difference</th><th class="hide-sm">Result</th></tr></thead>
          <tbody>${rows.map((a) => `
            <tr class="${a.status === 'MATCH' ? '' : 'row-bad'} ${a.kind === 'CUSTOMER' ? 'row-link' : ''}" ${a.kind === 'CUSTOMER' ? `data-action="open-account" data-id="${a.account_id}"` : ''}>
              <td><div class="cell-title">${esc(a.name)}</div>
                <div class="cell-sub">${a.kind === 'SYSTEM' ? 'System clearing account · expected = sum of customer balances' : `<span class="mono">${esc(shortId(a.account_id))}</span>`}</div>
                <div class="cell-sub show-xs num">Stored ${esc(money(a.stored_balance))} · Ledger ${esc(money(a.calculated_balance))}</div></td>
              <td class="r hide-xs"><span class="amount">${esc(money(a.stored_balance))}</span></td>
              <td class="r hide-xs"><span class="amount">${esc(money(a.calculated_balance))}</span></td>
              <td class="r"><span class="amount" style="${a.difference ? 'color:var(--neg)' : 'color:var(--faint)'}">${a.difference ? `${a.difference > 0 ? '+' : '−'}${esc(money(Math.abs(a.difference)))}` : money(0)}</span></td>
              <td class="hide-sm">${a.status === 'MATCH' ? '<span class="status status-ok">Match</span>' : '<span class="status status-bad">Mismatch</span>'}</td>
            </tr>`).join('')}</tbody></table></div>
      </section>

      <section class="panel">
        <header class="panel-head"><h2>Ledger integrity checks</h2></header>
        <ul class="check-list">${issues.map(([name, desc, ids]) => `
          <li><div><div class="cell-title">${esc(name)}</div><div class="cell-sub">${esc(desc)}</div>
            ${ids.length ? `<div class="check-ids">${ids.slice(0, 20).map((id) => `<button class="ref-btn" data-action="open-txn" data-id="${id}">${esc(shortId(id))}</button>`).join('')}${ids.length > 20 ? `<span class="xs muted">+${ids.length - 20} more</span>` : ''}</div>` : ''}</div>
            ${ids.length ? `<span class="status status-bad">${ids.length} found</span>` : '<span class="status status-ok">Passed</span>'}</li>`).join('')}
        </ul>
      </section>`;
  } catch (err) {
    if (alive()) $('#recon-body').innerHTML = `<section class="panel">${errorState(err, 'run-recon')}</section>`;
  } finally {
    if (alive() && $('#recon-run')) {
      $('#recon-run').disabled = false;
      $('#recon-run').innerHTML = `${icon('refresh')}Run again`;
    }
  }
}

// ---------- Transaction drawer ----------
async function openTxn(id) {
  const el = openOverlay(`${overlayHead('Transaction')}<div class="modal-body" id="txn-detail">
    <span class="sk" style="width:160px;height:28px"></span><div style="height:24px"></div>
    ${'<div style="margin:10px 0"><span class="sk" style="width:100%"></span></div>'.repeat(5)}</div>`, { drawer: true, label: 'Transaction details' });
  try {
    const [t] = await Promise.all([api.transaction(id), getAccounts().catch(() => [])]);
    if (!el.isConnected) return;
    const debit = t.entries.filter((e) => e.entry_type === 'DEBIT').reduce((s, e) => s + e.amount_paise, 0);
    const credit = t.entries.filter((e) => e.entry_type === 'CREDIT').reduce((s, e) => s + e.amount_paise, 0);
    const acctLink = (aid) => (aid === CLEARING ? 'External clearing' : `<a class="link" href="#/accounts/${aid}" data-action="close-nav">${esc(accountName(aid))}</a>`);
    $('#txn-detail').innerHTML = `
      <div class="hero-label">${esc(TYPE[t.type])}</div>
      <div class="hero-amount" style="font-size:var(--fs-xl)">${signedAmount(t)}</div>
      <div class="small muted" style="margin-bottom:var(--sp-6)"><span class="status status-ok">Completed</span> · ${esc(fmtDate(t.created_at))}</div>
      <dl class="dl">
        <dt>Reference</dt><dd><span class="mono">${esc(t.reference)}</span>
          <button class="icon-btn" data-action="copy" data-value="${esc(t.reference)}" aria-label="Copy reference">${icon('copy')}</button></dd>
        <dt>Transaction ID</dt><dd><span class="mono xs">${esc(t.id)}</span></dd>
        ${t.from_account_id ? `<dt>From</dt><dd>${acctLink(t.from_account_id)}</dd>` : '<dt>From</dt><dd>External</dd>'}
        ${t.to_account_id ? `<dt>To</dt><dd>${acctLink(t.to_account_id)}</dd>` : '<dt>To</dt><dd>External</dd>'}
        <dt>Description</dt><dd>${t.description ? esc(t.description) : '<span class="faint">None</span>'}</dd>
      </dl>
      <h3 style="margin:var(--sp-8) 0 var(--sp-3)">Ledger entries</h3>
      <div class="panel"><div class="table-wrap"><table class="table">
        <thead><tr><th>Account</th><th class="r">Debit</th><th class="r">Credit</th></tr></thead>
        <tbody>${t.entries.map((e) => `<tr><td><div class="cell-title">${e.account_id === CLEARING ? 'External clearing' : esc(accountName(e.account_id))}</div>
            <div class="cell-sub mono">${esc(shortId(e.id))}</div></td>
          <td class="r">${e.entry_type === 'DEBIT' ? `<span class="amount">${esc(money(e.amount_paise))}</span>` : '<span class="faint">—</span>'}</td>
          <td class="r">${e.entry_type === 'CREDIT' ? `<span class="amount">${esc(money(e.amount_paise))}</span>` : '<span class="faint">—</span>'}</td></tr>`).join('')}</tbody>
        <tfoot><tr><td>Total</td><td class="r amount">${esc(money(debit))}</td><td class="r amount">${esc(money(credit))}</td></tr></tfoot>
      </table></div></div>
      <p class="small" style="margin-top:var(--sp-3)">${debit === credit
        ? '<span class="status status-ok">Balanced — debits equal credits</span>'
        : '<span class="status status-bad">Unbalanced — debits do not equal credits</span>'}</p>`;
  } catch (err) {
    if (el.isConnected) $('#txn-detail').innerHTML = err.code === 'TRANSACTION_NOT_FOUND'
      ? emptyState('Transaction not found', 'It may not exist in this workspace.')
      : errorState(err, 'close');
  }
}

// ---------- Money movement forms ----------
const MOVE = {
  deposit: { title: 'Deposit money', verb: 'Deposit', done: 'Deposit complete', apiType: 'DEPOSIT' },
  withdraw: { title: 'Withdraw money', verb: 'Withdraw', done: 'Withdrawal complete', apiType: 'WITHDRAWAL' },
  transfer: { title: 'Transfer money', verb: 'Transfer', done: 'Transfer complete', apiType: 'TRANSFER' },
};

const FRIENDLY = {
  INSUFFICIENT_FUNDS: ['amount', 'Amount exceeds the available balance.'],
  ACCOUNT_INACTIVE: ['form', 'One of the accounts is inactive. Activate it before moving money.'],
  SAME_ACCOUNT: ['to', 'Choose two different accounts.'],
  ACCOUNT_NOT_FOUND: ['form', 'That account no longer exists. Refresh and try again.'],
  IDEMPOTENCY_KEY_REUSED: ['form', 'This request was already processed with different details. Check recent transactions before retrying.'],
  NETWORK: ['form', 'Could not reach the server, so the result is unknown. Retrying is safe: the same request will not be applied twice.'],
};

async function openMove(kind, presetAccount = '') {
  const cfg = MOVE[kind];
  let accounts;
  try {
    accounts = await getAccounts(true);
  } catch (err) {
    openOverlay(`${overlayHead(cfg.title)}<div class="modal-body">${errorState(err, 'close')}</div>`, { label: cfg.title });
    return;
  }
  const active = accounts.filter((a) => a.status === 'ACTIVE');
  const need = kind === 'transfer' ? 2 : 1;
  if (active.length < need) {
    openOverlay(`${overlayHead(cfg.title)}<div class="modal-body">${emptyState(
      kind === 'transfer' ? 'Two active accounts needed' : 'No active accounts',
      kind === 'transfer' ? 'Transfers move money between two of your active accounts.' : 'Open or activate an account first.',
      `<button class="btn btn-primary" data-action="new-account">${icon('plus')}New account</button>`)}</div>`, { label: cfg.title });
    return;
  }
  const preset = active.some((a) => a.id === presetAccount) ? presetAccount : active[0].id;
  const toDefault = active.find((a) => a.id !== preset)?.id;
  const options = (sel) => accounts.map((a) => `<option value="${a.id}" ${a.id === sel ? 'selected' : ''} ${a.status === 'ACTIVE' ? '' : 'disabled'}>
    ${esc(a.name)} •••• ${esc(a.id.slice(-4))}${a.status === 'ACTIVE' ? '' : ' (inactive)'}</option>`).join('');
  const accountField = (id, label, sel) => `<div class="field"><label class="label" for="${id}">${label}</label>
    <select class="select" id="${id}" name="${id}">${options(sel)}</select>
    <p class="hint" id="${id}-hint"></p><p class="field-error" id="${id}-error"></p></div>`;

  const fields = kind === 'transfer'
    ? accountField('from', 'From', preset) + accountField('to', 'To', toDefault)
    : accountField('account', kind === 'deposit' ? 'To account' : 'From account', preset);

  const modal = openOverlay(`${overlayHead(cfg.title)}
    <form id="move-form" novalidate>
      <div class="modal-body">
        ${fields}
        <div class="field"><label class="label" for="amount">Amount</label>
          <div class="affix"><span>₹</span><input class="input" id="amount" name="amount" inputmode="decimal" autocomplete="off" placeholder="0.00" autofocus></div>
          <p class="hint" id="amount-hint"></p><p class="field-error" id="amount-error"></p></div>
        <div class="field"><label class="label" for="desc">Description <span class="opt">(optional)</span></label>
          <input class="input" id="desc" name="desc" maxlength="500" autocomplete="off" placeholder="${kind === 'transfer' ? 'e.g. Rent for December' : 'e.g. Salary'}"></div>
        <div class="form-error" id="form-error" role="alert"></div>
      </div>
      <footer class="modal-foot">
        <button type="button" class="btn btn-ghost" data-action="close">Cancel</button>
        <button type="submit" class="btn btn-primary" id="move-submit">${cfg.verb}</button>
      </footer>
    </form>`, { label: cfg.title });

  // One key per intended operation: double clicks and retries after a timeout replay instead of moving money twice.
  let key = crypto.randomUUID();
  let busy = false;
  const form = $('#move-form', modal);
  const val = (n) => form.elements[n]?.value;
  const debitId = () => (kind === 'deposit' ? null : val(kind === 'transfer' ? 'from' : 'account'));
  const setErr = (field, msg) => {
    const el = $(`#${field}-error`, modal);
    if (el) el.textContent = msg || '';
    const input = form.elements[field];
    if (input) input.setAttribute('aria-invalid', msg ? 'true' : 'false');
  };

  function update() {
    const amount = toPaise(val('amount'));
    const debit = debitId() && accountById(debitId());
    const hint = (id, a, after) => {
      const el = $(`#${id}-hint`, modal);
      if (!el || !a) return;
      el.innerHTML = `<span>Available ${esc(money(a.balance_paise))}</span>${after != null ? `<span class="${after < 0 ? 'warn' : ''}">After: ${after < 0 ? '−' : ''}${esc(money(Math.abs(after)))}</span>` : ''}`;
    };
    if (kind === 'deposit') hint('account', accountById(val('account')), amount ? accountById(val('account')).balance_paise + amount : null);
    if (kind === 'withdraw') hint('account', debit, amount ? debit.balance_paise - amount : null);
    if (kind === 'transfer') {
      hint('from', debit, amount ? debit.balance_paise - amount : null);
      const to = accountById(val('to'));
      hint('to', to, amount && to ? to.balance_paise + amount : null);
    }
    $('#move-submit', modal).textContent = amount ? `${cfg.verb} ${money(amount)}` : cfg.verb;
  }

  function validate() {
    let ok = true;
    ['amount', 'to', 'from', 'account'].forEach((f) => setErr(f, ''));
    $('#form-error', modal).textContent = '';
    const raw = val('amount').trim();
    const amount = toPaise(raw);
    if (!raw) { setErr('amount', 'Enter an amount.'); ok = false; }
    else if (amount === null) { setErr('amount', 'Use rupees with up to two decimals, e.g. 2500 or 2500.50.'); ok = false; }
    else if (amount <= 0) { setErr('amount', 'Amount must be greater than zero.'); ok = false; }
    else if (amount > 10_000_000_000_000) { setErr('amount', 'Amount is above the single-transaction limit.'); ok = false; }
    else if (debitId() && accountById(debitId()) && amount > accountById(debitId()).balance_paise) {
      setErr('amount', `Amount exceeds the available balance of ${money(accountById(debitId()).balance_paise)}.`); ok = false;
    }
    if (kind === 'transfer' && val('from') === val('to')) { setErr('to', 'Choose a different account to receive the money.'); ok = false; }
    return ok ? amount : null;
  }

  form.addEventListener('input', (e) => {
    update();
    if (e.target.getAttribute('aria-invalid') === 'true') setErr(e.target.name, '');
  });
  form.addEventListener('change', update);
  update();

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (busy) return;
    const amount = validate();
    if (amount === null) { form.querySelector('[aria-invalid="true"]')?.focus(); return; }
    const body = { amount_paise: amount, description: val('desc').trim() };
    if (kind === 'transfer') Object.assign(body, { from_account_id: val('from'), to_account_id: val('to') });
    else body.account_id = val('account');

    busy = true;
    const btn = $('#move-submit', modal);
    btn.disabled = true;
    btn.innerHTML = `${spinner}Processing…`;
    try {
      const t = await api.move(kind, body, key);
      key = null;
      await getAccounts(true).catch(() => {});
      if (!modal.isConnected) { toast(`${cfg.done}: ${money(t.amount_paise)}`); render(); return; }
      showMoveSuccess(modal, kind, t);
      render();
    } catch (err) {
      busy = false;
      btn.disabled = false;
      update();
      if (err.code === 'IDEMPOTENCY_KEY_REUSED') key = crypto.randomUUID();
      const [where, msg] = FRIENDLY[err.code] ?? ['form', err.message];
      if (where === 'form' || !form.elements[where]) $('#form-error', modal).textContent = msg;
      else { setErr(where, msg); form.elements[where].focus(); }
      if (err.code === 'INSUFFICIENT_FUNDS' || err.code === 'ACCOUNT_INACTIVE') getAccounts(true).then(update).catch(() => {});
    }
  });
}

function showMoveSuccess(modal, kind, t) {
  const cfg = MOVE[kind];
  const bal = (id) => { const a = accountById(id); return a ? ` <span class="muted">· balance ${esc(money(a.balance_paise))}</span>` : ''; };
  modal.innerHTML = `${overlayHead(cfg.title)}
    <div class="modal-body confirm" role="status">
      <div class="confirm-icon">${icon('check')}</div>
      <div class="confirm-title">${esc(cfg.done)}</div>
      <div class="confirm-amount">${esc(money(t.amount_paise))}</div>
      <dl class="dl">
        <dt>Reference</dt><dd class="mono">${esc(t.reference)}</dd>
        ${t.from_account_id ? `<dt>From</dt><dd><span>${esc(accountName(t.from_account_id))}${bal(t.from_account_id)}</span></dd>` : ''}
        ${t.to_account_id ? `<dt>To</dt><dd><span>${esc(accountName(t.to_account_id))}${bal(t.to_account_id)}</span></dd>` : ''}
        <dt>Date</dt><dd>${esc(fmtDate(t.created_at))}</dd>
        ${t.description ? `<dt>Description</dt><dd>${esc(t.description)}</dd>` : ''}
      </dl>
    </div>
    <footer class="modal-foot">
      <button class="btn btn-ghost" data-action="open-txn" data-id="${t.id}">View details</button>
      <button class="btn btn-secondary" data-action="move" data-kind="${kind}" data-account="${t.from_account_id || t.to_account_id}">New ${esc(cfg.verb.toLowerCase())}</button>
      <button class="btn btn-primary" data-action="close" autofocus>Done</button>
    </footer>`;
  $('[autofocus]', modal)?.focus();
}

// ---------- Account forms ----------
function openNewAccount() {
  const modal = openOverlay(`${overlayHead('New account')}
    <form id="acct-form" novalidate>
      <div class="modal-body">
        <div class="field"><label class="label" for="name">Account name</label>
          <input class="input" id="name" name="name" maxlength="100" autocomplete="off" placeholder="e.g. Operating account" autofocus>
          <p class="field-error" id="name-error"></p></div>
        <div class="field"><label class="label" for="initial">Opening deposit <span class="opt">(optional)</span></label>
          <div class="affix"><span>₹</span><input class="input" id="initial" name="initial" inputmode="decimal" autocomplete="off" placeholder="0.00"></div>
          <p class="hint"><span>Booked as a deposit from external clearing, so it appears in the ledger.</span></p>
          <p class="field-error" id="initial-error"></p></div>
        <div class="field"><label class="label">Currency</label><input class="input" value="INR · Indian Rupee" disabled></div>
        <div class="form-error" id="form-error" role="alert"></div>
      </div>
      <footer class="modal-foot">
        <button type="button" class="btn btn-ghost" data-action="close">Cancel</button>
        <button type="submit" class="btn btn-primary" id="acct-submit">Open account</button>
      </footer>
    </form>`, { label: 'New account' });
  const form = $('#acct-form', modal);
  let busy = false;
  const setErr = (f, m) => { $(`#${f}-error`, modal).textContent = m || ''; form.elements[f].setAttribute('aria-invalid', m ? 'true' : 'false'); };
  form.addEventListener('input', (e) => { if (e.target.name) setErr(e.target.name, ''); });
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (busy) return;
    const name = form.elements.name.value.trim();
    const rawInit = form.elements.initial.value.trim();
    const init = rawInit ? toPaise(rawInit) : 0;
    let ok = true;
    if (!name) { setErr('name', 'Enter a name for the account.'); ok = false; }
    if (init === null) { setErr('initial', 'Use rupees with up to two decimals, e.g. 2500 or 2500.50.'); ok = false; }
    if (!ok) { form.querySelector('[aria-invalid="true"]').focus(); return; }
    busy = true;
    const btn = $('#acct-submit', modal);
    btn.disabled = true;
    btn.innerHTML = `${spinner}Opening…`;
    try {
      const a = await api.createAccount({ name, initial_balance_paise: init });
      accountsCache = null;
      closeOverlay();
      toast(`${a.name} opened`);
      location.hash = `#/accounts/${a.id}`;
    } catch (err) {
      busy = false;
      btn.disabled = false;
      btn.textContent = 'Open account';
      $('#form-error', modal).textContent = err.message;
    }
  });
}

function confirmDeactivate(id) {
  const a = accountById(id);
  const modal = openOverlay(`${overlayHead('Deactivate account')}
    <div class="modal-body"><p>Deactivate <strong>${esc(a?.name ?? 'this account')}</strong>?</p>
      <p class="small muted" style="margin-top:var(--sp-2)">Deposits, withdrawals and transfers involving this account will be rejected until it is activated again. The balance of ${esc(money(a?.balance_paise ?? 0))} and its history are kept.</p>
      <div class="form-error" id="form-error" role="alert"></div></div>
    <footer class="modal-foot"><button class="btn btn-ghost" data-action="close" autofocus>Cancel</button>
      <button class="btn btn-danger" id="deact">Deactivate</button></footer>`, { label: 'Deactivate account' });
  const btn = $('#deact', modal);
  btn.addEventListener('click', async () => {
    btn.disabled = true;
    btn.innerHTML = `${spinner}Deactivating…`;
    try {
      await api.setStatus(id, 'INACTIVE');
      accountsCache = null;
      closeOverlay();
      toast('Account deactivated');
      render();
    } catch (err) {
      $('#form-error', modal).textContent = err.message;
      btn.disabled = false;
      btn.textContent = 'Deactivate';
    }
  });
}

async function setStatus(id, status, btn) {
  if (status === 'INACTIVE') { await getAccounts().catch(() => {}); return confirmDeactivate(id); }
  btn.disabled = true;
  try {
    await api.setStatus(id, status);
    accountsCache = null;
    toast('Account activated');
    render();
  } catch (err) {
    btn.disabled = false;
    toast(err.message);
  }
}

// ---------- global events ----------
document.addEventListener('click', async (e) => {
  if ($('#nav').classList.contains('open') && !e.target.closest('#nav, .menu-btn')) {
    $('#nav').classList.remove('open');
    $('.menu-btn').setAttribute('aria-expanded', 'false');
  }
  const el = e.target.closest('[data-action]');
  if (!el) {
    if (e.target.matches('[data-overlay]')) closeOverlay();
    return;
  }
  const { action } = el.dataset;
  // A button inside a clickable row handles the click itself.
  if (el.tagName === 'TR' && e.target.closest('a, button')) return;
  switch (action) {
    case 'move': if (isOverlayOpen()) closeOverlay(); openMove(el.dataset.kind, el.dataset.account); break;
    case 'new-account': if (isOverlayOpen()) closeOverlay(); openNewAccount(); break;
    case 'open-txn': if (isOverlayOpen()) closeOverlay(); openTxn(el.dataset.id); break;
    case 'open-account': location.hash = `#/accounts/${el.dataset.id}`; break;
    case 'set-status': setStatus(el.dataset.id, el.dataset.status, el); break;
    case 'close': closeOverlay(); break;
    case 'close-nav': closeOverlay(); break;
    case 'retry': render(); break;
    case 'run-recon': { const seq = renderSeq; loadReconciliation(() => seq === renderSeq); break; }
    case 'clear-filters': location.hash = '#/transactions'; break;
    case 'txn-page': case 'acct-page': setQuery({ offset: el.dataset.offset === '0' ? '' : el.dataset.offset }); break;
    case 'copy':
      try { await navigator.clipboard.writeText(el.dataset.value); toast('Copied to clipboard'); } catch { toast('Copy failed'); }
      break;
    case 'menu': {
      const open = $('#nav').classList.toggle('open');
      el.setAttribute('aria-expanded', String(open));
      break;
    }
  }
});

document.addEventListener('change', (e) => {
  if (!e.target.closest('#filters')) return;
  const form = $('#filters');
  setQuery({ type: form.elements.type.value, account: form.elements.account.value,
             from: form.elements.from.value, to: form.elements.to.value, offset: '' });
});

document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && isOverlayOpen()) closeOverlay();
  if (e.key === 'Tab' && isOverlayOpen()) { // keep focus inside the dialog
    const nodes = [...$('#overlay-root [role="dialog"]').querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select, textarea')];
    if (!nodes.length) return;
    const [first, last] = [nodes[0], nodes[nodes.length - 1]];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }
});

window.addEventListener('hashchange', () => { if (isOverlayOpen()) closeOverlay(); render(); });
render();
