#!/usr/bin/env node
/**
 * fly-deploy-sync.mjs — Tự động deploy MITM proxy lên Fly.io (kể cả khi ĐỔI
 * account Fly.io), lấy IPv4 mới và đồng bộ vào DoH worker + backend B1sTeam.
 *
 * B1sTeam | b1s.id.vn | @b1steam
 *
 * Dùng:
 *   node scripts/fly-deploy-sync.mjs [--app b1steam-locketgold] [--dry-run]
 *       [--skip-deploy] [--skip-secret-sync] [--shared-ip]
 *       [--rotate-ca] [--ca-out <dir>] [--backend-dir <dir>] [--dns-dir <dir>]
 *
 * Luồng:
 *   1. Kiểm tra `flyctl auth whoami`.
 *   2. App chưa có trong account hiện tại → tạo mới (tên trùng toàn cục thì
 *      thử hậu tố -2, -<random>; tên đã chọn lưu ở fly-app.local.json).
 *   3. Root CA: dùng ca/root-ca.crt + ca/root-ca.key (hoặc env
 *      ROOT_CA_CRT_B64/ROOT_CA_KEY_B64). Thiếu key → DỪNG và hướng dẫn
 *      (deploy thiếu CA đúng sẽ crash-loop; --rotate-ca chỉ khi chủ ý xoay CA).
 *   4. `flyctl secrets set ROOT_CA_CRT/ROOT_CA_KEY` rồi `flyctl deploy`.
 *   5. Lấy IPv4 của app (`flyctl ips list`); chưa có → allocate (dedicated
 *      mặc định vì proxy dùng raw TCP :443; --shared-ip để dùng IP dùng chung).
 *   6. Đồng bộ IP: DoH worker secret FLY_PROXY_IP (wrangler) + backend D1
 *      dns_config.proxy_ip (wrangler d1 execute).
 *   7. Verify https://doh.b1s.id.vn/health + /health/fly (answerMatches).
 *
 * IP thật và private key KHÔNG BAO GIỜ ghi vào repo: state cục bộ nằm ở
 * fly-sync.local.json / fly-app.local.json (đã gitignore).
 */
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const PROXY_DIR = path.join(ROOT, 'proxy');
const IS_WIN = process.platform === 'win32';

function parseArgs(argv) {
  const out = { dryRun: false, skipDeploy: false, skipSecretSync: false, sharedIp: false, rotateCa: false };
  for (let i = 0; i < argv.length; i += 1) {
    const a = argv[i];
    if (a === '--dry-run') out.dryRun = true;
    else if (a === '--skip-deploy') out.skipDeploy = true;
    else if (a === '--skip-secret-sync') out.skipSecretSync = true;
    else if (a === '--shared-ip') out.sharedIp = true;
    else if (a === '--rotate-ca') out.rotateCa = true;
    else if (a === '--app') out.app = argv[++i];
    else if (a === '--ca-out') out.caOut = argv[++i];
    else if (a === '--backend-dir') out.backendDir = argv[++i];
    else if (a === '--dns-dir') out.dnsDir = argv[++i];
    else if (a === '--help' || a === '-h') out.help = true;
    else throw new Error(`Tham số lạ: ${a} (dùng --help)`);
  }
  return out;
}

const opts = parseArgs(process.argv.slice(2));
if (opts.help) {
  console.log('Usage: node scripts/fly-deploy-sync.mjs [--app NAME] [--dry-run] [--skip-deploy] [--skip-secret-sync] [--shared-ip] [--rotate-ca] [--ca-out DIR] [--backend-dir DIR] [--dns-dir DIR]');
  process.exit(0);
}

const log = (...m) => console.log('[fly-sync]', ...m);
const warn = (...m) => console.warn('[fly-sync][WARN]', ...m);

function run(cmd, args, { cwd = ROOT, input = null, quiet = false } = {}) {
  const res = spawnSync(cmd, args, {
    cwd,
    input: input ?? undefined,
    encoding: 'utf8',
    shell: IS_WIN && (cmd === 'npx' || cmd === 'npm' || cmd.toLowerCase().endsWith('.cmd')),
  });
  if (!quiet && res.stdout) process.stdout.write(res.stdout);
  if (!quiet && res.stderr) process.stderr.write(res.stderr);
  return res;
}

