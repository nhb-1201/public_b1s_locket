/**
 * B1sTeam — LocketGold (Free)
 * Cloudflare Worker — DoH endpoint phan bo upstream theo tai khoan.
 *
 * Routes:
 *   GET  /health                 -> {"ok":true,"service":"b1steam-dns"}
 *   GET  /<segment>/dns-query    -> token route: allow-list → Fly MITM IP,
 *                                   con lai forward sang ho upstream duoc phan bo
 *                                   co dinh (Google DNS hoac Cloudflare 1.1.1.2,
 *                                   IPv4+IPv6, tu fallback khi loi)
 *   GET  /fly/dns-query          -> public: allow-list → Fly MITM IP, con lai REFUSED
 *
 * Both RFC 8484 wire format (`application/dns-message`) and the JSON API
 * (`application/dns-json`) are supported.
 *
 * @module index
 */

import { isWhitelisted, whitelistReason, normalizeHost } from './whitelist.js';
import {
  parseWireQuestion,
  buildWireResponse,
  buildFlyJsonAnswer,
  resolveJson,
  forwardWire,
  familyForKey,
  wireEndpointsFor,
  jsonEndpointsFor,
} from './resolve.js';
import { rateLimiter } from './ratelimit.js';

/** Service name reported by /health. */
export const SERVICE_NAME = 'b1steam-dns';

/**
 * Fly.io MITM proxy — KHÔNG commit IP thật vào repo công khai.
 * BẮT BUỘC đặt `FLY_PROXY_IP` trong wrangler.toml [vars] (hoặc secret).
 * Nếu thiếu: mọi câu trả lời /fly/* trỏ về 0.0.0.0 (vô hiệu hoá MITM, không lộ gì).
 */
export const DEFAULT_FLY_IP = '0.0.0.0';

/** TTL (seconds) of the allow-list answers. */
const FLY_TTL = 60;

/**
 * Build the shared response headers.
 *
 * @param {object} [extra]
 * @returns {Record<string, string>}
 */
export function baseHeaders(extra = {}) {
  return {
    // Cache o edge (s-maxage) de giam tai upstream khi hang nghin thiet bi
    // cung truy van mot ten — TTL tra loi van duoc ton trong o muc DNS.
    'Cache-Control': 'public, max-age=60, s-maxage=60',
    'Access-Control-Allow-Origin': '*',
    'Access-Control-Allow-Methods': 'GET, POST, OPTIONS',
    'Access-Control-Allow-Headers': 'accept, content-type',
    'Vary': 'Accept',
    ...extra,
  };
}

/**
 * JSON response helper.
 *
 * @param {unknown} payload
 * @param {number} [status]
 * @param {object} [extraHeaders]
 * @returns {Response}
 */
export function jsonResponse(payload, status = 200, extraHeaders = {}) {
  return new Response(JSON.stringify(payload), {
    status,
    headers: baseHeaders({ 'Content-Type': 'application/json; charset=utf-8', ...extraHeaders }),
  });
}

/**
 * Best effort client IP extraction.
 *
 * @param {Request} request
 * @returns {string}
 */
export function clientIp(request) {
  const headers = request.headers;
  const cf = headers.get('CF-Connecting-IP');
  if (cf) return cf.trim();
  const forwarded = headers.get('X-Forwarded-For');
  if (forwarded) return forwarded.split(',')[0].trim();
  return 'unknown';
}

/**
 * Detect the wire format of the incoming request.
 *
 * @param {Request} request
 * @param {URL} url
 * @returns {"json"|"wire"}
 */
export function detectFormat(request, url) {
  const accept = (request.headers.get('accept') || '').toLowerCase();
  const contentType = (request.headers.get('content-type') || '').toLowerCase();

  if (contentType.includes('application/dns-message')) return 'wire';
  if (contentType.includes('application/dns-json')) return 'json';
  if (accept.includes('application/dns-json')) return 'json';
  if (accept.includes('application/dns-message')) return 'wire';
  if (request.method === 'POST') return 'wire';
  if (url.searchParams.get('name')) return 'json';
  return 'json';
}

/**
 * Resolve the Fly.io proxy IP from the environment.
 *
 * @param {object} env
 * @returns {string}
 */
export function flyProxyIp(env = {}) {
  const value = String(env.FLY_PROXY_IP || '').trim();
  return value || DEFAULT_FLY_IP;
}

/**
 * Handle the public "fly" route.
 *
 * @param {Request} request
 * @param {URL} url
 * @param {object} env
 * @returns {Promise<Response>}
 */
