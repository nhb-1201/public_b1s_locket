/**
 * build-photobooth-config.mjs — Gắn photobooth vào camera_filter_config.json
 * (remoteFilters + pickerFilters + filterGroups/sheetFilters) theo đúng
 * cấu trúc B1sKhung hiện có. Chạy idempotent: bỏ qua id đã tồn tại.
 * Cần chạy process-photobooth.py trước (sinh photobooth_manifest.json).
 * Chạy: node scripts/build-photobooth-config.mjs
 * B1sTeam | b1s.id.vn
 */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const HANDLER = path.join(ROOT, 'proxy', 'handler');
const configPath = path.join(HANDLER, 'camera_filter_config.json');
const pbManifest = JSON.parse(fs.readFileSync(path.join(HANDLER, 'photobooth_manifest.json'), 'utf8'));
const cfg = JSON.parse(fs.readFileSync(configPath, 'utf8'));

const template = (cfg.remoteFilters || []).find((f) => String(f.id || '').startsWith('b1s_locketvip_')) || cfg.remoteFilters?.[0];
if (!template) throw new Error('Không tìm thấy template remoteFilter trong camera_filter_config.json');
const groupTemplate = (cfg.filterGroups || []).find((g) => String(g.id || '').startsWith('group_b1skhung_')) || cfg.filterGroups?.[0];

const existingIds = new Set((cfg.remoteFilters || []).map((f) => f.id).filter(Boolean));
let added = 0;
const byGroup = new Map();

for (const frame of pbManifest.frames || []) {
  const id = frame.id;
  const group = frame.group || 'photoboot_khac';
  if (!byGroup.has(group)) byGroup.set(group, []);
  byGroup.get(group).push(id);
  if (existingIds.has(id)) continue;
  const entry = JSON.parse(JSON.stringify(template));
  entry.uid = id;
  entry.id = id;
  entry.name = frame.name;
  entry.category = 'Photobooth';
  entry.prompt = id;
  entry.imageUrl = frame.url;
  entry.iconUrl = frame.url;
  entry.overlayImageUrl = frame.url;
  entry.overlayImageURL = frame.url;
  if (entry.icon && typeof entry.icon === 'object') {
    entry.icon.url = frame.url;
    entry.icon.iconUrl = frame.url;
    entry.icon.remoteImage = frame.url;
  }
  // Photobooth chụp ảnh tĩnh — tắt mic trong giao diện chụp của app.
  entry.microphoneEnabled = false;
  entry.microphone_enabled = false;
  entry.hideMicrophone = true;
  entry.hide_microphone = true;
  entry.allowsMicrophone = false;
  entry.allows_microphone = false;
  cfg.remoteFilters.push(entry);
  existingIds.add(id);
  added += 1;
}

for (const key of ['pickerFilters', 'picker_filters']) {
  if (!Array.isArray(cfg[key])) cfg[key] = [];
  const have = new Set(cfg[key]);
  for (const frame of pbManifest.frames || []) {
    if (!have.has(frame.id)) cfg[key].push(frame.id);
  }
}

const GROUP_LABELS = {
  photoboot_trend: 'Trend',
  photoboot_mauanh: 'MauAnh',
  photoboot_4o: '4O',
  photoboot_3o: '3O',
  photoboot_2o: '2O',
  photoboot_1o: '1OAesthetic',
  photoboot_hanquoc: 'HanQuoc',
  photoboot_cute: 'Cute',
  photoboot_pastel: 'Pastel',
  photoboot_codien: 'CoDien',
  photoboot_giangsinh: 'GiangSinh',
  photoboot_ghepdoi: 'GhepDoi',
  photoboot_khac: 'Khac',
};

function ensureGroups(listName) {
  if (!Array.isArray(cfg[listName])) cfg[listName] = [];
  const have = new Set(cfg[listName].map((g) => g.id));
  for (const [group, ids] of byGroup.entries()) {
    if (have.has(`group_${group}`)) continue;
    const label = GROUP_LABELS[group] || 'Khac';
    const groupObj = groupTemplate ? JSON.parse(JSON.stringify(groupTemplate)) : {};
    groupObj.id = `group_${group}`;
    groupObj.title = { en: `B1sPotoBot_${label}💛`, vi: `B1sPotoBot_${label}💛` };
    groupObj.filterIds = [...ids];
    groupObj.filter_ids = [...ids];
    groupObj.requires_gold = false;
    groupObj.requiresGold = false;
    groupObj.is_gold = false;
    groupObj.isGold = false;
    groupObj.unlocked = true;
    groupObj.is_unlocked = true;
    groupObj.isUnlocked = true;
    groupObj.free = true;
    cfg[listName].push(groupObj);
    have.add(groupObj.id);
  }
}
ensureGroups('filterGroups');
ensureGroups('sheetFilters');

fs.writeFileSync(configPath, `${JSON.stringify(cfg)}\n`);
console.log(`added remoteFilters=${added}; total remoteFilters=${cfg.remoteFilters.length}; groups=${cfg.filterGroups.length}`);