function runOk(cmd, args, options) {
  const res = run(cmd, args, options);
  if (res.error) throw new Error(`Không chạy được ${cmd}: ${res.error.message}`);
  if (res.status !== 0) throw new Error(`${cmd} exit ${res.status}`);
  return res;
}

function readJsonFile(p) {
  try { return JSON.parse(fs.readFileSync(p, 'utf8')); } catch { return null; }
}

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }

const IPV4_RE = /^(?:25[0-5]|2[0-4]\d|1?\d?\d)(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}$/;

function extractIpv4(data) {
  if (!data) return null;
  if (typeof data === 'string') {
    const m = data.match(/\b(?:\d{1,3}\.){3}\d{1,3}\b/g) || [];
    return m.find((ip) => IPV4_RE.test(ip) && ip !== '0.0.0.0') || null;
  }
  if (Array.isArray(data)) {
    for (const item of data) {
      const ip = extractIpv4(item);
      if (ip) return ip;
    }
    return null;
  }
  if (typeof data === 'object') {
    for (const key of ['ip', 'address', 'IP', 'addr']) {
      if (typeof data[key] === 'string' && IPV4_RE.test(data[key])) return data[key];
    }
    for (const value of Object.values(data)) {
      const ip = extractIpv4(value);
      if (ip) return ip;
    }
  }
  return null;
}

function flyctl(args, options = {}) {
  return run('flyctl', args, options);
}

function resolveAppName() {
  if (opts.app) return opts.app;
  if (process.env.FLY_APP) return process.env.FLY_APP;
  const local = readJsonFile(path.join(ROOT, 'fly-app.local.json'));
  if (local && typeof local.app === 'string' && local.app) return local.app;
  return 'b1steam-locketgold';
}

function appExists(app) {
  const res = flyctl(['status', '-a', app, '--json'], { quiet: true });
  return res.status === 0;
}

function createApp(base) {
  const suffix = () => Math.floor(1000 + Math.random() * 9000).toString();
  const candidates = [base, `${base}-2`, `${base}-${suffix()}`];
  for (const name of candidates) {
    log(`Tạo Fly app: ${name}`);
    const res = flyctl(['apps', 'create', name, '--org', 'personal'], { quiet: true });
    if (res.status === 0) {
      fs.writeFileSync(path.join(ROOT, 'fly-app.local.json'), `${JSON.stringify({ app: name }, null, 2)}\n`);
      log(`Đã tạo app ${name} (đã lưu fly-app.local.json — file này bị gitignore).`);
      return name;
    }
    const err = `${res.stdout || ''}${res.stderr || ''}`;
    if (/taken|already exists|name.*in use/i.test(err)) {
      warn(`Tên ${name} đã có người dùng toàn cục — thử tên tiếp theo.`);
      continue;
    }
    throw new Error(`flyctl apps create ${name} thất bại:\n${err}`);
  }
  throw new Error('Không tạo được app nào (mọi tên ứng viên đều đã bị chiếm). Hãy truyền --app <tên-hiếm>.');
}

function locateCa() {
  const crtB64 = (process.env.ROOT_CA_CRT_B64 || '').trim();
  const keyB64 = (process.env.ROOT_CA_KEY_B64 || '').trim();
  if (crtB64 && keyB64) {
    return { source: 'env ROOT_CA_CRT_B64/ROOT_CA_KEY_B64', crtB64, keyB64 };
  }
  const crtPath = process.env.B1S_CA_CRT || path.join(ROOT, 'ca', 'root-ca.crt');
  const keyPath = process.env.B1S_CA_KEY || path.join(ROOT, 'ca', 'root-ca.key');
  if (fs.existsSync(crtPath) && fs.existsSync(keyPath)) {
    return {
      source: `file ${crtPath} + ${keyPath}`,
      crtB64: fs.readFileSync(crtPath).toString('base64'),
      keyB64: fs.readFileSync(keyPath).toString('base64'),
    };
  }
  return { source: null, crtPath, keyPath };
}

