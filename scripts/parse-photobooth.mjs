/**
 * parse-photobooth.mjs — Trích catalog Photobooth từ locketdvk.xyz/tuy-chinh
 * (section #photobooth, các .pb-card mang data-pb-*) thành:
 *   - assets/photobooth/catalog.json  (trong repo này)
 *   - frontend photobooth-data.ts     (truyền --frontend-ts <đường-dẫn>, tuỳ chọn)
 *
 * Chạy: node scripts/parse-photobooth.mjs [--frontend-ts D:/gcmo-project/frontend/src/components/locketgold/photobooth-data.ts]
 * B1sTeam | b1s.id.vn
 */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const argv = process.argv.slice(2);
const frontendTsIdx = argv.indexOf('--frontend-ts');
const frontendTs = frontendTsIdx >= 0 ? argv[frontendTsIdx + 1] : null;

const res = await fetch('https://www.locketdvk.xyz/tuy-chinh', {
  headers: { 'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36' },
});
if (!res.ok) throw new Error(`HTTP ${res.status} khi tải tuy-chinh`);
const html = await res.text();

function decodeEntities(s) {
  return s.replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
}

function parseAttrs(tag) {
  const out = {};
  const re = /data-pb-([\w-]+)="([^"]*)"/g;
  let m;
  while ((m = re.exec(tag)) !== null) out[m[1]] = decodeEntities(m[2]);
  return out;
}

const categories = [];
{
  const chipRe = /<button[^>]*data-pb-cat="([^"]*)"[^>]*>([\s\S]*?)<\/button>/g;
  let m;
  const seen = new Set();
  while ((m = chipRe.exec(html)) !== null) {
    const id = decodeEntities(m[1]);
    if (seen.has(id)) continue;
    seen.add(id);
    const inner = m[2].replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();
    const countMatch = inner.match(/(\d+)\s*$/);
    categories.push({ id, label: countMatch ? inner.slice(0, countMatch.index).trim() : inner, count: countMatch ? Number(countMatch[1]) : 0 });
  }
}

const frames = [];
{
  const cardRe = /<div class="pb-card"([^>]*)>/g;
  let m;
  while ((m = cardRe.exec(html)) !== null) {
    const a = parseAttrs(m[1]);
    if (!a.id) continue;
    const geo = (a.geo || '')
      .split(';')
      .map((part) => part.split(',').map((n) => Number(n.trim())))
      .filter((r) => r.length === 4 && r.every((n) => Number.isFinite(n)))
      .map(([x, y, w, h]) => ({ x, y, w, h }));
    let raw = a.raw || a.id;
    try { raw = JSON.parse(raw); } catch { /* giữ nguyên */ }
    const img = a.img || '';
    frames.push({
      id: a.id,
      raw: String(raw),
      name: a.name || a.id,
      img,
      file: img.split('/').pop() || `${a.id}.png`,
      slots: Number(a.slots || geo.length || 1),
      geo,
      cat: a.cat || '',
      catLabel: a.catlabel || '',
    });
  }
}

const catalog = { source: 'https://www.locketdvk.xyz/tuy-chinh#photobooth', base: 1200, categories, frames };
const outDir = path.join(ROOT, 'assets', 'photobooth');
fs.mkdirSync(outDir, { recursive: true });
fs.writeFileSync(path.join(outDir, 'catalog.json'), `${JSON.stringify(catalog, null, 2)}\n`);
console.log('catalog.json:', frames.length, 'frames,', categories.length, 'categories');

if (frontendTs) {
  const ts = `// Photobooth catalog — sinh tự động từ catalog.json (repo public_b1s_locket)
// bằng scripts/parse-photobooth.mjs. KHÔNG sửa tay file này; sửa catalog rồi sinh lại.
export interface PhotoboothRect { x: number; y: number; w: number; h: number }

export interface PhotoboothFrame {
  id: string;
  raw: string;
  name: string;
  img: string;
  file: string;
  slots: number;
  geo: PhotoboothRect[];
  cat: string;
  catLabel: string;
}

export interface PhotoboothCategory { id: string; label: string; count: number }

export const PHOTOBOOTH_BASE = 1200;

export const PHOTOBOOTH_CATEGORIES: PhotoboothCategory[] = ${JSON.stringify(categories, null, 2)};

export const PHOTOBOOTH_FRAMES: PhotoboothFrame[] = ${JSON.stringify(frames, null, 2)};

/** URL khung qua backend proxy (cùng-origin, edge cache) — file là basename .png đã allow-list ở backend. */
export function pbFrameProxyUrl(file: string): string {
  return '/api/v2/locket/pb/' + encodeURIComponent(file);
}
`;
  fs.writeFileSync(frontendTs, ts);
  console.log('frontend ts:', frontendTs);
}
