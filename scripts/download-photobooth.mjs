/**
 * download-photobooth.mjs — Tải toàn bộ ảnh khung photobooth từ catalog
 * (assets/photobooth/catalog.json) về assets/photobooth/src-cache/ (gitignored).
 * Chạy: node scripts/download-photobooth.mjs
 * B1sTeam | b1s.id.vn
 */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const catalog = JSON.parse(fs.readFileSync(path.join(ROOT, 'assets', 'photobooth', 'catalog.json'), 'utf8'));
const cacheDir = path.join(ROOT, 'assets', 'photobooth', 'src-cache');
fs.mkdirSync(cacheDir, { recursive: true });

const CONCURRENCY = 6;
let done = 0;
let failed = 0;
const total = catalog.frames.length;

async function downloadOne(frame) {
  const dest = path.join(cacheDir, `${frame.id}.png`);
  if (fs.existsSync(dest) && fs.statSync(dest).size > 1024) { done += 1; return; }
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    try {
      const res = await fetch(frame.img, { headers: { 'User-Agent': 'B1sTeam-Photobooth-Mirror/1.0' } });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const buf = Buffer.from(await res.arrayBuffer());
      if (buf.length < 1024) throw new Error(`file qua nho (${buf.length}B)`);
      fs.writeFileSync(dest, buf);
      done += 1;
      if (done % 25 === 0 || done === total) console.log(`progress ${done}/${total} (failed=${failed})`);
      return;
    } catch (e) {
      if (attempt === 3) {
        failed += 1;
        console.error(`FAIL ${frame.id}: ${e.message}`);
      }
    }
  }
}

const queue = [...catalog.frames];
async function worker() {
  while (queue.length > 0) {
    const frame = queue.shift();
    await downloadOne(frame);
  }
}
await Promise.all(Array.from({ length: CONCURRENCY }, () => worker()));
console.log(`DONE downloaded=${done} failed=${failed} total=${total}`);
if (failed > 0) process.exit(1);