function rotateCa() {
  const outDir = opts.caOut ? path.resolve(opts.caOut) : path.join(ROOT, 'ca');
  log(`XOAY ROOT CA MỚI → ${outDir} (hệ quả: mọi hồ sơ đã cài phải cài lại; backend phải cập nhật ROOT_CA_CRT_B64).`);
  const py = ['python', 'py', 'python3'];
  let lastErr = '';
  for (const bin of py) {
    const res = spawnSync(bin, [path.join(ROOT, 'ca', 'gen-ca.py'), '--out', outDir, '--force'], { encoding: 'utf8' });
    if (res.status === 0) {
      log(`Đã sinh Root CA mới trong ${outDir}. Đừng commit *.key.`);
      return { source: `rotated CA ở ${outDir}`, crtB64: fs.readFileSync(path.join(outDir, 'root-ca.crt')).toString('base64'), keyB64: fs.readFileSync(path.join(outDir, 'root-ca.key')).toString('base64') };
    }
    lastErr = `${res.stderr || ''}${res.stdout || res.error?.message || ''}`;
    if (res.error && res.error.code !== 'ENOENT') break;
  }
  throw new Error(`Không chạy được ca/gen-ca.py (cần python + cryptography):\n${lastErr}`);
}

function listIpEntries(app) {
  const res = flyctl(['ips', 'list', '-a', app, '--json'], { quiet: true });
  if (res.status === 0 && res.stdout) {
    try {
      const parsed = JSON.parse(res.stdout);
      const arr = Array.isArray(parsed) ? parsed : [parsed];
      const entries = arr
        .map((item) => ({ ip: extractIpv4(item), type: String(item?.type || item?.Type || '').toLowerCase() }))
        .filter((e) => e.ip);
      if (entries.length > 0) return entries;
    } catch { /* fallback text ben duoi */ }
  }
  const res2 = flyctl(['ips', 'list', '-a', app], { quiet: true });
  const ip = res2.status === 0 ? extractIpv4(res2.stdout || '') : null;
  return ip ? [{ ip, type: '' }] : [];
}

function getAppIpv4(app) {
  const entries = listIpEntries(app);
  if (entries.length === 0) return null;
  // MITM raw TLS :443 bat buoc dedicated IPv4 (shared bi fly-proxy drop SNI la).
  const dedicated = entries.find((e) => !e.type.includes('shared'));
  if (dedicated) return dedicated.ip;
  return opts.sharedIp ? entries[0].ip : null;
}

function allocateIp(app) {
  const args = ['ips', 'allocate-v4', '-a', app, '--yes'];
  if (opts.sharedIp) args.push('--shared');
  log(`Cấp IPv4 mới cho ${app}${opts.sharedIp ? ' (shared)' : ' (dedicated — raw TCP :443 cần IP riêng, có phí ~$2/tháng tại Fly.io)'}`);
  runOk('flyctl', args);
  const ip = getAppIpv4(app);
  if (!ip) throw new Error('Cấp IP xong nhưng không đọc được IPv4 — chạy `flyctl ips list -a <app>` để kiểm tra.');
  return ip;
}

function wrangler(args, { cwd, input = null } = {}) {
  // Uu tien wrangler cai toan cuc (khong qua npm/npx); fallback npx khi khong co.
  const globalCmd = path.join(process.env.APPDATA || '', 'npm', 'wrangler.cmd');
  const candidates = [];
  if (IS_WIN && fs.existsSync(globalCmd)) candidates.push(globalCmd);
  candidates.push('wrangler');
  if (IS_WIN) candidates.push('npx.cmd');
  else candidates.push('npx');
  let lastErr = null;
  for (const cmd of candidates) {
    const res = run(cmd, ['wrangler', ...args].slice(cmd.includes('wrangler') ? 1 : 0), { cwd, input, quiet: true });
    if (!res.error) {
      if (res.stdout) process.stdout.write(res.stdout);
      if (res.stderr) process.stderr.write(res.stderr);
      return res;
    }
    lastErr = res.error;
  }
  throw new Error(`Khong chay duoc wrangler: ${lastErr?.message || 'khong tim thay lenh'}`);
}

function syncDohWorker(ip, dnsDir) {
  log(`Đặt secret FLY_PROXY_IP cho DoH worker trong ${dnsDir}`);
  const res = wrangler(['secret', 'put', 'FLY_PROXY_IP'], { cwd: dnsDir, input: `${ip}\n` });
  if (res.status !== 0) throw new Error('wrangler secret put (DoH) thất bại — kiểm tra `npx wrangler login` trong thư mục dns.');
}

