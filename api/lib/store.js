'use strict';

/**
 * B1sTeam — LocketGold (Free)
 * Storage adapter for license keys.
 *
 * Backend priority chain:
 *   1. Cloudflare D1 REST  (D1_API_TOKEN + D1_DATABASE_ID [+ D1_ACCOUNT_ID])
 *   2. Supabase REST       (SUPABASE_URL + SUPABASE_SERVICE_ROLE_KEY)
 *   3. In-memory Map       (development / tests fallback)
 *
 * The adapter never throws because of a missing backend: it degrades to the
 * in-memory store so every endpoint keeps working.
 */

const crypto = require('crypto');

const LICENSE_TABLE = 'license_keys';

/** In-memory fallback store (module scope => survives hot reloads in dev). */
const memory = {
  licenses: new Map(),
};

/** Cached backend name, refreshed when the environment changes. */
let cachedBackend = null;
let cachedSignature = '';

/**
 * @returns {{ d1: boolean, supabase: boolean, memory: boolean }}
 */
function backendFlags() {
  const d1 = Boolean(process.env.D1_API_TOKEN && process.env.D1_DATABASE_ID);
  const supabase = Boolean(process.env.SUPABASE_URL && process.env.SUPABASE_SERVICE_ROLE_KEY);
  return { d1, supabase, memory: !d1 && !supabase };
}

/**
 * Name of the active backend: "d1" | "supabase" | "memory".
 * @returns {string}
 */
function getStoreBackend() {
  const flags = backendFlags();
  const signature = `${flags.d1}:${flags.supabase}`;
  if (cachedBackend && cachedSignature === signature) return cachedBackend;
  cachedSignature = signature;
  cachedBackend = flags.d1 ? 'd1' : flags.supabase ? 'supabase' : 'memory';
  return cachedBackend;
}

/**
 * @returns {string} D1 account id or an empty string
 */
function d1AccountId() {
  return String(process.env.D1_ACCOUNT_ID || process.env.CLOUDFLARE_ACCOUNT_ID || '').trim();
}

/**
 * Run a statement against the Cloudflare D1 REST API.
 *
 * @param {string} sql
 * @param {unknown[]} [params]
 * @returns {Promise<Array<object>>}
 */