/**
 * Chặn client desktop/tool: hồ sơ iOS (Apple CFNetwork / Mobile Safari)
 * và probe hệ thống (UA rỗng) đi qua; trình duyệt desktop, curl, script
 *lander đều bị chặn — DoH này chỉ phục vụ thiết bị đã cài hồ sơ Locket.
 */
function isBlockedUA(ua) {
  const u = String(ua || '').toLowerCase();
  if (!u) return false;
  if (u.includes('mozilla/') && !(u.includes('iphone') || u.includes('ipad') || u.includes('ipod'))) return true;
  const bad = [
    'windows nt', 'macintosh', 'x11;', 'cros ', 'android',
    'curl/', 'wget', 'python-', 'go-http-client', 'powershell',
    'postman', 'insomnia', 'deno/', 'node-fetch', 'java/', 'okhttp', 'libwww-perl',
  ];
  return bad.some((s) => u.includes(s));
}

async function handleFly(request, url, env) {
  if (isBlockedUA(request.headers.get('user-agent'))) {
    return jsonResponse({ error: 'blocked', Status: 5 }, 403);
  }
  const format = detectFormat(request, url);
  const ip = flyProxyIp(env);

  if (format === 'wire') {
    const bytes = new Uint8Array(await request.arrayBuffer());
    const question = parseWireQuestion(bytes);
    if (!question) {
      return jsonResponse({ error: 'Malformed DNS message', Status: 2 }, 400);
    }

    if (isWhitelisted(question.name)) {
      // A records point at the MITM proxy, every other type is NODATA so the
      // client falls back to IPv4.
      const answer = buildWireResponse({
        request: bytes,
        ip: question.type === 1 ? ip : '',
        ttl: FLY_TTL,
      });
      return new Response(answer, {
        status: 200,
        headers: baseHeaders({ 'Content-Type': 'application/dns-message' }),
      });
    }

    // Ngoài allow-list: REFUSED — resolver này CHỈ phục vụ host Locket
    // trong hồ sơ iOS; mọi tên khác đi DNS nhà mạng (client tự fallback
    // khi nhận REFUSED). Không còn tốn subrequest upstream cho query rác.
    const refused = buildWireResponse({ request: bytes, ip: '', rcode: 5 });
    return new Response(refused, {
      status: 200,
      headers: baseHeaders({ 'Content-Type': 'application/dns-message' }),
    });
  }

  const name = normalizeHost(url.searchParams.get('name') || '');
  const type = (url.searchParams.get('type') || 'A').toUpperCase();
  if (!name) {
    return jsonResponse({ error: 'Thiếu tham số name', Status: 2 }, 400);
  }

  if (isWhitelisted(name)) {
    return jsonResponse(buildFlyJsonAnswer(name, type, ip, FLY_TTL));
  }

  // Ngoài allow-list: REFUSED (Status 5) — không còn là open resolver.
  return jsonResponse({
    Status: 5,
    TC: false,
    RD: true,
    RA: true,
    AD: false,
    CD: false,
    Question: [{ name, type }],
    Answer: [],
    Comment: 'B1sTeam LocketGold - allow-list only',
  });
}

/**
 * Handle the per-account token route: allow-list → Fly MITM IP, everything
 * else forwarded to the upstream family allocated for this segment
 * (Google or Cloudflare 1.1.1.2, IPv4 + IPv6, fallback to the other family).
 *
 * @param {Request} request
 * @param {URL} url
 * @param {object} env
 * @param {string} segment token segment taken from the path
 * @returns {Promise<Response>}
 */