function syncBackend(ip, backendDir) {
  if (!backendDir || !fs.existsSync(path.join(backendDir, 'wrangler.jsonc'))) {
    warn(`Không thấy backend ở ${backendDir || '(chưa xác định)'} — bỏ qua đồng bộ D1. Chạy lại với --backend-dir <repo-backend>.`);
    return;
  }
  if (!IPV4_RE.test(ip)) throw new Error(`IP không hợp lệ trước khi ghi D1: ${ip}`);
  // Ghi qua file SQL tạm (--file) thay vì --command: tránh vỡ quote khi qua shell Windows.
  const sql = `INSERT INTO dns_config (key, value, updated_at) VALUES ('proxy_ip', '${ip}', datetime('now')) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;\n`;
  const tmp = path.join(os.tmpdir(), `b1s-proxy-ip-${Date.now()}.sql`);
  fs.writeFileSync(tmp, sql);
  log(`Cập nhật dns_config.proxy_ip trong D1 (backend: ${backendDir})`);
  let res;
  try {
    res = wrangler(['d1', 'execute', 'b1steam', '--remote', '--file', tmp], { cwd: backendDir });
  } finally {
    try { fs.unlinkSync(tmp); } catch { /* bỏ qua */ }
  }
  if (res.status !== 0) throw new Error('wrangler d1 execute (backend) thất bại — kiểm tra wrangler login + tên DB trong wrangler.jsonc.');
}

async function verify() {
  const checks = [];
  for (const url of ['https://doh.b1s.id.vn/health', 'https://doh.b1s.id.vn/health/fly']) {
    try {
      const r = await fetch(url, { signal: AbortSignal.timeout(15_000) });
      const text = await r.text();
      let ok = r.status === 200;
      if (url.includes('/fly')) {
        try { ok = ok && JSON.parse(text)?.detail?.answerMatches === true; } catch { ok = false; }
      }
      checks.push({ url, ok, status: r.status });
      log(`${ok ? 'PASS' : 'FAIL'} ${url} → ${r.status}`);
    } catch (e) {
      checks.push({ url, ok: false, error: String(e) });
      warn(`FAIL ${url}: ${e}`);
    }
  }
  return checks;
}