async function d1Query(sql, params = []) {
  const accountId = d1AccountId();
  const databaseId = String(process.env.D1_DATABASE_ID || '').trim();
  const token = String(process.env.D1_API_TOKEN || '').trim();
  if (!accountId || !databaseId || !token) throw new Error('D1 REST chưa được cấu hình');

  const url = `https://api.cloudflare.com/client/v4/accounts/${encodeURIComponent(accountId)}/d1/database/${encodeURIComponent(databaseId)}/query`;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 8000);
  try {
    const res = await fetch(url, {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${token}`,
        'Content-Type': 'application/json',
      },
      body: JSON.stringify({ sql, params }),
      signal: ctrl.signal,
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`D1 REST lỗi ${res.status}: ${text.slice(0, 200)}`);
    const json = JSON.parse(text);
    if (!json.success) throw new Error('D1 REST trả về success=false');
    const chunk = Array.isArray(json.result) ? json.result[0] : null;
    return chunk && Array.isArray(chunk.results) ? chunk.results : [];
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Supabase REST helpers.
 *
 * @param {string} table
 * @param {object} [options]
 * @param {string} [options.method]
 * @param {object|string} [options.body]
 * @param {string} [options.query]
 * @param {string} [options.prefer]
 * @returns {Promise<Array<object>>}
 */
async function supabaseRequest(table, options = {}) {
  const { method = 'GET', body = null, query = '', prefer = '' } = options;
  const base = String(process.env.SUPABASE_URL || '').replace(/\/+$/, '');
  const key = String(process.env.SUPABASE_SERVICE_ROLE_KEY || '');
  const url = `${base}/rest/v1/${table}${query ? `?${query}` : ''}`;

  const headers = {
    apikey: key,
    Authorization: `Bearer ${key}`,
    Accept: 'application/json',
  };
  if (body !== null) headers['Content-Type'] = 'application/json';
  if (prefer) headers.Prefer = prefer;

  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 8000);
  try {
    const res = await fetch(url, {
      method,
      headers,
      body: body === null ? undefined : typeof body === 'string' ? body : JSON.stringify(body),
      signal: ctrl.signal,
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`Supabase REST lỗi ${res.status}: ${text.slice(0, 200)}`);
    if (!text) return [];
    try {
      const parsed = JSON.parse(text);
      return Array.isArray(parsed) ? parsed : [parsed];
    } catch (_err) {
      return [];
    }
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Register a license key.
 *
 * @param {object} record { key_hash, key_prefix, plan, device_id, expires_at }
 * @returns {Promise<object>}
 */
async function saveLicenseKey(record = {}) {
  const row = {
    id: record.id || crypto.randomUUID(),
    key_hash: String(record.key_hash || '').trim(),
    key_prefix: String(record.key_prefix || '').trim(),
    plan: String(record.plan || 'free'),
    device_id: record.device_id == null ? '' : String(record.device_id),
    issued_at: record.issued_at || new Date().toISOString(),
    expires_at: record.expires_at || null,
    revoked_at: record.revoked_at || null,
    usage_count: Number(record.usage_count) || 0,
    created_at: record.created_at || new Date().toISOString(),
  };
  if (!row.key_hash) throw new Error('key_hash là bắt buộc');

  const backend = getStoreBackend();
  if (backend === 'd1') {
    await d1Query(
      `insert into ${LICENSE_TABLE}
         (id, key_hash, key_prefix, plan, device_id, issued_at, expires_at, revoked_at, usage_count, created_at)
       values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
       on conflict(key_hash) do update set
         plan       = excluded.plan,
         device_id  = excluded.device_id,
         expires_at = excluded.expires_at,
         revoked_at = excluded.revoked_at`,
      [
        row.id,
        row.key_hash,
        row.key_prefix,
        row.plan,
        row.device_id,
        row.issued_at,
        row.expires_at,
        row.revoked_at,
        row.usage_count,
        row.created_at,
      ],
    );
    return row;
  }
  if (backend === 'supabase') {
    const [result] = await supabaseRequest(LICENSE_TABLE, {
      method: 'POST',
      body: row,
      query: 'on_conflict=key_hash',
      prefer: 'resolution=merge-duplicates,return=representation',
    });
    return result || row;
  }
  memory.licenses.set(row.key_hash, row);
  return row;
}

/**
 * Find a license by its sha256 hash.
 *
 * @param {string} keyHash
 * @returns {Promise<object|null>}
 */
async function findLicenseKey(keyHash) {
  const hash = String(keyHash || '').trim();
  if (!hash) return null;
  const backend = getStoreBackend();
  if (backend === 'd1') {
    const rows = await d1Query(`select * from ${LICENSE_TABLE} where key_hash = ? limit 1`, [hash]);
    return rows[0] || null;
  }
  if (backend === 'supabase') {
    const rows = await supabaseRequest(LICENSE_TABLE, {
      query: `select=*&key_hash=eq.${encodeURIComponent(hash)}&limit=1`,
    });
    return rows[0] || null;
  }
  return memory.licenses.get(hash) || null;
}

/**
 * List every registered license.
 *
 * @returns {Promise<object[]>}
 */
async function listLicenseKeys() {
  const backend = getStoreBackend();
  if (backend === 'd1') {
    return d1Query(`select * from ${LICENSE_TABLE} order by created_at desc`);
  }
  if (backend === 'supabase') {
    return supabaseRequest(LICENSE_TABLE, { query: 'select=*&order=created_at.desc' });
  }
  return Array.from(memory.licenses.values());
}

/**
 * Revoke a license.
 *
 * @param {string} keyHash
 * @returns {Promise<boolean>}
 */
async function revokeLicenseKey(keyHash) {
  const hash = String(keyHash || '').trim();
  if (!hash) return false;
  const backend = getStoreBackend();
  const revokedAt = new Date().toISOString();
  if (backend === 'd1') {
    const rows = await d1Query(
      `update ${LICENSE_TABLE} set revoked_at = ? where key_hash = ? returning key_hash`,
      [revokedAt, hash],
    );
    return rows.length > 0;
  }
  if (backend === 'supabase') {
    const rows = await supabaseRequest(LICENSE_TABLE, {
      method: 'PATCH',
      body: { revoked_at: revokedAt },
      query: `key_hash=eq.${encodeURIComponent(hash)}`,
      prefer: 'return=representation',
    });
    return rows.length > 0;
  }
  const current = memory.licenses.get(hash);
  if (!current) return false;
  current.revoked_at = revokedAt;
  memory.licenses.set(hash, current);
  return true;
}

/**
 * Reset the in-memory fallback (used by tests).
 */
function resetMemoryStore() {
  memory.licenses.clear();
}

module.exports = {
  LICENSE_TABLE,
  backendFlags,
  getStoreBackend,
  d1Query,
  supabaseRequest,
  saveLicenseKey,
  findLicenseKey,
  listLicenseKeys,
  revokeLicenseKey,
  resetMemoryStore,
};