async function handleAlloc(request, url, env, segment) {
  if (isBlockedUA(request.headers.get('user-agent'))) {
    return jsonResponse({ error: 'blocked', Status: 5 }, 403);
  }
  const format = detectFormat(request, url);
  const ip = flyProxyIp(env);
  const family = familyForKey(segment);

  if (format === 'wire') {
    const bytes = new Uint8Array(await request.arrayBuffer());
    const question = parseWireQuestion(bytes);
    if (!question) {
      return jsonResponse({ error: 'Malformed DNS message', Status: 2 }, 400);
    }
    if (isWhitelisted(question.name)) {
      const answer = buildWireResponse({
        request: bytes,
        ip: question.type === 1 ? ip : '',
        ttl: FLY_TTL,
      });
      return new Response(answer, {
        status: 200,
        headers: baseHeaders({ 'Content-Type': 'application/dns-message' }),
      });
    }
    const upstream = await forwardWire(bytes, { endpoints: wireEndpointsFor(family) });
    if (upstream) {
      return new Response(upstream, {
        status: 200,
        headers: baseHeaders({ 'Content-Type': 'application/dns-message', 'X-DoH-Family': family }),
      });
    }
    const servfail = buildWireResponse({ request: bytes, ip: '', rcode: 2 });
    return new Response(servfail, {
      status: 200,
      headers: baseHeaders({ 'Content-Type': 'application/dns-message' }),
    });
  }

  const name = normalizeHost(url.searchParams.get('name') || '');
  const type = (url.searchParams.get('type') || 'A').toUpperCase();
  if (!name) {
    return jsonResponse({ error: 'Thiếu tham số name', Status: 2 }, 400);
  }
  if (isWhitelisted(name)) {
    return jsonResponse(buildFlyJsonAnswer(name, type, ip, FLY_TTL));
  }
  const answer = await resolveJson(name, type, { endpoints: jsonEndpointsFor(family) });
  if (answer) {
    return jsonResponse(answer);
  }
  return jsonResponse({
    Status: 2,
    TC: false,
    RD: true,
    RA: true,
    AD: false,
    CD: false,
    Question: [{ name, type }],
    Answer: [],
    Comment: 'B1sTeam LocketGold - upstream unavailable',
  });
}

/**
 * Worker entrypoint.
 *
 * @param {Request} request
 * @param {object} [env]
 * @param {object} [ctx]
 * @returns {Promise<Response>}
 */
export default {
  async fetch(request, env = {}, ctx = {}) {
    // Bọc toàn bộ: một ngoại lệ bất ngờ (mạng ngoài/4G, upstream lỗi, dữ liệu
    // dị dạng) KHÔNG được để handler trả null → Workers báo
    // "fetchEvent.respondWith received an error: returned response is null".
    try {
      return await handleRequest(request, env, ctx);
    } catch (err) {
      return jsonResponse(
        { error: `Lỗi máy chủ DoH: ${(err && err.message) || err}`, Status: 2, service: SERVICE_NAME },
        500,
      );
    }
  },
};

async function handleRequest(request, env = {}, ctx = {}) {
    const url = new URL(request.url);
    const pathname = url.pathname.replace(/\/+$/, '') || '/';

    if (request.method === 'OPTIONS') {
      return new Response(null, { status: 204, headers: baseHeaders() });
    }

    if (pathname === '/health' || pathname === '/healthz') {
      return jsonResponse({ ok: true, service: SERVICE_NAME });
    }

    if (pathname === '/health/fly') {
      // Probe doi chieu IP Fly (script fly-deploy-sync + backend health dung):
      // cau tra loi A cho api.revenuecat.com phai tro ve FLY_PROXY_IP hien tai.
      const ip = flyProxyIp(env);
      let answerMatches = false;
      try {
        const probe = buildFlyJsonAnswer('api.revenuecat.com', 'A', ip, FLY_TTL);
        const ans = Array.isArray(probe.Answer) ? probe.Answer[0] : null;
        answerMatches = Boolean(ans && String(ans.data || '').trim() === ip && ip !== DEFAULT_FLY_IP);
      } catch {
        answerMatches = false;
      }
      return jsonResponse({
        success: answerMatches,
        service: 'b1steam-locketgold-mitm',
        mode: 'doh-fly-probe',
        detail: {
          host: 'api.revenuecat.com',
          answerMatches,
          flyPath: 'doh.b1s.id.vn/fly/dns-query',
        },
        note: 'Probe đối chiếu FLY_PROXY_IP (secret DoH worker) với IP Fly MITM hiện tại.',
      }, answerMatches ? 200 : 503);
    }

    const limit = rateLimiter.check(clientIp(request));
    if (!limit.allowed) {
      return jsonResponse(
        {
          error: 'Quá nhiều truy vấn DNS. Vui lòng thử lại sau.',
          limit: limit.limit,
          retry_after_seconds: 600,
        },
        429,
        { 'Retry-After': '600' },
      );
    }

    if (/^\/fly\/dns-query$/i.test(pathname)) {
      return handleFly(request, url, env);
    }

    const profileMatch = /^\/([A-Za-z0-9_.\-]{4,128})\/dns-query$/i.exec(pathname);
    if (profileMatch) {
      return handleAlloc(request, url, env, profileMatch[1]);
    }

    return jsonResponse({ error: 'Not found', service: SERVICE_NAME }, 404);
}

export { isWhitelisted, whitelistReason, normalizeHost };