async function main() {
  log(`Chế độ: ${opts.dryRun ? 'DRY-RUN (không ghi gì)' : 'THẬT'}`);
  log('1/7 Kiểm tra flyctl auth...');
  const who = flyctl(['auth', 'whoami'], { quiet: true });
  if (who.status !== 0) {
    throw new Error('Chưa đăng nhập flyctl. Chạy: flyctl auth login (đăng nhập account Fly.io sẽ chạy proxy), rồi chạy lại script này.');
  }
  log(`Account: ${(who.stdout || '').trim()}`);

  const dnsDir = opts.dnsDir ? path.resolve(opts.dnsDir) : path.join(ROOT, 'dns');
  const backendDir = opts.backendDir ? path.resolve(opts.backendDir) : (fs.existsSync(path.join(ROOT, '..', 'backend', 'wrangler.jsonc')) ? path.join(ROOT, '..', 'backend') : null);

  log('2/7 Xác định Fly app...');
  let app = resolveAppName();
  if (!appExists(app)) {
    if (opts.dryRun) {
      log(`[dry-run] App ${app} chưa có trong account này — sẽ tạo mới khi chạy thật.`);
    } else {
      app = createApp(app);
    }
  } else {
    log(`App ${app} đã tồn tại trong account hiện tại.`);
  }

  log('3/7 Root CA...');
  let ca;
  if (opts.rotateCa) {
    ca = opts.dryRun ? { source: '[dry-run] sẽ xoay CA mới' } : rotateCa();
  } else {
    ca = locateCa();
    if (!ca.source) {
      const remedy = 'Cách xử lý:\n  1) (Khuyến nghị) Lấy lại key từ nơi lưu trữ của B1sTeam / account Fly cũ rồi đặt file ca/root-ca.key (đã gitignore), hoặc set 2 env trên.\n  2) (Xoay CA — phá vỡ hồ sơ đã cài) chạy lại với --rotate-ca rồi cập nhật backend ROOT_CA_CRT_B64 + yêu cầu user cài lại hồ sơ.';
      if (opts.dryRun) {
        warn(`Thiếu Root CA key (dry-run vẫn in kế hoạch). ${remedy}`);
        ca = { source: '[thiếu] chưa có ROOT_CA_KEY — xem hướng dẫn ở trên' };
      } else {
        console.error(`[fly-sync] Thiếu Root CA key. Đã tìm:\n  - env ROOT_CA_CRT_B64 + ROOT_CA_KEY_B64\n  - ${ca.crtPath}\n  - ${ca.keyPath}\n${remedy}`);
        process.exit(2);
      }
    }
  }
  log(`CA: ${ca.source}`);

  if (opts.dryRun) {
    const existingIp = appExists(app) ? getAppIpv4(app) : null;
    console.log(JSON.stringify({
      dryRun: true, app, account: (who.stdout || '').trim(), caSource: ca.source,
      existingIpv4: existingIp,
      plan: [
        'flyctl secrets set ROOT_CA_CRT/ROOT_CA_KEY (từ CA trên)',
        opts.skipDeploy ? '[skip] flyctl deploy' : 'flyctl deploy (proxy/)',
        existingIp ? 'giữ IPv4 hiện có' : 'flyctl ips allocate-v4 (dedicated; --shared-ip nếu muốn dùng chung)',
        opts.skipSecretSync ? '[skip] đồng bộ IP' : `wrangler secret put FLY_PROXY_IP (dns) + UPDATE dns_config.proxy_ip (backend D1)`,
        'verify https://doh.b1s.id.vn/health + /health/fly',
      ],
    }, null, 2));
    return;
  }

  log('4/7 Đặt CA secrets cho Fly app...');
  runOk('flyctl', ['secrets', 'set', `ROOT_CA_CRT=${ca.crtB64}`, `ROOT_CA_KEY=${ca.keyB64}`, '-a', app]);

  if (!opts.skipDeploy) {
    log('5/7 Deploy proxy lên Fly.io (remote builder)...');
    runOk('flyctl', ['deploy', '-a', app], { cwd: PROXY_DIR });
    log('Chờ machine khởi động...');
    for (let i = 0; i < 18; i += 1) {
      const st = flyctl(['status', '-a', app, '--json'], { quiet: true });
      if (st.status === 0 && /started|running/i.test(st.stdout || '')) break;
      await sleep(10_000);
    }
  } else {
    log('5/7 Bỏ qua deploy theo --skip-deploy.');
  }

  log('6/7 Lấy IPv4 của app...');
  let ip = getAppIpv4(app);
  if (!ip) ip = allocateIp(app);
  log(`IPv4 của ${app}: ${ip}`);

  if (!opts.skipSecretSync) {
    syncDohWorker(ip, dnsDir);
    syncBackend(ip, backendDir);
  } else {
    warn('Bỏ qua đồng bộ IP theo --skip-secret-sync — DoH/backend VẪN trỏ IP cũ cho tới khi đồng bộ lại.');
  }

  const state = { app, ipv4: ip, account: (who.stdout || '').trim(), region: 'sin', caRotated: opts.rotateCa, updatedAt: new Date().toISOString() };
  fs.writeFileSync(path.join(ROOT, 'fly-sync.local.json'), `${JSON.stringify(state, null, 2)}\n`);
  log('Đã lưu fly-sync.local.json (gitignored — không commit file này).');

  log('7/7 Verify production...');
  let checks = await verify();
  if (!checks.every((c) => c.ok)) {
    log('Chờ DNS/secret lan truyền rồi kiểm tra lại...');
    await sleep(15_000);
    checks = await verify();
  }
  if (!checks.every((c) => c.ok)) {
    throw new Error('Verify thất bại: DoH chưa trả IP mới (answerMatches=false) hoặc health lỗi. Kiểm tra lại sau 1-2 phút; log: flyctl logs -a ' + app);
  }
  log(`HOÀN TẤT. App=${app} IP=${ip} — DoH + MITM đã trỏ về Fly app mới.`);
}

main().catch((e) => {
  console.error(`[fly-sync] LỖI: ${e.message}`);
  process.exit(1);
});
